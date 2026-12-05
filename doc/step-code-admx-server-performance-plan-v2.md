# Step-Code 对照 ADMX 服务端性能与稳定性方案（v2·源码取证细化版）

> **状态**：调研与设计规格，**未实施**。本文不改变任何服务端行为，也不表示下述能力已经存在。
>
> **与 v1 的关系**：本文是 [`step-code-admx-server-performance-plan.md`](step-code-admx-server-performance-plan.md) 的细化版本，v1 保留作为历史记录（按 [`conventions.md`](conventions.md) 的"方案/实施记录不随实现演进改写"规则）。v2 的增量是：每条结论都必须能落到 Step-Code 源码的具体**文件与行号**，并给出 ADMX 对应位置的**逐项差异**；每条建议都写成带接口、错误语义、配置、验收用例的**可实施规格**。
>
> **取证基线**：`stepfun-ai/Step-Code`，commit `e688410b425ef6c6142b2d5e76778eaee3182a31`（2026-12-04，`Merge pull request #388 …feat/compaction-retention-and-evidence-ledger`）。检出树干净（`git status --porcelain` 为空），因此下文行号可稳定复现。
>
> **可信度约定**：标【证据】的条目附 Step-Code / ADMX 的行号，已实际读取；标【推断】的条目是对证据的解释，需实现前用测试确认。本文不把"机制存在"写成"默认生效"，也不把 Step-Code 的默认值直接当作 ADMX 的取值依据。
>
> **后续实施（2026-12-05）**：本文保留设计时状态；真实采样后的默认值、F6 准入、性能结果与验证边界见 [实施记录](step-code-admx-server-performance-implementation.md)。

---

## 0. 取证方法与复现命令

所有 Step-Code 证据均来自本地检出，可按下述方式逐条复核（`<SC>` 为检出根目录）：

```powershell
cd <SC>
git log -1 --format='%H %ad %s' --date=iso
Get-Content packages\providers\src\utils\stream-watchdog.ts | Select-Object -First 140
Get-Content packages\providers\src\utils\error-kind.ts
Get-Content packages\agent-core\src\agent-loop.ts | Select-Object -Skip 434 -First 28
Select-String -Path packages\coding-agent\src\core\agent-session.ts -Pattern '_prepareRetry|_willRetryAfterAgentEnd'
```

ADMX 侧证据来自本仓库 `server/` 当前工作树。**注意**：本仓库存在大量预先存在的未提交改动，本文只读取、不修改；行号对应本次读取时的内容，改动后需重新定位符号。

---

## 1. 结论摘要

### 1.1 优先级结论

| 优先级 | 事项 | 一句话理由 |
| --- | --- | --- |
| P0 | 流生命周期可观测 + 事件级空闲 watchdog | ADMX 的 `http.Client{Timeout: 0}` 只依赖调用方 context，服务端不返回、无进展连接可无限挂起；Step-Code 用"事件间隔"而非"字节间隔"设界，且可禁用 |
| P0 | 终态识别：区分"正常结束 / 异常截断" | ADMX 把 `io.EOF` 当成功；Step-Code 三方适配器都要求终止信号，缺失即报 `stream_incomplete` 并归为 transient |
| P1 | 错误分类（结构化 kind） | Step-Code 明确"重试与准入不得依赖错误文本"；ADMX 目前只对 `reasoning_effort` 做文本匹配降级 |
| P1 | 安全重试：仅在无可见输出时重放，并从上下文移除失败消息 | Step-Code `_prepareRetry` 在重试前把失败 assistant 消息从 agent state 移除、保留在会话历史；这是"部分输出重放"风险的正解 |
| P2 | 持久化失败语义 | ADMX 中间 checkpoint 与终态写入都存在被忽略的返回值；`FinishMessage` 不返回错误 |
| P2 | 实时帧 / 持久 checkpoint 分离 | Step-Code 用显式 ephemeral 允许列表过滤序列化输出；ADMX 已有 60ms 合并与慢订阅摘除，缺的是"哪些帧可丢"的显式契约 |
| P3 | 派生索引可重建（若将来做检索） | Step-Code 索引库带 `application_id`、版本门控、损坏隔离；但 ADMX 消息主库是**权威数据**，绝不可照搬"坏了就重建" |
| P3 | 压缩触发与证据保留 | Step-Code 用 0.9 比例 + 8192 输出预留 + 每模型覆盖；ADMX 已有自己的压缩/召回体系，**不应重复建设**，只借鉴"配置非法时回退并告警"的做法 |
| P4 | telemetry 属性基数治理 | Step-Code 给每个属性声明 `cardinality: low|high` 与 `sensitive`；ADMX 指标若引入 session/run 标签会高基数爆炸 |

### 1.2 一句话总结

ADMX 的短板不在吞吐，而在**"异常的可见性与终态语义"**：一个挂起的流、一个被截断的流、一次失败的落库，目前都很难和"正常完成"区分。Step-Code 的价值主要不是它的代码，而是它把这三件事都做成了**可判定的状态**并写进了类型系统。

---

## 2. ADMX 现状基线（逐项取证）

| # | 现状 | 位置 | 影响 |
| --- | --- | --- | --- |
| A1 | HTTP 客户端 `Timeout: 0`，注释"由调用方 ctx 控制" | `server/llm.go:44` | 只有用户取消/进程退出能终止；服务端静默挂起无兜底 |
| A2 | SSE 逐行读取，`data:` 前缀解析 | `server/llm.go:302-316` | 无事件级计时；注释行、空行不刷新任何进度概念 |
| A3 | `[DONE]` → 成功返回；空 payload → `continue` | `server/llm.go:311-316` | 终止信号仅此一种 |
| A4 | `err == io.EOF` → 返回 `nil`（成功） | `server/llm.go:377-382` | **截断被当作成功**，`finish_reason` 缺失不可见 |
| A5 | 非 200 响应：读 8KiB、截断 500 字符后返回错误 | `server/llm.go:291-298` | 无状态码结构化分类，无 `Retry-After` |
| A6 | `reasoning_effort` 降级重试：仅在"错误文本含该参数 + 未产生输出"时 | `server/llm.go:217-256`，`emitted` 判定在 `:229-235` | 已有"有输出不重试"的正确原则，但只服务一个特定错误 |
| A7 | 已有测试锁定"任何输出后不重试" | `server/llm_effort_http_test.go:119`（`TestReasoningEffortRetryStopsAfterAnyOutput`） | 后续通用重试必须复用该不变式 |
| A8 | Agent context 无超时：`context.WithCancel(context.Background())` | `server/agent.go:137` | 一轮对话的总时长无界 |
| A9 | 中间落库 900ms 节流，错误被丢弃：`_ = ws.store.UpdateMessageParts(...)` | `server/agent.go:381-387` | 磁盘/忙碌故障静默 |
| A10 | 错误路径终态：`_ = UpdateMessageParts` + `FinishMessage`（无返回值） | `server/agent.go:456-458` | 终态是否落盘不可知 |
| A11 | 正常终态：`_ = UpdateMessageParts` + `FinishMessage` | `server/agent.go:493-495` | 同上 |
| A12 | 流式更新合并窗口 60ms，`Update` 内**每次**都 `json.Marshal(累计消息)` | `server/stream_updates.go:9`、`:26-36` | 高 token 速率下大量中间编码被覆盖（候选热点，未 profile） |
| A13 | 每事件写 deadline 30s | `server/pubsub.go:11-12`、`:152-161` | 已防慢客户端拖死写入 |
| A14 | 慢订阅队列（64）满即摘除，保留有序前缀 | `server/pubsub.go:91-99` | 已有有界背压 |
| A15 | Envelope 惰性单次编码 + 多订阅者共享 | `server/pubsub.go:78-110`（v1 已落地） | 已有 fan-out 优化 |
| A16 | `http.Server` 仅设 `ReadHeaderTimeout: 30s` | `server/server.go:269-272` | 无 `IdleTimeout`；SSE 长连接使 `WriteTimeout` 不可全局设置 |
| A17 | 请求体上限 128 MiB | `server/server.go:20-21`、`:321` | 已有 |
| A18 | 关闭流程 `Shutdown` 限时 2s | `server/server.go:289-314` | 运行中的轮次可能被截断（需确认产品期望） |
| A19 | SQLite：WAL + `busy_timeout(10000)` + 外键 | `server/store.go:157` | 已有基本韧性 |
| A20 | `UpdateMessageParts` 返回 error；`FinishMessage` 返回 void | `server/store.go:437-449` | 终态 API 无法表达失败 |
| A21 | 已有每次模型请求 TTFT / 生成耗时 / usage | `server/request_metrics.go:30-45` | 缺流停滞、截断、重试、落库失败指标 |

