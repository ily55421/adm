package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLLMSafeRetryMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, body, delta string
		status, calls     int
		strict, executed  bool
		wantError         bool
	}{
		{name: "500重试", status: 500, strict: true, calls: 2},
		{name: "429重试", status: 429, strict: true, calls: 2},
		{name: "默认不重试", status: 500, calls: 1, wantError: true},
		{name: "401不重试", status: 401, strict: true, calls: 1, wantError: true},
		{name: "403不重试", status: 403, strict: true, calls: 1, wantError: true},
		{name: "402不重试", status: 402, strict: true, calls: 1, wantError: true},
		{name: "400不重试", status: 400, strict: true, calls: 1, wantError: true},
		{name: "额度码优先", status: 429, body: `{"error":{"code":"insufficient_quota"}}`, strict: true, calls: 1, wantError: true},
		{name: "正文后不重试", delta: `{"content":"部分"}`, strict: true, calls: 1, wantError: true},
		{name: "推理后不重试", delta: `{"reasoning_content":"部分"}`, strict: true, calls: 1, wantError: true},
		{name: "工具ID后不重试", delta: `{"tool_calls":[{"index":0,"id":"call_fixture"}]}`, strict: true, calls: 1, wantError: true},
		{name: "工具名称后不重试", delta: `{"tool_calls":[{"index":0,"function":{"name":"todos"}}]}`, strict: true, calls: 1, wantError: true},
		{name: "工具参数后不重试", delta: `{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}`, strict: true, calls: 1, wantError: true},
		{name: "执行工具后不重试", status: 500, strict: true, executed: true, calls: 1, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 {
					if tc.delta != "" {
						agentStreamChunk(w, `{"choices":[{"delta":`+tc.delta+`}]}`)
						agentStreamChunk(w, `{"error":{"code":"rate_limit_exceeded","message":"fixture"}}`)
						return
					}
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.body)
					return
				}
				agentStreamChunk(w, `{"choices":[{"delta":{"content":"成功"}}]}`)
				agentStreamChunk(w, "[DONE]")
			}, streamPolicy{StrictTerminal: tc.strict})
			client.RetryPolicy = llmRetryPolicy{TransientRetries: 1, RateLimitRetries: 2, BaseDelay: time.Millisecond}
			var retries int
			_, _, err := client.Stream(context.Background(), nil, LLMOptions{ToolsExecuted: tc.executed, OnRetry: func(error) error { retries++; return nil }}, func(StreamDelta) error { return nil })
			if (err != nil) != tc.wantError || int(requests.Load()) != tc.calls || retries != tc.calls-1 {
				t.Fatalf("请求=%d 重试=%d 错误=%v", requests.Load(), retries, err)
			}
		})
	}
}

func TestLLMRetryIndependentBudgetsAndEffort(t *testing.T) {
	var calls atomic.Int32
	client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(400)
			_, _ = fmt.Fprint(w, `{"error":{"message":"reasoning_effort high unsupported"}}`)
		case 2, 4:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
		case 3:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(500)
		default:
			agentStreamChunk(w, "[DONE]")
		}
	}, streamPolicy{StrictTerminal: true})
	client.RetryPolicy = llmRetryPolicy{TransientRetries: 1, RateLimitRetries: 2, BaseDelay: time.Millisecond}
	_, _, err := client.Stream(context.Background(), nil, LLMOptions{ReasoningEffort: "high", ReasoningLevels: []string{"medium", "high"}}, func(StreamDelta) error { return nil })
	if err != nil || calls.Load() != 5 {
		t.Fatalf("单层重试或分类计数错误: 请求=%d 错误=%v", calls.Load(), err)
	}
}

