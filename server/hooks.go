package server

// hooks.go — PreToolUse hooks 子系统（Stage 5）。
// 契约取证自原版 v0.4.7（EXE 字符串表 + 隔离实例实跑）：
//   - 配置：admAgent.json 的 hooks.<Event> = [{matcher, command, timeout}]，仅支持 PreToolUse；
//     事件名大小写不纯并接受 snake_case；项目级 hooks 覆盖全局。
//   - 执行：command 由内部 shell（mvdan/sh，与 bash 工具同引擎）执行，cwd = 工作区；
//     stdin = {"event","session_id","cwd","tool_name","tool_input"}；
//     并有 ADMAGENT_EVENT / TOOL_NAME / SESSION_ID / CWD / PROJECT_DIR /
//     TOOL_INPUT_COMMAND / TOOL_INPUT_FILE_PATH。
//   - 退出码：0 = 解析 stdout JSON envelope；2 = 阻挡单次调用（stderr 为理由）；
//     49 = 结束整轮；其余非零 = 非阻塞错误，放行。
//   - 聚合：按配置顺序，deny > allow > 无意见；halt 粘性；reason/context 换行拼接；
//     updated_input 浅合并（后者覆盖同名字段，嵌套对象整体替换）。
//   - 实测：deny 时 tool_result 文案为 "Tool call blocked by hook. Reason: <stderr>"；
//     context 以换行拼在 tool_result 末尾；updated_input 生效后工具用改写后的参数执行。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// hookEventPreToolUse 是当前唯一支持的事件。
const hookEventPreToolUse = "PreToolUse"

// defaultHookTimeout 是 hook 命令默认超时（原版 timeout 默认 30 秒）。
const defaultHookTimeout = 30 * time.Second

// hookEnvelopeVersion 是本实现支持的 envelope 版本。
const hookEnvelopeVersion = 1

// hookSpec 是一条已校验的 hook 配置。
type hookSpec struct {
	Matcher string
	Command string
	Timeout time.Duration
	Index   int
}

// hookOutcome 是单条 hook 的执行结果。
type hookOutcome struct {
	decision     string // "allow" / "deny" / ""
	halt         bool
	reason       string
	contexts     []string
	updatedInput map[string]any
}

// hookAggregate 是多条 hook 按配置顺序聚合后的结果。
type hookAggregate struct {
	Decision     string // "deny" > "allow" > ""
	Halt         bool
	Reasons      []string
	Contexts     []string
	UpdatedInput map[string]any
	Ran          int
}

// DenyMessage 返回 hook 阻挡时模型看到的 tool_result 文案（与原版逐字一致）。
func (a hookAggregate) DenyMessage() string {
	if len(a.Reasons) == 0 {
		return "Tool call blocked by hook."
	}
	return "Tool call blocked by hook. Reason: " + strings.Join(a.Reasons, "\n")
}

// normalizeHookEvent 归一化事件名（大小写不纯 + snake_case 变体）。
func normalizeHookEvent(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, "-", "")
	return s
}

// loadHooks 读取指定事件的 hook 列表；项目级配置覆盖全局。
func loadHooks(cs *ConfigStore, event string) ([]hookSpec, error) {
	if cs == nil {
		return nil, nil
	}
	for _, path := range []string{cs.wsPath, cs.globalPath} {
		if path == "" {
			continue
		}
		m := loadFile(path)
		if m == nil {
			continue
		}
		raw, ok := m["hooks"]
		if !ok {
			continue
		}
		specs, err := parseHookEvents(raw, event)
		if err != nil {
			return nil, fmt.Errorf("invalid hook configuration: %w", err)
		}
		if len(specs) > 0 {
			return specs, nil
		}
	}
	return nil, nil
}

// parseHookEvents 从 hooks 对象里取出某事件的 hook 列表。
func parseHookEvents(raw any, event string) ([]hookSpec, error) {
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("hooks must be an object")
	}
	want := normalizeHookEvent(event)
	for name, val := range obj {
		if normalizeHookEvent(name) != want {
			continue
		}
		items, ok := val.([]any)
		if !ok {
			return nil, fmt.Errorf("hook %s: expected an array", event)
		}
		specs := make([]hookSpec, 0, len(items))
		for i, item := range items {
			entry, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("hook %s[%d]: expected an object", event, i)
			}
			command, _ := entry["command"].(string)
			if strings.TrimSpace(command) == "" {
				return nil, fmt.Errorf("hook %s[%d]: command is required", event, i)
			}
			matcher, _ := entry["matcher"].(string)
			if matcher != "" {
				if _, err := regexp.Compile(matcher); err != nil {
					return nil, fmt.Errorf("hook %s[%d]: invalid matcher regex %q: %w", event, i, matcher, err)
				}
			}
			timeout := defaultHookTimeout
			if secs, ok := numArg(entry["timeout"]); ok && secs > 0 {
				timeout = time.Duration(secs * float64(time.Second))
			}
			specs = append(specs, hookSpec{Matcher: matcher, Command: command, Timeout: timeout, Index: i})
		}
		return specs, nil
	}
	return nil, nil
}

