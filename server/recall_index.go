package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
)

// recallIndex 是一个不可变的会话归档快照。索引只在至少一个召回租约持有时驻留。
type recallIndex struct {
	key     string
	entries []archivedEntry
	refs    int
	loading bool
	retired bool
	err     error
	ready   chan struct{}
}

type recallIndexLease struct {
	index *recallIndex
}

var sharedRecallIndices = struct {
	sync.Mutex
	items map[string]*recallIndex
}{items: make(map[string]*recallIndex)}

var recallWriteMu sync.Mutex

func recallIndexKey(store *Store, sessionID string) string {
	storeKey := store.recallKey
	if storeKey == "" {
		storeKey = fmt.Sprintf("store:%p", store.db)
	}
	return storeKey + "\x00" + sessionID
}

// acquireRecallIndex 惰性读取 SQLite；并行召回共同等待同一加载并共享同一快照。
// 加载错误不进入缓存，下一次调用可以重新加载。
func (s *Store) acquireRecallIndex(sessionID string) (*recallIndexLease, error) {
	key := recallIndexKey(s, sessionID)
	for {
		sharedRecallIndices.Lock()
		if index, ok := sharedRecallIndices.items[key]; ok {
			if index.loading {
				ready := index.ready
				sharedRecallIndices.Unlock()
				<-ready
				if index.err != nil {
					return nil, index.err
				}
				continue
			}
			if index.retired {
				sharedRecallIndices.Unlock()
				continue
			}
			index.refs++
			sharedRecallIndices.Unlock()
			return &recallIndexLease{index: index}, nil
		}

		index := &recallIndex{key: key, loading: true, ready: make(chan struct{})}
		sharedRecallIndices.items[key] = index
		sharedRecallIndices.Unlock()

		entries, err := s.loadRecallEntries(sessionID)
		sharedRecallIndices.Lock()
		if err != nil {
			if sharedRecallIndices.items[key] == index {
				delete(sharedRecallIndices.items, key)
			}
			index.err = err
			index.loading = false
			close(index.ready)
			sharedRecallIndices.Unlock()
			return nil, err
		}
		if sharedRecallIndices.items[key] != index || index.retired {
			index.entries = nil
			index.loading = false
			close(index.ready)
			sharedRecallIndices.Unlock()
			continue
		}
		index.entries = entries
		index.loading = false
		index.refs++
		close(index.ready)
		sharedRecallIndices.Unlock()
		return &recallIndexLease{index: index}, nil
	}
}

