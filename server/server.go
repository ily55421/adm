package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// maxRequestBodyBytes 与真实 server 一致（doc/server-api.md：128 MiB）。
const maxRequestBodyBytes = 128 << 20

// ServerVersion 是内嵌 server 的版本标识。
const ServerVersion = "0.4.9-admx.1"

// Server 是内嵌 admAgent server（对应 internal/server.Server）。
type Server struct {
	mu         sync.Mutex
	workspaces map[string]*workspace
	hc         *http.Client // 无关；占位避免误用
	listener   net.Listener
	httpSrv    *http.Server
	stopping   bool
	logOnce    map[string]bool
	bootID     string
	procToken  string
	lspMu      sync.Mutex
	lspPlans   map[string]*lspPlan
	lspJobs    map[string]*lspJob
}

// workspace 是运行中的工作区（内存态，与真实 server 一致：进程重启后重建）。
type workspace struct {
	id        string
	Path      string
	dataDir   string
	clientID  string
	Env       []string
	yolo      bool
	debug     bool
	store     *Store
	config    *ConfigStore
	broker    *Broker
	agent     *coordinator
	skipPerms bool
	lsp       *lspManager
	mcp       *mcpManager
	sum       *summarizeState
	jobs      *jobRegistry
	vision    *visionState

	mu               sync.Mutex
	currentSess      map[string]string // clientID -> 当前会话
	queuedPrompts    map[string][]AgentMessage
	cacheMu          sync.Mutex
	skillCacheKey    string
	skillCache       []SkillInfo
	snapshotCacheKey string
	snapshotCache    Workspace
}

// NewServer 建立服务实例（独立实例：ADMX 专属配置/数据目录，首次启动迁移旧资产）。
func NewServer() *Server {
	migrateLegacyGlobal()
	EnsureDefaultConfig()
	procToken := sha256.Sum256([]byte(randUUID()))
	return &Server{
		workspaces: map[string]*workspace{},
		lspPlans:   map[string]*lspPlan{},
		lspJobs:    map[string]*lspJob{},
		logOnce:    map[string]bool{},
		bootID:     randUUID(),
		procToken:  hex.EncodeToString(procToken[:16]),
	}
}

// ===== 工作区 =====

func (w *workspace) queued(sessionID string) []AgentMessage {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]AgentMessage{}, w.queuedPrompts[sessionID]...)
}

func (w *workspace) pushQueued(msg AgentMessage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.queuedPrompts[msg.SessionID] = append(w.queuedPrompts[msg.SessionID], msg)
}

func (w *workspace) popQueued(sessionID string) (AgentMessage, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	q := w.queuedPrompts[sessionID]
	if len(q) == 0 {
		return AgentMessage{}, false
	}
	next := q[0]
	w.queuedPrompts[sessionID] = q[1:]
	return next, true
}

func (w *workspace) attachedClients(sessionID string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, sid := range w.currentSess {
		if sid == sessionID {
			n++
		}
	}
	return n
}

// cloneWorkspaceSnapshot 避免调用方修改工作区缓存里的可变切片/字节。
func cloneWorkspaceSnapshot(in Workspace) Workspace {
	out := in
	out.Config = append(json.RawMessage(nil), in.Config...)
	out.Env = append([]string(nil), in.Env...)
	out.Skills = append([]SkillState(nil), in.Skills...)
	return out
}

// toProto 组装线上 Workspace 对象；配置和技能指纹不变时复用已序列化快照。
func (w *workspace) toProto() Workspace {
	cfg := map[string]any{}
	for k, v := range w.config.Merged() {
		cfg[k] = v
	}
	cfg["options"] = w.config.ResolvedOptions(w.Path, w.dataDir)
	cfg["providers"] = w.config.ProvidersMap()
	if _, ok := cfg["tools"]; !ok {
		cfg["tools"] = defaultToolsConfig()
	}
	raw, _ := json.Marshal(newOrderedObject(configKeyOrder, cfg))
	states := []SkillState{}
	for _, skill := range listSkills(w) {
		states = append(states, SkillState{Name: skill.Name, Path: skill.ID, State: 0})
	}
	keyData, _ := json.Marshal(struct {
		ID, Path, DataDir, ClientID string
		Version                     string
		Yolo, Debug                 bool
		Config                      json.RawMessage
		Env                         []string
		Skills                      []SkillState
	}{w.id, w.Path, w.dataDir, w.clientID, ServerVersion, w.yolo, w.debug, raw, w.Env, states})
	sum := sha256.Sum256(keyData)
	key := hex.EncodeToString(sum[:])
	w.cacheMu.Lock()
	if w.snapshotCacheKey == key {
		cached := cloneWorkspaceSnapshot(w.snapshotCache)
		w.cacheMu.Unlock()
		return cached
	}
	w.cacheMu.Unlock()
	out := Workspace{ID: w.id, Path: w.Path, DataDir: w.dataDir, Version: ServerVersion, ClientID: w.clientID, Config: raw, Env: append([]string(nil), w.Env...), Skills: states}
	if w.yolo {
		out.Yolo = true
	}
	if w.debug {
		out.Debug = true
	}
	w.cacheMu.Lock()
	w.snapshotCacheKey = key
	w.snapshotCache = cloneWorkspaceSnapshot(out)
	w.cacheMu.Unlock()
	return out
}

