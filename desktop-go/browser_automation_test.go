package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

func browserTestArgs(t *testing.T, value map[string]any) invokeArgs {
	t.Helper()
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var args invokeArgs
	if err := json.Unmarshal(payload, &args); err != nil {
		t.Fatal(err)
	}
	return args
}

func browserTestSessionCount(m *browserAutomationManager) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sessions)
}

func TestBrowserAutomationInputValidation(t *testing.T) {
	cases := []struct {
		name   string
		values map[string]any
	}{
		{"缺少工作区", map[string]any{"action": "start"}},
		{"空工作区", map[string]any{"workspaceId": "", "action": "start"}},
		{"工作区类型", map[string]any{"workspaceId": 123, "action": "start"}},
		{"工作区路径", map[string]any{"workspaceId": "../workspace", "action": "start"}},
		{"工作区查询", map[string]any{"workspaceId": "ws?x=1", "action": "start"}},
		{"工作区过长", map[string]any{"workspaceId": strings.Repeat("w", browserMaxWorkspace+1), "action": "start"}},
		{"未知操作", map[string]any{"workspaceId": "ws", "action": "evaluate"}},
		{"操作类型", map[string]any{"workspaceId": "ws", "action": true}},
		{"外部可执行文件", map[string]any{"workspaceId": "ws", "action": "start", "executable": "evil.exe"}},
		{"外部脚本", map[string]any{"workspaceId": "ws", "action": "read", "expression": "alert(1)"}},
		{"无URL导航", map[string]any{"workspaceId": "ws", "action": "navigate"}},
		{"URL类型", map[string]any{"workspaceId": "ws", "action": "navigate", "url": false}},
		{"URL为空值", map[string]any{"workspaceId": "ws", "action": "start", "url": nil}},
		{"URL过长", map[string]any{"workspaceId": "ws", "action": "navigate", "url": "https://example.test/" + strings.Repeat("a", browserMaxURL)}},
		{"URL凭据", map[string]any{"workspaceId": "ws", "action": "navigate", "url": "https://u:p@example.test/"}},
		{"URL前空格", map[string]any{"workspaceId": "ws", "action": "navigate", "url": " https://example.test/"}},
		{"文件导航", map[string]any{"workspaceId": "ws", "action": "navigate", "url": "file:///C:/private"}},
		{"脚本导航", map[string]any{"workspaceId": "ws", "action": "navigate", "url": "javascript:alert(1)"}},
		{"数据导航", map[string]any{"workspaceId": "ws", "action": "navigate", "url": "data:text/html,secret"}},
		{"浏览器内部页", map[string]any{"workspaceId": "ws", "action": "navigate", "url": "edge://settings/"}},
		{"无选择器", map[string]any{"workspaceId": "ws", "action": "click"}},
		{"选择器类型", map[string]any{"workspaceId": "ws", "action": "click", "selector": []string{"button"}}},
		{"选择器过长", map[string]any{"workspaceId": "ws", "action": "click", "selector": strings.Repeat("a", browserMaxSelector+1)}},
		{"文本过长", map[string]any{"workspaceId": "ws", "action": "fill", "selector": "input", "text": strings.Repeat("a", browserMaxInputText+1)}},
		{"文本类型", map[string]any{"workspaceId": "ws", "action": "fill", "selector": "input", "text": 12}},
		{"缺少文本", map[string]any{"workspaceId": "ws", "action": "fill", "selector": "input"}},
		{"无关参数", map[string]any{"workspaceId": "ws", "action": "status", "url": "about:blank"}},
		{"NUL字符", map[string]any{"workspaceId": "ws", "action": "fill", "selector": "input", "text": "x\x00y"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseBrowserAutomationRequest(browserTestArgs(t, tc.values)); err == nil {
				t.Fatalf("应拒绝输入：%v", tc.values)
			}
		})
	}
	for _, values := range []map[string]any{
		{"workspaceId": "ws-1_A", "action": "status"},
		{"workspaceId": "ws", "action": "start"},
		{"workspaceId": "ws", "action": "navigate", "url": "about:blank"},
		{"workspaceId": "ws", "action": "navigate", "url": "http://127.0.0.1:1234/"},
		{"workspaceId": "ws", "action": "navigate", "url": "https://example.test/?q=中文"},
		{"workspaceId": "ws", "action": "fill", "selector": "input", "text": ""},
		{"workspaceId": strings.Repeat("w", browserMaxWorkspace), "action": "fill", "selector": strings.Repeat("a", browserMaxSelector), "text": strings.Repeat("x", browserMaxInputText)},
	} {
		if _, err := parseBrowserAutomationRequest(browserTestArgs(t, values)); err != nil {
			t.Fatalf("合法输入被拒绝：%v", err)
		}
	}
}

