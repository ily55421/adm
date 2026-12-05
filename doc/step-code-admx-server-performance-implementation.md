# Step-Code 对照方案 v2：ADMX 服务端实施记录

> 日期：2026-12-05。对应 [v2 调研与设计规格](step-code-admx-server-performance-plan-v2.md)。本记录描述实际源码行为和验证边界；不改写历史取证，不把旧原版差分结果用于证明新增分支等价。
>
> 后续变更：主 Agent 流请求统一写有界 `llm.stream.finish` 观测事件，并增加 `active_runs` / `queue_depth` / `admission_wait_ms` 日志与聚合脚本；`src/views/agent/ui.js` 的三个既有 `Element.dataset` 类型诊断已修复。2026-12-05 使用 `deepseek-v4.1-flash-1017` 完成真实采样后，已收紧超时/严格终态/暂态重试默认值并实施 F6 有界并发准入。

## 2026-12-05 交付复验

- 服务端全量 `go test ./... -count=1 -timeout=180s` 通过（64.727s），race 通过（75.370s），`go vet ./...` 通过。
- 宿主全量与 `Test(BrowserWorkspace|IsolatedInstance)` race 通过；`pnpm typecheck`、`pnpm exec tsc -p jsconfig.json --noEmit`、修改 JS 的 `node --check` 通过。
- 真实业务模板回归 105/105：Redesign 28、Performance 4、Plugin 67、Reliability 6。
- 最终 P2 桌面包为 `desktop-go/build/bin/ADMX-reliability-p2-windows-amd64/` 及同名 ZIP；EXE 31,795,200 字节、SHA-256 `1BC327B2813E79B9C4316AEEDCB55575B69A78EBBC5EAC392B4B985D9FCCD79D`，ZIP 13,104,022 字节、SHA-256 `52F2FDAC822B24A9F8CF9B22361D4EEE75F67166ED99F54B54550A3D33DBE565`。
- P2 确切 EXE 的隔离实机验证通过：sidecar 哈希 `3CCD15FE88186E75AC8AD0BBC7BBF3C7E793E3D9C517D71464B8688A0BB7755F` 与构建产物一致，流式正文在完成前可见，保存失败提示出现且运行收尾，原生 WebView2 子窗口加载合成页面。
- 真实供应商采样：`deepseek-v4.1-flash-1017` 24 请求基线 15 完成、3 暂态失败、6 客户端 150s 超时；启用默认策略与 F6 后复测 24/24 完成，TTFT P99 25.894s、事件间隔 P99 582ms、准入等待 P95 18.179s。

## 逐项核对结果

| 项目 | 实施状态 | 落点与边界 |
| --- | --- | --- |
| F0 流观测 | 已实施 | 扩展现有 `modelRequestMetrics`，不另建指标系统；持久化终态、首事件、最大间隔、有界近似 P95、错误类别 |
| F1 watchdog | 已实施，默认 30s/60s/30s | 响应头、首有效事件、事件间隔分别配置；心跳/role/非法 JSON 不续命；错误 HTTP 响应体也受首事件超时约束 |
| F2a EOF 观测 | 默认启用 | 无终止信号 EOF 记 truncated；严格模式默认开启，兼容 provider 可声明 supports_finish_reason:false |
| F2b 严格终态 | 已实施，默认开启 | 严格模式将截断转为 stream_incomplete；provider 可声明 supports_finish_reason:false 保留 EOF 兼容 |
| F3 错误与安全重试 | 已实施，暂态默认 1 / 限流默认 0 | 状态/code/type/网络错误链分类，单层状态机；无输出且未执行工具才重放；保留 superseded 审计历史、排除模型上下文 |
| F4 编码成本 | 测量确认收益后实施 | Update 冻结不可变副本，flush 才编码累计消息；首片、尾片与 900ms checkpoint 语义保留 |
| F5 保存失败 | 已实施 | FinishMessage 返回 error；最终 parts→finish→事件；checkpoint 连续失败标记；前端保留未保存回复并提示复制 |
| F6 并发准入 | 已实施，默认容量 2 / 队列 32 | 真实采样显示并发 4 会堆积；FIFO 有界准入、可取消等待、队列满 rate_limit，0 可回退 |
| F7 实时帧契约 | 已补充 | 同消息完整快照允许合并，最终/权限/错误/完成事件不合并；慢订阅断开后靠快照恢复，不宣称持久事件重放 |

