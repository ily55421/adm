# Agent 视图前端约定（桌面端）

> 范围：`src/views/agent/` 的错误处理、自动续跑、假完成检测、拖拽选择保护，以及同目录多会话并行的前台状态模型。

---

## 前端错误处理（Agent 视图，`src/views/agent/`）

- **统一提取**：所有服务端错误（API invoke 抛错、SSE 事件内嵌 error）先用 `error.js` 的 `getErrorMessage()` 提取可读文本（兼容 string / Error / `{"error":{"message","type"}}` / 其它对象），再用 `classifyError()` 分类（quota/timeout/network/not_found/cancel/unknown）。
- **统一展示入口**：错误统一走 `ui.js` 的 `reportError(err, { prefix, hint })`，内部自动提取+分类：quota（401/余额/授权）类直接显示"余额不足，任务中断"，其余显示原始错误；三档 UI 为 `showNotice(msg, level)`（error 红 / warn 黄 / info 灰），消息区节点 3s 自动消失，`showError/showWarning/showInfo` 是薄封装。
- **禁止** `showError("前缀: " + e)` 直接拼接错误对象（对象会显示 `[object Object]`）；应把**原始错误**传给 `reportError(e, { prefix })`。本地状态提示（无服务端错误对象，如"文件过大"、轮数上限）才直接用 `showError/showWarning` 字符串。
- **SSE 错误路径**：`run_complete` / `agent_event` 内嵌 error 均走 `reportError`，不要在 sse.js 里自行实现 formatRunError/isQuotaError（已在统一模块）。
- **模型不支持关闭思考**（`error.js` 的 `ERROR_THINKING_UNSUPPORTED`）：provider 同时拒绝 `reasoning_effort:none` 与 `thinking.disabled` 时，admAgent 返回 400，文案以 **`thinking_mode_unsupported`** 开头（前后端契约 token，`internal/llm/client.go` 产出、`client_test.go` 锁定，改文案须保留）。桌面端按该 token 分类（早于 network 匹配——被包裹的 provider 原文含 "Upstream request failed"），提示"本模型不支持关闭思考，请切回思考模式"并**中断本轮**；既不自动恢复默认档，也不静默去掉参数继续跑。
- **假完成/静默停止检测**（`sse.js` `detectFakeCompletion`）：本轮有 edit/write/multiedit/bash/lsp 等副作用工具调用、但工具调用总数 ≤4、且 prompt 含操作动词（部署/修复/重构…）时，`showWarning` 提示"任务可能未完整执行"（服务端重试耗尽后 run_complete 无 error 静默结束的兜底）。
- **任务清单未完成提示**（`sse.js` run_complete 收尾）：`action.kind === "ok"` 且 `run_complete.incomplete_todos > 0` 时弹常驻 `showNotice(..., "warn", true)`「任务清单还有 N 项未完成，本轮已结束；可发送"继续"让模型收尾」。`todos` 面板按会话快照渲染（`renderTodos`），服务端未回写完成态时面板就是 0/N——这类"终稿说做完了、清单还全没勾"的矛盾必须靠该提示暴露，不要在前端按终稿正文自动把清单改成完成。清单是会话累积的，旧清单未清掉时后续每轮都会再次触发，提示节点用 `todosNoticeEl` 复用改写文案（节点被 `clearErrorNotices` 清掉后自动重建），否则每轮会叠一条相同黄条。
- **自动续跑进度判定**（`autocontinue.js` `maybeAutoContinue(data, runStats)`）：本轮有 edit/write/bash 等实质副作用工具**成功落地**（`runStats.sideEffectSuccess > 0`）视为有进展、不计无进展，避免"模型在干活但没标 todos"被误熔断。
- **工具卡状态跟随结果**（`render.js` 的 `toolStatusSuffix`）：`is_error` 的 tool_result 到达后摘要显示「(失败)」并标红，而不是「(已完成)」。旧版只看 `finished`，于是被 `stale_read` 守卫拒绝的编辑卡片写着"已完成"、正文却是红色错误，用户只能自己判断哪一半是真的。
- **保存失败收尾**：`run_complete.persist_error` 是非致命保存标记，仍注销该轮运行。前端显示常驻复制提示，跳过本次数据库刷新；Store 将对应消息标 `_persistError`，`setMessagesKeepPending` 对同一会话/同 ID 优先保留该内存快照，覆盖运行期间已发出的迟到刷新。该标记不发送给模型，不保留其他会话消息，不承诺应用重启后恢复。仅 `persist_degraded` 表示 checkpoint 曾连续失败、最终已保存，显示恢复提示。`runAgentReliabilityRegressions()` 覆盖终态字段兼容、界面收尾、回复保留与迟到刷新合并。