func TestBrowserAutomationValidatesBeforeLaunch(t *testing.T) {
	m := newBrowserAutomationManager()
	var launches atomic.Int32
	m.launch = func(context.Context, *browserAutomationSession) error {
		launches.Add(1)
		return errors.New("不应启动")
	}
	for _, req := range []browserAutomationRequest{
		{Action: "start"},
		{WorkspaceID: "../other", Action: "start"},
		{WorkspaceID: "ws", Action: "evaluate"},
		{WorkspaceID: "ws", Action: "start", URL: "file:///secret"},
	} {
		if _, err := m.execute(context.Background(), req); err == nil {
			t.Fatal("无效输入未被拒绝")
		}
	}
	if launches.Load() != 0 || browserTestSessionCount(m) != 0 {
		t.Fatal("校验失败前产生了会话或启动副作用")
	}
	app := NewApp()
	tauriHandlersMu.RLock()
	handler := tauriHandlers["browser_automation"]
	tauriHandlersMu.RUnlock()
	if handler == nil {
		t.Fatal("命令未注册")
	}
	if _, err := handler(app, browserTestArgs(t, map[string]any{"workspaceId": "../other", "action": "start"})); err == nil {
		t.Fatal("IPC 未拒绝无效工作区")
	}
	if app.browserAutomation != nil {
		t.Fatal("IPC 输入校验之前初始化了管理器")
	}
	other := NewApp()
	if app.browserAutomationManager() == other.browserAutomationManager() {
		t.Fatal("不同 App 复用了管理器")
	}
	if err := app.closeBrowserAutomation(); err != nil {
		t.Fatal(err)
	}
	if err := other.closeBrowserAutomation(); err != nil {
		t.Fatal(err)
	}
}

// 模拟的 CDP 仍通过真实 WebSocket 帧和编号响应，覆盖超时、断连、事件及串行边界。
func browserTestCDP(t *testing.T, serve func(*websocket.Conn)) *browserCDP {
	t.Helper()
	finished := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer close(finished)
		defer conn.Close()
		serve(conn)
	}))
	t.Cleanup(server.Close)
	dialer := websocket.Dialer{HandshakeTimeout: time.Second, Proxy: nil}
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	client := newBrowserCDP(conn)
	t.Cleanup(func() {
		client.close()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Error("模拟 CDP 未退出")
		}
	})
	return client
}

func browserTestReply(conn *websocket.Conn, request browserCDPMessage, result any) error {
	return conn.WriteJSON(map[string]any{"id": request.ID, "sessionId": request.SessionID, "result": result})
}

func browserTestServePage(conn *websocket.Conn, title string, ready bool, seen chan<- string) {
	currentURL := "about:blank"
	for {
		var request browserCDPMessage
		if conn.ReadJSON(&request) != nil {
			return
		}
		if seen != nil {
			seen <- request.Method
		}
		var result any = map[string]any{}
		switch request.Method {
		case "Page.navigate":
			var params struct {
				URL string `json:"url"`
			}
			_ = json.Unmarshal(request.Params, &params)
			currentURL = params.URL
			result = map[string]any{"loaderId": "loader"}
		case "Page.getFrameTree":
			result = map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": "frame", "loaderId": "loader", "url": currentURL}}}
		case "Runtime.evaluate":
			var params struct {
				Expression string `json:"expression"`
			}
			_ = json.Unmarshal(request.Params, &params)
			var value any = map[string]any{"url": currentURL, "title": title}
			if strings.Contains(params.Expression, "document.readyState") {
				value = ready
			}
			if params.Expression == browserReadScript {
				value = map[string]any{"text": title, "elements": []any{map[string]any{"selector": "#input", "tag": "input", "text": "输入", "type": "text"}}}
			}
			result = map[string]any{"result": map[string]any{"value": value}}
		}
		if browserTestReply(conn, request, result) != nil {
			return
		}
		if request.Method == "Browser.close" {
			return
		}
	}
}

