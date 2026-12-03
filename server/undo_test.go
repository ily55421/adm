package server

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUndoRecoversSnapshotCommittedBeforeIndexRename(t *testing.T) {
	ws := newUndoRepoWorkspace(t)
	ws.maybeSnapshot("pending-session", "first", 1)
	path := ws.undoIndexPath("pending-session")
	oldIndex := undoTestRead(t, path)
	ws.maybeSnapshot("pending-session", "second", 2)
	// 模拟 ref 已创建、但索引原子 rename 尚未完成时崩溃。
	undoTestWrite(t, path, oldIndex)
	reopened := makeUndoTestWorkspace(t, ws.Path, ws.dataDir)
	recs := reopened.readUndoIndex("pending-session")
	if len(recs) != 2 || recs[0].Anchor != "first" || recs[1].Anchor != "second" {
		t.Fatalf("未恢复已提交的 pending ref: %+v", recs)
	}
}
func newUndoRepoWorkspace(t *testing.T) *workspace {
	t.Helper()
	gitReady(t)
	root := t.TempDir()
	worktree := filepath.Join(root, "repo")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "f.txt"), []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	initGitWorkspace(t, worktree)
	return makeUndoTestWorkspace(t, worktree, filepath.Join(root, "data"))
}

func undoTestGit(t *testing.T, ws *workspace, args ...string) string {
	t.Helper()
	out, err := runGit(ws.Path, nil, args...)
	if err != nil {
		t.Fatalf("git %v 失败: %v (%s)", args, err, out)
	}
	return out
}

func undoTestWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func undoTestRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertUndoRecords(t *testing.T, got, want []undoRecord) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("记录数量不符: got=%+v want=%+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 条记录不符: got=%+v want=%+v", i, got[i], want[i])
		}
	}
}

func blockUndoBackup(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path + ".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".bak", 0o755); err != nil {
		t.Fatal(err)
	}
	undoTestWrite(t, filepath.Join(path+".bak", "blocker"), "keep")
}

func TestUndoIndexWriteFailurePreservesOldIndex(t *testing.T) {
	root := t.TempDir()
	ws := makeUndoTestWorkspace(t, root, filepath.Join(root, "data"))
	if err := ws.writeUndoIndex("sid", nil); err != nil {
		t.Fatalf("写初始 null 索引: %v", err)
	}
	path := ws.undoIndexPath("sid")
	if err := ws.writeUndoIndex("sid", []undoRecord{}); err != nil {
		t.Fatalf("写空数组索引: %v", err)
	}
	if got := undoTestRead(t, path); got != "null" {
		t.Fatalf("nil/空数组必须写 null: %q", got)
	}
	blockUndoBackup(t, path)
	if err := ws.writeUndoIndex("sid", nil); err == nil {
		t.Fatal("预期 Rename 失败并返回错误")
	}
	if got := undoTestRead(t, path); got != "null" {
		t.Fatalf("失败写入破坏旧索引: %q", got)
	}
	entries, err := os.ReadDir(ws.undoIndexDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			t.Fatalf("原子写入失败后遗留临时文件: %s", entry.Name())
		}
	}
}

