package server

// 摘要压缩的契约测试（对应 2026-11-26 对原版的实测结论）：
//   - summarize 生成一条 assistant 摘要消息（is_summary_message=1），旧消息只标记 is_compressed
//   - summary_message_id / message_count / prompt_tokens 被更新
//   - 摘要消息首段是 pinned 前缀（Persistent Anchors + Session Facts）
//   - 无可压缩内容与 30s 冷却内重复调用都是 200 no-op
//   - recall 能按 #N 区间 / 展开 / 查询取回归档内容

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func summaryTestMessages(chars int) []StoredMessage {
	return []StoredMessage{{Message: Message{Parts: []Part{{Type: "text", Data: map[string]any{"text": strings.Repeat("x", chars)}}}}}}
}
func TestSummaryStructureAndDynamicTokenBudget(t *testing.T) {
	for _, heading := range []string{"## 固定目标", "## 已确认", "## 改动", "## 检查", "## 死路", "## 下一步"} {
		if !strings.Contains(summarySystemPrompt, heading) {
			t.Errorf("summary prompt missing heading %q", heading)
		}
	}
	far := summaryTokensForBucket(summaryTestMessages(100), summaryInstructionFar)
	near := summaryTokensForBucket(summaryTestMessages(100), summaryInstructionNear)
	large := summaryTokensForBucket(summaryTestMessages(100000), summaryInstructionNear)
	if far >= near || near >= large || large > summaryMaxTokensCap {
		t.Fatalf("summary budgets far=%d near=%d large=%d cap=%d", far, near, large, summaryMaxTokensCap)
	}
}

// fakeSummaryLLM 返回固定摘要文本（SSE 流式），并忽略请求内容。
func fakeSummaryLLM(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode summary request: %v", err)
		}
		if _, ok := request["reasoning_effort"]; ok {
			t.Errorf("summary request must not enable reasoning: %v", request["reasoning_effort"])
		}
		if tokens, ok := request["max_tokens"].(float64); !ok || tokens < float64(summaryMaxTokensFar) || tokens > float64(summaryMaxTokensCap) {
			t.Errorf("summary max_tokens out of dynamic range: %v", request["max_tokens"])
		}
		text := "## 固定目标\nParity work in progress.\n\n## 已确认\n- none\n\n## 改动\n- none\n\n## 检查\n- none\n\n## 死路\n无\n\n## 下一步\n- none\n"
		fmt.Fprintf(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", text)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

// patchProviderBaseURL 把当前测试的全局配置里 providers.fake.base_url 指到假 LLM。
func patchProviderBaseURL(t *testing.T, url string) {
	t.Helper()
	dir := os.Getenv("ADMAGENT_DATA_DIR")
	if dir == "" {
		t.Fatal("ADMAGENT_DATA_DIR 未设置")
	}
	path := filepath.Join(dir, "admAgent.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读配置: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("解析配置: %v", err)
	}
	provs, _ := cfg["providers"].(map[string]any)
	fake, _ := provs["fake"].(map[string]any)
	if fake == nil {
		t.Fatalf("配置里缺少 providers.fake: %v", cfg)
	}
	fake["base_url"] = strings.TrimRight(url, "/") + "/v1"
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("序列化配置: %v", err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatalf("写配置: %v", err)
	}
}

// firstWorkspace 取测试里唯一的工作区。
func firstWorkspace(t *testing.T, s *Server) *workspace {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.workspaces {
		return w
	}
	t.Fatal("未找到工作区")
	return nil
}

// seedMessages 往会话里塞 n 条交替的 user/assistant 消息。
func seedMessages(t *testing.T, ws *workspace, sessionID string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		role := "user"
		text := fmt.Sprintf("第 %d 步：继续推进任务，这是用于压缩测试的上下文", i)
		if i%2 == 0 {
			role = "assistant"
			text = fmt.Sprintf("ok-step-%d", i)
		}
		parts := []Part{
			{Type: "text", Data: map[string]any{"text": text}},
			{Type: "finish", Data: map[string]any{"reason": "stop", "time": 0}},
		}
		if _, err := ws.store.CreateMessage(sessionID, role, parts, "fake-model", "fake"); err != nil {
			t.Fatalf("建消息: %v", err)
		}
	}
}

