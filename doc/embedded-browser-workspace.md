# Windows 内嵌浏览器工作区

## 界面与用途

Agent 右侧浏览器使用真实 WebView2 子视图。网页占据地址栏下的区域，鼠标、键盘、滚动、选区、剪贴板、网页表单、iframe 与 Shadow DOM 的人工交互由浏览器引擎处理。PNG 只用于「页面工具 → 查看截图」，不再作为主视图。浏览器页支持多标签、前进/后退、刷新/停止、地址输入、页面查找、25%–300% 缩放、本地 HTML/SVG/图片/PDF 打开、开发者工具及系统浏览器外开。

宽屏默认约占工作台 48%，分隔线可拖动或用方向键调整，并提供最大化。窄屏为全高浮层。其它 Skill/LSP/MCP/会话工具仍沿用原页签及宽度。开始页提供地址入口；关闭最后一个标签后保留空态，可继续新建。

当前实现面向 Windows x64，需要 WebView2 Runtime，与 Wails 主界面使用相同运行时前置条件。无需另装 Chrome、Edge 主程序、Node 或 Playwright。其它平台返回明确的 `supported:false`，尚无对应原生嵌入实现。浏览器扩展安装、跨设备同步以及完整 Playwright API 不在此实现中；页面自动化仍为桌面宿主命令，尚未注册为 Agent server 的模型工具。

## 宿主与网页隔离

- `browser_workspace_windows.go` 拥有专用 STA 线程和 Windows 消息循环；每个标签有自己的原生子 HWND、Controller 和 Core。所有 COM 调用、状态变更及关闭均在该线程执行，主 Wails UI 保持独立。
- 每个工作区使用独立 Environment/profile，位于应用数据目录的 `browser/<workspace 摘要>/`。同工作区标签共享登录状态，不与个人浏览器或 ADMX 主 WebView 共用 profile。Cookie 等浏览数据保留在该目录，关闭标签不删除登录资料。
- 页面 Core 关闭 WebMessage 与 HostObjects，不注入 Wails runtime、Tauri shim 或任何应用命令桥。自动化通过宿主内部 WebView2 CDP 调用，不开放远程调试端口或任意前端 evaluate 命令。
- 同时最多 3 个打开的工作区，每工作区 8 标签，总计 16 标签。关闭最后一页释放对应 Environment；文件数据保留供下次使用。原生回调使用独立延后任务队列，不向可能已满的外部请求队列阻塞投递。
- 网页打开新窗口时取得 deferral，在同一 Environment 中创建 Core 并回交运行时，保留 opener 和原始请求语义。关闭标签移除事件、关闭 Controller、释放接口与子窗口；应用 `OnBeforeClose` 在主窗口销毁前完成清理，shutdown 再次调用幂等关闭。

## 固定 IPC

```javascript
invoke("browser_workspace", {
  workspaceId,
  action,
  tabId?, url?, text?, direction?, zoom?,
  visible?, bounds?, sequence?
})
```

动作包括 `status/new_tab/activate_tab/close_tab/navigate/back/forward/reload/stop_loading/zoom/find/devtools/focus/focus_toolbar/layout/close_workspace/pick_file/open_external`。参数按动作白名单校验；URL 不含用户凭据，支持 HTTP(S)、`about:blank`，以及用户明确打开的本地普通文件。系统外开仅接受当前标签的 HTTP(S) 地址。

本地文件打开时解析实际路径并授权所在目录；主文档、子框架与文件资源请求均检查该授权，越界资源返回拒绝响应。允许正常 HTTP(S) 站点和本地开发服务。页面本身无法通过 IPC 扩大目录授权。

状态响应和 `browser-workspace-state` 事件结构相同：

```javascript
{
  supported: true,
  workspaceId,
  activeTabId,
  tabs: [{id, url, title, loading, canGoBack, canGoForward, zoom, error?}],
  message?
}
```

地址、标题、历史与加载状态由原生事件驱动，导航完成按 NavigationId 配对。发起导航时同步置为 loading，自动化须等待本次导航完成和文档就绪，不能把仍存在的旧页面作为新页面返回。

`layout` 使用 CSS viewport 像素和 `devicePixelRatio`：`bounds:{x,y,width,height,scale}`；显示时必传 bounds，隐藏时可省略。全局单调递增的安全整数 `sequence` 防止迟到布局重新显示旧工作区。前端用 ResizeObserver、窗口/滚动及显隐事件同步，内容未变则去重。切换工作区、工具页、离开 Agent、打开应用弹窗/覆盖菜单时隐藏原生层，避免 Windows 子窗口遮住 DOM 浮层。

