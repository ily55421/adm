package server

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

func openRecallTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	return store
}

func TestRecallIndexLazySharedAndReleased(t *testing.T) {
	dir := t.TempDir()
	store1 := openRecallTestStore(t, dir)
	defer store1.Close()
	store2 := openRecallTestStore(t, dir)
	defer store2.Close()

	var mu sync.Mutex
	loads := 0
	entered := make(chan struct{})
	releaseLoad := make(chan struct{})
	loader := func(string) ([]archivedEntry, error) {
		mu.Lock()
		loads++
		if loads == 1 {
			close(entered)
		}
		mu.Unlock()
		<-releaseLoad
		return []archivedEntry{{Turn: 1, Role: "user", Text: "shared"}}, nil
	}
	store1.loadRecallEntriesForTest = loader
	store2.loadRecallEntriesForTest = loader

	mu.Lock()
	if loads != 0 {
		t.Fatalf("索引应在首次召回前保持惰性，load count=%d", loads)
	}
	mu.Unlock()

	type result struct {
		lease *recallIndexLease
		err   error
	}
	const workers = 12
	started := make(chan struct{}, workers)
	results := make(chan result, workers)
	for i := 0; i < workers; i++ {
		store := store1
		if i%2 != 0 {
			store = store2
		}
		go func(store *Store) {
			started <- struct{}{}
			lease, err := store.acquireRecallIndex("session")
			results <- result{lease: lease, err: err}
		}(store)
	}
	<-entered
	for i := 0; i < workers; i++ {
		<-started
	}
	close(releaseLoad)

	leases := make([]*recallIndexLease, 0, workers)
	var shared *recallIndex
	for i := 0; i < workers; i++ {
		got := <-results
		if got.err != nil {
			t.Fatalf("并发 acquire: %v", got.err)
		}
		leases = append(leases, got.lease)
		if shared == nil {
			shared = got.lease.index
		} else if got.lease.index != shared {
			t.Fatal("同一数据库路径和会话未共享索引快照")
		}
	}
	mu.Lock()
	gotLoads := loads
	mu.Unlock()
	if gotLoads != 1 {
		t.Fatalf("并发召回应只加载一次，实际 %d 次", gotLoads)
	}
	for _, lease := range leases {
		lease.Release()
	}
	if len(shared.entries) != 0 || !shared.retired || shared.refs != 0 {
		t.Fatalf("最后一个租约释放后索引正文未释放: refs=%d retired=%v entries=%d", shared.refs, shared.retired, len(shared.entries))
	}
	sharedRecallIndices.Lock()
	cached := sharedRecallIndices.items[shared.key]
	sharedRecallIndices.Unlock()
	if cached != nil {
		t.Fatal("最后一个租约释放后共享缓存仍保留条目")
	}
}

func TestRecallIndexLoadFailureCanRetry(t *testing.T) {
	store := openRecallTestStore(t, t.TempDir())
	defer store.Close()
	wantErr := errors.New("temporary read failure")
	var mu sync.Mutex
	loads := 0
	store.loadRecallEntriesForTest = func(string) ([]archivedEntry, error) {
		mu.Lock()
		defer mu.Unlock()
		loads++
		if loads == 1 {
			return nil, wantErr
		}
		return []archivedEntry{{Turn: 7, Text: "recovered"}}, nil
	}
	if _, err := store.acquireRecallIndex("retry-session"); !errors.Is(err, wantErr) {
		t.Fatalf("首次加载应返回原始错误，得到 %v", err)
	}
	lease, err := store.acquireRecallIndex("retry-session")
	if err != nil {
		t.Fatalf("失败后应允许重试: %v", err)
	}
	defer lease.Release()
	if got := lease.Entries(); len(got) != 1 || got[0].Text != "recovered" {
		t.Fatalf("重试没有加载新快照: %+v", got)
	}
	mu.Lock()
	gotLoads := loads
	mu.Unlock()
	if gotLoads != 2 {
		t.Fatalf("期望失败后共加载两次，实际 %d 次", gotLoads)
	}
}

