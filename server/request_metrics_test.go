package server

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func readModelMetrics(t *testing.T, message Message) modelMetricsSnapshot {
	t.Helper()
	var raw any
	for _, part := range message.Parts {
		if value, ok := part.Data["model_metrics"]; ok {
			raw = value
		}
	}
	if raw == nil {
		t.Fatal("消息没有保存模型性能指标")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var metrics modelMetricsSnapshot
	if err := json.Unmarshal(encoded, &metrics); err != nil {
		t.Fatal(err)
	}
	return metrics
}

func TestModelMetricsLiveAndFinishedSnapshot(t *testing.T) {
	started := time.Unix(1700000000, 0)
	metrics := newModelRequestMetrics(started)
	metrics.setPreRequest(9 * time.Second)
	metrics.observe(StreamDelta{ToolID: "call"}, started.Add(100*time.Millisecond))
	if metrics.snapshot(time.Time{}).TTFTMS != nil {
		t.Fatal("协议 ID 被当成首字")
	}
	metrics.observe(StreamDelta{Reasoning: "思考"}, started.Add(1300*time.Millisecond))
	cached := int64(950)
	metrics.observe(StreamDelta{HasUsage: true, PromptTokens: 1000, CompletionTokens: 186, CachedPromptTokens: &cached}, started.Add(2*time.Second))
	message := Message{Role: "assistant", Parts: []Part{{Type: "text", Data: map[string]any{"text": "答复"}}}}
	metrics.applyLive(&message)
	live := readModelMetrics(t, message)
	if len(message.Parts) != 1 || live.TTFTMS == nil || *live.TTFTMS != 1300 || live.GenerationMS != nil {
		t.Fatalf("流式指标错误: %+v", live)
	}
	if live.PreRequestMS == nil || *live.PreRequestMS != 9000 || live.FirstReasoningMS == nil || *live.FirstReasoningMS != 1300 || live.FirstToolMS != nil || live.FirstTextMS != nil {
		t.Fatalf("分段时序指标错误: %+v", live)
	}
	metrics.appendFinish(&message, "stop", started.Add(2300*time.Millisecond))
	finished := readModelMetrics(t, message)
	if len(message.Parts) != 2 || message.Parts[0].Data["model_metrics"] != nil || finished.GenerationMS == nil || *finished.GenerationMS != 1000 || *finished.CompletionTokens != 186 || *finished.CachedPromptTokens != 950 {
		t.Fatalf("最终指标错误或重复保存: %+v", finished)
	}
}

func TestModelMetricsSegmentTiming(t *testing.T) {
	started := time.Unix(1700000000, 0)
	metrics := newModelRequestMetrics(started)
	metrics.setPreRequest(9 * time.Second)
	metrics.observe(StreamDelta{Reasoning: "思考"}, started.Add(time.Second))
	metrics.observe(StreamDelta{ToolName: "view"}, started.Add(1200*time.Millisecond))
	metrics.observe(StreamDelta{Content: "正文"}, started.Add(2*time.Second))
	got := metrics.snapshot(started.Add(3 * time.Second))
	if got.TTFTMS == nil || *got.TTFTMS != 1000 || got.PreRequestMS == nil || *got.PreRequestMS != 9000 {
		t.Fatalf("TTFT/前置耗时错误: %+v", got)
	}
	if got.FirstReasoningMS == nil || *got.FirstReasoningMS != 1000 || got.FirstToolMS == nil || *got.FirstToolMS != 1200 || got.FirstTextMS == nil || *got.FirstTextMS != 2000 {
		t.Fatalf("首推理/首工具/首正文时序错误: %+v", got)
	}
}

func TestModelMetricsUnknownAndZeroUsage(t *testing.T) {
	started := time.Unix(1700000000, 0)
	metrics := newModelRequestMetrics(started)
	unknown := metrics.snapshot(started.Add(time.Second))
	if unknown.PromptTokens != nil || unknown.CompletionTokens != nil || unknown.CachedPromptTokens != nil || unknown.TTFTMS != nil {
		t.Fatal("未知指标被伪造为零")
	}
	zero := int64(0)
	metrics.observe(StreamDelta{Content: "x", HasUsage: true, PromptTokens: 0, CompletionTokens: 0, CachedPromptTokens: &zero}, started)
	known := metrics.snapshot(started.Add(time.Second))
	if known.PromptTokens == nil || *known.PromptTokens != 0 || known.CachedPromptTokens == nil || *known.CachedPromptTokens != 0 || known.TTFTMS == nil || *known.TTFTMS != 0 {
		t.Fatalf("真实0丢失: %+v", known)
	}
	invalid := int64(101)
	metrics.observe(StreamDelta{HasUsage: true, PromptTokens: 100, CompletionTokens: 20, CachedPromptTokens: &invalid}, started)
	if metrics.snapshot(time.Time{}).CachedPromptTokens != nil {
		t.Fatal("无效缓存用量没有忽略")
	}
}

func TestModelMetricsPersistAfterStoreReopen(t *testing.T) {
	workdir := t.TempDir()
	store, err := OpenStore(workdir)
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.CreateSession("", "metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	message, err := store.CreateMessage(session.ID, "assistant", []Part{{Type: "text", Data: map[string]any{"text": "已保存"}}}, "model", "provider")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Unix(1700000000, 0)
	metrics := newModelRequestMetrics(start)
	cached := int64(90)
	metrics.observe(StreamDelta{Content: "已保存", HasUsage: true, PromptTokens: 100, CompletionTokens: 20, CachedPromptTokens: &cached}, start.Add(time.Second))
	metrics.appendFinish(&message, "stop", start.Add(2*time.Second))
	if err := store.UpdateMessageParts(message.ID, message.Parts); err != nil {
		t.Fatal(err)
	}
	want := readModelMetrics(t, message)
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
		t.Fatalf("重开记录: %v %+v", err, messages)
	}
	if got := readModelMetrics(t, messages[0]); !reflect.DeepEqual(got, want) {
		t.Fatalf("重开后指标丢失: %+v != %+v", got, want)
	}
	llmMessages, _ := json.Marshal(buildLLMMessages("system", messages, false))
	if strings.Contains(string(llmMessages), "model_metrics") {
		t.Fatal("性能元数据进入模型上下文")
	}
}

func TestAgentModelMetricsFromUsageOnlyChunkPersisted(t *testing.T) {
	var requests atomic.Int32
	firstSent, finish := make(chan struct{}), make(chan struct{})
	ws, session, events, _, done := newAgentStreamFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			agentStreamChunk(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"metrics_call","function":{"name":"todos","arguments":"{\"todos\":[]}"}}]}}]}`)
			agentStreamChunk(w, `{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
			agentStreamChunk(w, `{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":90}}}`)
		} else {
			agentStreamChunk(w, `{"choices":[{"delta":{"content":"已记录"}}]}`)
			close(firstSent)
			if !agentStreamWait(r, finish) {
				return
			}
			agentStreamChunk(w, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
			agentStreamChunk(w, `{"choices":[],"usage":{"prompt_tokens":300,"completion_tokens":60,"prompt_tokens_details":{"cached_tokens":270}}}`)
		}
		agentStreamChunk(w, "[DONE]")
	})
	agentStreamAwaitSignal(t, firstSent)
	live := agentStreamAwaitMessage(t, events, func(message Message) bool {
		return len(message.Parts) == 1 && message.Parts[0].Type == "text" && message.Parts[0].Text() == "已记录"
	})
	if metrics := readModelMetrics(t, live); metrics.TTFTMS == nil || metrics.FinishedAtMS != nil {
		t.Fatalf("实时TTFT没有记录: %+v", metrics)
	}
	close(finish)
	_, result := agentStreamCollectComplete(t, events)
	if result.Error != "" {
		t.Fatal(result.Error)
	}
	agentStreamAwaitSignal(t, done)
	messages, err := ws.store.ListMessages(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	var prompt, completion, cached int64
	calls := 0
	for _, message := range messages {
		if message.Role != "assistant" {
			continue
		}
		metrics := readModelMetrics(t, message)
		if metrics.TTFTMS == nil || metrics.GenerationMS == nil || metrics.FinishedAtMS == nil || metrics.PromptTokens == nil || metrics.CachedPromptTokens == nil {
			t.Fatalf("结束指标不完整: %+v", metrics)
		}
		prompt += *metrics.PromptTokens
		completion += *metrics.CompletionTokens
		cached += *metrics.CachedPromptTokens
		calls++
	}
	if calls != 2 || prompt != 400 || completion != 70 || cached != 360 {
		t.Fatalf("实际用量没有按请求保存: %d %d %d %d", calls, prompt, completion, cached)
	}
}
