# 前端架构与 IPC（桌面端）

> 范围：`src/` 的 SPA 结构（视图模块 / 样式隔离 / 类型检查）、Tauri IPC 约定，以及多 workspace 并发与 Agent server 模式的跨端分工。

## 当前迁移阶段（Go/Wails/Vue）

- 新桌面壳位于 `desktop-go/`，使用 Wails v2.17.1 + Go 1.26.4。打包时由 `cmd/build/` 把 `src/`（业务前端，无构建静态 ESM）复制到 `frontend/dist/` 并注入 `tauri-shim.js`，由 Go `embed` 内嵌；`tauri-shim.js` 把 `invoke`/`listen` 适配到 `main.App.TauriInvoke` 与 Wails 事件。
- `desktop-go/frontend/` 的 Vue 3 验证页保留但不再进入打包链路；打包使用 `src/` 完整业务界面。本文后续 Tauri IPC/视图说明记录该业务基线的契约，Go 命令层逐项迁移，未迁移命令在界面返回显式错误。
- Agent server 仍是独立本地子进程，经 named pipe / Unix socket 提供 HTTP/SSE；新 Go 宿主仅管理自己启动的进程，共享实例只复用。迁移过程不得把 Agent server 合并进 GUI 进程。
- macOS/Linux 宿主 app data 使用用户应用数据目录，Windows 宿主使用 `%LOCALAPPDATA%\\ADMX`；Agent 配置目录仍为 Windows `%LOCALAPPDATA%\\admAgent`、其它平台 `~/.config/admAgent`。模型/资源 base dir 在 Windows 使用用户 home，在 macOS/Linux 与 app data 目录一致（沿用旧 Tauri `get_base_dir()` 语义）。
- Agent 插件面板由 `agent/plugin_panel.js` 统一分发 Skill/LSP/MCP/会话/浏览器页签。Windows 浏览器使用 `browser_workspace` 创建独立 WebView2 原生子视图，支持真实网页交互、多标签、导航、查找、缩放和本地文件预览；宽屏可调宽/最大化，窄屏全高浮层。`browser_automation` 操作同一标签，不再启动 headless 副本。网页没有 Wails/Tauri 桥，profile 按工作区隔离；原生显隐与 DOM 弹窗/工作区切换同步。契约与验证见 [embedded-browser-workspace.md](embedded-browser-workspace.md)；尚未注册为 Agent server 模型工具，非 Windows 平台显式返回不支持。

## 旧版 Tauri 前端与 IPC 基线
---

## 架构

- **Tauri 2.11.5** + Rust 后端 + **原生 HTML/CSS/JS**（无框架、无打包工具）。
  所有前端源码在 `src/` 目录下，作为 `frontendDist` 原样提供。