// createWorkspace 建立（注册并打开）一个工作区。
func (s *Server) createWorkspace(path string, yolo, debug bool, dataDir, clientID string, env []string) (*workspace, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, &apiError{status: 400, msg: "cannot create workspace directory: " + err.Error()}
	}
	if dataDir == "" {
		dataDir = filepath.Join(abs, ".admx")
	}
	store, err := OpenStore(abs)
	if err != nil {
		return nil, err
	}
	w := &workspace{
		id:            randUUID(),
		Path:          abs,
		dataDir:       dataDir,
		clientID:      clientID,
		Env:           env,
		yolo:          yolo,
		debug:         debug,
		store:         store,
		config:        NewConfigStore(abs),
		broker:        NewBroker(),
		currentSess:   map[string]string{},
		queuedPrompts: map[string][]AgentMessage{},
	}
	// YOLO 也可由 permissions skip 配置开（真实语义：POST workspaces 的 yolo + skip 等价）
	w.skipPerms = yolo || w.config.OptionsBool("permissions_skip", yolo)
	w.agent = newCoordinator(w)
	// MCP 客户端在 workspace 创建时按配置异步启动（原版行为：state 先 starting 再 connected / error）
	w.mcp = newMCPManager(w)
	w.mcp.startAll()
	// LSP 管理器随工作区创建（工具层的 lsp_* 依赖它；HTTP 路由仍保留惰性保底）
	w.lsp = newLSPManager()
	// 压缩状态（冷却 / 归档编号 / 归档正文）随工作区创建
	w.sum = newSummarizeState()
	w.jobs = newJobRegistry()
	w.vision = newVisionState()
	s.mu.Lock()
	s.workspaces[w.id] = w
	s.mu.Unlock()
	slog().Printf("workspace: 创建 %s path=%s", w.id, abs)
	return w, nil
}

func (s *Server) getWorkspace(id string) (*workspace, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.workspaces[id]
	return w, ok
}

// IsIdle 报告 server 是否空闲（无运行中的 agent 会话）。
func (s *Server) IsIdle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.workspaces {
		if w.agent.IsBusy("") {
			return false
		}
	}
	return true
}

// ===== HTTP 层 =====

// apiError 是带状态码的错误（统一错误信封 {"message": ...}）。
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

// Listen 在给定的监听器上提供 HTTP 服务（命名管道 / TCP / Unix 均可）。
func (s *Server) Listen(ln net.Listener) error {
	s.mu.Lock()
	if s.listener != nil {
		s.mu.Unlock()
		return fmt.Errorf("server already listening")
	}
	s.listener = ln
	mux := http.NewServeMux()
	s.installHandler(mux)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 30 * time.Second,
	}
	s.httpSrv = srv
	s.mu.Unlock()
	slog().Printf("server: 监听 %s", ln.Addr())
	return srv.Serve(ln)
}

// ListenPipe 在 Windows 命名管道上监听（ADMX 内嵌实例使用 admx-* 专属管道，
// 由调用方从 EmbeddedPipeCandidates() 选择；不再与真实 admAgent 共用管道）。
func (s *Server) ListenPipe(pipePath string) error {
	ln, err := listenPipe(pipePath)
	if err != nil {
		return err
	}
	return s.Listen(ln)
}

// Close 关闭服务与全部工作区存储（应用退出 / 测试收尾用）。
func (s *Server) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.Shutdown(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.workspaces {
		w.broker.CloseAll()
		w.lspStopAll()
		w.mcpStopAll()
		_ = w.store.Close()
	}
	s.workspaces = map[string]*workspace{}
}

// Shutdown 关闭服务（停止接受新连接，等待运行中的轮次结束）。
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	srv := s.httpSrv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// installHandler 注册全部 /v1 路由（对应 internal/server.installHandler）。
func (s *Server) installHandler(mux *http.ServeMux) {
	// 中间件：body 上限 + panic 恢复 + 日志
	wrap := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
			defer func() {
				if rec := recover(); rec != nil {
					slog().Printf("panic: %v %s: %v", r.Method, r.URL.Path, rec)
					jsonError(w, http.StatusInternalServerError, fmt.Sprintf("internal error: %v", rec))
				}
			}()
			h(w, r)
		}
	}
	g := func(pattern string, h http.HandlerFunc) {
		mux.HandleFunc(pattern, wrap(h))
	}

	// 1. 系统接口
	g("/v1/health", s.handleHealth)
	g("/v1/version", s.handleGetVersion)
	g("/v1/config", s.handleGetGlobalConfig)
	g("/v1/control", s.handlePostControl)
	g("/v1/log/level", s.handlePostLogLevel)
	g("/v1/log/source", s.handlePostLogSource)
	g("/v1/clients/", s.handleDeleteClient)
	// managed LSP（catalog / doctor / install / fix / uninstall / jobs）
	g("/v1/lsp/", s.routeManagedLSP)

	// 2. 工作区接口
	g("/v1/workspaces", s.routeWorkspaces)    // GET 列表 / POST 创建
	g("/v1/workspaces/", s.routeWorkspaceSub) // 其余全部子路由

	// Swagger：内嵌从原版抓取的文档与 UI（见 swagger.go；差分场景 docs_* 守门）
	g("/v1/docs/", s.serveSwagger)
}

