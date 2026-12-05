package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// sseWriteTimeout 与真实 server 一致：每条事件的写/Flush 30s deadline。
const sseWriteTimeout = 30 * time.Second

// Broker 是工作区事件总线：SSE 订阅者（挂载客户端）+ 事件广播。
type Broker struct {
	mu   sync.Mutex
	subs map[string]chan Envelope // client_id -> 事件通道
	next int
}

// NewBroker 建立事件总线。
func NewBroker() *Broker {
	return &Broker{subs: map[string]chan Envelope{}}
}

// Attach 挂载一个客户端（SSE 连接建立时调用）。返回事件通道。
// 已存在同 id 的挂载时关闭旧通道（重连语义：新连接取代旧连接）。
func (b *Broker) Attach(clientID string) chan Envelope {
	ch := make(chan Envelope, 64)
	b.mu.Lock()
	defer b.mu.Unlock()
	if old, ok := b.subs[clientID]; ok {
		delete(b.subs, clientID)
		close(old)
	}
	b.subs[clientID] = ch
	return ch
}

// Detach 摘除客户端；指定 channel 时仅允许对应 SSE handler 摘除自己的挂载。
func (b *Broker) Detach(clientID string, expected ...chan Envelope) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch, ok := b.subs[clientID]
	if !ok || (len(expected) > 0 && ch != expected[0]) {
		return
	}
	delete(b.subs, clientID)
	close(ch)
}

// Attached 报告客户端是否挂载（有活跃 SSE 流）。
func (b *Broker) Attached(clientID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.subs[clientID]
	return ok
}

// Count 返回挂载客户端数。
func (b *Broker) Count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// CloseAll 强制摘除全部客户端（server 关闭 / 测试收尾用）。
func (b *Broker) CloseAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, ch := range b.subs {
		delete(b.subs, id)
		close(ch)
	}
}

// Publish 广播一个事件（送达所有挂载客户端；无订阅者时丢弃）。
func (b *Broker) Publish(evType, innerType string, payload any) {
	// payload 在入队前冻结；多个 SSE 订阅者共享惰性生成的 envelope 字节。
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	env := Envelope{
		Type:    evType,
		Payload: Payload{Type: innerType, Payload: json.RawMessage(raw)},
		wire:    &envelopeWire{},
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, ch := range b.subs {
		select {
		case ch <- env:
		default:
			// 队列已满时关闭订阅；消费者读完有序前缀后 EOF，桌面重连并拉快照。
			delete(b.subs, id)
			close(ch)
		}
	}
}

func (e Envelope) jsonBytes() ([]byte, error) {
	if e.wire == nil {
		return json.Marshal(e)
	}
	e.wire.once.Do(func() {
		e.wire.data, e.wire.err = json.Marshal(e)
	})
	return e.wire.data, e.wire.err
}

// ServeSSE 处理一个 SSE 长连接（GET /events）。写失败或连接断开即结束并摘除客户端。
func (b *Broker) ServeSSE(w http.ResponseWriter, r *http.Request, clientID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, `{"message":"streaming unsupported"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	ch := b.Attach(clientID)
	defer b.Detach(clientID, ch)

	// 立即发一个注释行，确保客户端尽快拿到 200 与流头
	if err := writeSSE(w, nil); err != nil {
		return
	}
	flusher.Flush()
	for {
		select {
		case env, ok := <-ch:
			if !ok {
				return
			}
			data, err := env.jsonBytes()
			if err != nil {
				continue
			}
			if err := writeSSE(w, data); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			// 客户端断开 / 请求取消：立即摘除，handler 返回
			return
		}
	}
}

// writeSSE 写一行 data: {...}\n\n（带 30s deadline）。
func writeSSE(w http.ResponseWriter, data []byte) error {
	if dl, ok := w.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = dl.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	}
	if data == nil {
		_, err := fmt.Fprintf(w, ": ping\n\n")
		return err
	}
	_, err := fmt.Fprintf(w, "data: %s\n\n", data)
	return err
}
