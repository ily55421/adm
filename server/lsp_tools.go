package server

// Stage 6：LSP 类工具（lsp_symbols / lsp_definition / lsp_references / lsp_call_hierarchy /
// lsp_diagnostics / lsp_restart）。描述与参数声明由 toolcatalogue.json 提供，这里只写行为。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// languageIDForPath 给 didOpen 的 languageId。
func languageIDForPath(p string) string {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".go":
		return "go"
	case ".ts":
		return "typescript"
	case ".tsx":
		return "typescriptreact"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".jsx":
		return "javascriptreact"
	case ".py", ".pyi":
		return "python"
	case ".json", ".jsonc":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".sh", ".bash", ".zsh":
		return "shellscript"
	case ".md":
		return "markdown"
	}
	return "plaintext"
}

// lspSpecForPath 按后缀选内置语言服务器（多个匹配时取目录表里第一个）。
func lspSpecForPath(p string) (lspSpec, bool) {
	ext := strings.ToLower(filepath.Ext(p))
	if ext == "" {
		return lspSpec{}, false
	}
	for _, s := range lspSpecs {
		for _, e := range s.Extensions {
			if e == ext {
				return s, true
			}
		}
	}
	return lspSpec{}, false
}

// openDocumentOnce 对同一文件只发一次 didOpen，并保存正文以供 restart 后恢复。
func (c *lspClient) openDocumentOnce(path string) {
	c.mu.Lock()
	_, seen := c.docs[path]
	c.mu.Unlock()
	if seen {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	doc := lspDocument{languageID: languageIDForPath(path), text: string(data)}
	c.mu.Lock()
	if _, exists := c.docs[path]; exists {
		c.mu.Unlock()
		return
	}
	c.docs[path] = doc
	c.mu.Unlock()
	_ = c.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": fileURI(path), "languageId": doc.languageID, "version": 1, "text": doc.text},
	})
}

// lspClientFor 确保某文件的服务器在运行并已打开文档。
func (tc *toolCtx) lspClientFor(file string) (*lspClient, error) {
	spec, ok := lspSpecForPath(file)
	if !ok {
		ext := filepath.Ext(file)
		if ext == "" {
			ext = "(no extension)"
		}
		return nil, fmt.Errorf("no LSP server configured for %s files", ext)
	}
	ws := tc.ws
	spec.Root = lspRootForPath(ws.Path, file, spec.Name)
	ws.lsp.mu.Lock()
	c := ws.lsp.clients[spec.Name]
	ws.lsp.mu.Unlock()
	if c == nil || c.currentState() != lspStateReady || c.root != spec.Root {
		if err := ws.lsp.start(ws, spec); err != nil {
			return nil, err
		}
		ws.lsp.mu.Lock()
		c = ws.lsp.clients[spec.Name]
		ws.lsp.mu.Unlock()
		if c == nil {
			return nil, fmt.Errorf("failed to create lsp client: %s", spec.Name)
		}
	}
	c.openDocumentOnce(file)
	return c, nil
}

// skipScanDir 判断扫描符号时该跳过的目录。
func skipScanDir(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "node_modules", "vendor", "dist", "build", "target", "out", "bin", "obj", "__pycache__", "coverage", "logs", "generated":
		return true
	}
	return false
}

// isSourceFile 判断是否是语言服务器可能处理的文件。
func isSourceFile(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".py", ".pyi", ".json", ".yaml", ".yml", ".sh", ".bash", ".md":
		return true
	}
	return false
}

// isIdentByte 判断标识符字符。
func isIdentByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// identifierIndex 找 symbol 作为完整标识符首次出现的位置（无则 -1）。
func identifierIndex(text, symbol string) int {
	if symbol == "" {
		return -1
	}
	start := 0
	for {
		idx := strings.Index(text[start:], symbol)
		if idx < 0 {
			return -1
		}
		idx += start
		before := idx == 0 || !isIdentByte(text[idx-1])
		after := idx+len(symbol) >= len(text) || !isIdentByte(text[idx+len(symbol)])
		if before && after {
			return idx
		}
		start = idx + len(symbol)
	}
}

// lineColAt 把字节偏移换算成 0 起的行/列。
func lineColAt(text string, idx int) (int, int) {
	line := strings.Count(text[:idx], "\n")
	last := strings.LastIndex(text[:idx], "\n")
	return line, idx - last - 1
}

