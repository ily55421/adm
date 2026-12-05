# 工作边界、文档同步与调试日志

> 范围：改动范围约定（桌面端 / TUI）、admAgent 目录只读、工作目录功能归属、**代码 ↔ 文档同步更新映射表**，以及统一调试日志的写入方式与类型标记。

---

- admAgent api文档在 `doc/server-api.md`
- llama-server cli 启动参数文档  windows在`doc/llamacpp.txt`，  macos在 `doc/llamacpp-macos.txt`
- `server/` 是 ADMX Agent server 源码；新桌面宿主位于 `desktop-go/`，Go 构建编排位于 `cmd/build/`。旧官方 `adm-binaries/` 只作历史参考，不参与构建或推送。
- **改动必须区分新桌面宿主、既有业务基线与服务端**：新宿主为 `desktop-go/` + `cmd/build/`；既有完整 UI/Rust 基线为 `src/` + `src-tauri/`；Agent server 为 `server/`。`desktop/` 冻结，不用于本版构建。

## 文档同步更新（强制）

**代码改动与对应文档必须在同一次改动里一起更新**，不留 TODO、不留到「下次」。`AGENTS.md` 只是索引，正文全在 `doc/`；文档与代码冲突时以代码为准，但责任在改动方——发现描述过期要顺手修正。

映射表（按改动落点找文档，一次改动可能同时命中多行）：

| 改动落点 | 必须同步更新 |
| --- | --- |
| Go/Wails 宿主与 Vue 骨架（`desktop-go/**`） | [frontend-architecture.md](frontend-architecture.md) + [build-and-release.md](build-and-release.md) |
| Go 构建编排（`cmd/build/**`、根 `package.json`） | [build-and-release.md](build-and-release.md) |
| 新宿主 UI/IPC 功能迁移、当前能力边界 | [frontend-architecture.md](frontend-architecture.md) + [go-desktop-migration-plan.md](go-desktop-migration-plan.md) |
| 旧版外壳 / 视图模块 / IPC 基线（`src/index.html`、`src/views/*.js`、`src-tauri/**`） | [frontend-architecture.md](frontend-architecture.md)；后续迁移时同步对应主题文档 |
| Agent 视图交互与状态（`src/views/agent/` 的 store / render / ui / sse / autocontinue / workspace 等） | [frontend-agent-conventions.md](frontend-agent-conventions.md) |
| 剪贴板粘贴、PDF 附件（`attach.js`、`pdf.js`、`pdf_batch.js`、`src/vendor/pdfjs`、Rust 侧 `read_clipboard_files` / `clipboard_*`） | [attachments.md](attachments.md) |
| `src-tauri/src/**` 旧 Rust 实现（除 docker 与构建链路） | [rust-backend.md](rust-backend.md) |
| Docker 部署的模型（图片生成 / 文本生成语音）链路与模型页卡片流程（`docker_model.rs`、`model_list.js`） | [docker-image-models.md](docker-image-models.md) |
| Agent 设置项与开关写入链路（`settings.rs` / `agent.rs` 的 `sync_*`、`settings_dialog.js`、`cloud_models.js`、`memory.js`、模型下拉） | [agent-settings.md](agent-settings.md) |
| ADMX 源码 Agent server 行为与契约（`server/**`） | [source-agent-server.md](source-agent-server.md) |
| CI、源码 sidecar 构建与发布链路（`.github/workflows/build.yml`、`cmd/build/**`、`desktop-go/wails.json`） | [build-and-release.md](build-and-release.md) + [source-agent-server.md](source-agent-server.md) |
| 服务端构建身份快照（`scripts/server-baseline.ps1`、`doc/admx-server-baseline.json`） | [build-and-release.md](build-and-release.md)；JSON 是 0.8.4 官方二进制历史基线 |
| 调试日志标记、工作边界与流程约定 | 本文件 |
| HTTP API 端点 / 字段（`server/server.go`、`server/proto.go`） | [server-api.md](server-api.md) |
| 内嵌 server（`desktop/internal/server/**`、`desktop/internal/adm/embedded.go`、boot 决策）——**已弃用冻结** | [adm-server-embedded.md](adm-server-embedded.md) |
| Agent server Go 源码（`server/**`）与差分基座（`scripts/parity/**`） | [source-agent-server.md](source-agent-server.md) + [adm-server-embedded-parity.md](adm-server-embedded-parity.md) |
| 原生 GUI（`desktop/**`、ADMX/viva）任何改动请求 | 先按根 `AGENTS.md` 硬规则 7 拒绝；确需重启时同步 [viva-windows-native-plan.md](viva-windows-native-plan.md) §18 与 [adm-server-embedded.md](adm-server-embedded.md) 顶部横幅 |
| 历史上游 admAgent eval 方案（本仓库无 `admAgent/` CLI） | [admAgent-eval-harness-plan.md](admAgent-eval-harness-plan.md) |
| 新增 / 删除 / 改名文档，或模块归属变化 | `AGENTS.md` 的「文档索引」「项目结构」 |

