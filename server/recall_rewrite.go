package server

import (
	"context"
	"errors"
	"strings"
	"time"
)

const (
	recallRewriteInstruction = "You are helping a code assistant recall relevant past discussion from its archive. Given the user's current request, write up to 5 alternative phrasings or narrower sub-questions that would help retrieve the matching archived history (file paths, function names, error codes, symbols, decisions). Prefer concrete entities over paraphrase. Output one phrase per line, no numbering, no explanation."
	recallRewriteTimeout     = 2500 * time.Millisecond
)

// rewriteRecallQuery 发送 0.4.9 的 Rail 3 查询改写请求；无归档、超时或失败时回退用户原话。
// 改写是主请求前的 best-effort 增强，不能成为首屏延迟的主要来源。
func (ws *workspace) rewriteRecallQuery(ctx context.Context, llm *LLMClient, sessionID, prompt, attachmentNotice string) string {
	return ws.rewriteRecallQueryWithTimeout(ctx, llm, sessionID, prompt, attachmentNotice, recallRewriteTimeout)
}

func (ws *workspace) rewriteRecallQueryWithTimeout(ctx context.Context, llm *LLMClient, sessionID, prompt, attachmentNotice string, timeout time.Duration) string {
	if ws == nil || ws.store == nil || sessionID == "" {
		return prompt
	}
	hasArchive, err := ws.store.HasRecallArchive(sessionID)
	if err != nil {
		slog().Printf("WARN recall.rewrite: archive check failed evt=recall.rewrite.finish duration_ms=0 reason=check_error")
		return prompt
	}
	if !hasArchive {
		return prompt
	}

	rewriteCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	user := recallRewriteInstruction + "\n\nUser request: " + prompt + attachmentNotice
	var out strings.Builder
	temperature := 0.2
	_, _, err = llm.Stream(rewriteCtx, []LLMMessage{{Role: "user", Content: user}}, LLMOptions{
		Temperature: &temperature,
		MaxTokens:   256,
	}, func(d StreamDelta) error {
		out.WriteString(d.Content)
		return nil
	})
	query := strings.TrimSpace(out.String())
	durationMS := time.Since(started).Milliseconds()
	if err != nil || query == "" {
		reason := "empty"
		if err != nil {
			reason = "error"
			if errors.Is(err, context.DeadlineExceeded) {
				reason = "timeout"
			}
		}
		slog().Printf("INFO recall.rewrite: fallback evt=recall.rewrite.finish duration_ms=%d reason=%s", durationMS, reason)
		return prompt
	}
	slog().Printf("INFO recall.rewrite: completed evt=recall.rewrite.finish duration_ms=%d", durationMS)
	return query
}