**已具备、不应重复建设的 ADMX 能力**（来自本仓库既有文档与代码）：约 60ms SSE 合并、约 900ms 落库节流、慢订阅摘除与快照重连、共享惰性 Envelope 编码、上下文压缩与事实块/召回编号体系、推理档位降级、标题异步生成。v1 已确认这些；v2 不再列为缺口。

---

## 3. Step-Code 机制详解（源码取证）

### 3.1 事件级流空闲 watchdog

**设计意图【证据】** `packages/providers/src/utils/stream-watchdog.ts:55-68` 的注释是这个机制的核心论证：

> "The HTTP idle timeout only sees bytes: a gateway that keeps sending SSE keep-alives while the model makes no progress holds the request open indefinitely (one request was observed producing 22 characters of thinking and then nothing for ~15 minutes). Keep-alives never become events, so this timer measures progress instead of traffic."

即：**度量"进展"，而不是"流量"**。

**关键实现【证据】**

| 行号 | 内容 |
| --- | --- |
| `:9` | `export const DEFAULT_STREAM_IDLE_TIMEOUT_MS = 300_000;`（注释说明它对标 Codex/DeepSeek 的 stream idle 窗口，并高于"接近满 1M 上下文时最慢的健康首字 ≈206s"） |
| `:73` | `if (!(options.idleTimeoutMs > 0) || !Number.isFinite(...)) return source;` —— **≤0 或非法即完全旁路**，不是"设成很小" |
| `:98-121` | 循环每取一个事件重新武装 timer；`stopRearming` 在 finally 中清理 |
| `:106` | hold 期间到点不作为超时；release 时 `arm()` 重新给整窗 |
| `:122-130` | 超时：`onTimeout()` 取消请求 → `iterator.return()` **分离等待**（`.catch(() => {})`）→ 产出 `errorKind: "transient"` 的错误事件 |
| `:28-53` | `StreamIdleHold` 是**计数信号量**：多处 acquire，最后一个 release 才重新武装 |

**超时后为何不等待【证据】** `:125` 注释："the wait is abandoned without waiting for the transport, because a read the abort interrupts can stay pending forever."（被 abort 打断的读可能永不 settle）。这一点对 Go 侧同样成立：`resp.Body.Close()` 与读 goroutine 的退出必须解耦，不能同步等待。

**配置接线【证据】** `packages/coding-agent/src/core/sdk.ts:435-438` 对**每条**流调用 watchdog，`idleTimeoutMs` 来自 `settingsManager.getProviderRetrySettings().streamIdleTimeoutMs`；`:399` 创建 `StreamIdleHold`，`:405` 把 `holdIdleWatchdog` 交给 `modelFetch`（即"卡在服务端排队时暂停计时"）。

**默认值来源【证据】** `core/settings-manager.ts:946-956`：`settings.retry?.provider?.streamIdleTimeoutMs` 为合法有限且 `>=0` 才采用，否则用 `DEFAULT_STREAM_IDLE_TIMEOUT_MS`；注释明确"无效值保留默认，避免意外关闭边界"。测试 `test/stream-idle-watchdog.test.ts:110-115` 断言：`-1` → 300_000，显式 `0` → 0（禁用）。

**对 ADMX 的适用性**：**高**，但必须改造。差异不是"有没有超时"，而是 ADMX 的超时来源（A1/A2）只有调用方 context。要点：
- Go 侧没有"事件流包装器"这一层，watchdog 应做在 `streamOnce` 的读取循环内（`server/llm.go:302-383`），以"成功解码并产生有效 delta 或终止信号"作为进展。
- ADMX 目前**没有**"等待服务端排队"的可暂停阶段，因此不需要 `StreamIdleHold` 等价物；若将来引入并发准入（见 F6），才需要。
- 300s **不可直接采用**：Step-Code 的依据是它自己的模型分布（最慢健康首字 ≈206s）。ADMX 必须先量自己的 TTFT/事件间隔分布（见 F0）。

### 3.2 三层终态判定

Step-Code 在三个层次上都拒绝"无信号即成功"，这是与 ADMX（A4）最本质的差异。

**第一层：provider 适配器【证据】**

- OpenAI Completions：`api/openai-completions.ts:576-584` 记录 `finish_reason` → `:690-698`
  ```ts
  if (!hasFinishReason && !compat.supportsFinishReason) {
      output.stopReason = output.content.some((b) => b.type === "toolCall") ? "toolUse" : "stop";
  }
  …
  if ((compat.supportsFinishReason && !hasFinishReason) || output.stopReason === "pending") {
      throw new Error("Stream ended without finish_reason");
  }
  ```
  即：**默认要求 `finish_reason`**，缺失就抛错；只有显式声明"该供应商不提供 finish_reason"（`compat.supportsFinishReason = false`）时，才退化为按内容推断。
- 该 compat 的检测侧 `:1643` 对全部 OpenAI-compatible 返回 `supportsFinishReason: true`；`:1696` 允许 `model.compat.supportsFinishReason` 显式覆盖。**推断**：这是为少数网关留的出口，而非默认宽松。
- Anthropic：`api/anthropic-messages.ts:421-455` 维护 `sawMessageStart` / `sawMessageEnd`；循环结束后 `if (!sawMessageEnd) throw new ProviderStreamError(… "stream_incomplete")`；停在半截事件亦报 `stream_incomplete`（`:441-446`，配合 `ServerSentEvent.complete` 标志 `:259-265`）。
- OpenAI Responses：`api/openai-responses-shared.ts:763-765` `if (!sawTerminalResponseEvent) throw new Error("OpenAI Responses stream ended before a terminal response event")`；`:770-780` 还拒绝"toolUse 但 tool call 未收完"的消息。

**第二层：agent 循环规范化【证据】** `packages/agent-core/src/agent-loop.ts:435-461`

```ts
for await (const event of response) {
    if ("partial" in event) partial = event.partial;
    terminal = event.type === "done" || event.type === "error";
    yield event;
    if (terminal) return;
}
truncated = true;
throw new Error("The model response ended before completion");
} catch (error) {
    if (terminal) throw error;
    const message = interruptedResponse(partial, model, signal, error);
    const errorKind = signal?.aborted ? undefined : truncated ? "transient" : classifyProviderError(error);
```

三个要点：
1. **保留了 partial**（`interruptedResponse(partial, …)`，`:469-485`）：截断时已有内容不丢。
2. **截断被强制归为 `transient`**（`truncated ? "transient"`），与"供应商返回的 4xx"区分开——这直接决定它是否可重试。
3. **用户取消不产生 errorKind**（`signal?.aborted ? undefined`）：取消不是故障。

