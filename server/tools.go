package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// toolCtx 是一次工具执行的上下文（coordinator 注入）。
type toolCtx struct {
	ctx       context.Context
	ws        *workspace
	store     *Store
	sessionID string
	runID     string
	// askPermission 非 nil 时：写类工具先走权限确认（返回 false = 拒绝）。
	askPermission func(req PermissionRequest) bool
	// updateTodos 由 todos 工具回调（coordinator 负责落库 + 广播）。
	updateTodos func(todos []Todo)
}

// toolDef 是一个工具的完整定义。
type toolDef struct {
	Name   string
	Desc   string
	Params map[string]any
	// NeedsPerm 返回权限请求（nil = 免确认）。desc/action/path 用于卡片展示。
	NeedsPerm func(args map[string]any) *permAsk
	Run       func(tc *toolCtx, args map[string]any) (string, bool) // (content, isError)
}

// permAsk 是权限请求的本地形态。
type permAsk struct {
	Description string
	Action      string
	Path        string
}

// ===== 工具目录（Stage 6：顺序/描述/schema 取自原版请求体，行为在这里绑定）=====

// maxToolCatalogueSize 是原版工具目录上限（超出后不再注册，日志里会报 tools/max_tools）。
const maxToolCatalogueSize = 32

// buildToolDefs 按原版注册顺序组装工具：行为表按名字绑定，描述与参数取自内嵌目录。
func buildToolDefs(model string, bashAllowAll bool) []toolDef {
	behaviours := map[string]toolDef{}
	base := []toolDef{
		toolView, toolLS, toolGlob, toolGrep,
		toolWrite, toolEdit, toolMultiEdit,
		toolFetch, toolDownload,
		toolTodos, toolAdmAgentLogs,
	}
	base = append(base, extraToolDefs()...)
	for _, d := range base {
		behaviours[d.Name] = d
	}

	bash := toolBash
	if bashAllowAll {
		bash.Desc += "\n\n<bash_allow_all>当前工作区已开启 bash_allow_all：特权命令与包管理器命令（sudo、apt、systemctl、curl…）不再被拒绝，全部直接执行。</bash_allow_all>"
	} else {
		// 接线 deny-list：拒绝特权/包管理命令（与真实 bashAllowAll 语义一致）
		origRun := bash.Run
		bash.Run = func(tc *toolCtx, args map[string]any) (string, bool) {
			cmd, _ := args["command"].(string)
			if cmd != "" {
				trimmed := strings.TrimSpace(cmd)
				for _, deny := range bashDenyPrefixes {
					if strings.HasPrefix(trimmed, deny) {
						return fmt.Sprintf("command denied by bash deny-list: %s (privilege/package-manager commands require options.bash_allow_all)", firstLine(trimmed, 80)), true
					}
				}
			}
			return origRun(tc, args)
		}
	}
	behaviours["bash"] = bash

	out := make([]toolDef, 0, len(behaviours))
	for _, name := range catalogueNames() {
		d, ok := behaviours[name]
		if !ok {
			continue
		}
		out = append(out, bindCatalogue(d, model))
	}
	// 目录里没有、但行为表有的工具（未来新增）按名字排序补在后面
	var leftovers []string
	for name := range behaviours {
		if _, ok := catalogueEntry(name); !ok {
			leftovers = append(leftovers, name)
		}
	}
	sort.Strings(leftovers)
	for _, name := range leftovers {
		out = append(out, behaviours[name])
	}
	if len(out) > maxToolCatalogueSize {
		out = out[:maxToolCatalogueSize]
	}
	return out
}

// resolveWspath 把工具参数里的相对路径解析为工作区内的绝对路径，
// 并拒绝逃逸出工作区的路径（含符号链接检查交给调用方；这里做词法层守卫）。
func (tc *toolCtx) resolveWspath(p string) (string, error) {
	if p == "" {
		return tc.ws.Path, nil
	}
	var abs string
	if filepath.IsAbs(p) {
		abs = filepath.Clean(p)
	} else {
		abs = filepath.Clean(filepath.Join(tc.ws.Path, p))
	}
	// 允许读取工作区内 + 明确的系统临时目录（bash 输出重定向等）
	rel, err := filepath.Rel(tc.ws.Path, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("path escapes workspace: %s", p)
	}
	return abs, nil
}

