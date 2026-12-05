package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// ErrorKind 只由状态码、精确机器码或网络错误类型决定，未知错误使用空值。
type ErrorKind string

const (
	ErrorKindRateLimit      ErrorKind = "rate_limit"
	ErrorKindQuota          ErrorKind = "quota"
	ErrorKindAuth           ErrorKind = "auth"
	ErrorKindTransient      ErrorKind = "transient"
	ErrorKindInvalidRequest ErrorKind = "invalid_request"
)

// LLMError 保留用于策略判断的字段，以及兼容既有错误展示和降档判断的文本。
type LLMError struct {
	Kind          ErrorKind
	StatusCode    int
	Code          string
	RetryAfter    time.Duration
	RetryAfterSet bool
	Message       string
	Cause         error
}

func (e *LLMError) Error() string {
	if e == nil {
		return "LLM error: <nil>"
	}
	message := e.Message
	if message == "" && e.Cause != nil {
		message = e.Cause.Error()
	}
	message = boundedLLMErrorMessage(message)
	if e.StatusCode != 0 {
		return fmt.Sprintf("LLM HTTP %d: %s", e.StatusCode, message)
	}
	return "LLM error: " + message
}

func (e *LLMError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func newLLMHTTPError(status int, headers http.Header, body []byte) *LLMError {
	kind, code := llmErrorSignals(status, llmBodyErrorCodes(body, 0), false)
	retryAfter, retryAfterSet := parseLLMRetryAfter(headers, time.Now())
	return &LLMError{
		Kind:          kind,
		StatusCode:    status,
		Code:          code,
		RetryAfter:    retryAfter,
		RetryAfterSet: retryAfterSet,
		Message:       boundedLLMErrorMessage(string(body)),
	}
}

func newLLMChunkError(code, kind, message string) *LLMError {
	errorKind, selectedCode := llmErrorSignals(0, []string{code, kind}, false)
	return &LLMError{
		Kind:    errorKind,
		Code:    selectedCode,
		Message: boundedLLMErrorMessage(message),
	}
}

func classifyLLMError(err error) ErrorKind {
	if err == nil || errors.Is(err, context.Canceled) {
		return ""
	}
	var llmErr *LLMError
	if errors.As(err, &llmErr) && llmErr != nil {
		// 构造器已综合 code/type；单个 Code 字段不能重建全部信号。
		if llmErrorKindPriority(llmErr.Kind) != 0 {
			return llmErr.Kind
		}
		kind, _ := llmErrorSignals(llmErr.StatusCode, []string{llmErr.Code}, isLLMNetworkError(err))
		if kind != "" {
			return kind
		}
		return classifyLLMError(llmErr.Cause)
	}
	if isLLMNetworkError(err) {
		return ErrorKindTransient
	}
	return ""
}

func llmErrorKindPriority(kind ErrorKind) int {
	switch kind {
	case ErrorKindQuota:
		return 5
	case ErrorKindRateLimit:
		return 4
	case ErrorKindAuth:
		return 3
	case ErrorKindTransient:
		return 2
	case ErrorKindInvalidRequest:
		return 1
	default:
		return 0
	}
}

func llmMachineCodeKind(code string) ErrorKind {
	// 只比较完整机器码，不做大小写转换，也不搜索 message 或其他文本。
	switch code {
	case "insufficient_quota", "quota_exceeded", "quota_error", "billing", "billing_error",
		"billing_not_active", "billing_hard_limit_reached", "billing_limit_reached",
		"insufficient_funds", "insufficient_credits", "insufficient_balance",
		"credit_balance_too_low", "out_of_credits", "out_of_budget", "budget_exceeded":
		return ErrorKindQuota
	case "rate_limit", "rate_limit_error", "rate_limit_exceeded", "too_many_requests",
		"throttled", "throttling", "throttling_exception", "ThrottlingException", "TooManyRequestsException":
		return ErrorKindRateLimit
	case "auth_error", "authentication_error", "authentication_failed", "invalid_api_key",
		"invalid_token", "expired_token", "unauthorized", "forbidden", "permission_denied",
		"permission_error", "access_denied":
		return ErrorKindAuth
	case "transient_error", "server_error", "internal_error", "internal_server_error", "api_error",
		"overloaded_error", "overloaded", "service_unavailable", "temporarily_unavailable",
		"request_timeout", "timeout", "ECONNRESET", "ECONNREFUSED", "ECONNABORTED",
		"ETIMEDOUT", "EPIPE", "ENETUNREACH", "EHOSTUNREACH", "EAI_AGAIN":
		return ErrorKindTransient
	case "invalid_request", "invalid_request_error", "invalid_argument", "bad_request",
		"context_length_exceeded", "model_not_found", "not_found_error", "unsupported_parameter",
		"unsupported_value", "content_policy_violation":
		return ErrorKindInvalidRequest
	default:
		return ""
	}
}

func llmErrorSignals(status int, codes []string, network bool) (ErrorKind, string) {
	var kind ErrorKind
	var selectedCode string
	for _, code := range codes {
		if code == "" || code == "error" {
			continue
		}
		if selectedCode == "" {
			selectedCode = code
		}
		if codeKind := llmMachineCodeKind(code); llmErrorKindPriority(codeKind) > llmErrorKindPriority(kind) {
			kind, selectedCode = codeKind, code
		}
	}
	var statusKind ErrorKind
	switch {
	case status == http.StatusPaymentRequired:
		statusKind = ErrorKindQuota
	case status == http.StatusTooManyRequests:
		statusKind = ErrorKindRateLimit
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		statusKind = ErrorKindAuth
	case status == http.StatusRequestTimeout || status == http.StatusConflict || status >= 500 && status < 600 || network:
		statusKind = ErrorKindTransient
	case status >= 400 && status < 500:
		statusKind = ErrorKindInvalidRequest
	}
	if llmErrorKindPriority(statusKind) > llmErrorKindPriority(kind) {
		kind = statusKind
	}
	return kind, selectedCode
}

// 根对象的深度为 0，最多深入三次 error 或 JSON 字符串包装。
func llmBodyErrorCodes(body []byte, depth int) []string {
	if depth > 3 || len(body) == 0 {
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil {
		var encoded string
		if json.Unmarshal(body, &encoded) == nil {
			return llmBodyErrorCodes([]byte(encoded), depth+1)
		}
		return nil
	}
	var codes []string
	for _, key := range []string{"code", "type"} {
		var code string
		if json.Unmarshal(object[key], &code) == nil && code != "" && code != "error" {
			codes = append(codes, code)
		}
	}
	return append(codes, llmBodyErrorCodes(object["error"], depth+1)...)
}

const llmErrorMessageLimit = 4000 // 字节数上限，保留完整 UTF-8 字符。

func boundedLLMErrorMessage(message string) string {
	message = strings.TrimSpace(message)
	var result strings.Builder
	result.Grow(min(len(message), llmErrorMessageLimit))
	for _, r := range message {
		if result.Len()+utf8.RuneLen(r) > llmErrorMessageLimit {
			break
		}
		result.WriteRune(r)
	}
	return result.String()
}

func isLLMNetworkError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	for _, target := range []error{
		context.DeadlineExceeded, io.EOF, io.ErrUnexpectedEOF, net.ErrClosed,
		syscall.ECONNRESET, syscall.ECONNABORTED, syscall.ECONNREFUSED, syscall.ETIMEDOUT,
		syscall.EPIPE, syscall.ENETDOWN, syscall.ENETUNREACH, syscall.EHOSTUNREACH,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	var networkErr net.Error
	if errors.As(err, &networkErr) && (networkErr.Timeout() || networkErr.Temporary()) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return false // 永久 DNS 错误没有重试信号。
	}
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr != nil
}

func parseLLMRetryAfter(headers http.Header, now time.Time) (time.Duration, bool) {
	for _, value := range llmRetryHeaderValues(headers, "retry-after-ms") {
		if delay, ok := parseLLMRetryDelay(value, time.Millisecond); ok {
			return delay, true
		}
	}
	for _, value := range llmRetryHeaderValues(headers, "Retry-After") {
		if delay, ok := parseLLMRetryDelay(value, time.Second); ok {
			return delay, true
		}
		when, err := http.ParseTime(strings.TrimSpace(value))
		if err != nil {
			continue
		}
		if !when.After(now) {
			return 0, true
		}
		delay := when.Sub(now)
		if now.Add(delay).Before(when) {
			continue // time.Time.Sub 会饱和，不能把溢出当成合法延迟。
		}
		return delay, true
	}
	return 0, false
}

func llmRetryHeaderValues(headers http.Header, name string) []string {
	if values, ok := headers[http.CanonicalHeaderKey(name)]; ok {
		return values
	}
	for key, values := range headers {
		if strings.EqualFold(key, name) {
			return values
		}
	}
	return nil
}

func parseLLMRetryDelay(value string, unit time.Duration) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" || strings.HasPrefix(value, "-") {
		return 0, false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r == '.' || r == 'e' || r == 'E' || r == '+' || r == '-') {
			return 0, false
		}
	}
	amount, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(amount) || math.IsInf(amount, 0) || amount < 0 {
		return 0, false
	}
	if amount == 0 {
		return 0, true
	}
	// 精确比较边界，避免 float64 把最大合法 duration 舍入到溢出值。
	amountExact, ok := new(big.Rat).SetString(value)
	if !ok {
		return 0, false
	}
	nanoseconds := amountExact.Mul(amountExact, big.NewRat(int64(unit), 1))
	if nanoseconds.Cmp(big.NewRat(1<<63-1, 1)) > 0 {
		return 0, false
	}
	whole := new(big.Int).Quo(nanoseconds.Num(), nanoseconds.Denom())
	return time.Duration(whole.Int64()), true
}
