package server

// ===== MCP 客户端（对应原版 internal/agent/tools/mcp + /v1/workspaces/{id}/mcp/*）=====
//
// 契约来源：2026-11-26 对原版 admAgent 0.4.7（0a9d8a）的实测取证——隔离环境 + 自建 stdio MCP 服务器：
//
//	GET  /mcp/states   → map[name]MCPClientInfo{error?,name,state,tool_count?,prompt_count?,resource_count?,connected_at}
//	POST /mcp/refresh-tools|refresh-prompts|refresh-resources → 200 空体；name 可省略=全部，未知 name 也 200
//	POST /mcp/read-resource → 200 数组 [{uri,mime_type?,text?,blob?}]；未知/禁用 → 500 + 固定文案
//	POST /mcp/get-prompt    → 200 {"prompt":"<首条 text 消息>"}；未知/禁用 → 500 + 固定文案
//	POST /mcp/docker/enable → 失败 500 "failed to start docker MCP: <err>"；此后 states 出现 docker 条目（disabled）
//	POST /mcp/docker/disable→ 200，states 里 docker 条目为 disabled
//
// 状态取值：disabled | starting | connected | error。
// 错误文案（逐字实测）：
//
//	mcp 'nope' not found; enabled MCP servers: broken, testsrv. Call list_mcp_resources without mcp_name to see their resources
//	mcp 'off' is disabled; enabled MCP servers: broken, testsrv
//
// 传输边界：stdio 保持换行 JSON-RPC；http 实现 Streamable HTTP 会话；sse 实现 legacy SSE endpoint 传输。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// MCP 状态字符串（线上取值为字符串，不是数字）。
const (
	mcpStateDisabled  = "disabled"
	mcpStateStarting  = "starting"
	mcpStateConnected = "connected"
	mcpStateError     = "error"
)

// mcpDefaultTimeout 是单次 JSON-RPC 请求的默认超时（config 可用 timeout 覆盖）。
const mcpDefaultTimeout = 30 * time.Second

// mcpDockerName 是 Docker MCP 网关在内置表里的名字（与配置项同名）。
const mcpDockerName = "docker"

// ===== 线上类型 =====

// MCPClientInfo 是 GET /mcp/states 的单个值。字段顺序与原版一致：
// error 在前、connected_at 在末尾，计数为空时省略。
type MCPClientInfo struct {
	Error         string    `json:"error,omitempty"`
	Name          string    `json:"name"`
	State         string    `json:"state"`
	ToolCount     int       `json:"tool_count,omitempty"`
	PromptCount   int       `json:"prompt_count,omitempty"`
	ResourceCount int       `json:"resource_count,omitempty"`
	ConnectedAt   time.Time `json:"connected_at"`
}

// mcpResourceContent 是 read-resource 的数组元素（注意 mime_type 为 snake_case）。
type mcpResourceContent struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mime_type,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// mcpGetPromptResponse 是 get-prompt 的响应体。
type mcpGetPromptResponse struct {
	Prompt string `json:"prompt"`
}

// ===== 配置 =====

// mcpServerConfig 是 admAgent.json 顶层 mcp.<name> 的解析结果。
type mcpServerConfig struct {
	Type          string
	Command       string
	Args          []string
	Env           map[string]string
	URL           string
	Headers       map[string]string
	Disabled      bool
	DisabledTools []string
	Timeout       time.Duration
}

// parseMCPConfig 从合并配置里解析 mcp 映射。
// command/args/env/url/headers 与原版一致做 shell 变量展开（os.ExpandEnv）。
func parseMCPConfig(merged map[string]any) map[string]mcpServerConfig {
	out := map[string]mcpServerConfig{}
	if merged == nil {
		return out
	}
	raw, ok := merged["mcp"].(map[string]any)
	if !ok {
		return out
	}
	for name, v := range raw {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		cfg := mcpServerConfig{Timeout: mcpDefaultTimeout}
		cfg.Type, _ = m["type"].(string)
		if cfg.Type == "" {
			cfg.Type = "stdio"
		}
		cfg.Command = expandEnvString(m["command"])
		cfg.URL = expandEnvString(m["url"])
		cfg.Disabled, _ = m["disabled"].(bool)
		if list, ok := m["args"].([]any); ok {
			for _, a := range list {
				if s, ok := a.(string); ok {
					cfg.Args = append(cfg.Args, os.ExpandEnv(s))
				}
			}
		}
		if em, ok := m["env"].(map[string]any); ok {
			cfg.Env = map[string]string{}
			for k, ev := range em {
				if s, ok := ev.(string); ok {
					cfg.Env[k] = os.ExpandEnv(s)
				}
			}
		}
		if hm, ok := m["headers"].(map[string]any); ok {
			cfg.Headers = map[string]string{}
			for k, hv := range hm {
				if s, ok := hv.(string); ok {
					cfg.Headers[k] = os.ExpandEnv(s)
				}
			}
		}
		if list, ok := m["disabled_tools"].([]any); ok {
			for _, a := range list {
				if s, ok := a.(string); ok {
					cfg.DisabledTools = append(cfg.DisabledTools, s)
				}
			}
		}
		switch tv := m["timeout"].(type) {
		case float64:
			if tv > 0 {
				cfg.Timeout = time.Duration(tv * float64(time.Second))
			}
		case string:
			if d, err := time.ParseDuration(tv); err == nil && d > 0 {
				cfg.Timeout = d
			}
		}
		out[name] = cfg
	}
	return out
}

// expandEnvString 取字符串字段并做环境变量展开。
func expandEnvString(v any) string {
	s, _ := v.(string)
	if s == "" {
		return ""
	}
	return os.ExpandEnv(s)
}

// ===== 客户端 =====

// mcpToolInfo 是一个 MCP 工具的声明。
type mcpToolInfo struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
}