// ===== view（读文件，带行号） =====

var toolView = toolDef{
	Name: "view",
	Desc: "Read a file from the local filesystem with line numbers. Prefer this over ls+grep when you need the exact content of a specific file. Output lines are prefixed with `N|`. Large files are truncated (use offset/limit).",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file_path": map[string]any{"type": "string", "description": "The file to read (absolute or workspace-relative)"},
			"offset":    map[string]any{"type": "integer", "description": "Line number to start reading from (1-based)"},
			"limit":     map[string]any{"type": "integer", "description": "Maximum number of lines to read"},
		},
		"required":             []string{"file_path"},
		"additionalProperties": false,
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		p, _ := args["file_path"].(string)
		abs, err := tc.resolveWspath(p)
		if err != nil {
			return err.Error(), true
		}
		// 图片文件：主模型不收图时走视觉桥（对应原版 view 的 ImageDescriber 路径）
		if isImagePath(abs) && !tc.ws.activeModelSupportsImages() {
			_ = tc.store.RecordFileRead(tc.sessionID, abs)
			desc, derr := tc.ws.describeImageFile(tc.ctx, abs, "")
			if derr != nil {
				return fmt.Sprintf("Image cannot be read as text: the active model does not support images and the vision bridge failed: %v", derr), true
			}
			return "[Image: " + desc + "]", false
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return fmt.Sprintf("read %s: %v", p, err), true
		}
		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		offset, limit := 1, 0
		if v, ok := numArg(args["offset"]); ok {
			offset = int(v)
		}
		if v, ok := numArg(args["limit"]); ok {
			limit = int(v)
		}
		if offset < 1 {
			offset = 1
		}
		start := offset - 1
		if start > len(lines) {
			start = len(lines)
		}
		end := len(lines)
		if limit > 0 && start+limit < end {
			end = start + limit
		}
		fullRead := start == 0 && limit == 0 && end < 2000
		var b strings.Builder
		for i := start; i < end; i++ {
			fmt.Fprintf(&b, "%6d|%s\n", i+1, lines[i])
		}
		out := b.String()
		if len(out) > 64<<10 {
			out = out[:64<<10] + "\n... (truncated)"
			fullRead = false
		}
		if limit == 0 && end-start >= 2000 {
			out = strings.Join(strings.Split(out, "\n")[:2000], "\n") + "\n... (truncated at 2000 lines)"
			fullRead = false
		}
		// 只在全文完整进入工具结果时登记覆盖度和内容指纹；局部/截断读取会清除旧凭证。
		_ = tc.store.RecordFileReadContent(tc.sessionID, abs, data, fullRead)
		if out == "" {
			return "(empty file)", false
		}
		return out, false
	},
}

// ===== ls（目录树） =====

var toolLS = toolDef{
	Name: "ls",
	Desc: "List files and directories under a path as a tree (depth-limited). Use this to explore the project structure.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":  map[string]any{"type": "string", "description": "Directory to list (default: workspace root)"},
			"depth": map[string]any{"type": "integer", "description": "Maximum depth (default 2, max 4)"},
		},
		"required":             []string{},
		"additionalProperties": false,
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		p, _ := args["path"].(string)
		abs, err := tc.resolveWspath(p)
		if err != nil {
			return err.Error(), true
		}
		depth := 2
		if v, ok := numArg(args["depth"]); ok && int(v) > 0 {
			depth = int(v)
			if depth > 4 {
				depth = 4
			}
		}
		var b strings.Builder
		var count int
		err = listTree(&b, abs, "", depth, &count, 300)
		if err != nil {
			return fmt.Sprintf("ls %s: %v", p, err), true
		}
		out := b.String()
		if out == "" {
			out = "(empty)"
		}
		return out, false
	},
}

func listTree(b *strings.Builder, dir, indent string, depth int, count *int, cap int) error {
	if *count >= cap {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir() != entries[j].IsDir() {
			return !entries[i].IsDir()
		}
		return entries[i].Name() < entries[j].Name()
	})
	for _, e := range entries {
		if *count >= cap {
			fmt.Fprintf(b, "%s... (truncated at %d entries)\n", indent, cap)
			return nil
		}
		*count++
		name := e.Name()
		if e.IsDir() {
			fmt.Fprintf(b, "%s- %s/\n", indent, name)
			if depth > 1 {
				if err := listTree(b, filepath.Join(dir, name), indent+"  ", depth-1, count, cap); err != nil {
					continue
				}
			}
		} else {
			fmt.Fprintf(b, "%s- %s\n", indent, name)
		}
	}
	return nil
}

