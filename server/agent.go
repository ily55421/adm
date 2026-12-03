package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// maxSteps 是一轮 Agent 的步数预算；达到上限仍未完成时返回 max_steps_reached。
const maxSteps = 1000

// queueLimit 是会话繁忙时允许排队的提示数（超出返回 409）。
const queueLimit = 10

// coordinator 是 agent 运行循环（对应 internal/agent 的 coordinator）。
type coordinator struct {
	ws          *workspace
	mu          sync.Mutex
	runs        map[string]*runState // sessionID -> 运行中状态
	perm        *permManager
	initialized bool
}

type runState struct {
	cancel    context.CancelFunc
	startedAt time.Time
}

type queuedPrompt struct {
	msg AgentMessage
}

// newCoordinator 建立 agent 循环。
func newCoordinator(ws *workspace) *coordinator {
	return &coordinator{
		ws:   ws,
		runs: map[string]*runState{},
		perm: newPermManager(),
	}
}

// ===== 权限管理 =====

type permManager struct {
	mu            sync.Mutex
	pending       map[string]chan string // 权限请求 id -> 授权结果
	sessionAllows map[string]bool        // "sessionID\x00toolName" -> 允许
}

func newPermManager() *permManager {
	return &permManager{
		pending:       map[string]chan string{},
		sessionAllows: map[string]bool{},
	}
}

// request 发起权限请求：广播 SSE 后阻塞等待授权（ctx 取消视为拒绝）。
func (pm *permManager) request(ctx context.Context, broker *Broker, req PermissionRequest, sessionBusy func() bool) (action string, ok bool) {
	ch := make(chan string, 1)
	pm.mu.Lock()
	pm.pending[req.ID] = ch
	pm.mu.Unlock()
	defer func() {
		pm.mu.Lock()
		delete(pm.pending, req.ID)
		pm.mu.Unlock()
	}()
	broker.Publish("permission_request", "created", req)
	select {
	case a := <-ch:
		return a, a != "deny"
	case <-ctx.Done():
		return "deny", false
	}
}

// resolve 处理一次授权（来自 POST /permissions/grant）。返回是否由本次调用处理。
func (pm *permManager) resolve(broker *Broker, req PermissionRequest, action string) bool {
	pm.mu.Lock()
	ch, ok := pm.pending[req.ID]
	if ok {
		delete(pm.pending, req.ID)
	}
	if action == "allow_session" {
		pm.sessionAllows[req.SessionID+"\x00"+req.ToolName] = true
	}
	pm.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case ch <- action:
	default:
	}
	notif := PermissionNotification{ToolCallID: req.ToolCallID, Granted: action != "deny", Denied: action == "deny"}
	broker.Publish("permission_notification", "created", notif)
	return true
}

// sessionAllowed 检查会话级允许缓存。
func (pm *permManager) sessionAllowed(sessionID, toolName string) bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	return pm.sessionAllows[sessionID+"\x00"+toolName]
}

// ===== 运行控制 =====

// SendMessage 处理 POST /agent：busy 时排队，否则立即启动一轮。
func (c *coordinator) SendMessage(msg AgentMessage) error {
	c.mu.Lock()
	if !c.initialized {
		c.mu.Unlock()
		return &apiError{status: 400, msg: "coordinator not initialized"}
	}
	if _, err := c.ws.store.GetSession(msg.SessionID); err != nil {
		c.mu.Unlock()
		return &apiError{status: 404, msg: "session not found"}
	}
	if _, busy := c.runs[msg.SessionID]; busy {
		q := c.ws.queued(msg.SessionID)
		if len(q) >= queueLimit {
			c.mu.Unlock()
			return &apiError{status: 409, msg: "session busy: queue limit reached"}
		}
		c.mu.Unlock()
		c.ws.pushQueued(msg)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.runs[msg.SessionID] = &runState{cancel: cancel, startedAt: time.Now()}
	c.mu.Unlock()
	go c.runTurn(ctx, msg)
	return nil
}

// Cancel 取消会话运行。
func (c *coordinator) Cancel(sessionID string) {
	c.mu.Lock()
	rs := c.runs[sessionID]
	c.mu.Unlock()
	if rs != nil {
		rs.cancel()
	}
}

// Init 初始化（幂等）。
func (c *coordinator) Init() {
	c.mu.Lock()
	c.initialized = true
	c.mu.Unlock()
}

// Update 重载配置（幂等；模型配置在每轮开始时都会重读）。
func (c *coordinator) Update() {
	c.Init()
}

// IsBusy 报告会话是否运行中（sessionID 为空时报告任意会话）。
func (c *coordinator) IsBusy(sessionID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sessionID == "" {
		return len(c.runs) > 0
	}
	_, ok := c.runs[sessionID]
	return ok
}

// finishRun 收尾：结束运行状态并处理排队提示。
func (c *coordinator) finishRun(sessionID string) {
	c.mu.Lock()
	delete(c.runs, sessionID)
	next, has := c.ws.popQueued(sessionID)
	var ctx context.Context
	if has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(context.Background())
		c.runs[sessionID] = &runState{cancel: cancel, startedAt: time.Now()}
	}
	c.mu.Unlock()
	if has {
		go c.runTurn(ctx, next)
	}
}

