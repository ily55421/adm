package server

// LSP 子系统的契约测试：目录、诊断、安装计划生命周期、客户端状态机。
// 验收口径与 scripts/parity/capture-parity.ps1 一致：状态/文案/字段形态与原版逐字对齐。

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLSPCatalogAndDoctor 校验兼容 catalog 与 doctor 的字段形态。
func TestLSPCatalogAndDoctor(t *testing.T) {
	_, _, hc, base, closeFn := newTestServer(t)
	defer closeFn()

	status, data := doJSON(t, hc, base, "GET", "/v1/lsp/catalog", nil)
	if status != 200 {
		t.Fatalf("catalog: %d %s", status, data)
	}
	var cat struct {
		Servers []lspCatalogEntry `json:"servers"`
	}
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatalf("catalog 解析失败: %v", err)
	}
	if len(cat.Servers) != len(lspSpecs) {
		t.Fatalf("servers 数量应为 %d，实际 %d", len(lspSpecs), len(cat.Servers))
	}
	for i, srv := range cat.Servers {
		if srv.Name != lspSpecs[i].Name {
			t.Fatalf("第 %d 项顺序不符：%s != %s", i, srv.Name, lspSpecs[i].Name)
		}
		if srv.DisplayName == "" || srv.Version == "" || srv.License == "" || srv.Source == "" {
			t.Fatalf("%s 元数据缺失: %+v", srv.Name, srv)
		}
		if len(srv.Platforms) != len(lspPlatforms) {
			t.Fatalf("%s platforms 数量不符: %v", srv.Name, srv.Platforms)
		}
		if srv.Fix == nil || srv.Fix.Kind != "install_server" || !srv.Fix.RequiresConfirm {
			t.Fatalf("%s fix 建议异常: %+v", srv.Name, srv.Fix)
		}
		if srv.Runtime.Kind != lspSpecs[i].RuntimeKind {
			t.Fatalf("%s runtime.kind 不符: %s", srv.Name, srv.Runtime.Kind)
		}
	}
	// vtsls 独有 guide
	for _, srv := range cat.Servers {
		if srv.Name == "vtsls" && srv.Guide == nil {
			t.Fatalf("vtsls 应带 guide")
		}
	}

	status, data = doJSON(t, hc, base, "POST", "/v1/lsp/doctor", struct{}{})
	if status != 200 {
		t.Fatalf("doctor: %d %s", status, data)
	}
	var doc lspDoctorResponse
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("doctor 解析失败: %v", err)
	}
	if len(doc.Runtime) != 3 {
		t.Fatalf("doctor.runtime 应固定三组（node/python/go）: %+v", doc.Runtime)
	}
	for i, kind := range []string{"node", "python", "go"} {
		if doc.Runtime[i].Kind != kind {
			t.Fatalf("doctor.runtime[%d] 应为 %s，实际 %s", i, kind, doc.Runtime[i].Kind)
		}
	}
	if doc.InstallDir.Path == "" || !doc.InstallDir.Writable {
		t.Fatalf("install_dir 异常: %+v", doc.InstallDir)
	}
	if len(doc.Path) == 0 {
		t.Fatalf("doctor.path 不应为空")
	}
}

