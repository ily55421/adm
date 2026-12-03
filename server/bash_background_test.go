package server

import (
	"strings"
	"testing"
)

// Stage 11 测试：bash 的 auto_background_after 自动转后台。
// 参数语义与两条文案取自原版二进制（默认 60 秒；"Command is taking longer than expected ..."）。

// TestBashAutoBackgroundAfter：超过阈值转后台（文案 + job_output 可查）；阈值内完成按前台返回；显式 0 禁用。
func TestBashAutoBackgroundAfter(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	tc := newToolCtx(ws)

	// 快命令 + 大阈值：等同前台返回（不出现后台文案）
	out, isErr := toolBash.Run(tc, map[string]any{"command": "echo fast-fore", "auto_background_after": 30})
	if isErr || !strings.Contains(out, "fast-fore") || strings.Contains(out, "Background shell ID") {
		t.Fatalf("阈值内完成应按前台返回: isErr=%v out=%q", isErr, out)
	}

	// 慢命令 + 小阈值：转后台文案，job_output 能查到输出（用 node 计时：Windows 上没有 sleep 可执行文件，
	// 内嵌 job 引擎与前台一样找不到它；测试环境已依赖 node——MCP 夹具同样用它）
	out, isErr = toolBash.Run(tc, map[string]any{
		"command":               `node -e "setTimeout(()=>console.log('slow-done'),2000)"`,
		"auto_background_after": 1,
	})
	if isErr || !strings.Contains(out, "Command is taking longer than expected and has been moved to background.") {
		t.Fatalf("超时应转后台: isErr=%v out=%q", isErr, out)
	}
	id := ""
	for _, f := range strings.Fields(out) {
		if strings.HasPrefix(f, "shell_") {
			id = strings.TrimRight(f, ".")
			break
		}
	}
	if id == "" {
		t.Fatalf("未解析出 shell id: %s", out)
	}
	res, isErr := toolJobOutput.Run(tc, map[string]any{"shell_id": id, "wait": true})
	if isErr || !strings.Contains(res, "slow-done") {
		t.Fatalf("job_output 未返回输出: isErr=%v res=%q", isErr, res)
	}

	// 不传参数：缺省不启用（前台路径，等待命令跑完）
	out, isErr = toolBash.Run(tc, map[string]any{"command": `node -e "setTimeout(()=>console.log('no-bg'),400)"`})
	if isErr || !strings.Contains(out, "no-bg") || strings.Contains(out, "Background shell ID") {
		t.Fatalf("缺省不应自动转后台: isErr=%v out=%q", isErr, out)
	}

	// 显式 0：同样禁用
	out, isErr = toolBash.Run(tc, map[string]any{"command": `node -e "setTimeout(()=>console.log('zero-off'),400)"`, "auto_background_after": 0})
	if isErr || !strings.Contains(out, "zero-off") || strings.Contains(out, "Background shell ID") {
		t.Fatalf("auto_background_after=0 应禁用: isErr=%v out=%q", isErr, out)
	}
}

// TestBashAutoBackgroundAfterExitCode：阈值内完成的失败命令保留前台的非零退出码形态。
func TestBashAutoBackgroundAfterExitCode(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	tc := newToolCtx(ws)
	out, isErr := toolBash.Run(tc, map[string]any{"command": "echo boom >&2; exit 7", "auto_background_after": 30})
	if !isErr || !strings.Contains(out, "boom") || !strings.Contains(out, "Exit code 7") {
		t.Fatalf("失败命令应带退出码: isErr=%v out=%q", isErr, out)
	}
}
