package server

// ===== 工作区 LSP 客户端（对应原版 internal/agent 的 LSP 客户端层 + /lsps/* 路由）=====
//
// 契约来源（2026-11-26 对原版 0.4.7 实测）：
//   GET  /v1/workspaces/{id}/lsps                 → 九个内置服务器的状态表
//   POST /v1/workspaces/{id}/lsps/start            → 200（异步；无文件上下文时实际不建客户端）
//   POST /v1/workspaces/{id}/lsps/stop             → 200（只停运行中的客户端，不清历史错误）
//   POST /v1/workspaces/{id}/lsps/{lsp}/start      → 200；未知名字 500 unknown LSP server %q
//   POST /v1/workspaces/{id}/lsps/{lsp}/restart    → 200（同步重启，失败会把错误写进状态）
//   GET  /v1/workspaces/{id}/lsps/{lsp}/diagnostics→ 无客户端 404 LSP client not found
//
// 状态值：0 = 未启动，1 = 启动中，2 = 就绪，3 = 错误（实测只能观察到 0 与 3）。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LSP 状态枚举（线上是数字）。
const (
	lspStateIdle     = 0
	lspStateStarting = 1
	lspStateReady    = 2
	lspStateError    = 3
)

// lspFailure 是一次建客户端失败的记录（用于 /lsps 状态里的 error/error_type）。
type lspFailure struct {
	Message   string
	ErrorType string
}

// lspClient 是一个运行中的语言服务器客户端。
type lspClient struct {
	spec lspSpec
	cmd  *exec.Cmd
	in   io.WriteCloser
	root string

	mu          sync.Mutex
	nextID      int64
	pending     map[int64]chan lspCallResponse
	diags       map[string]json.RawMessage
	docs        map[string]lspDocument
	ready       bool
	connectedAt time.Time
	done        chan struct{}
	waitDone    chan struct{}
	stopOnce    sync.Once
}

type lspDocument struct {
	languageID string
	text       string
}

type lspCallResponse struct {
	result json.RawMessage
	err    error
}

// lspManager 管理一个工作区的全部 LSP 客户端。
type lspManager struct {
	lifecycle sync.Mutex
	mu        sync.Mutex
	clients   map[string]*lspClient
	failures  map[string]lspFailure
}

// newLSPManager 建立空的管理器。
func newLSPManager() *lspManager {
	return &lspManager{clients: map[string]*lspClient{}, failures: map[string]lspFailure{}}
}

// ===== 状态表 =====

// statusMap 组装 GET /lsps 的响应（内置服务器 + 工作区自定义 lsp）。
func (m *lspManager) statusMap(ws *workspace) map[string]LSPState {
	out := make(map[string]LSPState, len(lspSpecs))
	for _, spec := range lspSpecs {
		out[spec.Name] = m.stateFor(spec)
	}
	// 工作区 config.lsp 里声明的自定义服务器（无 fix 建议）
	if m2 := ws.config.Merged(); m2 != nil {
		if raw, ok := m2["lsp"].(map[string]any); ok {
			for name := range raw {
				if _, exists := out[name]; exists {
					continue
				}
				if _, known := lspSpecByName(name); known {
					continue
				}
				out[name] = m.stateByName(name, lspSpec{Name: name})
			}
		}
	}
	return out
}

// stateFor 取某个内置服务器的状态。
func (m *lspManager) stateFor(spec lspSpec) LSPState {
	return m.stateByName(spec.Name, spec)
}

// stateByName 组装单个状态条目。
func (m *lspManager) stateByName(name string, spec lspSpec) LSPState {
	st := LSPState{Name: name, State: lspStateIdle}
	if spec.Name != "" {
		st.Fix = lspFixFor(spec)
		if spec.GuideURL != "" || spec.GuideNote != "" {
			st.Guide = &lspGuide{URL: spec.GuideURL, Note: spec.GuideNote}
		}
	}
	m.mu.Lock()
	client, running := m.clients[name]
	failure, failed := m.failures[name]
	m.mu.Unlock()
	if running {
		st.State = client.currentState()
		if st.State == lspStateReady {
			st.ConnectedAt = client.connectedAt
		}
	}
	if failed && !running {
		st.State = lspStateError
		st.Error = failure.Message
		st.ErrorType = failure.ErrorType
	}
	// reason：区分“包没装”与“运行时缺失”（与原版文案一致）
	if spec.Name != "" {
		installed := lspServerBinary(lspInstallDir(nil), spec) != ""
		switch {
		case st.State == lspStateReady:
			st.Reason = ""
		case !installed:
			if p := runtimeProbeFor(spec.RuntimeKind); !p.OK {
				st.Reason = "missing_runtime"
			} else {
				st.Reason = "missing_package"
			}
		default:
			st.Reason = "missing_package"
		}
	}
	return st
}

