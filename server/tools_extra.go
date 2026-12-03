package server

// Stage 6：补齐原版工具全集（名字 / 描述 / 参数声明由 toolcatalogue.json 提供，这里只写行为）。
//
// 描述与 schema 逐字取自原版请求体；行为按可用性实现，边界见 doc/adm-server-embedded-parity.md §5.5。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ===== 子代理（agent 工具）允许的工具集（原版描述里列出的就是这八个）=====

var subAgentTools = []string{
	"lsp_symbols", "lsp_definition", "lsp_call_hierarchy",
	"glob", "grep", "ls", "sourcegraph", "view",
}

// ===== admAgent_info =====

var toolAdmAgentInfo = toolDef{
	Name: "admAgent_info",
	Run: func(tc *toolCtx, _ map[string]any) (string, bool) {
		ws := tc.ws
		var b strings.Builder
		sel := ws.config.Selected()
		_, modelInfo, _ := ws.config.FindModel(sel.Provider, sel.Model)
		fmt.Fprintf(&b, "[model] provider=%s model=%s", sel.Provider, sel.Model)
		if modelInfo.ContextWindow > 0 {
			fmt.Fprintf(&b, " ctx_size=%d", modelInfo.ContextWindow)
		}
		b.WriteString("\n")

		b.WriteString("[providers] ")
		var provs []string
		for _, p := range ws.config.Providers() {
			provs = append(provs, fmt.Sprintf("%s(%d models)", p.ID, len(p.Models)))
		}
		sort.Strings(provs)
		b.WriteString(strings.Join(provs, ", "))
		b.WriteString("\n")

		b.WriteString("[lsp] ")
		var lsps []string
		for name, st := range ws.lsp.statusMap(ws) {
			entry := fmt.Sprintf("%s(state=%d)", name, st.State)
			if st.Reason != "" {
				entry += " reason=" + st.Reason
			}
			lsps = append(lsps, entry)
		}
		sort.Strings(lsps)
		b.WriteString(strings.Join(lsps, ", "))
		b.WriteString("\n")

		b.WriteString("[skills] ")
		var skills []string
		for _, s := range listSkills(ws) {
			skills = append(skills, s.Name)
		}
		sort.Strings(skills)
		b.WriteString(strings.Join(skills, ", "))
		b.WriteString("\n")

		count := 0
		if specs, herr := loadHooks(ws.config, "PreToolUse"); herr == nil {
			count = len(specs)
		}
		fmt.Fprintf(&b, "[hooks] PreToolUse=%d runner=%v\n", count, count > 0)
		fmt.Fprintf(&b, "[permissions] skip=%v\n", ws.skipPerms)
		opts, _ := ws.config.Merged()["options"].(map[string]any)
		if opts != nil {
			keys := make([]string, 0, len(opts))
			for k := range opts {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			b.WriteString("[options] ")
			for _, k := range keys {
				fmt.Fprintf(&b, "%s=%v ", k, opts[k])
			}
			b.WriteString("\n")
		}
		return b.String(), false
	},
}

// ===== agent（子代理）=====

var toolAgent = toolDef{Name: "agent"}

// agentToolRun 是 agent 工具的行为；绑定放在 init() 里，避免
// toolAgent → runSubAgent → buildToolDefs → extraToolDefs → toolAgent 形成初始化环。
func agentToolRun(tc *toolCtx, args map[string]any) (string, bool) {
	prompt, _ := args["prompt"].(string)
	if strings.TrimSpace(prompt) == "" {
		return "prompt is required", true
	}
	out, err := runSubAgent(tc.ctx, tc, prompt)
	if err != nil {
		return fmt.Sprintf("sub-agent failed: %v", err), true
	}
	return out, false
}

func init() { toolAgent.Run = agentToolRun }

// runSubAgent 跑一个只持有搜索类工具的子代理，返回它的最终文本。
func runSubAgent(ctx context.Context, tc *toolCtx, prompt string) (string, error) {
	ws := tc.ws
	sel := ws.config.Selected()
	prov, modelInfo, ok := ws.config.FindModel(sel.Provider, sel.Model)
	if !ok || prov.BaseURL == "" {
		return "", fmt.Errorf("model %q (provider %q) 未配置或缺少 base_url", sel.Model, sel.Provider)
	}
	llm := NewLLMClientWithProxy(prov.BaseURL, prov.APIKey, sel.Model, agentProxyURL(ws.config))
	defs := filterToolDefs(buildToolDefs(sel.Model, false), subAgentTools)
	if len(defs) == 0 {
		return "", fmt.Errorf("no sub-agent tools available")
	}
	var tools []LLMTool
	for _, d := range defs {
		tools = append(tools, LLMTool{Type: "function", Function: LLMToolDefFunc{Name: d.Name, Description: d.Desc, Parameters: d.Params}})
	}
	opts := LLMOptions{
		Tools:           tools,
		Temperature:     sel.Temperature,
		TopP:            sel.TopP,
		ReasoningEffort: sel.ReasoningEffort,
	}
	if modelInfo.MaxOutputTokens > 0 {
		opts.MaxTokens = modelInfo.MaxOutputTokens
	}
	msgs := []LLMMessage{
		{Role: "system", Content: "You are a focused sub-agent. Use the provided tools to find the answer, then reply with a concise result. Do not ask follow-up questions."},
		{Role: "user", Content: prompt},
	}
	const maxSubSteps = 12
	for step := 0; step < maxSubSteps; step++ {
		var text strings.Builder
		type acc struct{ id, name, args strings.Builder }
		accs := map[int]*acc{}
		var order []int
		_, _, err := llm.Stream(ctx, msgs, opts, func(d StreamDelta) error {
			if d.Content != "" {
				text.WriteString(d.Content)
			}
			if d.ToolName != "" || d.ToolArgs != "" || d.ToolID != "" {
				a, seen := accs[d.ToolIndex]
				if !seen {
					a = &acc{}
					accs[d.ToolIndex] = a
					order = append(order, d.ToolIndex)
				}
				if d.ToolID != "" {
					a.id.WriteString(d.ToolID)
				}
				if d.ToolName != "" {
					a.name.WriteString(d.ToolName)
				}
				a.args.WriteString(d.ToolArgs)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if len(order) == 0 {
			return text.String(), nil
		}
		var calls []LLMToolCall
		for _, idx := range order {
			a := accs[idx]
			id := a.id.String()
			if id == "" {
				id = "call_" + randHex(12)
			}
			calls = append(calls, LLMToolCall{ID: id, Type: "function", Function: LLMToolCallFn{Name: a.name.String(), Arguments: a.args.String()}})
		}
		am := LLMMessage{Role: "assistant", ToolCalls: calls}
		if text.Len() > 0 {
			am.Content = text.String()
		}
		msgs = append(msgs, am)
		for _, call := range calls {
			content, _ := runSubTool(ctx, tc, defs, call.Function.Name, call.Function.Arguments)
			if content == "" {
				content = "(no output)"
			}
			msgs = append(msgs, LLMMessage{Role: "tool", ToolCallID: call.ID, Content: content})
		}
	}
	return "sub-agent reached its step limit without a final answer", nil
}

// runSubTool 在子代理里执行单个工具（不弹权限、不跑 hooks，与原版一致）。
func runSubTool(ctx context.Context, parent *toolCtx, defs []toolDef, name, argsJSON string) (string, bool) {
	var def *toolDef
	for i := range defs {
		if defs[i].Name == name {
			def = &defs[i]
			break
		}
	}
	if def == nil {
		return fmt.Sprintf("Tool not found: %s", name), true
	}
	var args map[string]any
	if argsJSON != "" {
		_ = json.Unmarshal([]byte(argsJSON), &args)
	}
	if args == nil {
		args = map[string]any{}
	}
	sub := &toolCtx{ctx: ctx, ws: parent.ws, store: parent.store, sessionID: parent.sessionID, runID: parent.runID}
	return def.Run(sub, args)
}

// filterToolDefs 按名字筛选工具定义（保持给定顺序）。
func filterToolDefs(defs []toolDef, names []string) []toolDef {
	byName := map[string]toolDef{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	out := make([]toolDef, 0, len(names))
	for _, n := range names {
		if d, ok := byName[n]; ok {
			out = append(out, d)
		}
	}
	return out
}

// ===== agentic_fetch =====

var toolAgenticFetch = toolDef{
	Name: "agentic_fetch",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		prompt, _ := args["prompt"].(string)
		u, _ := args["url"].(string)
		if strings.TrimSpace(prompt) == "" {
			return "prompt is required", true
		}
		var source string
		if u == "" {
			hits, err := bingSearch(tc.ctx, prompt, 5)
			if err != nil {
				return fmt.Sprintf("web search failed: %v", err), true
			}
			source = hits
		} else {
			body, err := fetchText(tc.ctx, u, 120)
			if err != nil {
				return fmt.Sprintf("fetch %s: %v", u, err), true
			}
			source = "URL: " + u + "\n\n" + body
		}
		sel := tc.ws.config.Selected()
		prov, _, ok := tc.ws.config.FindModel(sel.Provider, sel.Model)
		if !ok || prov.BaseURL == "" {
			return fmt.Sprintf("model %q (provider %q) 未配置或缺少 base_url", sel.Model, sel.Provider), true
		}
		llm := NewLLMClientWithProxy(prov.BaseURL, prov.APIKey, sel.Model, agentProxyURL(tc.ws.config))
		msgs := []LLMMessage{
			{Role: "system", Content: "You extract information from fetched web content. Answer with only what the content supports; quote key lines. If the content does not answer the prompt, say so."},
			{Role: "user", Content: prompt + "\n\n--- content ---\n" + truncateRunes(source, 40000)},
		}
		text, _, _, _, err := llm.NonStream(tc.ctx, msgs, LLMOptions{})
		if err != nil {
			return fmt.Sprintf("analyze failed: %v", err), true
		}
		return text, false
	},
}

// ===== sourcegraph =====

var toolSourcegraph = toolDef{
	Name: "sourcegraph",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		q, _ := args["query"].(string)
		if strings.TrimSpace(q) == "" {
			return "query is required", true
		}
		count := 10
		if v, ok := numArg(args["count"]); ok && int(v) > 0 {
			count = int(v)
		}
		if count > 20 {
			count = 20
		}
		timeout := 60
		if v, ok := numArg(args["timeout"]); ok && int(v) > 0 {
			timeout = int(v)
		}
		ctxT, cancel := context.WithTimeout(tc.ctx, time.Duration(timeout)*time.Second)
		defer cancel()
		endpoint := "https://sourcegraph.com/.api/search/stream?q=" + url.QueryEscape(q) + "&v=V3&t=standard&display=" + fmt.Sprint(count)
		req, err := http.NewRequestWithContext(ctxT, "GET", endpoint, nil)
		if err != nil {
			return err.Error(), true
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("User-Agent", "admAgent-embedded/0.1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return fmt.Sprintf("sourcegraph request failed: %v", err), true
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
			return fmt.Sprintf("sourcegraph returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body))), true
		}
		return parseSourcegraphStream(io.LimitReader(resp.Body, 4<<20), count), false
	},
}

// ---- sourcegraph / web_search 辅助函数 ----

// parseSourcegraphStream 解析 SSE 搜索流，输出 repository:path:line 加预览行。
func parseSourcegraphStream(r io.Reader, limit int) string {
	data, err := io.ReadAll(r)
	if err != nil {
		return fmt.Sprintf("read sourcegraph response: %v", err)
	}
	out := []string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if !strings.HasPrefix(payload, "[") {
			continue
		}
		var arr []map[string]any
		if err := json.Unmarshal([]byte(payload), &arr); err != nil {
			continue
		}
		for _, m := range arr {
			if kind, _ := m["type"].(string); kind == "content" {
				out = appendSourcegraphMatch(out, m, limit)
			}
			if len(out) >= limit {
				return strings.Join(out, "\n")
			}
		}
	}
	if len(out) == 0 {
		return "No matches found."
	}
	return strings.Join(out, "\n")
}

// appendSourcegraphMatch 把一个 content 匹配的逐行结果追加到 out。
func appendSourcegraphMatch(out []string, m map[string]any, limit int) []string {
	repo, _ := m["repository"].(string)
	p, _ := m["path"].(string)
	lms, _ := m["lineMatches"].([]any)
	for _, raw := range lms {
		lm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ln, _ := lm["lineNumber"].(float64)
		prev, _ := lm["preview"].(string)
		out = append(out, fmt.Sprintf("%s:%s:%d\n  %s", repo, p, int(ln)+1, strings.TrimSpace(prev)))
		if len(out) >= limit {
			break
		}
	}
	return out
}

// ===== web_search =====

var toolWebSearch = toolDef{
	Name: "web_search",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		q, _ := args["query"].(string)
		if strings.TrimSpace(q) == "" {
			return "query is required", true
		}
		n := 10
		if v, ok := numArg(args["max_results"]); ok && int(v) > 0 {
			n = int(v)
		}
		if n > 20 {
			n = 20
		}
		hits, err := bingSearch(tc.ctx, q, n)
		if err != nil {
			return fmt.Sprintf("web search failed: %v", err), true
		}
		return hits, false
	},
}

// bingSearch 走 Bing HTML（限流时回退到 RSS），返回标题/URL/摘要列表。
func bingSearch(ctx context.Context, query string, n int) (string, error) {
	html, err := httpGetWithUA(ctx, "https://www.bing.com/search?q="+url.QueryEscape(query), 30*time.Second)
	if err == nil {
		if res := parseBingHTML(html, n); res != "" {
			return res, nil
		}
	}
	rss, rssErr := httpGetWithUA(ctx, "https://www.bing.com/search?format=rss&q="+url.QueryEscape(query), 30*time.Second)
	if rssErr != nil {
		if err != nil {
			return "", err
		}
		return "", rssErr
	}
	if res := parseBingRSS(rss, n); res != "" {
		return res, nil
	}
	return "No results found.", nil
}

// parseBingHTML 抽取 li.b_algo 里的标题/链接/摘要。
func parseBingHTML(html string, n int) string {
	blockRe := regexp.MustCompile("(?is)<li class=.b_algo.*?</li>")
	linkRe := regexp.MustCompile("(?is)<h2[^>]*>\\s*<a[^>]+href=.([^\"]+).[^>]*>(.*?)</a>")
	snipRe := regexp.MustCompile("(?is)<p[^>]*>(.*?)</p>")
	var out []string
	for _, block := range blockRe.FindAllString(html, -1) {
		lm := linkRe.FindStringSubmatch(block)
		if lm == nil {
			continue
		}
		snippet := ""
		if sm := snipRe.FindStringSubmatch(block); sm != nil {
			snippet = strings.TrimSpace(htmlToText(sm[1]))
		}
		out = append(out, fmt.Sprintf("%d. %s\n   %s\n   %s", len(out)+1, strings.TrimSpace(htmlToText(lm[2])), lm[1], snippet))
		if len(out) >= n {
			break
		}
	}
	return strings.Join(out, "\n")
}

// parseBingRSS 解析 RSS 回退结果。
func parseBingRSS(rss string, n int) string {
	itemRe := regexp.MustCompile("(?is)<item>(.*?)</item>")
	titleRe := regexp.MustCompile("(?is)<title>(.*?)</title>")
	linkRe := regexp.MustCompile("(?is)<link>(.*?)</link>")
	descRe := regexp.MustCompile("(?is)<description>(.*?)</description>")
	var out []string
	for _, item := range itemRe.FindAllStringSubmatch(rss, -1) {
		body := item[1]
		title, link, desc := "", "", ""
		if m := titleRe.FindStringSubmatch(body); m != nil {
			title = strings.TrimSpace(htmlToText(m[1]))
		}
		if m := linkRe.FindStringSubmatch(body); m != nil {
			link = strings.TrimSpace(m[1])
		}
		if m := descRe.FindStringSubmatch(body); m != nil {
			desc = strings.TrimSpace(htmlToText(m[1]))
		}
		out = append(out, fmt.Sprintf("%d. %s\n   %s\n   %s", len(out)+1, title, link, desc))
		if len(out) >= n {
			break
		}
	}
	return strings.Join(out, "\n")
}

// ===== HTTP / 文本小工具 =====

func httpGetWithUA(ctx context.Context, u string, timeout time.Duration) (string, error) {
	ctxT, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctxT, "GET", u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; admAgent-embedded/0.1)")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return string(data), nil
}

func fetchText(ctx context.Context, u string, timeoutSec int) (string, error) {
	ctxT, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctxT, "GET", u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "admAgent-embedded/0.1 (+local)")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	out := string(data)
	if strings.Contains(resp.Header.Get("Content-Type"), "html") {
		out = htmlToText(out)
	}
	return out, nil
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "\n... (truncated)"
}
