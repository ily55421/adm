# ADM — Agent 指南

本文件只做**索引**：命令速查 + 代码/文档地图 + 少量硬规则。约定、踩坑记录与设计决策都在 `doc/` 下，
动手前按下面的索引打开对应文档，不要凭记忆猜。

## 开发命令（始终使用 `pnpm`，不要用 `npm`/`yarn`）

- `pnpm tauri dev` — 热重载开发模式
- `pnpm tauri build` — 生产构建
- `pnpm tauri clean` — 清理构建产物
- `pnpm tauri:build:windows` / `:macos` / `:linux` — 跨平台构建
- `pnpm typecheck` — 前端类型检查（tsc --noEmit，只检查不产出，改完前端必跑）
- ⛔ **不要用原生 GUI 链路**：`desktop/`（ADMX/viva）已弃用冻结，禁止跑 `cd desktop; go build ./...`、
   viva `dev` / `package`、`go build -tags vivahead` 等原生构建/打包命令；编译与发布只走下面的
   `src/` + `src-tauri/` 与 `pnpm tauri *`。

### ADMX Agent server（Go，`server/` 目录）
- `go test ./... -count=1` — 服务端全量单测；先 `Push-Location .\server`，结束后 `Pop-Location`
- `pnpm agent:build` — 按 `TAURI_ENV_TARGET_TRIPLE` 本地构建源码 sidecar；Tauri dev/build 钩子也会自动调用
- 用户要求的 Tauri Windows 打包：GNU 工具链使用 `RUSTUP_TOOLCHAIN=stable-x86_64-pc-windows-gnu` 与 WinLibs，执行 `pnpm tauri build --target x86_64-pc-windows-gnu --bundles nsis`
- 服务端日志写入 `ADMAGENT_GLOBAL_DATA` 指定的 ADMX 数据目录；不得读取或写入真实用户配置来做测试。

## 硬规则（违反会返工）

