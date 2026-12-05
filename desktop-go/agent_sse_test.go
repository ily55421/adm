package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const agentSSETestWait = 3 * time.Second

type agentSSETestEvent struct {
	name    string
	payload any
}

// 测试只连接 httptest 地址，不经过真实 Agent 管道或用户配置。
func newAgentSSETestSource(t *testing.T, handler http.HandlerFunc) (workspaceEventSubscriber, <-chan context.Context) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	contexts := make(chan context.Context, 4)
	subscribe := func(ctx context.Context, workspaceID, clientID string, emit func([]byte), onReady func()) error {
		contexts <- ctx
		return subscribeWorkspaceEventsWithDial(ctx, workspaceID, clientID, emit, onReady, func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
		})
	}
	return subscribe, contexts
}

func receiveAgentSSETestValue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(agentSSETestWait):
		t.Fatal("等待 SSE 测试结果超时")
		var zero T
		return zero
	}
}

func assertNoAgentSSETestEvent(t *testing.T, events <-chan agentSSETestEvent) {
	t.Helper()
	select {
	case event := <-events:
		t.Fatalf("收到意外的桌面事件: %#v", event)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestAgentSSEBridgeEventEnvelope(t *testing.T) {
	const eventJSON = `{"type":"session","payload":{"type":"updated","payload":{"id":"s1"}}}`
	send := make(chan struct{})
	subscribe, contexts := newAgentSSETestSource(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/workspaces/ws-contract/events" || r.URL.Query().Get("client_id") != "client-contract" {
			t.Errorf("订阅请求参数错误: %s", r.URL)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-send:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprintf(w, "data: invalid-json\n\ndata: %s\n\n", eventJSON)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	events := make(chan agentSSETestEvent, 4)
	b := &desktopBridge{}
	defer b.stopSubscription()
	readyTimeout := 200 * time.Millisecond
	if err := b.startSubscriptionWithSink(context.Background(), "ws-contract", "client-contract", readyTimeout, subscribe, func(name string, payload any) {
		events <- agentSSETestEvent{name, payload}
	}); err != nil {
		t.Fatalf("订阅失败: %v", err)
	}
	subCtx := receiveAgentSSETestValue(t, contexts)
	// 就绪等待的时限不能变成长连接时限。
	select {
	case <-subCtx.Done():
		t.Fatalf("就绪后连接提前结束: %v", subCtx.Err())
	case <-time.After(readyTimeout + 50*time.Millisecond):
	}
	b.setWorkspace("ws-selected-later")
	close(send)
	event := receiveAgentSSETestValue(t, events)
	if event.name != "agent-sse-event" {
		t.Fatalf("事件名称错误: %s", event.name)
	}
	encoded, err := json.Marshal(event.payload)
	if err != nil {
		t.Fatalf("序列化桌面事件失败: %v", err)
	}
	var got, original any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("解析桌面事件失败: %v", err)
	}
	if err := json.Unmarshal([]byte(eventJSON), &original); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"workspace_id": "ws-contract", "data": original}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("前端 SSE 契约错误: 实际 %s，期望 %#v", encoded, want)
	}
	b.stopSubscription()
	receiveAgentSSETestValue(t, subCtx.Done())
	assertNoAgentSSETestEvent(t, events)
}