// TestSummarizeCompaction 校验压缩产物：摘要消息、压缩标记、会话指针、pinned 前缀。
func TestSummarizeCompaction(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	llm := fakeSummaryLLM(t)
	defer llm.Close()
	patchProviderBaseURL(t, llm.URL)

	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	seedMessages(t, ws, sid, 32)

	before, err := ws.store.GetSession(sid)
	if err != nil {
		t.Fatalf("取会话: %v", err)
	}
	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent/sessions/"+sid+"/summarize", struct{}{})
	if status != 200 {
		t.Fatalf("summarize: %d %s", status, data)
	}

	after, err := ws.store.GetSession(sid)
	if err != nil {
		t.Fatalf("取会话: %v", err)
	}
	if after.SummaryMessageID == "" {
		t.Fatalf("summary_message_id 未写入: %+v", after)
	}
	if after.MessageCount != before.MessageCount+1 {
		t.Fatalf("摘要消息未计入 message_count: before=%d after=%d", before.MessageCount, after.MessageCount)
	}

	// 摘要消息：助手角色、parts = [text, finish(end_turn)]
	meta, err := ws.store.ListMessagesMeta(sid)
	if err != nil {
		t.Fatalf("列消息: %v", err)
	}
	last := meta[len(meta)-1]
	if last.ID != after.SummaryMessageID || !last.IsSummary {
		t.Fatalf("最后一条应是摘要消息: id=%s summary=%v want=%s", last.ID, last.IsSummary, after.SummaryMessageID)
	}
	if last.Role != "assistant" || len(last.Parts) != 2 || last.Parts[1].Type != "finish" {
		t.Fatalf("摘要消息形态异常: %+v", last.Parts)
	}
	if reason, _ := last.Parts[1].Data["reason"].(string); reason != "end_turn" {
		t.Fatalf("finish.reason 应为 end_turn: %v", last.Parts[1].Data)
	}
	text, _ := last.Parts[0].Data["text"].(string)
	if !strings.HasPrefix(text, "---\n## Persistent Anchors (protected, never compress)\n") {
		t.Fatalf("缺少 pinned 前缀: %q", substring(text, 0, 120))
	}
	if !strings.Contains(text, "\n[Session Facts]\n") {
		t.Fatalf("缺少 Session Facts 段: %q", substring(text, 0, 200))
	}
	if !strings.Contains(text, "- Archived: entries #1..#19 (searchable with the recall tool: range:[1,19], expand:[N])") {
		t.Fatalf("归档区间不符（128k 窗口保留 12 条 → #1..#19）: %q", substring(text, 0, 240))
	}
	if !strings.Contains(text, "- [goal] 第 3 步：") {
		t.Fatalf("goal 锚点应取第一条可压缩 user 文本: %q", substring(text, 0, 240))
	}
	if !strings.Contains(text, "## 固定目标") {
		t.Fatalf("缺少摘要正文: %q", substring(text, 0, 200))
	}

	// 压缩标记：19 条被标记，transcript 不删除
	compressed := 0
	for _, m := range meta {
		if m.IsCompressed {
			compressed++
		}
	}
	if compressed != 19 {
		t.Fatalf("应标记 19 条已压缩，实际 %d", compressed)
	}
	if len(meta) != 33 {
		t.Fatalf("消息总数应为 33（32 + 摘要），实际 %d", len(meta))
	}

	// 工作上下文：摘要移到 index 0 且是 user 角色；首条目标 + 12 条保留尾部
	working, err := ws.workingMessages(sid)
	if err != nil {
		t.Fatalf("工作上下文: %v", err)
	}
	if len(working) != 14 {
		t.Fatalf("工作上下文应为 14 条（摘要 + 目标 + 12 保留），实际 %d", len(working))
	}
	if working[0].Role != "user" {
		t.Fatalf("摘要在工作上下文里应是 user 角色: %s", working[0].Role)
	}
	if got := working[0].Parts[0].Data["text"].(string); !strings.HasPrefix(got, "---\n## Persistent Anchors") {
		t.Fatalf("工作上下文首条应是摘要: %q", substring(got, 0, 80))
	}
	if got := working[1].Parts[0].Data["text"].(string); !strings.HasPrefix(got, "第 1 步：") {
		t.Fatalf("第二条应是原始任务目标: %q", substring(got, 0, 80))
	}
}

