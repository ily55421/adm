package main

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// 剪贴板访问走系统自带工具：Windows 用 PowerShell，macOS 用 pbcopy/pbpaste，
// Linux 用 xclip。只读/写文本与文件路径列表，不接触二进制图片。

func readClipboardText() (any, error) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", "Get-Clipboard -Raw")
	case "darwin":
		cmd = exec.Command("pbpaste")
	default:
		cmd = exec.Command("xclip", "-selection", "clipboard", "-o")
	}
	configureChildProcess(cmd)
	output, err := cmd.Output()
	if err != nil {
		// 剪贴板为空或工具缺失都不应让粘贴整体失败。
		return "", nil
	}
	return string(output), nil
}

func writeClipboardText(text string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", "$input | Set-Clipboard")
	case "darwin":
		cmd = exec.Command("pbcopy")
	default:
		cmd = exec.Command("xclip", "-selection", "clipboard")
	}
	configureChildProcess(cmd)
	cmd.Stdin = strings.NewReader(text)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("写入剪贴板失败: %w", err)
	}
	return nil
}

// readClipboardFiles 返回剪贴板里的文件路径列表；无文件时返回空切片。
func readClipboardFiles() []string {
	paths := []string{}
	if runtime.GOOS != "windows" {
		return paths
	}
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"Get-Clipboard -Format FileDropList | ForEach-Object { $_.FullName }")
	configureChildProcess(cmd)
	output, err := cmd.Output()
	if err != nil {
		return paths
	}
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) != "" {
			paths = append(paths, line)
		}
	}
	return paths
}
