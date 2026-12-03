package server

import (
	"bufio"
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

// fakeLLM 是一个 openai-compat /chat/completions 的假服务端：按脚本依次返回
func TestAgentMaxStepsIs1000(t *testing.T) {
	if maxSteps != 1000 {
		t.Fatalf("maxSteps = %d, want 1000", maxSteps)
	}
}

// 工具调用轮与最终文本轮（SSE 流式），用于端到端驱动内嵌 agent 循环。
type fakeLLM struct {
	srv  *httptest.Server
	mu   chan struct{}
	step int
	// 每轮脚本：toolCalls 与 text 二选一
	turns []fakeTurn
}

type fakeTurn struct {
	text      string
	toolCalls []fakeToolCall
	usage     [2]int64
}

type fakeToolCall struct {
	id, name, args string
}

func newFakeLLM(turns []fakeTurn) *fakeLLM {
	f := &fakeLLM{turns: turns}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 标题请求（Stage 10 起每轮的第一条请求）：返回固定标题，不消耗 turns 序列
		var probe struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&probe)
		if len(probe.Messages) > 0 && strings.HasPrefix(probe.Messages[len(probe.Messages)-1].Content, "You are helping a code assistant recall relevant past discussion") {
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{"role":"assistant"}}]}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{"content":"parity query"}}]}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
			fmt.Fprint(w, "data: [DONE]\n\n")
			fl.Flush()
			return
		}
		if len(probe.Messages) > 0 && probe.Messages[0].Role == "system" &&
			strings.HasPrefix(probe.Messages[0].Content, "You will generate a short title") {
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{"role":"assistant"}}]}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{"content":"测试标题"}}]}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
			fmt.Fprint(w, "data: [DONE]\n\n")
			fl.Flush()
			return
		}
		f.step++
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		turn := fakeTurn{}
		if f.step <= len(f.turns) {
			turn = f.turns[f.step-1]
		}
		chunk := func(payload string) {
			fmt.Fprintf(w, "data: %s\n\n", payload)
			fl.Flush()
		}
		// 首块：role
		chunk(`{"choices":[{"delta":{"role":"assistant"}}]}`)
		if turn.text != "" {
			chunk(fmt.Sprintf(`{"choices":[{"delta":{"content":%s}}]}`, mustJSON(turn.text)))
		}
		for _, tc := range turn.toolCalls {
			args, _ := json.Marshal(tc.args)
			chunk(fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":%s,"type":"function","function":{"name":%s,"arguments":%s}}]}}]}`,
				mustJSON(tc.id), mustJSON(tc.name), string(args)))
		}
		finish := "stop"
		if len(turn.toolCalls) > 0 {
			finish = "tool_calls"
		}
		if f.step > len(f.turns) {
			finish = "stop"
		}
		chunk(fmt.Sprintf(`{"choices":[{"delta":{},"finish_reason":%s}],"usage":{"prompt_tokens":%d,"completion_tokens":%d}}`,
			mustJSON(finish), turn.usage[0], turn.usage[1]))
		chunk("data: [DONE]")
	}))
	return f
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (f *fakeLLM) Close() { f.srv.Close() }

