package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Store 是工作区的 SQLite 存储（<workdir>/.admAgent/admAgent.db）。
//
// DDL 逐字节还原自 admAgent.exe 内嵌的 goose 迁移 SQL；goose 版本记录
// 与真实工作区数据库（goose_db_version 的 10 条 applied 记录）一致，
// 因此真实 admAgent 打开本实现创建的库时不会重放迁移，反之亦然。
type Store struct {
	db        *sql.DB
	recallKey string

	// 测试注入点；正式索引始终从压缩消息表按需读取。
	loadRecallEntriesForTest func(string) ([]archivedEntry, error)
}

// gooseVersions 是真实 v0.4.x admAgent 应用过的全部迁移版本（取证自
// D:\SoftManager\.admAgent\admAgent.db 的 goose_db_version 表）。
var gooseVersions = []int64{
	0,
	20250424200609,
	20250515105448,
	20250624000000,
	20250627000000,
	20250810000000,
	20250812000000,
	20260127000000,
	20260713000000,
	20260922000000,
}

// schemaStatements 是幂等的最终 schema（CREATE ... IF NOT EXISTS + 触发器）。
var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS sessions (
    id TEXT PRIMARY KEY,
    parent_session_id TEXT,
    title TEXT NOT NULL,
    message_count INTEGER NOT NULL DEFAULT 0 CHECK (message_count >= 0),
    prompt_tokens  INTEGER NOT NULL DEFAULT 0 CHECK (prompt_tokens >= 0),
    completion_tokens  INTEGER NOT NULL DEFAULT 0 CHECK (completion_tokens>= 0),
    cost REAL NOT NULL DEFAULT 0.0 CHECK (cost >= 0.0),
    updated_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);`,
	`CREATE TRIGGER IF NOT EXISTS update_sessions_updated_at
AFTER UPDATE ON sessions
BEGIN
UPDATE sessions SET updated_at = strftime('%s', 'now')
WHERE id = new.id;
END;`,
	`CREATE TABLE IF NOT EXISTS files (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    path TEXT NOT NULL,
    content TEXT NOT NULL,
    version INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE,
    UNIQUE(path, session_id, version)
);`,
	`CREATE INDEX IF NOT EXISTS idx_files_session_id ON files (session_id);`,
	`CREATE INDEX IF NOT EXISTS idx_files_path ON files (path);`,
	`CREATE TRIGGER IF NOT EXISTS update_files_updated_at
AFTER UPDATE ON files
BEGIN
UPDATE files SET updated_at = strftime('%s', 'now')
WHERE id = new.id;
END;`,
	`CREATE TABLE IF NOT EXISTS messages (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    role TEXT NOT NULL,
    parts TEXT NOT NULL default '[]',
    model TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    finished_at INTEGER,
    FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
);`,
	`CREATE INDEX IF NOT EXISTS idx_messages_session_id ON messages (session_id);`,
	`CREATE TRIGGER IF NOT EXISTS update_messages_updated_at
AFTER UPDATE ON messages
BEGIN
UPDATE messages SET updated_at = strftime('%s', 'now')
WHERE id = new.id;
END;`,
	`CREATE TRIGGER IF NOT EXISTS update_session_message_count_on_insert
AFTER INSERT ON messages
BEGIN
UPDATE sessions SET
    message_count = message_count + 1
WHERE id = new.session_id;
END;`,
	`CREATE TRIGGER IF NOT EXISTS update_session_message_count_on_delete
AFTER DELETE ON messages
BEGIN
UPDATE sessions SET
    message_count = message_count - 1
