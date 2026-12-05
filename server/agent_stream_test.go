package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func agentStreamChunk(w http.ResponseWriter, payload string) {
	_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
	w.(http.Flusher).Flush()
}

func agentStreamWait(r *http.Request, gate <-chan struct{}) bool {
	select {
	case <-gate:
		return true
	case <-r.Context().Done():
		return false
	}
}

// 使用隔离配置、临时工作区和真实 runTurn；标题/归档改写请求不消耗主流脚本。
func newAgentStreamFixture(t *testing.T, mainStream http.HandlerFunc) (*workspace, Session, <-chan Envelope, context.CancelFunc, <-chan struct{}) {
	t.Helper()
	return newAgentStreamFixtureWithPrompt(t, "流式测试", mainStream)
}

func newAgentStreamFixtureWithPrompt(t *testing.T, prompt string, mainStream http.HandlerFunc) (*workspace, Session, <-chan Envelope, context.CancelFunc, <-chan struct{}) {
	t.Helper()
	s, workdir, _, _, closeServer := newTestServer(t)
	t.Cleanup(closeServer)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools []json.RawMessage `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("解析假模型请求: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if len(req.Tools) == 0 {
			agentStreamChunk(w, "[DONE]")
			return
		}
		mainStream(w, r)
	}))
	t.Cleanup(fake.Close)

	dataDir := os.Getenv("ADMAGENT_DATA_DIR")
	if dataDir == "" {
		t.Fatal("缺少测试隔离目录")
	}
	configPath := filepath.Join(dataDir, "admAgent.json")
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["providers"].(map[string]any)["fake"].(map[string]any)["base_url"] = fake.URL + "/v1"
	// 显式覆盖全局上下文/技能路径，避免读取宿主用户目录里的配置或提示词。
	isolated := filepath.Join(t.TempDir(), "unused")
	cfg["options"] = map[string]any{
		"context_paths": []string{isolated}, "global_context_paths": []string{isolated}, "skills_paths": []string{isolated},
	}
	raw, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	ws := newStageWorkspace(t, s, workdir)
	sess, err := ws.store.CreateSession("", "stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	events := ws.broker.Attach("stream-test")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("等待 agent 流收尾超时")
		}
	})
	go func() {
		defer close(done)
		ws.agent.runTurn(ctx, AgentMessage{SessionID: sess.ID, RunID: "stream-test", Prompt: prompt})
	}()
	return ws, sess, events, cancel, done
}

func agentStreamAwaitMessage(t *testing.T, events <-chan Envelope, match func(Message) bool) Message {
	t.Helper()
	timer := time.NewTimer(400 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case env, ok := <-events:
			if !ok {
				t.Fatal("等待可见消息时订阅已关闭")
			}
			if env.Type == "message" && env.Payload.Type == "updated" {
				if msg := streamTestMessage(t, env); match(msg) {
					return msg
				}
			}
			if env.Type == "run_complete" {
				t.Fatal("模型暂停时 agent 提前结束")
			}
		case <-timer.C:
			t.Fatal("模型暂停时未在 400ms 内看到流更新")
			return Message{}
		}
	}
}

func agentStreamCollectComplete(t *testing.T, events <-chan Envelope) ([]Message, RunComplete) {
	t.Helper()
	var updates []Message
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case env, ok := <-events:
			if !ok {
				t.Fatal("run_complete 之前订阅关闭")
			}
			if env.Type == "message" && env.Payload.Type == "updated" {
				updates = append(updates, streamTestMessage(t, env))
			}
			if env.Type == "run_complete" {
				var rc RunComplete
				if err := json.Unmarshal(env.Payload.Payload.(json.RawMessage), &rc); err != nil {
					t.Fatal(err)
				}
				return updates, rc
			}
		case <-timer.C:
			t.Fatal("等待 run_complete 超时")
			return nil, RunComplete{}
		}
	}
}

func agentStreamAwaitSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("等待假模型/agent 同步点超时")
	}
}

func agentStreamAssertNoLateMessages(t *testing.T, events <-chan Envelope) {
	t.Helper()
	timer := time.NewTimer(2 * streamUpdateInterval)
	defer timer.Stop()
	for {
		select {
		case env, ok := <-events:
			if !ok {
				return
			}
			if env.Type == "message" {
				t.Fatalf("run_complete 后出现旧消息更新: %+v", env)
			}
		case <-timer.C:
			return
		}
	}
}

func TestAgentStreamUpdatesVisibleWhileModelPaused(t *testing.T) {
	for _, tc := range []struct {
		deltaField, partType, partField string
	}{
		{deltaField: "content", partType: "text", partField: "text"},
		{deltaField: "reasoning_content", partType: "reasoning", partField: "thinking"},
	} {
		t.Run(tc.partType, func(t *testing.T) {
			firstSent, tailSent := make(chan struct{}), make(chan struct{})
			next, hold := make(chan struct{}), make(chan struct{})
			_, _, events, cancel, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
				agentStreamChunk(w, mustJSON(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{tc.deltaField: "首片"}}}}))
				close(firstSent)
				if !agentStreamWait(r, next) {
					return
				}
				agentStreamChunk(w, mustJSON(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{tc.deltaField: "尾片"}}}}))
				close(tailSent)
				agentStreamWait(r, hold)
			})
			agentStreamAwaitSignal(t, firstSent)
			first := agentStreamAwaitMessage(t, events, func(msg Message) bool {
				return len(msg.Parts) == 1 && msg.Parts[0].Type == tc.partType && msg.Parts[0].Data[tc.partField] == "首片"
			})
			close(next)
			agentStreamAwaitSignal(t, tailSent)
			agentStreamAwaitMessage(t, events, func(msg Message) bool {
				return msg.ID == first.ID && len(msg.Parts) == 1 && msg.Parts[0].Data[tc.partField] == "首片尾片"
			})
			cancel()
			_, rc := agentStreamCollectComplete(t, events)
			if !rc.Cancelled || rc.MessageID != first.ID {
				t.Fatalf("取消终态异常: %+v", rc)
			}
			agentStreamAwaitSignal(t, done)
			agentStreamAssertNoLateMessages(t, events)
		})
	}
}

func TestAgentToolArgumentsAndFragmentedIDsBeforeStreamEnds(t *testing.T) {
	firstSent, tailSent := make(chan struct{}), make(chan struct{})
	next, finish := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	ws, sess, events, _, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) > 1 {
			agentStreamChunk(w, `{"choices":[{"delta":{"content":"完成"}}]}`)
			agentStreamChunk(w, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
			agentStreamChunk(w, "[DONE]")
			return
		}
		agentStreamChunk(w, `{"choices":[{"delta":{"tool_calls":[{"index":7,"function":{"name":"to","arguments":"{\"todos\":[{\"content\":\"first\""}}]}}]}`)
		close(firstSent)
		if !agentStreamWait(r, next) {
			return
		}
		agentStreamChunk(w, `{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_","function":{"name":"todos","arguments":"{\"todos\":[{\"content\":\"second\""}},{"index":7,"id":"late_provider_id","function":{"name":"dos","arguments":",\"status\":\"completed\"}]}"}}]}}]}`)
		close(tailSent)
		if !agentStreamWait(r, finish) {
			return
		}
		agentStreamChunk(w, `{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"second","function":{"arguments":",\"status\":\"completed\"}]}"}}]}}]}`)
		agentStreamChunk(w, `{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
		agentStreamChunk(w, "[DONE]")
	})
	agentStreamAwaitSignal(t, firstSent)
	first := agentStreamAwaitMessage(t, events, func(msg Message) bool {
		return len(msg.Parts) == 1 && msg.Parts[0].Type == "tool_call"
	})
	id, _ := first.Parts[0].Data["id"].(string)
	if id == "" || first.Parts[0].Data["finished"] != false || first.Parts[0].Data["input"] != `{"todos":[{"content":"first"` {
		t.Fatalf("工具首片不可见或缺少稳定 ID: %+v", first.Parts)
	}
	close(next)
	agentStreamAwaitSignal(t, tailSent)
	preview := agentStreamAwaitMessage(t, events, func(msg Message) bool {
		return msg.ID == first.ID && len(msg.Parts) == 2 && msg.Parts[0].Data["name"] == "todos"
	})
	if preview.Parts[0].Data["id"] != id || preview.Parts[1].Data["id"] != "call_" ||
		preview.Parts[0].Data["finished"] != false || preview.Parts[1].Data["finished"] != false {
		t.Fatalf("参数续片改变了调用 ID/顺序/完成状态: %+v", preview.Parts)
	}
	close(finish)
	updates, rc := agentStreamCollectComplete(t, events)
	if rc.Error != "" || rc.Cancelled || rc.Text != "完成" {
		t.Fatalf("工具轮终态异常: %+v", rc)
	}
	agentStreamAwaitSignal(t, done)
	var final Message
	for _, msg := range updates {
		if msg.ID == first.ID {
			final = msg
		}
	}
	if len(final.Parts) != 3 || final.Parts[0].Type != "tool_call" || final.Parts[1].Type != "tool_call" || final.Parts[2].Type != "finish" {
		t.Fatalf("定型时重复追加或重排工具 part: %+v", final.Parts)
	}
	for i, expected := range []struct{ id, input string }{
		{id: "late_provider_id", input: `{"todos":[{"content":"first","status":"completed"}]}`},
		{id: "call_second", input: `{"todos":[{"content":"second","status":"completed"}]}`},
	} {
		part := final.Parts[i]
		if part.Data["id"] != expected.id || part.Data["input"] != expected.input || part.Data["finished"] != true {
			t.Fatalf("工具定型参数异常: %+v", part)
		}
	}
	stored, err := ws.store.GetSession(sess.ID)
	if err != nil || len(stored.Todos) != 1 || stored.Todos[0].Content != "second" || stored.Todos[0].Status != "completed" {
		t.Fatalf("实际工具参数/执行顺序改变: todos=%+v err=%v", stored.Todos, err)
	}
	messages, err := ws.store.ListMessages(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	var resultIDs []string
	for _, msg := range messages {
		if msg.Role == "tool" {
			if len(msg.Parts) == 0 || msg.Parts[0].Data["is_error"] != false {
				t.Fatalf("工具实际执行失败: %+v", msg.Parts)
			}
			resultIDs = append(resultIDs, msg.Parts[0].Data["tool_call_id"].(string))
		}
	}
	if len(resultIDs) != 2 || resultIDs[0] != "late_provider_id" || resultIDs[1] != "call_second" {
		t.Fatalf("工具执行结果关联/顺序异常: %v", resultIDs)
	}
	agentStreamAssertNoLateMessages(t, events)
}

