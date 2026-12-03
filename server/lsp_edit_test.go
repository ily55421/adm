package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLSPPositionUsesUTF16AndRejectsSurrogateSplit(t *testing.T) {
	text := "a😀界\r\nnext"
	for _, test := range []struct {
		character int
		want      int
	}{
		{0, 0}, {1, 1}, {3, 5}, {4, 8},
	} {
		got, err := lspPositionOffset(text, lspPosition{Line: 0, Character: test.character})
		if err != nil || got != test.want {
			t.Fatalf("UTF-16 char %d -> byte offset %d, err=%v; want %d", test.character, got, err, test.want)
		}
	}
	if _, err := lspPositionOffset(text, lspPosition{Line: 0, Character: 2}); err == nil || !strings.Contains(err.Error(), "surrogate pair") {
		t.Fatalf("expected surrogate-pair split rejection, got %v", err)
	}
	if _, err := lspPositionOffset(text, lspPosition{Line: 8, Character: 0}); err == nil {
		t.Fatal("out-of-document line was accepted")
	}
}

func TestApplyLSPWorkspaceEditAtomicAndRejectsEscapeOrOverlap(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "sample.ts")
	if err := os.WriteFile(file, []byte("const 😀Name = '😀';\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	uri := fileURI(file)
	raw, _ := json.Marshal(map[string]any{"changes": map[string]any{uri: []lspTextEdit{
		{Range: lspRange{Start: lspPosition{Line: 0, Character: 8}, End: lspPosition{Line: 0, Character: 12}}, NewText: "Renamed"},
		{Range: lspRange{Start: lspPosition{Line: 0, Character: 16}, End: lspPosition{Line: 0, Character: 18}}, NewText: "🙂"},
	}}})
	count, err := applyLSPWorkspaceEdit(root, raw)
	if err != nil || count != 1 {
		t.Fatalf("apply edit count=%d err=%v", count, err)
	}
	got, err := os.ReadFile(file)
	if err != nil || string(got) != "const 😀Renamed = '🙂';\n" {
		t.Fatalf("UTF-16 WorkspaceEdit output=%q err=%v", got, err)
	}
	bad, _ := json.Marshal(map[string]any{"changes": map[string]any{uri: []lspTextEdit{
		{Range: lspRange{Start: lspPosition{Line: 0, Character: 0}, End: lspPosition{Line: 0, Character: 6}}, NewText: "x"},
		{Range: lspRange{Start: lspPosition{Line: 0, Character: 4}, End: lspPosition{Line: 0, Character: 8}}, NewText: "y"},
	}}})
	if _, err := applyLSPWorkspaceEdit(root, bad); err == nil || !strings.Contains(err.Error(), "overlapping") {
		t.Fatalf("overlapping edits not rejected: %v", err)
	}
	unchanged, _ := os.ReadFile(file)
	if string(unchanged) != string(got) {
		t.Fatal("rejected overlap partially modified the file")
	}
	outside := filepath.Join(filepath.Dir(root), "escape.ts")
	escapeURI := fileURI(outside)
	escape, _ := json.Marshal(map[string]any{"changes": map[string]any{escapeURI: []lspTextEdit{{Range: lspRange{}, NewText: "bad"}}}})
	if _, err := applyLSPWorkspaceEdit(root, escape); err == nil {
		t.Fatal("outside-workspace WorkspaceEdit was accepted")
	}
}

func TestWorkspaceEditDocumentChangesAndSymbolRangeLookup(t *testing.T) {
	uri := fileURI(filepath.Join(t.TempDir(), "x.go"))
	raw := json.RawMessage(`{"documentChanges":[{"textDocument":{"uri":"` + uri + `","version":1},"edits":[{"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":1}},"newText":"Z"}]}]}`)
	parsed, err := parseWorkspaceEdit(raw)
	if err != nil || len(parsed[uri]) != 1 || parsed[uri][0].NewText != "Z" {
		t.Fatalf("documentChanges parse=%+v err=%v", parsed, err)
	}
	symbols := json.RawMessage(`[{"name":"Outer","range":{"start":{"line":0,"character":0},"end":{"line":8,"character":1}},"children":[{"name":"Inner","range":{"start":{"line":2,"character":0},"end":{"line":3,"character":1}}}]}]`)
	found, err := findDocumentSymbolRange(symbols, "Inner")
	if err != nil || found.Start.Line != 2 || found.End.Line != 3 {
		t.Fatalf("nested symbol range=%+v err=%v", found, err)
	}
}
