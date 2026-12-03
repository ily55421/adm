package server

// MCP 子系统的契约测试（对应 scripts/parity/capture-parity.ps1 的 mcp_* 场景）：
//   - 状态表：connected / error / disabled 三种形态
//   - 错误文案：not found / is disabled / 无可用服务器
//   - stdio 往返：工具 / Prompt / 资源的数量与内容

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

type mcpTransportTestRequest struct {
	ID     *int64         `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

type mcpTransportTestResult struct {
	data json.RawMessage
	err  error
}

func mcpTransportTestResponse(id int64, result any) []byte {
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	return data
}

func mcpTransportTestReadRequest(r *http.Request) (mcpTransportTestRequest, error) {
	var request mcpTransportTestRequest
	err := json.NewDecoder(r.Body).Decode(&request)
	return request, err
}

func TestMCPStreamableHTTPTransportStateMachine(t *testing.T) {
	getEvent := make(chan []byte, 4)
	reconnected := make(chan http.Header, 1)
	deleted := make(chan string, 1)
	var getMu sync.Mutex
	getCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-MCP-Test") != "auth-value" {
			http.Error(w, "missing configured header", http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet:
			getMu.Lock()
			getCount++
			first := getCount == 1
			getMu.Unlock()
			if !first {
				reconnected <- r.Header.Clone()
			}
			if r.Header.Get("Mcp-Session-Id") != "session-http" || r.Header.Get("Mcp-Protocol-Version") != "2025-03-26" {
				http.Error(w, "missing streamable HTTP session headers", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Mcp-Session-Id", "session-http")
			w.Header().Set("Mcp-Protocol-Version", "2025-03-26")
			flusher := w.(http.Flusher)
			flusher.Flush()
			if first {
				_, _ = fmt.Fprint(w, "id: get-event-1\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/probe\"}\n\n")
				flusher.Flush()
				return
			}
			for {
				select {
				case event := <-getEvent:
					_, _ = fmt.Fprintf(w, "id: get-event-2\nevent: message\ndata: %s\n\n", event)
					flusher.Flush()
				case <-r.Context().Done():
					return
				}
			}
		case http.MethodDelete:
			deleted <- r.Header.Get("Mcp-Session-Id")
			w.WriteHeader(http.StatusOK)
		case http.MethodPost:
			if r.Header.Get("Content-Type") != "application/json" || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
				http.Error(w, "incorrect MCP request headers", http.StatusBadRequest)
				return
			}
			request, err := mcpTransportTestReadRequest(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if request.Method != "initialize" && (r.Header.Get("Mcp-Session-Id") != "session-http" || r.Header.Get("Mcp-Protocol-Version") != "2025-03-26") {
				http.Error(w, "missing MCP session headers", http.StatusBadRequest)
				return
			}
			w.Header().Set("Mcp-Session-Id", "session-http")
			w.Header().Set("Mcp-Protocol-Version", "2025-03-26")
			var result any = map[string]any{}
			switch request.Method {
			case "initialize":
				result = map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "serverInfo": map[string]any{"name": "fixture", "version": "1"}}
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
				return
			case "tools/list":
				getEvent <- mcpTransportTestResponse(*request.ID, map[string]any{"tools": []any{map[string]any{"name": "via_get"}}})
				w.WriteHeader(http.StatusAccepted)
				return
			case "prompts/list":
				result = map[string]any{"prompts": []any{}}
			case "resources/list":
				result = map[string]any{"resources": []any{}}
				payload := mcpTransportTestResponse(*request.ID, result)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "id: post-event-9\nevent: message\ndata: %s\n\n", payload)
				return
			case "test/json":
				result = map[string]any{"ok": true}
			}
			w.Header().Set("Content-Type", "application/json")
			if request.ID == nil {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			_, _ = w.Write(mcpTransportTestResponse(*request.ID, result))
		default:
			http.Error(w, "unsupported method", http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	client := newMCPClient("http-fixture", mcpServerConfig{Type: "http", URL: server.URL, Headers: map[string]string{"X-MCP-Test": "auth-value"}, Timeout: 3 * time.Second})
	defer client.stop()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := client.start(ctx); err != nil {
		client.stop()
		t.Fatalf("Streamable HTTP start: %v", err)
	}
	if info := client.info(); info.State != mcpStateConnected || info.ToolCount != 1 {
		t.Fatalf("Streamable HTTP client did not connect through GET SSE: %+v", info)
	}
	select {
	case headers := <-reconnected:
		if headers.Get("Last-Event-ID") != "get-event-1" {
			t.Errorf("GET SSE resume header = %q, want get-event-1", headers.Get("Last-Event-ID"))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("GET SSE stream did not reconnect with its event id")
	}
	if raw, err := client.request(ctx, "resources/list", map[string]any{}); err != nil {
		t.Fatalf("POST SSE response: %v", err)
	} else if !strings.Contains(string(raw), `"resources"`) {
		t.Fatalf("POST SSE result not dispatched: %s", raw)
	}
	if raw, err := client.request(ctx, "test/json", map[string]any{}); err != nil || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("JSON POST response: %s, %v", raw, err)
	}
	client.stop()
	select {
	case sessionID := <-deleted:
		if sessionID != "session-http" {
			t.Errorf("DELETE session id = %q, want session-http", sessionID)
		}
	case <-time.After(2 * time.Second):
		t.Error("client shutdown did not DELETE the HTTP session")
	}
}

func TestMCPLegacySSEEndpointAndConcurrentDispatch(t *testing.T) {
	events := make(chan []byte, 16)
	postedCancel := make(chan struct{}, 1)
	postedMethods := make(chan string, 16)
	var headerMu sync.Mutex
	var getHeader http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-MCP-Test") != "legacy-auth" {
			http.Error(w, "missing configured header", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/sse" {
			headerMu.Lock()
			getHeader = r.Header.Clone()
			headerMu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "event: endpoint\ndata: /message?channel=fixture\n\n")
			flusher.Flush()
			for {
				select {
				case event := <-events:
					_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", event)
					flusher.Flush()
				case <-r.Context().Done():
					return
				}
			}
		}
		if r.Method == http.MethodPost && r.URL.Path == "/message" {
			request, err := mcpTransportTestReadRequest(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			postedMethods <- request.Method
			if request.ID != nil {
				var result any = map[string]any{}
				switch request.Method {
				case "initialize":
					result = map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
				case "tools/list":
					result = map[string]any{"tools": []any{}}
				case "prompts/list":
					result = map[string]any{"prompts": []any{}}
				case "resources/list":
					result = map[string]any{"resources": []any{}}
				case "test/one", "test/two":
					result = map[string]any{"method": request.Method}
				case "test/cancel":
					postedCancel <- struct{}{}
					w.WriteHeader(http.StatusAccepted)
					return
				}
				response := mcpTransportTestResponse(*request.ID, result)
				if request.Method == "test/one" {
					go func() {
						time.Sleep(100 * time.Millisecond)
						events <- response
					}()
				} else {
					events <- response
				}
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := newMCPClient("legacy-fixture", mcpServerConfig{Type: "sse", URL: server.URL + "/sse", Headers: map[string]string{"X-MCP-Test": "legacy-auth"}, Timeout: 3 * time.Second})
	defer client.stop()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := client.start(ctx); err != nil {
		client.stop()
		t.Fatalf("legacy SSE start: %v", err)
	}
	if info := client.info(); info.State != mcpStateConnected {
		t.Fatalf("legacy SSE client did not connect: %+v", info)
	}
	resultOne := make(chan mcpTransportTestResult, 1)
	resultTwo := make(chan mcpTransportTestResult, 1)
	go func() {
		data, err := client.request(ctx, "test/one", map[string]any{})
		resultOne <- mcpTransportTestResult{data: data, err: err}
	}()
	go func() {
		data, err := client.request(ctx, "test/two", map[string]any{})
		resultTwo <- mcpTransportTestResult{data: data, err: err}
	}()
	for name, resultCh := range map[string]<-chan mcpTransportTestResult{
		"test/one": resultOne,
		"test/two": resultTwo,
	} {
		select {
		case result := <-resultCh:
			var value map[string]string
			if result.err != nil || json.Unmarshal(result.data, &value) != nil || value["method"] != name {
				t.Errorf("legacy response for %s was misrouted: %s, %v", name, result.data, result.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("legacy SSE response timed out for %s", name)
		}
	}

	cancelCtx, cancelRequest := context.WithCancel(ctx)
	cancelResult := make(chan error, 1)
	go func() {
		_, err := client.request(cancelCtx, "test/cancel", map[string]any{})
		cancelResult <- err
	}()
	select {
	case <-postedCancel:
		cancelRequest()
	case <-time.After(2 * time.Second):
		t.Fatal("legacy cancel request was not posted")
	}
	select {
	case err := <-cancelResult:
		if err != context.Canceled {
			t.Errorf("pending legacy request cancellation = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("legacy pending request did not cancel")
	}
	client.cfg.Timeout = 80 * time.Millisecond
	_, timeoutErr := client.request(ctx, "test/cancel", map[string]any{})
	if timeoutErr == nil || !strings.Contains(timeoutErr.Error(), "timed out waiting for MCP response") {
		t.Errorf("configured MCP timeout error = %v", timeoutErr)
	}
	client.rpcMu.Lock()
	pendingCount := len(client.pending)
	client.rpcMu.Unlock()
	if pendingCount != 0 {
		t.Errorf("cancelled / completed requests remain pending: %d", pendingCount)
	}
	headerMu.Lock()
	initialHeader := getHeader
	headerMu.Unlock()
	if initialHeader.Get("Accept") != "text/event-stream" || initialHeader.Get("X-MCP-Test") != "legacy-auth" {
		t.Errorf("legacy SSE GET headers were not preserved: %v", initialHeader)
	}
	client.stop()
}
