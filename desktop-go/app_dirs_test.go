package main

import (
	"path/filepath"
	"testing"
)

func TestApplicationDirsForPlatform(t *testing.T) {
	tests := []struct {
		name, goos, home, localAppData, xdgDataHome, wantData, wantBase string
	}{
		{"windows configured local app data", "windows", `C:\Users\user`, `D:\Local`, "", filepath.Join(`D:\Local`, "ADMX"), `C:\Users\user`},
		{"windows fallback local app data", "windows", `C:\Users\user`, "", "", filepath.Join(`C:\Users\user`, "AppData", "Local", "ADMX"), `C:\Users\user`},
		{"macOS app support", "darwin", "/Users/user", "", "", filepath.Join("/Users/user", "Library", "Application Support", "com.admx.admapp"), filepath.Join("/Users/user", "Library", "Application Support", "com.admx.admapp")},
		{"Linux XDG data", "linux", "/home/user", "", "/data/user", filepath.Join("/data/user", "com.admx.admapp"), filepath.Join("/data/user", "com.admx.admapp")},
		{"Linux fallback data", "linux", "/home/user", "", "", filepath.Join("/home/user", ".local", "share", "com.admx.admapp"), filepath.Join("/home/user", ".local", "share", "com.admx.admapp")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dataDir, baseDir := applicationDirsFor(tt.goos, tt.home, tt.localAppData, tt.xdgDataHome)
			if dataDir != tt.wantData || baseDir != tt.wantBase {
				t.Fatalf("applicationDirsFor() = (%q, %q), want (%q, %q)", dataDir, baseDir, tt.wantData, tt.wantBase)
			}
		})
	}
}
