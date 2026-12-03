package server

import (
	"context"
	"strings"
)

const recallRewriteInstruction = "You are helping a code assistant recall relevant past discussion from its archive. Given the user's current request, write up to 5 alternative phrasings or narrower sub-questions that would help retrieve the matching archived history (file paths, function names, error codes, symbols, decisions). Prefer concrete entities over paraphrase. Output one phrase per line, no numbering, no explanation."

// rewriteRecallQuery 发送 0.4.9 的 Rail 3 查询改写请求；失败时回退用户原话。
func (ws *workspace) rewriteRecallQuery(ctx context.Context, llm *LLMClient, prompt, attachmentNotice string) string {
	user := recallRewriteInstruction + "\n\nUser request: " + prompt + attachmentNotice
	var out strings.Builder
	temperature := 0.2
	_, _, err := llm.Stream(ctx, []LLMMessage{{Role: "user", Content: user}}, LLMOptions{
		Temperature: &temperature,
		MaxTokens:   256,
	}, func(d StreamDelta) error {
		out.WriteString(d.Content)
		return nil
	})
	query := strings.TrimSpace(out.String())
	if err != nil || query == "" {
		return prompt
	}
	return query
}
