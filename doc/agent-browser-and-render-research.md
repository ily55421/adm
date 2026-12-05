# 桌面 Agent 调研、长会话优化与浏览器面板

## 调研范围与证据

本次只读检查本机安装的 `C:\Users\dds\AppData\Local\Programs\StepCode` 与 `C:\Users\dds\AppData\Local\Programs\Croli`：目录布局、EXE 版本资源、ASAR 索引、包元数据及指定 JavaScript 模块。未启动或修改这两个目标应用。静态打包内容只能证明随包存在的实现，不能证明运行时可达、功能完整或性能优于 ADMX。

| 对象 | 本地事实 | 能支持的判断 |
| --- | --- | --- |
| StepCode | EXE `1.0.1.711`、资源厂商 `StepFun`；包版本 `1.0.1`，描述为 `Electron desktop shell around the StepCode Web host and React client`；ASAR 四文件，包含 `dist/main.js`、`dist/preload.cjs`、`package.json` | Electron 主进程、preload 与 Web 客户端分工清晰，可以借鉴宿主负责系统能力、前端负责展示的边界 |
| Croli | EXE `0.0.19.0`、包版本 `0.0.19`；ASAR 1931 文件，含 Next/Web 资源、Browser、computer-use、Playwright 子集与 browser/MCP/extension-tools 设置路由 | 浏览器、MCP、扩展有集中的产品入口，适合借鉴为可持续打开的侧面板 |

Croli EXE 资源中的 `CompanyName` 为 `GitHub, Inc.`，这里只记录文件元数据，未核实产品归属。公开检索没有获得足以建立官方身份和源码来源的材料。所检查模块没有找到 `mock` 的字面证据，因此没有把它描述成 HTTP 请求 mock 产品。用户选择的实际方向是浏览器自动化。

Croli 全量 JavaScript 分析超过预算后，改为分析 `package.json`、`electron/dist/main/browser.js`、`electron/dist/main/index.js`、`electron/dist/preload/index.js`、`electron/dist/main/agent.bundle.js`，每源预算 90 秒。其余源仍为未分析范围，不从这五个文件推断整个产品。会话保留的 REA Evidence 标识：

- StepCode：`ev_15bab604169aa618314db99d7927ef73e991e5e46f4561e76e1a161ee2ad7755`。
- Croli 指定范围：`ev_dcc93c1566047bf320135ea99191f7e19d6c12a3fe73b7712572f38a66320b76`。

这些标识是会话内证据指针，不替代可再获得的原始安装包，也不构成完整应用的行为记录。

## 采用的实现

ADMX 沿用 Go 1.26.4/Wails 宿主与 `src/` 静态 ESM 业务界面。Agent server 仍是独立进程。本轮不引入 Electron、Next 或第二套前端框架。

1. 保留已有 rAF 合并、冻结消息快照、Markdown 尾随合并和折叠历史轮按需创建 DOM。
2. 对未变化历史轮跳过统计 DOM 更新；已展开且消息对象、工作区/会话、决策模式、供应商列表均未变化时，保留正文 DOM。运行中的末轮继续更新时间和指标；撤销入口仍每次核对本会话/其它会话运行态。
3. 把 Skill/LSP/MCP/会话页签移入可收起的右侧插件面板。窗口宽度至少 1100px 时独立占位；更窄时覆盖显示，外点关闭。Esc、关闭按钮和入口焦点返回继续有效，页签支持方向键/Home/End。
4. 加入浏览器页签，连接 Go 宿主固定命令。面板提供导航、截图、页面正文与元素读取、CSS 选择器点击/填表、控制台与会话结束。导航和操作后自动读取页面并更新截图。

本轮浏览器能力是由用户在面板操作的宿主原型，尚未注册为 Agent server 的模型工具；也没有提供任意插件代码加载、插件市场或任意 CDP 命令入口。

## 渲染基准

入口为 `scripts/agent-ui-regression.mjs`，启动后执行 `await runAgentRenderBenchmark()`。使用真实业务模板、Store、轮级指标与渲染模块；500/1000/2000 条交替 user/assistant 合成消息，每轮两条，历史轮折叠、末轮运行。每组三次预热更新后记录 21 次末条消息替换，计时包含 `renderMessages()` 与布局读取，不含模型请求、网络、数据库载入或 Store 全量替换耗时。

本机 PI-Desktop/Chromium 150，视口 `1144×938`，同一夹具前后对比，单位 ms：

| 消息数 | 优化前更新中位数 | 优化后更新中位数 | 优化前 P95 | 优化后 P95 |
| --- | ---: | ---: | ---: | ---: |
| 500 | 29.4 | 1.1 | 35.5 | 1.4 |
| 1000 | 60.2 | 1.9 | 72.9 | 2.4 |
| 2000 | 121.0 | 3.8 | 145.1 | 5.5 |

收益来自减少历史统计与正文的重复 DOM 工作，不是减少模型首字时间。首次创建大量轮容器仍有明显成本；服务端 `/messages` 仍返回全部历史。为避免破坏全量统计、大纲和撤销语义，本轮没有引入历史分页。Store 快照复制的独立微基准仅为微秒级，没有把减少数组复制列为主要优化。

## 首版截图面板（已由原生内嵌替代）

以下 IPC、headless 生命周期与交付哈希记录属于首版实现。用户随后明确要求直接渲染可交互网页，当前 Windows 版本已替换为真实 WebView2 子视图与多标签工作区；最新契约、平台边界与验证入口见 [embedded-browser-workspace.md](embedded-browser-workspace.md)。

`invoke("browser_automation", {workspaceId, action, url?, selector?, text?})` 经 `main.App.TauriInvoke` 进入 `desktop-go/browser_automation.go`。操作白名单为 `start/status/navigate/screenshot/click/fill/read/console/stop`；未知参数、类型错误及超限输入在启动前拒绝。

