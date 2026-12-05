package server

import (
	"encoding/json"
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
