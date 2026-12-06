package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHealthAndLogControlsMatch049(t *testing.T) {
	_, _, hc, base, cleanup := newTestServer(t)
	defer cleanup()
	serverLogLevel.Store(serverLogInfo)
	setDesktopLogPath("")
	t.Cleanup(func() {
		serverLogLevel.Store(serverLogInfo)
		setDesktopLogPath("")
	})

	status, body := doJSON(t, hc, base, "GET", "/v1/health", nil)
	if status != http.StatusOK {
		t.Fatalf("health status=%d", status)
	}
	var health map[string]any
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"boot", "desktop_log", "log_file", "log_level", "pid", "proc_start_token", "role", "schema_version", "writer_health"} {
		if _, ok := health[key]; !ok {
			t.Errorf("health missing %s: %v", key, health)
		}
	}
	if health["role"] != "server" || health["schema_version"] != float64(1) {
		t.Fatalf("health identity=%v", health)
	}

	if status, body := doJSON(t, hc, base, "POST", "/v1/log/level", map[string]string{"level": "invalid"}); status != http.StatusBadRequest || !strings.Contains(string(body), "invalid level") {
		t.Fatalf("invalid level: %d %s", status, body)
	}
	if status, _ := doJSON(t, hc, base, "POST", "/v1/log/level", map[string]string{"level": "DEBUG"}); status != http.StatusOK {
		t.Fatalf("set DEBUG status=%d", status)
	}
	_, body = doJSON(t, hc, base, "GET", "/v1/health", nil)
	_ = json.Unmarshal(body, &health)
	if health["log_level"] != "DEBUG" {
		t.Fatalf("health log_level=%v", health["log_level"])
	}

	desktopPath := filepath.Join(t.TempDir(), "adm-desktop.jsonl")
	if status, body := doJSON(t, hc, base, "POST", "/v1/log/source", map[string]any{"desktop_log": "server", "schema": 1}); status != http.StatusBadRequest {
		t.Fatalf("invalid source: %d %s", status, body)
	}
	if status, _ := doJSON(t, hc, base, "POST", "/v1/log/source", map[string]any{"desktop_log": desktopPath, "schema": 1}); status != http.StatusOK {
		t.Fatalf("valid source status=%d", status)
	}
	_, body = doJSON(t, hc, base, "GET", "/v1/health", nil)
	_ = json.Unmarshal(body, &health)
	if health["desktop_log"] != desktopPath {
		t.Fatalf("desktop_log=%v want %s", health["desktop_log"], desktopPath)
	}
}

func TestSystemPromptMatches049Template(t *testing.T) {
	s, workdir, _, _, cleanup := newTestServer(t)
	defer cleanup()
	ws := newStageWorkspace(t, s, workdir)
	_, model, _ := ws.config.FindModel(ws.config.Selected().Provider, ws.config.Selected().Model)
	prompt := buildSystemPrompt(ws, model, buildToolDefs("fake-model", false), nil)
	basePrompt := strings.SplitN(prompt, "\n# Project-Specific Context", 2)[0]
	if strings.Contains(basePrompt, "\r") {
		t.Fatal("base system prompt contains carriage returns")
	}
	for _, want := range []string{
		"You are admAgent (Auto Deploy Model)",
		"<critical_rules>",
		"<communication_style>",
		"<editing_files>",
		"<available_skills>",
		"<skills_usage>",
		"Working directory: " + filepath.ToSlash(workdir),
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("system prompt missing %q", want)
		}
	}
	if strings.Contains(prompt, "{{") {
		t.Fatal("system prompt contains unresolved placeholder")
	}
	if len(prompt) < 12000 || len(prompt) > 15000 {
		t.Fatalf("system prompt length=%d, want 0.4.9 baseline", len(prompt))
	}
}

