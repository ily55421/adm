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
- 2026-12-05 服务端可靠性交付：`desktop-go/build/bin/ADMX-reliability-windows-amd64/ADMX.exe`（31,788,032 字节，SHA-256 `CBB2171E0AE052830749E0FF1FAA31811E4DC1054BD049BC67C240BDCB0CF02A`）与同名 ZIP（13,100,022 字节，SHA-256 `21538B93086A9A9C4FD3E986F40FD72CC64ECEA9C30583E98F7A621E827C0E28`）。内嵌源码 sidecar SHA-256 为 `A168A90ED0E8B425C9A36676C6ACDDBD61C4B0418FA886D4EA9D5F46D1024401`；确切 EXE 已在隔离数据目录完成流式正文、保存失败收尾和原生 WebView2 页面验证。
- 2026-12-05 真实采样策略与 F6 交付：`desktop-go/build/bin/ADMX-reliability-p2-windows-amd64/ADMX.exe`（31,795,200 字节，SHA-256 `1BC327B2813E79B9C4316AEEDCB55575B69A78EBBC5EAC392B4B985D9FCCD79D`）与同名 ZIP（13,104,022 字节，SHA-256 `52F2FDAC822B24A9F8CF9B22361D4EEE75F67166ED99F54B54550A3D33DBE565`）。内嵌 sidecar SHA-256 为 `3CCD15FE88186E75AC8AD0BBC7BBF3C7E793E3D9C517D71464B8688A0BB7755F`；包含 30s/60s/30s 超时、严格终态、暂态重试 1 和 F6 容量 2/队列 32。
- 2026-12-05 首屏延迟修复交付：`desktop-go/build/bin/ADMX-firstpaint-fix-windows-amd64/ADMX.exe`（31,806,464 字节，SHA-256 `73FCB02478EC38F9CACB661FA4DF5BE5D5D7FD68605DA1C8A43D71EEC70B4930`）与同名 ZIP（13,105,955 字节，SHA-256 `BF81DA63190F09EFBF56414D59982FD679E588E105FD1B12E1BA670E6AFCC4F6`）。内嵌 sidecar SHA-256 为 `AAA572F7D2689C1F272FA9CC035DE7C1E0EFE5AE931CC53CB87991249F9BD074`；包含 recall rewrite 短超时/无归档跳过、分段时序指标、稳定卡片骨架和 rAF 后台兜底。
- 2026-12-05 推理显示与首屏指标修正交付：`desktop-go/build/bin/ADMX-reasoning-fix-final-v2-windows-amd64/ADMX.exe`（31,809,024 字节，SHA-256 `8D2A789153B506BE29FF13338DC00313A4BC6E6E5D2094978F22196FC196D538`）与同名 ZIP（13,105,579 字节，SHA-256 `8CF5E334FC8C621B3EFC4E260946A0A3D86023185804085316A4867E1751D549`）。内嵌 sidecar SHA-256 为 `AAA572F7D2689C1F272FA9CC035DE7C1E0EFE5AE931CC53CB87991249F9BD074`；assistant 只要有 reasoning part 就默认保持展开，正文出现或 finish 结构重建都不再自动折叠，骨架显示实时 elapsed，性能栏改为「推理→正文」。真实 `deepseek-v4.1-flash-1017` 隔离实机成功样本首推理 4.723s、首正文 5.558s；最终包合成实机骨架 264.3ms、首推理 953.9ms、首正文 3.414s，完成后推理仍可见。
- 2026-12-06 可行性能优化交付：`desktop-go/build/bin/ADMX-perf-opt-windows-amd64/ADMX.exe`（31,813,632 字节，SHA-256 `462652F01771DAA56553D28AE82F3556EE7093AC96D48F8B1F81711A2675DB48`）与同名 ZIP（13,108,154 字节，SHA-256 `EF70A0B7006C6EBA004B362CC4DE7BD534D65D449F74A62E23488F4E25A42DCA`）。内嵌 sidecar SHA-256 为 `08538E3A1CACBCC61E2F4CF016EF9109448BB79387C0FB6C85677EB66D376CA3`；包含 HTTP/2 连接池、默认 30ms 可配置流式刷新、`options.tools_minimal` 与 `options.prefix_budget_tokens`。默认仍发送全量工具。
- Windows 安装器使用**用户级**安装范围（`-installscope user`）：装到 `%LOCALAPPDATA%\Programs\ADMX`，快捷方式写入当前用户桌面与开始菜单，会覆盖桌面同名的旧版 `ADMX.lnk`。Wails 默认的机器级安装只写公共桌面，用户桌面会残留指向旧版 Tauri 的图标；旧 Tauri 进程窗口隐藏时，表现就是“点图标没有任何界面”。
- macOS arm64：CI 使用 `macos-15` runner 构建 `desktop-go/build/bin/ADMX.app`，并在构建前校验原生 `arm64`、Go host 架构和 Xcode command line tools；随后压缩为 `ADMX-darwin-arm64.zip`。runner 配置已核对，但 CI 尚需真实运行。签名脚本只做 ad-hoc 签名/隔离属性处理，不等同于 Developer ID 公证。
- Linux x64：`desktop-go/build/bin/ADMX-linux-amd64`；CI 以 `ADMX-linux-amd64.tar.gz` 交付。Wails v2.17.1 当前链路不生成 deb/AppImage，因此不承诺这两种格式。
- `.github/workflows/build.yml` 在平台矩阵中测试 Go 宿主、构建器与 `server/`，分别上传构建产物，再由单独 release job 汇总到 GitHub Release。

