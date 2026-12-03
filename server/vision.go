package server

// Stage 7：vision 图片描述链路（原版 `internal/vision.Describe` + `agent.describeImages`）。
//
// 契约全部取自原版实测（隔离实例 + 双端口假 LLM 抓包，2026-11-26，见
// doc/adm-server-embedded-parity.md §5.6）：
//   - 配置键是**顶层** `agent_vision_model`（{"provider":…,"model":…}）；嵌在 model 里原版会忽略。
//   - 描述请求：system = "只输出简洁纯文本图片描述，不加 markdown/对话/反问。"；
//     user = [{text: "[提示: <用户原话>]\n描述图片内容"}, {image_url: {url: data:…;base64,…}}]；
//     不带 tools / max_tokens / temperature，stream=true（stream_options.include_usage）。
//   - 成功时把图片替成一行文字，追加在用户消息末尾：
//     "\n\n<system_info>\n- 附件 '<name>'（<mime>，路径: <abs>）: 图片内容描述: <desc>\n</system_info>\n"
//   - 失败时同一位置换告警行：
//     "⚠ 附件 '<name>' 图片识别失败（<err>）。请直接告知用户图片识别服务暂不可用，建议重新截图上传后重试，不要尝试用工具读取该图片。"
//   - 该块只对“带附件的这一轮”生效，不写进消息，也不在后续轮次的同一消息上重复。

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// visionSystemPrompt 逐字取自原版描述请求的 system 消息。
	visionSystemPrompt = "只输出简洁纯文本图片描述，不加 markdown/对话/反问。"
	// visionPromptSuffix 逐字取自原版描述请求的 user 文本尾部。
	visionPromptSuffix = "描述图片内容"
	// visionCacheLimit 限制进程内描述缓存的条数（避免无界增长）。
	visionCacheLimit = 64
	// visionDescRunes 限制单条描述的长度（防止模型狂输出撞爆上下文）。
	visionDescRunes = 2000
)

// visionState 是一个工作区的图片描述缓存。
//
// 键 = 图片内容 + 本轮用户原话的 SHA-256：同一轮内多个步骤只描述一次（原版实测如此），
// 但换了问题会重新描述（避免把上一个问题的答案当成事实注入）。
type visionState struct {
	mu    sync.Mutex
	cache map[string]string
	order []string
}

func newVisionState() *visionState {
	return &visionState{cache: map[string]string{}}
}

// get / put 是带上限的简单 FIFO 缓存。
func (v *visionState) get(key string) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	s, ok := v.cache[key]
	return s, ok
}

func (v *visionState) put(key, val string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, exists := v.cache[key]; !exists {
		v.order = append(v.order, key)
	}
	v.cache[key] = val
	for len(v.order) > visionCacheLimit {
		old := v.order[0]
		v.order = v.order[1:]
		delete(v.cache, old)
	}
}

// visionTarget 解析顶层 agent_vision_model，返回 provider 与模型 id。
// 未配置或 provider 缺 base_url 时返回 false（此时不做视觉桥）。
func (ws *workspace) visionTarget() (Provider, string, bool) {
	m := ws.config.Merged()
	raw, ok := m["agent_vision_model"].(map[string]any)
	if !ok {
		return Provider{}, "", false
	}
	providerID, _ := raw["provider"].(string)
	modelID, _ := raw["model"].(string)
	if providerID == "" || modelID == "" {
		return Provider{}, "", false
	}
	prov, _, ok := ws.config.FindModel(providerID, modelID)
	if !ok || prov.BaseURL == "" {
		return Provider{}, "", false
	}
	return prov, modelID, true
}

// activeModelSupportsImages 报告当前主模型是否直接收图。
func (ws *workspace) activeModelSupportsImages() bool {
	sel := ws.config.Selected()
	_, info, ok := ws.config.FindModel(sel.Provider, sel.Model)
	return ok && info.SupportsImages
}