func TestUndoSnapshotWriteFailureRollsBackNewRef(t *testing.T) {
	ws := newUndoRepoWorkspace(t)
	configPath := filepath.Join(ws.dataDir, "admAgent.json")
	undoTestWrite(t, configPath, `{"options":{"undo_checkpoints":2}}`)
	// 仅使用临时配置文件，不读取真实用户配置。
	ws.config = &ConfigStore{globalPath: configPath}
	ws.maybeSnapshot("sid", "first", 1)
	ws.maybeSnapshot("sid", "second", 2)
	before := ws.readUndoIndex("sid")
	if len(before) != 2 || ws.undoCheckpointLimit() != 2 {
		t.Fatalf("初始快照/窗口不符: %+v", before)
	}
	path := ws.undoIndexPath("sid")
	oldIndex := undoTestRead(t, path)
	oldRefs := undoTestGit(t, ws, "for-each-ref", undoRefPrefix)
	blockUndoBackup(t, path)
	if err := ws.writeUndoIndex("sid", nil); err == nil {
		t.Fatal("预期写入失败")
	}
	ws.maybeSnapshot("sid", "third", 3)
	if got := undoTestRead(t, path); got != oldIndex {
		t.Fatalf("失败快照破坏旧索引: %q", got)
	}
	if got := undoTestGit(t, ws, "for-each-ref", undoRefPrefix); got != oldRefs {
		t.Fatalf("新 ref 未回滚或旧 ref 被提前淘汰: before=%q after=%q", oldRefs, got)
	}
	assertUndoRecords(t, ws.readUndoIndex("sid"), before)
	if ws.restoreUndo(context.Background(), "sid", "first") {
		t.Fatal("恢复索引无法持久化时不应报告成功")
	}
	if undoTestRead(t, path) != oldIndex || undoTestGit(t, ws, "for-each-ref", undoRefPrefix) != oldRefs {
		t.Fatal("失败恢复必须保留旧索引及全部 refs，允许重试")
	}
}

func TestUndoConcurrentSnapshotsDoNotLoseRecords(t *testing.T) {
	ws1 := newUndoRepoWorkspace(t)
	ws2 := makeUndoTestWorkspace(t, ws1.Path, ws1.dataDir)
	const snapshots = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < snapshots; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ws := ws1
			if i%2 != 0 {
				ws = ws2
			}
			ws.maybeSnapshot("shared-session", "anchor-"+string(rune('a'+i)), int64(i+1))
		}(i)
	}
	close(start)
	wg.Wait()
	recs := ws1.readUndoIndex("shared-session")
	if len(recs) != snapshots {
		t.Fatalf("并发快照丢记录: got=%d want=%d records=%+v", len(recs), snapshots, recs)
	}
	refs := undoTestGit(t, ws1, "for-each-ref", undoRefPrefix+"/shared-session")
	if got := len(strings.Split(refs, "\n")); got != snapshots {
		t.Fatalf("并发快照 ref 数不符: %q", refs)
	}
	ws2.maybeSnapshot("shared-session", recs[0].Anchor, 99)
	assertUndoRecords(t, ws1.readUndoIndex("shared-session"), recs)
}

func TestUndoSharedLocksSerializeWorktreeAndDataDir(t *testing.T) {
	ws := newUndoRepoWorkspace(t)
	subdir := filepath.Join(ws.Path, "subdir")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"worktree", "dataDir"} {
		t.Run(scope, func(t *testing.T) {
			other := &workspace{Path: subdir, dataDir: t.TempDir()}
			if scope == "dataDir" {
				other = &workspace{Path: t.TempDir(), dataDir: ws.dataDir}
			}
			unlock := ws.lockUndo()
			started := make(chan struct{})
			acquired := make(chan struct{})
			go func() {
				close(started)
				release := other.lockUndo()
				release()
				close(acquired)
			}()
			<-started
			select {
			case <-acquired:
				unlock()
				t.Fatal("共享目录的 workspace 未使用同一把锁")
			case <-time.After(100 * time.Millisecond):
			}
			unlock()
			select {
			case <-acquired:
			case <-time.After(10 * time.Second):
				t.Fatal("释放共享锁后操作仍未完成")
			}
		})
	}
}

