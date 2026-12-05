# Step-Code 对照 ADMX 服务端性能与稳定性方案

> 状态：调研与建议方案，**不是实施承诺，也不表示下述候选能力已经落地**。本轮只整理现状、差异、功能明细与验证路线，不改变服务端行为。
>
> 对照基线：Step-Code 仓库 `stepfun-ai/Step-Code`，本次检查 commit `e688410b425ef6c6142b2d5e76778eaee3182a31`。ADMX 目标是本仓库 `server/` 下的 Go Agent sidecar。Step-Code 是带 CLI / SDK / provider 运行时的编码 Agent，不应误认为一个与 ADMX 相同形态的常驻 HTTP 服务。
>
> **后续细化版**：源码取证的详细规格见 [`step-code-admx-server-performance-plan-v2.md`](step-code-admx-server-performance-plan-v2.md)。

## 1. 执行摘要

优先方向不是移植 Step-Code 的整套架构，而是把成熟的流生命周期与耐久边界思想，谨慎映射到 ADMX 的 Go SSE/provider 链路：

1. **先观测和建基线**：补齐 provider 流等待、流中断、持久化失败和会话并发指标，并对长输出序列化热点做 CPU/内存基准。
2. **优先补流停滞保护**：HTTP 客户端当前没有整体超时，主要依靠调用方 context；增加“等待下一个有效 provider 事件”的空闲 watchdog，超时后取消底层请求并明确标记错误。不能把 SSE keep-alive 字节误当作模型进展。
3. **严格界定成功结束与重试**：现有 parser 在 EOF 时返回成功；建议根据 `[DONE]`、`finish_reason` 与异常 EOF 组合判定完成。只在尚未产生用户可见输出且错误可重试时考虑自动重试，避免重复/污染部分答案或重复执行工具。
4. **保护持久化终态**：流中间写入约每 900ms 节流，最终更新也有调用点忽略错误的情况；明确 checkpoint 与最终提交的失败处理，保证终态可诊断。
5. **先证明热点再改聚合器**：当前每个有效 delta 会对累计消息做 JSON 序列化；正文和工具参数也在流动中累计构造。它们可能成为长输出的 CPU/分配热点，但目前没有本次调研覆盖的生产 profile 证据，需先 benchmark/profile 再决定改法。

已有的 SSE fan-out 单次编码优化已落地并有合成基准，不应重复列为待实施功能：32 个订阅者约从 `224.5 µs/op、453.9 KB/op、167 allocs/op` 降至 `21.1 µs/op、27.8 KB/op、13 allocs/op`；该数字仅是本机合成 fan-out，不代表端到端网络收益。0 订阅者场景约 `10.4 µs/op、14.0 KB/op、8 allocs/op`，不编码完整 Envelope。

## 2. 当前 ADMX 服务端能力基线

| 子系统 | 已有行为 | 对性能/稳定性的意义 |
| --- | --- | --- |
| Agent 执行 | 每个 session 独立运行；忙碌 session 的提示排队上限为 10；单轮最多 1000 个 step | 有每会话保护；不同 session 的全局并发上限应先测量，不能假定已有统一 admission control |
| Provider 请求 | OpenAI-compatible `/chat/completions`，SSE 按行读取；HTTP client `Timeout: 0`，请求由 context 控制 | 可由用户取消；但服务端不返回、无进展流挂起时缺少单独的事件级 watchdog |
| 结束判定 | 看到 `[DONE]` 返回成功；读到 `io.EOF` 也返回成功 | 代理/供应商意外截断可能被当成成功，需要协议兼容性评估后收紧 |
| 流式 UI 更新 | 首片立即发布；后续 `streamUpdates` 合并窗口约 60ms，`Close` 同步冲刷尾片 | 降低 SSE 更新频率并维护终态顺序 |
| 消息 checkpoint | 中间 parts 更新约 900ms 节流；流结束、错误、取消路径写终态 | 有崩溃前部分数据恢复基础；中间 checkpoint 与最终写入错误的处理不一致/不充分 |
| SSE Broker | 发布时冻结 payload；队列容量 64，满队列摘除慢订阅者；Envelope 在首个 SSE 写出时惰性编码且多个消费者共享 | 有界队列避免慢消费者拖累广播；fan-out 降低重复编码 |
| SQLite | WAL、`busy_timeout(10000)`、外键；消息内容以 `parts` JSON 保存 | 单机工作区持久化简单；连接池竞争、checkpoint 延迟、写入错误的真实影响仍需量测 |
| 可观测性 | 已记录每次模型请求的 TTFT、生成耗时和供应商 token usage，并随 message parts 保存 | 能定位首字/生成时间；还缺少流停滞、异常 EOF、重试、持久化延迟/失败和全局排队等指标 |

