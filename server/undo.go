package server

// undo.go — 文件级 undo 快照（Stage 5）。
//
// 每轮把工作树存为 refs/admAgent/undo/<session>/<anchor> 下的 commit；
// <数据目录>/undo/<session>.json 保留原有 JSON 字段，清空后仍写 null。
// 索引与备份均在同目录原子替换；有效索引是权威列表，恢复 anchor 会丢弃整个尾部。
// 索引缺失或损坏时，只从备份和具有本服务提交标记的 undo refs 恢复，绝不清理未知 ref。
// 同进程内按数据目录及工作树共享锁，覆盖跨 workspace、跨 session 的快照和 checkout。
// 非 git 工作区仍退化为仅回滚对话；checkout-index 不删除未跟踪文件。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	defaultUndoCheckpoints = 10
	maxUndoCheckpoints     = 100
	undoRefPrefix          = "refs/admAgent/undo"
	undoMetadataPrefix     = "admAgent undo metadata "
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

// 元数据留在 commit 中，索引全损时也能找回 anchor 时间和同秒内的先后顺序。
type undoCommitMetadata struct {
	Record undoRecord `json:"record"`
	Order  int64      `json:"order"`
}

type undoCandidate struct {
	record undoRecord
	order  int64
}

var undoLocks sync.Map // 规范路径 -> *sync.Mutex；不能绑定到短生命周期的 workspace。

// session 和 anchor 同时用于文件名和 git ref，使用各平台一致的单段规则。
func validUndoComponent(s string) bool {
	if s == "" || s == "@" || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") ||
		strings.Contains(s, "..") || strings.Contains(s, "@{") || strings.HasSuffix(strings.ToLower(s), ".lock") {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("/\\~^:?*[<>\"|", r) {
			return false
		}
	}
	// Windows 设备名即使带 .json 后缀也不是普通文件。
	base := strings.ToUpper(strings.SplitN(s, ".", 2)[0])
	if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" ||
		(len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9') {
		return false
	}
	return true
}

func validUndoObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

func validUndoRecord(rec undoRecord) bool {
	return validUndoComponent(rec.Anchor) && validUndoObjectID(rec.Tree) && validUndoObjectID(rec.Commit) &&
		(rec.PreHead == "" || validUndoObjectID(rec.PreHead))
}

func undoLog(category string, err error) {
	// 不记录索引内容、非法 ID 或 git stderr；类别足够区分各类安全降级。
	slog().Printf("undo: category=%s %s", category, gitFailureSummary(err))
}

func undoCanonicalPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	// 数据目录可能尚未创建，仍需解析已存在父目录的符号链接。
	parent := abs
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(parent); err == nil {
			abs = filepath.Join(append([]string{resolved}, tail...)...)
			break
		}
		next := filepath.Dir(parent)
		if next == parent {
			break
		}
		tail = append([]string{filepath.Base(parent)}, tail...)
		parent = next
	}
	if runtime.GOOS == "windows" {
		abs = strings.ToLower(abs)
	}
	return abs
}

func (w *workspace) lockUndo() func() {
	root := w.Path
	if top, err := runGit(w.Path, nil, "rev-parse", "--show-toplevel"); err == nil && top != "" {
		root = top
	}
	keys := []string{"data:" + undoCanonicalPath(w.dataDir), "tree:" + undoCanonicalPath(root)}
	sort.Strings(keys)
	locks := make([]*sync.Mutex, 0, len(keys))
	for _, key := range keys {
		value, _ := undoLocks.LoadOrStore(key, &sync.Mutex{})
		mu := value.(*sync.Mutex)
		mu.Lock()
		locks = append(locks, mu)
	}
	return func() {
		for i := len(locks) - 1; i >= 0; i-- {
			locks[i].Unlock()
		}
	}
}

func (w *workspace) undoIndexDir() string {
	return filepath.Join(w.dataDir, "undo")
}

func (w *workspace) undoIndexPath(sessionID string) string {
	if !validUndoComponent(sessionID) {
		return ""
	}
	return filepath.Join(w.undoIndexDir(), sessionID+".json")
}

func decodeUndoIndex(data []byte) ([]undoRecord, error) {
	var recs []undoRecord
	if err := json.Unmarshal(data, &recs); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(recs))
	for _, rec := range recs {
		if !validUndoRecord(rec) || seen[rec.Anchor] {
			return nil, errors.New("invalid undo record")
		}
		seen[rec.Anchor] = true
	}
	return recs, nil
}

