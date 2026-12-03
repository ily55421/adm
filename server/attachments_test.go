package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Stage 10 测试：附件说明（附件行 / 已附加文件提示 / <file> 路径块）与模型生成的会话标题。
// 期望值逐字取自原版 0.4.7 的假 LLM 抓包（doc/adm-server-embedded-parity.md §5.9），路径用真实落盘路径回代。

const (
	notesTxtB64 = "aGVsbG8gYXR0YWNobWVudAo=" // "hello attachment\n"
	binB64      = "AQIDBAUGBwg="
	binLine     = "⚠ 附件 'data.bin'（application/octet-stream）暂不支持：view 只能读文本与图片（PNG/JPEG/GIF/WebP/BMP），该格式无法读取。请直接告知用户此附件无法分析，不要尝试用工具读取。"
)

func textLine(path string) string {
	return "- 附件 'notes.txt'（text/plain，路径: " + path + "）: 用 view 工具分段读取（可用 offset/limit 控制行范围），不要一次读完整个文件。"
}

func textAttachment(name, mime, b64 string) Attachment {
	return Attachment{FileName: name, MimeType: mime, Content: b64}
}

var reAttPath = regexp.MustCompile(`路径: ([^）\n]+)）`)

func TestNDJSONAttachmentIsSavedAsReadableText(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	for _, mime := range []string{"application/x-ndjson", "application/ndjson", "application/jsonl", "application/json"} {
		if !isTextAttachment(mime) {
			t.Errorf("%s is not accepted as text", mime)
		}
	}
	content := "{\"level\":\"error\"}\n{\"level\":\"warn\"}\n"
	b64 := base64.StdEncoding.EncodeToString([]byte(content))
	notes := ws.buildAttachmentNotes(context.Background(), "分析日志", []Attachment{textAttachment("events.jsonl", "application/x-ndjson", b64)})
	m := reAttPath.FindStringSubmatch(notes.infoBlock)
	if m == nil || !strings.Contains(notes.infoBlock, "events.jsonl") || !strings.Contains(notes.infoBlock, "用 view 工具分段读取") {
		t.Fatalf("JSONL attachment was not described as readable text: %s", notes.infoBlock)
	}
	got, err := os.ReadFile(filepath.FromSlash(m[1]))
	if err != nil || string(got) != content {
		t.Fatalf("saved NDJSON = %q, err=%v", got, err)
	}
}

// TestAttachmentNotesTextAndBinary：文本 + 二进制附件 → 附件行、「已附加文件」提示、内容留空的 <file> 路径块。
func TestAttachmentNotesTextAndBinary(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	atts := []Attachment{
		textAttachment("notes.txt", "text/plain", notesTxtB64),
		textAttachment("data.bin", "application/octet-stream", binB64),
	}
	notes := ws.buildAttachmentNotes(context.Background(), "看一下这两个附件", atts)

	m := reAttPath.FindStringSubmatch(notes.infoBlock)
	if m == nil {
		t.Fatalf("附件行里没有路径:\n%s", notes.infoBlock)
	}
	p := m[1]
	if strings.Contains(p, "\\") {
		t.Errorf("<system_info> 里的路径应为正斜杠: %s", p)
	}
	raw, err := os.ReadFile(filepath.FromSlash(p))
	if err != nil || string(raw) != "hello attachment\n" {
		t.Errorf("落盘内容 = %q, %v", raw, err)
	}
	wantInfo := "<system_info>\n" + textLine(p) + "\n" + binLine + "\n</system_info>"
	wantNotice := "\n\n" + wantInfo + "\n" + attachedFilesNotice + "\n<file path='" + filepath.FromSlash(p) + "'>\n\n\n\n</file>\n"
	if notes.infoBlock != wantInfo {
		t.Errorf("infoBlock =\n%q\nwant\n%q", notes.infoBlock, wantInfo)
	}
	if notes.notice != wantNotice {
		t.Errorf("notice =\n%q\nwant\n%q", notes.notice, wantNotice)
	}
}

// TestAttachmentNotesTextBeforeImage：文本 + 图片混合时文本行排在图片行之前（原版实测顺序，与发送顺序无关）。
func TestAttachmentNotesTextBeforeImage(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	vis := newCaptureLLM(t, "一个小点。")
	addVisionProvider(t, vis.srv.URL, false)
	ws := newStageWorkspace(t, s, workdir)
	atts := []Attachment{
		textAttachment("dot.png", "image/png", tinyPNGBase64),
		textAttachment("notes.txt", "text/plain", notesTxtB64),
	}
	notes := ws.buildAttachmentNotes(context.Background(), "这张图和这个文本说了什么", atts)

	lines := strings.Split(notes.infoBlock, "\n")
	if len(lines) != 4 || lines[0] != "<system_info>" || lines[3] != "</system_info>" {
		t.Fatalf("附件块形态异常:\n%s", notes.infoBlock)
	}
	if !strings.HasPrefix(lines[1], "- 附件 'notes.txt'（text/plain，路径: ") {
		t.Errorf("第 1 行应是文本附件: %q", lines[1])
	}
	if !strings.HasPrefix(lines[2], "- 附件 'dot.png'（image/png，路径: ") || !strings.HasSuffix(lines[2], "图片内容描述: 一个小点。") {
		t.Errorf("第 2 行应是图片描述: %q", lines[2])
	}
	if !strings.Contains(notes.notice, "\n"+attachedFilesNotice+"\n<file path='") {
		t.Errorf("notice 缺少已附加文件提示或 <file> 块:\n%s", notes.notice)
	}
	if n := len(vis.requests()); n != 1 {
		t.Errorf("视觉调用 %d 次，期望 1", n)
	}
}