## 运行态交互约定

- **底部 Tab 可在调用期间切换**：Agent 在 `#agent-view-root` 首次挂载后保留实例，离开只 `suspend` 并隐藏 / 禁止焦点进入容器，返回 `resume`；不可按 `agentBusy` 全局阻拦。SSE、运行完成兜底和自动续跑继续接收 / 处理，保留工作区、会话、输入草稿与附件；后台 `renderMessages` 暂停消息 DOM 对齐并停止轮级计时，滚动回调和自动滚底跳过隐藏容器，避免零高度布局覆盖浏览位置。返回补绘最新状态、重算聊天区高度和发送 / 停止按钮，并刷新其它页面修改的配置、模型和工具列表；不得重建 client、重发初始化或重复绑定监听。快速切回原路由也要解除淡出态。

- **同目录多会话并行**（桌面端，`agent_concurrent_sessions` **默认关**，需在 Agent 设置→基础设置里手动开启；并发上限 3）：服务端运行态本就按会话隔离（`activeRequests`/`messageQueue`/`cancelMark`/`sessionMu` 均以 sessionID 为键），并行无需服务端改动，由桌面端状态模型与开关控制。`store.js` 按会话登记运行：`runs`（sessionId→活动运行）、`queued`（sessionId→排队轮次数组，FIFO）；`S.activeRun`/`S.queuedRun`/`S.runStats` 是 `currentConvId` 的**派生视图**（沿用旧语义=「当前打开会话的运行」），`S.isSending`=「本工作区有任一运行在飞」，`S.runs` 供会话列表/状态栏标识（workspace 状态池快照会带上 `runs`，切回工作区即恢复）。`run_complete` 只注销发起它的会话（`store.handleSSEEvent` → `completeRun(wsId, sessionId, runId)`，run_id 不匹配= 迟到的旧事件直接丢弃，避免误清新一轮），非当前会话的完成只刷新列表（`sse.js` 用处理前快照 `ctx.prevRuns` 判定归属）。开关与上限在**附件/PDF 转换之前**判定（否则已转换的 PDF 批次会被静默丢弃）；关闭时其它会话运行期间拒绝新会话发送（旧的"跨会话排队"是客户端假象——服务端早就并发跑了）；同会话内不可折叠的轮次（决策轮/分批发送）仍登记为 `queued`。写冲突护栏：`edit`/`write` 的读后写守卫跨会话天然生效（mtime > 本会话 lastRead 即要求重读），撤销入口在并行运行期间被前端拦下（服务端 undo 是整仓库回滚）。服务端侧防护已落地（admAgent：`SessionAgent.ActiveSessionIDs` + `coordinator.Undo` 并发拒绝、`internal/agent/tools/filelock.go` 按路径写锁、`filetracker.RecordWrite/LastWriteBy` + 写前跨会话提示），详见 `doc/admAgent-parallel-sessions-file-guards.md`；admAgent 改动需重编译推送 sidecar 才在 ADM 生效。

### 新增服务端接口入口（ADMX 0.8.4 / sidecar 包名 0.4.7）

