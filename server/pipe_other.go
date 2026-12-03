//go:build !windows

package server

import (
	"fmt"
	"net"
)

// netListener 是监听器的别名（Windows 为命名管道，其他平台为 net.Listener）。
type netListener = net.Listener

// listenPipe 在非 Windows 平台退化为 Unix socket（与真实 admAgent 的
// unix:///tmp/admAgent-<uid>.sock 传输形态一致）。
func listenPipe(pipePath string) (netListener, error) {
	ln, err := net.Listen("unix", pipePath)
	if err != nil {
		return nil, fmt.Errorf("监听 %s 失败: %w", pipePath, err)
	}
	return ln, nil
}
