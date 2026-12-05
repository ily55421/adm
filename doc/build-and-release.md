# 构建与发布

> 当前桌面构建主线为 `cmd/build/` + `desktop-go/`（Go 1.26.4、Wails v2.17.1、Vue 3/Vite）；`server/` Agent server 仍作为独立子进程嵌入交付。现有完整业务 UI 与 Rust/Tauri 功能尚未迁完，本文件描述新宿主构建切片，不代表桌面功能等价替换已完成。

---

## 工具链与命令

- 根构建编排与 `desktop-go/go.mod` 均声明 `go 1.26.0`、`toolchain go1.26.4`；CI 安装 Go 1.26.4，桌面构建子命令显式固定 `GOTOOLCHAIN=go1.26.4`。Wails CLI 固定 v2.17.1，缓存在 `Temp/cache/go-bin/` 并带版本标记。
- Vue SFC 与 TypeScript 由 Node 22、pnpm 9、Vite 编译；Go 统一编排，不替代 Node 前端编译。源码位于 `desktop-go/frontend/`，Vite 输出 `frontend/dist/`，由 Go `embed` 嵌入。
- `pnpm desktop:dev`：启动 Wails 开发模式与 Vue Vite watcher。
- `pnpm desktop:build`：构建默认平台；Windows 使用 `pnpm desktop:build:windows` 生成 NSIS 安装器；macOS/Linux 使用 `pnpm desktop:build:macos`、`pnpm desktop:build:linux`。
- `pnpm typecheck`：Vue 类型检查；`pnpm agent:build`：从本仓库 `server/` 构建当前平台 Agent server；根 `cmd/build/` 统一驱动前端检查、Wails bindings 和桌面构建。
- Wails v2.17.1 的 Linux cgo 默认依赖 WebKitGTK 4.0 与 GTK 3 开发包；Windows 需可用 MinGW GCC 和 NSIS `makensis`，CI 先检查 `gcc.exe` 命令，再在 Chocolatey MinGW 安装目录按文件搜索并将实际可执行文件所在目录加入 PATH；macOS 需 Xcode command-line tools。Wails 找不到 `makensis` 时只发 warning，因此 Go 构建器会在命令结束后检查 `desktop-go/build/bin/ADMX-amd64-installer.exe` 存在且非空。

## 源码 Agent server 交付

- 唯一来源为本仓库 `server/cmd/admAgent`，构建器按 `os/arch` 交叉编译并暂存至 `Temp/cache/go-desktop/`；不使用或覆盖 `adm-binaries/`。
- Agent server 作为独立子进程运行；进程间仍通过 Windows named pipe / macOS、Linux Unix socket 提供 HTTP 与 SSE。宿主探测 `/v1/health`，只停止本实例创建的子进程；发现共享实例时仅复用，不接管或关闭。
- 桌面构建时将当前平台 sidecar 临时注入 `desktop-go/frontend/public/admxAgent.bin` 与 `frontend/dist/admxAgent.bin`。`frontend/dist/` 由构建器从 `src/`（业务前端）复制，并写入 `tauri-shim.js`、在 `index.html` 的 `</head>` 前注入该脚本；`wails.json` 已移除 `frontend:*` 钩子，`wails build` 不再运行 Vite。构建前的 `frontend/dist/` 被同盘暂存，构建成功或失败后按原目录树恢复；sidecar 文件恢复错误会让构建失败，不再静默忽略。
- Windows Agent 配置目录为 `%LOCALAPPDATA%\admAgent`；macOS/Linux 为 `~/.config/admAgent`。宿主通过 `ADMAGENT_PIPE`、`ADMAGENT_GLOBAL_DATA`、`ADMAGENT_LOG_DIR`、`ADMAGENT_DESKTOP_LOG` 配置服务端。

## 数据目录与迁移限制

- Windows 宿主数据与运行时文件使用 `%LOCALAPPDATA%\ADMX`（若环境变量缺失，回退到用户目录下 `AppData\Local\ADMX`）；Agent 配置仍使用相邻的 `%LOCALAPPDATA%\admAgent`。模型/资源 base dir 使用用户 home。
- macOS 宿主数据目录为 `~/Library/Application Support/com.admx.admapp`；Linux 默认 `~/.local/share/com.admx.admapp`，遵守 `XDG_DATA_HOME` 覆盖。两平台的模型/资源 base dir 与 app data 一致，以匹配既有 Tauri `get_base_dir()` 语义。
- 桌面日志位于宿主数据目录的 `adm_api_debug.jsonl`；服务端日志由 `ADMAGENT_LOG_DIR` 控制。测试不得读取或写入真实用户配置。
- **旧数据尚未迁移**：旧 Tauri Windows 版本可能把模型/资源放在可执行文件附近的资源目录；新 Go 宿主尚未自动迁移这些文件。覆盖安装前必须实现并验证迁移映射、冲突策略与回滚，不可仅凭路径测试声称数据兼容。

## 平台产物