- **Bang shell**：用户输入 `!command` 直调 `POST /agent/sessions/{sid}/shell`，以会话消息显示命令、输出和退出码；若工作区任一会话正在运行，则拒绝执行以避免并行文件写。`!!` 前缀继续作为普通 Agent 提示。
- **排队提示**：同会话消息排队后查询 `/prompts/queued` + `/prompts/list`；服务端 run queue 已实现时才返回实际排队列表，UI 不应把“已发送”误写成“排队”。
- **会话数据 tab**：在侧栏会话页签读取当前会话 filetracker/read-files 与历史快照，并读取工作区用户消息；“记录已读”按钮按快照文件路径调用 `/filetracker/read`。用户消息列表是工作区范围，不是当前会话范围。
- **退出时回收 client**：`DELETE /clients/{client_id}` 只在应用真正退出的 Rust `kill_agent_session` 生命周期调用。Agent 切换到设置 / 云端模型 / 技能页只隐藏，不触发 `unmount`；即使未来真正卸载视图，也不等于应用退出，不得在那里回收 client。
- **MCP/LSP runtime controls**：工具面板按钮调用 MCP refresh/read/get-prompt/docker 与 LSP stop/restart/diagnostics。Managed LSP catalog/doctor/jobs 为 sidecar v0.4.7 扩展路由；安装/修复先取 plan，再明确显示服务版本/来源/许可证并由用户确认后发送 `confirm:true`；卸载和任务取消同样二次确认。不要在面板加载或后台刷新时自动安装、修复、卸载或取消。
- **边界**：`/v1/analytics/events` 不由 ADMX 上报；hooks 是 sidecar 内部 hooks，不存在 `/v1/hooks` 端点；`/v1/models*` 当前由桌面 Rust 模型管理链路处理，不调用 sidecar TUI/CLI 模型路由。
- **左侧栏 = 工作区分组树**（`agent/ws_tree.js`，2026-11 起替代旧的「工作目录下拉 + 平铺会话列表」）：结构为 `工作区 <计数> [＋添加目录]` 头部 + 可折叠工作区行（彩色首字母头像，悬停 `＋`新建会话 / `🗑`清除全部(仅激活) / `✕`移除(非默认)）+ 嵌套缩进的会话行（状态点：运行中绿点脉冲 > 排队黄点 > 当前会话蓝点 > 灰点；每组默认展开前 `PREVIEW_COUNT=8` 条，超出折叠为「还有 N 个」）。关键约定：
  - `renderConversationList()` 已变为**兼容入口**（委托 `ws_tree.renderWorkspaceTree()`），切换工作区/会话增删/SSE 刷新的全部既有调用点不改；树自行从 `S.workdirs`（`fetchWorkdirs` 写入，`validateWorkDirs` 末尾刷新）+ 状态池快照派生，`updateWorkspaceSelector` 降级为 no-op。
  - **数据边界**：从未访问过的工作目录没有会话数据（服务端 workspace 未创建），展开显示「加载会话」入口，点击走 `doSwitchWorkDir`；**会话级操作（重命名/删除）只对激活工作区渲染**——API 路径取 `S.serverInfo.workspace_id`，对非激活池化快照调用会打到错误 workspace。点击嵌套会话/行内 `＋` 先 `ensureSwitched`（带防抖，避免快速连点重复 create_workspace）再执行。
  - `session.js ↔ ws_tree.js ↔ workspace.js` 存在 ESM 循环 import，全部是**运行时才解引用的活跃绑定**（模块顶层无调用），属有意为之；新增顶层调用前先想清楚求值顺序。
  - **目录右键菜单**：右键目录行（或聚焦后按 `Shift+F10` / 菜单键）显示真实目录路径与「打开文件夹」，经 Tauri `open_workdir_folder` 打开对应文件夹；不切换工作区、不创建会话。菜单位置限制在窗口内，Esc、Tab、点击外部、滚动、失焦、窗口缩放及视图卸载均清理菜单和监听；失败走 `reportError`。
  - **树刷新与可读性**：目录/会话行的操作按钮始终占位，仅改变透明度，避免悬停挤压标题；会话有缩进引导线和完整标题提示。按目录、会话标题、当前选择及运行态计算渲染签名，无变化保留 DOM，有变化保留树滚动位置及目录/会话行焦点。Enter/空格支持展开目录与选择会话。
  - **会话工作台布局**：以 `admx-ui-redesign.html` 的视觉设计为基准，使用细边框侧栏、66px 面包屑标题栏、蓝色用户气泡与助手回复卡片。侧栏默认 264px，窗口 ≤1023px 时 232px、≤760px 时 208px，≤560px 为可关闭的覆盖式导航；顶部按钮保留折叠偏好 `admx_agent_sidebar_collapsed_v1`，窄屏支持外点/Esc/选择会话后收起。工具列表位于右上「工具与扩展」，Skill/LSP/MCP/会话页签保留原 ID、数据与事件归属；工具和大纲互斥，关闭后焦点返回。正文、清单与输入区统一到最大 850px；模型/推理/决策/技能与发送分组，压缩、项目记忆、微信保留在「更多」。输入框下常驻本轮性能与上下文用量；快捷键通过输入框的无障碍说明保留。`redesign_styles.js` 的全部主题变量限定于 `.agent-root`，浅色沿用设计稿蓝白配色，深色与 sepia 保持可读，不修改用户全局主题配置；设置、记忆与 MCP 弹窗位于该根内以继承配色。原有任务清单、折叠、撤销和统计继续可用。
  - **Agent 视觉风格**（`redesign_styles.js`）：深色 Agent 使用午夜靛蓝底、蓝紫渐变强调与低饱和环境光；侧栏选中态、用户气泡、助手卡片、运行指标和输入区采用一致的材质层级及轻交互动效。所有 token / 选择器限制于 `.agent-root`，浅色与 sepia 保持独立对比度；不改 DOM、业务交互、移动断点和减少动态效果规则。
  - **右侧插件面板**：Skill/LSP/MCP/会话/浏览器共用 `.agent-body` 中与 `.agent-main` 平级的 `#agent-tools-section`。普通工具 ≥1100px 独立占位，更窄为外点关闭的浮层；浏览器宽屏约占 48%，支持拖动/键盘调宽和最大化，窄屏全高。页签方向键/Home/End 同步焦点与 aria-selected；`activateToolsTab` 派发 `agent-tools-tab-activated`，保留 MCP 保存后的切换。Esc 优先关闭查找/菜单，再关闭面板并返回入口焦点。
  - **真实内嵌浏览器**：`browser.js` 通过 `browser_workspace` 维护标签、导航和原生空视口的位置。网页由 Windows WebView2 渲染并接受鼠标键盘，截图只放在折叠「页面工具」。`browser_automation` 按 workspaceId/tabId 操作相同页面；前端按工作区切换代数、操作令牌及当前标签/地址丢弃迟到结果，页面和控制台文本仅用 textContent。profile 保留在独立工作区目录；关闭面板隐藏页面，关闭最后标签或应用退出释放原生运行资源。完整契约见 [embedded-browser-workspace.md](embedded-browser-workspace.md)。
  - **原生显隐与错误恢复**：ResizeObserver、窗口/滚动和可见性事件合并同步布局，全局 sequence 拒绝迟到布局。切换工具页/工作区、离开 Agent、打开应用模态层或覆盖网页的菜单时隐藏原生视图，防止 Windows 子窗口盖住 DOM。普通元素操作错误保留网页与输入；报错后查询同一工作区状态恢复控件。导航加载状态由原生 NavigationId 事件配对，慢导航不以旧文档就绪冒充完成。