原生 Ctrl+L/F/T/W 通过 `browser-workspace-shortcut` 事件回到工具栏；前端先选中地址或查找元素，再以固定 `focus_toolbar` 动作通知 Wails 主线程恢复主 Controller 焦点。已过时的视口聚焦请求在执行前检查当前 DOM 焦点，避免交接过程中又抢回网页。刷新、后退/前进和 F12 由宿主处理。前端同时支持 Ctrl+R、缩放和标签页键盘切换。

## 自动化与可见页面

```javascript
invoke("browser_automation", {workspaceId, tabId?, action, url?, selector?, text?})
```

操作 `start/status/navigate/read/screenshot/console/click/fill/stop` 作用于同一原生标签；省略 tabId 时选择工作区的活动标签，不启动另一个不可见浏览器。结果包含 `running/tabId`，以及按动作提供的 `url/title/text/elements/console/screenshot/message`。stop 关闭此工作区；原有 headless/CDP 适配器仅保留底层协议回归，桌面命令不再进入该实现。

单次操作 25 秒。选择器上限 1024 UTF-8 字节，填写内容 16384 字节；正文 16000 字节，最多 80 个元素，每项说明 160 字节；控制台最多 100 条，每条 1000 字节；PNG 最大 6 MiB，尺寸跟随实际视口。页面与控制台提取结果用 textContent 输出。元素未找到、无效选择器、只读控件等错误保留当前页和用户输入；工作区/标签切换后丢弃旧结果。

固定 CSS 选择器读取/填表工具当前面向主文档，不等同于通用的 iframe/Shadow DOM 自动化定位器；人工直接操作不受该工具定位范围限制。

## 验证入口

```powershell
$env:TEMP=$env:PI_SCRATCH_DIR
$env:TMP=$env:PI_SCRATCH_DIR
$env:GOTMPDIR=$env:PI_SCRATCH_DIR
$env:GOCACHE='D:\code\adm\Temp\cache\go'
$env:GOMODCACHE='D:\code\adm\Temp\cache\go-mod'
$env:GOTOOLCHAIN='go1.26.4'
$env:ADMX_EMBEDDED_BROWSER_TEST='1'
Push-Location .\desktop-go
try {
  go test ./... -count=1 -timeout=180s
  go test -race . -run '^Test(BrowserWorkspace|IsolatedInstance)' -count=1 -timeout=180s
} finally { Pop-Location }
pnpm typecheck
node scripts/agent-ui-regression.mjs
```

真实 WebView2 集成使用自有测试窗口、httptest 页面和临时 profile，覆盖多标签表单保留、导航历史、弹窗 opener、工作区 Cookie 隔离、本地 SVG、慢导航、目录外子框架/图片拒绝、满队列回调以及关闭后拒绝调用。业务模板夹具分别执行 `runAgentRedesignRegressions()`、`runAgentPerformanceRegressions()`、`runAgentPluginRegressions()`；mock 只能证明前端联动，不能替代确切生产 EXE 的原生网页输入及遮挡验证。

实机验证显式设置 `ADMX_TEST_INSTANCE` 并隔离 LOCALAPPDATA、APPDATA、USERPROFILE、TEMP/TMP 与 WebView2 数据目录：单实例锁和 Windows named pipe 使用测试标识与应用数据目录的摘要后缀。未设置该变量时，默认锁和管道名称保持原契约，测试不用停止正常实例，也不读取其配置。

## 本次验证记录

Windows x64 生产构建版本为 0.8.5，使用 Go 1.26.4、Wails v2.17.1。最终实机验证 PID 为 57240，运行路径为 `desktop-go/build/bin/ADMX-embedded-browser-windows-amd64/ADMX.exe`；该文件 SHA-256 为 `91D6735A5768A3037DBDED07962D5F2D0035D53474979880727C18829F55C1A4`。

- 真实窗口使用系统 Unicode 键盘事件输入中文与 ASCII 并提交表单；Ctrl+L/F 分别聚焦地址与查找，Ctrl+T/W 完成新建、关闭并返回原标签，原输入保持。
- 网页链接、前进/后退以及 `target=_blank` 转为原生标签均通过。iframe 和 Shadow DOM 内的输入、按钮通过真实输入与 UIA 操作验证，滚轮可滚到底部并返回页首。
- 浏览器菜单展开、应用设置弹窗和面板收起时，按子 HWND 的 `IsWindowVisible` 确认网页层隐藏；关闭后恢复。浏览器最大化使原生宽度从 855px 增至 1784px，恢复后同步布局。
- “页面工具”对同一可见页填入 `同页自动化 AutoProof246`，点击提交后，网页、读取正文及控制台均反映相同结果。
- 本地合成 SVG 在新标签直接加载。相隔 650ms 的原生视口 PNG 不同，观察到动画继续渲染。实际窗口截图保存在 `Temp/out/embedded-browser-validation/native-svg-window.png` 和 `native-interaction-window.png`。
- 正常关闭测试窗口约 8 秒后，测试 EXE、直接子进程及测试 profile 对应的 WebView2 进程均已退出；原有正常实例 PID 70544 保留。