// ===== 一轮对话 =====

func (c *coordinator) runTurn(ctx context.Context, msg AgentMessage) {
	sessionID := msg.SessionID
	ws := c.ws
	defer c.finishRun(sessionID)

	sess, err := ws.store.GetSession(sessionID)
	if err != nil {
		slog().Printf("run: 会话不存在 %s: %v", sessionID, err)
		return
	}

	// 1. 持久化用户消息
	var userParts []Part
	for _, att := range msg.Attachments {
		if strings.HasPrefix(att.MimeType, "image/") {
			userParts = append(userParts, Part{Type: "image_url", Data: map[string]any{
				"url": "data:" + att.MimeType + ";base64," + att.Content,
			}})
		} else {
			userParts = append(userParts, Part{Type: "binary", Data: map[string]any{
				"path":      att.FilePath,
				"mime_type": att.MimeType,
				"data":      att.Content,
			}})
		}
	}
	userParts = append(userParts,
		Part{Type: "text", Data: map[string]any{"text": msg.Prompt}},
		Part{Type: "finish", Data: map[string]any{"reason": "stop", "time": 0}},
	)
	userMsg, err := ws.store.CreateMessage(sessionID, "user", userParts, "", "")
	if err != nil {
		slog().Printf("run: 写用户消息失败: %v", err)
		return
	}
	ws.broker.Publish("message", "created", userMsg)
	c.publishSession(sessionID)

	// 轮次开始造 undo 快照（非 git 工作区跳过；原版同样只在 git 工作区做文件级快照） 	ws.maybeSnapshot(sessionID, userMsg.ID, userMsg.CreatedAt)
	// 2. 会话标题（首轮后自动生成，简化为提示词截断；真实实现为 LLM 摘要标题）
	if sess.MessageCount <= 1 {
		title := firstLine(msg.Prompt, 60)
		for _, r := range title {
			if r < 0x20 {
				title = strings.TrimSpace(strings.ReplaceAll(title, string(r), ""))
			}
		}
		if title == "" {
			title = time.Now().Format("2006-01-02 15:04")
		}
		_ = ws.store.UpdateSessionTitle(sessionID, title)
		c.publishSession(sessionID)
	}

	// 3. 组装请求
	sel := ws.config.Selected()
	prov, modelInfo, ok := ws.config.FindModel(sel.Provider, sel.Model)
	if !ok || prov.BaseURL == "" {
		c.failRun(sessionID, msg.RunID, "", fmt.Sprintf("model %q (provider %q) 未配置或缺少 base_url", sel.Model, sel.Provider))
		return
	}
	llm := NewLLMClient(prov.BaseURL, prov.APIKey, sel.Model)
	llmOpts := LLMOptions{
		Temperature:     sel.Temperature,
		TopP:            sel.TopP,
		ReasoningEffort: sel.ReasoningEffort,
		ReasoningLevels: modelInfo.ReasoningLevels,
	}
	if modelInfo.MaxOutputTokens > 0 {
		llmOpts.MaxTokens = modelInfo.MaxOutputTokens
	} else if modelInfo.DefaultMaxTokens > 0 {
		llmOpts.MaxTokens = modelInfo.DefaultMaxTokens
	}
	if modelInfo.ProviderMaxOutputToken > 0 && (llmOpts.MaxTokens == 0 || llmOpts.MaxTokens > modelInfo.ProviderMaxOutputToken) {
		llmOpts.MaxTokens = modelInfo.ProviderMaxOutputToken
	}

	// 附件说明（Stage 10）：原版在每个带附件的用户消息末尾追加 <system_info> 附件行、
	// 「已附加文件」提示与文本附件的 <file> 路径块；图片行只在主模型不支持图片时走视觉桥（Stage 7）。
	// 同一轮只构建一次（文本附件在这里落盘；图片描述有进程内缓存）。
	turnNotes := map[string]string{}
	var attNotes attachmentNotes
	if len(msg.Attachments) > 0 {
		attNotes = ws.buildAttachmentNotes(ctx, msg.Prompt, msg.Attachments)
		if attNotes.notice != "" {
			turnNotes[userMsg.ID] = attNotes.notice
		}
	}
	// 首轮标题改用模型生成（原版同形的独立请求，早于主请求）；失败保留上面已写入的截断标题
	if sess.MessageCount <= 1 {
		ws.refineTitleWithLLM(ctx, llm, sessionID, msg.Prompt, attNotes.infoBlock, func() { c.publishSession(sessionID) })
	}

	// 工具（决策轮不注册工具）
	var toolDefs []toolDef
	if msg.Decision == nil {
		toolDefs = buildToolDefs(sel.Model, ws.config.OptionsBool("bash_allow_all", false))
		toolDefs = append(toolDefs, ws.mcpToolDefs()...)
		// 归档取回（压缩掉的上下文用 #N 找回）
		toolDefs = append(toolDefs, bindCatalogue(ws.recallToolDef(), sel.Model))
		var llmTools []LLMTool
		for _, t := range toolDefs {
			llmTools = append(llmTools, LLMTool{Type: "function", Function: LLMToolDefFunc{
				Name: t.Name, Description: t.Desc, Parameters: t.Params,
			}})
		}
		llmOpts.Tools = llmTools
	}

	systemPrompt := buildSystemPrompt(ws, modelInfo, toolDefs, msg.Decision)
	// 固定前缀预算（与原版同形的诊断日志：prefix/tool/sys tokens）
	sysTok := estimateTokens(systemPrompt)
	toolTok := toolSchemaTokens(toolDefs)
	if sysTok+toolTok > prefixBudgetTokens {
		slog().Printf("agent: 固定前缀超预算 prefix_tokens=%d budget_tokens=%d tool_tokens=%d sys_tokens=%d tools=%d", sysTok+toolTok, prefixBudgetTokens, toolTok, sysTok, len(toolDefs))
	}
	var promptTok, completionTok int64

	// 4. 步进循环
	finalText := ""
	var finalMsgID string
	var runErr error
	cancelled := false
	repeatedCalls := newRepeatedCallGuard()

loop:
	for step := 1; step <= maxSteps; step++ {
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		history, err := ws.workingMessages(sessionID)
		if err != nil {
			runErr = fmt.Errorf("读取历史失败: %w", err)
			break
		}
		llmMsgs := buildLLMMessages(systemPrompt, history, modelInfo.SupportsImages)
		applyTurnNote(llmMsgs, turnNotes[userMsg.ID])

		assistant, err := ws.store.CreateMessage(sessionID, "assistant", nil, sel.Model, sel.Provider)
		if err != nil {
			runErr = err
			break
		}
		assistantMsg := assistant
		finalMsgID = assistantMsg.ID
		ws.broker.Publish("message", "created", assistantMsg)

		// 流式增量聚合
		var reasoningPart *Part
		var textPart *Part
		type toolAcc struct{ id, name, args strings.Builder }
		var toolAccs = map[int]*toolAcc{}
		var toolOrder []int
		var finishReason string
		lastPersist := time.Now()

		persist := func(force bool) {
			if time.Since(lastPersist) < 900*time.Millisecond && !force {
				return
			}
			lastPersist = time.Now()
			_ = ws.store.UpdateMessageParts(assistantMsg.ID, assistantMsg.Parts)
			ws.broker.Publish("message", "updated", assistantMsg)
		}

		stepTok, stepCTok, streamErr := llm.Stream(ctx, llmMsgs, llmOpts, func(d StreamDelta) error {
			if d.Reasoning != "" {
				if reasoningPart == nil {
					assistantMsg.Parts = append(assistantMsg.Parts, Part{Type: "reasoning", Data: map[string]any{
						"thinking": "", "signature": "", "started_at": nowSec(),
					}})
					reasoningPart = &assistantMsg.Parts[len(assistantMsg.Parts)-1]
				}
				reasoningPart.Data["thinking"] = reasoningPart.Data["thinking"].(string) + d.Reasoning
				persist(false)
			}
			if d.Content != "" {
				if textPart == nil {
					assistantMsg.Parts = append(assistantMsg.Parts, Part{Type: "text", Data: map[string]any{"text": ""}})
					textPart = &assistantMsg.Parts[len(assistantMsg.Parts)-1]
				}
				textPart.Data["text"] = textPart.Data["text"].(string) + d.Content
				persist(false)
			}
			if d.ToolName != "" || d.ToolArgs != "" || d.ToolID != "" {
				acc, exists := toolAccs[d.ToolIndex]
				if !exists {
					acc = &toolAcc{}
					toolAccs[d.ToolIndex] = acc
					toolOrder = append(toolOrder, d.ToolIndex)
				}
				if d.ToolID != "" {
					acc.id.WriteString(d.ToolID)
				}
				if d.ToolName != "" {
					acc.name.WriteString(d.ToolName)
				}
				acc.args.WriteString(d.ToolArgs)
			}
			if d.FinishReason != "" {
				finishReason = d.FinishReason
			}
			return nil
		})
		if streamErr != nil {
			if ctx.Err() != nil {
				cancelled = true
				break loop
			}
			runErr = streamErr
			break loop
		}
		promptTok += stepTok
		completionTok += stepCTok

		// 工具调用 part 定型
		var toolCalls []struct {
			id, name, args string
		}
		for _, idx := range toolOrder {
			acc := toolAccs[idx]
			id := acc.id.String()
			if id == "" {
				id = "call_" + fmt.Sprintf("%02d_", step) + randHex(22)
			}
			toolCalls = append(toolCalls, struct{ id, name, args string }{id, acc.name.String(), acc.args.String()})
			assistantMsg.Parts = append(assistantMsg.Parts, Part{Type: "tool_call", Data: map[string]any{
				"id": id, "name": acc.name.String(), "input": acc.args.String(),
				"provider_executed": false, "finished": true,
			}})
		}
		// finish part
		fr := "stop"
		if finishReason == "tool_calls" || finishReason == "tool_use" || len(toolCalls) > 0 {
			fr = "tool_use"
		}
		if cancelled {
			fr = "canceled"
		}
		assistantMsg.Parts = append(assistantMsg.Parts, Part{Type: "finish", Data: map[string]any{"reason": fr, "time": nowSec()}})
		_ = ws.store.UpdateMessageParts(assistantMsg.ID, assistantMsg.Parts)
		ws.store.FinishMessage(assistantMsg.ID)
		ws.broker.Publish("message", "updated", assistantMsg)

		if len(toolCalls) == 0 {
			if textPart != nil {
				finalText = textPart.Data["text"].(string)
			}
			// 决策轮：校验输出契约
			if msg.Decision != nil {
				dp, derr := parseDecisionOutput(finalText, msg.Decision.Mode)
				if derr != nil {
					runErr = fmt.Errorf("invalid decision output after %d attempts: %v", step, derr)
					// 一次重试机会（与真实服务端的两次上限一致）
					if step == 1 {
						hint := "\n\n你上一条回复不满足决策输出契约（" + derr.Error() + "）。请重新回复，只输出一个 <adm_decision_result> JSON 块。"
						retry, rerr := ws.store.CreateMessage(sessionID, "user", []Part{
							{Type: "text", Data: map[string]any{"text": hint}},
							{Type: "finish", Data: map[string]any{"reason": "stop", "time": 0}},
						}, "", "")
						if rerr == nil {
							_ = retry
							continue
						}
					}
				} else {
					assistantMsg.Parts = append(assistantMsg.Parts, dp)
					_ = ws.store.UpdateMessageParts(assistantMsg.ID, assistantMsg.Parts)
					ws.broker.Publish("message", "updated", assistantMsg)
				}
			}
			break loop
		}

		// 执行工具调用；相同签名一轮最多执行 8 次，之后保留错误结果并停止本轮。
		for _, tc := range toolCalls {
			if ctx.Err() != nil {
				cancelled = true
				break loop
			}
			halted, toolErr := c.executeTool(ctx, sessionID, msg.RunID, toolDefs, tc.id, tc.name, tc.args, repeatedCalls)
			if toolErr != nil {
				runErr = toolErr
				break loop
			}
			if halted {
				// hook halt：结束整轮（deny 只阻挡单次调用）
				runErr = fmt.Errorf("turn halted by hook")
				break loop
			}
		}
	}
	if runErr == nil && !cancelled && finalText == "" && finalMsgID != "" {
		// 空输出检测（无 error、无取消、正文与工具皆无 → empty_output）
	}

	// 5. token 累计与会话更新
	if promptTok == 0 && finalText != "" {
		promptTok = estimateTokens(systemPrompt) / 2
	}
	if completionTok == 0 {
		completionTok = estimateTokens(finalText)
	}
	_ = ws.store.AddSessionTokens(sessionID, promptTok, completionTok)
	c.publishSession(sessionID)

	// 6. run_complete（每轮精确一次）
	rc := RunComplete{
		SessionID: sessionID,
		RunID:     msg.RunID,
		MessageID: finalMsgID,
		Text:      finalText,
	}
	if runErr != nil {
		rc.Error = runErr.Error()
		ae := AgentEvent{Type: "error", Error: runErr.Error(), RunID: msg.RunID, SessionID: sessionID}
		ws.broker.Publish("agent_event", "updated", ae)
	}
	if cancelled {
		rc.Cancelled = true
	}
	if runErr == nil && !cancelled && finalText == "" {
		// 正文与工具调用皆无
		rc.EmptyOutput = true
	}
	if n := incompleteTodos(ws, sessionID); n > 0 && runErr == nil {
		rc.IncompleteTodos = n
	}
	ws.broker.Publish("run_complete", "updated", rc)
	if runErr != nil {
		slog().Printf("ERROR run: 完成 session=%s run=%q err_type=%T cancelled=%v text=%d", sessionID, msg.RunID, runErr, cancelled, len(finalText))
	} else {
		slog().Printf("run: 完成 session=%s run=%q err_type=none cancelled=%v text=%d", sessionID, msg.RunID, cancelled, len(finalText))
	}
}