**第三层：完成度分类【证据】** `packages/providers/src/utils/incomplete-turn.ts`

| 行号 | 规则 |
| --- | --- |
| `:10` | `"missing_tool_call" | "no_visible_output" | "truncated_without_output"` |
| `:13-18` | 三条面向用户的固定文案（无正文/无调用/触顶未产出） |
| `:53-63` | 只有 `stop` 与 `toolUse` 可能"不完整"；`error`/`aborted`/`length` 各有归属；**正文或 toolCall 任一存在即算完成** |
| `:57-59` | `toolUse` 必须真的有 `toolCall`——文本不能兑现工具承诺 |
| `:78-82` | `length` + 无正文 + 无 toolCall = `truncated_without_output` |
| `:70-76` | 注释解释了为何不能靠压缩修复：模型已花光输出预算，重放会把"退化的内容"变成下一轮输入 |

**落地方式【证据】** `agent-loop.ts:418` 把分类结果写回消息本身：`finalMessage.incomplete = classifyIncompleteAssistantTurn(finalMessage);`，注释强调"循环本身忽略该字段，由产品会话决定是否恢复"。

**对 ADMX 的适用性**：**高，但需分阶段**。ADMX 的 `AgentEvent`/`RunComplete` 已有 `EmptyOutput` 字段（`server/proto.go:391`），说明"空输出"概念已在契约里，但**缺少"截断 vs 正常"的区分**和"为何不完整"的原因枚举。建议：
- 先只做**分类与上报**（新增原因字段与日志），不改现有 `stop`/错误行为；
- 待有真实 provider fixture 覆盖后，再决定是否把"无终止信号的 EOF"升级为错误。

### 3.3 结构化错误分类

**设计原则【证据】** `packages/providers/src/utils/error-kind.ts:1-10`：

> "Retry and admission decisions must not depend on how a provider happens to word its error text."

`:36` 再次强调 machine-readable code 是"compared exactly, never searched in text"。

**分类次序【证据】** `:76-101`：quota 码 → 402 → 429/限流码 → 401/403/认证码 → 408/409/≥500/transient 码 → 其他 4xx = `invalid_request` → 连接错误名 → 网络错误码 → 递归 `cause`（深度 ≤3）。

**信号来源【证据】** `:103-135`：状态码依次取 `status` / `statusCode` / `$metadata.httpStatusCode`；code 收集遍历 `code`/`type` 字段（排除字面量 `"error"`），并会解析 JSON 字符串体、深入 `error` 键。

**不可重试的具体清单【证据】** `packages/providers/src/utils/retry.ts:7-24`：把 `GoUsageLimitError`、`FreeUsageLimitError`、`Monthly usage limit reached`、`insufficient_quota`、`out of budget`、`quota exceeded`、`billing` 单列为**永不重试**——因为它们是账户/计费状态，重试只会重复失败。

**错误文本规范化【证据】** `packages/providers/src/utils/error-body.ts:1-16` 解释：网关返回的非 2xx 体常被 SDK 吞掉，只剩 `"403 status code (no body)"`；`:61-92` 按 SDK 字段形状探测状态与 body；`:112-117` 只接受**普通对象**作为 body（AWS SDK 的响应包装类会被误当 body 打印成垃圾）；`:16` 上限 4000 字符。

**对 ADMX 的适用性**：**高**。ADMX 现在只有一个错误字符串（`server/llm.go:291-298`、`:320`、`:288`），Agent 层原样放进 `runErr`。建议引入 `kind` 枚举并让它**只由状态码/code 决定**；文本匹配仅作历史兼容兜底，且必须显式标注为 fallback。

### 3.4 重试的三个层次（不要照搬）

Step-Code 实际有**三套**重试，职责不同：

| 层 | 位置 | 默认 | 退避 | 可重试判据 |
| --- | --- | --- | --- | --- |
| Provider 请求建立 | `utils/provider-retry.ts:142-161` | `maxRetries = options.maxRetries ?? 0`（`:146`） | `min(0.5·2^n, 8)s × (1−rand·0.25)`（`:102-103`） | 408/409/429/≥500；`x-should-retry` 可覆盖（`:58-70`） |
| Agent 轮次 | `coding-agent/core/agent-session.ts:4815-4874`、`utils/retry.ts:167-216` | 通用 `maxRetries` 3、`baseDelayMs` 2000（`settings-manager.ts:918,923`） | `baseDelayMs·2^(n−1)`，**无 jitter**（`agent-session.ts:4833`） | `isRetryableAssistantError`：`errorKind` 权威，否则正则（`retry.ts:227-236`） |
| 限流专项 | `core/rate-limit.ts:8-15` | `rateLimitMaxRetries` 3，clamp 0–20（`settings-manager.ts:919-922`） | 优先 `retryAfterMs`；否则 `min(30s, 1s·2^(n−1)) × (0.75+rand·0.25)` | **仅** `stopReason==="error" && errorKind==="rate_limit"` |

**关键细节【证据】**：

- `provider-retry.ts:72-86`：服务端要求的延迟超过 `maxRetryDelayMs`（默认 60s）时**立即抛错**而不是硬等；`:27-47` 解析顺序是 `retry-after-ms`（空串不算 0）→ `retry-after`（纯数字=秒，否则按 HTTP-date）。
- `retry.ts:131-147` 的 sleep 可被 signal 中断；`agent-session.ts:4854-4871` 取消时把两个计数器归零并 emit `auto_retry_end`。
- `agent-session.ts:4821-4824`：限流与普通错误**分开计数**，避免限流重试吃光普通重试预算。

**对 ADMX 的适用性**：**中，且必须简化**。ADMX 是单进程内嵌 sidecar，没有 SDK 隐式重试，**不需要三层**。建议只保留一层（见 F3），并明确：
- 限流与普通暂态共享**总预算**还是分开计数，需产品决策（Step-Code 选择分开，理由是 429 通常由服务端窗口决定，与网络抖动不同源）；
- ADMX 已有 `emitted` 保护（A6/A7），这是必须继承的不变式。

### 3.5 重试与"已有部分输出"的隔离

**这是 v1 未展开、但风险最高的一点。**

**证据【证据】** `packages/coding-agent/src/core/agent-session.ts:4847-4851`：

```ts
// Remove error message from agent state (keep in session for history)
const messages = this.agent.state.messages;
if (messages.length > 0 && messages[messages.length - 1].role === "assistant") {
    this.agent.state.messages = messages.slice(0, -1);
}
```

含义：**失败的那条 assistant 消息从"送模型的上下文"里移除，但保留在会话历史中**。于是：
- 下一轮请求不会看到半截答案，避免模型被自己的截断输出带偏；
- 用户侧仍能看到失败记录（可审计）；
- 重试不会产生"两条 assistant 回复"在上下文里并存。

**配合的边界【证据】**：
- `retry.ts:181-190`：`aborted` 终止不重试；非 `error` 直接返回。
- `agent-loop.ts:492-520`：`length` 截断时，该消息里的 tool call **全部失败化、不执行**（`failToolCallsFromTruncatedMessage`），理由是参数可能被截断。
- `incomplete-turn.ts:70-76`：`truncated_without_output` 不做"压缩后重放"，因为重放会把退化内容喂回去。

**对 ADMX 的适用性**：**高，且必须先做**。ADMX 的 `agent.go` 在 `step` 循环里已经 `CreateMessage` 落库 assistant 消息（`:358-365`），如果要加自动重试，必须定义：
- 失败消息是否从 `workingMessages` 视野中排除（否则模型看到自己的半截输出）；
- 是否保留在 `messages` 表（建议保留，与 Step-Code 一致，且便于排障）；
- 工具调用已执行时的重试边界（建议：一旦有任何工具执行，禁止自动重放）。

