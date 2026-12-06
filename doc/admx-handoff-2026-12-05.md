# ADMX 项目交接文档（2026-12-05）

> 工作区：`D:\code\adm`。交接会话：`5fd17860-b71a-4ba3-ab26-bd3ff229a987`。
> 本文汇总本会话的研究、长会话渲染、原生内嵌浏览器和服务端可靠性工作。后续已完成最新服务端源码的桌面包构建、真实供应商采样、默认策略收紧、F6 准入、确切 EXE 隔离实机验证和免安装 ZIP 交付。
> 测试结果按阶段记录；2026-12-05 后续交付复验结果见“后续交付”和“P2 真实采样与最终交付”小节。

## Goal

完成 StepCode/Croli 调研、ADMX 长会话渲染优化、Windows 真实 WebView2 内嵌浏览器及免安装包交付，并按服务端性能方案 v2 完善流观测、超时、安全重试、保存失败处理和编码性能，完成对应测试与文档。

当前目标均已完成。最新服务端功能已进入 `ADMX-reliability-p2-windows-amd64` 桌面包；真实供应商采样、生产默认值调整和 F6 已实施并验证。仅提交/推送仍需用户明确授权。

## Constraints & Preferences

- 使用中文沟通，已授权的常规实现和验证直接完成；不要反复询问是否开始或继续。
- Windows PowerShell 7；使用 `pnpm`、Go `1.26.4`、Wails `v2.17.1`。
- 当前桌面构建入口为 `cmd/build/` + `desktop-go/`，完整业务界面为 `src/` 静态 ESM，Agent 源码为 `server/`。`desktop/` 冻结，不构建、不修复，也不切回 Tauri/Rust。
- 保留所有既有未提交修改、未跟踪文件、历史包和正常运行实例。本会话未提交、未推送，也未覆盖用户安装目录。
- 测试默认使用合成工作区和假供应商；真实供应商采样仅在用户明确授权后使用隔离配置，临时脚本、日志、profile、缓存只放项目 `Temp/` 或当次会话 `$env:PI_SCRATCH_DIR`。不得读取真实账户或用户配置做未授权测试。
- 代码行为变化同步更新对应文档；映射见 [conventions.md](D:/code/adm/doc/conventions.md)。历史方案保留原设计状态，实际行为写主题文档或实施记录。
- 只报告实际执行的检查；分别记录源码测试、业务模板 mock、独立 WebView2 集成和确切 EXE 实机验证的范围。
- 本轮服务端已完成一次只读审查，三个确定问题均修复并回归。没有待处理的审查结论，不需要重复开展无具体目标的全面审查。

## Progress

### Done

- [x] **StepCode/Croli 研究**：StepCode 为 Electron shell + Web/React client；Croli 检查到 Next/Web、Browser、computer-use、Playwright 子集及相关设置路由。静态关键词未被当作运行能力证明，文件厂商元数据未被当作产品归属证明。详见 [研究记录](D:/code/adm/doc/agent-browser-and-render-research.md)。
- [x] **长会话真实业务模板优化**：按消息对象身份复用历史轮次、指标和 DOM，保留等长替换、会话切换、模式变化、运行计时、撤销及选区行为。2000 条消息末条更新 median 从 `121.0ms` 降至 `3.8ms`，P95 从 `145.1ms` 降至 `5.5ms`；该基准包含渲染/布局，不包含网络或数据库。
- [x] **真实 WebView2 内嵌浏览器**：专用 STA、Windows 消息循环、原生子 HWND、每工作区独立 profile、每标签独立 Controller/Core；实现多标签、历史导航、本地文件、popup/opener、查找、缩放、devtools 和同一可见页自动化。完成隔离、迟到响应、关闭清理、遮挡和快捷键焦点修复。详见 [浏览器契约与实机记录](D:/code/adm/doc/embedded-browser-workspace.md)。
- [x] **浏览器阶段交付**：确切生产 EXE 通过中文输入、Ctrl+L/F/T/W、历史、popup、iframe、Shadow DOM、滚轮、同页填表/读取/控制台、遮挡、最大化及本地 SVG 连续渲染验证；完成 Windows 免安装 ZIP，解压逐项校验通过。
- [x] **F0–F3 流可靠性**：落地首事件/事件间隔/终态观测、响应头与首事件/停滞超时、兼容/严格 EOF、结构化错误分类和单层安全重试。真实采样后默认 30s/60s/30s、严格终态开启、暂态重试 1；失败尝试保留 `superseded` 审计历史并退出模型上下文。
- [x] **F5 保存失败与前端收尾**：`FinishMessage()` 返回错误，最终 parts→完成时间→快照→完成事件；checkpoint 连续失败保留降级标记。最终保存失败仍精确收尾，前端保留当前回复并提示复制，Store 防止在途迟到刷新覆盖。截断或未记录的工具调用不执行，模型历史过滤无结果的悬空调用。
- [x] **F4 编码性能**：先测量再将累计消息编码移至 flush，Update 冻结独立值。保留首片、60ms 合并、900ms checkpoint 和 Close 同步尾片。完整矩阵耗时改善 `3.1–159.5` 倍；含实际文本累加与 SSE 写出的 128K/16B 组件基准 median 为 `1.181s→0.369s`，不代表整个模型请求提速。
- [x] **F7 实时帧契约**：完整消息快照更新可合并；最终更新、权限、错误及完成事件不合并。慢订阅断开后依靠快照恢复。
- [x] **文档与检查**：同步服务端、API、前端约定、差分边界及索引；最新源码通过下表检查。实施细节见 [服务端实施记录](D:/code/adm/doc/step-code-admx-server-performance-implementation.md)。

