package main

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestApplicationDirsUsesPlatformBaseDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("XDG_DATA_HOME", "")
	dataDir, baseDir := applicationDirs()
	wantData := filepath.Join(home, ".local", "share", "com.admx.admapp")
	wantBase := wantData
	switch runtime.GOOS {
	case "windows":
		wantData = filepath.Join(home, "AppData", "Local", "ADMX")
		wantBase = home
	case "darwin":
		wantData = filepath.Join(home, "Library", "Application Support", "com.admx.admapp")
		wantBase = wantData
	}
	if dataDir != wantData || baseDir != wantBase {
		t.Fatalf("applicationDirs() = (%q, %q), want (%q, %q)", dataDir, baseDir, wantData, wantBase)
	}
}
