# Go 桌面端与 Vue 3 迁移方案

## 目标与决策

目标是以 Go 桌面宿主替换 Tauri/Rust 桌面宿主，前端迁移为 Vue 3；ADMX Agent server 仍作为由桌面宿主管理的本地子进程。开发、测试、构建与打包由 Go 工具链/入口统一编排，Vue 仍由 Node/pnpm/Vite 编译。不是把 Agent server 与 GUI 放进同一进程，也不是复活冻结的 `desktop/` 原生旧应用。

当前选择 **Wails v2.17.1 + Go 1.26.4**：根构建模块和 `desktop-go/` 均声明 `go 1.26.0`、`toolchain go1.26.4`；Wails 提供 Go ↔ 系统 WebView 绑定，Vue 产物嵌入 Go 宿主。实际平台打包依赖仍需各平台验证；Wails Linux 构建使用 WebKitGTK/GTK 开发包，Windows NSIS 需要 `makensis`。Go 1.27 与当前 Wails 源码扫描曾出现 `package "bufio" without types`，因此工具链固定在已验证可用的 Go 1.26.4。

## 当前事实与迁移影响

- 业务前端仍是 `src/` 的原生 JavaScript（无构建静态 ESM）；打包时由 Go 宿主直接嵌入，`src-tauri/` 的 Rust 实现是命令语义基线。
- `desktop-go/` 已建立 Wails 宿主、Tauri `invoke`/`listen` 兼容层与 Go 命令层（`main.App.TauriInvoke`）；Vue 3 验证页保留但不再打包。
- `cmd/build/` 统一驱动业务前端嵌入（`src/` + `tauri-shim.js`）、Agent server 编译、Wails bindings、桌面 build/dev/NSIS。Go 驱动不等于纯 Go 前端编译：Vue 验证页的类型检查仍需要 Node/pnpm，但不参与打包。
- `server/` 是独立 Go Agent server；由桌面宿主管理启动/停止、数据目录、日志、健康检查和退出清理。不得使用冻结的 `desktop/internal/server` 作为本版服务端。
- Agent server 通过 Windows named pipe / macOS、Linux Unix socket 提供 HTTP/SSE；宿主只停止自己启动的子进程，发现共享实例时只复用，不接管或关闭。
- 既有 Tauri Windows 的应用数据与资源曾可能位于可执行文件/资源目录；新 Go 宿主把运行时数据改到 `%LOCALAPPDATA%\\ADMX`，目前没有实现旧目录自动迁移。macOS/Linux 使用用户应用数据目录，模型/资源 base dir 与 app data 一致；Windows base dir 保持用户 home。覆盖升级前仍需单独设计并验证数据迁移与回滚。

## 当前架构与目录

1. `desktop-go/frontend/dist/`：打包时由构建器从 `src/` 复制业务前端并注入 `tauri-shim.js`，由 Go `embed` 嵌入；`public/tauri-shim.js` 是兼容层源文件，`public/admxAgent.bin` 是 sidecar 占位。`desktop-go/frontend/` 的 Vue 3 验证页保留但不再进入打包，构建前已有的 `dist/` 会在成功或失败后完整恢复。
2. `desktop-go/`：Wails WebView Go 宿主，当前实现绑定、单实例、Agent 子进程生命周期、健康检查、日志目录与平台传输探测。
3. `cmd/build/`：Go 构建编排入口；Vue SFC/TS 依然由 Node/pnpm 构建，Go 统一管理构建步骤和打包。
4. `server/`：继续以独立命令和 HTTP/SSE/pipe 契约运行；绝不与 GUI 合并为单进程。

## 分阶段实施与门槛

### 阶段 0：冻结契约清单与框架垂直切片（部分完成）

- 已验证 Windows x64 Wails 主程序构建、Go↔Vue 绑定、前端事件、Agent server 启停/健康检查和仅清理本实例拥有的子进程。
- 尚未完整验收托盘、文件对话框、剪贴板、三平台覆盖安装与数据升级；NSIS 安装器需在具有 `makensis` 的环境中验证实际生成与安装。

