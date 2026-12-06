package server

import (
	"encoding/json"
	"sync"
	"time"
)

const (
	streamUpdateInterval    = 30 * time.Millisecond
	minStreamUpdateInterval = 16 * time.Millisecond
	maxStreamUpdateInterval = 250 * time.Millisecond
)

func streamUpdateIntervalFromEnv() time.Duration {
	ms := readLLMEnvIntWithDefault("ADMX_STREAM_UPDATE_INTERVAL_MS", int64(maxStreamUpdateInterval/time.Millisecond), int64(streamUpdateInterval/time.Millisecond))
	if ms < int64(minStreamUpdateInterval/time.Millisecond) {
		ms = int64(minStreamUpdateInterval / time.Millisecond)
	}
	return time.Duration(ms) * time.Millisecond
}

// streamUpdates 合并一个 step 的消息更新；首片立即发布，后续保留最新快照。
// Update 由流回调串行调用并冻结可变值；只在冲刷时编码累计消息。
type streamUpdates struct {
	mu       sync.Mutex
	broker   *Broker
	interval time.Duration
	pending  *Message
	timer    *time.Timer
	last     time.Time
	closed   bool
}

func newStreamUpdates(broker *Broker) *streamUpdates {
	return newStreamUpdatesWithInterval(broker, streamUpdateIntervalFromEnv())
}

func newStreamUpdatesWithInterval(broker *Broker, interval time.Duration) *streamUpdates {
	if interval <= 0 {
		interval = streamUpdateInterval
	}
	return &streamUpdates{broker: broker, interval: interval}
}

func (u *streamUpdates) Update(msg Message) {
	if msg.Parts != nil {
		parts := make([]Part, len(msg.Parts))
		for i, part := range msg.Parts {
			data, err := freezeStreamValue(part.Data, 0)
			if err != nil {
				return
			}
			parts[i] = Part{Type: part.Type, Data: data.(map[string]any)}
		}
		msg.Parts = parts
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return
	}
	u.pending = &msg
	if u.timer != nil {
		return
	}
	wait := time.Until(u.last.Add(u.interval))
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
	// Broker 同步编码不可变副本；发布仍在锁内完成，Close 等待后才允许终态。
	u.broker.Publish("message", "updated", *u.pending)
	u.pending = nil
	u.last = time.Now()
}

// freezeStreamValue 只共享不可变标量，递归复制 JSON 容器。
// 其它类型（含自定义 Marshaler、指针和类型化 map/slice）在调用线程编码，
// 避免定时器读取其内部可变值；超过深度上限也交给 JSON 编码器检测循环引用。
func freezeStreamValue(value any, depth int) (any, error) {
	if depth < 64 {
		switch v := value.(type) {
		case nil, bool, string, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			return value, nil
		case map[string]any:
			if v == nil {
				return v, nil
			}
			clone := make(map[string]any, len(v))
			for key, item := range v {
				frozen, err := freezeStreamValue(item, depth+1)
				if err != nil {
					return nil, err
				}
				clone[key] = frozen
			}
			return clone, nil
		case []any:
			if v == nil {
				return v, nil
			}
			clone := make([]any, len(v))
			for i, item := range v {
				frozen, err := freezeStreamValue(item, depth+1)
				if err != nil {
					return nil, err
				}
				clone[i] = frozen
			}
			return clone, nil
		}
	}
	raw, err := json.Marshal(value)
	return json.RawMessage(raw), err
}