WHERE id = old.session_id;
END;`,
	`CREATE TABLE IF NOT EXISTS read_files (
    session_id TEXT NOT NULL CHECK (session_id != ''),
    path TEXT NOT NULL CHECK (path != ''),
    read_at INTEGER NOT NULL,
    FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE,
    PRIMARY KEY (path, session_id)
);`,
	`CREATE INDEX IF NOT EXISTS idx_read_files_session_id ON read_files (session_id);`,
	`CREATE INDEX IF NOT EXISTS idx_read_files_path ON read_files (path);`,
	`CREATE TABLE IF NOT EXISTS recall_counters (
		session_id TEXT PRIMARY KEY,
		next_turn INTEGER NOT NULL DEFAULT 1 CHECK (next_turn > 0),
		FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
	);`,
	`CREATE TABLE IF NOT EXISTS goose_db_version (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    version_id INTEGER NOT NULL,
    is_applied INTEGER NOT NULL,
    tstamp TIMESTAMP DEFAULT (datetime('now'))
);`,
}

// 后期迁移追加的列（按表 -> 列清单），旧库补列用。
var laterColumns = map[string][]string{
	"sessions":   {"summary_message_id TEXT", "todos TEXT"},
	"messages":   {"provider TEXT", "is_summary_message INTEGER DEFAULT 0 NOT NULL", "is_compressed INTEGER NOT NULL DEFAULT 0", "recall_turn INTEGER"},
	"read_files": {"path_key TEXT", "content_sha256 TEXT NOT NULL DEFAULT ''", "content_size INTEGER NOT NULL DEFAULT 0", "read_complete INTEGER NOT NULL DEFAULT 0"},
}

// OpenStore 打开（或创建）工作区数据库并同步 schema。
//
// ADMX 使用 <workdir>/.admx/admx.db，与真实 admAgent 数据库隔离；首次启动且新目录
// 尚不存在时，只迁移旧 .admAgent 数据库文件，避免覆盖已经建立的 ADMX 数据。
func OpenStore(workdir string) (*Store, error) {
	if err := migrateLegacyWorkspaceData(workdir); err != nil {
		return nil, err
	}
	dataDir := filepath.Join(workdir, ".admx")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "admx.db")
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	key, err := filepath.Abs(dbPath)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	s := &Store{db: db, recallKey: filepath.Clean(key)}
	if err := s.syncSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// migrateLegacyWorkspaceData 仅在 ADMX 数据目录尚不存在时迁移旧数据库及 WAL 文件。
func migrateLegacyWorkspaceData(workdir string) error {
	if os.Getenv("ADMAGENT_DATA_DIR") != "" {
		return nil // 测试隔离
	}
	src := filepath.Join(workdir, ".admAgent")
	dst := filepath.Join(workdir, ".admx")
	if _, err := os.Stat(dst); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	st, err := os.Stat(src)
	if err != nil || !st.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	copied := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "admAgent.db") {
			continue
		}
		name := entry.Name()
		target := strings.Replace(name, "admAgent.db", "admx.db", 1)
		if err := copyFile(filepath.Join(src, name), filepath.Join(dst, target)); err != nil {
			return err
		}
		copied++
	}
	if copied > 0 {
		slog().Printf("migrate: 工作区旧数据已迁移 database_files=%d", copied)
	}
	return nil
}
func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// syncSchema 幂等同步 schema：建表/索引/触发器，补缺失列，登记 goose 版本。
func (s *Store) syncSchema() error {
	for _, stmt := range schemaStatements {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("schema 同步失败: %w\nSQL: %s", err, stmt)
		}
	}
	for table, cols := range laterColumns {
		existing := map[string]bool{}
		rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
		if err != nil {
			continue
		}
		for rows.Next() {
			var cid int
			var name, typ string
			var notNull, pk int
			var dflt any
			_ = rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk)
			existing[name] = true
		}
		rows.Close()
		for _, c := range cols {
			name := strings.Fields(c)[0]
			if existing[name] {
				continue
			}
			if _, err := s.db.Exec("ALTER TABLE " + table + " ADD COLUMN " + c); err != nil {
				return fmt.Errorf("补列失败 %s.%s: %w", table, name, err)
			}
		}
	}
	if _, err := s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_session_recall_turn
		ON messages (session_id, recall_turn) WHERE recall_turn IS NOT NULL`); err != nil {
		return fmt.Errorf("创建 recall 编号索引失败: %w", err)
	}
	// 登记 goose 版本（幂等：只插真实库中不存在的版本行）
	for _, v := range gooseVersions {
		var cnt int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM goose_db_version WHERE version_id = ?`, v).Scan(&cnt); err == nil && cnt == 0 {
			_, _ = s.db.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, v)
		}
	}
	return nil
}

// Close 关闭数据库并摘除该 store 持有的召回快照。
func (s *Store) Close() error {
	recallWriteMu.Lock()
	defer recallWriteMu.Unlock()
	s.invalidateAllRecallIndices()
	return s.db.Close()
}

// nowSec 返回当前 Unix 秒。
func nowSec() int64 { return time.Now().Unix() }

func newID() string {
	return randUUID()
}

// ===== Session CRUD =====

// CreateSession 建立会话并发布前组装 Session 结构。
func (s *Store) CreateSession(parentID, title string, todos []Todo) (Session, error) {
	sess := Session{
		ID:              newID(),
		ParentSessionID: parentID,
		Title:           title,
		Todos:           todos,
		CreatedAt:       nowSec(),
		UpdatedAt:       nowSec(),
	}
	todosJSON := "[]"
	if len(todos) > 0 {
		if b, err := json.Marshal(todos); err == nil {
			todosJSON = string(b)
		}
	}
	_, err := s.db.Exec(
		`INSERT INTO sessions (id, parent_session_id, title, message_count, prompt_tokens, completion_tokens, cost, updated_at, created_at, summary_message_id, todos)
		 VALUES (?, ?, ?, 0, 0, 0, 0.0, ?, ?, '', ?)`,
		sess.ID, sess.ParentSessionID, sess.Title, sess.UpdatedAt, sess.CreatedAt, todosJSON)
	if err != nil {
		return Session{}, err
	}
	return sess, nil
}

// GetSession 读单个会话。
func (s *Store) GetSession(id string) (Session, error) {
	row := s.db.QueryRow(`SELECT id, parent_session_id, title, message_count, prompt_tokens, completion_tokens, cost, updated_at, created_at, summary_message_id, todos FROM sessions WHERE id = ?`, id)
	return scanSession(row)
}

// ListSessions 按更新时间倒序列出会话。
func (s *Store) ListSessions() ([]Session, error) {
	rows, err := s.db.Query(`SELECT id, parent_session_id, title, message_count, prompt_tokens, completion_tokens, cost, updated_at, created_at, summary_message_id, todos FROM sessions ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			continue
		}
		out = append(out, sess)
	}
	return out, nil
}

