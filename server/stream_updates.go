package server

import (
	"encoding/json"
	"sync"
	"time"
)

const streamUpdateInterval = 60 * time.Millisecond

// streamUpdates 合并一个 step 的消息更新；首片立即发布，后续保留最新快照。
// Update 由流回调串行调用，序列化发生在调用线程，定时器不接触可变消息。
type streamUpdates struct {
	mu      sync.Mutex
	broker  *Broker
	pending json.RawMessage
	timer   *time.Timer
	last    time.Time
	closed  bool
}

func newStreamUpdates(broker *Broker) *streamUpdates {
	return &streamUpdates{broker: broker}
}

func (u *streamUpdates) Update(msg Message) {
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return
	}
	u.pending = raw
	if u.timer != nil {
		return
	}
	wait := time.Until(u.last.Add(streamUpdateInterval))
	if u.last.IsZero() || wait <= 0 {
		u.flushLocked()
		return
	}
	u.timer = time.AfterFunc(wait, func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		u.timer = nil
		if !u.closed {
			u.flushLocked()
		}
	})
}

// Close 同步冲刷尾片并关闭合并器；返回后可安全发布 finish/run_complete。
func (u *streamUpdates) Close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return
	}
	u.closed = true
	if u.timer != nil {
		u.timer.Stop()
		u.timer = nil
	}
	u.flushLocked()
}

func (u *streamUpdates) flushLocked() {
	if u.pending == nil {
		return
	}
	// 发布也在锁内完成，确保 Close 等待已开始的发布，终态之后无旧更新。
	u.broker.Publish("message", "updated", u.pending)
	u.pending = nil
	u.last = time.Now()
}