- **助手回复卡片**：`render.js` 在实际助手正文上添加 `.agent-message-header`（助手标识、真实模型标签）与 `.agent-answer-content`；仅工具/思考消息标记 `.agent-activity-message`，继续使用原有可展开详情。新增外观节点不包裹 `[data-pk]`，part 必须仍直属 `.msg`，保证流式正文、工具参数与结果能原位更新，用户展开的 details 不因装饰节点丢失。
- **稳定首屏骨架**：运行中的 assistant 收到 `created` 空消息时立即建立 `.agent-answer-skeleton` 卡片骨架并显示「正在推理/执行工具」，正文或推理/工具 part 到达后替换为真实内容；历史空消息不显示骨架。`scheduleRenderMessages` 仍用 rAF 合并，但同时保留 120ms 定时器兜底，避免 WebView2 后台/遮挡节流 rAF 时出现多秒空白；视图卸载取消待渲染任务。
- **推理过程持续可见**：assistant 只要有 reasoning part 就默认保持展开，即使已经开始输出正文或已经完成；用户手动 toggle 的选择仍优先。骨架显示实时 elapsed，避免长 TTFT 等待看起来像界面卡死。
- **SSE→DOM 首屏观测**：`sse.js` 用有界 `window.__adm_ssePerf` 记录每条 assistant 消息的 SSE 接收、Store 应用和 DOM 首屏时间，输出 `store_ms`、`render_ms`、`sse_to_dom_ms`；最多保留 32 个 pending 和 20 条 history，不记录正文或参数。该指标用于区分模型等待、Store 阻塞和渲染调度延迟。
- **首推理/首正文指标**：性能栏的 TTFT 槽改为「推理→正文」，分别显示 `first_reasoning_ms` 与 `first_text_ms`；旧记录缺少分段字段时回退 `ttft_ms`。`pre_request_ms` 仍在 tooltip 中单独说明，不把前置准备耗时混入模型首输出。
- **复制回复**：卡片底部 `.agent-message-copy` 在点击时先冲刷待发布的 Store 快照，再取当前消息的最新正文，兼容 `parts[].data.text` 和旧格式 `content`；复用 `clipboardWriteText` 的浏览器剪贴板与原生降级。只复制正文，不拼入工具输入/输出；错误走 `reportError`，成功反馈短暂显示「已复制」。
- **发送按钮的图标与状态**：`updateSendButton` 只改独立文字节点和 SVG 图形，不再用 `textContent` 清空整个按钮；排队时仍为「取消排队」，当前运行时仍可发送插入，停止按钮独立显示，按钮无障碍名称随状态同步。
- **工作区会话按目录恢复**（`session.js` + `workspace.js`）：`admx_last_session_by_workdir_v1` 以规范化目录路径记住每个目录上次打开的会话；切换时先恢复 Store 快照并立即切换 Rust 当前 workspace / 微信跟随会话，再异步拉取列表与消息。首次发送才创建会话；空目录在服务端成功返回空列表后保持“选择或创建会话”，不预建空记录。
- **列表和详情响应必须验证归属**：会话列表请求按 workspace token 丢弃旧响应；`selectConversation` 的详情/消息响应和错误分支同时检查 request sequence、active workspace 与 current session。`current-session` POST 串行化，避免 A→B→A 的迟到 IPC 覆盖最新选择。响应格式错误保留缓存并显示重试，不得伪装为“暂无会话”。
- **工作区切换先呈现后初始化**：UI/状态池恢复同步完成；首次 workspace 的 `/agent/init` 用按 workspace 共用的 Promise 去重，权限模式和自动压缩初始化后台完成；Rust `switch_workspace` 用单一 Promise 队列串行化。会话/工具/模型刷新显式绑定 workspace，回调只可更新仍活跃的 workspace。
- **工作区 SSE 生命周期**（Rust `switch_workspace`）：始终保留当前和上一个激活 workspace 的转发流；其余 workspace 只在服务端会话列表明确全部 `is_busy=false`、等待收尾窗口后再次确认空闲时，后台暂停 SSE。网络错误、无效响应、缺少 `is_busy` 或任一会话繁忙均保留连接；异步回收不阻塞工作区切换。切回工作区时复用已登记 client_id 并恢复结束/缺失的转发任务。服务端 `is_busy` 也覆盖手动摘要任务。
- **会话树状态**：成功空数组才显示“暂无会话”；请求中显示“加载中…”，失败显示“加载失败，点击重试”。旧缓存为空不代表当前刷新已返回空列表。
- **工具栏显隐必须随工作区切换重算**（`workspace.js` `switchToWorkspace` 末尾调 `updateSendButton()`）：后台 workspace 的 `run_complete` 只更新状态池、不走 UI 副作用（`sse.js` 按 active workspace 过滤），而「停止」按钮的显隐只由 `updateSendButton()` 维护。切换时不重算会沿用上一个工作区的按钮状态——任务早已结束「停止」仍常驻（点它 `cancelCurrentRun` 因 `activeRun` 为空直接返回，无副作用但误导），或切进正在运行的工作区却看不到停止按钮。
- **标题栏（`.chat-header` 的 `#agent-conv-title`）也必须随工作区切换重算**：`store.setActive` 只把目标 workspace 的 `currentConv` 恢复到状态池、不碰 DOM，切回已访问过的工作目录时标题栏会残留上一个工作区的会话名，与下方消息区（`renderMessages` 已按恢复的会话重绘）自相矛盾。`switchToWorkspace` 的非首次进入分支用 `syncConvTitle()` 按恢复后的 `currentConvId` 重写标题（会话列表里同 id 的项优先，服务器标题更新后以列表为准），并在 `loadConversations()` 之后再同步一次。**不能无条件写占位文案**：`currentConvId` 为空时 `loadConversations` 会自动选中/新建会话并自行写标题，抢先写「选择或创建一个会话」会把「新会话」冲掉——所以 `syncConvTitle` 在 `currentConvId` 为空时直接返回、不动 DOM。
- **底部状态栏统计**：工具调用 / 交互轮次仍按已加载的完整消息集合统计，口径不变；Store 现在在全量消息替换/恢复时重算，在新增、更新、删除单条消息时调整计数，`renderMessages` 只读取缓存计数并更新 DOM，避免流式期间每帧扫描整段历史。
- **每轮底部统计**（`render.js` + `round_metrics.js`）：每条 user 消息对应的 `.msg-round` 底部固定有 `.msg-round-stats`，折叠后仍显示。第一行记录 TTFT、生成速度、Token、缓存命中率，第二行保留发起、结束（记录）、耗时、工具调用和模型交互；无 user 的前导轮不显示。各项有口径提示，窄空间自动换行。
  - **时间口径**：发起时间来自本轮 user `created_at`；结束（记录）取本轮最后一条已保存回复的 `created_at` / `updated_at` 最大值，不冒充服务端精确运行结束时间。运行/排队期间显示状态及含等待的实时耗时。TTFT 取本轮首次主模型请求开始到首个正文、思考或工具参数增量；只有协议 ID、role、finish 的块不算首字，不含客户端排队和工具执行。收到首段后即可显示，旧历史缺少记录时为 `—`。
  - **实际用量与速度**：读取 assistant `parts[].data.model_metrics`；流式阶段在首个 part 上，结束后仅保存在 finish 上。实际 Token = 本轮各次主模型调用的输入+输出总量，含反复发送的上下文，不含标题等辅助请求；部分调用尚无用量时标「Token（已返回）」且提示 X/N 次。生成速度 = 实际总输出 Token / 各次请求首增量至流结束的总时长，缓存率 = 总缓存输入 Token / 总输入 Token，按总量加权，不平均各次速度或百分比；任一调用缺相应数据时为 `—`，明确返回零缓存时为 `0%`。没有实际用量的旧记录继续按正文/推理/工具文本显示 `~` 和「文本估算」，不代表计费用量。临时/本地错误消息不计入；工具调用只数 `tool_call`，模型交互沿用 assistant 消息数。
  - **固定性能底栏**：输入框下方的 `#agent-performance-metrics` 位于消息滚动区外，常显当前会话最新一轮的 TTFT、生成速度、Token 和缓存命中率；消息滚动和轮次折叠不改变其位置。与轮级记录共用 `updateMetricDisplay`，流式、收尾、历史重新载入、会话/工作区切换均随 `renderMessages` 同步；新一轮不沿用上一轮值，空会话四项均显示 `—`，旧历史 Token 继续带 `~`，悬停与无障碍名称说明实际/估算/部分用量的口径。窄窗口允许整项换行，上下文用量仍在同一底栏。