// executeTool 执行单个工具调用（含权限门控），落一条 tool 消息。
func (c *coordinator) executeTool(ctx context.Context, sessionID, runID string, defs []toolDef, callID, name, argsJSON string, repeatedCalls *repeatedCallGuard) (bool, error) {
	ws := c.ws
	var def *toolDef
	for i := range defs {
		if defs[i].Name == name {
			def = &defs[i]
			break
		}
	}
	var args map[string]any
	if argsJSON != "" {
		_ = json.Unmarshal([]byte(argsJSON), &args)
	}
	if args == nil {
		args = map[string]any{}
	}
	pendingJobWait := false
	if name == "job_output" {
		wait := true
		if value, ok := args["wait"].(bool); ok {
			wait = value
		}
		id, _ := args["shell_id"].(string)
		if wait && id != "" {
			if job, ok := ws.jobs.get(id); ok {
				_, finished, _ := job.snapshot()
				pendingJobWait = !finished
			}
		}
	}
	content := ""
	halted := false
	isErr := false
	var toolErr error
	if def == nil {
		content = fmt.Sprintf("Tool not found: %s", name)
		isErr = true
	} else if !repeatedCalls.allow(name, args, pendingJobWait) {
		content = repeatedToolCallLimitMessage
		isErr = true
		toolErr = fmt.Errorf("%s", repeatedToolCallLimitMessage)
	} else {
		// PreToolUse hooks：在原版权限检查之前执行（deny / allow / halt / context / updated_input）
		hookAgg := ws.runPreToolUseHooks(ctx, sessionID, name, args)
		if len(hookAgg.UpdatedInput) > 0 {
			for k, v := range hookAgg.UpdatedInput {
				args[k] = v
			}
		}
		hookAllowed := hookAgg.Decision == "allow"
		hookDenied := hookAgg.Decision == "deny" || hookAgg.Halt
		if hookDenied {
			content = hookAgg.DenyMessage()
			isErr = true
			halted = hookAgg.Halt
		}
		// 权限门控
		if def.NeedsPerm != nil && def.NeedsPerm(args) != nil && content == "" && !ws.skipPerms && !hookAllowed && !c.perm.sessionAllowed(sessionID, name) {
			ask := def.NeedsPerm(args)
			req := PermissionRequest{
				ID:          randUUID(),
				SessionID:   sessionID,
				ToolCallID:  callID,
				ToolName:    name,
				Description: ask.Description,
				Action:      ask.Action,
				Params:      args,
				Path:        ask.Path,
			}
			action, ok := c.perm.request(ctx, ws.broker, req, nil)
			if !ok || action == "deny" {
				content = NewPermissionDeniedResponse(name)
				isErr = true
			}
		}
		if content == "" {
			tc := &toolCtx{
				ctx:       ctx,
				ws:        ws,
				store:     ws.store,
				sessionID: sessionID,
				runID:     runID,
			}
			if !ws.skipPerms {
				tc.askPermission = func(req PermissionRequest) bool {
					action, ok := c.perm.request(ctx, ws.broker, req, nil)
					return ok && action != "deny"
				}
			}
			tc.updateTodos = func(todos []Todo) {
				_ = ws.store.UpdateSessionTodos(sessionID, todos)
				c.publishSession(sessionID)
			}
			func() {
				defer func() {
					if r := recover(); r != nil {
						content = fmt.Sprintf("tool panic: %v", r)
						isErr = true
					}
				}()
				content, isErr = def.Run(tc, args)
			}()
		}
		// hook context 注入：追加到 tool_result 末尾（与原版实测形态一致）
		if !hookDenied && len(hookAgg.Contexts) > 0 {
			content += "\n" + strings.Join(hookAgg.Contexts, "\n")
		}
	}
	part := Part{Type: "tool_result", Data: map[string]any{
		"tool_call_id": callID,
		"name":         name,
		"content":      content,
		"data":         "",
		"mime_type":    "",
		"metadata":     "",
		"is_error":     isErr,
	}}
	toolMsg, err := ws.store.CreateMessage(sessionID, "tool", []Part{part,
		{Type: "finish", Data: map[string]any{"reason": "stop", "time": 0}},
	}, "", "")
	if err == nil {
		ws.broker.Publish("message", "created", toolMsg)
	}
	return halted, toolErr
}

