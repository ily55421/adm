// Package server 是 admAgent 后端服务的内嵌还原实现（RESTORE）。
//
// 还原依据（证据链）：
//   - 目标二进制：admAgent.exe v0.4.7（github.com/admAgent/admAgent，go1.26.4，
//     SHA-256 21c5780a…，revision 66ee74b）。
//   - pclntab 函数清单（40072 个符号）：internal/server 的 96 个 handler、
//     internal/proto、internal/agent、internal/agent/tools、internal/pubsub、
//     internal/db、internal/config 等包结构。
//   - 二进制内嵌 goose 迁移 SQL（sessions/messages/files/read_files 全部 DDL）
//     与真实工作区数据库（goose_db_version 10 条版本记录）逐列核对。
//   - 对运行中的真实 server（v0.4.6）经命名管道的只读请求取证：
//     /version /workspaces /agent /sessions /messages /skills /providers
//     /permissions/skip /mcp/states /lsps /project/needs-init。
//   - 仓库权威文档 doc/server-api.md（63 个端点）与 desktop 客户端调用面。
//
// 本包实现其中 GUI 桌面端实际依赖的子集，字段与错误语义按上述证据还原；
// 未实现的能力在 doc/adm-server-embedded.md 中逐项登记。
package server

import "encoding/json"

// ===== 线上数据结构（proto.*，json 字段名与真实 server 逐字节一致） =====

// Workspace 对应 proto.Workspace。
type Workspace struct {
	ID       string          `json:"id"`
	Path     string          `json:"path"`
	Yolo     bool            `json:"yolo,omitempty"`
	Debug    bool            `json:"debug,omitempty"`
	DataDir  string          `json:"data_dir,omitempty"`
	Version  string          `json:"version,omitempty"`
	ClientID string          `json:"-"`
	Config   json.RawMessage `json:"config,omitempty"`
	Env      []string        `json:"env,omitempty"`
	Skills   []SkillState    `json:"skills"`
}

// SkillState 是工作区快照里的 skill 状态（GET /workspaces 元素内）。
type SkillState struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	State int    `json:"state"`
	Error string `json:"error,omitempty"`
}

// Todo 对应 proto.Todo（会话任务清单项）。
type Todo struct {
	Content    string `json:"content"`
	Status     string `json:"status"` // pending | in_progress | completed | cancelled
	ActiveForm string `json:"active_form"`
}

// Session 对应 proto.Session。时间戳为 Unix 秒（真实 server 线上观测值）。
type Session struct {
	ID               string  `json:"id"`
	ParentSessionID  string  `json:"parent_session_id"`
	Title            string  `json:"title"`
	MessageCount     int64   `json:"message_count"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	ContextTokens    int64   `json:"context_tokens"`
	SummaryMessageID string  `json:"summary_message_id"`
	Cost             float64 `json:"cost"`
	Todos            []Todo  `json:"todos,omitempty"`
	CreatedAt        int64   `json:"created_at"`
	UpdatedAt        int64   `json:"updated_at"`
	IsBusy           bool    `json:"is_busy"`
	AttachedClients  int     `json:"attached_clients"`
	// Messages 仅在 GET /sessions/{sid} 详情里附带（宽松客户端兼容）；
	// 真实 server 的详情响应不含该字段，客户端会回退 /messages 端点。
	Messages []Message `json:"messages,omitempty"`
}

// AgentSessionInfo 是 GET /agent/sessions/{sid} 的响应形态（真实 server 只回
// id 与实时状态，时间戳为零值，且 attached_clients 排在 is_busy 之前）。
type AgentSessionInfo struct {
	ID               string  `json:"id"`
	ParentSessionID  string  `json:"parent_session_id"`
	Title            string  `json:"title"`
	MessageCount     int64   `json:"message_count"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	ContextTokens    int64   `json:"context_tokens"`
	SummaryMessageID string  `json:"summary_message_id"`
	Cost             float64 `json:"cost"`
	CreatedAt        int64   `json:"created_at"`
	UpdatedAt        int64   `json:"updated_at"`
	AttachedClients  int     `json:"attached_clients"`
	IsBusy           bool    `json:"is_busy"`
}