### 阶段 1：Go 桌面宿主与 IPC 兼容层（已完成，业务界面已接入）

- 已有独立 Wails 宿主与 Tauri `invoke`/`listen` 兼容层（`tauri-shim.js` + `main.App.TauriInvoke`），业务前端直接使用 `src/`。
- 未迁移命令统一返回显式错误（`notMigrated`），不会静默失败或白屏。
- 已实测：业务界面启动后完成 `load_settings`、系统信息、工作区/会话/消息、`agent_http_request` 与 SSE 订阅；复用共享 Agent 实例时可读到既有会话。

### 阶段 2：功能域迁移（部分完成）

已迁移：设置/系统信息、文件与剪贴板/附件、Agent 控制与 HTTP/SSE、工作区与工作目录、会话与消息、项目记忆、技能/MCP 列表、打开链接与目录。未迁移：模型下载与生命周期、Docker 模型、iLink、应用自更新、LSP 一键修复、技能商店安装；这些命令返回显式未迁移错误。每个功能域的验收仍需真实调用、单测或手工记录，并保持既有配置与数据目录兼容。

新增垂直切片：右侧插件面板统一既有工具与会话页签；Windows 浏览器由 `browser_workspace` 控制独立 WebView2 原生子视图，支持多标签、直接鼠标键盘交互、导航/查找/缩放、本地文件、开发者工具及系统外开。`browser_automation` 在同一标签上读取、截图、点击、填表与采集控制台，不再使用截图面板承载主页面。工作区 profile、容量、STA 生命周期及 DOM 遮挡显隐由宿主/前端协作处理。非 Windows 尚无原生实现；浏览器命令尚未注册为 Agent server 模型工具，也不代表第三方扩展安装或完整 Playwright API。契约与验证见 [embedded-browser-workspace.md](embedded-browser-workspace.md)，调研和长会话性能证据见 [agent-browser-and-render-research.md](agent-browser-and-render-research.md)。

### 阶段 3：Vue 3 页面迁移（骨架已建，业务页未开始）

逐页迁移 Agent、模型列表、云模型、Skills、设置等视图，继续复用宿主 API adapter。优先保持行为和无障碍交互，不在迁移中顺带改变业务流程。

### 阶段 4：构建、打包与移除 Tauri（仅新构建切片开始）

- Go 入口已能编排 pnpm、Agent server 交叉编译、Wails bindings 与桌面构建；CI 迁移到 Go/Wails 构建矩阵。
- Windows NSIS、macOS `.app` 与 Linux 可执行文件的 CI 产物配置已建立；仍需 CI 实跑及安装/启动/覆盖升级验收。Wails v2.17.1 这条链路不生成 deb/AppImage，不对此承诺。
- 只有完成业务 UI、系统能力、数据升级、安装覆盖、托盘/剪贴板/模型和 Agent 生命周期验收后，才可移除 Cargo/Tauri 工作流或源码。本阶段没有删除 `src-tauri/`、没有声称完整应用已替换。

## 关键风险与约束

- **功能量大**：Rust 后端命令数量多，涉及 Windows Job Object/剪贴板、macOS 激活策略、Linux Wayland 剪贴板与托盘等平台差异；需按功能域渐进迁移。
- **框架能力不是等价替换**：Go WebView 框架不保证现有插件行为、更新器、文件对话框或打包链路可以一一替代，必须逐平台垂直切片验证。
- **Vue 不等于纯 Go 前端编译**：Vue SFC 由 Node 生态工具链编译；Go 可统一编排和嵌入产物，不能替代 Vite/TypeScript 编译器。
- **服务端源码边界**：可交付 Go 源码在 `server/`，不存在上游 `admAgent/` 源码；构建必须使用本仓库源码，不依赖旧归档二进制。
- **旧目录保护**：不改动/复活 `desktop/` 冻结链路，不覆盖本地 `adm-binaries/` 归档。
