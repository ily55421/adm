package server

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitReady 判定本机是否有 git（无 git 时文件级 undo 无法验证）。
func gitReady(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("环境无 git，跳过文件级 undo 测试")
	}
}

// initGitWorkspace 把工作区初始化为 git 仓库并提交当前内容。
func initGitWorkspace(t *testing.T, dir string) {
	t.Helper()
	steps := [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"commit", "-qm", "init"},
	}
	for _, args := range steps {
		if out, err := runGit(dir, nil, args...); err != nil {
			t.Fatalf("git %v 失败: %v (%s)", args, err, out)
		}
	}
}

// TestUndoRestoresWorktree 校验 undo 的文件级回滚与对话/追踪/历史清理。
func TestUndoRestoresWorktree(t *testing.T) {
	gitReady(t)
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	target := filepath.Join(ws.Path, "target.txt")
	if err := os.WriteFile(target, []byte("ORIGINAL A"), 0o644); err != nil {
		t.Fatalf("写文件: %v", err)
	}
	initGitWorkspace(t, ws.Path)

	// 建会话 + 用户消息（undo 的 anchor 就是用户消息 id）
	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	userMsg, err := ws.store.CreateMessage(sid, "user", []Part{{Type: "text", Data: map[string]any{"text": "把 target.txt 改掉"}}}, "", "")
	if err != nil {
		t.Fatalf("写用户消息: %v", err)
	}

	// 轮次开始：造快照
	ws.maybeSnapshot(sid, userMsg.ID, userMsg.CreatedAt)
	recs := ws.readUndoIndex(sid)
	if len(recs) != 1 {
		t.Fatalf("应有 1 条 undo 记录，实际 %d", len(recs))
	}
	if recs[0].Anchor != userMsg.ID || recs[0].Tree == "" || recs[0].Commit == "" {
		t.Fatalf("undo 记录字段不符: %+v", recs[0])
	}
	refs, _ := runGit(ws.Path, nil, "for-each-ref", undoRefPrefix)
	if !strings.Contains(refs, undoRef(sid, recs[0])) {
		t.Fatalf("缺少 undo ref: %q", refs)
	}

	// 模拟一轮内修改文件 + read_files + 文件历史
	if err := os.WriteFile(target, []byte("MODIFIED BY TOOL"), 0o644); err != nil {
		t.Fatalf("改文件: %v", err)
	}
	if err := ws.store.RecordFileRead(sid, target); err != nil {
		t.Fatalf("记录读取: %v", err)
	}
	if _, err := ws.store.SaveFileSnapshot(sid, target, "ORIGINAL A"); err != nil {
		t.Fatalf("保存历史版本: %v", err)
	}

	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent/sessions/"+sid+"/undo", map[string]string{"anchor": userMsg.ID})
	if status != 200 {
		t.Fatalf("undo: %d %s", status, data)
	}
	if got := strings.TrimSpace(string(data)); got != "[]" {
		t.Fatalf("undo 响应体应为剩余记录数组 []，实际 %q", got)
	}

	content, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("读文件: %v", err)
	}
	if string(content) != "ORIGINAL A" {
		t.Fatalf("文件未回滚，内容 = %q", string(content))
	}
	msgs, _ := ws.store.ListMessages(sid)
	if len(msgs) != 0 {
		t.Fatalf("undo 应删除该轮消息，剩余 %d 条", len(msgs))
	}
	tracked, _ := ws.store.TrackedFiles(sid)
	if len(tracked) != 0 {
		t.Fatalf("undo 应清空 read_files，剩余 %v", tracked)
	}
	hist, _ := ws.store.ListFiles(sid)
	if len(hist) != 0 {
		t.Fatalf("undo 应清空文件历史，剩余 %d 条", len(hist))
	}
	if idx, err := os.ReadFile(ws.undoIndexPath(sid)); err != nil || strings.TrimSpace(string(idx)) != "null" {
		t.Fatalf("undo 后索引应为 null，实际 %q (%v)", string(idx), err)
	}
	if refs, _ := runGit(ws.Path, nil, "for-each-ref", undoRefPrefix); strings.TrimSpace(refs) != "" {
		t.Fatalf("undo 后应删除 ref，剩余 %q", refs)
	}
}

// TestUndoWithoutGitKeepsFiles 校验非 git 工作区退化为仅对话回滚（与实测一致）。
func TestUndoWithoutGitKeepsFiles(t *testing.T) {
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	target := filepath.Join(ws.Path, "target.txt")
	if err := os.WriteFile(target, []byte("A"), 0o644); err != nil {
		t.Fatalf("写文件: %v", err)
	}
	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	userMsg, err := ws.store.CreateMessage(sid, "user", []Part{{Type: "text", Data: map[string]any{"text": "x"}}}, "", "")
	if err != nil {
		t.Fatalf("写用户消息: %v", err)
	}
	ws.maybeSnapshot(sid, userMsg.ID, userMsg.CreatedAt)
	if recs := ws.readUndoIndex(sid); len(recs) != 0 {
		t.Fatalf("非 git 工作区不应产生快照，实际 %d", len(recs))
	}
	if err := os.WriteFile(target, []byte("B"), 0o644); err != nil {
		t.Fatalf("改文件: %v", err)
	}
	status, data = doJSON(t, hc, base, "POST", wsPath+"/agent/sessions/"+sid+"/undo", map[string]string{"anchor": userMsg.ID})
	if status != 200 {
		t.Fatalf("undo: %d %s", status, data)
	}
	content, _ := os.ReadFile(target)
	if string(content) != "B" {
		t.Fatalf("无快照时不应改文件，实际 %q", string(content))
	}
	msgs, _ := ws.store.ListMessages(sid)
	if len(msgs) != 0 {
		t.Fatalf("对话仍应回滚，剩余 %d 条", len(msgs))
	}
}

// TestUndoCheckpointRetention 校验 undo_checkpoints 保留窗口。
func TestUndoCheckpointRetention(t *testing.T) {
	gitReady(t)
	s, workdir, hc, base, closeFn := newTestServer(t)
	defer closeFn()
	wsPath := newMCPTestWorkspace(t, hc, base, workdir)
	ws := firstWorkspace(t, s)

	dir := filepath.Join(ws.Path, ".admx")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建配置目录: %v", err)
	}
	cfg, _ := json.Marshal(map[string]any{"options": map[string]any{"undo_checkpoints": 2}})
	if err := os.WriteFile(filepath.Join(dir, "admAgent.json"), cfg, 0o644); err != nil {
		t.Fatalf("写配置: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws.Path, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("写文件: %v", err)
	}
	initGitWorkspace(t, ws.Path)

	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	for i := 0; i < 3; i++ {
		m, err := ws.store.CreateMessage(sid, "user", []Part{{Type: "text", Data: map[string]any{"text": "t"}}}, "", "")
		if err != nil {
			t.Fatalf("写用户消息: %v", err)
		}
		ws.maybeSnapshot(sid, m.ID, m.CreatedAt)
	}
	recs := ws.readUndoIndex(sid)
	if len(recs) != 2 {
		t.Fatalf("undo_checkpoints=2 时应只保留 2 条，实际 %d", len(recs))
	}
	refs, _ := runGit(ws.Path, nil, "for-each-ref", undoRefPrefix)
	if n := len(strings.Split(strings.TrimSpace(refs), "\n")); n != 2 {
		t.Fatalf("旧 ref 应被清理，剩余 %d: %q", n, refs)
	}
}