func (s *Store) loadRecallEntries(sessionID string) ([]archivedEntry, error) {
	if s.loadRecallEntriesForTest != nil {
		return s.loadRecallEntriesForTest(sessionID)
	}
	recallWriteMu.Lock()
	defer recallWriteMu.Unlock()
	rows, err := s.db.Query(`SELECT role, parts, recall_turn FROM messages
		WHERE session_id = ? AND is_compressed = 1 AND is_summary_message = 0 AND recall_turn IS NOT NULL
		ORDER BY recall_turn ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []archivedEntry
	for rows.Next() {
		var entry archivedEntry
		var partsJSON string
		if err := rows.Scan(&entry.Role, &partsJSON, &entry.Turn); err != nil {
			return nil, err
		}
		var parts []Part
		_ = json.Unmarshal([]byte(partsJSON), &parts)
		entry.Text = messageText(StoredMessage{Message: Message{Parts: parts}})
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func (l *recallIndexLease) Entries() []archivedEntry {
	if l == nil || l.index == nil {
		return nil
	}
	return l.index.entries
}

func (l *recallIndexLease) Release() {
	if l == nil || l.index == nil {
		return
	}
	sharedRecallIndices.Lock()
	index := l.index
	l.index = nil
	if index.refs > 0 {
		index.refs--
	}
	if index.refs == 0 {
		if sharedRecallIndices.items[index.key] == index {
			delete(sharedRecallIndices.items, index.key)
		}
		index.retired = true
		index.entries = nil
	}
	sharedRecallIndices.Unlock()
}

func (s *Store) invalidateRecallIndex(sessionID string) {
	key := recallIndexKey(s, sessionID)
	sharedRecallIndices.Lock()
	if index := sharedRecallIndices.items[key]; index != nil {
		delete(sharedRecallIndices.items, key)
		index.retired = true
		if index.refs == 0 && !index.loading {
			index.entries = nil
		}
	}
	sharedRecallIndices.Unlock()
}

func (s *Store) invalidateAllRecallIndices() {
	sharedRecallIndices.Lock()
	prefix := s.recallKey + "\x00"
	if s.recallKey == "" {
		prefix = fmt.Sprintf("store:%p\x00", s.db)
	}
	for key, index := range sharedRecallIndices.items {
		if len(key) < len(prefix) || key[:len(prefix)] != prefix {
			continue
		}
		delete(sharedRecallIndices.items, key)
		index.retired = true
		if index.refs == 0 && !index.loading {
			index.entries = nil
		}
	}
	sharedRecallIndices.Unlock()
}

func (s *Store) archiveCompressed(sessionID string, messages []StoredMessage) (int, int, error) {
	if len(messages) == 0 {
		return 0, 0, nil
	}
	recallWriteMu.Lock()
	defer recallWriteMu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT OR IGNORE INTO recall_counters (session_id, next_turn) VALUES (?, 1)`, sessionID); err != nil {
		return 0, 0, err
	}

	var nextTurn, maxTurn int
	if err := tx.QueryRow(`SELECT next_turn FROM recall_counters WHERE session_id = ?`, sessionID).Scan(&nextTurn); err != nil {
		return 0, 0, err
	}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(recall_turn), 0) FROM messages WHERE session_id = ?`, sessionID).Scan(&maxTurn); err != nil {
		return 0, 0, err
	}
	if nextTurn <= maxTurn {
		nextTurn = maxTurn + 1
	}

	// 兼容尚未分配稳定编号的旧库；只回填已压缩的原始消息，不给摘要编号。
	rows, err := tx.Query(`SELECT id FROM messages WHERE session_id = ? AND is_compressed = 1
		AND is_summary_message = 0 AND recall_turn IS NULL ORDER BY created_at ASC, rowid ASC`, sessionID)
	if err != nil {
		return 0, 0, err
	}
	var legacyIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, 0, err
		}
		legacyIDs = append(legacyIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()
	for _, id := range legacyIDs {
		if _, err := tx.Exec(`UPDATE messages SET recall_turn = ? WHERE id = ? AND recall_turn IS NULL`, nextTurn, id); err != nil {
			return 0, 0, err
		}
		nextTurn++
	}

	minTurn, maxAssigned := 0, 0
	for _, message := range messages {
		var turn sql.NullInt64
		if err := tx.QueryRow(`SELECT recall_turn FROM messages WHERE session_id = ? AND id = ?`, sessionID, message.ID).Scan(&turn); err != nil {
			return 0, 0, err
		}
		if !turn.Valid {
			if _, err := tx.Exec(`UPDATE messages SET recall_turn = ? WHERE session_id = ? AND id = ? AND recall_turn IS NULL`, nextTurn, sessionID, message.ID); err != nil {
				return 0, 0, err
			}
			turn = sql.NullInt64{Int64: int64(nextTurn), Valid: true}
			nextTurn++
		}
		n := int(turn.Int64)
		if minTurn == 0 || n < minTurn {
			minTurn = n
		}
		if n > maxAssigned {
			maxAssigned = n
		}
	}
	if maxAssigned >= nextTurn {
		nextTurn = maxAssigned + 1
	}
	if _, err := tx.Exec(`UPDATE recall_counters SET next_turn = ? WHERE session_id = ?`, nextTurn, sessionID); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	s.invalidateRecallIndex(sessionID)
	return minTurn, maxAssigned, nil
}