| 已执行检查 | 结果与证明范围 |
| --- | --- |
| `server/`：`go test ./... -count=1 -timeout=180s` | 通过，`61.167s`；最新服务端源码全量 |
| `server/`：`go test -race ./... -count=1 -timeout=240s` | 通过，`71.983s` |
| `server/`：`go vet ./...` | 通过 |
| 真实 `src/` 业务模板浏览器回归 | `105/105`：Redesign 28、Performance 4、Plugin 67、Reliability 6；合成数据与 IPC mock |
| `pnpm typecheck` | 通过；检查 Vue 宿主验证页，不替代实际业务模板检查 |
| 修改 JS 的 `node --check` | `sse.js`、`store.js`、`agent-ui-regression.mjs` 通过 |
| Go 格式、`git diff --check` | 通过；CRLF→LF 提示不是 diff 错误 |
| 独立 sidecar 编译 | Go 1.26.4、Windows amd64、`CGO_ENABLED=0`、`-trimpath`，通过；未部署到正常实例 |
| 浏览器阶段宿主与原生集成 | 宿主全量、相关 race、独立 WebView2 集成及生产构建通过；该阶段业务模板为 `99/99` |
| 浏览器阶段确切 EXE 实机与 ZIP | 已验证，EXE/ZIP 身份见后文；尚未包含后续服务端可靠性改动 |

生成本文时重新核对：三份关键产物大小与 SHA256 均和实施记录一致；无运行中的委派；测试端口 `19486/19487` 均无监听。

### 后续交付（2026-12-05）

- 新 EXE：`desktop-go/build/bin/ADMX-reliability-windows-amd64/ADMX.exe`，31,788,032 字节，SHA-256 `CBB2171E0AE052830749E0FF1FAA31811E4DC1054BD049BC67C240BDCB0CF02A`。
- 新 ZIP：`desktop-go/build/bin/ADMX-reliability-windows-amd64.zip`，13,100,022 字节，SHA-256 `21538B93086A9A9C4FD3E986F40FD72CC64ECEA9C30583E98F7A621E827C0E28`；仅含 `ADMX.exe`、`README.txt`、`SHA256SUMS.txt`，解压逐项校验通过。
- 内嵌 sidecar SHA-256：`A168A90ED0E8B425C9A36676C6ACDDBD61C4B0418FA886D4EA9D5F46D1024401`，与独立构建产物一致。
- 服务端全量/race/vet、宿主全量/浏览器 race、Vue 类型检查、业务 JS 类型检查和 105/105 业务模板回归通过。
- 确切 EXE 在隔离目录中验证流式正文、完成收尾、SQLite 保存失败提示和原生 WebView2 页面；测试主进程、sidecar 与 fixture 均已停止。
- 新增有界 `llm.stream.finish` / `active_runs` / `queue_depth` 观测与 `scripts/analyze-llm-stream-metrics.mjs`。