// Message 对应 proto.Message。
type Message struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Role      string `json:"role"` // user | assistant | system | tool
	Parts     []Part `json:"parts"`
	Model     string `json:"model"`
	Provider  string `json:"provider"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// Part 是消息内容片段。Data 用 map 保持与真实 ContentPart 逐字段一致
// （text/reasoning/tool_call/tool_result/finish/image_url/binary/decision）。
type Part struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

// Text 返回 text part 的文本（宽松读取，用于 run_complete.text 等）。
func (p Part) Text() string {
	if v, ok := p.Data["text"].(string); ok {
		return v
	}
	return ""
}

// HistoryFile 对应 proto.File（会话历史文件快照）。
type HistoryFile struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Path      string `json:"path"`
	Content   string `json:"content"`
	Version   int64  `json:"version"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// AgentInfo 对应 proto.AgentInfo（GET /agent）。
type AgentInfo struct {
	IsBusy   bool          `json:"is_busy"`
	IsReady  bool          `json:"is_ready"`
	Model    ModelInfo     `json:"model"`
	ModelCfg SelectedModel `json:"model_cfg"`
}

// ModelInfo 对应 proto.ModelInfo。
type ModelInfo struct {
	ID                     string         `json:"id"`
	Name                   string         `json:"name"`
	CtxSize                int64          `json:"ctx_size,omitempty"`
	ContextWindow          int64          `json:"context_window,omitempty"`
	DefaultMaxTokens       int64          `json:"default_max_tokens,omitempty"`
	ProviderMaxOutputToken int64          `json:"provider_max_output_tokens,omitempty"`
	MaxOutputTokens        int64          `json:"max_output_tokens,omitempty"`
	OutputTokens           int64          `json:"output_tokens,omitempty"`
	DefaultReasoningEffort string         `json:"default_reasoning_effort,omitempty"`
	ReasoningLevels        []string       `json:"reasoning_levels,omitempty"`
	SupportsImages         bool           `json:"supports_images"`
	CanReason              bool           `json:"can_reason"`
	Options                map[string]any `json:"options"`
	ProviderOptions        map[string]any `json:"provider_options,omitempty"`
}

