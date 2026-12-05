package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// 与桌面端一致：单个附件上限 20MB。
const maxAttachmentBytes = 20 * 1024 * 1024

func init() {
	registerTauriCommand("read_attachment_file", readAttachmentFile)
	registerTauriCommand("save_attachment_file", saveAttachmentFile)
	registerTauriCommand("is_directory", func(_ *App, in invokeArgs) (any, error) {
		info, err := os.Stat(in.str("path"))
		return err == nil && info.IsDir(), nil
	})
	registerTauriCommand("check_git_repo", checkGitRepo)
}

// readAttachmentFile 读取文件并返回 base64 内容，供前端预览/发送。
func readAttachmentFile(_ *App, in invokeArgs) (any, error) {
	path := in.str("path")
	if path == "" {
		return nil, fmt.Errorf("缺少文件路径")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("读取文件失败: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("不是文件: %s", path)
	}
	if info.Size() > maxAttachmentBytes {
		return nil, fmt.Errorf("文件过大: %s (最大 20MB)", path)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取文件失败: %w", err)
	}
	return map[string]any{
		"name":   filepath.Base(path),
		"base64": base64.StdEncoding.EncodeToString(payload),
	}, nil
}

// saveAttachmentFile 把前端 base64 附件落盘到附件目录并返回绝对路径。
func saveAttachmentFile(a *App, in invokeArgs) (any, error) {
	name := in.str("file_name")
	if name == "" {
		name = in.str("fileName")
	}
	encoded := in.str("base64_content")
	if encoded == "" {
		encoded = in.str("base64Content")
	}
	if encoded == "" {
		return nil, fmt.Errorf("附件内容为空")
	}
	payload, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("附件 base64 解码失败: %w", err)
	}
	safe := sanitizeFileName(name)
	a.mu.Lock()
	dir := filepath.Join(a.dataDir, "attachments")
	a.mu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建附件目录失败: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%d_%s", time.Now().UnixMilli(), safe))
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		return nil, fmt.Errorf("写入附件文件失败: %w", err)
	}
	return path, nil
}

// sanitizeFileName 只保留字母数字、点、下划线与连字符，防止路径穿越。
func sanitizeFileName(name string) string {
	var builder strings.Builder
	for _, r := range filepath.Base(name) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '.', r == '_', r == '-', r == ' ':
			builder.WriteRune(r)
		default:
			builder.WriteRune('_')
		}
	}
	result := strings.TrimSpace(builder.String())
	if result == "" || result == "." || result == ".." {
		return "attachment"
	}
	return result
}

// checkGitRepo 判断工作目录是否在 git 仓库内，供撤销能力提示使用。
func checkGitRepo(_ *App, in invokeArgs) (any, error) {
	path := in.str("path")
	result := map[string]any{"git_installed": true, "is_repo": false}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return result, nil
	}
	cmd := exec.Command("git", "rev-parse", "--is-inside-work-tree")
	cmd.Dir = path
	configureChildProcess(cmd)
	output, err := cmd.Output()
	if err != nil {
		if _, ok := err.(*exec.Error); ok {
			result["git_installed"] = false
		}
		return result, nil
	}
	result["is_repo"] = strings.TrimSpace(string(output)) == "true"
	return result, nil
}

func init() {
	registerTauriCommand("read_clipboard_files", func(_ *App, _ invokeArgs) (any, error) {
		return readClipboardFiles(), nil
	})
	registerTauriCommand("clipboard_read_text", func(_ *App, _ invokeArgs) (any, error) {
		return readClipboardText()
	})
	registerTauriCommand("clipboard_write_text", func(_ *App, in invokeArgs) (any, error) {
		return nil, writeClipboardText(in.str("text"))
	})
}

func init() {
	registerTauriCommand("plugin:opener|open_url", func(_ *App, in invokeArgs) (any, error) {
		return nil, openExternal(in.str("url"))
	})
	registerTauriCommand("plugin:opener|reveal_item_in_dir", func(_ *App, in invokeArgs) (any, error) {
		return nil, revealInFolder(in.str("path"))
	})
	registerTauriCommand("open_workdir_folder", func(_ *App, in invokeArgs) (any, error) {
		return nil, openFolder(in.str("path"))
	})
	registerTauriCommand("open_debug_log_dir", func(a *App, _ invokeArgs) (any, error) {
		a.mu.Lock()
		dir := a.dataDir
		a.mu.Unlock()
		return nil, openFolder(dir)
	})
	registerTauriCommand("open_server_log", func(a *App, _ invokeArgs) (any, error) {
		a.mu.Lock()
		path := filepath.Join(a.logDir, "adm-server.jsonl")
		a.mu.Unlock()
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("服务端日志尚不存在")
		}
		return nil, openFolder(path)
	})
}