### P2 真实采样与最终交付

- 授权模型：`deepseek-v4.1-flash-1017`；provider 配置仅复制到隔离测试目录，未打印或打包密钥。
- 基线 24 请求：15 完成、3 暂态失败、6 客户端 150s 超时；成功请求 TTFT P95 23.75s、事件间隔 P95 618ms。
- 默认策略与 F6 复测：24/24 完成，TTFT P99 25.894s、事件间隔 P99 582ms、准入等待 P95 18.179s。
- 默认值：响应头 30s、首事件 60s、空闲 30s、严格终态 true、暂态重试 1、限流重试 0、F6 容量 2/队列 32。
- 最终 EXE：`desktop-go/build/bin/ADMX-reliability-p2-windows-amd64/ADMX.exe`，31,795,200 字节，SHA-256 `1BC327B2813E79B9C4316AEEDCB55575B69A78EBBC5EAC392B4B985D9FCCD79D`。
- 最终 ZIP：`desktop-go/build/bin/ADMX-reliability-p2-windows-amd64.zip`，13,104,022 字节，SHA-256 `52F2FDAC822B24A9F8CF9B22361D4EEE75F67166ED99F54B54550A3D33DBE565`；根目录三文件，解压逐项校验通过。
- 内嵌 sidecar SHA-256：`3CCD15FE88186E75AC8AD0BBC7BBF3C7E793E3D9C517D71464B8688A0BB7755F`。
- P2 确切 EXE 再次通过流式正文、完成收尾、SQLite 保存失败提示和原生 WebView2 页面验证；测试进程与 fixture 已停止。

### 首屏延迟修复交付

- 根因：主请求前同步 Rail 3 查询改写约 9s，TTFT 从主请求开始计时，造成“TTFT 3s、答案约 12s 才出现”。前端 2000 消息首屏实测约 36ms，51K Markdown 约 17ms，正常渲染链路不是 9s 等待来源。
- 修复：无归档跳过 rewrite；有归档最多等待 2.5s 后回退原 prompt；新增 `pre_request_ms` / `first_reasoning_ms` / `first_tool_ms` / `first_text_ms`；assistant created 显示稳定骨架；rAF 增加 120ms 后台兜底；新增 `window.__adm_ssePerf`。
- 验证：服务端全量/race/vet、宿主/构建器、类型检查、观测脚本测试通过；业务模板 **110/110**。确切 EXE 骨架约 360.5ms，首段正文约 3.423s；无归档 `pre_request_ms` 7–10ms，未发送 rewrite；保存失败与原生浏览器验证通过。
- 最终 EXE：`desktop-go/build/bin/ADMX-firstpaint-fix-windows-amd64/ADMX.exe`，31,806,464 字节，SHA-256 `73FCB02478EC38F9CACB661FA4DF5BE5D5D7FD68605DA1C8A43D71EEC70B4930`。
- 最终 ZIP：`desktop-go/build/bin/ADMX-firstpaint-fix-windows-amd64.zip`，13,105,955 字节，SHA-256 `BF81DA63190F09EFBF56414D59982FD679E588E105FD1B12E1BA670E6AFCC4F6`；根目录三文件，解压逐项校验通过。
- 内嵌 sidecar SHA-256：`AAA572F7D2689C1F272FA9CC035DE7C1E0EFE5AE931CC53CB87991249F9BD074`。

### 推理显示与 TTFT 口径修正交付

