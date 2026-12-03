package server

// 差分基座：同一套 HTTP 场景既能打外部原版 server（PARITY_BASEURL），
// 也能打进程内嵌 server（未设置时自己起一个）。
// 用法见 scripts/parity/capture-parity.ps1。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

type parityStep struct {
	ID     string `json:"id"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type parityCapture struct {
	Label   string       `json:"label"`
	Base    string       `json:"base"`
	Elapsed string       `json:"elapsed"`
	Steps   []parityStep `json:"steps"`
}

var (
	reUUID        = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	reUnix        = regexp.MustCompile(`\b1[6-9][0-9]{8}\b`)
	rePID         = regexp.MustCompile(`"pid":\s*[0-9]+`)
	reVersion     = regexp.MustCompile(`"version":"0\.4\.[0-9]+[^"]*"`)
	rePlanID      = regexp.MustCompile(`"plan_id":"lsp-plan-[0-9T.]+` + `"`)
	reExpires     = regexp.MustCompile(`"expires_at":"[^"]+"`)
	reConnectedAt = regexp.MustCompile(`"connected_at":"2[0-9]{3}-[^"]*"`)
	reProcToken   = regexp.MustCompile(`"proc_start_token":"[0-9a-f]{32}"`)
	reLogFile     = regexp.MustCompile(`"log_file":"[^"]*"`)
)

type parityClient struct {
	t      *testing.T
	base   string
	wsPath string
	steps  []parityStep
}