func init() {
	registerTauriCommand("pick_workdir_folder", func(a *App, _ invokeArgs) (any, error) {
		if a.ctx == nil {
			return nil, fmt.Errorf("桌面宿主尚未就绪")
		}
		return wailsruntime.OpenDirectoryDialog(a.ctx, wailsruntime.OpenDialogOptions{Title: "选择工作目录"})
	})
	registerTauriCommand("plugin:dialog|open", func(a *App, _ invokeArgs) (any, error) {
		if a.ctx == nil {
			return nil, fmt.Errorf("桌面宿主尚未就绪")
		}
		return wailsruntime.OpenFileDialog(a.ctx, wailsruntime.OpenDialogOptions{Title: "选择文件"})
	})
}

// openExternal 只允许 http(s) 链接，避免远端数据注入其它协议。
func openExternal(rawURL string) error {
	url := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(strings.ToLower(url), "http://") && !strings.HasPrefix(strings.ToLower(url), "https://") {
		return fmt.Errorf("拒绝打开非 http(s) 链接: %s", url)
	}
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}

// openFolder 在系统文件管理器中打开目录或定位文件。
func openFolder(path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("缺少目录路径")
	}
	switch runtime.GOOS {
	case "windows":
		return exec.Command("explorer.exe", path).Start()
	case "darwin":
		return exec.Command("open", "-R", path).Start()
	default:
		return exec.Command("xdg-open", filepath.Dir(path)).Start()
	}
}

// revealInFolder 在文件管理器中选中目标文件。
func revealInFolder(path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("缺少目标路径")
	}
	if runtime.GOOS == "windows" {
		return exec.Command("explorer.exe", "/select,", path).Start()
	}
	return openFolder(path)
}

func init() {
	registerTauriCommand("agent_debug_log", func(a *App, in invokeArgs) (any, error) {
		return nil, a.appendDebugLog(in.str("line"))
	})
	registerTauriCommand("set_debug_logging", func(a *App, in invokeArgs) (any, error) {
		return nil, a.setDebugLogging(in.boolValue("enabled"))
	})
	registerTauriCommand("clear_all_logs", func(a *App, _ invokeArgs) (any, error) {
		a.mu.Lock()
		paths := []string{a.logFile, filepath.Join(a.logDir, "adm-server.jsonl")}
		a.mu.Unlock()
		for _, path := range paths {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return nil, fmt.Errorf("清理日志失败: %w", err)
			}
		}
		return nil, nil
	})
	registerTauriCommand("export_diagnostics", func(a *App, in invokeArgs) (any, error) {
		if a.ctx == nil {
			return nil, fmt.Errorf("桌面宿主尚未就绪")
		}
		path, err := wailsruntime.SaveFileDialog(a.ctx, wailsruntime.SaveDialogOptions{
			Title:           "导出诊断日志",
			DefaultFilename: "admx-diagnostics.jsonl",
		})
		if err != nil || path == "" {
			return "", nil
		}
		a.mu.Lock()
		source := a.logFile
		a.mu.Unlock()
		payload, err := os.ReadFile(source)
		if err != nil {
			return nil, fmt.Errorf("读取诊断日志失败: %w", err)
		}
		if err := os.WriteFile(path, payload, 0o600); err != nil {
			return nil, fmt.Errorf("写入诊断日志失败: %w", err)
		}
		return path, nil
	})
}

// appendDebugLog 按类型标记追加一行 JSONL 调试日志。
func (a *App) appendDebugLog(line string) error {
	if strings.TrimSpace(line) == "" {
		return nil
	}
	a.mu.Lock()
	path := a.logFile
	enabled := a.debugLogging
	a.mu.Unlock()
	if !enabled {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	entry := fmt.Sprintf("{\"timestamp\":%q,\"source\":\"desktop\",\"level\":\"DEBUG\",\"message\":%q}\n",
		time.Now().UTC().Format(time.RFC3339Nano), line)
	_, err = file.WriteString(entry)
	return err
}

// setDebugLogging 开关调试日志；关闭时不删除已有日志。
func (a *App) setDebugLogging(enabled bool) error {
	a.mu.Lock()
	a.debugLogging = enabled
	a.mu.Unlock()
	return nil
}
