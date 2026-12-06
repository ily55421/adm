package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type LLMClient struct {
	BaseURL      string
	APIKey       string
	Model        string
	hc           *http.Client
	StreamPolicy streamPolicy
	RetryPolicy  llmRetryPolicy
	admission    *llmAdmission
}

type acceptedReasoningEffort struct {
	requested string
	effort    string
}

var reasoningEffortCacheMu sync.RWMutex
var reasoningEffortCache = map[string]acceptedReasoningEffort{}

// LLMClient 是 openai-compat /chat/completions 的流式客户端。
// 覆盖 admAgent 的 "openai-compat" provider 形态（本机全部 provider 均为此类型）。

// NewLLMClient 建立客户端。
func NewLLMClient(baseURL, apiKey, model string) *LLMClient {
	return &LLMClient{
		BaseURL:      strings.TrimRight(baseURL, "/"),
		APIKey:       apiKey,
		Model:        model,
		StreamPolicy: streamPolicyFromEnv(),
		RetryPolicy:  llmRetryPolicyFromEnv(),
		admission:    sharedLLMAdmissionFromEnv(),
		hc: &http.Client{
			Timeout: 0, // 由调用方 ctx 控制
			Transport: &http.Transport{
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          4,
				MaxIdleConnsPerHost:   4,
				IdleConnTimeout:       90 * time.Second,
				DisableCompression:    false,
				MaxConnsPerHost:       4,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: time.Duration(readLLMEnvIntWithDefault("ADMX_LLM_RESPONSE_HEADER_TIMEOUT_MS", 86400000, defaultLLMResponseHeaderTimeoutMS)) * time.Millisecond,
			},
		},
	}
}

