# ADMX 源码 Agent 服务端

> ADMX 0.8.5 的桌面安装包从本仓库 `server/` 编译 Go 服务端 sidecar。本文记录与桌面体验优化直接相关的契约及验证入口；原 `adm-binaries` 官方 EXE 基线见历史快照，不代表本版源码构建。

## 构建与运行

- Go 模块在 `server/`；入口为 `server/cmd/admAgent`。`scripts/build-agent-server.mjs` 从 Tauri 提供的 target triple 派生 GOOS/GOARCH，设置 `CGO_ENABLED=0`，输出 `src-tauri/binaries/admxAgent-<target-triple>[.exe]`。
- Tauri `beforeDevCommand` / `beforeBuildCommand` 自动运行该脚本，`bundle.externalBin` 将其打包为运行时 `admxAgent` 子进程。Rust 显式设置 `ADMAGENT_PIPE` 与 `ADMAGENT_GLOBAL_DATA`，HTTP API 和 SSE 仍通过既有本地 pipe/socket 代理；这不是官方预编译服务，也不是取消独立服务进程。
- 回归：在 `server/` 执行 `go test ./... -count=1`；前端变更执行 `pnpm typecheck`。

## 0.4.9 原版对齐基线

- 当前源码 server 以 `adm-binaries/.../admAgent_0.4.9_Windows_x86_64/admAgent.exe`（`v0.4.9+dirty`，revision `690dd178`）为对齐目标；llama.cpp 部分排除。
- 最新 82 步隔离 HTTP 差分为 `differences=0 order-only=4 whitelisted=2`；它只覆盖公开场景，不证明内部能力等价。详见 [`adm-server-0.4.9-parity.md`](adm-server-0.4.9-parity.md)。
- 工具目录与 system prompt 模板由 0.4.9 fake LLM 抓包生成；单轮请求的完整 system content 在路径归一化后与原版 14,227 字符逐字符一致。8 轮两侧均为 27 个模型请求/26 个工具；原版 context 文件及 durable memory 数组顺序跨运行会变化，源码不假定其固定顺序。主请求包含 Rail 3 查询改写、todo reminder 与无工具 nudge。
- `health`、`/v1/log/level`、`/v1/log/source`、workspace `config/reload` 已对齐；`write.overwrite`、`job_output.timeout_seconds`、`edit/multiedit` 读取守卫与 LLM 代理已接入。
- 深层能力的对照、测试与剩余差异以 [`adm-server-0.4.9-parity.md`](adm-server-0.4.9-parity.md) §5 为准。

## 结构化日志与 `admAgent_logs`

- 服务端日志路径为 `%LOCALAPPDATA%\\ADMX\\adm-server.jsonl`（非 Windows 为 `~/.local/share/admx/adm-server.jsonl`），绝对路径 `ADMAGENT_LOG_DIR` 可覆盖目录；桌面源路径由 `ADMAGENT_DESKTOP_LOG` 提供。日志跨重启追加，单文件 20 MiB，轮转 `.1/.2`，日志级别由 `/v1/log/level` 与 control 命令共同控制。
- 原版 0.4.9 JSONL 的核心字段为 `boot/comp/evt/lvl/msg/origin/pid/proc/seq/src/ts/ts_ms/v`，请求/会话/轮次关联放在 `trace` 对象。源码日志模型可读写这些字段并保留额外事件字段；Agent turn 起止已用独立 `t_<uuid>` trace 写入。
- `admAgent_logs` 支持事件名 exact/glob（只匹配 `evt`）、session/run/turn/workspace、level、since 和来源过滤；默认隐藏 raw/payload，panic 只输出摘要。默认 50 条、上限 100；详细边界与尚未逐事件对拍部分见 parity 文档 §5。

## 召回索引与手动摘要忙状态

- 归档编号持久化于 `messages.recall_turn` 与 `recall_counters`；首次 recall 惰性读取压缩消息。相同绝对数据库路径与 session ID 的并发召回共享索引租约；读取失败不缓存，下次请求可重试；最后租约释放后移除索引正文。
- active `recall(query)` 使用 strict overlap 与 live-summary 去重；混合中英文查询只在连续汉字片段内生成 bigram，避免中英边界伪命中。passive recall 以 strict 结果优先、无 strict hit 时回退 RRF，仍与原版 Rail 3 的弱相关回退结果不同；同一隔离 8 轮 fixture 的详细对拍见 [`adm-server-0.4.9-parity.md`](adm-server-0.4.9-parity.md) §5。
- 归档、删除、撤销和 Store.Close 与召回加载通过写锁协调并使缓存失效；仍持有的旧租约可以完成读取，但不能摘除替代快照。旧数据库中已压缩且尚无编号的原始消息会按既有顺序补号；删除不回收历史编号，关闭再打开保持编号连续。
- 会话列表的 `is_busy` 同时反映 Agent 运行和手动 summarize，供桌面工作区 SSE 空闲回收判断，避免摘要运行中被误判为空闲。