type rowScanner interface{ Scan(dest ...any) error }

func scanSession(row rowScanner) (Session, error) {
	var sess Session
	var todosJSON string
	err := row.Scan(&sess.ID, &sess.ParentSessionID, &sess.Title, &sess.MessageCount,
		&sess.PromptTokens, &sess.CompletionTokens, &sess.Cost,
		&sess.UpdatedAt, &sess.CreatedAt, &sess.SummaryMessageID, &todosJSON)
	if err != nil {
		return Session{}, err
	}
	if todosJSON != "" && todosJSON != "null" {
		_ = json.Unmarshal([]byte(todosJSON), &sess.Todos)
	}
	if sess.Todos == nil {
		sess.Todos = []Todo{}
	}
	return sess, nil
}

// UpdateSessionTitle 更新会话标题。
func (s *Store) UpdateSessionTitle(id, title string) error {
	_, err := s.db.Exec(`UPDATE sessions SET title = ? WHERE id = ?`, title, id)
	return err
}

// UpdateSessionTitleIfMatch 仅在标题仍等于 expected 时更新，避免迟到的自动标题覆盖用户改名。
func (s *Store) UpdateSessionTitleIfMatch(id, expected, title string) (bool, error) {
	result, err := s.db.Exec(`UPDATE sessions SET title = ? WHERE id = ? AND title = ?`, title, id, expected)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows > 0, nil
}

