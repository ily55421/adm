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
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

const (
	browserOperationTimeout = 25 * time.Second
	browserStartupTimeout   = 12 * time.Second
	browserMaxSessions      = 3
	browserMaxWorkspace     = 128
	browserMaxURL           = 8192
	browserMaxSelector      = 1024
	browserMaxInputText     = 16384
	browserMaxBodyText      = 16000
	browserMaxElements      = 80
	browserMaxElementText   = 160
	browserMaxConsole       = 100
	browserMaxConsoleText   = 1000
	browserMaxScreenshot    = 6 << 20
	browserMaxWireMessage   = 12 << 20
)

type browserAutomationRequest struct {
	WorkspaceID string
	Action      string
	URL         string
	Selector    string
	Text        string
	TabID       string
}

type browserAutomationElement struct {
	Selector string `json:"selector"`
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Type     string `json:"type"`
}

type browserAutomationConsole struct {
	Level string `json:"level"`
	Text  string `json:"text"`
}

// 元素未找到、选择器无效或控件不可填写属于可恢复操作错误，不销毁当前页面。
type browserElementError string

func (e browserElementError) Error() string { return string(e) }

type browserAutomationResult struct {
	Running    bool                       `json:"running"`
	TabID      string                     `json:"tabId,omitempty"`
	URL        string                     `json:"url,omitempty"`
	Title      string                     `json:"title,omitempty"`
	Screenshot string                     `json:"screenshot,omitempty"`
	Text       string                     `json:"text,omitempty"`
	Elements   []browserAutomationElement `json:"elements,omitempty"`
	Console    []browserAutomationConsole `json:"console,omitempty"`
	Message    string                     `json:"message,omitempty"`
}

func init() {
	registerTauriCommand("browser_automation", func(a *App, in invokeArgs) (any, error) {
		req, err := parseBrowserAutomationRequest(in)
		if err != nil {
			return nil, err
		}
		parent := a.ctx
		if parent == nil {
			parent = context.Background()
		}
		return a.automateEmbeddedBrowser(parent, req)
	})
}

// 参数逐项检查类型和大小；工作区仅作隔离键，绝不当作目录或可执行文件路径。
func parseBrowserAutomationRequest(in invokeArgs) (browserAutomationRequest, error) {
	var req browserAutomationRequest
	fields := map[string]struct {
		target *string
		limit  int
	}{
		"workspaceId": {&req.WorkspaceID, browserMaxWorkspace},
		"action":      {&req.Action, 16},
		"url":         {&req.URL, browserMaxURL},
		"selector":    {&req.Selector, browserMaxSelector},
		"text":        {&req.Text, browserMaxInputText},
		"tabId":       {&req.TabID, 80},
	}
	for key, raw := range in {
		field, ok := fields[key]
		if !ok {
			return req, fmt.Errorf("不支持的浏览器参数：%s", browserBoundText(key, 64))
		}
		if len(raw) > field.limit*6+2 || len(raw) == 0 || raw[0] != '"' {
			return req, fmt.Errorf("浏览器参数 %s 必须是有界字符串", key)
		}
		if err := json.Unmarshal(raw, field.target); err != nil {
			return req, fmt.Errorf("浏览器参数 %s 必须是字符串", key)
		}
	}
	if err := req.validate(); err != nil {
		return req, err
	}
	for key := range in {
		allowed := key == "workspaceId" || key == "action" || key == "tabId" ||
			(key == "url" && (req.Action == "start" || req.Action == "navigate")) ||
			(key == "selector" && (req.Action == "click" || req.Action == "fill")) ||
			(key == "text" && req.Action == "fill")
		if !allowed {
			return req, fmt.Errorf("操作 %s 不接受参数 %s", req.Action, key)
		}
	}
	if req.Action == "fill" {
		if _, ok := in["text"]; !ok {
			return req, fmt.Errorf("fill 操作缺少 text 参数；清空输入框请传空字符串")
		}
	}
	return req, nil
}