- Windows x64：`desktop-go/build/bin/ADMX.exe` 与 `desktop-go/build/bin/ADMX-amd64-installer.exe`（NSIS）。本机缺少 `makensis` 时只能验证主程序，不能声称已生成安装器。
- Windows 安装器使用**用户级**安装范围（`-installscope user`）：装到 `%LOCALAPPDATA%\Programs\ADMX`，快捷方式写入当前用户桌面与开始菜单，会覆盖桌面同名的旧版 `ADMX.lnk`。Wails 默认的机器级安装只写公共桌面，用户桌面会残留指向旧版 Tauri 的图标；旧 Tauri 进程窗口隐藏时，表现就是“点图标没有任何界面”。
- macOS arm64：CI 使用 `macos-15` runner 构建 `desktop-go/build/bin/ADMX.app`，并在构建前校验原生 `arm64`、Go host 架构和 Xcode command line tools；随后压缩为 `ADMX-darwin-arm64.zip`。runner 配置已核对，但 CI 尚需真实运行。签名脚本只做 ad-hoc 签名/隔离属性处理，不等同于 Developer ID 公证。
- Linux x64：`desktop-go/build/bin/ADMX-linux-amd64`；CI 以 `ADMX-linux-amd64.tar.gz` 交付。Wails v2.17.1 当前链路不生成 deb/AppImage，因此不承诺这两种格式。
- `.github/workflows/build.yml` 在平台矩阵中测试 Go 宿主、构建器与 `server/`，分别上传构建产物，再由单独 release job 汇总到 GitHub Release。

## 验证命令

- 宿主：在 `desktop-go/` 执行 `go test ./... -count=1`
- 构建器：`go test ./cmd/build -count=1`
- Vue：`pnpm typecheck`
- Agent server：在 `server/` 执行 `go test ./... -count=1`
- Windows 主程序可用 `go run ./cmd/build build windows/amd64` 验证；NSIS 安装器须运行 `go run ./cmd/build nsis` 并检查安装器文件。

## 迁移边界

- 业务界面直接复用 `src/`（无构建静态 ESM），由 `tauri-shim.js` 把 `invoke`/`listen` 适配到 Go 命令层。已迁移：设置读写（`config.json` 透传并同步 `admAgent.json` 关键开关）、Agent 服务控制与 `agent_http_request`/SSE 转发、工作区与工作目录、会话与消息、附件与剪贴板、打开链接/目录/文件对话框、技能与 MCP 列表、项目记忆。未迁移并显式报错：模型管理与 llama.cpp、Docker 模型、iLink、应用自更新、LSP 一键修复、技能商店安装。
- 云端模型管理按桌面端契约实现：`admAgent.json` 的 `providers` 是**对象映射**（`key → provider`，跳过自动管理的 `local`）；`add/update` 写 `{name, base_url, type:"openai-compat", api_key, models:[{id, name, ctx_size, context_window, supports_images, can_reason, reasoning_levels, default_reasoning_effort}]}`，`model_id` 必填且保留大小写；`probe_models_endpoint` 返回**模型 ID 数组**（解析 `{"data":[{"id":…}]}` 或直接数组，10s 超时）。
- Agent 事件流（`agent_subscribe_events`）必须先用 `http.ReadResponse` 解码服务端的 **chunked** SSE，再逐行提取 `data:`；直接裸读原始流会把 chunk 长度行夹进事件正文，长事件被截断后整条丢失，界面表现为服务端已完成却永远停在“正在工作”。回归测试见 `desktop-go/sse_test.go`（含跨 chunk 边界与真实管道路径）。
- SSE 转发必须携带订阅时捕获的工作区 ID：`{workspace_id, data: <服务端事件>}`。`agent_subscribe_events` 最多等待 10 秒拿到 HTTP 200 才返回成功，前端先注册监听再调用；服务端自然 EOF 触发 `agent-sse-error` 并重连，主动取消不触发重连。`desktop-go/agent_sse_test.go` 覆盖工作区信封、握手就绪、拒绝/超时、EOF 与取消，使用 `httptest` 和内存流，不接真实用户服务。
- Windows 免安装 ZIP 包含 `ADMX.exe`、`README.txt` 与 `SHA256SUMS.txt`；前端和源码 sidecar 内嵌，仍需要 WebView2 Runtime。免安装包沿用 `%LOCALAPPDATA%` 数据目录；验证时使用 scratch 内隔离数据和独立管道，包内不带用户配置。多个路径共用单实例锁，更新验证必须核对实际运行 EXE 路径，避免第二次启动仅唤醒旧窗口。
- `desktop-go/frontend/` 的 Vue 3 验证页仍保留在仓库（类型检查照跑），但不再进入打包链路；打包使用 `src/` 业务界面。
- 历史 `src-tauri/` bundle 规则、Linux deb/AppImage 依赖和旧 sidecar 路径不属于当前 Go 构建链；迁移未完成前保留作参考，不由新入口调用。
- `doc/admx-server-baseline.json` 是旧官方二进制历史快照，不代表当前源码 Agent server 的构建或安装证据；当前桌面构建仅依赖 `server/` 与 Go module 文件。
