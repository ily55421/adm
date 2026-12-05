# ADM — Agent 指南

本文件只做**索引**：命令速查 + 代码/文档地图 + 少量硬规则。约定、踩坑记录与设计决策都在 `doc/` 下，动手前按下面的索引打开对应文档。

## 开发命令（始终使用 `pnpm`，不要用 `npm`/`yarn`）

- `pnpm desktop:dev` — Wails WebView 热重载开发模式
- `pnpm desktop:build` — 默认平台构建；`pnpm desktop:build:windows` 生成 NSIS 安装器
- `pnpm desktop:build:macos` / `pnpm desktop:build:linux` — 分别生成 macOS `.app` / Linux 可执行文件
- `pnpm typecheck` — Vue 前端类型检查；改完前端必跑
- ⛔ **不要使用冻结原生 GUI 链路**：`desktop/`（ADMX/viva）已弃用冻结，禁止跑 `cd desktop; go build ./...`、viva `dev` / `package`、`go build -tags vivahead`；也不要将新桌面构建切回 Tauri/Rust。

### ADMX Agent server（Go，`server/` 目录）
- `go test ./... -count=1` — 服务端全量单测；先 `Push-Location .\server`，结束后 `Pop-Location`
- `pnpm agent:build` — 从 `server/` 源码编译当前平台 Agent server
- `pnpm desktop:build:windows` — Windows x64 Wails + NSIS；构建器会校验安装器实际生成，要求 NSIS `makensis`
- 根构建模块与 `desktop-go/` 声明 Go 1.26.0/toolchain 1.26.4；Go/Wails 构建固定使用 Go 1.26.4。Vue 仍由 Node/pnpm/Vite 编译并嵌入。
- 服务端日志写入 `ADMAGENT_GLOBAL_DATA` 指定的 ADMX 数据目录；不得读取或写入真实用户配置来做测试。

## 硬规则（违反会返工）

