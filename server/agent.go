package server

import (
	"context"
	"encoding/json"
	"fmt"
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

const todoReminder = "<system_reminder>This is a reminder to keep your task list in step with reality. DO NOT mention this reminder to the user explicitly because you are using a todo list and they are already aware.\nIf you are working on tasks that would benefit from a todo list, use the \"todos\" tool and write the full list back the moment an item's work is actually done - do not batch the updates for the end of the turn.\nIf not, please feel free to ignore this message.</system_reminder>"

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
		slog().Printf("agent.prompt: prompt queued evt=agent.prompt.queued session_id=%s queue_depth=%d", msg.SessionID, len(q)+1)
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
	turnTrace := "t_" + randUUID()
	turnStartedAt := time.Now()
	c.mu.Lock()
	activeRuns := len(c.runs)
	c.mu.Unlock()
	slog().Printf("agent.turn: Agent turn started evt=agent.turn.start session_id=%s run_id=%s turn=%s active_runs=%d", sessionID, msg.RunID, turnTrace, activeRuns)
	defer func() {
		state := "completed"
		if ctx.Err() != nil {
			state = "cancelled"
		}
		slog().Printf("agent.turn: Agent turn finished evt=agent.turn.finish session_id=%s run_id=%s turn=%s state=%s", sessionID, msg.RunID, turnTrace, state)
		c.finishRun(sessionID)
	}()

	sess, err := ws.store.GetSession(sessionID)
	if err != nil {
		slog().Printf("run: 会话不存在 %s: %v", sessionID, err)
		c.failRun(sessionID, msg.RunID, "", "读取会话失败")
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
		c.failRun(sessionID, msg.RunID, "", "写入用户消息失败")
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
	llm := NewLLMClientWithProxy(prov.BaseURL, prov.APIKey, sel.Model, agentProxyURL(ws.config))
	llmOpts := LLMOptions{
		Temperature:          sel.Temperature,
		TopP:                 sel.TopP,
		ReasoningEffort:      sel.ReasoningEffort,
		ReasoningLevels:      modelInfo.ReasoningLevels,
		SupportsFinishReason: prov.SupportsFinishReason,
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
	// Rail 3：仅在有归档时发送查询改写请求，并受短超时约束，避免阻塞主请求。
	recallRewrite := ws.rewriteRecallQuery(ctx, llm, sessionID, msg.Prompt, attNotes.notice)

	// 工具（决策轮不注册工具）
	var toolDefs []toolDef
	if msg.Decision == nil {
		toolDefs = buildToolDefs(sel.Model, ws.config.OptionsBool("bash_allow_all", false))
		toolDefs = append(toolDefs, ws.mcpToolDefs()...)
		// 归档取回（压缩掉的上下文用 #N 找回）
		toolDefs = append(toolDefs, bindCatalogue(ws.recallToolDef(), sel.Model))
		if useMinimalToolSet(ws.config, modelInfo) {
			toolDefs = filterMinimalToolDefs(toolDefs)
		}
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
	prefixBudget := prefixBudgetTokensFor(ws.config)
	if sysTok+toolTok > prefixBudget {
		slog().Printf("agent: 固定前缀超预算 prefix_tokens=%d budget_tokens=%d tool_tokens=%d sys_tokens=%d tools=%d tools_minimal=%s", sysTok+toolTok, prefixBudget, toolTok, sysTok, len(toolDefs), toolsMinimalMode(ws.config))
	}
	var promptTok, completionTok int64

	// 4. 步进循环
	finalText := ""
	var finalMsgID string
	var runErr error
	cancelled := false
	repeatedCalls := newRepeatedCallGuard()
	persistence := &messagePersistence{store: ws.store, sessionID: sessionID, runID: msg.RunID}
	toolsExecuted := false
	turnHasToolCalls := false
	incompleteReason := ""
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
		if msg.Decision == nil && ws.shouldAutoCompact(systemPrompt, toolDefs, history, modelInfo.ContextWindow) {
			if err := ws.summarizeInternal(ctx, sessionID, true); err == nil {
				continue
			}
		}
		llmMsgs := buildLLMMessages(systemPrompt, history, modelInfo.SupportsImages)
		if msg.Decision == nil {
			llmMsgs = append([]LLMMessage{llmMsgs[0], {Role: "user", Content: todoReminder}}, llmMsgs[1:]...)
		}
		applyTurnNote(llmMsgs, turnNotes[userMsg.ID])
		if msg.Decision == nil {
			queries := recallQueryVariants(msg.Prompt, recallRewrite)
			if recall := ws.passiveRecallBlock(sessionID, queries, llmMsgs, modelInfo.ContextWindow, toolTok); recall != "" {
				llmMsgs = append(llmMsgs, LLMMessage{Role: "user", Content: recall})
			}
		}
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
		type toolAcc struct {
			id, name, args strings.Builder
			displayID      string
			partIndex      int
		}
		var toolAccs = map[int]*toolAcc{}
		var toolOrder []int
		var finishReason string
		lastPersist := time.Now()
		updates := newStreamUpdates(ws.broker)

		persist := func() {
			if time.Since(lastPersist) < 900*time.Millisecond {
				return
			}
			lastPersist = time.Now()
			persistence.checkpoint(assistantMsg)
		}

		requestMetrics := newModelRequestMetrics(time.Now())
		if step == 1 {
			requestMetrics.setPreRequest(time.Since(turnStartedAt))
		}
		stepOpts := llmOpts
		stepOpts.ToolsExecuted = toolsExecuted
		stepOpts.OnStreamEnd = func(observation StreamObservation) {
			requestMetrics.observeStream(observation)
			metrics := requestMetrics.snapshot(time.Time{})
			ttftMS, firstEventMS := int64(-1), int64(-1)
			preRequestMS, firstReasoningMS, firstToolMS, firstTextMS := int64(-1), int64(-1), int64(-1), int64(-1)
			if metrics.TTFTMS != nil {
				ttftMS = int64(*metrics.TTFTMS)
			}
			if metrics.PreRequestMS != nil {
				preRequestMS = int64(*metrics.PreRequestMS)
			}
			if metrics.FirstReasoningMS != nil {
				firstReasoningMS = int64(*metrics.FirstReasoningMS)
			}
			if metrics.FirstToolMS != nil {
				firstToolMS = int64(*metrics.FirstToolMS)
			}
			if metrics.FirstTextMS != nil {
				firstTextMS = int64(*metrics.FirstTextMS)
			}
			if observation.FirstEventMS != nil {
				firstEventMS = *observation.FirstEventMS
			}
			level := "INFO"
			if observation.StreamOutcome != "complete" || observation.ErrorKind != "" {
				level = "WARN"
			}
			slog().Printf("%s llm.stream: request finished evt=llm.stream.finish session_id=%s run_id=%s message_id=%s model=%s provider=%s pre_request_ms=%d ttft_ms=%d first_reasoning_ms=%d first_tool_ms=%d first_text_ms=%d first_event_ms=%d terminal_signal=%s stream_outcome=%s error_kind=%s event_gap_max_ms=%d event_gap_p95_ms=%d idle_timeout_enabled=%v", level, sessionID, msg.RunID, assistantMsg.ID, sel.Model, sel.Provider, preRequestMS, ttftMS, firstReasoningMS, firstToolMS, firstTextMS, firstEventMS, observation.TerminalSignal, observation.StreamOutcome, observation.ErrorKind, observation.EventGapMaxMS, observation.EventGapP95MS, observation.IdleTimeoutEnabled)
		}
		stepOpts.OnRetry = func(cause error) error {
			// 此时尚无正文/推理/工具增量；准备占位、落盘失败记录后才重放。
			next, createErr := ws.store.CreateMessage(sessionID, "assistant", nil, sel.Model, sel.Provider)
			if createErr != nil {
				persistence.finalError = true
				persistence.report(assistantMsg.ID, "retry_create", createErr)
				return createErr
			}
			updates.Close()
			requestMetrics.appendFinish(&assistantMsg, "error", time.Now())
			assistantMsg.Parts[len(assistantMsg.Parts)-1].Data["superseded"] = true
			persistErr := persistence.finish(assistantMsg)
			ws.broker.Publish("message", "updated", assistantMsg)
			if persistErr == nil {
				slog().Printf("llm.retry: replay without output evt=llm.retry session_id=%s run_id=%s message_id=%s error_kind=%s", sessionID, msg.RunID, assistantMsg.ID, classifyLLMError(cause))
			}
			assistantMsg = next
			finalMsgID = next.ID
			ws.broker.Publish("message", "created", next)
			requestMetrics = newModelRequestMetrics(time.Now())
			updates = newStreamUpdates(ws.broker)
			lastPersist = time.Now()
			return persistErr
		}
		stepTok, stepCTok, streamErr := llm.Stream(ctx, llmMsgs, stepOpts, func(d StreamDelta) error {
			requestMetrics.observe(d, time.Now())
			changed := false
			if d.Reasoning != "" {
				if reasoningPart == nil {
					assistantMsg.Parts = append(assistantMsg.Parts, Part{Type: "reasoning", Data: map[string]any{
						"thinking": "", "signature": "", "started_at": nowSec(),
					}})
					reasoningPart = &assistantMsg.Parts[len(assistantMsg.Parts)-1]
				}
				reasoningPart.Data["thinking"] = reasoningPart.Data["thinking"].(string) + d.Reasoning
				changed = true
			}
			if d.Content != "" {
				if textPart == nil {
					assistantMsg.Parts = append(assistantMsg.Parts, Part{Type: "text", Data: map[string]any{"text": ""}})
					textPart = &assistantMsg.Parts[len(assistantMsg.Parts)-1]
				}
				textPart.Data["text"] = textPart.Data["text"].(string) + d.Content
				changed = true
			}
			if d.ToolName != "" || d.ToolArgs != "" || d.ToolID != "" {
				acc, exists := toolAccs[d.ToolIndex]
				if !exists {
					id := d.ToolID
					if id == "" {
						id = "call_" + fmt.Sprintf("%02d_", step) + randHex(22)
					}
					// 展示 ID 在生成期间固定，执行 ID 仍完整拼接供应商的所有分片。
					acc = &toolAcc{displayID: id, partIndex: len(assistantMsg.Parts)}
					assistantMsg.Parts = append(assistantMsg.Parts, Part{Type: "tool_call"})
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
				assistantMsg.Parts[acc.partIndex].Data = map[string]any{
					"id": acc.displayID, "name": acc.name.String(), "input": acc.args.String(),
					"provider_executed": false, "finished": false,
				}
				changed = true
			}
			if d.FinishReason != "" {
				finishReason = d.FinishReason
			}
			if changed || d.HasUsage {
				requestMetrics.applyLive(&assistantMsg)
				updates.Update(assistantMsg)
				persist()
			}
			return nil
		})
		// 流返回后先同步冲刷并关闭，避免 finish 或 run_complete 后出现旧更新。
		updates.Close()
		if streamErr != nil || ctx.Err() != nil {
			reason := "error"
			if ctx.Err() != nil {
				cancelled = true
				reason = "canceled"
			}
			requestMetrics.appendFinish(&assistantMsg, reason, time.Now())
			_ = persistence.finish(assistantMsg)
			ws.broker.Publish("message", "updated", assistantMsg)
			if cancelled {
				break loop
			}
			runErr = streamErr
			break loop
		}
		promptTok += stepTok
		completionTok += stepCTok
		turnHasToolCalls = turnHasToolCalls || len(toolOrder) > 0
		if len(toolOrder) == 0 && (finishReason == "tool_calls" || finishReason == "tool_use") {
			incompleteReason = "missing_tool_call"
		} else if len(toolOrder) == 0 && (textPart == nil || textPart.Data["text"] == "") {
			incompleteReason = "no_visible_output"
			if finishReason == "length" {
				incompleteReason = "truncated_without_output"
			}
		} else {
			incompleteReason = ""
		}

		// 工具调用 part 定型
		var toolCalls []struct {
			id, name, args string
		}
		for _, idx := range toolOrder {
			acc := toolAccs[idx]
			id := acc.id.String()
			if id == "" {
				id = acc.displayID
			}
			toolCalls = append(toolCalls, struct{ id, name, args string }{id, acc.name.String(), acc.args.String()})
			assistantMsg.Parts[acc.partIndex] = Part{Type: "tool_call", Data: map[string]any{
				"id": id, "name": acc.name.String(), "input": acc.args.String(),
				"provider_executed": false, "finished": finishReason != "length", "is_error": finishReason == "length",
			}}
		}
		// finish part
		fr := "stop"
		if finishReason == "tool_calls" || finishReason == "tool_use" || len(toolCalls) > 0 {
			fr = "tool_use"
		}
		if finishReason == "length" {
			fr = "length"
		}
		if cancelled {
			fr = "canceled"
		}
		requestMetrics.appendFinish(&assistantMsg, fr, time.Now())
		persistErr := persistence.finish(assistantMsg)
		ws.broker.Publish("message", "updated", assistantMsg)

		if len(toolCalls) == 0 {
			if textPart != nil {
				finalText = textPart.Data["text"].(string)
			}
			if msg.Decision != nil {
				dp, derr := parseDecisionOutput(finalText, msg.Decision.Mode)
				if derr != nil {
					runErr = fmt.Errorf("invalid decision output after %d attempts: %v", step, derr)
					if step == 1 {
						hint := "\n\n你上一条回复不满足决策输出契约（" + derr.Error() + "）。请重新回复，只输出一个 <adm_decision_result> JSON 块。"
						retry, rerr := ws.store.CreateMessage(sessionID, "user", []Part{
							{Type: "text", Data: map[string]any{"text": hint}},
							{Type: "finish", Data: map[string]any{"reason": "stop", "time": 0}},
						}, "", "")
						if rerr == nil {
							ws.broker.Publish("message", "created", retry)
							continue
						}
					}
				} else {
					assistantMsg.Parts = append(assistantMsg.Parts, dp)
					_ = persistence.finalParts(assistantMsg)
					ws.broker.Publish("message", "updated", assistantMsg)
				}
				break loop
			}
			// 正常文本回复即可结束；未调用工具不构成任务未完成的证据。
			break loop
		}
		if finishReason == "length" || persistErr != nil {
			// 截断参数或未落盘的调用不能触发副作用，也不能继续用旧 checkpoint 请求模型。
			if finishReason == "length" {
				runErr = fmt.Errorf("model output truncated before tool calls completed")
			}
			break loop
		}

		// 执行工具调用；相同签名一轮最多执行 8 次，之后保留错误结果并停止本轮。
		for _, tc := range toolCalls {
			if ctx.Err() != nil {
				cancelled = true
				break loop
			}
			toolsExecuted = true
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
		SessionID:       sessionID,
		RunID:           msg.RunID,
		MessageID:       finalMsgID,
		Text:            finalText,
		PersistError:    persistence.finalError,
		PersistDegraded: persistence.degraded,
	}
	if runErr != nil {
		rc.Error = runErr.Error()
		rc.ErrorKind = classifyLLMError(runErr)
		ae := AgentEvent{Type: "error", Error: runErr.Error(), RunID: msg.RunID, SessionID: sessionID}
		ws.broker.Publish("agent_event", "updated", ae)
	}
	if cancelled {
		rc.Cancelled = true
	}
	if runErr == nil && !cancelled {
		rc.IncompleteReason = incompleteReason
	}
	if runErr == nil && !cancelled && finalText == "" && !turnHasToolCalls {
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
	// 工具尚未执行或结果落库失败时，不把悬空调用带入下一次请求。
	toolResults := map[string]bool{}
	for _, m := range history {
		if m.Role == "tool" {
			for _, part := range m.Parts {
				if part.Type == "tool_result" {
					id, _ := part.Data["tool_call_id"].(string)
					toolResults[id] = true
				}
			}
		}
	}
	for _, m := range history {
		if messageSuperseded(m) {
			continue
		}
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
					if p.Data["finished"] == false || p.Data["is_error"] == true {
						continue
					}
					id, _ := p.Data["id"].(string)
					if !toolResults[id] {
						continue
					}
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

// shouldAutoCompact 在发送前估算固定前缀与工作历史，超窗口时触发自动压缩。
func (ws *workspace) shouldAutoCompact(systemPrompt string, tools []toolDef, history []Message, contextWindow int64) bool {
	if contextWindow <= 0 || len(history) < 4 {
		return false
	}
	tokens := estimateTokens(systemPrompt) + toolSchemaTokens(tools)
	for _, message := range history {
		tokens += estimateTokens(agentMessageText(message))
	}
	reserve := contextWindow / 8
	if reserve < 1024 {
		reserve = 1024
	}
	if contextWindow >= 128000 && reserve < 6144 {
		reserve = 6144
	}
	return tokens > contextWindow-reserve
}

func agentMessageText(message Message) string {
	var b strings.Builder
	for _, part := range message.Parts {
		switch part.Type {
		case "text", "reasoning":
			if text, _ := part.Data["text"].(string); text != "" {
				b.WriteString(text)
			}
			if thinking, _ := part.Data["thinking"].(string); thinking != "" {
				b.WriteString(thinking)
			}
		case "tool_call":
			b.WriteString(fmt.Sprint(part.Data["name"]))
			b.WriteString(fmt.Sprint(part.Data["input"]))
		case "tool_result":
			b.WriteString(fmt.Sprint(part.Data["content"]))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// ===== 系统提示词 =====

// buildSystemPrompt 组装 0.4.9 系统提示词；模板来自隔离实例的假 LLM 抓包。
func buildSystemPrompt(ws *workspace, modelInfo ModelInfo, tools []toolDef, decision *DecisionSpec) string {
	return renderSystemPromptTemplate(ws, modelInfo, tools, decision)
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
