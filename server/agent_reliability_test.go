package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentRetryHistoryAndContextIsolation(t *testing.T) {
	for _, success := range []bool{true, false} {
		t.Run(map[bool]string{true: "最终成功", false: "全部失败"}[success], func(t *testing.T) {
			t.Setenv("ADMX_LLM_STRICT_TERMINAL", "true")
			t.Setenv("ADMX_LLM_RETRY_RATE_LIMIT", "1")
			var calls atomic.Int32
			ws, session, events, _, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 || !success {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(429)
					return
				}
				agentStreamChunk(w, `{"choices":[{"delta":{"content":"成功结果"}}]}`)
				agentStreamChunk(w, "[DONE]")
			})
			_, rc := agentStreamCollectComplete(t, events)
			agentStreamAwaitSignal(t, done)
			if (rc.Error == "") != success || calls.Load() != 2 || rc.PersistError {
				t.Fatalf("重试终态错误: %+v 请求=%d", rc, calls.Load())
			}
			messages, err := ws.store.ListMessages(session.ID)
			if err != nil || len(messages) != 3 {
				t.Fatalf("审计记录数量: %d / %v", len(messages), err)
			}
			if !messageSuperseded(messages[1]) || messageSuperseded(messages[2]) || messages[2].ID != rc.MessageID {
				t.Fatalf("失败记录未隔离: %+v", messages)
			}
			failedMetrics := readModelMetrics(t, messages[1])
			if failedMetrics.StreamObservation == nil || failedMetrics.ErrorKind != ErrorKindRateLimit || failedMetrics.StreamOutcome != "failed" {
				t.Fatalf("失败尝试指标丢失: %+v", failedMetrics)
			}
			history, err := ws.workingMessages(session.ID)
			if err != nil || len(history) != 2 || history[1].ID != rc.MessageID {
				t.Fatalf("重试记录进入工作上下文: %+v / %v", history, err)
			}
			agentStreamAssertNoLateMessages(t, events)
		})
	}
}

