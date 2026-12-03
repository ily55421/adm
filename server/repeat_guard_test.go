package server

import "testing"

func TestRepeatedCallGuardLimitsOnlyPendingBlockingJobOutput(t *testing.T) {
	guard := newRepeatedCallGuard()
	args := map[string]any{"shell_id": "shell_1", "timeout": float64(120)}
	for i := 0; i < maxRepeatedToolCalls; i++ {
		if !guard.allow("job_output", args, true) {
			t.Fatalf("blocking call %d was rejected before the limit", i+1)
		}
	}
	if guard.allow("job_output", args, true) {
		t.Fatal("ninth identical wait on a running job must be rejected")
	}
	if !guard.allow("job_output", args, false) {
		t.Fatal("completed-job reads must not be denied by the pending-wait cap")
	}
	if !guard.allow("job_output", map[string]any{"shell_id": "shell_1", "timeout": float64(120), "wait": false}, true) {
		t.Fatal("non-blocking snapshot must not consume repeated-wait budget")
	}
	if !guard.allow("job_output", map[string]any{"shell_id": "shell_2", "timeout": float64(120)}, true) {
		t.Fatal("a distinct job signature must have an independent budget")
	}
}

func TestRepeatedCallGuardDoesNotAffectOtherTools(t *testing.T) {
	guard := newRepeatedCallGuard()
	args := map[string]any{"path": "same.txt"}
	for i := 0; i < maxRepeatedToolCalls+3; i++ {
		if !guard.allow("read", args, false) {
			t.Fatalf("read tool call %d was unexpectedly limited", i+1)
		}
	}
	if !guard.allow("job_kill", args, false) {
		t.Fatal("job_kill must not be subject to pending wait repetition budget")
	}
}
