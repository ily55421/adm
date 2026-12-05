package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// agentHTTPRequest 通过本地命名管道/Unix socket 向 Agent server 发送一次 HTTP 请求。
// 返回 HTTP 状态码与已解压的响应体；非 2xx 由调用方决定如何转成错误消息。
func agentHTTPRequest(ctx context.Context, method, path string, body []byte, contentType string) (int, []byte, error) {
	conn, err := dialAgentPipe(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("连接本地 Agent 服务失败: %w", err)
	}
	defer conn.Close()

	deadline := time.Now().Add(10 * time.Minute)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)

	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	var request bytes.Buffer
	fmt.Fprintf(&request, "%s %s HTTP/1.1\r\n", method, path)
	request.WriteString("Host: localhost\r\nAccept: application/json\r\nConnection: close\r\n")
	if len(body) > 0 {
		if contentType == "" {
			contentType = "application/json"
		}
		fmt.Fprintf(&request, "Content-Type: %s\r\nContent-Length: %d\r\n", contentType, len(body))
	}
	request.WriteString("\r\n")
	request.Write(body)
	if _, err := conn.Write(request.Bytes()); err != nil {
		return 0, nil, fmt.Errorf("发送 Agent 请求失败: %w", err)
	}

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0, nil, fmt.Errorf("读取 Agent 响应失败: %w", err)
	}
	defer resp.Body.Close()

	var reader io.Reader = resp.Body
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return resp.StatusCode, nil, fmt.Errorf("解压 Agent 响应失败: %w", err)
		}
		defer gz.Close()
		reader = gz
	}
	payload, err := io.ReadAll(reader)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("读取 Agent 响应正文失败: %w", err)
	}
	return resp.StatusCode, payload, nil
}

// agentJSON 发送请求并把 2xx 响应解析为 JSON；失败时尽量还原服务端错误正文。
func agentJSON(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var payload []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = encoded
	}
	status, response, err := agentHTTPRequest(ctx, method, path, payload, "")
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("%s", serverErrorMessage(status, response))
	}
	if len(bytes.TrimSpace(response)) == 0 {
		return json.RawMessage("null"), nil
	}
	if !json.Valid(response) {
		return nil, nil
	}
	return json.RawMessage(response), nil
}

// serverErrorMessage 把服务端错误正文整理成与桌面端一致的字符串。
func serverErrorMessage(status int, body []byte) string {
	var envelope struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	text := strings.TrimSpace(string(body))
	if json.Unmarshal(body, &envelope) == nil {
		if envelope.Error != "" {
			return envelope.Error
		}
		if envelope.Message != "" {
			return envelope.Message
		}
	}
	if text == "" {
		return fmt.Sprintf("Agent 服务返回 HTTP %d", status)
	}
	if len(text) > 800 {
		text = text[:800]
	}
	return fmt.Sprintf("Agent 服务返回 HTTP %d: %s", status, text)
}

// subscribeWorkspaceEvents 订阅工作区 SSE，把每条事件回调给 emit。
// 该函数阻塞到流结束或 ctx 取消；调用方通常放在 goroutine 里。
func subscribeWorkspaceEvents(ctx context.Context, workspaceID, clientID string, emit func(payload []byte), onError func(error)) error {
	conn, err := dialAgentPipe(ctx)
	if err != nil {
		return fmt.Errorf("连接本地 Agent 服务失败: %w", err)
	}
	defer conn.Close()
	// SSE 是长连接：不设读超时，由 ctx 取消或连接关闭结束。
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	path := fmt.Sprintf("/v1/workspaces/%s/events?client_id=%s", workspaceID, clientID)
	var request bytes.Buffer
	fmt.Fprintf(&request, "GET %s HTTP/1.1\r\n", path)
	request.WriteString("Host: localhost\r\nAccept: text/event-stream\r\nCache-Control: no-cache\r\nConnection: keep-alive\r\n\r\n")
	if _, err := conn.Write(request.Bytes()); err != nil {
		return fmt.Errorf("订阅 Agent 事件失败: %w", err)
	}

	// 服务端用 Transfer-Encoding: chunked 推送 SSE。必须交给标准库解码响应体，
	// 否则 chunk 长度行会夹在 "data:" 与 JSON 正文之间，长事件被切断后整条丢失，
	// 界面就表现为服务端已完成、前端永远停在“正在工作”。
	response, err := http.ReadResponse(bufio.NewReaderSize(conn, 64*1024), nil)
	if err != nil {
		return fmt.Errorf("读取事件流响应失败: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("订阅事件流被拒绝: HTTP %d", response.StatusCode)
	}
	return readSSEStream(ctx, bufio.NewReaderSize(response.Body, 64*1024), emit, onError)
}

// readSSEStream 解析已解码的 SSE 字节流：只取 data: 行，忽略 ": ping" 心跳与
// event:/id:/retry: 字段。传入的 body 必须是**已完成 chunked 解码**的流
// （http.Response.Body 或 httputil.NewChunkedReader），否则 chunk 长度行会夹在
// "data:" 与 JSON 正文之间，长事件被切断后整条丢失。
func readSSEStream(ctx context.Context, body io.Reader, emit func(payload []byte), onError func(error)) error {
	reader := bufio.NewReaderSize(body, 64*1024)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			if onError != nil {
				onError(err)
			}
			return err
		}
		line = strings.TrimRight(line, "\r\n")
		// ": ping" 心跳与 event:/id:/retry: 字段不承载 JSON 负载。
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		emit([]byte(data))
	}
}
