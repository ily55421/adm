package main

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestBrowserWorkspaceRequestValidation(t *testing.T) {
	base := map[string]any{"workspaceId": "workspace-1", "action": "status"}
	cases := []map[string]any{
		{"action": "evaluate"},
		{"workspaceId": "../escape"},
		{"tabId": 123},
		{"action": "navigate", "url": "javascript:alert(1)"},
		{"action": "navigate", "url": "https://name:secret@example.com"},
		{"action": "navigate", "url": "file://remote/share/page.html"},
		{"action": "status", "url": "https://example.com"},
		{"action": "zoom", "zoom": "1.5"},
		{"action": "zoom", "zoom": 0},
		{"action": "find", "text": strings.Repeat("x", 513)},
		{"action": "find", "direction": "sideways"},
		{"action": "layout", "visible": true, "bounds": map[string]any{"x": 0, "y": 0, "width": 100, "height": 100, "scale": 0}, "sequence": 1},
		{"action": "layout", "visible": "false", "bounds": map[string]any{"scale": 1}, "sequence": 2},
		{"action": "layout", "visible": false, "bounds": map[string]any{"scale": 1}, "sequence": -1},
		{"action": "layout", "visible": false, "bounds": map[string]any{"scale": 1}},
		{"action": "close_tab"},
		{"executable": "outside.exe"},
	}
	for i, extra := range cases {
		values := map[string]any{}
		for k, v := range base {
			values[k] = v
		}
		for k, v := range extra {
			values[k] = v
		}
		if _, err := parseBrowserWorkspaceRequest(browserTestArgs(t, values)); err == nil {
			t.Errorf("case %d 应拒绝：%v", i, extra)
		}
	}
	valid := []map[string]any{
		{"workspaceId": "ws", "action": "new_tab"},
		{"workspaceId": "ws", "action": "focus_toolbar"},
		{"workspaceId": "ws", "action": "navigate", "url": "http://localhost:3000/app.svg"},
		{"workspaceId": "ws", "action": "navigate", "url": "file:///D:/preview/app.svg"},
		{"workspaceId": "ws", "action": "zoom", "zoom": 1.25},
		{"workspaceId": "ws", "action": "find", "text": "a\"b", "direction": "previous"},
		{"workspaceId": "ws", "action": "layout", "visible": false, "bounds": map[string]any{"scale": 1}, "sequence": 123},
	}
	for _, values := range valid {
		if _, err := parseBrowserWorkspaceRequest(browserTestArgs(t, values)); err != nil {
			t.Errorf("应接受 %v：%v", values, err)
		}
	}
	if (browserWorkspaceRequest{WorkspaceID: "ws", Action: "layout", Bounds: browserViewportBounds{Scale: math.NaN()}}).validate() == nil {
		t.Fatal("内部调用不得绕过非有限数校验")
	}
}

func TestBrowserWorkspaceStateProtocol(t *testing.T) {
	value := browserWorkspaceState{Supported: true, WorkspaceID: "ws", Tabs: []browserWorkspaceTab{}}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"tabs":[]`) || !strings.Contains(string(data), `"activeTabId":""`) {
		t.Fatalf("空状态协议无效：%s", data)
	}
	request, err := parseBrowserAutomationRequest(browserTestArgs(t, map[string]any{"workspaceId": "ws", "action": "read", "tabId": "tab-2"}))
	if err != nil || request.TabID != "tab-2" {
		t.Fatalf("自动化不能定位同一标签：%+v %v", request, err)
	}
}