既有 60ms 合并、900ms checkpoint、慢订阅摘除、惰性共享 Envelope 编码、压缩/事实块/召回、异步标题和推理档位降级继续复用。冻结的 `desktop/`、旧归档与正在运行的桌面实例不参与本次服务端改动。

## 默认值与配置

环境变量在构造 LLMClient 时读取；非法值退回默认并只记录配置键，不回显配置原值。

| 配置 | 默认 | 有效范围 / 作用 |
| --- | --- | --- |
| `ADMX_LLM_RESPONSE_HEADER_TIMEOUT_MS` | 30_000 | `0..86400000` 毫秒；等待响应头，0 不限 |
| `ADMX_LLM_FIRST_EVENT_TIMEOUT_MS` | 60_000 | `0..86400000` 毫秒；响应头后首个有效事件，0 不限 |
| `ADMX_LLM_STREAM_IDLE_TIMEOUT_MS` | 30_000 | `0..86400000` 毫秒；有效事件间隔，0 不限 |
| `ADMX_LLM_STRICT_TERMINAL` | true | ParseBool；开启后严格处理无终态 EOF |
| `ADMX_LLM_RETRY_TRANSIENT` | 1 | `0..10`；暂态重试，另要求严格终态 |
| `ADMX_LLM_RETRY_RATE_LIMIT` | 0 | `0..10`；限流重试，独立次数预算，另要求严格终态 |
| `ADMX_LLM_MAX_CONCURRENT_REQUESTS` | 2 | `0..64`；0 关闭 F6 准入 |
| `ADMX_LLM_ADMISSION_QUEUE_LIMIT` | 32 | `0..256`；FIFO 等待队列上限 |
| provider `supports_finish_reason` | 缺省等同 true | 只接受 JSON boolean；false 为已知 EOF 网关保留兼容 |

默认值来自 2026-12-05 对 `deepseek-v4.1-flash-1017` 的真实采样，不直接采用 Step-Code 的 300s 默认。采样前同规模 24 请求中 15 完成、3 暂态失败、6 客户端 150s 超时；成功请求 TTFT P95 23.75s、事件间隔 P95 618ms。启用默认策略与 F6 后复测 24/24 完成，TTFT P99 25.894s、事件间隔 P99 582ms、准入等待 P95 18.179s。

## 流、重试与持久化语义

- `first_event_ms` 从请求开始计时，TTFT 仍只认正文、推理、工具名称/参数。工具 ID、finish、usage、DONE 可形成协议进展，但不充当可见首字。事件间隔采用固定 64 桶毫秒直方图上界近似，并夹到实测最大间隔，避免长流无界存储样本。
- DONE、finish_reason+EOF、无终态 EOF、错误块、watchdog、用户取消分别记录明确终态。默认严格模式将无终态 EOF 转为 transient 的 `stream_incomplete`；显式 `ADMX_LLM_STRICT_TERMINAL=false` 恢复兼容返回。用户取消优先于 watchdog，不计 error_kind。
- 通用重试只按结构化类别决定，不搜索错误 message。额度/认证/无效请求不重试；正文、推理、工具 ID/名称/参数、finish 任一出现，或本轮已执行工具、本地回调失败，均不重放。reasoning_effort 历史降档仍保留窄文本特例，与通用重试共用单层循环。
- F6 在供应商请求前执行 FIFO 有界准入；队列满返回 `rate_limit` / `admission_queue_full`，尚未发送请求。等待可取消并摘除，获得名额后记录 `llm.admission.wait`。首事件 watchdog 从获得名额后开始，不需要额外的排队 hold。
- 优先服务端 retry-after-ms / Retry-After；缺失时 1s 指数退避、基础上限 8s、jitter 0.75–1.0。单次等待不得超过 60s；后续重试安排受 120s 累计时间预算限制，不以请求总超时截断正在健康生成的响应。退避可被 context 中断。
- 主 Agent 重试前保留旧 assistant 并在 finish 标 superseded:true，创建新的 message ID 记录下一次尝试。最后一次保持正式记录。失败记录退出 workingContext、摘要输入和 buildLLMMessages，但留在历史表中；审计写入/新占位失败时不重放。
- 最终 parts 写入失败时不把旧 checkpoint 标成完成；FinishMessage 失败同样报告。两者都发出最终快照和精确一次 run_complete，不自动重试 SQLite。checkpoint 失败不中断流，成功清零连续计数，达到连续 3 次后本轮保留 persist_degraded；最终失败为 persist_error。
- 工具调用被 length 截断时不执行，并隔离半截参数；最终落库失败也不执行未记录工具。模型历史过滤没有 tool_result 的悬空调用，避免下一轮把无配对调用发给供应商。
- 桌面接收 persist_error 后结束运行、显示常驻复制提示，跳过完成后的数据库刷新。Store 同 ID 合并保护同时覆盖已经在途的迟到刷新；只保护同会话当前内存快照，切会话/重启仍可能丢失未保存部分。persist_degraded 且最终保存成功显示恢复提示。

