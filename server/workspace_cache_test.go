package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newWorkspaceCacheFixture(t *testing.T) (*workspace, string) {
	t.Helper()
	root := t.TempDir()
	configPath := filepath.Join(root, "admAgent.json")
	skillsDir := filepath.Join(root, "skills")
	if err := os.MkdirAll(filepath.Join(skillsDir, "custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{
		"model":   map[string]any{"provider": "fixture", "model": "model-a"},
		"options": map[string]any{"skills_paths": []any{skillsDir}},
	}
	writeJSON := func(path string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON(configPath, config)
	if err := os.WriteFile(filepath.Join(skillsDir, "custom", "SKILL.md"), []byte("---\nname: fixture-skill\ndescription: first\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := &workspace{
		id:       "workspace-cache-test",
		Path:     root,
		dataDir:  filepath.Join(root, ".admx"),
		clientID: "client-cache-test",
		Env:      []string{"CACHE_TEST=1"},
		config:   &ConfigStore{globalPath: configPath},
	}
	return ws, configPath
}

func TestWorkspaceSkillMetadataCacheInvalidatesOnExternalFileChange(t *testing.T) {
	ws, _ := newWorkspaceCacheFixture(t)
	first := listSkills(ws)
	var found bool
	for _, skill := range first {
		if skill.Name == "fixture-skill" {
			found = true
			if skill.Description != "first" {
				t.Fatalf("initial skill description = %q", skill.Description)
			}
		}
	}
	if !found {
		t.Fatal("fixture skill missing from initial result")
	}
	for i := range first {
		if first[i].Name == "fixture-skill" {
			first[i].Description = "mutated by caller"
		}
	}
	second := listSkills(ws)
	for _, skill := range second {
		if skill.Name == "fixture-skill" && skill.Description != "first" {
			t.Fatalf("caller mutation leaked into cached skills: %q", skill.Description)
		}
	}
	path := filepath.Join(ws.Path, "skills", "custom", "SKILL.md")
	if err := os.WriteFile(path, []byte("---\nname: fixture-skill\ndescription: changed-longer\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	third := listSkills(ws)
	for _, skill := range third {
		if skill.Name == "fixture-skill" {
			if skill.Description != "changed-longer" {
				t.Fatalf("external skill update did not invalidate cache: %q", skill.Description)
			}
			return
		}
	}
	t.Fatal("fixture skill missing after external update")
}

func TestWorkspaceSnapshotCacheIsIsolatedAndInvalidatesOnConfigChange(t *testing.T) {
	ws, configPath := newWorkspaceCacheFixture(t)
	first := ws.toProto()
	first.Config = []byte("{}")
	first.Env[0] = "caller-mutated"
	first.Skills[0].Name = "caller-mutated"

	second := ws.toProto()
	if string(second.Config) == "{}" || second.Env[0] != "CACHE_TEST=1" || second.Skills[0].Name == "caller-mutated" {
		t.Fatalf("cached workspace snapshot was mutated by caller: %+v", second)
	}
	var cfg map[string]any
	if err := json.Unmarshal(second.Config, &cfg); err != nil {
		t.Fatal(err)
	}
	model := cfg["model"].(map[string]any)
	if model["model"] != "model-a" {
		t.Fatalf("initial model = %v", model["model"])
	}

	updated := map[string]any{
		"model":   map[string]any{"provider": "fixture", "model": "model-b"},
		"options": map[string]any{"skills_paths": []any{filepath.Join(ws.Path, "skills")}},
	}
	data, err := json.Marshal(updated)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	third := ws.toProto()
	if !strings.Contains(string(third.Config), "model-b") {
		t.Fatalf("workspace snapshot did not refresh external config: %s", third.Config)
	}
}

func TestCoordinatorInitAndUpdateAreIdempotent(t *testing.T) {
	c := &coordinator{runs: make(map[string]*runState)}
	const callers = 64
	done := make(chan struct{}, callers)
	for i := 0; i < callers; i++ {
		go func(i int) {
			if i%2 == 0 {
				c.Init()
			} else {
				c.Update()
			}
			done <- struct{}{}
		}(i)
	}
	for i := 0; i < callers; i++ {
		<-done
	}
	c.mu.Lock()
	initialized := c.initialized
	c.mu.Unlock()
	if !initialized {
		t.Fatal("coordinator not initialized after repeated Init/Update calls")
	}
}