func TestRecallIndexInvalidatedLeaseDoesNotEvictReplacement(t *testing.T) {
	store := openRecallTestStore(t, t.TempDir())
	defer store.Close()
	var mu sync.Mutex
	loads := 0
	store.loadRecallEntriesForTest = func(string) ([]archivedEntry, error) {
		mu.Lock()
		defer mu.Unlock()
		loads++
		return []archivedEntry{{Turn: loads, Text: fmt.Sprintf("snapshot-%d", loads)}}, nil
	}

	oldLease, err := store.acquireRecallIndex("replace-session")
	if err != nil {
		t.Fatal(err)
	}
	oldIndex := oldLease.index
	store.invalidateRecallIndex("replace-session")
	if entries := oldLease.Entries(); len(entries) != 1 || entries[0].Text != "snapshot-1" {
		t.Fatalf("失效不应破坏仍被租约持有的旧快照: %+v", entries)
	}

	newLease, err := store.acquireRecallIndex("replace-session")
	if err != nil {
		t.Fatal(err)
	}
	newIndex := newLease.index
	if oldIndex == newIndex || newLease.Entries()[0].Text != "snapshot-2" {
		t.Fatalf("失效后未创建新快照: old=%p new=%p entries=%+v", oldIndex, newIndex, newLease.Entries())
	}
	oldLease.Release()
	sharedRecallIndices.Lock()
	cached := sharedRecallIndices.items[newIndex.key]
	sharedRecallIndices.Unlock()
	if cached != newIndex || len(newIndex.entries) != 1 {
		t.Fatal("释放已失效旧租约错误地移除了新缓存")
	}
	newLease.Release()
}

func TestRecallTurnsPersistBackfillAndAreNotReused(t *testing.T) {
	dir := t.TempDir()
	store := openRecallTestStore(t, dir)
	t.Cleanup(func() {
		if store != nil {
			_ = store.Close()
		}
	})
	session, err := store.CreateSession("", "recall turns", nil)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := store.CreateMessage(session.ID, "user", []Part{{Type: "text", Data: map[string]any{"text": "legacy archived"}}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE messages SET is_compressed = 1 WHERE id = ?`, legacy.ID); err != nil {
		t.Fatal(err)
	}
	current, err := store.CreateMessage(session.ID, "assistant", []Part{{Type: "text", Data: map[string]any{"text": "new archived"}}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	minTurn, maxTurn, err := store.archiveCompressed(session.ID, []StoredMessage{{Message: current}})
	if err != nil {
		t.Fatalf("archiveCompressed: %v", err)
	}
	if minTurn != 2 || maxTurn != 2 {
		t.Fatalf("新归档编号应接续旧压缩消息 #1，实际区间 #%d..#%d", minTurn, maxTurn)
	}
	if err := store.MarkCompressed([]string{current.ID}); err != nil {
		t.Fatal(err)
	}
	assertRecallTurns := func(want []int) {
		t.Helper()
		lease, err := store.acquireRecallIndex(session.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
		entries := lease.Entries()
		if len(entries) != len(want) {
			t.Fatalf("召回条目数=%d，期望=%v；条目=%+v", len(entries), want, entries)
		}
		for i, turn := range want {
			if entries[i].Turn != turn {
				t.Fatalf("召回编号[%d]=%d，期望 %d；条目=%+v", i, entries[i].Turn, turn, entries)
			}
		}
	}
	assertRecallTurns([]int{1, 2})

	if err := store.Close(); err != nil {
		t.Fatalf("关闭 store: %v", err)
	}
	store = nil
	store = openRecallTestStore(t, dir)
	assertRecallTurns([]int{1, 2})

	if _, err := store.DeleteMessagesFrom(session.ID, current.ID); err != nil {
		t.Fatalf("撤销已归档消息: %v", err)
	}
	later, err := store.CreateMessage(session.ID, "user", []Part{{Type: "text", Data: map[string]any{"text": "after undo"}}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	minTurn, maxTurn, err = store.archiveCompressed(session.ID, []StoredMessage{{Message: later}})
	if err != nil {
		t.Fatalf("撤销后归档: %v", err)
	}
	if minTurn != 3 || maxTurn != 3 {
		t.Fatalf("撤销后编号不应复用已分配的 #2，实际区间 #%d..#%d", minTurn, maxTurn)
	}
	if err := store.MarkCompressed([]string{later.ID}); err != nil {
		t.Fatal(err)
	}
	assertRecallTurns([]int{1, 3})

}
