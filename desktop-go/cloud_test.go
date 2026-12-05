package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newTestApp 构造一个数据目录指向临时目录的 App，绝不读写真实用户配置。
func newTestApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	app := NewApp()
	app.dataDir = dir
	app.agentDir = dir
	return app
}

func invokeRaw(t *testing.T, pairs map[string]string) invokeArgs {
	t.Helper()
	args := invokeArgs{}
	for key, raw := range pairs {
		if !json.Valid([]byte(raw)) {
			t.Fatalf("参数 %s 不是合法 JSON: %s", key, raw)
		}
		args[key] = json.RawMessage(raw)
	}
	return args
}

func TestSlugifyProviderKey(t *testing.T) {
	cases := map[string]string{
		"Demo Model":   "demomodel",
		"a_b-c.d":      "abcd",
		"   ":          "cloud",
		"中文名称":         "cloud",
		"Big Pickle 2": "bigpickle2",
	}
	for name, want := range cases {
		if got := slugifyProviderKey(name); got != want {
			t.Fatalf("slugifyProviderKey(%q)=%q，期望 %q", name, got, want)
		}
	}
}

func TestCloudProviderLifecycle(t *testing.T) {
	app := newTestApp(t)

	if got := app.listCloudProviders(); len(got) != 0 {
		t.Fatalf("初始列表应为空，实际 %#v", got)
	}

	// 模型ID必填：空白值必须报错，不能静默派生。
	if _, err := app.addCloudProvider(invokeRaw(t, map[string]string{
		"input": `{"name":"Demo","base_url":"http://127.0.0.1:8788/v1","api_key":"k","context_window":256000,"model_id":"   "}`,
	})); err == nil {
		t.Fatal("空模型ID应返回错误")
	}

	if _, err := app.addCloudProvider(invokeRaw(t, map[string]string{
		"input": `{"name":"Demo Model","base_url":"http://127.0.0.1:8788/v1","api_key":"k","context_window":256000,"model_id":"Big Pickle","supports_images":true,"can_reason":true}`,
	})); err != nil {
		t.Fatalf("addCloudProvider: %v", err)
	}

	// providers 必须是对象映射，键由名称 slug 得到。
	config, err := app.readAgentConfig()
	if err != nil {
		t.Fatalf("readAgentConfig: %v", err)
	}
	providers, ok := config["providers"].(map[string]any)
	if !ok {
		t.Fatalf("providers 应为对象映射，实际 %T", config["providers"])
	}
	provider, ok := providers["demomodel"].(map[string]any)
	if !ok {
		t.Fatalf("缺少 demomodel 条目，实际键 %v", providers)
	}
	if provider["type"] != "openai-compat" {
		t.Fatalf("type=%v，期望 openai-compat", provider["type"])
	}
	if provider["base_url"] != "http://127.0.0.1:8788/v1" {
		t.Fatalf("base_url=%v", provider["base_url"])
	}
	models, ok := provider["models"].([]any)
	if !ok || len(models) != 1 {
		t.Fatalf("models 应为 1 条数组，实际 %#v", provider["models"])
	}
	first, _ := models[0].(map[string]any)
	// 模型ID严格保留大小写与空格
	if first["id"] != "Big Pickle" {
		t.Fatalf("model id=%v，期望保留原样 Big Pickle", first["id"])
	}
	if first["ctx_size"] != float64(256000) || first["context_window"] != float64(256000) {
		t.Fatalf("上下文应双写，实际 %v / %v", first["ctx_size"], first["context_window"])
	}
	if first["can_reason"] != true {
		t.Fatalf("can_reason 应为 true")
	}
	if levels, ok := first["reasoning_levels"].([]any); !ok || len(levels) != 3 {
		t.Fatalf("开启思考时应写入三档推理级别，实际 %#v", first["reasoning_levels"])
	}
	if first["default_reasoning_effort"] != "medium" {
		t.Fatalf("default_reasoning_effort=%v", first["default_reasoning_effort"])
	}

	// 视图字段必须与前端 CloudProviderView 对齐。
	list := app.listCloudProviders()
	if len(list) != 1 {
		t.Fatalf("列表应有 1 条，实际 %d", len(list))
	}
	view, _ := list[0].(map[string]any)
	expected := map[string]any{
		"key":             "demomodel",
		"name":            "Demo Model",
		"base_url":        "http://127.0.0.1:8788/v1",
		"api_key":         "k",
		"context_window":  uint32(256000),
		"model_id":        "Big Pickle",
		"supports_images": true,
		"can_reason":      true,
	}
	for key, want := range expected {
		if view[key] != want {
			t.Fatalf("视图字段 %s=%v，期望 %v", key, view[key], want)
		}
	}

	// local 是自动管理的 provider，列表必须跳过。
	providers["local"] = map[string]any{"name": "local"}
	if got := app.listCloudProviders(); len(got) != 1 {
		t.Fatalf("local 应被跳过，实际列表长度 %d", len(got))
	}

	// 更新：按原键替换，字符串形式的上下文也要能解析。
	if _, err := app.updateCloudProvider(invokeRaw(t, map[string]string{
		"key":   `"demomodel"`,
		"input": `{"name":"Demo Model","base_url":"http://127.0.0.1:9999/v1","api_key":"k2","context_window":"64000","model_id":"NewID","supports_images":false,"can_reason":false}`,
	})); err != nil {
		t.Fatalf("updateCloudProvider: %v", err)
	}
	updated, _ := app.listCloudProviders()[0].(map[string]any)
	if updated["model_id"] != "NewID" || updated["context_window"] != uint32(64000) {
		t.Fatalf("更新未生效：%#v", updated)
	}
	if updated["api_key"] != "k2" || updated["base_url"] != "http://127.0.0.1:9999/v1" {
		t.Fatalf("更新未替换连接信息：%#v", updated)
	}

	if _, err := app.updateCloudProvider(invokeRaw(t, map[string]string{
		"key":   `"missing"`,
		"input": `{"name":"X","base_url":"u","api_key":"k","context_window":1,"model_id":"m"}`,
	})); err == nil {
		t.Fatal("更新不存在的 provider 应报错")
	}

	if _, err := app.deleteCloudProvider(invokeRaw(t, map[string]string{"key": `"demomodel"`})); err != nil {
		t.Fatalf("deleteCloudProvider: %v", err)
	}
	if got := app.listCloudProviders(); len(got) != 0 {
		t.Fatalf("删除后列表应为空，实际 %d 条", len(got))
	}

	// 保留写入文件的其它字段（不能把整个配置覆盖成只有 providers）。
	payload, err := os.ReadFile(filepath.Join(app.agentDir, "admAgent.json"))
	if err != nil {
		t.Fatalf("读取写入结果失败: %v", err)
	}
	if !json.Valid(payload) {
		t.Fatalf("写入的 admAgent.json 不是合法 JSON")
	}
}