// NewPermissionDeniedResponse 生成权限拒绝文案（对齐真实 server 语义）。
func NewPermissionDeniedResponse(toolName string) string {
	return fmt.Sprintf("Permission denied for tool %s. Ask the user to grant permission and try again, or continue without this step.", toolName)
}

// failRun 以错误结束一轮（发 agent_event + run_complete）。
func (c *coordinator) failRun(sessionID, runID, msgID, errMsg string) {
	c.ws.broker.Publish("agent_event", "updated", AgentEvent{Type: "error", Error: errMsg, RunID: runID, SessionID: sessionID})
	c.ws.broker.Publish("run_complete", "updated", RunComplete{
		SessionID: sessionID,
		RunID:     runID,
		MessageID: msgID,
		Error:     errMsg,
	})
}

// publishSession 广播会话当前状态（含 busy / attached_clients）。
func (c *coordinator) publishSession(sessionID string) {
	sess, err := c.ws.store.GetSession(sessionID)
	if err != nil {
		return
	}
	sess.IsBusy = c.IsBusy(sessionID)
	sess.AttachedClients = c.ws.attachedClients(sessionID)
	if sess.Todos == nil {
		sess.Todos = []Todo{}
	}
	c.ws.broker.Publish("session", "updated", sess)
}

// incompleteTodos 统计未完成任务数。
func incompleteTodos(ws *workspace, sessionID string) int {
	sess, err := ws.store.GetSession(sessionID)
	if err != nil {
		return 0
	}
	n := 0
	for _, t := range sess.Todos {
		if t.Status == "pending" || t.Status == "in_progress" {
			n++
		}
	}
	return n
}

