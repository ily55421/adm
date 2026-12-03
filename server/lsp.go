package server

// ===== managed LSP（对应原版 internal/managed + /v1/lsp/* 路由）=====
//
// 契约来源：2026-11-26 对原版 admAgent 0.4.7（0a9d8a）的只读取证：
//   GET  /v1/lsp/catalog   → {"servers":[{name,display_name,runtime{kind,version,source,path,compatible},
//                             version,license,source,platforms,auto_install,large,experimental,
//                             available_on_host,fix{...},guide?}]}
//   POST /v1/lsp/doctor    → {runtime:[...],path:[...],install_dir{path,writable},proxy{enabled}}
//   GET  /v1/lsp/jobs      → {"jobs":[...]}
//   POST /v1/lsp/{install,fix}    计划阶段无 confirm → plan；confirm+plan_id → 执行
//   POST /v1/lsp/uninstall         → 未安装 500
// 错误文案逐字对齐：unknown managed LSP server / name is required /
// plan expired or not found / unsupported fix action %q / server %s is not installed。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// lspPlatforms 是原版声明的受支持平台矩阵（九个服务器一致）。
var lspPlatforms = []string{
	"windows-x64", "windows-arm64",
	"darwin-x64", "darwin-arm64",
	"linux-x64", "linux-arm64",
}

// lspSpec 是一个内置 managed LSP 服务器的静态描述（对应原版 managed.PackageSpec）。
//
// 字段值全部来自原版 /v1/lsp/catalog 与安装计划实测，不要凭印象改。
type lspSpec struct {
	Name         string
	Command      string // 启动命令（未安装时由 PATH 解析）
	Args         []string
	Version      string
	License      string
	Source       string
	RuntimeKind  string // node | python | go
	MinRuntime   string // 运行时最低版本
	Pkg          string // npm 包名 / PyPI 包名 / Go 模块路径
	AutoInstall  bool
	Large        bool
	Experimental bool
	Steps        []string
	Root         string   // 客户端运行根目录（gopls 为最近父级 go.mod）
	Extensions   []string // 该服务器负责的文件后缀，用于 start(path) 语言匹配
	GuideNote    string
	GuideURL     string
}

// lspSpecs 是内置服务器表（按名称升序，与原版 catalog 顺序一致）。
var lspSpecs = []lspSpec{
	{
		Name: "basedpyright", Command: "basedpyright-langserver", Args: []string{"--stdio"},
		Version: "1.40.2", License: "MIT", Source: "https://github.com/DetachHead/basedpyright",
		RuntimeKind: "python", MinRuntime: "3.9", Pkg: "basedpyright",
		AutoInstall: false, Steps: []string{"create_venv", "install_pypi"},
		Extensions: []string{".py", ".pyi"},
	},
	{
		Name: "bashls", Command: "bash-language-server", Args: []string{"start"},
		Version: "5.8.1", License: "MIT", Source: "https://github.com/bash-lsp/bash-language-server",
		RuntimeKind: "node", MinRuntime: "18", Pkg: "bash-language-server",
		AutoInstall: true, Steps: []string{"npm_install"},
		Extensions: []string{".sh", ".bash", ".zsh"},
	},
	{
		Name: "gopls", Command: "gopls",
		Version: "v0.24.0", License: "BSD-3-Clause", Source: "https://github.com/golang/tools/tree/master/gopls",
		RuntimeKind: "go", MinRuntime: "1.21", Pkg: "golang.org/x/tools/gopls",
		AutoInstall: true, Steps: []string{"go_install"},
		Extensions: []string{".go"},
	},
	{
		Name: "jsonls", Command: "vscode-json-language-server", Args: []string{"--stdio"},
		Version: "4.10.0", License: "MIT", Source: "https://github.com/hrsh7th/vscode-langservers-extracted",
		RuntimeKind: "node", MinRuntime: "18", Pkg: "vscode-langservers-extracted",
		AutoInstall: true, Steps: []string{"npm_install"},
		Extensions: []string{".json", ".jsonc"},
	},
	{
		Name: "pylsp", Command: "pylsp",
		Version: "1.15.0", License: "MIT", Source: "https://github.com/python-lsp/python-lsp-server",
		RuntimeKind: "python", MinRuntime: "3.9", Pkg: "python-lsp-server",
		AutoInstall: false, Steps: []string{"create_venv", "install_pypi"},
		Extensions: []string{".py", ".pyi"},
	},
	{
		Name: "pyright", Command: "pyright-langserver", Args: []string{"--stdio"},
		Version: "1.1.414", License: "MIT", Source: "https://github.com/microsoft/pyright",
		RuntimeKind: "node", MinRuntime: "18", Pkg: "pyright",
		AutoInstall: true, Steps: []string{"npm_install"},
		Extensions: []string{".py", ".pyi"},
	},
	{
		Name: "typescript-language-server", Command: "typescript-language-server", Args: []string{"--stdio"},
		Version: "6.1.0", License: "Apache-2.0", Source: "https://github.com/typescript-language-server/typescript-language-server",
		RuntimeKind: "node", MinRuntime: "18", Pkg: "typescript-language-server",
		AutoInstall: false, Steps: []string{"npm_install"},
		Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"},
	},
	{
		Name: "vtsls", Command: "vtsls", Args: []string{"--stdio"},
		Version: "0.3.0", License: "MIT", Source: "https://github.com/yioneko/vtsls",
		RuntimeKind: "node", MinRuntime: "18", Pkg: "@vtsls/language-server",
		AutoInstall: true, Steps: []string{"npm_install"},
		Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"},
		GuideURL:   "https://github.com/yioneko/vtsls",
		GuideNote:  "需要 Node 18+，或安装 typescript-language-server",
	},
	{
		Name: "yamlls", Command: "yaml-language-server", Args: []string{"--stdio"},
		Version: "2.0.0", License: "MIT", Source: "https://github.com/redhat-developer/yaml-language-server",
		RuntimeKind: "node", MinRuntime: "18", Pkg: "yaml-language-server",
		AutoInstall: true, Steps: []string{"npm_install"},
		Extensions: []string{".yaml", ".yml"},
	},
}