## 配置与工作区

- `ConfigStore` 每次读取实际文件字节并刷新进程内副本，避免同长度、同文件系统时间戳粒度内的外部改写命中旧缓存；返回副本供调用方解码，避免调用方修改污染缓存。JSON 序列化字节与现有文件相同时跳过原子替换。
- `coordinator.Init` / `Update` 可重复调用，不重复创建 coordinator；每轮仍读取最新配置。
- 全局配置使用 ADMX 专属数据目录，工作区数据库位于 `<workdir>/.admx/admx.db`。覆盖升级时不得把旧官方二进制侧的数据迁移状态冒充成本版验证；旧 `.admAgent/admAgent.db` 迁移和配置保留需针对目标安装实例实际验证。

## 首轮标题生成不阻塞主对话

- 新会话首条消息仍立即保存基于提示词的兜底标题；模型生成标题在独立后台任务中执行，不再串行挡住主 Agent 请求。标题请求有 30 秒上限，失败时保留兜底标题。
- 标题结果通过 `UPDATE ... WHERE title = <兜底标题>` 原子条件写入；如果用户在请求期间手动重命名，会保留用户标题，不被迟到的模型结果覆盖。
- 标题请求与主对话共用本工作区自带的源码 sidecar，但互不等待；标题慢或挂起不能阻止主轮输出、工具调用和 `run_complete`。

## 流式消息即时发布

- `agent.go` 将 SSE 更新与数据库落盘分开：首个正文/推理/工具参数片段立即发布，后续使用 `streamUpdates` 在约 60ms 窗口合并并尾随冲刷；模型在最后一片后暂停时也会更新界面。SQLite 中间保存仍按约 900ms 节流，流结束、错误和取消照常保存终态；读消息快照不代替实时事件。
- 工具参数生成期间创建同一个 `tool_call` part 并显示 `finished:false`，定型后覆盖该 part；首片显示 ID 稳定，实际执行使用供应商完整分段 ID（缺失时使用生成 ID），工具参数与执行顺序保持原契约。
- 合并器在流回调线程序列化不可变快照，定时器不读仍在修改的 map；`Close` 在 finish / run_complete 前同步冲刷并停止，终态之后不能出现旧增量。Broker 入队前也序列化 payload，防止异步编码与流回调并发读写；慢订阅队列满时关闭该订阅，已有有序前缀读完后 EOF，桌面重连并拉取快照，不创建无序发送 goroutine。
- 回归：`stream_updates_test.go` 覆盖首片/尾片/关闭顺序；`pubsub_stream_test.go` 覆盖不可变载荷、满队列和并发挂接；`agent_stream_test.go` 使用隔离配置与本地假模型，验证模型暂停时正文、推理和工具参数已可见，以及错误/取消前尾片冲刷与完整工具 ID。

## 每轮模型性能与用量记录

- 主 Agent 每次 `LLMClient.Stream` 调用独立记录 `model_metrics`：`started_at_ms`、`first_token_at_ms`、`finished_at_ms`、`ttft_ms`、`generation_ms`，以及供应商返回的 `prompt_tokens`、`completion_tokens`、`cached_prompt_tokens`。首字包括正文、思考和工具名称/参数，协议 ID / role / finish 不算；生成时长从首个可见增量到流结束，不含首字等待和工具执行。
- 流式更新在首个现有 part 的 `data.model_metrics` 上携带 TTFT，不提前插入 finish；正常、错误和取消收尾均将最终记录放到 finish 的 `data.model_metrics`，清除临时副本。沿用现有 parts JSON 落盘，不增加数据库列；重新加载、应用重启后仍可读取，统计数据不进入下一次模型上下文。
- OpenAI-compatible usage 独立于 choices 解析，包括 `choices:[]` 的尾块；仅当输入/输出字段实际提供且非负时记录真实用量。缓存读取标准 `prompt_tokens_details.cached_tokens`，兼容 `prompt_cache_hit_tokens`，标准字段优先；缺失与真实 0 分开，越界缓存字段忽略。重复 usage 按最新有效快照覆盖，不累计。
- `request_metrics_test.go` 验证实时 TTFT、终态采样、SQLite 重开保留和完整 Agent 用量链路；`llm_usage_test.go` 验证 usage-only、缓存兼容字段、零/缺失/异常值及推理降级兼容。标题、召回改写等辅助请求不计入对话轮次指标。

