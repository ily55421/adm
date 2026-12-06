# ADMX 源码 Agent 服务端

> ADMX 0.8.5 的桌面安装包从本仓库 `server/` 编译 Go 服务端 sidecar。本文记录与桌面体验优化直接相关的契约及验证入口；原 `adm-binaries` 官方 EXE 基线见历史快照，不代表本版源码构建。

## 构建与运行

- Go 模块在 `server/`；入口为 `server/cmd/admAgent`。`scripts/build-agent-server.mjs` 从 Tauri 提供的 target triple 派生 GOOS/GOARCH，设置 `CGO_ENABLED=0`，输出 `src-tauri/binaries/admxAgent-<target-triple>[.exe]`。
- Tauri `beforeDevCommand` / `beforeBuildCommand` 自动运行该脚本，`bundle.externalBin` 将其打包为运行时 `admxAgent` 子进程。Rust 显式设置 `ADMAGENT_PIPE` 与 `ADMAGENT_GLOBAL_DATA`，HTTP API 和 SSE 仍通过既有本地 pipe/socket 代理；这不是官方预编译服务，也不是取消独立服务进程。
- 回归：在 `server/` 执行 `go test ./... -count=1`；前端变更执行 `pnpm typecheck`。

## 0.4.9 原版对齐基线

- 当前源码 server 以 `adm-binaries/.../admAgent_0.4.9_Windows_x86_64/admAgent.exe`（`v0.4.9+dirty`，revision `690dd178`）为对齐目标；llama.cpp 部分排除。
- 最新 82 步隔离 HTTP 差分为 `differences=0 order-only=4 whitelisted=2`；它只覆盖公开场景，不证明内部能力等价。详见 [`adm-server-0.4.9-parity.md`](adm-server-0.4.9-parity.md)。
- 工具目录与 system prompt 模板由 0.4.9 fake LLM 抓包生成；单轮请求的完整 system content 在路径归一化后与原版 14,227 字符逐字符一致。8 轮两侧均为 27 个模型请求/26 个工具，这是历史对拍记录；原版 context 文件及 durable memory 数组顺序跨运行会变化，源码不假定其固定顺序。主请求保留 Rail 3 查询改写与 todo reminder；无工具 nudge 已因正常问答误判被移除，详见下文「正常回答的结束判定」。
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
- `options.tools_minimal` 支持 `off`（默认）、`minimal` 和 `auto`：`minimal` 强制只发送 `bash/view/ls/glob/grep/write/edit/multiedit/todos/recall` 十个核心工具；`auto` 仅在模型窗口小于 64k 时启用。布尔 `true/false` 分别等价 `minimal/off`。过滤保持原目录顺序并始终保留 recall，MCP 与扩展工具在 minimal 模式下不发送。
- `options.prefix_budget_tokens` 是固定前缀告警预算，默认 9400，夹在 4000–32000；超预算日志新增 `tools_minimal` 模式。默认仍发送全量工具，不改变 0.4.9 工具目录契约。

## 首轮标题生成不阻塞主对话

- 新会话首条消息仍立即保存基于提示词的兜底标题；模型生成标题在独立后台任务中执行，不再串行挡住主 Agent 请求。标题请求有 30 秒上限，失败时保留兜底标题。
- 标题结果通过 `UPDATE ... WHERE title = <兜底标题>` 原子条件写入；如果用户在请求期间手动重命名，会保留用户标题，不被迟到的模型结果覆盖。
- 标题请求与主对话共用本工作区自带的源码 sidecar，但互不等待；标题慢或挂起不能阻止主轮输出、工具调用和 `run_complete`。

## Rail 3 查询改写不阻塞首屏

- 主请求前先通过 `Store.HasRecallArchive` 检查会话是否存在压缩历史；无归档时完全跳过查询改写，不再每轮额外调用模型。
- 有归档时查询改写仍为 best-effort，但最多等待 2.5s；超时、错误或空结果立即回退用户原 prompt，不阻塞主模型请求。
- `evt=recall.rewrite.finish` 记录 `duration_ms` 与 `reason=timeout/error/empty`，不记录 prompt、改写正文或凭据。回归见 `recall_rewrite_test.go`。

## 流式消息即时发布