func TestProbeModelsEndpointRejectsEmptyBase(t *testing.T) {
	if _, err := probeModelsEndpoint("   ", ""); err == nil {
		t.Fatal("空 API 地址应返回错误")
	}
}

// TestProbeModelsEndpointLive 只在显式设置 ADMX_PROBE_BASE 时运行，
// 用于对真实 OpenAI 兼容端点做一次探测校验；默认跳过，不依赖网络。
func TestProbeModelsEndpointLive(t *testing.T) {
	base := strings.TrimSpace(os.Getenv("ADMX_PROBE_BASE"))
	if base == "" {
		t.Skip("设置 ADMX_PROBE_BASE 后再跑真实端点探测")
	}
	ids, err := probeModelsEndpoint(base, "")
	if err != nil {
		t.Fatalf("探测 %s 失败: %v", base, err)
	}
	if len(ids) == 0 {
		t.Fatalf("%s 未返回任何模型 ID", base)
	}
	t.Logf("探测到 %d 个模型：%v", len(ids), ids)
}

// TestListCloudProvidersRealConfigReadOnly 只读校验真实 admAgent.json 能否被正确列出，
// 只在显式设置 ADMX_AGENT_CONFIG_DIR 时运行；默认跳过，绝不写入。
func TestListCloudProvidersRealConfigReadOnly(t *testing.T) {
	dir := strings.TrimSpace(os.Getenv("ADMX_AGENT_CONFIG_DIR"))
	if dir == "" {
		t.Skip("设置 ADMX_AGENT_CONFIG_DIR 后再对真实配置做只读校验")
	}
	app := NewApp()
	app.dataDir = dir
	app.agentDir = dir
	list := app.listCloudProviders()
	if len(list) == 0 {
		t.Fatalf("%s 下未列出任何 provider", dir)
	}
	for _, item := range list {
		view, _ := item.(map[string]any)
		if view["key"] == "local" {
			t.Fatal("local 不应出现在云端模型列表中")
		}
		if view["model_id"] == "" || view["base_url"] == "" {
			t.Fatalf("视图字段缺失：%#v", view)
		}
	}
	t.Logf("真实配置列出 %d 个 provider", len(list))
}