### 3.6 事件耐久性：durable / ephemeral

**设计论证【证据】** `packages/coding-agent/src/core/session-event-durability.ts:1-24`：两类消费者对"量"的诉求相反——渲染实时视图的消费者需要高频但可丢帧；保留记录的消费者需要每条事实但拒绝冗余。注释明确指出一次事故：把子 agent 的实时进度按 delta 写进日志，导致 GB 级文件。

**分类规则【证据】**：
- `:50-54` **显式允许列表**（只有 3 个类型是 ephemeral）：`message_update`、`tool_execution_update`、`model_queue`。
- `:21-23` 允许列表的方向被刻意选为"默认 durable"：新加事件若忘记分类，只会多写、不会漏写。
- `:39-41` 还给了**判据**：只有当"后继事件携带权威完整值"时，才能标 ephemeral；`bash_execution_update` 因为是 delta 而非 snapshot，被明确排除。

**落地【证据】** `packages/coding-agent/src/modes/json-event.ts:203`：
```ts
if (isEphemeralSessionEvent(event) && options.includeLiveEvents !== true) return undefined;
```
即：序列化传输默认丢 ephemeral，进程内订阅者不受影响（`session.subscribe` 直接拿）。

**对 ADMX 的适用性**：**中**。ADMX 的 SSE 本来就是瞬时通道，不存在"事件日志膨胀"问题；真正对应的是"哪些 `message.updated` 可以合并/丢弃"。ADMX 已有 60ms 合并（A12），方向上已经一致。**建议只借鉴判据而非机制**：写清楚"可丢帧必须能被后续完整快照重建"，并据此审查现有合并是否安全。

### 3.7 派生索引库：可重建 vs 权威数据

**证据【证据】** `packages/coding-agent/src/core/session-index/schema.ts`：
- `:7-11` 开宗明义："The database is derived from the session JSONL files: any version or integrity problem is resolved by rebuilding it, never by touching the session files."
- `:14` `application_id = 0x53544358`（"STCX"）用于识别"这是不是我们的库"；`:32-37` 不匹配则抛 `ForeignDatabaseError` 而**不修改**。
- `:19-27` 版本策略：major 进文件名，minor 用 `user_version` 就地迁移；FTS 定义变更只重建 FTS 表。
- `:159-190` 打开前只读探测（missing/empty/ours/foreign/corrupt）。
- `:197-211` 损坏隔离：改名备份，最多保留 1 份，失败则删除（因为是派生物）。
- `:317-326` 连接参数：`timeout: 5000`、`foreign_keys=ON`、`journal_mode=WAL`、`synchronous=NORMAL`。

**worker 侧【证据】** `session-index/session-index-worker.ts`：
- `:7-10` "the only owner of the SQLite connection"，请求在文件同步之间被服务。
- `:36-37` `YIELD_EVERY_MS = 20`、`REFRESH_BUDGET_MS = 30`。
- `:155-158` 查询前只在预算内刷新最新文件，超预算则转后台 reconcile（"a long backfill never blocks a search for more than one file"）。
- `:45-49` 致命错误（malformed/not a database/disk I/O）→ `degraded`，客户端退回扫描。

**对 ADMX 的适用性**：**低（且必须明确拒绝照搬）**。ADMX 的 `<workdir>/.admx/admx.db` 是**权威业务数据**（会话、消息、读凭证），不是派生物。把"损坏即重建"搬过去等于数据丢失。可借鉴的只有三点：
1. 打开前做只读健康探测并区分"外部库/损坏/正常"；
2. 单写入者或有界并发的访问模型 + 明确的让出点；
3. `synchronous`/`timeout` 等连接参数的显式选择与记录。

### 3.8 压缩触发与证据保留（ADMX 已有，勿重复建设）

**证据【证据】** `packages/coding-agent/src/core/compaction/trigger-policy.ts`：
- `:18-20` `DEFAULT_COMPACTION_TRIGGER_RATIO = 0.9`，范围 `0.5–0.95`。
- `:22-28` `MIN_RESPONSE_OUTPUT_TOKENS = 8192`；注释解释了为什么不能只按比例：小窗口（32K）下 15% 余量可能小于"安全边距 + 输出预留"，会在压缩触发前就把输出夹到几乎为零。
- `:81-96` 非法配置**回退默认并产生警告字符串**（`warnings.push(...)`），不是静默忽略。

**证据【证据】** `compaction/summary-overflow.ts:14-38`：压缩请求本身溢出时，降级策略按"原子组"丢弃历史——**不切断未完成的工具调用**（`pending` 集合非空则不分组），因为半截工具历史无法安全归约；`:40-44` 明确保护"最新真实用户请求、最新 assistant 与工具批、尾部上下文"。

**对 ADMX 的适用性**：**低**。ADMX 已有 `shouldAutoCompact`、事实块、`#N` 归档与 recall 取回（见 `doc/admAgent-fact-block-and-recall-refs-plan.md` 与项目记忆中的 128K 最低线约定）。重复实现会破坏既有对拍基线。唯一值得借用的是：**配置非法时回退 + 告警，而非静默**。

### 3.9 telemetry 属性基数治理

**证据【证据】** `packages/telemetry/src/index.ts:26-45`：每个属性都声明 `type`、可选 `values`（枚举）、`sensitive?: boolean`、`cardinality?: "low" | "high"`；`:57-64` span 定义包含 start/end 属性与 status 判定。

**对 ADMX 的适用性**：**高（成本极低）**。ADMX 若新增指标，必须先声明基数等级。**推断**：`session_id`/`run_id` 属 high cardinality，只能进日志或 trace，**不能**进聚合指标标签。

---

## 4. 差异矩阵

| # | 维度 | ADMX（取证） | Step-Code（取证） | 差距 | 建议 |
| --- | --- | --- | --- | --- | --- |
| D1 | 流停滞检测 | 无事件级计时（A1/A2） | 事件级 watchdog，可禁用（3.1） | **大** | F1 |
| D2 | 截断判定 | EOF 即成功（A4） | 三层拒绝无信号成功（3.2） | **大** | F2 |
| D3 | 错误分类 | 字符串（A5） | 结构化 kind，禁文本匹配（3.3） | **大** | F3 前置 |
| D4 | 重试 | 仅 `reasoning_effort`（A6） | 三层分工（3.4） | 中 | F3（单层） |
| D5 | 部分输出隔离 | 有 `emitted` 保护（A6/A7），无"移除失败消息" | 从 state 移除、历史保留（3.5） | 中 | F3 规则 |
| D6 | 完成度分类 | 仅 `empty_output`（A21 附近） | 三原因枚举（3.2） | 中 | F2 |
| D7 | 落库失败 | 忽略返回值（A9/A10/A11/A20） | 明确返回与处理 | **大** | F5 |
| D8 | 实时帧契约 | 60ms 合并 + 摘除（A12/A14） | ephemeral 允许列表 + 判据（3.6） | 小 | F7（文档级） |
| D9 | 索引/库健康 | WAL + busy_timeout（A19） | 派生库可重建（3.7） | 不可比 | 只借探测思路 |
| D10 | 压缩 | 已有体系 | 比例 + 输出预留 + 告警（3.8） | 小 | 不实施 |
| D11 | 指标基数 | 无显式约定 | cardinality/sensitive 声明（3.9） | 小 | F0 |
| D12 | SSE fan-out | 已优化（A15） | —（不同形态） | 已完成 | 不再动 |

