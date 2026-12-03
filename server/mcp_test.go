package server

// MCP 子系统的契约测试（对应 scripts/parity/capture-parity.ps1 的 mcp_* 场景）：
//   - 状态表：connected / error / disabled 三种形态
//   - 错误文案：not found / is disabled / 无可用服务器
//   - stdio 往返：工具 / Prompt / 资源的数量与内容

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// patchGlobalConfigMCP 把 mcp 段写进当前测试的全局配置（必须在建工作区之前调）。
func patchGlobalConfigMCP(t *testing.T, mcp map[string]any) {
	t.Helper()
	dir := os.Getenv("ADMAGENT_DATA_DIR")
	if dir == "" {
		t.Fatal("ADMAGENT_DATA_DIR 未设置")
	}
	path := filepath.Join(dir, "admAgent.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读配置: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("解析配置: %v", err)
	}
	cfg["mcp"] = mcp
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("序列化配置: %v", err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatalf("写配置: %v", err)
	}
}

// newMCPTestWorkspace 建工作区并返回工作区 URL 前缀。
func newMCPTestWorkspace(t *testing.T, hc *http.Client, base, workdir string) string {
	t.Helper()
	status, data := doJSON(t, hc, base, "POST", "/v1/workspaces", map[string]string{
		"path": workdir, "client_id": "22222222-2222-2222-2222-222222222222",
	})
	if status != 200 {
		t.Fatalf("create workspace: %d %s", status, data)
	}
	var ws Workspace
	if err := json.Unmarshal(data, &ws); err != nil {
		t.Fatalf("workspace 解析失败: %v", err)
	}
	return "/v1/workspaces/" + ws.ID
}

// TestMCPNoServersMessage 校验没有任何可用 MCP 时的文案。
func TestMCPNoServersMessage(t *testing.T) {
	_, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)

	status, data := doJSON(t, hc, base, "GET", wsPath+"/mcp/states", nil)
	if status != 200 || strings.TrimSpace(string(data)) != "{}" {
		t.Fatalf("无配置时 states 应为 {}: %d %s", status, data)
	}
	status, data = doJSON(t, hc, base, "POST", wsPath+"/mcp/read-resource", map[string]string{"name": "nope", "uri": "test://x"})
	if status != 500 {
		t.Fatalf("未知 mcp 应 500: %d %s", status, data)
	}
	if !strings.Contains(string(data), "none (no MCP server is enabled)") {
		t.Fatalf("空列表文案不符: %s", data)
	}
}

// TestMCPErrorAndDisabledStates 校验 error / disabled 状态与错误文案。
func TestMCPErrorAndDisabledStates(t *testing.T) {
	_, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	patchGlobalConfigMCP(t, map[string]any{
		"broken": map[string]any{"type": "stdio", "command": "definitely-not-a-real-binary-xyz"},
		"off":    map[string]any{"type": "stdio", "command": "node", "disabled": true},
	})
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	time.Sleep(600 * time.Millisecond)

	status, data := doJSON(t, hc, base, "GET", wsPath+"/mcp/states", nil)
	if status != 200 {
		t.Fatalf("states: %d %s", status, data)
	}
	var states map[string]MCPClientInfo
	if err := json.Unmarshal(data, &states); err != nil {
		t.Fatalf("states 解析失败: %v", err)
	}
	if st := states["broken"]; st.State != mcpStateError || !strings.Contains(st.Error, "executable file not found") {
		t.Fatalf("broken 应为 error + exec 文案: %+v", st)
	}
	if st := states["off"]; st.State != mcpStateDisabled {
		t.Fatalf("off 应为 disabled: %+v", st)
	}
	// docker 条目在 docker/* 被调用前不出现
	if _, ok := states["docker"]; ok {
		t.Fatalf("docker 不应在未调用 docker/* 时出现: %+v", states)
	}

	status, data = doJSON(t, hc, base, "POST", wsPath+"/mcp/read-resource", map[string]string{"name": "nope", "uri": "test://x"})
	if status != 500 || !strings.Contains(string(data), "mcp 'nope' not found; enabled MCP servers: broken.") {
		t.Fatalf("not found 文案不符: %d %s", status, data)
	}
	status, data = doJSON(t, hc, base, "POST", wsPath+"/mcp/read-resource", map[string]string{"name": "off", "uri": "test://x"})
	if status != 500 || !strings.Contains(string(data), "mcp 'off' is disabled; enabled MCP servers: broken") {
		t.Fatalf("disabled 文案不符: %d %s", status, data)
	}

	// refresh 对未知 name 也回 200（实测行为）
	status, _ = doJSON(t, hc, base, "POST", wsPath+"/mcp/refresh-tools", map[string]string{"name": "nope"})
	if status != 200 {
		t.Fatalf("refresh 未知 name 应 200: %d", status)
	}

	// docker/disable → 200，并让 states 出现 disabled 条目
	status, _ = doJSON(t, hc, base, "POST", wsPath+"/mcp/docker/disable", struct{}{})
	if status != 200 {
		t.Fatalf("docker disable 应 200: %d", status)
	}
	status, data = doJSON(t, hc, base, "GET", wsPath+"/mcp/states", nil)
	if err := json.Unmarshal(data, &states); err != nil {
		t.Fatalf("states 解析失败: %v", err)
	}
	if st, ok := states["docker"]; !ok || st.State != mcpStateDisabled {
		t.Fatalf("docker 条目应存在且为 disabled: %+v", states["docker"])
	}
}

