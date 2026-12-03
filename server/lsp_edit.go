package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type lspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start lspPosition `json:"start"`
	End   lspPosition `json:"end"`
}

type lspTextEdit struct {
	Range   lspRange `json:"range"`
	NewText string   `json:"newText"`
}

type lspDocumentChange struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Edits []lspTextEdit `json:"edits"`
	Kind  string        `json:"kind"`
}

func lspURIPath(uri string) (string, error) {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "file" {
		return "", fmt.Errorf("unsupported LSP document URI %q", uri)
	}
	path, err := url.PathUnescape(parsed.EscapedPath())
	if err != nil {
		return "", err
	}
	if parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") {
		path = "//" + parsed.Host + path
	}
	if goos() == "windows" && len(path) >= 3 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	return filepath.FromSlash(path), nil
}

func safeLSPWorkspacePath(root, uri string) (string, error) {
	path, err := lspURIPath(uri)
	if err != nil {
		return "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("LSP edit path escapes workspace: %s", uri)
	}
	resolvedRoot, rootErr := filepath.EvalSymlinks(rootAbs)
	resolvedPath, pathErr := filepath.EvalSymlinks(pathAbs)
	if rootErr == nil && pathErr == nil {
		rel, err = filepath.Rel(resolvedRoot, resolvedPath)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("LSP edit path escapes workspace through symlink: %s", uri)
		}
	}
	return pathAbs, nil
}

func lspLineOffset(text string, line int) (int, int, error) {
	if line < 0 {
		return 0, 0, errors.New("negative LSP line")
	}
	start := 0
	for current := 0; current < line; current++ {
		next := strings.IndexByte(text[start:], '\n')
		if next < 0 {
			return 0, 0, errors.New("LSP line is outside document")
		}
		start += next + 1
	}
	end := len(text)
	if next := strings.IndexByte(text[start:], '\n'); next >= 0 {
		end = start + next
	}
	if end > start && text[end-1] == '\r' {
		end--
	}
	return start, end, nil
}

func lspPositionOffset(text string, position lspPosition) (int, error) {
	if position.Character < 0 {
		return 0, errors.New("negative LSP character")
	}
	start, end, err := lspLineOffset(text, position.Line)
	if err != nil {
		return 0, err
	}
	units := 0
	for offset := start; offset < end; {
		if units == position.Character {
			return offset, nil
		}
		r, size := utf8DecodeRuneInString(text[offset:end])
		width := utf16.RuneLen(r)
		if width < 0 {
			return 0, errors.New("invalid UTF-8 in LSP document")
		}
		if units+width > position.Character {
			return 0, errors.New("LSP character splits a UTF-16 surrogate pair")
		}
		units += width
		offset += size
	}
	if units == position.Character {
		return end, nil
	}
	return 0, errors.New("LSP character is outside line")
}
func utf8DecodeRuneInString(value string) (rune, int) {
	r, size := utf8.DecodeRuneInString(value)
	return r, size
}