说明：上表按当前源码检查所得，不对旧版官方二进制或其它 ADMX 形态作等价性推断。源码权威说明见 `doc/source-agent-server.md`。

## 3. Step-Code 与 ADMX 的差异点

| 主题 | Step-Code 对照实现 | ADMX 当前实现 | 可借鉴点与边界 |
| --- | --- | --- | --- |
| Agent/服务形态 | 多包 CLI/SDK；provider 与 Agent session runtime 分层 | Go sidecar 提供 HTTP API / SSE，由桌面宿主调用 | 借鉴 provider stream 层的职责划分；不迁移 Step-Code 的 CLI、SDK 或 provider 抽象体系 |
| 流空闲保护 | SDK 对每条流调用 watchdog，并从 provider retry settings 传入 `streamIdleTimeoutMs`；settings 默认值为 300 秒且可配置；hold 期间暂停，超时取消底层读取并标记 transient error。HTTP bytes/keep-alive 不算模型进展 | `llm.go` 无请求总超时，SSE parser 同步读取；context 可取消，但没有事件级空闲计时 | 采用事件级而非 socket 活跃级 watchdog；300 秒仅是 Step-Code 配置默认，不直接变成 ADMX 默认值，必须按现有模型与代理行为验证 |
| 重试与限流 | provider helper 处理 408/409/429/5xx/网络故障、退避、jitter、可中断 sleep、Retry-After 与最大等待上限；SDK 调用时关闭 SDK 内建重试并由 helper 包装。Provider `maxRetries` 由设置传入，未配置时 helper 默认 0；这是独立于通用 Agent retry（其默认值为 3）的策略 | 当前有范围很窄的 `reasoning_effort` 参数拒绝降级重试；未见通用网络/HTTP retry policy | 借鉴 Retry-After 解析、取消友好退避和单一重试所有权；自动重放含已产生输出的聊天请求风险高，必须设置严格资格条件 |
| 事件耐久性 | `session-event-durability.ts` 把事件分为 durable/ephemeral；易被后续完整快照覆盖的事件默认不写 JSON/RPC 持久输出，但 in-process live subscriber 仍可见 | SSE 广播与 SQLite 消息 parts 是两条不同路径；当前只持久化消息状态/checkpoint，不存在通用事件日志 | 借鉴“事实记录 vs 可丢的实时帧”分类思路；不要把所有 ADMX `message.updated` 都简单丢弃，也不要引入第二套事件数据库 |
| SQLite 索引 worker | session-index worker 独占一个索引库连接，重建期间按时间让出、请求查询前做小预算刷新，遇数据库损坏进入 degraded 模式 | ADMX SQLite 主要保存会话/消息，不是 Step-Code 文件/会话搜索索引 worker | 借鉴后台任务有界让出和损坏降级策略；该 worker 不是 Agent 主消息库的数据库写入架构，直接移植不合适 |
| UI/SSE 扇出 | live consumers 可消费高频更新，serialized output 可选择排除 ephemeral events | ADMX 已有约 60ms 合并、慢消费者摘除和最近完成的共享 Envelope 编码 | ADMX 此处已有针对性的低风险实现；后续重点测量累计快照序列化，而不是重新换 pub/sub 框架 |

