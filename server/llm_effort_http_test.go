package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestReasoningEffortFallbackAndCacheAcrossClients(t *testing.T) {
	var mu sync.Mutex
	var efforts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ReasoningEffort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		mu.Lock()
		efforts = append(efforts, request.ReasoningEffort)
		mu.Unlock()
		if request.ReasoningEffort == "high" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"message":"reasoning_effort high is not supported"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	first := NewLLMClient(srv.URL, "test-key", "test-model")
	opts := LLMOptions{ReasoningEffort: "high", ReasoningLevels: []string{"low", "medium", "high"}}
	var output strings.Builder
	_, _, err := first.Stream(context.Background(), nil, opts, func(delta StreamDelta) error {
		output.WriteString(delta.Content)
		return nil
	})
	if err != nil || output.String() != "ok" {
		t.Fatalf("fallback Stream output=%q err=%v", output.String(), err)
	}

	second := NewLLMClient(srv.URL, "test-key", "test-model")
	_, _, err = second.Stream(context.Background(), nil, opts, func(StreamDelta) error { return nil })
	if err != nil {
		t.Fatalf("cached fallback Stream error: %v", err)
	}
	mu.Lock()
	got := append([]string(nil), efforts...)
	mu.Unlock()
	want := []string{"high", "medium", "medium"}
	if len(got) != len(want) {
		t.Fatalf("effort attempts = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("effort attempts = %#v, want %#v", got, want)
		}
	}
}

func TestReasoningEffortCacheDoesNotOverrideUserChoice(t *testing.T) {
	var mu sync.Mutex
	var efforts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ReasoningEffort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		mu.Lock()
		efforts = append(efforts, request.ReasoningEffort)
		mu.Unlock()
		if request.ReasoningEffort == "high" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"message":"reasoning_effort high is not supported"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	client := NewLLMClient(srv.URL, "choice-key", "choice-model")
	levels := []string{"low", "medium", "high"}
	for _, tc := range []struct {
		opts    LLMOptions
		wantErr bool
	}{
		{opts: LLMOptions{ReasoningEffort: "high", ReasoningLevels: levels}}, // decline high, cache medium
		{opts: LLMOptions{ReasoningEffort: "low", ReasoningLevels: levels}},  // respect newly selected low
		{opts: LLMOptions{ReasoningEffort: "none", ReasoningLevels: levels}}, // explicit off is never replaced
		{opts: LLMOptions{ReasoningEffort: "high"}, wantErr: true},           // undeclared tiers are never retried
	} {
		_, _, err := client.Stream(context.Background(), nil, tc.opts, func(StreamDelta) error { return nil })
		if (err != nil) != tc.wantErr {
			t.Fatalf("Stream(%q) error = %v, wantErr=%v", tc.opts.ReasoningEffort, err, tc.wantErr)
		}
	}
	mu.Lock()
	got := append([]string(nil), efforts...)
	mu.Unlock()
	want := []string{"high", "medium", "low", "none", "high"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("effort attempts = %#v, want %#v", got, want)
	}
}

func TestReasoningEffortRetryStopsAfterAnyOutput(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"error\":{\"message\":\"unsupported reasoning_effort after output\"}}\n\n")
	}))
	defer srv.Close()
	client := NewLLMClient(srv.URL, "partial-key", "partial-model")
	var output strings.Builder
	_, _, err := client.Stream(context.Background(), nil, LLMOptions{ReasoningEffort: "high", ReasoningLevels: []string{"low", "medium", "high"}}, func(delta StreamDelta) error {
		output.WriteString(delta.Content)
		return nil
	})
	if err == nil || output.String() != "partial" || requests != 1 {
		t.Fatalf("partial retry: output=%q requests=%d err=%v", output.String(), requests, err)
	}
}
