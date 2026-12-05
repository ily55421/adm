package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func init() {
	registerTauriCommand("get_system_info", func(a *App, _ invokeArgs) (any, error) {
		cores := runtime.NumCPU()
		return map[string]any{
			"total_ram":          0,
			"cpu_physical_cores": cores,
			"cpu_logical_cores":  cores,
			"has_gpu":            false,
			"gpus":               []any{},
			"total_vram":         0,
		}, nil
	})
	registerTauriCommand("plugin:hwinfo|get_cpu_info", func(*App, invokeArgs) (any, error) {
		return map[string]any{"model": powershellValue("(Get-CimInstance Win32_Processor | Select-Object -First 1).Name"), "threads": runtime.NumCPU()}, nil
	})
	registerTauriCommand("plugin:hwinfo|get_ram_info", func(*App, invokeArgs) (any, error) {
		total := powershellValue("(Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory")
		sizeMb, _ := strconv.ParseFloat(strings.TrimSpace(total), 64)
		return map[string]any{"sizeMb": sizeMb / (1024 * 1024)}, nil
	})
	registerTauriCommand("plugin:hwinfo|get_gpu_info", func(*App, invokeArgs) (any, error) {
		model := powershellValue("(Get-CimInstance Win32_VideoController | Select-Object -First 1).Name")
		return map[string]any{"model": model}, nil
	})
	registerTauriCommand("plugin:hwinfo|get_os_info", func(*App, invokeArgs) (any, error) {
		return map[string]any{"name": runtime.GOOS, "arch": runtime.GOARCH}, nil
	})
}

// powershellValue 读取一条 PowerShell 表达式结果；失败返回空串（不阻断界面）。
func powershellValue(expression string) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", expression)
	configureChildProcess(cmd)
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

func init() {
	// 更新与运行库检查：当前 Go 宿主不接管升级链路，报告「无更新」以免启动弹窗。
	registerTauriCommand("check_update", func(*App, invokeArgs) (any, error) {
		return map[string]any{
			"has_update":            false,
			"current_version":       appVersion,
			"remote_version":        appVersion,
			"vc_redist_installed":   true,
			"llamacpp_needs_update": false,
		}, nil
	})
	registerTauriCommand("check_vc_redist", func(*App, invokeArgs) (any, error) { return true, nil })
	registerTauriCommand("check_llamacpp_runtime", func(*App, invokeArgs) (any, error) { return "", nil })
	registerTauriCommand("get_llamacpp_version", func(*App, invokeArgs) (any, error) { return "未安装", nil })
	registerTauriCommand("download_app_update", func(*App, invokeArgs) (any, error) {
		return notMigrated("应用自动更新")
	})
	registerTauriCommand("install_app_update", func(*App, invokeArgs) (any, error) {
		return notMigrated("应用自动更新")
	})
	registerTauriCommand("download_and_extract_llamacpp", func(*App, invokeArgs) (any, error) {
		return notMigrated("本地 llama.cpp 下载")
	})
	registerTauriCommand("reinstall_llamacpp", func(*App, invokeArgs) (any, error) {
		return notMigrated("本地 llama.cpp 重装")
	})
	registerTauriCommand("scan_local_models", func(*App, invokeArgs) (any, error) {
		return []any{}, nil
	})
}

func init() {
	// iLink（微信桥）尚未迁移：给出可读原因，避免界面误以为已连接。
	for _, name := range []string{
		"get_ilink_status", "start_ilink_login", "cancel_ilink_login",
		"submit_ilink_verify_code", "start_ilink_bridge", "stop_ilink_bridge",
		"unbind_ilink", "set_ilink_follow", "set_ilink_current_session",
	} {
		command := name
		registerTauriCommand(command, func(*App, invokeArgs) (any, error) {
			if command == "get_ilink_status" {
				return map[string]any{"bound": false, "bridge_running": false, "message": "iLink 尚未迁移到 Go 桌面宿主"}, nil
			}
			return notMigrated("iLink 微信桥")
		})
	}
}

func init() {
	registerTauriCommand("list_installed_skills", func(a *App, in invokeArgs) (any, error) {
		return a.skillsFromServer(in.str("workspaceId")), nil
	})
	registerTauriCommand("list_mcp_servers", func(a *App, _ invokeArgs) (any, error) {
		return a.mcpServersFromConfig(), nil
	})
	registerTauriCommand("add_mcp_server", func(a *App, in invokeArgs) (any, error) {
		return a.updateMcpServers(in, "add")
	})
	registerTauriCommand("update_mcp_server", func(a *App, in invokeArgs) (any, error) {
		return a.updateMcpServers(in, "update")
	})
	registerTauriCommand("delete_mcp_server", func(a *App, in invokeArgs) (any, error) {
		return a.updateMcpServers(in, "delete")
	})
	registerTauriCommand("fetch_skill_store", func(*App, invokeArgs) (any, error) {
		return []any{}, nil
	})
	registerTauriCommand("install_skill", func(*App, invokeArgs) (any, error) {
		return notMigrated("技能商店安装")
	})
	registerTauriCommand("install_skill_from_zip", func(*App, invokeArgs) (any, error) {
		return notMigrated("从 zip 安装技能")
	})
	registerTauriCommand("uninstall_skill", func(*App, invokeArgs) (any, error) {
		return notMigrated("技能卸载")
	})
}