func (r browserAutomationRequest) validate() error {
	if len(r.WorkspaceID) == 0 || len(r.WorkspaceID) > browserMaxWorkspace {
		return fmt.Errorf("workspaceId 必须是 1–%d 字节的工作区标识", browserMaxWorkspace)
	}
	for _, ch := range r.WorkspaceID {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return fmt.Errorf("workspaceId 仅允许英文字母、数字、下划线和连字符")
		}
	}
	switch r.Action {
	case "start", "status", "navigate", "screenshot", "click", "fill", "read", "console", "stop":
	default:
		return fmt.Errorf("不支持的浏览器操作：%s", browserBoundText(r.Action, 32))
	}
	if len(r.TabID) > 80 || strings.ContainsRune(r.TabID, 0) || !utf8.ValidString(r.TabID) {
		return fmt.Errorf("无效的浏览器标签页标识")
	}
	if len(r.URL) > browserMaxURL || len(r.Selector) > browserMaxSelector || len(r.Text) > browserMaxInputText ||
		!utf8.ValidString(r.URL) || !utf8.ValidString(r.Selector) || !utf8.ValidString(r.Text) ||
		strings.ContainsRune(r.URL, 0) || strings.ContainsRune(r.Selector, 0) || strings.ContainsRune(r.Text, 0) {
		return fmt.Errorf("浏览器 URL、选择器或文本过长或包含无效字符")
	}
	if r.URL != "" {
		if err := validateBrowserURL(r.URL); err != nil {
			return err
		}
	}
	if r.Action == "navigate" && r.URL == "" {
		return fmt.Errorf("navigate 操作缺少 URL")
	}
	if (r.Action == "click" || r.Action == "fill") && strings.TrimSpace(r.Selector) == "" {
		return fmt.Errorf("%s 操作缺少 CSS 选择器", r.Action)
	}
	return nil
}

func validateBrowserURL(raw string) error {
	if raw == "about:blank" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > browserMaxURL || strings.TrimSpace(raw) != raw ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, "\r\n\t\x00") {
		return fmt.Errorf("浏览器仅允许 HTTP(S) URL 或 about:blank，且 URL 不得包含凭据")
	}
	return nil
}

func (a *App) browserAutomationManager() *browserAutomationManager {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.browserAutomation == nil {
		a.browserAutomation = newBrowserAutomationManager()
	}
	return a.browserAutomation
}

func (a *App) closeBrowserAutomation() error {
	// 即使尚未启动过浏览器也保留 closed 管理器，拒绝 shutdown 后的迟到调用。
	return a.browserAutomationManager().close()
}

type browserAutomationManager struct {
	mu       sync.Mutex
	sessions map[string]*browserAutomationSession
	closed   bool
	launch   func(context.Context, *browserAutomationSession) error
}

type browserAutomationSession struct {
	gate      chan struct{}
	lifetime  context.Context
	cancel    context.CancelFunc
	client    *browserCDP
	sessionID string
	cmd       *exec.Cmd
	exited    chan struct{}
	profile   string
	closed    bool
}

func newBrowserAutomationManager() *browserAutomationManager {
	return &browserAutomationManager{
		sessions: make(map[string]*browserAutomationSession),
		launch:   launchAutomationBrowser,
	}
}

func (m *browserAutomationManager) execute(parent context.Context, req browserAutomationRequest) (browserAutomationResult, error) {
	var result browserAutomationResult
	// 再次检查，保证内部调用与测试也不能绕过启动前校验。
	if err := req.validate(); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(parent, browserOperationTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return result, fmt.Errorf("浏览器自动化宿主已关闭")
	}
	s := m.sessions[req.WorkspaceID]
	created := s == nil
	if s == nil {
		if req.Action == "status" || req.Action == "stop" {
			m.mu.Unlock()
			return result, nil
		}
		if req.Action != "start" {
			m.mu.Unlock()
			return result, fmt.Errorf("当前工作区的浏览器尚未启动")
		}
		if len(m.sessions) >= browserMaxSessions {
			m.mu.Unlock()
			return result, fmt.Errorf("浏览器会话最多同时启动 %d 个，请先停止其它工作区的浏览器", browserMaxSessions)
		}
		lifetime, stop := context.WithCancel(context.Background())
		s = &browserAutomationSession{gate: make(chan struct{}, 1), lifetime: lifetime, cancel: stop}
		m.sessions[req.WorkspaceID] = s
	}
	m.mu.Unlock()

	if !created {
		select {
		case <-s.gate:
		case <-ctx.Done():
			// 未取得执行权的排队请求不影响正在运行的请求。
			return result, fmt.Errorf("等待浏览器操作超时：%w", ctx.Err())
		}
	}
	defer func() { s.gate <- struct{}{} }()
	if s.closed || s.lifetime.Err() != nil {
		err := s.close()
		m.remove(req.WorkspaceID, s)
		if req.Action == "status" || req.Action == "stop" {
			return result, err
		}
		return result, errors.Join(fmt.Errorf("浏览器会话已结束，请重新启动"), err)
	}
	stopLifetime := context.AfterFunc(s.lifetime, cancel)
	defer stopLifetime()
	if req.Action == "stop" {
		err := s.close()
		m.remove(req.WorkspaceID, s)
		return result, err
	}
	if err := ctx.Err(); err != nil {
		cleanupErr := s.close()
		m.remove(req.WorkspaceID, s)
		return result, errors.Join(err, cleanupErr)
	}
	if s.client == nil {
		if err := m.launch(ctx, s); err != nil {
			cleanupErr := s.close()
			m.remove(req.WorkspaceID, s)
			return result, errors.Join(err, cleanupErr)
		}
		if s.client == nil {
			_ = s.close()
			m.remove(req.WorkspaceID, s)
			return result, fmt.Errorf("浏览器调试连接未就绪")
		}
		go m.watch(req.WorkspaceID, s)
	}
	result, err := s.run(ctx, req)
	if err != nil {
		var elementError browserElementError
		if errors.As(err, &elementError) {
			return result, err
		}
		cleanupErr := s.close()
		m.remove(req.WorkspaceID, s)
		return browserAutomationResult{}, errors.Join(err, cleanupErr)
	}
	return result, nil
}