func TestWriteOverwriteBypassesReadGuard(t *testing.T) {
	s, workdir, _, _, cleanup := newTestServer(t)
	defer cleanup()
	ws := newStageWorkspace(t, s, workdir)
	sid, err := ws.store.CreateSession("", "write", nil)
	if err != nil {
		t.Fatal(err)
	}
	tc := newToolCtx(ws)
	tc.sessionID = sid.ID
	path := filepath.Join(workdir, "existing.txt")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, isErr := toolWrite.Run(tc, map[string]any{"file_path": path, "content": "new", "overwrite": true}); isErr {
		t.Fatalf("overwrite=true refused: %s", out)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "new" {
		t.Fatalf("content=%q", data)
	}
}

func TestEditRequiresCompleteRead(t *testing.T) {
	s, workdir, _, _, cleanup := newTestServer(t)
	defer cleanup()
	ws := newStageWorkspace(t, s, workdir)
	sid, err := ws.store.CreateSession("", "edit", nil)
	if err != nil {
		t.Fatal(err)
	}
	tc := newToolCtx(ws)
	tc.sessionID = sid.ID
	path := filepath.Join(workdir, "edit.txt")
	if err := os.WriteFile(path, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"file_path": path, "old_string": "before", "new_string": "after"}
	if out, isErr := toolEdit.Run(tc, args); !isErr || !strings.Contains(out, "must be read in full") {
		t.Fatalf("unread edit=%q isErr=%v", out, isErr)
	}
	if _, isErr := toolView.Run(tc, map[string]any{"file_path": path}); isErr {
		t.Fatal("view failed")
	}
	if out, isErr := toolEdit.Run(tc, args); isErr {
		t.Fatalf("read edit=%q isErr=%v", out, isErr)
	}
}

func TestJobOutputTimeoutSecondsAlias(t *testing.T) {
	if got := jobOutputTimeout(map[string]any{"timeout_seconds": 0}); got != 0 {
		t.Fatalf("timeout_seconds=0 => %v", got)
	}
	if got := jobOutputTimeout(map[string]any{"timeout_seconds": 999}); got != 300*time.Second {
		t.Fatalf("timeout_seconds clamp => %v", got)
	}
	if got := jobOutputTimeout(map[string]any{"timeout": 2}); got != 2*time.Second {
		t.Fatalf("legacy timeout => %v", got)
	}
}

func TestLLMSingleChunkMultipleToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"a\",\"function\":{\"name\":\"first\",\"arguments\":\"{}\"}},{\"index\":1,\"id\":\"b\",\"function\":{\"name\":\"second\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	client := NewLLMClient(srv.URL+"/v1", "test", "fake")
	var names []string
	_, _, err := client.Stream(context.Background(), []LLMMessage{{Role: "user", Content: "go"}}, LLMOptions{}, func(d StreamDelta) error {
		if d.ToolName != "" {
			names = append(names, d.ToolName)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "first,second" {
		t.Fatalf("tool calls=%v", names)
	}
}

func TestAgentLogsCompactShape(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ADMAGENT_LOG_DIR", dir)
	record := serverLogRecord{Timestamp: time.Now().UTC().Format(time.RFC3339Nano), Source: "server", Level: "INFO", Component: "agent.turn.start", Message: "Agent turn started", SessionID: "s1"}
	data, _ := json.Marshal(record)
	if err := os.WriteFile(filepath.Join(dir, "adm-server.jsonl"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	out, isErr := queryAgentLogs(&toolCtx{sessionID: "s1"}, map[string]any{"source": "server"})
	if isErr {
		t.Fatalf("query failed: %s", out)
	}
	if !strings.Contains(out, "INFO agent.turn.start") || !strings.Contains(out, "missing_sources=0 legacy_lines=0 truncated=false") {
		t.Fatalf("unexpected compact output: %s", out)
	}
}

func TestAgentRuntimeContractWithoutForcedTools(t *testing.T) {
	s, workdir, hc, base, cleanup := newTestServer(t)
	defer cleanup()
	llm := newCaptureLLM(t, "done")
	patchProviderBaseURL(t, llm.srv.URL)
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	ws, ok := s.getWorkspace(strings.TrimPrefix(wsPath, "/v1/workspaces/"))
	if !ok {
		t.Fatal("测试工作区未注册")
	}
	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != http.StatusOK {
		t.Fatalf("create session: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	archived, err := ws.store.CreateMessage(sid, "user", []Part{{Type: "text", Data: map[string]any{"text": "archived runtime contract"}}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.store.db.Exec(`UPDATE messages SET is_compressed = 1 WHERE id = ?`, archived.ID); err != nil {
		t.Fatal(err)
	}
	if status, _ := doJSON(t, hc, base, "POST", wsPath+"/agent/init", struct{}{}); status != http.StatusOK {
		t.Fatalf("agent init: %d", status)
	}
	if status, _ := doJSON(t, hc, base, "POST", wsPath+"/agent", map[string]any{"session_id": sid, "prompt": "运行测试"}); status != http.StatusAccepted {
		t.Fatalf("send: %d", status)
	}

	deadline := time.Now().Add(10 * time.Second)
	for ws.agent.IsBusy(sid) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if ws.agent.IsBusy(sid) {
		t.Fatal("等待 Agent 正常结束超时")
	}
	var rewrite, firstMain *capturedRequest
	mainRequests := 0
	for _, raw := range llm.requests() {
		var request capturedRequest
		if err := json.Unmarshal([]byte(raw), &request); err != nil {
			t.Fatal(err)
		}
		if len(request.Tools) == 0 && request.MaxTokens != nil && *request.MaxTokens == 256 {
			rewrite = &request
		}
		if len(request.Tools) > 0 {
			mainRequests++
			if firstMain == nil {
				firstMain = &request
			}
		}
	}
	if mainRequests != 1 {
		t.Fatalf("完整文本回答后主请求次数=%d，期望 1", mainRequests)
	}
	if rewrite == nil || firstMain == nil {
		t.Fatalf("缺少运行时契约请求: rewrite=%v firstMain=%v requests=%d", rewrite != nil, firstMain != nil, len(llm.requests()))
	}
	if rewrite.Temperature == nil || *rewrite.Temperature != 0.2 || !strings.HasPrefix(rewrite.Messages[0].Content, recallRewriteInstruction) {
		t.Fatalf("rewrite request shape=%+v", rewrite)
	}
	if !strings.HasPrefix(firstMain.Messages[0].Content, "You are admAgent (Auto Deploy Model)") {
		t.Fatalf("main system prompt=%q", firstMain.Messages[0].Content)
	}
	if len(firstMain.Messages) < 3 || firstMain.Messages[1].Content != todoReminder {
		t.Fatalf("todo reminder missing: %+v", firstMain.Messages)
	}
	if len(firstMain.Tools) != 26 {
		t.Fatalf("tools=%d", len(firstMain.Tools))
	}
}

func TestHookEnvIncludesToolInput(t *testing.T) {
	ws := &workspace{Path: t.TempDir()}
	env := strings.Join(hookEnv(ws, "s1", "bash", map[string]any{"command": "echo hi", "file_path": "a.txt"}), "\n")
	for _, want := range []string{"TOOL_INPUT_COMMAND=echo hi", "TOOL_INPUT_FILE_PATH=a.txt", "ADMAGENT_TOOL_INPUT_COMMAND=echo hi", "ADMAGENT_TOOL_INPUT_FILE_PATH=a.txt"} {
		if !strings.Contains(env, want) {
			t.Errorf("hook env missing %q", want)
		}
	}
}

func TestLLMClientUsesConfiguredProxy(t *testing.T) {
	client := NewLLMClientWithProxy("http://example.invalid/v1", "key", "model", "http://127.0.0.1:7890")
	transport, ok := client.hc.Transport.(*http.Transport)
	if !ok || transport.Proxy == nil {
		t.Fatal("LLM transport proxy not configured")
	}
	req, _ := http.NewRequest(http.MethodGet, "http://example.invalid/v1/models", nil)
	proxyURL, err := transport.Proxy(req)
	if err != nil || proxyURL == nil || proxyURL.Host != "127.0.0.1:7890" {
		t.Fatalf("proxy=%v err=%v", proxyURL, err)
	}
}

func TestAutoCompactionGuardAndBusyBypass(t *testing.T) {
	ws := &workspace{}
	history := []Message{
		{Role: "user", Parts: []Part{{Type: "text", Data: map[string]any{"text": strings.Repeat("a", 4000)}}}},
		{Role: "assistant", Parts: []Part{{Type: "text", Data: map[string]any{"text": strings.Repeat("b", 4000)}}}},
		{Role: "user", Parts: []Part{{Type: "text", Data: map[string]any{"text": strings.Repeat("c", 4000)}}}},
		{Role: "assistant", Parts: []Part{{Type: "text", Data: map[string]any{"text": strings.Repeat("d", 4000)}}}},
	}
	if !ws.shouldAutoCompact("system", nil, history, 4000) {
		t.Fatal("long history should trigger compaction")
	}
	if ws.shouldAutoCompact("system", nil, history, 128000) {
		t.Fatal("short history should not trigger compaction")
	}

	s, workdir, _, _, cleanup := newTestServer(t)
	defer cleanup()
	ws = newStageWorkspace(t, s, workdir)
	sid, err := ws.store.CreateSession("", "compact", nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.agent.runs[sid.ID] = &runState{}
	if err := ws.summarizeInternal(context.Background(), sid.ID, false); err != errSessionBusy {
		t.Fatalf("manual summarize while busy = %v", err)
	}
	if err := ws.summarizeInternal(context.Background(), sid.ID, true); err != errSummarizeNothing {
		t.Fatalf("auto summarize empty session = %v", err)
	}
}
