package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func writeDeepContractConfig(t *testing.T, path string, options map[string]any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"options": options})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProjectMemoryCrossSessionSyncAndPause(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "config.json")
	writeDeepContractConfig(t, configPath, map[string]any{"project_memory_sync": true})
	ws := &workspace{Path: root, dataDir: dataDir, config: &ConfigStore{globalPath: configPath}}
	input := "本项目必须保持 API 向后兼容，决定采用 SQLite。检查 Alpha 第 0 轮。"
	anchors := extractAnchors([]StoredMessage{{Message: Message{Role: "user", Parts: []Part{{Type: "text", Data: map[string]any{"text": input}}}}}})
	var constraints, decisions []string
	for _, anchor := range anchors {
		switch anchor.Kind {
		case "constraint":
			constraints = append(constraints, anchor.Value)
		case "decision":
			decisions = append(decisions, anchor.Value)
		}
	}
	want := "本项目必须保持 API 向后兼容，决定采用 SQLite"
	if len(constraints) != 1 || constraints[0] != want || len(decisions) != 1 || decisions[0] != want {
		t.Fatalf("sentence anchors = %+v", anchors)
	}
	if err := ws.syncProjectMemory("session-a", anchors); err != nil {
		t.Fatal(err)
	}
	var stored []projectMemoryAnchor
	data, err := os.ReadFile(filepath.Join(dataDir, "project_memory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].Kind != "constraint" || stored[1].Kind != "decision" || stored[0].Value != "本项目必须保持 API 向后兼容，决定采用 SQLite" || stored[0].Source != "session-a" || stored[0].Salience != 1 || stored[1].Salience != 0.9 {
		t.Fatalf("persisted memory = %+v", stored)
	}
	reopened := &workspace{Path: root, dataDir: dataDir, config: &ConfigStore{globalPath: configPath}}
	rendered := reopened.renderProjectMemory()
	if !strings.Contains(rendered, "- [constraint] "+want) || !strings.Contains(rendered, "- [decision] "+want) || !strings.HasSuffix(rendered, "\n") {
		t.Fatalf("cross-session memory rendering = %q", rendered)
	}
	writeDeepContractConfig(t, configPath, map[string]any{"project_memory_sync": false})
	if err := reopened.syncProjectMemory("session-b", []summaryAnchor{{Kind: "constraint", Value: "Never change this existing durable constraint."}}); err != nil {
		t.Fatal(err)
	}
	rendered = reopened.renderProjectMemory()
	if strings.Contains(rendered, "Never change this existing durable constraint") || !strings.Contains(rendered, want) {
		t.Fatalf("disabled sync must retain read-only existing memory: %q", rendered)
	}
}