// mcpPromptInfo 是一个 MCP Prompt 的声明。
type mcpPromptInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// mcpResourceInfo 是一个 MCP Resource 的声明。
type mcpResourceInfo struct {
	URI         string `json:"uri"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

// mcpClient 是一个 MCP 服务器连接（stdio、Streamable HTTP 或 legacy SSE）。
type mcpClient struct {
	name string
	cfg  mcpServerConfig

	mu          sync.Mutex
	state       string
	errMsg      string
	connectedAt time.Time
	tools       []mcpToolInfo
	prompts     []mcpPromptInfo
	resources   []mcpResourceInfo

	startMu sync.Mutex
	writeMu sync.Mutex
	rpcMu   sync.Mutex
	nextID  int64
	pending map[int64]chan json.RawMessage
	cmd     *exec.Cmd
	in      io.WriteCloser
	done    chan struct{}
	stopped bool
	started bool

	// 以下传输状态均由 rpcMu 保护；长连接仅受 stop 控制，不绑定启动调用的 ctx。
	transportCtx    context.Context
	transportCancel context.CancelFunc
	transportErr    error
	httpClient      *http.Client
	sessionID       string
	protocolVersion string
	lastEventID     string
	endpoint        string
}

// newMCPClient 构造一个尚未启动的客户端.
func newMCPClient(name string, cfg mcpServerConfig) *mcpClient {
	if cfg.Type == "" {
		cfg.Type = "stdio"
	}
	transportCtx, transportCancel := context.WithCancel(context.Background())
	st := mcpStateStarting
	if cfg.Disabled {
		st = mcpStateDisabled
	}
	return &mcpClient{
		name:            name,
		cfg:             cfg,
		state:           st,
		pending:         map[int64]chan json.RawMessage{},
		done:            make(chan struct{}),
		transportCtx:    transportCtx,
		transportCancel: transportCancel,
		httpClient:      &http.Client{},
	}
}

// info 返回线上状态对象。
func (c *mcpClient) info() MCPClientInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return MCPClientInfo{
		Error:         c.errMsg,
		Name:          c.name,
		State:         c.state,
		ToolCount:     len(c.tools),
		PromptCount:   len(c.prompts),
		ResourceCount: len(c.resources),
		ConnectedAt:   c.connectedAt,
	}
}

// start 建立连接并拉取三张列表（失败写入 error 状态，不返回错误给调用方以外的路径）。
func (c *mcpClient) start(ctx context.Context) error {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if c.cfg.Disabled {
		return nil
	}
	c.rpcMu.Lock()
	if c.stopped {
		c.rpcMu.Unlock()
		return c.connectionError()
	}
	if c.started {
		c.rpcMu.Unlock()
		if info := c.info(); info.State == mcpStateError {
			return fmt.Errorf("%s", info.Error)
		}
		return nil
	}
	c.started = true
	c.rpcMu.Unlock()
	var err error
	switch c.cfg.Type {
	case "stdio":
		err = c.startStdio()
	case "http", "sse":
		_, err = mcpHTTPURL(c.cfg.URL)
		if err == nil && c.cfg.Type == "sse" {
			err = c.startLegacySSE(ctx)
		}
	default:
		err = fmt.Errorf("mcp %q: unknown transport type %q", c.name, c.cfg.Type)
	}
	if err != nil {
		c.setError(err)
		c.stop()
		return err
	}

	if err := c.handshake(ctx); err != nil {
		c.setError(err)
		c.stop()
		return err
	}
	if err := c.refreshAll(ctx); err != nil {
		c.setError(err)
		c.stop()
		return err
	}
	c.rpcMu.Lock()
	if c.stopped {
		c.rpcMu.Unlock()
		return c.connectionError()
	}
	c.mu.Lock()
	c.state = mcpStateConnected
	c.errMsg = ""
	c.connectedAt = time.Now()
	c.mu.Unlock()
	c.rpcMu.Unlock()
	return nil
}

// setError 把客户端置为错误态。
func (c *mcpClient) setError(err error) {
	c.mu.Lock()
	c.state = mcpStateError
	c.errMsg = err.Error()
	c.mu.Unlock()
}

// startStdio 拉起子进程（错误文案与原版一致：裸 exec 错误）。
func (c *mcpClient) startStdio() error {
	cmd := exec.Command(c.cfg.Command, c.cfg.Args...)
	cmd.Env = append(os.Environ(), envPairs(c.cfg.Env)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	c.rpcMu.Lock()
	if c.stopped {
		c.rpcMu.Unlock()
		_ = in.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return io.EOF
	}
	c.cmd = cmd
	c.in = in
	c.rpcMu.Unlock()
	go c.readLoop(out)
	return nil
}

// stop 关闭连接（幂等）。
func (c *mcpClient) stop() {
	c.rpcMu.Lock()
	if c.stopped {
		c.rpcMu.Unlock()
		return
	}
	c.stopped = true
	close(c.done)
	c.transportCancel()
	// 不关闭响应 channel，避免与 dispatch 并发发送竞争；done 唤醒所有等待方。
	c.pending = map[int64]chan json.RawMessage{}
	in := c.in
	cmd := c.cmd
	sessionID := c.sessionID
	c.sessionID = ""
	c.rpcMu.Unlock()

	if in != nil {
		_ = in.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
	if c.cfg.Type == "http" && sessionID != "" {
		c.deleteHTTPSession(sessionID)
	}
	c.httpClient.CloseIdleConnections()
}

// handshake 完成 initialize / initialized。
func (c *mcpClient) handshake(ctx context.Context) error {
	version := "2024-11-05"
	if c.cfg.Type == "http" {
		version = "2025-03-26"
	}
	params := map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "admAgent", "version": ServerVersion},
	}
	raw, err := c.request(ctx, "initialize", params)
	if err != nil {
		return fmt.Errorf("calling %q: %w", "initialize", err)
	}
	var initialized struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(raw, &initialized); err != nil {
		return fmt.Errorf("invalid MCP initialize result: %w", err)
	}
	if initialized.ProtocolVersion != "" {
		version = initialized.ProtocolVersion
	}
	if c.cfg.Type == "http" {
		if version != "2025-03-26" && version != "2025-06-18" && version != "2025-11-25" {
			return fmt.Errorf("unsupported MCP HTTP protocol version %q", version)
		}
		c.rpcMu.Lock()
		c.protocolVersion = version
		c.rpcMu.Unlock()
	}
	if err := c.notifyContext(ctx, "notifications/initialized", map[string]any{}); err != nil {
		return err
	}
	if c.cfg.Type == "http" {
		return c.startHTTPStream(ctx)
	}
	return nil
}

// refreshAll 重新拉取工具 / Prompt / 资源三张列表。
func (c *mcpClient) refreshAll(ctx context.Context) error {
	if err := c.refreshTools(ctx); err != nil {
		return err
	}
	if err := c.refreshPrompts(ctx); err != nil {
		return err
	}
	return c.refreshResources(ctx)
}

// refreshTools 拉取工具列表。
func (c *mcpClient) refreshTools(ctx context.Context) error {
	raw, err := c.request(ctx, "tools/list", map[string]any{})
	if err != nil {
		return fmt.Errorf("failed to refresh MCP tools: %w", err)
	}
	var out struct {
		Tools []mcpToolInfo `json:"tools"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return fmt.Errorf("failed to refresh MCP tools: %w", err)
		}
	}
	c.mu.Lock()
	c.tools = out.Tools
	c.mu.Unlock()
	return nil
}

