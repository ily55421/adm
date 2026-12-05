//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

type windowsBrowserWorkspace struct {
	root      string
	emit      func(string, any)
	tasks     chan func()
	done      chan struct{}
	threadID  uint32
	closed    atomic.Bool
	closeOnce sync.Once
	// 以下字段仅由专用 STA 线程读写。
	parent          uintptr
	ownsParent      bool
	stopping        bool
	deferred        []func()
	workspaces      map[string]*browserNativeWorkspace
	nextID          uint64
	activeWorkspace string
	visible         bool
	bounds          browserViewportBounds
	sequence        int64
}

type browserNativeWorkspace struct {
	host         *windowsBrowserWorkspace
	id           string
	environment  *browserNativeCOM
	initializing bool
	pending      []func(error)
	tabs         []*browserNativeTab
	active       string
	closed       bool
	localRoots   []string
}

type browserNativeTab struct {
	workspace        *browserNativeWorkspace
	state            browserWorkspaceTab
	hwnd             uintptr
	controller, core *browserNativeCOM
	events           []browserNativeEvent
	receivers        []*browserNativeCOM
	console          []browserAutomationConsole
	navigationID     uint64
	closed           bool
}

type browserNativeReply struct {
	value any
	err   error
}

func newBrowserWorkspaceHost(root string, emit func(string, any)) (browserWorkspaceHost, error) {
	return newWindowsBrowserWorkspace(root, emit)
}
func newWindowsBrowserWorkspace(root string, emit func(string, any)) (*windowsBrowserWorkspace, error) {
	h := &windowsBrowserWorkspace{root: root, emit: emit, tasks: make(chan func(), 128), done: make(chan struct{}), workspaces: map[string]*browserNativeWorkspace{}, sequence: -1}
	ready := make(chan error, 1)
	go h.loop(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return h, nil
}

func (h *windowsBrowserWorkspace) loop(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(h.done)
	hr, _, _ := browserCoInit.Call(0, 2)
	if int32(hr) < 0 {
		ready <- fmt.Errorf("初始化浏览器 STA 失败：0x%08X", uint32(hr))
		return
	}
	defer browserCoUninit.Call()
	h.threadID = windows.GetCurrentThreadId()
	var message browserWinMessage
	browserPeekMessage.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0, 0)
	ready <- nil
	for !h.stopping {
		result, _, _ := browserGetMessage.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
		if int32(result) <= 0 {
			break
		}
		if message.Message == browserTaskMessage {
			for len(h.deferred) > 0 && !h.stopping {
				fn := h.deferred[0]
				h.deferred[0] = nil
				h.deferred = h.deferred[1:]
				fn()
			}
			for len(h.tasks) > 0 && !h.stopping {
				(<-h.tasks)()
				for len(h.deferred) > 0 && !h.stopping {
					fn := h.deferred[0]
					h.deferred[0] = nil
					h.deferred = h.deferred[1:]
					fn()
				}
			}
		} else {
			browserTranslateMessage.Call(uintptr(unsafe.Pointer(&message)))
			browserDispatchMessage.Call(uintptr(unsafe.Pointer(&message)))
		}
	}
	for _, ws := range h.workspaces {
		ws.close()
	}
	if h.ownsParent && h.parent != 0 {
		browserDestroyWindow.Call(h.parent)
	}
}

// 原生回调已在消费者线程上，不能向可能已满的外部请求队列阻塞发送。
func (h *windowsBrowserWorkspace) deferOnUI(fn func()) {
	if h.stopping {
		return
	}
	h.deferred = append(h.deferred, fn)
	browserPostThreadMessage.Call(uintptr(h.threadID), browserTaskMessage, 0, 0)
}

func (h *windowsBrowserWorkspace) post(ctx context.Context, fn func()) error {
	if h.closed.Load() {
		return fmt.Errorf("内嵌浏览器宿主已关闭")
	}
	select {
	case <-h.done:
		return fmt.Errorf("内嵌浏览器线程已退出")
	case <-ctx.Done():
		return ctx.Err()
	case h.tasks <- fn:
	}
	ok, _, err := browserPostThreadMessage.Call(uintptr(h.threadID), browserTaskMessage, 0, 0)
	if ok == 0 {
		return fmt.Errorf("投递浏览器任务失败：%v", err)
	}
	return nil
}

