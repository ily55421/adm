package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func usageTestTokenPointer(value int64) *int64 {
	return &value
}

func collectUsageTestStream(t *testing.T, chunks ...string) (int64, int64, []StreamDelta) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, chunk := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	client := NewLLMClient(srv.URL, "", "usage-test")
	defer client.hc.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var deltas []StreamDelta
	prompt, completion, err := client.Stream(ctx, nil, LLMOptions{}, func(delta StreamDelta) error {
		deltas = append(deltas, delta)
		return nil
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	return prompt, completion, deltas
}

func TestStreamUsageOnlyTail(t *testing.T) {
	prompt, completion, deltas := collectUsageTestStream(t,
		`{"choices":[{"delta":{"reasoning_content":"think"}}]}`,
		`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":17,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":12}}}`,
	)
	want := []StreamDelta{
		{Reasoning: "think"},
		{Content: "ok", FinishReason: "stop"},
		{HasUsage: true, PromptTokens: 17, CompletionTokens: 3, CachedPromptTokens: usageTestTokenPointer(12)},
	}
	if prompt != 17 || completion != 3 || !reflect.DeepEqual(deltas, want) {
		t.Fatalf("Stream = (%d, %d, %#v), want (17, 3, %#v)", prompt, completion, deltas, want)
	}
}

func TestStreamUsagePresenceAndCache(t *testing.T) {
	for _, tc := range []struct {
		name  string
		usage string
		want  StreamDelta
	}{
		{"missing_usage", "", StreamDelta{}},
		{"null_usage", `null`, StreamDelta{}},
		{"empty_usage", `{}`, StreamDelta{}},
		{"missing_prompt", `{"completion_tokens":0}`, StreamDelta{}},
		{"missing_completion", `{"prompt_tokens":0}`, StreamDelta{}},
		{"null_prompt", `{"prompt_tokens":null,"completion_tokens":0}`, StreamDelta{}},
		{"null_completion", `{"prompt_tokens":0,"completion_tokens":null}`, StreamDelta{}},
		{"negative_prompt", `{"prompt_tokens":-1,"completion_tokens":2}`, StreamDelta{}},
		{"negative_completion", `{"prompt_tokens":10,"completion_tokens":-1}`, StreamDelta{}},
		{
			"zero_tokens_and_cache", `{"prompt_tokens":0,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":0}}`,
			StreamDelta{HasUsage: true, CachedPromptTokens: usageTestTokenPointer(0)},
		},
		{
			"cache_missing_unknown", `{"prompt_tokens":10,"completion_tokens":2}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2},
		},
		{
			"empty_details_unknown", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{}}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2},
		},
		{
			"null_cache_unknown", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":null}}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2},
		},
		{
			"standard_cache", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":6}}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2, CachedPromptTokens: usageTestTokenPointer(6)},
		},
		{
			"deepseek_alias", `{"prompt_tokens":10,"completion_tokens":2,"prompt_cache_hit_tokens":4}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2, CachedPromptTokens: usageTestTokenPointer(4)},
		},
		{
			"empty_details_uses_alias", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{},"prompt_cache_hit_tokens":4}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2, CachedPromptTokens: usageTestTokenPointer(4)},
		},
		{
			"standard_precedes_alias", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":6},"prompt_cache_hit_tokens":4}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2, CachedPromptTokens: usageTestTokenPointer(6)},
		},
		{
			"standard_zero_precedes_alias", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":0},"prompt_cache_hit_tokens":4}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2, CachedPromptTokens: usageTestTokenPointer(0)},
		},
		{
			"negative_standard_unknown", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":-1},"prompt_cache_hit_tokens":4}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2},
		},
		{
			"excess_standard_unknown", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":11},"prompt_cache_hit_tokens":4}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2},
		},
		{
			"negative_alias_unknown", `{"prompt_tokens":10,"completion_tokens":2,"prompt_cache_hit_tokens":-1}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2},
		},
		{
			"excess_alias_unknown", `{"prompt_tokens":10,"completion_tokens":2,"prompt_cache_hit_tokens":11}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2},
		},
		{
			"fully_cached_prompt", `{"prompt_tokens":10,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":10}}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2, CachedPromptTokens: usageTestTokenPointer(10)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chunk := `{"choices":[{"delta":{"content":"ok"}}]`
			if tc.usage != "" {
				chunk += `,"usage":` + tc.usage
			}
			chunk += `}`
			prompt, completion, deltas := collectUsageTestStream(t, chunk)
			want := []StreamDelta{{Content: "ok"}}
			if tc.want.HasUsage {
				want = append(want, tc.want)
			}
			if prompt != tc.want.PromptTokens || completion != tc.want.CompletionTokens || !reflect.DeepEqual(deltas, want) {
				t.Fatalf("Stream = (%d, %d, %#v), want (%d, %d, %#v)", prompt, completion, deltas, tc.want.PromptTokens, tc.want.CompletionTokens, want)
			}
		})
	}
}

func TestStreamUsageSnapshotsReplaceNotAccumulate(t *testing.T) {
	first := StreamDelta{HasUsage: true, PromptTokens: 30, CompletionTokens: 8, CachedPromptTokens: usageTestTokenPointer(12)}
	for _, tc := range []struct {
		name  string
		usage string
		want  StreamDelta
	}{
		{
			"repeated_snapshot", `{"prompt_tokens":30,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":12}}`,
			first,
		},
		{
			"latest_smaller_and_cache_unknown", `{"prompt_tokens":10,"completion_tokens":2}`,
			StreamDelta{HasUsage: true, PromptTokens: 10, CompletionTokens: 2},
		},
		{
			"latest_real_zero", `{"prompt_tokens":0,"completion_tokens":0,"prompt_cache_hit_tokens":0}`,
			StreamDelta{HasUsage: true, CachedPromptTokens: usageTestTokenPointer(0)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt, completion, deltas := collectUsageTestStream(t,
				`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":12}}}`,
				`{"choices":[],"usage":`+tc.usage+`}`,
				`{"choices":[],"usage":{}}`,
				`{"choices":[],"usage":{"prompt_tokens":99,"completion_tokens":-1}}`,
			)
			want := []StreamDelta{first, tc.want}
			if prompt != tc.want.PromptTokens || completion != tc.want.CompletionTokens || !reflect.DeepEqual(deltas, want) {
				t.Fatalf("Stream = (%d, %d, %#v), want (%d, %d, %#v)", prompt, completion, deltas, tc.want.PromptTokens, tc.want.CompletionTokens, want)
			}
		})
	}
}