func (m *browserAutomationManager) remove(id string, s *browserAutomationSession) {
	m.mu.Lock()
	if m.sessions[id] == s {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
}

func (m *browserAutomationManager) watch(id string, s *browserAutomationSession) {
	select {
	case <-s.client.done:
	case <-s.exited:
	case <-s.lifetime.Done():
	}
	s.cancel()
	<-s.gate
	defer func() { s.gate <- struct{}{} }()
	_ = s.close()
	m.remove(id, s)
}

func (m *browserAutomationManager) close() error {
	m.mu.Lock()
	m.closed = true
	sessions := make(map[string]*browserAutomationSession, len(m.sessions))
	for id, s := range m.sessions {
		sessions[id] = s
		s.cancel()
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	errs := make(chan error, len(sessions))
	for id, s := range sessions {
		wg.Add(1)
		go func(id string, s *browserAutomationSession) {
			defer wg.Done()
			<-s.gate
			defer func() { s.gate <- struct{}{} }()
			if err := s.close(); err != nil {
				errs <- err
			}
			m.remove(id, s)
		}(id, s)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		close(errs)
		var result error
		for err := range errs {
			result = errors.Join(result, err)
		}
		return result
	case <-time.After(6 * time.Second):
		return fmt.Errorf("关闭浏览器会话超时")
	}
}

// close 只能在持有会话执行权时调用；CDP/进程/目录均属于本次独立启动。
func (s *browserAutomationSession) close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	s.cancel()
	if s.client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		_ = s.client.call(ctx, "", "Browser.close", nil, nil)
		cancel()
		s.client.close()
	}
	var result error
	if s.cmd != nil && s.cmd.Process != nil {
		select {
		case <-s.exited:
		case <-time.After(300 * time.Millisecond):
			// 复用宿主的独立进程组配置；Windows 用固定系统工具清理本次进程树。
			if runtime.GOOS == "windows" {
				root := os.Getenv("SystemRoot")
				if root == "" {
					root = `C:\Windows`
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				kill := exec.CommandContext(ctx, filepath.Join(root, "System32", "taskkill.exe"), "/PID", strconv.Itoa(s.cmd.Process.Pid), "/T", "/F")
				configureChildProcess(kill)
				_ = kill.Run()
				cancel()
			}
			_ = killChild(s.cmd)
			select {
			case <-s.exited:
			case <-time.After(time.Second):
				result = fmt.Errorf("等待浏览器进程退出超时")
			}
		}
	}
	if s.profile != "" {
		var err error
		for attempt := 0; attempt < 6; attempt++ {
			err = os.RemoveAll(s.profile)
			if err == nil {
				break
			}
			if attempt < 5 {
				time.Sleep(100 * time.Millisecond)
			}
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("清理浏览器临时 profile 失败：%w", err))
		}
	}
	return result
}