// refreshPrompts 拉取 Prompt 列表。
func (c *mcpClient) refreshPrompts(ctx context.Context) error {
	raw, err := c.request(ctx, "prompts/list", map[string]any{})
	if err != nil {
		return fmt.Errorf("failed to refresh MCP prompts: %w", err)
	}
	var out struct {
		Prompts []mcpPromptInfo `json:"prompts"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return fmt.Errorf("failed to refresh MCP prompts: %w", err)
		}
	}
	c.mu.Lock()
	c.prompts = out.Prompts
	c.mu.Unlock()
	return nil
}

// refreshResources 拉取资源列表。
func (c *mcpClient) refreshResources(ctx context.Context) error {
	raw, err := c.request(ctx, "resources/list", map[string]any{})
	if err != nil {
		return fmt.Errorf("failed to refresh MCP resources: %w", err)
	}
	var out struct {
		Resources []mcpResourceInfo `json:"resources"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return fmt.Errorf("failed to refresh MCP resources: %w", err)
		}
	}
	c.mu.Lock()
	c.resources = out.Resources
	c.mu.Unlock()
	return nil
}

// readResource 读取一个资源（返回线上数组形态）。
func (c *mcpClient) readResource(ctx context.Context, uri string) ([]mcpResourceContent, error) {
	raw, err := c.request(ctx, "resources/read", map[string]any{"uri": uri})
	if err != nil {
		return nil, err
	}
	var out struct {
		Contents []struct {
			URI      string `json:"uri"`
			MIMEType string `json:"mimeType"`
			MIMEAlt  string `json:"mime_type"`
			Text     string `json:"text"`
			Blob     string `json:"blob"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	list := make([]mcpResourceContent, 0, len(out.Contents))
	for _, ct := range out.Contents {
		mime := ct.MIMEType
		if mime == "" {
			mime = ct.MIMEAlt
		}
		list = append(list, mcpResourceContent{URI: ct.URI, MIMEType: mime, Text: ct.Text, Blob: ct.Blob})
	}
	return list, nil
}

// getPrompt 取一条 Prompt 的文本（只返回首条 text 消息，实测行为）。
func (c *mcpClient) getPrompt(ctx context.Context, promptID string, args map[string]any) (string, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.request(ctx, "prompts/get", map[string]any{"name": promptID, "arguments": args})
	if err != nil {
		return "", err
	}
	var out struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	for _, m := range out.Messages {
		if txt := mcpContentText(m.Content); txt != "" {
			return txt, nil
		}
	}
	return "", nil
}

// mcpContentText 从 content（对象或数组）里取第一段 text。
func mcpContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var one struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &one); err == nil {
		if one.Type == "text" || one.Text != "" {
			return one.Text
		}
		return ""
	}
	var many []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &many); err == nil {
		for _, c := range many {
			if c.Text != "" {
				return c.Text
			}
		}
	}
	return ""
}

// callTool 调用一个 MCP 工具，返回文本化结果。
func (c *mcpClient) callTool(ctx context.Context, tool string, args map[string]any) (string, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.request(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, ct := range out.Content {
		if ct.Text != "" {
			b.WriteString(ct.Text)
			b.WriteString("\n")
		}
	}
	text := strings.TrimRight(b.String(), "\n")
	if out.IsError {
		return text, fmt.Errorf("mcp tool %q returned an error", tool)
	}
	if text == "" {
		text = "(empty result)"
	}
	return text, nil
}

// ===== JSON-RPC =====

// notify 发送一条通知（无 id，不等响应）。
func (c *mcpClient) notify(method string, params any) error {
	return c.notifyContext(context.Background(), method, params)
}

func (c *mcpClient) notifyContext(ctx context.Context, method string, params any) error {
	requestCtx, cancel := c.mcpTimeoutContext(ctx)
	defer cancel()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return err
	}
	if c.cfg.Type == "http" {
		return c.postHTTP(requestCtx, body, 0)
	}
	if c.cfg.Type == "sse" {
		return c.postLegacySSE(requestCtx, body)
	}
	return c.writeMessage(body)
}

// request 将 stdio / HTTP / legacy SSE 请求统一登记到 pending，由 dispatch 按 JSON-RPC id 回送。
func (c *mcpClient) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	timeout := c.cfg.Timeout
	if timeout <= 0 {
		timeout = mcpDefaultTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	c.rpcMu.Lock()
	if c.stopped {
		c.rpcMu.Unlock()
		return nil, c.connectionError()
	}
	if c.cfg.Type == "sse" && c.transportErr != nil {
		err := c.transportErr
		c.rpcMu.Unlock()
		return nil, err
	}
	c.nextID++
	id := c.nextID
	ch := make(chan json.RawMessage, 1)
	c.pending[id] = ch
	c.rpcMu.Unlock()
	defer func() {
		c.rpcMu.Lock()
		delete(c.pending, id)
		c.rpcMu.Unlock()
	}()

	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	switch c.cfg.Type {
	case "http":
		err = c.postHTTP(reqCtx, body, id)
	case "sse":
		err = c.postLegacySSE(reqCtx, body)
	default:
		err = c.writeMessage(body)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if reqCtx.Err() != nil {
			return nil, fmt.Errorf("%s: timed out waiting for MCP response", method)
		}
		return nil, err
	}
	select {
	case res := <-ch:
		if rpcErr := decodeDispatchError(res); rpcErr != nil {
			return nil, rpcErr
		}
		return res, nil
	case <-reqCtx.Done():
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%s: timed out waiting for MCP response", method)
	case <-c.done:
		return nil, c.connectionError()
	}
}

func decodeDispatchError(raw json.RawMessage) error {
	var e struct {
		Message   string `json:"__error__"`
		Transport string `json:"__transport_error__"`
		Code      int    `json:"code"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return nil
	}
	if e.Transport != "" {
		return errors.New(e.Transport)
	}
	if e.Message != "" {
		return fmt.Errorf("mcp error %d: %s", e.Code, e.Message)
	}
	return nil
}

func (c *mcpClient) connectionError() error {
	c.rpcMu.Lock()
	err := c.transportErr
	c.rpcMu.Unlock()
	if err != nil {
		return err
	}
	return io.EOF
}

func (c *mcpClient) mcpTimeoutContext(parent context.Context) (context.Context, context.CancelFunc) {
	timeout := c.cfg.Timeout
	if timeout <= 0 {
		timeout = mcpDefaultTimeout
	}
	return context.WithTimeout(parent, timeout)
}

func mcpHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("invalid MCP HTTP URL %q", raw)
	}
	return u, nil
}