// ===== glob =====

var toolGlob = toolDef{
	Name: "glob",
	Desc: "Fast file pattern matching tool supporting glob patterns (** for nested directories). Returns matching file paths sorted by modification time (newest first).",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pattern": map[string]any{"type": "string", "description": "Glob pattern, e.g. **/*.go or src/**/*.ts"},
			"path":    map[string]any{"type": "string", "description": "Base directory (default: workspace root)"},
		},
		"required":             []string{"pattern"},
		"additionalProperties": false,
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		pattern, _ := args["pattern"].(string)
		base, _ := args["path"].(string)
		abs, err := tc.resolveWspath(base)
		if err != nil {
			return err.Error(), true
		}
		if pattern == "" {
			return "pattern is required", true
		}
		var matches []string
		err = filepath.WalkDir(abs, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == ".git" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rerr := filepath.Rel(abs, p)
			if rerr != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			if ok, _ := doublestar.Match(pattern, rel); ok {
				matches = append(matches, rel)
			}
			return nil
		})
		if err != nil {
			return fmt.Sprintf("glob: %v", err), true
		}
		if len(matches) > 500 {
			matches = matches[:500]
		}
		// 按 mtime 倒序
		sort.Slice(matches, func(i, j int) bool {
			mi, _ := os.Stat(filepath.Join(abs, matches[i]))
			mj, _ := os.Stat(filepath.Join(abs, matches[j]))
			return modTime(mi).After(modTime(mj))
		})
		var b strings.Builder
		for _, m := range matches {
			fmt.Fprintf(&b, "%s\n", m)
		}
		if b.Len() == 0 {
			return "No files found", false
		}
		return b.String(), false
	},
}

func modTime(fi os.FileInfo) time.Time {
	if fi == nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// ===== grep =====

var toolGrep = toolDef{
	Name: "grep",
	Desc: "Search file contents with a regular expression (Go RE2 syntax). Returns matching lines with file:line: prefix. Searches recursively under path (default workspace root), skipping .git and node_modules; binary files are skipped.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pattern": map[string]any{"type": "string", "description": "Regular expression to search for"},
			"path":    map[string]any{"type": "string", "description": "Directory or file to search in (default: workspace root)"},
			"glob":    map[string]any{"type": "string", "description": "Optional glob filter for file names, e.g. *.go"},
		},
		"required":             []string{"pattern"},
		"additionalProperties": false,
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		pattern, _ := args["pattern"].(string)
		base, _ := args["path"].(string)
		globFilter, _ := args["glob"].(string)
		if pattern == "" {
			return "pattern is required", true
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Sprintf("invalid regex: %v", err), true
		}
		abs, err := tc.resolveWspath(base)
		if err != nil {
			return err.Error(), true
		}
		var files []string
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			files = append(files, abs)
		} else {
			_ = filepath.WalkDir(abs, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if d.IsDir() {
					if d.Name() == ".git" || d.Name() == "node_modules" {
						return filepath.SkipDir
					}
					return nil
				}
				if globFilter != "" {
					if ok, _ := doublestar.Match(globFilter, filepath.Base(p)); !ok {
						return nil
					}
				}
				files = append(files, p)
				return nil
			})
		}
		var b strings.Builder
		var n int
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil || !isProbablyText(data) {
				continue
			}
			rel, _ := filepath.Rel(tc.ws.Path, f)
			for i, line := range strings.Split(string(data), "\n") {
				if re.MatchString(line) {
					fmt.Fprintf(&b, "%s:%d:%s\n", rel, i+1, strings.TrimRight(line, "\r"))
					n++
					if n >= 200 {
						b.WriteString("... (truncated at 200 matches)\n")
						return b.String(), false
					}
				}
			}
		}
		if n == 0 {
			return "No matches found", false
		}
		return b.String(), false
	},
}

func isProbablyText(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	limit := len(data)
	if limit > 8000 {
		limit = 8000
	}
	for _, b := range data[:limit] {
		if b < 0x09 {
			return false
		}
	}
	return true
}

// ===== write =====