// TestSummarizeNoOpCases 校验两种 200 no-op：内容不足与冷却期内重复调用。
func TestSummarizeNoOpCases(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	llm := fakeSummaryLLM(t)
	defer llm.Close()
	patchProviderBaseURL(t, llm.URL)

	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))

	// 空会话：无可压缩内容
	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent/sessions/"+sid+"/summarize", struct{}{})
	if status != 200 {
		t.Fatalf("空会话 summarize 应 200: %d %s", status, data)
	}
	sess, _ := ws.store.GetSession(sid)
	if sess.SummaryMessageID != "" || sess.MessageCount != 0 {
		t.Fatalf("空会话不应产生摘要: %+v", sess)
	}

	// 只有首条目标 + 近尾（不足可压缩区间）→ no-op
	seedMessages(t, ws, sid, 4)
	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent/sessions/"+sid+"/summarize", struct{}{})
	if status != 200 {
		t.Fatalf("内容不足 summarize 应 200: %d %s", status, data)
	}
	sess, _ = ws.store.GetSession(sid)
	if sess.SummaryMessageID != "" {
		t.Fatalf("内容不足不应产生摘要: %+v", sess)
	}

	// 冷却：刚压缩完再次调用 → 200 且不新增消息
	seedMessages(t, ws, sid, 30)
	status, _ = doJSON(t, hc, base, "POST", wsPath+"/agent/sessions/"+sid+"/summarize", struct{}{})
	if status != 200 {
		t.Fatalf("首次压缩应 200: %d", status)
	}
	meta1, _ := ws.store.ListMessagesMeta(sid)
	status, _ = doJSON(t, hc, base, "POST", wsPath+"/agent/sessions/"+sid+"/summarize", struct{}{})
	if status != 200 {
		t.Fatalf("冷却期内 summarize 应 200: %d", status)
	}
	meta2, _ := ws.store.ListMessagesMeta(sid)
	if len(meta1) != len(meta2) {
		t.Fatalf("冷却期内不应新增摘要消息: %d -> %d", len(meta1), len(meta2))
	}
}

// TestRecallTool 校验归档取回的三种入口（range / expand / query）。
func TestRecallTool(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	llm := fakeSummaryLLM(t)
	defer llm.Close()
	patchProviderBaseURL(t, llm.URL)

	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))

	// 没有归档时给出明确文案
	out, isErr := ws.runRecall(sid, map[string]any{"query": "任务"})
	if isErr || !strings.Contains(out, "no archived history matched") {
		t.Fatalf("空归档文案不符: %q err=%v", out, isErr)
	}

	seedMessages(t, ws, sid, 32)
	if status, data := doJSON(t, hc, base, "POST", wsPath+"/agent/sessions/"+sid+"/summarize", struct{}{}); status != 200 {
		t.Fatalf("summarize: %d %s", status, data)
	}

	// range：按 #N 顺序读回
	out, _ = ws.runRecall(sid, map[string]any{"range": []any{1, 3}})
	for _, want := range []string{"#1 (assistant):", "#2 (user):", "#3 (assistant):"} {
		if !strings.Contains(out, want) {
			t.Fatalf("range 结果缺少 %q: %q", want, out)
		}
	}

	// expand：返回完整正文（含 #N 标题）
	out, _ = ws.runRecall(sid, map[string]any{"expand": []any{1}})
	if !strings.Contains(out, "## #1 (assistant)") || !strings.Contains(out, "ok-step-2") {
		t.Fatalf("expand 结果不符: %q", out)
	}

	// query：中文查询能命中归档正文
	out, _ = ws.runRecall(sid, map[string]any{"query": "压缩测试", "max_results": float64(3)})
	if !strings.Contains(out, "#") || strings.Contains(out, "no archived history matched") {
		t.Fatalf("query 结果不符: %q", out)
	}

	// 未归档编号：expand 明确标注
	out, _ = ws.runRecall(sid, map[string]any{"expand": []any{999}})
	if !strings.Contains(out, "(not archived)") {
		t.Fatalf("未归档编号应标注: %q", out)
	}
}