// currentState 返回客户端的当前状态值。
func (c *lspClient) currentState() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ready {
		return lspStateReady
	}
	return lspStateStarting
}

// ===== 启动 / 停止 =====

// createLSPClient 建立客户端（错误链与原版逐字一致：create → start server → start process）。
func createLSPClient(ws *workspace, spec lspSpec) (*lspClient, error) {
	c, err := startLanguageServer(ws, spec)
	if err != nil {
		return nil, fmt.Errorf("failed to create lsp client: %w", err)
	}
	return c, nil
}

// startLanguageServer 是错误链的中间层。

func lspRootForPath(wsPath, path, serverName string) string {
	if serverName != "gopls" {
		return wsPath
	}
	current := path
	if current == "" {
		current = wsPath
	}
	wsAbs, err := filepath.Abs(wsPath)
	if err != nil {
		wsAbs = filepath.Clean(wsPath)
	}
	current = resolveLSPPath(wsAbs, current)
	if info, err := os.Stat(current); err == nil && !info.IsDir() {
		current = filepath.Dir(current)
	}
	for {
		rel, err := filepath.Rel(wsAbs, current)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return wsAbs
		}
		if _, err := os.Stat(filepath.Join(current, "go.mod")); err == nil {
			return current
		}
		if current == wsAbs {
			break
		}
		current = filepath.Dir(current)
	}
	return wsAbs
}

// resolveLSPPath 把 HTTP start 提供的相对路径锚定到所属工作区。
func resolveLSPPath(wsPath, path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(wsPath, path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return filepath.Clean(path)
}

func startLanguageServer(ws *workspace, spec lspSpec) (*lspClient, error) {
	c, err := spawnLanguageServer(ws, spec)
	if err != nil {
		return nil, fmt.Errorf("failed to start language server: %w", err)
	}
	return c, nil
}

// spawnLanguageServer 真正起子进程并做 initialize 握手。
func spawnLanguageServer(ws *workspace, spec lspSpec) (*lspClient, error) {
	bin := spec.Command
	if installed := lspServerBinary(lspInstallDir(nil), spec); installed != "" {
		bin = installed
	}
	root := spec.Root
	if root == "" {
		root = ws.Path
	}
	cmd := exec.Command(bin, spec.Args...)
	cmd.Dir = root
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("failed to start process: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return nil, fmt.Errorf("failed to start process: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		return nil, fmt.Errorf("failed to start process: %w", err)
	}
	c := &lspClient{
		spec:     spec,
		cmd:      cmd,
		in:       in,
		root:     root,
		pending:  map[int64]chan lspCallResponse{},
		diags:    map[string]json.RawMessage{},
		docs:     map[string]lspDocument{},
		done:     make(chan struct{}),
		waitDone: make(chan struct{}),
	}
	go func() {
		c.readLoop(out)
		_ = cmd.Wait()
		c.stopOnce.Do(func() { close(c.done) })
		close(c.waitDone)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := c.initialize(ctx); err != nil {
		c.stop()
		return nil, fmt.Errorf("failed to initialize language server: %w", err)
	}
	c.mu.Lock()
	c.ready = true
	c.connectedAt = time.Now()
	c.mu.Unlock()
	return c, nil
}

// initialize 发送 initialize / initialized 完成握手。
func (c *lspClient) initialize(ctx context.Context) error {
	params := map[string]any{
		"processId":        nil,
		"clientInfo":       map[string]any{"name": "admAgent", "version": ServerVersion},
		"rootUri":          fileURI(c.root),
		"capabilities":     map[string]any{},
		"workspaceFolders": []any{map[string]any{"uri": fileURI(c.root), "name": filepath.Base(c.root)}},
	}
	if _, err := c.call(ctx, "initialize", params); err != nil {
		return err
	}
	return c.notify("initialized", map[string]any{})
}

// fileURI 把本地路径转成 file:// URI（Windows 盘符前补斜杠）。
func fileURI(path string) string {
	p := strings.ReplaceAll(path, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "file://" + p
}

func (c *lspClient) openDocumentText(path string, doc lspDocument) {
	c.mu.Lock()
	c.docs[path] = doc
	c.mu.Unlock()
	_ = c.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": fileURI(path), "languageId": doc.languageID, "version": 1, "text": doc.text},
	})
}

func (m *lspManager) start(ws *workspace, spec lspSpec) error {
	return m.startWithDocuments(ws, spec, nil)
}

func (m *lspManager) startWithDocuments(ws *workspace, spec lspSpec, initialDocs map[string]lspDocument) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	old := m.clients[spec.Name]
	if old != nil && old.currentState() == lspStateReady && old.root == spec.Root {
		m.mu.Unlock()
		return nil
	}
	delete(m.clients, spec.Name)
	m.mu.Unlock()
	docs := make(map[string]lspDocument, len(initialDocs))
	for path, doc := range initialDocs {
		docs[path] = doc
	}
	if old != nil {
		old.mu.Lock()
		for path, doc := range old.docs {
			docs[path] = doc
		}
		old.mu.Unlock()
		old.stop()
	}
	c, err := createLSPClient(ws, spec)
	if err != nil {
		errorType := "startup_failed"
		if errors.Is(err, exec.ErrNotFound) {
			errorType = "not_installed"
		}
		m.mu.Lock()
		m.failures[spec.Name] = lspFailure{Message: err.Error(), ErrorType: errorType}
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	m.clients[spec.Name] = c
	delete(m.failures, spec.Name)
	m.mu.Unlock()
	for path, doc := range docs {
		c.openDocumentText(path, doc)
	}
	return nil
}

// restart 停止后重启单个服务器，并恢复所有曾打开的文档。
func (m *lspManager) restart(ws *workspace, spec lspSpec) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	c := m.clients[spec.Name]
	delete(m.clients, spec.Name)
	m.mu.Unlock()
	docs := map[string]lspDocument{}
	if c != nil {
		c.mu.Lock()
		for path, doc := range c.docs {
			docs[path] = doc
		}
		c.mu.Unlock()
		c.stop()
		// HTTP/tool 显式 restart 的静态 spec 不带 Root；保留旧客户端所选的 module root。
		spec.Root = c.root
	}
	next, err := createLSPClient(ws, spec)
	if err != nil {
		m.mu.Lock()
		errorType := "startup_failed"
		if errors.Is(err, exec.ErrNotFound) {
			errorType = "not_installed"
		}
		m.failures[spec.Name] = lspFailure{Message: err.Error(), ErrorType: errorType}
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	m.clients[spec.Name] = next
	delete(m.failures, spec.Name)
	m.mu.Unlock()
	for path, doc := range docs {
		next.openDocumentText(path, doc)
	}
	return nil
}

func (m *lspManager) stopOne(name string) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	c, ok := m.clients[name]
	delete(m.clients, name)
	m.mu.Unlock()
	if ok {
		c.stop()
	}
}

