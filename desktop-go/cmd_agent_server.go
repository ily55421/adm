package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// desktopBridge 保存跨命令的桌面会话状态：当前客户端标识、工作区与 SSE 订阅。
type desktopBridge struct {
	mu        sync.Mutex
	clientID  string
	workspace string
	cancelSub context.CancelFunc
}

var bridge = &desktopBridge{}

func platformOS() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

func platformArch() string { return runtime.GOARCH }

// clientIdentifier 返回本进程使用的客户端标识；前端未提供时生成并复用。
func (b *desktopBridge) clientIdentifier(hint string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if hint != "" {
		b.clientID = hint
		return hint
	}
	if b.clientID == "" {
		b.clientID = fmt.Sprintf("admx-go-%d", time.Now().UnixNano())
	}
	return b.clientID
}

func (b *desktopBridge) currentClientID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.clientID
}

func (b *desktopBridge) currentWorkspace() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.workspace
}

func (b *desktopBridge) setWorkspace(id string) {
	b.mu.Lock()
	b.workspace = id
	b.mu.Unlock()
}

const agentSSEReadyTimeout = 10 * time.Second

type workspaceEventSubscriber func(context.Context, string, string, func([]byte), func()) error

// startSubscription 取消旧订阅，等待新工作区 SSE 收到 HTTP 200 后才返回成功。
func (b *desktopBridge) startSubscription(a *App, workspaceID, clientID string) error {
	return b.startSubscriptionWithSink(a.ctx, workspaceID, clientID, agentSSEReadyTimeout, subscribeWorkspaceEvents, func(name string, payload any) {
		wailsruntime.EventsEmit(a.ctx, name, payload)
	})
}

// startSubscriptionWithSink 复用生产订阅逻辑，允许测试直接验证前端事件契约。
func (b *desktopBridge) startSubscriptionWithSink(parent context.Context, workspaceID, clientID string, readyTimeout time.Duration, subscribe workspaceEventSubscriber, emit func(string, any)) error {
	b.mu.Lock()
	if b.cancelSub != nil {
		b.cancelSub()
		b.cancelSub = nil
	}
	ctx, cancel := context.WithCancel(parent)
	b.cancelSub = cancel
	b.workspace = workspaceID
	if clientID != "" {
		b.clientID = clientID
	}
	b.mu.Unlock()

	ready := make(chan error, 1)
	var readyOnce sync.Once
	notifyReady := func(err error) { readyOnce.Do(func() { ready <- err }) }
	timer := time.NewTimer(readyTimeout)
	defer timer.Stop()
	go func() {
		defer cancel()
		err := subscribe(ctx, workspaceID, clientID, func(payload []byte) {
			if ctx.Err() != nil {
				return
			}
			var event any
			if json.Unmarshal(payload, &event) != nil {
				return
			}
			emit("agent-sse-event", map[string]any{"workspace_id": workspaceID, "data": event})
		}, func() { notifyReady(ctx.Err()) })
		if ctx.Err() != nil {
			notifyReady(ctx.Err())
			return
		}
		if err == nil {
			err = fmt.Errorf("Agent 事件流已关闭")
		}
		notifyReady(err)
		if ctx.Err() == nil {
			emit("agent-sse-error", err.Error())
		}
	}()

	select {
	case err := <-ready:
		return err
	case <-ctx.Done():
		// 读流结束会释放 ctx；优先保留已收到的握手结果或连接错误。
		select {
		case err := <-ready:
			return err
		default:
			return ctx.Err()
		}
	case <-timer.C:
		cancel()
		return fmt.Errorf("等待 Agent 事件流就绪超时: %w", context.DeadlineExceeded)
	}
}

func (b *desktopBridge) stopSubscription() {
	b.mu.Lock()
	cancel := b.cancelSub
	b.cancelSub = nil
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// workspaceSummary 是 workspace 列表里的最小字段。
type workspaceSummary struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	ClientID string `json:"client_id"`
}

