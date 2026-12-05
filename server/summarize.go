package server

// ===== 摘要压缩（对应原版 agent.Summarize + /agent/sessions/{sid}/summarize）=====
//
// 契约来源（2026-11-26 对原版 admAgent 0.4.7 的实测：隔离实例 + 假 LLM + SSE 抓包）：
//
//	POST /v1/workspaces/{id}/agent/sessions/{sid}/summarize → 200，空响应体
//	  · 会话末尾新增一条 assistant 摘要消息（is_summary_message = 1）
//	  · 旧的被压缩消息只标记 is_compressed = 1，不删除（transcript 仍可回看）
//	  · session.summary_message_id 指向该摘要消息
//	  · session.prompt_tokens / context_tokens 用压缩后的估算值重算
//	  · 摘要消息 parts = [text(pinned 前缀 + 摘要正文), finish(reason=end_turn)]
//	  · 无可压缩内容、或 30s 冷却内重复调用 → 仍 200，但不改变会话
//
// pinned 前缀逐字实测（两处空行、结尾 --- 都在）：
//
//	---
//	## Persistent Anchors (protected, never compress)
//	- [goal] <第一条可压缩 user 文本>
//
//
//	[Session Facts]
//	- Archived: entries #1..#19 (searchable with the recall tool: range:[1,19], expand:[N])
//	---
//
// 摘要正文由两档 LLM 调用拼出（远档 + 近档），中间用 "\n\n\n---\n\n" 连接；两档提示词
// 取自实测请求体（见下面的常量）。同一行重复内容会被去重（标题/分隔符/列表项除外）。
//
// 已知简化（差分不覆盖，见 doc/adm-server-embedded-parity.md §5.3）：
//   - 锚点抽取是确定性关键词规则（原版用 LLM Extractor）；
//   - #N 归档编号与内容持久化在 Store（messages.recall_turn + recall_counters），跨进程重启保持稳定；
//   - 保留尾部条数按 context_window 派生（cw/10000 夹在 2..12；128k 窗口 = 12 条，与实测一致）；
//   - token 重算用本仓库 estimateTokens 近似，不与原版逐字节相等。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// summarizeCooldown 是两次压缩之间的冷却（原版 30s；冷却期内调用按成功 no-op 处理）。
	summarizeCooldown = 30 * time.Second

	// 摘要输出上限按远档/近档与输入体量动态派生。
	summaryMaxTokensFar  = int64(384)
	summaryMaxTokensNear = int64(768)
	summaryMaxTokensCap  = int64(1536)
	// 保留尾部条数的上下限；归档展开上限以字符数限制。
	summaryKeepMin    = 2
	summaryKeepMax    = 12
	recallExpandChars = 4800
)

// summarySystemPrompt 固定摘要结构，六节顺序不可变。
const summarySystemPrompt = `You summarize a conversation so another teammate can continue without asking questions.

Use exactly these six sections, in this order, with these exact headings:

## 固定目标
State the user's goal and any constraints that must not change.

## 已确认
Record confirmed decisions, facts, and rationale. Distinguish facts from assumptions.

## 改动
List files and behavior changed, with important symbols or paths.

## 检查
List checks actually run and their outcomes. Never claim an unrun check passed.

## 死路
Record failed approaches, blockers, and why they failed. Write “无” when none.

## 下一步
Give concrete ordered steps, including the first unfinished step. Write “无” only when complete.

Preserve exact identifiers, paths, errors, and unfinished work. Do not invent facts. Keep each section concise and obey the requested detail tier. No emojis.`

const summaryInstructionBase = `Summarize the conversation using the six required headings and preserve exact decisions, file paths, identifiers, encountered errors, verification evidence, blockers, and the first unfinished next step. Drop verbose tool output and repeated prose.`

const summaryInstructionFar = `档位：远档。强力压缩为可继续工作的耐久事实；保留目标、关键确认、改动结果、重要检查、死路和最少但具体的下一步。`