var toolWrite = toolDef{
	Name: "write",
	Desc: "Write a file to the local filesystem, creating parent directories as needed. Overwrites the whole file; use edit for partial changes. The old content is snapshotted so the turn can be undone.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file_path": map[string]any{"type": "string", "description": "The file to write (workspace-relative or absolute)"},
			"content":   map[string]any{"type": "string", "description": "The full content to write"},
		},
		"required":             []string{"file_path", "content"},
		"additionalProperties": false,
	},
	NeedsPerm: func(args map[string]any) *permAsk {
		p, _ := args["file_path"].(string)
		return &permAsk{Description: "写入文件: " + p, Action: "写文件", Path: p}
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		p, _ := args["file_path"].(string)
		content, _ := args["content"].(string)
		abs, err := tc.resolveWspath(p)
		if err != nil {
			return err.Error(), true
		}
		old, err := os.ReadFile(abs)
		if err == nil {
			if !tc.store.CompleteFileRead(tc.sessionID, abs, old) {
				return fmt.Sprintf("write refused: existing file %s must be read in full and remain unchanged before whole-file replacement. Use view with no offset/limit, then retry.", p), true
			}
			_, _ = tc.store.SaveFileSnapshot(tc.sessionID, abs, string(old))
		} else if !os.IsNotExist(err) {
			return fmt.Sprintf("read %s before write: %v", p, err), true
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return fmt.Sprintf("mkdir: %v", err), true
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			return fmt.Sprintf("write %s: %v", p, err), true
		}
		return "File written successfully.", false
	},
}

// ===== edit =====

var toolEdit = toolDef{
	Name: "edit",
	Desc: "Replace exactly one occurrence of old_string with new_string in a file. old_string must match exactly once (include surrounding context to disambiguate). Fails if not found or ambiguous.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file_path":  map[string]any{"type": "string", "description": "The file to edit"},
			"old_string": map[string]any{"type": "string", "description": "The exact text to replace (must match exactly once)"},
			"new_string": map[string]any{"type": "string", "description": "The replacement text"},
		},
		"required":             []string{"file_path", "old_string", "new_string"},
		"additionalProperties": false,
	},
	NeedsPerm: func(args map[string]any) *permAsk {
		p, _ := args["file_path"].(string)
		return &permAsk{Description: "编辑文件: " + p, Action: "编辑文件", Path: p}
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		p, _ := args["file_path"].(string)
		old, _ := args["old_string"].(string)
		repl, _ := args["new_string"].(string)
		return applyEdit(tc, p, []editPair{{Old: old, New: repl}})
	},
}

type editPair struct{ Old, New string }

// ===== multiedit =====

var toolMultiEdit = toolDef{
	Name: "multiedit",
	Desc: "Apply multiple exact string replacements to one file in order. Each old_string must match exactly once at its turn. If any replacement fails, the file is left in the state reached before that failure.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file_path": map[string]any{"type": "string", "description": "The file to edit"},
			"edits": map[string]any{
				"type":        "array",
				"description": "List of replacements in order",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"old_string": map[string]any{"type": "string"},
						"new_string": map[string]any{"type": "string"},
					},
					"required": []string{"old_string", "new_string"},
				},
			},
		},
		"required":             []string{"file_path", "edits"},
		"additionalProperties": false,
	},
	NeedsPerm: func(args map[string]any) *permAsk {
		p, _ := args["file_path"].(string)
		return &permAsk{Description: "编辑文件: " + p, Action: "编辑文件", Path: p}
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		p, _ := args["file_path"].(string)
		var pairs []editPair
		if raw, ok := args["edits"].([]any); ok {
			for _, e := range raw {
				if em, ok := e.(map[string]any); ok {
					o, _ := em["old_string"].(string)
					n, _ := em["new_string"].(string)
					if o != "" {
						pairs = append(pairs, editPair{Old: o, New: n})
					}
				}
			}
		}
		if len(pairs) == 0 {
			o, oldOK := args["old_string"].(string)
			n, newOK := args["new_string"].(string)
			if oldOK && newOK && o != "" {
				pairs = append(pairs, editPair{Old: o, New: n})
			}
		}
		if p == "" || len(pairs) == 0 {
			fields := make([]string, 0, len(args))
			for key := range args {
				fields = append(fields, key)
			}
			sort.Strings(fields)
			return fmt.Sprintf("multiedit requires file_path and either edits:[{old_string,new_string},...] or old_string/new_string for one edit; received fields: [%s]", strings.Join(fields, ", ")), true
		}
		return applyEdit(tc, p, pairs)
	},
}