// ===== 历史 → LLM 消息 =====

func buildLLMMessages(systemPrompt string, history []Message, supportsImages bool) []LLMMessage {
	msgs := []LLMMessage{{Role: "system", Content: systemPrompt}}
	for _, m := range history {
		switch m.Role {
		case "user":
			var content []map[string]any
			for _, p := range m.Parts {
				switch p.Type {
				case "text":
					if t, _ := p.Data["text"].(string); t != "" {
						content = append(content, map[string]any{"type": "text", "text": t})
					}
				case "image_url":
					if supportsImages {
						if u, ok := p.Data["url"].(string); ok {
							content = append(content, map[string]any{"type": "image_url", "image_url": map[string]any{"url": u}})
						}
					}
				}
			}
			if len(content) == 0 {
				continue
			}
			if len(content) == 1 {
				msgs = append(msgs, LLMMessage{Role: "user", Content: content[0]["text"]})
			} else {
				msgs = append(msgs, LLMMessage{Role: "user", Content: content})
			}
		case "assistant":
			var text strings.Builder
			var calls []LLMToolCall
			for _, p := range m.Parts {
				switch p.Type {
				case "text":
					text.WriteString(p.Data["text"].(string))
				case "tool_call":
					id, _ := p.Data["id"].(string)
					name, _ := p.Data["name"].(string)
					input, _ := p.Data["input"].(string)
					calls = append(calls, LLMToolCall{
						ID:       id,
						Type:     "function",
						Function: LLMToolCallFn{Name: name, Arguments: input},
					})
				}
			}
			if text.Len() == 0 && len(calls) == 0 {
				continue
			}
			am := LLMMessage{Role: "assistant", ToolCalls: calls}
			if text.Len() > 0 {
				am.Content = text.String()
			}
			msgs = append(msgs, am)
		case "tool":
			for _, p := range m.Parts {
				if p.Type != "tool_result" {
					continue
				}
				id, _ := p.Data["tool_call_id"].(string)
				content, _ := p.Data["content"].(string)
				msgs = append(msgs, LLMMessage{Role: "tool", ToolCallID: id, Content: content})
			}
		}
	}
	return msgs
}