const summaryInstructionNear = `档位：近档。保留最近工作的细节、最新操作状态、准确路径/符号/错误与尚未完成事项；仍须使用固定六节结构。`

func summaryTokensForBucket(msgs []StoredMessage, instruction string) int64 {
	maxTokens := summaryMaxTokensNear
	if instruction == summaryInstructionFar {
		maxTokens = summaryMaxTokensFar
	}
	chars := 0
	for _, msg := range msgs {
		chars += len(messageText(msg))
	}
	inputTokens := int64(chars / 4)
	if inputTokens > 16000 {
		maxTokens += 512
	} else if inputTokens > 8000 {
		maxTokens += 256
	} else if inputTokens > 4000 {
		maxTokens += 128
	}
	if maxTokens > summaryMaxTokensCap {
		maxTokens = summaryMaxTokensCap
	}
	return maxTokens
}

// 压缩相关的判定错误：都按 200 no-op 处理（与原版 coordinator 行为一致）。
var (
	errSummarizeSkipped = errors.New("summarize skipped: a compaction just ran")
	errSummarizeNothing = errors.New("summarize skipped, nothing older to compress")
	errSessionBusy      = errors.New("session busy")
)

// archivedEntry 是一条被压缩进归档的历史消息（#N 可寻址）。
type archivedEntry struct {
	Turn int
	Role string
	Text string
}

// summarizeState 保存压缩冷却与运行中的手动压缩状态；归档编号和内容持久化在 Store。
type summarizeState struct {
	mu          sync.Mutex
	lastAt      map[string]time.Time
	summarizing map[string]int
}

func newSummarizeState() *summarizeState {
	return &summarizeState{lastAt: map[string]time.Time{}, summarizing: map[string]int{}}
}

// IsSummarizing 把手动压缩也纳入会话忙状态，避免工作区回收提前关闭 SSE。
func (s *summarizeState) IsSummarizing(sessionID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.summarizing[sessionID] > 0
}

func (ws *workspace) sessionBusy(sessionID string) bool {
	return (ws.agent != nil && ws.agent.IsBusy(sessionID)) || (ws.sum != nil && ws.sum.IsSummarizing(sessionID))
}

// ===== HTTP 入口 =====

// handleSummarize 处理 POST /agent/sessions/{sid}/summarize。
func (s *Server) handleSummarize(w http.ResponseWriter, r *http.Request, ws *workspace, sid string) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if _, err := ws.store.GetSession(sid); err != nil {
		// 实测文案：未知会话 → 500 "failed to get session: <err>"
		jsonError(w, http.StatusInternalServerError, "failed to get session: "+err.Error())
		return
	}
	err := ws.summarize(r.Context(), sid)
	switch {
	case err == nil,
		errors.Is(err, errSummarizeSkipped),
		errors.Is(err, errSummarizeNothing):
		w.WriteHeader(http.StatusOK)
	case errors.Is(err, errSessionBusy):
		// 原版返回 ErrSessionBusy；HTTP 状态码未在实测中覆盖，按语义取 409。
		jsonError(w, http.StatusConflict, "session busy: an agent run is in progress")
	default:
		jsonError(w, http.StatusInternalServerError, err.Error())
	}
}

// ===== 压缩主流程 =====

// summarize 压缩一个会话：生成摘要消息 → 钉入 pinned 前缀 → 标记旧消息已压缩。
func (ws *workspace) summarize(ctx context.Context, sessionID string) error {
	return ws.summarizeInternal(ctx, sessionID, false)
}