func TestAgentSSESubscriptionWaitsForHTTP200(t *testing.T) {
	requested := make(chan struct{})
	release := make(chan struct{})
	subscribe, _ := newAgentSSETestSource(t, func(w http.ResponseWriter, r *http.Request) {
		close(requested)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	b := &desktopBridge{}
	defer b.stopSubscription()
	result := make(chan error, 1)
	go func() {
		result <- b.startSubscriptionWithSink(context.Background(), "ws-wait", "client-wait", 2*time.Second, subscribe, func(string, any) {})
	}()
	receiveAgentSSETestValue(t, requested)
	select {
	case err := <-result:
		t.Fatalf("收到 HTTP 200 前订阅已返回: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := receiveAgentSSETestValue(t, result); err != nil {
		t.Fatalf("收到 HTTP 200 后订阅失败: %v", err)
	}
}

func TestAgentSSESubscriptionHTTPError(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			subscribe, contexts := newAgentSSETestSource(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				w.(http.Flusher).Flush()
				// 即使拒绝响应持续保持连接，也必须立即返回状态错误。
				<-r.Context().Done()
			})
			events := make(chan agentSSETestEvent, 4)
			b := &desktopBridge{}
			defer b.stopSubscription()
			err := b.startSubscriptionWithSink(context.Background(), "ws-rejected", "client-rejected", 2*time.Second, subscribe, func(name string, payload any) {
				events <- agentSSETestEvent{name, payload}
			})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", status)) {
				t.Fatalf("HTTP 错误没有返回给调用方: %v", err)
			}
			subCtx := receiveAgentSSETestValue(t, contexts)
			receiveAgentSSETestValue(t, subCtx.Done())
			event := receiveAgentSSETestValue(t, events)
			if event.name != "agent-sse-error" || event.payload != err.Error() {
				t.Fatalf("握手错误通知不正确: %#v", event)
			}
			assertNoAgentSSETestEvent(t, events)
		})
	}
}

func TestAgentSSESubscriptionConnectError(t *testing.T) {
	want := errors.New("测试拨号失败")
	subscribe := func(ctx context.Context, workspaceID, clientID string, emit func([]byte), onReady func()) error {
		return subscribeWorkspaceEventsWithDial(ctx, workspaceID, clientID, emit, onReady, func(context.Context) (net.Conn, error) {
			return nil, want
		})
	}
	b := &desktopBridge{}
	defer b.stopSubscription()
	err := b.startSubscriptionWithSink(context.Background(), "ws-unreachable", "client-unreachable", 2*time.Second, subscribe, func(string, any) {})
	if !errors.Is(err, want) {
		t.Fatalf("连接错误没有返回给调用方: %v", err)
	}
}

func TestAgentSSESubscriptionReadyTimeout(t *testing.T) {
	requested := make(chan struct{})
	closed := make(chan struct{})
	subscribe, contexts := newAgentSSETestSource(t, func(_ http.ResponseWriter, r *http.Request) {
		close(requested)
		<-r.Context().Done()
		close(closed)
	})
	events := make(chan agentSSETestEvent, 4)
	b := &desktopBridge{}
	defer b.stopSubscription()
	result := make(chan error, 1)
	go func() {
		result <- b.startSubscriptionWithSink(context.Background(), "ws-stalled", "client-stalled", 200*time.Millisecond, subscribe, func(name string, payload any) {
			events <- agentSSETestEvent{name, payload}
		})
	}()
	receiveAgentSSETestValue(t, requested)
	if err := receiveAgentSSETestValue(t, result); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("未返回就绪等待超时: %v", err)
	}
	subCtx := receiveAgentSSETestValue(t, contexts)
	receiveAgentSSETestValue(t, subCtx.Done())
	receiveAgentSSETestValue(t, closed)
	assertNoAgentSSETestEvent(t, events)
}

func TestAgentSSESubscriptionEOFEmitsOneError(t *testing.T) {
	closeStream := make(chan struct{})
	subscribe, contexts := newAgentSSETestSource(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-closeStream:
		case <-r.Context().Done():
		}
	})
	events := make(chan agentSSETestEvent, 4)
	b := &desktopBridge{}
	defer b.stopSubscription()
	if err := b.startSubscriptionWithSink(context.Background(), "ws-eof", "client-eof", 2*time.Second, subscribe, func(name string, payload any) {
		events <- agentSSETestEvent{name, payload}
	}); err != nil {
		t.Fatalf("订阅失败: %v", err)
	}
	subCtx := receiveAgentSSETestValue(t, contexts)
	close(closeStream)
	event := receiveAgentSSETestValue(t, events)
	message, ok := event.payload.(string)
	if event.name != "agent-sse-error" || !ok || !strings.Contains(message, "EOF") {
		t.Fatalf("自然 EOF 未触发重连通知: %#v", event)
	}
	// 自然断流时，桥接 goroutine 在完成错误通知后释放自己的 context。
	receiveAgentSSETestValue(t, subCtx.Done())
	assertNoAgentSSETestEvent(t, events)
}