func (h *windowsBrowserWorkspace) request(ctx context.Context, fn func(func(any, error))) (any, error) {
	reply := make(chan browserNativeReply, 1)
	err := h.post(ctx, func() {
		if err := ctx.Err(); err != nil {
			reply <- browserNativeReply{err: err}
			return
		}
		fn(func(value any, err error) { reply <- browserNativeReply{value, err} })
	})
	if err != nil {
		return nil, err
	}
	select {
	case <-h.done:
		return nil, fmt.Errorf("内嵌浏览器线程已退出")
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-reply:
		return result.value, result.err
	}
}

func (h *windowsBrowserWorkspace) Close() error {
	h.closeOnce.Do(func() {
		h.closed.Store(true)
		select {
		case <-h.done:
			return
		case h.tasks <- func() { h.stopping = true }:
			browserPostThreadMessage.Call(uintptr(h.threadID), browserTaskMessage, 0, 0)
		case <-time.After(5 * time.Second):
		}
	})
	select {
	case <-h.done:
		return nil
	case <-time.After(5 * time.Second):
		return fmt.Errorf("等待内嵌浏览器关闭超时")
	}
}

func (h *windowsBrowserWorkspace) state(id string) browserWorkspaceState {
	result := browserWorkspaceState{Supported: true, WorkspaceID: id, Tabs: []browserWorkspaceTab{}}
	if ws := h.workspaces[id]; ws != nil && !ws.closed {
		result.ActiveTabID = ws.active
		for _, tab := range ws.tabs {
			if !tab.closed {
				result.Tabs = append(result.Tabs, tab.state)
			}
		}
	}
	return result
}
func (h *windowsBrowserWorkspace) publish(ws *browserNativeWorkspace) {
	if !ws.closed && h.emit != nil {
		h.emit("browser-workspace-state", h.state(ws.id))
	}
}

func (h *windowsBrowserWorkspace) Execute(ctx context.Context, req browserWorkspaceRequest) (browserWorkspaceState, error) {
	if err := req.validate(); err != nil {
		return browserWorkspaceState{}, err
	}
	value, err := h.request(ctx, func(done func(any, error)) { h.execute(ctx, req, done) })
	if err != nil {
		return browserWorkspaceState{}, err
	}
	return value.(browserWorkspaceState), nil
}

