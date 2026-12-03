package server

// 工具目录（Stage 6）：name / description / parameters 逐字取自原版注册时的请求体
// （隔离实例 + 假 LLM 抓 `/chat/completions` 的 tools 数组），只有模型名做了占位符替换。
// 行为实现在 tools.go / tools_extra.go，按名称绑定；目录本身决定顺序、描述与 schema。

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
)

// toolcatalogue.json 是原版 26 个工具的原样清单。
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
// 取自原版日志字段 budget_tokens=9400。
const prefixBudgetTokens = 9400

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
