package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// tauriInvokeFunc 处理一条 Tauri 命令。返回值会被序列化为 JSON 回传给前端。
type tauriInvokeFunc func(a *App, in invokeArgs) (any, error)

var (
	tauriHandlersMu sync.RWMutex
	tauriHandlers   = map[string]tauriInvokeFunc{}
)

// registerTauriCommand 注册一条 Tauri 兼容命令；同名重复注册是编程错误。
func registerTauriCommand(name string, fn tauriInvokeFunc) {
	tauriHandlersMu.Lock()
	defer tauriHandlersMu.Unlock()
	if _, exists := tauriHandlers[name]; exists {
		panic("重复注册 Tauri 命令：" + name)
	}
	tauriHandlers[name] = fn
}

// invokeArgs 是前端 invoke(name, args) 里的对象参数。
type invokeArgs map[string]json.RawMessage

func (in invokeArgs) raw(key string) json.RawMessage { return in[key] }

// str 取字符串参数，缺失返回空串。
func (in invokeArgs) str(key string) string {
	raw, ok := in[key]
	if !ok || len(raw) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}

// boolValue 取布尔参数，缺失返回 false。
func (in invokeArgs) boolValue(key string) bool {
	raw, ok := in[key]
	if !ok || len(raw) == 0 {
		return false
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false
	}
	return value
}

// intValue 取数值参数（前端偶尔传字符串数字），缺失返回 0。
func (in invokeArgs) intValue(key string) int {
	raw, ok := in[key]
	if !ok || len(raw) == 0 {
		return 0
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		if parsed, convErr := strconv.Atoi(number.String()); convErr == nil {
			return parsed
		}
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		if parsed, convErr := strconv.Atoi(text); convErr == nil {
			return parsed
		}
	}
	return 0
}

// decode 把参数解码到目标结构；缺失时保持零值。
func (in invokeArgs) decode(key string, target any) error {
	raw, ok := in[key]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, target)
}

// TauriInvoke 是前端 window.__TAURI__.core.invoke 的 Go 落点。
// argsJSON 为 JSON 对象字符串，返回值为 JSON 字符串（"null" 表示无返回体）。
func (a *App) TauriInvoke(command, argsJSON string) (string, error) {
	a.traceInvoke(command, argsJSON)
	in := invokeArgs{}
	if argsJSON != "" {
		if err := json.Unmarshal([]byte(argsJSON), &in); err != nil {
			return "", fmt.Errorf("解析命令参数失败: %w", err)
		}
	}
	tauriHandlersMu.RLock()
	handler, ok := tauriHandlers[command]
	tauriHandlersMu.RUnlock()
	if !ok {
		return "", fmt.Errorf("未迁移的桌面命令：%s", command)
	}
	result, err := handler(a, in)
	if err != nil {
		return "", err
	}
	if result == nil {
		return "null", nil
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("序列化命令 %s 的结果失败: %w", command, err)
	}
	return string(encoded), nil
}

// notMigrated 用于尚未迁移到 Go 宿主的命令，给出可读原因而不是静默失败。
func notMigrated(feature string) (any, error) {
	return nil, fmt.Errorf("%s 尚未迁移到 Go 桌面宿主；当前版本请继续使用原 ADMX 客户端", feature)
}

// traceInvoke 在设置 ADMX_TAURI_TRACE 环境变量时记录前端命令调用，
// 用于核验业务界面是否真正接上 Go 命令层；默认关闭。
func (a *App) traceInvoke(command, argsJSON string) {
	path := os.Getenv("ADMX_TAURI_TRACE")
	if path == "" {
		return
	}
	entry := fmt.Sprintf("%s\t%s\t%s\n", time.Now().UTC().Format(time.RFC3339Nano), command, argsJSON)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = file.WriteString(entry)
	_ = file.Close()
}