func (h *windowsBrowserWorkspace) execute(ctx context.Context, req browserWorkspaceRequest, done func(any, error)) {
	finish := func(err error) { done(h.state(req.WorkspaceID), err) }
	if req.Action == "status" {
		finish(nil)
		return
	}
	if req.Action == "layout" {
		// 跨工作区/收起的迟到布局不能重新显示旧网页。
		if req.Sequence > h.sequence {
			h.sequence = req.Sequence
			h.activeWorkspace = req.WorkspaceID
			h.visible = req.Visible
			h.bounds = req.Bounds
			h.layout()
		}
		finish(nil)
		return
	}
	if req.Action == "focus_toolbar" {
		// 前端先选好工具栏元素，再让 Wails 主线程恢复主 Controller 的焦点。
		if h.parent != 0 && h.activeWorkspace == req.WorkspaceID {
			browserPostWindowMessage.Call(h.parent, 0x0007, 0, 0)
		}
		finish(nil)
		return
	}
	ws := h.workspaces[req.WorkspaceID]
	if req.Action == "close_workspace" {
		if ws != nil {
			ws.close()
			delete(h.workspaces, req.WorkspaceID)
		}
		finish(nil)
		return
	}
	if ws == nil {
		if req.Action != "new_tab" {
			finish(fmt.Errorf("当前工作区尚未打开浏览器标签"))
			return
		}
		if len(h.workspaces) >= browserMaxSessions {
			finish(fmt.Errorf("最多同时打开 %d 个浏览器工作区，请先结束其它工作区", browserMaxSessions))
			return
		}
		ws = &browserNativeWorkspace{host: h, id: req.WorkspaceID}
		h.workspaces[ws.id] = ws
	}
	if req.Action == "new_tab" {
		raw := req.URL
		if raw == "" {
			raw = "about:blank"
		}
		h.newTab(ctx, ws, raw, true, func(_ *browserNativeTab, err error) { finish(err) })
		return
	}
	tab := ws.tab(req.TabID)
	if tab == nil || tab.core == nil {
		finish(fmt.Errorf("浏览器标签页不存在或仍在初始化"))
		return
	}
	var err error
	switch req.Action {
	case "activate_tab":
		ws.active = tab.state.ID
		h.layout()
	case "close_tab":
		ws.remove(tab)
	case "navigate":
		if err = ws.authorizeFile(req.URL); err == nil {
			tab.state.Error = ""
			tab.state.Loading = true
			err = tab.core.navigate(req.URL)
		}
	case "back":
		if tab.core.boolean(38) {
			tab.state.Loading = true
			tab.state.Error = ""
			err = tab.core.call(40)
		}
	case "forward":
		if tab.core.boolean(39) {
			tab.state.Loading = true
			tab.state.Error = ""
			err = tab.core.call(41)
		}
	case "reload":
		tab.state.Error = ""
		tab.state.Loading = true
		err = tab.core.call(31)
	case "stop_loading":
		err = tab.core.call(43)
		tab.state.Loading = false
	case "zoom":
		err = tab.controller.call(8, uintptr(math.Float64bits(req.Zoom)))
		if err == nil {
			tab.state.Zoom = req.Zoom
		}
	case "devtools":
		err = tab.core.call(51)
	case "focus":
		err = tab.controller.call(12, 0)
	case "find":
		payload, _ := json.Marshal(req.Text)
		back := "false"
		if req.Direction == "previous" {
			back = "true"
		}
		script := `(()=>{const text=` + string(payload) + `;if(!text){getSelection()?.removeAllRanges();return {found:false};}return {found:window.find(text,false,` + back + `,true,false,false,false)};})()`
		tab.cdp(ctx, "Runtime.evaluate", map[string]any{"expression": script, "returnByValue": true}, func(_ json.RawMessage, err error) { finish(err) })
		return
	default:
		err = fmt.Errorf("不支持的浏览器操作：%s", req.Action)
	}
	if err != nil && (req.Action == "navigate" || req.Action == "back" || req.Action == "forward" || req.Action == "reload") {
		tab.state.Loading = false
	}
	h.publish(ws)
	finish(err)
}