func TestAgentRetryDisabledAfterToolExecution(t *testing.T) {
	t.Setenv("ADMX_LLM_STRICT_TERMINAL", "true")
	t.Setenv("ADMX_LLM_RETRY_TRANSIENT", "1")
	var calls atomic.Int32
	ws, session, events, _, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			agentStreamChunk(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_test","function":{"name":"todos","arguments":"{\"todos\":[]}"}}]},"finish_reason":"tool_calls"}]}`)
			agentStreamChunk(w, "[DONE]")
			return
		}
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(500)
	})
	_, rc := agentStreamCollectComplete(t, events)
	agentStreamAwaitSignal(t, done)
	messages, err := ws.store.ListMessages(session.ID)
	if rc.Error == "" || rc.ErrorKind != ErrorKindTransient || calls.Load() != 2 || err != nil {
		t.Fatalf("工具后被重放: %+v 请求=%d / %v", rc, calls.Load(), err)
	}
	tools := 0
	for _, message := range messages {
		if message.Role == "tool" {
			tools++
		}
	}
	if tools != 1 {
		t.Fatalf("工具执行次数异常: %d", tools)
	}
}

func TestAgentIncompleteOutputClassification(t *testing.T) {
	for _, tc := range []struct{ finish, reason string }{{"", "no_visible_output"}, {"tool_calls", "missing_tool_call"}, {"length", "truncated_without_output"}} {
		t.Run(tc.reason, func(t *testing.T) {
			_, _, events, _, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.finish != "" {
					agentStreamChunk(w, `{"choices":[{"delta":{},"finish_reason":"`+tc.finish+`"}]}`)
				}
				agentStreamChunk(w, "[DONE]")
			})
			_, rc := agentStreamCollectComplete(t, events)
			agentStreamAwaitSignal(t, done)
			if !rc.EmptyOutput || rc.IncompleteReason != tc.reason || rc.Error != "" {
				t.Fatalf("空输出分类冲突: %+v", rc)
			}
		})
	}
}

func TestAgentFinalPersistenceFailuresStillComplete(t *testing.T) {
	for _, stage := range []string{"parts", "finish", "readonly", "busy"} {
		t.Run(stage, func(t *testing.T) {
			ready, release := make(chan struct{}), make(chan struct{})
			ws, session, events, _, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
				agentStreamChunk(w, `{"choices":[{"delta":{"content":"已生成"}}]}`)
				close(ready)
				if !agentStreamWait(r, release) {
					return
				}
				agentStreamChunk(w, "[DONE]")
			})
			agentStreamAwaitSignal(t, ready)
			agentStreamAwaitMessage(t, events, func(m Message) bool { return len(m.Parts) > 0 && m.Parts[0].Text() == "已生成" })
			var restore func()
			switch stage {
			case "readonly":
				if _, err := ws.store.db.Exec("PRAGMA query_only=ON"); err != nil {
					t.Fatal(err)
				}
				restore = func() { _, _ = ws.store.db.Exec("PRAGMA query_only=OFF") }
			case "busy":
				if _, err := ws.store.db.Exec("PRAGMA busy_timeout=25"); err != nil {
					t.Fatal(err)
				}
				other, err := OpenStore(ws.Path)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := other.db.Exec("BEGIN IMMEDIATE"); err != nil {
					_ = other.Close()
					t.Fatal(err)
				}
				restore = func() { _, _ = other.db.Exec("ROLLBACK"); _ = other.Close() }
			default:
				column := "parts"
				if stage == "finish" {
					column = "finished_at"
				}
				if _, err := ws.store.db.Exec("CREATE TRIGGER fail_final BEFORE UPDATE OF " + column + " ON messages WHEN NEW.role='assistant' BEGIN SELECT RAISE(FAIL, 'fixture write failure'); END"); err != nil {
					t.Fatal(err)
				}
				restore = func() { _, _ = ws.store.db.Exec("DROP TRIGGER fail_final") }
			}
			t.Cleanup(restore)
			close(release)
			updates, rc := agentStreamCollectComplete(t, events)
			agentStreamAwaitSignal(t, done)
			if !rc.PersistError || rc.Error != "" || rc.Text != "已生成" || ws.agent.IsBusy(session.ID) {
				t.Fatalf("落库失败没有可靠收尾: %+v", rc)
			}
			if len(updates) == 0 || readModelMetrics(t, updates[len(updates)-1]).StreamOutcome != "complete" {
				t.Fatal("落库失败丢失最终快照")
			}
			agentStreamAssertNoLateMessages(t, events)
		})
	}
}

func TestCheckpointFailureThresholdAndStoreErrors(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	session, err := store.CreateSession("", "persist", nil)
	if err != nil {
		t.Fatal(err)
	}
	message, err := store.CreateMessage(session.ID, "assistant", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(store.FinishMessage("missing"), sql.ErrNoRows) || !errors.Is(store.UpdateMessageParts("missing", nil), sql.ErrNoRows) {
		t.Fatal("更新不存在的消息未返回错误")
	}
	p := &messagePersistence{store: store, sessionID: session.ID}
	for cycle := 0; cycle < 2; cycle++ {
		if _, err := store.db.Exec("PRAGMA query_only=ON"); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2+cycle; i++ {
			p.checkpoint(message)
		}
		if p.degraded != (cycle == 1) {
			t.Fatalf("连续失败阈值错误: %+v", p)
		}
		if _, err := store.db.Exec("PRAGMA query_only=OFF"); err != nil {
			t.Fatal(err)
		}
		p.checkpoint(message)
		if p.checkpointStreak != 0 {
			t.Fatal("恢复成功后连续计数未清零")
		}
	}
	if p.finalError {
		t.Fatal("checkpoint故障误标最终失败")
	}
}

func TestStreamObservationPersistsAcrossReopen(t *testing.T) {
	workdir := t.TempDir()
	store, err := OpenStore(workdir)
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.CreateSession("", "observation", nil)
	if err != nil {
		t.Fatal(err)
	}
	message, err := store.CreateMessage(session.ID, "assistant", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	metrics := newModelRequestMetrics(time.Now())
	first := int64(20)
	metrics.observeStream(StreamObservation{FirstEventMS: &first, EventGapMaxMS: 100, EventGapP95MS: 100, TerminalSignal: "eof_only", StreamOutcome: "truncated"})
	metrics.appendFinish(&message, "stop", time.Now())
	if err := (&messagePersistence{store: store}).finish(message); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenStore(workdir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	messages, err := store.ListMessages(session.ID)
	if err != nil || len(messages) != 1 {
		t.Fatalf("重开读取失败: %v", err)
	}
	got := readModelMetrics(t, messages[0])
	if got.StreamObservation == nil || got.FirstEventMS == nil || *got.FirstEventMS != 20 || got.StreamOutcome != "truncated" || got.EventGapMaxMS != 100 {
		t.Fatalf("观测没有持久化: %+v", got)
	}
	raw, err := json.Marshal(buildLLMMessages("system", messages, false))
	if err != nil || strings.Contains(string(raw), "stream_outcome") {
		t.Fatal("观测进入模型正文")
	}
}

func TestSupersededExcludedFromModelAndCompaction(t *testing.T) {
	message := Message{Role: "assistant", Parts: []Part{{Type: "text", Data: map[string]any{"text": "不应发送"}}, {Type: "finish", Data: map[string]any{"superseded": true}}}}
	if len(workingContext([]StoredMessage{{Message: message}})) != 0 || len(buildLLMMessages("system", []Message{message}, false)) != 1 {
		t.Fatal("superseded进入模型或压缩上下文")
	}
}

func TestAgentCancelDuringRetryWait(t *testing.T) {
	t.Setenv("ADMX_LLM_STRICT_TERMINAL", "true")
	t.Setenv("ADMX_LLM_RETRY_RATE_LIMIT", "1")
	ready := make(chan struct{})
	var calls atomic.Int32
	_, _, events, cancel, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(429)
		close(ready)
	})
	agentStreamAwaitSignal(t, ready)
	cancel()
	_, rc := agentStreamCollectComplete(t, events)
	agentStreamAwaitSignal(t, done)
	if !rc.Cancelled || rc.Error != "" || rc.ErrorKind != "" || calls.Load() != 1 {
		t.Fatalf("退避取消未收尾: %+v 请求=%d", rc, calls.Load())
	}
}

func TestAgentTruncatedToolCallNeverExecutes(t *testing.T) {
	var calls atomic.Int32
	ws, session, events, _, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		agentStreamChunk(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"partial_call","function":{"name":"todos","arguments":"{\"todos\":"}}]},"finish_reason":"length"}]}`)
		agentStreamChunk(w, "[DONE]")
	})
	_, rc := agentStreamCollectComplete(t, events)
	agentStreamAwaitSignal(t, done)
	messages, err := ws.store.ListMessages(session.ID)
	if rc.Error == "" || calls.Load() != 1 || err != nil || len(messages) != 2 {
		t.Fatalf("截断调用仍被执行: %+v 请求=%d 消息=%d 错误=%v", rc, calls.Load(), len(messages), err)
	}
	if messages[1].Parts[0].Data["is_error"] != true || len(buildLLMMessages("system", messages, false)) != 2 {
		t.Fatal("截断工具参数未隔离于后续模型上下文")
	}
}