- `agent.go` 将 SSE 更新与数据库落盘分开：首个正文/推理/工具参数片段立即发布，后续使用 `streamUpdates` 在默认 30ms 窗口合并并尾随冲刷；`ADMX_STREAM_UPDATE_INTERVAL_MS` 可覆盖为 16–250ms，非法值退回 30ms。模型在最后一片后暂停时也会更新界面。SQLite 中间保存仍按约 900ms 节流，流结束、错误和取消照常保存终态；读消息快照不代替实时事件。
- 工具参数生成期间创建同一个 `tool_call` part 并显示 `finished:false`，定型后覆盖该 part；首片显示 ID 稳定，实际执行使用供应商完整分段 ID（缺失时使用生成 ID），工具参数与执行顺序保持原契约。
- 合并器在流回调线程复制 Parts 并递归冻结可变 map/slice，仅在 flush 时交给 Broker 编码累计消息；类型化容器、指针、自定义 Marshaler 等仍在调用线程转成独立 RawMessage。`Close` 在 finish / run_complete 前同步冲刷并停止，终态之后不能出现旧增量。Broker 入队前继续冻结 payload，慢订阅队列满时关闭该订阅，已有有序前缀读完后 EOF，桌面重连并拉取快照。
- 回归：`stream_updates_test.go` 覆盖首片/尾片/关闭顺序；`pubsub_stream_test.go` 覆盖不可变载荷、满队列和并发挂接；`agent_stream_test.go` 使用隔离配置与本地假模型，验证模型暂停时正文、推理和工具参数已可见，以及错误/取消前尾片冲刷与完整工具 ID。

### SSE 广播的单次编码

- Broker 在发布时冻结 payload；无订阅者时只做 payload 冻结，不进行完整 Envelope 编码；SSE 首次写出时用 `sync.Once` 惰性生成完整 Envelope JSON，随后多个订阅者共享同一字节切片。手工构造的 Envelope 仍由 `jsonBytes` 直接序列化，不改变 wire JSON 字段。
- `pubsub_stream_test.go` 的 `BenchmarkBrokerSSEFanoutEncoding` 覆盖 0/1/8/32 个订阅者。Windows amd64、Go 1.27.3、约 13.8 KB 消息的 32 订阅者场景，改动前约 224.5 µs/op、453.9 KB/op、167 allocs/op；改动后约 21.1 µs/op、27.8 KB/op、13 allocs/op。0 订阅者约 10.4 µs/op、14.0 KB/op、8 allocs/op；结合代码路径可确认此场景不编码完整 Envelope。此为本机合成 fan-out 基准，不代表真实 SSE flush/网络吞吐。
- 回归：`TestBrokerPreencodesSSEEnvelopeOnce` 验证多个订阅者获得相同底层预编码缓冲；`TestBrokerPublishWithoutSubscribers` 验证无订阅时发布不会创建挂载者；现有载荷快照、队列溢出与并发挂接测试覆盖隔离和顺序。

## 每轮模型性能与用量记录

- 主 Agent 每次 `LLMClient.Stream` 调用独立记录 `model_metrics`：`started_at_ms`、`first_token_at_ms`、`finished_at_ms`、`ttft_ms`、`generation_ms`、`pre_request_ms`、`first_reasoning_ms`、`first_tool_ms`、`first_text_ms`，以及供应商返回的 `prompt_tokens`、`completion_tokens`、`cached_prompt_tokens`。首字包括正文、思考和工具名称/参数，协议 ID / role / finish 不算；生成时长从首个可见增量到流结束，不含首字等待和工具执行。`pre_request_ms` 只记录本轮首个主请求前的用户消息落盘、undo 快照、查询改写、工具/提示词组装等耗时，用于解释 TTFT 之外的等待。
- 流式更新在首个现有 part 的 `data.model_metrics` 上携带 TTFT，不提前插入 finish；正常、错误和取消收尾均将最终记录放到 finish 的 `data.model_metrics`，清除临时副本。沿用现有 parts JSON 落盘，不增加数据库列；重新加载、应用重启后仍可读取，统计数据不进入下一次模型上下文。
- OpenAI-compatible usage 独立于 choices 解析，包括 `choices:[]` 的尾块；仅当输入/输出字段实际提供且非负时记录真实用量。缓存读取标准 `prompt_tokens_details.cached_tokens`，兼容 `prompt_cache_hit_tokens`，标准字段优先；缺失与真实 0 分开，越界缓存字段忽略。重复 usage 按最新有效快照覆盖，不累计。
- `request_metrics_test.go` 验证实时 TTFT、终态采样、SQLite 重开保留和完整 Agent 用量链路；`llm_usage_test.go` 验证 usage-only、缓存兼容字段、零/缺失/异常值及推理降级兼容。标题、召回改写等辅助请求不计入对话轮次指标。

## Provider 流生命周期与安全重试