func browserTestManager(t *testing.T, launcher func(context.Context, *browserAutomationSession) error) *browserAutomationManager {
	t.Helper()
	m := newBrowserAutomationManager()
	m.launch = launcher
	t.Cleanup(func() {
		if err := m.close(); err != nil {
			t.Error(err)
		}
	})
	return m
}

func TestBrowserAutomationIsolationLimitAndStop(t *testing.T) {
	var launches int
	m := browserTestManager(t, func(ctx context.Context, s *browserAutomationSession) error {
		launches++
		title := "独立页面" + strconv.Itoa(launches)
		s.client = browserTestCDP(t, func(conn *websocket.Conn) { browserTestServePage(conn, title, true, nil) })
		s.sessionID = title
		return nil
	})
	result, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "none", Action: "status"})
	if err != nil || result.Running {
		t.Fatalf("无会话状态：%+v，%v", result, err)
	}
	for _, id := range []string{"alpha", "beta", "gamma"} {
		result, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: id, Action: "start"})
		if err != nil || !result.Running {
			t.Fatalf("start %s：%+v，%v", id, result, err)
		}
	}
	if _, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "delta", Action: "start"}); err == nil {
		t.Fatal("未执行三会话上限")
	}
	if launches != 3 {
		t.Fatal("会话上限检查之后仍启动进程")
	}
	alpha, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "alpha", Action: "navigate", URL: "https://alpha.test/"})
	if err != nil {
		t.Fatal(err)
	}
	beta, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "beta", Action: "status"})
	if err != nil {
		t.Fatal(err)
	}
	if alpha.URL != "https://alpha.test/" || beta.URL != "about:blank" || alpha.Title == beta.Title {
		t.Fatalf("页面状态串工作区：%+v / %+v", alpha, beta)
	}
	if _, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "alpha", Action: "start"}); err != nil {
		t.Fatal(err)
	}
	if launches != 3 {
		t.Fatal("重复 start 启动了新会话")
	}
	for i := 0; i < 2; i++ {
		result, err = m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "alpha", Action: "stop"})
		if err != nil || result.Running {
			t.Fatalf("stop 应幂等：%+v，%v", result, err)
		}
	}
	beta, err = m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "beta", Action: "read"})
	if err != nil || !beta.Running || beta.Text != "独立页面2" {
		t.Fatalf("停止 alpha 影响 beta：%+v，%v", beta, err)
	}
	if _, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "delta", Action: "start"}); err != nil {
		t.Fatal(err)
	}
	if err := m.close(); err != nil {
		t.Fatal(err)
	}
	if browserTestSessionCount(m) != 0 {
		t.Fatal("关闭后仍有会话")
	}
	if _, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "late", Action: "start"}); err == nil {
		t.Fatal("关闭后允许迟到启动")
	}
	if err := m.close(); err != nil {
		t.Fatal(err)
	}
}

// 只在已解析的 scratch 或项目 Temp 中创建测试目录，不读取真实用户配置。
func browserTestTemp(t *testing.T) string {
	t.Helper()
	root := os.Getenv("PI_SCRATCH_DIR")
	var projectTemp string
	if root == "" {
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		cwd, err = filepath.EvalSymlinks(cwd)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(cwd) != "desktop-go" {
			t.Fatal("测试必须从 desktop-go 包运行或设置 PI_SCRATCH_DIR")
		}
		projectTemp = filepath.Join(filepath.Dir(cwd), "Temp")
		root = projectTemp
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("解析临时目录失败：%v", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		t.Fatal(err)
	}
	if projectTemp != "" && !strings.EqualFold(filepath.Clean(projectTemp), filepath.Clean(resolved)) {
		t.Fatal("项目 Temp 经过链接解析后越过指定测试目录")
	}
	dir, err := os.MkdirTemp(resolved, "browser-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func TestBrowserAutomationFailureCleansProfile(t *testing.T) {
	root := browserTestTemp(t)
	profile := filepath.Join(root, "profile")
	m := browserTestManager(t, func(ctx context.Context, s *browserAutomationSession) error {
		if err := os.Mkdir(profile, 0o700); err != nil {
			return err
		}
		s.profile = profile
		return errors.New("模拟启动失败")
	})
	if _, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "ws", Action: "start"}); err == nil {
		t.Fatal("启动失败被吞掉")
	}
	if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("失败后未删除 profile：%v", err)
	}
	if browserTestSessionCount(m) != 0 {
		t.Fatal("失败后仍占用名额")
	}
}