func (c *mcpClient) applyHeaders(req *http.Request, includeProtocol bool) {
	for k, v := range c.cfg.Headers {
		req.Header.Set(k, v)
	}
	c.rpcMu.Lock()
	sessionID, version := c.sessionID, c.protocolVersion
	c.rpcMu.Unlock()
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	if includeProtocol && version != "" {
		req.Header.Set("Mcp-Protocol-Version", version)
	}
}

func (c *mcpClient) newHTTPRequest(ctx context.Context, method, target string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	c.applyHeaders(req, true)
	return req, nil
}

func (c *mcpClient) captureHTTPHeaders(resp *http.Response) error {
	sessionID := resp.Header.Get("Mcp-Session-Id")
	version := resp.Header.Get("Mcp-Protocol-Version")
	c.rpcMu.Lock()
	defer c.rpcMu.Unlock()
	if version != "" && c.protocolVersion != "" && version != c.protocolVersion {
		return fmt.Errorf("MCP protocol version mismatch: server returned %q, expected %q", version, c.protocolVersion)
	}
	if sessionID != "" {
		if c.sessionID != "" && c.sessionID != sessionID {
			return fmt.Errorf("MCP session id changed from %q to %q", c.sessionID, sessionID)
		}
		c.sessionID = sessionID
	}
	return nil
}