// ===== 系统提示词 =====

// buildSystemPrompt 组装系统提示词：身份 + 项目上下文 + skills + 工具约定。
func buildSystemPrompt(ws *workspace, modelInfo ModelInfo, tools []toolDef, decision *DecisionSpec) string {
	var b strings.Builder
	b.WriteString("You are admAgent, the embedded coding & task agent of the ADM desktop app. You run in a real workspace on the user's machine and can read, edit, search files and run shell commands.\n\n")
	fmt.Fprintf(&b, "Environment: %s/%s, workdir: %s\n", goos(), goarch(), ws.Path)
	if modelInfo.ContextWindow > 0 {
		fmt.Fprintf(&b, "Context window: %d tokens. Keep outputs focused; for large reads use offset/limit.\n", modelInfo.ContextWindow)
	}

	// 项目上下文（context_paths 里的第一个存在的文件）
	if ctxText := readContextFiles(ws); ctxText != "" {
		b.WriteString("\n===== Project instructions =====\n")
		b.WriteString(ctxText)
	}

	// 工具约定
	b.WriteString(`
===== Tool usage =====
- Use view/ls/glob/grep to explore before editing; edit files with precise old_string context.
- Prefer edit/multiedit over rewriting whole files with write.
- Run checks/tests via bash after non-trivial changes.
- Keep going until the task is done: after each tool result, continue reasoning or call the next tool. Do not stop to ask permission you can infer; the user sees permission prompts automatically when needed.
- You have a hard budget of 64 tool-call steps per turn. If you approach the limit, wrap up and report status.
- Use the todos tool to plan multi-step work and keep it current.
`)

	// skills
	if skills := listSkills(ws); len(skills) > 0 {
		b.WriteString("\n===== Available skills =====\n")
		for _, s := range skills {
			fmt.Fprintf(&b, "- %s: %s\n", s.Name, firstLine(s.Description, 160))
		}
		b.WriteString("When a task matches a skill, follow its guidance; read the skill content via the skills API if needed.\n")
	}

	b.WriteString(`
===== Communication =====
- 默认使用中文回复（用户用英文提问时用英文）。代码、命令、路径保持原文。
- 回复简洁直接：先给结论/代码，再给必要说明；不要输出与任务无关的客套。
- 代码块标注语言；文件路径用反引号。
- 不要在回复末尾附加上下文摘要或计划复述，除非用户要求。
`)

	if decision != nil {
		b.WriteString(buildDecisionContract(decision))
	}
	return b.String()
}

