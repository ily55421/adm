package server

// undo.go — 文件级 undo 快照（Stage 5）。
//
// 契约取证自原版 v0.4.7（隔离实例 + 假 LLM 实跑，git 工作区对照）：
//   - 轮次开始（用户消息落库后）造一次快照：Snapshotter.MaybeSnapshot。
//     快照 = 工作区工作树写成一个 git commit，存在工作区仓库自己的
//     refs/admAgent/undo/<session>/<user-message-id> 下，提交信息
//     "admAgent undo snapshot session=<sid>"。
//   - 每会话的索引是 <数据目录>/undo/<session>.json，元素字段：
//     anchor / anchor_created_at / pre_head / tree / commit / created_at；
//     清空后文件内容为 null（Go nil slice 序列化）。
//   - 保留数由 options.undo_checkpoints 控制（默认 10，大于 100 夹到 100）。
//   - undo 时：把工作树恢复到记录的 tree（checkout-index，不动未跟踪文件）、
//     删对应 ref 与索引记录；再删消息、删 read_files、删 history。
//   - 非 git 工作区造不出快照，undo 退化为仅回滚对话（file_restore=false）——
//     原版同样如此（实测无 .git 时不产生 ref）。
//   - 与原版的一处有意差异：索引目录用 ADMX 的 <ws>/.admx（独立实例设计，
//     同数据库改名），不是 .admAgent。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultUndoCheckpoints = 10
	maxUndoCheckpoints     = 100
	undoRefPrefix          = "refs/admAgent/undo"
)

// undoRecord 对应索引文件的一个元素（字段名与原版 JSON 逐字一致）。
type undoRecord struct {
	Anchor          string `json:"anchor"`
	AnchorCreatedAt int64  `json:"anchor_created_at"`
	PreHead         string `json:"pre_head"`
	Tree            string `json:"tree"`
	Commit          string `json:"commit"`
	CreatedAt       int64  `json:"created_at"`
}

// undoIndexDir 返回会话 undo 索引目录。
func (w *workspace) undoIndexDir() string {
	return filepath.Join(w.dataDir, "undo")
}

// undoIndexPath 返回某会话的 undo 索引文件路径。
func (w *workspace) undoIndexPath(sessionID string) string {
	return filepath.Join(w.undoIndexDir(), sessionID+".json")
}

// readUndoIndex 读取索引（缺失/损坏返回 nil）。
func (w *workspace) readUndoIndex(sessionID string) []undoRecord {
	data, err := os.ReadFile(w.undoIndexPath(sessionID))
	if err != nil {
		return nil
	}
	var recs []undoRecord
	if err := json.Unmarshal(data, &recs); err != nil {
		slog().Printf("Undo index corrupt; ignoring: session=%s err=%v", sessionID, err)
		return nil
	}
	return recs
}

// writeUndoIndex 写回索引（nil → "null"，与原版一致）。
func (w *workspace) writeUndoIndex(sessionID string, recs []undoRecord) {
	if err := os.MkdirAll(w.undoIndexDir(), 0o755); err != nil {
		slog().Printf("Undo index write failed: mkdir: %v", err)
		return
	}
	var data []byte
	if len(recs) == 0 {
		// 清空后索引文件内容为 null（与原版实测形态一致）
		data = []byte("null")
	} else {
		var err error
		data, err = json.MarshalIndent(recs, "", "  ")
		if err != nil {
			slog().Printf("Undo index write failed: %v", err)
			return
		}
	}
	if err := os.WriteFile(w.undoIndexPath(sessionID), data, 0o644); err != nil {
		slog().Printf("Undo index write failed: %v", err)
	}
}

// undoCheckpointLimit 读取 options.undo_checkpoints（默认 10，夹在 1..100）。
func (w *workspace) undoCheckpointLimit() int {
	limit := defaultUndoCheckpoints
	if w.config != nil {
		if opts := w.config.ResolvedOptions(w.Path, w.dataDir); opts != nil {
			if raw, ok := opts["undo_checkpoints"]; ok {
				if n, ok := numArg(raw); ok && n > 0 {
					limit = int(n)
				}
			}
		}
	}
	if limit > maxUndoCheckpoints {
		limit = maxUndoCheckpoints
	}
	if limit < 1 {
		limit = 1
	}
	return limit
}

// undoRef 返回某记录对应的 ref 全名。
func undoRef(sessionID string, rec undoRecord) string {
	return undoRefPrefix + "/" + sessionID + "/" + rec.Anchor
}

// git 在指定目录执行 git 命令（不可用 git 时返回错误）。
func runGit(dir string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=admAgent",
		"GIT_AUTHOR_EMAIL=admAgent@localhost",
		"GIT_COMMITTER_NAME=admAgent",
		"GIT_COMMITTER_EMAIL=admAgent@localhost",
	)
	env = append(env, extraEnv...)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return strings.TrimSpace(string(ee.Stderr)), err
		}
		return strings.TrimSpace(string(out)), err
	}
	return strings.TrimSpace(string(out)), nil
}