func TestUndoIndexRecoversAfterReopenAndCorruption(t *testing.T) {
	ws := newUndoRepoWorkspace(t)
	// anchor 字典序与创建顺序不同，且消息时间相同，恢复必须使用 commit 中的顺序元数据。
	for _, anchor := range []string{"z-first", "a-second", "m-third"} {
		ws.maybeSnapshot("sid", anchor, 123)
	}
	want := ws.readUndoIndex("sid")
	if len(want) != 3 {
		t.Fatalf("初始快照不符: %+v", want)
	}
	path := ws.undoIndexPath("sid")
	index := undoTestRead(t, path)
	backup := undoTestRead(t, path+".bak")
	for _, state := range []struct {
		name    string
		primary string
		backup  string
	}{
		{"reopen", "good", "good"},
		{"corrupt-index", "bad", "good"},
		{"missing-index", "missing", "good"},
		{"corrupt-both", "bad", "bad"},
		{"missing-index-corrupt-backup", "missing", "bad"},
		{"missing-both", "missing", "missing"},
	} {
		t.Run(state.name, func(t *testing.T) {
			for _, file := range []struct{ path, state, data string }{
				{path, state.primary, index},
				{path + ".bak", state.backup, backup},
			} {
				undoTestWrite(t, file.path, file.data)
				switch file.state {
				case "bad":
					undoTestWrite(t, file.path, "{broken")
				case "missing":
					if err := os.Remove(file.path); err != nil {
						t.Fatal(err)
					}
				}
			}
			reopened := makeUndoTestWorkspace(t, ws.Path, ws.dataDir)
			assertUndoRecords(t, reopened.readUndoIndex("sid"), want)
			_, persisted, err := readUndoFile(path)
			if err != nil {
				t.Fatalf("恢复结果未原子写回: %v", err)
			}
			assertUndoRecords(t, persisted, want)
		})
	}
}