- 根因复核：`codely-basic` 真实日志为 `pre_request_ms=40ms`、`first_reasoning_ms=13035ms`、`first_text_ms=13616ms`，13s 是模型首推理延迟；推理 part 已到达前端，但正文出现后默认折叠，骨架也没有 elapsed，造成“推理过程被吃掉”的观感。
- 修复：assistant 只要有 reasoning part 就默认保持展开，即使已输出正文或已完成；用户手动折叠仍优先。骨架显示实时 elapsed；轮级与固定底栏统一显示「推理→正文」，分别取 `first_reasoning_ms` / `first_text_ms`，旧记录回退 `ttft_ms`。
- 真实 DeepSeek 隔离实机成功样本：确切 EXE 骨架约 430.5ms 出现，首推理约 5.09s，指标显示 `4.7s→5.6s`；服务端 `pre_request_ms=9ms`、`first_reasoning_ms=4723ms`、`first_text_ms=5558ms`、`stream_outcome=complete`，结束后推理仍可见。后续供应商直连也出现超时，属于外部波动，不改写为前端失败。
- 最终 EXE：`desktop-go/build/bin/ADMX-reasoning-fix-final-v2-windows-amd64/ADMX.exe`，31,809,024 字节，SHA-256 `8D2A789153B506BE29FF13338DC00313A4BC6E6E5D2094978F22196FC196D538`。
- 最终 ZIP：`desktop-go/build/bin/ADMX-reasoning-fix-final-v2-windows-amd64.zip`，13,105,579 字节，SHA-256 `8CF5E334FC8C621B3EFC4E260946A0A3D86023185804085316A4867E1751D549`；根目录三文件，解压逐项校验通过。
- 内嵌 sidecar SHA-256：`AAA572F7D2689C1F272FA9CC035DE7C1E0EFE5AE931CC53CB87991249F9BD074`。
- 最终包合成实机：骨架 264.3ms、首推理 953.9ms、首正文 3.414s、第二段 4.648s，完成后推理仍可见；运行 sidecar 哈希与构建产物一致。
- 复验：服务端全量 58.028s、race 89.172s、vet 通过；宿主全量 3.172s、内嵌浏览器集成 6.473s、构建器 1.096s；Vue/业务 JS 类型检查、node 测试通过；业务模板回归 **114/114**（Redesign 37、Performance 4、Plugin 67、Reliability 6）。

### 可行性能优化交付（2026-12-06）

- LLM transport 启用 HTTP/2 与每 host 4 个 idle/active 连接；流式刷新默认 30ms，可用 `ADMX_STREAM_UPDATE_INTERVAL_MS` 调整为 16–250ms。
- 新增 `options.tools_minimal=off|minimal|auto` 与 `options.prefix_budget_tokens`；默认全量工具不变。minimal 工具 schema 从 6570 降至 4156 tokens，始终保留 recall。
- 128K/16B SSE 基准：60ms median 约 497.6ms，默认 30ms median 约 266.5ms；16ms 帧数更多但未显示更好吞吐，因此默认 30ms。
- 优化包：`desktop-go/build/bin/ADMX-perf-opt-windows-amd64/ADMX.exe`，31,813,632 字节，SHA-256 `462652F01771DAA56553D28AE82F3556EE7093AC96D48F8B1F81711A2675DB48`；同名 ZIP 13,108,154 字节，SHA-256 `EF70A0B7006C6EBA004B362CC4DE7BD534D65D449F74A62E23488F4E25A42DCA`。sidecar SHA-256 `08538E3A1CACBCC61E2F4CF016EF9109448BB79387C0FB6C85677EB66D376CA3`。
- 服务端全量 56.678s、race 70.738s、vet、类型检查、构建器测试通过；确切 EXE 合成实机与真实 codely-basic 端到端复验通过。

### In Progress

none。实现、采样、构建和验证均已完成；没有待等待的委派、后台测试或运行中的测试实例。

### Blocked

无实施阻塞。提交/推送未执行，需用户明确授权。

以下为已知验证边界，不应写成全部通过，也不属于本轮待续跑工作：

- `pnpm exec tsc -p jsconfig.json --noEmit` 已通过；`src/views/agent/ui.js` 的三个既有 `Element.dataset` 诊断已修复。
- 真实采样覆盖 `deepseek-v4.1-flash-1017` 的 24 个请求，不代表所有供应商、长上下文或真实用户并发分布；新 provider 仍需单独采样。
- F6 默认容量 2 基于本次采样；可用 `ADMX_LLM_MAX_CONCURRENT_REQUESTS=0` 回退，并应持续观察准入等待与失败率。
- 本轮服务端修改未重跑原版 EXE 差分，旧差分结果不能证明新分支等价。
- 已制作新的免安装 ZIP；未生成 NSIS 安装器，本机缺少 `makensis`。

## Key Decisions