Step-Code 源码定位（相对于该仓库，commit 见本文头部）：

- `packages/providers/src/utils/stream-watchdog.ts`
- `packages/providers/src/utils/provider-retry.ts`
- `packages/coding-agent/src/core/session-event-durability.ts`
- `packages/coding-agent/src/core/session-index/session-index-worker.ts`
- `packages/coding-agent/src/core/sdk.ts`

## 4. 差异清单与建议功能

以下项目是候选功能，按收益、风险和依赖排序；每项须先满足行为契约和测试，再考虑默认启用。

### F1：Provider 流进展 watchdog（建议优先）

**当前差异**：请求没有整体 client timeout；读取 SSE 时没有等待下一个有效模型事件的独立期限。连接可能一直开着但不再产出答案。仅看底层有无字节并不充分，因为中间代理可能定期发 keep-alive。

**功能明细**：

- 给每次 `Stream` 请求建立独立生命周期状态：等待 response headers、等待第一个有效事件、收到输出后的事件间隔、正常完成、用户取消、超时。
- “进展”定义为解析到有效的模型输出/终止事件或 usage 事件；纯空行、注释行和代理心跳不得刷新事件级空闲计时。
- 超时后必须取消 HTTP request context、关闭 response body，并让 parser/goroutine 确定性退出，避免泄漏后台读取。
- 区分 connect/header timeout 与 stream idle timeout；不能使用短的全请求上限截断合法长生成。
- 超时错误要可分类、可日志检索，并沿用现有 Agent 错误/取消语义；区分用户取消与内部 idle timeout。
- 提供 shadow/观测阶段或可控配置入口，记录候选超时但暂不切断流；确认各 provider 的 TTFT/长思考分布后再启用。

**建议默认值**：Step-Code 的 300 秒是可参考样本，不是 ADMX 结论。应先统计各模型 TTFT 和有效事件间隔的 P99/P99.9，并与用户配置的 context deadline、长思考场景一起确定默认与上限。

**验收**：无首事件停滞、首片后停滞、持续 SSE 注释心跳但无模型事件、正常长思考、context 取消、header 超时均分别得到预期状态；超时后无遗留 goroutine/socket；正常 provider fixture 不增加误杀。

### F2：SSE 终态识别与异常 EOF 分类（建议与 F1 同期）

**当前差异**：收到 `[DONE]` 成功；任何 EOF 也成功。前者清楚，后者无法识别截断。

**功能明细**：

- 记录是否收到 `[DONE]`、是否收到非空 `finish_reason`、是否产生正文/推理/工具输出、parser 最后退出原因。
- 对 `[DONE]` 正常结束；兼容明确给出 `finish_reason` 后直接 EOF 的 provider；在没有明确终态且流在输出后断开的情况下产生可分类的 incomplete-stream 错误。
- 不要仅因 EOF 缺少 `[DONE]` 就判所有供应商失败；建立 provider/endpoint 兼容测试，允许将终止规则配置在必要的 provider 适配边界。
- incomplete-stream 必须和用户取消、服务端主动 error chunk、HTTP 错误分开，不能错误地记录为正常 `stop`。

**验收**：fixture 覆盖 `[DONE]`、finish_reason + EOF、无 finish_reason 的干净 EOF、输出后截断、空 response、error chunk、usage-only 末块；消息 finish / run_complete 字段与错误事件一致。

### F3：安全重试与 `Retry-After`（F1/F2 后实施）

**功能明细**：