// skillsFromServer 读取 Agent 服务端可见技能列表；失败返回空列表。
func (a *App) skillsFromServer(workspaceID string) []any {
	if workspaceID == "" {
		workspaceID = bridge.currentWorkspace()
	}
	if workspaceID == "" {
		return []any{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := agentJSON(ctx, "GET", "/v1/skills?workspace="+workspaceID, nil)
	if err != nil {
		return []any{}
	}
	var items []any
	if json.Unmarshal(result, &items) != nil {
		return []any{}
	}
	return items
}

// mcpServersFromConfig 读取 admAgent.json 里配置的 MCP 服务器。
func (a *App) mcpServersFromConfig() []any {
	servers := []any{}
	a.mu.Lock()
	path := a.agentConfigPath()
	a.mu.Unlock()
	payload, err := os.ReadFile(path)
	if err != nil {
		return servers
	}
	config := map[string]any{}
	if json.Unmarshal(payload, &config) != nil {
		return servers
	}
	raw, ok := config["mcp_servers"].([]any)
	if !ok {
		return servers
	}
	for _, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		servers = append(servers, map[string]any{
			"name":           entry["name"],
			"command":        entry["command"],
			"args":           entry["args"],
			"env":            entry["env"],
			"enabled":        entry["enabled"],
			"docker_enabled": entry["docker_enabled"],
		})
	}
	return servers
}

// updateMcpServers 在 admAgent.json 上做增/改/删；写回后由服务端自行重载。
func (a *App) updateMcpServers(in invokeArgs, action string) (any, error) {
	var input map[string]any
	if err := in.decode("input", &input); err != nil {
		return nil, fmt.Errorf("解析 MCP 配置失败: %w", err)
	}
	a.mu.Lock()
	path := a.agentConfigPath()
	a.mu.Unlock()
	config := map[string]any{}
	if payload, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(payload, &config)
	}
	raw, _ := config["mcp_servers"].([]any)
	servers := make([]map[string]any, 0, len(raw)+1)
	for _, item := range raw {
		if entry, ok := item.(map[string]any); ok {
			servers = append(servers, entry)
		}
	}
	name, _ := input["name"].(string)
	switch action {
	case "add":
		if name == "" {
			return nil, fmt.Errorf("MCP 服务器名称不能为空")
		}
		for _, entry := range servers {
			if current, _ := entry["name"].(string); current == name {
				return nil, fmt.Errorf("MCP 服务器已存在: %s", name)
			}
		}
		servers = append(servers, input)
	case "update":
		original, _ := in.str("originalName"), true
		_ = original
		target := name
		replaced := false
		for i, entry := range servers {
			current, _ := entry["name"].(string)
			if current == target {
				servers[i] = input
				replaced = true
				break
			}
		}
		if !replaced {
			servers = append(servers, input)
		}
	case "delete":
		kept := make([]map[string]any, 0, len(servers))
		for _, entry := range servers {
			if current, _ := entry["name"].(string); current == name {
				continue
			}
			kept = append(kept, entry)
		}
		servers = kept
	}
	config["mcp_servers"] = servers
	encoded, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return nil, fmt.Errorf("写入 MCP 配置失败: %w", err)
	}
	return nil, nil
}

func init() {
	registerTauriCommand("read_project_memory", func(a *App, in invokeArgs) (any, error) {
		workdir := in.str("path")
		if workdir == "" {
			workdir = a.loadDefaultWorkdirPath()
		}
		path := filepath.Join(workdir, "AGENTS.md")
		payload, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{"content": "", "path": path}, nil
		}
		if err != nil {
			return nil, fmt.Errorf("读取项目记忆失败: %w", err)
		}
		return map[string]any{"content": string(payload), "path": path}, nil
	})
	registerTauriCommand("update_project_memory", func(a *App, in invokeArgs) (any, error) {
		workdir := in.str("path")
		if workdir == "" {
			workdir = a.loadDefaultWorkdirPath()
		}
		if workdir == "" {
			return nil, fmt.Errorf("未设置工作目录，无法写入项目记忆")
		}
		content := in.str("content")
		path := filepath.Join(workdir, "AGENTS.md")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return nil, fmt.Errorf("写入项目记忆失败: %w", err)
		}
		return nil, nil
	})
	registerTauriCommand("agent_lsp_fix_targets", func(*App, invokeArgs) (any, error) { return []any{}, nil })
	registerTauriCommand("agent_lsp_fix", func(*App, invokeArgs) (any, error) {
		return notMigrated("LSP 一键修复")
	})
}
