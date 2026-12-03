//go:build windows

package server

import (
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
)

// netListener 是监听器的别名（Windows 为命名管道，其他平台为 net.Listener）。
type netListener = net.Listener

// listenPipe 在 Windows 命名管道上监听（与真实 admAgent 相同的传输形态）。
// PipeConfig 采用默认安全描述符（本用户访问），消息模式关闭以兼容 HTTP 分块。
func listenPipe(pipePath string) (netListener, error) {
	ln, err := winio.ListenPipe(pipePath, &winio.PipeConfig{
		MessageMode:      false,
		InputBufferSize:  1 << 20,
		OutputBufferSize: 1 << 20,
	})
	if err != nil {
		return nil, fmt.Errorf("监听命名管道 %s 失败: %w", pipePath, err)
	}
	return ln, nil
}