func findAutomationBrowser() (string, error) {
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		for _, root := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), `C:\Program Files (x86)`, `C:\Program Files`} {
			if root != "" {
				candidates = append(candidates, filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe"), filepath.Join(root, "Google", "Chrome", "Application", "chrome.exe"))
			}
		}
		if root := os.Getenv("LOCALAPPDATA"); root != "" {
			candidates = append(candidates, filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe"), filepath.Join(root, "Google", "Chrome", "Application", "chrome.exe"))
		}
	case "darwin":
		candidates = []string{"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge", "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	default:
		candidates = []string{"/usr/bin/microsoft-edge", "/usr/bin/microsoft-edge-stable", "/usr/bin/google-chrome", "/usr/bin/google-chrome-stable", "/opt/google/chrome/chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser"}
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("未找到本地安装的 Microsoft Edge 或 Google Chrome，请先安装浏览器")
}

func launchAutomationBrowser(parent context.Context, s *browserAutomationSession) error {
	if err := parent.Err(); err != nil {
		return err
	}
	binary, err := findAutomationBrowser()
	if err != nil {
		return err
	}
	profile, err := os.MkdirTemp("", "admx-browser-")
	if err != nil {
		return fmt.Errorf("创建浏览器独立临时 profile 失败：%w", err)
	}
	s.profile = profile
	s.cmd = exec.Command(binary,
		"--headless=new", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0",
		"--user-data-dir="+profile, "--no-first-run", "--no-default-browser-check",
		"--disable-extensions", "--disable-sync", "--disable-background-networking",
		"--disable-component-update", "--disable-default-apps", "--disable-breakpad",
		"--disable-features=Translate,MediaRouter", "--window-size=1280,800",
		"--force-device-scale-factor=1", "--hide-scrollbars", "--noerrdialogs", "about:blank")
	s.cmd.Dir = profile
	s.cmd.Stdout, s.cmd.Stderr = io.Discard, io.Discard
	configureChildProcess(s.cmd)
	if err := parent.Err(); err != nil {
		return err
	}
	if err := s.cmd.Start(); err != nil {
		return fmt.Errorf("启动浏览器失败：%w", err)
	}
	s.exited = make(chan struct{})
	go func() { _ = s.cmd.Wait(); close(s.exited) }()
	ctx, cancel := context.WithTimeout(parent, browserStartupTimeout)
	defer cancel()
	endpoint, err := waitBrowserDevTools(ctx, profile, s.exited)
	if err != nil {
		return err
	}
	dialer := websocket.Dialer{HandshakeTimeout: browserStartupTimeout, Proxy: nil}
	conn, response, err := dialer.DialContext(ctx, endpoint, nil)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		return fmt.Errorf("连接浏览器调试端口失败：%w", err)
	}
	s.client = newBrowserCDP(conn)
	var target struct {
		TargetID string `json:"targetId"`
	}
	if err := s.client.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &target); err != nil {
		return err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := s.client.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached); err != nil {
		return err
	}
	if attached.SessionID == "" {
		return fmt.Errorf("浏览器未返回页面会话标识")
	}
	s.sessionID = attached.SessionID
	for _, command := range []struct {
		method string
		params any
	}{
		{"Page.enable", nil},
		{"Runtime.enable", nil},
		{"Log.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1280, "height": 800, "deviceScaleFactor": 1, "mobile": false}},
		{"Fetch.enable", map[string]any{"patterns": []any{map[string]any{"resourceType": "Document", "requestStage": "Request"}}}},
	} {
		if err := s.client.call(ctx, s.sessionID, command.method, command.params, nil); err != nil {
			return err
		}
	}
	if err := s.client.call(ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "deny"}, nil); err != nil {
		return err
	}
	return nil
}

func waitBrowserDevTools(ctx context.Context, profile string, exited <-chan struct{}) (string, error) {
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("等待浏览器调试握手超时或已取消：%w", ctx.Err())
		case <-exited:
			return "", fmt.Errorf("浏览器在调试端口就绪前退出")
		default:
		}
		if file, err := os.Open(filepath.Join(profile, "DevToolsActivePort")); err == nil {
			payload, readErr := io.ReadAll(io.LimitReader(file, 1025))
			_ = file.Close()
			if readErr == nil && len(payload) <= 1024 {
				lines := strings.Split(strings.TrimSpace(string(payload)), "\n")
				if len(lines) == 2 {
					port, err := strconv.Atoi(strings.TrimSpace(lines[0]))
					path := strings.TrimSpace(lines[1])
					if err == nil && port > 0 && port <= 65535 && strings.HasPrefix(path, "/devtools/browser/") && !strings.ContainsAny(path, "?#\\\r\n\t ") {
						return (&url.URL{Scheme: "ws", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), Path: path}).String(), nil
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("等待浏览器调试握手超时或已取消：%w", ctx.Err())
		case <-exited:
			return "", fmt.Errorf("浏览器在调试端口就绪前退出")
		case <-ticker.C:
		}
	}
}