func TestBrowserAutomationTimeoutAndDisconnect(t *testing.T) {
	t.Run("超时释放等待项", func(t *testing.T) {
		client := browserTestCDP(t, func(conn *websocket.Conn) {
			for {
				var msg browserCDPMessage
				if conn.ReadJSON(&msg) != nil {
					return
				}
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		if err := client.call(ctx, "page", "Page.getFrameTree", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("应超时：%v", err)
		}
		client.mu.Lock()
		pending := len(client.pending)
		client.mu.Unlock()
		if pending != 0 {
			t.Fatal("超时后遗留 pending")
		}
	})
	t.Run("断连立即结束", func(t *testing.T) {
		client := browserTestCDP(t, func(conn *websocket.Conn) { var msg browserCDPMessage; _ = conn.ReadJSON(&msg) })
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := client.call(ctx, "page", "Page.getFrameTree", nil, nil); err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("应报告断连：%v", err)
		}
	})
	t.Run("文档不就绪清理会话", func(t *testing.T) {
		root := browserTestTemp(t)
		profile := filepath.Join(root, "profile")
		m := browserTestManager(t, func(ctx context.Context, s *browserAutomationSession) error {
			if err := os.Mkdir(profile, 0o700); err != nil {
				return err
			}
			s.profile = profile
			s.client = browserTestCDP(t, func(conn *websocket.Conn) { browserTestServePage(conn, "等待", false, nil) })
			s.sessionID = "page"
			return nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := m.execute(ctx, browserAutomationRequest{WorkspaceID: "ws", Action: "start"}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("文档等待未超时：%v", err)
		}
		if browserTestSessionCount(m) != 0 {
			t.Fatal("文档超时后未释放会话")
		}
		if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("文档超时后未删除 profile：%v", err)
		}
	})
	t.Run("空闲断连清理会话", func(t *testing.T) {
		var client *browserCDP
		m := browserTestManager(t, func(ctx context.Context, s *browserAutomationSession) error {
			client = browserTestCDP(t, func(conn *websocket.Conn) { browserTestServePage(conn, "页面", true, nil) })
			s.client = client
			s.sessionID = "page"
			return nil
		})
		if _, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "ws", Action: "start"}); err != nil {
			t.Fatal(err)
		}
		client.close()
		deadline := time.Now().Add(time.Second)
		for {
			remaining := browserTestSessionCount(m)
			if remaining == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("断连后未自动清理会话")
			}
			time.Sleep(time.Millisecond)
		}
		result, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "ws", Action: "status"})
		if err != nil || result.Running {
			t.Fatalf("断连后状态：%+v，%v", result, err)
		}
	})
}

