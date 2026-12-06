package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newPolicyTestClient(t *testing.T, handler http.HandlerFunc, policy streamPolicy) *LLMClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	client := NewLLMClient(srv.URL, "fixture-key", "fixture-model")
	client.StreamPolicy, client.RetryPolicy = policy, llmRetryPolicy{}
	client.admission = nil
	t.Cleanup(client.hc.CloseIdleConnections)
	return client
}

func TestLLMStreamTerminalObservations(t *testing.T) {
	noFinish := false
	for _, tc := range []struct {
		name, data, signal, outcome string
		strict, wantError           bool
		compat                      *bool
		status                      int
		kind                        ErrorKind
	}{
		{name: "DONE", data: "data:[DONE]\n\n", signal: "done", outcome: "complete"},
		{name: "finish后EOF", data: "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n", signal: "finish_reason", outcome: "complete", strict: true},
		{name: "无换行的末事件", data: "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}", signal: "finish_reason", outcome: "complete", strict: true},
		{name: "usage尾块与DONE", data: "data: {\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n", signal: "done", outcome: "complete", strict: true},
		{name: "usage单独不能终止", data: "data: {\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3}}\n\n", signal: "eof_only", outcome: "truncated", strict: true, wantError: true, kind: ErrorKindTransient},
		{name: "EOF兼容观测", data: "data: {\"choices\":[{\"delta\":{\"content\":\"保留\"}}]}\n\n", signal: "eof_only", outcome: "truncated"},
		{name: "EOF严格报错", data: "data: {\"choices\":[{\"delta\":{\"content\":\"保留\"}}]}\n\n", signal: "eof_only", outcome: "truncated", strict: true, wantError: true, kind: ErrorKindTransient},
		{name: "显式供应商兼容", signal: "eof_only", outcome: "truncated", strict: true, compat: &noFinish},
		{name: "空EOF", signal: "eof_only", outcome: "truncated"},
		{name: "错误块", data: "data: {\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"fixture\"}}\n\n", signal: "error_chunk", outcome: "failed", wantError: true, kind: ErrorKindRateLimit},
		{name: "HTTP认证", status: 401, data: "fixture", signal: "none", outcome: "failed", wantError: true, kind: ErrorKindAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = fmt.Fprint(w, tc.data)
			}, streamPolicy{StrictTerminal: tc.strict})
			var observation StreamObservation
			observed := 0
			var output strings.Builder
			p, c, err := client.Stream(context.Background(), nil, LLMOptions{SupportsFinishReason: tc.compat, OnStreamEnd: func(o StreamObservation) { observation = o; observed++ }}, func(d StreamDelta) error {
				output.WriteString(d.Content)
				return nil
			})
			if (err != nil) != tc.wantError || observed != 1 || observation.TerminalSignal != tc.signal || observation.StreamOutcome != tc.outcome || observation.ErrorKind != tc.kind {
				t.Fatalf("观测=%+v 次数=%d 错误=%v", observation, observed, err)
			}
			if strings.Contains(tc.data, "保留") && output.String() != "保留" {
				t.Fatalf("部分输出丢失: %q", output.String())
			}
			if strings.Contains(tc.data, "prompt_tokens") && (p != 7 || c != 3) {
				t.Fatalf("usage丢失: %d/%d", p, c)
			}
		})
	}
}

func TestLLMStreamWatchdogRejectsNoProgress(t *testing.T) {
	for _, tc := range []struct{ name, prefix, heartbeat string }{
		{"首事件停滞", "", ""},
		{"注释空行", "", ": keep-alive\n\n"},
		{"role与非法JSON", "", "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\ndata: {bad\n\n"},
		{"非法usage", "", "data: {\"usage\":{\"prompt_tokens\":-1,\"completion_tokens\":0}}\n\n"},
		{"首片后停滞", "data: {\"choices\":[{\"delta\":{\"content\":\"首片\"}}]}\n\n", ": keep-alive\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disconnected := make(chan struct{})
			client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				defer close(disconnected)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				_, _ = fmt.Fprint(w, tc.prefix)
				w.(http.Flusher).Flush()
				ticker := time.NewTicker(15 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-r.Context().Done():
						return
					case <-ticker.C:
						_, _ = fmt.Fprint(w, tc.heartbeat)
						w.(http.Flusher).Flush()
					}
				}
			}, streamPolicy{Enabled: true, FirstEventTimeout: 150 * time.Millisecond, IdleTimeout: 150 * time.Millisecond})
			var observation StreamObservation
			var content strings.Builder
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _, err := client.Stream(ctx, nil, LLMOptions{OnStreamEnd: func(o StreamObservation) { observation = o }}, func(d StreamDelta) error { content.WriteString(d.Content); return nil })
			var llmErr *LLMError
			if !errors.As(err, &llmErr) || llmErr.Code != "stream_idle_timeout" || observation.StreamOutcome != "stalled" || observation.TerminalSignal != "timeout" || observation.ErrorKind != ErrorKindTransient {
				t.Fatalf("停滞未识别: %+v / %v", observation, err)
			}
			if tc.prefix != "" && content.String() != "首片" {
				t.Fatalf("首片丢失: %q", content.String())
			}
			select {
			case <-disconnected:
			case <-time.After(time.Second):
				t.Fatal("超时后供应商连接未取消")
			}
		})
	}
}