func (s *browserAutomationSession) run(ctx context.Context, req browserAutomationRequest) (browserAutomationResult, error) {
	result := browserAutomationResult{Running: true}
	switch req.Action {
	case "start", "navigate":
		if req.URL != "" {
			var nav struct {
				LoaderID  string `json:"loaderId"`
				ErrorText string `json:"errorText"`
			}
			if err := s.client.call(ctx, s.sessionID, "Page.navigate", map[string]any{"url": req.URL}, &nav); err != nil {
				return result, err
			}
			if nav.ErrorText != "" {
				return result, fmt.Errorf("浏览器导航失败：%s", browserBoundText(nav.ErrorText, 300))
			}
			if err := s.waitReady(ctx, nav.LoaderID); err != nil {
				return result, err
			}
		} else if err := s.waitReady(ctx, ""); err != nil {
			return result, err
		}
	case "read":
		if err := s.waitReady(ctx, ""); err != nil {
			return result, err
		}
		if err := s.evaluate(ctx, browserReadScript, &result); err != nil {
			return result, err
		}
		result.Running = true
		result.Text = browserBoundText(result.Text, browserMaxBodyText)
		if len(result.Elements) > browserMaxElements {
			result.Elements = result.Elements[:browserMaxElements]
		}
		kept := result.Elements[:0]
		for _, e := range result.Elements {
			if e.Selector == "" || len(e.Selector) > browserMaxSelector {
				continue
			}
			e.Tag = browserBoundText(e.Tag, 32)
			e.Text = browserBoundText(e.Text, browserMaxElementText)
			e.Type = browserBoundText(e.Type, 32)
			kept = append(kept, e)
		}
		result.Elements = kept
	case "click", "fill":
		if err := s.waitReady(ctx, ""); err != nil {
			return result, err
		}
		var action struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		}
		if err := s.evaluate(ctx, browserActionScript(req), &action); err != nil {
			return result, err
		}
		if !action.OK {
			return result, browserElementError(fmt.Sprintf("浏览器操作失败：%s", browserBoundText(action.Message, 300)))
		}
		// 给同步触发的页面导航留出事件投递窗口，随后继续受同一个总 deadline 约束。
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if err := s.waitReady(ctx, ""); err != nil {
			return result, err
		}
	case "screenshot":
		if err := s.waitReady(ctx, ""); err != nil {
			return result, err
		}
		var shot struct {
			Data string `json:"data"`
		}
		if err := s.client.call(ctx, s.sessionID, "Page.captureScreenshot", map[string]any{
			"format": "png", "fromSurface": true, "captureBeyondViewport": false,
			"clip": map[string]any{"x": 0, "y": 0, "width": 1280, "height": 800, "scale": 1},
		}, &shot); err != nil {
			return result, err
		}
		if len(shot.Data) > base64.StdEncoding.EncodedLen(browserMaxScreenshot) {
			return result, fmt.Errorf("浏览器截图超过容量上限")
		}
		image, err := base64.StdEncoding.DecodeString(shot.Data)
		if err != nil || len(image) > browserMaxScreenshot {
			return result, fmt.Errorf("浏览器未返回有效的 PNG 截图")
		}
		config, err := png.DecodeConfig(bytes.NewReader(image))
		if err != nil || config.Width < 1 || config.Height < 1 || config.Width > 1280 || config.Height > 800 {
			return result, fmt.Errorf("浏览器 PNG 截图尺寸无效")
		}
		result.Screenshot = shot.Data
	case "console":
		result.Console = s.client.consoleSnapshot()
	}
	var metadata struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	if err := s.evaluate(ctx, browserMetadataScript, &metadata); err != nil {
		return result, err
	}
	if err := validateBrowserURL(metadata.URL); err != nil {
		return result, err
	}
	result.URL = browserBoundText(metadata.URL, browserMaxURL)
	result.Title = browserBoundText(metadata.Title, 512)
	return result, nil
}