func TestAgentStreamFlushesBeforeErrorOrCancellation(t *testing.T) {
	for _, mode := range []string{"error", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			firstSent, tailSent := make(chan struct{}), make(chan struct{})
			next, finish := make(chan struct{}), make(chan struct{})
			_, _, events, cancel, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
				agentStreamChunk(w, `{"choices":[{"delta":{"content":"首片"}}]}`)
				close(firstSent)
				if !agentStreamWait(r, next) {
					return
				}
				agentStreamChunk(w, `{"choices":[{"delta":{"content":"尾片"}}]}`)
				close(tailSent)
				if agentStreamWait(r, finish) {
					agentStreamChunk(w, `{"error":{"message":"forced_stream_failure"}}`)
				}
			})
			agentStreamAwaitSignal(t, firstSent)
			first := agentStreamAwaitMessage(t, events, func(msg Message) bool {
				return len(msg.Parts) == 1 && msg.Parts[0].Text() == "首片"
			})
			close(next)
			agentStreamAwaitSignal(t, tailSent)
			var beforeCancel []Message
			if mode == "cancel" {
				// 等待客户端确认模型尾片已被消费，避免把未读网络数据当成合并器丢片。
				beforeCancel = append(beforeCancel, agentStreamAwaitMessage(t, events, func(msg Message) bool {
					return msg.ID == first.ID && len(msg.Parts) == 1 && msg.Parts[0].Text() == "首片尾片"
				}))
				cancel()
			} else {
				close(finish)
			}
			updates, rc := agentStreamCollectComplete(t, events)
			updates = append(beforeCancel, updates...)
			if (mode == "cancel" && !rc.Cancelled) || (mode == "error" && !strings.Contains(rc.Error, "forced_stream_failure")) {
				t.Fatalf("错误/取消终态异常: %+v", rc)
			}
			seenTail, seenFinish := false, false
			for _, msg := range updates {
				if msg.ID != first.ID {
					continue
				}
				if seenFinish {
					t.Fatal("finish 后出现旧消息更新")
				}
				if len(msg.Parts) == 1 && msg.Parts[0].Text() == "首片尾片" {
					seenTail = true
				}
				if len(msg.Parts) > 1 && msg.Parts[len(msg.Parts)-1].Type == "finish" {
					seenFinish = true
				}
			}
			if !seenTail || !seenFinish {
				t.Fatalf("终态前未冲刷尾片: tail=%v finish=%v updates=%+v", seenTail, seenFinish, updates)
			}
			agentStreamAwaitSignal(t, done)
			agentStreamAssertNoLateMessages(t, events)
		})
	}
}