- **单窗口 SPA（单页应用）** + hash 路由：
  - `index.html`（外壳）含 `#view-root` 容器、底部硬件栏与导航。
  - 5 个视图（`model_list` / `settings` / `agent` / `cloud_models` / `skills`）各自为独立 **ES 模块**（`src/views/*.js`），默认导出 `{ template, mount(root, params), unmount() }`。模型运行后「查看模型」直接用系统浏览器打开 WebUI（`window.openUrl`），不再有 chat 视图。
  - **云端模型管理**是独立视图 `src/views/cloud_models.js`，路由 `#/cloud`（底部导航「云端模型」，位于 Agent 右侧）：列出/增删改 admAgent.json 的 `providers`，并把变更热同步进运行中的 admAgent 服务端（`/config/set`、`/config/remove`、`/config/model`）。它不依赖 Agent 视图的 store，只依赖 Rust 命令与 `agent_http_request`；原 Agent 设置弹窗里的「云端模型管理」分组已移除。Agent 模型下拉底部的「+ 添加云端模型」入口改为跳转 `#/cloud?add=1`（自动打开添加弹窗）。列表读取失败时渲染错误态 + 「重试」，不得用空列表冒充「暂无云端模型」——否则用户会重复添加，同名 slug 在 Rust 侧直接覆盖已有 provider。添加/修改弹窗**只能点标题栏「✕」关闭**：遮罩层不绑定点击关闭，避免填表时误点半透明背景丢掉已输入内容。Agent 顶栏模型下拉的云端列表与该页**同源**（都取 admAgent.json `providers`，不再用服务端 `/providers` 快照展开），约定详见 [agent-settings.md](agent-settings.md)。
  - **ADMX 分支：`/list` 路由已移除**（底栏为 设置 / Agent / 云端模型 / 技能管理 四菜单，默认路由 `#/agent`，设置页返回按钮删除；`/cloud` 为上游 0.8.3 新增页，随合并纳入），`model_list.js` 保留但不再被路由引用，详见 [admx-fork-rebrand.md](admx-fork-rebrand.md)。
  - `agent` 视图已拆分：`src/views/agent.js` 为入口（init/bindEvents/生命周期），具体逻辑在 `src/views/agent/` 子模块（store/template/api/utils/ui/render/session/attach/send/sse/permission/tools/model/workspace/settings_dialog/reasoning/memory/undo）；跨模块共享状态由 `store.js` 统一管理（`store` 为写入入口，`S` 为只读视图，workspace 字段禁止直接写 `S`）。
  - `index.html` 通过动态 `import()` 异步加载视图模块，`#view-root` 内分为常驻的 `#agent-view-root` 与其它页面复用的 `#page-view-root`。Agent 首次 `mount` 后，底部导航与 hash 历史导航只调用 `suspend` / `resume` 并切换容器的 `hidden` / `inert`，不受 `agentBusy` 拦截；SSE、运行完成兜底与自动续跑继续工作，保留会话、草稿和附件。其它页面仍按 `mount` / `unmount` 生命周期切换。同路由去重与快速切回会清除过渡态，避免页面残留透明或不可点击。
- CSS/JS **内联**在每个视图模块的 `template` 字符串或模块函数内，保持零运行时依赖。
- **样式隔离约定**：全局 reset（`* {}`）与 `body` 样式只由 `index.html` 壳层提供，视图内不得重复定义；视图选择器带视图前缀（`agent-*` / `settings-*` 等）；视图内元素 id 不得与壳层 id（`app` / `view-root` 等）重复。
- **类型检查**：`jsconfig.json` 开启 `checkJs`，全局类型声明在 `src/types.d.ts`；历史视图暂以 `// @ts-nocheck` 豁免，新代码不得新增此标记（用 JSDoc 注解）。未配置 linter、formatter 或测试框架。

## IPC 注意事项（重要）

- SPA 运行在 Tauri 主窗口内，**直接**调用 `window.__TAURI__.core.invoke` / `.event.listen`，无需 `postMessage` 代理。
- `index.html` 初始化时把 `window.__adm_invoke` / `window.__adm_listen` 暴露给所有视图模块；视图模块通过这两个全局引用调用 IPC。
- **共享状态** `window.__adm_state`（systemInfo / runningModelId / modelList 等）跨视图共享，切换不丢。
- 视图 `mount` 时 `listen()` 保存 unlisten 句柄，真正 `unmount` 时统一调用以防事件重复绑定（泄漏）。Agent 切到其它底部页面只隐藏并保留实例，不重复初始化或注册监听；返回时补绘消息、更新布局和发送按钮，再读取设置 / 云端模型 / 工具列表以反映其它页面的修改。
- **Agent 页面**（`src/views/agent.js`）为独立 ESM 视图，由路由 `#/agent` 加载，不再使用 iframe / PTY 终端。
- Agent 工作区目录右键菜单由 `ws_tree.js` 按需挂载到 `.agent-root`，通过注册的 `open_workdir_folder` 命令打开系统文件管理器；视图 `unmount` 调用 `closeWorkspaceMenu()` 回收菜单与临时全局监听。消息 Markdown 样式使用 `.agent-root .agent-markdown` 隔离，不影响壳层与其它视图。
- Agent 工作台由 `agent/layout.js` 管理侧栏折叠、工具面板和输入区更多操作；不改工作区/会话/API 归属。Go/Wails SSE 转发统一为 `{workspace_id, data: <服务端事件>}`，前端先注册监听再连接，宿主收到 HTTP 200 后才确认订阅就绪。自然 EOF 通知重连，主动取消不报错；重连后按既有流程重新拉取会话与消息。
- Agent 设计稿样式集中在 `agent/redesign_styles.js`，导出 CSS 字符串由模板嵌入，仍为零外部资源的静态 ESM。所有外观限定 `.agent-root`，通过已有 `html[data-theme]` 适配浅色/深色，不覆盖全局主题配置。助手卡片只增加独立标题和动作节点，正文/工具的 `[data-pk]` 保持直属消息节点，以兼容现有增量对齐和详情展开状态。
- 子页面 → 父窗口导航：使用 `location.hash = "#/agent"` 等 hash 路由。