// symbolPosition 在 root 下找 symbol 首次出现的文件/行/列。
func symbolPosition(root, symbol string) (string, int, int, bool) {
	type hit struct {
		path      string
		line, col int
	}
	var found hit
	ok := false
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || ok {
			return nil
		}
		if d.IsDir() {
			if p != root && skipScanDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !isSourceFile(p) {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		if idx := identifierIndex(string(data), symbol); idx >= 0 {
			line, col := lineColAt(string(data), idx)
			found = hit{path: p, line: line, col: col}
			ok = true
			return filepath.SkipAll
		}
		return nil
	})
	return found.path, found.line, found.col, ok
}

// uriToPath 把 file:// URI 还原成本地绝对路径。
func uriToPath(uri string) string {
	p := strings.TrimPrefix(uri, "file://")
	p = strings.TrimPrefix(p, "/")
	if len(p) > 1 && p[1] == ':' {
		p = p[:1] + p[1:]
	}
	return p
}

// readLineAt 读文件的某一行（0 起，去首尾空白并截断）。
func readLineAt(path string, line int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	if line < 0 || line >= len(lines) {
		return ""
	}
	return firstLine(strings.TrimSpace(lines[line]), 200)
}

// ===== 渲染 =====

// renderLocations 把 definition/references 响应渲染成 path:line:col 加该行内容。
func renderLocations(raw json.RawMessage) string {
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		var one map[string]any
		if err := json.Unmarshal(raw, &one); err != nil || one["uri"] == nil {
			return "No results."
		}
		list = []map[string]any{one}
	}
	var out []string
	for _, loc := range list {
		uri, _ := loc["uri"].(string)
		rng, _ := loc["range"].(map[string]any)
		start, _ := rng["start"].(map[string]any)
		line, _ := start["line"].(float64)
		col, _ := start["character"].(float64)
		p := uriToPath(uri)
		out = append(out, fmt.Sprintf("%s:%d:%d\n  %s", p, int(line)+1, int(col)+1, readLineAt(p, int(line))))
	}
	if len(out) == 0 {
		return "No results."
	}
	return strings.Join(out, "\n")
}

var symbolKindNames = []string{"", "File", "Module", "Namespace", "Package", "Class", "Method", "Property", "Field", "Constructor", "Enum", "Interface", "Function", "Variable", "Constant", "String", "Number", "Boolean", "Array", "Object", "Key", "Null", "EnumMember", "Struct", "Event", "Operator", "TypeParameter"}

// symbolKindName 把 LSP SymbolKind 数字换成名字。
func symbolKindName(k int) string {
	if k >= 0 && k < len(symbolKindNames) {
		return symbolKindNames[k]
	}
	return "Symbol"
}

// renderSymbolTree 把 documentSymbol 响应渲染成缩进大纲。
func renderSymbolTree(items []map[string]any, depth int, b *strings.Builder) {
	for _, it := range items {
		name, _ := it["name"].(string)
		kind, _ := it["kind"].(float64)
		rng, _ := it["range"].(map[string]any)
		start, _ := rng["start"].(map[string]any)
		line, _ := start["line"].(float64)
		b.WriteString(strings.Repeat("  ", depth))
		fmt.Fprintf(b, "%s (%s) line %d\n", name, symbolKindName(int(kind)), int(line)+1)
		kids, ok := it["children"].([]any)
		if !ok {
			continue
		}
		var childMaps []map[string]any
		for _, raw := range kids {
			if m, ok := raw.(map[string]any); ok {
				childMaps = append(childMaps, m)
			}
		}
		renderSymbolTree(childMaps, depth+1, b)
	}
}

// posParams 组装 textDocument/position 参数。
func posParams(file string, line, col int) map[string]any {
	return map[string]any{
		"textDocument": map[string]any{"uri": fileURI(file)},
		"position":     map[string]any{"line": line, "character": col},
	}
}

// strArg 取字符串参数。
func strArg(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

// ===== 工具 =====

var toolLSPSymbols = toolDef{
	Name: "lsp_symbols",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		fp := strArg(args, "file_path")
		if fp == "" {
			return "file_path is required", true
		}
		abs, err := tc.resolveWspath(fp)
		if err != nil {
			return err.Error(), true
		}
		if _, err := os.ReadFile(abs); err != nil {
			return fmt.Sprintf("read %s: %v", fp, err), true
		}
		c, err := tc.lspClientFor(abs)
		if err != nil {
			return err.Error(), true
		}
		raw, err := c.call(tc.ctx, "textDocument/documentSymbol", map[string]any{
			"textDocument": map[string]any{"uri": fileURI(abs)},
		})
		if err != nil {
			return fmt.Sprintf("documentSymbol failed: %v", err), true
		}
		var items []map[string]any
		if err := json.Unmarshal(raw, &items); err != nil {
			return fmt.Sprintf("parse symbols: %v", err), true
		}
		if len(items) == 0 {
			return fmt.Sprintf("No symbols found in %s.", fp), false
		}
		var b strings.Builder
		renderSymbolTree(items, 0, &b)
		return b.String(), false
	},
}