func TestLLMStreamWatchdogHealthyAndCancel(t *testing.T) {
	t.Run("持续有效进展", func(t *testing.T) {
		client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			for i := 0; i < 3; i++ {
				agentStreamChunk(w, `{"choices":[{"delta":{"reasoning":"进展"}}]}`)
				select {
				case <-r.Context().Done():
					return
				case <-time.After(400 * time.Millisecond):
				}
			}
			agentStreamChunk(w, "[DONE]")
		}, streamPolicy{Enabled: true, FirstEventTimeout: 500 * time.Millisecond, IdleTimeout: 500 * time.Millisecond})
		_, _, err := client.Stream(context.Background(), nil, LLMOptions{}, func(StreamDelta) error { return nil })
		if err != nil {
			t.Fatalf("健康长生成误杀: %v", err)
		}
	})
	t.Run("父取消优先", func(t *testing.T) {
		client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			agentStreamChunk(w, `{"choices":[{"delta":{"content":"触发取消"}}]}`)
			<-r.Context().Done()
		}, streamPolicy{Enabled: true, FirstEventTimeout: time.Second, IdleTimeout: time.Second})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var observation StreamObservation
		_, _, err := client.Stream(ctx, nil, LLMOptions{OnStreamEnd: func(o StreamObservation) { observation = o }}, func(StreamDelta) error { cancel(); return nil })
		if !errors.Is(err, context.Canceled) || observation.TerminalSignal != "cancel" || observation.StreamOutcome != "aborted" || observation.ErrorKind != "" {
			t.Fatalf("取消被归为故障: %+v / %v", observation, err)
		}
	})
}

func TestLLMStreamResponseHeaderTimeoutAndReuse(t *testing.T) {
	var calls atomic.Int32
	client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1)%2 == 1 {
			<-r.Context().Done()
			return
		}
		agentStreamChunk(w, "[DONE]")
	}, streamPolicy{})
	client.hc.Transport.(*http.Transport).ResponseHeaderTimeout = 40 * time.Millisecond
	before := runtime.NumGoroutine()
	for i := 0; i < 4; i++ {
		var observation StreamObservation
		_, _, err := client.Stream(context.Background(), nil, LLMOptions{OnStreamEnd: func(o StreamObservation) { observation = o }}, func(StreamDelta) error { return nil })
		if classifyLLMError(err) != ErrorKindTransient || observation.StreamOutcome != "failed" || observation.TerminalSignal != "none" {
			t.Fatalf("响应头超时分类: %+v / %v", observation, err)
		}
		if _, _, err := client.Stream(context.Background(), nil, LLMOptions{}, func(StreamDelta) error { return nil }); err != nil {
			t.Fatalf("超时后客户端不可复用: %v", err)
		}
	}
	client.hc.CloseIdleConnections()
	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > before+6 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+6 {
		t.Fatalf("重复超时疑似泄漏: %d -> %d", before, after)
	}
}

func TestStreamObservationGapHistogram(t *testing.T) {
	start := time.Now()
	state := streamObservationState{started: start}
	state.progress(start.Add(10 * time.Millisecond))
	state.progress(start.Add(20 * time.Millisecond))
	state.progress(start.Add(120 * time.Millisecond))
	got := state.snapshot(streamPolicy{}, nil)
	if got.FirstEventMS == nil || *got.FirstEventMS != 10 || got.EventGapMaxMS != 100 || got.EventGapP95MS != 100 {
		t.Fatalf("有界间隔统计错误: %+v", got)
	}
}

