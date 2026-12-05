package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const placeholderContents = "placeholder; run go run ./cmd/build to embed the current platform Agent server\n"

var appVersion = "0.8.5"

type AgentStatus struct {
	Running bool   `json:"running"`
	PID     int    `json:"pid,omitempty"`
	Shared  bool   `json:"shared"`
	Message string `json:"message"`
}

type DesktopInfo struct {
	AppName     string `json:"appName"`
	Version     string `json:"version"`
	Runtime     string `json:"runtime"`
	Frontend    string `json:"frontend"`
	AgentSource string `json:"agentSource"`
}

type App struct {
	ctx                    context.Context
	mu                     sync.Mutex
	serverOp               sync.Mutex
	child                  *managedChild
	shared                 bool
	lastError              string
	dataDir                string
	baseDir                string
	agentDir               string
	logDir                 string
	logFile                string
	debugLogging           bool
	browserAutomation      *browserAutomationManager
	browserWorkspace       browserWorkspaceHost
	browserWorkspaceClosed bool
}

func NewApp() *App { return &App{} }

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.dataDir, a.baseDir = applicationDirs()
	a.agentDir = agentConfigDir()
	a.logDir = filepath.Join(a.dataDir, "logs")
	a.logFile = filepath.Join(a.dataDir, "adm_api_debug.jsonl")
	for _, dir := range []string{a.dataDir, a.agentDir, a.logDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			a.lastError = fmt.Sprintf("创建应用目录失败：%v", err)
			return
		}
	}
}

func (a *App) shutdown(_ context.Context) {
	if err := a.closeBrowserWorkspace(); err != nil {
		fmt.Fprintf(os.Stderr, "关闭内嵌浏览器失败：%v\n", err)
	}
	if err := a.closeBrowserAutomation(); err != nil {
		fmt.Fprintf(os.Stderr, "停止浏览器自动化失败：%v\n", err)
	}
	if err := a.stopOwnedServer(); err != nil {
		fmt.Fprintf(os.Stderr, "停止 Agent server 失败：%v\n", err)
	}
}

func (a *App) GetDesktopInfo() DesktopInfo {
	return DesktopInfo{
		AppName: "ADMX", Version: appVersion,
		Runtime:     fmt.Sprintf("Go %s · Wails WebView", runtime.Version()),
		Frontend:    "Vue 3 + Vite + TypeScript",
		AgentSource: "server/ Go 源码（嵌入当前桌面程序）",
	}
}

func (a *App) GetAgentStatus() AgentStatus {
	a.mu.Lock()
	child, shared, lastError := a.child, a.shared, a.lastError
	a.mu.Unlock()
	if child != nil && child.alive() {
		return AgentStatus{Running: true, PID: child.pid(), Message: "由当前 ADMX Go 宿主管理的本地服务。"}
	}
	if probeAgentHealth(pipeProbeTimeout()) {
		return AgentStatus{Running: true, Shared: true, Message: "检测到同一用户的本地 Agent 服务；此桌面实例不会停止共享服务。"}
	}
	if lastError != "" {
		return AgentStatus{Message: lastError}
	}
	if shared {
		return AgentStatus{Message: "共享 Agent 服务已退出。"}
	}
	return AgentStatus{Message: "本地 Agent server 尚未启动。"}
}

func (a *App) StartAgentServer() (AgentStatus, error) {
	a.serverOp.Lock()
	defer a.serverOp.Unlock()

	a.mu.Lock()
	if a.child != nil && a.child.alive() {
		child := a.child
		a.mu.Unlock()
		return AgentStatus{Running: true, PID: child.pid(), Message: "由当前 ADMX Go 宿主管理的本地服务。"}, nil
	}
	a.mu.Unlock()

	if probeAgentHealth(2 * time.Second) {
		a.mu.Lock()
		a.shared, a.lastError = true, ""
		a.mu.Unlock()
		return AgentStatus{Running: true, Shared: true, Message: "已连接本机已有 Agent 服务；不会接管或终止该进程。"}, nil
	}

	binaryPath, err := a.materializeServer()
	if err != nil {
		a.setStartError(err)
		return AgentStatus{}, err
	}
	child, err := startManagedServer(binaryPath, a.baseDir, a.agentDir, a.logDir, a.logFile)
	if err != nil {
		if probeAgentHealth(2 * time.Second) {
			a.mu.Lock()
			a.shared = true
			a.mu.Unlock()
			return AgentStatus{Running: true, Shared: true, Message: "另一个桌面实例先启动了共享 Agent 服务。"}, nil
		}
		a.setStartError(err)
		return AgentStatus{}, err
	}

	a.mu.Lock()
	a.child, a.shared, a.lastError = child, false, ""
	a.mu.Unlock()
	go a.waitForServer(child)
	if err := waitForAgentHealth(child, 15*time.Second); err != nil {
		_ = child.stop(2 * time.Second)
		a.setStartError(err)
		return AgentStatus{}, err
	}
	wailsruntime.EventsEmit(a.ctx, "agent-server-status", "Agent 服务已就绪")
	return AgentStatus{Running: true, PID: child.pid(), Message: "Agent 服务已启动并通过本地健康检查。"}, nil
}

