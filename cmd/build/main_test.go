package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWithEnvReplacesKeysCaseInsensitively(t *testing.T) {
	got := withEnv([]string{"Path=old", "GOTOOLCHAIN=auto", "KEEP=yes"}, map[string]string{"PATH": "new", "GOTOOLCHAIN": goToolchainEnv})
	values := make(map[string]string, len(got))
	for _, entry := range got {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[strings.ToUpper(key)] = value
		}
	}
	if values["PATH"] != "new" || values["GOTOOLCHAIN"] != goToolchainEnv || values["KEEP"] != "yes" {
		t.Fatalf("withEnv() = %#v", got)
	}
}

func TestParsePlatform(t *testing.T) {
	tests := []struct {
		platform, goos, goarch, ext string
		wantErr                     bool
	}{
		{"windows/amd64", "windows", "amd64", ".exe", false},
		{"darwin/arm64", "darwin", "arm64", "", false},
		{"linux/amd64", "linux", "amd64", "", false},
		{"windows/arm64", "", "", "", true},
		{"darwin/386", "", "", "", true},
		{"bad-platform", "", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.platform, func(t *testing.T) {
			goos, goarch, ext, err := parsePlatform(tt.platform)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parsePlatform(%q) error = %v, wantErr %v", tt.platform, err, tt.wantErr)
			}
			if err == nil && (goos != tt.goos || goarch != tt.goarch || ext != tt.ext) {
				t.Fatalf("parsePlatform(%q) = (%q, %q, %q)", tt.platform, goos, goarch, ext)
			}
		})
	}
}

func TestPrepareFrontendDistRestoresExistingTree(t *testing.T) {
	frontendDir := t.TempDir()
	distDir := filepath.Join(frontendDir, "dist")
	files := map[string]string{
		".gitkeep":         "",
		"old-output.js":    "old",
		"nested/style.css": "old css",
	}
	for name, contents := range files {
		path := filepath.Join(distDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	restore, err := prepareFrontendDist(frontendDir)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(distDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ".gitkeep" {
		t.Fatalf("prepared dist entries = %#v, want only .gitkeep", entries)
	}
	if err := os.WriteFile(filepath.Join(distDir, "built.js"), []byte("build"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := restore(); err != nil {
		t.Fatalf("restore() error = %v", err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(distDir, name))
		if err != nil || string(got) != want {
			t.Fatalf("restored %s = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(distDir, "built.js")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("generated file still exists or stat failed: %v", err)
	}
	if err := restore(); err != nil {
		t.Fatalf("second restore() should be a no-op, got %v", err)
	}
}

func TestPrepareFrontendDistRestoresAbsentDirectory(t *testing.T) {
	frontendDir := t.TempDir()
	restore, err := prepareFrontendDist(frontendDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(frontendDir, "dist")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dist should remain absent, stat error = %v", err)
	}
}

func TestEmbedAgentBinaryRestoresAfterPartialCopyFailure(t *testing.T) {
	for _, failureAt := range []int{1, 2} {
		t.Run(map[int]string{1: "public", 2: "dist"}[failureAt], func(t *testing.T) {
			frontendDir := t.TempDir()
			publicPath := filepath.Join(frontendDir, "public", "admxAgent.bin")
			distPath := filepath.Join(frontendDir, "dist", "admxAgent.bin")
			for path, value := range map[string]string{publicPath: "public placeholder", distPath: "dist placeholder"} {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			output := filepath.Join(t.TempDir(), "agent.bin")
			if err := os.WriteFile(output, []byte("agent binary"), 0o755); err != nil {
				t.Fatal(err)
			}
			calls := 0
			copyWithFailure := func(source, destination string, mode os.FileMode) error {
				calls++
				if calls == failureAt {
					if err := os.WriteFile(destination, []byte("partially overwritten"), mode); err != nil {
						return err
					}
					return errors.New("injected partial copy failure")
				}
				return copyFile(source, destination, mode)
			}
			if _, err := embedAgentBinary(output, frontendDir, copyWithFailure); err == nil || !strings.Contains(err.Error(), "injected partial copy failure") {
				t.Fatalf("embedAgentBinary() error = %v, want injected partial copy failure", err)
			}
			for path, want := range map[string]string{publicPath: "public placeholder", distPath: "dist placeholder"} {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Fatalf("rollback %s = %q, %v; want %q", path, got, err, want)
				}
			}
		})
	}
}

func TestEmbedAgentBinaryRestoresAfterSuccess(t *testing.T) {
	frontendDir := t.TempDir()
	publicPath := filepath.Join(frontendDir, "public", "admxAgent.bin")
	distPath := filepath.Join(frontendDir, "dist", "admxAgent.bin")
	if err := os.MkdirAll(filepath.Dir(publicPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(distPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publicPath, []byte("source placeholder"), 0o644); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "agent.bin")
	if err := os.WriteFile(output, []byte("agent binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	restore, err := embedAgentBinary(output, frontendDir, copyFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	public, err := os.ReadFile(publicPath)
	if err != nil || string(public) != "source placeholder" {
		t.Fatalf("public placeholder = %q, %v", public, err)
	}
	if _, err := os.Stat(distPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dist placeholder should be absent, stat error = %v", err)
	}
}

func TestRestoreFileReturnsFilesystemError(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(parent, []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := restoreFile(filepath.Join(parent, "admxAgent.bin"), fileSnapshot{contents: []byte("original"), mode: 0o644, exists: true})
	if err == nil {
		t.Fatal("restoreFile() error = nil, want parent path error")
	}
}
