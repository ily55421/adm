package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
)

const maxRepeatedToolCalls = 8

// repeatedCallGuard 限制一轮中相同工具签名的重试豁免次数。
type repeatedCallGuard struct {
	mu     sync.Mutex
	counts map[string]int
}

func newRepeatedCallGuard() *repeatedCallGuard {
	return &repeatedCallGuard{counts: make(map[string]int)}
}

func (g *repeatedCallGuard) allow(name string, args map[string]any, pendingJobWait bool) bool {
	if name != "job_output" || !pendingJobWait {
		return true
	}
	if wait, ok := args["wait"].(bool); ok && !wait {
		return true
	}
	// 缺省 wait=true 与显式 true 相同，默认和边界 timeout 也归一化。
	normalized := make(map[string]any, len(args)+2)
	for key, value := range args {
		normalized[key] = value
	}
	normalized["wait"] = true
	normalized["timeout"] = int(jobOutputTimeout(args).Seconds())
	payload, err := json.Marshal(normalized)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(payload)
	key := hex.EncodeToString(sum[:])
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts == nil {
		g.counts = make(map[string]int)
	}
	g.counts[key]++
	return g.counts[key] <= maxRepeatedToolCalls
}

const repeatedToolCallLimitMessage = "Repeated job_output wait limit reached after 8 identical calls while the job is still running."
