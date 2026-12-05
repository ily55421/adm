package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	browserWorkspaceMaxTabs      = 8
	browserWorkspaceMaxTotalTabs = 16
)

// 页面与宿主 UI 是独立 WebView；只有业务 UI 能调用这些固定命令。
type browserWorkspaceRequest struct {
	WorkspaceID string                `json:"workspaceId"`
	Action      string                `json:"action"`
	TabID       string                `json:"tabId,omitempty"`
	URL         string                `json:"url,omitempty"`
	Text        string                `json:"text,omitempty"`
	Direction   string                `json:"direction,omitempty"`
	Zoom        float64               `json:"zoom,omitempty"`
	Visible     bool                  `json:"visible,omitempty"`
	Bounds      browserViewportBounds `json:"bounds,omitempty"`
	Sequence    int64                 `json:"sequence,omitempty"`
}

type browserViewportBounds struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
	Scale  float64 `json:"scale"`
}

type browserWorkspaceTab struct {
	ID           string  `json:"id"`
	URL          string  `json:"url"`
	Title        string  `json:"title"`
	Loading      bool    `json:"loading"`
	CanGoBack    bool    `json:"canGoBack"`
	CanGoForward bool    `json:"canGoForward"`
	Zoom         float64 `json:"zoom"`
	Error        string  `json:"error,omitempty"`
}

type browserWorkspaceState struct {
	Supported   bool                  `json:"supported"`
	WorkspaceID string                `json:"workspaceId"`
	ActiveTabID string                `json:"activeTabId"`
	Tabs        []browserWorkspaceTab `json:"tabs"`
	Message     string                `json:"message,omitempty"`
}

type browserWorkspaceHost interface {
	Execute(context.Context, browserWorkspaceRequest) (browserWorkspaceState, error)
	Automate(context.Context, browserAutomationRequest) (browserAutomationResult, error)
	Close() error
}

func init() {
	registerTauriCommand("browser_workspace", func(a *App, in invokeArgs) (any, error) {
		req, err := parseBrowserWorkspaceRequest(in)
		if err != nil {
			return nil, err
		}
		ctx := a.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		ctx, cancel := context.WithTimeout(ctx, browserOperationTimeout)
		defer cancel()
		if req.Action == "pick_file" {
			if a.ctx == nil {
				return nil, fmt.Errorf("文件选择需要桌面窗口")
			}
			path, err := wailsruntime.OpenFileDialog(a.ctx, wailsruntime.OpenDialogOptions{Title: "在内嵌浏览器中打开文件", Filters: []wailsruntime.FileFilter{{DisplayName: "网页、图片、PDF", Pattern: "*.html;*.htm;*.svg;*.pdf;*.png;*.jpg;*.jpeg;*.webp;*.txt"}, {DisplayName: "所有文件", Pattern: "*.*"}}})
			if err != nil {
				return nil, err
			}
			if path == "" {
				req.Action = "status"
			} else {
				req.Action = "new_tab"
				req.URL = (&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path)}).String()
			}
		}
		host, err := a.getBrowserWorkspace()
		if err != nil {
			return nil, err
		}
		if req.Action == "open_external" {
			state, err := host.Execute(ctx, browserWorkspaceRequest{WorkspaceID: req.WorkspaceID, Action: "status"})
			if err != nil {
				return nil, err
			}
			for _, tab := range state.Tabs {
				if (req.TabID == "" && tab.ID == state.ActiveTabID) || tab.ID == req.TabID {
					// 系统外开只处理网页地址，不允许通过网页跳转执行本地协议。
					if err := validateBrowserURL(tab.URL); err != nil || tab.URL == "about:blank" {
						return nil, fmt.Errorf("当前页面没有可外开的 HTTP(S) 地址")
					}
					if a.ctx == nil {
						return nil, fmt.Errorf("外开网页需要桌面窗口")
					}
					wailsruntime.BrowserOpenURL(a.ctx, tab.URL)
					return state, nil
				}
			}
			return nil, fmt.Errorf("浏览器标签页不存在")
		}
		return host.Execute(ctx, req)
	})
}