## F4 性能证据

Windows amd64、Intel Core i9-14900HX、Go 1.26.4。主矩阵为累计 4K/32K/128K × delta 1B/16B/1024B × 每次编码/flush 编码；100ms × 2 次。每 op 为一段完整累计输出，主矩阵使用预制字符串前缀隔离合并器成本。

| 场景 | 每次编码 ns/op | flush 编码 ns/op | 分配字节前→后 |
| --- | ---: | ---: | ---: |
| 4K / 1KB | 38,800 | 12,396 | 19,900 → 9,418 |
| 32K / 16B | 58,778,284 | 1,306,584 | 36,497,684 → 1,107,457 |
| 128K / 16B | 747,287,300 | 5,543,782 | 575,253,704 → 4,536,283 |
| 128K / 1B | 11,977,179,000 | 75,074,025 | 9,180,325,780 → 66,817,308 |

完整矩阵耗时改善 3.1–159.5 倍。4K/1KB 的分配次数为 40→42，虽多两次小容器分配，耗时和总字节均下降；复杂类型仍在调用线程编码以保证不可变，收益随载荷形态而异。

单独的 128K/16B SSE 边界基准包含实际字符串累加、一个订阅者、Envelope 编码和 writeSSE，200ms × 3 次：耗时中位数 **1.181s→0.369s**，分配约 **1.178GB→571MB**。使用丢弃字节的 ResponseWriter，不包含模型、网络等待、数据库 checkpoint 或桌面渲染，不能解释为整个模型请求加速。

CPU profile 中 `encoding/json.appendString` flat 占比 **53.51%→1.28%**，新热点转为不可变容器分配；累计字符串拼接仍有成本，本次没有扩展修改。两种 profile 的 op 数不同，只用于定位热点，加速采用无 profile 基准。

复现命令（`server/`，使用前先设置隔离缓存与临时目录）：

```powershell
$env:TEMP=$env:PI_SCRATCH_DIR
$env:TMP=$env:PI_SCRATCH_DIR
$env:GOTMPDIR=$env:PI_SCRATCH_DIR
$env:GOCACHE='D:\code\adm\Temp\cache\go'
$env:GOMODCACHE='D:\code\adm\Temp\cache\go-mod'
$env:GOTOOLCHAIN='go1.26.4'
go test . -run '^$' -bench '^BenchmarkStreamUpdatesLongOutput$' -benchmem -benchtime=100ms -count=2
go test . -run '^$' -bench '^BenchmarkStreamUpdatesLongOutputToSSE$' -benchmem -benchtime=200ms -count=3
```

本轮原始 benchmark、CPU profile 和日志保留在会话 scratch，前缀为 `f4-`。仓库保留旧变体 benchmark 以便复测，不把临时测试 EXE/profile 放入源码目录。