// routeWorkspaces 处理 /v1/workspaces 的 GET/POST。
func (s *Server) routeWorkspaces(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		list := make([]Workspace, 0, len(s.workspaces))
		for _, ws := range s.workspaces {
			list = append(list, ws.toProto())
		}
		s.mu.Unlock()
		jsonEncode(w, http.StatusOK, list)
	case http.MethodPost:
		var body struct {
			Path     string   `json:"path"`
			Yolo     bool     `json:"yolo"`
			Debug    bool     `json:"debug"`
			DataDir  string   `json:"data_dir"`
			ClientID string   `json:"client_id"`
			Env      []string `json:"env"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		if body.Path == "" {
			jsonError(w, http.StatusBadRequest, "path is required")
			return
		}
		ws, err := s.createWorkspace(body.Path, body.Yolo, body.Debug, body.DataDir, body.ClientID, body.Env)
		if err != nil {
			s.writeErr(w, err)
			return
		}
		jsonEncode(w, http.StatusOK, ws.toProto())
	default:
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// routeWorkspaceSub 分发 /v1/workspaces/{id}/... 的子路由。
func (s *Server) routeWorkspaceSub(w http.ResponseWriter, r *http.Request) {
	// /v1/workspaces/{id}[/rest...]
	rest := strings.TrimPrefix(r.URL.Path, "/v1/workspaces/")
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		jsonError(w, http.StatusNotFound, "workspace id is required")
		return
	}
	id := parts[0]
	sub := parts[1:]

	ws, ok := s.getWorkspace(id)
	if !ok {
		jsonError(w, http.StatusNotFound, "workspace not found: "+id)
		return
	}

	if len(sub) == 0 {
		s.handleWorkspace(w, r, ws)
		return
	}
	switch sub[0] {
	case "current-session":
		s.handleCurrentSession(w, r, ws, r.URL.Query().Get("client_id"))
	case "config":
		if len(sub) == 1 {
			if r.Method == http.MethodGet {
				jsonEncode(w, http.StatusOK, ws.toProto().Config)
			} else {
				jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			}
			return
		}
		switch sub[1] {
		case "set":
			s.handleConfigSet(w, r, ws)
		case "remove":
			s.handleConfigRemove(w, r, ws)
		case "model":
			s.handleConfigModel(w, r, ws)
		case "compact":
			s.handleConfigCompact(w, r, ws)
		case "provider-key":
			s.handleConfigProviderKey(w, r, ws)
		case "reload":
			s.handleConfigReload(w, r, ws)
		default:
			jsonError(w, http.StatusNotFound, "unknown config endpoint")
		}
	case "providers":
		jsonEncode(w, http.StatusOK, ws.config.Providers())
	case "events":
		clientID := r.URL.Query().Get("client_id")
		if !isValidUUID(clientID) {
			jsonError(w, http.StatusBadRequest, "client_id must be a valid UUID")
			return
		}
		if r.Method != http.MethodGet {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ws.broker.ServeSSE(w, r, clientID)
	case "messages":
		if len(sub) == 2 && sub[1] == "user" {
			s.handleAllUserMessages(w, ws)
			return
		}
		jsonError(w, http.StatusNotFound, "unknown messages endpoint")
	case "sessions":
		s.routeSessions(w, r, ws, sub[1:])
	case "agent":
		s.routeAgent(w, r, ws, sub[1:])
	case "lsps":
		s.routeLSP(w, r, ws, sub[1:])
	case "mcp":
		s.routeMCP(w, r, ws, sub[1:])
	case "skills":
		s.routeSkills(w, r, ws, sub[1:])
	case "permissions":
		s.routePermissions(w, r, ws, sub[1:])
	case "filetracker":
		s.routeFileTracker(w, r, ws, sub[1:])
	case "project":
		s.routeProject(w, r, ws, sub[1:])
	default:
		// 原版未注册的工作区子路由走标准 404（纯文本；2026-11-26 实测 /v1/workspaces/{id}/lsp）
		http.NotFound(w, r)
	}
}

// ===== 1. 系统接口 =====

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	jsonEncode(w, http.StatusOK, struct {
		Boot           string `json:"boot"`
		DesktopLog     string `json:"desktop_log"`
		LogFile        string `json:"log_file"`
		LogLevel       string `json:"log_level"`
		PayloadEnabled bool   `json:"payload_enabled"`
		PID            int    `json:"pid"`
		ProcStartToken string `json:"proc_start_token"`
		Role           string `json:"role"`
		SchemaVersion  int    `json:"schema_version"`
		WriterHealth   struct {
			Dropped int  `json:"dropped"`
			Errors  int  `json:"errors"`
			Healthy bool `json:"healthy"`
		} `json:"writer_health"`
	}{
		Boot: s.bootID, DesktopLog: currentDesktopLogPath(), LogFile: ServerLogPath(),
		LogLevel: currentServerLogLevel(), PID: os.Getpid(), ProcStartToken: s.procToken,
		Role: "server", SchemaVersion: 1,
		WriterHealth: struct {
			Dropped int  `json:"dropped"`
			Errors  int  `json:"errors"`
			Healthy bool `json:"healthy"`
		}{Healthy: true},
	})
}

func (s *Server) handlePostLogLevel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Level string `json:"level"`
	}
	if !decodeJSON(w, r, &body) || !setServerLogLevel(body.Level) {
		jsonError(w, http.StatusBadRequest, "invalid level")
		return
	}
	jsonEncode(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePostLogSource(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		DesktopLog string `json:"desktop_log"`
		Boot       string `json:"boot"`
		Schema     int    `json:"schema"`
	}
	if !decodeJSON(w, r, &body) {
		jsonError(w, http.StatusBadRequest, "invalid desktop log source")
		return
	}
	if body.Schema != 1 || filepath.Base(filepath.Clean(body.DesktopLog)) != "adm-desktop.jsonl" {
		jsonError(w, http.StatusBadRequest, "invalid desktop log source")
		return
	}
	setDesktopLogPath(body.DesktopLog)
	jsonEncode(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetVersion(w http.ResponseWriter, r *http.Request) {
	commit := "embedded"
	jsonEncode(w, http.StatusOK, VersionInfo{
		Version:   ServerVersion,
		Commit:    commit,
		BuildID:   commit,
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
		PID:       os.Getpid(),
	})
}

func (s *Server) handleGetGlobalConfig(w http.ResponseWriter, r *http.Request) {
	cs := NewConfigStore("")
	cfg := map[string]any{}
	for k, v := range cs.Merged() {
		cfg[k] = v
	}
	cfg["options"] = cs.ResolvedOptions("", "")
	cfg["providers"] = cs.ProvidersMap()
	if _, ok := cfg["tools"]; !ok {
		cfg["tools"] = defaultToolsConfig()
	}
	jsonEncode(w, http.StatusOK, newOrderedObject(configKeyOrder, cfg))
}

func (s *Server) handleConfigReload(w http.ResponseWriter, r *http.Request, ws *workspace) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	ws.config = NewConfigStore(ws.Path)
	ws.agent.Update()
	ws.broker.Publish("config_changed", "updated", ConfigChanged{WorkspaceID: ws.id})
	w.WriteHeader(http.StatusOK)
}
func (s *Server) handlePostControl(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Command      string `json:"command"`
		DebugLogging *bool  `json:"debug_logging"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	switch body.Command {
	case "set_debug_logging":
		if body.DebugLogging == nil {
			jsonError(w, http.StatusBadRequest, "debug_logging is required")
			return
		}
		if *body.DebugLogging {
			setServerLogLevel("DEBUG")
		} else {
			setServerLogLevel("INFO")
		}
		w.WriteHeader(http.StatusOK)
	case "clear_logs":
		if err := clearServerLogs(); err != nil {
			jsonError(w, http.StatusInternalServerError, "clear logs failed")
			return
		}
		w.WriteHeader(http.StatusOK)
	case "shutdown", "shutdown_if_idle":
		if !s.IsIdle() {
			jsonError(w, http.StatusConflict, "server busy: active sessions running")
			return
		}
		w.WriteHeader(http.StatusOK)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = s.Shutdown(ctx)
		}()
	default:
		jsonError(w, http.StatusBadRequest, "unknown command: "+body.Command)
	}

}
func (s *Server) handleDeleteClient(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/clients/")
	if !isValidUUID(id) {
		jsonError(w, http.StatusBadRequest, "invalid client_id")
		return
	}
	detached := false
	s.mu.Lock()
	for _, ws := range s.workspaces {
		ws.broker.Detach(id)
		ws.mu.Lock()
		if _, ok := ws.currentSess[id]; ok {
			delete(ws.currentSess, id)
			detached = true
		}
		ws.mu.Unlock()
	}
	s.mu.Unlock()
	if !detached {
		// 已回收（幂等语义下仍返回 200；真实 server 返回 409「客户端已被回收」）
	}
	w.WriteHeader(http.StatusOK)
}