func (s *browserAutomationSession) evaluate(ctx context.Context, expression string, out any) error {
	var response struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	deadline, _ := ctx.Deadline()
	milliseconds := time.Until(deadline).Milliseconds()
	if milliseconds < 1 {
		return context.DeadlineExceeded
	}
	if err := s.client.call(ctx, s.sessionID, "Runtime.evaluate", map[string]any{
		"expression": expression, "returnByValue": true, "awaitPromise": false,
		"timeout": milliseconds, "objectGroup": "admx-browser-automation",
	}, &response); err != nil {
		return err
	}
	if len(response.Exception) != 0 && string(response.Exception) != "null" {
		return fmt.Errorf("浏览器页面脚本执行失败")
	}
	if len(response.Result.Value) == 0 || json.Unmarshal(response.Result.Value, out) != nil {
		return fmt.Errorf("浏览器页面返回了无效结果")
	}
	return nil
}

func (s *browserAutomationSession) waitReady(ctx context.Context, loader string) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		var tree struct {
			FrameTree struct {
				Frame struct {
					ID       string `json:"id"`
					LoaderID string `json:"loaderId"`
					URL      string `json:"url"`
				} `json:"frame"`
			} `json:"frameTree"`
		}
		if err := s.client.call(ctx, s.sessionID, "Page.getFrameTree", nil, &tree); err != nil {
			return err
		}
		frame := tree.FrameTree.Frame
		s.client.mu.Lock()
		s.client.mainFrame = frame.ID
		loading := s.client.loading
		s.client.mu.Unlock()
		if (loader == "" || frame.LoaderID == loader) && !loading {
			var ready bool
			if err := s.evaluate(ctx, `document.readyState === "interactive" || document.readyState === "complete"`, &ready); err == nil && ready {
				return validateBrowserURL(frame.URL)
			}
			// 导航提交会销毁旧执行上下文；仅在这个有界循环内重试。
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("等待浏览器文档就绪超时或已取消：%w", ctx.Err())
		case <-s.client.done:
			return s.client.connectionError()
		case <-ticker.C:
		}
	}
}

const browserMetadataScript = `({url: String(location.href).slice(0,8192), title: String(document.title).slice(0,512)})`

const browserReadScript = `(() => {
  const text = String(document.body ? document.body.innerText : "").slice(0,16000);
  const elements = [];
  const unique = s => { try { return document.querySelectorAll(s).length === 1; } catch (_) { return false; } };
  const selectorFor = el => {
    if (el.id) { const id = "#" + CSS.escape(el.id); if (id.length <= 1024 && unique(id)) return id; }
    const parts = [];
    for (let n = el, depth = 0; n && n.nodeType === 1 && depth < 20; n = n.parentElement, depth++) {
      if (n.id) {
        const id = "#" + CSS.escape(n.id);
        if (unique(id)) { parts.unshift(id); break; }
      }
      let index = 1;
      for (let p = n.previousElementSibling; p; p = p.previousElementSibling) if (p.localName === n.localName) index++;
      parts.unshift(CSS.escape(n.localName) + ":nth-of-type(" + index + ")");
    }
    const selector = parts.join(" > ");
    return selector.length <= 1024 && unique(selector) && document.querySelector(selector) === el ? selector : "";
  };
  const nodes = document.querySelectorAll('a[href],button,input:not([type="hidden"]),textarea,select,[role="button"],[contenteditable="true"]');
  for (let i = 0; i < nodes.length && i < 2000 && elements.length < 80; i++) {
    const el = nodes[i];
    if (el.disabled || !el.getClientRects().length || getComputedStyle(el).visibility === "hidden") continue;
    const selector = selectorFor(el);
    if (!selector) continue;
    elements.push({selector, tag: el.localName, text: String(el.getAttribute("aria-label") || el.innerText || el.getAttribute("placeholder") || el.getAttribute("name") || "").slice(0,160), type: String(el.getAttribute("type") || el.getAttribute("role") || "").slice(0,32)});
  }
  return {text, elements};
})()`