- 建立唯一、可取消的 retry owner，避免 HTTP transport、provider 包装、Agent loop 多层重复重试。
- 只对明确暂态错误候选重试：网络建立失败、适用的 408/409/429/5xx、idle timeout 或未完成流；认证、参数、工具/权限错误不重试。
- 自动重放默认仅限本次请求尚未产生任何用户可见 delta、未执行工具、未写入终态的情形。已有正文/推理/工具参数后不得静默从头重放；将来若支持部分恢复，必须有明确的 rollback/attempt event 与 UI 契约。
- 解析 `Retry-After` 秒数、HTTP-date 和服务商毫秒扩展头；处理空值/无效值，设置等待上限，退避使用 jitter；sleep 必须响应 context 取消。
- 限制每轮最大重试次数和累计重试时间；每次尝试使用新的 request/response 生命周期；保留原 HTTP 状态和错误分类。
- 保守默认：先仅对“无任何输出”的可重放失败启用一次短重试；429 严格遵从 server delay 与上限，超限则向上返回等待建议而不是违反供应商要求立即重试。

**验收**：429 的秒数/date/millisecond header，408/5xx、network error、认证失败、用户取消退避、第一片前失败、第一片后失败、工具调用片段已到达等用例；断言请求次数、delay 区间、无重复 SSE delta/DB 消息。

### F4：流式聚合与消息 checkpoint 的成本控制（先 profile）

**已知候选热点**：

- `streamUpdates.Update` 每次被调用都会将当前累计的 `Message` JSON 编码成 `RawMessage`，之后才由 60ms 合并器决定何时发布。高 token 速率时，很多中间编码结果会被替换。
- 正文 part 在每次 delta 上追加 string；工具参数 part 每次从 `strings.Builder` 生成当前完整字符串并更新 map。
- 约 900ms 的 `persist` 对全部累计 parts 序列化并更新 SQLite；终态还会再写一次。

上述路径在长输出中可能造成反复扫描/分配，尤其是累计文本导致总编码工作随输出长度增长。当前尚无本次调研取得的 CPU profile 证明其为线上首要瓶颈，须通过基准验证。

**功能明细**：

- 新增可重复 benchmark：短/长正文、reasoning、工具参数、不同 delta 大小/速率、0/1/8/32 SSE subscribers；报告 ns/op、B/op、allocs/op 和输出大小。
- 用 CPU/heap profile 量出 JSON 编码、字符串复制、SQLite 写入与 SSE 编码各自占比。
- 若证明昂贵，设计“受锁保护的增量状态 + 受控快照”路径：只在必须发布快照时生成不可变字节；timer 不能直接读正在被 provider callback 修改的 map/slice；`Close` 仍须等待尾片冲刷后才发布 finish/run_complete。
- 尽量让中间检查点写入与 UI 帧合并分别配置；禁止用降低可靠性的方式单纯减少所有写入。
- 优化工具参数快照时保证：调用 ID 展示值稳定、完整 provider ID 用于执行、参数增量完整、终态只一次。

**验收**：与当前实现同机对比，长输出 CPU/allocs 有明确改善；race detector 通过；第一片立即发布、尾片同步冲刷、无终态后旧更新、DB 恢复内容和工具调用行为不变。

### F5：持久化错误与恢复语义

**当前差异**：中间 checkpoint 的 `UpdateMessageParts` 错误被忽略；终态更新调用也存在忽略返回错误的路径；`FinishMessage` 本身不返回错误。磁盘满、数据库忙或文件系统异常时，内存中的完整输出与重启后的消息可能分叉，诊断信息不足。

**功能明细**：

- 把 checkpoint 写入失败计数/延迟和最终写入失败单独记录；日志包含 session/message/run 标识和错误类别，不记录 prompt、正文或 API key。
- 明确最终提交顺序：停止并冲刷流更新 → 写最终 parts → 写 finished_at → 发最终消息/Agent 终态。持久化失败时仍必须释放 busy 状态并结束本轮，同时暴露可见错误/日志，避免“成功终态”掩盖未保存。
- 为 `FinishMessage` 返回错误；调用方显式处理 `UpdateMessageParts`、finish 与 session token 写入错误，避免盲目忽略。
- checkpoint 失败是否影响在线 SSE 继续输出需明确决策：建议不中断已经生成的在线内容，但最终保存失败时将该轮标记为持久化错误并保留已有最好的数据。
- 评估 SQLite connection pool / busy timeout / WAL checkpoint 前先加测量；SQLite 写连接并发度不应仅凭 Step-Code 索引 worker 推断。