// substring 是测试里的安全截断（firstLine 只取首行，不适合展示整段前缀）。
func substring(s string, from, to int) string {
	if from >= len(s) {
		return ""
	}
	if to > len(s) {
		to = len(s)
	}
	return s[from:to]
}

// TestSummaryPrefixFormat 逐字节校验 pinned 前缀（格式取自原版实测响应）。
func TestSummaryPrefixFormat(t *testing.T) {
	anchors := []summaryAnchor{{Kind: "goal", Value: "do the thing"}}

	want := "---\n## Persistent Anchors (protected, never compress)\n- [goal] do the thing\n\n\n[Session Facts]\n" +
		"- Archived: entries #1..#19 (searchable with the recall tool: range:[1,19], expand:[N])\n---\n"
	if got := pinnedSummaryPrefix(anchors, 1, 19, true); got != want {
		t.Fatalf("pinned 前缀不符:\n got=%q\nwant=%q", got, want)
	}

	// fact_block=false：省略 [Session Facts] 段，其余不变
	wantNoFacts := "---\n## Persistent Anchors (protected, never compress)\n- [goal] do the thing\n---\n"
	if got := pinnedSummaryPrefix(anchors, 1, 19, false); got != wantNoFacts {
		t.Fatalf("关闭 fact_block 后前缀不符:\n got=%q\nwant=%q", got, wantNoFacts)
	}
}

// TestDedupeSummaryDigest 校验去重规则：标题/分隔符/列表项保留，重复的散文行去掉。
func TestDedupeSummaryDigest(t *testing.T) {
	in := "## Current State\nWorking on it.\n\n## Files & Changes\n- none\n\n---\n\n## Current State\nWorking on it.\n- none\n"
	want := "## Current State\nWorking on it.\n\n## Files & Changes\n- none\n\n---\n\n## Current State\n- none"
	if got := dedupeSummaryDigest(in); got != want {
		t.Fatalf("去重结果不符:\n got=%q\nwant=%q", got, want)
	}
}

// TestStripPinnedBlocks 校验旧摘要搬运时能剥掉 pinned 前缀块。
func TestStripPinnedBlocks(t *testing.T) {
	pinned := "---\n## Persistent Anchors (protected, never compress)\n- [goal] x\n\n\n[Session Facts]\n- Archived: entries #1..#3 (searchable with the recall tool: range:[1,3], expand:[N])\n---\n## Current State\nbody\n"
	if got := stripPinnedBlocks(pinned); got != "## Current State\nbody\n" {
		t.Fatalf("剥前缀结果不符: %q", got)
	}
	plain := "## Current State\nbody\n"
	if got := stripPinnedBlocks(plain); got != plain {
		t.Fatalf("非 pinned 文本不应改动: %q", got)
	}
}

func TestSessionBusyIncludesManualSummarize(t *testing.T) {
	ws := &workspace{sum: &summarizeState{summarizing: map[string]int{"session-1": 1}}}
	if !ws.sessionBusy("session-1") {
		t.Fatal("手动摘要中的会话应报告 is_busy=true")
	}
	if ws.sessionBusy("session-2") {
		t.Fatal("未摘要的会话不应报告忙碌")
	}
}