// ===== 2. 工作区 =====

func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request, ws *workspace) {
	switch r.Method {
	case http.MethodGet:
		jsonEncode(w, http.StatusOK, ws.toProto())
	case http.MethodDelete:
		clientID := r.URL.Query().Get("client_id")
		if clientID == "" {
			jsonError(w, http.StatusBadRequest, "client_id is required")
			return
		}
		if !isValidUUID(clientID) {
			jsonError(w, http.StatusBadRequest, "client_id must be a valid UUID")
			return
		}
		// 停止运行中的会话与 LSP 客户端
		ws.lspStopAll()
		ws.mcpStopAll()
		s.mu.Lock()
		delete(s.workspaces, ws.id)
		s.mu.Unlock()
		go func() {
			time.Sleep(100 * time.Millisecond)
			_ = ws.store.Close()
		}()
		w.WriteHeader(http.StatusOK)
	default:
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleCurrentSession(w http.ResponseWriter, r *http.Request, ws *workspace, clientID string) {
	if r.Method != http.MethodPost {
		// 原版对该路径的非 POST 请求返回纯文本 405（2026-11-26 实测 GET /current-session）。
		// 按 http.Error 形态实现；差分 body 会去首尾空白，尾换行未单独取证。
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if !isValidUUID(clientID) {
		jsonError(w, http.StatusBadRequest, "client_id must be a valid UUID")
		return
	}
	if !ws.broker.Attached(clientID) {
		jsonError(w, http.StatusConflict, "client not attached")
		return
	}
	var body CurrentSession
	if !decodeJSON(w, r, &body) {
		return
	}
	ws.mu.Lock()
	if body.SessionID == "" {
		delete(ws.currentSess, clientID)
	} else {
		ws.currentSess[clientID] = body.SessionID
	}
	ws.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleAllUserMessages(w http.ResponseWriter, ws *workspace) {
	var out []Message
	sessions, err := ws.store.ListSessions()
	if err == nil {
		for _, sess := range sessions {
			msgs, err := ws.store.ListUserMessages(sess.ID)
			if err == nil {
				out = append(out, msgs...)
			}
		}
	}
	if out == nil {
		out = []Message{}
	}
	jsonEncode(w, http.StatusOK, out)
}

// ===== 3. 会话 =====

func (s *Server) routeSessions(w http.ResponseWriter, r *http.Request, ws *workspace, sub []string) {
	if len(sub) == 0 {
		switch r.Method {
		case http.MethodGet:
			sessions, err := ws.store.ListSessions()
			if err != nil {
				s.writeErr(w, err)
				return
			}
			if sessions == nil {
				sessions = []Session{}
			}
			for i := range sessions {
				sessions[i].IsBusy = ws.sessionBusy(sessions[i].ID)
				sessions[i].AttachedClients = ws.attachedClients(sessions[i].ID)
			}
			jsonEncode(w, http.StatusOK, sessions)
		case http.MethodPost:
			var body struct {
				Title string `json:"title"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			// 原版创建会话不回填标题（标题在首轮结束后生成），这里保持空标题
			sess, err := ws.store.CreateSession("", body.Title, []Todo{})
			if err != nil {
				s.writeErr(w, err)
				return
			}
			ws.broker.Publish("session", "created", sess)
			jsonEncode(w, http.StatusOK, sess)
		default:
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	sid := sub[0]
	if len(sub) == 1 {
		switch r.Method {
		case http.MethodGet:
			sess, err := ws.store.GetSession(sid)
			if err != nil {
				jsonError(w, http.StatusNotFound, "session not found")
				return
			}
			sess.IsBusy = ws.sessionBusy(sid)
			sess.AttachedClients = ws.attachedClients(sid)
			// 附带消息（宽松客户端兼容；真实 server 不带）
			if msgs, err := ws.store.ListMessages(sid); err == nil {
				sess.Messages = msgs
			}
			jsonEncode(w, http.StatusOK, sess)
		case http.MethodPut:
			var body Session
			if !decodeJSON(w, r, &body) {
				return
			}
			body.ID = sid
			if body.Title != "" {
				_ = ws.store.UpdateSessionTitle(sid, body.Title)
			}
			if body.Todos != nil {
				_ = ws.store.UpdateSessionTodos(sid, body.Todos)
			}
			updated, err := ws.store.GetSession(sid)
			if err != nil {
				jsonError(w, http.StatusNotFound, "session not found")
				return
			}
			ws.broker.Publish("session", "updated", updated)
			jsonEncode(w, http.StatusOK, updated)
		case http.MethodDelete:
			if err := ws.store.DeleteSession(sid); err != nil {
				s.writeErr(w, err)
				return
			}
			ws.broker.Publish("session", "deleted", Session{ID: sid})
			w.WriteHeader(http.StatusOK)
		default:
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	switch sub[1] {
	case "messages":
		if len(sub) == 3 && sub[2] == "user" {
			msgs, err := ws.store.ListUserMessages(sid)
			if err != nil {
				s.writeErr(w, err)
				return
			}
			jsonEncode(w, http.StatusOK, msgs)
			return
		}
		msgs, err := ws.store.ListMessages(sid)
		if err != nil {
			s.writeErr(w, err)
			return
		}
		if msgs == nil {
			msgs = []Message{}
		}
		jsonEncode(w, http.StatusOK, msgs)
	case "history":
		files, err := ws.store.ListFiles(sid)
		if err != nil {
			s.writeErr(w, err)
			return
		}
		if files == nil {
			files = []HistoryFile{}
		}
		jsonEncode(w, http.StatusOK, files)
	case "filetracker":
		if len(sub) == 3 && sub[2] == "files" {
			paths, err := ws.store.TrackedFiles(sid)
			if err != nil {
				s.writeErr(w, err)
				return
			}
			if paths == nil {
				paths = []string{}
			}
			jsonEncode(w, http.StatusOK, paths)
			return
		}
		jsonError(w, http.StatusNotFound, "unknown filetracker endpoint")
	default:
		jsonError(w, http.StatusNotFound, "unknown session endpoint")
	}
}

// ===== 4. Agent =====

func (s *Server) routeAgent(w http.ResponseWriter, r *http.Request, ws *workspace, sub []string) {
	if len(sub) == 0 {
		switch r.Method {
		case http.MethodGet:
			jsonEncode(w, http.StatusOK, s.agentInfo(ws))
		case http.MethodPost:
			var body AgentMessage
			if !decodeJSON(w, r, &body) {
				return
			}
			if body.SessionID == "" || body.Prompt == "" {
				jsonError(w, http.StatusBadRequest, "session_id and prompt are required")
				return
			}
			if body.Decision != nil {
				switch body.Decision.Mode {
				case "auto", "choice", "bool", "score":
				default:
					jsonError(w, http.StatusBadRequest, "invalid decision.mode: "+body.Decision.Mode)
					return
				}
				if body.Decision.ToolPolicy != "" && body.Decision.ToolPolicy != "none" {
					jsonError(w, http.StatusBadRequest, "invalid decision.tool_policy: "+body.Decision.ToolPolicy)
					return
				}
				if body.Decision.StructuredOutput != "" && body.Decision.StructuredOutput != "auto" && body.Decision.StructuredOutput != "off" {
					jsonError(w, http.StatusBadRequest, "invalid decision.structured_output: "+body.Decision.StructuredOutput)
					return
				}
			}
			if err := ws.agent.SendMessage(body); err != nil {
				s.writeErr(w, err)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	switch sub[0] {
	case "init":
		ws.agent.Init()
		w.WriteHeader(http.StatusOK)
	case "update":
		ws.agent.Update()
		ws.broker.Publish("config_changed", "updated", ConfigChanged{WorkspaceID: ws.id})
		w.WriteHeader(http.StatusOK)
	case "sessions":
		s.routeAgentSessions(w, r, ws, sub[1:])
	default:
		jsonError(w, http.StatusNotFound, "unknown agent endpoint")
	}
}

func (s *Server) routeAgentSessions(w http.ResponseWriter, r *http.Request, ws *workspace, sub []string) {
	if len(sub) == 0 {
		jsonError(w, http.StatusNotFound, "session id required")
		return
	}
	sid := sub[0]
	if len(sub) == 1 {
		// GET Agent 会话信息：原版只回 id 与实时状态，时间戳为零值
		sess, err := ws.store.GetSession(sid)
		if err != nil {
			jsonError(w, http.StatusNotFound, "session not found")
			return
		}
		jsonEncode(w, http.StatusOK, AgentSessionInfo{
			ID:              sess.ID,
			AttachedClients: ws.attachedClients(sid),
			IsBusy:          ws.sessionBusy(sid),
		})
		return
	}
	switch sub[1] {
	case "cancel":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		ws.agent.Cancel(sid)
		w.WriteHeader(http.StatusOK)
	case "shell":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body ShellCommandRequest
		if !decodeJSON(w, r, &body) {
			return
		}
		if body.Command == "" {
			jsonError(w, http.StatusBadRequest, "command is required")
			return
		}
		out, exit := runShell(r.Context(), ws, body.Command, 120*time.Second)
		ws.recordShellMessage(sid, body.Command, out, exit)
		jsonEncode(w, http.StatusOK, ShellCommandResponse{Output: out, ExitCode: exit})
	case "undo":
		s.handleUndo(w, r, ws, sid)
	case "summarize":
		s.handleSummarize(w, r, ws, sid)
	case "prompts":
		if len(sub) < 3 {
			jsonError(w, http.StatusNotFound, "unknown prompts endpoint")
			return
		}
		switch sub[2] {
		case "queued":
			// 原版返回排队条数（数字），不是 {"queued":bool}
			jsonEncode(w, http.StatusOK, len(ws.queued(sid)))
		case "list":
			q := ws.queued(sid)
			var prompts []string
			for _, m := range q {
				prompts = append(prompts, m.Prompt)
			}
			// 无排队时保持 nil → JSON null（与原版一致）
			jsonEncode(w, http.StatusOK, prompts)
		case "clear":
			ws.mu.Lock()
			delete(ws.queuedPrompts, sid)
			ws.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			jsonError(w, http.StatusNotFound, "unknown prompts endpoint")
		}
	default:
		jsonError(w, http.StatusNotFound, "unknown agent session endpoint")
	}
}

func (s *Server) handleUndo(w http.ResponseWriter, r *http.Request, ws *workspace, sid string) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Anchor string `json:"anchor"`
	}
	if r.ContentLength > 0 {
		if !decodeJSON(w, r, &body) {
			return
		}
	}
	msgs, err := ws.store.ListMessages(sid)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	target := ""
	if body.Anchor != "" {
		for _, m := range msgs {
			if m.ID == body.Anchor && m.Role == "user" {
				target = m.ID
				break
			}
		}
		if target == "" {
			// 原版实测：anchor 未命中按「回滚最后一轮」处理（空会话 → 500 同一文案）
			for i := len(msgs) - 1; i >= 0; i-- {
				if msgs[i].Role == "user" {
					target = msgs[i].ID
					break
				}
			}
		}
		if target == "" {
			jsonError(w, http.StatusInternalServerError, "nothing to undo: this session has no previous turn to roll back")
			return
		}
	} else {
		// 回滚最后一轮：从最后一个 user 消息起删除
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "user" {
				target = msgs[i].ID
				break
			}
		}
		if target == "" {
			// 原版语义：没有可回滚的上一轮 → 500（不是 400）
			jsonError(w, http.StatusInternalServerError, "nothing to undo: this session has no previous turn to roll back")
			return
		}
	}
	// 文件级回滚：把工作树恢复到该轮快照（无快照或非 git 工作区时退化为仅对话回滚）
	restored := ws.restoreUndo(r.Context(), sid, target)
	n, err := ws.store.DeleteMessagesFrom(sid, target)
	if err != nil {
		s.writeErr(w, err)
		return
	}
	slog().Printf("Undo complete: session=%s anchor=%s file_restore=%v (deleted %d messages)", sid, target, restored, n)
	// 原版 undo 一并清掉该会话的 read_files 与文件历史版本
	if err := ws.store.DeleteFileReads(sid); err != nil {
		slog().Printf("undo: delete read files: %v", err)
	}
	if err := ws.store.DeleteHistory(sid); err != nil {
		slog().Printf("undo: delete history %s: %v", sid, err)
	}
	// 广播消息删除（客户端按消息 id 移除）
	for _, m := range msgs {
		if m.ID == target {
			break
		}
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].ID == target {
			break
		}
		ws.broker.Publish("message", "deleted", msgs[i])
	}
	if sess, err := ws.store.GetSession(sid); err == nil {
		ws.broker.Publish("session", "updated", sess)
	}
	jsonEncode(w, http.StatusOK, ws.remainingUndoRecords(sid))
}

// agentInfo 组装 GET /agent 的响应。
func (s *Server) agentInfo(ws *workspace) AgentInfo {
	sel := ws.config.Selected()
	_, modelInfo, ok := ws.config.FindModel(sel.Provider, sel.Model)
	if ok {
		if modelInfo.Options == nil {
			modelInfo.Options = map[string]any{}
		}
	}
	return AgentInfo{
		IsBusy:   ws.agent.IsBusy(""),
		IsReady:  true,
		Model:    modelInfo,
		ModelCfg: sel,
	}
}

// ===== 5. 配置 =====

func (s *Server) handleConfigSet(w http.ResponseWriter, r *http.Request, ws *workspace) {
	var body ConfigSetRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Key == "" {
		jsonError(w, http.StatusBadRequest, "key is required")
		return
	}
	if err := ws.config.Set(body.Scope, body.Key, body.Value); err != nil {
		s.writeErr(w, err)
		return
	}
	ws.broker.Publish("config_changed", "updated", ConfigChanged{WorkspaceID: ws.id})
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleConfigRemove(w http.ResponseWriter, r *http.Request, ws *workspace) {
	var body ConfigRemoveRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if err := ws.config.Remove(body.Scope, body.Key); err != nil {
		s.writeErr(w, err)
		return
	}
	ws.broker.Publish("config_changed", "updated", ConfigChanged{WorkspaceID: ws.id})
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleConfigModel(w http.ResponseWriter, r *http.Request, ws *workspace) {
	var body ConfigModelRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Model.Model == "" || body.Model.Provider == "" {
		jsonError(w, http.StatusBadRequest, "model and provider are required")
		return
	}
	if err := ws.config.SetModel(body.Scope, body.Model); err != nil {
		s.writeErr(w, err)
		return
	}
	ws.broker.Publish("config_changed", "updated", ConfigChanged{WorkspaceID: ws.id})
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleConfigCompact(w http.ResponseWriter, r *http.Request, ws *workspace) {
	var body ConfigCompactRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if err := ws.config.SetCompact(body.Scope, body.Enabled); err != nil {
		s.writeErr(w, err)
		return
	}
	ws.broker.Publish("config_changed", "updated", ConfigChanged{WorkspaceID: ws.id})
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleConfigProviderKey(w http.ResponseWriter, r *http.Request, ws *workspace) {
	var body ConfigProviderKeyRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.ProviderID == "" {
		jsonError(w, http.StatusBadRequest, "provider_id is required")
		return
	}
	if body.Kind != "" && body.Kind != "string" {
		jsonError(w, http.StatusBadRequest, "unsupported kind: "+body.Kind)
		return
	}
	var key string
	if err := json.Unmarshal(body.APIKey, &key); err != nil {
		jsonError(w, http.StatusBadRequest, "api_key must be a JSON string")
		return
	}
	if err := ws.config.SetProviderKey(body.Scope, body.ProviderID, key); err != nil {
		s.writeErr(w, err)
		return
	}
	ws.broker.Publish("config_changed", "updated", ConfigChanged{WorkspaceID: ws.id})
	w.WriteHeader(http.StatusOK)
}

func (s *Server) routeFileTracker(w http.ResponseWriter, r *http.Request, ws *workspace, sub []string) {
	if len(sub) == 0 {
		jsonError(w, http.StatusNotFound, "filetracker endpoint required")
		return
	}
	switch sub[0] {
	case "read":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body FileTrackerReadRequest
		if !decodeJSON(w, r, &body) {
			return
		}
		if body.SessionID == "" || body.Path == "" {
			jsonError(w, http.StatusBadRequest, "session_id and path are required")
			return
		}
		if err := ws.store.RecordFileRead(body.SessionID, body.Path); err != nil {
			s.writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	case "lastread":
		if r.Method != http.MethodGet {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		path := r.URL.Query().Get("path")
		sid := r.URL.Query().Get("session_id")
		if path == "" {
			jsonError(w, http.StatusBadRequest, "path is required")
			return
		}
		ts, _ := ws.store.LastFileRead(sid, path)
		jsonEncode(w, http.StatusOK, ts)
	default:
		jsonError(w, http.StatusNotFound, "unknown filetracker endpoint")
	}
}

func (s *Server) routeProject(w http.ResponseWriter, r *http.Request, ws *workspace, sub []string) {
	if len(sub) == 0 {
		jsonError(w, http.StatusNotFound, "project endpoint required")
		return
	}
	switch sub[0] {
	case "needs-init":
		jsonEncode(w, http.StatusOK, ProjectNeedsInitResponse{NeedsInit: projectNeedsInit(ws)})
	case "init":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		_ = projectInit(ws)
		w.WriteHeader(http.StatusOK)
	case "init-prompt":
		jsonEncode(w, http.StatusOK, ProjectInitPromptResponse{Prompt: projectInitPrompt(ws)})
	default:
		jsonError(w, http.StatusNotFound, "unknown project endpoint")
	}
}

// ===== 权限 =====

func (s *Server) routePermissions(w http.ResponseWriter, r *http.Request, ws *workspace, sub []string) {
	if len(sub) == 0 {
		jsonError(w, http.StatusNotFound, "permissions endpoint required")
		return
	}
	switch sub[0] {
	case "skip":
		if r.Method == http.MethodGet {
			jsonEncode(w, http.StatusOK, PermissionSkipRequest{Skip: ws.skipPerms})
			return
		}
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body PermissionSkipRequest
		if !decodeJSON(w, r, &body) {
			return
		}
		ws.mu.Lock()
		ws.skipPerms = body.Skip
		ws.yolo = body.Skip
		ws.mu.Unlock()
		_ = ws.config.Set(1, "permissions_skip", body.Skip)
		w.WriteHeader(http.StatusOK)
	case "grant":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body PermissionGrant
		if !decodeJSON(w, r, &body) {
			return
		}
		req := body.Permission
		action := body.Action
		// 桌面端（ADMX 原生版）宽松形态兜底：{id, session_id, tool, allowed}
		if action == "" && body.DirectID != "" {
			req.ID = body.DirectID
			req.SessionID = body.DirectSession
			req.ToolName = body.DirectTool
			action = "deny"
			if body.DirectAllowed != nil && *body.DirectAllowed {
				action = "allow"
			}
		}
		switch action {
		case "allow", "allow_session", "deny":
		default:
			jsonError(w, http.StatusBadRequest, "invalid action: "+action)
			return
		}
		resolved := ws.agent.perm.resolve(ws.broker, req, action)
		jsonEncode(w, http.StatusOK, PermissionGrantResponse{Resolved: resolved})
	default:
		jsonError(w, http.StatusNotFound, "unknown permissions endpoint")
	}
}

// ===== 工具函数 =====

func (s *Server) writeErr(w http.ResponseWriter, err error) {
	if ae, ok := err.(*apiError); ok {
		jsonError(w, ae.status, ae.msg)
		return
	}
	jsonError(w, http.StatusInternalServerError, err.Error())
}

// decodeJSON 解析请求体；失败时写 400 并返回 false。
func decodeJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	if r.Body == nil || r.ContentLength == 0 {
		// 空 body：零值
		return true
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes))
	if err != nil {
		jsonError(w, http.StatusBadRequest, "read body: "+err.Error())
		return false
	}
	if len(data) == 0 {
		return true
	}
	if err := json.Unmarshal(data, out); err != nil {
		jsonError(w, http.StatusBadRequest, "decode request body: "+err.Error())
		return false
	}
	return true
}

// jsonEncode 写 JSON 响应（真实 server 的 jsonEncode/jsonEncodeStatus 语义）。
func jsonEncode(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// jsonError 统一错误信封 {"message": "..."}。
func jsonError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}

// recordShellMessage 把 !command 执行落成一条 user 消息。原版行为：parts 为
// shell_command（command/output/exit_code）+ finish，重开会话仍能看到该轮命令。
func (ws *workspace) recordShellMessage(sessionID, command, output string, exit int) {
	if sessionID == "" {
		return
	}
	parts := []Part{
		{Type: "shell_command", Data: map[string]any{"command": command, "output": output, "exit_code": exit}},
		{Type: "finish", Data: map[string]any{"reason": "stop", "time": 0}},
	}
	msg, err := ws.store.CreateMessage(sessionID, "user", parts, "", "")
	if err != nil {
		slog().Printf("shell: 落库失败 %s: %v", sessionID, err)
		return
	}
	ws.broker.Publish("message", "created", msg)
	if sess, err := ws.store.GetSession(sessionID); err == nil {
		ws.broker.Publish("session", "updated", sess)
	}
}