---

## 5. 功能规格

每条包含：问题 → 目标 → 设计 → 接口 → 错误语义 → 配置 → 观测 → 兼容 → 验收 → 回滚。

### F0（P0，前置）观测与基线

**问题**：没有基线就无法判断 F1/F2 是否误杀、F4 是否值得做。

**设计**：
- 在**现有** `modelRequestMetrics`（`server/request_metrics.go:18-45`）上扩展，不新建体系。
- 新增字段（全部随 message parts 持久化，与既有 `model_metrics` 同址）：

| 字段 | 含义 | 取值 |
| --- | --- | --- |
| `event_gap_max_ms` | 相邻**有效**事件的最大间隔 | 非负整数 |
| `event_gap_p95_ms` | 同上，P95（可在会话级聚合） | 非负 |
| `first_event_ms` | 从请求开始到首个有效事件 | 非负 |
| `terminal_signal` | `done` / `finish_reason` / `eof_only` / `error_chunk` / `timeout` / `cancel` | 枚举 |
| `stream_outcome` | `complete` / `truncated` / `stalled` / `aborted` / `failed` | 枚举 |
| `error_kind` | `rate_limit` / `quota` / `auth` / `transient` / `invalid_request` / 空 | 枚举 |

- "有效事件"定义（必须写进代码注释与文档）：**成功解码、且产生 `Reasoning`/`Content`/`ToolID`/`ToolName`/`ToolArgs`/`FinishReason` 或有效 usage 的块**。空行、注释行、仅 role 的块、非法 JSON 不算。
- 日志：仅在 `stream_outcome != complete` 或 `error_kind` 非空时写一条结构化日志，含 session/message/run 标识与上述枚举，**不含正文与 API key**。

**观测约束（借鉴 3.9）**：这些字段是**每请求**属性，允许进入 message parts；**不得**作为聚合指标标签。聚合指标只允许 `{model, provider, error_kind, stream_outcome}`（全部 low cardinality）。

**验收**：
- 单测：用假 SSE 服务器构造 6 种终止形态，断言 `terminal_signal`/`stream_outcome` 正确。
- 断言：`event_gap_max_ms` 不被纯注释行刷新（构造 3 个心跳 + 1 个内容块）。
- 断言：持久化后重新打开数据库可读回（沿用 `request_metrics_test.go` 的既有断言风格）。

**回滚**：纯增量字段，删除字段即回滚；旧库无该字段时读取为空。

---

### F1（P0）Provider 流空闲 watchdog

**问题**：服务端不返回且不发数据时，请求无限挂起（A1）。

**目标**：在**不产生误杀**的前提下，把"无进展"变成一个可判定、可上报、可取消的状态。

**设计（Go 侧形态）** —— 与 Step-Code 的对应关系写清楚：

| Step-Code 概念 | ADMX 落地位置 | 说明 |
| --- | --- | --- |
| `withStreamIdleWatchdog` 包装器 | `streamOnce` 内的一段受控计时逻辑 | ADMX 是同步读取循环，不需要额外 goroutine 包装流 |
| `idleTimeoutMs` | `llmOptions` 或 client 字段 | 见"配置" |
| 每次事件重新武装 | 每解析出一个有效事件就 `lastProgress = now` | 单次比较，不用 timer 重置 |
| `onTimeout()` 取消请求 | 派生 `reqCtx, cancel := context.WithCancel(ctx)`，超时调 `cancel()` + `resp.Body.Close()` | 必须有 |
| `iterator.return()` 分离等待 | **不**同步等待读取 goroutine；`ReadString` 返回后即退出 | 对应 `stream-watchdog.ts:125` 的"abandon without waiting" |
| `StreamIdleHold` | **不实现** | ADMX 无"服务端排队"阶段；引入 F6 后再评估 |
| `errorKind: transient` | 新增 `error_kind=transient` | 与 F3 共用 |

**实现要点（关键，避免踩坑）**：
1. **不能用 `http.Client.Timeout`** 实现：它是"整个请求（含读 body）的总时长"，会切断合法的长生成。
2. **不能依赖 `SetReadDeadline` 的作用域**：ADMX 的读取在 `bufio.Reader` 之上，deadline 需通过 `net.Conn` 设置且会影响后续复用；优先用 context 取消 + `Body.Close()`。
3. **必须区分三种等待**：等待响应头（受 `ReadHeaderTimeout`/transport 的 `ResponseHeaderTimeout` 约束）／等待首个有效事件／事件间隔。**建议只对后两者设界**，首个事件用更宽的值（因为含 prefill）。
4. **超时后必须让 `streamOnce` 返回可分类错误**，而不是 `nil`，否则 F2 无法工作。
5. **用户取消优先**：若 `ctx.Err() != nil`（父 context），一律归为 `canceled`，不归为 `stalled`。对应 `agent-loop.ts:457` 的 `signal?.aborted ? undefined`。

**接口**：
```go
type streamPolicy struct {
    FirstEventTimeout time.Duration // 等待首个有效事件；0 = 不限
    IdleTimeout       time.Duration // 相邻有效事件最大间隔；0 = 不限
    Enabled           bool
}
```
放 `LLMClient` 或作为 `Stream` 的参数；**默认全部为 0（不限）**，即行为与现在完全一致。

**错误语义**：新增可识别错误 `stalled: no provider event for Xs (idle timeout)`；`error_kind=transient`；**不**写进会话消息正文。

**配置**：先只从环境变量或配置读取，**默认关闭**；开启前必须完成 F0 的分布统计。

**观测**：`stream_outcome=stalled`、`event_gap_max_ms`、`idle_timeout_enabled`。

**兼容影响**：默认关闭时零影响。开启后，原本会永久挂起的轮次变成错误终态——这是有意的行为变更，需要 release note。

**验收（逐条对应 Step-Code 的测试矩阵）**：

| 用例 | 断言 |
| --- | --- |
| 首个事件前停滞 | `stalled`，且请求被取消（服务端观测到连接断开） |
| 首片后停滞 | 保留已收到内容，`stream_outcome=stalled` |
| 持续注释心跳 + 无有效事件 | **必须**超时（这是该机制存在的理由） |
| 长间隔但有效输出（间隔 0.8×IdleTimeout） | 不超时 |
| 父 context 取消 | 归 `canceled`，不归 `stalled`，不重试 |
| 超时后再调用同一 client | 仍可正常工作（无 goroutine/连接泄漏；用 `runtime.NumGoroutine()` 前后对比） |

**回滚**：`Enabled=false` 即完全回到当前行为。

---

### F2（P0）终态识别与截断分类

**问题**：`io.EOF` → 成功（A4），截断不可见。

**目标**：把"是否收到终止信号"变成显式状态，并与"是否可重试"解耦。

**设计（三态模型）**：

```
terminalSignal: done | finish_reason | none
streamOutcome:  complete | truncated | failed | aborted
```

判定表（**这是本文最需要评审的一节**）：

| 终止信号 | 有可见输出 | 结果 | 与 ADMX 现状的差异 |
| --- | --- | --- | --- |
| `[DONE]` | 任意 | `complete` | 与现状一致 |
| 无 `[DONE]`，但有 `finish_reason` | 任意 | `complete`（`terminal_signal=finish_reason`） | **新增**，兼容只发 finish_reason 的网关 |
| 无 `[DONE]`、无 `finish_reason`，EOF | 有 | `truncated` | **变更**：现状是 `complete` |
| 无 `[DONE]`、无 `finish_reason`，EOF | 无 | `truncated`（可再细分 `no_visible_output`） | **变更** |
| HTTP 非 200 | — | `failed` | 现状一致（但需带 kind） |
| error chunk | — | `failed` | 现状一致 |
| context 取消 | — | `aborted` | 现状一致 |

