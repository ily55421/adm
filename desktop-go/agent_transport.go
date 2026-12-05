package main

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
)

func defaultPipePath() (string, error) {
	if runtime.GOOS == "windows" {
		current, err := user.Current()
		if err != nil {
			return "", err
		}
		// Windows Go user.Current().Uid 返回当前用户的 SID，与桌面端命名管道契约相同。
		return `\\.\pipe\admxAgent-` + current.Uid + isolatedInstanceSuffix() + ".sock", nil
	}
	uid := fmt.Sprint(os.Getuid())
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	path := filepath.Join(dir, "admxAgent-"+uid+".sock")
	if runtime.GOOS == "darwin" && len(path) > 104 {
		path = filepath.Join("/tmp", "admxAgent-"+uid+".sock")
	}
	return path, nil
}

func agentConfigDir() string {
	if runtime.GOOS == "windows" {
		root := os.Getenv("LOCALAPPDATA")
		if root == "" {
			root, _ = os.UserHomeDir()
			root = filepath.Join(root, "AppData", "Local")
		}
		return filepath.Join(root, "admAgent")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "admAgent")
}