// applyEdit 执行一组替换（写前快照，逐个精确匹配）。
func applyEdit(tc *toolCtx, p string, pairs []editPair) (string, bool) {
	abs, err := tc.resolveWspath(p)
	if err != nil {
		return err.Error(), true
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Sprintf("read %s: %v", p, err), true
	}
	content := string(data)
	_, _ = tc.store.SaveFileSnapshot(tc.sessionID, abs, content)
	for i, pair := range pairs {
		count := strings.Count(content, pair.Old)
		switch {
		case count == 0:
			return fmt.Sprintf("old_string not found in %s (edit %d); the file content may have changed. Read the file again and retry with the exact current text.", p, i+1), true
		case count > 1:
			return fmt.Sprintf("old_string matched %d times in %s (edit %d); include more surrounding context to make it unique.", count, p, i+1), true
		default:
			content = strings.Replace(content, pair.Old, pair.New, 1)
		}
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		return fmt.Sprintf("write %s: %v", p, err), true
	}
	return fmt.Sprintf("Applied %d edit(s) to %s.", len(pairs), p), false
}

// ===== bash =====

// bashDenyList 与真实 admAgent 的 bash 拒绝列表语义一致（取证：options.bash_allow_all
// 的描述「Disable the bash command deny-list so privileged and package-manager
// commands (sudo, apt, systemctl, curl, ...) can be executed」）。
var bashDenyPrefixes = []string{
	"sudo ", "sudo\t", "su ", "apt ", "apt-get ", "dnf ", "yum ", "pacman ", "brew ",
	"systemctl ", "service ", "sc ", "reg ", "regedit ", "shutdown ", "reboot ",
	"mkfs", "dd if=", "format ", "diskpart ", "powershell -enc", "curl ", "wget ",
	"ssh ", "scp ", "npm publish", "pip install", "rm -rf /", "rd /s /",
}

var toolBash = toolDef{
	Name: "bash",
	Desc: "Execute a bash/sh command in the workspace directory and return stdout+stderr, exit code and the working directory. Commands run through a POSIX sh interpreter (mvdan/sh) — use POSIX syntax. Long commands should be split or piped through head/tail. A deny-list blocks privileged and package-manager commands (sudo, apt, systemctl, curl, ...) unless bash_allow_all is enabled.\n\n<git>\nFor git: never use interactive modes or `-i`. Always pass commit messages with `-m`. Never modify `git config` (identity, hooks, GPG). Never push, rebase, or create empty commits unless the user explicitly asked. Prefer `git commit -am` when all changes belong to the task.\n</git>",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"command":     map[string]any{"type": "string", "description": "The command to execute"},
			"description": map[string]any{"type": "string", "description": "Short description of what this command does (shown to the user)"},
			"timeout":     map[string]any{"type": "integer", "description": "Timeout in seconds (default 300, max 900)"},
		},
		"required":             []string{"command"},
		"additionalProperties": false,
	},
	NeedsPerm: func(args map[string]any) *permAsk {
		cmd, _ := args["command"].(string)
		if cmd == "" {
			return nil
		}
		// 只读命令免确认（与真实 isSafeReadOnlyCommand 语义一致）
		if isReadOnlyShellCommand(cmd) {
			return nil
		}
		desc, _ := args["description"].(string)
		if desc == "" {
			desc = "执行命令: " + firstLine(cmd, 120)
		} else {
			desc = "执行命令: " + desc
		}
		return &permAsk{Description: desc, Action: "执行命令"}
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		cmd, _ := args["command"].(string)
		if cmd == "" {
			return "command is required", true
		}
		workingDir := ""
		if wd, _ := args["working_dir"].(string); wd != "" {
			abs, err := tc.resolveWspath(wd)
			if err != nil {
				return err.Error(), true
			}
			workingDir = abs
		}
		// 后台执行（与原版文案一致）
		if bg, _ := args["run_in_background"].(bool); bg {
			id, err := tc.ws.jobs.start(tc.ctx, tc.ws, cmd, workingDir)
			if err != nil {
				return err.Error(), true
			}
			return fmt.Sprintf("Background shell started with ID: %s\nUse job_output tool to view output or job_kill to terminate.", id), false
		}
		// 自动转后台（原版 auto_background_after，参数描述与两条文案取自原版二进制）：
		// 显式传参且 >0 才启用；命令超过阈值仍未结束就转入后台 job 并返回 shell ID，阈值内完成按前台返回。
		// 原版缺省值为 60 秒；内嵌缺省不启用（保持前台 timeout / 截断行为不变，见 parity 文档 §5.10 的取舍说明）。
		autoAfter := 0
		if v, ok := numArg(args["auto_background_after"]); ok {
			autoAfter = int(v)
			if autoAfter < 0 {
				autoAfter = 0
			}
		}
		if autoAfter > 0 {
			id, err := tc.ws.jobs.start(tc.ctx, tc.ws, cmd, workingDir)
			if err != nil {
				return err.Error(), true
			}
			job, _ := tc.ws.jobs.get(id)
			select {
			case <-job.done:
				out, _, exit := job.snapshot()
				if exit != 0 {
					out += fmt.Sprintf("\nExit code %d\n", exit)
				}
				return out, exit != 0
			case <-time.After(time.Duration(autoAfter) * time.Second):
				return fmt.Sprintf("Command is taking longer than expected and has been moved to background. Background shell ID: %s\nUse job_output tool to view output or job_kill to terminate.", id), false
			}
		}
		timeout := 300
		if v, ok := numArg(args["timeout"]); ok && int(v) > 0 {
			timeout = int(v)
			if timeout > 900 {
				timeout = 900
			}
		}
		out, exit := runShell(tc.ctx, tc.ws, cmd, time.Duration(timeout)*time.Second)
		return out, exit != 0
	},
}