func TestStreamUsageWithToolChunkOnce(t *testing.T) {
	for _, withContent := range []bool{false, true} {
		t.Run(fmt.Sprintf("content_%t", withContent), func(t *testing.T) {
			body := ""
			var want []StreamDelta
			if withContent {
				body = `"content":"calling","reasoning":"plan",`
				want = append(want, StreamDelta{Content: "calling", Reasoning: "plan", FinishReason: "tool_calls"})
			}
			chunk := `{"choices":[{"delta":{` + body + `"tool_calls":[` +
				`{"index":0,"id":"call_0","function":{"name":"first","arguments":"{}"}},` +
				`{"index":1,"id":"call_1","function":{"name":"second","arguments":"[]"}}` +
				`]},"finish_reason":"tool_calls"},{"delta":{"content":"next"}}],` +
				`"usage":{"prompt_tokens":20,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":7}}}`
			prompt, completion, deltas := collectUsageTestStream(t, chunk)
			want = append(want,
				StreamDelta{ToolIndex: 0, ToolID: "call_0", ToolName: "first", ToolArgs: "{}"},
				StreamDelta{ToolIndex: 1, ToolID: "call_1", ToolName: "second", ToolArgs: "[]", FinishReason: "tool_calls"},
				StreamDelta{Content: "next"},
				StreamDelta{HasUsage: true, PromptTokens: 20, CompletionTokens: 5, CachedPromptTokens: usageTestTokenPointer(7)},
			)
			if prompt != 20 || completion != 5 || !reflect.DeepEqual(deltas, want) {
				t.Fatalf("Stream = (%d, %d, %#v), want (20, 5, %#v)", prompt, completion, deltas, want)
			}
		})
	}
}

func TestStreamUsageDoesNotBlockReasoningEffortFallback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		choices string
	}{
		{"usage_only", `[]`},
		{"empty_choice", `[{"delta":{}}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var efforts []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					ReasoningEffort string `json:"reasoning_effort"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				efforts = append(efforts, request.ReasoningEffort)
				mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				if request.ReasoningEffort == "high" {
					_, _ = fmt.Fprintf(w, "data: {\"choices\":%s,\"usage\":{\"prompt_tokens\":30,\"completion_tokens\":8}}\n\n", tc.choices)
					_, _ = fmt.Fprint(w, "data: {\"error\":{\"message\":\"unsupported reasoning_effort high\"}}\n\n")
					return
				}
				_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
				_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2,\"prompt_cache_hit_tokens\":0}}\n\n")
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer srv.Close()
			client := NewLLMClient(srv.URL, "", "usage-fallback-test")
			defer client.hc.CloseIdleConnections()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var output strings.Builder
			var usages []StreamDelta
			prompt, completion, err := client.Stream(ctx, nil, LLMOptions{
				ReasoningEffort: "high",
				ReasoningLevels: []string{"low", "medium", "high"},
			}, func(delta StreamDelta) error {
				output.WriteString(delta.Content)
				if delta.HasUsage {
					usages = append(usages, delta)
				}
				return nil
			})
			if err != nil || output.String() != "ok" || prompt != 4 || completion != 2 {
				t.Fatalf("fallback Stream = (%q, %d, %d, %v), want (ok, 4, 2, nil)", output.String(), prompt, completion, err)
			}
			mu.Lock()
			gotEfforts := append([]string(nil), efforts...)
			mu.Unlock()
			if !reflect.DeepEqual(gotEfforts, []string{"high", "medium"}) {
				t.Fatalf("effort attempts = %#v, want [high medium]", gotEfforts)
			}
			wantUsages := []StreamDelta{
				{HasUsage: true, PromptTokens: 30, CompletionTokens: 8},
				{HasUsage: true, PromptTokens: 4, CompletionTokens: 2, CachedPromptTokens: usageTestTokenPointer(0)},
			}
			if !reflect.DeepEqual(usages, wantUsages) {
				t.Fatalf("usage snapshots = %#v, want %#v", usages, wantUsages)
			}
		})
	}
}