- **增量更新**：轮级 Token 等指标继续按不可变消息对象用 WeakMap 缓存；会话级工具调用 / assistant 轮次计数改由 `store.js` 按消息变更增量维护，全量消息刷新时重算。每秒仅更新末轮统计节点，不重绘正文、不自动滚底，拖拽选区期间暂停 DOM 写入；运行结束、空消息、切会话或 `resetSelectGuard`（视图卸载）时停止计时器。
- **历史轮按需渲染**：折叠历史轮保留标题与轮级统计，卸载其中的消息 DOM（运行中的“正在工作”指示器保留）；标题点击或右侧大纲跳转时才用最新轮数据构建消息节点，右键折叠同样回收节点。该优化减少长会话常驻 DOM，但 `/messages` 仍按现有接口加载完整历史，不代表服务端分页已实现。
- **历史轮缓存失效**：`render.js` 按轮保留上次消息对象列表；历史指标在所有消息身份均未变化且非运行时跳过 DOM 工作，末轮仍映射到固定栏。展开正文另外校验工作区、会话、决策模式与供应商列表引用，避免切换和等长内容替换漏刷。展开/折叠和撤销状态不因统计缓存跳过；撤销每次渲染仍检查本会话/其它会话运行中与 undoInFlight。`runAgentPerformanceRegressions()` 检查历史 DOM 不重复写入、历史消息替换和并行运行撤销状态。
- **撤销入口挂在每个对话容器上**（`src/views/agent/undo.js` + `render.js` 的 `buildRoundNode`）：标题栏的那个「撤销上一轮对话」按钮已删除，改为每轮 `.msg-round-header` 右侧一个 `↶`（`.msg-round-undo`）——点它撤销**这一轮及其之后的所有轮次**（跨轮撤销）。服务端 `POST .../undo` 支持可选 `anchor`（该轮起始 user 消息 ID），桌面端**一次调用**带 anchor 完成跨轮回滚；不带 anchor 退回「只回滚最后一轮」（TUI `ctrl+b`）。成功后 `selectConversation` 重拉会话。特殊状态与文案约束：
  - **运行中置灰（不设 `disabled`）**：`S.activeRun`/`S.queuedRun`（本会话在跑或排队）与「同工作区其它会话在跑」都让按钮加 `.msg-round-undo-blocked` 置灰（服务端 undo 是整仓库回滚，会连带回滚别人的改动/提交）；置灰只是视觉提示，点击由 `undoToRound` 重新判定 `undoBlockReason()` 并 `showWarning` 给出原因。**不要改回 `btn.disabled`**：禁用态 `<button>` 收不到指针事件，`title` 不弹、点击也不触发，用户只会看到一个没有解释的死按钮；而且按钮状态只在消息渲染（`applyRoundState`）时重算，运行态在别处变化（如同工作区其它会话结束）时不重渲染，禁用态会一直留着，把入口锁死。**手动取消（停止）后按钮才恢复可用**——这是"发错提示词"的标准修复路径：停止 → 点该轮 `↶`。
  - **跨轮撤销的精度边界**：文件回退依赖服务端保留的**每轮快照**（`options.undo_checkpoints`，默认 10，上限 100；`internal/undo` 的 `DefaultMaxCheckpoints`），快照按整树还原，所以超出保留窗口的更早轮次只能回滚对话记录、文件改动可能残留；确认文案里明确写出这条，不要让用户以为文件一定回退了。多段告警用 `\n\n` 分段（`.permission-body` 已设 `white-space: pre-line`，否则挤成一段）。
  - **非 git 工作目录**：`undo` 的 git 快照只是"回退文件"的手段，没有它服务端会退化为"只删消息"（`coordinator.undoRecord` 合成无 snapshot 的 record，只跑 `cleanupAfterUndo`）。前端用 Rust 命令 `check_git_repo`（`git rev-parse --is-inside-work-tree`，按工作目录缓存）区分「没装 git」与「装了但不是仓库」，在确认弹窗里如实追加提示；两种情况都仍然允许撤销，不因此禁用入口。
  - **禁止**在这里再退回"只回滚最后一轮、前端循环调用"的实现（一次跨轮回滚变成 N 次整树还原，中途失败会停在两轮之间的混合态）；也**禁止**在撤销进行中并发触发第二次（`undoInFlight` 期间全部按钮置灰，点击直接被 `undoBlockReason()` 拦下）。