// isReadOnlyShellCommand 判断只读（免权限）命令。
func isReadOnlyShellCommand(cmd string) bool {
	c := strings.TrimSpace(cmd)
	// 剥掉一层括号
	for strings.HasPrefix(c, "(") && strings.HasSuffix(c, ")") {
		c = strings.TrimSpace(c[1 : len(c)-1])
	}
	for _, p := range strings.Split(c, "&&") {
		p = strings.TrimSpace(p)
		p = strings.TrimSuffix(p, ";")
		if p == "" {
			continue
		}
		if !isReadOnlyOne(p) {
			return false
		}
	}
	return true
}

func isReadOnlyOne(p string) bool {
	p = strings.TrimSpace(p)
	lower := strings.ToLower(p)
	readOnly := []string{
		"git status", "git diff", "git log", "git show", "git branch", "git rev-parse",
		"git ls-files", "git remote", "git tag", "git shortlog", "git describe", "git blame",
		"ls", "dir", "pwd", "echo", "cat", "type", "head", "tail", "wc", "find", "grep",
		"whoami", "hostname", "date", "env", "printenv", "which", "where", "node --version",
		"go version", "python --version", "python3 --version", "rg", "sort", "uniq", "diff", "true",
	}
	for _, r := range readOnly {
		if lower == r || strings.HasPrefix(lower, r+" ") {
			return true
		}
	}
	return false
}

func firstLine(s string, n int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > n {
		s = s[:n]
	}
	return s
}

// runShell 用 mvdan/sh 执行命令（与真实 admAgent 同引擎，输出形态一致）。
func runShell(ctx context.Context, ws *workspace, command string, timeout time.Duration) (string, int) {
	parser := syntax.NewParser(syntax.KeepComments(false))
	file, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		return fmt.Sprintf("parse error: %v", err), 1
	}
	var buf bytes.Buffer
	runner, err := interp.New(
		interp.Dir(ws.Path),
		interp.StdIO(strings.NewReader(""), &buf, &buf),
		interp.Env(expand.ListEnviron(envList(ws)...)),
		interp.OpenHandler(openHandler),
	)
	if err != nil {
		return fmt.Sprintf("runner error: %v", err), 1
	}
	ctxT, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runner.Run(ctxT, file) }()
	select {
	case err := <-done:
		exit := 0
		if err != nil {
			exit = 1
			if ee, ok := interp.IsExitStatus(err); ok {
				exit = int(ee)
			} else if ctxT.Err() == context.DeadlineExceeded {
				fmt.Fprintf(&buf, "\ncommand timed out after %s\n", timeout)
				exit = 124
			} else {
				fmt.Fprintf(&buf, "\n%v\n", err)
			}
		}
		out := buf.String()
		if len(out) > 128<<10 {
			out = out[:128<<10] + "\n... (output truncated)"
		}
		if exit != 0 {
			out += fmt.Sprintf("\nExit code %d\n", exit)
		}
		return out, exit
	case <-ctxT.Done():
		return fmt.Sprintf("command timed out after %s\n", timeout), 124
	}
}