func TestBrowserAutomationSerializesWorkspaceAndCancelsShutdown(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	var block atomic.Bool
	var metadataCalls atomic.Int32
	m := browserTestManager(t, func(ctx context.Context, s *browserAutomationSession) error {
		s.client = browserTestCDP(t, func(conn *websocket.Conn) {
			for {
				var req browserCDPMessage
				if conn.ReadJSON(&req) != nil {
					return
				}
				var result any = map[string]any{}
				switch req.Method {
				case "Page.getFrameTree":
					result = map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": "frame", "url": "about:blank"}}}
				case "Runtime.evaluate":
					var p struct {
						Expression string `json:"expression"`
					}
					_ = json.Unmarshal(req.Params, &p)
					var value any = true
					if p.Expression == browserMetadataScript {
						metadataCalls.Add(1)
						if block.Load() {
							entered <- struct{}{}
							<-release
						}
						value = map[string]any{"url": "about:blank", "title": "测试"}
					}
					result = map[string]any{"result": map[string]any{"value": value}}
				}
				if browserTestReply(conn, req, result) != nil {
					return
				}
				if req.Method == "Browser.close" {
					return
				}
			}
		})
		s.sessionID = "page"
		return nil
	})
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	if _, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "ws", Action: "start"}); err != nil {
		t.Fatal(err)
	}
	block.Store(true)
	active := make(chan error, 1)
	go func() {
		_, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "ws", Action: "status"})
		active <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("未进入阻塞操作")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := m.execute(ctx, browserAutomationRequest{WorkspaceID: "ws", Action: "status"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("排队操作应受 deadline 约束：%v", err)
	}
	if metadataCalls.Load() != 2 {
		t.Fatal("同工作区出现并行 CDP 操作")
	}
	closed := make(chan error, 1)
	go func() { closed <- m.close() }()
	select {
	case err := <-active:
		if err == nil {
			t.Fatal("shutdown 未取消活动操作")
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown 未中断活动操作")
	}
	once.Do(func() { close(release) })
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown 清理超时")
	}
}