// UpdateSessionTodos 更新会话任务清单。
func (s *Store) UpdateSessionTodos(id string, todos []Todo) error {
	b, err := json.Marshal(todos)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE sessions SET todos = ? WHERE id = ?`, string(b), id)
	return err
}

// AddSessionTokens 累加 token 用量。
func (s *Store) AddSessionTokens(id string, prompt, completion int64) error {
	_, err := s.db.Exec(`UPDATE sessions SET prompt_tokens = prompt_tokens + ?, completion_tokens = completion_tokens + ? WHERE id = ?`, prompt, completion, id)
	return err
}

// UpdateContextTokens 更新上下文用量估计。
func (s *Store) UpdateContextTokens(id string, ctxTokens int64) error {
	_, err := s.db.Exec(`UPDATE sessions SET prompt_tokens = ? WHERE id = ? AND prompt_tokens < ?`, ctxTokens, id, ctxTokens)
	_ = err
	return nil
}

// DeleteSession 删除会话（消息由外键级联删除，计数由触发器维护）。
func (s *Store) DeleteSession(id string) error {
	recallWriteMu.Lock()
	defer recallWriteMu.Unlock()
	_, err := s.db.Exec(`DELETE FROM sessions WHERE id = ?`, id)
	if err == nil {
		s.invalidateRecallIndex(id)
	}
	return err
}

// ===== Message CRUD =====

// CreateMessage 插入一条消息（parts 序列化为 JSON 文本）。
func (s *Store) CreateMessage(sessionID, role string, parts []Part, model, provider string) (Message, error) {
	b, err := json.Marshal(parts)
	if err != nil {
		return Message{}, err
	}
	msg := Message{
		ID:        newID(),
		SessionID: sessionID,
		Role:      role,
		Parts:     parts,
		Model:     model,
		Provider:  provider,
		CreatedAt: nowSec(),
		UpdatedAt: nowSec(),
	}
	_, err = s.db.Exec(
		`INSERT INTO messages (id, session_id, role, parts, model, provider, created_at, updated_at, finished_at, is_summary_message, is_compressed)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, 0, 0)`,
		msg.ID, msg.SessionID, msg.Role, string(b), msg.Model, msg.Provider, msg.CreatedAt, msg.UpdatedAt)
	if err != nil {
		return Message{}, err
	}
	return msg, nil
}

// UpdateMessageParts 覆盖消息的 parts（流式增量落库）。
func (s *Store) UpdateMessageParts(id string, parts []Part) error {
	b, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	result, err := s.db.Exec(`UPDATE messages SET parts = ?, updated_at = ? WHERE id = ?`, string(b), nowSec(), id)
	return checkMessageWrite(result, err)
}

// FinishMessage 标记消息完成时间。
func (s *Store) FinishMessage(id string) error {
	result, err := s.db.Exec(`UPDATE messages SET finished_at = ? WHERE id = ?`, nowSec(), id)
	return checkMessageWrite(result, err)
}

func checkMessageWrite(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sql.ErrNoRows
	}
	return err
}

// ListMessages 按创建顺序返回会话全部消息。
func (s *Store) ListMessages(sessionID string) ([]Message, error) {
	rows, err := s.db.Query(`SELECT id, session_id, role, parts, model, provider, created_at, updated_at FROM messages WHERE session_id = ? ORDER BY created_at ASC, rowid ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var msg Message
		var partsJSON string
		if err := rows.Scan(&msg.ID, &msg.SessionID, &msg.Role, &partsJSON, &msg.Model, &msg.Provider, &msg.CreatedAt, &msg.UpdatedAt); err != nil {
			continue
		}
		_ = json.Unmarshal([]byte(partsJSON), &msg.Parts)
		if msg.Parts == nil {
			msg.Parts = []Part{}
		}
		out = append(out, msg)
	}
	return out, nil
}

// ListUserMessages 列出会话的用户消息。
func (s *Store) ListUserMessages(sessionID string) ([]Message, error) {
	all, err := s.ListMessages(sessionID)
	if err != nil {
		return nil, err
	}
	var out []Message
	for _, m := range all {
		if m.Role == "user" {
			out = append(out, m)
		}
	}
	return out, nil
}