- **右侧「对话记录」大纲是轮级索引**（`session.js` 的 `renderMessageOutline` + `render.js` 的 `roundOutlineEntries`）：面板每项 = 一个对话容器（`.msg-round`，一条 user 消息为一轮），显示 `#序号 · 时间 · 轮标题`，**不再逐条列 agent 消息**——一轮里几十条工具/思考消息会把面板淹掉，而用户要跳转的粒度是"第几轮在聊什么"。标题复用轮标题条同一份文本（`roundTitleText`：首条 user 消息正文，剔除 `<system_info>` 与决策控制块，无文字时显示"（无文字内容）"），因此面板与容器标题永不打架。点击 → `scrollToRound` 按 `data-roundkey` 定位轮容器、**先展开**（折叠的轮不展开就只看得到标题条）、轮内滚回开头，再给轮容器自身加 `.flash-highlight` 闪烁（`.msg-round.flash-highlight`；消息级 `.msg.flash-highlight` 已随逐条大纲一起移除）。无 user 消息的前导轮（只有本地错误气泡）不进面板；FAB 角标数字 = 轮数，与面板项数一致。
- **前端自动续跑**（`src/views/agent/autocontinue.js`）：本轮正常结束但 todos 未完成时自动发“继续”开新轮（每轮重置服务端 nudge 预算）；上限 10 轮、连续 2 轮无进展自动停；仅续跑本客户端发起的任务；出错、取消、切走会话均不触发；开关存 localStorage（`agent_auto_continue`，默认开）。
- **拖拽选择保护 / 主线程停顿看门狗**（桌面端）：在消息区按住左键拖拽选择文字期间，`render.js` 的 `beginSelectGuard` 暂停流式 DOM 写入与自动滚底（`renderMessages` 只置待渲染标记、`scrollChatToBottom` 直接返回），抬键（window 捕获 mouseup）/失焦/10s 超时后补渲染一次；消息区 `dragstart` 拦截“从已有文字选区发起的原生拖拽”（图片除外）。原因：WebView2/Chromium 在拖拽选择期间变更 DOM + 程序化 scrollTop 有触发输入卡死的已知回归（crbug 559347435 / 559795247 / 41327805）。`agent.js` 的看门狗每秒采样定时器漂移，>2s 记 `PERF` 调试日志：界面无响应但无停顿记录 = WebView2 输入卡死（上游问题，需更新运行时），有记录 = 前端长任务阻塞。

