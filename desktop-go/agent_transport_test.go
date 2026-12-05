package main

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestAgentConfigDirMatchesExistingPlatformLayout(t *testing.T) {
	home := t.TempDir()
	localAppData := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", localAppData)
	got := agentConfigDir()
	want := filepath.Join(home, ".config", "admAgent")
	if runtime.GOOS == "windows" {
		want = filepath.Join(localAppData, "admAgent")
	}
	if got != want {
		t.Fatalf("agentConfigDir()=%q, want %q", got, want)
	}
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", "")
		if got, want := agentConfigDir(), filepath.Join(home, "AppData", "Local", "admAgent"); got != want {
			t.Fatalf("agentConfigDir() fallback=%q, want %q", got, want)
		}
	}
}
