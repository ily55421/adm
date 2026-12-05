package server

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"
)

// 通用重试默认 0 次；必须显式配置且先启用严格终态，避免绕过 F2 的兼容门槛。
// 推理档位降级与两类错误共用 Stream 的同一个状态机，不做嵌套重试。
type llmRetryPolicy struct {
	TransientRetries int
	RateLimitRetries int
	BaseDelay        time.Duration
	MaxDelay         time.Duration
	MaxElapsed       time.Duration
}

func llmRetryPolicyFromEnv() llmRetryPolicy {
	return llmRetryPolicy{TransientRetries: int(readLLMEnvIntWithDefault("ADMX_LLM_RETRY_TRANSIENT", 10, 1)),
		RateLimitRetries: int(readLLMEnvIntWithDefault("ADMX_LLM_RETRY_RATE_LIMIT", 10, 0)),
		BaseDelay:        time.Second, MaxDelay: 60 * time.Second, MaxElapsed: 120 * time.Second}
}

type llmRetryBudget struct {
	transient, rateLimit int
	started              time.Time
}

func (b *llmRetryBudget) next(err error, policy llmRetryPolicy, now time.Time) (time.Duration, bool, error) {
	kind := classifyLLMError(err)
	attempt := 0
	switch kind {
	case ErrorKindTransient:
		if b.transient >= min(10, max(0, policy.TransientRetries)) {
			return 0, false, err
		}
		attempt = b.transient
	case ErrorKindRateLimit:
		if b.rateLimit >= min(10, max(0, policy.RateLimitRetries)) {
			return 0, false, err
		}
		attempt = b.rateLimit
	default:
		return 0, false, err
	}
	maxDelay := policy.MaxDelay
	if maxDelay <= 0 || maxDelay > 60*time.Second {
		maxDelay = 60 * time.Second
	}
	maxElapsed := policy.MaxElapsed
	if maxElapsed <= 0 || maxElapsed > 120*time.Second {
		maxElapsed = 120 * time.Second
	}
	base := policy.BaseDelay
	if base <= 0 {
		base = time.Second
	}
	delay := time.Duration(float64(min(base*time.Duration(1<<attempt), 8*time.Second)) * (.75 + rand.Float64()*.25))
	var providerErr *LLMError
	if errors.As(err, &providerErr) && providerErr.RetryAfterSet {
		delay = providerErr.RetryAfter
	}
	if delay < 0 || delay > maxDelay {
		return 0, false, fmt.Errorf("%w (provider retry delay %s exceeds limit %s)", err, delay, maxDelay)
	}
	if b.started.IsZero() {
		b.started = now
	}
	if now.Sub(b.started)+delay > maxElapsed {
		return 0, false, fmt.Errorf("%w (retry time budget exhausted)", err)
	}
	if kind == ErrorKindTransient {
		b.transient++
	} else {
		b.rateLimit++
	}
	return delay, true, nil
}

func waitLLMRetry(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}
