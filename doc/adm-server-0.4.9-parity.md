# ADMX 源码 Agent server 与原版 admAgent 0.4.9 对齐记录

> 范围：`server/` 的 Agent 功能、HTTP/SSE 契约、工具目录与关键运行时行为。
> **明确排除**：llama.cpp、模型下载、`llama-server` 拉起与 local provider 自动发现。
> 原版程序只在隔离目录、禁用遥测、假 LLM 的条件下启动；不读取用户真实配置。

## 1. 比较对象与基线

| 项目 | 值 |
| --- | --- |
| 源码 | `server/`（独立模块 `github.com/ily55421/adm/server`） |
| 原版 | `adm-binaries/admAgent_0.4.9_Windows_x86_64/admAgent_0.4.9_Windows_x86_64/admAgent.exe` |
| 文件大小 | 57,504,768 字节 |
| SHA-256 | `AAFFA5ABED22E10F960AB3D539D16C6708FB2F26C2A21C136ED378380C3A6282` |
| Go / 模块 | `go1.26.4` / `github.com/admAgent/admAgent v0.4.9+dirty` |
| revision | `690dd17888b497e165d7c44ee445fbac2034538c` |
| vcs.time | `2026-12-02T03:25:04Z` |
| 源码侧版本标识 | `0.4.9-admx.1`（身份字段，差分白名单） |

历史 `0.4.7` 对齐记录见 [`adm-server-embedded-parity.md`](adm-server-embedded-parity.md)。本轮在其基础上重新对 `0.4.9` 取证，不沿用旧版差分结论。

## 2. 差分基座

- [`server/parity_test.go`](../server/parity_test.go)：同一套 82 步 HTTP 场景分别打原版与进程内源码 server。
- [`scripts/parity/capture-parity.ps1`](../scripts/parity/capture-parity.ps1)：默认锁定本仓库 `0.4.9` EXE，校验文件存在，隔离 `LOCALAPPDATA`/`HOME`/`ADMAGENT_GLOBAL_DATA`，禁用遥测，失败时传播非零退出码。
- [`scripts/parity/update-0.4.9-contracts.py`](../scripts/parity/update-0.4.9-contracts.py)：从 fake LLM 抓包生成版本化工具目录与系统提示词模板。
- 运行时取证：`scripts/parity/capture-runtime-contract.ps1`、`capture-tool-behavior.ps1`、`fake-llm-server.js`。

早期基础 HTTP 实现曾得到 `steps=82 differences=0 order-only=4 whitelisted=2`。本轮深层改动后已用隔离原版、fake LLM 和固定 `parity-local-only` 配置重跑：

```text
steps=82 differences=0 order-only=4 whitelisted=2
```

本轮 `order-only` 为 `messages`、`workspace_create`、`workspace_get`、`workspaces_list` 的键序/空白差异；白名单为 `config`（原版全局配置重复合并放大 `args/skills_paths`）与 `version`（ADMX 身份字段）。该 HTTP 结果只证明这些公开场景通过，不证明八项深层内部实现完全等价。

## 3. 本轮已对齐

### 3.1 HTTP、日志与配置

- `GET /v1/health` 返回 `boot`、`desktop_log`、`log_file`、`log_level`、`payload_enabled`、`pid`、`proc_start_token`、`role`、`schema_version`、`writer_health`。
- 新增 `POST /v1/log/level`：支持 `DEBUG/INFO/WARN/ERROR`，非法值 400 `invalid level`，非 POST 为纯文本 405。
- 新增 `POST /v1/log/source`：请求结构为 `{desktop_log,boot,schema}`，要求 `schema=1` 且文件名为 `adm-desktop.jsonl`。
- 日志过滤改为四档阈值；`set_debug_logging` 与 `/v1/log/level` 共用同一状态。
- 新增 workspace `POST /config/reload`：重建配置存储、更新 coordinator、广播 `config_changed`。
- LSP doctor 的 PATH 保留尾部空项；Swagger UI 空白与原版逐字节一致。

### 3.2 工具目录

`toolcatalogue.json` 已由 0.4.9 真实主请求重新生成，仍为 26 个工具，名称与顺序不变，但 schema/描述已更新：