// TestMCPStdioRoundTrip 用真实 stdio 服务器验证连接、计数与读资源 / 取 Prompt。
func TestMCPStdioRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("本机无 node，跳过 MCP stdio 往返")
	}
	script := filepath.Join(t.TempDir(), "mcp-fixture.cjs")
	const src = `const readline = require('node:readline');
const rl = readline.createInterface({ input: process.stdin });
const tools = [{ name: 'echo', description: 'Echo text', inputSchema: { type: 'object', properties: { text: { type: 'string' } } } }];
const prompts = [{ name: 'greet', description: 'Greeting prompt' }];
const resources = [{ uri: 'test://resource/hello', name: 'hello', mimeType: 'text/plain' }];
function send(m) { process.stdout.write(JSON.stringify(m) + '\n'); }
rl.on('line', (line) => {
  line = line.trim(); if (!line) return;
  let msg; try { msg = JSON.parse(line); } catch (_) { return; }
  const id = msg.id;
  if (!msg.method) { if (id != null) send({ jsonrpc: '2.0', id, result: {} }); return; }
  switch (msg.method) {
    case 'initialize': if (id != null) send({ jsonrpc: '2.0', id, result: { protocolVersion: '2024-11-05', capabilities: {}, serverInfo: { name: 'fixture', version: '1.0.0' } } }); return;
    case 'notifications/initialized': return;
    case 'tools/list': if (id != null) send({ jsonrpc: '2.0', id, result: { tools } }); return;
    case 'prompts/list': if (id != null) send({ jsonrpc: '2.0', id, result: { prompts } }); return;
    case 'resources/list': if (id != null) send({ jsonrpc: '2.0', id, result: { resources } }); return;
    case 'resources/read': if (id != null) send({ jsonrpc: '2.0', id, result: { contents: [{ uri: (msg.params || {}).uri || '', mimeType: 'text/plain', text: 'hello from fixture' }] } }); return;
    case 'prompts/get': if (id != null) send({ jsonrpc: '2.0', id, result: { messages: [{ role: 'user', content: { type: 'text', text: 'hello ' + (((msg.params || {}).arguments || {}).who || 'world') } }] } }); return;
    case 'tools/call': if (id != null) send({ jsonrpc: '2.0', id, result: { content: [{ type: 'text', text: 'echo:' + (((msg.params || {}).arguments || {}).text || '') }] } }); return;
    default: if (id != null) send({ jsonrpc: '2.0', id, result: {} }); return;
  }
});
`
	if err := os.WriteFile(script, []byte(src), 0o644); err != nil {
		t.Fatalf("写夹具: %v", err)
	}

	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	patchGlobalConfigMCP(t, map[string]any{
		"echo": map[string]any{"type": "stdio", "command": "node", "args": []string{script}},
	})
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)

	deadline := time.Now().Add(15 * time.Second)
	var states map[string]MCPClientInfo
	for {
		_, data := doJSON(t, hc, base, "GET", wsPath+"/mcp/states", nil)
		states = nil
		_ = json.Unmarshal(data, &states)
		if st, ok := states["echo"]; ok && st.State == mcpStateConnected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("echo 未在 15s 内连接: %+v", states["echo"])
		}
		time.Sleep(200 * time.Millisecond)
	}
	st := states["echo"]
	if st.ToolCount != 1 || st.PromptCount != 1 || st.ResourceCount != 1 {
		t.Fatalf("计数不符: %+v", st)
	}
	if st.ConnectedAt.IsZero() {
		t.Fatalf("connected 时 connected_at 不应为零值: %+v", st)
	}

	status, data := doJSON(t, hc, base, "POST", wsPath+"/mcp/read-resource", map[string]string{"name": "echo", "uri": "test://resource/hello"})
	if status != 200 {
		t.Fatalf("read-resource: %d %s", status, data)
	}
	var contents []mcpResourceContent
	if err := json.Unmarshal(data, &contents); err != nil {
		t.Fatalf("contents 解析失败: %v", err)
	}
	if len(contents) != 1 || contents[0].Text != "hello from fixture" || contents[0].MIMEType != "text/plain" {
		t.Fatalf("资源内容不符: %+v", contents)
	}

	status, data = doJSON(t, hc, base, "POST", wsPath+"/mcp/get-prompt", map[string]any{
		"client_id": "echo", "prompt_id": "greet", "args": map[string]string{"who": "adm"},
	})
	if status != 200 {
		t.Fatalf("get-prompt: %d %s", status, data)
	}
	var pr mcpGetPromptResponse
	if err := json.Unmarshal(data, &pr); err != nil {
		t.Fatalf("prompt 解析失败: %v", err)
	}
	if pr.Prompt != "hello adm" {
		t.Fatalf("prompt 文本不符: %q", pr.Prompt)
	}

	// agent 工具目录：MCP 工具 + 两条资源元工具
	var wsObj *workspace
	s.mu.Lock()
	for _, w := range s.workspaces {
		wsObj = w
	}
	s.mu.Unlock()
	if wsObj == nil {
		t.Fatal("未找到工作区")
	}
	var names []string
	for _, d := range wsObj.mcpToolDefs() {
		names = append(names, d.Name)
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{"list_mcp_resources", "read_mcp_resource", "mcp_echo_echo"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("工具目录缺少 %s: %v", want, names)
		}
	}
}
