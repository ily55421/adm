package server

// 后台 shell（bash 工具的 run_in_background / auto_background_after，以及 job_output / job_kill）。
//
// 文案取自原版二进制字符串表：
//   "Background shell started with ID: %s\nUse job_output tool to view output or job_kill to terminate."
//   "Command is taking longer than expected and has been moved to background. Background shell ID: %s\nUse job_output tool ..."
//   "maximum number of background jobs (%d) reached. Please terminate or wait for some jobs to complete"
//   "(job still running after %s; call job_output again later to check progress)"

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// maxBackgroundJobs 是同时存在的后台 shell 上限（原版只给出文案，具体数值不可观测）。
	maxBackgroundJobs = 8
	// backgroundOutputLimit 截断后台输出（与前台 bash 的 30000 字符一致）。
	backgroundOutputLimit = 30000
)

// bgJob 是一个后台 shell。
type bgJob struct {
	id         string
	cmd        string
	mu         sync.Mutex
	out        strings.Builder
	truncated  bool
	finished   bool
	exit       int
	done       chan struct{}
	cancel     context.CancelFunc
	startedAt  time.Time
	finishedAt time.Time
	waitCalls  int
}

// Write 收集输出（超过上限后只标记截断）。
func (j *bgJob) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	n := len(p)
	if j.out.Len() >= backgroundOutputLimit {
		j.truncated = true
		return n, nil
	}
	room := backgroundOutputLimit - j.out.Len()
	if len(p) > room {
		p = p[:room]
		j.truncated = true
	}
	j.out.Write(p)
	return n, nil
}

// snapshot 返回当前输出、是否结束与退出码。
func (j *bgJob) snapshot() (string, bool, int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := j.out.String()
	if j.truncated {
		out += "\n... (output truncated)"
	}
	return out, j.finished, j.exit
}

// jobRegistry 管理一个工作区的后台 shell。
type jobRegistry struct {
	mu   sync.Mutex
	seq  int
	jobs map[string]*bgJob
}

func newJobRegistry() *jobRegistry {
	return &jobRegistry{jobs: map[string]*bgJob{}}
}

// start 在后台跑一条命令，返回 shell ID。
func (r *jobRegistry) start(parent context.Context, ws *workspace, command, workingDir string) (string, error) {
	parser := syntax.NewParser(syntax.KeepComments(false))
	file, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		return "", fmt.Errorf("parse error: %v", err)
	}
	dir := workingDir
	if dir == "" {
		dir = ws.Path
	}
	r.mu.Lock()
	if len(r.jobs) >= maxBackgroundJobs {
		r.mu.Unlock()
		return "", fmt.Errorf("maximum number of background jobs (%d) reached. Please terminate or wait for some jobs to complete", maxBackgroundJobs)
	}
	r.seq++
	id := fmt.Sprintf("shell_%d", r.seq)
	ctx, cancel := context.WithCancel(parent)
	job := &bgJob{id: id, cmd: command, done: make(chan struct{}), cancel: cancel, startedAt: time.Now()}
	r.jobs[id] = job
	r.mu.Unlock()

	runner, err := interp.New(
		interp.Dir(dir),
		interp.StdIO(strings.NewReader(""), job, job),
		interp.Env(expand.ListEnviron(envList(ws)...)),
		interp.OpenHandler(openHandler),
	)
	if err != nil {
		cancel()
		return "", fmt.Errorf("runner error: %v", err)
	}
	go func() {
		err := runner.Run(ctx, file)
		exit := 0
		if err != nil {
			exit = 1
			if ee, ok := interp.IsExitStatus(err); ok {
				exit = int(ee)
			} else if ctx.Err() != nil {
				exit = 130
			} else {
				fmt.Fprintf(job, "\n%v\n", err)
			}
		}
		job.mu.Lock()
		job.finished = true
		job.exit = exit
		job.finishedAt = time.Now()
		job.mu.Unlock()
		close(job.done)
	}()
	return id, nil
}