// envList 构造 shell 环境（继承 + 工作区 env）。
func envList(ws *workspace) []string {
	env := os.Environ()
	env = append(env, ws.Env...)
	return env
}

// openHandler 支持 sh 重定向打开文件；写模式限制在工作目录内。
func openHandler(ctx context.Context, name string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
	if flag&(os.O_CREATE|os.O_WRONLY|os.O_RDWR) != 0 {
		wd := interp.HandlerCtx(ctx).Dir
		abs := name
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(wd, name)
		}
		abs = filepath.Clean(abs)
		if rel, err := filepath.Rel(wd, abs); err != nil || strings.HasPrefix(rel, "..") {
			// 临时目录放行（sh 的 mktemp 等会写到 TMPDIR）
			if tmp := os.TempDir(); tmp != "" {
				if rel, err := filepath.Rel(tmp, abs); err == nil && !strings.HasPrefix(rel, "..") {
					return os.OpenFile(abs, flag, perm)
				}
			}
			return nil, fmt.Errorf("path escapes workspace: %s", name)
		}
	}
	return os.OpenFile(name, flag, perm)
}

// ===== fetch =====

var toolFetch = toolDef{
	Name: "fetch",
	Desc: "Fetch content from a URL and return it as text or markdown (default). HTML is converted to a readable text form; binary content is rejected. Max 64KB.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url":     map[string]any{"type": "string", "description": "The URL to fetch"},
			"format":  map[string]any{"type": "string", "description": "Output format: text, markdown or html", "default": "markdown"},
			"timeout": map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 30)"},
		},
		"required":             []string{"url"},
		"additionalProperties": false,
	},
	NeedsPerm: func(args map[string]any) *permAsk {
		u, _ := args["url"].(string)
		return &permAsk{Description: "访问网络: " + u, Action: "访问 URL"}
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		u, _ := args["url"].(string)
		timeout := 30
		if v, ok := numArg(args["timeout"]); ok && int(v) > 0 {
			timeout = int(v)
		}
		ctxT, cancel := context.WithTimeout(tc.ctx, time.Duration(timeout)*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctxT, "GET", u, nil)
		if err != nil {
			return err.Error(), true
		}
		req.Header.Set("User-Agent", "admAgent-embedded/0.1 (+local)")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return fmt.Sprintf("fetch %s: %v", u, err), true
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
		if err != nil {
			return fmt.Sprintf("read body: %v", err), true
		}
		ct := resp.Header.Get("Content-Type")
		out := string(data)
		if strings.Contains(ct, "html") {
			out = htmlToText(out)
		}
		if len(out) > 64<<10 {
			out = out[:64<<10] + "\n... (truncated)"
		}
		return out, false
	},
}

// htmlToText 粗粒度 HTML → 文本（去脚本样式标签、标签本体、压缩空行）。
func htmlToText(s string) string {
	re := regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	s = re.ReplaceAllString(s, "")
	re = regexp.MustCompile(`(?s)<[^>]+>`)
	s = re.ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	return s
}

// ===== download =====

