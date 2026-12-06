package server

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestRewriteRecallQuerySkipsWithoutArchive(t *testing.T) {
	store := openRecallTestStore(t, t.TempDir())
	defer store.Close()
	session, err := store.CreateSession("", "no archive", nil)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		agentStreamChunk(w, "[DONE]")
	}, streamPolicy{})
	ws := &workspace{store: store}
	if got := ws.rewriteRecallQueryWithTimeout(context.Background(), client, session.ID, "original prompt", "", time.Second); got != "original prompt" {
		t.Fatalf("无归档时应回退原 prompt，得到 %q", got)
	}
	if calls.Load() != 0 {
		t.Fatalf("无归档时仍发送了 rewrite 请求: %d", calls.Load())
	}
}

func TestRewriteRecallQueryRunsWithArchive(t *testing.T) {
	store := openRecallTestStore(t, t.TempDir())
	defer store.Close()
	session, err := store.CreateSession("", "archive", nil)
	if err != nil {
		t.Fatal(err)
	}
	message, err := store.CreateMessage(session.ID, "user", []Part{{Type: "text", Data: map[string]any{"text": "archived"}}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE messages SET is_compressed = 1 WHERE id = ?`, message.ID); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		agentStreamChunk(w, `{"choices":[{"delta":{"content":"rewritten query"}}]}`)
		agentStreamChunk(w, "[DONE]")
	}, streamPolicy{})
	ws := &workspace{store: store}
	if got := ws.rewriteRecallQueryWithTimeout(context.Background(), client, session.ID, "original prompt", "", time.Second); got != "rewritten query" {
		t.Fatalf("有归档时未使用 rewrite 结果: %q", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("有归档时 rewrite 请求次数错误: %d", calls.Load())
	}
}

func TestRewriteRecallQueryTimeoutFallsBack(t *testing.T) {
	store := openRecallTestStore(t, t.TempDir())
	defer store.Close()
	session, err := store.CreateSession("", "slow archive", nil)
	if err != nil {
		t.Fatal(err)
	}
	message, err := store.CreateMessage(session.ID, "user", []Part{{Type: "text", Data: map[string]any{"text": "archived"}}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE messages SET is_compressed = 1 WHERE id = ?`, message.ID); err != nil {
		t.Fatal(err)
	}
	client := newPolicyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}, streamPolicy{})
	ws := &workspace{store: store}
	started := time.Now()
	if got := ws.rewriteRecallQueryWithTimeout(context.Background(), client, session.ID, "original prompt", "", 50*time.Millisecond); got != "original prompt" {
		t.Fatalf("超时后未回退原 prompt: %q", got)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("rewrite 超时未及时返回: %s", elapsed)
	}
}