func TestAgentCheckpointFailuresRecoverAtFinal(t *testing.T) {
	ready, start, generated, finish := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	ws, session, events, _, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		close(ready)
		if !agentStreamWait(r, start) {
			return
		}
		for i := 0; i < 3; i++ {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Second):
			}
			agentStreamChunk(w, `{"choices":[{"delta":{"content":"检查点"}}]}`)
		}
		close(generated)
		if agentStreamWait(r, finish) {
			agentStreamChunk(w, "[DONE]")
		}
	})
	agentStreamAwaitSignal(t, ready)
	if _, err := ws.store.db.Exec("CREATE TRIGGER fail_checkpoint BEFORE UPDATE OF parts ON messages WHEN NEW.role='assistant' BEGIN SELECT RAISE(FAIL, 'checkpoint fixture'); END"); err != nil {
		t.Fatal(err)
	}
	close(start)
	select {
	case <-generated:
	case <-time.After(5 * time.Second):
		t.Fatal("检查点流超时")
	}
	// 等待第三片在真实流回调中完成 checkpoint 尝试，随后恢复数据库写入。
	time.Sleep(50 * time.Millisecond)
	if _, err := ws.store.db.Exec("DROP TRIGGER fail_checkpoint"); err != nil {
		t.Fatal(err)
	}
	close(finish)
	_, rc := agentStreamCollectComplete(t, events)
	agentStreamAwaitSignal(t, done)
	if !rc.PersistDegraded || rc.PersistError || rc.Error != "" || rc.Text != "检查点检查点检查点" {
		t.Fatalf("checkpoint恢复终态错误: %+v", rc)
	}
	messages, err := ws.store.ListMessages(session.ID)
	if err != nil || len(messages) != 2 || messages[1].Parts[0].Text() != rc.Text {
		t.Fatalf("最终回复未恢复保存: %v", err)
	}
}

func TestModelHistorySkipsUnexecutedToolCalls(t *testing.T) {
	assistant := Message{Role: "assistant", Parts: []Part{{Type: "tool_call", Data: map[string]any{"id": "unexecuted", "name": "todos", "input": "{}", "finished": true}}}}
	if got := buildLLMMessages("system", []Message{assistant}, false); len(got) != 1 {
		t.Fatalf("悬空调用进入请求: %+v", got)
	}
	tool := Message{Role: "tool", Parts: []Part{{Type: "tool_result", Data: map[string]any{"tool_call_id": "unexecuted", "content": "ok"}}}}
	if got := buildLLMMessages("system", []Message{assistant, tool}, false); len(got) != 3 || len(got[1].ToolCalls) != 1 {
		t.Fatalf("合法工具配对被丢弃: %+v", got)
	}
}