**分两步落地（重要，降低对拍风险）**：

- **F2a（只观测）**：按上表计算 `stream_outcome`，但**仍然返回 `nil` 错误**，仅写日志与指标。用于在生产/自测中统计"有多少请求会在收紧后变成错误"。
- **F2b（收紧）**：在 F2a 数据证明"几乎所有正常请求都带终止信号"之后，把 `truncated` 变成错误（`error_kind=transient`）。

**兼容出口（照抄 Step-Code 的思路，但用 ADMX 的配置形态）**：新增 provider 级兼容开关 `supports_finish_reason`（默认 `true`），允许对已知不发 `finish_reason` 且以 EOF 正常结束的网关显式关闭要求。**推断**：ADMX 目前主要走 OpenAI-compatible，需先抽样确认目标供应商是否总带 `[DONE]`。

**完成度分类（对应 3.2 第三层）**：在 `RunComplete` 上新增 `incomplete_reason`（枚举：`missing_tool_call` / `no_visible_output` / `truncated_without_output`），**仅上报，不改变现有停止逻辑**。注意 ADMX 已有 `EmptyOutput`（`server/proto.go:391`），新枚举必须与它保持一致语义，不能出现两个互相矛盾的"空"。

**验收**：

| 用例 | 断言 |
| --- | --- |
| `[DONE]` 正常结束 | `complete`，无新错误 |
| 只有 `finish_reason` 后 EOF | `complete`（`terminal_signal=finish_reason`） |
| 输出后 EOF 无信号 | F2a：`truncated` + 仍 `nil`；F2b：错误且 `error_kind=transient` |
| 空响应 EOF | `truncated` + `incomplete_reason=no_visible_output` |
| `tool_use` finish 但无 tool_call | `incomplete_reason=missing_tool_call` |
| usage-only 尾块后 EOF | 不误判为截断（usage 不算终止信号，但需与 `[DONE]` 组合判断） |
| 用户取消 | `aborted`，不进 `truncated` |

**回滚**：F2b 可用同一个 `supports_finish_reason` 开关退回 F2a；F2a 本身是纯观测。

---

### F3（P1）结构化错误分类与单层安全重试

**问题**：错误是字符串（A5）；无语义化重试（A6 仅一个特例）。

**目标**：让"能不能重试"由状态码/code 决定，且**永不重放已产生可见输出或已执行工具的请求**。

**F3.1 错误分类**（先做，独立可用）：

```go
type ErrorKind string // rate_limit | quota | auth | transient | invalid_request
```
分类顺序（**照 Step-Code 的次序，去掉不适用项**）：
1. 显式 quota code（`insufficient_quota`、`billing` 等）→ `quota`
2. HTTP 402 → `quota`
3. 429 / 限流 code → `rate_limit`
4. 401 / 403 → `auth`
5. 408 / 409 / ≥500 / 网络错误（`ECONNRESET` 等）→ `transient`
6. 其他 ≥400 → `invalid_request`
7. 上述都无 → 空（交给历史文本兜底，且**只在 F3 内部**使用）

**注意 Go 特有点**：ADMX 的 `fmt.Errorf("LLM HTTP %d: %s", ...)`（`server/llm.go:297`）把状态码拼进了字符串。改造应保留 `statusCode` 字段并用 `%w` 包装底层错误，使 `errors.As` 可取状态与 code；**不要**继续依赖字符串前缀解析。

**F3.2 重试规格**：

| 项 | 取值 | 理由 |
| --- | --- | --- |
| 层数 | **1 层** | ADMX 无 SDK 隐式重试；多层会导致指数叠加 |
| 触发前提 | 未产生任何可见 delta（沿用 A7 的 `emitted` 不变式）**且** 未执行任何工具 | 见 3.5 |
| 可重试 kind | `rate_limit`、`transient` | 同 Step-Code |
| 不可重试 | `quota`、`auth`、`invalid_request` | 同 Step-Code，`quota` 明确列入 `retry.ts:7-24` |
| 次数 | 普通暂态 1 次；限流独立计数 2 次（**建议值，待评审**） | 限流由服务端窗口决定，值得多等一次 |
| 退避 | 优先服务端 `Retry-After`/`retry-after-ms`；否则 `min(2^n 秒, 8s) × jitter(0.75–1.0)` | 借鉴 `provider-retry.ts:102-103` 与 `rate-limit.ts:14` |
| 上限 | 单次等待 ≤ 60s；累计重试时间 ≤ 120s | 借鉴 `maxRetryDelayMs = 60000`（`settings-manager.ts:950`） |
| 取消 | sleep 必须可被 context 中断；中断即归 `canceled` | 同 `retry.ts:131-147` |
| 失败消息处理 | 见下方 | 最关键 |

**失败消息处理（对应 3.5）**：
- 重试前，把该 assistant 消息标记为 `superseded`（新增列或 parts 内标记），使其**不出现在送给模型的历史**中；
- 保留在数据库中供排查（对应 Step-Code "keep in session for history"）；
- 最终成功的那条消息不带 `superseded`；
- 若重试全部失败，保留最后一次为正式结果，其余标记 `superseded`。

**明确不做**：任何"部分输出继续生成"（续写）。Step-Code 也没有做，且其 `incomplete-turn.ts:70-76` 明确论证了退化风险。

**验收**：

| 用例 | 断言 |
| --- | --- |
| 429 带 `Retry-After: 5` | 等待 ≈5s（容忍 jitter），请求数 +1 |
| 429 带 `Retry-After` 超过上限 | 不等待，直接返回错误并携带建议 |
| 500 / 连接重置 | 重试 1 次 |
| 401 / 403 / 402 / `insufficient_quota` | **不**重试 |
| 首个 delta 之后 429 | **不**重试，保留已输出内容 |
| 已执行工具调用后失败 | **不**重试 |
| 退避期间用户取消 | 立即结束，`canceled`，无额外请求 |
| 重试成功 | 会话历史中失败消息标记 `superseded` 且不进入下一轮上下文 |

**回滚**：重试次数配置为 0 即退回当前行为（分类逻辑可保留，独立有用）。

---

### F4（P2，先测量）流式聚合与 checkpoint 成本

**问题（A12 + 3.1 观察）**：`streamUpdates.Update` 每次都对**累计**消息 `json.Marshal`，而合并器随后可能丢弃。

**注意**：这是**候选**热点。Step-Code 的对应证据是 `agent-loop.ts:396-404`——它每个 delta 都 `message: { ...partialMessage }` 浅拷贝并发事件，但**不做 JSON 序列化**；序列化只在 `toJsonEvent`（`json-event.ts`）按需发生，且对 ephemeral 直接返回 `undefined`（`:203`）。

即 Step-Code 的模型是：**内存里传结构体，序列化在边界且可跳过**；ADMX 是**在合并前就序列化**。

**先做（P2 第一步，纯测量）**：
- 新增 `BenchmarkStreamUpdatesLongOutput`：输出长度 4K/32K/128K，delta 大小 1B/16B/1KB，对比 "现状" 与 "仅在 flush 时序列化" 两个变体。
- 记录 `ns/op`、`B/op`、`allocs/op`，并附 `-cpuprofile` 摘要。

**若确认值得优化**，设计约束（不可破坏的不变式）：
1. 首片必须立即发布（现有行为）。
2. `Close()` 必须同步冲刷尾片，且终态之后不得出现旧更新（现有 `stream_updates.go:74-77` 的锁内发布语义）。
3. timer 不得读取正在被流回调修改的 map/slice（现有 `:26-36` 在调用线程序列化，正是为此）。
4. **不得**为了省序列化而降低 checkpoint 频率（两者独立）。