- 每个 App 有自己的管理器；按 `workspaceId` 隔离，最多三个会话，同一会话串行执行。切换工作区清空前端预览、元素及填表内容，迟到结果不写入当前面板。
- 使用本机已安装 Edge/Chrome 的 `--headless=new`，独立临时 profile 和仅回环的动态调试端口；不复用个人 profile，不控制主 Wails WebView。通过 `DevToolsActivePort` 和 WebSocket 握手确认就绪。
- 仅接受 HTTP(S) 或 `about:blank`，URL 不得携带用户凭据；禁止下载，文档请求继续/拒绝由固定拦截处理。HTTP(S) 范围包括用户指定的本地开发站点。
- 单次操作总 deadline 25 秒，启动握手 12 秒。选择器最多 1024 UTF-8 字节、填写内容最多 16384 字节；界面字符上限是输入辅助，最终字节校验由宿主执行。
- 页面正文最多 16000 字节、可操作元素最多 80 个、每项说明最多 160 字节；控制台最多保留 100 条，每条最多 1000 字节。截图是 1280×800 视口 PNG，最大 6 MiB，结果的 `screenshot` 为无 data 前缀的 base64。
- click/fill 仅使用固定脚本，外部字符串经 JSON 序列化作为参数传入。read 返回可复用 CSS 选择器，页面内容在面板中用 `textContent` 显示。
- stop 幂等；启动失败、超时或调试连接断开时清理本次会话。元素未找到、选择器无效、只读控件等普通操作错误保留当前页面；前端在报错后查询 status，使运行状态和按钮与宿主一致。应用 shutdown 关闭全部自有浏览器、连接和临时 profile。

返回对象始终带 `running`，其它字段按动作提供：`url/title/screenshot/text/elements/console/message`；元素为 `{selector,tag,text,type}`，控制台为 `{level,text}`。空页正文/列表可能被省略，前端在 read/console 成功时先清空旧输出，避免残留上一页信息。当前仅支持主文档，不支持 iframe、Shadow DOM、多标签或需要可信用户输入事件的交互；没有宣称完整 Playwright 兼容。

## 首版验证入口

- `node --test scripts/round-metrics.test.mjs`：指标口径单测。
- 浏览器执行 `runAgentRedesignRegressions()`、`runAgentPerformanceRegressions()`、`runAgentPluginRegressions()`：分别覆盖既有流式/布局 28 项、缓存失效与撤销 4 项、面板/错误恢复/工作区隔离 8 项。夹具使用合成消息与浏览器返回值，不读取真实配置。
- `pnpm typecheck`：Vue 验证页类型检查。补充的 `tsc -p jsconfig.json` 仍有本轮未修改的 `round_metrics.js` 和 `ui.js` 类型诊断；这不等同于静态业务 JS 全量类型检查通过。
- `server/` 中 `go test ./... -count=1`；`desktop-go/` 中设置 `ADMX_BROWSER_TEST=1` 后运行 `go test ./... -count=1`，并运行 `go test -race . -run '^TestBrowserAutomation' -count=1`。
- 真实浏览器集成使用 `httptest` 页面执行完整操作链，包括原样引号文本、生成选择器回用、点击跨页、PNG 解码与控制台读取，并断言 stop 返回后进程退出、CDP 关闭、profile 删除。

UI 回归原先对尾随更新只等待 100–140ms，在桌面浏览器调度下会误判；现改为 1.8 秒以内轮询实际内容。长消息滚动测试在等待正文落地后显式进入手动滚动并调用原有滚动处理；继续断言固定底栏位置不变，未删除原有行为检查。

## 首版交付验证记录

Windows 生产 EXE 由 `pnpm desktop:build` 构建；为保护仍在 `build/bin` 下运行的旧免安装包，临时把 Wails `build:dir` 指向 `Temp/out/agent-plugin-build`，完成后恢复配置。构建包含 Go 1.26.4、`desktop,wv2runtime.download,production`，最终 EXE SHA-256 为 `9B96A35F1F7BBDFBCADF1C81939BC833B6D6CBD13C51919009A8F8FF347142B3`。

在 scratch 中设置独立 LOCALAPPDATA、APPDATA、USERPROFILE、TEMP/TMP、WebView2 数据目录，正常关闭已确认就绪、无任务且无草稿的旧实例后，通过 CIM 启动确切的新 EXE。UIA 验证了插件面板、真实网页导航、元素填写/点击、页面结果、截图预览和控制台。首次独立浏览器启动触发了 12 秒握手超时，清理后重试成功；同环境的独立 Go 集成测试通过，尚未将首次超时归因为某个确定的环境因素。

本地假模型先分段输出工具，再分段输出正文并暂停。最终 EXE 的 UIA 相对发送时记录：工具 3081ms、首段正文 6140ms、尾段正文 7200ms、整轮完成 9357ms。正文在整轮完成前显示，完成后运行指示器收起；最终 EXE 另行验证了错误选择器不销毁会话、修正后可继续填写及点击。这是合成测试时序，不是实际云模型延迟承诺。相关临时配置、脚本、截图与日志只保存在当前会话 scratch。

交付目录为 `desktop-go/build/bin/ADMX-browser-panel-windows-amd64/`，ZIP 为相邻同名 `.zip`。ZIP 仅包含 `ADMX.exe`、`README.txt`、`SHA256SUMS.txt`，解压 EXE、包内 EXE 和源构建 EXE 哈希一致；最终 ZIP SHA-256 为 `852AC2995CB8BC7D7FCC1FFA77B40BD4C53150167F50CDC854F19E37243711C5`。原有免安装目录与安装器未覆盖。