// TestAttachmentNotesEdgeCases：只有不支持的二进制附件时只有附件行；没有附件时全空。
func TestAttachmentNotesEdgeCases(t *testing.T) {
	s, workdir, _, _, closeFn := newTestServer(t)
	defer closeFn()
	ws := newStageWorkspace(t, s, workdir)
	notes := ws.buildAttachmentNotes(context.Background(), "x", []Attachment{
		textAttachment("data.bin", "application/octet-stream", binB64),
	})
	if want := "<system_info>\n" + binLine + "\n</system_info>"; notes.infoBlock != want || notes.notice != "\n\n"+want+"\n" {
		t.Errorf("只有二进制附件时 notes = %+v", notes)
	}
	if notes := ws.buildAttachmentNotes(context.Background(), "x", nil); notes.infoBlock != "" || notes.notice != "" {
		t.Errorf("没有附件时应为空，得到 %+v", notes)
	}
}

// TestTitleRequestShape：标题请求的 system / user 逐字（原版实测），以及回复整理规则。
func TestTitleRequestShape(t *testing.T) {
	const wantSystem = "You will generate a short title based on the first message a user begins a conversation with.\r\n" +
		"\r\n<rules>\r\n" +
		"- Keep the title in the same language that the user wrote their message in.\r\n" +
		"- Ensure it is not more than 50 characters long.\r\n" +
		"- The title should be a summary of the user's message.\r\n" +
		"- It should be one line long.\r\n" +
		"- Do not use quotes or colons.\r\n" +
		"- The entire text you return will be used as the title.\r\n" +
		"- Never return anything that is more than one sentence (one line) long.\r\n" +
		"</rules>\r\n\n \r\n</think>"
	if titleSystemPrompt != wantSystem {
		t.Errorf("标题 system 提示词被改动:\n%q", titleSystemPrompt)
	}
	info := "<system_info>\n" + textLine("/w/notes.txt") + "\n</system_info>"
	want := "Generate a concise title for the following content:\n\n看一下这两个附件\n\n" + info + "\n </think>\n\n</think>"
	if got := titleRequestUser("看一下这两个附件", info); got != want {
		t.Errorf("带附件的 user =\n%q\nwant\n%q", got, want)
	}
	if got, want := titleRequestUser("你好", ""), "Generate a concise title for the following content:\n\n你好\n </think>\n\n</think>"; got != want {
		t.Errorf("无附件的 user = %q, want %q", got, want)
	}
	for in, want := range map[string]string{"  审阅附件\n第二行  ": "审阅附件", "\r\n\r\n": "", "ok": "ok"} {
		if got := titleFromReply(in); got != want {
			t.Errorf("titleFromReply(%q) = %q, want %q", in, got, want)
		}
	}
}

type capturedRequest struct {
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
	Tools       []json.RawMessage `json:"tools"`
	MaxTokens   *int64            `json:"max_tokens"`
	Stream      bool              `json:"stream"`
	Temperature *float64          `json:"temperature"`
}

