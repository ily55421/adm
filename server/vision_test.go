package server

// Stage 7 测试：视觉链路契约、<system_info> 注入、失败文案、进程内缓存、端到端轮次与 view 桥。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// tinyPNGBase64 是 1x1 像素 PNG（与探针里交给原版的一致）。
const tinyPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// patchConfigJSON 修改隔离目录里的全局配置（newTestServer 之后调用）。
func patchConfigJSON(t *testing.T, mutate func(cfg map[string]any)) {
	t.Helper()
	dir := os.Getenv("ADMAGENT_DATA_DIR")
	if dir == "" {
		t.Fatal("ADMAGENT_DATA_DIR 未设置")
	}
	p := filepath.Join(dir, "admAgent.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读配置: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("解析配置: %v", err)
	}
	mutate(cfg)
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("序列化配置: %v", err)
	}
	if err := os.WriteFile(p, out, 0o644); err != nil {
		t.Fatalf("写配置: %v", err)
	}
}

// addVisionProvider 配置 vis provider + 顶层 agent_vision_model，
// 并把主模型（fake）的 supports_images 调成给定值。
func addVisionProvider(t *testing.T, visionBase string, mainSupportsImages bool) {
	t.Helper()
	patchConfigJSON(t, func(cfg map[string]any) {
		provs, _ := cfg["providers"].(map[string]any)
		if provs == nil {
			t.Fatal("配置里缺少 providers")
		}
		provs["vis"] = map[string]any{
			"id": "vis", "name": "vis", "type": "openai-compat", "discover_models": false,
			"base_url": strings.TrimRight(visionBase, "/") + "/v1", "api_key": "k",
			"models": []any{map[string]any{"id": "vision-model", "name": "vision-model", "supports_images": true}},
		}
		fake, _ := provs["fake"].(map[string]any)
		if fake != nil {
			if models, ok := fake["models"].([]any); ok && len(models) > 0 {
				if m0, ok := models[0].(map[string]any); ok {
					m0["supports_images"] = mainSupportsImages
				}
			}
		}
		cfg["agent_vision_model"] = map[string]any{"provider": "vis", "model": "vision-model"}
	})
}

// captureLLM 是一个记录请求体的假 LLM（流式返回固定文本）。
type captureLLM struct {
	srv    *httptest.Server
	reply  string
	mu     sync.Mutex
	bodies []string
}

func newCaptureLLM(t *testing.T, reply string) *captureLLM {
	t.Helper()
	c := &captureLLM{reply: reply}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw []byte
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Body.Read(buf)
			if n > 0 {
				raw = append(raw, buf[:n]...)
			}
			if err != nil {
				break
			}
		}
		c.mu.Lock()
		c.bodies = append(c.bodies, string(raw))
		c.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		payload, _ := json.Marshal(map[string]any{
			"id": "x", "object": "chat.completion.chunk", "created": 1, "model": "m",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": c.reply}, "finish_reason": nil}},
		})
		fmt.Fprintf(w, "data: %s\n\n", payload)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *captureLLM) requests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.bodies...)
}

// TestVisionDescribeRequestContract 校验描述请求逐字契约。
func TestVisionDescribeRequestContract(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	vis := newCaptureLLM(t, "  一个小绿点。\n")
	addVisionProvider(t, vis.srv.URL, false)
	ws := newStageWorkspace(t, s, workdir)

	dataURL := "data:image/png;base64," + tinyPNGBase64
	desc, err := ws.describeImage(context.Background(), dataURL, "这是什么？")
	if err != nil {
		t.Fatalf("describeImage: %v", err)
	}
	if desc != "一个小绿点。" {
		t.Fatalf("描述未 trim: %q", desc)
	}

	reqs := vis.requests()
	if len(reqs) != 1 {
		t.Fatalf("期望 1 次视觉请求，实际 %d", len(reqs))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(reqs[0]), &body); err != nil {
		t.Fatalf("解析请求体: %v", err)
	}
	if body["model"] != "vision-model" {
		t.Errorf("model=%v，期望 vision-model", body["model"])
	}
	if body["stream"] != true {
		t.Errorf("stream 应为 true")
	}
	for _, k := range []string{"tools", "max_tokens", "temperature"} {
		if _, exists := body[k]; exists {
			t.Errorf("描述请求不应带 %s", k)
		}
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages 数 %d，期望 2", len(msgs))
	}
	sys, _ := msgs[0].(map[string]any)
	if sys["role"] != "system" || sys["content"] != visionSystemPrompt {
		t.Errorf("system 消息不符: %v", sys)
	}
	user, _ := msgs[1].(map[string]any)
	parts, _ := user["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("user content 段数 %d，期望 2", len(parts))
	}
	p0, _ := parts[0].(map[string]any)
	if p0["type"] != "text" || p0["text"] != "[提示: 这是什么？]\n描述图片内容" {
		t.Errorf("文本段不符: %v", p0)
	}
	p1, _ := parts[1].(map[string]any)
	imgURL, _ := p1["image_url"].(map[string]any)
	if p1["type"] != "image_url" || imgURL["url"] != dataURL {
		t.Errorf("图片段不符: %v", p1)
	}
}