func (c *mcpClient) postHTTP(ctx context.Context, body []byte, responseID int64) error {
	req, err := c.newHTTPRequest(ctx, http.MethodPost, c.cfg.URL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := c.captureHTTPHeaders(resp); err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return fmt.Errorf("mcp http %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if resp.StatusCode == http.StatusAccepted {
		return nil // 202 表示服务器会通过 GET SSE 流发送响应。
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch mediaType {
	case "application/json":
		data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if err != nil {
			return err
		}
		return c.dispatchJSONRPC(data)
	case "text/event-stream":
		if responseID == 0 {
			return fmt.Errorf("MCP notification unexpectedly received an SSE stream")
		}
		return c.readSSEUntilResponse(resp.Body, responseID)
	default:
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return fmt.Errorf("unsupported MCP HTTP response content type %q: %s", mediaType, strings.TrimSpace(string(data)))
	}
}

func (c *mcpClient) dispatchJSONRPC(data []byte) error {
	var batch []json.RawMessage
	if len(strings.TrimSpace(string(data))) > 0 && strings.TrimSpace(string(data))[0] == '[' {
		if err := json.Unmarshal(data, &batch); err != nil {
			return err
		}
		for _, message := range batch {
			c.dispatch(message)
		}
		return nil
	}
	if !json.Valid(data) {
		return fmt.Errorf("invalid JSON-RPC response")
	}
	c.dispatch(data)
	return nil
}

func (c *mcpClient) readSSEUntilResponse(body io.Reader, responseID int64) error {
	reader := bufio.NewReader(body)
	for {
		event, err := readMCPSSEEvent(reader)
		if err != nil {
			return err
		}
		if event.ID != "" {
			c.rpcMu.Lock()
			c.lastEventID = event.ID
			c.rpcMu.Unlock()
		}
		if len(event.Data) == 0 {
			continue
		}
		if err := c.dispatchJSONRPC([]byte(event.Data)); err != nil {
			return err
		}
		if jsonRPCMessageID(event.Data) == responseID {
			return nil
		}
	}
}

func jsonRPCMessageID(data string) int64 {
	var env struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal([]byte(data), &env) != nil {
		return 0
	}
	var id int64
	_ = json.Unmarshal(env.ID, &id)
	return id
}

type mcpSSEEvent struct {
	Event string
	Data  string
	ID    string
}

func readMCPSSEEvent(reader *bufio.Reader) (mcpSSEEvent, error) {
	var event mcpSSEEvent
	var data []string
	for {
		line, err := reader.ReadString('\n')
		if err != nil && len(line) == 0 {
			return event, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			event.Data = strings.Join(data, "\n")
			return event, nil
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			value = ""
		} else {
			value = strings.TrimPrefix(value, " ")
		}
		switch field {
		case "event":
			event.Event = value
		case "data":
			data = append(data, value)
		case "id":
			if !strings.ContainsRune(value, '\x00') {
				event.ID = value
			}
		}
		if err != nil {
			event.Data = strings.Join(data, "\n")
			return event, err
		}
	}
}

func (c *mcpClient) startHTTPStream(ctx context.Context) error {
	go c.httpSSELoop()
	return nil
}

func (c *mcpClient) httpSSELoop() {
	lastEventID := ""
	for {
		if c.transportCtx.Err() != nil {
			return
		}
		req, err := c.newHTTPRequest(c.transportCtx, http.MethodGet, c.cfg.URL, nil)
		if err != nil {
			c.failTransport(err)
			return
		}
		c.rpcMu.Lock()
		lastEventID = c.lastEventID
		c.rpcMu.Unlock()
		if lastEventID != "" {
			req.Header.Set("Last-Event-ID", lastEventID)
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			if c.transportCtx.Err() != nil {
				return
			}
			select {
			case <-time.After(200 * time.Millisecond):
			case <-c.transportCtx.Done():
				return
			}
			continue
		}
		if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			return // GET event stream 是可选能力。
		}
		if resp.StatusCode >= 300 {
			resp.Body.Close()
			c.failTransport(fmt.Errorf("MCP SSE GET returned HTTP %d", resp.StatusCode))
			return
		}
		if err := c.captureHTTPHeaders(resp); err != nil {
			resp.Body.Close()
			c.failTransport(err)
			return
		}
		mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if mediaType != "text/event-stream" {
			resp.Body.Close()
			c.failTransport(fmt.Errorf("MCP SSE GET returned content type %q", mediaType))
			return
		}
		reader := bufio.NewReader(resp.Body)
		for {
			event, readErr := readMCPSSEEvent(reader)
			if event.ID != "" {
				lastEventID = event.ID
				c.rpcMu.Lock()
				c.lastEventID = event.ID
				c.rpcMu.Unlock()
			}
			if len(event.Data) != 0 {
				if err := c.dispatchJSONRPC([]byte(event.Data)); err != nil {
					c.failTransport(err)
					resp.Body.Close()
					return
				}
			}
			if readErr != nil {
				break
			}
		}
		resp.Body.Close()
		if c.transportCtx.Err() != nil {
			return
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-c.transportCtx.Done():
			return
		}
	}
}

func (c *mcpClient) startLegacySSE(ctx context.Context) error {
	connectCtx, connectCancel := c.mcpTimeoutContext(ctx)
	defer connectCancel()
	streamCtx, streamCancel := context.WithCancel(c.transportCtx)
	req, err := c.newHTTPRequest(streamCtx, http.MethodGet, c.cfg.URL, nil)
	if err != nil {
		streamCancel()
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	type responseResult struct {
		resp *http.Response
		err  error
	}
	responseCh := make(chan responseResult, 1)
	go func() {
		resp, err := c.httpClient.Do(req)
		responseCh <- responseResult{resp: resp, err: err}
	}()
	var resp *http.Response
	select {
	case <-connectCtx.Done():
		streamCancel()
		return connectCtx.Err()
	case <-c.transportCtx.Done():
		streamCancel()
		return io.EOF
	case response := <-responseCh:
		if response.err != nil {
			streamCancel()
			return response.err
		}
		resp = response.resp
	}
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		streamCancel()
		return fmt.Errorf("mcp sse GET %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType != "text/event-stream" {
		resp.Body.Close()
		streamCancel()
		return fmt.Errorf("mcp sse GET returned content type %q", mediaType)
	}
	reader := bufio.NewReader(resp.Body)
	type endpointResult struct {
		data string
		err  error
	}
	endpointCh := make(chan endpointResult, 1)
	go func() {
		for {
			event, readErr := readMCPSSEEvent(reader)
			if readErr != nil {
				endpointCh <- endpointResult{err: readErr}
				return
			}
			if event.Event == "endpoint" && event.Data != "" {
				endpointCh <- endpointResult{data: event.Data}
				return
			}
		}
	}()
	var endpoint string
	select {
	case <-connectCtx.Done():
		streamCancel()
		resp.Body.Close()
		return connectCtx.Err()
	case <-c.transportCtx.Done():
		streamCancel()
		resp.Body.Close()
		return io.EOF
	case result := <-endpointCh:
		if result.err != nil {
			resp.Body.Close()
			streamCancel()
			return result.err
		}
		endpoint = result.data
	}
	base, _ := url.Parse(c.cfg.URL)
	endpointURL, err := url.Parse(endpoint)
	if err != nil {
		resp.Body.Close()
		streamCancel()
		return fmt.Errorf("invalid MCP SSE endpoint %q: %w", endpoint, err)
	}
	c.rpcMu.Lock()
	c.endpoint = base.ResolveReference(endpointURL).String()
	c.rpcMu.Unlock()
	c.rpcMu.Lock()
	if c.stopped {
		c.rpcMu.Unlock()
		streamCancel()
		_ = resp.Body.Close()
		return io.EOF
	}
	previousCancel := c.transportCancel
	c.transportCancel = func() {
		streamCancel()
		previousCancel()
	}
	c.rpcMu.Unlock()
	go func() {
		defer resp.Body.Close()
		for {
			event, readErr := readMCPSSEEvent(reader)
			if len(event.Data) != 0 {
				c.dispatchJSONRPC([]byte(event.Data))
			}
			if readErr != nil {
				if c.transportCtx.Err() == nil {
					c.failTransport(readErr)
				}
				return
			}
		}
	}()
	return nil
}

func (c *mcpClient) postLegacySSE(ctx context.Context, body []byte) error {
	c.rpcMu.Lock()
	endpoint := c.endpoint
	c.rpcMu.Unlock()
	if endpoint == "" {
		return fmt.Errorf("mcp SSE endpoint not received")
	}
	req, err := c.newHTTPRequest(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return fmt.Errorf("mcp sse POST %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return nil
}

func (c *mcpClient) deleteHTTPSession(sessionID string) {
	ctx, cancel := c.mcpTimeoutContext(context.Background())
	defer cancel()
	req, err := c.newHTTPRequest(ctx, http.MethodDelete, c.cfg.URL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Mcp-Session-Id", sessionID)
	resp, err := c.httpClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func (c *mcpClient) failTransport(err error) {
	if err == nil {
		return
	}
	c.rpcMu.Lock()
	if c.transportErr == nil {
		c.transportErr = err
	}
	for _, ch := range c.pending {
		payload, _ := json.Marshal(map[string]string{"__transport_error__": err.Error()})
		select {
		case ch <- payload:
		default:
		}
	}
	c.rpcMu.Unlock()
}

// decodeJSONRPC 解析单条 JSON-RPC 响应（保留旧 HTTP 辅助接口）。
func decodeJSONRPC(data []byte) (json.RawMessage, error) {
	trim := strings.TrimSpace(string(data))
	if strings.HasPrefix(trim, "event:") || strings.HasPrefix(trim, "data:") {
		for _, line := range strings.Split(trim, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "data:") {
				trim = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				break
			}
		}
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(trim), &env); err != nil {
		return nil, err
	}
	if env.Error != nil {
		return nil, fmt.Errorf("mcp error %d: %s", env.Error.Code, env.Error.Message)
	}
	return env.Result, nil
}

// writeMessage 写一行 JSON（MCP stdio 用换行分隔，不是 Content-Length 帧）。
func (c *mcpClient) writeMessage(body []byte) error {
	c.rpcMu.Lock()
	in := c.in
	c.rpcMu.Unlock()
	if in == nil {
		return fmt.Errorf("mcp connection closed")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err := in.Write(append(body, '\n'))
	return err
}

// readLoop 持续读取子进程输出并按 id 分发。
func (c *mcpClient) readLoop(out io.Reader) {
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		c.dispatch([]byte(line))
	}
	if err := scanner.Err(); err != nil && c.transportCtx.Err() == nil {
		c.failTransport(err)
	} else if c.transportCtx.Err() == nil {
		c.failTransport(io.EOF)
	}
}

// dispatch 处理一条服务端消息。
func (c *mcpClient) dispatch(raw []byte) {
	var env struct {
		ID     *int64          `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	if env.ID == nil {
		return // 通知（服务端 → 客户端），当前不需要处理
	}
	c.rpcMu.Lock()
	ch, ok := c.pending[*env.ID]
	c.rpcMu.Unlock()
	if !ok {
		return
	}
	if env.Error != nil {
		payload, _ := json.Marshal(map[string]any{"__error__": env.Error.Message, "code": env.Error.Code})
		select {
		case ch <- payload:
		default:
		}
		return
	}
	select {
	case ch <- env.Result:
	default:
	}
}

// ===== 工作区级管理器 =====

// mcpManager 管理一个工作区的全部 MCP 客户端（含 docker 网关条目）。
type mcpManager struct {
	mu       sync.Mutex
	clients  map[string]*mcpClient
	dockerOn bool
	touched  bool // docker 条目是否被 docker/* 操作创建过
}

// newMCPManager 按配置建立客户端集合，并异步启动。
func newMCPManager(ws *workspace) *mcpManager {
	m := &mcpManager{clients: map[string]*mcpClient{}}
	for name, cfg := range parseMCPConfig(ws.config.Merged()) {
		if name == mcpDockerName {
			continue // docker 由 docker/enable 单独管理
		}
		m.clients[name] = newMCPClient(name, cfg)
	}
	return m
}

// startAll 异步启动全部客户端（原版同样是异步，state 会先出现 starting）。
func (m *mcpManager) startAll() {
	m.mu.Lock()
	list := make([]*mcpClient, 0, len(m.clients))
	for _, c := range m.clients {
		list = append(list, c)
	}
	m.mu.Unlock()
	for _, c := range list {
		go func(c *mcpClient) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			_ = c.start(ctx)
		}(c)
	}
}

// stopAll 关闭全部客户端。
func (m *mcpManager) stopAll() {
	m.mu.Lock()
	list := make([]*mcpClient, 0, len(m.clients))
	for _, c := range m.clients {
		list = append(list, c)
	}
	m.mu.Unlock()
	for _, c := range list {
		c.stop()
	}
}

// states 组装 GET /mcp/states。
func (m *mcpManager) states() map[string]MCPClientInfo {
	m.mu.Lock()
	names := make([]string, 0, len(m.clients))
	for name := range m.clients {
		names = append(names, name)
	}
	touched := m.touched
	m.mu.Unlock()

	out := make(map[string]MCPClientInfo, len(names)+1)
	for _, name := range names {
		m.mu.Lock()
		c := m.clients[name]
		m.mu.Unlock()
		if c != nil {
			out[name] = c.info()
		}
	}
	if touched {
		out[mcpDockerName] = MCPClientInfo{Name: mcpDockerName, State: mcpStateDisabled}
	}
	return out
}

// enabledNames 返回「已启用」的服务器名（按字典序；disabled 不算）。
func (m *mcpManager) enabledNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.clients))
	for name, c := range m.clients {
		if c.cfg.Disabled {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// enabledNamesLabel 把启用列表渲染成错误文案里的片段（空时用原版文案）。
func (m *mcpManager) enabledNamesLabel() string {
	names := m.enabledNames()
	if len(names) == 0 {
		return "none (no MCP server is enabled)"
	}
	return strings.Join(names, ", ")
}

// lookup 按名字取客户端，返回与原版逐字一致的错误。
func (m *mcpManager) lookup(name string) (*mcpClient, error) {
	m.mu.Lock()
	c, ok := m.clients[name]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("mcp '%s' not found; enabled MCP servers: %s. Call list_mcp_resources without mcp_name to see their resources",
			name, m.enabledNamesLabel())
	}
	info := c.info()
	if info.State == mcpStateDisabled || c.cfg.Disabled {
		return nil, fmt.Errorf("mcp '%s' is disabled; enabled MCP servers: %s", name, m.enabledNamesLabel())
	}
	return c, nil
}

// refresh 刷新工具 / Prompt / 资源；name 为空表示全部（未知 name 静默忽略，实测为 200）。
func (m *mcpManager) refresh(kind, name string) {
	m.mu.Lock()
	targets := make([]*mcpClient, 0, len(m.clients))
	for n, c := range m.clients {
		if name != "" && n != name {
			continue
		}
		if c.cfg.Disabled {
			continue
		}
		targets = append(targets, c)
	}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, c := range targets {
		if c.info().State != mcpStateConnected {
			continue
		}
		var err error
		switch kind {
		case "tools":
			err = c.refreshTools(ctx)
		case "prompts":
			err = c.refreshPrompts(ctx)
		case "resources":
			err = c.refreshResources(ctx)
		}
		if err == nil {
			c.mu.Lock()
			c.connectedAt = time.Now()
			c.mu.Unlock()
		}
	}
}

// dockerEnable 尝试启动 Docker MCP 网关；失败返回原版同款错误。
func (m *mcpManager) dockerEnable() error {
	m.mu.Lock()
	m.touched = true
	m.mu.Unlock()

	cfg := mcpServerConfig{Type: "stdio", Command: "docker", Args: []string{"run", "-i", "--rm", "mcp/gateway"}, Timeout: 20 * time.Second}
	client := newMCPClient(mcpDockerName, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.start(ctx); err != nil {
		client.stop()
		m.mu.Lock()
		delete(m.clients, mcpDockerName)
		m.dockerOn = false
		m.mu.Unlock()
		return fmt.Errorf("failed to start docker MCP: %w", err)
	}
	m.mu.Lock()
	m.clients[mcpDockerName] = client
	m.dockerOn = true
	m.mu.Unlock()
	return nil
}

// dockerDisable 停用 docker 网关（条目保留为 disabled）。
func (m *mcpManager) dockerDisable() {
	m.mu.Lock()
	c := m.clients[mcpDockerName]
	delete(m.clients, mcpDockerName)
	m.dockerOn = false
	m.touched = true
	m.mu.Unlock()
	if c != nil {
		c.stop()
	}
}

// ===== 路由：/v1/workspaces/{id}/mcp/* =====

// routeMCP 分发 MCP 端点。
func (s *Server) routeMCP(w http.ResponseWriter, r *http.Request, ws *workspace, sub []string) {
	if len(sub) == 0 {
		jsonError(w, http.StatusNotFound, "mcp endpoint required")
		return
	}
	mgr := ws.mcpManager()
	switch sub[0] {
	case "states":
		if r.Method != http.MethodGet {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		jsonEncode(w, http.StatusOK, mgr.states())
	case "refresh-tools", "refresh-prompts", "refresh-resources":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body MCPNameRequest
		if r.ContentLength > 0 {
			if !decodeJSON(w, r, &body) {
				return
			}
		}
		kind := strings.TrimPrefix(sub[0], "refresh-")
		mgr.refresh(kind, body.Name)
		w.WriteHeader(http.StatusOK)
	case "read-resource":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body MCPReadResourceRequest
		if !decodeJSON(w, r, &body) {
			return
		}
		client, err := mgr.lookup(body.Name)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		contents, err := client.readResource(ctx, body.URI)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		jsonEncode(w, http.StatusOK, contents)
	case "get-prompt":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body MCPGetPromptRequest
		if !decodeJSON(w, r, &body) {
			return
		}
		client, err := mgr.lookup(body.ClientID)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		prompt, err := client.getPrompt(ctx, body.PromptID, body.Args)
		if err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		jsonEncode(w, http.StatusOK, mcpGetPromptResponse{Prompt: prompt})
	case "docker":
		if len(sub) < 2 {
			jsonError(w, http.StatusNotFound, "docker action required")
			return
		}
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		switch sub[1] {
		case "enable":
			if err := mgr.dockerEnable(); err != nil {
				jsonError(w, http.StatusInternalServerError, err.Error())
				return
			}
			w.WriteHeader(http.StatusOK)
		case "disable":
			mgr.dockerDisable()
			w.WriteHeader(http.StatusOK)
		default:
			jsonError(w, http.StatusNotFound, "unknown docker action")
		}
	default:
		jsonError(w, http.StatusNotFound, "unknown mcp endpoint")
	}
}

// mcpManager 惰性建立（workspace 创建时即建，这里兜底）。
func (ws *workspace) mcpManager() *mcpManager {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.mcp == nil {
		ws.mcp = newMCPManager(ws)
		ws.mcp.startAll()
	}
	return ws.mcp
}

// mcpStopAll 停止本工作区的全部 MCP 客户端。
func (ws *workspace) mcpStopAll() {
	ws.mu.Lock()
	mgr := ws.mcp
	ws.mu.Unlock()
	if mgr != nil {
		mgr.stopAll()
	}
}

// ===== agent 工具：MCP 资源与工具 =====

// mcpToolDefs 把 MCP 的工具与两条资源元工具注册进 agent 工具目录。
func (ws *workspace) mcpToolDefs() []toolDef {
	mgr := ws.mcpManager()
	mgr.mu.Lock()
	clients := make([]*mcpClient, 0, len(mgr.clients))
	for _, c := range mgr.clients {
		clients = append(clients, c)
	}
	mgr.mu.Unlock()

	// 原版仅在配置了 MCP 服务器时才注册资源类工具（无 MCP 时工具集是 26 个）
	hasMCP := false
	for _, c := range clients {
		if !c.cfg.Disabled {
			hasMCP = true
			break
		}
	}
	out := []toolDef{}
	if hasMCP {
		out = append(out, toolListMCPResources, toolReadMCPResource)
	}
	for _, c := range clients {
		if c.cfg.Disabled {
			continue
		}
		info := c.info()
		if info.State != mcpStateConnected {
			continue
		}
		c.mu.Lock()
		tools := append([]mcpToolInfo{}, c.tools...)
		c.mu.Unlock()
		for _, t := range tools {
			if containsString(c.cfg.DisabledTools, t.Name) {
				continue
			}
			name := "mcp_" + c.name + "_" + t.Name
			server := c.name
			toolName := t.Name
			desc := t.Description
			if desc == "" {
				desc = fmt.Sprintf("MCP tool %q from server %q", toolName, server)
			} else {
				desc = fmt.Sprintf("[MCP %s] %s", server, desc)
			}
			params := t.InputSchema
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			out = append(out, toolDef{
				Name:   name,
				Desc:   desc,
				Params: params,
				Run: func(tc *toolCtx, args map[string]any) (string, bool) {
					client, err := tc.ws.mcpManager().lookup(server)
					if err != nil {
						return err.Error(), true
					}
					ctx, cancel := context.WithTimeout(tc.ctx, 120*time.Second)
					defer cancel()
					text, err := client.callTool(ctx, toolName, args)
					if err != nil {
						return err.Error(), true
					}
					return text, false
				},
			})
		}
	}
	return out
}

// toolListMCPResources 列出已连接 MCP 服务器的资源（可选 mcp_name 过滤）。
var toolListMCPResources = toolDef{
	Name: "list_mcp_resources",
	Desc: "List MCP resources exposed by the configured MCP servers. Omit mcp_name to list every connected server.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"mcp_name": map[string]any{"type": "string", "description": "Optional MCP server name"},
		},
		"additionalProperties": false,
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		mgr := tc.ws.mcpManager()
		want, _ := args["mcp_name"].(string)
		if want != "" {
			client, err := mgr.lookup(want)
			if err != nil {
				return err.Error(), true
			}
			return formatMCPResources(client), false
		}
		mgr.mu.Lock()
		names := make([]string, 0, len(mgr.clients))
		for name, c := range mgr.clients {
			if !c.cfg.Disabled {
				names = append(names, name)
			}
		}
		mgr.mu.Unlock()
		if len(names) == 0 {
			return "No MCP servers are configured.", false
		}
		sort.Strings(names)
		var b strings.Builder
		for _, name := range names {
			mgr.mu.Lock()
			client := mgr.clients[name]
			mgr.mu.Unlock()
			if client == nil {
				continue
			}
			b.WriteString(formatMCPResources(client))
		}
		return strings.TrimRight(b.String(), "\n"), false
	},
}

// formatMCPResources 把一台服务器的资源列表渲染成文本。
func formatMCPResources(c *mcpClient) string {
	info := c.info()
	if info.State != mcpStateConnected {
		return fmt.Sprintf("%s: state=%s %s\n", c.name, info.State, info.Error)
	}
	c.mu.Lock()
	resources := append([]mcpResourceInfo{}, c.resources...)
	c.mu.Unlock()
	if len(resources) == 0 {
		return fmt.Sprintf("%s: no resources\n", c.name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%d resources):\n", c.name, len(resources))
	for _, res := range resources {
		desc := res.Description
		if desc == "" {
			desc = res.Name
		}
		fmt.Fprintf(&b, "- %s  %s\n", res.URI, desc)
	}
	return b.String()
}

// toolReadMCPResource 读取一个 MCP 资源。
var toolReadMCPResource = toolDef{
	Name: "read_mcp_resource",
	Desc: "Read one MCP resource by server name and URI.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"mcp_name": map[string]any{"type": "string", "description": "MCP server name"},
			"uri":      map[string]any{"type": "string", "description": "Resource URI"},
		},
		"required":             []string{"mcp_name", "uri"},
		"additionalProperties": false,
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		name, _ := args["mcp_name"].(string)
		uri, _ := args["uri"].(string)
		if uri == "" {
			return "uri is required", true
		}
		client, err := tc.ws.mcpManager().lookup(name)
		if err != nil {
			return err.Error(), true
		}
		ctx, cancel := context.WithTimeout(tc.ctx, 120*time.Second)
		defer cancel()
		contents, err := client.readResource(ctx, uri)
		if err != nil {
			return err.Error(), true
		}
		var b strings.Builder
		for _, ct := range contents {
			b.WriteString(ct.Text)
			b.WriteString("\n")
		}
		out := strings.TrimRight(b.String(), "\n")
		if out == "" {
			out = "(empty resource)"
		}
		return out, false
	},
}