// SelectedModel 对应 proto.SelectedModel（首选模型配置）。
type SelectedModel struct {
	Model           string          `json:"model"`
	Provider        string          `json:"provider"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	Think           *bool           `json:"think,omitempty"`
	Thinking        *ThinkingSpec   `json:"thinking,omitempty"`
	Temperature     *float64        `json:"temperature,omitempty"`
	TopP            *float64        `json:"top_p,omitempty"`
	TopK            *int64          `json:"top_k,omitempty"`
	FrequencyPen    *float64        `json:"frequency_penalty,omitempty"`
	PresencePen     *float64        `json:"presence_penalty,omitempty"`
	ProviderOptions map[string]any  `json:"provider_options,omitempty"`
	Raw             json.RawMessage `json:"-"`
}

// ThinkingSpec 是 DeepSeek 风格的思考开关。
type ThinkingSpec struct {
	Type string `json:"type"` // enabled | disabled
}

// SkillInfo 对应 proto.SkillInfo（GET /skills 元素）。
type SkillInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	Label         string `json:"label"`
	Source        string `json:"source"` // system | user
	UserInvocable bool   `json:"user_invocable"`
}

// PermissionRequest 对应 proto.PermissionRequest。
type PermissionRequest struct {
	ID          string         `json:"id"`
	SessionID   string         `json:"session_id"`
	ToolCallID  string         `json:"tool_call_id"`
	ToolName    string         `json:"tool_name"`
	Description string         `json:"description"`
	Action      string         `json:"action"`
	Params      map[string]any `json:"params,omitempty"`
	Path        string         `json:"path,omitempty"`
}

// PermissionNotification 对应 proto.PermissionNotification。
type PermissionNotification struct {
	ToolCallID string `json:"tool_call_id"`
	Granted    bool   `json:"granted"`
	Denied     bool   `json:"denied"`
}

// PermissionGrant 对应 proto.PermissionGrant（POST /permissions/grant 请求体）。
type PermissionGrant struct {
	Permission PermissionRequest `json:"permission"`
	Action     string            `json:"action"` // allow | allow_session | deny
	// 桌面端（ADMX 原生版）历史上发送的宽松形态：{id, session_id, tool, allowed}。
	// 解析时若 action 为空则按该形态兜底（见 parseGrantBody）。
	DirectID      string `json:"id,omitempty"`
	DirectSession string `json:"session_id,omitempty"`
	DirectTool    string `json:"tool,omitempty"`
	DirectAllowed *bool  `json:"allowed,omitempty"`
}

// PermissionGrantResponse 对应 proto.PermissionGrantResponse。
type PermissionGrantResponse struct {
	Resolved bool `json:"resolved"`
}

// PermissionSkipRequest 对应 proto.PermissionSkipRequest。
type PermissionSkipRequest struct {
	Skip bool `json:"skip"`
}

// ===== 请求体 =====

// AgentMessage 对应 proto.AgentMessage（POST /agent）。
type AgentMessage struct {
	SessionID   string        `json:"session_id"`
	RunID       string        `json:"run_id,omitempty"`
	Prompt      string        `json:"prompt"`
	Attachments []Attachment  `json:"attachments,omitempty"`
	Decision    *DecisionSpec `json:"decision,omitempty"`
}

// Attachment 对应 proto.Attachment（base64 内联附件）。
type Attachment struct {
	FilePath string `json:"file_path,omitempty"`
	FileName string `json:"file_name,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Content  string `json:"content"`
}

// DecisionSpec 对应 proto.DecisionSpec（决策输出模式）。
type DecisionSpec struct {
	Mode             string `json:"mode"`                        // auto | choice | bool | score
	ToolPolicy       string `json:"tool_policy,omitempty"`       // none
	StructuredOutput string `json:"structured_output,omitempty"` // auto | off
}

// CurrentSession 对应 proto.CurrentSession。
type CurrentSession struct {
	SessionID string `json:"session_id"`
}

// ShellCommandRequest 对应 proto.ShellCommandRequest。
type ShellCommandRequest struct {
	SessionID string `json:"session_id,omitempty"`
	Command   string `json:"command"`
	TermWidth int    `json:"term_width,omitempty"`
}

// ShellCommandResponse 对应 proto.ShellCommandResponse。
type ShellCommandResponse struct {
	Output   string `json:"output"`
	ExitCode int    `json:"exit_code"`
}

// ConfigSetRequest 对应 proto.ConfigSetRequest。
type ConfigSetRequest struct {
	Scope int    `json:"scope"` // 0=全局 1=工作区
	Key   string `json:"key"`
	Value any    `json:"value"`
}

// ConfigRemoveRequest 对应 proto.ConfigRemoveRequest。
type ConfigRemoveRequest struct {
	Scope int    `json:"scope"`
	Key   string `json:"key"`
}

// ConfigModelRequest 对应 proto.ConfigModelRequest。
type ConfigModelRequest struct {
	Scope int           `json:"scope"`
	Model SelectedModel `json:"model"`
}

// ConfigCompactRequest 对应 proto.ConfigCompactRequest。
type ConfigCompactRequest struct {
	Scope   int  `json:"scope"`
	Enabled bool `json:"enabled"`
}

// ConfigProviderKeyRequest 对应 proto.ConfigProviderKeyRequest。
type ConfigProviderKeyRequest struct {
	Scope      int             `json:"scope"`
	ProviderID string          `json:"provider_id"`
	Kind       string          `json:"kind"`
	APIKey     json.RawMessage `json:"api_key"`
}

// ProjectNeedsInitResponse 对应 proto.ProjectNeedsInitResponse。
type ProjectNeedsInitResponse struct {
	NeedsInit bool `json:"needs_init"`
}