// summarizeInternal 复用摘要流程；allowBusy 供 Agent 主循环在运行中触发自动压缩。
func (ws *workspace) summarizeInternal(ctx context.Context, sessionID string, allowBusy bool) error {
	st := ws.sum
	if st == nil {
		return errSummarizeNothing
	}
	if !allowBusy && ws.agent != nil && ws.agent.IsBusy(sessionID) {
		return errSessionBusy
	}
	// 冷却：先打时间戳再干活（失败路径同样受冷却保护，与原版一致）。
	// 另外登记手动压缩忙状态，供会话列表和 SSE 空闲回收查询。
	st.mu.Lock()
	if last, ok := st.lastAt[sessionID]; ok && time.Since(last) < summarizeCooldown {
		st.mu.Unlock()
		return errSummarizeSkipped
	}
	st.lastAt[sessionID] = time.Now()
	st.summarizing[sessionID]++
	st.mu.Unlock()
	defer func() {
		st.mu.Lock()
		st.summarizing[sessionID]--
		if st.summarizing[sessionID] <= 0 {
			delete(st.summarizing, sessionID)
		}
		st.mu.Unlock()
	}()

	all, err := ws.store.ListMessagesMeta(sessionID)
	if err != nil {
		return err
	}
	working := workingContext(all)
	firstUser := -1
	for i, m := range working {
		if m.Role == "user" && !m.IsSummary {
			firstUser = i
			break
		}
	}
	if firstUser < 0 {
		return errSummarizeNothing
	}
	keep := ws.summaryKeepRecent()
	start := firstUser + 1
	end := len(working) - keep
	if end <= start {
		return errSummarizeNothing
	}
	compressibles := working[start:end]

	// 旧摘要原文搬运（不送 LLM，避免 summary-of-summary 逐轮失真），其余进两档压缩。
	var old, prev []StoredMessage
	for _, m := range compressibles {
		if m.IsSummary {
			prev = append(prev, m)
		} else {
			old = append(old, m)
		}
	}
	if len(old) == 0 {
		return errSummarizeNothing
	}

	sel := ws.config.Selected()
	prov, modelInfo, ok := ws.config.FindModel(sel.Provider, sel.Model)
	if !ok || prov.BaseURL == "" {
		return fmt.Errorf("model %q (provider %q) 未配置或缺少 base_url", sel.Model, sel.Provider)
	}

	// 先建摘要消息并广播 created（与原版 SSE 顺序一致：空 parts 的 assistant 消息先出现）
	summaryMsg, err := ws.store.CreateSummaryMessage(sessionID, sel.Model, sel.Provider)
	if err != nil {
		return err
	}
	ws.broker.Publish("message", "created", summaryMsg)

	llm := NewLLMClientWithProxy(prov.BaseURL, prov.APIKey, sel.Model, agentProxyURL(ws.config))

	var sections []string
	for _, m := range prev {
		if t := stripPinnedBlocks(messageText(m)); t != "" {
			sections = append(sections, dedupeSummaryDigest(t))
		}
	}

	buckets := splitBuckets(old)
	for i, bucket := range buckets {
		instruction := summaryInstructionNear
		if len(buckets) == 2 && i == 0 {
			instruction = summaryInstructionFar
		}
		text, err := summarizeBucket(ctx, llm, bucket, instruction)
		if err != nil {
			// 失败：摘要消息标 finish(error)，不留半成品正文
			failParts := []Part{{Type: "finish", Data: map[string]any{"reason": "error", "time": time.Now().Unix()}}}
			_ = ws.store.UpdateMessageParts(summaryMsg.ID, failParts)
			summaryMsg.Parts = failParts
			ws.broker.Publish("message", "updated", summaryMsg)
			return err
		}
		if t := dedupeSummaryDigest(text); t != "" {
			sections = append(sections, t)
		}
	}
	body := strings.Join(sections, "\n\n\n---\n\n")

	// 归档 + 编号（供 recall 取回；#N 出现在 pinned 前缀里）
	minTurn, maxTurn, err := ws.store.archiveCompressed(sessionID, old)
	if err != nil {
		return err
	}

	anchors := extractAnchors(old)
	if err := ws.syncProjectMemory(sessionID, anchors); err != nil {
		slog().Printf("WARN project memory sync failed: err_type=%T", err)
	}
	factsEnabled := ws.config.OptionsBool("fact_block", true)
	prefix := pinnedSummaryPrefix(anchors, minTurn, maxTurn, factsEnabled)

	parts := []Part{
		{Type: "text", Data: map[string]any{"text": prefix + body}},
		{Type: "finish", Data: map[string]any{"reason": "end_turn", "time": time.Now().Unix()}},
	}
	if err := ws.store.UpdateMessageParts(summaryMsg.ID, parts); err != nil {
		return err
	}
	summaryMsg.Parts = parts
	ws.broker.Publish("message", "updated", summaryMsg)

	// 旧消息标记已压缩（不删除）
	ids := make([]string, 0, len(compressibles))
	for _, m := range compressibles {
		ids = append(ids, m.ID)
	}
	if err := ws.store.MarkCompressed(ids); err != nil {
		return err
	}

	// 重算 token：存活历史（摘要 + 首条目标 + 保留尾部）+ 本条摘要正文
	est := estimateWorkingTokens(parts, working[end:])
	if err := ws.store.SetSessionSummary(sessionID, summaryMsg.ID, est, est); err != nil {
		return err
	}
	if sess, err := ws.store.GetSession(sessionID); err == nil {
		sess.ContextTokens = est
		ws.broker.Publish("session", "updated", sess)
	}
	slog().Printf("summarize: 会话 %s 压缩 %d 条（归档 #%d..#%d），摘要消息 %s，重算 token=%d（model ctx=%d）",
		sessionID, len(compressibles), minTurn, maxTurn, summaryMsg.ID, est, modelInfo.ContextWindow)
	return nil
}

