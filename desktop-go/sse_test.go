package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"strings"
	"testing"
	"time"
)

// 服务端用 chunked 推送 SSE：事件正文被切到多个 chunk 时仍必须完整解析。
// 这条测试直接锁住“界面永远停在正在工作”的回归——不一致的解析会把 JSON 截断。
func TestReadSSEStreamAcrossChunkBoundary(t *testing.T) {
	payload := `{"type":"message","payload":{"type":"updated","payload":{"id":"m1","content":"` +
		strings.Repeat("x", 5000) + `"}}}`
	var raw bytes.Buffer
	writer := httputil.NewChunkedWriter(&raw)
	chunks := []string{
		"data: " + payload[:10],
		payload[10:3000],
		payload[3000:],
		"\n\n",
	}
	for _, chunk := range chunks {
		if _, err := writer.Write([]byte(chunk)); err != nil {
			t.Fatalf("写入 chunk 失败: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("关闭 chunked writer 失败: %v", err)
	}

	var got []string
	decoded := httputil.NewChunkedReader(&raw)
	if err := readSSEStream(context.Background(), decoded, func(p []byte) { got = append(got, string(p)) }, nil); !errors.Is(err, io.EOF) {
		t.Fatalf("readSSEStream 应返回 EOF，实际: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("应收到 1 条事件，实际 %d 条", len(got))
	}
	if got[0] != payload {
		t.Fatalf("事件被截断：实际长度 %d，期望 %d", len(got[0]), len(payload))
	}
}

func TestReadSSEStreamIgnoresHeartbeat(t *testing.T) {
	var raw bytes.Buffer
	writer := httputil.NewChunkedWriter(&raw)
	_, _ = writer.Write([]byte(": ping\n\n"))
	_, _ = writer.Write([]byte("event: message\nid: 1\ndata: {\"type\":\"run_complete\"}\n\n"))
	_ = writer.Close()

	var got []string
	if err := readSSEStream(context.Background(), httputil.NewChunkedReader(&raw), func(p []byte) { got = append(got, string(p)) }, nil); !errors.Is(err, io.EOF) {
		t.Fatalf("readSSEStream 应返回 EOF，实际: %v", err)
	}
	if len(got) != 1 || got[0] != `{"type":"run_complete"}` {
		t.Fatalf("心跳应被忽略、只保留 data 行，实际 %v", got)
	}
}

// 走真实 HTTP 连接验证 subscribeWorkspaceEvents 使用的解析路径：
// 裸请求 → http.ReadResponse（自动解 chunked）→ readSSEStream。
func TestChunkedSSEResponseParses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("测试服务器不支持 flush")
			return
		}
		_, _ = w.Write([]byte(": ping\n\n"))
		flusher.Flush()
		_, _ = w.Write([]byte("data: {\"type\":\"run_complete\"}\n\n"))
		flusher.Flush()
	}))
	defer server.Close()

	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatalf("连接测试服务器失败: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("设置测试连接截止时间失败: %v", err)
	}
	if _, err := fmt.Fprintf(conn, "GET /events HTTP/1.1\r\nHost: localhost\r\nAccept: text/event-stream\r\nConnection: keep-alive\r\n\r\n"); err != nil {
		t.Fatalf("发送订阅请求失败: %v", err)
	}

	response, err := http.ReadResponse(bufio.NewReaderSize(conn, 64*1024), nil)
	if err != nil {
		t.Fatalf("读取响应失败: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("状态码 %d，期望 200", response.StatusCode)
	}
	if len(response.TransferEncoding) == 0 || response.TransferEncoding[0] != "chunked" {
		t.Fatalf("测试未覆盖 chunked 场景，TransferEncoding=%v", response.TransferEncoding)
	}

	var got []string
	if err := readSSEStream(context.Background(), response.Body, func(p []byte) { got = append(got, string(p)) }, nil); !errors.Is(err, io.EOF) {
		t.Fatalf("readSSEStream 应返回 EOF，实际: %v", err)
	}
	if len(got) != 1 || got[0] != `{"type":"run_complete"}` {
		t.Fatalf("chunked SSE 解析结果错误: %v", got)
	}
}

// TestSubscribeWorkspaceEventsLive 走真实命名管道验证订阅路径：在临时工作区
// 创建一个会话，确认 Go 层能收到该事件（覆盖 chunked 解码 + 逐行解析）。
// 只在设置 ADMX_LIVE_SSE=1 时运行；默认跳过，不触碰用户现有会话。
func TestSubscribeWorkspaceEventsLive(t *testing.T) {
	if os.Getenv("ADMX_LIVE_SSE") == "" {
		t.Skip("设置 ADMX_LIVE_SSE=1 后再跑真实管道订阅验证")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	clientID := "3f2504e0-4f89-11d3-9a0c-0305e82c3301"
	dir := t.TempDir()
	created, err := agentJSON(ctx, "POST", "/v1/workspaces", map[string]any{"path": dir, "client_id": clientID})
	if err != nil {
		t.Fatalf("创建工作区失败: %v", err)
	}
	var workspace workspaceSummary
	if err := json.Unmarshal(created, &workspace); err != nil || workspace.ID == "" {
		t.Fatalf("创建工作区响应异常: %v / %s", err, string(created))
	}
	defer func() {
		_, _ = agentJSON(context.Background(), "DELETE", "/v1/workspaces/"+workspace.ID+"?client_id="+clientID, nil)
	}()

	events := make(chan string, 64)
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- subscribeWorkspaceEvents(ctx, workspace.ID, clientID, func(payload []byte) {
			select {
			case events <- string(payload):
			default:
			}
		}, func() { close(ready) })
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("订阅就绪前已结束: %v", err)
	case <-ctx.Done():
		t.Fatalf("等待订阅就绪失败: %v", ctx.Err())
	}

	if _, err := agentJSON(ctx, "POST", "/v1/workspaces/"+workspace.ID+"/sessions", map[string]any{"title": "live-sse-probe"}); err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}

	deadline := time.After(10 * time.Second)
	received := 0
	for {
		select {
		case payload := <-events:
			received++
			if strings.Contains(payload, "session") {
				t.Logf("收到 %d 条事件，首条匹配 session：%s", received, truncateForLog(payload))
				return
			}
		case <-deadline:
			t.Fatalf("10 秒内未收到 session 事件（已收到 %d 条）", received)
		}
	}
}
