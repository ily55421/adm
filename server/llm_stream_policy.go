package server

import (
	"context"
	"fmt"
	"math/bits"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// streamPolicy 的超时从收到响应头后开始。默认关闭，不限制合法的长生成。
// 响应头等待由 Transport.ResponseHeaderTimeout 单独控制。
type streamPolicy struct {
	FirstEventTimeout time.Duration
	IdleTimeout       time.Duration
	Enabled           bool
	StrictTerminal    bool
}

// StreamObservation 仅保存枚举和时长；不包含正文、地址、凭据或高基数指标标签。
// P95 使用 64 桶毫秒直方图的上界近似，空间与流长度无关。
type StreamObservation struct {
	FirstEventMS       *int64    `json:"first_event_ms,omitempty"`
	EventGapMaxMS      int64     `json:"event_gap_max_ms"`
	EventGapP95MS      int64     `json:"event_gap_p95_ms"`
	TerminalSignal     string    `json:"terminal_signal"`
	StreamOutcome      string    `json:"stream_outcome"`
	ErrorKind          ErrorKind `json:"error_kind,omitempty"`
	IdleTimeoutEnabled bool      `json:"idle_timeout_enabled"`
}

type streamObservationState struct {
	started, last time.Time
	first         *int64
	gapMax        int64
	gaps          [64]uint64
	gapCount      uint64
	signal        string
	outcome       string
}

// 有效事件必须成功解码并包含正文、推理、工具 ID/名称/参数、finish_reason 或有效 usage。
// 注释、空行、role-only 和非法 JSON 均不能延长 watchdog 的存活时间。
func effectiveStreamDelta(d StreamDelta) bool {
	return hasStreamOutput(d) || (d.HasUsage && d.PromptTokens >= 0 && d.CompletionTokens >= 0)
}

func (s *streamObservationState) progress(at time.Time) {
	if s.first == nil {
		ms := max(int64(0), at.Sub(s.started).Milliseconds())
		s.first = &ms
	}
	if !s.last.IsZero() {
		gap := max(int64(0), at.Sub(s.last).Milliseconds())
		s.gapMax = max(s.gapMax, gap)
		s.gaps[bits.Len64(uint64(gap))]++
		s.gapCount++
	}
	s.last = at
}

func (s *streamObservationState) snapshot(policy streamPolicy, err error) StreamObservation {
	out := StreamObservation{FirstEventMS: s.first, EventGapMaxMS: s.gapMax,
		TerminalSignal: s.signal, StreamOutcome: s.outcome,
		IdleTimeoutEnabled: policy.Enabled && (policy.FirstEventTimeout > 0 || policy.IdleTimeout > 0)}
	if s.gapCount > 0 {
		target := s.gapCount - s.gapCount/20
		var count uint64
		for i, n := range s.gaps {
			count += n
			if count >= target {
				if i > 0 {
					out.EventGapP95MS = min(s.gapMax, int64((uint64(1)<<i)-1))
				}
				break
			}
		}
	}
	if out.TerminalSignal == "" {
		out.TerminalSignal = "none"
	}
	if out.StreamOutcome == "" {
		out.StreamOutcome = "failed"
	}
	if err != nil {
		out.ErrorKind = classifyLLMError(err)
	}
	return out
}

const (
	defaultLLMResponseHeaderTimeoutMS int64 = 30_000
	defaultLLMFirstEventTimeoutMS     int64 = 60_000
	defaultLLMIdleTimeoutMS           int64 = 30_000
)

func readLLMEnvIntWithDefault(name string, maximum, fallback int64) int64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 || value > maximum {
		// 只记录配置键，不回显可能误填的凭据或其它敏感值。
		slog().Printf("WARN llm.config: invalid setting, using default evt=llm.config.invalid setting=%s", name)
		return fallback
	}
	return value
}

func readLLMEnvInt(name string, maximum int64) int64 {
	return readLLMEnvIntWithDefault(name, maximum, 0)
}

func readLLMEnvBoolWithDefault(name string, fallback bool) bool {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		slog().Printf("WARN llm.config: invalid setting, using default evt=llm.config.invalid setting=%s", name)
		return fallback
	}
	return value
}

func readLLMEnvBool(name string) bool {
	return readLLMEnvBoolWithDefault(name, false)
}

func streamPolicyFromEnv() streamPolicy {
	first := time.Duration(readLLMEnvIntWithDefault("ADMX_LLM_FIRST_EVENT_TIMEOUT_MS", 86400000, defaultLLMFirstEventTimeoutMS)) * time.Millisecond
	idle := time.Duration(readLLMEnvIntWithDefault("ADMX_LLM_STREAM_IDLE_TIMEOUT_MS", 86400000, defaultLLMIdleTimeoutMS)) * time.Millisecond
	return streamPolicy{FirstEventTimeout: first, IdleTimeout: idle, Enabled: first > 0 || idle > 0,
		StrictTerminal: readLLMEnvBoolWithDefault("ADMX_LLM_STRICT_TERMINAL", true)}
}

type streamWatchdog struct {
	mu         sync.Mutex
	policy     streamPolicy
	cancel     context.CancelCauseFunc
	timer      *time.Timer
	generation uint64
	stopped    bool
}

func newStreamWatchdog(policy streamPolicy, cancel context.CancelCauseFunc) *streamWatchdog {
	if !policy.Enabled || (policy.FirstEventTimeout <= 0 && policy.IdleTimeout <= 0) {
		return nil
	}
	w := &streamWatchdog{policy: policy, cancel: cancel}
	w.arm(policy.FirstEventTimeout, "first event")
	return w
}

func (w *streamWatchdog) arm(delay time.Duration, phase string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.generation++
	generation := w.generation
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if delay <= 0 {
		return
	}
	w.timer = time.AfterFunc(delay, func() {
		w.mu.Lock()
		if w.stopped || w.generation != generation {
			w.mu.Unlock()
			return
		}
		w.stopped = true
		w.mu.Unlock()
		w.cancel(&LLMError{Kind: ErrorKindTransient, Code: "stream_idle_timeout",
			Message: fmt.Sprintf("stalled: no provider event for %s (%s timeout)", delay, phase)})
	})
}

func (w *streamWatchdog) progress() {
	if w != nil {
		w.arm(w.policy.IdleTimeout, "idle")
	}
}

func (w *streamWatchdog) stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	w.generation++
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
}