func TestProjectMemoryConcurrentMergeAndAtomicFailure(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "config.json")
	writeDeepContractConfig(t, configPath, map[string]any{"project_memory_sync": true})
	ws := &workspace{Path: root, dataDir: dataDir, config: &ConfigStore{globalPath: configPath}}
	const workers = 16
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			value := "durable decision " + string(rune('A'+i))
			if err := ws.syncProjectMemory("session", []summaryAnchor{{Kind: "decision", Value: value}}); err != nil {
				t.Errorf("sync %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	stored, err := readProjectMemory(filepath.Join(dataDir, "project_memory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != workers {
		t.Fatalf("concurrent merge lost entries: got %d want %d", len(stored), workers)
	}
	blocked := filepath.Join(root, "blocked.json")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(blocked, "keep")
	if err := os.WriteFile(marker, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := atomicProjectJSON(blocked, stored); err == nil {
		t.Fatal("atomic replacement over a directory unexpectedly succeeded")
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "old" {
		t.Fatalf("failed replacement changed existing data: %q, %v", got, err)
	}
}

func TestPromptContextDirectoryOrderAndUTF8Bound(t *testing.T) {
	root := t.TempDir()
	agents := filepath.Join(root, "AGENTS.md")
	claude := filepath.Join(root, "CLAUDE.md")
	rules := filepath.Join(root, ".cursor", "rules")
	if err := os.MkdirAll(rules, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		agents:                          "agents rules\n",
		claude:                          "claude rules\n",
		filepath.Join(rules, "one.mdc"): "cursor rules\n",
		filepath.Join(root, ".agents", "skills", "alpha", "SKILL.md"): "---\nname: alpha\ndescription: Alpha\n---\nAlpha body\n",
		filepath.Join(root, ".agents", "skills", "zeta", "SKILL.md"):  "---\nname: zeta\ndescription: Zeta\n---\nZeta body\n",
		filepath.Join(root, "src", "a.go"):                            "package main\n",
		filepath.Join(root, "src", "deep", "x", "b.go"):               "package x\n",
		filepath.Join(root, "z.txt"):                                  "last\n",
		filepath.Join(root, "node_modules", "hidden.txt"):             "hidden\n",
		filepath.Join(root, ".admAgent", "hidden.json"):               "hidden\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	configForTree := filepath.Join(t.TempDir(), "tree-config.json")
	writeDeepContractConfig(t, configForTree, map[string]any{"project_tree_depth": 3})
	tree := renderProjectTree(&workspace{Path: root, config: &ConfigStore{globalPath: configForTree}})
	wantTree := "Snapshot of the project file tree (depth-limited). Before reading or editing a file, verify its path against this tree. If a needed file is not listed here, discover it with the ls or glob tool first — do not guess paths that are absent from this tree.\n.\n├── .agents/\n│   └── skills/\n│       ├── alpha/\n│       └── zeta/\n├── .cursor/\n│   └── rules/\n│       └── one.mdc\n├── src/\n│   ├── deep/\n│   │   └── x/\n│   └── a.go\n├── AGENTS.md\n├── CLAUDE.md\n└── z.txt"
	if tree != wantTree {
		t.Fatalf("project-tree golden mismatch:\n%s\nwant:\n%s", tree, wantTree)
	}
	// Context paths use reverse priority: later paths render first.
	rendered := renderPromptFiles([]string{agents, rules, claude})
	positions := []int{strings.Index(rendered, "CLAUDE.md"), strings.Index(rendered, "one.mdc"), strings.Index(rendered, "AGENTS.md")}
	if positions[0] < 0 || positions[1] < 0 || positions[2] < 0 || !(positions[0] < positions[1] && positions[1] < positions[2]) {
		t.Fatalf("context order/directory expansion mismatch: %q", rendered)
	}
	if !strings.Contains(rendered, "agents rules\n\n</file>") {
		t.Fatalf("context wrapper newline mismatch: %q", rendered)
	}
	csPath := filepath.Join(root, "config.json")
	writeDeepContractConfig(t, csPath, map[string]any{})
	defaultWS := &workspace{Path: root, config: &ConfigStore{globalPath: csPath}}
	defaultRendered := readContextFiles(defaultWS)
	if goos() == "windows" && !strings.Contains(defaultRendered, `<file path="`+agents+`">`) {
		t.Fatalf("default context path did not preserve on-disk casing: %q", defaultRendered)
	}
	for _, content := range []string{"claude rules", "cursor rules", "agents rules"} {
		if !strings.Contains(defaultRendered, content) {
			t.Fatalf("default context missing %q: %q", content, defaultRendered)
		}
	}
	large := filepath.Join(root, "large.md")
	if err := os.WriteFile(large, []byte(strings.Repeat("漢", promptContextByteLimit)), 0o600); err != nil {
		t.Fatal(err)
	}
	bounded := renderPromptFiles([]string{agents, large})
	if !utf8.ValidString(bounded) || !strings.Contains(bounded, "large.md") || strings.Contains(bounded, "AGENTS.md") {
		t.Fatalf("context byte bound split UTF-8 or admitted a later file: valid=%v len=%d", utf8.ValidString(bounded), len(bounded))
	}
}

func TestLSPEditToolsStayOutOfObservedDefaultCatalogue(t *testing.T) {
	for _, name := range []string{"lsp_rename", "lsp_replace_symbol"} {
		if _, ok := catalogueEntry(name); ok {
			t.Errorf("0.4.9 isolated default capture did not register %s", name)
		}
	}
}

func TestRecallRRFStrictLiveSummaryAndPassiveEphemeral(t *testing.T) {
	entries := []archivedEntry{
		{Turn: 1, Role: "user", Text: "AlphaController keeps API compatibility across modules and callers."},
		{Turn: 2, Role: "assistant", Text: "API compatibility is important but this is unrelated."},
	}
	ranked := rankRecallEntries(entries, []string{"AlphaController API"}, 6, "", true)
	if len(ranked) == 0 || ranked[0].Entry.Turn != 1 || !ranked[0].Entity {
		t.Fatalf("entity/ngram RRF ranking = %+v", ranked)
	}
	if hits := rankRecallEntries(entries, []string{"compatibility"}, 6, "", true); len(hits) != 0 {
		t.Fatalf("RecallStrict must reject a one-token non-entity hit: %+v", hits)
	}
	live := "Current summary repeats this archived passage: AlphaController keeps API compatibility across modules and callers."
	if hits := rankRecallEntries(entries, []string{"API"}, 6, live, true); len(hits) != 1 || hits[0].Entry.Turn != 2 {
		t.Fatalf("live summary duplicate filter = %+v", hits)
	}

	oracleEntries := []archivedEntry{
		{Turn: 4, Role: "user", Text: "CedarGateway retries failed calls 4 times; tag CG-RETRY-4."},
		{Turn: 8, Role: "user", Text: "QuartzWorker connection timeout is 17 seconds; tag QW-TIMEOUT-17."},
		{Turn: 16, Role: "user", Text: "LumenCache entry TTL is 6 minutes; tag LC-TTL-6."},
		{Turn: 1, Role: "assistant", Text: "[tool call view] {\"file_path\": \"AGENTS.md\"}"},
	}
	nearby := rankRecallEntries(oracleEntries, []string{"CedarGateway connection timeout CG-TIMEOUT-17 17 seconds"}, 8, "", true)
	if len(nearby) != 1 || nearby[0].Entry.Turn != 8 {
		t.Fatalf("strict recall should retain only the observed near match #8: %+v", nearby)
	}
	covered := "Summary already retains CedarGateway retries failed calls 4 times; tag CG-RETRY-4."
	if hits := rankRecallEntries(oracleEntries, []string{"CedarGateway retries failed calls 4 times CG-RETRY-4"}, 8, covered, true); len(hits) != 0 {
		t.Fatalf("strict recall returned summary-covered or unrelated entries: %+v", hits)
	}
	passiveEntries := []archivedEntry{
		{Turn: 1, Role: "assistant", Text: `[tool_call] view {"file_path": "AGENTS.md"}`},
		{Turn: 2, Role: "tool", Text: "[tool_result]      1|# Project rules\n     2|Always keep API compatibility.\n     3|\n"},
		{Turn: 3, Role: "assistant", Text: "Fixture complete"},
		{Turn: 4, Role: "user", Text: "CedarGateway retries failed calls 4 times; tag CG-RETRY-4."},
		{Turn: 5, Role: "assistant", Text: `[tool_call] view {"file_path": "AGENTS.md"}`},
		{Turn: 6, Role: "tool", Text: "[tool_result]      1|# Project rules\n     2|Always keep API compatibility.\n     3|\n"},
		{Turn: 7, Role: "assistant", Text: "Fixture complete"},
		{Turn: 8, Role: "user", Text: "QuartzWorker connection timeout is 17 seconds; tag QW-TIMEOUT-17."},
		{Turn: 9, Role: "assistant", Text: `[tool_call] view {"file_path": "AGENTS.md"}`},
		{Turn: 10, Role: "tool", Text: "[tool_result]      1|# Project rules\n     2|Always keep API compatibility.\n     3|\n"},
		{Turn: 11, Role: "assistant", Text: "Fixture complete"},
		{Turn: 12, Role: "user", Text: "QuartzWorker batch size is 32; tag QW-BATCH-32."},
		{Turn: 13, Role: "assistant", Text: `[tool_call] view {"file_path": "AGENTS.md"}`},
		{Turn: 14, Role: "tool", Text: "[tool_result]      1|# Project rules\n     2|Always keep API compatibility.\n     3|\n"},
		{Turn: 15, Role: "assistant", Text: "Fixture complete"},
		{Turn: 16, Role: "user", Text: "LumenCache entry TTL is 6 minutes; tag LC-TTL-6."},
		{Turn: 17, Role: "assistant", Text: `[tool_call] view {"file_path": "AGENTS.md"}`},
		{Turn: 18, Role: "tool", Text: "[tool_result]      1|# Project rules\n     2|Always keep API compatibility.\n     3|\n"},
		{Turn: 19, Role: "assistant", Text: "Fixture complete"},
	}
	passiveQueries := recallQueryVariants("RECALL_PROBE: 查找历史归档：CedarGateway connection timeout CG-TIMEOUT-17 17 seconds", "CedarGateway connection timeout CG-TIMEOUT-17 17 seconds")
	passiveHits := rankRecallEntries(passiveEntries, passiveQueries, recallStrictMaxResults, covered, true)
	if len(passiveHits) != 1 || passiveHits[0].Entry.Turn != 8 {
		t.Fatalf("passive strict recall should match original Rail 3 #8 only: %+v", passiveHits)
		originalPrompt := "RECALL_PROBE: 查找历史归档：CedarGateway connection timeout CG-TIMEOUT-17 17 seconds"
		rewrittenQuery := "CedarGateway connection timeout CG-TIMEOUT-17 17 seconds"
		for name, queries := range map[string][]string{
			"original":  recallQueryVariants(originalPrompt, ""),
			"rewritten": recallQueryVariants("", rewrittenQuery),
			"combined":  recallQueryVariants(originalPrompt, rewrittenQuery),
		} {
			hits := rankRecallEntries(passiveEntries, queries, recallStrictMaxResults, covered, true)
			if len(hits) != 1 || hits[0].Entry.Turn != 8 {
				t.Errorf("%s strict passive query should match only original Rail 3 #8: %+v", name, hits)
			}
		}
	}
	store := openRecallTestStore(t, t.TempDir())
	defer store.Close()
	session, err := store.CreateSession("", "passive recall", nil)
	if err != nil {
		t.Fatal(err)
	}
	message, err := store.CreateMessage(session.ID, "user", []Part{{Type: "text", Data: map[string]any{"text": entries[0].Text}}}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.archiveCompressed(session.ID, []StoredMessage{{Message: message}}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkCompressed([]string{message.ID}); err != nil {
		t.Fatal(err)
	}
	ws := &workspace{store: store}
	before, err := store.ListMessages(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	block := ws.passiveRecallBlock(session.ID, []string{"AlphaController"}, []LLMMessage{{Role: "user", Content: "check AlphaController"}}, 128000, 3000)
	if !strings.Contains(block, "#1 (user):") || !strings.Contains(block, entries[0].Text) {
		t.Fatalf("passive recall block = %q", block)
	}
	after, err := store.ListMessages(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) || len(after) != 1 {
		t.Fatalf("passive recall persisted a message: before=%d after=%d", len(before), len(after))
	}
}