func TestLLMPolicyEnvironmentDefaultsAndValidation(t *testing.T) {
	keys := []string{"ADMX_LLM_FIRST_EVENT_TIMEOUT_MS", "ADMX_LLM_STREAM_IDLE_TIMEOUT_MS", "ADMX_LLM_RESPONSE_HEADER_TIMEOUT_MS", "ADMX_LLM_STRICT_TERMINAL", "ADMX_LLM_RETRY_TRANSIENT", "ADMX_LLM_RETRY_RATE_LIMIT"}
	for _, key := range keys {
		t.Setenv(key, "")
	}
	p, retries := streamPolicyFromEnv(), llmRetryPolicyFromEnv()
	if !p.Enabled || !p.StrictTerminal || p.FirstEventTimeout != 60*time.Second || p.IdleTimeout != 30*time.Second || retries.TransientRetries != 1 || retries.RateLimitRetries != 0 {
		t.Fatalf("真实采样后的默认策略未生效: %+v / %+v", p, retries)
	}
	client := NewLLMClient("http://example.invalid/v1", "", "test")
	transport := client.hc.Transport.(*http.Transport)
	if transport.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("响应头默认超时错误: %s", transport.ResponseHeaderTimeout)
	}
	if !transport.ForceAttemptHTTP2 || transport.MaxIdleConnsPerHost != 4 || transport.MaxConnsPerHost != 4 {
		t.Fatalf("HTTP/2 或连接池配置未生效: force_http2=%v idle_per_host=%d max_per_host=%d", transport.ForceAttemptHTTP2, transport.MaxIdleConnsPerHost, transport.MaxConnsPerHost)
	}
	client.hc.CloseIdleConnections()

	for _, value := range []string{"-1", "NaN", "86400001", "credential-like-invalid-value"} {
		t.Setenv(keys[0], value)
		if p := streamPolicyFromEnv(); !p.Enabled || !p.StrictTerminal || p.FirstEventTimeout != 60*time.Second {
			t.Fatalf("非法配置未退回默认: %q %+v", value, p)
		}
	}
	t.Setenv(keys[0], "0")
	t.Setenv(keys[1], "0")
	t.Setenv(keys[2], "0")
	t.Setenv(keys[3], "false")
	t.Setenv(keys[4], "0")
	t.Setenv(keys[5], "0")
	p, retries = streamPolicyFromEnv(), llmRetryPolicyFromEnv()
	if p.Enabled || p.StrictTerminal || p.FirstEventTimeout != 0 || p.IdleTimeout != 0 || retries.TransientRetries != 0 || retries.RateLimitRetries != 0 {
		t.Fatalf("显式关闭配置未生效: %+v / %+v", p, retries)
	}
	t.Setenv(keys[0], "1200")
	t.Setenv(keys[1], "500")
	t.Setenv(keys[3], "true")
	t.Setenv(keys[4], "1")
	t.Setenv(keys[5], "2")
	p, retries = streamPolicyFromEnv(), llmRetryPolicyFromEnv()
	if !p.Enabled || !p.StrictTerminal || p.FirstEventTimeout != 1200*time.Millisecond || p.IdleTimeout != 500*time.Millisecond || retries.TransientRetries != 1 || retries.RateLimitRetries != 2 {
		t.Fatalf("合法配置未生效: %+v / %+v", p, retries)
	}
}

func TestLLMStreamWatchdogCoversErrorResponseBody(t *testing.T) {
	var calls atomic.Int32
	client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(429)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		agentStreamChunk(w, "[DONE]")
	}, streamPolicy{Enabled: true, FirstEventTimeout: 80 * time.Millisecond})
	var observation StreamObservation
	_, _, err := client.Stream(context.Background(), nil, LLMOptions{OnStreamEnd: func(o StreamObservation) { observation = o }}, func(StreamDelta) error { return nil })
	if err == nil || observation.StreamOutcome != "stalled" || observation.TerminalSignal != "timeout" {
		t.Fatalf("错误响应体未被超时约束: %+v / %v", observation, err)
	}
	if _, _, err := client.Stream(context.Background(), nil, LLMOptions{}, func(StreamDelta) error { return nil }); err != nil {
		t.Fatalf("停滞后客户端无法复用: %v", err)
	}
}