// readContextFiles 读取项目上下文文件（context_paths，全部命中时合并，上限 32KB）。
func readContextFiles(ws *workspace) string {
	paths, _ := ws.config.ResolvedOptions(ws.Path, ws.dataDir)["context_paths"].([]string) // ResolvedOptions 返回 []any
	_ = paths
	var out []string
	total := 0
	seen := map[string]bool{}
	var candidates []string
	opts := ws.config.Merged()
	if raw, ok := opts["options"].(map[string]any); ok {
		if cp, ok := raw["context_paths"].([]any); ok {
			for _, p := range cp {
				if s, ok := p.(string); ok {
					candidates = append(candidates, filepath.Join(ws.Path, s))
				}
			}
		} else if cp, ok := raw["context_paths"].([]string); ok {
			for _, s := range cp {
				candidates = append(candidates, filepath.Join(ws.Path, s))
			}
		}
	}
	// 全局上下文
	if raw, ok := opts["options"].(map[string]any); ok {
		if gp, ok := raw["global_context_paths"].([]any); ok {
			for _, p := range gp {
				if s, ok := p.(string); ok {
					candidates = append(candidates, s)
				}
			}
		} else if gp, ok := raw["global_context_paths"].([]string); ok {
			candidates = append(candidates, gp...)
		}
	}
	if len(candidates) == 0 {
		candidates = defaultContextPathsGlobal(ws.Path)
	}
	for _, c := range candidates {
		if seen[c] {
			continue
		}
		seen[c] = true
		data, err := os.ReadFile(c)
		if err != nil || len(data) == 0 {
			continue
		}
		text := string(data)
		if total+len(text) > 32<<10 {
			text = text[:(32<<10)-total]
		}
		out = append(out, "# "+filepath.Base(c)+"\n"+text)
		total += len(text)
		if total >= 32<<10 {
			break
		}
	}
	return strings.Join(out, "\n\n")
}