// newTestServer 建立隔离数据目录的内嵌 server（httptest 监听器 + HTTP 客户端）。
func newTestServer(t *testing.T) (*Server, string, *http.Client, string, func()) {
	t.Helper()
	dataDir := t.TempDir()
	t.Setenv("ADMAGENT_DATA_DIR", dataDir)
	workdir := t.TempDir()
	// 全局配置：指向 fake LLM 的 provider
	cfg := map[string]any{
		"model": map[string]any{"model": "test-model", "provider": "fake"},
		"providers": map[string]any{
			"fake": map[string]any{
				"id": "fake", "name": "Fake", "type": "openai-compat",
				"base_url": "http://placeholder.invalid/v1",
				"api_key":  "test",
				"models": []any{map[string]any{
					"id": "test-model", "name": "Test Model",
					"context_window": 128000, "ctx_size": 128000,
					"supports_images": true, "can_reason": true,
				}},
			},
		},
	}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(dataDir, "admAgent.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewServer()
	// 直接用 httptest.Server 包 mux
	ts := httptest.NewUnstartedServer(nil)
	mux := http.NewServeMux()
	s.installHandler(mux)
	ts.Config.Handler = mux
	ts.Start()
	return s, workdir, ts.Client(), ts.URL, func() {
		s.Close()
		ts.Close()
	}
}

func doJSON(t *testing.T, hc *http.Client, base, method, path string, body any) (int, []byte) {
	t.Helper()
	var rd ioReader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, base+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data := make([]byte, 0, 4096)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		data = append(data, buf[:n]...)
		if err != nil {
			break
		}
	}
	return resp.StatusCode, data
}

type ioReader = interface {
	Read(p []byte) (int, error)
}

// TestStoreRoundtrip 验证 SQLite 存储：schema 同步 + 会话/消息 CRUD + 计数触发器。
func TestStoreRoundtrip(t *testing.T) {
	workdir := t.TempDir()
	store, err := OpenStore(workdir)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	sess, err := store.CreateSession("", "测试会话", []Todo{{Content: "任务1", Status: "pending"}})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.ID == "" || sess.Title != "测试会话" {
		t.Fatalf("会话字段异常: %+v", sess)
	}
	// goose 版本登记
	// （直接查表验证）
	var cnt int
	_ = store.db.QueryRow(`SELECT COUNT(*) FROM goose_db_version`).Scan(&cnt)
	if cnt < len(gooseVersions) {
		t.Fatalf("goose 版本登记不足: %d < %d", cnt, len(gooseVersions))
	}

	msg, err := store.CreateMessage(sess.ID, "user", []Part{
		{Type: "text", Data: map[string]any{"text": "你好"}},
		{Type: "finish", Data: map[string]any{"reason": "stop", "time": 0}},
	}, "", "")
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	msgs, err := store.ListMessages(sess.ID)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("ListMessages: n=%d err=%v", len(msgs), err)
	}
	if msgs[0].Parts[0].Text() != "你好" {
		t.Fatalf("消息内容异常: %+v", msgs[0].Parts)
	}
	// 计数触发器
	got, err := store.GetSession(sess.ID)
	if err != nil || got.MessageCount != 1 {
		t.Fatalf("message_count 触发器异常: %d err=%v", got.MessageCount, err)
	}
	// todos 往返
	if err := store.UpdateSessionTodos(sess.ID, []Todo{{Content: "任务1", Status: "completed"}}); err != nil {
		t.Fatal(err)
	}
	got, _ = store.GetSession(sess.ID)
	if len(got.Todos) != 1 || got.Todos[0].Status != "completed" {
		t.Fatalf("todos 往返异常: %+v", got.Todos)
	}
	// 撤销：删除最后一轮
	_, err = store.DeleteMessagesFrom(sess.ID, msg.ID)
	if err != nil {
		t.Fatalf("DeleteMessagesFrom: %v", err)
	}
	got, _ = store.GetSession(sess.ID)
	if got.MessageCount != 0 {
		t.Fatalf("删除后计数异常: %d", got.MessageCount)
	}
}