## Markdown 显示与流式更新

- `utils.js` 先按块识别围栏代码（包括尚未闭合的流式代码）、标题、段落、有序/无序嵌套列表、引用、分隔线与表格，再做行内代码/强调/链接转换。代码内容保留缩进与换行，HTML 按文本转义，只有 http(s) 链接可点击；避免代码中的星号、链接或表格标记被二次渲染。
- 块内容使用 `.agent-markdown`，以正常空白排版；代码块单独 `white-space: pre` 并横向滚动，避免气泡的 `pre-wrap` 把 HTML 块间空白放大。缓存与 rAF/80ms 合并保留；Markdown 尾随写入改变高度后，自动跟随模式再次滚底，用户手动滚动、选区保护和隐藏页不受干扰。
- **发布与渲染必须有序**：`renderMessages` 读取 `S.messages` 前调用 `store.flushMessageSnapshots()`，避免 `created` 先排渲染帧、`updated` 后排快照帧时读到旧消息且永不补绘。消息签名同时包含 WeakMap 对象版本；SSE/HTTP 以新对象替换消息后，即使正文、推理或工具参数长度相同也必须更新，不能只按长度跳过。
- **SSE 监听先于连接**：先注册 `agent-sse-event` / `agent-sse-error`，再等待宿主订阅握手；缺少 `workspace_id` 的事件拒绝写 Store。宿主转发契约为 `{workspace_id, data: {type, payload}}`，工作区不能从当前选择猜测，后台消息只更新所属状态池。
- **浏览器回归**：运行 `node scripts/agent-ui-regression.mjs`，打开输出的本地地址，在控制台执行 `await runAgentRedesignRegressions()`（包含原 `runAgentRegressions()`）；夹具使用真实业务模板、Store、SSE 与渲染模块和合成消息，覆盖同帧末次增量、等长替换、Markdown 尾段、选择保护、后台工作区隔离、侧栏/工具/更多操作，以及卡片 part 直属关系、复制最新正文/旧格式正文和工具详情节点复用。新增稳定骨架、rAF 后台兜底与 `window.__adm_ssePerf` 首屏时序检查。`showDesignPreview('light')` / `showDesignPreview('vscode')` 用于查看完整主题样例。不调用真实配置或模型，剪贴板检查使用模拟写入；该检查补充 Vue `pnpm typecheck`，后者不覆盖静态 ESM 的运行行为。
- **统计回归**：`node --test scripts/round-metrics.test.mjs` 覆盖完整/部分/缺失用量、真实零、加权速度与命中率、流式 TTFT、重载保持及旧历史估算；浏览器夹具补充记录行、折叠、历史消息重新加载、固定底栏的滚动位置、最新轮次映射和切会话清空检查。
- **面板回归与性能测量**：夹具执行 `runAgentPluginRegressions()`，模拟 browser_workspace 状态事件与布局，覆盖多标签/历史/快捷键/显隐遮挡、迟到工作区与标签响应和工具错误恢复；mock 不替代 `desktop-go/browser_workspace_windows_test.go` 的真实 WebView2 集成与确切生产 EXE 的鼠标键盘操作。`runAgentRenderBenchmark()` 继续测量真实模板首次创建及 21 次末条更新。测试使用有界条件等待；包含点击的等待条件须先检查请求是否已发出，不能在等待 helper 二次求值时重复操作或把运行态误判为失败。