// stopAll 停止全部客户端。
func (m *lspManager) stopAll() {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	clients := m.clients
	m.clients = map[string]*lspClient{}
	m.mu.Unlock()
	for _, c := range clients {
		c.stop()
	}
}

// diagnostics 取某个客户端收集到的诊断（无客户端返回 false）。
func (m *lspManager) diagnostics(name string) ([]json.RawMessage, bool) {
	m.mu.Lock()
	c, ok := m.clients[name]
	m.mu.Unlock()
	if !ok || c.currentState() != lspStateReady {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]json.RawMessage, 0, len(c.diags))
	for _, raw := range c.diags {
		var params struct {
			Diagnostics []json.RawMessage `json:"diagnostics"`
		}
		if err := json.Unmarshal(raw, &params); err != nil {
			continue
		}
		out = append(out, params.Diagnostics...)
	}
	return out, true
}

func (c *lspClient) stop() {
	c.stopOnce.Do(func() {
		close(c.done)
		if c.in != nil {
			_ = c.in.Close()
		}
		if c.cmd != nil && c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
	})
	if c.waitDone != nil {
		select {
		case <-c.waitDone:
		case <-time.After(2 * time.Second):
		}
	}
}

// ===== JSON-RPC =====

// notify 发一个通知（无 id）。
func (c *lspClient) notify(method string, params any) error {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return err
	}
	return c.write(body)
}

// call 发一个请求并等待响应。
func (c *lspClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan lspCallResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if err := c.write(body); err != nil {
		return nil, err
	}
	select {
	case res := <-ch:
		return res.result, res.err
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: %w", method, ctx.Err())
	case <-c.done:
		return nil, fmt.Errorf("%s: language server closed", method)
	}
}

// write 写一条 Content-Length 帧。
func (c *lspClient) write(body []byte) error {
	if c.in == nil {
		return fmt.Errorf("language server input closed")
	}
	header := "Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n"
	_, err := c.in.Write(append([]byte(header), body...))
	return err
}

// readLoop 持续读取服务端消息（响应分发给 pending，通知里收进诊断）。
func (c *lspClient) readLoop(out io.Reader) {
	reader := bufio.NewReaderSize(out, 64<<10)
	for {
		length := 0
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(line), "content-length:") {
				if n, err := strconv.Atoi(strings.TrimSpace(line[len("content-length:"):])); err == nil {
					length = n
				}
			}
		}
		if length <= 0 {
			continue
		}
		buf := make([]byte, length)
		if _, err := io.ReadFull(reader, buf); err != nil {
			return
		}
		c.dispatch(buf)
	}
}

