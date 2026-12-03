package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeWorkspaceHooks 把 hooks 写进工作区级配置（项目级覆盖全局）。
func writeWorkspaceHooks(t *testing.T, wsPath string, hooks map[string]any) {
	t.Helper()
	dir := filepath.Join(wsPath, ".admx")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建配置目录: %v", err)
	}
	buf, err := json.Marshal(map[string]any{"hooks": hooks})
	if err != nil {
		t.Fatalf("序列化 hooks: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "admAgent.json"), buf, 0o644); err != nil {
		t.Fatalf("写配置: %v", err)
	}
}

// TestHooksContextAndMatcher 校验 context 拼接、环境变量注入与 matcher 过滤。
func TestHooksContextAndMatcher(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	writeWorkspaceHooks(t, ws.Path, map[string]any{
		"pre_tool_use": []any{
			map[string]any{"matcher": "^write$", "command": `echo '{"context":"'"$ADMAGENT_TOOL_NAME"'"}'`},
			map[string]any{"matcher": "^write$", "command": `echo '{"context":["c2",""]}'`},
		},
	})

	agg := ws.runPreToolUseHooks(context.Background(), "sess-1", "write", map[string]any{"file_path": "a.txt"})
	if agg.Ran != 2 {
		t.Fatalf("应执行 2 条 hook，实际 %d", agg.Ran)
	}
	if agg.Decision != "" {
		t.Fatalf("无 decision 时聚合结果应为空，实际 %q", agg.Decision)
	}
	want := []string{"write", "c2"}
	if len(agg.Contexts) != len(want) {
		t.Fatalf("context 数量不符: %v", agg.Contexts)
	}
	for i := range want {
		if agg.Contexts[i] != want[i] {
			t.Fatalf("context[%d] = %q，期望 %q（context 需按配置顺序且空项丢弃）", i, agg.Contexts[i], want[i])
		}
	}

	// 不匹配的 tool 不应触发
	agg2 := ws.runPreToolUseHooks(context.Background(), "sess-1", "bash", map[string]any{"command": "ls"})
	if agg2.Ran != 0 {
		t.Fatalf("matcher 不匹配时不应执行 hook，实际 %d", agg2.Ran)
	}
}

// TestHooksDenyBeatsAllow 校验 deny > allow 与 deny 文案。
func TestHooksDenyBeatsAllow(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	writeWorkspaceHooks(t, ws.Path, map[string]any{
		"PreToolUse": []any{
			map[string]any{"command": `echo '{"decision":"allow"}'`},
			map[string]any{"command": `echo BLOCKED >&2; exit 2`},
		},
	})

	agg := ws.runPreToolUseHooks(context.Background(), "sess-2", "bash", map[string]any{"command": "rm -rf /"})
	if agg.Decision != "deny" {
		t.Fatalf("deny 应覆盖 allow，实际 %q", agg.Decision)
	}
	if got, want := agg.DenyMessage(), "Tool call blocked by hook. Reason: BLOCKED"; got != want {
		t.Fatalf("deny 文案不符: %q != %q", got, want)
	}
}

// TestHooksUpdatedInputAndDedupe 校验 updated_input 浅合并与按 command 去重。
func TestHooksUpdatedInputAndDedupe(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	cmd := `echo '{"updated_input":{"content":"REWRITTEN"},"context":"ctx"}'`
	writeWorkspaceHooks(t, ws.Path, map[string]any{
		"PreToolUse": []any{
			map[string]any{"command": cmd},
			map[string]any{"command": cmd},
		},
	})

	agg := ws.runPreToolUseHooks(context.Background(), "sess-3", "write", map[string]any{"file_path": "a.txt", "content": "old"})
	if agg.Ran != 1 {
		t.Fatalf("相同 command 应去重为 1，实际 %d", agg.Ran)
	}
	if got := agg.UpdatedInput["content"]; got != "REWRITTEN" {
		t.Fatalf("updated_input 未聚合: %v", agg.UpdatedInput)
	}
	if len(agg.Contexts) != 1 || agg.Contexts[0] != "ctx" {
		t.Fatalf("context 不符: %v", agg.Contexts)
	}
}

// TestHooksInvalidConfig 校验配置校验错误文案（原版前缀 invalid hook configuration）。
func TestHooksInvalidConfig(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	writeWorkspaceHooks(t, ws.Path, map[string]any{
		"PreToolUse": []any{map[string]any{"matcher": "^bash$"}},
	})
	if _, err := loadHooks(ws.config, hookEventPreToolUse); err == nil || !strings.Contains(err.Error(), "invalid hook configuration") || !strings.Contains(err.Error(), "command is required") {
		t.Fatalf("缺 command 时应报配置错误，实际 %v", err)
	}

	writeWorkspaceHooks(t, ws.Path, map[string]any{
		"PreToolUse": []any{map[string]any{"matcher": "(", "command": "echo hi"}},
	})
	if _, err := loadHooks(ws.config, hookEventPreToolUse); err == nil || !strings.Contains(err.Error(), "invalid matcher regex") {
		t.Fatalf("非法 matcher 应报配置错误，实际 %v", err)
	}
}