// lspSpecByName 按名称查内置服务器。
func lspSpecByName(name string) (lspSpec, bool) {
	for _, s := range lspSpecs {
		if s.Name == name {
			return s, true
		}
	}
	return lspSpec{}, false
}

// ===== 运行时探测 =====

// lspRuntimeProbe 是一次运行时探测结果。
type lspRuntimeProbe struct {
	Kind    string
	Version string
	Path    string
	OK      bool
}

var (
	lspRuntimeMu    sync.Mutex
	lspRuntimeAt    time.Time
	lspRuntimeCache []lspRuntimeProbe
)

// lspRuntimeTTL 是运行时探测结果缓存时长（探测要起子进程，不宜每次请求都跑）。
const lspRuntimeTTL = 30 * time.Second

// probeRuntimes 探测 node / python / go（顺序固定，与原版 doctor 一致）。
func probeRuntimes() []lspRuntimeProbe {
	lspRuntimeMu.Lock()
	defer lspRuntimeMu.Unlock()
	if time.Since(lspRuntimeAt) < lspRuntimeTTL && lspRuntimeCache != nil {
		return lspRuntimeCache
	}
	out := []lspRuntimeProbe{
		probeNode(),
		probePython(),
		probeGo(),
	}
	lspRuntimeCache = out
	lspRuntimeAt = time.Now()
	return out
}

// probeNode 解析 `node -v`（输出 v24.22.1）。
func probeNode() lspRuntimeProbe {
	p := lspRuntimeProbe{Kind: "node"}
	path, err := exec.LookPath("node")
	if err != nil {
		return p
	}
	p.Path = path
	out, err := runCapture(3*time.Second, path, "-v")
	if err != nil {
		return p
	}
	v := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), "v"))
	if v == "" {
		return p
	}
	p.Version = v
	p.OK = true
	return p
}

// probePython 解析 `python --version`（输出 Python 3.12.10）。
func probePython() lspRuntimeProbe {
	p := lspRuntimeProbe{Kind: "python"}
	candidates := []string{"python"}
	if runtime.GOOS != "windows" {
		candidates = []string{"python3", "python"}
	}
	for _, name := range candidates {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		out, err := runCapture(5*time.Second, path, "--version")
		if err != nil {
			continue
		}
		text := strings.TrimSpace(out)
		if strings.HasPrefix(text, "Python ") {
			text = strings.TrimSpace(strings.TrimPrefix(text, "Python "))
		}
		if text == "" {
			continue
		}
		p.Path = path
		p.Version = text
		p.OK = true
		return p
	}
	return p
}

// probeGo 解析 `go version`（输出 go version go1.27.3 windows/amd64）。
func probeGo() lspRuntimeProbe {
	p := lspRuntimeProbe{Kind: "go"}
	path, err := exec.LookPath("go")
	if err != nil {
		return p
	}
	p.Path = path
	out, err := runCapture(5*time.Second, path, "version")
	if err != nil {
		return p
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) < 3 {
		return p
	}
	v := strings.TrimPrefix(fields[2], "go")
	if v == "" {
		return p
	}
	p.Version = v
	p.OK = true
	return p
}