func parseBrowserWorkspaceRequest(in invokeArgs) (browserWorkspaceRequest, error) {
	var req browserWorkspaceRequest
	allowed := map[string]bool{"workspaceId": true, "action": true, "tabId": true}
	action := in.str("action")
	switch action {
	case "new_tab", "navigate":
		allowed["url"] = true
	case "zoom":
		allowed["zoom"] = true
	case "find":
		allowed["text"], allowed["direction"] = true, true
	case "layout":
		allowed["visible"], allowed["bounds"], allowed["sequence"] = true, true, true
	}
	for key, raw := range in {
		if !allowed[key] {
			return req, fmt.Errorf("浏览器操作 %s 不接受参数 %s", browserBoundText(action, 32), browserBoundText(key, 64))
		}
		if len(raw) > browserMaxURL*6+2 {
			return req, fmt.Errorf("浏览器参数过长：%s", key)
		}
	}
	encoded, err := json.Marshal(in)
	if err != nil {
		return req, err
	}
	if err = json.Unmarshal(encoded, &req); err != nil {
		return req, fmt.Errorf("浏览器参数类型无效：%w", err)
	}
	if err = req.validate(); err != nil {
		return req, err
	}
	if req.Action == "layout" {
		for _, key := range []string{"visible", "sequence"} {
			if _, ok := in[key]; !ok {
				return req, fmt.Errorf("layout 缺少参数 %s", key)
			}
		}
		if req.Visible {
			if _, ok := in["bounds"]; !ok {
				return req, fmt.Errorf("显示浏览器视图时缺少 bounds")
			}
		}
	}
	return req, nil
}
func (r browserWorkspaceRequest) validate() error {
	if err := (browserAutomationRequest{WorkspaceID: r.WorkspaceID, Action: "status"}).validate(); err != nil {
		return err
	}
	switch r.Action {
	case "status", "new_tab", "activate_tab", "close_tab", "navigate", "back", "forward", "reload", "stop_loading", "zoom", "find", "devtools", "focus", "focus_toolbar", "layout", "close_workspace", "pick_file", "open_external":
	default:
		return fmt.Errorf("不支持的浏览器工作区操作：%s", browserBoundText(r.Action, 32))
	}
	for _, field := range []struct {
		value string
		limit int
	}{{r.TabID, 80}, {r.URL, browserMaxURL}, {r.Text, 512}} {
		if len(field.value) > field.limit || !utf8.ValidString(field.value) || strings.ContainsRune(field.value, 0) {
			return fmt.Errorf("浏览器参数过长或包含无效字符")
		}
	}
	if r.URL != "" {
		if err := validateWorkspaceBrowserURL(r.URL); err != nil {
			return err
		}
	}
	if r.Action == "navigate" && r.URL == "" {
		return fmt.Errorf("请输入网页地址")
	}
	if (r.Action == "activate_tab" || r.Action == "close_tab") && r.TabID == "" {
		return fmt.Errorf("缺少标签页标识")
	}
	if r.Action == "zoom" && (!browserFinite(r.Zoom) || r.Zoom < 0.25 || r.Zoom > 3) {
		return fmt.Errorf("网页缩放须在 25%%–300%% 之间")
	}
	if r.Direction != "" && r.Direction != "next" && r.Direction != "previous" {
		return fmt.Errorf("无效的查找方向")
	}
	if r.Action == "layout" {
		b := r.Bounds
		if !r.Visible && b.Scale == 0 {
			b.Scale = 1
		}
		if r.Sequence < 0 || r.Sequence > 9007199254740991 || !browserFinite(b.X, b.Y, b.Width, b.Height, b.Scale) ||
			b.X < -32768 || b.Y < -32768 || b.X > 32768 || b.Y > 32768 || b.Width < 0 || b.Height < 0 || b.Width > 32768 || b.Height > 32768 || b.Scale < 0.25 || b.Scale > 8 {
			return fmt.Errorf("无效的浏览器视图尺寸或布局序号")
		}
	}
	return nil
}

func validateWorkspaceBrowserURL(raw string) error {
	if raw == "about:blank" {
		return nil
	}
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "file" && (u.Host == "" || u.Host == "localhost") && u.Path != "" && u.User == nil && !strings.ContainsAny(raw, "\r\n\t\x00") && strings.TrimSpace(raw) == raw {
		return nil
	}
	return validateBrowserURL(raw)
}

func browserFinite(values ...float64) bool {
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

func (a *App) getBrowserWorkspace() (browserWorkspaceHost, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.browserWorkspaceClosed {
		return nil, fmt.Errorf("内嵌浏览器宿主已关闭")
	}
	if a.browserWorkspace == nil {
		dataDir := a.dataDir
		if dataDir == "" {
			return nil, fmt.Errorf("桌面宿主尚未初始化")
		}
		var err error
		a.browserWorkspace, err = newBrowserWorkspaceHost(filepath.Join(dataDir, "browser"), func(name string, value any) {
			if name == "browser-workspace-shortcut" {
				encoded, _ := json.Marshal(value)
				a.traceInvoke(name, string(encoded))
			}
			if a.ctx != nil {
				wailsruntime.EventsEmit(a.ctx, name, value)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return a.browserWorkspace, nil
}

func (a *App) closeBrowserWorkspace() error {
	a.mu.Lock()
	a.browserWorkspaceClosed = true
	host := a.browserWorkspace
	a.mu.Unlock()
	if host != nil {
		return host.Close()
	}
	return nil
}

// 自动化入口与浏览器面板共享当前标签页，不再另外启动不可见副本。
func (a *App) automateEmbeddedBrowser(parent context.Context, req browserAutomationRequest) (browserAutomationResult, error) {
	host, err := a.getBrowserWorkspace()
	if err != nil {
		return browserAutomationResult{}, err
	}
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	return host.Automate(ctx, req)
}