// dispatch 处理一条消息。
func (c *lspClient) dispatch(raw []byte) {
	var envelope struct {
		ID     *int64          `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return
	}
	if envelope.Method == "textDocument/publishDiagnostics" && envelope.Params != nil {
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(envelope.Params, &params); err == nil && params.URI != "" {
			c.mu.Lock()
			c.diags[params.URI] = envelope.Params
			c.mu.Unlock()
		}
		return
	}
	if envelope.ID != nil {
		c.mu.Lock()
		ch, ok := c.pending[*envelope.ID]
		c.mu.Unlock()
		if ok {
			response := lspCallResponse{result: envelope.Result}
			if envelope.Error != nil {
				response.err = fmt.Errorf("language server error %d: %s", envelope.Error.Code, envelope.Error.Message)
			}
			select {
			case ch <- response:
			default:
			}
		}
	}
}

// ===== 路由 =====

// routeLSP 分发 /v1/workspaces/{id}/lsps/*。
func (s *Server) routeLSP(w http.ResponseWriter, r *http.Request, ws *workspace, sub []string) {
	if ws.lsp == nil {
		ws.lsp = newLSPManager()
	}
	if len(sub) == 0 {
		if r.Method != http.MethodGet {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		jsonEncode(w, http.StatusOK, ws.lsp.statusMap(ws))
		return
	}
	switch sub[0] {
	case "start":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.lspStart(w, r, ws, "")
	case "stop":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ws.lsp.stopAll()
		w.WriteHeader(http.StatusOK)
	default:
		name := sub[0]
		if len(sub) < 2 {
			jsonError(w, http.StatusNotFound, "unknown lsp endpoint")
			return
		}
		spec, known := lspSpecByName(name)
		switch sub[1] {
		case "start":
			if r.Method != http.MethodPost {
				jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			if !known {
				jsonError(w, http.StatusInternalServerError, fmt.Sprintf("unknown LSP server %q", name))
				return
			}
			s.lspStart(w, r, ws, spec.Name)
		case "restart":
			if r.Method != http.MethodPost {
				jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			if !known {
				jsonError(w, http.StatusInternalServerError, fmt.Sprintf("unknown LSP server %q", name))
				return
			}
			// restart 是同步的：失败只记进状态，响应仍为 200
			_ = ws.lsp.restart(ws, spec)
			w.WriteHeader(http.StatusOK)
		case "diagnostics":
			if r.Method != http.MethodGet {
				jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			diags, ok := ws.lsp.diagnostics(name)
			if !ok {
				jsonError(w, http.StatusNotFound, "LSP client not found")
				return
			}
			jsonEncode(w, http.StatusOK, map[string]any{"diagnostics": diags})
		default:
			jsonError(w, http.StatusNotFound, "unknown lsp endpoint")
		}
	}
}

// lspStart 处理 start（异步：与原版一致，无文件上下文时不会真正建客户端）。
func (s *Server) lspStart(w http.ResponseWriter, r *http.Request, ws *workspace, fixed string) {
	var body struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if r.ContentLength > 0 {
		if !decodeJSON(w, r, &body) {
			return
		}
	}
	name := fixed
	if name == "" {
		name = body.Name
	}
	if name != "" {
		if _, ok := lspSpecByName(name); !ok {
			jsonError(w, http.StatusInternalServerError, fmt.Sprintf("unknown LSP server %q", name))
			return
		}
	}
	// 只有拿到具体文件路径时才推开拓扑选服务器（原版实测：空工作区 start 不产生客户端）
	if body.Path != "" {
		path := resolveLSPPath(ws.Path, body.Path)
		targets := lspSpecsForPath(ws, path, name)
		for _, target := range targets {
			target.Root = lspRootForPath(ws.Path, path, target.Name)
			go func(spec lspSpec) { _ = ws.lsp.start(ws, spec) }(target)
		}
	}
	w.WriteHeader(http.StatusOK)
}

// lspSpecsForPath 按文件后缀挑出要启动的服务器（name 非空时只考虑它）。
func lspSpecsForPath(ws *workspace, path, name string) []lspSpec {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == "" {
		return nil
	}
	var out []lspSpec
	for _, spec := range lspSpecs {
		if name != "" && spec.Name != name {
			continue
		}
		for _, e := range spec.Extensions {
			if e == ext {
				out = append(out, spec)
				break
			}
		}
	}
	return out
}

// lspStopAll 停止本工作区的全部 LSP 客户端（ws.lsp 可能尚未惰性初始化）。
func (ws *workspace) lspStopAll() {
	if ws.lsp != nil {
		ws.lsp.stopAll()
	}
}