func (c *parityClient) norm(s string) string {
	s = strings.ReplaceAll(s, c.wsPath, "<ws_path>")
	s = strings.ReplaceAll(s, strings.ReplaceAll(c.wsPath, `\`, `\\`), "<ws_path>")
	s = reUUID.ReplaceAllString(s, "<uuid>")
	// 占位必须保持 JSON 合法（早先用 <pid>/<ts> 会让数组类响应解析失败，误报差异）
	s = rePID.ReplaceAllString(s, `"pid":1234`)
	s = reUnix.ReplaceAllString(s, "1700000000")
	// connected_at 是「本次连接时间」（每次运行不同）；零值不动，保留「未连接」语义
	s = reConnectedAt.ReplaceAllString(s, `"connected_at":"<ts>"`)
	// 数据目录后缀是已文档化的隔离差异（.admAgent ↔ .admx），归一化后再比
	for _, ext := range []string{`.admAgent`, `.admx`} {
		s = strings.ReplaceAll(s, `\\`+ext, `<data>`)
		s = strings.ReplaceAll(s, ext, `<data>`)
	}
	// 服务端版本串属身份字段（内嵌为 0.4.9-admx.N），归一化后再比
	s = reVersion.ReplaceAllString(s, `"version":"0.4.<minor>-<build>"`)
	// 进程启动 token 与日志路径是运行环境信息，保留字段形态但不比较具体值
	s = reProcToken.ReplaceAllString(s, `"proc_start_token":"<proc_start_token>"`)
	s = reLogFile.ReplaceAllString(s, `"log_file":"<log_file>"`)
	// 计划 id / 过期时间每次请求都变，只校验形态
	s = rePlanID.ReplaceAllString(s, `"plan_id":"<plan_id>"`)
	s = reExpires.ReplaceAllString(s, `"expires_at":"<ts>"`)
	// managed LSP 安装目录是已文档化的隔离差异（<data>\admAgent\cache\lsp ↔ <data>\cache\lsp）
	for _, seg := range []string{`admAgent\\cache\\lsp`, `global\\cache\\lsp`, `cache\\lsp`} {
		s = strings.ReplaceAll(s, seg, `<install_dir>`)
	}
	// go test 会向测试进程注入 <GOROOT>/bin；原版是独立拉起的进程，PATH 里没有这条。
	// PATH 内容属环境信息而非契约，其余字段仍逐字比较。
	if goroot := runtime.GOROOT(); goroot != "" {
		q, _ := json.Marshal(filepath.Join(goroot, "bin"))
		s = strings.ReplaceAll(s, string(q)+",", "")
		s = strings.ReplaceAll(s, ","+string(q), "")
		s = strings.ReplaceAll(s, string(q), "")
	}
	return strings.TrimSpace(s)
}

func (c *parityClient) do(method, path string, body any) (int, string) {
	c.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatalf("marshal %s: %v", path, err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rdr)
	if err != nil {
		c.t.Fatalf("request %s: %v", path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	cl := &http.Client{Timeout: 240 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(raw)
}

func (c *parityClient) rec(id, method, path string, body any) (int, string) {
	status, out := c.do(method, path, body)
	c.steps = append(c.steps, parityStep{ID: id, Method: method, Path: path, Status: status, Body: c.norm(out)})
	return status, out
}

func waitHealthy(t *testing.T, base string) {
	t.Helper()
	cl := &http.Client{Timeout: 2 * time.Second}
	for i := 0; i < 80; i++ {
		resp, err := cl.Get(base + "/v1/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("server not healthy: %s", base)
}

func mustID(t *testing.T, body string) string {
	t.Helper()
	var v struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.ID == "" {
		t.Fatalf("cannot extract id from %q (err=%v)", body, err)
	}
	return v.ID
}

var _ = fmt.Sprintf
var _ = os.Getenv
var _ = filepath.Join
var _ = sort.Strings

// TestParityCapture 抓取一套固定场景的响应，供原版与内嵌做差分。
func TestParityCapture(t *testing.T) {
	label := os.Getenv("PARITY_LABEL")
	if label == "" {
		label = "target"
	}
	out := os.Getenv("PARITY_OUT")
	base := os.Getenv("PARITY_BASEURL")
	wsRoot := os.Getenv("PARITY_WS")
	if wsRoot == "" {
		wsRoot = t.TempDir()
	}
	wsPath := filepath.Join(wsRoot, "ws")
	if err := os.MkdirAll(wsPath, 0o755); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	if base == "" {
		srv := NewServer()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = srv.Listen(ln) }()
		defer srv.Close()
		base = "http://" + ln.Addr().String()
		waitHealthy(t, base)
	}

	c := &parityClient{t: t, base: base, wsPath: wsPath}

	c.rec("health", "GET", "/v1/health", nil)
	c.rec("version", "GET", "/v1/version", nil)
	c.rec("log_level_get", "GET", "/v1/log/level", nil)
	c.rec("log_level_empty", "POST", "/v1/log/level", struct{}{})
	c.rec("log_level_invalid", "POST", "/v1/log/level", map[string]string{"level": "invalid"})
	c.rec("log_level_debug", "POST", "/v1/log/level", map[string]string{"level": "DEBUG"})
	c.rec("log_level_info", "POST", "/v1/log/level", map[string]string{"level": "INFO"})
	c.rec("log_source_get", "GET", "/v1/log/source", nil)
	c.rec("log_source_empty", "POST", "/v1/log/source", struct{}{})
	c.rec("log_source_invalid", "POST", "/v1/log/source", map[string]any{"desktop_log": "server", "boot": "parity", "schema": 1})
	c.rec("log_source_valid", "POST", "/v1/log/source", map[string]any{"desktop_log": filepath.Join(wsRoot, "adm-desktop.jsonl"), "boot": "parity", "schema": 1})
	c.rec("config", "GET", "/v1/config", nil)
	c.rec("models", "GET", "/v1/models", nil)
	c.rec("models_status", "GET", "/v1/models/status", nil)
	c.rec("lsp_catalog", "GET", "/v1/lsp/catalog", nil)
	c.rec("lsp_doctor", "POST", "/v1/lsp/doctor", struct{}{})
	c.rec("lsp_jobs", "GET", "/v1/lsp/jobs", nil)

	// Stage 8 取证：Swagger 文档与 analytics（先落盘原版契约，再实现）
	c.rec("docs_json", "GET", "/v1/docs/doc.json", nil)
	c.rec("docs_index", "GET", "/v1/docs/", nil)
	c.rec("docs_index_html", "GET", "/v1/docs/index.html", nil)
	c.rec("docs_unknown", "GET", "/v1/docs/does-not-exist.txt", nil)
	c.rec("analytics_events_empty", "POST", "/v1/analytics/events", struct{}{})
	c.rec("analytics_events_array", "POST", "/v1/analytics/events", []any{})
	c.rec("analytics_events_object", "POST", "/v1/analytics/events", map[string]any{"event": "parity-probe", "properties": map[string]string{"source": "parity"}})
	c.rec("analytics_events_get", "GET", "/v1/analytics/events", nil)

	c.rec("lsp_install_plan", "POST", "/v1/lsp/install", map[string]string{"name": "gopls"})
	c.rec("lsp_install_unknown", "POST", "/v1/lsp/install", map[string]string{"name": "nope-server"})
	c.rec("lsp_fix_bad_action", "POST", "/v1/lsp/fix", map[string]string{"name": "gopls", "action": "nonsense"})
	c.rec("lsp_uninstall_absent", "POST", "/v1/lsp/uninstall", map[string]string{"name": "gopls"})
	c.rec("lsp_job_detail_unknown", "GET", "/v1/lsp/jobs/does-not-exist", nil)
	c.rec("lsp_job_cancel_unknown", "POST", "/v1/lsp/jobs/does-not-exist/cancel", struct{}{})

	st, body := c.rec("workspace_create", "POST", "/v1/workspaces", map[string]string{
		"path":      wsPath,
		"client_id": "6f1c9f9e-2a5b-4c31-9d0a-3f5f8f0a1b2c",
	})
	if st != http.StatusOK && st != http.StatusCreated {
		t.Fatalf("create workspace failed: %d %s", st, body)
	}
	wsID := mustID(t, body)
	ws := "/v1/workspaces/" + wsID

	c.rec("workspaces_list", "GET", "/v1/workspaces", nil)
	c.rec("workspace_get", "GET", ws, nil)
	c.rec("config_reload", "POST", ws+"/config/reload", struct{}{})
	c.rec("providers", "GET", ws+"/providers", nil)
	c.rec("skills", "GET", ws+"/skills", nil)
	c.rec("skills_reload", "POST", ws+"/skills/reload", struct{}{})
	c.rec("permissions_skip", "GET", ws+"/permissions/skip", nil)
	c.rec("project_needs_init", "GET", ws+"/project/needs-init", nil)
	// Stage 8 取证：此前未能判定的两个端点
	c.rec("current_session_get_noclient", "GET", ws+"/current-session", nil)
	c.rec("current_session_get_unattached", "GET", ws+"/current-session?client_id=6f1c9f9e-2a5b-4c31-9d0a-3f5f8f0a1b2c", nil)
	c.rec("lsp_singular", "GET", ws+"/lsp", nil)
	c.rec("lsps", "GET", ws+"/lsps", nil)
	c.rec("lsp_start_unknown", "POST", ws+"/lsps/nope/start", struct{}{})
	c.rec("lsp_restart_gopls", "POST", ws+"/lsps/gopls/restart", struct{}{})
	c.rec("lsps_after_restart", "GET", ws+"/lsps", nil)
	c.rec("lsp_diag_gopls", "GET", ws+"/lsps/gopls/diagnostics", nil)
	c.rec("lsp_stop_all", "POST", ws+"/lsps/stop", struct{}{})
	// MCP：先等客户端连上（原版同样是异步连接）
	time.Sleep(1500 * time.Millisecond)
	c.rec("mcp_states", "GET", ws+"/mcp/states", nil)
	c.rec("mcp_refresh_tools", "POST", ws+"/mcp/refresh-tools", map[string]string{"name": "echo"})
	c.rec("mcp_refresh_tools_unknown", "POST", ws+"/mcp/refresh-tools", map[string]string{"name": "nope"})
	c.rec("mcp_refresh_prompts", "POST", ws+"/mcp/refresh-prompts", map[string]string{"name": "echo"})
	c.rec("mcp_refresh_resources", "POST", ws+"/mcp/refresh-resources", map[string]string{"name": "echo"})
	c.rec("mcp_read_resource", "POST", ws+"/mcp/read-resource", map[string]string{"name": "echo", "uri": "test://resource/hello"})
	c.rec("mcp_read_resource_unknown", "POST", ws+"/mcp/read-resource", map[string]string{"name": "nope", "uri": "test://x"})
	c.rec("mcp_read_resource_disabled", "POST", ws+"/mcp/read-resource", map[string]string{"name": "off", "uri": "test://x"})
	c.rec("mcp_get_prompt", "POST", ws+"/mcp/get-prompt", map[string]any{"client_id": "echo", "prompt_id": "greet", "args": map[string]string{"who": "adm"}})
	c.rec("mcp_get_prompt_unknown", "POST", ws+"/mcp/get-prompt", map[string]any{"client_id": "nope", "prompt_id": "greet", "args": map[string]string{}})
	c.rec("mcp_docker_disable", "POST", ws+"/mcp/docker/disable", struct{}{})
	c.rec("mcp_states_after", "GET", ws+"/mcp/states", nil)
	c.rec("sessions_list", "GET", ws+"/sessions", nil)

	st, body = c.rec("session_create", "POST", ws+"/sessions", struct{}{})
	if st != http.StatusOK && st != http.StatusCreated {
		t.Fatalf("create session failed: %d %s", st, body)
	}
	sid := mustID(t, body)
	ses := ws + "/sessions/" + sid

	c.rec("session_get", "GET", ses, nil)
	c.rec("agent_init", "POST", ws+"/agent/init", struct{}{})
	c.rec("agent_info", "GET", ws+"/agent", nil)
	c.rec("agent_session", "GET", ws+"/agent/sessions/"+sid, nil)
	c.rec("prompts_queued", "GET", ws+"/agent/sessions/"+sid+"/prompts/queued", nil)
	c.rec("prompts_list", "GET", ws+"/agent/sessions/"+sid+"/prompts/list", nil)
	c.rec("summarize", "POST", ws+"/agent/sessions/"+sid+"/summarize", struct{}{})
	// Stage 4：空会话压缩是 200 no-op；冷却期内重复调用同样 200 且不改变会话
	c.rec("summarize_cooldown", "POST", ws+"/agent/sessions/"+sid+"/summarize", struct{}{})
	c.rec("summarize_unknown_session", "POST", ws+"/agent/sessions/does-not-exist/summarize", struct{}{})
	c.rec("session_after_summarize", "GET", ses, nil)
	c.rec("messages_after_summarize", "GET", ses+"/messages", nil)
	c.rec("undo_empty", "POST", ws+"/agent/sessions/"+sid+"/undo", struct{}{})
	c.rec("undo_anchor_unknown", "POST", ws+"/agent/sessions/"+sid+"/undo", map[string]string{"anchor": "00000000-0000-0000-0000-000000000000"})
	c.rec("shell_echo", "POST", ws+"/agent/sessions/"+sid+"/shell", struct {
		Command string `json:"command"`
	}{Command: "echo parity"})
	c.rec("history", "GET", ses+"/history", nil)
	c.rec("messages", "GET", ses+"/messages", nil)
	c.rec("filetracker_files", "GET", ses+"/filetracker/files", nil)
	c.rec("session_delete", "DELETE", ses, nil)
	c.rec("workspace_delete", "DELETE", ws, nil)

	cap := parityCapture{Label: label, Base: base, Elapsed: time.Since(started).String(), Steps: c.steps}
	if out != "" {
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		buf, err := json.MarshalIndent(cap, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "capture-"+label+".json"), buf, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("captured %d steps (label=%s base=%s)", len(c.steps), label, base)
}
