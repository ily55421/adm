# 构建与发布

> 范围：从 `server/` Go 源码构建随 Tauri 包交付的 Agent 服务端、CI 与各平台发布链路。

---

## 源码服务端交付

- **唯一交付来源**：Tauri beforeDev/beforeBuild 调用 `scripts/build-agent-server.mjs`，按 Tauri target 从 `server/cmd/admAgent` 交叉编译为 `src-tauri/binaries/admxAgent-<target-triple>[.exe]`，再由 `bundle.externalBin` 打入安装包。Rust 启动源码编译出的独立本地子进程，并通过命名管道 / Unix socket 提供 HTTP 与 SSE；没有下载官方预编译二进制的步骤。
- `server/` 为 Go 模块，开发测试在该目录执行 `go test ./... -count=1`；单独重编用 `pnpm agent:build`。目标平台必须有对应 Go `GOOS` / `GOARCH` 与 Tauri Rust target。
- Windows 覆盖验证使用 GNU Rust target 时设置 `RUSTUP_TOOLCHAIN=stable-x86_64-pc-windows-gnu`，并将 WinLibs 加入 PATH；默认 MSVC 配方需 MSVC 工具链。
- 服务端配置目录由 `ADMAGENT_GLOBAL_DATA` 显式提供，工作区数据库在 `<workdir>/.admx/admx.db`。旧 `.admAgent/admAgent.db` 迁移及配置留存须单独实测，不以旧版本 sidecar 基准代替。
- 本文件不推送、不覆盖用户本地 `adm-binaries/`。`doc/admx-server-baseline.json` 是 ADMX 0.8.4 官方二进制历史快照；本版源码 sidecar 基准用 `scripts/server-baseline.ps1 -TargetTriple x86_64-pc-windows-gnu` 另行采集。
- 交付只依赖本仓库 `server/` 源码及 `server/go.mod` / `server/go.sum`；不从 `adm-binaries` 下载、挑选或推送预编译二进制。`adm-binaries/` 本地 clone 如存在，保留为用户数据但不参加构建。
- 可单独编译：`pnpm agent:build`。构建钩子会自动按当前 Tauri target 重编译，Git 忽略 `src-tauri/binaries/` 下的产物。
- 服务端数据由 Rust 通过 `ADMAGENT_PIPE` 与 `ADMAGENT_GLOBAL_DATA` 指定，数据库为工作区 `.admx/admx.db`；覆盖安装前必须验证既有配置与旧 `.admAgent/admAgent.db` 迁移行为，不得以旧官方 sidecar 基准代替。
- `doc/admx-server-baseline.json` 保留为旧官方二进制 `0.8.4` 历史快照，不代表 `0.8.5` 源码 sidecar 的构建或安装证据。

## Linux 打包与更新链路

- **Linux 打包 / 更新链路**：`tauri.conf.json` 的 `bundle.linux.deb.depends` 必须显式写（Tauri 2 不再用 dpkg-shlibdeps 自动推导依赖，留空会导致 `apt install ./adm.deb` 后缺 webkit2gtk 起不来）：`libwebkit2gtk-4.1-0`、`libgtk-3-0 | libgtk-3-0t64`（24.04 起改名为 t64，用 alternative 兼容）、`libayatana-appindicator3-1`（托盘，dlopen 加载，推导不到）。`lib.rs` 的托盘创建失败**不再阻断启动**（Linux 无 StatusNotifier 宿主时只打日志）。`types.rs` 的 `UpdateInfo` 有 `linux` 字段（`check_update` 的 linux 分支取它），update.json 需补 `"linux": {"appUrl","content"}` 才能在 Linux 上提示更新。

## 构建与发布

- CI：`.github/workflows/build.yml` — 标签触发（`v*`）。构建前按 `server/go.mod` 安装 Go，随后 Tauri 钩子编译服务端。三个平台：Windows x64（NSIS，自签名）、macOS aarch64（DMG，自签名）、Linux x86_64（`ubuntu-22.04` + deb/AppImage；用 22.04 是因为 AppImage 的 linuxdeploy 需要较老 glibc，构建前 apt 安装 webkit2gtk-4.1 等系统依赖）。
- 新增平台时同步更新 `scripts/build-agent-server.mjs` 的 target 映射、Tauri target 与 CI matrix。
- 服务端代码变更后，在 `server/` 执行 `go test ./... -count=1`；发布构建验证 sidecar 来源时记录其模块信息与 SHA-256。旧 `adm-binaries` 基准仅用于比较历史。
- **发布前手动跑一次 Agent 行为 eval**：该仓库当前没有 `admAgent/` eval CLI；服务端契约回归由 `server/` Go tests 与 parity harness 验证，不调用上游二进制 eval。
- **发布前手动跑一次 agent 行为 eval**：`admAgent/scripts/eval.sh`（Windows `admAgent\scripts\eval.ps1`），退出码 `0` 通过 / `1` 回归（需查 `out/eval/summary.md` 的翻转表再决定是否发） / `2` 跳过（无云端模型）。**eval 不接入构建链路**，`build.ps1` / `build.sh` 不会自动调用它，漏跑等于没有门禁。规则见 [admAgent-eval-harness-plan.md](admAgent-eval-harness-plan.md)。
- 发布：`pnpm tauri:build:<平台>` 然后 `pnpm sign:<平台>`。
- 图标：ADMX 分支用 `pnpm tauri icon src-tauri/icons/source.svg` 从矢量源生成全套（ico/icns/PNG/Square*Logo）；上游遗留的 `python scripts/generate-icons.py`（PIL 从 source.png 缩放）保留但不再使用，见 [admx-fork-rebrand.md](admx-fork-rebrand.md)。