// listWorkspaces 读取本地 Agent 服务上的工作区列表。
func listWorkspaces(ctx context.Context) ([]workspaceSummary, error) {
	result, err := agentJSON(ctx, "GET", "/v1/workspaces", nil)
	if err != nil {
		return nil, err
	}
	var items []workspaceSummary
	if err := json.Unmarshal(result, &items); err != nil {
		return nil, fmt.Errorf("解析工作区列表失败: %w", err)
	}
	return items, nil
}

// ensureWorkspace 复用指定路径的工作区，不存在则创建。
func ensureWorkspace(ctx context.Context, path, clientID string) (string, error) {
	items, err := listWorkspaces(ctx)
	if err == nil && len(items) > 0 {
		if path != "" {
			for _, item := range items {
				if strings.EqualFold(filepath.Clean(item.Path), filepath.Clean(path)) {
					return item.ID, nil
				}
			}
		}
		return items[0].ID, nil
	}
	if path == "" {
		return "", fmt.Errorf("没有可用工作区且未设置默认工作目录")
	}
	created, err := agentJSON(ctx, "POST", "/v1/workspaces", map[string]any{
		"path": path, "client_id": clientID,
	})
	if err != nil {
		return "", err
	}
	var workspace workspaceSummary
	if err := json.Unmarshal(created, &workspace); err != nil || workspace.ID == "" {
		return "", fmt.Errorf("创建工作区失败：响应缺少工作区标识")
	}
	return workspace.ID, nil
}

func init() {
	registerTauriCommand("start_agent_server", func(a *App, in invokeArgs) (any, error) {
		status, err := a.StartAgentServer()
		if err != nil {
			return nil, err
		}
		_ = status
		clientID := bridge.clientIdentifier(in.str("clientId"))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		workdir := a.loadDefaultWorkdirPath()
		workspaceID, err := ensureWorkspace(ctx, workdir, clientID)
		if err != nil {
			return nil, err
		}
		bridge.setWorkspace(workspaceID)
		return map[string]any{
			"host":         "admxAgent://local",
			"workspace_id": workspaceID,
			"client_id":    clientID,
		}, nil
	})
	registerTauriCommand("stop_agent_server", func(a *App, _ invokeArgs) (any, error) {
		bridge.stopSubscription()
		if err := a.StopAgentServer(); err != nil {
			return nil, err
		}
		return nil, nil
	})
	registerTauriCommand("get_agent_server_status", func(a *App, _ invokeArgs) (any, error) {
		status := a.GetAgentStatus()
		workspaceID := bridge.currentWorkspace()
		// 复用在跑的共享服务时补齐工作区，避免前端拿到空 workspace_id 后拼出无效 URL。
		if status.Running && workspaceID == "" {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if resolved, err := ensureWorkspace(ctx, a.loadDefaultWorkdirPath(), bridge.currentClientID()); err == nil {
				bridge.setWorkspace(resolved)
				workspaceID = resolved
			}
			cancel()
		}
		return map[string]any{
			"running":      status.Running,
			"shared":       status.Shared,
			"pid":          status.PID,
			"message":      status.Message,
			"host":         "admxAgent://local",
			"server_url":   "admxAgent://local",
			"workspace_id": workspaceID,
			"client_id":    bridge.currentClientID(),
		}, nil
	})
	registerTauriCommand("check_adm_agent", func(a *App, _ invokeArgs) (any, error) {
		status := a.GetAgentStatus()
		path := a.materializedServerPath()
		if path == "" {
			path = embeddedServerName()
		}
		return map[string]any{
			"exists":    true,
			"installed": true,
			"running":   status.Running,
			"version":   appVersion,
			"path":      path,
		}, nil
	})
	registerTauriCommand("get_adm_agent_version", func(a *App, _ invokeArgs) (any, error) {
		return appVersion, nil
	})
}