func startTurnWithAttachments(t *testing.T, hc *http.Client, base, workdir, prompt string) (wsPath, sid string) {
	t.Helper()
	wsPath = newMCPTestWorkspace(t, hc, base, workdir)
	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid = mustID(t, string(data))
	if st, body := doJSON(t, hc, base, "POST", wsPath+"/agent/init", nil); st != 200 {
		t.Fatalf("agent init: %d %s", st, body)
	}
	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent", map[string]any{
		"session_id": sid,
		"prompt":     prompt,
		"attachments": []any{
			map[string]any{"file_name": "notes.txt", "mime_type": "text/plain", "content": notesTxtB64},
			map[string]any{"file_name": "data.bin", "mime_type": "application/octet-stream", "content": binB64},
		},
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
			return wsPath, sid
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func sessionTitle(t *testing.T, hc *http.Client, base, wsPath, sid string) string {
	t.Helper()
	_, raw := doJSON(t, hc, base, "GET", wsPath+"/sessions/"+sid, nil)
	var sess struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(raw, &sess); err != nil {
		t.Fatalf("读会话: %v (%s)", err, raw)
	}
	return sess.Title
}

func waitForSessionTitle(t *testing.T, hc *http.Client, base, wsPath, sid, want string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := sessionTitle(t, hc, base, wsPath, sid)
		if got == want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestAttachmentNotesEndToEnd：真实轮次里标题请求与主请求的用户消息逐字符合原版形态，标题取模型回复，
// 落库的消息不含 <system_info>。
func TestAttachmentNotesEndToEnd(t *testing.T) {
	_, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	mainLLM := newCaptureLLM(t, "  审阅两个附件  ")
	patchProviderBaseURL(t, mainLLM.srv.URL)

	wsPath, sid := startTurnWithAttachments(t, hc, base, workdir, "看一下这两个附件")
	waitForSessionTitle(t, hc, base, wsPath, sid, "审阅两个附件")

	var titleReq, mainReq *capturedRequest
	for _, raw := range mainLLM.requests() {
		var r capturedRequest
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatalf("请求体不是 JSON: %q (%v)", raw, err)
		}
		switch {
		case len(r.Tools) == 0 && r.MaxTokens != nil && *r.MaxTokens == 40:
			titleReq = &r
		case len(r.Tools) > 0 && mainReq == nil:
			mainReq = &r
		}
	}
	if titleReq == nil || mainReq == nil {
		t.Fatalf("没有抓到标题请求或主请求（共 %d 条）", len(mainLLM.requests()))
	}

	// 标题请求：两条消息、system 逐字、流式、无 temperature、user 只带附件行块
	if len(titleReq.Messages) != 2 || titleReq.Messages[0].Role != "system" || titleReq.Messages[0].Content != titleSystemPrompt {
		t.Errorf("标题请求的 system 不符:\n%+v", titleReq.Messages)
	}
	if !titleReq.Stream || titleReq.Temperature != nil {
		t.Errorf("标题请求应为流式且不带 temperature: stream=%v temperature=%v", titleReq.Stream, titleReq.Temperature)
	}
	m := reAttPath.FindStringSubmatch(titleReq.Messages[1].Content)
	if m == nil || titleReq.Messages[1].Role != "user" {
		t.Fatalf("标题请求的 user 里没有附件路径:\n%s", titleReq.Messages[1].Content)
	}
	p := m[1]
	wantTitleUser := titleRequestUser("看一下这两个附件", "<system_info>\n"+textLine(p)+"\n"+binLine+"\n</system_info>")
	if titleReq.Messages[1].Content != wantTitleUser {
		t.Errorf("标题请求的 user =\n%q\nwant\n%q", titleReq.Messages[1].Content, wantTitleUser)
	}

	// 主请求：本轮用户消息 = 提示词 + 附件行块 + 已附加文件提示 + <file> 路径块
	last := mainReq.Messages[len(mainReq.Messages)-1]
	wantMain := "看一下这两个附件\n\n<system_info>\n" + textLine(p) + "\n" + binLine + "\n</system_info>\n" +
		attachedFilesNotice + "\n<file path='" + filepath.FromSlash(p) + "'>\n\n\n\n</file>\n"
	if last.Role != "user" || last.Content != wantMain {
		t.Errorf("主请求的本轮 user =\n%q\nwant\n%q", last.Content, wantMain)
	}

	if got := sessionTitle(t, hc, base, wsPath, sid); got != "审阅两个附件" {
		t.Errorf("标题 = %q, want 审阅两个附件", got)
	}

	_, raw := doJSON(t, hc, base, "GET", wsPath+"/sessions/"+sid+"/messages", nil)
	var msgs []Message
	_ = json.Unmarshal(raw, &msgs)
	for _, msg := range msgs {
		if msg.Role != "user" {
			continue
		}
		for _, part := range msg.Parts {
			if strings.Contains(fmt.Sprint(part.Data), "system_info") {
				t.Errorf("落库的用户消息不应包含 <system_info>: %v", part.Data)
			}
		}
	}
}

// TestTitleFallsBackWhenLLMFails：标题请求失败时保留提示词首行的截断标题。
func TestTitleFallsBackWhenLLMFails(t *testing.T) {
	_, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer fail.Close()
	patchProviderBaseURL(t, fail.URL)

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
		"session_id": sid, "prompt": "请帮我看一下附件",
		"attachments": []any{
			map[string]any{"file_name": "notes.txt", "mime_type": "text/plain", "content": notesTxtB64},
		},
	})
	if status != 202 {
		t.Fatalf("发送: %d %s", status, data)
	}
	// 模型 500：标题请求立即失败，轮次随即 failRun（失败轮次没有 finish part，不能等轮次结束）
	time.Sleep(1500 * time.Millisecond)
	if got := sessionTitle(t, hc, base, wsPath, sid); got != "请帮我看一下附件" {
		t.Errorf("模型失败时标题 = %q, want 请帮我看一下附件", got)
	}
}