规则：

- **新增约定写进对应主题文档**，不要堆回 `AGENTS.md`；索引里最多加一行。
- **写清「为什么」**（踩坑原因、被否掉的做法），不要只写「已实现 X」，否则下次会把同一个坑再踩一遍。
- 引用代码优先写符号名 / 文件路径，**尽量不写行号**（会过期）；确有必要写行号时，改到该处就同步更新。
- 契约字符串（开关名、配置键、事件名、错误 token，如 `thinking_mode_unsupported`、`options.bash_allow_all`）必须与代码逐字一致，改契约就改文档。
- 方案 / 实施记录（`doc/*-plan.md`、`doc/*patch-*.md`）是历史记录，**不随实现演进改写**；行为变化写进主题文档，必要时在记录开头补一行「后续变更见 …」。
- 收尾自检：本次每个改动落点都能在上表命中，且对应文档已更新。

## 结构化调试日志

- 桌面端与源码服务端分别追加 JSONL：桌面 `<app data dir>/adm_api_debug.jsonl`，服务端 `%LOCALAPPDATA%\ADMX\adm-server.jsonl`（非 Windows 为 `~/.local/share/admx/adm-server.jsonl`；绝对路径环境变量 `ADMAGENT_LOG_DIR` 可覆盖服务端目录）。桌面启动时通过 `ADMAGENT_DESKTOP_LOG` 把桌面日志路径传给自有 sidecar。
- 桌面 `agent_debug_log` 仍只接受类别/级别元数据，Rust UI IPC 不接收正文；请求/响应正文不写桌面诊断日志，导出还按白名单重建并脱敏。
- 源码 sidecar 以 0.4.9 形态读写 JSONL：`boot`、`comp`、`evt`、`lvl`、`msg`、`origin`、`pid`、`proc`、`seq`、`src`、`ts`、`ts_ms`、`v` 与可扩展事件字段；轮次/会话/请求关联放在 `trace`，不从 session ID 伪造 trace。
- 两端日志跨重启追加；单文件 20 MiB 轮转，最多保留 `.1`、`.2` 两代。关闭调试只过滤 `DEBUG`/`INFO`，仍保留 `WARN`/`ERROR`，不清除历史。设置页清空操作即时清除两端日志与轮转代次。
- 设置页提供打开桌面日志目录、打开服务端日志、清空全部日志及诊断 ZIP 导出。导出 ZIP 按 `desktop/`、`server/` 分开，仅包含校验后的 JSONL 白名单字段及 README；损坏行、正文扩展字段和凭据会跳过或脱敏。
- 服务端 `admAgent_logs` 的 `evt` exact/glob 只匹配事件标识；支持 `since/level/session/run/turn/workspace/source`，默认当前会话，默认排除 raw/payload，panic 仅摘要。0.4.9 深层语义及未完成对拍项见 [adm-server-0.4.9-parity.md](adm-server-0.4.9-parity.md) §5。
- 服务异常时优先对照桌面与 sidecar 的 JSONL 记录；未恢复的 Go panic 走 sidecar stderr/宿主进程通道，不假定存在独立 `admAgent.log` 或 `admAgent-panic.log` 文件。