// embeddedServerName 是内嵌 Agent server 在目标平台上的文件名。
func embeddedServerName() string {
	name := "admxAgent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// materializedServerPath 返回当前宿主可用的 Agent 可执行文件路径（未释放时返回空串）。
func (a *App) materializedServerPath() string {
	name := embeddedServerName()
	a.mu.Lock()
	dir := a.dataDir
	a.mu.Unlock()
	path := filepath.Join(dir, "runtime", name)
	if _, err := os.Stat(path); err == nil {
		return path
	}
	return ""
}

// loadDefaultWorkdirPath 读取 config.json 里的默认工作目录。
func (a *App) loadDefaultWorkdirPath() string {
	settings := a.loadSettingsMap()
	if entries, ok := settings["agent_workdirs"].([]any); ok {
		for _, item := range entries {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if isDefault, _ := entry["is_default"].(bool); isDefault {
				if path, _ := entry["path"].(string); path != "" {
					return path
				}
			}
		}
	}
	if path, _ := settings["agent_workdir"].(string); path != "" {
		return path
	}
	return ""
}

// loadSettingsMap 读取 config.json 为通用映射（失败返回空映射）。
func (a *App) loadSettingsMap() map[string]any {
	a.mu.Lock()
	path := a.configPath()
	a.mu.Unlock()
	settings := map[string]any{}
	payload, err := os.ReadFile(path)
	if err != nil {
		return settings
	}
	_ = json.Unmarshal(payload, &settings)
	return settings
}

// saveSettingsMap 写回 config.json（保留已有字段）。
func (a *App) saveSettingsMap(settings map[string]any) error {
	a.mu.Lock()
	path := a.configPath()
	a.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o600)
}

// workdirEntries 读取并规范化工作目录列表（含旧字段迁移）。
func (a *App) workdirEntries() []map[string]any {
	settings := a.loadSettingsMap()
	entries := []map[string]any{}
	if raw, ok := settings["agent_workdirs"].([]any); ok {
		for _, item := range raw {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			path, _ := entry["path"].(string)
			if path == "" {
				continue
			}
			isDefault, _ := entry["is_default"].(bool)
			entries = append(entries, map[string]any{"path": path, "is_default": isDefault})
		}
	}
	if len(entries) == 0 {
		if path, _ := settings["agent_workdir"].(string); path != "" {
			entries = append(entries, map[string]any{"path": path, "is_default": true})
			_ = a.saveWorkdirEntries(entries)
		}
	}
	return entries
}

// saveWorkdirEntries 写回工作目录列表，并同步旧的单值字段。
func (a *App) saveWorkdirEntries(entries []map[string]any) error {
	settings := a.loadSettingsMap()
	settings["agent_workdirs"] = entries
	defaultPath := ""
	for _, entry := range entries {
		if isDefault, _ := entry["is_default"].(bool); isDefault {
			defaultPath, _ = entry["path"].(string)
			break
		}
	}
	if defaultPath == "" && len(entries) > 0 {
		defaultPath, _ = entries[0]["path"].(string)
	}
	if defaultPath != "" {
		settings["agent_workdir"] = defaultPath
	}
	return a.saveSettingsMap(settings)
}

