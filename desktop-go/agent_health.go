package main

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"time"
)

func probeAgentHealth(timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := dialAgentPipe(ctx)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := fmt.Fprint(conn, "GET /v1/health HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		return false
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return false
	}
	parts := strings.Fields(line)
	return len(parts) >= 2 && strings.HasPrefix(parts[0], "HTTP/") && parts[1] == "200"
}

func waitForAgentHealth(child *managedChild, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !child.alive() {
			return fmt.Errorf("Agent server 进程在健康检查通过前退出，请查看 Agent 服务日志")
		}
		if probeAgentHealth(500 * time.Millisecond) {
			return nil
		}
		select {
		case <-child.done:
			return fmt.Errorf("Agent server 进程在健康检查通过前退出，请查看 Agent 服务日志")
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("等待 Agent server 健康检查超时（%s）", timeout)
}
