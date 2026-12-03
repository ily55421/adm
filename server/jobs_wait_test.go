package server

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestJobWaitNoPermanentCapAndCompletionDuration(t *testing.T) {
	started := time.Now().Add(-3 * time.Minute)
	job := &bgJob{id: "shell_1", startedAt: started, done: make(chan struct{}), waitCalls: 8}
	reg := newJobRegistry()
	reg.jobs[job.id] = job
	tc := &toolCtx{ctx: context.Background(), ws: &workspace{jobs: reg}}

	out, isErr := toolJobOutput.Run(tc, map[string]any{"shell_id": job.id, "wait": true, "timeout": 1})
	if isErr || !strings.Contains(out, "still running") {
		t.Fatalf("running job must remain readable after prior waits: %q, isErr=%v", out, isErr)
	}

	job.mu.Lock()
	job.finished = true
	job.exit = 0
	job.finishedAt = started.Add(2 * time.Minute)
	job.mu.Unlock()
	close(job.done)
	out, isErr = toolJobOutput.Run(tc, map[string]any{"shell_id": job.id, "wait": true})
	if isErr || !strings.Contains(out, "Completed in 2m0s") {
		t.Fatalf("completed job duration must stop at finish: %q, isErr=%v", out, isErr)
	}
}

func TestJobOutputTimeoutBounds(t *testing.T) {
	for _, tc := range []struct {
		arg  any
		want time.Duration
	}{{nil, 120 * time.Second}, {0, time.Second}, {999, 300 * time.Second}} {
		got := jobOutputTimeout(map[string]any{"timeout": tc.arg})
		if got != tc.want {
			t.Errorf("timeout(%v) = %s, want %s", tc.arg, got, tc.want)
		}
	}
}

func TestJobOutputWaitDefaultsToTrue(t *testing.T) {
	job := &bgJob{id: "shell_default", startedAt: time.Now(), done: make(chan struct{})}
	reg := newJobRegistry()
	reg.jobs[job.id] = job
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tc := &toolCtx{ctx: ctx, ws: &workspace{jobs: reg}}
	if out, isErr := toolJobOutput.Run(tc, map[string]any{"shell_id": job.id}); !isErr || out != "job_output cancelled" {
		t.Fatalf("omitted wait should block by default: out=%q isErr=%v", out, isErr)
	}
	job.mu.Lock()
	waits := job.waitCalls
	job.mu.Unlock()
	if waits != 1 {
		t.Fatalf("omitted wait recorded %d calls, want 1", waits)
	}
	job2 := &bgJob{id: "shell_nowait", startedAt: time.Now(), done: make(chan struct{})}
	reg.jobs[job2.id] = job2
	_, isErr := toolJobOutput.Run(&toolCtx{ctx: context.Background(), ws: &workspace{jobs: reg}}, map[string]any{"shell_id": job2.id, "wait": false})
	if isErr {
		t.Fatal("wait=false snapshot should not fail")
	}
	job2.mu.Lock()
	waits = job2.waitCalls
	job2.mu.Unlock()
	if waits != 0 {
		t.Fatalf("wait=false recorded %d calls, want 0", waits)
	}
}