**验收**：注入中间写失败、最终写失败、busy timeout、磁盘/只读错误；无死锁、session 不永久 busy、`run_complete` 不声称持久化成功；恢复数据库后可读取最后成功 checkpoint，错误日志不泄露正文。

### F6：有限并发与资源背压（基线之后）

**当前差异**：每个 session 有独立 run 和 10 条提示队列上限；不同 session 的并行 provider 请求没有从当前 coordinator 结构看到统一容量门槛。是否需要全局限制取决于目标模型供应商、内存和用户并行习惯。

**功能明细**：

- 观测同时活跃 Agent、LLM 请求、阻塞队列长度/等待时长、SQLite busy 错误与内存占用。
- 若压力测试确认过载，再增加可配置全局 admission semaphore 和有界等待队列；取消/关闭时从队列移除，避免已取消 session 占名额。
- 保持 per-session 顺序；不同 session 的延迟公平性可用 FIFO 或带 session round-robin 队列，但不可在没有测量前引入复杂调度器。
- 达到上限时返回可解释的 busy/backpressure 结果，不丢用户消息、不无限创建 goroutine。

**验收**：并发突发、慢 provider、用户取消、队列满、服务关闭测试；峰值 goroutine/内存有上限；单 session 顺序与跨 session 基本公平性可验证。

### F7：实时帧与耐久 checkpoint 的边界（架构级，低优先）

Step-Code 的耐久性分类针对 serialized JSON/RPC 记录；实时 TUI/web 仍可收到 ephemeral 更新。ADMX 不应照搬“把 SSE 更新全部改成非耐久”：SSE 本来就不是持久事件日志，而 SQLite 中按约 900ms 写入的 message parts 是恢复 checkpoint。

**可选增强**：定义 ADMX 内部事件类型策略（实时可合并帧、必须持久事实、终态）；仅对可由后续完整 message snapshot 重建的实时帧合并/采样，保留用户消息、工具结果、finish、权限、run_complete 等事实的正确顺序。checkpoint 的频率与 SSE 帧频率保持独立配置。

**验收**：杀进程/断开 UI 重连后能从 API snapshot 恢复到最后成功 checkpoint；实时流可丢弃中间帧但不能丢失终态或工具/权限事实；兼容现有桌面端事件协议。

## 5. 推荐实施次序

| 阶段 | 范围 | 交付门槛 |
| --- | --- | --- |
| P0：基线与观测 | 固化 provider SSE fixture、正常/故障场景指标与流聚合 benchmark；保留已落地的 SSE 惰性编码 | 基线可重复，能区分 TTFT、流事件间隙、持续时长、异常 EOF、checkpoint 延迟/失败 |
| P1：流生命周期保护 | F1 watchdog + F2 EOF/终态状态机；先兼容测试/观测，再逐步启用 | 所有 provider fixtures 与超时/取消/race 测试通过；用户取消绝不变成超时重试 |
| P2：有限可靠重试 | F3 Retry-After、退避、无输出重试 | 部分输出/工具场景零自动重复；有预算上限；外部 API 兼容性无回归 |
| P3：持久化明确性 | F5 检查点错误/终态报告；再评估 F6 有界全局并发 | 故障注入可解释且不会永久 busy；压力测试证明资源受控 |
| P4：性能热点优化 | F4 profile 驱动的快照序列化、字符串与 SQLite 调整；必要时 F7 耐久边界 | benchmark/profile 证明收益且 race/行为/重启恢复基线不退化 |

依赖关系：P1/P2 先确保状态可解释；不应先实现 retry 再补异常 EOF 状态。F4 的具体实现依赖 P0 数据；F6 依赖多 session 压测；F7 是有兼容成本的架构改动，不属于首轮低风险优化。