| 决策 | 原因与接手时需保留的行为 |
| --- | --- |
| 使用真实原生 WebView2 主视图 | 人工与自动化操作同一可见标签，保留真实网页输入、popup 和渲染；独立 STA 维护 COM 生命周期 |
| DOM 目标先选择，再交接原生焦点 | `focus_toolbar` 通过 `PostMessageW(parent, WM_SETFOCUS)` 交接主线程焦点；执行旧 focus 前检查活动元素，避免抢回网页 |
| 先观测再收紧 | 真实采样后采用 30s/60s/30s、严格终态开启、暂态重试 1；F6 容量 2/队列 32，支持环境变量回退 |
| 协议进展与可见首字分别统计 | 工具 ID、finish、usage、DONE 可表示协议进展；TTFT 只认正文、推理和工具名称/参数 |
| 统计与日志有界 | 固定 64 桶近似 P95；不记录正文、参数、URL、密钥或高基数聚合标签 |
| 结构化分类、单层重试 | 通用类别只来自状态/code/type/网络错误链；已有输出、执行过工具或本地回调失败后禁止重放，保留 reasoning_effort 的既有窄降档特例 |
| 审计失败停止重放 | 重试先记录旧尝试及新占位；任一步持久化失败均不发送下一请求，避免无法追溯的重复执行 |
| 保存失败仍发布终态 | 不自动重试 SQLite、不把保存错误混入模型正文；发布完整内存快照和保存标记，解除界面 busy |
| 工具副作用依赖完整调用记录 | `length` 截断参数、最终落库失败不执行；后续模型历史过滤无配对结果的调用 |
| Store 保护未保存快照 | 仅跳过完成后的新刷新不足，必须同时拦住已在途的同 ID 旧快照；保护仅限当前会话内存 |
| 性能优化以实测为依据 | F4 在确认收益后实施；首次历史 DOM 创建、累计字符串拼接等仍有成本，未扩大修改范围 |
| 历史设计与实际状态分开 | v2 方案保留取证和设计时状态；以实施记录、主题文档及当前代码判断真实行为 |

## Next Steps

1. **无需续跑旧任务**：接到新需求后先阅读本文及对应主题文档，核对当前工作树；不要仅因历史记录存在“未实施”字样重做已完成内容。
2. **最新功能交付已完成**：后续新需求仍需从当前 `server/` 重编 sidecar，使用独立输出目录构建桌面包，并验证确切的新 EXE；历史包和用户数据必须保留。
3. **P2 已完成**：真实采样、默认策略和 F6 已进入最终包；接入新 provider 或长上下文场景时，先单独采样终态、TTFT、事件间隔和并发/准入等待，再决定是否调整默认值。
4. **若要求提交代码**：先按主题审查并分类工作树改动，生成提交清单与验证矩阵；获得明确授权后再提交，不自动推送。

## Critical Context

### 当前架构与文档入口

- `cmd/build/` 负责前端嵌入、Agent 编译、Wails bindings 和打包；`desktop-go/` 为新桌面宿主。
- `src/` 为实际完整业务前端，通过 `desktop-go/frontend/public/tauri-shim.js` 将 `invoke/listen` 适配到 `main.App.TauriInvoke`。`desktop-go/frontend/` 的 Vue 页是验证骨架。
- Agent 是 `server/` 源码编译的独立子进程，通过 pipe/socket 提供 HTTP/SSE。`desktop/internal/server` 仅为冻结历史参考。
- 项目记忆里“交付服务端没有本地源码”“Tauri 为当前构建主线”等条目已陈旧；以当前代码、[项目约定](D:/code/adm/doc/conventions.md)、[构建文档](D:/code/adm/doc/build-and-release.md) 和 [迁移边界](D:/code/adm/doc/go-desktop-migration-plan.md) 为准。
- 模型管理与 llama.cpp 下载、Docker 模型、iLink、自更新、LSP 一键修复、技能商店安装等尚有显式未迁移边界，不能据本会话成果宣称全部 Rust 命令已等价迁移。

### Git 状态与修改归属

交接前快照时间为 `2026-12-05T17:59:23+08:00`：

