package server

import "time"

// modelMetricsSnapshot 随消息持久化，不包含正文、供应商凭据或估算用量。
// 指针区分真实 0 与供应商没有返回；流式阶段不发布生成耗时。
type modelMetricsSnapshot struct {
	StartedAtMS        int64    `json:"started_at_ms"`
	FirstTokenAtMS     *int64   `json:"first_token_at_ms,omitempty"`
	FinishedAtMS       *int64   `json:"finished_at_ms,omitempty"`
	TTFTMS             *float64 `json:"ttft_ms,omitempty"`
	GenerationMS       *float64 `json:"generation_ms,omitempty"`
	PreRequestMS       *float64 `json:"pre_request_ms,omitempty"`
	FirstReasoningMS   *float64 `json:"first_reasoning_ms,omitempty"`
	FirstToolMS        *float64 `json:"first_tool_ms,omitempty"`
	FirstTextMS        *float64 `json:"first_text_ms,omitempty"`
	PromptTokens       *int64   `json:"prompt_tokens,omitempty"`
	CompletionTokens   *int64   `json:"completion_tokens,omitempty"`
	CachedPromptTokens *int64   `json:"cached_prompt_tokens,omitempty"`
	*StreamObservation
}

type modelRequestMetrics struct {
	startedAt          time.Time
	firstTokenAt       time.Time
	firstReasoningAt   time.Time
	firstToolAt        time.Time
	firstTextAt        time.Time
	preRequestMS       *float64
	promptTokens       *int64
	completionTokens   *int64
	cachedPromptTokens *int64
	stream             *StreamObservation
}

func newModelRequestMetrics(startedAt time.Time) *modelRequestMetrics {
	return &modelRequestMetrics{startedAt: startedAt}
}

func (m *modelRequestMetrics) observe(delta StreamDelta, at time.Time) {
	// role、finish 和只有 ID 的协议块不算首个可见输出。
	if m.firstTokenAt.IsZero() && (delta.Content != "" || delta.Reasoning != "" || delta.ToolName != "" || delta.ToolArgs != "") {
		m.firstTokenAt = at
	}
	if m.firstReasoningAt.IsZero() && delta.Reasoning != "" {
		m.firstReasoningAt = at
	}
	if m.firstToolAt.IsZero() && (delta.ToolName != "" || delta.ToolArgs != "") {
		m.firstToolAt = at
	}
	if m.firstTextAt.IsZero() && delta.Content != "" {
		m.firstTextAt = at
	}
	if !delta.HasUsage || delta.PromptTokens < 0 || delta.CompletionTokens < 0 {
		return
	}
	prompt, completion := delta.PromptTokens, delta.CompletionTokens
	m.promptTokens, m.completionTokens = &prompt, &completion
	m.cachedPromptTokens = nil
	if delta.CachedPromptTokens != nil && *delta.CachedPromptTokens >= 0 && *delta.CachedPromptTokens <= prompt {
		cached := *delta.CachedPromptTokens
		m.cachedPromptTokens = &cached
	}
}

func (m *modelRequestMetrics) observeStream(observation StreamObservation) {
	copy := observation
	m.stream = &copy
}

func (m *modelRequestMetrics) setPreRequest(duration time.Duration) {
	if duration < 0 {
		return
	}
	value := float64(duration) / float64(time.Millisecond)
	m.preRequestMS = &value
}

func (m *modelRequestMetrics) snapshot(finishedAt time.Time) modelMetricsSnapshot {
	out := modelMetricsSnapshot{
		StartedAtMS: m.startedAt.UnixMilli(), PromptTokens: m.promptTokens,
		CompletionTokens: m.completionTokens, CachedPromptTokens: m.cachedPromptTokens,
		StreamObservation: m.stream, PreRequestMS: m.preRequestMS,
	}
	if !m.firstTokenAt.IsZero() {
		firstAt := m.firstTokenAt.UnixMilli()
		ttft := m.firstTokenAt.Sub(m.startedAt).Seconds() * 1000
		if ttft >= 0 {
			out.FirstTokenAtMS, out.TTFTMS = &firstAt, &ttft
		}
	}
	if !m.firstReasoningAt.IsZero() {
		value := m.firstReasoningAt.Sub(m.startedAt).Seconds() * 1000
		out.FirstReasoningMS = &value
	}
	if !m.firstToolAt.IsZero() {
		value := m.firstToolAt.Sub(m.startedAt).Seconds() * 1000
		out.FirstToolMS = &value
	}
	if !m.firstTextAt.IsZero() {
		value := m.firstTextAt.Sub(m.startedAt).Seconds() * 1000
		out.FirstTextMS = &value
	}
	if !finishedAt.IsZero() {
		finished := finishedAt.UnixMilli()
		out.FinishedAtMS = &finished
		if out.TTFTMS != nil {
			generation := finishedAt.Sub(m.firstTokenAt).Seconds() * 1000
			if generation >= 0 {
				out.GenerationMS = &generation
			}
		}
	}
	return out
}

// 流式快照附在第一个已有 part；不插入 finish，不改变工具 part 的索引。
func (m *modelRequestMetrics) applyLive(message *Message) {
	if len(message.Parts) == 0 {
		return
	}
	if message.Parts[0].Data == nil {
		message.Parts[0].Data = map[string]any{}
	}
	message.Parts[0].Data["model_metrics"] = m.snapshot(time.Time{})
}

func (m *modelRequestMetrics) appendFinish(message *Message, reason string, at time.Time) {
	// 最终只在 finish 上保存一份，历史读取直接沿用现有 parts JSON。
	for _, part := range message.Parts {
		delete(part.Data, "model_metrics")
	}
	message.Parts = append(message.Parts, Part{Type: "finish", Data: map[string]any{
		"reason": reason, "time": at.Unix(), "model_metrics": m.snapshot(at),
	}})
}