func TestBrowserAutomationDevToolsHandshake(t *testing.T) {
	dir := browserTestTemp(t)
	active := filepath.Join(dir, "DevToolsActivePort")
	if err := os.WriteFile(active, []byte("0\nws://evil.test/devtools/browser/test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	_, err := waitBrowserDevTools(ctx, dir, make(chan struct{}))
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("不安全的握手应超时：%v", err)
	}
	if err := os.WriteFile(active, []byte("54321\r\n/devtools/browser/test-id\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	endpoint, err := waitBrowserDevTools(ctx, dir, make(chan struct{}))
	cancel()
	if err != nil || endpoint != "ws://127.0.0.1:54321/devtools/browser/test-id" {
		t.Fatalf("握手地址：%q，%v", endpoint, err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := waitBrowserDevTools(ctx, dir, make(chan struct{})); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消的握手仍成功：%v", err)
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	close(exited)
	if _, err := waitBrowserDevTools(context.Background(), dir, exited); err == nil {
		t.Fatal("未报告浏览器提前退出")
	}
}

func TestBrowserAutomationConsoleAndDocumentBounds(t *testing.T) {
	c := &browserCDP{}
	for i := 0; i < browserMaxConsole+25; i++ {
		payload, _ := json.Marshal(map[string]any{"type": "log", "args": []any{map[string]any{"value": fmt.Sprintf("%d:%s", i, strings.Repeat("中", 500))}}})
		c.handleEvent(browserCDPMessage{Method: "Runtime.consoleAPICalled", Params: payload})
	}
	records := c.consoleSnapshot()
	if len(records) != browserMaxConsole || !strings.HasPrefix(records[0].Text, "25:") {
		t.Fatal("未保留最近的有界 console")
	}
	for _, record := range records {
		if len(record.Text) > browserMaxConsoleText || !utf8.ValidString(record.Text) {
			t.Fatal("console 未按 UTF-8 边界截断")
		}
	}
	records[0].Text = "修改快照"
	if c.consoleSnapshot()[0].Text == "修改快照" {
		t.Fatal("console 快照复用了内部 slice")
	}
	m := browserTestManager(t, func(ctx context.Context, s *browserAutomationSession) error {
		s.client = browserTestCDP(t, func(conn *websocket.Conn) {
			for {
				var req browserCDPMessage
				if conn.ReadJSON(&req) != nil {
					return
				}
				var result any = map[string]any{}
				switch req.Method {
				case "Page.getFrameTree":
					result = map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": "f", "url": "about:blank"}}}
				case "Runtime.evaluate":
					var p struct {
						Expression string `json:"expression"`
					}
					_ = json.Unmarshal(req.Params, &p)
					var value any = true
					if p.Expression == browserMetadataScript {
						value = map[string]any{"url": "about:blank", "title": "测试"}
					}
					if p.Expression == browserReadScript {
						elements := make([]browserAutomationElement, browserMaxElements+10)
						for i := range elements {
							elements[i] = browserAutomationElement{Selector: "#input", Tag: "input", Text: strings.Repeat("中", 200), Type: "text"}
						}
						value = map[string]any{"text": strings.Repeat("中", browserMaxBodyText), "elements": elements}
					}
					result = map[string]any{"result": map[string]any{"value": value}}
				}
				if browserTestReply(conn, req, result) != nil || req.Method == "Browser.close" {
					return
				}
			}
		})
		s.sessionID = "page"
		return nil
	})
	if _, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "ws", Action: "start"}); err != nil {
		t.Fatal(err)
	}
	result, err := m.execute(context.Background(), browserAutomationRequest{WorkspaceID: "ws", Action: "read"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Text) > browserMaxBodyText || !utf8.ValidString(result.Text) || len(result.Elements) != browserMaxElements || len(result.Elements[0].Text) > browserMaxElementText {
		t.Fatal("DOM 返回容量未限制")
	}
}

func TestBrowserAutomationNavigationInterception(t *testing.T) {
	for _, tc := range []struct{ url, method string }{
		{"https://example.test/", "Fetch.continueRequest"},
		{"file:///secret", "Fetch.failRequest"},
		{"data:text/html,secret", "Fetch.failRequest"},
	} {
		t.Run(tc.method+tc.url, func(t *testing.T) {
			observed := make(chan browserCDPMessage, 1)
			client := browserTestCDP(t, func(conn *websocket.Conn) {
				_ = conn.WriteJSON(map[string]any{"method": "Fetch.requestPaused", "sessionId": "page", "params": map[string]any{"requestId": "request", "request": map[string]any{"url": tc.url}}})
				var req browserCDPMessage
				if conn.ReadJSON(&req) != nil {
					return
				}
				observed <- req
				_ = browserTestReply(conn, req, map[string]any{})
				for {
					if conn.ReadJSON(&req) != nil {
						return
					}
					if browserTestReply(conn, req, map[string]any{}) != nil {
						return
					}
				}
			})
			select {
			case req := <-observed:
				if req.Method != tc.method || req.SessionID != "page" {
					t.Fatalf("导航拦截错误：%+v", req)
				}
			case <-time.After(time.Second):
				t.Fatal("导航拦截未发送继续/拒绝指令")
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := client.call(ctx, "page", "Page.enable", nil, nil); err != nil {
				t.Fatalf("拦截后读循环阻塞：%v", err)
			}
		})
	}
}

func TestBrowserAutomationResultProtocol(t *testing.T) {
	payload, err := json.Marshal(browserAutomationResult{})
	if err != nil || string(payload) != `{"running":false}` {
		t.Fatalf("无会话返回协议：%s，%v", payload, err)
	}
}

func TestBrowserAutomationIntegration(t *testing.T) {
	if os.Getenv("ADMX_BROWSER_TEST") != "1" {
		t.Skip("设置 ADMX_BROWSER_TEST=1 后使用本地 Edge/Chrome 运行")
	}
	scratch := browserTestTemp(t)
	for _, key := range []string{"TEMP", "TMP", "TMPDIR", "GOTMPDIR"} {
		t.Setenv(key, scratch)
	}
	// 保留旧 headless/CDP 适配器的协议回归；桌面命令现由原生 WebView2 集成测试覆盖。
	app := NewApp()
	t.Cleanup(func() {
		if err := app.closeBrowserAutomation(); err != nil {
			t.Error(err)
		}
	})
	handler := func(app *App, args invokeArgs) (any, error) {
		req, err := parseBrowserAutomationRequest(args)
		if err != nil {
			return nil, err
		}
		return app.browserAutomationManager().execute(context.Background(), req)
	}
	call := func(action string, extra map[string]any) browserAutomationResult {
		t.Helper()
		values := map[string]any{"workspaceId": "browser-integration", "action": action}
		for key, value := range extra {
			values[key] = value
		}
		value, err := handler(app, browserTestArgs(t, values))
		if err != nil {
			t.Fatalf("%s：%v", action, err)
		}
		result, ok := value.(browserAutomationResult)
		if !ok {
			t.Fatalf("%s 返回类型错误：%T", action, value)
		}
		return result
	}
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/next" {
			_, _ = io.WriteString(w, `<!doctype html><title>第二页</title><body>导航完成</body>`)
			return
		}
		_, _ = io.WriteString(w, `<!doctype html><html><head><meta charset="utf-8"><title>浏览器测试</title></head><body>
<h1>自动化测试页面</h1><label>姓名 <input name="name" type="text"></label>
<button type="button">提交</button><p id="result">尚未提交</p><a href="/next">下一页</a>
<script>console.log("integration-ready");document.querySelector("button").onclick=()=>{document.getElementById("result").textContent="收到："+document.querySelector("input").value;console.log("submitted",document.querySelector("input").value);};</script>
</body></html>`)
	}))
	defer page.Close()
	if call("status", nil).Running {
		t.Fatal("初始状态应停止")
	}
	if !call("start", nil).Running {
		t.Fatal("浏览器未启动")
	}
	result := call("navigate", map[string]any{"url": page.URL})
	if result.Title != "浏览器测试" {
		t.Fatalf("导航未等待文档就绪：%+v", result)
	}
	for _, selector := range []string{"#missing", "["} {
		_, err := handler(app, browserTestArgs(t, map[string]any{"workspaceId": "browser-integration", "action": "click", "selector": selector}))
		if err == nil {
			t.Fatalf("无效元素操作应失败：%s", selector)
		}
		if status := call("status", nil); !status.Running || status.Title != "浏览器测试" {
			t.Fatalf("普通操作错误销毁了当前页面：%+v", status)
		}
	}
	// 后续 read/fill/click 无需再次 start，证明当前浏览器会话仍可继续使用。
	result = call("read", nil)
	if !strings.Contains(result.Text, "自动化测试页面") {
		t.Fatalf("read 未返回正文：%+v", result)
	}
	selectors := map[string]string{}
	for _, element := range result.Elements {
		selectors[element.Tag] = element.Selector
	}
	for _, tag := range []string{"input", "button", "a"} {
		if selectors[tag] == "" {
			t.Fatalf("read 缺少 %s 的可复用选择器", tag)
		}
	}
	input := `引号" ' \\ );window.__injected=1;// <script> & 中文`
	call("fill", map[string]any{"selector": selectors["input"], "text": input})
	call("click", map[string]any{"selector": selectors["button"]})
	result = call("read", nil)
	if !strings.Contains(result.Text, "收到："+input) {
		t.Fatalf("fill/click 未处理原样文本：%q", result.Text)
	}
	shot := call("screenshot", nil)
	if strings.HasPrefix(shot.Screenshot, "data:") {
		t.Fatal("截图不应含 data 前缀")
	}
	pngBytes, err := base64.StdEncoding.DecodeString(shot.Screenshot)
	if err != nil {
		t.Fatal(err)
	}
	config, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil || config.Width != 1280 || config.Height != 800 {
		t.Fatalf("PNG 截图无效：%+v，%v", config, err)
	}
	logs := call("console", nil).Console
	found := false
	for _, entry := range logs {
		if strings.Contains(entry.Text, "submitted") {
			found = true
		}
	}
	if !found {
		t.Fatalf("console 未捕获提交日志：%+v", logs)
	}
	call("click", map[string]any{"selector": selectors["a"]})
	if next := call("read", nil); !strings.Contains(next.Text, "导航完成") || next.Title != "第二页" {
		t.Fatalf("点击导航未等待新文档：%+v", next)
	}
	m := app.browserAutomationManager()
	m.mu.Lock()
	session := m.sessions["browser-integration"]
	m.mu.Unlock()
	if session == nil {
		t.Fatal("浏览器会话提前结束")
	}
	profile := session.profile
	if call("stop", nil).Running || call("stop", nil).Running || call("status", nil).Running {
		t.Fatal("stop 或 status 不幂等")
	}
	select {
	case <-session.exited:
	default:
		t.Fatal("stop 返回后浏览器进程仍未退出")
	}
	if session.cmd.ProcessState == nil {
		t.Fatal("stop 返回后未回收浏览器进程")
	}
	select {
	case <-session.client.done:
	default:
		t.Fatal("stop 返回后 CDP 连接未关闭")
	}
	if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stop 后仍保留临时 profile：%v", err)
	}
}
