package server

import (
	"encoding/json"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBrokerPublishSnapshotsMutablePayload(t *testing.T) {
	broker := NewBroker()
	defer broker.CloseAll()
	events := broker.Attach("snapshot")
	parts := make([]Part, 1, 2)
	parts[0] = Part{Type: "tool_call", Data: map[string]any{
		"input": "原参数", "finished": false,
		"nested": map[string]any{"value": "原嵌套值"},
	}}
	msg := Message{ID: "message", Parts: parts}
	broker.Publish("message", "updated", msg)
	msg.Parts[0].Data["input"] = "新参数"
	msg.Parts[0].Data["finished"] = true
	msg.Parts[0].Data["nested"].(map[string]any)["value"] = "新嵌套值"
	msg.Parts = append(msg.Parts, Part{Type: "finish"})

	env := streamTestReceive(t, events, time.Second)
	got := streamTestMessage(t, env)
	if len(got.Parts) != 1 || got.Parts[0].Data["input"] != "原参数" || got.Parts[0].Data["finished"] != false ||
		got.Parts[0].Data["nested"].(map[string]any)["value"] != "原嵌套值" {
		t.Fatalf("排队事件被调用方后续修改: %+v", got.Parts)
	}
	wire, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Type    string `json:"type"`
		Payload struct {
			Type    string  `json:"type"`
			Payload Message `json:"payload"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(wire, &decoded); err != nil || decoded.Type != "message" ||
		decoded.Payload.Type != "updated" || decoded.Payload.Payload.ID != msg.ID {
		t.Fatalf("Envelope JSON 契约变化: %s, err=%v", wire, err)
	}

	raw := json.RawMessage(`{"value":"before"}`)
	broker.Publish("raw", "updated", raw)
	copy(raw, `{"value":"after!"}`)
	queued := streamTestReceive(t, events, time.Second).Payload.Payload.(json.RawMessage)
	if string(queued) != `{"value":"before"}` {
		t.Fatalf("RawMessage 入队未复制: %s", queued)
	}
}

func streamTestSequence(t *testing.T, env Envelope) int {
	t.Helper()
	raw, ok := env.Payload.Payload.(json.RawMessage)
	if !ok {
		t.Fatalf("序号载荷类型 = %T", env.Payload.Payload)
	}
	var seq int
	if err := json.Unmarshal(raw, &seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

func TestBrokerOverflowClosesInOrderAndPreservesReplacement(t *testing.T) {
	broker := NewBroker()
	defer broker.CloseAll()
	old := broker.Attach("slow")
	fast := broker.Attach("fast")
	for seq := 0; seq <= cap(old); seq++ {
		broker.Publish("sequence", "updated", seq)
		if got := streamTestSequence(t, streamTestReceive(t, fast, time.Second)); got != seq {
			t.Fatalf("快订阅事件 = %d，期望 %d", got, seq)
		}
	}
	if broker.Attached("slow") || broker.Count() != 1 {
		t.Fatal("满队列订阅未立即摘除，或影响了快订阅")
	}
	current := broker.Attach("slow")
	broker.Detach("slow", old)
	if !broker.Attached("slow") {
		t.Fatal("旧流 Detach 摘除了重连后的订阅")
	}
	broker.Publish("sequence", "updated", 999)
	for _, ch := range []chan Envelope{current, fast} {
		if got := streamTestSequence(t, streamTestReceive(t, ch, time.Second)); got != 999 {
			t.Fatalf("重连后的事件 = %d", got)
		}
	}
	for seq := 0; seq < cap(old); seq++ {
		if got := streamTestSequence(t, streamTestReceive(t, old, time.Second)); got != seq {
			t.Fatalf("慢订阅前缀乱序: got=%d want=%d", got, seq)
		}
	}
	select {
	case env, ok := <-old:
		if ok {
			t.Fatalf("满队列后的旧订阅仍收到事件: %+v", env)
		}
	default:
		t.Fatal("慢订阅没有在有序前缀后 EOF")
	}
	broker.Detach("slow", current)
	broker.Detach("slow", current)
	if broker.Attached("slow") {
		t.Fatal("当前流 Detach 未生效")
	}
}

func TestBrokerConcurrentPublishAttachDetachKeepsOrder(t *testing.T) {
	broker := NewBroker()
	defer broker.CloseAll()
	var channels []chan Envelope
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for seq := 0; seq < 512; seq++ {
			broker.Publish("sequence", "updated", seq)
			runtime.Gosched()
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		var old chan Envelope
		for i := 0; i < 128; i++ {
			current := broker.Attach("client")
			channels = append(channels, current)
			broker.Detach("client", old)
			if i%3 == 0 {
				broker.Detach("client", current)
			}
			old = current
			runtime.Gosched()
		}
	}()
	close(start)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("并发广播与重挂接超时")
	}
	broker.CloseAll()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for _, ch := range channels {
		previous := -1
	drain:
		for {
			select {
			case env, ok := <-ch:
				if !ok {
					break drain
				}
				seq := streamTestSequence(t, env)
				if previous >= 0 && seq != previous+1 {
					t.Fatalf("单订阅事件乱序或中间丢失: previous=%d current=%d", previous, seq)
				}
				previous = seq
			case <-deadline.C:
				t.Fatal("并发重挂接后存在未关闭的旧订阅")
			}
		}
	}
}

var benchmarkSSEEnvelope []byte

func BenchmarkBrokerSSEFanoutEncoding(b *testing.B) {
	payload := Message{
		ID: "benchmark-message",
		Parts: []Part{{Type: "text", Data: map[string]any{
			"text": strings.Repeat("streaming message payload ", 512),
		}}},
	}
	for _, subscribers := range []int{0, 1, 8, 32} {
		b.Run(strconv.Itoa(subscribers), func(b *testing.B) {
			broker := NewBroker()
			defer broker.CloseAll()
			channels := make([]chan Envelope, subscribers)
			for i := range channels {
				channels[i] = broker.Attach(strconv.Itoa(i))
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(payload.Parts[0].Data["text"].(string))))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				broker.Publish("message", "updated", payload)
				for _, ch := range channels {
					env := <-ch
					wire, err := env.jsonBytes()
					if err != nil {
						b.Fatal(err)
					}
					benchmarkSSEEnvelope = wire
				}
			}
		})
	}
}

func TestBrokerPreencodesSSEEnvelopeOnce(t *testing.T) {
	broker := NewBroker()
	defer broker.CloseAll()
	first := broker.Attach("first")
	second := broker.Attach("second")
	broker.Publish("message", "updated", Message{ID: "cached-wire"})
	left := streamTestReceive(t, first, time.Second)
	right := streamTestReceive(t, second, time.Second)
	leftWire, err := left.jsonBytes()
	if err != nil {
		t.Fatal(err)
	}
	rightWire, err := right.jsonBytes()
	if err != nil {
		t.Fatal(err)
	}
	if len(leftWire) == 0 || string(leftWire) != string(rightWire) || &leftWire[0] != &rightWire[0] {
		t.Fatalf("订阅者没有收到共享的预编码 envelope: left=%q right=%q", leftWire, rightWire)
	}
}

func TestBrokerPublishWithoutSubscribers(t *testing.T) {
	broker := NewBroker()
	broker.Publish("message", "updated", Message{ID: "no-subscriber"})
	if broker.Count() != 0 {
		t.Fatalf("无订阅者 Broker count = %d", broker.Count())
	}
}
