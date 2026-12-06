package server

import (
	"encoding/json"
	"math"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"
)

func streamTestReceive(t *testing.T, events <-chan Envelope, timeout time.Duration) Envelope {
	t.Helper()
	select {
	case env, ok := <-events:
		if !ok {
			t.Fatal("事件通道提前关闭")
		}
		return env
	case <-time.After(timeout):
		t.Fatal("等待流事件超时")
		return Envelope{}
	}
}

func streamTestMessage(t *testing.T, env Envelope) Message {
	t.Helper()
	raw, ok := env.Payload.Payload.(json.RawMessage)
	if !ok {
		t.Fatalf("事件载荷未冻结为 json.RawMessage: %T", env.Payload.Payload)
	}
	var msg Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("解析消息快照: %v", err)
	}
	return msg
}

func TestStreamUpdateIntervalEnvironmentAndBounds(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", streamUpdateInterval},
		{"16", 16 * time.Millisecond},
		{"30", 30 * time.Millisecond},
		{"250", 250 * time.Millisecond},
		{"1", minStreamUpdateInterval},
		{"251", streamUpdateInterval},
		{"invalid", streamUpdateInterval},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("ADMX_STREAM_UPDATE_INTERVAL_MS", tc.value)
			if got := streamUpdateIntervalFromEnv(); got != tc.want {
				t.Fatalf("interval = %s, want %s", got, tc.want)
			}
		})
	}
	updates := newStreamUpdatesWithInterval(NewBroker(), 42*time.Millisecond)
	defer updates.Close()
	if updates.interval != 42*time.Millisecond {
		t.Fatalf("explicit interval = %s", updates.interval)
	}
}

func TestStreamUpdatesFirstAndTrailingWhilePaused(t *testing.T) {
	for _, tc := range []struct {
		partType, field string
	}{
		{partType: "text", field: "text"},
		{partType: "reasoning", field: "thinking"},
	} {
		t.Run(tc.partType, func(t *testing.T) {
			broker := NewBroker()
			defer broker.CloseAll()
			events := broker.Attach("stream")
			updates := newStreamUpdates(broker)
			defer updates.Close()
			msg := Message{ID: "message", Parts: []Part{{Type: tc.partType, Data: map[string]any{tc.field: "首片"}}}}
			updates.Update(msg)
			select {
			case env := <-events:
				if got := streamTestMessage(t, env).Parts[0].Data[tc.field]; got != "首片" {
					t.Fatalf("首片内容 = %v", got)
				}
			default:
				t.Fatal("首个可见片段没有立即发布")
			}

			msg.Parts[0].Data[tc.field] = "首片与尾片"
			updates.Update(msg)
			// 模拟模型暂停且调用线程继续修改原对象，定时器只能读取已冻结快照。
			msg.Parts[0].Data[tc.field] = "尚未提交的修改"
			env := streamTestReceive(t, events, 400*time.Millisecond)
			if got := streamTestMessage(t, env).Parts[0].Data[tc.field]; got != "首片与尾片" {
				t.Fatalf("尾片快照 = %v", got)
			}
		})
	}
}

func TestStreamUpdatesCloseFlushesBeforeTerminalAndStops(t *testing.T) {
	broker := NewBroker()
	defer broker.CloseAll()
	events := broker.Attach("stream")
	updates := newStreamUpdates(broker)
	defer updates.Close()
	msg := Message{ID: "message", Parts: []Part{{Type: "text", Data: map[string]any{"text": "首片"}}}}
	updates.Update(msg)
	_ = streamTestReceive(t, events, time.Second)
	msg.Parts[0].Data["text"] = "首片与尾片"
	updates.Update(msg)
	updates.Close()
	updates.Close()
	msg.Parts = append(msg.Parts, Part{Type: "finish", Data: map[string]any{"reason": "stop"}})
	broker.Publish("message", "updated", msg)
	updates.Update(msg)

	tail := streamTestMessage(t, streamTestReceive(t, events, time.Second))
	if len(tail.Parts) != 1 || tail.Parts[0].Text() != "首片与尾片" {
		t.Fatalf("Close 未在终态前冲刷尾片: %+v", tail.Parts)
	}
	terminal := streamTestMessage(t, streamTestReceive(t, events, time.Second))
	if len(terminal.Parts) != 2 || terminal.Parts[1].Type != "finish" {
		t.Fatalf("终态消息异常: %+v", terminal.Parts)
	}
	select {
	case env := <-events:
		t.Fatalf("Close 后发布了旧更新: %+v", env)
	case <-time.After(2 * streamUpdateInterval):
	}
}