## 后台任务

- `job_output` 缺省 `wait=true`，默认等待 120 秒；`timeout` 限制在 1–300 秒。`wait=false` 保留非阻塞快照行为。
- 每个运行中 job 最多接受 8 次阻塞等待请求；完成后可继续读取，不额外耗用等待预算。超限提示与单次 timeout 区分。完成时长使用 job 的 `finishedAt`，避免把任务完成后的闲置时间计入。
- 五分钟仍运行时提示可能是常驻 server/watcher/REPL。等待预算只约束 `job_output` 调用，**不等价于**重复工具签名检测中的豁免。

## Agent 单轮步数预算

- 单轮最多执行 1000 个 Agent step（`maxSteps`）；触顶仍沿用 `max_steps_reached` 契约，让客户端提示用户继续或结束。

## 批量编辑

- `multiedit` 同时接受批量 `edits:[{old_string,new_string},...]` 与单条顶层 `old_string` / `new_string` 形状。缺参错误列出实际收到的字段和正确形状。

## 读后写覆盖守卫

- `write` 覆盖已存在文件前，要求当前会话曾用 `view` 返回完整、未截断的全文，且写入前读取到的当前字节 SHA-256 与长度仍一致。局部/分页读取、超长截断、图片视觉描述及读取后发生变化均不授权覆盖；拒绝提示先全文读取再重试。
- 新建文件不受完整读取门槛限制。`edit` / `multiedit` 继续以当前内容精确唯一匹配 `old_string` 为准；该覆盖守卫不替代精确匹配。
- `read_files` 增补完整标志、内容长度和 SHA-256 列，旧数据库由幂等补列迁移；任何局部读取会清除该会话已有的完整读凭证。

## LSP 生命周期

- workspace LSP 管理器用生命周期锁串行化同名服务的 start/restart/stop，避免竞争启动多个进程。进程退出由唯一 Wait 路径回收；握手失败和 stop 都等待退出完成。
- 每个已打开文档保存语言 ID 与正文。restart 在新 server 完成 initialize 后重发 `textDocument/didOpen`，随后 diagnostics 继续从新进程采集。
- gopls 的 root 从目标 Go 文件向上找最近的 `go.mod`，未找到时退回 workspace root；其它 LSP 仍用 workspace root。一个 workspace 同时只维护一个 gopls；切换到另一嵌套 module 会按 root 变化重启实例。

## 推理强度降级

- 仅主 Agent 流式请求启用。必须同时满足：错误明确提及被拒绝的 `reasoning_effort` 参数、响应尚未产生 delta、请求不是显式关闭思考。
- 候选只从模型声明的 `reasoning_levels` 中按 canonical 顺序选择最近档位；不会自动补造模型未声明的档位。成功的档位按 endpoint/model/API-key SHA-256 指纹缓存在进程内。
- `thinking_mode_unsupported`、认证/网络错误、其它参数错误以及已经开始输出的响应均不触发重试；不修改用户保存的模型设置。标题、视觉与子 Agent 流不通过该降级包装。

## 本轮自动化回归

- `TestConfigCacheInvalidatesOnExternalFileChange`、`TestConfigSaveSkipsIdenticalWrite`
- `TestJobWaitBudgetAndCompletionDuration`、`TestJobOutputWaitDefaultsToTrue`、`TestJobOutputTimeoutBounds`
- `TestLSPRootForNestedGoModule`、`TestLSPRestartReopensDocuments`
- `TestReasoningEffortRejectionIsNarrow`、`TestReasoningEffortFallbackOrder`、`TestReasoningEffortFallbackAndCacheAcrossClients`
- `TestSystemPromptMatches049Template`、`TestPromptContextDirectoryOrderAndUTF8Bound`、`TestProjectMemoryCrossSessionSyncAndPause`、`TestRecallRRFStrictLiveSummaryAndPassiveEphemeral`
