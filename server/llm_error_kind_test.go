package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestLLMHTTPErrorKindPriority(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		kind   ErrorKind
		code   string
	}{
		{"quota beats 429", 429, `{"error":{"code":"insufficient_quota","type":"rate_limit_error"}}`, ErrorKindQuota, "insufficient_quota"},
		{"quota type beats rate code", 429, `{"code":"rate_limit_exceeded","error":{"type":"billing"}}`, ErrorKindQuota, "billing"},
		{"quota beats auth", 401, `{"code":"quota_exceeded"}`, ErrorKindQuota, "quota_exceeded"},
		{"payment beats rate code", 402, `{"code":"rate_limit_exceeded"}`, ErrorKindQuota, "rate_limit_exceeded"},
		{"payment beats auth code", 402, `{"type":"authentication_error"}`, ErrorKindQuota, "authentication_error"},
		{"429 beats auth code", 429, `{"type":"authentication_error"}`, ErrorKindRateLimit, "authentication_error"},
		{"rate code beats auth status", 403, `{"code":"rate_limit_exceeded"}`, ErrorKindRateLimit, "rate_limit_exceeded"},
		{"rate type beats server status", 503, `{"error":{"type":"rate_limit_error"}}`, ErrorKindRateLimit, "rate_limit_error"},
		{"auth code beats server status", 500, `{"code":"invalid_api_key"}`, ErrorKindAuth, "invalid_api_key"},
		{"401 beats transient code", 401, `{"code":"server_error"}`, ErrorKindAuth, "server_error"},
		{"403", 403, `{"message":"arbitrary"}`, ErrorKindAuth, ""},
		{"408 beats invalid code", 408, `{"type":"invalid_request_error"}`, ErrorKindTransient, "invalid_request_error"},
		{"409", 409, `{}`, ErrorKindTransient, ""},
		{"500", 500, `upstream unavailable`, ErrorKindTransient, ""},
		{"599", 599, ``, ErrorKindTransient, ""},
		{"transient code beats 400", 400, `{"code":"overloaded_error"}`, ErrorKindTransient, "overloaded_error"},
		{"other 400", 400, `{"error":{"message":"bad input"}}`, ErrorKindInvalidRequest, ""},
		{"other 404", 404, `{"code":"custom_provider_code"}`, ErrorKindInvalidRequest, "custom_provider_code"},
		{"other 499", 499, ``, ErrorKindInvalidRequest, ""},
		{"200 unknown", 200, `{"code":"custom_provider_code"}`, "", "custom_provider_code"},
		{"302 unknown", 302, ``, "", ""},
		{"600 unknown", 600, ``, "", ""},
		{"zero unknown", 0, ``, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := newLLMHTTPError(tc.status, nil, []byte(tc.body))
			if err.Kind != tc.kind || err.Code != tc.code || err.StatusCode != tc.status {
				t.Fatalf("error fields = %#v, want kind=%q code=%q status=%d", err, tc.kind, tc.code, tc.status)
			}
			if got := classifyLLMError(fmt.Errorf("wrapped: %w", err)); got != tc.kind {
				t.Errorf("wrapped kind = %q, want %q", got, tc.kind)
			}
		})
	}
}