1. **先确认改动目标**：新桌面宿主 = `desktop-go/` + `cmd/build/`；现有业务 UI 基线 = `src/` + `src-tauri/`；Agent server = `server/`。
2. **`desktop/` 与上游官方源码目录只读**：`desktop/` 原生 GUI 已弃用冻结，不构建、不修复；上游 `admAgent/` 源码不存在于本仓库。
3. **改完 Go 代码先测试再编译 sidecar**：服务端改动需在 `server/` 运行 `go test ./... -count=1`；桌面宿主运行 `cd desktop-go; go test ./...`；桌面构建从 `server/` 重编源码 Agent sidecar，禁止推送 `adm-binaries` 二进制。
4. Vue 前端改动运行 `pnpm typecheck`；仓库没有独立 linter/formatter，不要新增。
5. **代码改动必须同步更新对应文档**：映射表见 [`doc/conventions.md`](doc/conventions.md#文档同步更新强制)；行为/契约变了而文档没跟，视为改动未完成。
6. 复杂问题排查需要日志时，按 `doc/conventions.md` 的类型标记写 `adm_api_debug.log`。
7. **当前交付迁移阶段**：新宿主构建入口为 Go/Wails（`cmd/build/` + `desktop-go/`）；完整业务界面直接复用 `src/` 静态 ESM，由 `desktop-go/frontend/public/tauri-shim.js` 把 `invoke`/`listen` 适配到 Go 命令层（`main.App.TauriInvoke`），Agent 仍为独立子进程经 pipe/socket 提供 HTTP/SSE。`src-tauri/` 的 Rust 命令未全部迁移：模型管理与 llama.cpp 下载、Docker 模型、iLink、应用自更新、LSP 一键修复、技能商店安装当前返回显式未迁移错误，不构成功能等价替换。
   - ADMX 为独立实例，独立运行，不与其他形态共用进程或数据。
   - `desktop/` 原生 GUI 和 `desktop/internal/server` 还原实现已冻结，只作历史参考，不进入构建/发布链路。
   - `adm-binaries/` 的本地旧归档须保留但不参与构建、推送或覆盖升级。

## 文档索引

| 文档 | 内容（什么时候读） |
| --- | --- |
| [`doc/frontend-architecture.md`](doc/frontend-architecture.md) | Go/Wails/Vue 迁移阶段、现有 SPA 业务 UI 基线、旧 Tauri IPC 与多 workspace 架构 |
| [`doc/frontend-agent-conventions.md`](doc/frontend-agent-conventions.md) | Agent 视图错误处理、自动续跑、假完成检测、拖拽保护、每轮撤销入口、轮级对话记录大纲、同目录多会话并行（前台状态模型） |
| [`doc/agent-browser-and-render-research.md`](doc/agent-browser-and-render-research.md) | StepCode/Croli 静态调研、长会话渲染基准与首版插件面板实施记录 |
| [`doc/embedded-browser-workspace.md`](doc/embedded-browser-workspace.md) | Windows 真实 WebView2 内嵌浏览器、多标签/导航、自动化共用页面、隔离与实机验证 |
| [`doc/attachments.md`](doc/attachments.md) | 剪贴板粘贴（三平台差异）与 PDF 分批转图 |
| [`doc/rust-backend.md`](doc/rust-backend.md) | 旧 Rust 命令地图、应用自升级、下载链路、VC++ / Vulkan 运行库预检、平台差异 |
| [`doc/docker-image-models.md`](doc/docker-image-models.md) | 图片生成 / 文本生成语音模型的 Docker 部署链路、按模型类型区分的端口与挂载、取消与清理、模型页加载顺序 |
| [`doc/admAgent-server.md`](doc/admAgent-server.md) | 服务端 loop 抖动恢复、压缩与事实块、系统提示词预算与提示词缓存、归档编号、决策模式、工具与权限边界、代理链路、配置词表 |
| [`doc/admAgent-context-compaction-flow.md`](doc/admAgent-context-compaction-flow.md) | 压缩机制全流程：触发路径、参数派生、Summarize 13 步、取回通路、熔断与日志、审核风险点 |
| [`doc/agent-settings.md`](doc/agent-settings.md) | Agent 设置项、推理强度与思考开关、云端模型 `can_reason`、开关写入链路 |
| [`doc/source-agent-server.md`](doc/source-agent-server.md) | ADMX 源码 Agent server 的构建、配置缓存、job_output、LSP、推理档位降级边界 |
| [`doc/step-code-admx-server-performance-plan.md`](doc/step-code-admx-server-performance-plan.md) | Step-Code 与 ADMX 服务端性能/稳定性差异、功能明细及分阶段优化方案 |
| [`doc/step-code-admx-server-performance-plan-v2.md`](doc/step-code-admx-server-performance-plan-v2.md) | 同上主题的**源码取证细化版**：Step-Code 逐文件行号证据、ADMX 逐项差异、可实施功能规格与验收用例 |
| [`doc/step-code-admx-server-performance-implementation.md`](doc/step-code-admx-server-performance-implementation.md) | v2 实施状态、流终态/watchdog/安全重试、保存失败、编码基准与验证范围 |
| [`doc/admx-handoff-2026-12-05.md`](D:/code/adm/doc/admx-handoff-2026-12-05.md) | 本会话交接：浏览器与服务端成果、验证证据、产物身份、未打包边界及接手注意事项 |
| [`doc/build-and-release.md`](doc/build-and-release.md) | Go 1.26.4/Wails 构建、`server/` 源码 sidecar、平台产物与 CI 发布链路 |
| [`doc/server-api.md`](doc/server-api.md) | admAgent HTTP API（服务端权威文档） |
| [`doc/adm-server-embedded.md`](doc/adm-server-embedded.md) | **已冻结**：原生 desktop/internal/server 内嵌还原成果；服务端能力留档参考，非交付物 |
| [doc/adm-server-embedded-parity.md](doc/adm-server-embedded-parity.md) | **进行中**：内嵌服务端差分基座与阶段记录 |
| [`doc/admx-fork-rebrand.md`](doc/admx-fork-rebrand.md) | 历史 Tauri/ADMX 分支差异参考，不是当前 Go 构建链路 |
| [`doc/admx-server-baseline.json`](doc/admx-server-baseline.json) | 历史官方二进制 sidecar 基准；本版源码 server 另看 `scripts/server-baseline.ps1` 输出 |
| [`doc/go-desktop-migration-plan.md`](doc/go-desktop-migration-plan.md) | Go/Wails + Vue 3 迁移目标、阶段门槛、当前已交付与未迁移边界 |
| [`doc/admAgent-eval-harness-plan.md`](doc/admAgent-eval-harness-plan.md) | 上游 admAgent 行为 eval 历史方案；当前源码 server 以 Go tests 与 parity harness 验证 |
| `doc/llamacpp.txt` / `doc/llamacpp-macos.txt` | llama-server CLI 启动参数 |
| `doc/model_list.json` | 模型清单 |

方案与实施记录（改动相关模块前先读，避免重复踩坑）：

- [`doc/admAgent-fact-block-and-recall-refs-plan.md`](doc/admAgent-fact-block-and-recall-refs-plan.md) — 确定性事实块 + 归档编号 `#N` + `recall` 区间/展开取回
- [`doc/admAgent-parallel-sessions-file-guards.md`](doc/admAgent-parallel-sessions-file-guards.md) — 同目录多会话并行的服务端写保护
- [`doc/admAgent-undo-anchor-plan.md`](doc/admAgent-undo-anchor-plan.md) — 每轮/跨轮撤销的服务端方案（anchor 参数、快照保留窗口、非 git 目录），**待审核，未落地**
- [`doc/admAgent-prefix-budget-plan.md`](doc/admAgent-prefix-budget-plan.md) — 固定前缀瘦身与预算守卫；按窗口分档/MCP 延迟未做
- [`doc/admAgent-patch-bash-allow-all.md`](doc/admAgent-patch-bash-allow-all.md) — `options.bash_allow_all`
- [`doc/admAgent-patch-project-memory-sync.md`](doc/admAgent-patch-project-memory-sync.md) — `options.project_memory_sync`
- [`doc/agent-decision-mode-server-plan.md`](doc/agent-decision-mode-server-plan.md) / [`doc/agent-decision-output-plan.md`](doc/agent-decision-output-plan.md) — 决策输出模式（服务端方案 / 前端 MVP 记录）

## 项目结构

- `cmd/build/` — Go 构建编排入口，管理 `src/` 业务前端嵌入、Agent server 编译、Wails bindings 与平台打包
- `desktop-go/` — Wails WebView 宿主、Tauri IPC 兼容层（`tauri-shim.js`）与 Go 命令层；前端使用 `src/` 完整业务界面
- `server/` — ADMX Agent server Go 源码与 `cmd/admAgent` 入口，由桌面宿主构建为独立子进程
- `src/` + `src-tauri/` — 旧桌面业务 UI 与 Rust/Tauri 实现，当前保留作迁移基线，非新 Go 构建入口
- `desktop/` — 原生 GUI（ADMX/viva）**已弃用冻结**；保留为历史参考，不进构建/发布链路
- `website/` — 营销官网落地页（非桌面 UI）
- `adm-binaries/` — 本地可选旧官方二进制归档，不参加构建、不推送、不覆盖
- `scripts/` — sidecar 基准、签名与其它工具脚本