// summaryKeepRecent 按模型上下文窗口派生保留尾部的条数（cw/10000，夹在 2..12）。
func (ws *workspace) summaryKeepRecent() int {
	sel := ws.config.Selected()
	_, mi, ok := ws.config.FindModel(sel.Provider, sel.Model)
	cw := int64(0)
	if ok {
		cw = mi.ContextWindow
		if cw == 0 {
			cw = mi.CtxSize
		}
	}
	if cw <= 0 {
		return 8
	}
	n := int(cw / 10000)
	if n < summaryKeepMin {
		n = summaryKeepMin
	}
	if n > summaryKeepMax {
		n = summaryKeepMax
	}
	return n
}

// workingContext 过滤掉已压缩消息；最新摘要消息移到 index 0 并改成 user 角色。
func workingContext(all []StoredMessage) []StoredMessage {
	out := make([]StoredMessage, 0, len(all))
	var summary *StoredMessage
	for i := range all {
		m := all[i]
		if m.IsCompressed || messageSuperseded(m.Message) {
			continue
		}
		if m.IsSummary {
			cp := m
			summary = &cp // 只认最新一条
			continue
		}
		out = append(out, m)
	}
	if summary != nil {
		s := *summary
		s.Role = "user"
		out = append([]StoredMessage{s}, out...)
	}
	return out
}

// workingMessages 返回会话的工作上下文（`/agent` 轮次组装用）。
func (ws *workspace) workingMessages(sessionID string) ([]Message, error) {
	all, err := ws.store.ListMessagesMeta(sessionID)
	if err != nil {
		return nil, err
	}
	wc := workingContext(all)
	out := make([]Message, 0, len(wc))
	for _, m := range wc {
		out = append(out, m.Message)
	}
	return out, nil
}

// splitBuckets 把待压缩消息对半切（远档 + 近档）；只有一条时退化为近档。
func splitBuckets(msgs []StoredMessage) [][]StoredMessage {
	if len(msgs) == 0 {
		return nil
	}
	mid := len(msgs) / 2
	if mid <= 0 {
		return [][]StoredMessage{msgs}
	}
	return [][]StoredMessage{msgs[:mid], msgs[mid:]}
}