func (ws *browserNativeWorkspace) tab(id string) *browserNativeTab {
	if id == "" {
		id = ws.active
	}
	for _, t := range ws.tabs {
		if !t.closed && t.state.ID == id {
			return t
		}
	}
	return nil
}
func (ws *browserNativeWorkspace) authorizeFile(raw string) error {
	u, _ := url.Parse(raw)
	if u == nil || u.Scheme != "file" {
		return nil
	}
	path := filepath.FromSlash(strings.TrimPrefix(u.Path, "/"))
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("无法打开本地文件：%w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("浏览器只能打开普通文件")
	}
	root := filepath.Dir(resolved)
	for _, allowed := range ws.localRoots {
		if strings.EqualFold(root, allowed) {
			return nil
		}
	}
	ws.localRoots = append(ws.localRoots, root)
	return nil
}
func (ws *browserNativeWorkspace) accepts(raw string) bool {
	if strings.HasPrefix(raw, "about:blank") || strings.HasPrefix(raw, "blob:") {
		return true
	}
	if validateWorkspaceBrowserURL(raw) != nil {
		return false
	}
	u, _ := url.Parse(raw)
	if u.Scheme != "file" {
		return true
	}
	path := filepath.FromSlash(strings.TrimPrefix(u.Path, "/"))
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	for _, root := range ws.localRoots {
		relative, err := filepath.Rel(root, resolved)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

type browserEnvironmentCreated struct{ workspace *browserNativeWorkspace }

func (handler *browserEnvironmentCreated) EnvironmentCompleted(code webviewloader.HRESULT, environment *webviewloader.ICoreWebView2Environment) webviewloader.HRESULT {
	ws := handler.workspace
	var err error
	if code < 0 || environment == nil {
		err = fmt.Errorf("创建 WebView2 环境失败：0x%08X", uint32(code))
	} else if ws.closed {
		err = fmt.Errorf("浏览器工作区已关闭")
	} else {
		ws.environment = (*browserNativeCOM)(unsafe.Pointer(environment))
		ws.environment.addRef()
	}
	ws.initializing = false
	pending := ws.pending
	ws.pending = nil
	for _, fn := range pending {
		fn(err)
	}
	return 0
}
func (ws *browserNativeWorkspace) withEnvironment(done func(error)) {
	if ws.environment != nil {
		done(nil)
		return
	}
	ws.pending = append(ws.pending, done)
	if ws.initializing {
		return
	}
	ws.initializing = true
	digest := sha256.Sum256([]byte(ws.id))
	profile := filepath.Join(ws.host.root, fmt.Sprintf("%x", digest[:16]))
	if err := os.MkdirAll(profile, 0o700); err != nil {
		ws.environmentFailed(err)
		return
	}
	err := webviewloader.CreateCoreWebView2EnvironmentWithOptions(&browserEnvironmentCreated{ws}, webviewloader.WithUserDataFolder(profile), webviewloader.WithLanguage("zh-CN"))
	if err != nil {
		ws.environmentFailed(err)
	}
}
func (ws *browserNativeWorkspace) environmentFailed(err error) {
	ws.initializing = false
	pending := ws.pending
	ws.pending = nil
	for _, fn := range pending {
		fn(err)
	}
}

func (h *windowsBrowserWorkspace) newTab(ctx context.Context, ws *browserNativeWorkspace, raw string, navigate bool, done func(*browserNativeTab, error)) {
	total := 0
	for _, w := range h.workspaces {
		total += len(w.tabs)
	}
	if len(ws.tabs) >= browserWorkspaceMaxTabs || total >= browserWorkspaceMaxTotalTabs {
		done(nil, fmt.Errorf("标签页数量已达上限（每工作区 %d，总计 %d）", browserWorkspaceMaxTabs, browserWorkspaceMaxTotalTabs))
		return
	}
	if h.parent == 0 {
		h.parent = browserFindParent()
	}
	if h.parent == 0 {
		done(nil, fmt.Errorf("未找到 ADMX 桌面窗口"))
		return
	}
	if err := ws.authorizeFile(raw); err != nil {
		done(nil, err)
		return
	}
	hwnd, err := browserCreateChild(h.parent)
	if err != nil {
		done(nil, err)
		return
	}
	h.nextID++
	t := &browserNativeTab{workspace: ws, hwnd: hwnd, state: browserWorkspaceTab{ID: fmt.Sprintf("tab-%d", h.nextID), URL: raw, Title: "新标签页", Zoom: 1, Loading: true}}
	ws.tabs = append(ws.tabs, t)
	ws.active = t.state.ID
	fail := func(err error) { ws.remove(t); done(nil, err) }
	ws.withEnvironment(func(err error) {
		if err != nil {
			fail(err)
			return
		}
		if ctx.Err() != nil || ws.closed {
			fail(fmt.Errorf("浏览器初始化已取消"))
			return
		}
		callback := newBrowserNativeCallback(func(code uintptr, ptr unsafe.Pointer) {
			controller := (*browserNativeCOM)(ptr)
			if int32(code) < 0 || controller == nil {
				fail(fmt.Errorf("创建网页视图失败：0x%08X", uint32(code)))
				return
			}
			controller.addRef()
			if ctx.Err() != nil || ws.closed || t.closed {
				_ = controller.call(24)
				controller.release()
				fail(fmt.Errorf("浏览器初始化已取消"))
				return
			}
			t.controller = controller
			t.core, err = controller.object(25)
			if err == nil {
				err = t.setup()
			}
			if err == nil && navigate {
				err = t.core.navigate(raw)
			}
			if err != nil {
				fail(err)
				return
			}
			h.layout()
			h.publish(ws)
			done(t, nil)
		})
		err = ws.environment.call(3, hwnd, uintptr(unsafe.Pointer(callback)))
		callback.release()
		if err != nil {
			fail(err)
		}
	})
}

func (t *browserNativeTab) refresh() {
	if t.closed || t.core == nil {
		return
	}
	if raw, err := t.core.text(4, browserMaxURL); err == nil && raw != "" {
		t.state.URL = raw
	}
	if title, err := t.core.text(48, 512); err == nil && title != "" {
		t.state.Title = title
	}
	t.state.CanGoBack = t.core.boolean(38)
	t.state.CanGoForward = t.core.boolean(39)
	var zoom float64
	if t.controller.call(7, uintptr(unsafe.Pointer(&zoom))) == nil {
		t.state.Zoom = zoom
	}
	t.workspace.host.layout()
	t.workspace.host.publish(t.workspace)
}
func (t *browserNativeTab) setup() error {
	settings, err := t.core.object(3)
	if err != nil {
		return err
	}
	// 外部网页不能发消息给 ADMX，也没有任何宿主对象或主界面预加载脚本。
	err = settings.call(6, 0)
	if err == nil {
		err = settings.call(16, 0)
	}
	settings.release()
	if err != nil {
		return err
	}
	fileFilter, _ := windows.UTF16PtrFromString("file://*")
	if err = t.core.call(57, uintptr(unsafe.Pointer(fileFilter)), 0); err != nil {
		return err
	}
	bindings := []struct {
		source *browserNativeCOM
		index  int
		fn     func(*browserNativeCOM)
	}{
		{t.core, 7, func(args *browserNativeCOM) {
			raw, _ := args.text(3, browserMaxURL)
			if !t.workspace.accepts(raw) {
				_ = args.call(8, 1)
				t.state.Error = "已阻止不支持的网页协议或未打开的本地目录"
				t.state.Loading = false
			} else {
				_ = args.call(9, uintptr(unsafe.Pointer(&t.navigationID)))
				t.state.Loading = true
				t.state.Error = ""
			}
			t.refresh()
		}},
		{t.core, 15, func(args *browserNativeCOM) {
			var id uint64
			_ = args.call(5, uintptr(unsafe.Pointer(&id)))
			if id == t.navigationID {
				t.state.Loading = false
				if !args.boolean(3) {
					var code int32
					_ = args.call(4, uintptr(unsafe.Pointer(&code)))
					if code != 14 {
						t.state.Error = fmt.Sprintf("网页加载失败（状态 %d），可刷新或输入新地址", code)
					}
				}
			}
			t.refresh()
		}},
		{t.core, 17, func(args *browserNativeCOM) {
			raw, _ := args.text(3, browserMaxURL)
			if raw != "about:srcdoc" && !t.workspace.accepts(raw) {
				_ = args.call(8, 1)
			}
		}},
		{t.core, 55, t.resourceRequested},
		{t.core, 11, func(_ *browserNativeCOM) { t.refresh() }},
		{t.core, 13, func(_ *browserNativeCOM) { t.refresh() }},
		{t.core, 46, func(_ *browserNativeCOM) { t.refresh() }},
		{t.controller, 9, func(_ *browserNativeCOM) { t.refresh() }},
		{t.core, 44, t.newWindow},
		{t.core, 59, func(_ *browserNativeCOM) {
			t.workspace.host.deferOnUI(func() { t.workspace.remove(t) })
		}},
		{t.controller, 19, t.accelerator},
		{t.core, 25, func(_ *browserNativeCOM) {
			t.state.Loading = false
			t.state.Error = "网页进程异常，可关闭标签后重新打开"
			t.workspace.host.publish(t.workspace)
		}},
	}
	for _, b := range bindings {
		if err := t.on(b.source, b.index, b.fn); err != nil {
			return err
		}
	}
	// 控制台走浏览器原生 CDP 事件，不向网页注入通往宿主的桥。
	name, _ := windows.UTF16PtrFromString("Runtime.consoleAPICalled")
	receiver, err := t.core.object(42, uintptr(unsafe.Pointer(name)))
	if err != nil {
		return err
	}
	t.receivers = append(t.receivers, receiver)
	if err = t.on(receiver, 3, func(args *browserNativeCOM) {
		text, _ := args.text(3, browserMaxWireMessage)
		var event struct {
			Type string `json:"type"`
			Args []struct {
				Value       any    `json:"value"`
				Description string `json:"description"`
			} `json:"args"`
		}
		if json.Unmarshal([]byte(text), &event) != nil {
			return
		}
		parts := []string{}
		for _, arg := range event.Args {
			if arg.Value != nil {
				parts = append(parts, fmt.Sprint(arg.Value))
			} else {
				parts = append(parts, arg.Description)
			}
		}
		t.console = append(t.console, browserAutomationConsole{Level: browserBoundText(event.Type, 32), Text: browserBoundText(strings.Join(parts, " "), browserMaxConsoleText)})
		if len(t.console) > browserMaxConsole {
			t.console = append([]browserAutomationConsole(nil), t.console[len(t.console)-browserMaxConsole:]...)
		}
	}); err != nil {
		return err
	}
	t.cdp(context.Background(), "Runtime.enable", map[string]any{}, func(_ json.RawMessage, _ error) {})
	return nil
}

func (t *browserNativeTab) newWindow(args *browserNativeCOM) {
	raw, _ := args.text(3, browserMaxURL)
	_ = args.call(6, 1)
	if !t.workspace.accepts(raw) {
		t.state.Error = "无法在新标签打开该地址"
		t.workspace.host.publish(t.workspace)
		return
	}
	deferral, err := args.object(9)
	if err != nil {
		return
	}
	args.addRef()
	// 交还同一个 Environment 的新 Core，保留 opener、POST 和登录弹窗语义。
	t.workspace.host.newTab(context.Background(), t.workspace, raw, false, func(tab *browserNativeTab, err error) {
		if err == nil {
			_ = args.call(4, uintptr(unsafe.Pointer(tab.core)))
		} else if !t.closed {
			t.state.Error = browserBoundText(err.Error(), 300)
			t.workspace.host.publish(t.workspace)
		}
		_ = deferral.call(3)
		deferral.release()
		args.release()
	})
}

func (t *browserNativeTab) accelerator(args *browserNativeCOM) {
	var kind, key uint32
	_ = args.call(3, uintptr(unsafe.Pointer(&kind)))
	_ = args.call(4, uintptr(unsafe.Pointer(&key)))
	if kind != 0 && kind != 2 {
		return
	}
	action := ""
	shortcut := ""
	ctrl, alt := browserKeyDown(0x11), browserKeyDown(0x12)
	if ctrl {
		switch key {
		case 'L':
			shortcut = "address"
		case 'F':
			shortcut = "find"
		case 'T':
			shortcut = "new_tab"
		case 'W':
			shortcut = "close_tab"
		case 'R':
			action = "reload"
		}
	}
	if key == 0x74 {
		action = "reload"
	}
	if key == 0x7B {
		action = "devtools"
	}
	if alt && key == 0x25 {
		action = "back"
	}
	if alt && key == 0x27 {
		action = "forward"
	}
	if shortcut == "" && action == "" {
		return
	}
	_ = args.call(8, 1)
	h := t.workspace.host
	h.deferOnUI(func() {
		if t.closed || h.closed.Load() {
			return
		}
		if shortcut != "" && h.emit != nil {
			h.emit("browser-workspace-shortcut", map[string]string{"workspaceId": t.workspace.id, "action": shortcut})
		}
		if action != "" {
			h.execute(context.Background(), browserWorkspaceRequest{WorkspaceID: t.workspace.id, TabID: t.state.ID, Action: action}, func(any, error) {})
		}
	})
}

func (h *windowsBrowserWorkspace) layout() {
	var client browserWinRect
	if h.parent != 0 {
		browserGetClientRect.Call(h.parent, uintptr(unsafe.Pointer(&client)))
	}
	for _, ws := range h.workspaces {
		for _, t := range ws.tabs {
			if t.controller == nil || t.closed {
				continue
			}
			b := h.bounds
			scale := b.Scale
			x, y := int32(math.Round(b.X*scale)), int32(math.Round(b.Y*scale))
			width, height := int32(math.Round(b.Width*scale)), int32(math.Round(b.Height*scale))
			x = max(0, x)
			y = max(0, y)
			width = max(0, min(width, client.Right-x))
			height = max(0, min(height, client.Bottom-y))
			visible := h.visible && ws.id == h.activeWorkspace && t.state.ID == ws.active && width > 0 && height > 0 && t.state.URL != "about:blank"
			if visible {
				browserSetWindowPos.Call(t.hwnd, 0, uintptr(x), uintptr(y), uintptr(width), uintptr(height), 0x0010|0x0040)
				rect := browserWinRect{Right: width, Bottom: height}
				_ = t.controller.call(6, uintptr(unsafe.Pointer(&rect)))
				_ = t.controller.call(23)
				_ = t.controller.call(4, 1)
			} else {
				_ = t.controller.call(4, 0)
				browserShowWindow.Call(t.hwnd, 0)
			}
		}
	}
}
func (ws *browserNativeWorkspace) remove(t *browserNativeTab) {
	t.close()
	for i, item := range ws.tabs {
		if item == t {
			ws.tabs = append(ws.tabs[:i], ws.tabs[i+1:]...)
			if ws.active == t.state.ID {
				ws.active = ""
				if len(ws.tabs) > 0 {
					ws.active = ws.tabs[min(i, len(ws.tabs)-1)].state.ID
				}
			}
			break
		}
	}
	if len(ws.tabs) == 0 {
		ws.close()
		if ws.host.workspaces[ws.id] == ws {
			delete(ws.host.workspaces, ws.id)
		}
		ws.host.layout()
		if ws.host.emit != nil {
			ws.host.emit("browser-workspace-state", ws.host.state(ws.id))
		}
		return
	}
	ws.host.layout()
	ws.host.publish(ws)
}
func (t *browserNativeTab) close() {
	if t.closed {
		return
	}
	t.closed = true
	for i := len(t.events) - 1; i >= 0; i-- {
		event := t.events[i]
		_ = event.source.call(event.remove, uintptr(event.token))
	}
	t.events = nil
	for _, receiver := range t.receivers {
		receiver.release()
	}
	t.receivers = nil
	if t.controller != nil {
		_ = t.controller.call(24)
	}
	t.core.release()
	t.core = nil
	t.controller.release()
	t.controller = nil
	if t.hwnd != 0 {
		browserDestroyWindow.Call(t.hwnd)
		t.hwnd = 0
	}
}
func (ws *browserNativeWorkspace) close() {
	if ws.closed {
		return
	}
	ws.closed = true
	for _, t := range ws.tabs {
		t.close()
	}
	ws.tabs = nil
	ws.active = ""
	ws.environment.release()
	ws.environment = nil
}

func (t *browserNativeTab) resourceRequested(args *browserNativeCOM) {
	request, err := args.object(3)
	if err != nil {
		return
	}
	raw, err := request.text(3, browserMaxURL)
	request.release()
	if err != nil || t.workspace.accepts(raw) {
		return
	}
	reason, _ := windows.UTF16PtrFromString("Forbidden")
	headers, _ := windows.UTF16PtrFromString("Content-Type: text/plain\r\nContent-Length: 0\r\n")
	response, err := t.workspace.environment.object(4, 0, 403, uintptr(unsafe.Pointer(reason)), uintptr(unsafe.Pointer(headers)))
	if err == nil {
		_ = args.call(5, uintptr(unsafe.Pointer(response)))
		response.release()
	}
}