## 验证命令

- 宿主：在 `desktop-go/` 执行 `go test ./... -count=1`
- 构建器：`go test ./cmd/build -count=1`
- Vue：`pnpm typecheck`
- Agent server：在 `server/` 执行 `go test ./... -count=1`
- Windows 内嵌浏览器：设置 `ADMX_EMBEDDED_BROWSER_TEST=1` 后在 `desktop-go/` 执行 `go test ./... -count=1`，另执行 `go test -race . -run '^Test(BrowserWorkspace|IsolatedInstance)' -count=1`。真实 WebView2 集成使用 httptest 页面、自有测试窗口和临时 profile；`ADMX_BROWSER_TEST=1` 仅额外运行保留的 headless/CDP 底层协议回归。交付浏览器使用 WebView2 Runtime，无须安装独立 Chrome/Edge 主程序。实机验证可设置 `ADMX_TEST_INSTANCE` 并隔离应用目录，由测试后缀隔离锁和 Windows 管道；默认启动契约不变。
- Windows 主程序可用 `go run ./cmd/build build windows/amd64` 验证；NSIS 安装器须运行 `go run ./cmd/build nsis` 并检查安装器文件。

## 迁移边界

- 业务界面直接复用 `src/`（无构建静态 ESM），由 `tauri-shim.js` 把 `invoke`/`listen` 适配到 Go 命令层。已迁移：设置读写（`config.json` 透传并同步 `admAgent.json` 关键开关）、Agent 服务控制与 `agent_http_request`/SSE 转发、工作区与工作目录、会话与消息、附件与剪贴板、打开链接/目录/文件对话框、技能与 MCP 列表、项目记忆。未迁移并显式报错：模型管理与 llama.cpp、Docker 模型、iLink、应用自更新、LSP 一键修复、技能商店安装。
- 云端模型管理按桌面端契约实现：`admAgent.json` 的 `providers` 是**对象映射**（`key → provider`，跳过自动管理的 `local`）；`add/update` 写 `{name, base_url, type:"openai-compat", api_key, models:[{id, name, ctx_size, context_window, supports_images, can_reason, reasoning_levels, default_reasoning_effort}]}`，`model_id` 必填且保留大小写；`probe_models_endpoint` 返回**模型 ID 数组**（解析 `{"data":[{"id":…}]}` 或直接数组，10s 超时）。
- Agent 事件流（`agent_subscribe_events`）必须先用 `http.ReadResponse` 解码服务端的 **chunked** SSE，再逐行提取 `data:`；直接裸读原始流会把 chunk 长度行夹进事件正文，长事件被截断后整条丢失，界面表现为服务端已完成却永远停在“正在工作”。回归测试见 `desktop-go/sse_test.go`（含跨 chunk 边界与真实管道路径）。
- SSE 转发必须携带订阅时捕获的工作区 ID：`{workspace_id, data: <服务端事件>}`。`agent_subscribe_events` 最多等待 10 秒拿到 HTTP 200 才返回成功，前端先注册监听再调用；服务端自然 EOF 触发 `agent-sse-error` 并重连，主动取消不触发重连。`desktop-go/agent_sse_test.go` 覆盖工作区信封、握手就绪、拒绝/超时、EOF 与取消，使用 `httptest` 和内存流，不接真实用户服务。
- Windows 免安装 ZIP 包含 `ADMX.exe`、`README.txt` 与 `SHA256SUMS.txt`；前端和源码 sidecar 内嵌，仍需要 WebView2 Runtime。免安装包沿用 `%LOCALAPPDATA%` 数据目录；验证时使用 scratch 内隔离数据和独立管道，包内不带用户配置。多个路径共用单实例锁，更新验证必须核对实际运行 EXE 路径，避免第二次启动仅唤醒旧窗口。
- 右侧插件面板与浏览器随 `src/` 和 Go 宿主内嵌；Windows 使用独立 WebView2 原生子视图，支持多标签真实网页交互，自动化共用可见标签，没有 Node/Playwright 运行时依赖。具体边界见 [embedded-browser-workspace.md](embedded-browser-workspace.md)。若已有程序运行在 `build/bin` 下，Wails `-clean` 会清空该目录；验证应临时指定独立 `build:dir` 并恢复配置，保护旧运行包。
- `desktop-go/frontend/` 的 Vue 3 验证页仍保留在仓库（类型检查照跑），但不再进入打包链路；打包使用 `src/` 业务界面。
- 历史 `src-tauri/` bundle 规则、Linux deb/AppImage 依赖和旧 sidecar 路径不属于当前 Go 构建链；迁移未完成前保留作参考，不由新入口调用。
- `doc/admx-server-baseline.json` 是旧官方二进制历史快照，不代表当前源码 Agent server 的构建或安装证据；当前桌面构建仅依赖 `server/` 与 Go module 文件。
