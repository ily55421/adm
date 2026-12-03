package server

import (
	"errors"
	"reflect"
	"testing"
)

func TestReasoningEffortRejectionIsNarrow(t *testing.T) {
	for _, tc := range []struct {
		err  string
		want bool
	}{
		{`LLM HTTP 400: {"error":{"message":"reasoning_effort high is not supported"}}`, true},
		{`LLM error: unsupported parameter reasoning_effort`, true},
		{`LLM error: thinking_mode_unsupported`, false},
		{`LLM HTTP 401: invalid api key`, false},
		{`LLM 请求失败: connection reset`, false},
	} {
		if got := isReasoningEffortRejection(errors.New(tc.err)); got != tc.want {
			t.Errorf("isReasoningEffortRejection(%q) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestReasoningEffortFallbackOrder(t *testing.T) {
	got := reasoningEffortFallbacks("high", []string{"low", "medium", "high"})
	want := []string{"medium", "low"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fallbacks = %#v, want %#v", got, want)
	}
	if got := reasoningEffortFallbacks("off", []string{"low", "medium", "high"}); len(got) != 0 {
		t.Fatalf("explicit off must not trigger fallback: %#v", got)
	}
	if got := reasoningEffortFallbacks("", []string{"low", "medium"}); len(got) != 0 {
		t.Fatalf("empty effort must not trigger fallback: %#v", got)
	}
	if got := reasoningEffortFallbacks("none", []string{"none", "low", "medium", "high"}); len(got) != 0 {
		t.Fatalf("explicit none must not be downgraded: %#v", got)
	}
}