// summarizeBucket 对一档消息做一次摘要调用（不带工具 schema，max_tokens=512）。
func summarizeBucket(ctx context.Context, llm *LLMClient, msgs []StoredMessage, instruction string) (string, error) {
	conv := make([]LLMMessage, 0, len(msgs)+2)
	conv = append(conv, LLMMessage{Role: "system", Content: summarySystemPrompt})
	for _, m := range msgs {
		text := messageText(m)
		if text == "" {
			continue
		}
		role := "user"
		if m.Role == "assistant" {
			role = "assistant"
		}
		conv = append(conv, LLMMessage{Role: role, Content: text})
	}
	conv = append(conv, LLMMessage{Role: "user", Content: summaryInstructionBase + "\n\n" + instruction})

	var out strings.Builder
	// 远档/近档按输入体量派生输出预算；摘要请求显式禁用思考。
	maxTokens := summaryTokensForBucket(msgs, instruction)
	_, _, err := llm.Stream(ctx, conv, LLMOptions{MaxTokens: maxTokens, ReasoningEffort: "off"}, func(d StreamDelta) error {
		if d.Content != "" {
			out.WriteString(d.Content)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("summarize: %w", err)
	}
	return out.String(), nil

}

// messageText 把一条消息压平成纯文本（用户/助手正文、工具调用名、工具结果）。
func messageText(m StoredMessage) string {
	var b strings.Builder
	for _, p := range m.Parts {
		switch p.Type {
		case "text":
			if t, _ := p.Data["text"].(string); t != "" {
				b.WriteString(t)
				b.WriteString("\n")
			}
		case "tool_call":
			name, _ := p.Data["name"].(string)
			input, _ := p.Data["input"].(string)
			if name != "" {
				fmt.Fprintf(&b, "[tool_call] %s %s\n", name, firstLine(input, 200))
			}
		case "tool_result":
			content, _ := p.Data["content"].(string)
			if content != "" {
				fmt.Fprintf(&b, "[tool_result] %s\n", firstLine(content, 2000))
			}
		case "shell_command":
			cmd, _ := p.Data["command"].(string)
			if cmd != "" {
				fmt.Fprintf(&b, "[shell] %s\n", cmd)
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// dedupeSummaryDigest 按行去重（保留标题、分隔符、列表项与括号块，避免结构被吃掉）。
func dedupeSummaryDigest(text string) string {
	lines := strings.Split(text, "\n")
	seen := map[string]bool{}
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" ||
			strings.HasPrefix(trimmed, "#") ||
			strings.HasPrefix(trimmed, "---") ||
			strings.HasPrefix(trimmed, "- ") ||
			strings.HasPrefix(trimmed, "* ") ||
			strings.HasPrefix(trimmed, "[") ||
			strings.HasPrefix(trimmed, "```") {
			out = append(out, ln)
			continue
		}
		if seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, ln)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

// stripPinnedBlocks 从旧摘要里剥掉 pinned 前缀块（只保留摘要正文）。
func stripPinnedBlocks(text string) string {
	const marker = "[Session Facts]"
	if strings.HasPrefix(strings.TrimSpace(text), "---") {
		if i := strings.Index(text, marker); i >= 0 {
			rest := text[i+len(marker):]
			if j := strings.Index(rest, "---\n"); j >= 0 {
				return strings.TrimLeft(rest[j+len("---\n"):], "\n")
			}
		}
	}
	return text
}

// ===== 锚点与 pinned 前缀 =====

// summaryAnchor 是一条持久锚（原版 kind: goal/constraint/decision/...）。
type summaryAnchor struct {
	Kind  string
	Value string
}

// anchorKeywords 是确定性抽取用的关键词（原版用 LLM Extractor，这里用规则近似）。
var (
	constraintKeywords = []string{"必须", "不要", "禁止", "严禁", "不得", "must ", "must not", "never ", "should not"}
	decisionKeywords   = []string{"决定", "采用", "选定", "方案是", "decided", "we will use", "chose "}
)

func splitAnchorSentences(text string) []string {
	var out []string
	var sentence strings.Builder
	flush := func() {
		value := strings.TrimSpace(sentence.String())
		if value != "" {
			out = append(out, value)
		}
		sentence.Reset()
	}
	for _, r := range text {
		switch r {
		case '.', '!', '?', '。', '！', '？', '\n', '\r':
			flush()
		default:
			sentence.WriteRune(r)
		}
	}
	flush()
	return out

}

// extractAnchors 抽取目标/约束/决策锚点（确定性、上限 8 条）。
func extractAnchors(old []StoredMessage) []summaryAnchor {
	var out []summaryAnchor
	seen := map[string]bool{}
	add := func(kind, value string) {
		value = strings.TrimSpace(value)
		if value == "" || len(out) >= 8 {
			return
		}
		key := kind + "\x00" + value
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, summaryAnchor{Kind: kind, Value: firstLine(value, 240)})
	}

	for _, m := range old {
		if m.Role != "user" {
			continue
		}
		text := messageText(m)
		if text == "" {
			continue
		}
		if len(out) == 0 {
			add("goal", text) // 目标：第一条可压缩 user 文本（实测行为）
		}
		for _, sentence := range splitAnchorSentences(text) {
			lower := strings.ToLower(sentence)
			for _, kw := range constraintKeywords {
				if strings.Contains(lower, kw) {
					add("constraint", sentence)
					break
				}
			}
			for _, kw := range decisionKeywords {
				if strings.Contains(lower, kw) {
					add("decision", sentence)
					break
				}
			}
		}
		if len(out) >= 8 {
			break
		}
	}
	return out
}

// pinnedSummaryPrefix 生成摘要消息的确定性前缀（格式逐字对齐实测）。
func pinnedSummaryPrefix(anchors []summaryAnchor, minTurn, maxTurn int, factsEnabled bool) string {
	var b strings.Builder
	b.WriteString("---\n## Persistent Anchors (protected, never compress)\n")
	for _, a := range anchors {
		fmt.Fprintf(&b, "- [%s] %s\n", a.Kind, a.Value)
	}
	if factsEnabled {
		b.WriteString("\n\n[Session Facts]\n")
		if maxTurn >= minTurn {
			fmt.Fprintf(&b, "- Archived: entries #%d..#%d (searchable with the recall tool: range:[%d,%d], expand:[N])\n",
				minTurn, maxTurn, minTurn, maxTurn)
		}
	}
	b.WriteString("---\n")
	return b.String()
}

// estimateWorkingTokens 估算压缩后上下文的 token（摘要正文 + 保留的历史）。
func estimateWorkingTokens(summaryParts []Part, kept []StoredMessage) int64 {
	total := int64(0)
	for _, p := range summaryParts {
		if p.Type != "text" {
			continue
		}
		if t, _ := p.Data["text"].(string); t != "" {
			total += estimateTokens(t)
		}
	}
	for _, m := range kept {
		if t := messageText(m); t != "" {
			total += estimateTokens(t)
		}
	}
	return total
}

// ===== recall 工具 =====

// recallToolDef 暴露归档取回工具（参数名与描述取自原版二进制字符串表）。
func (ws *workspace) recallToolDef() toolDef {
	return toolDef{
		Name: "recall",
		Desc: "Read content that was compressed away from this session's history. Summaries reference archived entries as #N: use range:[from,to] to read a span in order, expand:[N] to get one entry's full text, or query to search the archive.",
		Params: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "What to look for in the archived session history (topic, symbol, file path, error text, decision...)",
				},
				"range": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "integer"},
					"description": "[from, to]: read archived entries #from..#to in order, 20 per page. Use #N values from summary references.",
				},
				"expand": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "integer"},
					"description": "#N values whose full text to return (max 5, ~1200 tokens each). Use the numbers from summary references like (#1253).",
				},
				"max_results": map[string]any{
					"type":        "integer",
					"description": "Maximum number of archived entries a query returns (1-8, default 5)",
				},
			},
			"additionalProperties": false,
		},
		Run: func(tc *toolCtx, args map[string]any) (string, bool) {
			return ws.runRecall(tc.sessionID, args)
		},
	}
}