- 分支 `main`，HEAD `2e1ff37ef202703901f928a489daaa6a66647a8a`。
- 生成本文前 `git status --porcelain=v1` 共 `64` 条：`33` 个已跟踪修改路径、`31` 个未跟踪路径；暂存区为空。本文新增及索引更新之后，状态数量可能变化。
- 已有改动涉及浏览器、UI、Agent 完成语义、流式测试及 parity 等多个范围；例如 `doc/adm-server-0.4.9-parity.md`、`server/parity_049_test.go` 等也处于修改状态，不能自动归为本轮新增。
- 本次“生成交接文档”只新增本文并在 `AGENTS.md` 加索引；没有提交、推送或修改业务代码。
- 后续先用 `git status` / `git diff` 重新确认；不要用 reset/clean 或整文件还原清理这些成果。

### 服务端配置与事件契约

| 配置 | 默认 | 有效范围与作用 |
| --- | --- | --- |
| `ADMX_LLM_RESPONSE_HEADER_TIMEOUT_MS` | `0` | `0..86400000ms`，响应头等待；0 不限 |
| `ADMX_LLM_FIRST_EVENT_TIMEOUT_MS` | `0` | `0..86400000ms`，收到响应头后首有效事件；0 不限 |
| `ADMX_LLM_STREAM_IDLE_TIMEOUT_MS` | `0` | `0..86400000ms`，有效事件间隔；0 不限 |
| `ADMX_LLM_STRICT_TERMINAL` | `false` | ParseBool，开启后无终态 EOF 报 `stream_incomplete` |
| `ADMX_LLM_RETRY_TRANSIENT` | `0` | `0..10`，暂态重试，另要求严格终态 |
| `ADMX_LLM_RETRY_RATE_LIMIT` | `0` | `0..10`，限流重试，独立次数预算，另要求严格终态 |
| provider `supports_finish_reason` | 缺省等同 `true` | 只接受 JSON bool；`false` 保留已知 EOF 网关兼容 |

配置在构造客户端时读取，非法值退回默认，日志只记录配置键。`http.Client.Timeout` 保持 0，不用总请求时间截断健康生成。没有采用 Step-Code 的 300s 默认，也没有默认启用“暂态 1、限流 2”。

- `first_event_ms` 从请求开始计时，watchdog 从响应头后开始计时，两者有意不同。空行、注释、role-only、非法 JSON/usage 不续命。
- `stream_outcome` 为 `complete/truncated/failed/stalled/aborted`；`terminal_signal` 可为 `done/finish_reason/eof_only/error_chunk/timeout/cancel/none`。父取消优先且不计错误类别。
- `LLMError` 按状态、精确 code/type、网络链分类；额度/认证/无效请求不重试。错误 message 不用于通用类别猜测。
- 通用重试等待可取消；服务端等待头优先，否则指数退避加 jitter；单次等待上限 60s，安排后续重试受 120s 累计预算约束。
- `run_complete` 新增可选 `error_kind/incomplete_reason/persist_error/persist_degraded`。`persist_error` 不阻止解除运行；仅降级且最终成功显示恢复提示。
- 前端 `store.js` 的 `_persistError` 防同会话、同 ID 迟到刷新覆盖；切会话或重启不保证恢复未保存内容。该标记不发送给模型。
- 调试优先看 `evt=llm.stream.finish`、`evt=llm.retry`、`evt=message.persist.failure`；日志目录与 JSONL 契约见项目约定，不向日志加入正文或凭据。

### 主要代码与文档落点

