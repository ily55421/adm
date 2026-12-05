package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestLLMAdmissionDisabled(t *testing.T) {
	var admission *llmAdmission
	release, wait, err := admission.acquire(context.Background())
	if err != nil || wait != 0 {
		t.Fatalf("disabled admission = %v, %s", err, wait)
	}
	release()
}

func TestLLMAdmissionFIFOAndRelease(t *testing.T) {
	admission := newLLMAdmission(1, 2)
	releaseFirst, _, err := admission.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	secondReady := make(chan func(), 1)
	go func() {
		release, _, _ := admission.acquire(context.Background())
		secondReady <- release
	}()
	waitAdmissionQueued(t, admission, 1)
	thirdReady := make(chan func(), 1)
	go func() {
		release, _, _ := admission.acquire(context.Background())
		thirdReady <- release
	}()
	waitAdmissionQueued(t, admission, 2)

	releaseFirst()
	releaseSecond := <-secondReady
	if active, queued := admission.snapshot(); active != 1 || queued != 1 {
		t.Fatalf("FIFO handoff failed: active=%d queued=%d", active, queued)
	}
	releaseSecond()
	releaseThird := <-thirdReady
	releaseThird()
	if active, queued := admission.snapshot(); active != 0 || queued != 0 {
		t.Fatalf("release failed: active=%d queued=%d", active, queued)
	}
}

func TestLLMAdmissionQueueFull(t *testing.T) {
	admission := newLLMAdmission(1, 1)
	releaseFirst, _, err := admission.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	secondReady := make(chan struct{})
	go func() {
		release, _, _ := admission.acquire(ctx)
		if release != nil {
			release()
		}
		close(secondReady)
	}()
	waitAdmissionQueued(t, admission, 1)
	_, _, err = admission.acquire(context.Background())
	var providerErr *LLMError
	if !errors.As(err, &providerErr) || providerErr.Kind != ErrorKindRateLimit || providerErr.Code != "admission_queue_full" {
		t.Fatalf("queue full error = %v", err)
	}
	cancel()
	<-secondReady
	releaseFirst()
	if active, queued := admission.snapshot(); active != 0 || queued != 0 {
		t.Fatalf("cancel cleanup failed: active=%d queued=%d", active, queued)
	}
}

func TestLLMAdmissionCancellationRemovesWaiter(t *testing.T) {
	admission := newLLMAdmission(1, 2)
	releaseFirst, _, _ := admission.acquire(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := admission.acquire(ctx)
		done <- err
	}()
	waitAdmissionQueued(t, admission, 1)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error = %v", err)
	}
	releaseFirst()
	if active, queued := admission.snapshot(); active != 0 || queued != 0 {
		t.Fatalf("cancel left admission state: active=%d queued=%d", active, queued)
	}
}

func TestLLMAdmissionEnvironmentDefaultsAndValidation(t *testing.T) {
	t.Setenv("ADMX_LLM_MAX_CONCURRENT_REQUESTS", "")
	t.Setenv("ADMX_LLM_ADMISSION_QUEUE_LIMIT", "")
	admission := llmAdmissionFromEnv()
	if admission == nil || admission.limit != 2 || admission.queueLimit != 32 {
		t.Fatalf("default admission = %+v", admission)
	}
	t.Setenv("ADMX_LLM_MAX_CONCURRENT_REQUESTS", "0")
	if admission := llmAdmissionFromEnv(); admission != nil {
		t.Fatalf("explicit zero did not disable admission: %+v", admission)
	}
	t.Setenv("ADMX_LLM_MAX_CONCURRENT_REQUESTS", "invalid")
	if admission := llmAdmissionFromEnv(); admission == nil || admission.limit != 2 {
		t.Fatalf("invalid value did not fall back to default: %+v", admission)
	}
}

func TestLLMStreamAdmissionQueueFullDoesNotSendRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	client := NewLLMClient(srv.URL, "fixture-key", "fixture-model")
	client.StreamPolicy = streamPolicy{}
	client.RetryPolicy = llmRetryPolicy{}
	client.admission = newLLMAdmission(1, 0)
	defer client.hc.CloseIdleConnections()

	firstDone := make(chan error, 1)
	go func() {
		_, _, err := client.Stream(context.Background(), nil, LLMOptions{}, func(StreamDelta) error { return nil })
		firstDone <- err
	}()
	<-started
	_, _, err := client.Stream(context.Background(), nil, LLMOptions{}, func(StreamDelta) error { return nil })
	var providerErr *LLMError
	if !errors.As(err, &providerErr) || providerErr.Code != "admission_queue_full" {
		t.Fatalf("second stream error = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("queue full request reached provider: calls=%d", calls.Load())
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first stream failed: %v", err)
	}
}

func waitAdmissionQueued(t *testing.T, admission *llmAdmission, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, queued := admission.snapshot(); queued == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	_, queued := admission.snapshot()
	t.Fatalf("queued=%d, want %d", queued, want)
}
