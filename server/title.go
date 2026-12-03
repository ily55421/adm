package server

import (
	"context"
	"strings"
	"time"
)

// 会话标题：首轮由一次独立的模型请求生成（原版 0.4.7 实测，2026-11-26 隔离实例 + 假 LLM 抓包，
// 原文见 doc/adm-server-embedded-parity.md §5.9）。请求不带 tools / temperature，max_tokens=40，流式，
// user 只带附件说明的 <system_info> 块。提示词首尾的空行、空格与 </think> 是原版模板拼接的原样，逐字保留。
// 无附件时的 user 形态未取证（实测样本都带附件），按「不含附件块」处理。

const (
	titleSystemPrompt = "You will generate a short title based on the first message a user begins a conversation with.\r\n" +
		"\r\n" +
		"<rules>\r\n" +
		"- Keep the title in the same language that the user wrote their message in.\r\n" +
		"- Ensure it is not more than 50 characters long.\r\n" +
		"- The title should be a summary of the user's message.\r\n" +
		"- It should be one line long.\r\n" +
		"- Do not use quotes or colons.\r\n" +
		"- The entire text you return will be used as the title.\r\n" +
		"- Never return anything that is more than one sentence (one line) long.\r\n" +
		"</rules>\r\n\n \r\n</think>"
	titleUserPrefix = "Generate a concise title for the following content:\n\n"
	titleUserSuffix = "\n </think>\n\n</think>"
	titleMaxTokens  = 40
	titleTimeout    = 30 * time.Second
)

// titleRequestUser 拼出标题请求的 user 消息。
func titleRequestUser(prompt, infoBlock string) string {
	user := titleUserPrefix + prompt
	if infoBlock != "" {
		user += "\n\n" + infoBlock
	}
	return user + titleUserSuffix
}

// titleFromReply 把模型回复整理成标题：去首尾空白、只取第一行（原版把返回文本直接当标题）。
func titleFromReply(reply string) string {
	line := strings.TrimSpace(reply)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	return line
}

// refineTitleWithLLM 用独立限时请求生成会话标题；它只负责启动后台任务，不阻塞主对话。
// 只在标题仍是提示词兜底值时启动，并在写入时再次条件校验，避免覆盖用户重命名。
func (ws *workspace) refineTitleWithLLM(_ context.Context, llm *LLMClient, sessionID, prompt, infoBlock string, publish func()) {
	fallbackTitle := firstLine(prompt, 60)
	for _, r := range fallbackTitle {
		if r < 0x20 {
			fallbackTitle = strings.TrimSpace(strings.ReplaceAll(fallbackTitle, string(r), ""))
		}
	}
	if fallbackTitle == "" {
		return
	}
	current, err := ws.store.GetSession(sessionID)
	if err != nil || current.Title != fallbackTitle {
		return
	}
	go func() {
		tctx, cancel := context.WithTimeout(context.Background(), titleTimeout)
		defer cancel()
		var sb strings.Builder
		_, _, err := llm.Stream(tctx, []LLMMessage{
			{Role: "system", Content: titleSystemPrompt},
			{Role: "user", Content: titleRequestUser(prompt, infoBlock)},
		}, LLMOptions{MaxTokens: titleMaxTokens}, func(d StreamDelta) error {
			sb.WriteString(d.Content)
			return nil
		})
		if err != nil {
			return
		}
		title := titleFromReply(sb.String())
		if title == "" {
			return
		}
		updated, err := ws.store.UpdateSessionTitleIfMatch(sessionID, fallbackTitle, title)
		if err != nil || !updated {
			return
		}
		if publish != nil {
			publish()
		}
	}()
}