func TestLLMRetryWaitLimitsAndCancel(t *testing.T) {
	t.Run("遵守供应商等待", func(t *testing.T) {
		var calls atomic.Int32
		client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("retry-after-ms", "120")
				w.WriteHeader(429)
				return
			}
			agentStreamChunk(w, "[DONE]")
		}, streamPolicy{StrictTerminal: true})
		client.RetryPolicy = llmRetryPolicy{RateLimitRetries: 1}
		start := time.Now()
		_, _, err := client.Stream(context.Background(), nil, LLMOptions{}, func(StreamDelta) error { return nil })
		if err != nil || calls.Load() != 2 || time.Since(start) < 110*time.Millisecond {
			t.Fatalf("未遵守等待: %s 请求=%d 错误=%v", time.Since(start), calls.Load(), err)
		}
	})
	t.Run("供应商延迟超限", func(t *testing.T) {
		var calls atomic.Int32
		client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "61")
			w.WriteHeader(429)
		}, streamPolicy{StrictTerminal: true})
		client.RetryPolicy = llmRetryPolicy{RateLimitRetries: 2}
		start := time.Now()
		_, _, err := client.Stream(context.Background(), nil, LLMOptions{}, func(StreamDelta) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "exceeds limit") || calls.Load() != 1 || time.Since(start) > time.Second {
			t.Fatalf("超限等待未拒绝: 请求=%d 错误=%v", calls.Load(), err)
		}
	})
	t.Run("退避取消", func(t *testing.T) {
		var calls atomic.Int32
		seen := make(chan struct{}, 1)
		client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(429)
			seen <- struct{}{}
		}, streamPolicy{StrictTerminal: true})
		client.RetryPolicy = llmRetryPolicy{RateLimitRetries: 2}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, _, err := client.Stream(ctx, nil, LLMOptions{}, func(StreamDelta) error { return nil })
			done <- err
		}()
		<-seen
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
				t.Fatalf("取消后仍重试: 请求=%d 错误=%v", calls.Load(), err)
			}
		case <-time.After(time.Second):
			t.Fatal("退避等待未取消")
		}
	})
}

func TestLLMRetryBudgetElapsedAndExhaustion(t *testing.T) {
	now := time.Now()
	cause := &LLMError{Kind: ErrorKindTransient, Message: "fixture", RetryAfterSet: true, RetryAfter: 3 * time.Second}
	budget := llmRetryBudget{started: now.Add(-119 * time.Second)}
	if _, retry, err := budget.next(cause, llmRetryPolicy{TransientRetries: 1}, now); retry || !errors.Is(err, cause) || !strings.Contains(err.Error(), "budget exhausted") {
		t.Fatalf("累计预算未拒绝: retry=%v err=%v", retry, err)
	}
	budget = llmRetryBudget{}
	policy := llmRetryPolicy{TransientRetries: 1}
	if _, retry, err := budget.next(cause, policy, now); !retry || err != nil {
		t.Fatalf("首次暂态未重试: %v / %v", retry, err)
	}
	if _, retry, err := budget.next(cause, policy, now); retry || !errors.Is(err, cause) {
		t.Fatalf("次数预算未生效: %v / %v", retry, err)
	}
}

func TestLLMRetryPreparationAndCallbackFailure(t *testing.T) {
	var calls atomic.Int32
	client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }, streamPolicy{StrictTerminal: true})
	client.RetryPolicy = llmRetryPolicy{TransientRetries: 1, BaseDelay: time.Millisecond}
	_, _, err := client.Stream(context.Background(), nil, LLMOptions{OnRetry: func(error) error { return errors.New("audit failed") }}, func(StreamDelta) error { return nil })
	if err == nil || calls.Load() != 1 || !strings.Contains(err.Error(), "audit failed") {
		t.Fatalf("审计失败后仍重放: %v / %d", err, calls.Load())
	}
	client = newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		agentStreamChunk(w, `{"choices":[{"delta":{"role":"assistant"}}]}`)
	}, streamPolicy{StrictTerminal: true})
	client.RetryPolicy = llmRetryPolicy{TransientRetries: 1, BaseDelay: time.Millisecond}
	callbackErr := &LLMError{Kind: ErrorKindTransient, Message: "local callback"}
	_, _, err = client.Stream(context.Background(), nil, LLMOptions{}, func(StreamDelta) error { return callbackErr })
	if !errors.Is(err, callbackErr) {
		t.Fatalf("回调失败未保留: %v", err)
	}
}