func TestAgentSSESubscriptionCancellationDoesNotEmitError(t *testing.T) {
	for _, mode := range []string{"stop", "parent"} {
		t.Run(mode, func(t *testing.T) {
			closed := make(chan struct{})
			subscribe, contexts := newAgentSSETestSource(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				close(closed)
			})
			parent, cancelParent := context.WithCancel(context.Background())
			defer cancelParent()
			events := make(chan agentSSETestEvent, 4)
			b := &desktopBridge{}
			defer b.stopSubscription()
			if err := b.startSubscriptionWithSink(parent, "ws-cancel", "client-cancel", 2*time.Second, subscribe, func(name string, payload any) {
				events <- agentSSETestEvent{name, payload}
			}); err != nil {
				t.Fatalf("订阅失败: %v", err)
			}
			subCtx := receiveAgentSSETestValue(t, contexts)
			if mode == "parent" {
				cancelParent()
			} else {
				b.stopSubscription()
			}
			receiveAgentSSETestValue(t, subCtx.Done())
			receiveAgentSSETestValue(t, closed)
			assertNoAgentSSETestEvent(t, events)
		})
	}
}

func TestAgentSSESubscriptionSwitchCancelsPendingHandshake(t *testing.T) {
	oldRequested := make(chan struct{})
	oldClosed := make(chan struct{})
	subscribe, contexts := newAgentSSETestSource(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/workspaces/ws-old/events" {
			close(oldRequested)
			<-r.Context().Done()
			close(oldClosed)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	events := make(chan agentSSETestEvent, 4)
	emit := func(name string, payload any) { events <- agentSSETestEvent{name, payload} }
	b := &desktopBridge{}
	defer b.stopSubscription()
	oldResult := make(chan error, 1)
	go func() {
		oldResult <- b.startSubscriptionWithSink(context.Background(), "ws-old", "client-old", 2*time.Second, subscribe, emit)
	}()
	receiveAgentSSETestValue(t, oldRequested)
	oldCtx := receiveAgentSSETestValue(t, contexts)
	if err := b.startSubscriptionWithSink(context.Background(), "ws-new", "client-new", 2*time.Second, subscribe, emit); err != nil {
		t.Fatalf("新工作区订阅失败: %v", err)
	}
	newCtx := receiveAgentSSETestValue(t, contexts)
	if err := receiveAgentSSETestValue(t, oldResult); !errors.Is(err, context.Canceled) {
		t.Fatalf("旧握手未按取消结束: %v", err)
	}
	receiveAgentSSETestValue(t, oldCtx.Done())
	receiveAgentSSETestValue(t, oldClosed)
	if b.currentWorkspace() != "ws-new" || b.currentClientID() != "client-new" {
		t.Fatal("旧订阅退出覆盖了新工作区状态")
	}
	select {
	case <-newCtx.Done():
		t.Fatalf("旧订阅退出取消了新订阅: %v", newCtx.Err())
	default:
	}
	b.stopSubscription()
	receiveAgentSSETestValue(t, newCtx.Done())
	assertNoAgentSSETestEvent(t, events)
}

func TestReadSSEStreamEOFNotification(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%t", canceled), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			wantErr, wantNotifications := io.EOF, 1
			if canceled {
				cancel()
				wantErr, wantNotifications = context.Canceled, 0
			}
			notifications := 0
			err := readSSEStream(ctx, strings.NewReader(""), func([]byte) { t.Error("空流不应产生事件") }, func(err error) {
				notifications++
				if !errors.Is(err, io.EOF) {
					t.Errorf("EOF 回调错误: %v", err)
				}
			})
			if !errors.Is(err, wantErr) || notifications != wantNotifications {
				t.Fatalf("流结束处理错误: err=%v, notifications=%d，期望 err=%v, notifications=%d", err, notifications, wantErr, wantNotifications)
			}
		})
	}
}
