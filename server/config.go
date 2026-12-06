package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ConfigStore 管理 admAgent.json 的读写与合并（ADMX 内嵌 server 专属路径）。
//
// 位置约定（独立实例）：
//   - 全局：Windows %LOCALAPPDATA%\ADMX\admAgent.json；其余平台
//     ~/.local/share/admx/admAgent.json。
type configFileCache struct {
	modTime time.Time
	size    int64
	data    []byte
}

var configCacheMu sync.Mutex
var configCache = map[string]configFileCache{}

type ConfigStore struct {
	globalPath string
	wsPath     string // 可为空（无工作区）
	mu         sync.Mutex
}

// GlobalConfigDir 返回 ADMX 内嵌 server 的全局数据目录。
//
// 独立实例设计：ADMX 不再读写真实 admAgent 的目录，使用自己的
// %LOCALAPPDATA%\ADMX（Windows）/ ~/.local/share/admx（其他平台），
// 因此与外部 admAgent.exe / ADM(Tauri) 完全隔离。
// ADMAGENT_DATA_DIR 可覆盖（测试与 skill 文档中的同名变量语义一致）。
func GlobalConfigDir() string {
	if v := os.Getenv("ADMAGENT_DATA_DIR"); v != "" {
		return v
	}
	// ADMAGENT_GLOBAL_DATA 与原版同名（差分基座与排障用），未设置时用 ADMX 专属目录
	if v := os.Getenv("ADMAGENT_GLOBAL_DATA"); v != "" {
		return v
	}
	if runtimeOS() == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			return filepath.Join(local, "ADMX")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "admx")
}

// legacyGlobalConfigDir 是真实 admAgent 的全局目录（仅用于一次性迁移）。
func legacyGlobalConfigDir() string {
	if runtimeOS() == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			return filepath.Join(local, "admAgent")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "admAgent")
}

// migrateLegacyGlobal 把旧 admAgent 全局配置与用户 skills 一次性复制到 ADMX 目录，
// 让首次启动即有 provider 配置可用；不设置 ADMAGENT_DATA_DIR（测试隔离）时执行。
func migrateLegacyGlobal() {
	if os.Getenv("ADMAGENT_DATA_DIR") != "" || os.Getenv("ADMAGENT_GLOBAL_DATA") != "" {
		return
	}
	dst := GlobalConfigDir()
	src := legacyGlobalConfigDir()
	if dst == "" || src == "" || dst == src {
		return
	}
	_ = os.MkdirAll(dst, 0o755)
	if _, err := os.Stat(filepath.Join(dst, "admAgent.json")); err == nil {
		return // 已迁移/已有配置
	}
	if data, err := os.ReadFile(filepath.Join(src, "admAgent.json")); err == nil {
		if err := os.WriteFile(filepath.Join(dst, "admAgent.json"), data, 0o644); err == nil {
			slog().Printf("migrate: 已复制旧 admAgent.json 到 %s", dst)
		}
	}
	// 用户 skills 目录（只读资产）一并复制，避免重新安装技能
	if entries, err := os.ReadDir(filepath.Join(src, "skills")); err == nil && len(entries) > 0 {
		dstSkills := filepath.Join(dst, "skills")
		if _, err := os.Stat(dstSkills); err != nil {
			_ = os.MkdirAll(dstSkills, 0o755)
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				copyDir(filepath.Join(src, "skills", e.Name()), filepath.Join(dstSkills, e.Name()))
			}
			slog().Printf("migrate: 已复制用户 skills 到 %s", dstSkills)
		}
	}
}

// copyDir 递归复制目录（迁移用，失败静默跳过）。
func copyDir(src, dst string) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return
	}
	_ = os.MkdirAll(dst, 0o755)
	for _, e := range entries {
		sp := filepath.Join(src, e.Name())
		dp := filepath.Join(dst, e.Name())
		if e.IsDir() {
			copyDir(sp, dp)
			continue
		}
		if data, err := os.ReadFile(sp); err == nil {
			_ = os.WriteFile(dp, data, 0o644)
		}
	}
}

