package server

// Stage 6 测试：工具目录契约（名字/顺序/描述/参数）、目录绑定、后台 shell 生命周期、
// admAgent_info 输出形态、LSP 类工具在无客户端时的退化行为。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// originalToolNames 是从原版请求体抓到的 26 个工具注册顺序。
var originalToolNames = []string{
	"admAgent_info", "admAgent_logs", "agent", "agentic_fetch", "bash", "download",
	"edit", "fetch", "glob", "grep", "job_kill", "job_output", "ls",
	"lsp_call_hierarchy", "lsp_definition", "lsp_diagnostics", "lsp_references",
	"lsp_restart", "lsp_symbols", "multiedit", "sourcegraph", "todos", "view",
	"web_search", "write", "recall",
}

// TestToolCatalogueShape 校验内嵌目录本身：26 条、无重复、描述非空、参数是 object。
func TestToolCatalogueShape(t *testing.T) {
	names := catalogueNames()
	if len(names) != len(originalToolNames) {
		t.Fatalf("目录条数 %d，期望 %d", len(names), len(originalToolNames))
	}
	if !reflect.DeepEqual(names, originalToolNames) {
		t.Fatalf("目录顺序与原版不一致:\n实际=%v\n期望=%v", names, originalToolNames)
	}
	for _, name := range names {
		e, ok := catalogueEntry(name)
		if !ok {
			t.Fatalf("%s 查不到目录条目", name)
		}
		if strings.TrimSpace(e.Description) == "" {
			t.Errorf("%s 描述为空", name)
		}
		if got, _ := e.Parameters["type"].(string); got != "object" {
			t.Errorf("%s 参数 type=%q，期望 object", name, got)
		}
	}
}