func browserActionScript(req browserAutomationRequest) string {
	// 所有外部文本仅作为 JSON 数据传入固定脚本，不拼接到脚本语法中。
	payload, _ := json.Marshal(struct {
		Action   string `json:"action"`
		Selector string `json:"selector"`
		Text     string `json:"text"`
	}{req.Action, req.Selector, req.Text})
	return `((p) => {
  try {
    const el = document.querySelector(p.selector);
    if (!el) return {ok:false,message:"未找到匹配元素"};
    if (el.disabled || !el.getClientRects().length || getComputedStyle(el).visibility === "hidden") return {ok:false,message:"元素不可操作"};
    if (p.action === "click") {
      const a = el.closest("a[href]");
      const form = el.form;
      const dest = a ? a.href : (form ? form.action : "");
      if (dest) { const u = new URL(dest, location.href); if (u.protocol !== "http:" && u.protocol !== "https:" && u.href !== "about:blank") return {ok:false,message:"链接或表单仅允许 HTTP(S) 地址"}; }
      if (a) a.target = "_self";
      if (form) form.target = "_self";
      el.scrollIntoView({block:"center",inline:"center"});
      el.click();
    } else {
      if (el.readOnly) return {ok:false,message:"元素只读"};
      el.focus();
      if (el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement) {
        if (el instanceof HTMLInputElement && ["file","checkbox","radio","button","submit","reset","image","hidden"].includes(el.type)) return {ok:false,message:"该输入类型不支持 fill"};
        const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
        Object.getOwnPropertyDescriptor(proto,"value").set.call(el,p.text);
      } else if (el instanceof HTMLSelectElement) {
        if (![...el.options].some(o => o.value === p.text)) return {ok:false,message:"未找到对应选项"};
        Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype,"value").set.call(el,p.text);
      } else if (el.isContentEditable) el.textContent = p.text;
      else return {ok:false,message:"元素不是可填写控件"};
      el.dispatchEvent(new Event("input",{bubbles:true}));
      el.dispatchEvent(new Event("change",{bubbles:true}));
    }
    return {ok:true};
  } catch (_) { return {ok:false,message:"选择器无效或元素操作失败"}; }
})(` + string(payload) + `)`
}

func browserBoundText(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	value = value[:limit]
	for !utf8.ValidString(value) && len(value) > 0 {
		value = value[:len(value)-1]
	}
	return strings.Clone(value)
}