// NewConfigStore 建立全局 +（可选）工作区配置存储。
func NewConfigStore(workdir string) *ConfigStore {
	cs := &ConfigStore{globalPath: filepath.Join(GlobalConfigDir(), "admAgent.json")}
	if workdir != "" {
		cs.wsPath = filepath.Join(workdir, ".admx", "admAgent.json")
	}
	return cs
}

// EnsureDefaultConfig 在全局配置缺失时写入与原版一致的默认配置。
// 原版（v0.4.7）首次启动即生成 model / providers / options / tools 四段，
// 客户端的模型选择、provider 列表与 /agent 的模型能力字段都依赖它们。
func EnsureDefaultConfig() {
	dir := GlobalConfigDir()
	if dir == "" {
		return
	}
	path := filepath.Join(dir, "admAgent.json")
	if _, err := os.Stat(path); err == nil {
		return
	}
	cs := NewConfigStore("")
	opts := cs.ResolvedOptions("", dir)
	// 这三个是「按作用域解析」的路径，不能落进文件，否则工作区级会拿到全局值
	delete(opts, "skills_paths")
	delete(opts, "data_directory")
	delete(opts, "global_context_paths")
	m := map[string]any{
		"model":     map[string]any{"model": "localModel", "provider": "local"},
		"providers": defaultProviders(),
		"options":   opts,
		"tools":     map[string]any{"ls": map[string]any{"max_depth": 2, "max_items": 100}},
	}
	if err := saveFile(path, m); err != nil {
		slog().Printf("config: 写入默认全局配置失败: %v", err)
		return
	}
	slog().Printf("config: 已生成默认全局配置 %s", path)
}

// defaultProviders 包含 0.4.9 的 admAgent 桥接 provider 与 local/localModel。
func defaultProviders() map[string]any {
	return map[string]any{
		"admAgent": map[string]any{
			"id":              "admAgent",
			"name":            "admAgent",
			"type":            "openai-compat",
			"discover_models": false,
			"models": []any{
				map[string]any{
					"id":                         "adm-models",
					"name":                       "adm-models",
					"ctx_size":                   256000,
					"provider_max_output_tokens": 65536,
					"default_reasoning_effort":   "medium",
					"reasoning_levels":           []any{"low", "medium", "high"},
					"supports_images":            true,
					"can_reason":                 true,
					"options":                    map[string]any{},
				},
			},
		},
		"local": map[string]any{
			"id":       "local",
			"name":     "Local",
			"base_url": "http://127.0.0.1:1010/v1",
			"type":     "openai-compat",
			"models": []any{
				map[string]any{
					"id": "localModel", "name": "Local Model",
					"ctx_size": 128000, "context_window": 128000,
					"output_tokens": 32768, "default_max_tokens": 32768,
					"options": map[string]any{},
				},
			},
		},
	}
}

// loadFile 读一个 JSON 文件为 map；不存在返回空 map（不报错）。
func readConfigBytes(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		invalidateConfigBytes(path)
		return nil, err
	}
	info, statErr := os.Stat(path)
	if statErr != nil {
		invalidateConfigBytes(path)
		return data, nil
	}
	// 外部程序可能在文件系统时间戳粒度内覆盖同长度配置；元数据相同不能证明内容未变。
	configCacheMu.Lock()
	configCache[path] = configFileCache{modTime: info.ModTime(), size: info.Size(), data: bytes.Clone(data)}
	configCacheMu.Unlock()
	return data, nil
}

func invalidateConfigBytes(path string) {
	configCacheMu.Lock()
	delete(configCache, path)
	configCacheMu.Unlock()
}

func saveConfigBytes(path string, data []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		info, statErr := os.Stat(path)
		if statErr == nil {
			configCacheMu.Lock()
			configCache[path] = configFileCache{modTime: info.ModTime(), size: info.Size(), data: bytes.Clone(old)}
			configCacheMu.Unlock()
		}
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		invalidateConfigBytes(path)
		return err
	}
	configCacheMu.Lock()
	configCache[path] = configFileCache{modTime: info.ModTime(), size: info.Size(), data: bytes.Clone(data)}
	configCacheMu.Unlock()
	return nil
}

// loadFile 读一个 JSON 文件为 map；不存在返回空 map（不报错）。
func loadFile(path string) map[string]any {
	if path == "" {
		return map[string]any{}
	}
	data, err := readConfigBytes(path)
	if err != nil {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return map[string]any{}
	}
	if m == nil {
		m = map[string]any{}
	}
	return m
}