// hookPayload 是写给 hook stdin 的 JSON。
type hookPayload struct {
	Event     string         `json:"event"`
	SessionID string         `json:"session_id"`
	Cwd       string         `json:"cwd"`
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
}

// runPreToolUseHooks 执行匹配到的 PreToolUse hooks（并行执行、按配置顺序聚合）。
func (w *workspace) runPreToolUseHooks(ctx context.Context, sessionID, toolName string, input map[string]any) hookAggregate {
	var agg hookAggregate
	specs, err := loadHooks(w.config, hookEventPreToolUse)
	if err != nil {
		slog().Printf("hooks: %v", err)
		return agg
	}
	if len(specs) == 0 {
		return agg
	}

	// 过滤 matcher + 按 command 去重（首次出现保留）
	selected := make([]hookSpec, 0, len(specs))
	seen := map[string]bool{}
	for _, spec := range specs {
		if spec.Matcher != "" {
			re, err := regexp.Compile(spec.Matcher)
			if err != nil {
				slog().Printf("Hook matcher failed to compile; skipping hook: %s: %v", spec.Matcher, err)
				continue
			}
			if !re.MatchString(toolName) {
				continue
			}
		}
		if seen[spec.Command] {
			continue
		}
		seen[spec.Command] = true
		selected = append(selected, spec)
	}
	if len(selected) == 0 {
		return agg
	}

	payload := hookPayload{Event: hookEventPreToolUse, SessionID: sessionID, Cwd: w.Path, ToolName: toolName, ToolInput: input}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return agg
	}

	outcomes := make([]hookOutcome, len(selected))
	var wg sync.WaitGroup
	for i, spec := range selected {
		wg.Add(1)
		go func(i int, spec hookSpec) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					outcomes[i] = hookOutcome{}
				}
			}()
			outcomes[i] = w.runOneHook(ctx, spec, string(payloadBytes), sessionID, toolName, input)
		}(i, spec)
	}
	wg.Wait()

	// 按配置顺序聚合
	for _, o := range outcomes {
		switch o.decision {
		case "deny":
			agg.Decision = "deny"
		case "allow":
			if agg.Decision != "deny" {
				agg.Decision = "allow"
			}
		}
		if o.halt {
			agg.Halt = true
		}
		if o.reason != "" {
			agg.Reasons = append(agg.Reasons, o.reason)
		}
		agg.Contexts = append(agg.Contexts, o.contexts...)
		if len(o.updatedInput) > 0 {
			if agg.UpdatedInput == nil {
				agg.UpdatedInput = map[string]any{}
			}
			for k, v := range o.updatedInput {
				agg.UpdatedInput[k] = v
			}
		}
	}
	agg.Ran = len(selected)
	decision := agg.Decision
	if decision == "" {
		decision = "none"
	}
	slog().Printf("Hook completed: event=%s tool=%s hooks=%d decision=%s", hookEventPreToolUse, toolName, len(selected), decision)
	return agg
}

// runOneHook 执行单条 hook 并解析输出。
func (w *workspace) runOneHook(ctx context.Context, spec hookSpec, stdin, sessionID, toolName string, input map[string]any) hookOutcome {
	env := hookEnv(w, sessionID, toolName, input)
	stdout, stderr, exit, timedOut := runHookShell(ctx, w.Path, spec.Command, env, stdin, spec.Timeout)
	if timedOut {
		slog().Printf("Hook timed out: command=%q timeout=%s", spec.Command, spec.Timeout)
		return hookOutcome{}
	}
	switch exit {
	case 0:
		return parseHookStdout(stdout)
	case 2:
		return hookOutcome{decision: "deny", reason: strings.TrimSpace(stderr)}
	case 49:
		return hookOutcome{halt: true, reason: strings.TrimSpace(stderr)}
	default:
		slog().Printf("Hook failed with non-blocking error: command=%q exit=%d stderr=%q", spec.Command, exit, strings.TrimSpace(stderr))
		return hookOutcome{}
	}
}