// TestLSPPlanLifecycle 校验计划阶段与各类错误文案。
func TestLSPPlanLifecycle(t *testing.T) {
	_, _, hc, base, closeFn := newTestServer(t)
	defer closeFn()

	status, data := doJSON(t, hc, base, "POST", "/v1/lsp/install", map[string]string{"name": "gopls"})
	if status != 200 {
		t.Fatalf("install plan: %d %s", status, data)
	}
	var plan lspPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		t.Fatalf("plan 解析失败: %v", err)
	}
	if plan.PlanID == "" || !strings.HasPrefix(plan.PlanID, "lsp-plan-") {
		t.Fatalf("plan_id 形态不符: %q", plan.PlanID)
	}
	if plan.Action != "install_server" || !plan.RequiresConfirm {
		t.Fatalf("plan 基本字段异常: %+v", plan)
	}
	if plan.Runtime.Kind != "go" || plan.Runtime.MinVersion != "1.21" {
		t.Fatalf("plan.runtime 不符: %+v", plan.Runtime)
	}
	if len(plan.Steps) != 1 || plan.Steps[0] != "go_install" {
		t.Fatalf("plan.steps 不符: %v", plan.Steps)
	}
	if !plan.ExpiresAt.After(time.Now()) {
		t.Fatalf("plan.expires_at 应在将来: %v", plan.ExpiresAt)
	}

	// 确认但计划不存在 → 409
	status, data = doJSON(t, hc, base, "POST", "/v1/lsp/install", map[string]any{
		"name": "gopls", "plan_id": "bogus", "confirm": true,
	})
	if status != 409 || !strings.Contains(string(data), "plan expired or not found") {
		t.Fatalf("无效计划应 409: %d %s", status, data)
	}

	// name 缺失 → 500
	status, data = doJSON(t, hc, base, "POST", "/v1/lsp/install", map[string]string{})
	if status != 500 || !strings.Contains(string(data), "name is required") {
		t.Fatalf("缺 name 应 500: %d %s", status, data)
	}

	// 未知服务器 → 404
	status, data = doJSON(t, hc, base, "POST", "/v1/lsp/install", map[string]string{"name": "nope-server"})
	if status != 404 || !strings.Contains(string(data), "unknown managed LSP server") {
		t.Fatalf("未知服务器应 404: %d %s", status, data)
	}

	// fix 非法 action → 500
	status, data = doJSON(t, hc, base, "POST", "/v1/lsp/fix", map[string]string{"name": "gopls", "action": "nonsense"})
	if status != 500 || !strings.Contains(string(data), "unsupported fix action") {
		t.Fatalf("非法 fix action 应 500: %d %s", status, data)
	}

	// uninstall 未安装 → 500
	status, data = doJSON(t, hc, base, "POST", "/v1/lsp/uninstall", map[string]string{"name": "gopls"})
	if status != 500 || !strings.Contains(string(data), "is not installed") {
		t.Fatalf("未安装卸载应 500: %d %s", status, data)
	}

	// 任务列表：空数组（不是 null）
	status, data = doJSON(t, hc, base, "GET", "/v1/lsp/jobs", nil)
	if status != 200 || strings.TrimSpace(string(data)) != `{"jobs":[]}` {
		t.Fatalf("jobs 空表: %d %s", status, data)
	}

	// 未知任务：详情与取消的文案与原版一致
	status, data = doJSON(t, hc, base, "GET", "/v1/lsp/jobs/does-not-exist", nil)
	if status != 404 || !strings.Contains(string(data), "LSP client not found") {
		t.Fatalf("未知任务详情应 404: %d %s", status, data)
	}
	status, data = doJSON(t, hc, base, "POST", "/v1/lsp/jobs/does-not-exist/cancel", struct{}{})
	if status != 404 || !strings.Contains(string(data), "job not found or already finished") {
		t.Fatalf("未知任务取消应 404: %d %s", status, data)
	}
}