// gitFailureSummary 只记录静态错误类型与退出码，绝不写入 git stderr 原文。
func gitFailureSummary(err error) string {
	if err == nil {
		return "error_type=unknown"
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return fmt.Sprintf("error_type=%T exit_code=%d", err, exitErr.ExitCode())
	}
	return fmt.Sprintf("error_type=%T", err)
}

// isGitWorktree 判定目录是否处于 git 工作树内。
func isGitWorktree(dir string) bool {
	out, err := runGit(dir, nil, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

// ensureDataDirIgnored 在数据目录写 .gitignore（"*"），避免快照把库文件带进去。
func ensureDataDirIgnored(dataDir string) {
	path := filepath.Join(dataDir, ".gitignore")
	if _, err := os.Stat(path); err == nil {
		return
	}
	_ = os.WriteFile(path, []byte("*\n"), 0o644)
}

// maybeSnapshot 在轮次开始造 undo 快照（非 git 工作区直接跳过）。
func (w *workspace) maybeSnapshot(sessionID, anchor string, anchorCreatedAt int64) {
	if !isGitWorktree(w.Path) {
		return
	}
	if err := os.MkdirAll(w.undoIndexDir(), 0o755); err != nil {
		slog().Printf("Undo temp root unavailable: %v", err)
		return
	}
	ensureDataDirIgnored(w.dataDir)

	idxFile := filepath.Join(w.undoIndexDir(), ".index-"+randHex(8))
	env := []string{"GIT_INDEX_FILE=" + idxFile}
	defer os.Remove(idxFile)

	// 工作树 → 临时索引 → tree 对象
	if _, err := runGit(w.Path, env, "add", "-A"); err != nil {
		slog().Printf("undo: git add failed %s", gitFailureSummary(err))
		return
	}
	tree, err := runGit(w.Path, env, "write-tree")
	if err != nil || tree == "" {
		slog().Printf("undo: git write-tree failed %s", gitFailureSummary(err))
		return
	}
	preHead, _ := runGit(w.Path, nil, "rev-parse", "HEAD")
	unborn := preHead == ""

	commitArgs := []string{"commit-tree", tree, "-m", "admAgent undo snapshot session=" + sessionID}
	if !unborn {
		commitArgs = append(commitArgs, "-p", preHead)
	}
	commit, err := runGit(w.Path, nil, commitArgs...)
	if err != nil || commit == "" {
		slog().Printf("undo: git commit-tree failed %s", gitFailureSummary(err))
		return
	}

	rec := undoRecord{
		Anchor:          anchor,
		AnchorCreatedAt: anchorCreatedAt,
		PreHead:         preHead,
		Tree:            tree,
		Commit:          commit,
		CreatedAt:       time.Now().Unix(),
	}
	if _, err := runGit(w.Path, nil, "update-ref", undoRef(sessionID, rec), commit); err != nil {
		slog().Printf("undo: git update-ref failed %s", gitFailureSummary(err))
		return
	}

	recs := w.readUndoIndex(sessionID)
	recs = append(recs, rec)
	if limit := w.undoCheckpointLimit(); len(recs) > limit {
		for _, old := range recs[:len(recs)-limit] {
			if _, err := runGit(w.Path, nil, "update-ref", "-d", undoRef(sessionID, old)); err != nil {
				slog().Printf("Undo stale cleanup failed %s", gitFailureSummary(err))
			}
		}
		recs = recs[len(recs)-limit:]
	}
	w.writeUndoIndex(sessionID, recs)
	slog().Printf("Undo checkpoint created: session=%s anchor=%s pre_head=%s unborn=%v", sessionID, anchor, preHead, unborn)
}

// restoreUndo 把工作树恢复到指定 anchor 的快照；返回是否真做了文件级恢复。
func (w *workspace) restoreUndo(ctx context.Context, sessionID, anchor string) bool {
	recs := w.readUndoIndex(sessionID)
	idx := -1
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Anchor == anchor {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	rec := recs[idx]
	idxFile := filepath.Join(w.undoIndexDir(), ".index-"+randHex(8))
	env := []string{"GIT_INDEX_FILE=" + idxFile}
	defer os.Remove(idxFile)

	if _, err := runGit(w.Path, env, "read-tree", rec.Tree); err != nil {
		slog().Printf("undo: git read-tree failed %s", gitFailureSummary(err))
		return false
	}
	if _, err := runGit(w.Path, env, "checkout-index", "-a", "-f"); err != nil {
		slog().Printf("undo: git checkout-index failed %s", gitFailureSummary(err))
		return false
	}
	if _, err := runGit(w.Path, nil, "update-ref", "-d", undoRef(sessionID, rec)); err != nil {
		slog().Printf("undo: git update-ref -d failed %s", gitFailureSummary(err))
	}
	recs = append(recs[:idx], recs[idx+1:]...)
	w.writeUndoIndex(sessionID, recs)
	return true
}

// remainingUndoRecords 返回剩余记录（HTTP 响应体用。原版返回 JSON 数组，可能为空）。
func (w *workspace) remainingUndoRecords(sessionID string) []undoRecord {
	recs := w.readUndoIndex(sessionID)
	if recs == nil {
		return []undoRecord{}
	}
	return recs
}