**可行方向（供评审，不预设）**：把"序列化"从 `Update` 移到 `flushLocked`，并在锁内对**已冻结的副本**序列化。风险：需要保证副本本身不可变（现有代码依赖"调用线程串行"这一前提）。

**验收**：benchmark 有明确收益；`go test -race` 通过；`stream_updates_test.go` 与 `agent_stream_test.go` 全绿；长输出端到端耗时下降可复现。

---

### F5（P2）持久化失败语义

**问题**：A9/A10/A11/A20 —— 三条写入路径都可能静默失败，且 `FinishMessage` 无法报告失败。

**目标**：让"消息是否真的落盘"成为可观测、可上报的事实。

**设计**：
1. `FinishMessage` 改签名为 `error`（内部已是 `_, _ =`，改起来安全）；调用方按 `errors.Is` 分类记录。
2. 终态写入顺序固定：`UpdateMessageParts(final)` → `FinishMessage` → 发布终态事件。**任一步失败**：
   - 仍必须发布终态事件（否则 UI 永久 busy）；
   - 事件中附带非致命标记（如 `run_complete.persist_error`，**需评审是否会破坏桌面端解析**）；
   - 写一条 error 级结构化日志，含 message id 与错误类别。
3. 中间 checkpoint（`agent.go:381-387`）失败：不中断流，但累计失败计数；若同一轮内连续失败超过阈值（建议 3），在终态标记 `persist_degraded`。
4. **不**做自动重试落库（SQLite 本地写失败通常是磁盘/权限问题，重试无益）。

**验收**：

| 用例 | 断言 |
| --- | --- |
| 注入 `UpdateMessageParts` 失败 | 流继续；日志有记录；终态事件仍发出 |
| 注入 `FinishMessage` 失败 | 同上，且 `persist_error` 可观测 |
| SQLite `busy_timeout` 触发 | 不 panic、不永久 busy |
| 磁盘只读 | 同上 |
| 正常路径 | 无新增日志噪音（不能每次成功都打日志） |

**回滚**：签名变更需一次性改完调用点（约 3 处）；行为回滚只需忽略返回值（回到现状）。

---

### F6（P3）并发准入与背压（条件实施）

**问题**：ADMX 有 per-session 队列（10）与 1000 step 上限，但跨 session 的 provider 并发无量控（A8 附近）。

**判断依据**：Step-Code 有 `model_queue` 概念（`session-event-durability.ts:43-48` 提到"a model request waiting in a server-side line"）与 `StreamIdleHold`（3.1），说明它确实存在"服务端排队"阶段。**但**：ADMX 是单用户桌面 sidecar，并行度天然有限。

**建议**：**先测量，再决定**。若 `session` 并发数的 P99 长期 ≤2，则此功能无收益，标记为 `cancelled` 并记录理由。

若实施，规格：
- 全局 `semaphore`（默认容量 = CPU 核数或 4，取小）；
- 获取失败进入**有界** FIFO 等待队列（默认 32），超界返回 429；
- 等待期间若 session 被取消，从队列摘除（避免占位）；
- 等待超过 `FirstEventTimeout` 的部分应被 `StreamIdleHold` 等价物豁免——**这是唯一需要引入 hold 的场景**。

---

### F7（P3，文档级）实时帧契约

**问题**：60ms 合并的安全前提（"丢弃中间帧可由终态重建"）没有被写下来。

**设计**：在 `doc/source-agent-server.md` 增补一节，明确：
- 可合并/可丢帧的判据（照 `session-event-durability.ts:39-41` 的"后继事件携带权威完整值"）；
- 不可丢的事件清单：`message.created`、`message.updated`（终态）、`permission_request/notification`、`agent_event`（error）、`run_complete`；
- 合并窗口与 checkpoint 窗口**独立配置**，不互相推导。

**验收**：文档评审通过；无代码变更。

---

## 6. 实施路线与出口标准

| 阶段 | 内容 | 依赖 | 出口标准（DoD） |
| --- | --- | --- | --- |
| P0-a | F0 观测字段 + 假 SSE 测试矩阵 | 无 | 6 种终止形态分类正确；持久化可读回 |
| P0-b | F1 watchdog（默认关闭） | P0-a | 7 条用例全过；无 goroutine 泄漏；默认关闭时零行为差异 |
| P0-c | F2a 只观测 | P0-a | 生产/自测数据产出"若收紧会有多少次错误" |
| P1-a | F3.1 错误分类 | P0-a | 分类单测覆盖 5 类 + 空值；错误链保留状态码 |
| P1-b | F2b 收紧 + 兼容开关 | P0-c 数据支持 | 对拍 82 步无新增差异（除显式新分类） |
| P1-c | F3.2 单层重试 | P1-a、P1-b | 8 条用例全过；`emitted` 不变式有测试锁定 |
| P2-a | F5 落库失败语义 | 无 | 5 条注入用例全过；成功路径无日志噪音 |
| P2-b | F4 测量 | P0-a | benchmark 报告；结论"改/不改"二选一并记录 |
| P3 | F6 / F7 | P2 数据 | F6 若并发 P99≤2 则 cancelled；F7 文档评审 |

**串行约束**：F3.2 **不得**早于 F2b；否则"截断"会被重试逻辑当作普通失败，可能触发对已完成回答的误重放。

---

## 7. 测试计划

### 7.1 新增测试文件（建议）

| 文件 | 覆盖 |
| --- | --- |
| `server/llm_stream_lifecycle_test.go` | F1 watchdog + F2 终态判定（假 SSE 服务器驱动） |
| `server/llm_error_kind_test.go` | F3.1 分类表 |
| `server/llm_retry_policy_test.go` | F3.2 重试资格、退避、取消、部分输出禁止重放 |
| `server/store_persist_failure_test.go` | F5 注入失败 |
| `server/stream_updates_bench_test.go` | F4 基准 |

### 7.2 必须复用的既有测试（回归护栏）

- `server/llm_effort_http_test.go`（尤其 `TestReasoningEffortRetryStopsAfterAnyOutput`）：通用重试必须与它共存，不得让 `reasoning_effort` 降级路径变成"两次重试叠加"。
- `server/stream_updates_test.go`、`server/agent_stream_test.go`：合并顺序与终态顺序。
- `server/pubsub_stream_test.go`：慢订阅、并发挂接、共享编码。
- `server/request_metrics_test.go`、`server/llm_usage_test.go`：用量与缓存字段不得因新增字段而改变。

### 7.3 fixture 要求

假 SSE 服务器必须能按"脚本"输出：注释行、空行、`role`-only 块、usage-only 尾块、`finish_reason`、`[DONE]`、error chunk、半截 JSON、任意位置断开。**这是 F1/F2 的唯一可信测试手段**，不能只测纯函数。

---

## 8. 观测指标清单（含基数约束）

| 指标 | 类型 | 标签 | 基数 | 敏感 |
| --- | --- | --- | --- | --- |
| `llm_stream_outcome_total` | counter | `provider`,`model`,`outcome` | low | 否 |
| `llm_stream_event_gap_ms` | histogram | `provider`,`model` | low | 否 |
| `llm_first_event_ms` | histogram | `provider`,`model` | low | 否 |
| `llm_retry_total` | counter | `provider`,`model`,`kind`,`result` | low | 否 |
| `llm_retry_delay_ms` | histogram | `kind` | low | 否 |
| `msg_persist_failure_total` | counter | `stage`（checkpoint/final/finish） | low | 否 |
| `agent_active_runs` | gauge | 无 | low | 否 |
| （禁止）`session_id`/`run_id`/`message_id` | — | — | **high** | — |

