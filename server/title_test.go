package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// 慢标题请求不能挡住同一轮的主模型输出。
func TestAgentRunDoesNotWaitForTitleGeneration(t *testing.T) {
	_, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()

	titleStarted := make(chan struct{}, 1)
	titleReturned := make(chan struct{}, 1)
	releaseTitle := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseTitle) }) }
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		isTitle := len(req.Messages) > 0 && strings.HasPrefix(req.Messages[0].Content, "You will generate a short title")
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		if isTitle {
			select {
			case titleStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseTitle:
			case <-r.Context().Done():
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"异步标题\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			titleReturned <- struct{}{}
			return
		}

		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"主对话已完成\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	t.Cleanup(func() {
		release()
		fake.Close()
	})
	patchProviderBaseURL(t, fake.URL)

	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", map[string]string{"title": "新会话"})
	if status != http.StatusOK {
		t.Fatalf("创建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	if status, data = doJSON(t, hc, base, "POST", wsPath+"/agent/init", nil); status != http.StatusOK {
		t.Fatalf("agent init: %d %s", status, data)
	}
	startedAt := time.Now()
	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent", map[string]any{
		"session_id": sid,
		"run_id":     "run-title-nonblocking",
		"prompt":     "首轮请求",
	})
	if status != http.StatusAccepted {
		t.Fatalf("发送: %d %s", status, data)
	}
	select {
	case <-titleStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("没有观察到标题请求开始")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		status, data = doJSON(t, hc, base, "GET", wsPath+"/sessions/"+sid, nil)
		if status != http.StatusOK {
			t.Fatalf("读取会话: %d %s", status, data)
		}
		var sess Session
		if err := json.Unmarshal(data, &sess); err != nil {
			t.Fatalf("解析会话: %v", err)
		}
		if !sess.IsBusy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("标题请求仍阻塞主 Agent 轮次，未能在 2 秒内结束")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if elapsed := time.Since(startedAt); elapsed > 2*time.Second {
		t.Fatalf("主轮耗时 %s，标题请求不应阻塞", elapsed)
	}
	select {
	case <-titleReturned:
		t.Fatal("标题服务在主轮完成前不应解除阻塞")
	default:
	}

	status, data = doJSON(t, hc, base, "GET", wsPath+"/sessions/"+sid+"/messages", nil)
	if status != http.StatusOK {
		t.Fatalf("读取消息: %d %s", status, data)
	}
	var messages []Message
	if err := json.Unmarshal(data, &messages); err != nil {
		t.Fatalf("解析消息: %v", err)
	}
	foundReply := false
	for _, msg := range messages {
		if msg.Role != "assistant" {
			continue
		}
		for _, part := range msg.Parts {
			if part.Type == "text" && part.Data["text"] == "主对话已完成" {
				foundReply = true
			}
		}
	}
	if !foundReply {
		t.Fatal("主轮结束但未保存模型回复")
	}

	release()
	select {
	case <-titleReturned:
	case <-time.After(2 * time.Second):
		t.Fatal("释放标题服务后，后台标题请求没有返回")
	}
	if got := waitForSessionTitle(t, hc, base, wsPath, sid, "异步标题"); got != "异步标题" {
		t.Fatalf("异步标题没有落库: %q", got)
	}
}

func TestUpdateSessionTitleIfMatchPreservesUserRename(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", map[string]string{"title": "兜底标题"})
	if status != http.StatusOK {
		t.Fatalf("创建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	ws := firstWorkspace(t, s)

	updated, err := ws.store.UpdateSessionTitleIfMatch(sid, "兜底标题", "模型标题")
	if err != nil || !updated {
		t.Fatalf("自动标题条件更新失败: updated=%v err=%v", updated, err)
	}
	if err := ws.store.UpdateSessionTitle(sid, "用户手动改名"); err != nil {
		t.Fatalf("手动重命名: %v", err)
	}
	updated, err = ws.store.UpdateSessionTitleIfMatch(sid, "兜底标题", "迟到的模型标题")
	if err != nil {
		t.Fatalf("检查迟到标题: %v", err)
	}
	if updated {
		t.Fatal("迟到的模型标题覆盖了用户手动重命名")
	}
	sess, err := ws.store.GetSession(sid)
	if err != nil {
		t.Fatalf("读取会话: %v", err)
	}
	if sess.Title != "用户手动改名" {
		t.Fatalf("最终标题 = %q，期望保留用户标题", sess.Title)
	}
}