func (a *App) StopAgentServer() error {
	a.serverOp.Lock()
	defer a.serverOp.Unlock()

	a.mu.Lock()
	child, shared := a.child, a.shared
	a.mu.Unlock()
	if shared {
		return fmt.Errorf("当前连接的是共享 Agent 服务，拒绝停止其他实例启动的进程")
	}
	if child == nil {
		return nil
	}
	if err := child.stop(8 * time.Second); err != nil {
		return err
	}
	a.mu.Lock()
	if a.child == child {
		a.child = nil
	}
	a.mu.Unlock()
	wailsruntime.EventsEmit(a.ctx, "agent-server-status", "Agent 服务已停止")
	return nil
}

func (a *App) stopOwnedServer() error {
	a.serverOp.Lock()
	defer a.serverOp.Unlock()
	a.mu.Lock()
	child := a.child
	a.mu.Unlock()
	if child == nil {
		return nil
	}
	if err := child.stop(8 * time.Second); err != nil {
		return err
	}
	a.mu.Lock()
	if a.child == child {
		a.child = nil
	}
	a.mu.Unlock()
	return nil
}

func (a *App) waitForServer(child *managedChild) {
	<-child.done
	a.mu.Lock()
	if a.child == child {
		a.child = nil
		a.lastError = "由桌面宿主管理的 Agent 服务已退出。"
	}
	a.mu.Unlock()
	if a.ctx != nil {
		wailsruntime.EventsEmit(a.ctx, "agent-server-status", "Agent 服务进程已退出")
	}
}

func (a *App) setStartError(err error) {
	a.mu.Lock()
	a.lastError = err.Error()
	a.mu.Unlock()
}

func (a *App) materializeServer() (string, error) {
	name := "admxAgent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	payload, err := fs.ReadFile(webAssets, "frontend/dist/admxAgent.bin")
	if err != nil {
		return "", fmt.Errorf("内嵌 Agent server 不存在，请先运行 go run ./cmd/build：%w", err)
	}
	if len(payload) == 0 || string(payload) == placeholderContents {
		return "", fmt.Errorf("当前程序未嵌入 Agent server；请通过 go run ./cmd/build 构建")
	}
	path := filepath.Join(a.dataDir, "runtime", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("创建 Agent runtime 目录失败：%w", err)
	}
	if existing, err := os.ReadFile(path); err == nil && string(existing) == string(payload) {
		if err := os.Chmod(path, 0o700); err != nil {
			return "", fmt.Errorf("设置 Agent server 权限失败：%w", err)
		}
		return path, nil
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, payload, 0o700); err != nil {
		return "", fmt.Errorf("释放 Agent server 失败：%w", err)
	}
	if err := os.Chmod(tmp, 0o700); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("设置 Agent server 权限失败：%w", err)
	}
	if runtime.GOOS == "windows" {
		_ = os.Remove(path)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("安装内嵌 Agent server 失败：%w", err)
	}
	return path, nil
}

func applicationDirs() (dataDir, baseDir string) {
	home, _ := os.UserHomeDir()
	return applicationDirsFor(runtime.GOOS, home, os.Getenv("LOCALAPPDATA"), os.Getenv("XDG_DATA_HOME"))
}

func applicationDirsFor(goos, home, localAppData, xdgDataHome string) (dataDir, baseDir string) {
	switch goos {
	case "windows":
		if localAppData == "" {
			localAppData = filepath.Join(home, "AppData", "Local")
		}
		dataDir = filepath.Join(localAppData, "ADMX")
	case "darwin":
		dataDir = filepath.Join(home, "Library", "Application Support", "com.admx.admapp")
	default:
		if xdgDataHome == "" {
			xdgDataHome = filepath.Join(home, ".local", "share")
		}
		dataDir = filepath.Join(xdgDataHome, "com.admx.admapp")
	}
	if goos == "windows" {
		return dataDir, home
	}
	return dataDir, dataDir
}

func singleInstanceLock(app *App) *options.SingleInstanceLock {
	return &options.SingleInstanceLock{
		UniqueId: "com.admx.admapp" + isolatedInstanceSuffix(),
		OnSecondInstanceLaunch: func(_ options.SecondInstanceData) {
			if app.ctx != nil {
				wailsruntime.WindowUnminimise(app.ctx)
				wailsruntime.WindowShow(app.ctx)
			}
		},
	}
}

func main() {
	app := NewApp()
	assets, err := fs.Sub(webAssets, "frontend/dist")
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取 Vue 前端资源失败：%v\n", err)
		os.Exit(1)
	}
	err = wails.Run(&options.App{
		Title: "ADMX", Width: 1440, Height: 800, MinWidth: 1024, MinHeight: 680,
		AssetServer:        &assetserver.Options{Assets: assets},
		BackgroundColour:   options.NewRGB(11, 16, 32),
		Menu:               menu.NewMenuFromItems(menu.AppMenu(), menu.EditMenu()),
		SingleInstanceLock: singleInstanceLock(app),
		OnStartup:          app.startup,
		OnBeforeClose: func(_ context.Context) bool {
			_ = app.closeBrowserWorkspace()
			return false
		},
		OnShutdown: app.shutdown,
		Bind:       []interface{}{app},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ADMX Go WebView 启动失败：%v\n", err)
		os.Exit(1)
	}
}