// TestLSPClientState 校验客户端状态机与错误链（未安装路径）。
func TestLSPClientState(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err == nil {
		t.Skip("本机已安装 gopls，跳过未安装路径")
	}
	_, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()

	status, data := doJSON(t, hc, base, "POST", "/v1/workspaces", map[string]string{
		"path": workdir, "client_id": "11111111-1111-1111-1111-111111111111",
	})
	if status != 200 {
		t.Fatalf("create workspace: %d %s", status, data)
	}
	var ws Workspace
	if err := json.Unmarshal(data, &ws); err != nil {
		t.Fatalf("workspace 解析失败: %v", err)
	}
	wsPath := "/v1/workspaces/" + ws.ID

	// 未知服务器：start / restart 都是 500
	status, data = doJSON(t, hc, base, "POST", wsPath+"/lsps/nope/start", struct{}{})
	if status != 500 || !strings.Contains(string(data), "unknown LSP server") {
		t.Fatalf("未知服务器 start 应 500: %d %s", status, data)
	}
	status, data = doJSON(t, hc, base, "POST", wsPath+"/lsps/nope/restart", struct{}{})
	if status != 500 || !strings.Contains(string(data), "unknown LSP server") {
		t.Fatalf("未知服务器 restart 应 500: %d %s", status, data)
	}

	// 空工作区 start：返回 200 但不建客户端（与原版一致）
	status, data = doJSON(t, hc, base, "POST", wsPath+"/lsps/start", struct{}{})
	if status != 200 {
		t.Fatalf("lsps/start 应 200: %d %s", status, data)
	}

	// restart 同步尝试建客户端：失败写入状态，但响应仍 200
	status, data = doJSON(t, hc, base, "POST", wsPath+"/lsps/gopls/restart", struct{}{})
	if status != 200 {
		t.Fatalf("restart 应 200: %d %s", status, data)
	}
	status, data = doJSON(t, hc, base, "GET", wsPath+"/lsps", nil)
	if status != 200 {
		t.Fatalf("lsps: %d %s", status, data)
	}
	var states map[string]LSPState
	if err := json.Unmarshal(data, &states); err != nil {
		t.Fatalf("lsps 解析失败: %v", err)
	}
	gopls := states["gopls"]
	if gopls.State != lspStateError || gopls.ErrorType != "not_installed" {
		t.Fatalf("gopls 失败状态异常: %+v", gopls)
	}
	wantPrefix := "failed to create lsp client: failed to start language server: failed to start process:"
	if !strings.HasPrefix(gopls.Error, wantPrefix) {
		t.Fatalf("错误链不符（应为 %q 开头）: %q", wantPrefix, gopls.Error)
	}

	// 失败客户端不注册：诊断 404
	status, data = doJSON(t, hc, base, "GET", wsPath+"/lsps/gopls/diagnostics", nil)
	if status != 404 || !strings.Contains(string(data), "LSP client not found") {
		t.Fatalf("失败客户端诊断应 404: %d %s", status, data)
	}

	// stop 只停运行中的客户端，不清历史错误
	status, _ = doJSON(t, hc, base, "POST", wsPath+"/lsps/stop", struct{}{})
	if status != 200 {
		t.Fatalf("lsps/stop 应 200: %d", status)
	}
	status, data = doJSON(t, hc, base, "GET", wsPath+"/lsps", nil)
	if err := json.Unmarshal(data, &states); err != nil {
		t.Fatalf("lsps 解析失败: %v", err)
	}
	if states["gopls"].State != lspStateError {
		t.Fatalf("stop 不应清除历史错误: %+v", states["gopls"])
	}
}

func TestLSPRootForNestedGoModule(t *testing.T) {
	workspace := t.TempDir()
	nested := filepath.Join(workspace, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(workspace, "go.mod"), filepath.Join(nested, "go.mod")} {
		if err := os.WriteFile(path, []byte("module example.test/local\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(nested, "main.go")
	if err := os.WriteFile(file, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lspRootForPath(workspace, file, "gopls"); got != nested {
		t.Fatalf("nested gopls root = %q, want %q", got, nested)
	}
	if got := lspRootForPath(workspace, file, "jsonls"); got != workspace {
		t.Fatalf("non-Go LSP root = %q, want workspace %q", got, workspace)
	}
	outside, err := os.MkdirTemp(filepath.Dir(workspace), "lsp-outside-module-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(outside)
	if err := os.WriteFile(filepath.Join(outside, "go.mod"), []byte("module example.test/outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "outside.go")
	if err := os.WriteFile(outsideFile, []byte("package outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lspRootForPath(workspace, outsideFile, "gopls"); got != workspace {
		t.Fatalf("gopls escaped workspace root = %q, want %q", got, workspace)
	}
}