// TestHTTPContract 验证核心 HTTP 契约（工作区/会话/消息/agent 信息/错误语义）。
func TestHTTPContract(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	_ = s
	defer closeFn()

	// health
	status, _ := doJSON(t, hc, base, "GET", "/v1/health", nil)
	if status != 200 {
		t.Fatalf("health: %d", status)
	}
	// version
	status, data := doJSON(t, hc, base, "GET", "/v1/version", nil)
	if status != 200 {
		t.Fatalf("version: %d", status)
	}
	var ver VersionInfo
	_ = json.Unmarshal(data, &ver)
	if ver.Version != ServerVersion || ver.PID != os.Getpid() {
		t.Fatalf("version 字段异常: %+v", ver)
	}
	// 创建工作区
	status, data = doJSON(t, hc, base, "POST", "/v1/workspaces", map[string]string{"path": workdir, "client_id": "11111111-1111-1111-1111-111111111111"})
	if status != 200 {
		t.Fatalf("创建工作区: %d %s", status, data)
	}
	var ws Workspace
	_ = json.Unmarshal(data, &ws)
	if ws.ID == "" || ws.Path != workdir || ws.DataDir == "" {
		t.Fatalf("工作区字段异常: %+v", ws)
	}
	// 列表
	status, data = doJSON(t, hc, base, "GET", "/v1/workspaces", nil)
	var list []Workspace
	_ = json.Unmarshal(data, &list)
	if status != 200 || len(list) != 1 {
		t.Fatalf("工作区列表: %d n=%d", status, len(list))
	}
	// 404 语义
	status, _ = doJSON(t, hc, base, "GET", "/v1/workspaces/not-exist/sessions", nil)
	if status != 404 {
		t.Fatalf("未知工作区应 404: %d", status)
	}
	// 错误信封形态
	status, data = doJSON(t, hc, base, "GET", "/v1/workspaces/not-exist", nil)
	var errBody map[string]string
	_ = json.Unmarshal(data, &errBody)
	if status != 404 || errBody["message"] == "" {
		t.Fatalf("错误信封异常: %d %s", status, data)
	}
	// 会话 CRUD
	wsPath := "/v1/workspaces/" + ws.ID
	status, data = doJSON(t, hc, base, "POST", wsPath+"/sessions", map[string]string{"title": "会话A"})
	if status != 200 {
		t.Fatalf("创建会话: %d %s", status, data)
	}
	var sess Session
	_ = json.Unmarshal(data, &sess)
	if sess.ID == "" || sess.Title != "会话A" {
		t.Fatalf("会话字段异常: %+v", sess)
	}
	// PUT 更新标题
	status, data = doJSON(t, hc, base, "PUT", wsPath+"/sessions/"+sess.ID, map[string]any{"title": "新标题"})
	if status != 200 {
		t.Fatalf("更新会话: %d", status)
	}
	var updated Session
	_ = json.Unmarshal(data, &updated)
	if updated.Title != "新标题" {
		t.Fatalf("更新后标题异常: %q", updated.Title)
	}
	// agent/init
	status, _ = doJSON(t, hc, base, "POST", wsPath+"/agent/init", nil)
	if status != 200 {
		t.Fatalf("agent/init: %d", status)
	}
	// GET /agent
	status, data = doJSON(t, hc, base, "GET", wsPath+"/agent", nil)
	var info AgentInfo
	_ = json.Unmarshal(data, &info)
	if status != 200 || !info.IsReady || info.ModelCfg.Model != "test-model" {
		t.Fatalf("agent info: %d %+v", status, info)
	}
	if info.Model.ContextWindow != 128000 || info.Model.ID != "test-model" {
		t.Fatalf("model info 异常: %+v", info.Model)
	}
	// providers
	status, data = doJSON(t, hc, base, "GET", wsPath+"/providers", nil)
	var provs []Provider
	_ = json.Unmarshal(data, &provs)
	if status != 200 || len(provs) != 1 || provs[0].ID != "fake" {
		t.Fatalf("providers: %d n=%d", status, len(provs))
	}
	// skills（内置 4 个）
	status, data = doJSON(t, hc, base, "GET", wsPath+"/skills", nil)
	var skills []SkillInfo
	_ = json.Unmarshal(data, &skills)
	if status != 200 || len(skills) < 4 {
		t.Fatalf("skills: %d n=%d", status, len(skills))
	}
	if skills[0].Name != "admAgent-config" || skills[0].Source != "system" {
		t.Fatalf("内置 skill 顺序异常: %+v", skills[0])
	}
	// skill read
	status, data = doJSON(t, hc, base, "POST", wsPath+"/skills/read", map[string]string{"skill_id": "admAgent://skills/jq/SKILL.md"})
	if status != 200 {
		t.Fatalf("skill read: %d", status)
	}
	var rd ReadSkillResponse
	_ = json.Unmarshal(data, &rd)
	if rd.Content == "" || rd.Result.Name != "jq" || !rd.Result.Builtin {
		t.Fatalf("skill read 字段异常: %+v", rd.Result)
	}
	// mcp 空表
	status, data = doJSON(t, hc, base, "GET", wsPath+"/mcp/states", nil)
	if status != 200 || strings.TrimSpace(string(data)) != "{}" {
		t.Fatalf("mcp states: %d %s", status, data)
	}
	// lsps：九个内置服务器始终出现，未启动时为 state 0 + missing_package
	status, data = doJSON(t, hc, base, "GET", wsPath+"/lsps", nil)
	var lsps map[string]LSPState
	if err := json.Unmarshal(data, &lsps); err != nil {
		t.Fatalf("lsps 解析失败: %v %s", err, data)
	}
	if status != 200 || len(lsps) != len(lspSpecs) {
		t.Fatalf("lsps 应含全部内置服务器: %d %s", status, data)
	}
	for name, st := range lsps {
		if st.Name != name || st.State != lspStateIdle {
			t.Fatalf("lsps[%s] 初始状态异常: %+v", name, st)
		}
		if st.Fix == nil || st.Fix.Kind != "install_server" {
			t.Fatalf("lsps[%s] 缺少 fix 建议: %+v", name, st)
		}
	}
	// permissions/skip 读写
	status, data = doJSON(t, hc, base, "GET", wsPath+"/permissions/skip", nil)
	if status != 200 {
		t.Fatalf("permissions/skip: %d", status)
	}
	var skip PermissionSkipRequest
	_ = json.Unmarshal(data, &skip)
	if skip.Skip {
		t.Fatalf("skip 默认应为 false: %+v", skip)
	}
	// needs-init：实测原版规则——目录里有可见文件且缺 initialize_as 才为 true
	status, data = doJSON(t, hc, base, "GET", wsPath+"/project/needs-init", nil)
	var ni ProjectNeedsInitResponse
	_ = json.Unmarshal(data, &ni)
	if status != 200 || ni.NeedsInit {
		t.Fatalf("空目录 needs-init 应为 false: %d %+v", status, ni)
	}
	if err := os.WriteFile(filepath.Join(workdir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("写测试文件: %v", err)
	}
	status, data = doJSON(t, hc, base, "GET", wsPath+"/project/needs-init", nil)
	_ = json.Unmarshal(data, &ni)
	if status != 200 || !ni.NeedsInit {
		t.Fatalf("有代码文件且无 AGENTS.md 应为 true: %d %+v", status, ni)
	}
	if err := os.WriteFile(filepath.Join(workdir, "AGENTS.md"), []byte("# x\n"), 0o644); err != nil {
		t.Fatalf("写 AGENTS.md: %v", err)
	}
	status, data = doJSON(t, hc, base, "GET", wsPath+"/project/needs-init", nil)
	_ = json.Unmarshal(data, &ni)
	if status != 200 || ni.NeedsInit {
		t.Fatalf("已有 AGENTS.md 应为 false: %d %+v", status, ni)
	}
	// POST /agent 未初始化会话缺失 → 400
	status, _ = doJSON(t, hc, base, "POST", wsPath+"/agent", map[string]string{"session_id": "missing", "prompt": "x"})
	if status != 404 {
		t.Fatalf("未知会话发送应 404: %d", status)
	}
	// client_id 非 UUID → 400（current-session）
	status, _ = doJSON(t, hc, base, "POST", wsPath+"/current-session?client_id=bad", map[string]string{"session_id": sess.ID})
	if status != 400 {
		t.Fatalf("非法 client_id 应 400: %d", status)
	}
	// 删除会话
	status, _ = doJSON(t, hc, base, "DELETE", wsPath+"/sessions/"+sess.ID, nil)
	if status != 200 {
		t.Fatalf("删除会话: %d", status)
	}
}

// testBase 返回可用的 base URL（首个成功请求的 httptest server）。
var testBaseURL string

func testBase(t *testing.T, hc *http.Client) string {
	t.Helper()
	if testBaseURL != "" {
		return testBaseURL
	}
	return ""
}

// TestAgentTurnEndToEnd 验证完整 agent 轮次：fake LLM → 工具调用（bash echo）→ 最终文本，
// 校验 SSE 事件序（message created/updated × N + run_complete）与消息落库形态。
func TestAgentTurnEndToEnd(t *testing.T) {
	fake := newFakeLLM([]fakeTurn{
		{toolCalls: []fakeToolCall{{id: "call_00_test0000000000000000", name: "bash",
			args: `{"command":"echo hello-from-embedded","description":"打印"}`}},
			usage: [2]int64{100, 20}},
		{text: "工具执行完成，结果是 hello-from-embedded", usage: [2]int64{220, 30}},
	})
	defer fake.Close()

	s, workdir, hc, base, closeFn := newTestServer(t)
	_ = s
	defer closeFn()

	// 把 provider base_url 指向 fake LLM（直接改全局配置文件）
	dataDir := os.Getenv("ADMAGENT_DATA_DIR")
	raw, _ := os.ReadFile(filepath.Join(dataDir, "admAgent.json"))
	var cfg map[string]any
	_ = json.Unmarshal(raw, &cfg)
	provs := cfg["providers"].(map[string]any)
	provs["fake"].(map[string]any)["base_url"] = fake.srv.URL + "/v1"
	raw, _ = json.Marshal(cfg)
	_ = os.WriteFile(filepath.Join(dataDir, "admAgent.json"), raw, 0o644)

	// 创建工作区 + 会话 + init
	_, data := doJSON(t, hc, base, "POST", "/v1/workspaces", map[string]string{"path": workdir, "client_id": "11111111-1111-1111-1111-111111111111"})
	var ws Workspace
	_ = json.Unmarshal(data, &ws)
	wsPath := "/v1/workspaces/" + ws.ID
	_, data = doJSON(t, hc, base, "POST", wsPath+"/sessions", map[string]string{"title": "e2e"})
	var sess Session
	_ = json.Unmarshal(data, &sess)
	_, _ = doJSON(t, hc, base, "POST", wsPath+"/agent/init", nil)

	// 挂 SSE（独立客户端，读事件）
	clientID := "22222222-2222-2222-2222-222222222222"
	events := make(chan Envelope, 64)
	sseDone := make(chan struct{})
	go func() {
		defer close(sseDone)
		req, _ := http.NewRequest("GET", base+wsPath+"/events?client_id="+clientID, nil)
		resp, err := hc.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		br := bufio.NewReader(resp.Body)
		for {
			line, err := br.ReadString('\n')
			if strings.HasPrefix(line, "data: ") {
				var env Envelope
				if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data: "))), &env) == nil {
					events <- env
				}
			}
			if err != nil {
				return
			}
		}
	}()
	// 等 SSE 挂接
	time.Sleep(300 * time.Millisecond)
	// current-session（SSE 已挂接，应 200）
	status, _ := doJSON(t, hc, base, "POST", wsPath+"/current-session?client_id="+clientID, map[string]string{"session_id": sess.ID})
	if status != 200 {
		t.Fatalf("current-session 应 200（SSE 已挂接）: %d", status)
	}

	// 发送消息
	runID := "run-e2e-1"
	status, _ = doJSON(t, hc, base, "POST", wsPath+"/agent", map[string]any{
		"session_id": sess.ID, "run_id": runID, "prompt": "运行测试",
	})
	if status != 202 {
		t.Fatalf("POST /agent 应 202: %d", status)
	}

	// 收集事件直到 run_complete（最多 15s）
	var runComplete *RunComplete
	var msgEvents int
	deadline := time.After(15 * time.Second)
collect:
	for {
		select {
		case ev := <-events:
			switch ev.Type {
			case "message":
				msgEvents++
				// message 事件（Payload.Payload 已是 map 形态，计数即可）
			case "run_complete":
				var rc RunComplete
				b, _ := json.Marshal(ev.Payload.Payload)
				_ = json.Unmarshal(b, &rc)
				runComplete = &rc
				break collect
			}
		case <-deadline:
			t.Fatalf("等待 run_complete 超时（msgEvents=%d）", msgEvents)
		}
	}
	if runComplete == nil || runComplete.RunID != runID || runComplete.Text == "" {
		t.Fatalf("run_complete 异常: %+v", runComplete)
	}
	if runComplete.Error != "" {
		t.Fatalf("run_complete 报错: %s", runComplete.Error)
	}
	if msgEvents < 4 {
		t.Fatalf("message 事件过少: %d", msgEvents)
	}

	// 消息落库校验：user + assistant(2 轮) + tool + finish 形态
	// 直接重新打开 store 校验落库形态
	var msgs []Message
	store2, err := OpenStore(workdir)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	msgs, _ = store2.ListMessages(sess.ID)
	if len(msgs) < 4 {
		t.Fatalf("落库消息数不足: %d", len(msgs))
	}
	// user 消息形态
	if msgs[0].Role != "user" || len(msgs[0].Parts) != 2 || msgs[0].Parts[0].Type != "text" || msgs[0].Parts[1].Type != "finish" {
		t.Fatalf("user 消息 parts 形态异常: %+v", msgs[0].Parts)
	}
	// tool 消息形态
	var toolMsg *Message
	for i := range msgs {
		if msgs[i].Role == "tool" {
			toolMsg = &msgs[i]
		}
	}
	if toolMsg == nil {
		t.Fatalf("缺少 tool 消息")
	}
	tr := toolMsg.Parts[0]
	if tr.Type != "tool_result" {
		t.Fatalf("tool 消息首个 part 应为 tool_result: %+v", tr)
	}
	if tr.Data["tool_call_id"] != "call_00_test0000000000000000" || tr.Data["name"] != "bash" {
		t.Fatalf("tool_result 字段异常: %+v", tr.Data)
	}
	if content, _ := tr.Data["content"].(string); !strings.Contains(content, "hello-from-embedded") {
		t.Fatalf("bash 输出缺失: %q", content)
	}
	if isErr, _ := tr.Data["is_error"].(bool); isErr {
		t.Fatalf("工具不应报错")
	}
	// 会话 token 累计与标题
	sess2, _ := store2.GetSession(sess.ID)
	if sess2.PromptTokens != 320 || sess2.CompletionTokens != 50 {
		t.Fatalf("token 累计异常: %d/%d", sess2.PromptTokens, sess2.CompletionTokens)
	}
	// 标题请求在后台执行：主轮结束后允许短暂等待自动标题落库。
	titleDeadline := time.Now().Add(3 * time.Second)
	for sess2.Title != "测试标题" && time.Now().Before(titleDeadline) {
		time.Sleep(20 * time.Millisecond)
		sess2, err = store2.GetSession(sess.ID)
		if err != nil {
			t.Fatalf("等待自动标题: %v", err)
		}
	}
	if sess2.Title != "测试标题" {
		t.Fatalf("自动标题异常: %q", sess2.Title)
	}
}

