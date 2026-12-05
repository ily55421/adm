package server

import (
	"context"
	"sync"
	"time"
)

const (
	defaultLLMMaxConcurrentRequests = 2
	defaultLLMAdmissionQueueLimit   = 32
	maxLLMMaxConcurrentRequests     = 64
	maxLLMAdmissionQueueLimit       = 256
)

// llmAdmission 在真实供应商请求前执行有界 FIFO 准入。
// 默认容量来自 2026-12-05 的 deepseek-v4.1-flash-1017 真实采样：
// 并发 4 出现长停滞，容量 2 在保留并行能力的同时限制请求堆积。
// 设为 0 可完全回退到原有行为。
type llmAdmission struct {
	limit      int
	queueLimit int
	mu         sync.Mutex
	active     int
	queue      []*llmAdmissionWaiter
}

type llmAdmissionWaiter struct {
	ready   chan struct{}
	granted bool
}

func newLLMAdmission(limit, queueLimit int) *llmAdmission {
	if limit <= 0 {
		return nil
	}
	if limit > maxLLMMaxConcurrentRequests {
		limit = maxLLMMaxConcurrentRequests
	}
	if queueLimit < 0 {
		queueLimit = 0
	}
	if queueLimit > maxLLMAdmissionQueueLimit {
		queueLimit = maxLLMAdmissionQueueLimit
	}
	return &llmAdmission{limit: limit, queueLimit: queueLimit}
}

func llmAdmissionFromEnv() *llmAdmission {
	limit := int(readLLMEnvIntWithDefault("ADMX_LLM_MAX_CONCURRENT_REQUESTS", maxLLMMaxConcurrentRequests, defaultLLMMaxConcurrentRequests))
	if limit <= 0 {
		return nil
	}
	queueLimit := int(readLLMEnvIntWithDefault("ADMX_LLM_ADMISSION_QUEUE_LIMIT", maxLLMAdmissionQueueLimit, defaultLLMAdmissionQueueLimit))
	return newLLMAdmission(limit, queueLimit)
}

var (
	sharedLLMAdmissionOnce sync.Once
	sharedLLMAdmission     *llmAdmission
)

func sharedLLMAdmissionFromEnv() *llmAdmission {
	sharedLLMAdmissionOnce.Do(func() {
		sharedLLMAdmission = llmAdmissionFromEnv()
	})
	return sharedLLMAdmission
}

// acquire 返回释放函数、排队时长和错误。队列满返回可分类的 rate_limit 错误，
// 由既有单层重试策略决定是否重放；此时尚未发送供应商请求。
func (a *llmAdmission) acquire(ctx context.Context) (func(), time.Duration, error) {
	if a == nil || a.limit <= 0 {
		return func() {}, 0, nil
	}
	started := time.Now()
	a.mu.Lock()
	if a.active < a.limit {
		a.active++
		a.mu.Unlock()
		return a.release, 0, nil
	}
	if len(a.queue) >= a.queueLimit {
		a.mu.Unlock()
		return nil, 0, &LLMError{Kind: ErrorKindRateLimit, Code: "admission_queue_full", Message: "llm admission queue full"}
	}
	waiter := &llmAdmissionWaiter{ready: make(chan struct{})}
	a.queue = append(a.queue, waiter)
	a.mu.Unlock()

	select {
	case <-ctx.Done():
		a.mu.Lock()
		if waiter.granted {
			a.releaseLocked()
		} else {
			a.removeWaiterLocked(waiter)
		}
		a.mu.Unlock()
		return nil, time.Since(started), ctx.Err()
	case <-waiter.ready:
		return a.release, time.Since(started), nil
	}
}

func (a *llmAdmission) release() {
	a.mu.Lock()
	a.releaseLocked()
	a.mu.Unlock()
}

func (a *llmAdmission) releaseLocked() {
	if len(a.queue) > 0 {
		waiter := a.queue[0]
		a.queue = a.queue[1:]
		waiter.granted = true
		close(waiter.ready)
		return
	}
	if a.active > 0 {
		a.active--
	}
}

func (a *llmAdmission) removeWaiterLocked(waiter *llmAdmissionWaiter) {
	for i, candidate := range a.queue {
		if candidate == waiter {
			a.queue = append(a.queue[:i], a.queue[i+1:]...)
			return
		}
	}
}

func (a *llmAdmission) snapshot() (active, queued int) {
	if a == nil {
		return 0, 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.active, len(a.queue)
}