// Merged 返回合并后的配置（工作区覆盖全局）。
func (cs *ConfigStore) Merged() map[string]any {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	g := loadFile(cs.globalPath)
	if cs.wsPath == "" {
		return g
	}
	w := loadFile(cs.wsPath)
	for k, v := range w {
		g[k] = v
	}
	return g
}

// saveFile 原子写 JSON（临时文件 + rename）。
func saveFile(path string, m map[string]any) error {
	if path == "" {
		return fmt.Errorf("空配置路径")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return saveConfigBytes(path, data)
}

// Set 按 scope 写入一个键（点分路径，如 options.bash_allow_all）。
func (cs *ConfigStore) Set(scope int, key string, value any) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	path := cs.globalPath
	if scope == 1 {
		path = cs.wsPath
	}
	m := loadFile(path)
	setDotted(m, strings.Split(key, "."), value)
	return saveFile(path, m)
}

// Remove 按 scope 删除一个键。
func (cs *ConfigStore) Remove(scope int, key string) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	path := cs.globalPath
	if scope == 1 {
		path = cs.wsPath
	}
	m := loadFile(path)
	removeDotted(m, strings.Split(key, "."))
	return saveFile(path, m)
}

// SetModel 写首选模型（model 键 + recent_models 前插去重）。
func (cs *ConfigStore) SetModel(scope int, sel SelectedModel) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	path := cs.globalPath
	if scope == 1 {
		path = cs.wsPath
	}
	m := loadFile(path)
	// 保留客户端传来的附加采样参数
	mm := map[string]any{"model": sel.Model, "provider": sel.Provider}
	if sel.ReasoningEffort != "" {
		mm["reasoning_effort"] = sel.ReasoningEffort
	}
	if sel.Think != nil {
		mm["think"] = *sel.Think
	}
	if sel.Thinking != nil {
		mm["thinking"] = map[string]any{"type": sel.Thinking.Type}
	}
	if sel.Temperature != nil {
		mm["temperature"] = *sel.Temperature
	}
	if sel.TopP != nil {
		mm["top_p"] = *sel.TopP
	}
	if sel.TopK != nil {
		mm["top_k"] = *sel.TopK
	}
	if sel.FrequencyPen != nil {
		mm["frequency_penalty"] = *sel.FrequencyPen
	}
	if sel.PresencePen != nil {
		mm["presence_penalty"] = *sel.PresencePen
	}
	if len(sel.ProviderOptions) > 0 {
		mm["provider_options"] = sel.ProviderOptions
	}
	m["model"] = mm
	// recent_models：全局记录（无论 scope，与真实行为一致——最近使用是全局态）
	g := m
	if scope == 1 {
		g = loadFile(cs.globalPath)
	}
	entry := map[string]any{"model": sel.Model, "provider": sel.Provider}
	var recent []any
	if raw, ok := g["recent_models"].([]any); ok {
		recent = raw
	}
	filtered := recent[:0]
	for _, e := range recent {
		if em, ok := e.(map[string]any); ok {
			if em["model"] == sel.Model && em["provider"] == sel.Provider {
				continue
			}
		}
		filtered = append(filtered, e)
	}
	recent = append([]any{entry}, filtered...)
	if len(recent) > 8 {
		recent = recent[:8]
	}
	if scope == 1 {
		g["recent_models"] = recent
		if err := saveFile(cs.globalPath, g); err != nil {
			return err
		}
	} else {
		m["recent_models"] = recent
	}
	return saveFile(path, m)
}

// SetProviderKey 写 providers.<id>.api_key。
func (cs *ConfigStore) SetProviderKey(scope int, providerID, key string) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	path := cs.globalPath
	if scope == 1 {
		path = cs.wsPath
	}
	m := loadFile(path)
	provs, _ := m["providers"].(map[string]any)
	if provs == nil {
		provs = map[string]any{}
	}
	p, _ := provs[providerID].(map[string]any)
	if p == nil {
		p = map[string]any{"id": providerID}
	}
	p["api_key"] = key
	provs[providerID] = p
	m["providers"] = provs
	return saveFile(path, m)
}