// symbolCall 是 definition / references 共用的“找位置 + 请求”流程。
func symbolCall(tc *toolCtx, args map[string]any, method string, extra map[string]any) (string, error) {
	symbol := strArg(args, "symbol")
	if symbol == "" {
		return "", fmt.Errorf("symbol is required")
	}
	root, err := tc.resolveWspath(strArg(args, "path"))
	if err != nil {
		return "", err
	}
	file, line, col, ok := symbolPosition(root, symbol)
	if !ok {
		return "", fmt.Errorf("symbol %q not found under %s", symbol, root)
	}
	c, err := tc.lspClientFor(file)
	if err != nil {
		return "", err
	}
	params := posParams(file, line, col)
	for k, v := range extra {
		params[k] = v
	}
	raw, err := c.call(tc.ctx, method, params)
	if err != nil {
		return "", fmt.Errorf("%s failed: %v", method, err)
	}
	return renderLocations(raw), nil
}

var toolLSPDefinition = toolDef{
	Name: "lsp_definition",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		out, err := symbolCall(tc, args, "textDocument/definition", nil)
		if err != nil {
			return err.Error(), true
		}
		return out, false
	},
}

var toolLSPReferences = toolDef{
	Name: "lsp_references",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		out, err := symbolCall(tc, args, "textDocument/references", map[string]any{
			"context": map[string]any{"includeDeclaration": true},
		})
		if err != nil {
			return err.Error(), true
		}
		return out, false
	},
}
var toolLSPCallHierarchy = toolDef{
	Name: "lsp_call_hierarchy",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		symbol := strArg(args, "symbol")
		if symbol == "" {
			return "symbol is required", true
		}
		direction := strArg(args, "direction")
		if direction != "outgoing" {
			direction = "incoming"
		}
		root, err := tc.resolveWspath(strArg(args, "path"))
		if err != nil {
			return err.Error(), true
		}
		file, line, col, ok := symbolPosition(root, symbol)
		if !ok {
			return fmt.Sprintf("symbol %q not found under %s", symbol, root), true
		}
		c, err := tc.lspClientFor(file)
		if err != nil {
			return err.Error(), true
		}
		raw, err := c.call(tc.ctx, "textDocument/prepareCallHierarchy", posParams(file, line, col))
		if err != nil {
			return fmt.Sprintf("prepareCallHierarchy failed: %v", err), true
		}
		var items []map[string]any
		if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
			return fmt.Sprintf("No call hierarchy available for %q.", symbol), false
		}
		method := "callHierarchy/incomingCalls"
		nodeKey := "from"
		if direction == "outgoing" {
			method = "callHierarchy/outgoingCalls"
			nodeKey = "to"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Call hierarchy for %s (%s):\n", symbol, direction)
		for _, item := range items {
			raw2, err := c.call(tc.ctx, method, map[string]any{"item": item})
			if err != nil {
				continue
			}
			var calls []map[string]any
			if err := json.Unmarshal(raw2, &calls); err != nil {
				continue
			}
			for _, call := range calls {
				node, _ := call[nodeKey].(map[string]any)
				name, _ := node["name"].(string)
				uri, _ := node["uri"].(string)
				rng, _ := node["range"].(map[string]any)
				start, _ := rng["start"].(map[string]any)
				ln, _ := start["line"].(float64)
				fmt.Fprintf(&b, "  %s  %s:%d\n", name, uriToPath(uri), int(ln)+1)
			}
		}
		return b.String(), false
	},
}

// diagEntry 是一条 LSP 诊断。
type diagEntry struct {
	Line     int
	Col      int
	Severity string
	Message  string
	Source   string
}

// severityName 把 LSP severity 数字换成名字。
func severityName(v float64) string {
	switch int(v) {
	case 1:
		return "error"
	case 2:
		return "warning"
	case 3:
		return "info"
	case 4:
		return "hint"
	}
	return "info"
}