type browserCDPMessage struct {
	ID        int             `json:"id"`
	SessionID string          `json:"sessionId"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type browserCDP struct {
	conn      *websocket.Conn
	writeGate chan struct{}
	done      chan struct{}
	once      sync.Once
	mu        sync.Mutex
	nextID    int
	pending   map[int]chan browserCDPMessage
	err       error
	mainFrame string
	loading   bool
	console   []browserAutomationConsole
}

func newBrowserCDP(conn *websocket.Conn) *browserCDP {
	c := &browserCDP{conn: conn, writeGate: make(chan struct{}, 1), done: make(chan struct{}), pending: make(map[int]chan browserCDPMessage)}
	c.writeGate <- struct{}{}
	conn.SetReadLimit(browserMaxWireMessage)
	go c.readLoop()
	return c
}

func (c *browserCDP) close() { c.fail(fmt.Errorf("浏览器调试连接已关闭")) }

func (c *browserCDP) fail(err error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		_ = c.conn.Close()
		close(c.done)
	})
}

func (c *browserCDP) connectionError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Errorf("浏览器调试连接断开：%w", c.err)
}

func (c *browserCDP) send(ctx context.Context, session, method string, params any, response chan browserCDPMessage) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-c.done:
		return 0, c.connectionError()
	case <-c.writeGate:
	}
	defer func() { c.writeGate <- struct{}{} }()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	if response != nil {
		c.pending[id] = response
	}
	c.mu.Unlock()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(browserOperationTimeout)
	}
	_ = c.conn.SetWriteDeadline(deadline)
	message := struct {
		ID        int    `json:"id"`
		SessionID string `json:"sessionId,omitempty"`
		Method    string `json:"method"`
		Params    any    `json:"params,omitempty"`
	}{id, session, method, params}
	if err := c.conn.WriteJSON(message); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		c.fail(err)
		return 0, fmt.Errorf("发送浏览器指令失败：%w", err)
	}
	return id, nil
}

func (c *browserCDP) call(ctx context.Context, session, method string, params, out any) error {
	response := make(chan browserCDPMessage, 1)
	id, err := c.send(ctx, session, method, params, response)
	if err != nil {
		return err
	}
	defer func() { c.mu.Lock(); delete(c.pending, id); c.mu.Unlock() }()
	select {
	case <-ctx.Done():
		return fmt.Errorf("浏览器操作超时或已取消：%w", ctx.Err())
	case <-c.done:
		return c.connectionError()
	case message := <-response:
		if message.Error != nil {
			return fmt.Errorf("浏览器指令 %s 失败（%d）：%s", method, message.Error.Code, browserBoundText(message.Error.Message, 300))
		}
		if out != nil {
			if err := json.Unmarshal(message.Result, out); err != nil {
				return fmt.Errorf("解析浏览器指令 %s 响应失败：%w", method, err)
			}
		}
		return nil
	}
}

func (c *browserCDP) readLoop() {
	for {
		var message browserCDPMessage
		if err := c.conn.ReadJSON(&message); err != nil {
			c.fail(err)
			return
		}
		if message.ID != 0 {
			c.mu.Lock()
			response := c.pending[message.ID]
			c.mu.Unlock()
			if response != nil {
				select {
				case response <- message:
				default:
				}
			}
			continue
		}
		c.handleEvent(message)
	}
}

func (c *browserCDP) handleEvent(message browserCDPMessage) {
	switch message.Method {
	case "Fetch.requestPaused":
		var paused struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		if json.Unmarshal(message.Params, &paused) != nil || paused.RequestID == "" {
			c.fail(fmt.Errorf("浏览器导航拦截事件无效"))
			return
		}
		method := "Fetch.continueRequest"
		params := map[string]any{"requestId": paused.RequestID}
		if validateBrowserURL(paused.Request.URL) != nil {
			method = "Fetch.failRequest"
			params["errorReason"] = "BlockedByClient"
		}
		// 读循环只发送有编号的指令，不同步等待其响应，避免导航握手死锁。
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := c.send(ctx, message.SessionID, method, params, nil)
		cancel()
		if err != nil {
			c.fail(err)
		}
	case "Page.frameNavigated":
		var event struct {
			Frame struct {
				ID       string `json:"id"`
				ParentID string `json:"parentId"`
			} `json:"frame"`
		}
		if json.Unmarshal(message.Params, &event) == nil && event.Frame.ParentID == "" {
			c.mu.Lock()
			c.mainFrame = event.Frame.ID
			c.mu.Unlock()
		}
	case "Page.frameStartedLoading", "Page.frameStoppedLoading":
		var event struct {
			FrameID string `json:"frameId"`
		}
		if json.Unmarshal(message.Params, &event) == nil {
			c.mu.Lock()
			if event.FrameID == c.mainFrame {
				c.loading = message.Method == "Page.frameStartedLoading"
			}
			c.mu.Unlock()
		}
	case "Page.domContentEventFired":
		c.mu.Lock()
		c.loading = false
		c.mu.Unlock()
	case "Runtime.consoleAPICalled":
		var event struct {
			Type string `json:"type"`
			Args []struct {
				Value       json.RawMessage `json:"value"`
				Description string          `json:"description"`
				Type        string          `json:"type"`
			} `json:"args"`
		}
		if json.Unmarshal(message.Params, &event) != nil {
			return
		}
		var text strings.Builder
		for i, arg := range event.Args {
			if i >= 20 || text.Len() >= browserMaxConsoleText {
				break
			}
			if i > 0 {
				text.WriteByte(' ')
			}
			part := arg.Description
			if len(arg.Value) != 0 {
				var value string
				if json.Unmarshal(arg.Value, &value) == nil {
					part = value
				} else {
					part = string(arg.Value)
				}
			}
			if part == "" {
				part = arg.Type
			}
			text.WriteString(browserBoundText(part, browserMaxConsoleText-text.Len()))
		}
		c.appendConsole(event.Type, text.String())
	case "Log.entryAdded":
		var event struct {
			Entry struct {
				Level string `json:"level"`
				Text  string `json:"text"`
			} `json:"entry"`
		}
		if json.Unmarshal(message.Params, &event) == nil {
			c.appendConsole(event.Entry.Level, event.Entry.Text)
		}
	case "Runtime.exceptionThrown":
		var event struct {
			Details struct {
				Text      string `json:"text"`
				Exception struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(message.Params, &event) == nil {
			text := event.Details.Exception.Description
			if text == "" {
				text = event.Details.Text
			}
			c.appendConsole("error", text)
		}
	case "Inspector.detached", "Target.detachedFromTarget":
		c.fail(fmt.Errorf("浏览器页面调试会话已断开"))
	}
}

func (c *browserCDP) appendConsole(level, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.console) >= browserMaxConsole {
		copy(c.console, c.console[len(c.console)-browserMaxConsole+1:])
		c.console = c.console[:browserMaxConsole-1]
	}
	c.console = append(c.console, browserAutomationConsole{Level: browserBoundText(level, 24), Text: browserBoundText(text, browserMaxConsoleText)})
}

func (c *browserCDP) consoleSnapshot() []browserAutomationConsole {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]browserAutomationConsole{}, c.console...)
}