type streamTestMarshaler func() ([]byte, error)

func (f streamTestMarshaler) MarshalJSON() ([]byte, error) { return f() }

func streamTestAwaitSignal(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("等待流更新同步点超时")
	}
}

func TestStreamUpdatesImmutableNestedSnapshotWhileCallerMutates(t *testing.T) {
	broker := NewBroker()
	defer broker.CloseAll()
	events := broker.Attach("stream")
	updates := newStreamUpdates(broker)
	defer updates.Close()
	updates.Update(Message{ID: "first"})
	_ = streamTestReceive(t, events, time.Second)

	nested := map[string]any{"value": "frozen"}
	items := []any{nested, []any{"frozen"}}
	bytes := []byte("frozen")
	raw := json.RawMessage(`{"value":"frozen"}`)
	strings := []string{"frozen"}
	typedMap := map[string][]string{"values": {"frozen"}}
	pointer := &struct {
		Values []string `json:"values"`
	}{Values: []string{"frozen"}}
	deepLeaf := map[string]any{"value": "frozen"}
	deep := deepLeaf
	for range 70 {
		deep = map[string]any{"child": deep}
	}
	data := map[string]any{
		"text": "frozen", "nested": items, "bytes": bytes, "raw": raw,
		"strings": strings, "typed_map": typedMap, "pointer": pointer, "deep": deep,
		"custom":  streamTestMarshaler(func() ([]byte, error) { return json.Marshal(strings) }),
		"nil_map": map[string]any(nil), "nil_slice": []any(nil),
		"empty_map": map[string]any{}, "empty_slice": []any{},
		"number": json.Number("1.25"), "float": 1.25,
	}
	parts := make([]Part, 1, 2)
	parts[0] = Part{Type: "tool_call", Data: data}
	msg := Message{ID: "snapshot", Parts: parts}
	wantRaw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var want Message
	if err := json.Unmarshal(wantRaw, &want); err != nil {
		t.Fatal(err)
	}
	updates.Update(msg)
	msg.ID = "unsubmitted"
	msg.Parts = append(msg.Parts, Part{Type: "finish"})

	// 流回调返回后持续修改全部原容器，让 timer 编码与这些写入真正重叠。
	done, stopped := make(chan struct{}), make(chan struct{})
	stop := sync.OnceFunc(func() { close(done); <-stopped })
	defer stop()
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			default:
				parts[0].Type = "unsubmitted"
				data["text"] = "unsubmitted"
				nested["value"] = "unsubmitted"
				items[1].([]any)[0] = "unsubmitted"
				bytes[0] = 'X'
				copy(raw, `{"value":"mutate"}`)
				strings[0] = "unsubmitted"
				typedMap["values"][0] = "unsubmitted"
				pointer.Values[0] = "unsubmitted"
				deepLeaf["value"] = "unsubmitted"
				runtime.Gosched()
			}
		}
	}()
	got := streamTestMessage(t, streamTestReceive(t, events, 400*time.Millisecond))
	updates.Close()
	stop()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("嵌套快照被调用方修改: got=%+v want=%+v", got, want)
	}
}

func TestStreamUpdatesPreservesNilAndEmptyParts(t *testing.T) {
	for _, parts := range [][]Part{nil, {}, {{Type: "text", Data: nil}}, {{Type: "text", Data: map[string]any{}}}} {
		broker := NewBroker()
		events := broker.Attach("stream")
		updates := newStreamUpdates(broker)
		msg := Message{ID: "message", Parts: parts}
		updates.Update(msg)
		updates.Close()
		got := streamTestMessage(t, streamTestReceive(t, events, time.Second))
		broker.CloseAll()
		if !reflect.DeepEqual(got, msg) {
			t.Fatalf("nil/空容器 JSON 契约改变: got=%#v want=%#v", got.Parts, msg.Parts)
		}
	}
}