## 6. 建议的统一验收指标

先采集基线，再设置阈值；不要先凭空设定生产 SLA。

- **响应性**：首个可见输出 TTFT P50/P95/P99；provider 每事件空闲间隔 P95/P99；客户端断开到请求取消完成时长。
- **稳定性**：idle timeout 数量、异常 EOF 数量、HTTP/provider 错误分类、retry 数与耗时、run 完成/错误/取消比、goroutine 泄漏测试。
- **持久化**：checkpoint 写入时延/失败率、终态写入失败数、重启后 checkpoint 与成功终态可恢复率、SQLite busy timeout 次数。
- **性能**：长输出 benchmark 的 CPU/allocs、SSE fan-out CPU/分配、并发会话下 RSS/goroutine 峰值、消息写入总耗时。
- **安全**：日志/指标不含 prompt、response 正文、API key；模型名、provider、错误类别采用有界标签，避免 session/run ID 造成高基数。
- **兼容**：桌面端现有 SSE wire event、message JSON、tool IDs、`run_complete` 次数与错误/取消标志不变，除明确批准的异常结束分类外不改变历史契约。

## 7. 测试矩阵

| 领域 | 必测场景 |
| --- | --- |
| SSE 解析 | 多行/空行、CRLF、无 `[DONE]` 的正常结束、usage-only 尾块、finish_reason、error chunk、截断 JSON |
| 流 watchdog | 首事件前停滞、增量后停滞、注释/心跳持续但无有效事件、长间隔有效输出、header 超时、context 取消、response body close |
| Retry | 可重试状态与不可重试状态、Retry-After 秒/date/扩展毫秒、无效头、超上限、取消等待、部分正文/工具输出禁止重放 |
| Broker/聚合 | 0/1/8/32 subscribers、慢订阅队列满、并发 attach/detach/publish、尾片先于终态、共享编码只发生一次 |
| 持久化 | checkpoint 成功/失败、最终 parts/finished_at 失败、SQLite busy、进程异常重启后读取最后 checkpoint |
| 并发 | 多 session 慢模型、突发排队、session 取消、全局容量满、关闭期间收尾和 goroutine 回收 |

Go 服务端代码每次改动执行 `go test ./... -count=1`；竞争敏感改动另跑对应 `go test -race`。新增 benchmark 应记录 Go 版本、平台、payload 大小、订阅者数和完整命令；合成 benchmark 不可冒充端到端性能。

## 8. 暂不建议做的事

- 不要直接把 watchdog 300 秒设成所有模型、所有阶段的硬超时；长 TTFT/长思考会造成误杀。
- 不要在收到部分正文/推理/工具参数后对原始对话透明重放；这会重复输出、重复计费，并可能执行两次副作用。
- 不要因为 Step-Code 有 SQLite worker，就把 ADMX 消息主库改为异步单写线程；它们承载的 workload 不同，需实测并设计崩溃语义。
- 不要把全部 `message.updated` 当 durable event 写进新事件日志，也不要为减少数据库写入而丢掉终态 checkpoint。
- 不要先重写 pub/sub、provider 层或加入复杂全局调度器，再寻找性能收益；优先使用现有指标和 Go profile 定位。
- 不要改变 wire event JSON、finish reason、工具 ID、取消/错误行为而不更新 `doc/server-api.md`、主题文档和回归测试。

## 9. 调研证据与关联文档

- ADMX 当前行为与既有性能机制：`doc/source-agent-server.md`。
- ADMX HTTP API 契约：`doc/server-api.md`。
- Step-Code 对照源码：见第 3 节路径；本方案固定对应 commit `e688410b425ef6c6142b2d5e76778eaee3182a31`，后续引用时请确认源码未漂移。
- 本方案中的 stream watchdog、retry、durability、索引 worker 都是机制级对比；不声称 Step-Code 所有 provider 默认启用相同选项，也不声称 Step-Code 是 ADMX 的内部实现基线。