func readUndoFile(path string) ([]byte, []undoRecord, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("undo index is not a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	recs, err := decodeUndoIndex(data)
	return data, recs, err
}

// 原子写入失败时不触碰原文件；不先删除目标，Windows 也由 Rename 替换。
func atomicWriteUndoFile(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0o644); err == nil {
		var n int
		n, err = file.Write(data)
		if err == nil && n != len(data) {
			err = io.ErrShortWrite
		}
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}

// writeUndoIndex 返回错误，由调用者决定 ref 回滚/清理；nil 和空切片仍写 null。
func (w *workspace) writeUndoIndex(sessionID string, recs []undoRecord) error {
	if !validUndoComponent(sessionID) {
		undoLog("invalid_session", nil)
		return errors.New("invalid undo session")
	}
	unlock := w.lockUndo()
	defer unlock()
	return w.writeUndoIndexLocked(sessionID, recs)
}

func (w *workspace) writeUndoIndexLocked(sessionID string, recs []undoRecord) error {
	if !validUndoComponent(sessionID) {
		return errors.New("invalid undo session")
	}
	data := []byte("null")
	if len(recs) > 0 {
		var err error
		data, err = json.MarshalIndent(recs, "", "  ")
		if err != nil {
			return err
		}
		if _, err := decodeUndoIndex(data); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(w.undoIndexDir(), 0o755); err != nil {
		return err
	}
	path := w.undoIndexPath(sessionID)
	backup := data
	if old, _, err := readUndoFile(path); err == nil {
		backup = old
	} else if old, _, err := readUndoFile(path + ".bak"); err == nil {
		// 修复损坏主索引时，不让坏数据覆盖最后一份有效备份。
		backup = old
	}
	if err := atomicWriteUndoFile(path+".bak", backup); err != nil {
		return fmt.Errorf("undo backup: %w", err)
	}
	if err := atomicWriteUndoFile(path, data); err != nil {
		return fmt.Errorf("undo index: %w", err)
	}
	return nil
}

// readUndoIndex 的调用接口不变；修复与读改写同样受共享锁保护。
func (w *workspace) readUndoIndex(sessionID string) []undoRecord {
	if !validUndoComponent(sessionID) {
		undoLog("invalid_session", nil)
		return nil
	}
	unlock := w.lockUndo()
	defer unlock()
	recs, err := w.readUndoIndexLocked(sessionID)
	if err != nil {
		undoLog("index_read_failed", err)
	}
	return recs
}

func (w *workspace) readUndoIndexLocked(sessionID string) ([]undoRecord, error) {
	if !validUndoComponent(sessionID) {
		return nil, errors.New("invalid undo session")
	}
	path := w.undoIndexPath(sessionID)
	_, recs, indexErr := readUndoFile(path)
	var backup []undoRecord
	var backupErr error
	if indexErr == nil {
		_, backup, backupErr = readUndoFile(path + ".bak")
		if len(recs) == 0 && backupErr != nil {
			if errors.Is(backupErr, os.ErrNotExist) {
				undoLog("missing_backup", backupErr)
			} else {
				undoLog("corrupt_backup", backupErr)
			}
			// 有效空索引优先于无法验证的旧 refs，避免复活已撤销/淘汰快照。
			return recs, nil
		}
	} else if errors.Is(indexErr, os.ErrNotExist) {
		undoLog("missing_index", indexErr)
	} else {
		undoLog("corrupt_index", indexErr)
	}
	candidates, err := w.scanUndoRefs(sessionID)
	if err != nil {
		return recs, err
	}
	byAnchor := make(map[string]undoCandidate, len(candidates))
	for _, candidate := range candidates {
		byAnchor[candidate.record.Anchor] = candidate
	}
	if indexErr == nil {
		valid := make([]undoRecord, 0, len(recs))
		indexed := make(map[string]bool, len(recs))
		var maxOrder int64
		for _, rec := range recs {
			if candidate, ok := byAnchor[rec.Anchor]; ok && sameUndoObject(rec, candidate.record) {
				valid = append(valid, rec)
				indexed[rec.Anchor] = true
				if candidate.order > maxOrder {
					maxOrder = candidate.order
				}
			} else {
				undoLog("broken_ref", nil)
			}
		}
		if backupErr != nil {
			if errors.Is(backupErr, os.ErrNotExist) {
				undoLog("missing_backup", backupErr)
			} else {
				undoLog("corrupt_backup", backupErr)
			}
			return valid, nil
		}
		backupAnchors := make(map[string]bool, len(backup))
		var backupMaxOrder int64
		if backupErr == nil {
			for _, rec := range backup {
				backupAnchors[rec.Anchor] = true
				if candidate, ok := byAnchor[rec.Anchor]; ok && sameUndoObject(rec, candidate.record) && candidate.order > backupMaxOrder {
					backupMaxOrder = candidate.order
				}
			}
		}
		if len(valid) == 0 {
			maxOrder = backupMaxOrder
		}
		var pending []undoCandidate
		for _, candidate := range candidates {
			if !indexed[candidate.record.Anchor] && !backupAnchors[candidate.record.Anchor] && candidate.order > maxOrder {
				pending = append(pending, candidate)
			}
		}
		if len(pending) == 0 {
			return valid, nil
		}
		sort.Slice(pending, func(i, j int) bool { return pending[i].order < pending[j].order })
		for _, candidate := range pending {
			valid = append(valid, candidate.record)
		}
		var evicted []undoRecord
		if limit := w.undoCheckpointLimit(); len(valid) > limit {
			evicted = valid[:len(valid)-limit]
			valid = valid[len(valid)-limit:]
		}
		if err := w.writeUndoIndexLocked(sessionID, valid); err != nil {
			undoLog("recovery_write_failed", err)
			return recs, err
		}
		w.deleteUndoRefs(sessionID, evicted)
		undoLog("recovered_pending_ref", nil)
		return valid, nil
	}
	backupErr = nil
	_, backup, backupErr = readUndoFile(path + ".bak")
	if backupErr != nil {
		if errors.Is(backupErr, os.ErrNotExist) {
			undoLog("missing_backup", backupErr)
		} else {
			undoLog("corrupt_backup", backupErr)
		}
	} else {
		undoLog("recovered_backup", nil)
		// 备份保留 legacy ref 的 anchor 时间；只有 commit/ref 仍存在且身份吻合才恢复。
		for _, rec := range backup {
			if candidate, ok := byAnchor[rec.Anchor]; ok && sameUndoObject(rec, candidate.record) {
				candidate.record = rec
				byAnchor[rec.Anchor] = candidate
			}
		}
	}
	candidates = candidates[:0]
	for _, candidate := range byAnchor {
		candidates = append(candidates, candidate)
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.order != b.order {
			return a.order < b.order
		}
		if a.record.AnchorCreatedAt != b.record.AnchorCreatedAt {
			return a.record.AnchorCreatedAt < b.record.AnchorCreatedAt
		}
		return a.record.Anchor < b.record.Anchor
	})
	recs = nil
	for _, candidate := range candidates {
		recs = append(recs, candidate.record)
	}
	if len(recs) > 0 {
		undoLog("recovered_refs", nil)
	}
	if len(recs) > 0 || !errors.Is(indexErr, os.ErrNotExist) || backupErr == nil {
		if err := w.writeUndoIndexLocked(sessionID, recs); err != nil {
			undoLog("recovery_write_failed", err)
			return recs, err
		}
	}
	return recs, nil
}

func sameUndoObject(a, b undoRecord) bool {
	return a.Anchor == b.Anchor && a.Commit == b.Commit && a.Tree == b.Tree && a.PreHead == b.PreHead
}

// 只枚举精确 session 命名空间；symbolic ref、嵌套 ref、无提交标记的 ref 一律不认领。
func (w *workspace) scanUndoRefs(sessionID string) ([]undoCandidate, error) {
	prefix := undoRefPrefix + "/" + sessionID + "/"
	cmd := exec.Command("git", "for-each-ref", "--format=%(refname)%09%(objectname)%09%(symref)", prefix)
	cmd.Dir = w.Path
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if stderr.Len() > 0 {
		// git 对部分 broken loose refs 只发 warning，退出码仍为零。
		undoLog("broken_ref", err)
	}
	if err != nil {
		undoLog("ref_scan_failed", err)
		return nil, err
	}
	var candidates []undoCandidate
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || !strings.HasPrefix(fields[0], prefix) || fields[2] != "" {
			undoLog("unknown_ref", nil)
			continue
		}
		anchor := strings.TrimPrefix(fields[0], prefix)
		if !validUndoComponent(anchor) || !validUndoObjectID(fields[1]) {
			undoLog("unknown_ref", nil)
			continue
		}
		candidate, ok := w.undoRecordFromCommit(sessionID, anchor, fields[1])
		if ok {
			candidates = append(candidates, candidate)
		}
	}
	return candidates, nil
}