func TestUndoLegacyBackupAndRefsRecovery(t *testing.T) {
	ws := newUndoRepoWorkspace(t)
	head := undoTestGit(t, ws, "rev-parse", "HEAD")
	tree := undoTestGit(t, ws, "rev-parse", "HEAD^{tree}")
	commit := undoTestGit(t, ws, "commit-tree", tree, "-p", head, "-m", "admAgent undo snapshot session=legacy")
	rec := undoRecord{Anchor: "anchor", AnchorCreatedAt: 12345, PreHead: head, Tree: tree, Commit: commit, CreatedAt: 67890}
	undoTestGit(t, ws, "update-ref", undoRef("legacy", rec), commit)
	if err := ws.writeUndoIndex("legacy", []undoRecord{rec}); err != nil {
		t.Fatal(err)
	}
	path := ws.undoIndexPath("legacy")
	undoTestWrite(t, path, "invalid")
	assertUndoRecords(t, ws.readUndoIndex("legacy"), []undoRecord{rec})
	for _, file := range []string{path, path + ".bak"} {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	recs := ws.readUndoIndex("legacy")
	if len(recs) != 1 || !sameUndoObject(rec, recs[0]) {
		t.Fatalf("旧版 ref 无索引时未安全恢复: %+v", recs)
	}
	undoTestWrite(t, filepath.Join(ws.Path, "f.txt"), "changed")
	if !ws.restoreUndo(context.Background(), "legacy", "anchor") || undoTestRead(t, filepath.Join(ws.Path, "f.txt")) != "original" {
		t.Fatal("旧版快照恢复失败")
	}
}

func TestRestoreUndoDeletesAnchorAndTailRefs(t *testing.T) {
	ws := newUndoRepoWorkspace(t)
	target := filepath.Join(ws.Path, "f.txt")
	for i, anchor := range []string{"first", "target", "tail"} {
		undoTestWrite(t, target, "before-"+anchor)
		ws.maybeSnapshot("sid", anchor, int64(i+1))
	}
	before := ws.readUndoIndex("sid")
	if len(before) != 3 {
		t.Fatalf("预期 3 条快照，实际 %d", len(before))
	}
	ws.maybeSnapshot("other-session", "other-anchor", 4)
	other := ws.readUndoIndex("other-session")
	undoTestWrite(t, target, "after-tail")
	if !ws.restoreUndo(context.Background(), "sid", "target") {
		t.Fatal("restoreUndo 未成功")
	}
	if got := undoTestRead(t, target); got != "before-target" {
		t.Fatalf("文件未恢复到目标轮开始时: %q", got)
	}
	assertUndoRecords(t, ws.readUndoIndex("sid"), before[:1])
	assertUndoRecords(t, ws.readUndoIndex("other-session"), other)
	refs := undoTestGit(t, ws, "for-each-ref", "--format=%(refname)", undoRefPrefix+"/sid/")
	if refs != undoRef("sid", before[0]) {
		t.Fatalf("anchor 及之后的 ref 未删除: %q", refs)
	}
	// 旧备份包含被删除的尾部，但损坏主索引后也不能复活已删除的 refs。
	undoTestWrite(t, ws.undoIndexPath("sid"), "broken")
	reopened := makeUndoTestWorkspace(t, ws.Path, ws.dataDir)
	assertUndoRecords(t, reopened.readUndoIndex("sid"), before[:1])
	if !reopened.restoreUndo(context.Background(), "sid", "first") {
		t.Fatal("清空最后一条快照失败")
	}
	if got := undoTestRead(t, ws.undoIndexPath("sid")); got != "null" {
		t.Fatalf("清空后必须写 null: %q", got)
	}
	// 模拟索引已清空、ref 清理尚未执行便崩溃；有效 null 不能被旧 ref 覆盖。
	undoTestGit(t, ws, "update-ref", undoRef("sid", before[0]), before[0].Commit)
	if got := reopened.readUndoIndex("sid"); len(got) != 0 {
		t.Fatalf("有效空索引被残留 ref 复活: %+v", got)
	}
}

func TestUndoRecoveryPreservesUnknownAndBrokenRefs(t *testing.T) {
	ws := newUndoRepoWorkspace(t)
	const sid = "safe-session"
	ws.maybeSnapshot(sid, "known", 1)
	known := ws.readUndoIndex(sid)
	if len(known) != 1 {
		t.Fatalf("初始快照不符: %+v", known)
	}
	head := undoTestGit(t, ws, "rev-parse", "HEAD")
	branch := "refs/heads/protected"
	undoTestGit(t, ws, "update-ref", branch, head)
	prefix := undoRefPrefix + "/" + sid + "/"
	undoTestGit(t, ws, "update-ref", prefix+"unknown", head)
	undoTestGit(t, ws, "update-ref", prefix+"renamed", known[0].Commit)
	undoTestGit(t, ws, "update-ref", prefix+"nested/unknown", head)
	undoTestGit(t, ws, "symbolic-ref", prefix+"symbolic", branch)
	brokenPath := undoTestGit(t, ws, "rev-parse", "--git-path", prefix+"broken")
	if !filepath.IsAbs(brokenPath) {
		brokenPath = filepath.Join(ws.Path, brokenPath)
	}
	undoTestWrite(t, brokenPath, "not-an-object-id\n")
	path := ws.undoIndexPath(sid)
	bad := known[0]
	bad.Anchor = "../../heads/protected"
	data, err := json.Marshal([]undoRecord{bad})
	if err != nil {
		t.Fatal(err)
	}
	undoTestWrite(t, path, string(data))
	undoTestWrite(t, path+".bak", "bad-backup")
	assertUndoRecords(t, ws.readUndoIndex(sid), known)
	// 已占用的未知 ref 和符号 ref 都不能被快照覆盖。
	ws.maybeSnapshot(sid, "unknown", 2)
	ws.maybeSnapshot(sid, "symbolic", 3)
	if !ws.restoreUndo(context.Background(), sid, "known") {
		t.Fatal("可信快照未能从损坏索引中恢复")
	}
	for _, ref := range []string{branch, prefix + "unknown", prefix + "nested/unknown", prefix + "symbolic"} {
		if got := undoTestGit(t, ws, "rev-parse", "--verify", ref); got != head {
			t.Fatalf("用户 branch/未知 ref 被修改: %s=%s", ref, got)
		}
	}
	if got := undoTestGit(t, ws, "rev-parse", "--verify", prefix+"renamed"); got != known[0].Commit {
		t.Fatalf("元数据 anchor 不匹配的 ref 被删除: %s", got)
	}
	if got := undoTestRead(t, brokenPath); got != "not-an-object-id\n" {
		t.Fatalf("不应删除或修改 broken ref: %q", got)
	}
	// 丢失主索引且备份损坏，仅剩未知/broken refs 时安全退化为空。
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	undoTestWrite(t, path+".bak", "bad-backup")
	if got := ws.readUndoIndex(sid); len(got) != 0 {
		t.Fatalf("未知 refs 被误认为 undo 快照: %+v", got)
	}
}

func TestUndoRejectsInvalidSessionIDWithoutTouchingBranch(t *testing.T) {
	ws := newUndoRepoWorkspace(t)
	head := undoTestGit(t, ws, "rev-parse", "HEAD")
	undoTestGit(t, ws, "update-ref", "refs/heads/protected", head)
	sentinel := filepath.Join(ws.dataDir, "escape.json")
	undoTestWrite(t, sentinel, "keep")
	invalid := []string{"", ".", "..", "../escape", "../../heads", "a/b", `a\b`, "a..b", ".hidden", "trailing.", "x.lock", "a@{b", "@", "bad ref", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", "a\x00b", "a\nb", "CON", "C:escape"}
	for _, id := range invalid {
		if validUndoComponent(id) || ws.undoIndexPath(id) != "" || undoRef(id, undoRecord{Anchor: "anchor"}) != "" || undoRef("sid", undoRecord{Anchor: id}) != "" {
			t.Fatalf("非法 ID 被用于路径/ref: %q", id)
		}
		ws.maybeSnapshot(id, "anchor", 1)
		ws.maybeSnapshot("sid", id, 1)
		if ws.restoreUndo(context.Background(), id, "anchor") || ws.restoreUndo(context.Background(), "sid", id) {
			t.Fatalf("非法 session/anchor 不应恢复: %q", id)
		}
		if err := ws.writeUndoIndex(id, nil); err == nil {
			t.Fatalf("非法 session ID 不应写索引: %q", id)
		}
		if len(ws.readUndoIndex(id)) != 0 || len(ws.remainingUndoRecords(id)) != 0 {
			t.Fatalf("非法 session ID 不应读取索引: %q", id)
		}
	}
	bad := undoRecord{Anchor: "../escape", Tree: head, Commit: head}
	if err := ws.writeUndoIndex("sid", []undoRecord{bad}); err == nil {
		t.Fatal("索引写入未拒绝非法 anchor")
	}
	if undoTestRead(t, sentinel) != "keep" || undoTestGit(t, ws, "rev-parse", "refs/heads/protected") != head {
		t.Fatal("非法 ID 操作破坏了外部文件或用户 branch")
	}
	if refs := undoTestGit(t, ws, "for-each-ref", undoRefPrefix); refs != "" {
		t.Fatalf("非法 ID 不应创建 ref: %q", refs)
	}
	for _, id := range []string{"one-component", "message_123", "session.with.dots"} {
		if !validUndoComponent(id) {
			t.Fatalf("合法 ID 被拒绝: %q", id)
		}
	}
}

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

func makeUndoTestWorkspace(t *testing.T, path, dataDir string) *workspace {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("创建 dataDir: %v", err)
	}
	return &workspace{Path: path, dataDir: dataDir}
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

	status, data := doJSON(t, hc, base, "POST", wsPath+"/sessions", struct{}{})
	if status != 200 {
		t.Fatalf("建会话: %d %s", status, data)
	}
	sid := mustID(t, string(data))
	userMsg, err := ws.store.CreateMessage(sid, "user", []Part{{Type: "text", Data: map[string]any{"text": "把 target.txt 改掉"}}}, "", "")
	if err != nil {
		t.Fatalf("写用户消息: %v", err)
	}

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

// TestUndoWithoutGitKeepsFiles 校验非 git 工作区退化为仅对话回滚。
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
