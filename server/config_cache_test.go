package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigCacheInvalidatesOnExternalFileChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admAgent.json")
	first := []byte(`{"options":{"marker":"first"}}`)
	second := []byte(`{"options":{"marker":"second-value-longer"}}`)
	if err := os.WriteFile(path, first, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadFile(path)["options"].(map[string]any)["marker"]; got != "first" {
		t.Fatalf("first cached read = %v", got)
	}
	if err := os.WriteFile(path, second, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadFile(path)["options"].(map[string]any)["marker"]; got != "second-value-longer" {
		t.Fatalf("cache did not invalidate after external file change: %v", got)
	}
}

func TestConfigSaveSkipsIdenticalWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admAgent.json")
	value := map[string]any{"options": map[string]any{"enabled": true}}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveFile(path, value); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("identical config rewrote file: mtime %v -> %v", before.ModTime(), after.ModTime())
	}
}