// ProjectInitPromptResponse 对应 proto.ProjectInitPromptResponse。
type ProjectInitPromptResponse struct {
	Prompt string `json:"prompt"`
}

// ReadSkillRequest / ReadSkillResponse 对应 proto 同名结构。
type ReadSkillRequest struct {
	SkillID string `json:"skill_id"`
}

type ReadSkillResponse struct {
	Content string `json:"content"` // base64
	Result  struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Source      string `json:"source"`
		Builtin     bool   `json:"builtin"`
	} `json:"result"`
}

// FileTrackerReadRequest 对应 proto.FileTrackerReadRequest。
type FileTrackerReadRequest struct {
	SessionID string `json:"session_id"`
	Path      string `json:"path"`
}

// LSPStartRequest 对应 proto.LSPStartRequest。
type LSPStartRequest struct {
	Path string `json:"path"`
}

// MCPNameRequest / MCPReadResourceRequest / MCPGetPromptRequest 对应 proto 同名结构。
type MCPNameRequest struct {
	Name string `json:"name"`
}

type MCPReadResourceRequest struct {
	Name string `json:"name"`
	URI  string `json:"uri"`
}

type MCPGetPromptRequest struct {
	ClientID string         `json:"client_id"`
	PromptID string         `json:"prompt_id"`
	Args     map[string]any `json:"args,omitempty"`
}

// ===== SSE 事件 =====

// Envelope 是 SSE 事件信封：外层 type + pubsub.Payload。
type Envelope struct {
	Type    string  `json:"type"`
	Payload Payload `json:"payload"`
}

// Payload 是事件载荷：内层 type（created/updated/deleted）+ 资源本体。
type Payload struct {
	Type    string `json:"type"`
	Payload any    `json:"payload"`
}

// AgentEvent 对应 proto.AgentEvent。
type AgentEvent struct {
	Type         string   `json:"type"` // error | response | summarize
	Message      *Message `json:"message,omitempty"`
	Error        string   `json:"error,omitempty"`
	RunID        string   `json:"run_id,omitempty"`
	SessionID    string   `json:"session_id,omitempty"`
	SessionTitle string   `json:"session_title,omitempty"`
	Progress     string   `json:"progress,omitempty"`
	Done         bool     `json:"done,omitempty"`
}

// RunComplete 对应 proto.RunComplete（每轮顶层 turn 精确一次）。
type RunComplete struct {
	SessionID       string `json:"session_id"`
	RunID           string `json:"run_id,omitempty"`
	MessageID       string `json:"message_id"`
	Text            string `json:"text,omitempty"`
	Error           string `json:"error,omitempty"`
	Cancelled       bool   `json:"cancelled,omitempty"`
	EmptyOutput     bool   `json:"empty_output,omitempty"`
	IncompleteTodos int    `json:"incomplete_todos,omitempty"`
}

// ConfigChanged 对应 proto.ConfigChanged。
type ConfigChanged struct {
	WorkspaceID string `json:"workspace_id"`
}

// ===== LLM（openai-compat）请求/响应 =====

// LLMMessage 是发给 openai-compat /chat/completions 的一条消息。
type LLMMessage struct {
	Role       string        `json:"role"`
	Content    any           `json:"content,omitempty"` // string 或多段数组
	ToolCalls  []LLMToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	Name       string        `json:"name,omitempty"`
}

// LLMToolCall 是 assistant 消息里的工具调用。
type LLMToolCall struct {
	ID       string        `json:"id"`
	Index    int           `json:"index,omitempty"`
	Type     string        `json:"type"`
	Function LLMToolCallFn `json:"function"`
}

type LLMToolCallFn struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// LLMTool 是工具定义（JSON Schema 参数）。
type LLMTool struct {
	Type     string         `json:"type"` // "function"
	Function LLMToolDefFunc `json:"function"`
}

type LLMToolDefFunc struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// 版本信息（GET /v1/version）。
type VersionInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildID   string `json:"build_id"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
	PID       int    `json:"pid"`
}