// runCapture 在超时内执行一个短命令并返回合并输出。
func runCapture(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// versionAtLeast 比较 a >= min（按点分数字逐段比，缺段按 0）。
func versionAtLeast(a, min string) bool {
	as := strings.Split(strings.TrimPrefix(a, "v"), ".")
	ms := strings.Split(strings.TrimPrefix(min, "v"), ".")
	for i := 0; i < len(ms) || i < len(as); i++ {
		x := 0
		if i < len(as) {
			x = leadingInt(as[i])
		}
		y := 0
		if i < len(ms) {
			y = leadingInt(ms[i])
		}
		if x != y {
			return x > y
		}
	}
	return true
}

// leadingInt 取字符串开头的十进制数字（“10-a” → 10）。
func leadingInt(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// runtimeProbeFor 返回指定运行时类型的探测结果。
func runtimeProbeFor(kind string) lspRuntimeProbe {
	for _, p := range probeRuntimes() {
		if p.Kind == kind {
			return p
		}
	}
	return lspRuntimeProbe{Kind: kind}
}

// runtimeInfo 把探测结果折算为线上 runtime 对象（compatible 依据 minRuntime）。
func runtimeInfo(kind, minRuntime string) lspRuntimeInfo {
	p := runtimeProbeFor(kind)
	info := lspRuntimeInfo{Kind: kind}
	if !p.OK {
		return info
	}
	info.Version = p.Version
	info.Source = "system"
	info.Path = p.Path
	info.Compatible = minRuntime == "" || versionAtLeast(p.Version, minRuntime)
	return info
}

// ===== 安装目录与安装状态 =====

// lspInstallDir 返回 managed LSP 安装根目录（可用 options.lsp_install_dir 覆盖）。
func lspInstallDir(cs *ConfigStore) string {
	if cs != nil {
		if v := cs.OptionsString("lsp_install_dir", ""); v != "" {
			return v
		}
	}
	base := GlobalConfigDir()
	if base == "" {
		return ""
	}
	return filepath.Join(base, "cache", "lsp")
}

// lspInstalled 是 state.json 里一条已安装记录。
type lspInstalled struct {
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	Binary      string    `json:"binary,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
}

// lspStateFile 是 <install_dir>/state.json 的持久化形态。
type lspStateFile struct {
	Servers map[string]lspInstalled `json:"servers"`
}

// loadLSPState 读取安装状态（文件缺失/损坏均返回空表）。
func loadLSPState(dir string) lspStateFile {
	st := lspStateFile{Servers: map[string]lspInstalled{}}
	if dir == "" {
		return st
	}
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return st
	}
	var raw lspStateFile
	if err := json.Unmarshal(data, &raw); err != nil || raw.Servers == nil {
		return st
	}
	return raw
}

// saveLSPState 原子写入安装状态。
func saveLSPState(dir string, st lspStateFile) error {
	if dir == "" {
		return fmt.Errorf("lsp install dir is empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "state.json.tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "state.json"))
}

// lspServerBinary 返回已安装服务器的可执行文件路径（未安装返回空）。
func lspServerBinary(dir string, spec lspSpec) string {
	st := loadLSPState(dir)
	inst, ok := st.Servers[spec.Name]
	if !ok {
		return ""
	}
	if inst.Binary != "" && fileExists(inst.Binary) {
		return inst.Binary
	}
	return ""
}

// fileExists 判断路径是否为已存在的文件。
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// ===== 线上类型 =====

// lspRuntimeInfo 对应 managed.RuntimeInfo / 线上 runtime 对象。
type lspRuntimeInfo struct {
	Kind       string `json:"kind"`
	Version    string `json:"version,omitempty"`
	Source     string `json:"source,omitempty"`
	Path       string `json:"path,omitempty"`
	Compatible bool   `json:"compatible"`
}

// lspFix 是“怎么修”的建议（install_server）。
type lspFix struct {
	Kind            string `json:"kind"`
	Server          string `json:"server"`
	Version         string `json:"version"`
	Source          string `json:"source"`
	License         string `json:"license"`
	RequiresConfirm bool   `json:"requires_confirm"`
}

// lspGuide 是额外说明（vtsls 独有）。
type lspGuide struct {
	URL  string `json:"url"`
	Note string `json:"note"`
}

// lspCatalogEntry 是 GET /v1/lsp/catalog 的 servers 元素。
type lspCatalogEntry struct {
	Name            string         `json:"name"`
	DisplayName     string         `json:"display_name"`
	Runtime         lspRuntimeInfo `json:"runtime"`
	Version         string         `json:"version"`
	License         string         `json:"license"`
	Source          string         `json:"source"`
	Platforms       []string       `json:"platforms,omitempty"`
	AutoInstall     bool           `json:"auto_install"`
	Large           bool           `json:"large"`
	Experimental    bool           `json:"experimental"`
	AvailableOnHost bool           `json:"available_on_host"`
	Fix             *lspFix        `json:"fix,omitempty"`
	Guide           *lspGuide      `json:"guide,omitempty"`
}

// LSPState 是 GET /v1/workspaces/{id}/lsps 的单个值。
// 字段顺序与原版一致（error 在前，connected_at 在后）。
type LSPState struct {
	Error       string    `json:"error,omitempty"`
	Name        string    `json:"name"`
	State       int       `json:"state"`
	ErrorType   string    `json:"error_type,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	Fix         *lspFix   `json:"fix,omitempty"`
	Guide       *lspGuide `json:"guide,omitempty"`
	ConnectedAt time.Time `json:"connected_at"`
}

// lspPlanRuntime 是计划里的运行时要求（minVersion 为 camelCase，与原版一致）。
type lspPlanRuntime struct {
	Kind       string `json:"kind"`
	MinVersion string `json:"minVersion,omitempty"`
}

// lspPlan 是一次待确认的安装/修复计划。
type lspPlan struct {
	PlanID          string         `json:"plan_id"`
	Name            string         `json:"name"`
	Action          string         `json:"action"`
	Runtime         lspPlanRuntime `json:"runtime"`
	Version         string         `json:"version"`
	Source          string         `json:"source"`
	License         string         `json:"license"`
	Steps           []string       `json:"steps"`
	RequiresConfirm bool           `json:"requires_confirm"`
	ExpiresAt       time.Time      `json:"expires_at"`
}

// lspJob 是一个安装/卸载任务（对应 managed.JobInfo）。
type lspJob struct {
	JobID      string     `json:"job_id"`
	Name       string     `json:"name"`
	Action     string     `json:"action"`
	Status     string     `json:"status"` // running | succeeded | failed | cancelled
	Step       string     `json:"step,omitempty"`
	Steps      []string   `json:"steps,omitempty"`
	Output     string     `json:"output,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`

	cancel context.CancelFunc `json:"-"`
}

// lspDoctorInstallDir 是 doctor 里的安装目录信息。
type lspDoctorInstallDir struct {
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
}

// lspDoctorProxy 是 doctor 里的代理信息。
type lspDoctorProxy struct {
	Enabled bool `json:"enabled"`
}

// lspDoctorResponse 是 POST /v1/lsp/doctor 的响应。
type lspDoctorResponse struct {
	Runtime    []lspRuntimeInfo    `json:"runtime"`
	Path       []string            `json:"path"`
	InstallDir lspDoctorInstallDir `json:"install_dir"`
	Proxy      lspDoctorProxy      `json:"proxy"`
}

// lspPlanRequest 是 install/fix 的请求体。
type lspPlanRequest struct {
	Name    string `json:"name"`
	Action  string `json:"action"`
	PlanID  string `json:"plan_id"`
	Confirm bool   `json:"confirm"`
}

// lspFixFor 构造某服务器的 fix 建议。
func lspFixFor(spec lspSpec) *lspFix {
	return &lspFix{
		Kind:            "install_server",
		Server:          spec.Name,
		Version:         spec.Version,
		Source:          spec.Source,
		License:         spec.License,
		RequiresConfirm: true,
	}
}

// hostPlatform 返回本机平台标识（windows-x64 等）。
func hostPlatform() string {
	osName := runtime.GOOS
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x64"
	case "arm64":
		arch = "arm64"
	}
	return osName + "-" + arch
}

// lspCatalog 组装 catalog 响应（顺序与内置表一致）。
func lspCatalog() []lspCatalogEntry {
	platform := hostPlatform()
	out := make([]lspCatalogEntry, 0, len(lspSpecs))
	for _, spec := range lspSpecs {
		rt := runtimeInfo(spec.RuntimeKind, spec.MinRuntime)
		entry := lspCatalogEntry{
			Name:            spec.Name,
			DisplayName:     lspDisplayName(spec.Name),
			Runtime:         rt,
			Version:         spec.Version,
			License:         spec.License,
			Source:          spec.Source,
			Platforms:       lspPlatforms,
			AutoInstall:     spec.AutoInstall,
			Large:           spec.Large,
			Experimental:    spec.Experimental,
			AvailableOnHost: containsString(lspPlatforms, platform) && rt.Compatible,
			Fix:             lspFixFor(spec),
		}
		if spec.GuideURL != "" || spec.GuideNote != "" {
			entry.Guide = &lspGuide{URL: spec.GuideURL, Note: spec.GuideNote}
		}
		out = append(out, entry)
	}
	return out
}

// lspDisplayName 是 catalog 里的展示名（原版实测值）。
func lspDisplayName(name string) string {
	switch name {
	case "basedpyright":
		return "Python (basedpyright)"
	case "bashls":
		return "Bash / Shell"
	case "gopls":
		return "Go"
	case "jsonls":
		return "JSON / JSONC"
	case "pylsp":
		return "Python (python-lsp-server)"
	case "pyright":
		return "Python (Pyright)"
	case "typescript-language-server":
		return "TypeScript / JavaScript (tsserver)"
	case "vtsls":
		return "TypeScript / JavaScript"
	case "yamlls":
		return "YAML"
	}
	return name
}

// containsString 判断切片是否包含目标字符串。
func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// ===== 路由：/v1/lsp/* =====

// routeManagedLSP 分发 /v1/lsp/{catalog,doctor,jobs,install,fix,uninstall}。
func (s *Server) routeManagedLSP(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/lsp/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		jsonError(w, http.StatusNotFound, "lsp endpoint required")
		return
	}
	switch parts[0] {
	case "catalog":
		if r.Method != http.MethodGet {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		jsonEncode(w, http.StatusOK, map[string]any{"servers": lspCatalog()})
	case "doctor":
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.handleLSPDoctor(w, r)
	case "jobs":
		if len(parts) == 1 {
			if r.Method != http.MethodGet {
				jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			s.handleLSPJobs(w)
			return
		}
		s.handleLSPJobAction(w, r, parts[1], parts[2:])
	case "install":
		s.handleLSPPlanOrRun(w, r, "install_server")
	case "fix":
		s.handleLSPFix(w, r)
	case "uninstall":
		s.handleLSPUninstall(w, r)
	default:
		jsonError(w, http.StatusNotFound, "unknown lsp endpoint")
	}
}

// handleLSPDoctor 返回运行时/PATH/安装目录/代理信息。
func (s *Server) handleLSPDoctor(w http.ResponseWriter, r *http.Request) {
	cs := NewConfigStore("")
	dir := lspInstallDir(cs)
	resp := lspDoctorResponse{
		Runtime: make([]lspRuntimeInfo, 0, 3),
		Path:    pathEntries(),
		InstallDir: lspDoctorInstallDir{
			Path:     dir,
			Writable: dirWritable(dir),
		},
		Proxy: lspDoctorProxy{Enabled: proxyEnabled(cs)},
	}
	for _, kind := range []string{"node", "python", "go"} {
		min := ""
		for _, spec := range lspSpecs {
			if spec.RuntimeKind == kind {
				min = spec.MinRuntime
				break
			}
		}
		resp.Runtime = append(resp.Runtime, runtimeInfo(kind, min))
	}
	jsonEncode(w, http.StatusOK, resp)
}

// pathEntries 把 PATH 拆成列表（保留原顺序与尾部斜杠）。
func pathEntries() []string {
	raw := os.Getenv("PATH")
	parts := strings.Split(raw, string(os.PathListSeparator))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

// dirWritable 尝试在目录内写一个临时文件来判断可写性。
func dirWritable(dir string) bool {
	if dir == "" {
		return false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// proxyEnabled 读取代理配置是否启用。
func proxyEnabled(cs *ConfigStore) bool {
	if cs == nil {
		return false
	}
	m := cs.Merged()
	if raw, ok := m["agent_proxy"].(map[string]any); ok {
		for _, key := range []string{"http_proxy", "https_proxy", "all_proxy", "url"} {
			if v, ok := raw[key].(string); ok && v != "" {
				return true
			}
		}
	}
	if opts, ok := m["options"].(map[string]any); ok {
		if raw, ok := opts["proxy"].(map[string]any); ok {
			if v, ok := raw["enabled"].(bool); ok {
				return v
			}
			for _, key := range []string{"http_proxy", "https_proxy", "all_proxy", "url"} {
				if v, ok := raw[key].(string); ok && v != "" {
					return true
				}
			}
		}
	}
	return false
}

// handleLSPJobs 返回任务列表（按开始时间升序）。
func (s *Server) handleLSPJobs(w http.ResponseWriter) {
	s.lspMu.Lock()
	jobs := make([]*lspJob, 0, len(s.lspJobs))
	for _, j := range s.lspJobs {
		jobs = append(jobs, j)
	}
	s.lspMu.Unlock()
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].StartedAt.Before(jobs[j].StartedAt) })
	jsonEncode(w, http.StatusOK, map[string]any{"jobs": jobs})
}

// handleLSPJobAction 处理 /jobs/{id} 与 /jobs/{id}/cancel。
// 原版对未知 id 的文案是 “LSP client not found”（复用过同一处错误），保持逐字一致。
func (s *Server) handleLSPJobAction(w http.ResponseWriter, r *http.Request, id string, sub []string) {
	if len(sub) == 0 {
		if r.Method != http.MethodGet {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.lspMu.Lock()
		job, ok := s.lspJobs[id]
		s.lspMu.Unlock()
		if !ok {
			jsonError(w, http.StatusNotFound, "LSP client not found")
			return
		}
		jsonEncode(w, http.StatusOK, map[string]any{"job": job})
		return
	}
	if len(sub) == 1 && sub[0] == "cancel" {
		if r.Method != http.MethodPost {
			jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.lspMu.Lock()
		job, ok := s.lspJobs[id]
		s.lspMu.Unlock()
		if !ok || job.Status != "running" {
			jsonError(w, http.StatusNotFound, "job not found or already finished")
			return
		}
		if job.cancel != nil {
			job.cancel()
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	jsonError(w, http.StatusNotFound, "unknown job endpoint")
}

// handleLSPFix 校验 action 后走 install 流程。
func (s *Server) handleLSPFix(w http.ResponseWriter, r *http.Request) {
	var body lspPlanRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Action != "" && body.Action != "install_server" {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("unsupported fix action %q", body.Action))
		return
	}
	s.handleLSPPlanOrRunBody(w, r, "install_server", body)
}

// handleLSPPlanOrRun 读取请求体后走计划/执行。
func (s *Server) handleLSPPlanOrRun(w http.ResponseWriter, r *http.Request, action string) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body lspPlanRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	s.handleLSPPlanOrRunBody(w, r, action, body)
}

// handleLSPPlanOrRunBody 是计划阶段/执行阶段的公共实现。
func (s *Server) handleLSPPlanOrRunBody(w http.ResponseWriter, r *http.Request, action string, body lspPlanRequest) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if body.Name == "" {
		jsonError(w, http.StatusInternalServerError, "name is required")
		return
	}
	spec, ok := lspSpecByName(body.Name)
	if !ok {
		jsonError(w, http.StatusNotFound, "unknown managed LSP server")
		return
	}
	if !body.Confirm {
		jsonEncode(w, http.StatusOK, s.createLSPPlan(spec, action))
		return
	}
	// 确认阶段：必须携带有效计划（单次使用，过期/未知 → 409）
	plan, ok := s.consumeLSPPlan(body.PlanID)
	if !ok || plan.Name != spec.Name {
		jsonError(w, http.StatusConflict, "plan expired or not found")
		return
	}
	job := s.startLSPJob(spec, plan.Action, plan.Steps)
	jsonEncode(w, http.StatusOK, map[string]any{"job": job})
}

// createLSPPlan 生成一次安装计划（5 分钟有效，单次使用）。
func (s *Server) createLSPPlan(spec lspSpec, action string) *lspPlan {
	now := time.Now()
	plan := &lspPlan{
		PlanID:  "lsp-plan-" + now.UTC().Format("20060102T150405.000000000"),
		Name:    spec.Name,
		Action:  action,
		Runtime: lspPlanRuntime{Kind: spec.RuntimeKind, MinVersion: spec.MinRuntime},
		Version: spec.Version,
		Source:  spec.Source,
		License: spec.License,
		Steps:   spec.Steps,

		RequiresConfirm: true,
		ExpiresAt:       now.Add(5 * time.Minute),
	}
	s.lspMu.Lock()
	if s.lspPlans == nil {
		s.lspPlans = map[string]*lspPlan{}
	}
	// 顺带清理过期计划，避免无限累积
	for id, p := range s.lspPlans {
		if time.Now().After(p.ExpiresAt) {
			delete(s.lspPlans, id)
		}
	}
	s.lspPlans[plan.PlanID] = plan
	s.lspMu.Unlock()
	return plan
}

// consumeLSPPlan 取出并删除一个计划（过期返回 false）。
func (s *Server) consumeLSPPlan(id string) (*lspPlan, bool) {
	if id == "" {
		return nil, false
	}
	s.lspMu.Lock()
	defer s.lspMu.Unlock()
	plan, ok := s.lspPlans[id]
	if !ok {
		return nil, false
	}
	delete(s.lspPlans, id)
	if time.Now().After(plan.ExpiresAt) {
		return nil, false
	}
	return plan, true
}

// startLSPJob 启动安装任务（异步执行，失败只记在任务状态里）。
func (s *Server) startLSPJob(spec lspSpec, action string, steps []string) *lspJob {
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	job := &lspJob{
		JobID:     "lsp-job-" + now.UTC().Format("20060102T150405.000000000"),
		Name:      spec.Name,
		Action:    action,
		Status:    "running",
		Steps:     steps,
		StartedAt: now,
		cancel:    cancel,
	}
	s.lspMu.Lock()
	if s.lspJobs == nil {
		s.lspJobs = map[string]*lspJob{}
	}
	s.lspJobs[job.JobID] = job
	s.lspMu.Unlock()
	go s.runLSPInstall(ctx, job, spec)
	return job
}

// setLSPJobStep 记录当前步骤。
func (s *Server) setLSPJobStep(job *lspJob, step string) {
	s.lspMu.Lock()
	job.Step = step
	s.lspMu.Unlock()
}

// finishLSPJob 收尾任务状态。
func (s *Server) finishLSPJob(job *lspJob, status string, err error) {
	now := time.Now()
	s.lspMu.Lock()
	job.Status = status
	job.FinishedAt = &now
	if err != nil {
		job.Error = err.Error()
	}
	cancel := job.cancel
	job.cancel = nil
	s.lspMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// appendLSPJobOutput 追加命令输出（保留尾部，避免无限增长）。
func (s *Server) appendLSPJobOutput(job *lspJob, text string) {
	s.lspMu.Lock()
	defer s.lspMu.Unlock()
	job.Output += text
	if len(job.Output) > 64<<10 {
		job.Output = job.Output[len(job.Output)-64<<10:]
	}
}

// runLSPInstall 真正执行安装：npm / python venv+pip / go install。
// 与原版一致，安装产物落在 <install_dir> 下，成功后写 state.json。
func (s *Server) runLSPInstall(ctx context.Context, job *lspJob, spec lspSpec) {
	dir := lspInstallDir(NewConfigStore(""))
	if dir == "" {
		s.finishLSPJob(job, "failed", fmt.Errorf("lsp install dir is empty"))
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.finishLSPJob(job, "failed", err)
		return
	}
	var binary string
	var err error
	switch spec.RuntimeKind {
	case "node":
		binary, err = s.installNodeServer(ctx, job, dir, spec)
	case "python":
		binary, err = s.installPythonServer(ctx, job, dir, spec)
	case "go":
		binary, err = s.installGoServer(ctx, job, dir, spec)
	default:
		err = fmt.Errorf("unsupported runtime kind %q", spec.RuntimeKind)
	}
	if err != nil {
		if ctx.Err() != nil {
			s.finishLSPJob(job, "cancelled", err)
			return
		}
		s.finishLSPJob(job, "failed", err)
		return
	}
	st := loadLSPState(dir)
	st.Servers[spec.Name] = lspInstalled{Name: spec.Name, Version: spec.Version, Binary: binary, InstalledAt: time.Now()}
	if err := saveLSPState(dir, st); err != nil {
		s.finishLSPJob(job, "failed", err)
		return
	}
	s.finishLSPJob(job, "succeeded", nil)
}

// installNodeServer 用 npm 把服务器装进 <dir>/npm/<name>。
// 系统没有 npm 时先下载托管 Node 运行时（ensureNodeRuntime，对应原版 managed.(*Manager).ensureNodeRuntime），
// 再用它自带的 npm，并把运行时目录放到 PATH 最前面。
func (s *Server) installNodeServer(ctx context.Context, job *lspJob, dir string, spec lspSpec) (string, error) {
	s.setLSPJobStep(job, "npm_install")
	npm, err := exec.LookPath("npm")
	extraEnv := map[string]string{}
	if err != nil {
		runtimeDir, rerr := s.ensureNodeRuntime(ctx, job, dir)
		if rerr != nil {
			return "", rerr
		}
		npm = nodeNpmCommand(runtimeDir)
		if _, serr := os.Stat(npm); serr != nil {
			return "", fmt.Errorf("npm not found: %v (managed runtime has no npm)", serr)
		}
		extraEnv["PATH"] = nodeBinDir(runtimeDir) + string(os.PathListSeparator) + os.Getenv("PATH")
	}
	prefix := filepath.Join(dir, "npm", spec.Name)
	if err := os.MkdirAll(prefix, 0o755); err != nil {
		return "", err
	}
	pkg := spec.Pkg + "@" + spec.Version
	out, err := s.runJobCommand(ctx, job, npm, []string{
		"install", "--no-audit", "--no-fund", "--omit=dev", "--prefix", prefix, pkg,
	}, extraEnv)
	if err != nil {
		return "", fmt.Errorf("npm install failed: %w%s", err, tailText(out))
	}
	bin := filepath.Join(prefix, "node_modules", ".bin", spec.Command)
	if runtime.GOOS == "windows" && fileExists(bin+".cmd") {
		bin += ".cmd"
	}
	return bin, nil
}

// installPythonServer 创建 venv 并用 pip 安装。
func (s *Server) installPythonServer(ctx context.Context, job *lspJob, dir string, spec lspSpec) (string, error) {
	s.setLSPJobStep(job, "create_venv")
	py, err := exec.LookPath("python")
	if err != nil {
		py, err = exec.LookPath("python3")
		if err != nil {
			return "", fmt.Errorf("python not found: %w", err)
		}
	}
	venv := filepath.Join(dir, "venv", spec.Name)
	if err := os.MkdirAll(filepath.Dir(venv), 0o755); err != nil {
		return "", err
	}
	out, err := s.runJobCommand(ctx, job, py, []string{"-m", "venv", venv}, map[string]string{})
	if err != nil {
		return "", fmt.Errorf("create venv failed: %w%s", err, tailText(out))
	}
	s.setLSPJobStep(job, "install_pypi")
	pip := filepath.Join(venv, "bin", "pip")
	if runtime.GOOS == "windows" {
		pip = filepath.Join(venv, "Scripts", "pip.exe")
	}
	out, err = s.runJobCommand(ctx, job, pip, []string{"install", "--no-input", spec.Pkg + "==" + spec.Version}, map[string]string{})
	if err != nil {
		return "", fmt.Errorf("pip install failed: %w%s", err, tailText(out))
	}
	bin := filepath.Join(venv, "bin", spec.Command)
	if runtime.GOOS == "windows" {
		bin = filepath.Join(venv, "Scripts", spec.Command+".exe")
	}
	return bin, nil
}

// installGoServer 用 go install 安装（GOBIN 指向安装目录 bin）。
func (s *Server) installGoServer(ctx context.Context, job *lspJob, dir string, spec lspSpec) (string, error) {
	s.setLSPJobStep(job, "go_install")
	goBin, err := exec.LookPath("go")
	if err != nil {
		return "", fmt.Errorf("go not found: %w", err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", err
	}
	out, err := s.runJobCommand(ctx, job, goBin, []string{"install", spec.Pkg + "@" + spec.Version}, map[string]string{
		"GOBIN":       binDir,
		"GO111MODULE": "on",
	})
	if err != nil {
		return "", fmt.Errorf("go install failed: %w%s", err, tailText(out))
	}
	bin := filepath.Join(binDir, spec.Command)
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	return bin, nil
}

// runJobCommand 执行一条安装命令，输出写进任务日志。
func (s *Server) runJobCommand(ctx context.Context, job *lspJob, name string, args []string, extraEnv map[string]string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), envPairs(extraEnv)...)
	out, err := cmd.CombinedOutput()
	s.appendLSPJobOutput(job, "$ "+name+" "+strings.Join(args, " ")+"\n"+string(out))
	return string(out), err
}

// envPairs 把 map 转成 KEY=VALUE 列表。
func envPairs(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// tailText 取命令输出尾部若干行，附在错误信息后面。
func tailText(out string) string {
	out = strings.TrimSpace(out)
	if out == "" {
		return ""
	}
	lines := strings.Split(out, "\n")
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	return ": " + strings.Join(lines, " | ")
}

// handleLSPUninstall 卸载（删除安装记录与目录）。
func (s *Server) handleLSPUninstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Name == "" {
		jsonError(w, http.StatusInternalServerError, "name is required")
		return
	}
	spec, ok := lspSpecByName(body.Name)
	if !ok {
		jsonError(w, http.StatusNotFound, "unknown managed LSP server")
		return
	}
	dir := lspInstallDir(NewConfigStore(""))
	st := loadLSPState(dir)
	inst, installed := st.Servers[spec.Name]
	if !installed {
		jsonError(w, http.StatusInternalServerError, fmt.Sprintf("server %s is not installed", spec.Name))
		return
	}
	delete(st.Servers, spec.Name)
	if err := saveLSPState(dir, st); err != nil {
		s.writeErr(w, err)
		return
	}
	// 清理该服务器的安装产物（尽力而为）
	for _, sub := range []string{filepath.Join(dir, "npm", spec.Name), filepath.Join(dir, "venv", spec.Name)} {
		_ = os.RemoveAll(sub)
	}
	if inst.Binary != "" {
		_ = os.Remove(inst.Binary)
	}
	w.WriteHeader(http.StatusOK)
}

// errLSPNotInstalled 供上层判断错误类型。
var errLSPNotInstalled = errors.New("lsp server not installed")