// TestVisionSystemInfoSuccess 校验成功注入格式与附件落盘。
func TestVisionSystemInfoSuccess(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	vis := newCaptureLLM(t, "一个小绿点。")
	addVisionProvider(t, vis.srv.URL, false)
	ws := newStageWorkspace(t, s, workdir)

	atts := []Attachment{{FileName: "shot.png", MimeType: "image/png", Content: tinyPNGBase64}}
	block := ws.imageSystemInfo(context.Background(), "这张图里有什么？", atts)
	if !strings.HasPrefix(block, "\n\n<system_info>\n- 附件 'shot.png'（image/png，路径: ") {
		t.Fatalf("注入块前缀不符: %q", block)
	}
	if !strings.HasSuffix(block, "）: 图片内容描述: 一个小绿点。\n</system_info>\n") {
		t.Fatalf("注入块尾缀不符: %q", block)
	}
	path := block[strings.Index(block, "路径: ")+len("路径: ") : strings.Index(block, "）: 图片内容描述")]
	if !strings.Contains(strings.ReplaceAll(path, "/", "\\"), "attachments") {
		t.Errorf("附件路径未落在 attachments 目录: %s", path)
	}
	data, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatalf("附件未落盘: %v", err)
	}
	if len(data) == 0 || data[0] != 0x89 {
		t.Errorf("落盘的附件不是 PNG")
	}
}

// TestVisionSystemInfoFailure 校验视觉调用失败时的告警行。
func TestVisionSystemInfoFailure(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	addVisionProvider(t, "http://127.0.0.1:1", false)
	ws := newStageWorkspace(t, s, workdir)

	atts := []Attachment{{FileName: "shot.png", MimeType: "image/png", Content: tinyPNGBase64}}
	block := ws.imageSystemInfo(context.Background(), "这张图里有什么？", atts)
	if !strings.Contains(block, "⚠ 附件 'shot.png' 图片识别失败（多模态模型调用失败: request failed:") {
		t.Fatalf("失败文案不符: %q", block)
	}
	if !strings.Contains(block, "请直接告知用户图片识别服务暂不可用，建议重新截图上传后重试，不要尝试用工具读取该图片。") {
		t.Fatalf("失败提示句不符: %q", block)
	}
}

// TestVisionCacheKeyedByPrompt 校验同图同问题只描述一次，换了问题重新描述。
func TestVisionCacheKeyedByPrompt(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	vis := newCaptureLLM(t, "描述内容")
	addVisionProvider(t, vis.srv.URL, false)
	ws := newStageWorkspace(t, s, workdir)

	atts := []Attachment{{FileName: "a.png", MimeType: "image/png", Content: tinyPNGBase64}}
	for i := 0; i < 2; i++ {
		if block := ws.imageSystemInfo(context.Background(), "同一个问题", atts); block == "" {
			t.Fatal("注入块为空")
		}
	}
	if got := len(vis.requests()); got != 1 {
		t.Fatalf("同问题应只调 1 次，实际 %d", got)
	}
	_ = ws.imageSystemInfo(context.Background(), "换一个问题", atts)
	if got := len(vis.requests()); got != 2 {
		t.Fatalf("换问题应重新描述（共 2 次），实际 %d", got)
	}
}

// TestVisionSkipsWhenMainSupportsImages 校验主模型能看图时不做视觉桥。
func TestVisionSkipsWhenMainSupportsImages(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	vis := newCaptureLLM(t, "不该被调用")
	addVisionProvider(t, vis.srv.URL, true)
	ws := newStageWorkspace(t, s, workdir)

	atts := []Attachment{{FileName: "shot.png", MimeType: "image/png", Content: tinyPNGBase64}}
	if block := ws.imageSystemInfo(context.Background(), "看图", atts); block != "" {
		t.Fatalf("主模型支持图片时不应注入文字，实际 %q", block)
	}
	if got := len(vis.requests()); got != 0 {
		t.Fatalf("不应调用视觉模型，实际 %d 次", got)
	}
}

