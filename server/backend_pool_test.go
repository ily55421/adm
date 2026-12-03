package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestObservedBackendPoolDefaultProviderResponses(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "admAgent.json")
	config := map[string]any{"providers": defaultProviders()}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store := &ConfigStore{globalPath: configPath}
	providers := store.ProvidersMap()
	local, ok := providers["local"]
	if !ok || local.BaseURL != "http://127.0.0.1:1010/v1" || len(local.Models) != 1 {
		t.Fatalf("local backend pool provider = %+v", local)
	}
	model := local.Models[0]
	if model.ID != "localModel" || model.ContextWindow != 128000 || model.CtxSize != 128000 || model.OutputTokens != 32768 || model.DefaultMaxTokens != 32768 {
		t.Fatalf("local backend model = %+v", model)
	}
	encoded, err := json.Marshal(providers)
	if err != nil {
		t.Fatal(err)
	}
	var response map[string]map[string]any
	if err := json.Unmarshal(encoded, &response); err != nil {
		t.Fatal(err)
	}
	localJSON := response["local"]
	if _, exists := localJSON["api_key"]; exists {
		t.Fatalf("local provider must not invent an API key: %v", localJSON)
	}
	if _, exists := localJSON["discover_models"]; exists {
		t.Fatalf("local backend has no discover_models setting: %v", localJSON)
	}
	localModel, _ := localJSON["models"].([]any)
	fields := localModel[0].(map[string]any)
	if _, exists := fields["supports_images"]; exists {
		t.Fatalf("omitted false model capabilities must remain omitted: %v", fields)
	}
	adm := response["admAgent"]
	if value, exists := adm["discover_models"]; !exists || value != false {
		t.Fatalf("explicit false in provider config must round-trip: %v", adm)
	}
}

func TestDefaultConfigSelectsObservedLocalBackendPoolModel(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ADMAGENT_DATA_DIR", root)
	t.Setenv("ADMAGENT_GLOBAL_DATA", "")
	EnsureDefaultConfig()
	store := NewConfigStore("")
	selected := store.Selected()
	if selected.Provider != "local" || selected.Model != "localModel" {
		t.Fatalf("default selected model = %+v, want local/localModel", selected)
	}
	provider, model, ok := store.FindModel(selected.Provider, selected.Model)
	if !ok || provider.BaseURL != "http://127.0.0.1:1010/v1" || model.ContextWindow != 128000 {
		t.Fatalf("default backend model resolution provider=%+v model=%+v ok=%v", provider, model, ok)
	}
}