func (w *workspace) undoRecordFromCommit(sessionID, anchor, commit string) (undoCandidate, bool) {
	out, err := runGit(w.Path, []string{"GIT_NO_REPLACE_OBJECTS=1"}, "show", "-s", "--format=%T%n%P%n%ct%n%B", commit, "--")
	if err != nil {
		undoLog("broken_ref", err)
		return undoCandidate{}, false
	}
	parts := strings.SplitN(out, "\n", 4)
	if len(parts) != 4 || !validUndoObjectID(parts[0]) || (parts[1] != "" && !validUndoObjectID(parts[1])) {
		undoLog("unknown_ref", nil)
		return undoCandidate{}, false
	}
	created, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		undoLog("unknown_ref", err)
		return undoCandidate{}, false
	}
	header := "admAgent undo snapshot session=" + sessionID
	rec := undoRecord{Anchor: anchor, AnchorCreatedAt: created, PreHead: parts[1], Tree: parts[0], Commit: commit, CreatedAt: created}
	candidate := undoCandidate{record: rec, order: created * int64(time.Second)}
	if parts[3] == header {
		return candidate, true // 旧版本没有附加 JSON 元数据。
	}
	prefix := header + "\n\n" + undoMetadataPrefix
	if !strings.HasPrefix(parts[3], prefix) {
		undoLog("unknown_ref", nil)
		return undoCandidate{}, false
	}
	var meta undoCommitMetadata
	if err := json.Unmarshal([]byte(strings.TrimPrefix(parts[3], prefix)), &meta); err != nil {
		undoLog("unknown_ref", err)
		return undoCandidate{}, false
	}
	if meta.Record.Commit != "" || meta.Record.Anchor != anchor || meta.Record.Tree != rec.Tree || meta.Record.PreHead != rec.PreHead || meta.Order <= 0 {
		undoLog("unknown_ref", nil)
		return undoCandidate{}, false
	}
	meta.Record.Commit = commit
	if !validUndoRecord(meta.Record) {
		undoLog("unknown_ref", nil)
		return undoCandidate{}, false
	}
	return undoCandidate{record: meta.Record, order: meta.Order}, true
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