1. **先确认改动目标**：桌面端 = `src/` + `src-tauri/`；Agent server = `server/`；未经明确指示不混改冻结目录。
2. **`desktop/` 与上游官方源码目录只读**：`desktop/` 原生 GUI 已弃用冻结，不构建、不修复；上游 `admAgent/` 源码不存在于本仓库。
3. **改完 Go 代码先测试再编译本地 sidecar**：在 `server/` 运行 `go test ./... -count=1`；Tauri 构建钩子从 `server/` 重编，禁止推送 `adm-binaries` 二进制。
4. 前端改动跑 `pnpm typecheck`；仓库没有独立 linter/formatter，不要新增。
5. **代码改动必须同步更新对应文档**：同一次改动里改完，映射表见 [`doc/conventions.md`](doc/conventions.md#文档同步更新强制)；行为/契约变了而文档没跟，视为改动未完成。
6. 复杂问题排查需要日志时，按 `doc/conventions.md` 的类型标记写 `adm_api_debug.log`。
7. **交付只走 ADMX Tauri 主线**：`src/` + `src-tauri/` 与 `server/` 源码单包交付；服务端仍以本地独立子进程运行并通过 pipe/socket 提供 HTTP/SSE。
   - ADMX 为独立实例，独立运行，不与其他形态共用进程或数据。
   - `desktop/` 原生 GUI 和 `desktop/internal/server` 还原实现已冻结，只作历史参考，不进入构建/发布链路。
   - `adm-binaries/` 的本地旧归档须保留但不参与构建、推送或覆盖升级。

## 文档索引

| 文档 | 内容（什么时候读） |
| --- | --- |
| [`doc/frontend-architecture.md`](doc/frontend-architecture.md) | SPA 视图模块结构、样式/类型约定、Tauri IPC、多 workspace 并发与 Agent server 模式 |
| [`doc/frontend-agent-conventions.md`](doc/frontend-agent-conventions.md) | Agent 视图错误处理、自动续跑、假完成检测、拖拽保护、每轮撤销入口、轮级对话记录大纲、同目录多会话并行（前台状态模型） |
| [`doc/attachments.md`](doc/attachments.md) | 剪贴板粘贴（三平台差异）与 PDF 分批转图 |
| [`doc/rust-backend.md`](doc/rust-backend.md) | Rust 命令地图、应用自升级、下载链路、VC++ / Vulkan 运行库预检、平台差异 |
| [`doc/docker-image-models.md`](doc/docker-image-models.md) | 图片生成 / 文本生成语音模型的 Docker 部署链路、按模型类型区分的端口与挂载、取消与清理、模型页加载顺序 |
| [`doc/admAgent-server.md`](doc/admAgent-server.md) | 服务端 loop 抖动恢复、压缩与事实块、系统提示词预算与提示词缓存、归档编号、决策模式、工具与权限边界（撤销清理的会话 ID 校验、bash 只读白名单、工作区包含性判断、符号链接、LSP 通知路径）、代理链路、配置词表 |
| [`doc/admAgent-context-compaction-flow.md`](doc/admAgent-context-compaction-flow.md) | 压缩机制全流程：触发路径、参数派生、Summarize 13 步、取回通路、熔断与日志、审核风险点 |
| [`doc/agent-settings.md`](doc/agent-settings.md) | Agent 设置项、推理强度与思考开关、云端模型 `can_reason`、开关写入链路 |
| [`doc/source-agent-server.md`](doc/source-agent-server.md) | ADMX 源码 Agent server 的构建、配置缓存、job_output、LSP、推理档位降级边界 |
| [`doc/build-and-release.md`](doc/build-and-release.md) | `server/` 源码 sidecar、CI、各平台构建与发布 |
| [`doc/server-api.md`](doc/server-api.md) | admAgent HTTP API（服务端权威文档） |
| [`doc/adm-server-embedded.md`](doc/adm-server-embedded.md) | **已冻结**：原生 desktop/internal/server 内嵌还原成果；服务端能力留档参考，非交付物 |
| [doc/adm-server-embedded-parity.md](doc/adm-server-embedded-parity.md) | **进行中**：内嵌服务端补成完整实现（排除 llama.cpp）；差分基座 scripts/parity/capture-parity.ps1（含 MCP 夹具）、与原版对拍（Stage 0–7 已全部交付，61 步 0 差异；后续无预设计划，新差距另开阶段） |
| [`doc/admx-fork-rebrand.md`](doc/admx-fork-rebrand.md) | **现行 Tauri/ADMX 主线**：应用名/标识符/图标/底栏导航/自升级与原版 ADM 的差异、Git Bash 打包坑 |
| [`doc/admx-server-baseline.json`](doc/admx-server-baseline.json) | 历史快照：ADMX 0.8.4 使用的官方二进制 sidecar 基准；本版源码 server 另看 `scripts/server-baseline.ps1` 输出 |
| [`doc/admAgent-eval-harness-plan.md`](doc/admAgent-eval-harness-plan.md) | 上游 admAgent 行为 eval 的历史方案，当前源码 server 以 `server/` Go tests 与 parity harness 验证 |
| `doc/llamacpp.txt` / `doc/llamacpp-macos.txt` | llama-server CLI 启动参数 |
| `doc/model_list.json` | 模型清单 |

方案与实施记录（改动相关模块前先读，避免重复踩坑）：

- [`doc/admAgent-fact-block-and-recall-refs-plan.md`](doc/admAgent-fact-block-and-recall-refs-plan.md) — 确定性事实块 + 归档编号 `#N` + `recall` 区间/展开取回
- [`doc/admAgent-parallel-sessions-file-guards.md`](doc/admAgent-parallel-sessions-file-guards.md) — 同目录多会话并行的服务端写保护
- [`doc/admAgent-undo-anchor-plan.md`](doc/admAgent-undo-anchor-plan.md) — 每轮/跨轮撤销的服务端方案（anchor 参数、快照保留窗口、非 git 目录），**待审核，未落地**
- [`doc/admAgent-prefix-budget-plan.md`](doc/admAgent-prefix-budget-plan.md) — 固定前缀（系统提示词 + 工具 schema）瘦身与预算守卫：bash 描述里的 git 剧本已搬进 skill、前缀预算单测与日志落地（8.9k），按窗口分档/MCP 延迟未做
- [`doc/admAgent-patch-bash-allow-all.md`](doc/admAgent-patch-bash-allow-all.md) — `options.bash_allow_all`
- [`doc/admAgent-patch-project-memory-sync.md`](doc/admAgent-patch-project-memory-sync.md) — `options.project_memory_sync`
- [`doc/agent-decision-mode-server-plan.md`](doc/agent-decision-mode-server-plan.md) / [`doc/agent-decision-output-plan.md`](doc/agent-decision-output-plan.md) — 决策输出模式（服务端方案 / 前端 MVP 记录）

## 项目结构

- **项目结构**：
  - `server/` — ADMX Agent server Go 源码与 `cmd/admAgent` 入口，Tauri 构建时本地编译为 sidecar
  - `src/` + `src-tauri/` — Tauri 桌面端（vanilla JS 前端 + Rust 后端）——**唯一交付目标**
  - `desktop/` — 原生 GUI（ADMX/viva）**已弃用冻结**；保留为历史参考，不进构建/发布链路
  - `website/` — 营销官网落地页（非桌面 UI）
  - `adm-binaries/` — 本地可选旧官方二进制归档，不参加 Tauri 构建、不推送、不覆盖
  - `scripts/` — 源码 sidecar 构建、基准、签名与其它工具脚本