func TestStreamUpdatesInvalidSnapshotKeepsPending(t *testing.T) {
	cycleMap := map[string]any{}
	cycleMap["self"] = cycleMap
	cycleSlice := make([]any, 1)
	cycleSlice[0] = cycleSlice
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"NaN", math.NaN()},
		{"Inf", math.Inf(1)},
		{"invalid_raw", json.RawMessage(`{"invalid"`)},
		{"invalid_number", json.Number("invalid")},
		{"channel", make(chan int)},
		{"cycle_map", cycleMap},
		{"cycle_slice", cycleSlice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := NewBroker()
			defer broker.CloseAll()
			events := broker.Attach("stream")
			updates := newStreamUpdates(broker)
			defer updates.Close()
			updates.Update(Message{ID: "first"})
			_ = streamTestReceive(t, events, time.Second)
			msg := Message{ID: "message", Parts: []Part{{Type: "text", Data: map[string]any{"text": "valid tail"}}}}
			updates.Update(msg)
			msg.Parts[0].Data = map[string]any{"invalid": tc.value}
			updates.Update(msg)
			updates.Close()
			got := streamTestMessage(t, streamTestReceive(t, events, time.Second))
			if len(got.Parts) != 1 || got.Parts[0].Text() != "valid tail" {
				t.Fatalf("非法快照覆盖了有效尾片: %+v", got)
			}
		})
	}
}

func TestStreamUpdatesCloseWaitsForTimerPublication(t *testing.T) {
	broker := NewBroker()
	defer broker.CloseAll()
	events := broker.Attach("stream")
	updates := newStreamUpdates(broker)
	defer updates.Close()
	msg := Message{ID: "message", Parts: []Part{{Type: "text", Data: map[string]any{"text": "first"}}}}
	updates.Update(msg)
	_ = streamTestReceive(t, events, time.Second)
	msg.Parts[0].Data["text"] = "tail"
	updates.Update(msg)

	// 阻塞 Broker 发布，等待真实 timer 持有合并器锁后再调用 Close。
	broker.mu.Lock()
	unlock := sync.OnceFunc(broker.mu.Unlock)
	defer unlock()
	deadline := time.Now().Add(time.Second)
	for updates.mu.TryLock() {
		updates.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("定时冲刷未开始")
		}
		runtime.Gosched()
	}
	started, closed, published := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		close(started)
		updates.Close()
		close(closed)
		broker.Publish("run_complete", "", RunComplete{MessageID: msg.ID})
		close(published)
	}()
	streamTestAwaitSignal(t, started)
	select {
	case <-closed:
		t.Fatal("Close 没有等待已开始的定时发布")
	case <-time.After(10 * time.Millisecond):
	}
	unlock()
	streamTestAwaitSignal(t, published)
	tail := streamTestMessage(t, streamTestReceive(t, events, time.Second))
	if len(tail.Parts) != 1 || tail.Parts[0].Text() != "tail" {
		t.Fatalf("定时尾片异常: %+v", tail)
	}
	if env := streamTestReceive(t, events, time.Second); env.Type != "run_complete" {
		t.Fatalf("终态没有排在定时尾片之后: %+v", env)
	}
	select {
	case env := <-events:
		t.Fatalf("终态后出现旧定时更新: %+v", env)
	case <-time.After(2 * streamUpdateInterval):
	}
}

func TestStreamUpdatesInFlightSnapshotCannotPublishAfterClose(t *testing.T) {
	broker := NewBroker()
	defer broker.CloseAll()
	events := broker.Attach("stream")
	updates := newStreamUpdates(broker)
	defer updates.Close()
	updates.Update(Message{ID: "first"})
	_ = streamTestReceive(t, events, time.Second)
	msg := Message{ID: "message", Parts: []Part{{Type: "text", Data: map[string]any{"text": "tail"}}}}
	updates.Update(msg)

	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	msg.Parts[0].Data = map[string]any{"custom": streamTestMarshaler(func() ([]byte, error) {
		close(entered)
		<-release
		return []byte(`"in-flight"`), nil
	})}
	go func() {
		defer close(done)
		updates.Update(msg)
	}()
	streamTestAwaitSignal(t, entered)
	updates.Close()
	broker.Publish("run_complete", "", RunComplete{MessageID: msg.ID})
	unblock()
	streamTestAwaitSignal(t, done)
	tail := streamTestMessage(t, streamTestReceive(t, events, time.Second))
	if len(tail.Parts) != 1 || tail.Parts[0].Text() != "tail" {
		t.Fatalf("Close 未同步冲刷先前尾片: %+v", tail)
	}
	if env := streamTestReceive(t, events, time.Second); env.Type != "run_complete" {
		t.Fatalf("终态顺序异常: %+v", env)
	}
	select {
	case env := <-events:
		t.Fatalf("进行中的 Update 在终态后发布了旧快照: %+v", env)
	case <-time.After(2 * streamUpdateInterval):
	}
}