func init() {
	registerTauriCommand("get_agent_workdir", func(a *App, _ invokeArgs) (any, error) {
		return a.loadDefaultWorkdirPath(), nil
	})
	registerTauriCommand("set_agent_workdir", func(a *App, in invokeArgs) (any, error) {
		path := in.str("workdir")
		if path == "" {
			path = in.str("path")
		}
		if path == "" {
			return nil, fmt.Errorf("缺少工作目录路径")
		}
		settings := a.loadSettingsMap()
		settings["agent_workdir"] = path
		if err := a.saveSettingsMap(settings); err != nil {
			return nil, err
		}
		return nil, nil
	})
	registerTauriCommand("get_workdirs", func(a *App, _ invokeArgs) (any, error) {
		return a.workdirEntries(), nil
	})
	registerTauriCommand("add_workdir", func(a *App, in invokeArgs) (any, error) {
		path := in.str("path")
		if path == "" {
			return nil, fmt.Errorf("缺少工作目录路径")
		}
		entries := a.workdirEntries()
		for _, entry := range entries {
			if current, _ := entry["path"].(string); strings.EqualFold(filepath.Clean(current), filepath.Clean(path)) {
				return entries, nil
			}
		}
		entries = append(entries, map[string]any{"path": path, "is_default": len(entries) == 0})
		if err := a.saveWorkdirEntries(entries); err != nil {
			return nil, err
		}
		return entries, nil
	})
	registerTauriCommand("remove_workdir", func(a *App, in invokeArgs) (any, error) {
		path := in.str("path")
		entries := a.workdirEntries()
		kept := []map[string]any{}
		removedDefault := false
		for _, entry := range entries {
			current, _ := entry["path"].(string)
			if strings.EqualFold(filepath.Clean(current), filepath.Clean(path)) {
				if isDefault, _ := entry["is_default"].(bool); isDefault {
					removedDefault = true
				}
				continue
			}
			kept = append(kept, entry)
		}
		if removedDefault && len(kept) > 0 {
			kept[0]["is_default"] = true
		}
		if err := a.saveWorkdirEntries(kept); err != nil {
			return nil, err
		}
		return kept, nil
	})
	registerTauriCommand("set_default_workdir", func(a *App, in invokeArgs) (any, error) {
		path := in.str("path")
		entries := a.workdirEntries()
		found := false
		for _, entry := range entries {
			current, _ := entry["path"].(string)
			entry["is_default"] = strings.EqualFold(filepath.Clean(current), filepath.Clean(path))
			if entry["is_default"].(bool) {
				found = true
			}
		}
		if !found {
			entries = append(entries, map[string]any{"path": path, "is_default": true})
		}
		if err := a.saveWorkdirEntries(entries); err != nil {
			return nil, err
		}
		return entries, nil
	})
	registerTauriCommand("validate_workdirs", func(a *App, _ invokeArgs) (any, error) {
		entries := a.workdirEntries()
		kept := []map[string]any{}
		removed := []string{}
		for _, entry := range entries {
			path, _ := entry["path"].(string)
			if info, err := os.Stat(path); err != nil || !info.IsDir() {
				removed = append(removed, path)
				continue
			}
			kept = append(kept, entry)
		}
		if len(removed) > 0 {
			if len(kept) > 0 {
				kept[0]["is_default"] = true
			}
			if err := a.saveWorkdirEntries(kept); err != nil {
				return nil, err
			}
		}
		return removed, nil
	})
}

func init() {
	registerTauriCommand("create_workspace", func(a *App, in invokeArgs) (any, error) {
		path := in.str("path")
		if path == "" {
			return nil, fmt.Errorf("缺少工作目录路径")
		}
		clientID := bridge.clientIdentifier(in.str("clientId"))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		workspaceID, err := ensureWorkspace(ctx, path, clientID)
		if err != nil {
			return nil, err
		}
		bridge.setWorkspace(workspaceID)
		return map[string]any{
			"host":         "admxAgent://local",
			"workspace_id": workspaceID,
			"client_id":    clientID,
			"path":         path,
		}, nil
	})
	registerTauriCommand("switch_workspace", func(a *App, in invokeArgs) (any, error) {
		workspaceID := in.str("workspaceId")
		if workspaceID == "" {
			return nil, fmt.Errorf("缺少工作区标识")
		}
		bridge.setWorkspace(workspaceID)
		return nil, nil
	})
}

// errWorkspaceMissing 用于需要工作区但尚未启动服务时的统一报错。
var errWorkspaceMissing = errors.New("工作区尚未就绪，请先启动 Agent 服务")