// collectDiagnostics 从客户端缓存里取某 uri 的诊断。
func collectDiagnostics(c *lspClient, uri string) []diagEntry {
	c.mu.Lock()
	raw := c.diags[uri]
	c.mu.Unlock()
	if raw == nil {
		return nil
	}
	var params struct {
		Diagnostics []map[string]any `json:"diagnostics"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil
	}
	var out []diagEntry
	for _, d := range params.Diagnostics {
		rng, _ := d["range"].(map[string]any)
		start, _ := rng["start"].(map[string]any)
		line, _ := start["line"].(float64)
		col, _ := start["character"].(float64)
		msg, _ := d["message"].(string)
		src, _ := d["source"].(string)
		sev, _ := d["severity"].(float64)
		out = append(out, diagEntry{Line: int(line), Col: int(col), Severity: severityName(sev), Message: firstLine(msg, 300), Source: src})
	}
	return out
}

// waitDiagnostics 轮询等待首次发布的诊断（didOpen 之后服务器才会推）。
func waitDiagnostics(ctx context.Context, c *lspClient, uri string, timeout time.Duration) []diagEntry {
	deadline := time.Now().Add(timeout)
	for {
		if d := collectDiagnostics(c, uri); len(d) > 0 {
			return d
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// renderDiagEntries 渲染诊断列表。
func renderDiagEntries(path string, diags []diagEntry) []string {
	var out []string
	for _, d := range diags {
		src := ""
		if d.Source != "" {
			src = " [" + d.Source + "]"
		}
		out = append(out, fmt.Sprintf("%s:%d:%d %s: %s%s", path, d.Line+1, d.Col+1, d.Severity, d.Message, src))
	}
	return out
}

var toolLSPDiagnostics = toolDef{
	Name: "lsp_diagnostics",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		ws := tc.ws
		fp := strArg(args, "file_path")
		if fp != "" {
			abs, err := tc.resolveWspath(fp)
			if err != nil {
				return err.Error(), true
			}
			if _, err := os.ReadFile(abs); err != nil {
				return fmt.Sprintf("read %s: %v", fp, err), true
			}
			c, err := tc.lspClientFor(abs)
			if err != nil {
				return err.Error(), true
			}
			diags := waitDiagnostics(tc.ctx, c, fileURI(abs), 3*time.Second)
			if len(diags) == 0 {
				return fmt.Sprintf("No diagnostics for %s.", fp), false
			}
			return strings.Join(renderDiagEntries(abs, diags), "\n"), false
		}
		ws.lsp.mu.Lock()
		names := make([]string, 0, len(ws.lsp.clients))
		for n := range ws.lsp.clients {
			names = append(names, n)
		}
		ws.lsp.mu.Unlock()
		if len(names) == 0 {
			return "No LSP client is running; no project diagnostics available.", false
		}
		sort.Strings(names)
		var out []string
		for _, n := range names {
			ws.lsp.mu.Lock()
			c := ws.lsp.clients[n]
			ws.lsp.mu.Unlock()
			if c == nil {
				continue
			}
			c.mu.Lock()
			uris := make([]string, 0, len(c.diags))
			for u := range c.diags {
				uris = append(uris, u)
			}
			c.mu.Unlock()
			sort.Strings(uris)
			for _, u := range uris {
				out = append(out, renderDiagEntries(uriToPath(u), collectDiagnostics(c, u))...)
			}
		}
		if len(out) == 0 {
			return "No diagnostics reported by running LSP clients.", false
		}
		return strings.Join(out, "\n"), false
	},
}

var toolLSPRestart = toolDef{
	Name: "lsp_restart",
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		ws := tc.ws
		if name := strArg(args, "name"); name != "" {
			spec, ok := lspSpecByName(name)
			if !ok {
				return fmt.Sprintf("unknown LSP server %q", name), true
			}
			if err := ws.lsp.restart(ws, spec); err != nil {
				return err.Error(), true
			}
			return fmt.Sprintf("Restarted %s.", name), false
		}
		ws.lsp.mu.Lock()
		names := make([]string, 0, len(ws.lsp.clients))
		for n := range ws.lsp.clients {
			names = append(names, n)
		}
		ws.lsp.mu.Unlock()
		if len(names) == 0 {
			return "No LSP clients running.", false
		}
		sort.Strings(names)
		var done []string
		for _, n := range names {
			spec, ok := lspSpecByName(n)
			if !ok {
				continue
			}
			if err := ws.lsp.restart(ws, spec); err == nil {
				done = append(done, n)
			}
		}
		return fmt.Sprintf("Restarted %d LSP client(s): %s", len(done), strings.Join(done, ", ")), false
	},
}

// extraToolDefs 是 Stage 6 新增工具的行为表（描述/参数由目录提供）。
func extraToolDefs() []toolDef {
	return []toolDef{
		toolAdmAgentInfo,
		toolAgent,
		toolAgenticFetch,
		toolSourcegraph,
		toolWebSearch,
		toolJobOutput,
		toolJobKill,
		toolLSPSymbols,
		toolLSPDefinition,
		toolLSPReferences,
		toolLSPCallHierarchy,
		toolLSPDiagnostics,
		toolLSPRestart,
	}
}
