package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// 云端模型配置：admAgent.json 的 `providers` 是 **对象映射**（key → provider），
// 不是数组；视图字段与桌面端 CloudProviderView 保持一致，模型ID必须由用户填写。

func init() {
	registerTauriCommand("list_cloud_providers", func(a *App, _ invokeArgs) (any, error) {
		return a.listCloudProviders(), nil
	})
	registerTauriCommand("add_cloud_provider", func(a *App, in invokeArgs) (any, error) {
		return a.addCloudProvider(in)
	})
	registerTauriCommand("update_cloud_provider", func(a *App, in invokeArgs) (any, error) {
		return a.updateCloudProvider(in)
	})
	registerTauriCommand("delete_cloud_provider", func(a *App, in invokeArgs) (any, error) {
		return a.deleteCloudProvider(in)
	})
	registerTauriCommand("probe_models_endpoint", func(_ *App, in invokeArgs) (any, error) {
		return probeModelsEndpoint(in.str("baseUrl"), in.str("apiKey"))
	})
}

// cloudProviderInput 是前端“添加/修改云端模型”弹窗提交的字段。
type cloudProviderInput struct {
	Name           string          `json:"name"`
	BaseURL        string          `json:"base_url"`
	APIKey         string          `json:"api_key"`
	ContextWindow  json.RawMessage `json:"context_window"`
	ModelID        string          `json:"model_id"`
	SupportsImages bool            `json:"supports_images"`
	CanReason      bool            `json:"can_reason"`
}

// truncateForLog 截断过长的错误正文，避免日志与界面被整段 HTML 淹没。
func truncateForLog(text string) string {
	if len(text) <= 300 {
		return text
	}
	return text[:300] + "…"
}

// probeModelsEndpoint 请求 {base}/models 并返回模型 ID 数组（OpenAI 兼容）。
func probeModelsEndpoint(rawBase, apiKey string) ([]string, error) {
	base := strings.TrimRight(strings.TrimSpace(rawBase), "/")
	if base == "" {
		return nil, fmt.Errorf("API 地址为空")
	}
	url := base + "/models"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("请求 %s 失败: %v", url, err)
	}
	if key := strings.TrimSpace(apiKey); key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("请求 %s 失败: %v", url, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("%s 返回 HTTP %d", url, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 %s 响应失败: %v", url, err)
	}
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("解析 %s 响应失败: %v（响应片段：%s）", url, err, truncateForLog(string(body)))
	}
	// OpenAI 兼容格式为 {"data":[{"id":...}]}；少数服务商直接返回数组。
	var items []any
	switch value := payload.(type) {
	case []any:
		items = value
	case map[string]any:
		if data, ok := value["data"].([]any); ok {
			items = data
		}
	}
	if items == nil {
		return nil, fmt.Errorf("%s 响应不是 OpenAI 兼容的模型列表（响应片段：%s）", url, truncateForLog(string(body)))
	}
	ids := []string{}
	for _, item := range items {
		switch value := item.(type) {
		case string:
			if value != "" {
				ids = append(ids, value)
			}
		case map[string]any:
			if id, ok := value["id"].(string); ok && id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids, nil
}

// readAgentConfig 读取 admAgent.json；文件不存在时返回空映射。
func (a *App) readAgentConfig() (map[string]any, error) {
	a.mu.Lock()
	path := a.agentConfigPath()
	a.mu.Unlock()
	config := map[string]any{}
	payload, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return config, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取 admAgent.json 失败: %w", err)
	}
	if err := json.Unmarshal(payload, &config); err != nil {
		return nil, fmt.Errorf("解析 admAgent.json 失败: %w", err)
	}
	return config, nil
}

// writeAgentConfig 写回 admAgent.json（保留其它字段）。
func (a *App) writeAgentConfig(config map[string]any) error {
	a.mu.Lock()
	path := a.agentConfigPath()
	a.mu.Unlock()
	encoded, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 admAgent.json 失败: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建 admAgent 配置目录失败: %w", err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return fmt.Errorf("写入 admAgent.json 失败: %w", err)
	}
	return nil
}

// providerMap 取 providers 对象；缺失时初始化。
func providerMap(config map[string]any) map[string]any {
	if existing, ok := config["providers"].(map[string]any); ok {
		return existing
	}
	created := map[string]any{}
	config["providers"] = created
	return created
}

// numberValue 兼容 JSON 数字与带引号的数字（admAgent 两者都接受）。
func numberValue(raw any) float64 {
	switch value := raw.(type) {
	case float64:
		return value
	case json.Number:
		if parsed, err := value.Float64(); err == nil {
			return parsed
		}
		return 0
	case string:
		var parsed float64
		if _, err := fmt.Sscanf(strings.TrimSpace(value), "%f", &parsed); err == nil {
			return parsed
		}
		return 0
	default:
		return 0
	}
}

// slugifyProviderKey 生成 provider 内部键：仅保留 ASCII 字母数字并转小写，空则 "cloud"。
func slugifyProviderKey(name string) string {
	var builder strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			builder.WriteRune(toLowerASCII(r))
		}
	}
	if builder.Len() == 0 {
		return "cloud"
	}
	return builder.String()
}

func toLowerASCII(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}

