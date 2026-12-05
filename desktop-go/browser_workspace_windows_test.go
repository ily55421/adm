//go:build windows

package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestBrowserWorkspaceNativeIntegration(t *testing.T) {
	if os.Getenv("ADMX_EMBEDDED_BROWSER_TEST") != "1" {
		t.Skip("设置 ADMX_EMBEDDED_BROWSER_TEST=1 执行真实 WebView2 内嵌测试")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	h, err := newWindowsBrowserWorkspace(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	_, err = h.request(ctx, func(done func(any, error)) {
		class, _ := windows.UTF16PtrFromString("STATIC")
		title, _ := windows.UTF16PtrFromString("ADMX Embedded Browser Test")
		hwnd, _, err := browserCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)), 0x10CF0000, 100, 100, 1100, 800, 0, 0, 0, 0)
		if hwnd == 0 {
			done(nil, err)
			return
		}
		h.parent = hwnd
		h.ownsParent = true
		done(nil, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/slow" {
			time.Sleep(250 * time.Millisecond)
			fmt.Fprint(w, `<title>慢速页已提交</title><p>慢速页面</p>`)
			return
		}
		if r.URL.Path == "/two" {
			fmt.Fprint(w, `<title>第二页</title><h1>第二页内容</h1><a href="/one">返回首页</a>`)
			return
		}
		if r.URL.Path == "/popup" {
			fmt.Fprint(w, `<title>新窗口页面</title><h1>来自原生新标签</h1><script>document.body.dataset.opener=String(!!opener)</script>`)
			return
		}
		fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><title>内嵌网页测试</title><style>body{font:20px sans-serif;padding:24px}input,button,a{font:inherit;display:block;margin:16px 0}</style><h1>直接交互网页</h1><input id="name" aria-label="页面姓名"><button id="save" onclick="document.querySelector('#result').textContent=document.querySelector('#name').value;console.log('已填写',document.querySelector('#name').value)">保存</button><p id="result">待填写</p><a id="next" href="/two">前往第二页</a><a id="popup" href="/popup" target="_blank">在新标签打开</a><div style="height:1000px"></div><p>页面底部</p>`)
	}))
	defer server.Close()
	command := func(action, ws, tab, raw string) browserWorkspaceState {
		t.Helper()
		result, err := h.Execute(ctx, browserWorkspaceRequest{WorkspaceID: ws, Action: action, TabID: tab, URL: raw})
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return result
	}
	state := command("new_tab", "alpha", "", server.URL+"/one")
	first := state.ActiveTabID
	layout := browserWorkspaceRequest{WorkspaceID: "alpha", Action: "layout", Visible: true, Sequence: 1, Bounds: browserViewportBounds{X: 200, Y: 80, Width: 600, Height: 500, Scale: 1}}
	if _, err = h.Execute(ctx, layout); err != nil {
		t.Fatal(err)
	}
	auto := func(action, tab, selector, text string) browserAutomationResult {
		t.Helper()
		result, err := h.Automate(ctx, browserAutomationRequest{WorkspaceID: "alpha", TabID: tab, Action: action, Selector: selector, Text: text})
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return result
	}
	read := auto("read", first, "", "")
	if !strings.Contains(read.Text, "直接交互网页") {
		t.Fatalf("页面未真实加载：%+v", read)
	}
	var isolated bool
	if err = h.evaluate(ctx, "alpha", first, `typeof window.__TAURI__ === 'undefined' && typeof window.go === 'undefined'`, &isolated); err != nil || !isolated {
		t.Fatalf("网页不应获得应用命令桥：%v %v", isolated, err)
	}
	if _, err = h.Automate(ctx, browserAutomationRequest{WorkspaceID: "alpha", TabID: first, Action: "click", Selector: "#missing"}); err == nil {
		t.Fatal("错误选择器应报告错误")
	}
	auto("fill", first, "#name", "测试引号 \"value\" 与中文")
	auto("click", first, "#save", "")
	read = auto("read", first, "", "")
	if !strings.Contains(read.Text, "测试引号") {
		t.Fatalf("填写未作用于同一网页：%s", read.Text)
	}
	shot := auto("screenshot", first, "", "")
	image, err := base64.StdEncoding.DecodeString(shot.Screenshot)
	if err != nil || len(image) < 100 {
		t.Fatal("原生网页截图无效")
	}
	logs := auto("console", first, "", "")
	if len(logs.Console) == 0 {
		t.Fatal("原生控制台没有采集记录")
	}
	state = command("new_tab", "alpha", "", server.URL+"/two")
	second := state.ActiveTabID
	if len(state.Tabs) != 2 || first == second {
		t.Fatalf("标签未独立创建：%+v", state)
	}
	command("activate_tab", "alpha", first, "")
	var value string
	if err = h.evaluate(ctx, "alpha", first, `document.querySelector('#name').value`, &value); err != nil || value != "测试引号 \"value\" 与中文" {
		t.Fatalf("切换丢失表单：%q %v", value, err)
	}
	auto("click", first, "#next", "")
	waitURL := func(tab, suffix string) {
		t.Helper()
		until := time.Now().Add(8 * time.Second)
		for time.Now().Before(until) {
			s := command("status", "alpha", "", "")
			for _, item := range s.Tabs {
				if item.ID == tab && strings.HasSuffix(item.URL, suffix) && !item.Loading {
					return
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("标签 %s 未到达 %s；实际状态：%+v", tab, suffix, command("status", "alpha", "", ""))
	}
	waitURL(first, "/two")
	command("back", "alpha", first, "")
	waitURL(first, "/one")
	command("forward", "alpha", first, "")
	waitURL(first, "/two")
	command("back", "alpha", first, "")
	waitURL(first, "/one")
	// 原生弹窗回交新 Core，而非只复制 URL 到另一个浏览器。
	var opened bool
	if err = h.evaluate(ctx, "alpha", first, `!!window.open('/popup','_blank')`, &opened); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) {
		state = command("status", "alpha", "", "")
		if len(state.Tabs) == 3 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(state.Tabs) != 3 {
		t.Fatalf("window.open 未接入标签：%+v opened=%v", state, opened)
	}
	popup := state.ActiveTabID
	waitURL(popup, "/popup")
	var opener bool
	if err = h.evaluate(ctx, "alpha", popup, `!!window.opener`, &opener); err != nil || !opener {
		t.Fatalf("新标签未保留 opener：%v %v", opener, err)
	}
	command("close_tab", "alpha", popup, "")
	var ignored any
	if err = h.evaluate(ctx, "alpha", first, `document.cookie='embedded_cookie=alpha; path=/';true`, &ignored); err != nil {
		t.Fatal(err)
	}
	beta := command("new_tab", "beta", "", server.URL+"/one")
	if err = h.waitDocument(ctx, "beta", beta.ActiveTabID); err != nil {
		t.Fatal(err)
	}
	var cookies string
	if err = h.evaluate(ctx, "beta", beta.ActiveTabID, `document.cookie`, &cookies); err != nil || strings.Contains(cookies, "embedded_cookie") {
		t.Fatalf("工作区 Cookie 串入：%q %v", cookies, err)
	}
	layout.Visible = false
	layout.Sequence = 3
	if _, err = h.Execute(ctx, layout); err != nil {
		t.Fatal(err)
	}
	layout.Visible = true
	layout.Sequence = 2
	if _, err = h.Execute(ctx, layout); err != nil {
		t.Fatal(err)
	}
	check, err := h.request(ctx, func(done func(any, error)) { done(h.visible, nil) })
	if err != nil || check.(bool) {
		t.Fatal("迟到布局重新显示了旧页面")
	}
	// 本地 SVG 是实际文件导航，页面仍无应用桥。
	svg := filepath.Join(t.TempDir(), "preview.svg")
	if err = os.WriteFile(svg, []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="400" height="200"><rect width="400" height="200" fill="#3273dc"/><text x="24" y="80" fill="white">ADMX native SVG</text></svg>`), 0o600); err != nil {
		t.Fatal(err)
	}
	fileURL := (&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(svg)}).String()
	local := command("new_tab", "alpha", "", fileURL)
	if err = h.waitDocument(ctx, "alpha", local.ActiveTabID); err != nil {
		t.Fatal(err)
	}
	// 慢导航不能把仍存活的旧文档作为已加载的新页面返回。
	slow, err := h.Automate(ctx, browserAutomationRequest{WorkspaceID: "alpha", TabID: first, Action: "navigate", URL: server.URL + "/slow"})
	if err != nil || slow.Title != "慢速页已提交" || !strings.HasSuffix(slow.URL, "/slow") {
		t.Fatalf("导航提前返回旧文档：%+v %v", slow, err)
	}
	allowed, outside := t.TempDir(), t.TempDir()
	private := filepath.Join(outside, "private.html")
	privateImage := filepath.Join(outside, "outside.svg")
	if err = os.WriteFile(private, []byte("<p>outside-file-must-not-render</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(privateImage, []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><rect width="100" height="100" fill="red"/></svg>`), 0o600); err != nil {
		t.Fatal(err)
	}
	toFile := func(path string) string {
		return (&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path)}).String()
	}
	page := filepath.Join(allowed, "index.html")
	if err = os.WriteFile(page, []byte(`<title>本地目录边界</title><iframe src="`+toFile(private)+`"></iframe><img id="outside" src="`+toFile(privateImage)+`">`), 0o600); err != nil {
		t.Fatal(err)
	}
	bounded := command("new_tab", "alpha", "", toFile(page))
	if err = h.waitDocument(ctx, "alpha", bounded.ActiveTabID); err != nil {
		t.Fatal(err)
	}
	tree, err := h.cdp(ctx, "alpha", bounded.ActiveTabID, "Page.getFrameTree", map[string]any{})
	if err != nil || strings.Contains(string(tree), "/private.html") {
		t.Fatalf("子框架越过目录授权：%s %v", tree, err)
	}
	var imageBlocked bool
	if err = h.evaluate(ctx, "alpha", bounded.ActiveTabID, `document.querySelector('#outside').naturalWidth===0`, &imageBlocked); err != nil || !imageBlocked {
		t.Fatalf("图片越过目录授权：%v %v", imageBlocked, err)
	}
	command("close_workspace", "alpha", "", "")
	command("close_workspace", "beta", "", "")
	if len(command("status", "alpha", "", "").Tabs) != 0 {
		t.Fatal("关闭后仍残留标签")
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = h.Execute(ctx, browserWorkspaceRequest{WorkspaceID: "alpha", Action: "status"}); err == nil {
		t.Fatal("关闭后仍接受请求")
	}
}

func TestBrowserWorkspaceDeferOnUIWithFullQueue(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := newWindowsBrowserWorkspace(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	deferred := false
	_, err = h.request(ctx, func(done func(any, error)) {
		for i := 0; i < cap(h.tasks); i++ {
			h.tasks <- func() {}
		}
		h.deferOnUI(func() { deferred = true })
		done(nil, nil)
	})
	if err != nil {
		t.Fatalf("满队列阻塞原生回调：%v", err)
	}
	value, err := h.request(ctx, func(done func(any, error)) { done(deferred, nil) })
	if err != nil || !value.(bool) {
		t.Fatalf("原生回调未在消息循环执行：%v %v", value, err)
	}
}