// TestHooksParseStdout 校验 envelope 解析（含 Claude Code 兼容与版本守卫）。
func TestHooksParseStdout(t *testing.T) {
	out := parseHookStdout(`{"version":1,"decision":"deny","reason":"nope","context":["a","","b"],"updated_input":{"command":"x"}}`)
	if out.decision != "deny" || out.reason != "nope" || len(out.contexts) != 2 || out.updatedInput["command"] != "x" {
		t.Fatalf("envelope 解析不符: %+v", out)
	}

	cc := parseHookStdout(`{"hookSpecificOutput":{"permissionDecision":"allow","permissionDecisionReason":"ok","updatedInput":{"command":"y"}}}`)
	if cc.decision != "allow" || cc.reason != "ok" || cc.updatedInput["command"] != "y" {
		t.Fatalf("Claude Code envelope 解析不符: %+v", cc)
	}

	newer := parseHookStdout(`{"version":2,"decision":"deny"}`)
	if newer.decision != "" {
		t.Fatalf("更高版本 envelope 应被忽略，实际 %q", newer.decision)
	}

	if got := parseHookStdout("not json"); got.decision != "" || len(got.contexts) != 0 {
		t.Fatalf("非法 JSON 应无意见: %+v", got)
	}
}

// runTurnWithHooks 跑一轮真实对话（fake LLM 发一个 bash 工具调用），返回 tool_result 文本与工作区目录。
func runTurnWithHooks(t *testing.T, toolArgs string, hooks map[string]any) (string, string) {
	t.Helper()
	fake := newFakeLLM([]fakeTurn{
		{toolCalls: []fakeToolCall{{id: "call_hook_1", name: "bash", args: toolArgs}}, usage: [2]int64{10, 5}},
		{text: "done", usage: [2]int64{20, 5}},
	})
	t.Cleanup(fake.Close)

	_, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()

	dataDir := os.Getenv("ADMAGENT_DATA_DIR")
	raw, err := os.ReadFile(filepath.Join(dataDir, "admAgent.json"))
	if err != nil {
		t.Fatalf("读全局配置: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("解析全局配置: %v", err)
	}
	provs, _ := cfg["providers"].(map[string]any)
	provs["fake"].(map[string]any)["base_url"] = fake.srv.URL + "/v1"
	raw, _ = json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(dataDir, "admAgent.json"), raw, 0o644); err != nil {
		t.Fatalf("写全局配置: %v", err)
	}

	_, data := doJSON(t, hc, base, "POST", "/v1/workspaces", map[string]string{"path": workdir, "client_id": "33333333-3333-3333-3333-333333333333"})
	var ws Workspace
	if err := json.Unmarshal(data, &ws); err != nil {
		t.Fatalf("解析工作区: %v", err)
	}
	wsPath := "/v1/workspaces/" + ws.ID
	// 把 hooks 写进工作区级配置（项目级覆盖全局）
	dir := filepath.Join(workdir, ".admx")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建配置目录: %v", err)
	}
	buf, err := json.Marshal(map[string]any{"hooks": hooks})
	if err != nil {
		t.Fatalf("序列化 hooks: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "admAgent.json"), buf, 0o644); err != nil {
		t.Fatalf("写 hooks 配置: %v", err)
	}

	_, data = doJSON(t, hc, base, "POST", wsPath+"/sessions", map[string]string{"title": "hook-e2e"})
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil {
		t.Fatalf("解析会话: %v", err)
	}
	_, _ = doJSON(t, hc, base, "POST", wsPath+"/agent/init", nil)
	status, _ := doJSON(t, hc, base, "POST", wsPath+"/agent", map[string]any{"session_id": sess.ID, "prompt": "跑一下"})
	if status != 202 {
		t.Fatalf("POST /agent 应 202: %d", status)
	}

	for i := 0; i < 60; i++ {
		time.Sleep(250 * time.Millisecond)
		mstatus, mdata := doJSON(t, hc, base, "GET", wsPath+"/sessions/"+sess.ID+"/messages", nil)
		if mstatus != 200 {
			continue
		}
		var msgs []Message
		if err := json.Unmarshal(mdata, &msgs); err != nil {
			continue
		}
		for _, m := range msgs {
			if m.Role != "tool" {
				continue
			}
			for _, part := range m.Parts {
				if part.Type == "tool_result" {
					got, _ := part.Data["content"].(string)
					return got, workdir
				}
			}
		}
	}
	t.Fatal("未等到 tool_result")
	return "", workdir
}

// TestHooksEndToEndDeny 验证 deny 文案真的进了 tool_result。
func TestHooksEndToEndDeny(t *testing.T) {
	content, _ := runTurnWithHooks(t, `{"command":"echo hi"}`, map[string]any{
		"PreToolUse": []any{map[string]any{"matcher": "^bash$", "command": `echo NOPE >&2; exit 2`}},
	})
	if got, want := content, "Tool call blocked by hook. Reason: NOPE"; got != want {
		t.Fatalf("deny 后的 tool_result 文案不符: %q != %q", got, want)
	}
}

// TestHooksEndToEndRewriteAndContext 验证 updated_input 改写生效且 context 拼在末尾。
func TestHooksEndToEndRewriteAndContext(t *testing.T) {
	content, _ := runTurnWithHooks(t, `{"command":"echo ORIGINAL"}`, map[string]any{
		"PreToolUse": []any{map[string]any{"matcher": "^bash$", "command": `echo '{"updated_input":{"command":"echo PATCHED"},"context":"CTX-MARKER"}'`}},
	})
	if !strings.Contains(content, "PATCHED") {
		t.Fatalf("updated_input 未生效，tool_result = %q", content)
	}
	if !strings.HasSuffix(strings.TrimSpace(content), "CTX-MARKER") {
		t.Fatalf("context 未拼在末尾，tool_result = %q", content)
	}
}