func defaultContextPathsGlobal(workdir string) []string {
	var out []string
	for _, rel := range defaultContextPaths {
		out = append(out, filepath.Join(workdir, rel))
	}
	if gps := defaultGlobalContextPaths(); gps != nil {
		out = append(out, gps...)
	}
	return out
}

// buildDecisionContract 生成决策轮输出契约（对齐 doc/server-api.md §4.2）。
func buildDecisionContract(d *DecisionSpec) string {
	var b strings.Builder
	b.WriteString("\n===== Decision output contract =====\n")
	b.WriteString("This is a decision turn. Do NOT use any tools. Your ENTIRE reply must be a single <adm_decision_result> JSON block and nothing else.\n\n")
	switch d.Mode {
	case "choice", "auto":
		b.WriteString(`{"type":"choice","selected":"value","reason":"...","candidates":[{"value":"...","label":"...","rationale":"..."}]}`)
		b.WriteString("\n`selected` 必须取自候选值之一；`candidates` 列出全部可选项。\n")
	case "bool":
		b.WriteString(`{"type":"bool","value":true,"reason":"..."}`)
		b.WriteString("\n`value` 为 true 或 false。\n")
	case "score":
		b.WriteString(`{"type":"score","score":8,"min":0,"max":10,"level":"...","reason":"..."}`)
		b.WriteString("\n`score` 为 `min`..`max` 区间内的整数。\n")
	}
	b.WriteString("\nDo not add prose before or after the block. Do not wrap it in markdown code fences.\n")
	return b.String()
}

// parseDecisionOutput 解析并校验决策输出，返回 decision ContentPart。
func parseDecisionOutput(text, mode string) (Part, error) {
	raw := strings.TrimSpace(text)
	if i := strings.Index(raw, "<adm_decision_result>"); i >= 0 {
		if j := strings.Index(raw[i:], "</adm_decision_result>"); j > 0 {
			raw = strings.TrimSpace(raw[i+len("<adm_decision_result>") : i+j])
		} else {
			raw = strings.TrimSpace(raw[i+len("<adm_decision_result>"):])
		}
	} else if i := strings.IndexByte(raw, '{'); i >= 0 {
		if j := strings.LastIndexByte(raw, '}'); j > i {
			raw = raw[i : j+1]
		}
	}
	var parsed struct {
		Type       string `json:"type"`
		Selected   string `json:"selected"`
		Value      *bool  `json:"value"`
		Score      *int64 `json:"score"`
		Min        *int64 `json:"min"`
		Max        *int64 `json:"max"`
		Level      string `json:"level"`
		Reason     string `json:"reason"`
		Candidates []any  `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return Part{}, fmt.Errorf("无法解析 JSON: %v", err)
	}
	kind := parsed.Type
	if kind == "" {
		kind = mode
	}
	data := map[string]any{"kind": kind, "mode": mode, "raw": raw}
	switch kind {
	case "choice":
		if parsed.Selected == "" {
			return Part{}, fmt.Errorf("choice 决策缺少 selected")
		}
		data["selected"] = parsed.Selected
		data["candidates"] = parsed.Candidates
	case "bool":
		if parsed.Value == nil {
			return Part{}, fmt.Errorf("bool 决策缺少 value")
		}
		data["value"] = *parsed.Value
	case "score":
		if parsed.Score == nil {
			return Part{}, fmt.Errorf("score 决策缺少 score")
		}
		data["score"] = *parsed.Score
		if parsed.Min != nil {
			data["min"] = *parsed.Min
		}
		if parsed.Max != nil {
			data["max"] = *parsed.Max
		}
		data["level"] = parsed.Level
	default:
		return Part{}, fmt.Errorf("未知决策类型 %q", kind)
	}
	if parsed.Reason != "" {
		data["reason"] = parsed.Reason
	}
	return Part{Type: "decision", Data: data}, nil
}

// randHex 生成 n 个十六进制字符（工具调用 ID 兜底）。
func randHex(n int) string {
	var b []byte
	for len(b) < n {
		b = append(b, "0123456789abcdefghijklmnopqrstuvwxyz"[int(randUUID()[len(b)%36])%36])
	}
	return string(b[:n])
}

func goarch() string { return runtime.GOARCH }