## Agent server 与多 workspace 并发

- **Agent server 模式**：admAgent 以子进程 `server` 命令启动（不传 `--host`，服务端绑定平台默认本地传输：macOS/Linux 为 Unix socket、Windows 为 named pipe，不占 TCP 端口）。多客户端共享：先探测默认传输地址是否已有 server 在跑，有则直接复用不 spawn。就绪检测通过轮询 `GET /v1/health`（15 秒超时），stdout/stderr 仅做日志转发。HTTP API 通过 `agent_http_request` 代理（hyper 直连 socket/pipe），SSE 事件通过 Tauri event `agent-sse-event` 转发给前端。
- **模型列表页类型 TAB**：`src/views/model_list.js` 的 `MODEL_TABS` 是唯一归类入口，按远端 `model_list.json` 的 `model_type` 分桶（`text` / `vision` / `image` / `tts` / `asr`），TAB 按钮的 `data-tab` 与 `MODEL_TABS[].key`、`state.currentTypeFilter` 三者必须一致。`types` 数组里同时写新旧类型名以兼容历史数据；**未匹配到的 `model_type` 一律归入第一个 TAB（`text`）**，所以远端新增类型时不会导致模型在首页「凭空消失」，但要在 `MODEL_TABS` 与 `src/i18n.js` 的 TAB 文案里补上，才能单独成页。当前远端只有 `文本生成` / `视觉多模态理解` / `图片生成模型` / `文本生成语音模型` 四类：其中 `model_images` 有值的模型（图片生成、文本生成语音）走 docker 链路（见 [docker-image-models.md](docker-image-models.md)），`asr`（语音识别）TAB 先占位。
- **模型列表首屏走缓存**：`model_list.js` 的 `init()` 先 `get_cached_model_list`（纯磁盘读取，不联网）把上次的远程列表画出来，再等 `fetch_model_list` 的联网校验结果覆盖 `S().modelList`。`S().modelList` 只在成功时被覆盖，失败不清空——断网时页面仍显示缓存内容，不出现空列表。缓存内容的落盘与「远程有没有变」（响应原文哈希比对）都在 Rust 侧（见 [rust-backend.md](rust-backend.md)），前端不做 TTL、不做比对。
- **多 workspace 并发架构**：单 admAgent server 进程支持多个 workspace 同时干活。每个 workspace 有独立的 `AgentCoordinator`/SQLite DB/SSE 转发任务。Rust 后端 `AppState.agent_sessions: HashMap<String, AgentServerSession>` 按 workspace_id 索引各会话，`agent_child` 全局共享子进程，`active_workspace_id` 跟踪当前 tab。前端 `S.workspaces[wsId]` 状态池存各 workspace 的会话/消息/运行状态，切换 tab 时保存当前+恢复目标，不中断旧 workspace 的 agent run。SSE 事件携带 `workspace_id`，前端只处理当前激活 tab 的事件。微信 Bot 跟随当前激活 tab 路由消息。
- Agent 高速消息路径：`message.updated` 先更新 workspace 内部状态，再按帧发布冻结快照；切换 workspace 和渲染读取消息前会冲刷待发布快照，防止两个帧回调顺序造成末次更新漏绘。节点复用包含消息对象版本，等长内容替换也更新。状态栏统计增量维护，历史轮消息 DOM 在展开时创建。服务端 `/messages` 仍返回完整历史。独立浏览器回归夹具为 `scripts/agent-ui-regression.mjs`，验证静态 ESM 运行行为，Vue 类型检查继续保留。
- 未变化历史轮的统计 DOM 与已展开正文按消息对象身份复用；工作区/会话、决策模式和供应商列表变化使正文缓存失效。运行中末轮继续计时，每轮撤销按钮仍核对当前运行态。实际基准入口 `runAgentRenderBenchmark()` 与缓存回归 `runAgentPerformanceRegressions()` 位于业务夹具。
