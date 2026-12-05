package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func init() {
	registerTauriCommand("load_settings", loadSettings)
	registerTauriCommand("save_settings", saveSettings)
	registerTauriCommand("get_app_version", func(*App, invokeArgs) (any, error) { return appVersion, nil })
	registerTauriCommand("get_tauri_version", func(*App, invokeArgs) (any, error) { return "Go/Wails 宿主（Tauri 兼容层）", nil })
}

// configPath 指向桌面设置文件；Windows 走 %LOCALAPPDATA%\ADMX，与旧客户端安装目录一致。
func (a *App) configPath() string { return filepath.Join(a.dataDir, "config.json") }

// agentConfigPath 指向 admAgent.json（Agent server 的全局配置）。
func (a *App) agentConfigPath() string { return filepath.Join(a.agentDir, "admAgent.json") }

// loadSettings 读取 config.json 并原样返回，保留前端认识的所有字段。
func loadSettings(a *App, _ invokeArgs) (any, error) {
	a.mu.Lock()
	path := a.configPath()
	a.mu.Unlock()
	payload, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取配置文件失败: %w", err)
	}
	settings := map[string]any{}
	if err := json.Unmarshal(payload, &settings); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}
	return settings, nil
}

// saveSettings 原样落盘 config.json，并把关键开关同步进 admAgent.json。
func saveSettings(a *App, in invokeArgs) (any, error) {
	settings := map[string]any{}
	if err := in.decode("settings", &settings); err != nil {
		return nil, fmt.Errorf("解析设置参数失败: %w", err)
	}
	a.mu.Lock()
	path := a.configPath()
	a.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("创建配置目录失败: %w", err)
	}
	encoded, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化配置失败: %w", err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return nil, fmt.Errorf("写入配置文件失败: %w", err)
	}
	// 与桌面端一致：把影响 Agent 行为的设置同步到 admAgent.json，失败不阻断保存。
	_ = syncAgentOptions(a, settings)
	return nil, nil
}

// syncAgentOptions 把设置里的 Agent 相关开关写入 admAgent.json。
func syncAgentOptions(a *App, settings map[string]any) error {
	a.mu.Lock()
	path := a.agentConfigPath()
	a.mu.Unlock()
	config := map[string]any{}
	if payload, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(payload, &config)
	}
	changed := false
	if value, ok := settings["agent_vision_model"].(string); ok {
		if current, _ := config["agent_vision_model"].(string); current != value {
			config["agent_vision_model"] = value
			changed = true
		}
	}
	if value, ok := settings["agent_proxy"]; ok && value != nil {
		config["agent_proxy"] = value
		changed = true
	}
	options, _ := config["options"].(map[string]any)
	if options == nil {
		options = map[string]any{}
	}
	if value, ok := settings["agent_allow_all_tools"].(bool); ok {
		if current, _ := options["bash_allow_all"].(bool); current != value {
			options["bash_allow_all"] = value
			changed = true
		}
	}
	// 与桌面端一致：字段缺失按开启处理，只有显式关闭才写 false。
	projectMemory := true
	if value, ok := settings["agent_project_memory_sync"].(bool); ok {
		projectMemory = value
	}
	if current, ok := options["project_memory_sync"].(bool); !ok || current != projectMemory {
		options["project_memory_sync"] = projectMemory
		changed = true
	}
	config["options"] = options
	if !changed {
		return nil
	}
	encoded, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o600)
}

func init() {
	registerTauriCommand("get_platform_os", func(*App, invokeArgs) (any, error) { return platformOS(), nil })
	registerTauriCommand("get_platform_arch", func(*App, invokeArgs) (any, error) { return platformArch(), nil })
}

// agentRequest 是前端 agent_http_request 的通用代理入口。
func init() {
	registerTauriCommand("agent_http_request", func(a *App, in invokeArgs) (any, error) {
		return agentProxyRequest(a, in)
	})
	registerTauriCommand("agent_subscribe_events", func(a *App, in invokeArgs) (any, error) {
		return agentSubscribe(a, in)
	})
}

// agentProxyRequest 把前端的 method/path/body 转发给本地 Agent server。
func agentProxyRequest(a *App, in invokeArgs) (any, error) {
	method := in.str("method")
	if method == "" {
		method = "GET"
	}
	path := in.str("path")
	if path == "" {
		return nil, fmt.Errorf("缺少请求路径")
	}
	var body any
	raw := in.raw("body")
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, fmt.Errorf("解析请求体失败: %w", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	return agentJSON(ctx, method, path, body)
}

// agentSubscribe 等待工作区 SSE 就绪，并把握手错误返回给前端。
func agentSubscribe(a *App, in invokeArgs) (any, error) {
	if a.ctx == nil {
		return nil, fmt.Errorf("桌面宿主尚未就绪")
	}
	workspaceID := in.str("workspaceId")
	clientID := in.str("clientId")
	if workspaceID == "" {
		return nil, fmt.Errorf("缺少工作区标识，无法订阅 Agent 事件")
	}
	if err := bridge.startSubscription(a, workspaceID, clientID); err != nil {
		return nil, err
	}
	return nil, nil
}