| 范围 | 接手入口 |
| --- | --- |
| 流策略与指标 | `server/llm_stream_policy.go`、`server/llm.go`、`server/request_metrics.go`、`server/config.go` |
| 错误分类与重试 | `server/llm_error.go`、`server/llm_retry_policy.go`、`server/agent.go` |
| 持久化与历史过滤 | `server/message_persistence.go`、`server/store.go`、`server/agent.go`、`server/summarize.go`、`server/proto.go` |
| 流更新编码 | `server/stream_updates.go`、`server/stream_updates_test.go`、`server/stream_updates_bench_test.go` |
| 可靠性回归 | `server/llm_stream_policy_test.go`、`server/llm_error_kind_test.go`、`server/llm_retry_policy_test.go`、`server/agent_reliability_test.go` |
| 前端保存失败 | `src/views/agent/sse.js`、`src/views/agent/store.js`、`scripts/agent-ui-regression.mjs` |
| 长会话渲染 | `src/views/agent/render.js`、`src/views/agent/template.js` 及业务模板回归 |
| 原生浏览器 | `desktop-go/browser_workspace*.go`、`browser_native*.go`、`browser_automation*.go`、`instance_scope*.go` |
| 浏览器前端 | `src/views/agent/browser.js`、`browser_template.js`、`plugin_panel.js`、`plugin_styles.js`、`layout.js` |
| 服务端实际行为 | [source-agent-server.md](D:/code/adm/doc/source-agent-server.md)、[server-api.md](D:/code/adm/doc/server-api.md) |
| 前端约定与差分边界 | [frontend-agent-conventions.md](D:/code/adm/doc/frontend-agent-conventions.md)、[adm-server-embedded-parity.md](D:/code/adm/doc/adm-server-embedded-parity.md) |
| 原方案与实施状态 | [v2 方案](D:/code/adm/doc/step-code-admx-server-performance-plan-v2.md)、[实施记录](D:/code/adm/doc/step-code-admx-server-performance-implementation.md) |

### 原生浏览器能力与防坑

- `browser_workspace` 提供标签、导航、布局、焦点、文件和系统外开动作；`browser_automation` 提供 `start/status/navigate/read/screenshot/console/click/fill/stop`，作用于同一个原生标签。
- 最多同时打开 3 个工作区，每区 8 标签，总计 16；profile 位于应用数据 `browser/<workspace 摘要>/`。网页不注入 Wails/Tauri 桥，关闭 WebMessage/HostObjects，不开放远程 CDP。
- 操作 25s；selector 1024 UTF-8 字节，输入 16384，正文 16000，元素 80，console 100 条，PNG 最大 6MiB。CSS 工具主要面向主文档；iframe/Shadow DOM 人工交互已验，不能宣称通用自动化定位已覆盖。
- 当前浏览器自动化是桌面固定 IPC，尚未注册为 Agent server 的模型工具；不提供完整 Playwright、扩展市场或同步能力。
- 界面遮挡/隐藏需同步原生子 HWND；布局 sequence、导航 ID 和操作 epoch 用于丢弃迟到结果，后续修改不能移除这些保护。
- 实机测试设置 `ADMX_TEST_INSTANCE` 并隔离配置、数据、profile、锁及 pipe；没有该变量时保持正常命名契约。
- 历史正常实例 PID 为 `70544`，当时验证保留。生成本文时该 PID 已不存在；不要将历史 PID 当成当前进程身份，也不要据此关闭其他实例。
- 从普通 Agent shell `Start-Process` 启动的 GUI 可能被命令进程树回收；需要跨命令存活的实机验证使用 `Invoke-CimMethod Win32_Process Create` 分离启动，并保留测试隔离。
- UIA 的 `MainWindowHandle` 可能指向隐藏窗口；真实界面应通过 EnumWindows/类名定位，不能只凭隐藏窗口无子元素判断 UI 未加载。

### 关键产物身份

下表三份产物在生成本文时重新计算 SHA256，均与此前记录一致：

| 产物 | 路径与大小 | SHA256 |
| --- | --- | --- |
| 已实机验证的内嵌浏览器 EXE | `D:\code\adm\desktop-go\build\bin\ADMX-embedded-browser-windows-amd64\ADMX.exe`；`31,711,744` 字节 | `91D6735A5768A3037DBDED07962D5F2D0035D53474979880727C18829F55C1A4` |
| 已交付的浏览器免安装 ZIP | `D:\code\adm\desktop-go\build\bin\ADMX-embedded-browser-windows-amd64.zip`；`13,330,519` 字节 | `79843E338407D10EA243D73AA876BCBA79CD14CCD1787B7FBB1888EB40BEB618` |
| 最新服务端独立编译验证产物 | `C:\Users\dds\.pi-desktop\scratch\5fd17860-b71a-4ba3-ab26-bd3ff229a987\admxAgent-reliability.exe`；`20,979,712` 字节 | `D4BEA886CB059A6D58C991F185C8E5067F2F37BB61F1A2E25F5EA28E600D4BB2` |