// slugifyModelID 仅用于展示回退：小写、空白/下划线/连字符转 '-'，保留点号。
func slugifyModelID(name string) string {
	var builder strings.Builder
	previousDash := false
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' {
			builder.WriteRune(toLowerASCII(r))
			previousDash = false
		} else if (r == ' ' || r == '_' || r == '-' || r == '\t') && builder.Len() > 0 && !previousDash {
			builder.WriteRune('-')
			previousDash = true
		}
	}
	result := strings.TrimRight(builder.String(), "-.")
	if result == "" {
		return "model"
	}
	return result
}

// buildProvider 按桌面端写入口径构造 provider 对象。
func buildProvider(input cloudProviderInput, modelID string) map[string]any {
	contextWindow := json.RawMessage("0")
	if len(input.ContextWindow) > 0 && string(input.ContextWindow) != "null" {
		contextWindow = input.ContextWindow
	}
	model := map[string]any{
		"id":              modelID,
		"name":            input.Name,
		"ctx_size":        contextWindow,
		"context_window":  contextWindow,
		"supports_images": input.SupportsImages,
		"can_reason":      input.CanReason,
	}
	if input.CanReason {
		model["reasoning_levels"] = []string{"low", "medium", "high"}
		model["default_reasoning_effort"] = "medium"
	} else {
		model["reasoning_levels"] = nil
		model["default_reasoning_effort"] = nil
	}
	return map[string]any{
		"name":     input.Name,
		"base_url": input.BaseURL,
		"type":     "openai-compat",
		"api_key":  input.APIKey,
		"models":   []any{model},
	}
}

// listCloudProviders 输出前端列表所需的视图数组（跳过自动管理的 local）。
func (a *App) listCloudProviders() []any {
	config, err := a.readAgentConfig()
	if err != nil {
		return []any{}
	}
	providers, ok := config["providers"].(map[string]any)
	if !ok {
		return []any{}
	}
	keys := make([]string, 0, len(providers))
	for key := range providers {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := []any{}
	for _, key := range keys {
		if key == "local" {
			continue
		}
		provider, ok := providers[key].(map[string]any)
		if !ok {
			continue
		}
		name, _ := provider["name"].(string)
		if name == "" {
			name = key
		}
		baseURL, _ := provider["base_url"].(string)
		apiKey, _ := provider["api_key"].(string)

		var first map[string]any
		if models, ok := provider["models"].([]any); ok && len(models) > 0 {
			first, _ = models[0].(map[string]any)
		}
		contextWindow := 0.0
		modelID := ""
		supportsImages := false
		canReason := false
		if first != nil {
			if value, ok := first["ctx_size"]; ok {
				contextWindow = numberValue(value)
			} else if value, ok := first["context_window"]; ok {
				contextWindow = numberValue(value)
			}
			if id, ok := first["id"].(string); ok {
				modelID = id
			}
			supportsImages, _ = first["supports_images"].(bool)
			canReason, _ = first["can_reason"].(bool)
		}
		if modelID == "" {
			modelID = slugifyModelID(name)
		}
		out = append(out, map[string]any{
			"key":             key,
			"name":            name,
			"base_url":        baseURL,
			"api_key":         apiKey,
			"context_window":  uint32(contextWindow),
			"model_id":        modelID,
			"supports_images": supportsImages,
			"can_reason":      canReason,
		})
	}
	return out
}

// requireModelID 模型ID必填：仅去首尾空白，保留大小写。
func requireModelID(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", fmt.Errorf("模型ID不能为空")
	}
	return trimmed, nil
}

func (a *App) addCloudProvider(in invokeArgs) (any, error) {
	var input cloudProviderInput
	if err := in.decode("input", &input); err != nil {
		return nil, fmt.Errorf("解析云端模型参数失败: %w", err)
	}
	modelID, err := requireModelID(input.ModelID)
	if err != nil {
		return nil, err
	}
	key := slugifyProviderKey(input.Name)
	config, err := a.readAgentConfig()
	if err != nil {
		return nil, err
	}
	providerMap(config)[key] = buildProvider(input, modelID)
	if err := a.writeAgentConfig(config); err != nil {
		return nil, err
	}
	return map[string]any{"key": key, "success": true}, nil
}

func (a *App) updateCloudProvider(in invokeArgs) (any, error) {
	key := in.str("key")
	if key == "" {
		return nil, fmt.Errorf("缺少 provider 键")
	}
	var input cloudProviderInput
	if err := in.decode("input", &input); err != nil {
		return nil, fmt.Errorf("解析云端模型参数失败: %w", err)
	}
	modelID, err := requireModelID(input.ModelID)
	if err != nil {
		return nil, err
	}
	config, err := a.readAgentConfig()
	if err != nil {
		return nil, err
	}
	providers := providerMap(config)
	if _, exists := providers[key]; !exists {
		return nil, fmt.Errorf("未找到 provider: %s", key)
	}
	providers[key] = buildProvider(input, modelID)
	if err := a.writeAgentConfig(config); err != nil {
		return nil, err
	}
	return map[string]any{"key": key, "success": true}, nil
}

func (a *App) deleteCloudProvider(in invokeArgs) (any, error) {
	key := in.str("key")
	if key == "" {
		return nil, fmt.Errorf("缺少 provider 键")
	}
	config, err := a.readAgentConfig()
	if err != nil {
		return nil, err
	}
	providers := providerMap(config)
	delete(providers, key)
	if err := a.writeAgentConfig(config); err != nil {
		return nil, err
	}
	return map[string]any{"key": key, "success": true, "removed_recent": false}, nil
}
