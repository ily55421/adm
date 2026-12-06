package server

// 工具目录（0.4.9）：name / description / parameters 取自隔离实例的假 LLM 主请求。
// 行为实现在 tools.go / tools_extra.go，按名称绑定；目录本身决定顺序、描述与 schema。

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
)

// toolcatalogue.json 是原版 0.4.9 的 26 个工具清单。
//
//go:embed toolcatalogue.json
var toolCatalogueJSON []byte

// toolCatalogueEntry 是目录里的一条工具声明。
type toolCatalogueEntry struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

var (
	catOnce   sync.Once
	catOrder  []string
	catByName map[string]toolCatalogueEntry
)

// loadCatalogue 解析内嵌目录（只做一次；解析失败视为空目录，工具仍可按行为表注册）。
func loadCatalogue() {
	catOnce.Do(func() {
		catByName = map[string]toolCatalogueEntry{}
		var raw struct {
			Tools []toolCatalogueEntry `json:"tools"`
		}
		if err := json.Unmarshal(toolCatalogueJSON, &raw); err != nil {
			slog().Printf("tool catalogue: 解析失败: %v", err)
			return
		}
		for _, e := range raw.Tools {
			catOrder = append(catOrder, e.Name)
			catByName[e.Name] = e
		}
	})
}

// catalogueNames 返回原版工具注册顺序。
func catalogueNames() []string {
	loadCatalogue()
	return catOrder
}

// catalogueEntry 按名称取目录条目。
func catalogueEntry(name string) (toolCatalogueEntry, bool) {
	loadCatalogue()
	e, ok := catByName[name]
	return e, ok
}

// catalogueDesc 渲染描述里的模型名占位符。
func catalogueDesc(e toolCatalogueEntry, model string) string {
	if model == "" {
		return strings.ReplaceAll(e.Description, "{{model}}", "admAgent")
	}
	return strings.ReplaceAll(e.Description, "{{model}}", model)
}

// bindCatalogue 用目录条目覆盖工具的描述与参数声明（保留行为实现）。
// 目录里没有该工具时原样返回。
func bindCatalogue(d toolDef, model string) toolDef {
	if e, ok := catalogueEntry(d.Name); ok {
		d.Desc = catalogueDesc(e, model)
		d.Params = e.Parameters
	}
	return d
}

// prefixBudgetTokens 是原版的固定请求前缀预算（system prompt + 工具 schema）。
// 0.4.9 同场景实测前缀约 9927 tokens，仍保持 9400 预算并记录告警。
const prefixBudgetTokens int64 = 9400

const (
	minPrefixBudgetTokens int64 = 4000
	maxPrefixBudgetTokens int64 = 32000
	minimalToolWindow     int64 = 64 * 1024
)

var minimalToolNames = map[string]struct{}{
	"bash": {}, "view": {}, "ls": {}, "glob": {}, "grep": {},
	"write": {}, "edit": {}, "multiedit": {}, "todos": {}, "recall": {},
}

func prefixBudgetTokensFor(cs *ConfigStore) int64 {
	if cs == nil {
		return prefixBudgetTokens
	}
	value := cs.OptionsInt("prefix_budget_tokens", prefixBudgetTokens)
	if value < minPrefixBudgetTokens {
		return minPrefixBudgetTokens
	}
	if value > maxPrefixBudgetTokens {
		return maxPrefixBudgetTokens
	}
	return value
}

func toolsMinimalMode(cs *ConfigStore) string {
	if cs == nil {
		return "off"
	}
	options, _ := cs.Merged()["options"].(map[string]any)
	switch value := options["tools_minimal"].(type) {
	case bool:
		if value {
			return "minimal"
		}
		return "off"
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "minimal", "on", "true":
			return "minimal"
		case "auto":
			return "auto"
		default:
			return "off"
		}
	default:
		return "off"
	}
}

func useMinimalToolSet(cs *ConfigStore, modelInfo ModelInfo) bool {
	switch toolsMinimalMode(cs) {
	case "minimal":
		return true
	case "auto":
		return modelInfo.ContextWindow > 0 && modelInfo.ContextWindow < minimalToolWindow
	default:
		return false
	}
}

func filterMinimalToolDefs(defs []toolDef) []toolDef {
	out := make([]toolDef, 0, len(minimalToolNames))
	for _, def := range defs {
		if _, ok := minimalToolNames[def.Name]; ok {
			out = append(out, def)
		}
	}
	return out
}

// toolSchemaTokens 估算工具目录的 token 开销（名字 + 描述 + 参数 schema）。
func toolSchemaTokens(defs []toolDef) int64 {
	var b strings.Builder
	for _, d := range defs {
		b.WriteString(d.Name)
		b.WriteString(d.Desc)
		if raw, err := json.Marshal(d.Params); err == nil {
			b.Write(raw)
		}
	}
	return estimateTokens(b.String())
}