func TestLLMHTTPErrorCodeSources(t *testing.T) {
	encodedBody, err := json.Marshal(`{"error":{"code":"insufficient_quota"}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body string
		kind ErrorKind
		code string
	}{
		{"root code", `{"code":"rate_limit_exceeded"}`, ErrorKindRateLimit, "rate_limit_exceeded"},
		{"root type", `{"type":"authentication_error"}`, ErrorKindAuth, "authentication_error"},
		{"nested error", `{"error":{"code":"billing"}}`, ErrorKindQuota, "billing"},
		{"three nested errors", `{"error":{"error":{"error":{"type":"rate_limit_error"}}}}`, ErrorKindRateLimit, "rate_limit_error"},
		{"four nested errors ignored", `{"error":{"error":{"error":{"error":{"code":"insufficient_quota"}}}}}`, "", ""},
		{"JSON string body", string(encodedBody), ErrorKindQuota, "insufficient_quota"},
		{"JSON string error", `{"error":"{\"code\":\"insufficient_quota\"}"}`, ErrorKindQuota, "insufficient_quota"},
		{"generic type ignored", `{"type":"error","error":{"code":"insufficient_quota"}}`, ErrorKindQuota, "insufficient_quota"},
		{"generic type alone", `{"type":"error"}`, "", ""},
		{"unknown root does not mask known nested code", `{"code":"unknown","error":{"type":"overloaded_error"}}`, ErrorKindTransient, "overloaded_error"},
		{"message is not code", `{"message":"insufficient_quota rate_limit_exceeded invalid_api_key ECONNRESET"}`, "", ""},
		{"nested message is not code", `{"error":{"message":"insufficient_quota","type":"error"}}`, "", ""},
		{"message object is not traversed", `{"message":{"code":"insufficient_quota"}}`, "", ""},
		{"message JSON is not decoded", `{"message":"{\"code\":\"insufficient_quota\"}"}`, "", ""},
		{"other objects are not traversed", `{"details":{"code":"insufficient_quota"}}`, "", ""},
		{"plain error string is not code", `{"error":"insufficient_quota"}`, "", ""},
		{"code object ignored", `{"code":{"code":"insufficient_quota"}}`, "", ""},
		{"numeric code ignored", `{"code":429}`, "", ""},
		{"array ignored", `[{"code":"insufficient_quota"}]`, "", ""},
		{"null ignored", `null`, "", ""},
		{"invalid JSON ignored", `{"code":"insufficient_quota"`, "", ""},
		{"substring is not exact", `{"code":"prefix_insufficient_quota_suffix"}`, "", "prefix_insufficient_quota_suffix"},
		{"code does not contain message", `{"code":"error: insufficient_quota"}`, "", "error: insufficient_quota"},
		{"case must match", `{"code":"INSUFFICIENT_QUOTA"}`, "", "INSUFFICIENT_QUOTA"},
		{"whitespace must match", `{"code":" insufficient_quota "}`, "", " insufficient_quota "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := newLLMHTTPError(200, nil, []byte(tc.body))
			if err.Kind != tc.kind || err.Code != tc.code {
				t.Fatalf("kind=%q code=%q, want kind=%q code=%q", err.Kind, err.Code, tc.kind, tc.code)
			}
		})
	}
	// 展示文本截断不能掩盖响应体后面的结构化机器码。
	body := `{"message":"` + strings.Repeat("x", llmErrorMessageLimit+100) + `","error":{"code":"insufficient_quota"}}`
	if err := newLLMHTTPError(429, nil, []byte(body)); err.Kind != ErrorKindQuota {
		t.Fatalf("code after display limit was lost: %#v", err)
	}
}

func TestLLMChunkErrorKind(t *testing.T) {
	for _, tc := range []struct {
		code     string
		typeCode string
		kind     ErrorKind
		selected string
	}{
		{"insufficient_quota", "rate_limit_error", ErrorKindQuota, "insufficient_quota"},
		{"rate_limit_exceeded", "billing", ErrorKindQuota, "billing"},
		{"", "rate_limit_error", ErrorKindRateLimit, "rate_limit_error"},
		{"invalid_api_key", "server_error", ErrorKindAuth, "invalid_api_key"},
		{"", "overloaded_error", ErrorKindTransient, "overloaded_error"},
		{"ECONNRESET", "error", ErrorKindTransient, "ECONNRESET"},
		{"", "invalid_request_error", ErrorKindInvalidRequest, "invalid_request_error"},
		{"custom", "error", "", "custom"},
		{"", "error", "", ""},
		{"", "", "", ""},
	} {
		t.Run(tc.code+"/"+tc.typeCode, func(t *testing.T) {
			err := newLLMChunkError(tc.code, tc.typeCode, "insufficient_quota rate_limit_exceeded arbitrary message")
			if err.Kind != tc.kind || classifyLLMError(err) != tc.kind || err.Code != tc.selected || err.StatusCode != 0 {
				t.Fatalf("chunk error = %#v, want kind=%q code=%q", err, tc.kind, tc.selected)
			}
		})
	}
}

type llmKindTestNetworkError struct {
	timeout   bool
	temporary bool
}

func (e llmKindTestNetworkError) Error() string   { return "arbitrary network text" }
func (e llmKindTestNetworkError) Timeout() bool   { return e.timeout }
func (e llmKindTestNetworkError) Temporary() bool { return e.temporary }

func TestClassifyLLMErrorNetworkAndCancellation(t *testing.T) {
	canceledRateLimit := newLLMHTTPError(429, nil, nil)
	canceledRateLimit.Cause = fmt.Errorf("canceled: %w", context.Canceled)
	var nilLLMError *LLMError
	for _, tc := range []struct {
		name string
		err  error
		kind ErrorKind
	}{
		{"nil", nil, ""},
		{"typed nil", nilLLMError, ""},
		{"text is not HTTP metadata", errors.New("LLM HTTP 429: insufficient_quota ECONNRESET"), ""},
		{"reset", syscall.ECONNRESET, ErrorKindTransient},
		{"wrapped refusal", fmt.Errorf("wrapped: %w", syscall.ECONNREFUSED), ErrorKindTransient},
		{"os and URL wrappers", &url.Error{Op: "Post", URL: "https://example.invalid", Err: &os.SyscallError{Syscall: "read", Err: syscall.ECONNRESET}}, ErrorKindTransient},
		{"net operation", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("socket failure")}, ErrorKindTransient},
		{"deadline", fmt.Errorf("wrapped: %w", context.DeadlineExceeded), ErrorKindTransient},
		{"timeout type", llmKindTestNetworkError{timeout: true}, ErrorKindTransient},
		{"temporary type", llmKindTestNetworkError{temporary: true}, ErrorKindTransient},
		{"permanent type", llmKindTestNetworkError{}, ""},
		{"temporary DNS", &net.DNSError{IsTemporary: true}, ErrorKindTransient},
		{"permanent DNS", &net.DNSError{IsNotFound: true}, ""},
		{"wrapped permanent DNS", &net.OpError{Op: "dial", Err: &net.DNSError{IsNotFound: true}}, ""},
		{"unexpected EOF", io.ErrUnexpectedEOF, ErrorKindTransient},
		{"EOF", fmt.Errorf("wrapped: %w", io.EOF), ErrorKindTransient},
		{"closed network", net.ErrClosed, ErrorKindTransient},
		{"canceled", context.Canceled, ""},
		{"wrapped canceled", fmt.Errorf("wrapped: %w", context.Canceled), ""},
		{"network canceled", &url.Error{Op: "Post", Err: &net.OpError{Op: "dial", Err: context.Canceled}}, ""},
		{"typed canceled", canceledRateLimit, ""},
		{"joined cancellation", errors.Join(syscall.ECONNRESET, context.Canceled), ""},
		{"typed network cause", &LLMError{Cause: syscall.ECONNRESET}, ErrorKindTransient},
		{"network precedes invalid status", &LLMError{StatusCode: 400, Cause: syscall.ECONNRESET}, ErrorKindTransient},
		{"auth precedes network", &LLMError{StatusCode: 401, Cause: syscall.ECONNRESET}, ErrorKindAuth},
		{"typed code without kind", &LLMError{StatusCode: 429, Code: "insufficient_quota"}, ErrorKindQuota},
		{"nested typed cause", &LLMError{Cause: newLLMHTTPError(402, nil, nil)}, ErrorKindQuota},
		{"unknown kind", &LLMError{Kind: "unrecognized", Message: "rate_limit_exceeded"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyLLMError(tc.err); got != tc.kind {
				t.Fatalf("kind = %q, want %q", got, tc.kind)
			}
		})
	}
}

func TestLLMErrorTextAndChain(t *testing.T) {
	body := `{"error":{"message":"reasoning_effort high is not supported","type":"invalid_request_error"}}`
	err := newLLMHTTPError(400, nil, []byte(" \n"+body+"\n "))
	if got, want := err.Error(), "LLM HTTP 400: "+body; got != want {
		t.Fatalf("HTTP text = %q, want %q", got, want)
	}
	message := "unsupported parameter reasoning_effort"
	chunkErr := newLLMChunkError("", "invalid_request_error", message)
	if got := chunkErr.Error(); got != "LLM error: "+message {
		t.Fatalf("chunk text = %q", got)
	}
	cause := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	err.Cause = cause
	wrapped := fmt.Errorf("request failed: %w", err)
	var gotLLM *LLMError
	var gotNetwork *net.OpError
	if !errors.As(wrapped, &gotLLM) || gotLLM != err || gotLLM.StatusCode != 400 || gotLLM.Code != "invalid_request_error" {
		t.Fatalf("LLM fields were lost: %#v", gotLLM)
	}
	if !errors.As(wrapped, &gotNetwork) || gotNetwork != cause || !errors.Is(wrapped, syscall.ECONNRESET) || errors.Unwrap(err) != cause {
		t.Fatalf("underlying error chain was lost: %v", wrapped)
	}
	if got := (&LLMError{Cause: errors.New(message)}).Error(); got != "LLM error: "+message {
		t.Fatalf("cause text was lost: %q", got)
	}
}

func TestLLMErrorMessageBoundAndUTF8(t *testing.T) {
	for _, message := range []string{
		strings.Repeat("x", llmErrorMessageLimit-1) + "界suffix",
		strings.Repeat("界", llmErrorMessageLimit),
		strings.Repeat("é", llmErrorMessageLimit),
		string([]byte{0xff, 'x', 0xfe}) + strings.Repeat("界", llmErrorMessageLimit),
	} {
		for _, err := range []*LLMError{
			newLLMHTTPError(500, nil, []byte(message)),
			newLLMChunkError("", "", message),
		} {
			if len(err.Message) > llmErrorMessageLimit || !utf8.ValidString(err.Message) || !utf8.ValidString(err.Error()) {
				t.Fatalf("invalid bounded text: message bytes=%d, valid=%v", len(err.Message), utf8.ValidString(err.Message))
			}
		}
	}
	// 保留错误文本的实际内容，让既有 reasoning_effort 拒绝判断继续有效。
	message := strings.Repeat("x", 600) + " unsupported reasoning_effort"
	if err := newLLMHTTPError(400, nil, []byte(message)); !strings.Contains(err.Error(), "unsupported reasoning_effort") {
		t.Fatalf("reasoning effort text was lost: %q", err.Error())
	}
}

func TestParseLLMRetryAfter(t *testing.T) {
	now := time.Date(2026, time.July, 19, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		headers http.Header
		delay   time.Duration
		set     bool
	}{
		{"missing", nil, 0, false},
		{"seconds", http.Header{"Retry-After": {"5"}}, 5 * time.Second, true},
		{"fractional seconds", http.Header{"Retry-After": {"1.25"}}, 1250 * time.Millisecond, true},
		{"zero", http.Header{"Retry-After": {"0"}}, 0, true},
		{"spaces", http.Header{"Retry-After": {" \t2.5\t "}}, 2500 * time.Millisecond, true},
		{"scientific seconds", http.Header{"Retry-After": {"1e2"}}, 100 * time.Second, true},
		{"milliseconds", http.Header{"Retry-After-Ms": {"250"}}, 250 * time.Millisecond, true},
		{"fractional milliseconds", http.Header{"Retry-After-Ms": {"0.5"}}, 500 * time.Microsecond, true},
		{"milliseconds priority", http.Header{"Retry-After-Ms": {"250"}, "Retry-After": {"5"}}, 250 * time.Millisecond, true},
		{"explicit milliseconds zero", http.Header{"Retry-After-Ms": {"0"}, "Retry-After": {"5"}}, 0, true},
		{"empty milliseconds fallback", http.Header{"Retry-After-Ms": {" "}, "Retry-After": {"5"}}, 5 * time.Second, true},
		{"invalid milliseconds fallback", http.Header{"Retry-After-Ms": {"NaN"}, "Retry-After": {"5"}}, 5 * time.Second, true},
		{"negative milliseconds fallback", http.Header{"Retry-After-Ms": {"-1"}, "Retry-After": {"5"}}, 5 * time.Second, true},
		{"overflow milliseconds fallback", http.Header{"Retry-After-Ms": {"1e30"}, "Retry-After": {"5"}}, 5 * time.Second, true},
		{"raw lowercase header", http.Header{"retry-after-ms": {"250"}, "retry-after": {"5"}}, 250 * time.Millisecond, true},
		{"mixed case header", http.Header{"rEtRy-AfTeR": {"3"}}, 3 * time.Second, true},
		{"HTTP date", http.Header{"Retry-After": {now.Add(7 * time.Second).Format(http.TimeFormat)}}, 7 * time.Second, true},
		{"RFC850 date", http.Header{"Retry-After": {now.Add(7 * time.Second).Format(time.RFC850)}}, 7 * time.Second, true},
		{"asctime date", http.Header{"Retry-After": {now.Add(7 * time.Second).Format(time.ANSIC)}}, 7 * time.Second, true},
		{"past date", http.Header{"Retry-After": {now.Add(-time.Second).Format(http.TimeFormat)}}, 0, true},
		{"current date", http.Header{"Retry-After": {now.Format(http.TimeFormat)}}, 0, true},
		{"date overflow", http.Header{"Retry-After": {time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC).Format(http.TimeFormat)}}, 0, false},
		{"seconds above policy cap retained", http.Header{"Retry-After": {"61"}}, 61 * time.Second, true},
		{"milliseconds above policy cap retained", http.Header{"Retry-After-Ms": {"120000"}}, 120 * time.Second, true},
		{"date above policy cap retained", http.Header{"Retry-After": {now.Add(90 * time.Second).Format(http.TimeFormat)}}, 90 * time.Second, true},
		{"maximum seconds duration", http.Header{"Retry-After": {"9223372036.854775807"}}, time.Duration(1<<63 - 1), true},
		{"maximum milliseconds duration", http.Header{"Retry-After-Ms": {"9223372036854.775807"}}, time.Duration(1<<63 - 1), true},
		{"seconds duration overflow", http.Header{"Retry-After": {"9223372036.854775808"}}, 0, false},
		{"milliseconds duration overflow", http.Header{"Retry-After-Ms": {"9223372036854.775808"}}, 0, false},
		{"sub nanosecond", http.Header{"Retry-After": {"0.0000000001"}}, 0, true},
		{"underflow", http.Header{"Retry-After": {"1e-999999999"}}, 0, true},
		{"multiple values", http.Header{"Retry-After": {"", "2"}}, 2 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, set := parseLLMRetryAfter(tc.headers, now); got != tc.delay || set != tc.set {
				t.Fatalf("retry delay = (%v, %v), want (%v, %v)", got, set, tc.delay, tc.set)
			}
		})
	}
	for _, value := range []string{"", " ", "NaN", "Inf", "+Inf", "-Inf", "Infinity", "-1", "-0", "-0.5", "1e309", "1e30", "garbage", "1s", "1, 2", "0x1p2", "1_000"} {
		for _, key := range []string{"Retry-After", "retry-after-ms"} {
			t.Run(key+"/invalid/"+value, func(t *testing.T) {
				if delay, set := parseLLMRetryAfter(http.Header{key: {value}}, now); delay != 0 || set {
					t.Fatalf("invalid header %q = (%v, %v)", value, delay, set)
				}
			})
		}
	}
}

func TestLLMHTTPErrorRetryAfterFields(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers http.Header
		delay   time.Duration
		set     bool
	}{
		{"absent", nil, 0, false},
		{"empty", http.Header{"Retry-After": {""}}, 0, false},
		{"explicit zero", http.Header{"Retry-After": {"0"}}, 0, true},
		{"long delay retained", http.Header{"Retry-After-Ms": {"120000"}}, 120 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := newLLMHTTPError(429, tc.headers, []byte(`{"error":{"message":"slow down"}}`))
			if err.RetryAfter != tc.delay || err.RetryAfterSet != tc.set || err.Kind != ErrorKindRateLimit {
				t.Fatalf("HTTP retry fields = %#v", err)
			}
		})
	}
}