// beginWait 记录一次实际开始的阻塞等待；轮内重复签名预算由 Agent loop 管理。
func (j *bgJob) beginWait() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.finished {
		return true
	}
	j.waitCalls++
	return true
}

func (j *bgJob) elapsed(now time.Time) (time.Duration, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.finished {
		return j.finishedAt.Sub(j.startedAt).Round(time.Second), true
	}
	return now.Sub(j.startedAt).Round(time.Second), false
}

func jobOutputTimeout(args map[string]any) time.Duration {
	seconds := 120
	minSeconds := 1
	if raw, ok := numArg(args["timeout_seconds"]); ok {
		seconds = int(raw)
		minSeconds = 0
	} else if raw, ok := numArg(args["timeout"]); ok {
		seconds = int(raw)
	}
	if seconds < minSeconds {
		seconds = minSeconds
	}
	if seconds > 300 {
		seconds = 300
	}
	return time.Duration(seconds) * time.Second
}
func (r *jobRegistry) get(id string) (*bgJob, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[id]
	return j, ok
}

// kill 终止一个后台 shell（结束即从表里移除）。
func (r *jobRegistry) kill(id string) bool {
	j, ok := r.get(id)
	if !ok {
		return false
	}
	j.cancel()
	r.mu.Lock()
	delete(r.jobs, id)
	r.mu.Unlock()
	return true
}

// stopAll 终止全部后台 shell（工作区关闭时）。
func (r *jobRegistry) stopAll() {
	r.mu.Lock()
	jobs := r.jobs
	r.jobs = map[string]*bgJob{}
	r.mu.Unlock()
	for _, j := range jobs {
		j.cancel()
	}
}

// ===== job_output / job_kill =====

// toolJobOutput 读后台 shell 输出。
var toolJobOutput = toolDef{
	Name: "job_output",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		id, _ := args["shell_id"].(string)
		wait := true
		if raw, ok := args["wait"].(bool); ok {
			wait = raw
		}
		if id == "" {
			return "shell_id is required", true
		}
		job, ok := tc.ws.jobs.get(id)
		if !ok {
			return fmt.Sprintf("unknown shell ID: %s", id), true
		}

		timeoutDuration := jobOutputTimeout(args)
		timedOut := false
		if wait {
			job.beginWait()
			select {
			case <-job.done:
			case <-time.After(timeoutDuration):
				timedOut = true
			case <-tc.ctx.Done():
				return "job_output cancelled", true
			}
		}
		out, finished, exit := job.snapshot()
		elapsed, finished := job.elapsed(time.Now())
		if !finished {
			if out != "" {
				out += "\n"
			}
			if elapsed >= 5*time.Minute {
				out += fmt.Sprintf("(job still running after %s; this may be a persistent process such as a server, watcher, or REPL; check whether it is expected to stay running and use job_kill when finished)", elapsed)
			} else if timedOut {
				out += fmt.Sprintf("(job still running after %s; call job_output again later to check progress)", timeoutDuration)
			} else {
				out += "(job still running; call job_output again later to check progress)"
			}
			return out, false
		}
		if elapsed >= 5*time.Minute {
			out += fmt.Sprintf("\nCompleted after %s (long-running process; verify it was expected to finish).", elapsed)
		} else {
			out += fmt.Sprintf("\nCompleted in %s.", elapsed)
		}
		if exit != 0 {
			out += fmt.Sprintf("\nExit code %d\n", exit)
		}
		return out, false
	},
}

// toolJobKill 终止后台 shell。
var toolJobKill = toolDef{
	Name: "job_kill",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		id, _ := args["shell_id"].(string)
		if id == "" {
			return "shell_id is required", true
		}
		if !tc.ws.jobs.kill(id) {
			return fmt.Sprintf("unknown shell ID: %s", id), true
		}
		return fmt.Sprintf("Background shell %s terminated.", id), false
	},
}