- 每次底层流式请求独立记录 `first_event_ms`、`event_gap_max_ms`、`event_gap_p95_ms`、`terminal_signal`、`stream_outcome`、`error_kind`、`idle_timeout_enabled`，随 finish 的 `model_metrics` 持久化。首事件从请求开始计时；watchdog 从收到响应头开始计时。间隔 P95 使用固定 64 桶毫秒直方图上界近似并夹到实测最大值，空间不随长流增长。
- 有效进展为成功解码后的正文、推理、工具 ID/名称/参数、非空 finish_reason、合法非负 usage，以及 `[DONE]` 终止信号；空行、注释、role-only、非法 JSON/usage 不续命。`first_event_ms` 与既有可见首字 TTFT 的口径不同，不能互换。
- 默认仅观测：`[DONE]` → `done/complete`；只有 finish_reason 后 EOF → `finish_reason/complete`；无终止信号 EOF → `eof_only/truncated`，默认仍成功返回；错误块 → `error_chunk/failed`；用户取消 → `cancel/aborted` 且无 error_kind；watchdog → `timeout/stalled`。HTTP/网络失败在无终止信号时为 `none/failed`。
- 下列环境变量在构造客户端时读取；超时接受 `0..86400000` 毫秒，0 为不限：`ADMX_LLM_RESPONSE_HEADER_TIMEOUT_MS`、`ADMX_LLM_FIRST_EVENT_TIMEOUT_MS`、`ADMX_LLM_STREAM_IDLE_TIMEOUT_MS`。默认分别为 30s、60s、30s；响应头等待与首事件/事件间隔独立，错误 HTTP 响应体读取也受首事件 watchdog 约束。`http.Client.Timeout` 保持 0，不以整个请求总时长切断合法长生成。
- LLM transport 显式启用 `ForceAttemptHTTP2`，并设置 `MaxIdleConnsPerHost=4`、`MaxConnsPerHost=4`，保留 90s idle keep-alive 与压缩；HTTPS 供应商可复用 HTTP/2 连接，HTTP/1.1 行为不变。
- `ADMX_LLM_STRICT_TERMINAL` 默认 true，将无终态 EOF 转为 `stream_incomplete` 暂态错误；显式 false 可恢复兼容模式。provider 的 `supports_finish_reason:false` 可为已知 EOF 网关保留兼容，缺省等同 true。非法配置退回默认并仅记录配置键，不回显原值。
- `LLMError` 按 HTTP 状态、精确 code/type 和网络错误链分类为 quota/rate_limit/auth/transient/invalid_request；错误文本不参与通用分类。保留旧 reasoning_effort 文案降档特例。`ADMX_LLM_RETRY_TRANSIENT`、`ADMX_LLM_RETRY_RATE_LIMIT` 分别接受 0..10，默认 1 和 0；通用重试要求严格模式已开启。
- 重试与推理档位降级共用单个循环，任何正文/推理/工具 ID/名称/参数/finish、本地回调失败或本轮已经执行过工具都禁止重放。限流与暂态独立计数，优先有效 `retry-after-ms` / `Retry-After`，否则 1s 指数退避、基础上限 8s、0.75–1.0 jitter；单次等待最多 60s，后续重试安排受 120s 累计时间预算限制；context 可立即中断退避。
- 主 Agent 每次重试保留旧 assistant，finish 中标 `superseded:true`；新的尝试使用新 message ID，最后一次不标 superseded。失败记录退出工作上下文、压缩输入和模型消息，审计历史保留。审计写入/新占位创建失败时停止重放。未完成/失败的工具参数及没有对应 tool_result 的悬空调用不进入后续模型请求；`finish_reason:length` 的工具调用不执行。
- 每次主 Agent 底层流请求都写 `evt=llm.stream.finish`：成功为 INFO，异常为 WARN；除终态、错误类别和事件间隔外，还记录 `pre_request_ms`、`ttft_ms`、`first_reasoning_ms`、`first_tool_ms`、`first_text_ms`、`first_event_ms`、`model`、`provider`。`agent.turn.start` 带 `active_runs`，同会话提示入队写 `agent.prompt.queued` 并带 `queue_depth`。不记录正文、参数、URL 或密钥；session/message/run 标识仅供日志关联，不用作聚合指标标签。
- `scripts/analyze-llm-stream-metrics.mjs <server-log-dir>` 读取 `adm-server.jsonl` 及 `.1/.2` 轮转文件，输出 overall、by_provider、by_model 的终态/错误计数、TTFT、首事件、前置请求、首推理/首工具/首正文和事件间隔分位数，以及 `active_runs` / `queue_depth` / `admission_wait_ms` 分布。只输出聚合值，不输出 session/run/message ID；回归为 `node --test scripts/llm-stream-metrics.test.mjs`。

### F6 有界并发准入