func undoRef(sessionID string, rec undoRecord) string {
	if !validUndoComponent(sessionID) || !validUndoComponent(rec.Anchor) {
		return ""
	}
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

func isGitWorktree(dir string) bool {
	out, err := runGit(dir, nil, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

func ensureDataDirIgnored(dataDir string) {
	path := filepath.Join(dataDir, ".gitignore")
	if _, err := os.Stat(path); err == nil {
		return
	}
	_ = os.WriteFile(path, []byte("*\n"), 0o644)
}

// 删除时使用 no-deref 和旧 OID 比较，绝不追随符号 ref 删除用户 branch。
func (w *workspace) deleteUndoRefs(sessionID string, recs []undoRecord) {
	for _, rec := range recs {
		if !validUndoComponent(sessionID) || !validUndoRecord(rec) {
			undoLog("unknown_ref", nil)
			continue
		}
		ref := undoRef(sessionID, rec)
		if _, err := runGit(w.Path, nil, "symbolic-ref", "-q", ref); err == nil {
			undoLog("unknown_ref", nil)
			continue
		}
		candidate, ok := w.undoRecordFromCommit(sessionID, rec.Anchor, rec.Commit)
		if !ok || !sameUndoObject(rec, candidate.record) {
			continue
		}
		if _, err := runGit(w.Path, nil, "update-ref", "--no-deref", "-d", ref, rec.Commit); err != nil {
			undoLog("ref_cleanup_failed", err)
		}
	}
}

// maybeSnapshot 在轮次开始造快照，整个读索引/采集/持久化过程不可与 checkout 交错。
func (w *workspace) maybeSnapshot(sessionID, anchor string, anchorCreatedAt int64) {
	if !validUndoComponent(sessionID) {
		undoLog("invalid_session", nil)
		return
	}
	if !validUndoComponent(anchor) {
		undoLog("invalid_anchor", nil)
		return
	}
	unlock := w.lockUndo()
	defer unlock()
	if !isGitWorktree(w.Path) {
		return
	}
	if err := os.MkdirAll(w.undoIndexDir(), 0o755); err != nil {
		undoLog("temp_root_failed", err)
		return
	}
	ensureDataDirIgnored(w.dataDir)
	recs, err := w.readUndoIndexLocked(sessionID)
	if err != nil {
		undoLog("snapshot_index_read_failed", err)
		return
	}
	for _, rec := range recs {
		if rec.Anchor == anchor {
			return // 重试同一轮不能覆盖原快照。
		}
	}
	idxFile := filepath.Join(w.undoIndexDir(), ".index-"+randHex(8))
	env := []string{"GIT_INDEX_FILE=" + idxFile}
	defer os.Remove(idxFile)
	defer os.Remove(idxFile + ".lock")
	if _, err := runGit(w.Path, env, "add", "-A"); err != nil {
		undoLog("snapshot_add_failed", err)
		return
	}
	tree, err := runGit(w.Path, env, "write-tree")
	if err != nil || !validUndoObjectID(tree) {
		undoLog("snapshot_tree_failed", err)
		return
	}
	preHead, err := runGit(w.Path, nil, "rev-parse", "--verify", "HEAD")
	if err != nil || !validUndoObjectID(preHead) {
		preHead = ""
	}
	now := time.Now()
	rec := undoRecord{Anchor: anchor, AnchorCreatedAt: anchorCreatedAt, PreHead: preHead, Tree: tree, CreatedAt: now.Unix()}
	metadata, err := json.Marshal(undoCommitMetadata{Record: rec, Order: now.UnixNano()})
	if err != nil {
		undoLog("snapshot_metadata_failed", err)
		return
	}
	message := "admAgent undo snapshot session=" + sessionID + "\n\n" + undoMetadataPrefix + string(metadata)
	commitArgs := []string{"commit-tree", tree, "-m", message}
	if preHead != "" {
		commitArgs = append(commitArgs, "-p", preHead)
	}
	commit, err := runGit(w.Path, nil, commitArgs...)
	if err != nil || !validUndoObjectID(commit) {
		undoLog("snapshot_commit_failed", err)
		return
	}
	rec.Commit = commit
	// 只创建不存在的 ref；未知或损坏 ref 占用名称时安全跳过，不覆盖。
	if _, err := runGit(w.Path, nil, "update-ref", "--no-deref", undoRef(sessionID, rec), commit, strings.Repeat("0", len(commit))); err != nil {
		undoLog("snapshot_ref_failed", err)
		return
	}
	recs = append(recs, rec)
	var evicted []undoRecord
	if limit := w.undoCheckpointLimit(); len(recs) > limit {
		evicted = recs[:len(recs)-limit]
		recs = recs[len(recs)-limit:]
	}
	if err := w.writeUndoIndexLocked(sessionID, recs); err != nil {
		undoLog("index_write_failed", err)
		w.deleteUndoRefs(sessionID, []undoRecord{rec})
		return
	}
	w.deleteUndoRefs(sessionID, evicted)
	slog().Printf("Undo checkpoint created: session=%s anchor=%s pre_head=%s unborn=%v", sessionID, anchor, preHead, preHead == "")
}

// restoreUndo 恢复后删除指定 anchor 及其之后的全部记录；持久化成功后才删 refs。
func (w *workspace) restoreUndo(ctx context.Context, sessionID, anchor string) bool {
	if !validUndoComponent(sessionID) {
		undoLog("invalid_session", nil)
		return false
	}
	if !validUndoComponent(anchor) {
		undoLog("invalid_anchor", nil)
		return false
	}
	unlock := w.lockUndo()
	defer unlock()
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	recs, err := w.readUndoIndexLocked(sessionID)
	if err != nil {
		undoLog("restore_index_read_failed", err)
		return false
	}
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
	if err := os.MkdirAll(w.undoIndexDir(), 0o755); err != nil {
		undoLog("temp_root_failed", err)
		return false
	}
	idxFile := filepath.Join(w.undoIndexDir(), ".index-"+randHex(8))
	env := []string{"GIT_INDEX_FILE=" + idxFile}
	defer os.Remove(idxFile)
	defer os.Remove(idxFile + ".lock")
	if _, err := runGit(w.Path, env, "read-tree", recs[idx].Tree); err != nil {
		undoLog("restore_tree_failed", err)
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if _, err := runGit(w.Path, env, "checkout-index", "-a", "-f"); err != nil {
		undoLog("restore_checkout_failed", err)
		return false
	}
	if err := w.writeUndoIndexLocked(sessionID, recs[:idx]); err != nil {
		// 文件可能已还原，但旧索引和 refs 必须保留，允许重试，不能报告成功。
		undoLog("restore_index_write_failed", err)
		return false
	}
	w.deleteUndoRefs(sessionID, recs[idx:])
	return true
}

// remainingUndoRecords 保持 HTTP 响应为空数组而不是 null。
func (w *workspace) remainingUndoRecords(sessionID string) []undoRecord {
	recs := w.readUndoIndex(sessionID)
	if recs == nil {
		return []undoRecord{}
	}
	return recs
}
