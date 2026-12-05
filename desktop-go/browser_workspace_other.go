//go:build !windows

package main

import (
	"context"
	"fmt"
)

// 其他平台需要相应原生 WebView 的宿主实现；不以截图或 iframe 冒充内嵌网页。
type unsupportedBrowserWorkspace struct{}

func newBrowserWorkspaceHost(_ string, _ func(string, any)) (browserWorkspaceHost, error) {
	return unsupportedBrowserWorkspace{}, nil
}
func (unsupportedBrowserWorkspace) Execute(_ context.Context, r browserWorkspaceRequest) (browserWorkspaceState, error) {
	return browserWorkspaceState{WorkspaceID: r.WorkspaceID, Tabs: []browserWorkspaceTab{}, Message: "当前平台尚未接入原生内嵌浏览器；Windows 版本使用 WebView2。"}, nil
}
func (unsupportedBrowserWorkspace) Automate(context.Context, browserAutomationRequest) (browserAutomationResult, error) {
	return browserAutomationResult{}, fmt.Errorf("当前平台尚未接入原生内嵌浏览器")
}
func (unsupportedBrowserWorkspace) Close() error { return nil }