// NewLLMClientWithProxy 在保留连接池配置的同时应用工作区代理。
func NewLLMClientWithProxy(baseURL, apiKey, model, proxyURL string) *LLMClient {
	client := NewLLMClient(baseURL, apiKey, model)
	if transport, ok := client.hc.Transport.(*http.Transport); ok {
		if parsed, err := url.Parse(proxyURL); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return client
}

func (c *LLMClient) admissionLimiter() *llmAdmission {
	if c.admission != nil {
		return c.admission
	}
	return sharedLLMAdmissionFromEnv()
}

type LLMOptions struct {
	Temperature          *float64
	TopP                 *float64
	ReasoningEffort      string
	ReasoningLevels      []string
	Tools                []LLMTool
	MaxTokens            int64
	SupportsFinishReason *bool
	ToolsExecuted        bool
	OnStreamEnd          func(StreamObservation)
	OnRetry              func(error) error
}

// StreamDelta 是流式响应中的一个增量。
type StreamDelta struct {
	Reasoning string // reasoning_content / reasoning 增量
	Content   string // 正文增量
	// 工具调用增量（按 index 聚合）
	ToolIndex    int
	ToolID       string
	ToolName     string
	ToolArgs     string
	FinishReason string
	// Usage（供应商快照，可能为空）
	PromptTokens       int64
	CompletionTokens   int64
	CachedPromptTokens *int64 // nil 表示缺失或无效；指向 0 表示供应商明确返回 0
	HasUsage           bool
}

// chatRequest 是 /chat/completions 请求体。
type chatRequest struct {
	Model           string       `json:"model"`
	Messages        []LLMMessage `json:"messages"`
	Tools           []LLMTool    `json:"tools,omitempty"`
	ToolChoice      any          `json:"tool_choice,omitempty"`
	Stream          bool         `json:"stream"`
	StreamOptions   *streamOpt   `json:"stream_options,omitempty"`
	Temperature     *float64     `json:"temperature,omitempty"`
	TopP            *float64     `json:"top_p,omitempty"`
	MaxTokens       *int64       `json:"max_tokens,omitempty"`
	ReasoningEffort string       `json:"reasoning_effort,omitempty"`
}

type streamOpt struct {
	IncludeUsage bool `json:"include_usage"`
}

// chatChunk 是流式响应块。
type chatChunk struct {
	Choices []struct {
		Delta struct {
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			Content          string `json:"content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id,omitempty"`
				Type     string `json:"type,omitempty"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens         *int64 `json:"prompt_tokens"`
		CompletionTokens     *int64 `json:"completion_tokens"`
		PromptCacheHitTokens *int64 `json:"prompt_cache_hit_tokens"`
		PromptTokensDetails  *struct {
			CachedTokens *int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error"`
}

func isReasoningEffortRejection(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "thinking_mode_unsupported") {
		return false
	}
	if !strings.Contains(message, "reasoning_effort") {
		return false
	}
	return strings.Contains(message, "unsupported") || strings.Contains(message, "not support") || strings.Contains(message, "not allowed") || strings.Contains(message, "unrecognized")
}

func reasoningEffortFallbacks(requested string, levels []string) []string {
	if requested == "" || requested == "off" || requested == "none" || len(levels) == 0 {
		return nil
	}
	order := []string{"none", "low", "medium", "high"}
	allowed := map[string]bool{}
	for _, level := range levels {
		allowed[level] = true
	}
	index := -1
	for i, level := range order {
		if level == requested {
			index = i
			break
		}
	}
	if index < 0 {
		return nil
	}
	out := make([]string, 0, index)
	for candidate := index - 1; candidate >= 0; candidate-- {
		if allowed[order[candidate]] {
			out = append(out, order[candidate])
		}
	}
	return out
}

func (c *LLMClient) effortCacheKey() string {
	keyHash := sha256.Sum256([]byte(c.APIKey))
	return c.BaseURL + "\x00" + c.Model + "\x00" + hex.EncodeToString(keyHash[:])
}

func (c *LLMClient) cachedReasoningEffort(requested string) (string, bool) {
	reasoningEffortCacheMu.RLock()
	cached, ok := reasoningEffortCache[c.effortCacheKey()]
	reasoningEffortCacheMu.RUnlock()
	return cached.effort, ok && cached.requested == requested
}

func (c *LLMClient) cacheReasoningEffort(requested, effort string) {
	reasoningEffortCacheMu.Lock()
	reasoningEffortCache[c.effortCacheKey()] = acceptedReasoningEffort{requested: requested, effort: effort}
	reasoningEffortCacheMu.Unlock()
}

func hasStreamOutput(delta StreamDelta) bool {
	return delta.Reasoning != "" || delta.Content != "" || delta.ToolID != "" || delta.ToolName != "" || delta.ToolArgs != "" || delta.FinishReason != ""
}

func reasoningLevelDeclared(level string, levels []string) bool {
	for _, declared := range levels {
		if declared == level {
			return true
		}
	}
	return false
}

// Stream 只在没有任何输出且未执行工具时重放。档位降级与通用重试共用一个循环。
func (c *LLMClient) Stream(ctx context.Context, msgs []LLMMessage, opts LLMOptions, fn func(StreamDelta) error) (int64, int64, error) {
	requested := opts.ReasoningEffort
	eligible := requested != "" && requested != "off" && requested != "none" && reasoningLevelDeclared(requested, opts.ReasoningLevels)
	used := requested
	if eligible {
		if cached, ok := c.cachedReasoningEffort(requested); ok && reasoningLevelDeclared(cached, opts.ReasoningLevels) {
			used = cached
		}
	}
	fallbacks := reasoningEffortFallbacks(used, opts.ReasoningLevels)
	budget := llmRetryBudget{}
	for {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		attemptOpts := opts
		attemptOpts.ReasoningEffort = used
		emitted, callbackFailed := false, false
		prompt, completion, err := c.streamOnce(ctx, msgs, attemptOpts, func(delta StreamDelta) error {
			emitted = emitted || hasStreamOutput(delta)
			callbackErr := fn(delta)
			callbackFailed = callbackFailed || callbackErr != nil
			return callbackErr
		})
		if ctx.Err() != nil {
			return prompt, completion, ctx.Err()
		}
		if err == nil {
			if eligible && used != requested {
				c.cacheReasoningEffort(requested, used)
			}
			return prompt, completion, nil
		}
		if emitted || callbackFailed || opts.ToolsExecuted {
			return prompt, completion, err
		}
		delay := time.Duration(0)
		if eligible && isReasoningEffortRejection(err) && len(fallbacks) > 0 {
			used, fallbacks = fallbacks[0], fallbacks[1:]
		} else {
			// 截断观测尚未收紧时，禁止通用重放；保持默认行为。
			if !c.StreamPolicy.StrictTerminal {
				return prompt, completion, err
			}
			var retry bool
			var terminalErr error
			delay, retry, terminalErr = budget.next(err, c.RetryPolicy, time.Now())
			if !retry {
				return prompt, completion, terminalErr
			}
		}
		if waitErr := waitLLMRetry(ctx, delay); waitErr != nil {
			return prompt, completion, waitErr
		}
		// 钩子必须完成失败尝试的持久化和上下文隔离，才允许发送下一次请求。
		if opts.OnRetry != nil {
			if retryErr := opts.OnRetry(err); retryErr != nil {
				return prompt, completion, fmt.Errorf("%w (prepare retry: %v)", err, retryErr)
			}
		}
	}
}

func (c *LLMClient) streamOnce(ctx context.Context, msgs []LLMMessage, opts LLMOptions, fn func(StreamDelta) error) (promptTok, completionTok int64, err error) {
	release, admissionWait, err := c.admissionLimiter().acquire(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer release()
	if admissionWait > 0 {
		slog().Printf("INFO llm.admission: request admitted evt=llm.admission.wait wait_ms=%d", admissionWait.Milliseconds())
	}
	state := streamObservationState{started: time.Now()}
	reqCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer func() {
		// 父 context 的取消优先于同时发生的 watchdog，不把用户取消记成故障。
		if ctx.Err() != nil {
			err = ctx.Err()
			state.signal, state.outcome = "cancel", "aborted"
		} else {
			var stalled *LLMError
			if cause := context.Cause(reqCtx); errors.As(cause, &stalled) && stalled.Code == "stream_idle_timeout" {
				err = cause
				state.signal, state.outcome = "timeout", "stalled"
			}
		}
		if opts.OnStreamEnd != nil {
			observation := state.snapshot(c.StreamPolicy, err)
			if observation.StreamOutcome == "aborted" {
				observation.ErrorKind = ""
			}
			opts.OnStreamEnd(observation)
		}
	}()
	req := chatRequest{Model: c.Model, Messages: msgs, Tools: opts.Tools, Stream: true,
		StreamOptions: &streamOpt{IncludeUsage: true}, Temperature: opts.Temperature, TopP: opts.TopP}
	if opts.ReasoningEffort != "" && opts.ReasoningEffort != "off" {
		req.ReasoningEffort = opts.ReasoningEffort
	}
	if opts.MaxTokens > 0 {
		req.MaxTokens = &opts.MaxTokens
	}
	body, err := json.Marshal(req)
	if err != nil {
		return 0, 0, err
	}
	httpReq, err := http.NewRequestWithContext(reqCtx, "POST", c.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.hc.Do(httpReq)
	if err != nil {
		return 0, 0, fmt.Errorf("LLM 请求失败: %w", err)
	}
	// context.AfterFunc 的关闭不阻塞调用线程；取消后不再同步等待 Body.Close。
	stopClose := context.AfterFunc(reqCtx, func() { _ = resp.Body.Close() })
	defer func() {
		if stopClose() {
			_ = resp.Body.Close()
		}
	}()
	watchdog := newStreamWatchdog(c.StreamPolicy, cancel)
	defer watchdog.stop()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return 0, 0, newLLMHTTPError(resp.StatusCode, resp.Header, data)
	}
	sawFinish := false
	br := bufio.NewReaderSize(resp.Body, 64<<10)
	for {
		if err := reqCtx.Err(); err != nil {
			return promptTok, completionTok, err
		}
		line, readErr := br.ReadString('\n')
		if line != "" {
			trimmed := strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if payload == "[DONE]" {
					state.progress(time.Now())
					state.signal, state.outcome = "done", "complete"
					return promptTok, completionTok, nil
				}
				var chunk chatChunk
				if payload != "" && json.Unmarshal([]byte(payload), &chunk) == nil {
					if chunk.Error != nil {
						state.signal = "error_chunk"
						code, _ := chunk.Error.Code.(string)
						return promptTok, completionTok, newLLMChunkError(code, chunk.Error.Type, chunk.Error.Message)
					}
					usage := StreamDelta{}
					if u := chunk.Usage; u != nil && u.PromptTokens != nil && u.CompletionTokens != nil && *u.PromptTokens >= 0 && *u.CompletionTokens >= 0 {
						usage.HasUsage = true
						usage.PromptTokens, usage.CompletionTokens = *u.PromptTokens, *u.CompletionTokens
						cached := u.PromptCacheHitTokens
						if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens != nil {
							cached = u.PromptTokensDetails.CachedTokens
						}
						if cached != nil && *cached >= 0 && *cached <= usage.PromptTokens {
							usage.CachedPromptTokens = cached
						}
						promptTok, completionTok = usage.PromptTokens, usage.CompletionTokens
					}
					progress := usage.HasUsage
					for _, ch := range chunk.Choices {
						if ch.Delta.Content != "" || ch.Delta.Reasoning != "" || ch.Delta.ReasoningContent != "" || deref(ch.FinishReason) != "" {
							progress = true
						}
						if deref(ch.FinishReason) != "" {
							sawFinish = true
						}
						for _, tc := range ch.Delta.ToolCalls {
							if tc.ID != "" || tc.Function.Name != "" || tc.Function.Arguments != "" {
								progress = true
							}
						}
					}
					if progress {
						state.progress(time.Now())
						watchdog.progress()
					}
					for _, ch := range chunk.Choices {
						d := StreamDelta{Reasoning: ch.Delta.ReasoningContent, Content: ch.Delta.Content, FinishReason: deref(ch.FinishReason)}
						if d.Reasoning == "" {
							d.Reasoning = ch.Delta.Reasoning
						}
						if len(ch.Delta.ToolCalls) == 0 {
							if err := fn(d); err != nil {
								return promptTok, completionTok, err
							}
							continue
						}
						if d.Content != "" || d.Reasoning != "" {
							if err := fn(d); err != nil {
								return promptTok, completionTok, err
							}
						}
						for i, tc := range ch.Delta.ToolCalls {
							td := StreamDelta{ToolIndex: tc.Index, ToolID: tc.ID, ToolName: tc.Function.Name, ToolArgs: tc.Function.Arguments}
							if i == len(ch.Delta.ToolCalls)-1 {
								td.FinishReason = d.FinishReason
							}
							if err := fn(td); err != nil {
								return promptTok, completionTok, err
							}
						}
					}
					if usage.HasUsage {
						if err := fn(usage); err != nil {
							return promptTok, completionTok, err
						}
					}
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				if sawFinish {
					state.signal, state.outcome = "finish_reason", "complete"
					return promptTok, completionTok, nil
				}
				state.signal, state.outcome = "eof_only", "truncated"
				if c.StreamPolicy.StrictTerminal && (opts.SupportsFinishReason == nil || *opts.SupportsFinishReason) {
					return promptTok, completionTok, &LLMError{Kind: ErrorKindTransient, Code: "stream_incomplete", Message: "stream_incomplete: provider stream ended without a terminal signal"}
				}
				return promptTok, completionTok, nil
			}
			return promptTok, completionTok, readErr
		}
	}
}

// NonStream 做一次非流式补全（决策轮等简单场景）。
func (c *LLMClient) NonStream(ctx context.Context, msgs []LLMMessage, opts LLMOptions) (text string, reasoning string, promptTok, completionTok int64, err error) {
	req := chatRequest{
		Model:       c.Model,
		Messages:    msgs,
		Temperature: opts.Temperature,
		TopP:        opts.TopP,
	}
	if opts.ReasoningEffort != "" && opts.ReasoningEffort != "off" {
		req.ReasoningEffort = opts.ReasoningEffort
	}
	if opts.MaxTokens > 0 {
		req.MaxTokens = &opts.MaxTokens
	}
	body, _ := json.Marshal(req)
	httpReq, err := http.NewRequestWithContext(ctx, "POST", c.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", "", 0, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.hc.Do(httpReq)
	if err != nil {
		return "", "", 0, 0, fmt.Errorf("LLM 请求失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return "", "", 0, 0, newLLMHTTPError(resp.StatusCode, resp.Header, data)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&out); err != nil {
		return "", "", 0, 0, err
	}
	for _, ch := range out.Choices {
		text += ch.Message.Content
		reasoning += ch.Message.ReasoningContent
	}
	return text, reasoning, out.Usage.PromptTokens, out.Usage.CompletionTokens, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// estimateTokens 粗估 token 数（usage 缺失时的兜底；真实 server 有同名的
// EstimatedUsage 语义）。经验值：ASCII ≈ 4 字节/token，CJK ≈ 1.5 字/token。
func estimateTokens(s string) int64 {
	var ascii, cjk int
	for _, r := range s {
		if r < 0x80 {
			ascii++
		} else {
			cjk++
		}
	}
	return int64(ascii/4 + cjk*2/3 + 1)
}