// DeleteMessagesFrom 删除 id 起及之后的消息（撤销一轮用），返回删除条数。
func (s *Store) DeleteMessagesFrom(sessionID, fromMsgID string) (int64, error) {
	recallWriteMu.Lock()
	defer recallWriteMu.Unlock()
	msgs, err := s.ListMessages(sessionID)
	if err != nil {
		return 0, err
	}
	idx := -1
	for i, msg := range msgs {
		if msg.ID == fromMsgID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return 0, fmt.Errorf("message not found: %s", fromMsgID)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var deleted int64
	for _, msg := range msgs[idx:] {
		result, err := tx.Exec(`DELETE FROM messages WHERE id = ? AND session_id = ?`, msg.ID, sessionID)
		if err != nil {
			return deleted, err
		}
		if n, err := result.RowsAffected(); err == nil {
			deleted += n
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if deleted > 0 {
		s.invalidateRecallIndex(sessionID)
	}
	return deleted, nil
}

// ===== File history =====

// SaveFileSnapshot 保存文件快照（版本自增）。
func (s *Store) SaveFileSnapshot(sessionID, path, content string) (HistoryFile, error) {
	var maxVer int64
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM files WHERE session_id = ? AND path = ?`, sessionID, path).Scan(&maxVer)
	f := HistoryFile{
		ID:        newID(),
		SessionID: sessionID,
		Path:      path,
		Content:   content,
		Version:   maxVer + 1,
		CreatedAt: nowSec(),
		UpdatedAt: nowSec(),
	}
	_, err := s.db.Exec(`INSERT INTO files (id, session_id, path, content, version, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		f.ID, f.SessionID, f.Path, f.Content, f.Version, f.CreatedAt, f.UpdatedAt)
	if err != nil {
		return HistoryFile{}, err
	}
	return f, nil
}

// ListFiles 列出会话历史文件。
func (s *Store) ListFiles(sessionID string) ([]HistoryFile, error) {
	rows, err := s.db.Query(`SELECT id, session_id, path, content, version, created_at, updated_at FROM files WHERE session_id = ? ORDER BY created_at ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryFile
	for rows.Next() {
		var f HistoryFile
		if err := rows.Scan(&f.ID, &f.SessionID, &f.Path, &f.Content, &f.Version, &f.CreatedAt, &f.UpdatedAt); err != nil {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

// ===== read_files（文件读取追踪） =====

// RecordFileRead 记录一次文件读取；只有完整、未截断读取才保留内容指纹。
// RecordFileRead 兼容路径级读追踪；不授予整文件覆盖权限。
func (s *Store) RecordFileRead(sessionID, path string) error {
	return s.RecordFileReadContent(sessionID, path, nil, false)
}

// RecordFileReadContent 记录读取结果；完整、未截断时存储 SHA-256 指纹。
func (s *Store) RecordFileReadContent(sessionID, path string, content []byte, complete bool) error {
	digest, size := "", 0
	if complete {
		sum := sha256.Sum256(content)
		digest = hex.EncodeToString(sum[:])
		size = len(content)
	}
	_, err := s.db.Exec(
		`INSERT INTO read_files (session_id, path, read_at, path_key, content_sha256, content_size, read_complete) VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(path, session_id) DO UPDATE SET read_at = excluded.read_at, content_sha256 = excluded.content_sha256, content_size = excluded.content_size, read_complete = excluded.read_complete`,
		sessionID, path, nowSec(), strings.ToLower(path), digest, size, complete)
	return err
}

// CompleteFileRead 验证本会话最后一次读取是否完整且内容未变。
func (s *Store) CompleteFileRead(sessionID, path string, current []byte) bool {
	var digest string
	var size int
	var complete bool
	err := s.db.QueryRow(`SELECT content_sha256, content_size, read_complete FROM read_files WHERE session_id = ? AND path = ?`, sessionID, path).Scan(&digest, &size, &complete)
	if err != nil || !complete || size != len(current) {
		return false
	}
	sum := sha256.Sum256(current)
	return digest == hex.EncodeToString(sum[:])
}

// LastFileRead 返回最后读取时间（无记录返回 0）。sessionID 为空查工作区级。
func (s *Store) LastFileRead(sessionID, path string) (int64, error) {
	var ts int64
	var err error
	if sessionID == "" {
		err = s.db.QueryRow(`SELECT MAX(read_at) FROM read_files WHERE path = ?`, path).Scan(&ts)
	} else {
		err = s.db.QueryRow(`SELECT MAX(read_at) FROM read_files WHERE path = ? AND session_id = ?`, path, sessionID).Scan(&ts)
	}
	if err != nil {
		return 0, nil
	}
	return ts, nil
}

// TrackedFiles 返回会话读取过的文件路径列表。
func (s *Store) TrackedFiles(sessionID string) ([]string, error) {
	rows, err := s.db.Query(`SELECT path FROM read_files WHERE session_id = ? ORDER BY read_at DESC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// DeleteFileReads 删除会话的 read_files 记录（undo 回滚时用）。
func (s *Store) DeleteFileReads(sessionID string) error {
	_, err := s.db.Exec("DELETE FROM read_files WHERE session_id = ?", sessionID)
	return err
}

// DeleteHistory 删除会话的 files 历史版本（undo 回滚时用）。
func (s *Store) DeleteHistory(sessionID string) error {
	_, err := s.db.Exec("DELETE FROM files WHERE session_id = ?", sessionID)
	return err
}

// ===== 摘要 / 压缩标记（Stage 4） =====

// StoredMessage 是带压缩/摘要标记的会话消息（HTTP 响应不暴露这两个标记）。
type StoredMessage struct {
	Message
	IsSummary    bool
	IsCompressed bool
}

// HasRecallArchive 报告会话是否存在可供被动召回的压缩历史。
// 查询只检查元数据，不加载归档正文；无归档时无需为 Rail 3 改写调用模型。
func (s *Store) HasRecallArchive(sessionID string) (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM messages
		WHERE session_id = ? AND is_compressed = 1 AND is_summary_message = 0
	)`, sessionID).Scan(&exists)
	return exists, err
}

// ListMessagesMeta 按创建顺序返回会话全部消息，并带上 is_summary_message / is_compressed。
func (s *Store) ListMessagesMeta(sessionID string) ([]StoredMessage, error) {
	rows, err := s.db.Query(`SELECT id, session_id, role, parts, model, provider, created_at, updated_at, is_summary_message, is_compressed
		FROM messages WHERE session_id = ? ORDER BY created_at ASC, rowid ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredMessage
	for rows.Next() {
		var m StoredMessage
		var partsJSON string
		var summary, compressed int
		if err := rows.Scan(&m.ID, &m.SessionID, &m.Role, &partsJSON, &m.Model, &m.Provider, &m.CreatedAt, &m.UpdatedAt, &summary, &compressed); err != nil {
			continue
		}
		_ = json.Unmarshal([]byte(partsJSON), &m.Parts)
		if m.Parts == nil {
			m.Parts = []Part{}
		}
		m.IsSummary = summary != 0
		m.IsCompressed = compressed != 0
		out = append(out, m)
	}
	return out, nil
}

// CreateSummaryMessage 插入一条摘要消息（is_summary_message = 1）。
func (s *Store) CreateSummaryMessage(sessionID, model, provider string) (Message, error) {
	msg := Message{
		ID:        newID(),
		SessionID: sessionID,
		Role:      "assistant",
		Parts:     []Part{},
		Model:     model,
		Provider:  provider,
		CreatedAt: nowSec(),
		UpdatedAt: nowSec(),
	}
	_, err := s.db.Exec(
		`INSERT INTO messages (id, session_id, role, parts, model, provider, created_at, updated_at, finished_at, is_summary_message, is_compressed)
		 VALUES (?, ?, ?, '[]', ?, ?, ?, ?, NULL, 1, 0)`,
		msg.ID, msg.SessionID, msg.Role, msg.Model, msg.Provider, msg.CreatedAt, msg.UpdatedAt)
	if err != nil {
		return Message{}, err
	}
	return msg, nil
}

// MarkCompressed 把一批消息标记为已压缩（不删除，transcript 仍可回看）。
func (s *Store) MarkCompressed(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	recallWriteMu.Lock()
	defer recallWriteMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sessions := make(map[string]struct{})
	for _, id := range ids {
		if id == "" {
			continue
		}
		var sessionID string
		err := tx.QueryRow(`SELECT session_id FROM messages WHERE id = ?`, id).Scan(&sessionID)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE messages SET is_compressed = 1 WHERE id = ?`, id); err != nil {
			return err
		}
		sessions[sessionID] = struct{}{}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for sessionID := range sessions {
		s.invalidateRecallIndex(sessionID)
	}
	return nil
}

// SetSessionSummary 写入摘要消息指针与重算后的 prompt token。
//
// context_tokens 不是数据库列（原版同样只在内存里维护，进程重启后读回 0），
// 因此这里只落库 summary_message_id / prompt_tokens，内存态由调用方回填。
func (s *Store) SetSessionSummary(sessionID, summaryMessageID string, promptTokens, contextTokens int64) error {
	_, err := s.db.Exec(
		`UPDATE sessions SET summary_message_id = ?, prompt_tokens = ?, updated_at = ? WHERE id = ?`,
		summaryMessageID, promptTokens, nowSec(), sessionID)
	return err
}
