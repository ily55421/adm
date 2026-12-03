package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const projectMemoryBudget = 1024

type projectMemoryAnchor struct {
	Kind      string  `json:"kind"`
	Key       string  `json:"key"`
	Value     string  `json:"value"`
	Why       string  `json:"why,omitempty"`
	Source    string  `json:"source,omitempty"`
	Salience  float64 `json:"salience,omitempty"`
	UpdatedAt int64   `json:"updated_at,omitempty"`
}

var projectMemoryLocks sync.Map

func projectMemoryLock(path string) *sync.Mutex {
	abs, _ := filepath.Abs(path)
	key := filepath.Clean(abs)
	if goos() == "windows" {
		key = strings.ToLower(key)
	}
	value, _ := projectMemoryLocks.LoadOrStore(key, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func readProjectMemory(path string) ([]projectMemoryAnchor, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > 4<<20 {
		return nil, fmt.Errorf("project memory exceeds size limit")
	}
	var anchors []projectMemoryAnchor
	if err := json.Unmarshal(data, &anchors); err != nil {
		return nil, err
	}
	return anchors, nil
}

// atomicProjectJSON leaves the previous file intact unless the complete replacement is ready.
func atomicProjectJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".project-memory-*.tmp")
	if err != nil {
		return err
	}
	tmp := file.Name()
	defer os.Remove(tmp)
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp, path)
}

// syncProjectMemory merges only durable constraints/decisions; disabling the option pauses writes but not reads.
func (ws *workspace) syncProjectMemory(sessionID string, extracted []summaryAnchor) error {
	if !ws.config.OptionsBool("project_memory_sync", true) {
		return nil
	}
	path := filepath.Join(ws.dataDir, "project_memory.json")
	mu := projectMemoryLock(path)
	mu.Lock()
	defer mu.Unlock()

	stored, err := readProjectMemory(path)
	if err != nil {
		return err
	}
	out := make([]projectMemoryAnchor, 0, len(stored)+len(extracted))
	seen := make(map[string]bool)
	for _, anchor := range stored {
		if (anchor.Kind != "constraint" && anchor.Kind != "decision") || strings.TrimSpace(anchor.Value) == "" {
			continue
		}
		if anchor.Key == "" {
			anchor.Key = anchor.Kind + ":" + strings.TrimSpace(anchor.Value)
		}
		if seen[anchor.Key] {
			continue
		}
		seen[anchor.Key] = true
		out = append(out, anchor)
	}
	changed := false
	for _, anchor := range extracted {
		if (anchor.Kind != "constraint" && anchor.Kind != "decision") || strings.TrimSpace(anchor.Value) == "" {
			continue
		}
		anchor.Value = strings.TrimSpace(anchor.Value)
		key := anchor.Kind + ":" + anchor.Value
		if seen[key] {
			continue
		}
		salience := 0.9
		if anchor.Kind == "constraint" {
			salience = 1
		}
		out = append(out, projectMemoryAnchor{
			Kind: anchor.Kind, Key: key, Value: anchor.Value,
			Source: sessionID, Salience: salience,
		})
		seen[key] = true
		changed = true
	}
	if !changed {
		return nil
	}
	return atomicProjectJSON(path, out)
}

func (ws *workspace) renderProjectMemory() string {
	path := filepath.Join(ws.dataDir, "project_memory.json")
	mu := projectMemoryLock(path)
	mu.Lock()
	defer mu.Unlock()
	anchors, err := readProjectMemory(path)
	if err != nil || len(anchors) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Project Memory (cross-session, durable)\nDurable constraints and decisions accumulated across this project's earlier sessions. Follow the constraints; respect prior decisions unless the user or the current code state overrides them:\n")
	count := 0
	for _, anchor := range anchors {
		if (anchor.Kind != "constraint" && anchor.Kind != "decision") || strings.TrimSpace(anchor.Value) == "" {
			continue
		}
		line := "- [" + anchor.Kind + "] " + anchor.Value + "\n"
		if estimateTokens(b.String()+line) > projectMemoryBudget {
			break
		}
		b.WriteString(line)
		count++
	}
	if count == 0 {
		return ""
	}
	return b.String()
}
