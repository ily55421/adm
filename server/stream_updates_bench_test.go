package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// 每个 op 是一段完整累计输出。输入字符串预先生成，避免把文本拼接成本算入 F4；
// 首片、可配置定时冲刷和 Close 尾片都走真实 Broker，保留其冻结/共享编码机制。
func BenchmarkStreamUpdatesLongOutput(b *testing.B) {
	for _, total := range []int{4 << 10, 32 << 10, 128 << 10} {
		for _, delta := range []int{1, 16, 1 << 10} {
			b.Run(fmt.Sprintf("total=%dK/delta=%dB", total>>10, delta), func(b *testing.B) {
				for _, variant := range []struct {
					name string
					new  func(*Broker) benchmarkStreamUpdater
				}{
					{"MarshalEachUpdate", func(broker *Broker) benchmarkStreamUpdater {
						return &benchmarkEagerStreamUpdates{broker: broker, interval: 60 * time.Millisecond}
					}},
					{"MarshalOnFlush", func(broker *Broker) benchmarkStreamUpdater {
						return newStreamUpdates(broker)
					}},
				} {
					b.Run(variant.name, func(b *testing.B) {
						text := strings.Repeat("x", total)
						b.ReportAllocs()
						b.SetBytes(int64(total))
						b.ResetTimer()
						for range b.N {
							broker := NewBroker()
							updates := variant.new(broker)
							msg := Message{ID: "message", SessionID: "session", Role: "assistant", Parts: []Part{{Type: "text", Data: map[string]any{}}}}
							for end := delta; end <= total; end += delta {
								msg.Parts[0].Data["text"] = text[:end]
								updates.Update(msg)
							}
							updates.Close()
						}
					})
				}
			})
		}
	}
}

// 将真实的字符串累加、一次订阅的共享 Envelope 编码与 SSE 写出也纳入计时。
// 使用内存输出端，排除网络和模型等待；固定 128K/16B，便于重复验证长流收益。
func BenchmarkStreamUpdatesLongOutputToSSE(b *testing.B) {
	for _, variant := range []struct {
		name string
		new  func(*Broker) benchmarkStreamUpdater
	}{
		{"MarshalEachUpdate", func(broker *Broker) benchmarkStreamUpdater {
			return &benchmarkEagerStreamUpdates{broker: broker, interval: 60 * time.Millisecond}
		}},
		{"MarshalOnFlush", func(broker *Broker) benchmarkStreamUpdater {
			return newStreamUpdates(broker)
		}},
		{"MarshalOnFlush16ms", func(broker *Broker) benchmarkStreamUpdater {
			return newStreamUpdatesWithInterval(broker, 16*time.Millisecond)
		}},
		{"MarshalOnFlush60ms", func(broker *Broker) benchmarkStreamUpdater {
			return newStreamUpdatesWithInterval(broker, 60*time.Millisecond)
		}},
	} {
		b.Run(variant.name, func(b *testing.B) {
			const total, delta = 128 << 10, 16
			text := strings.Repeat("x", total)
			want := []byte(text)
			frames := 0
			b.ReportAllocs()
			b.SetBytes(total)
			b.ResetTimer()
			for range b.N {
				broker := NewBroker()
				events := broker.Attach("stream")
				updates := variant.new(broker)
				msg := Message{ID: "message", Parts: []Part{{Type: "text", Data: map[string]any{"text": ""}}}}
				var lastWire []byte
				drain := func() {
					for {
						select {
						case env, ok := <-events:
							if !ok {
								b.Fatal("基准订阅被提前摘除")
							}
							wire, err := env.jsonBytes()
							if err != nil {
								b.Fatal(err)
							}
							if err := writeSSE(benchmarkStreamDiscardWriter{}, wire); err != nil {
								b.Fatal(err)
							}
							lastWire = wire
							frames++
						default:
							return
						}
					}
				}
				for end := delta; end <= total; end += delta {
					msg.Parts[0].Data["text"] = msg.Parts[0].Text() + text[end-delta:end]
					updates.Update(msg)
					drain()
				}
				updates.Close()
				drain()
				broker.CloseAll()
				if !bytes.Contains(lastWire, want) {
					b.Fatal("最终 SSE 帧缺少完整累计输出")
				}
			}
			b.ReportMetric(float64(frames)/float64(b.N), "frames/op")
		})
	}
}

type benchmarkStreamDiscardWriter struct{}

func (benchmarkStreamDiscardWriter) Header() http.Header { return nil }
func (benchmarkStreamDiscardWriter) WriteHeader(int)     {}
func (benchmarkStreamDiscardWriter) Write(data []byte) (int, error) {
	return len(data), nil
}

type benchmarkStreamUpdater interface {
	Update(Message)
	Close()
}

// 基线固定为 F4 之前的实现，不随生产优化改变，便于重复比较。
type benchmarkEagerStreamUpdates struct {
	mu       sync.Mutex
	broker   *Broker
	interval time.Duration
	pending  json.RawMessage
	timer    *time.Timer
	last     time.Time
	closed   bool
}

func (u *benchmarkEagerStreamUpdates) Update(msg Message) {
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

func (u *benchmarkEagerStreamUpdates) Close() {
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

func (u *benchmarkEagerStreamUpdates) flushLocked() {
	if u.pending == nil {
		return
	}
	u.broker.Publish("message", "updated", u.pending)
	u.pending = nil
	u.last = time.Now()
}