宿主全量、原生 WebView2 竞态、`pnpm typecheck` 和生产构建通过。最新业务模板回归为 **99/99**（Redesign 28、Performance 4、Plugin 67），此前 12 组宽度/主题布局检查和服务端全量测试通过。旧 headless 超时夹具曾在截止瞬间返回 `i/o timeout` 而非 context 包装，定向连续三次及后续全量通过，未据此改动旧协议适配器。

补充的 `tsc -p jsconfig.json` 曾有未改 `src/views/agent/ui.js` 第 213–214 行的 3 个既有 `dataset` 类型诊断；该补充检查在当时未列为通过。后续已修复，见下节。Vue 验证页类型检查与真实业务模板运行验证分别记录，不能互相替代。

## 2026-12-05 服务端可靠性交付复验

- 确切 EXE：`desktop-go/build/bin/ADMX-reliability-windows-amd64/ADMX.exe`，31,788,032 字节，SHA-256 `CBB2171E0AE052830749E0FF1FAA31811E4DC1054BD049BC67C240BDCB0CF02A`。
- ZIP：`desktop-go/build/bin/ADMX-reliability-windows-amd64.zip`，13,100,022 字节，SHA-256 `21538B93086A9A9C4FD3E986F40FD72CC64ECEA9C30583E98F7A621E827C0E28`；条目仅 `ADMX.exe`、`README.txt`、`SHA256SUMS.txt`，解压后逐项哈希一致。
- 隔离实例使用独立 LOCALAPPDATA/APPDATA/USERPROFILE/TEMP/WebView2 目录和 `ADMX_TEST_INSTANCE=reliability-validation`。UIA 确认流式两段正文在完成前显示，完成后停止按钮收起；通过 SQLite 触发器注入 parts 写入失败后，界面显示常驻复制提示且运行正常收尾。
- 同一确切 EXE 打开“工具与扩展 → 浏览器”，导航到本地合成页面，UIA 读到页面标题并确认存在可见 `ADMX Embedded Browser` 原生子窗口。测试后主进程、sidecar 和 fixture 服务均已停止。
- 本轮业务模板回归为 **105/105**，`pnpm exec tsc -p jsconfig.json --noEmit` 通过；未使用真实云供应商，不据此调整生产超时、重试默认值或 F6。

## 2026-12-05 真实采样策略与 F6 交付

- 确切 EXE：`desktop-go/build/bin/ADMX-reliability-p2-windows-amd64/ADMX.exe`，31,795,200 字节，SHA-256 `1BC327B2813E79B9C4316AEEDCB55575B69A78EBBC5EAC392B4B985D9FCCD79D`。
- ZIP：`desktop-go/build/bin/ADMX-reliability-p2-windows-amd64.zip`，13,104,022 字节，SHA-256 `52F2FDAC822B24A9F8CF9B22361D4EEE75F67166ED99F54B54550A3D33DBE565`；根目录三文件，解压逐项哈希一致。
- 使用 `deepseek-v4.1-flash-1017` 完成 24 请求真实采样：基线 15 完成、3 暂态失败、6 客户端 150s 超时；启用默认策略与 F6 后复测 24/24 完成。
- 确切 P2 EXE 在隔离目录中再次验证流式正文、完成收尾、SQLite 保存失败提示和原生 WebView2 页面；运行 sidecar 哈希 `3CCD15FE88186E75AC8AD0BBC7BBF3C7E793E3D9C517D71464B8688A0BB7755F` 与构建产物一致。

## 免安装交付

- ZIP：`desktop-go/build/bin/ADMX-embedded-browser-windows-amd64.zip`，13,330,519 字节。
- ZIP SHA-256：`79843E338407D10EA243D73AA876BCBA79CD14CCD1787B7FBB1888EB40BEB618`。
- EXE：`desktop-go/build/bin/ADMX-embedded-browser-windows-amd64/ADMX.exe`，31,711,744 字节；SHA-256 见本次验证记录。
- 成员仅 `ADMX.exe`、`README.txt`、`SHA256SUMS.txt`。说明记录 WebView2 前置条件、数据目录和功能边界，校验清单覆盖 EXE 与说明。

已解压到全新的会话 scratch 目录，逐项校验包内文件与交付目录相同，EXE 也与独立构建目录的源产物相同。测试配置、会话、profile 和截图不进入 ZIP；旧截图面板包和安装器保持原样。