// SetCompact 写 options.compact.enabled。
func (cs *ConfigStore) SetCompact(scope int, enabled bool) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	path := cs.globalPath
	if scope == 1 {
		path = cs.wsPath
	}
	m := loadFile(path)
	opts, _ := m["options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
	}
	compact, _ := opts["compact"].(map[string]any)
	if compact == nil {
		compact = map[string]any{}
	}
	compact["enabled"] = enabled
	opts["compact"] = compact
	m["options"] = opts
	return saveFile(path, m)
}

// ===== 类型化读取 =====

// Selected 返回当前首选模型（合并配置的 model 键）。
func (cs *ConfigStore) Selected() SelectedModel {
	m := cs.Merged()
	sel := SelectedModel{}
	if raw, ok := m["model"].(map[string]any); ok {
		sel.Model, _ = raw["model"].(string)
		sel.Provider, _ = raw["provider"].(string)
		sel.ReasoningEffort, _ = raw["reasoning_effort"].(string)
		if v, ok := raw["think"].(bool); ok {
			sel.Think = &v
		}
		if raw2, ok := raw["thinking"].(map[string]any); ok {
			t, _ := raw2["type"].(string)
			sel.Thinking = &ThinkingSpec{Type: t}
		}
		if v, ok := raw["temperature"].(float64); ok {
			sel.Temperature = &v
		}
		if v, ok := raw["top_p"].(float64); ok {
			sel.TopP = &v
		}
		if v, ok := raw["top_k"].(float64); ok {
			i := int64(v)
			sel.TopK = &i
		}
		if v, ok := raw["frequency_penalty"].(float64); ok {
			sel.FrequencyPen = &v
		}
		if v, ok := raw["presence_penalty"].(float64); ok {
			sel.PresencePen = &v
		}
	}
	return sel
}

// Provider 是一个 openai-compat 提供商配置。
type Provider struct {
	ID                   string      `json:"id"`
	Name                 string      `json:"name"`
	BaseURL              string      `json:"base_url,omitempty"`
	Type                 string      `json:"type"`
	APIKey               string      `json:"api_key,omitempty"`
	Discover             bool        `json:"-"`
	DiscoverSet          bool        `json:"-"`
	Models               []ModelInfo `json:"models"`
	MaxConns             int         `json:"-"`
	SupportsFinishReason *bool       `json:"supports_finish_reason,omitempty"`
}

// ProvidersMap 返回按 id 索引的 provider 映射。GET /config 与工作区 config 里的
// providers 是对象（原版形态），只有 GET /providers 才是数组。
func (cs *ConfigStore) ProvidersMap() map[string]Provider {
	m := map[string]Provider{}
	for _, p := range cs.Providers() {
		if p.Models == nil {
			p.Models = []ModelInfo{}
		}
		m[p.ID] = p
	}
	return m
}