// TestVisionEndToEndTextOnlyModel 校验真实轮次：主模型收到 <system_info> 块且无 image_url，
// 而落库的消息里保留原始 prompt。
func TestVisionEndToEndTextOnlyModel(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	_ = s
	mainLLM := newCaptureLLM(t, "收到图片。（结束）")
	vis := newCaptureLLM(t, "一张 1x1 的图片。")
	patchProviderBaseURL(t, mainLLM.srv.URL)
	addVisionProvider(t, vis.srv.URL, false)

	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	if st, body := doJSON(t, hc, base, "POST", wsPath+"/agent/init", nil); st != 200 {
		t.Fatalf("agent init: %d %s", st, body)
	}
	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent", map[string]any{
		"session_id": sid,
		"prompt":     "这张图里有什么？",
		"attachments": []any{map[string]any{
			"file_name": "shot.png", "mime_type": "image/png", "content": tinyPNGBase64,
		}},
	})
	if status != 202 {
		t.Fatalf("发送: %d %s", status, data)
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		_, raw := doJSON(t, hc, base, "GET", wsPath+"/sessions/"+sid+"/messages", nil)
		var msgs []Message
		_ = json.Unmarshal(raw, &msgs)
		done := false
		for _, m := range msgs {
			if m.Role != "assistant" {
				continue
			}
			for _, p := range m.Parts {
				if p.Type == "finish" {
					done = true
				}
			}
		}
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	if got := len(vis.requests()); got != 1 {
		t.Fatalf("视觉调用次数 %d，期望 1", got)
	}
	reqs := mainLLM.requests()
	if len(reqs) == 0 {
		t.Fatal("主模型未收到请求")
	}
	joined := strings.Join(reqs, "\n")
	if strings.Contains(joined, "image_url") {
		t.Fatal("纯文本主模型不应收到 image_url")
	}
	if !strings.Contains(joined, "system_info") || !strings.Contains(joined, "图片内容描述: 一张 1x1 的图片。") {
		t.Fatal("主模型请求里缺少 system_info 描述块")
	}

	// 落库的消息保持原始 prompt（<system_info> 不持久化）
	_, raw := doJSON(t, hc, base, "GET", wsPath+"/sessions/"+sid+"/messages", nil)
	var msgs []Message
	_ = json.Unmarshal(raw, &msgs)
	found := false
	for _, m := range msgs {
		if m.Role != "user" {
			continue
		}
		for _, p := range m.Parts {
			if p.Type == "text" {
				txt, _ := p.Data["text"].(string)
				if strings.Contains(txt, "<system_info>") {
					t.Fatalf("system_info 不应落库: %q", txt)
				}
				if txt == "这张图里有什么？" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatal("未找到原始 prompt 的 text part")
	}
}

// TestViewImageBridge 校验 view 读图片时的视觉桥与失败文案。
func TestViewImageBridge(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	vis := newCaptureLLM(t, "一张白色小图。")
	addVisionProvider(t, vis.srv.URL, false)
	ws := newStageWorkspace(t, s, workdir)
	tc := newToolCtx(ws)

	png, _ := filepath.Abs(filepath.Join(workdir, "shot.png"))
	data, err := base64.StdEncoding.DecodeString(tinyPNGBase64)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(png, data, 0o644); err != nil {
		t.Fatal(err)
	}

	out, isErr := toolView.Run(tc, map[string]any{"file_path": "shot.png"})
	if isErr {
		t.Fatalf("view 图片应成功: %s", out)
	}
	if !strings.Contains(out, "[Image: 一张白色小图。]") {
		t.Fatalf("view 未返回图片描述: %q", out)
	}

	// 换成不可达的视觉模型：文案应为原版同形
	addVisionProvider(t, "http://127.0.0.1:1", false)
	ws2 := newStageWorkspace(t, s, workdir)
	tc2 := newToolCtx(ws2)
	out, isErr = toolView.Run(tc2, map[string]any{"file_path": "shot.png"})
	if !isErr {
		t.Fatalf("视觉桥失败时 view 应报错: %q", out)
	}
	if !strings.HasPrefix(out, "Image cannot be read as text: the active model does not support images and the vision bridge failed:") {
		t.Fatalf("失败文案不符: %q", out)
	}
}