// hookEnv 构造 hook 进程环境变量（继承 + 工作区 env + ADMAGENT_*）。
func hookEnv(w *workspace, sessionID, toolName string, input map[string]any) []string {
	env := envList(w)
	env = append(env,
		"ADMAGENT_EVENT="+hookEventPreToolUse,
		"ADMAGENT_TOOL_NAME="+toolName,
		"ADMAGENT_SESSION_ID="+sessionID,
		"ADMAGENT_CWD="+w.Path,
		"ADMAGENT_PROJECT_DIR="+w.Path,
	)
	if command, _ := input["command"].(string); command != "" {
		env = append(env, "TOOL_INPUT_COMMAND="+command, "ADMAGENT_TOOL_INPUT_COMMAND="+command)
	}
	if path, _ := input["file_path"].(string); path != "" {
		env = append(env, "TOOL_INPUT_FILE_PATH="+path, "ADMAGENT_TOOL_INPUT_FILE_PATH="+path)
	}
	return env
}

// runHookShell 用内部 shell 执行 hook 命令。
func runHookShell(ctx context.Context, dir, command string, env []string, stdin string, timeout time.Duration) (stdout, stderr string, exit int, timedOut bool) {
	parser := syntax.NewParser(syntax.KeepComments(false))
	file, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		return "", fmt.Sprintf("parse error: %v", err), 1, false
	}
	var outBuf, errBuf bytes.Buffer
	runner, err := interp.New(
		interp.Dir(dir),
		interp.StdIO(strings.NewReader(stdin), &outBuf, &errBuf),
		interp.Env(expand.ListEnviron(env...)),
		interp.OpenHandler(openHandler),
	)
	if err != nil {
		return "", fmt.Sprintf("runner error: %v", err), 1, false
	}
	ctxT, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctxT, file) }()
	select {
	case err := <-done:
		exitCode := 0
		if err != nil {
			exitCode = 1
			if ee, ok := interp.IsExitStatus(err); ok {
				exitCode = int(ee)
			}
			if errBuf.Len() == 0 {
				errBuf.WriteString(err.Error())
			}
		}
		return outBuf.String(), errBuf.String(), exitCode, false
	case <-ctxT.Done():
		return outBuf.String(), errBuf.String(), 124, true
	}
}

// hookStdoutEnvelope 是 hook stdout 的 JSON envelope（含 Claude Code 兼容字段）。
type hookStdoutEnvelope struct {
	Version            int              `json:"version"`
	Decision           string           `json:"decision"`
	Halt               bool             `json:"halt"`
	Reason             string           `json:"reason"`
	Context            json.RawMessage  `json:"context"`
	UpdatedInput       map[string]any   `json:"updated_input"`
	HookSpecificOutput *hookSpecificOut `json:"hookSpecificOutput"`
}

type hookSpecificOut struct {
	PermissionDecision       string         `json:"permissionDecision"`
	PermissionDecisionReason string         `json:"permissionDecisionReason"`
	UpdatedInput             map[string]any `json:"updatedInput"`
}

// parseHookStdout 解析 exit 0 的 stdout。
func parseHookStdout(stdout string) hookOutcome {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return hookOutcome{}
	}
	var env hookStdoutEnvelope
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		// 非法 JSON：非阻塞错误，放行
		return hookOutcome{}
	}
	if env.Version > hookEnvelopeVersion {
		slog().Printf("Hook output declared a newer envelope version than this build supports: %d", env.Version)
		return hookOutcome{}
	}
	out := hookOutcome{
		decision:     strings.ToLower(strings.TrimSpace(env.Decision)),
		halt:         env.Halt,
		reason:       strings.TrimSpace(env.Reason),
		updatedInput: env.UpdatedInput,
	}
	if out.decision != "" && out.decision != "allow" && out.decision != "deny" {
		out.decision = ""
	}
	// context：string 或 string 数组，空项丢弃
	if len(env.Context) > 0 {
		var single string
		if err := json.Unmarshal(env.Context, &single); err == nil {
			if strings.TrimSpace(single) != "" {
				out.contexts = append(out.contexts, single)
			}
		} else {
			var many []string
			if err := json.Unmarshal(env.Context, &many); err == nil {
				for _, c := range many {
					if strings.TrimSpace(c) != "" {
						out.contexts = append(out.contexts, c)
					}
				}
			}
		}
	}
	// Claude Code 兼容 envelope
	if cc := env.HookSpecificOutput; cc != nil {
		switch strings.ToLower(strings.TrimSpace(cc.PermissionDecision)) {
		case "allow", "deny":
			out.decision = strings.ToLower(strings.TrimSpace(cc.PermissionDecision))
		}
		if out.reason == "" {
			out.reason = strings.TrimSpace(cc.PermissionDecisionReason)
		}
		if len(cc.UpdatedInput) > 0 {
			out.updatedInput = cc.UpdatedInput
		}
	}
	return out
}