// Providers 返回合并配置里的全部提供商。
func (cs *ConfigStore) Providers() []Provider {
	m := cs.Merged()
	provs, _ := m["providers"].(map[string]any)
	out := make([]Provider, 0, len(provs))
	for id, raw := range provs {
		p, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		prov := Provider{ID: id, Type: "openai-compat"}
		prov.Name, _ = p["name"].(string)
		if prov.Name == "" {
			prov.Name = id
		}
		prov.BaseURL, _ = p["base_url"].(string)
		prov.APIKey, _ = p["api_key"].(string)
		if rawValue, exists := p["supports_finish_reason"]; exists {
			if value, ok := rawValue.(bool); ok {
				prov.SupportsFinishReason = &value
			} else {
				slog().Printf("WARN llm.config: invalid provider setting, using required default evt=llm.config.invalid setting=supports_finish_reason")
			}
		}
		if t, ok := p["type"].(string); ok && t != "" {
			prov.Type = t
		}
		if rawValue, exists := p["discover_models"]; exists {
			prov.DiscoverSet = true
			prov.Discover, _ = rawValue.(bool)
		}
		if models, ok := p["models"].([]any); ok {
			for _, mm := range models {
				mi := parseModelInfo(id, mm)
				if mi.ID != "" {
					prov.Models = append(prov.Models, mi)
				}
			}
		}
		out = append(out, prov)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// parseModelInfo 从配置 map 解析一个 ModelInfo。
func parseModelInfo(providerID string, raw any) ModelInfo {
	mi := ModelInfo{Options: map[string]any{}}
	m, ok := raw.(map[string]any)
	if !ok {
		return mi
	}
	mi.ID, _ = m["id"].(string)
	mi.Name, _ = m["name"].(string)
	if mi.Name == "" {
		mi.Name = mi.ID
	}
	if v, ok := m["context_window"].(float64); ok {
		mi.ContextWindow = int64(v)
	}
	if v, ok := m["ctx_size"].(float64); ok {
		mi.CtxSize = int64(v)
	}
	if v, ok := m["default_max_tokens"].(float64); ok {
		mi.DefaultMaxTokens = int64(v)
	}
	if v, ok := m["max_output_tokens"].(float64); ok {
		mi.MaxOutputTokens = int64(v)
	}
	if v, ok := m["output_tokens"].(float64); ok {
		mi.OutputTokens = int64(v)
	}
	if v, ok := m["provider_max_output_tokens"].(float64); ok {
		mi.ProviderMaxOutputToken = int64(v)
	}
	mi.DefaultReasoningEffort, _ = m["default_reasoning_effort"].(string)
	if lv, ok := m["reasoning_levels"].([]any); ok {
		for _, l := range lv {
			if s, ok := l.(string); ok {
				mi.ReasoningLevels = append(mi.ReasoningLevels, s)
			}
		}
	}
	if v, ok := m["supports_images"].(bool); ok {
		mi.SupportsImages = v
	}
	if v, ok := m["can_reason"].(bool); ok {
		mi.CanReason = v
	}
	if o, ok := m["options"].(map[string]any); ok {
		mi.Options = o
	}
	return mi
}

// FindProvider 按 id 找提供商。
func (cs *ConfigStore) FindProvider(id string) (Provider, bool) {
	for _, p := range cs.Providers() {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}

// FindModel 在全部提供商中找模型（provider+model 或仅 model）。
func (cs *ConfigStore) FindModel(providerID, modelID string) (Provider, ModelInfo, bool) {
	provs := cs.Providers()
	for _, p := range provs {
		if providerID != "" && p.ID != providerID {
			continue
		}
		for _, mi := range p.Models {
			if mi.ID == modelID {
				return p, mi, true
			}
		}
	}
	// 退化：任意 provider 里的同名模型
	if providerID != "" {
		for _, p := range provs {
			for _, mi := range p.Models {
				if mi.ID == modelID {
					return p, mi, true
				}
			}
		}
	}
	return Provider{}, ModelInfo{}, false
}

// OptionsBool 读取 options.<key> 的布尔值（默认 def）。
func (cs *ConfigStore) OptionsBool(key string, def bool) bool {
	m := cs.Merged()
	if opts, ok := m["options"].(map[string]any); ok {
		if v, ok := opts[key].(bool); ok {
			return v
		}
	}
	return def
}

// OptionsString 读取 options.<key> 的字符串值。
func (cs *ConfigStore) OptionsString(key string, def string) string {
	m := cs.Merged()
	if opts, ok := m["options"].(map[string]any); ok {
		if v, ok := opts[key].(string); ok && v != "" {
			return v
		}
	}
	return def
}

// OptionsInt 读取 options.<key> 的整数值（默认 def）。
func (cs *ConfigStore) OptionsInt(key string, def int64) int64 {
	m := cs.Merged()
	if opts, ok := m["options"].(map[string]any); ok {
		switch value := opts[key].(type) {
		case int:
			return int64(value)
		case int64:
			return value
		case float64:
			if !math.IsNaN(value) && !math.IsInf(value, 0) && math.Trunc(value) == value {
				return int64(value)
			}
		case json.Number:
			if parsed, err := value.Int64(); err == nil {
				return parsed
			}
		}
	}
	return def
}

// ResolvedOptions 返回解析后的 options（含默认值与路径解析），
// 形态与真实 server 的 GET /workspaces[].config.options 一致（live 取证）。
func (cs *ConfigStore) ResolvedOptions(workdir, dataDir string) map[string]any {
	m := cs.Merged()
	opts := map[string]any{}
	if raw, ok := m["options"].(map[string]any); ok {
		for k, v := range raw {
			opts[k] = v
		}
	}
	if _, ok := opts["context_paths"]; !ok {
		opts["context_paths"] = defaultContextPaths
	}
	if _, ok := opts["global_context_paths"]; !ok {
		opts["global_context_paths"] = defaultGlobalContextPaths()
	}
	if _, ok := opts["skills_paths"]; !ok {
		opts["skills_paths"] = defaultSkillsPaths(workdir)
	}
	if dataDir == "" {
		dataDir = GlobalConfigDir()
	}
	if dataDir != "" {
		opts["data_directory"] = dataDir
	}
	if _, ok := opts["tui"]; !ok {
		opts["tui"] = map[string]any{"completions": map[string]any{"max_depth": 2, "max_items": 100}}
	}
	if _, ok := opts["attribution"]; !ok {
		opts["attribution"] = map[string]any{"trailer_style": "assisted-by", "generated_with": true}
	}
	if _, ok := opts["initialize_as"]; !ok {
		opts["initialize_as"] = "AGENTS.md"
	}
	if _, ok := opts["fact_block"]; !ok {
		opts["fact_block"] = true
	}
	if _, ok := opts["tools_minimal"]; !ok {
		opts["tools_minimal"] = "off"
	}
	if _, ok := opts["prefix_budget_tokens"]; !ok {
		opts["prefix_budget_tokens"] = prefixBudgetTokens
	}
	return opts
}

var defaultContextPaths = []string{
	".cursor/rules/", ".cursorrules",
	"ADMAGENT.local.md", "ADMAGENT.md",
	"AGENTS.md", "Agents.md",
	"CLAUDE.local.md", "CLAUDE.md",
	"GEMINI.md", "admAgent.local.md", "admAgent.md",
	"agents.md", "gemini.md",
}

func defaultGlobalContextPaths() []string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".config", "AGENTS.md"),
		filepath.Join(home, ".config", "admAgent", "ADMAGENT.md"),
	}
}