func applyLSPTextEdits(path string, edits []lspTextEdit) (string, error) {
	if len(edits) == 0 {
		return "", nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("LSP edit target is not a regular file: %s", path)
	}
	if info.Size() > 16<<20 {
		return "", fmt.Errorf("LSP edit target exceeds size limit: %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text := string(data)
	type resolvedEdit struct {
		start int
		end   int
		text  string
	}
	resolved := make([]resolvedEdit, 0, len(edits))
	for _, edit := range edits {
		start, err := lspPositionOffset(text, edit.Range.Start)
		if err != nil {
			return "", err
		}
		end, err := lspPositionOffset(text, edit.Range.End)
		if err != nil {
			return "", err
		}
		if end < start {
			return "", errors.New("LSP edit range end precedes start")
		}
		resolved = append(resolved, resolvedEdit{start: start, end: end, text: edit.NewText})
	}
	ascending := append([]resolvedEdit(nil), resolved...)
	sort.Slice(ascending, func(i, j int) bool {
		if ascending[i].start != ascending[j].start {
			return ascending[i].start < ascending[j].start
		}
		return ascending[i].end < ascending[j].end
	})
	for i := 1; i < len(ascending); i++ {
		if ascending[i].start < ascending[i-1].end || (ascending[i].start == ascending[i-1].start && ascending[i].end == ascending[i-1].end) {
			return "", errors.New("overlapping LSP text edits")
		}
	}
	sort.Slice(resolved, func(i, j int) bool { return resolved[i].start > resolved[j].start })
	for _, edit := range resolved {
		text = text[:edit.start] + edit.text + text[edit.end:]
	}
	if err := atomicReplaceLSPFile(path, []byte(text), info.Mode().Perm()); err != nil {
		return "", err
	}
	return text, nil
}

func atomicReplaceLSPFile(path string, data []byte, mode os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".lsp-edit-*.tmp")
	if err != nil {
		return err
	}
	tmp := file.Name()
	defer os.Remove(tmp)
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func parseWorkspaceEdit(raw json.RawMessage) (map[string][]lspTextEdit, error) {
	var edit struct {
		Changes         map[string][]lspTextEdit `json:"changes"`
		DocumentChanges []lspDocumentChange      `json:"documentChanges"`
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &edit); err != nil {
		return nil, err
	}
	out := make(map[string][]lspTextEdit)
	for uri, edits := range edit.Changes {
		out[uri] = append(out[uri], edits...)
	}
	for _, change := range edit.DocumentChanges {
		if change.Kind != "" {
			return nil, fmt.Errorf("unsupported LSP resource operation %q", change.Kind)
		}
		if change.TextDocument.URI == "" {
			return nil, errors.New("LSP document change is missing textDocument.uri")
		}
		out[change.TextDocument.URI] = append(out[change.TextDocument.URI], change.Edits...)
	}
	return out, nil
}

func applyLSPWorkspaceEdit(root string, raw json.RawMessage) (int, error) {
	changes, err := parseWorkspaceEdit(raw)
	if err != nil {
		return 0, err
	}
	uris := make([]string, 0, len(changes))
	for uri := range changes {
		uris = append(uris, uri)
	}
	sort.Strings(uris)
	count := 0
	for _, uri := range uris {
		path, err := safeLSPWorkspacePath(root, uri)
		if err != nil {
			return count, err
		}
		if _, err := applyLSPTextEdits(path, changes[uri]); err != nil {
			return count, fmt.Errorf("apply LSP edits to %s: %w", path, err)
		}
		count++
	}
	return count, nil
}

func findDocumentSymbolRange(raw json.RawMessage, target string) (lspRange, error) {
	var symbols []map[string]any
	if err := json.Unmarshal(raw, &symbols); err != nil {
		return lspRange{}, err
	}
	var found []lspRange
	var walk func([]map[string]any)
	walk = func(nodes []map[string]any) {
		for _, node := range nodes {
			if name, _ := node["name"].(string); name == target {
				if value, ok := node["range"]; ok {
					encoded, _ := json.Marshal(value)
					var item lspRange
					if json.Unmarshal(encoded, &item) == nil {
						found = append(found, item)
					}
				}
			}
			if children, ok := node["children"].([]any); ok {
				childNodes := make([]map[string]any, 0, len(children))
				for _, child := range children {
					if childMap, ok := child.(map[string]any); ok {
						childNodes = append(childNodes, childMap)
					}
				}
				walk(childNodes)
			}
		}
	}
	walk(symbols)
	if len(found) == 0 {
		return lspRange{}, fmt.Errorf("symbol %q not found in document symbols", target)
	}
	if len(found) > 1 {
		return lspRange{}, fmt.Errorf("symbol %q is ambiguous in document symbols", target)
	}
	return found[0], nil
}

func runLSPRename(ctx context.Context, tc *toolCtx, root, symbol, newName string) (int, error) {
	if symbol == "" || newName == "" {
		return 0, errors.New("symbol and new_name are required")
	}
	file, line, col, ok := symbolPosition(root, symbol)
	if !ok {
		return 0, fmt.Errorf("symbol %q not found under %s", symbol, root)
	}
	client, err := tc.lspClientFor(file)
	if err != nil {
		return 0, err
	}
	params := posParams(file, line, col)
	params["newName"] = newName
	raw, err := client.call(ctx, "textDocument/rename", params)
	if err != nil {
		return 0, fmt.Errorf("textDocument/rename failed: %w", err)
	}
	return applyLSPWorkspaceEdit(root, raw)
}

func runLSPReplaceSymbol(ctx context.Context, tc *toolCtx, file, symbol, replacement, operation string) error {
	if file == "" || symbol == "" {
		return errors.New("file_path and symbol are required")
	}
	if operation == "" {
		operation = "replace"
	}
	abs, err := tc.resolveWspath(file)
	if err != nil {
		return err
	}
	client, err := tc.lspClientFor(abs)
	if err != nil {
		return err
	}
	raw, err := client.call(ctx, "textDocument/documentSymbol", map[string]any{"textDocument": map[string]any{"uri": fileURI(abs)}})
	if err != nil {
		return fmt.Errorf("documentSymbol failed: %w", err)
	}
	item, err := findDocumentSymbolRange(raw, symbol)
	if err != nil {
		return err
	}
	switch operation {
	case "replace", "replace_symbol":
	case "before", "insert_before":
		item.End = item.Start
	case "after", "insert_after":
		item.Start = item.End
	case "delete", "remove":
		replacement = ""
	default:
		return fmt.Errorf("unsupported symbol edit operation %q", operation)
	}
	change, err := json.Marshal(map[string]any{"changes": map[string]any{fileURI(abs): []lspTextEdit{{Range: item, NewText: replacement}}}})
	if err != nil {
		return err
	}
	_, err = applyLSPWorkspaceEdit(tc.ws.Path, change)
	return err
}