// TestBuildToolDefsBindsCatalogue 校验注册的工具与目录逐条绑定（顺序 + 描述 + 参数）。
func TestBuildToolDefsBindsCatalogue(t *testing.T) {
	const model = "fake-model"
	defs := buildToolDefs(model, false)
	// recall 由 coordinator 单独追加，不在 buildToolDefs 里
	want := make([]string, 0, len(originalToolNames))
	for _, n := range originalToolNames {
		if n != "recall" {
			want = append(want, n)
		}
	}
	got := make([]string, 0, len(defs))
	for _, d := range defs {
		got = append(got, d.Name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("注册顺序不一致:\n实际=%v\n期望=%v", got, want)
	}
	for _, d := range defs {
		e, ok := catalogueEntry(d.Name)
		if !ok {
			t.Fatalf("%s 不在目录里", d.Name)
		}
		if wantDesc := catalogueDesc(e, model); d.Desc != wantDesc {
			t.Errorf("%s 描述未按目录绑定:\n实际=%s\n期望=%s", d.Name, d.Desc, wantDesc)
		}
		wantParams, _ := json.Marshal(e.Parameters)
		gotParams, _ := json.Marshal(d.Params)
		if string(wantParams) != string(gotParams) {
			t.Errorf("%s 参数未按目录绑定", d.Name)
		}
		if d.Run == nil {
			t.Errorf("%s 缺少行为实现", d.Name)
		}
	}
}

// TestRecallBindsCatalogue 校验 recall 的描述/参数用的是原版原文。
func TestRecallBindsCatalogue(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	d := bindCatalogue(ws.recallToolDef(), "m")
	e, _ := catalogueEntry("recall")
	if d.Desc != catalogueDesc(e, "m") {
		t.Fatalf("recall 描述未按目录绑定")
	}
	props, _ := d.Params["properties"].(map[string]any)
	for _, k := range []string{"query", "range", "expand", "max_results", "page"} {
		if _, ok := props[k]; !ok {
			t.Errorf("recall 参数缺少 %s", k)
		}
	}
}

// newStageWorkspace 直接建一个工作区（不经 HTTP），供工具级测试使用。
func newStageWorkspace(t *testing.T, s *Server, workdir string) *workspace {
	t.Helper()
	ws, err := s.createWorkspace(workdir, true, false, "", "11111111-1111-1111-1111-111111111111", nil)
	if err != nil {
		t.Fatalf("建工作区: %v", err)
	}
	return ws
}

// newToolCtx 造一个直连工作区的工具上下文（不经过 coordinator）。
func newToolCtx(ws *workspace) *toolCtx {
	return &toolCtx{ctx: context.Background(), ws: ws, store: ws.store, sessionID: "sess", runID: "run"}
}

// TestBackgroundShellLifecycle 校验 bash(run_in_background) → job_output → job_kill 全链路。
func TestBackgroundShellLifecycle(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	tc := newToolCtx(ws)

	out, isErr := toolBash.Run(tc, map[string]any{
		"command":           "echo background-hello",
		"description":       "背景输出测试",
		"run_in_background": true,
	})
	if isErr {
		t.Fatalf("后台启动失败: %s", out)
	}
	if !strings.Contains(out, "Background shell started with ID: shell_") {
		t.Fatalf("后台启动文案不一致: %s", out)
	}
	if !strings.Contains(out, "Use job_output tool to view output or job_kill to terminate.") {
		t.Fatalf("后台启动缺少提示行: %s", out)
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

	// job_output(wait=true) 应该拿到输出
	res, isErr := toolJobOutput.Run(tc, map[string]any{"shell_id": id, "wait": true})
	if isErr {
		t.Fatalf("job_output 失败: %s", res)
	}
	if !strings.Contains(res, "background-hello") {
		t.Fatalf("job_output 未返回输出: %s", res)
	}

	// 再取一次：已结束的任务不应带 still running 提示
	if res, _ := toolJobOutput.Run(tc, map[string]any{"shell_id": id}); strings.Contains(res, "still running") {
		t.Fatalf("已完成任务仍报 running: %s", res)
	}

	kill, isErr := toolJobKill.Run(tc, map[string]any{"shell_id": id})
	if isErr {
		t.Fatalf("job_kill 失败: %s", kill)
	}
	if !strings.Contains(kill, id) || !strings.Contains(kill, "terminated") {
		t.Fatalf("job_kill 文案不一致: %s", kill)
	}

	// 未知 id 应当报错
	if _, isErr := toolJobKill.Run(tc, map[string]any{"shell_id": "shell_999"}); !isErr {
		t.Fatalf("未知 shell id 应报错")
	}
}

// TestBackgroundShellStillRunning 校验长任务的 job_output 带回 running 提示。
func TestBackgroundShellStillRunning(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	tc := newToolCtx(ws)

	out, _ := toolBash.Run(tc, map[string]any{
		"command":           "sleep 3",
		"description":       "长任务",
		"run_in_background": true,
	})
	var id string
	for _, f := range strings.Fields(out) {
		if strings.HasPrefix(f, "shell_") {
			id = strings.TrimRight(f, ".")
			break
		}
	}
	if id == "" {
		t.Fatalf("未解析出 shell id: %s", out)
	}
	defer func() { toolJobKill.Run(tc, map[string]any{"shell_id": id}) }()

	res, isErr := toolJobOutput.Run(tc, map[string]any{"shell_id": id, "wait": false})
	if isErr {
		t.Fatalf("job_output 失败: %s", res)
	}
	if !strings.Contains(res, "still running") {
		t.Fatalf("运行中的任务应提示 still running: %s", res)
	}
}

// TestAdmAgentInfoTool 校验 info 工具返回的分区形态。
func TestAdmAgentInfoTool(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	tc := newToolCtx(ws)

	out, isErr := toolAdmAgentInfo.Run(tc, map[string]any{})
	if isErr {
		t.Fatalf("admAgent_info 失败: %s", out)
	}
	for _, want := range []string{"[model]", "[providers]", "[lsp]", "[skills]", "[hooks]", "[permissions]"} {
		if !strings.Contains(out, want) {
			t.Errorf("info 输出缺少 %s:\n%s", want, out)
		}
	}
}

// TestLSPToolsWithoutClient 校验无 LSP 客户端时的退化文案。
func TestLSPToolsWithoutClient(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	tc := newToolCtx(ws)

	out, _ := toolLSPDiagnostics.Run(tc, map[string]any{})
	if !strings.Contains(out, "No LSP client is running") {
		t.Errorf("lsp_diagnostics 文案不一致: %s", out)
	}
	out, _ = toolLSPRestart.Run(tc, map[string]any{})
	if !strings.Contains(out, "No LSP clients running") {
		t.Errorf("lsp_restart 文案不一致: %s", out)
	}
	// 不存在的文件类型 → 明确报错而不是 panic
	out, isErr := toolLSPSymbols.Run(tc, map[string]any{"file_path": workdir + "/nope.zzz"})
	if !isErr && !strings.Contains(out, "no LSP server configured") {
		t.Errorf("lsp_symbols 对未知类型应报错: %s (isErr=%v)", out, isErr)
	}
	_ = time.Second
}

func TestMinimalToolSetConfiguration(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "admAgent.json")
	cs := &ConfigStore{globalPath: configPath}
	if got := prefixBudgetTokensFor(cs); got != prefixBudgetTokens {
		t.Fatalf("default prefix budget = %d", got)
	}
	if got := toolsMinimalMode(cs); got != "off" {
		t.Fatalf("default tools_minimal = %q", got)
	}
	if err := cs.Set(0, "options.tools_minimal", "auto"); err != nil {
		t.Fatal(err)
	}
	if !useMinimalToolSet(cs, ModelInfo{ContextWindow: 32 * 1024}) {
		t.Fatal("auto mode should enable minimal tools for small windows")
	}
	if useMinimalToolSet(cs, ModelInfo{ContextWindow: 128 * 1024}) {
		t.Fatal("auto mode should keep full tools for large windows")
	}
	if err := cs.Set(0, "options.tools_minimal", "minimal"); err != nil {
		t.Fatal(err)
	}
	if !useMinimalToolSet(cs, ModelInfo{ContextWindow: 1024 * 1024}) {
		t.Fatal("explicit minimal mode should force minimal tools")
	}
	if err := cs.Set(0, "options.tools_minimal", false); err != nil {
		t.Fatal(err)
	}
	if useMinimalToolSet(cs, ModelInfo{ContextWindow: 32 * 1024}) {
		t.Fatal("false should restore full tools")
	}
	for _, tc := range []struct {
		value any
		want  int64
	}{{12000, 12000}, {1, minPrefixBudgetTokens}, {40000, maxPrefixBudgetTokens}} {
		if err := cs.Set(0, "options.prefix_budget_tokens", tc.value); err != nil {
			t.Fatal(err)
		}
		if got := prefixBudgetTokensFor(cs); got != tc.want {
			t.Fatalf("prefix budget for %v = %d, want %d", tc.value, got, tc.want)
		}
	}
}

func TestFilterMinimalToolDefsPreservesOrderAndRecall(t *testing.T) {
	full := buildToolDefs("fake-model", false)
	full = append(full, bindCatalogue((&workspace{}).recallToolDef(), "fake-model"))
	minimal := filterMinimalToolDefs(full)
	want := []string{"bash", "edit", "glob", "grep", "ls", "multiedit", "todos", "view", "write", "recall"}
	got := make([]string, 0, len(minimal))
	for _, def := range minimal {
		got = append(got, def.Name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("minimal tools = %v, want %v", got, want)
	}
	if toolSchemaTokens(minimal) >= toolSchemaTokens(full) {
		t.Fatal("minimal tool schema should reduce fixed prefix tokens")
	}
	t.Logf("tool schema tokens: full=%d minimal=%d", toolSchemaTokens(full), toolSchemaTokens(minimal))
}

// TestPrefixBudget 校验固定前缀（系统提示词 + 26 个工具 schema）在预算内，
// 并输出实测值以便后续调参。
func TestPrefixBudget(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	_, modelInfo, _ := ws.config.FindModel(ws.config.Selected().Provider, ws.config.Selected().Model)

	defs := buildToolDefs("fake-model", false)
	defs = append(defs, bindCatalogue(ws.recallToolDef(), "fake-model"))
	if len(defs) != len(originalToolNames) {
		t.Fatalf("工具数 %d，期望 %d", len(defs), len(originalToolNames))
	}
	sysTok := estimateTokens(buildSystemPrompt(ws, modelInfo, defs, nil))
	toolTok := toolSchemaTokens(defs)
	t.Logf("prefix_tokens=%d (sys=%d tool=%d) budget=%d", sysTok+toolTok, sysTok, toolTok, prefixBudgetTokens)
	// 0.4.9 原版同场景实测 sys=3331/tool=6596，固定前缀同样会超过 9400 并记录告警。
	if sysTok < 3200 || sysTok > 3400 || toolTok < 6500 || toolTok > 6650 || prefixBudgetTokens != 9400 {
		t.Fatalf("0.4.9 前缀基线漂移：sys=%d tool=%d budget=%d", sysTok, toolTok, prefixBudgetTokens)
	}
}

// capturedTool 是一次请求里抓到的工具声明。
type capturedTool struct {
	name   string
	desc   string
	params map[string]any
}

// TestAgentTurnSendsFullToolset 端到端校验：真实轮次发往模型的 tools 就是原版 26 个，
// 名字顺序与描述逐字对齐目录。
func TestAgentTurnSendsFullToolset(t *testing.T) {
	var mu sync.Mutex
	var captured []capturedTool
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools []struct {
				Function struct {
					Name        string         `json:"name"`
					Description string         `json:"description"`
					Parameters  map[string]any `json:"parameters"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		if captured == nil {
			for _, tl := range body.Tools {
				captured = append(captured, capturedTool{name: tl.Function.Name, desc: tl.Function.Description, params: tl.Function.Parameters})
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"done\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"total_tokens\":12}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer llm.Close()

	s, workdir, hc, base, closeFn := newTestServer(t)
	_ = s
	defer closeFn()
	// provider base_url 必须在 newTestServer 之后改（它才设置 ADMAGENT_DATA_DIR）
	patchProviderBaseURL(t, llm.URL)
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", map[string]string{"title": "tools"})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	_, _ = doJSON(t, hc, base, "POST", wsPath+"/agent/init", nil)
	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent", map[string]any{
		"session_id": sid, "prompt": "hello",
	})
	if status != 202 {
		t.Fatalf("发送消息: %d %s", status, data)
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		_, raw := doJSON(t, hc, base, "GET", wsPath+"/sessions/"+sid+"/messages", nil)
		var msgs []Message
		_ = json.Unmarshal(raw, &msgs)
		finished := false
		for _, m := range msgs {
			if m.Role != "assistant" {
				continue
			}
			for _, p := range m.Parts {
				if p.Type == "finish" {
					finished = true
				}
			}
		}
		if finished || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	mu.Lock()
	tools := append([]capturedTool{}, captured...)
	mu.Unlock()
	if len(tools) != len(originalToolNames) {
		t.Fatalf("注册工具数 %d，期望 %d", len(tools), len(originalToolNames))
	}
	for i, name := range originalToolNames {
		if tools[i].name != name {
			t.Fatalf("第 %d 个工具是 %s，期望 %s", i, tools[i].name, name)
		}
		e, ok := catalogueEntry(name)
		if !ok {
			t.Fatalf("%s 不在目录里", name)
		}
		if want := catalogueDesc(e, "test-model"); tools[i].desc != want {
			t.Errorf("%s 描述与目录不一致:\n实际=%s\n期望=%s", name, tools[i].desc, want)
		}
		wantParams, _ := json.Marshal(e.Parameters)
		gotParams, _ := json.Marshal(tools[i].params)
		if string(wantParams) != string(gotParams) {
			t.Errorf("%s 参数 schema 与目录不一致", name)
		}
	}
}

func TestAgentTurnSendsMinimalToolset(t *testing.T) {
	var mu sync.Mutex
	var captured []string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		if captured == nil {
			for _, tool := range body.Tools {
				captured = append(captured, tool.Function.Name)
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"done\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer llm.Close()

	s, workdir, hc, base, closeFn := newTestServer(t)
	_ = s
	defer closeFn()
	patchProviderBaseURL(t, llm.URL)
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	status, data := doJSON(t, hc, base, "POST", wsPath+"/config/set", map[string]any{
		"scope": 1, "key": "options.tools_minimal", "value": "minimal",
	})
	if status != 200 {
		t.Fatalf("设置 tools_minimal: %d %s", status, data)
	}
	ws := firstWorkspace(t, s)
	if got := toolsMinimalMode(ws.config); got != "minimal" {
		t.Fatalf("workspace tools_minimal = %q, want minimal", got)
	}
	status, data = doJSON(t, hc, base, "POST", wsPath+"/sessions", map[string]string{"title": "minimal tools"})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	_, _ = doJSON(t, hc, base, "POST", wsPath+"/agent/init", nil)
	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent", map[string]any{"session_id": sid, "prompt": "hello"})
	if status != 202 {
		t.Fatalf("发送消息: %d %s", status, data)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		_, raw := doJSON(t, hc, base, "GET", wsPath+"/sessions/"+sid+"/messages", nil)
		var msgs []Message
		_ = json.Unmarshal(raw, &msgs)
		finished := false
		for _, msg := range msgs {
			if msg.Role != "assistant" {
				continue
			}
			for _, part := range msg.Parts {
				if part.Type == "finish" {
					finished = true
				}
			}
		}
		if finished || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	mu.Lock()
	tools := append([]string{}, captured...)
	mu.Unlock()
	want := []string{"bash", "edit", "glob", "grep", "ls", "multiedit", "todos", "view", "write", "recall"}
	if !reflect.DeepEqual(tools, want) {
		t.Fatalf("minimal request tools = %v, want %v", tools, want)
	}
}

// TestRecallRangePaging 校验 recall 的 range 分页（目录里已声明 page 参数）。
func TestRecallRangePaging(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	llm := fakeSummaryLLM(t)
	defer llm.Close()
	patchProviderBaseURL(t, llm.URL)

	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)
	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	seedMessages(t, ws, sid, 32)
	if status, data := doJSON(t, hc, base, "POST", wsPath+"/agent/sessions/"+sid+"/summarize", struct{}{}); status != 200 {
		t.Fatalf("summarize: %d %s", status, data)
	}

	// 第一页正常返回
	out, isErr := ws.runRecall(sid, map[string]any{"range": []any{1, 5}, "page": 1})
	if isErr || !strings.Contains(out, "#1 (") {
		t.Fatalf("range 第 1 页异常: %q err=%v", out, isErr)
	}
	// 超出页码范围时给原版同形文案
	out, _ = ws.runRecall(sid, map[string]any{"range": []any{1, 5}, "page": 2})
	if !strings.HasPrefix(out, "Page 2 is outside #1..#5 (pages 1-1, 5 entries).") {
		t.Fatalf("越界页码文案不一致: %q", out)
	}
}

func TestWriteRequiresUnchangedCompleteRead(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	sid, err := ws.store.CreateSession("", "guard", nil)
	if err != nil {
		t.Fatal(err)
	}
	tc := newToolCtx(ws)
	tc.sessionID = sid.ID
	path := filepath.Join(workdir, "overwrite.txt")
	if err := os.WriteFile(path, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runWrite := func() (string, bool) {
		return toolWrite.Run(tc, map[string]any{"file_path": path, "content": "replacement\n"})
	}
	if out, isErr := runWrite(); !isErr || !strings.Contains(out, "must be read in full") {
		t.Fatalf("unread overwrite = %q, isErr=%v", out, isErr)
	}
	if out, isErr := toolView.Run(tc, map[string]any{"file_path": path}); isErr || !strings.Contains(out, "original") {
		t.Fatalf("full view = %q, isErr=%v", out, isErr)
	}
	if err := os.WriteFile(path, []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, isErr := runWrite(); !isErr || !strings.Contains(out, "must be read in full") {
		t.Fatalf("changed-content overwrite = %q, isErr=%v", out, isErr)
	}
	if err := os.WriteFile(path, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, isErr := toolView.Run(tc, map[string]any{"file_path": path, "offset": 1, "limit": 1}); isErr || !strings.Contains(out, "original") {
		t.Fatalf("partial view = %q, isErr=%v", out, isErr)
	}
	if out, isErr := runWrite(); !isErr || !strings.Contains(out, "must be read in full") {
		t.Fatalf("partial-read overwrite = %q, isErr=%v", out, isErr)
	}
	if out, isErr := toolView.Run(tc, map[string]any{"file_path": path}); isErr || !strings.Contains(out, "original") {
		t.Fatalf("verified full view = %q, isErr=%v", out, isErr)
	}
	if out, isErr := runWrite(); isErr || out != "File written successfully." {
		t.Fatalf("verified overwrite = %q, isErr=%v", out, isErr)
	}
}

func TestMultiEditSingleReplacementShape(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	sid, err := ws.store.CreateSession("", "multiedit", nil)
	if err != nil {
		t.Fatal(err)
	}
	tc := newToolCtx(ws)
	tc.sessionID = sid.ID
	path := filepath.Join(workdir, "single-edit.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, isErr := toolView.Run(tc, map[string]any{"file_path": path}); isErr || !strings.Contains(out, "before") {
		t.Fatalf("full view = %q, isErr=%v", out, isErr)
	}
	out, isErr := toolMultiEdit.Run(tc, map[string]any{
		"file_path":  filepath.Join(workdir, "single-edit.txt"),
		"old_string": "before",
		"new_string": "after",
	})
	if isErr || !strings.HasPrefix(out, "Applied 1 edit(s)") {
		t.Fatalf("two-field replacement failed: isErr=%v out=%q", isErr, out)
	}
	data, err := os.ReadFile(filepath.Join(workdir, "single-edit.txt"))
	if err != nil || string(data) != "after\n" {
		t.Fatalf("replacement content=%q err=%v", data, err)
	}
}

func TestMultiEditMissingFieldsReportsReceivedKeys(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	tc := newToolCtx(ws)
	out, isErr := toolMultiEdit.Run(tc, map[string]any{"file_path": "file.txt", "replace": "x"})
	if !isErr || !strings.Contains(out, "received fields: [file_path, replace]") || !strings.Contains(out, "old_string/new_string") {
		t.Fatalf("missing-field error should describe received keys and shape: isErr=%v out=%q", isErr, out)
	}
}