## 初轮已执行验证与边界（历史）

- `llm_stream_policy_test.go`：DONE、仅 finish_reason、usage 尾块、EOF 两模式、供应商兼容、无换行末事件、错误块/HTTP 失败、心跳/role/非法 JSON/非法 usage 不续命、首片后停滞、健康间隔、用户取消、响应头超时、错误响应体挂起、重复超时后复用和有界间隔统计。
- `llm_error_kind_test.go` / `llm_retry_policy_test.go`：分类优先级、精确机器码/嵌套体、恶意 message 不影响分类、UTF-8/长度、网络错误链、Retry-After 边界、独立次数预算、总时间预算、超长等待拒绝、有输出/工具 ID/工具执行后禁止重试、可取消退避和审计钩子失败。
- `agent_reliability_test.go`：成功/耗尽重试历史与上下文隔离、实际工具执行后不重放、完成度枚举、真实 SQLite 触发器注入 parts/finish 失败、query_only 只读、双连接锁忙、checkpoint 连续失败后恢复、指标重开保留、length 工具不执行、悬空调用不进入模型请求、完成事件与忙状态收尾。
- 既有 stream_updates、agent_stream、Broker 快照/溢出/并发测试继续运行。新增不可变嵌套值、Close 与 timer/Update 并发、非法 JSON 载荷等用例；不改变既有慢订阅重连和共享 Envelope 机制。
- 真实业务模板浏览器回归已通过 **105/105**：Redesign 28、Performance 4、Plugin 67、Reliability 6。Reliability 覆盖新增可选字段、保存失败收尾、回复保留、复制提示、迟到刷新合并与最终保存恢复提示。使用合成数据与 IPC mock，证明业务模板行为，不冒充新生产 EXE 的实机验证。
- `pnpm typecheck` 与修改的 JS 语法检查通过。补充 `pnpm exec tsc -p jsconfig.json --noEmit` 仍报告原有 `src/views/agent/ui.js` 的 3 个 Element.dataset 类型诊断；没有新增诊断，不能把这项补充检查写成通过。

没有使用真实账户/云供应商做流终态分布统计；没有重跑原版 EXE 差分或覆盖既有 Windows 安装包。

## 初轮最终验证记录（历史）

| 检查 | 结果 |
| --- | --- |
| `server/`：`go test ./... -count=1 -timeout=180s` | 通过，61.167s |
| `server/`：`go test -race ./... -count=1 -timeout=240s` | 通过，71.983s |
| `server/`：`go vet ./...` | 通过 |
| `pnpm typecheck` | 通过；此命令检查 Vue 宿主验证页，业务模板另由下项验证 |
| 实际 `src/` 模板浏览器回归 | 105/105 通过，含新增可靠性 6 项 |
| `node --check`：sse.js、store.js、agent-ui-regression.mjs | 通过 |
| `pnpm exec tsc -p jsconfig.json --noEmit` | 未通过：保留的 ui.js 三个 dataset 诊断，无新增诊断 |
| Go 格式与 `git diff --check` | 通过；Git 的 CRLF→LF 提示不属于 diff 错误 |
| 独立 sidecar 编译 | Go 1.26.4、Windows amd64、CGO_ENABLED=0、trimpath，通过 |

最终 sidecar 编译命令（在 `server/`，环境沿用前文）：

```powershell
$env:CGO_ENABLED='0'
go build -trimpath -o (Join-Path $env:PI_SCRATCH_DIR 'admxAgent-reliability.exe') ./cmd/admAgent
go version -m (Join-Path $env:PI_SCRATCH_DIR 'admxAgent-reliability.exe')
```

测试产物仅位于本会话 scratch，20,979,712 字节，SHA256 `D4BEA886CB059A6D58C991F185C8E5067F2F37BB61F1A2E25F5EA28E600D4BB2`。这是独立编译验证，不是新的桌面安装包；本次没有改构建配置或覆盖历史交付 ZIP。测试夹具 19486 已停止。