// describeImage 调多模态模型，返回纯文本描述。
func (ws *workspace) describeImage(ctx context.Context, dataURL, prompt string) (string, error) {
	prov, model, ok := ws.visionTarget()
	if !ok {
		return "", fmt.Errorf("未配置 agent_vision_model")
	}
	llm := NewLLMClientWithProxy(prov.BaseURL, prov.APIKey, model, agentProxyURL(ws.config))
	msgs := []LLMMessage{
		{Role: "system", Content: visionSystemPrompt},
		{Role: "user", Content: []map[string]any{
			{"type": "text", "text": "[提示: " + prompt + "]\n" + visionPromptSuffix},
			{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
		}},
	}
	var b strings.Builder
	if _, _, err := llm.Stream(ctx, msgs, LLMOptions{}, func(d StreamDelta) error {
		b.WriteString(d.Content)
		return nil
	}); err != nil {
		return "", fmt.Errorf("多模态模型调用失败: request failed: %s", trimLLMErr(err))
	}
	desc := strings.TrimSpace(b.String())
	if desc == "" {
		return "", fmt.Errorf("多模态模型调用失败: 模型没有返回图片描述")
	}
	return truncateRunes(desc, visionDescRunes), nil
}

// trimLLMErr 去掉本地客户端的错误前缀，使文案与原版（“request failed: …”）一致。
func trimLLMErr(err error) string {
	s := err.Error()
	s = strings.TrimPrefix(s, "LLM 请求失败: ")
	return s
}

// describeImageCached 带缓存版本（同图片 + 同提问只描一次）。
func (ws *workspace) describeImageCached(ctx context.Context, dataURL, prompt string) (string, error) {
	if ws.vision == nil {
		return ws.describeImage(ctx, dataURL, prompt)
	}
	sum := sha256.Sum256([]byte(dataURL + "\x00" + prompt))
	key := fmt.Sprintf("%x", sum)
	if s, ok := ws.vision.get(key); ok {
		return s, nil
	}
	desc, err := ws.describeImage(ctx, dataURL, prompt)
	if err != nil {
		return "", err
	}
	ws.vision.put(key, desc)
	return desc, nil
}

// attachmentDataURL 把附件转成 data URL（无内联内容时从磁盘读）。
func (ws *workspace) attachmentDataURL(att Attachment) (string, bool) {
	mime := att.MimeType
	if mime == "" {
		mime = "application/octet-stream"
	}
	if att.Content != "" {
		return "data:" + mime + ";base64," + att.Content, true
	}
	if att.FilePath != "" {
		if data, err := os.ReadFile(att.FilePath); err == nil {
			return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), true
		}
	}
	return "", false
}

// saveAttachment 把附件落盘到 <dataDir>/attachments/<uuid>/<name>（与原版同形）。
// 返回给模型看的绝对路径（正斜杠）；写失败时回退到客户端给的路径。
func (ws *workspace) saveAttachment(att Attachment) string {
	name := att.FileName
	if name == "" && att.FilePath != "" {
		name = filepath.Base(att.FilePath)
	}
	if name == "" {
		name = "attachment"
	}
	if att.Content != "" {
		dir := filepath.Join(ws.dataDir, "attachments", randUUID())
		if err := os.MkdirAll(dir, 0o755); err == nil {
			dst := filepath.Join(dir, name)
			data, derr := base64.StdEncoding.DecodeString(att.Content)
			if derr == nil {
				if werr := os.WriteFile(dst, data, 0o644); werr == nil {
					return strings.ReplaceAll(dst, "\\", "/")
				}
			}
		}
	}
	if att.FilePath != "" {
		return strings.ReplaceAll(att.FilePath, "\\", "/")
	}
	return name
}

// hasImageAttachment 报告是否存在图片附件。
func hasImageAttachment(atts []Attachment) bool {
	for _, a := range atts {
		if strings.HasPrefix(a.MimeType, "image/") {
			return true
		}
	}
	return false
}

// imageSystemInfo 为带图片附件的用户消息生成 <system_info> 块。
// 返回空串表示无需注入（无图片附件，或主模型自己能看图）。
func (ws *workspace) imageSystemInfo(ctx context.Context, prompt string, atts []Attachment) string {
	if !hasImageAttachment(atts) {
		return ""
	}
	if ws.activeModelSupportsImages() {
		return ""
	}
	var lines []string
	for _, att := range atts {
		if !strings.HasPrefix(att.MimeType, "image/") {
			continue
		}
		lines = append(lines, ws.imageAttachmentLine(ctx, att, prompt))
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n\n<system_info>\n" + strings.Join(lines, "\n") + "\n</system_info>\n"
}

// describeImageFile 是 view / 附件工具路径共用的“看图”入口。
// 失败时返回原版同形文案（Image cannot be read as text: …）。
func (ws *workspace) describeImageFile(ctx context.Context, absPath, prompt string) (string, error) {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", absPath, err)
	}
	mime := imageMimeByExt(absPath)
	dataURL := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
	if prompt == "" {
		prompt = "这个文件的内容"
	}
	return ws.describeImageCached(ctx, dataURL, prompt)
}

// imageMimeByExt 按后缀推断图片 MIME 类型。
func imageMimeByExt(p string) string {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	default:
		return "application/octet-stream"
	}
}

// isImagePath 按后缀判定是否图片文件。
func isImagePath(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

// applyTurnNote 把 <system_info> 块追加到本轮最后一条 user 消息的文本末尾。
// 只改请求形态，不写回数据库（原版实测也不持久化该块）。
func applyTurnNote(msgs []LLMMessage, note string) {
	if note == "" || len(msgs) == 0 {
		return
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "user" {
			continue
		}
		switch c := msgs[i].Content.(type) {
		case string:
			msgs[i].Content = c + note
		case []map[string]any:
			for j := len(c) - 1; j >= 0; j-- {
				if t, ok := c[j]["text"].(string); ok {
					c[j]["text"] = t + note
					return
				}
			}
		}
		return
	}
}