- `ADMX_LLM_MAX_CONCURRENT_REQUESTS` 默认 2，接受 `0..64`；0 完全关闭准入，恢复原有行为。`ADMX_LLM_ADMISSION_QUEUE_LIMIT` 默认 32，接受 `0..256`。
- 准入发生在供应商 HTTP 请求之前，按 FIFO 等待；队列满返回 `rate_limit` / `admission_queue_full`，尚未发送供应商请求。等待可被 context 取消，取消后从队列摘除；获得名额的等待记录 `evt=llm.admission.wait` 与 `wait_ms`。F6 配置在进程内首次创建 LLM 客户端时读取。
- 首事件 watchdog 在获得名额并开始请求后计时，因此准入等待不需要 `StreamIdleHold`。回滚可将 `ADMX_LLM_MAX_CONCURRENT_REQUESTS=0`。
- 2026-12-05 使用 `deepseek-v4.1-flash-1017` 的 24 请求真实采样中，启用默认准入后 24/24 完成；准入等待 P95 18.179s、最大 19.396s。采样前同规模测试有 3 个暂态失败、6 个客户端 150s 超时，作为启用容量 2 的依据。

## 消息持久化失败与实时帧契约

- `FinishMessage` 返回 error；消息不存在返回 `sql.ErrNoRows`。最终写入顺序为最终 parts → 完成时间 → 终态 message.updated → run_complete；parts 失败时不把旧 checkpoint 标成完成。任一步失败仍发出完成事件，`persist_error:true` 标记保存不完整，不把数据库错误拼进模型正文，不自动重试 SQLite 写入。
- 900ms checkpoint 失败不中断流，成功后连续计数清零；同一轮累计出现连续 3 次失败便保留 `persist_degraded:true`，即使最终恢复也可见。最终写入失败时未执行的工具不产生副作用。错误日志 `evt=message.persist.failure` 仅带关联标识、stage 和有界错误类别（busy/readonly/io/full/permission/missing/closed/database）。
- 桌面收到 persist_error 仍收尾并保留本地最终快照，显示复制提示；Store 的同 ID 合并保护也覆盖迟到刷新。persist_degraded 且最终成功显示恢复提示，正常完成无额外保存警告。
- 只有后继帧携带同一消息完整权威快照的流式 `message.updated` 才允许在可配置窗口（默认 30ms）合并。`message.created`、最终 `message.updated`、权限请求/通知、错误 agent_event、run_complete 不进入合并器；不得把追加型工具输出当作可丢的快照。
- 实时合并与 900ms 持久 checkpoint 是独立配置，不互相推导。Broker 队列满会关闭慢订阅，完整终态不能保证送达已经断开的客户端；重连需拉取消息/会话快照，不宣称 SSE 有持久事件重放。持久化失败时数据库快照本身可能不完整，当前界面的内存保护不保证应用重启后恢复。
- 回归入口：`llm_stream_policy_test.go`、`llm_error_kind_test.go`、`llm_retry_policy_test.go`、`agent_reliability_test.go`、`stream_updates_test.go`、`pubsub_stream_test.go`；业务模板 `runAgentReliabilityRegressions()`。

## 后台任务

- `job_output` 缺省 `wait=true`，默认等待 120 秒；`timeout` 限制在 1–300 秒。`wait=false` 保留非阻塞快照行为。
- 每个运行中 job 最多接受 8 次阻塞等待请求；完成后可继续读取，不额外耗用等待预算。超限提示与单次 timeout 区分。完成时长使用 job 的 `finishedAt`，避免把任务完成后的闲置时间计入。
- 五分钟仍运行时提示可能是常驻 server/watcher/REPL。等待预算只约束 `job_output` 调用，**不等价于**重复工具签名检测中的豁免。

## Agent 单轮步数预算

- 单轮最多执行 1000 个 Agent step（`maxSteps`）；触顶仍沿用 `max_steps_reached` 契约，让客户端提示用户继续或结束。

## 正常回答的结束判定

- 模型返回正文且没有工具调用时，正常结束本轮并发送 `run_complete`。能力介绍、纯推理、技术解释和用户提供代码的分析都可以直接作答；用户问题或回答包含「修复」「运行测试」等词语，也不构成强制调用工具的依据。
- 旧逻辑把「本轮从未调用工具」直接视为未完成，保存并广播 `You stopped and replied with text but called no tools...` 用户消息，最多再请求模型两次。这会把已经完成的回答重新拉回执行，额外污染对话与轮级统计；当前源码已移除该条件及注入消息。
- 实际工具调用仍按原顺序执行并继续请求模型，直到产生最终正文；流式错误和用户取消沿用各自的错误/取消终态。未完成任务清单仍由 `run_complete.incomplete_todos` 单独报告，桌面据此提示用户收尾。
- 回归：`agent_completion_test.go` 使用真实 `runTurn` 与隔离假模型，覆盖四类正常回答，检查只有一次主请求、仅一问一答和正确的 `stop` / `run_complete`；`agent_stream_test.go` 继续覆盖工具执行、错误和取消收尾。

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