依据：`packages/telemetry/src/index.ts:28-45` 的属性元数据模型（`cardinality`、`sensitive`）。

---

## 9. 风险登记

| # | 风险 | 触发条件 | 缓解 |
| --- | --- | --- | --- |
| R1 | watchdog 误杀长思考/长 prefill | 默认值取错 | 默认关闭；先 F0 取分布；首事件与事件间隔分开设阈 |
| R2 | 收紧 EOF 判定破坏正常供应商 | 供应商以 EOF 正常结束且不发 `[DONE]`/`finish_reason` | F2a 先观测；`supports_finish_reason` 兼容开关；82 步对拍 |
| R3 | 重试导致重复输出/重复工具执行 | 未正确继承 `emitted` 不变式 | 硬性前置条件 + 测试锁定；工具执行后禁止重试 |
| R4 | 重放污染上下文 | 失败消息仍在历史里 | `superseded` 标记并从送模历史排除（3.5） |
| R5 | 越权重构 SSE/pubsub | 顺手"优化"已有正确实现 | 明确 F7 为文档级；A15 不再改动 |
| R6 | 落库失败语义变更破坏桌面端解析 | 给 `run_complete` 加字段 | 先加**可选**字段并确认前端忽略未知字段；或只用日志 |
| R7 | 指标高基数 | 把 session_id 当标签 | 第 8 节硬约束；code review 检查 |
| R8 | 与既有 `reasoning_effort` 降级重试叠加 | 两套重试都触发 | 统一到单一重试入口，或显式规定降级重试不占用通用预算 |

---

## 10. 明确不做的清单

1. **不移植 Step-Code 的三层重试**（3.4）。ADMX 无 SDK 隐式重试，多层只会叠加延迟。
2. **不把"损坏即重建"用于 ADMX 消息库**（3.7）。那是派生物策略，ADMX 的库是权威数据。
3. **不重写压缩/召回体系**（3.8）。ADMX 已有事实块、`#N` 归档与 recall，改动会破坏既有对拍基线。
4. **不引入通用事件日志**（3.6）。ADMX 的 SSE 不是持久日志；只需写清"可丢帧"契约。
5. **不做部分输出续写**。Step-Code 自身明确拒绝（`incomplete-turn.ts:70-76`）。
6. **不改动已优化的 Envelope 惰性编码**（A15）。
7. **不为 watchdog 引入"排队暂停"（StreamIdleHold）**，除非 F6 落地。
8. **不设置 `http.Server.WriteTimeout`**：会切断合法 SSE 长连接；ADMX 已用 per-event `SetWriteDeadline`（A13），这是正确做法。

---

## 11. 证据索引（Step-Code，commit `e688410`）

| 文件 | 关键行 | 用途 |
| --- | --- | --- |
| `packages/providers/src/utils/stream-watchdog.ts` | 9, 28-53, 55-68, 73, 98-131 | F1 全部设计依据 |
| `packages/providers/src/utils/provider-retry.ts` | 27-47, 58-70, 72-86, 88-104, 142-161 | Retry-After、退避、上限 |
| `packages/providers/src/utils/retry.ts` | 7-24, 96-108, 131-147, 167-216, 227-236 | 不可重试清单、轮次重试、分类 |
| `packages/providers/src/utils/error-kind.ts` | 1-10, 11-21, 36-73, 76-135 | F3.1 分类规格 |
| `packages/providers/src/utils/incomplete-turn.ts` | 10-18, 53-63, 70-82, 99-116 | F2 完成度分类 |
| `packages/providers/src/utils/overflow.ts` | 37-63, 74-78, 90-101, 170-240 | 溢出检测（ADMX 已有压缩，仅参考判据） |
| `packages/providers/src/utils/event-stream.ts` | 69-82 | 终止事件定义 |
| `packages/providers/src/utils/error-body.ts` | 16, 61-92, 112-117 | 错误体提取与去噪 |
| `packages/providers/src/utils/abort.ts` | 17-49 | 放弃 promise 的 rejection 处理 |
| `packages/providers/src/api/openai-completions.ts` | 576-584, 690-698, 1643, 1696 | F2 第一层（finish_reason 要求与兼容开关） |
| `packages/providers/src/api/anthropic-messages.ts` | 259-265, 354-455 | `stream_incomplete` 判定 |
| `packages/providers/src/api/openai-responses-shared.ts` | 746-765, 770-780 | 终止事件与未完成工具调用 |
| `packages/agent-core/src/agent-loop.ts` | 396-404, 418, 435-461, 492-520 | 第二层规范化、截断即 transient、截断工具调用失败化 |
| `packages/coding-agent/src/core/rate-limit.ts` | 8-15 | 限流延迟策略 |
| `packages/coding-agent/src/core/agent-session.ts` | 1815-1839, 1850-1869, 4815-4874 | 重试资格、失败消息移除 |
| `packages/coding-agent/src/core/settings-manager.ts` | 914-957 | 默认值与非法值回退 |
| `packages/coding-agent/src/core/session-event-durability.ts` | 1-24, 39-54 | F7 判据 |
| `packages/coding-agent/src/modes/json-event.ts` | 203 | ephemeral 过滤落地 |
| `packages/coding-agent/src/core/session-index/schema.ts` | 7-37, 159-211, 317-326 | 派生库健康策略（**不可照搬**） |
| `packages/coding-agent/src/core/session-index/session-index-worker.ts` | 7-10, 36-37, 45-49, 155-158 | 有界让出与降级 |
| `packages/coding-agent/src/core/compaction/trigger-policy.ts` | 18-28, 81-96 | 压缩阈值（**不实施**） |
| `packages/coding-agent/src/core/compaction/summary-overflow.ts` | 14-44 | 原子组保护（**不实施**） |
| `packages/telemetry/src/index.ts` | 26-45, 57-64 | 指标基数与敏感声明 |

## 12. ADMX 证据索引（本仓库）

| 文件 | 关键行 | 用途 |
| --- | --- | --- |
| `server/llm.go` | 44, 217-256, 291-298, 302-383 | A1-A6 现状 |
| `server/agent.go` | 137, 358-365, 381-387, 456-458, 493-495 | A8-A11 现状 |
| `server/stream_updates.go` | 9, 26-53, 74-77 | A12 与不可破坏的不变式 |
| `server/pubsub.go` | 11-12, 78-110, 152-161 | A13-A15 现状 |
| `server/server.go` | 20-21, 269-272, 289-314, 321 | A16-A18 现状 |
| `server/store.go` | 157, 437-449 | A19-A20 现状 |
| `server/request_metrics.go` | 30-45 | A21 现状与 F0 扩展点 |
| `server/llm_effort_http_test.go` | 119 | A7 既有不变式（回归护栏） |

---

## 13. 待评审的开放问题

1. F1 的 `FirstEventTimeout` 与 `IdleTimeout` 默认值：需 F0 数据（分模型、分 provider）。
2. F2b 是否收紧为错误，取决于 F2a 观测中"无终止信号"的比例——若 >0.1%，需先排查供应商而非直接收紧。
3. F3.2 限流重试是否独立计数：Step-Code 选择独立（`agent-session.ts:4821-4824`），ADMX 需产品确认。
4. `run_complete` 增加 `incomplete_reason` / `persist_error` 是否会破坏现有桌面端解析——需前端确认对未知字段的处理。
5. F6 是否需要：取决于并发分布，可能直接 cancelled。
6. `superseded` 标记的存储形态：新增列 vs parts 内字段，影响既有 DDL 迁移与对拍。