var toolDownload = toolDef{
	Name: "download",
	Desc: "Download a URL to a local file in the workspace. Returns the saved path and byte count.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url":       map[string]any{"type": "string", "description": "The URL to download from"},
			"file_path": map[string]any{"type": "string", "description": "The local file path where the downloaded content should be saved"},
			"timeout":   map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 120)"},
		},
		"required":             []string{"url", "file_path"},
		"additionalProperties": false,
	},
	NeedsPerm: func(args map[string]any) *permAsk {
		u, _ := args["url"].(string)
		p, _ := args["file_path"].(string)
		return &permAsk{Description: "下载 " + u + " → " + p, Action: "下载文件", Path: p}
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		u, _ := args["url"].(string)
		p, _ := args["file_path"].(string)
		abs, err := tc.resolveWspath(p)
		if err != nil {
			return err.Error(), true
		}
		timeout := 120
		if v, ok := numArg(args["timeout"]); ok && int(v) > 0 {
			timeout = int(v)
		}
		ctxT, cancel := context.WithTimeout(tc.ctx, time.Duration(timeout)*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctxT, "GET", u, nil)
		if err != nil {
			return err.Error(), true
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return fmt.Sprintf("download %s: %v", u, err), true
		}
		defer resp.Body.Close()
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return err.Error(), true
		}
		f, err := os.Create(abs)
		if err != nil {
			return err.Error(), true
		}
		defer f.Close()
		n, err := io.Copy(f, resp.Body)
		if err != nil {
			return fmt.Sprintf("download: %v", err), true
		}
		return fmt.Sprintf("Downloaded %d bytes to %s", n, p), false
	},
}

// ===== todos =====

var toolTodos = toolDef{
	Name: "todos",
	Desc: "Update the session todo list. Send the FULL updated list every time (not a delta). Mark items completed as soon as they are done. Status: pending | in_progress | completed | cancelled.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"todos": map[string]any{
				"type":        "array",
				"description": "The updated todo list",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"content":     map[string]any{"type": "string"},
						"status":      map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed", "cancelled"}},
						"active_form": map[string]any{"type": "string", "description": "Present-progressive description shown while in_progress"},
					},
					"required": []string{"content", "status"},
				},
			},
		},
		"required":             []string{"todos"},
		"additionalProperties": false,
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		raw, _ := args["todos"].([]any)
		todos := make([]Todo, 0, len(raw))
		for _, e := range raw {
			if em, ok := e.(map[string]any); ok {
				t := Todo{}
				t.Content, _ = em["content"].(string)
				t.Status, _ = em["status"].(string)
				t.ActiveForm, _ = em["active_form"].(string)
				if t.Status == "" {
					t.Status = "pending"
				}
				todos = append(todos, t)
			}
		}
		if tc.updateTodos != nil {
			tc.updateTodos(todos)
		}
		return fmt.Sprintf("Updated session todos (%d items).", len(todos)), false
	},
}

// ===== admAgent_logs（读内嵌 server JSONL 日志） =====

var toolAdmAgentLogs = toolDef{
	Name: "admAgent_logs",
	Desc: "Query structured JSONL logs for server or desktop diagnostics. Supports source (server or desktop), level, session_id and turn filters. Log messages are redacted and each response is bounded.",
	Params: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"lines":      map[string]any{"type": "integer", "description": "Maximum records (default 200, max 1000)"},
			"source":     map[string]any{"type": "string", "description": "Optional log source: server or desktop"},
			"level":      map[string]any{"type": "string", "description": "Optional log level: DEBUG, INFO, WARN, ERROR"},
			"session_id": map[string]any{"type": "string", "description": "Optional session ID filter"},
			"turn":       map[string]any{"type": "integer", "description": "Optional turn/step filter"},
		},
		"required":             []string{},
		"additionalProperties": false,
	},
	Run: func(tc *toolCtx, args map[string]any) (string, bool) {
		max := 200
		if value, ok := numArg(args["lines"]); ok && int(value) > 0 {
			max = int(value)
		}
		source, _ := args["source"].(string)
		level, _ := args["level"].(string)
		sessionID, _ := args["session_id"].(string)
		turn := 0
		if value, ok := numArg(args["turn"]); ok {
			turn = int(value)
		}
		paths := ServerLogPaths()
		if strings.EqualFold(source, "desktop") {
			paths = DesktopLogPaths()
		}
		records, err := readServerLogRecords(paths, max, source, level, sessionID, turn)
		if err != nil {
			return fmt.Sprintf("read log: %v", err), true
		}
		if len(records) == 0 {
			return "No matching log records.", false
		}
		data, err := json.MarshalIndent(records, "", "  ")
		if err != nil {
			return fmt.Sprintf("encode log records: %v", err), true
		}
		if len(data) > 48<<10 {
			data = data[:48<<10]
			data = append(data, []byte("\n... (truncated)")...)
		}
		return string(data), false
	},
}

// numArg 从 map 里宽松读取数字参数。
func numArg(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// _ 保证 exec 引用（openHandler 的备选实现曾使用）。
var _ = exec.Command