// runRecall 执行 recall：expand 优先，其次 range，最后 query。
func (ws *workspace) runRecall(sessionID string, args map[string]any) (string, bool) {
	lease, err := ws.store.acquireRecallIndex(sessionID)
	if err != nil {
		return fmt.Sprintf("failed to load archived history: %v", err), true
	}
	defer lease.Release()
	entries := lease.Entries()
	if len(entries) == 0 {
		return "no archived history matched.", false
	}
	byTurn := make(map[int]archivedEntry, len(entries))
	for _, e := range entries {
		byTurn[e.Turn] = e
	}

	if turns := intSliceArg(args["expand"]); len(turns) > 0 {
		if len(turns) > 5 {
			turns = turns[:5]
		}
		var b strings.Builder
		for _, t := range turns {
			e, ok := byTurn[t]
			if !ok {
				fmt.Fprintf(&b, "## #%d\n(not archived)\n\n", t)
				continue
			}
			text := e.Text
			if len(text) > recallExpandChars {
				text = text[:recallExpandChars] + "\n... (truncated; this entry is longer than the expand budget)"
			}
			fmt.Fprintf(&b, "## #%d (%s)\n%s\n\n", e.Turn, e.Role, text)
		}
		return strings.TrimRight(b.String(), "\n"), false
	}

	if r := intSliceArg(args["range"]); len(r) >= 2 {
		from, to := r[0], r[1]
		if from > to {
			from, to = to, from
		}
		page := 1
		if v, ok := numArg(args["page"]); ok && int(v) > 1 {
			page = int(v)
		}
		if total := to - from + 1; page > 1 {
			from = from + (page-1)*20
			if from > to {
				pages := (total + 19) / 20
				return fmt.Sprintf("Page %d is outside #%d..#%d (pages 1-%d, %d entries).", page, r[0], r[1], pages, total), false
			}
		}
		if to-from+1 > 20 {
			to = from + 19
		}
		var b strings.Builder
		for t := from; t <= to; t++ {
			e, ok := byTurn[t]
			if !ok {
				continue
			}
			text := firstLine(e.Text, 300)
			fmt.Fprintf(&b, "#%d (%s): %s\n", e.Turn, e.Role, text)
		}
		out := strings.TrimRight(b.String(), "\n")
		if out == "" {
			return "no archived history matched.", false
		}
		return out, false
	}

	query, _ := args["query"].(string)
	maxResults := 5
	if n, ok := numArg(args["max_results"]); ok {
		maxResults = int(n)
	}
	if maxResults < 1 {
		maxResults = 1
	}
	if maxResults > 8 {
		maxResults = 8
	}
	hits := rankRecallEntries(entries, recallQueryVariants(query, ""), maxResults, recallLiveSummary(ws, sessionID), true)
	if len(hits) == 0 {
		return "no archived history matched.", false
	}
	var b strings.Builder
	for _, hit := range hits {
		fmt.Fprintf(&b, "#%d (%s): %s\n", hit.Entry.Turn, hit.Entry.Role, firstLine(hit.Entry.Text, 400))
	}
	return strings.TrimRight(b.String(), "\n"), false
}

// recallTerms 把查询切成小写词项（含中文二元组，便于无空格语言检索）。
func recallTerms(query string) []string {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	fields := strings.FieldsFunc(query, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == ',' || r == '，' || r == '。' || r == ';' || r == '；'
	})
	for _, f := range fields {
		if len([]rune(f)) >= 2 && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
		runes := []rune(f)
		for i := 0; i+1 < len(runes); i++ {
			bigram := string(runes[i : i+2])
			if !seen[bigram] {
				seen[bigram] = true
				out = append(out, bigram)
			}
		}
	}
	return out
}

// intSliceArg 把 JSON 数字数组读成 []int（容忍 float64 / json.Number）。
func intSliceArg(v any) []int {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]int, 0, len(list))
	for _, item := range list {
		if n, ok := numArg(item); ok {
			out = append(out, int(n))
		}
	}
	return out
}