- `admAgent_logs`：改为 `since/level/evt/session/run/turn/source/workspace/format/lines`，默认 50 条、上限 100，支持 compact/json。
- `write`：新增 `overwrite`，仅用于无法完整 `view` 的既有文件。
- `job_output`：新增 `timeout_seconds`（0–300），保留旧 `timeout` 兼容。
- `multiedit`：目录 schema 收紧为 `edits[]`；运行时继续接受旧版单条 `old_string/new_string` 形状，避免破坏既有调用方。
- 其余工具描述与 0.4.9 请求体一致，模型名继续使用 `{{model}}` 占位符。

### 3.3 Agent 运行时

- 系统提示词改为 0.4.9 模板（约 13K 字符），动态渲染工作目录、git 状态、日期、项目树、skills XML 与决策契约。
- 主请求注入原版 todo reminder，顺序为 `system → reminder → user/history`。
- 主请求前发送 Rail 3 归档查询改写请求（`temperature=0.2`、`max_tokens=256`）。
- 历史原版行为是模型只回文本不调用工具时追加 nudge，最多两次；当前 ADMX 源码已移除该通用条件，正常文本回答直接结束，避免把问答与纯推理误判为任务中断。这是明确的体验修正，详见 [source-agent-server.md](source-agent-server.md#正常回答的结束判定)。
- 修复同一 SSE chunk 包含多个 tool call 时只保留最后一个的问题。
- 发送前估算固定前缀与工作历史 token，超窗口时在 Agent 运行中触发自动摘要压缩；手动 `/summarize` 的忙状态语义保持不变。
- 取消/流式错误也会完成 assistant 消息的 `finish` part 与落库，不再留下永久未完成消息。
- `edit/multiedit` 增加完整读取守卫；`write(overwrite=true)` 可显式绕过既有文件完整读取门槛。
- 主模型、摘要、标题、视觉与子 Agent 请求统一应用 `agent_proxy` / `options.proxy`。
- hooks 环境补齐 `TOOL_INPUT_COMMAND`、`TOOL_INPUT_FILE_PATH`（及 `ADMAGENT_` 别名）。

## 4. 验证入口

```powershell
Push-Location .\server
go test ./... -count=1
Pop-Location

pwsh -NoProfile -File .\scripts\parity\capture-parity.ps1
```

新增回归覆盖：

- `server/parity_049_test.go`：health/log 控制、系统提示词、write/edit 守卫、`timeout_seconds`、单 chunk 多工具调用、日志 compact 输出、Rail 3 + todo reminder 运行时契约；正常回答只发一次主请求。
- `server/tools_test.go`：0.4.9 前缀基线（原版同场景也会超过 9400 并记录告警）。
- `server/attachments_test.go`、`server/server_test.go`、`server/hooks_test.go`：查询改写与主请求序列；`server/agent_completion_test.go` 验证正常回答不再注入无工具 nudge。

## 5. 八项深层对齐状态（不能用 HTTP 差分替代）

以下状态依据本轮源码改动、本地隔离测试和原版 0.4.9 scratch 实验记录；不代表全部功能已与原版内部实现等价。

1. **项目记忆跨会话同步：部分实现并已加本地测试。** 压缩时把 durable constraint/decision 合并到 `<data_directory>/project_memory.json`，`project_memory_sync=false` 暂停写入但继续注入已有内容；原版 fake-LLM 抓包验证句子抽取、`source/salience` 与记忆提示词片段。四次隔离 8 轮原版采样中，数组顺序至少出现两种排列；源码当前旧项保留、按提取顺序追加新项，不伪造稳定排序契约。原版完整去重、淘汰、手工编辑并发及进程间写入语义仍未逐项对拍。
2. **实体/ngram、RRF、`RecallStrict`、被动召回：部分实现并完成一组原版行为对拍。** active `recall` 查询现启用 strict 过滤；严格词项把连续汉字生成 bigram、拉丁/数字标识符作为完整 token，避免中英混合边界产生偶然 bigram；单实体 query 保留实体命中。原版/source 使用同一 8 轮归档 fixture（range #1..#19 内容一致）：对未归档的 `CedarGateway connection timeout...` 查询，两侧 active 与 passive 都只命中 #8 `QuartzWorker timeout`；对 live summary 已覆盖的 `CedarGateway retries...`，两侧 active 均无结果。passive 仍不等价：原版 Rail 3 在第二种 query 下返回弱相关片段，源码 strict 后回退到当前 RRF 仍选出不同条目/顺序。该实现不是原版 `EntityNgramIndex`，实体切分、索引、融合权重与 passive 回退仍待深入对拍。
3. **MCP streamable HTTP/SSE：实现并通过 loopback 协议测试。** 覆盖会话/协议头、JSON 与 SSE POST、GET SSE/事件续传、DELETE、legacy SSE endpoint、并发 ID、取消与超时；尚未用原版客户端/服务器对同一 fixture 做协议逐字段差分。
4. **`lsp_rename` / `lsp_replace_symbol`：编辑内核实现并通过本地测试，注册条件未完成。** WorkspaceEdit 支持 UTF-16 范围、重叠拒绝、路径守卫及原子单文件写；隔离原版在假 LSP 已就绪且 `auto_lsp=true/false` 两种情况下，主请求仍观察到默认 26 工具，均未包含这两个工具。注册条件/schema 尚未查明，因此没有修改默认工具表，也不能声称注册对齐。
5. **`BackendPool`：未完成。** 已从原版隔离 `/v1/config` 样本确认 `local/localModel` 的默认 provider 形状并补入本地表示；但原版池的候选分组、round-robin、fallback 判定、刷新/失败语义均未复刻。静态符号仅证明这些函数存在，不构成行为证据；local provider 自动发现仍按范围排除。
6. **日志 `evt` / `t_<trace>`：结构化读写/过滤有本地测试，完整语义未完成。** reader 保留 0.4.9 顶层字段与任意事件字段；`evt` 只按 event exact/glob，trace 不再由 session ID 伪造，payload 默认排除、panic 输出摘要。Agent 轮开始/结束已发结构化事件，但整套原版事件名、trace 生命周期、source 集合、字段脱敏/缺失源统计仍未逐事件对拍。
7. **undo 原子索引/崩溃恢复：实现并通过本地并发/损坏恢复测试。** 同目录原子写、备份、受验证的 ref 恢复、workspace/dataDir 共享锁、恢复成功后再删 ref 已落地；仍需用原版 0.4.9 磁盘故障注入对拍格式与崩溃窗口。
8. **复杂工作区系统提示词：主要动态内容已逐项对拍，顺序边界仍未完全等价。** 已修复 Windows embed 模板的 CRLF 膨胀，覆盖项目树固定说明/深度 3 树、目录展开、默认与显式 context、memory/skills、路径规范化及 UTF-8 字节上限。单轮原版与源码实际 LLM system request 在路径归一化后 14,227 字符逐字符一致；8 轮首请求除 context 文件块次序外内容相同，原版该顺序跨运行变化，源码保持确定性遍历，不伪造不稳定排序。跨平台路径、skills 冲突/多路径优先级、树上限边界仍需更多 fixture。

### 本轮验证状态

- 最新全量质量门：`go test ./... -count=1`、`go vet ./...`、`go build ./...`、`go test -race ./... -count=1` 均通过；提示词、记忆、召回、MCP、undo、日志、BackendPool 默认形状与 LSP 编辑内核均有本地回归。
- 最新 HTTP 差分：`steps=82 differences=0 order-only=4 whitelisted=2`。fake LLM 的 8 轮原版/源码捕获均为 27 个模型请求、26 个工具；项目记忆顺序及原版 context 文件顺序跨运行变化，不以单次样本推断固定顺序。
- 召回深层探针：原版与源码对同一 8 轮 fixture 的 range #1..#19 归档内容一致。未归档的 CedarGateway timeout 查询，两侧 active recall 与 passive block 都命中 #8 QuartzWorker timeout；summary 已覆盖的 CedarGateway retries 查询，两侧 active recall 均无结果。Passive fallback 仍不同：原版返回 #3/#1/#7/#5/#11/#9 等弱相关片段，源码 strict 后回退 RRF 返回 #1/#5/#9/#13/#17/#16；不能宣称 Rail 3 排名等价。
- 明确排除：llama.cpp、模型下载、`llama-server` 与 local provider 自动发现。
