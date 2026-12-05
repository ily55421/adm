package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

type managedChild struct {
	cmd     *exec.Cmd
	done    chan struct{}
	mu      sync.Mutex
	waitErr error
	log     *os.File
}

func startManagedServer(binaryPath, workDir, globalDataDir, logDir, desktopLog string) (*managedChild, error) {
	pipePath, err := defaultPipePath()
	if err != nil {
		return nil, fmt.Errorf("解析 Agent IPC 地址失败：%w", err)
	}
	if err := os.MkdirAll(globalDataDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建 Agent 数据目录失败：%w", err)
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建 Agent 日志目录失败：%w", err)
	}
	logFile, err := os.OpenFile(filepath.Join(logDir, "adm-server.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("打开 Agent 服务日志失败：%w", err)
	}
	cmd := exec.Command(binaryPath, "server", "--cwd", workDir)
	cmd.Env = append(os.Environ(),
		"ADMAGENT_PIPE="+pipePath,
		"ADMAGENT_GLOBAL_DATA="+globalDataDir,
		"ADMAGENT_LOG_DIR="+logDir,
		"ADMAGENT_DESKTOP_LOG="+desktopLog,
	)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	configureChildProcess(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("启动 Agent 服务失败：%w", err)
	}
	child := &managedChild{cmd: cmd, done: make(chan struct{}), log: logFile}
	go func() {
		err := cmd.Wait()
		child.mu.Lock()
		child.waitErr = err
		child.mu.Unlock()
		_ = logFile.Close()
		close(child.done)
	}()
	return child, nil
}

func (c *managedChild) pid() int {
	if c == nil || c.cmd == nil || c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

func (c *managedChild) alive() bool {
	if c == nil {
		return false
	}
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

func (c *managedChild) stop(timeout time.Duration) error {
	if c == nil || !c.alive() {
		return nil
	}
	if err := terminateChild(c.cmd); err != nil {
		return fmt.Errorf("停止 Agent 服务进程树失败：%w", err)
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-c.done:
		return nil
	case <-timer.C:
		if err := killChild(c.cmd); err != nil {
			return fmt.Errorf("Agent 服务强制退出失败：%w", err)
		}
		select {
		case <-c.done:
			return nil
		case <-time.After(3 * time.Second):
			return fmt.Errorf("等待 Agent 服务退出超时")
		}
	}
}