浏览器包版本为 `0.8.5`，成员仅 `ADMX.exe`、`README.txt`、`SHA256SUMS.txt`；依赖 Windows WebView2 Runtime。免安装不表示数据随包，正常数据仍使用应用数据目录及 home。最新服务端 sidecar 只是编译验证，尚未部署或合入新的桌面包。

旧 `ADMX-browser-panel-windows-amd64/` 和同名 ZIP 为首版历史包，仍保留；最新原生浏览器包名称是 `ADMX-embedded-browser-windows-amd64`。不要将两者混淆。

### 复测入口与临时资料

后续只有在代码变化或新需求要求时复测。以下为入口，不表示生成交接文档时再次执行过：

```powershell
# 从项目根运行；使用后续会话自身的 scratch，勿继续向旧会话目录写文件。
$taskProjectRoot = (Get-Location).Path
$env:TEMP = $env:PI_SCRATCH_DIR
$env:TMP = $env:PI_SCRATCH_DIR
$env:GOTMPDIR = $env:PI_SCRATCH_DIR
$env:GOCACHE = Join-Path $taskProjectRoot 'Temp\cache\go'
$env:GOMODCACHE = Join-Path $taskProjectRoot 'Temp\cache\go-mod'
$env:GOTOOLCHAIN = 'go1.26.4'
$env:npm_config_cache = Join-Path $taskProjectRoot 'Temp\cache\npm'
$env:ADMAGENT_LOG_DIR = Join-Path $env:PI_SCRATCH_DIR 'server-validation-logs'

Push-Location .\server
try {
    go test ./... -count=1 -timeout=180s
    if ($LASTEXITCODE -ne 0) { throw '服务端全量测试失败' }
    go test -race ./... -count=1 -timeout=240s
    if ($LASTEXITCODE -ne 0) { throw '服务端 race 测试失败' }
    go vet ./...
    if ($LASTEXITCODE -ne 0) { throw '服务端 vet 失败' }
} finally {
    Pop-Location
}

pnpm typecheck
if ($LASTEXITCODE -ne 0) { throw 'Vue 验证页类型检查失败' }
# 浏览器模板回归脚本启动夹具服务；需在浏览器中执行并核对四组结果，结束后停止服务。
node scripts/agent-ui-regression.mjs
```

- 模板回归函数：`runAgentRedesignRegressions()`、`runAgentPerformanceRegressions()`、`runAgentPluginRegressions()`、`runAgentReliabilityRegressions()`。只启动脚本不等于完成 `105/105`。
- 桌面/原生集成入口见浏览器文档；真实 WebView2 集成通过 `ADMX_EMBEDDED_BROWSER_TEST=1` 显式启用。打包入口为 `pnpm desktop:build:windows`，生成 NSIS 还要求 `makensis`；使用独立输出目录的具体构建步骤先读构建文档。
- 原始 F4 报告位于旧会话 scratch 的 `f4-stream-updates-report.md`，同目录 `f4-` 前缀文件为 benchmark/profile。会话 scratch 随会话清理，长期数值证据已写入服务端实施记录，不能把临时文件视为永久交付物。
- 浏览器实机截图位于项目 `Temp/out/embedded-browser-validation/native-svg-window.png`、`native-interaction-window.png`；临时夹具、启动脚本及测试配置在旧会话 scratch 的 `embedded-browser-validation/`。
- 旧 `native-browser-continuation.md` 为交付前快照，其中“焦点待验/尚未打包”已过时。
- 故障测试曾因假服务器未消费 POST body 卡在 `httptest.Server.Close`，夹具修复为先 `io.Copy(io.Discard, r.Body)` 后处理，再次全量通过；不要把早期夹具超时当成仍存在的生产泄漏。
- 历史作业列表保留失败/停止记录；应以随后已通过的最终全量及实施记录为准。当前没有待等待的任务，不要重复等待旧 job。

<read-files>
AGENTS.md
doc/conventions.md
doc/step-code-admx-server-performance-implementation.md
doc/embedded-browser-workspace.md
doc/agent-browser-and-render-research.md
</read-files>

<modified-files>
doc/admx-handoff-2026-12-05.md
AGENTS.md
</modified-files>

文件标签记录本次生成交接文档直接查阅与修改的项目文件；此前开发的主要落点见“主要代码与文档落点”，不是对整个工作树的修改归属声明。