// TestDecisionOutput 验证决策输出解析与校验。
func TestDecisionOutput(t *testing.T) {
	p, err := parseDecisionOutput(`<adm_decision_result>{"type":"bool","value":true,"reason":"可以"}</adm_decision_result>`, "bool")
	if err != nil {
		t.Fatalf("bool 决策解析失败: %v", err)
	}
	if p.Data["kind"] != "bool" || p.Data["value"] != true {
		t.Fatalf("bool 决策字段异常: %+v", p.Data)
	}
	if _, err := parseDecisionOutput("随便说点什么", "bool"); err == nil {
		t.Fatalf("无效输出应报错")
	}
	p, err = parseDecisionOutput(`{"type":"score","score":8,"min":0,"max":10,"level":"中","reason":"r"}`, "score")
	if err != nil {
		t.Fatalf("score 决策解析失败: %v", err)
	}
	if p.Data["score"] != int64(8) {
		t.Fatalf("score 值异常: %v", p.Data["score"])
	}
}

// TestReadOnlyShellCommand 验证 bash 只读白名单。
func TestReadOnlyShellCommand(t *testing.T) {
	cases := map[string]bool{
		"git status --short":      true,
		"ls -la && git diff HEAD": true,
		"echo hi":                 true,
		"rm -rf build":            false,
		"git commit -m x":         false,
		"node server.js":          false,
		"(git status)":            true,
	}
	for cmd, want := range cases {
		if got := isReadOnlyShellCommand(cmd); got != want {
			t.Errorf("isReadOnlyShellCommand(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// TestBrokerSSE 验证事件总线投递与挂载语义。
func TestBrokerSSE(t *testing.T) {
	b := NewBroker()
	if b.Attached("c1") {
		t.Fatal("未挂载")
	}
	ch := b.Attach("c1")
	b.Publish("session", "created", Session{ID: "s1"})
	select {
	case ev := <-ch:
		if ev.Type != "session" || ev.Payload.Type != "created" {
			t.Fatalf("事件形态异常: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("事件未投递")
	}
	b.Detach("c1")
	if b.Attached("c1") {
		t.Fatal("摘除后仍挂载")
	}
}

func TestBrokerOldStreamDetachDoesNotRemoveReplacement(t *testing.T) {
	b := NewBroker()
	old := b.Attach("c1")
	current := b.Attach("c1")
	b.Detach("c1", old)
	if !b.Attached("c1") {
		t.Fatal("旧 SSE handler 摘除时误删了新订阅")
	}
	b.Publish("session", "updated", Session{ID: "s1"})
	select {
	case ev := <-current:
		if ev.Payload.Type != "updated" {
			t.Fatalf("新订阅事件异常: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("新订阅未收到事件")
	}
	b.Detach("c1", current)
}

// TestUUIDValidation 验证 client_id 校验。
func TestUUIDValidation(t *testing.T) {
	if !isValidUUID("11111111-1111-1111-1111-111111111111") {
		t.Fatal("合法 UUID 被拒")
	}
	if isValidUUID("not-a-uuid") || isValidUUID("") || isValidUUID("11111111-1111-1111-1111-11111111111g") {
		t.Fatal("非法 UUID 通过")
	}
}

// TestStoreOpenExisting 验证打开真实 server 创建的旧库（列已存在，幂等同步）。
func TestStoreOpenExisting(t *testing.T) {
	workdir := t.TempDir()
	s1, err := OpenStore(workdir)
	if err != nil {
		t.Fatal(err)
	}
	s1.Close()
	// 二次打开（幂等）
	s2, err := OpenStore(workdir)
	if err != nil {
		t.Fatalf("二次打开失败: %v", err)
	}
	defer s2.Close()
	// goose 版本不重复登记
	var cnt int
	_ = s2.db.QueryRow(`SELECT COUNT(*) FROM goose_db_version`).Scan(&cnt)
	if cnt != len(gooseVersions) {
		t.Fatalf("goose 版本重复登记: %d", cnt)
	}
}