// defaultSkillsPaths 复刻原版默认 skills 搜索路径（HOME 组 + 全局数据目录组，
// 末四条以工作目录为基（全局无工作目录时退化为数据目录）。
func defaultSkillsPaths(workdir string) []string {
	var out []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		out = append(out,
			filepath.Join(home, ".config", "admAgent", "skills"),
			filepath.Join(home, ".config", "agents", "skills"),
			filepath.Join(home, ".agents", "skills"),
			filepath.Join(home, ".claude", "skills"),
		)
	}
	if h := os.Getenv("HOME"); h != "" {
		out = append(out,
			filepath.Join(h, "admAgent", "skills"),
			filepath.Join(h, "agents", "skills"),
		)
	}
	base := workdir
	if base == "" {
		base = GlobalConfigDir()
	}
	if base != "" {
		out = append(out,
			filepath.Join(base, ".agents", "skills"),
			filepath.Join(base, ".admAgent", "skills"),
			filepath.Join(base, ".claude", "skills"),
			filepath.Join(base, ".cursor", "skills"),
		)
	}
	return out
}

// ===== 点分路径工具 =====

func setDotted(m map[string]any, path []string, value any) {
	if len(path) == 0 {
		return
	}
	if len(path) == 1 {
		m[path[0]] = value
		return
	}
	next, ok := m[path[0]].(map[string]any)
	if !ok {
		next = map[string]any{}
		m[path[0]] = next
	}
	setDotted(next, path[1:], value)
}

func removeDotted(m map[string]any, path []string) {
	if len(path) == 0 {
		return
	}
	if len(path) == 1 {
		delete(m, path[0])
		return
	}
	if next, ok := m[path[0]].(map[string]any); ok {
		removeDotted(next, path[1:])
	}
}

func runtimeOS() string {
	return goos()
}

// configKeyOrder 是原版 config 对象的键顺序（差分基座逐字节比对依赖它）。
var configKeyOrder = []string{"model", "providers", "options", "tools"}

// defaultToolsConfig 是 config.tools 的默认值（原版工作区 config 里固定带 ls 限制）。
func defaultToolsConfig() map[string]any {
	return map[string]any{"ls": map[string]any{"max_depth": 2, "max_items": 100}}
}
