package server

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// 测试夹具：在内存里生成假的 Node 发行版归档，由本地 HTTP 站点充当发行版源，全程不联网。

// npmStubCmd / npmStubSh 是归档里的假 npm：把收到的参数写到同目录的 npm-args.txt 后成功退出。
const (
	npmStubCmd = "@echo off\r\necho %*>>\"%~dp0npm-args.txt\"\r\nexit /b 0\r\n"
	npmStubSh  = "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$(dirname \"$0\")/npm-args.txt\"\n"
)

type archiveEntry struct {
	Name string
	Body string
	Link string // tar.gz 的符号链接目标；zip 忽略
	Dir  bool   // tar.gz 的目录条目
}

type runtimeFixture struct {
	plat, ext, archive string
	body               []byte
	sums               string
	archiveHits        atomic.Int32
}

func isolateDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ADMAGENT_DATA_DIR", dir)
	return dir
}

func writeGlobalConfig(t *testing.T, dir string, cfg map[string]any) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "admAgent.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func archiveBytes(t *testing.T, ext string, entries []archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	switch ext {
	case ".zip":
		zw := zip.NewWriter(&buf)
		for _, e := range entries {
			w, err := zw.Create(e.Name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(e.Body)); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	case ".tar.gz":
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, e := range entries {
			hdr := &tar.Header{Name: e.Name, Mode: 0o644, Typeflag: tar.TypeReg}
			switch {
			case e.Dir:
				hdr.Typeflag = tar.TypeDir
			case e.Link != "":
				hdr.Typeflag = tar.TypeSymlink
				hdr.Linkname = e.Link
			case strings.HasPrefix(e.Body, "#!"):
				hdr.Mode = 0o755
				hdr.Size = int64(len(e.Body))
			default:
				hdr.Size = int64(len(e.Body))
			}
			if err := tw.WriteHeader(hdr); err != nil {
				t.Fatal(err)
			}
			if hdr.Typeflag == tar.TypeReg {
				if _, err := tw.Write([]byte(e.Body)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unsupported archive ext %q", ext)
	}
	return buf.Bytes()
}

func runtimeArchiveEntries(plat string) []archiveEntry {
	top := "node-v" + managedNodeVersion + "-" + plat
	if strings.HasPrefix(plat, "win-") {
		return []archiveEntry{
			{Name: top + "/node.exe", Body: "# fake node"},
			{Name: top + "/npm.cmd", Body: npmStubCmd},
			{Name: top + "/node_modules/npm/bin/npm-cli.js"},
		}
	}
	return []archiveEntry{
		{Name: top + "/bin/node", Body: "#!/bin/sh\nexit 0\n"},
		{Name: top + "/bin/npm", Body: npmStubSh},
		{Name: top + "/lib/node_modules/npm/bin/npm-cli.js"},
	}
}

func newRuntimeFixture(t *testing.T) *runtimeFixture {
	t.Helper()
	plat, ext, ok := managedNodePlatform(runtime.GOOS, runtime.GOARCH)
	if !ok {
		t.Skipf("no managed node platform for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	fx := &runtimeFixture{plat: plat, ext: ext, archive: managedNodeArchiveName(plat, ext)}
	fx.body = archiveBytes(t, ext, runtimeArchiveEntries(plat))
	sum := sha256.Sum256(fx.body)
	fx.sums = hex.EncodeToString(sum[:]) + "  " + fx.archive + "\n"
	return fx
}

// startDist 起一个假的发行版站点并通过环境变量指过去；归档内容为空时返回 404。
func startDist(t *testing.T, fx *runtimeFixture) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v"+managedNodeVersion+"/SHASUMS256.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, fx.sums)
	})
	mux.HandleFunc("/v"+managedNodeVersion+"/"+fx.archive, func(w http.ResponseWriter, r *http.Request) {
		fx.archiveHits.Add(1)
		if fx.body == nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(fx.body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Setenv(managedNodeDistURLEnv, srv.URL)
}

func noLeftoverDownloads(t *testing.T, installDir string) {
	t.Helper()
	entries, err := os.ReadDir(installDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".node-download-") {
			t.Errorf("leftover download dir %s", e.Name())
		}
	}
}

func TestManagedNodePlatform(t *testing.T) {
	cases := []struct {
		goos, goarch, plat, ext string
		ok                      bool
	}{
		{"windows", "amd64", "win-x64", ".zip", true},
		{"windows", "arm64", "win-arm64", ".zip", true},
		{"linux", "amd64", "linux-x64", ".tar.gz", true},
		{"linux", "arm64", "linux-arm64", ".tar.gz", true},
		{"darwin", "amd64", "darwin-x64", ".tar.gz", true},
		{"darwin", "arm64", "darwin-arm64", ".tar.gz", true},
		{"windows", "386", "", "", false},
		{"freebsd", "amd64", "", "", false},
	}
	for _, c := range cases {
		plat, ext, ok := managedNodePlatform(c.goos, c.goarch)
		if plat != c.plat || ext != c.ext || ok != c.ok {
			t.Errorf("%s/%s = (%q, %q, %v), want (%q, %q, %v)", c.goos, c.goarch, plat, ext, ok, c.plat, c.ext, c.ok)
		}
	}
}

func TestSha256For(t *testing.T) {
	good := strings.Repeat("ab", 32)
	other := strings.Repeat("cd", 32)
	sums := strings.Join([]string{
		other + "  node-v22.14.0-linux-x64.tar.gz",
		strings.ToUpper(good) + "  node-v22.14.0-win-x64.zip",
		"not-a-checksum line with too many fields here",
		"", "# comment ignored",
	}, "\n")
	if got, ok := sha256For(sums, "node-v22.14.0-win-x64.zip"); !ok || got != good {
		t.Fatalf("win-x64 = (%q, %v), want (%q, true)", got, ok, good)
	}
	if _, ok := sha256For(sums, "node-v22.14.0-darwin-arm64.tar.gz"); ok {
		t.Fatal("missing entry should not match")
	}
	if got, ok := sha256For(other+" *node-x.zip\n", "node-x.zip"); !ok || got != other {
		t.Fatalf("binary-mode line = (%q, %v)", got, ok)
	}
}

// TestEnsureNodeRuntimeDownloadVerifyExtract：无运行时 -> 下载、校验、解压；再次调用直接复用。
func TestEnsureNodeRuntimeDownloadVerifyExtract(t *testing.T) {
	isolateDataDir(t)
	fx := newRuntimeFixture(t)
	startDist(t, fx)
	installDir := t.TempDir()
	job := &lspJob{}

	got, err := (&Server{}).ensureNodeRuntime(context.Background(), job, installDir)
	if err != nil {
		t.Fatalf("ensureNodeRuntime: %v\njob output:\n%s", err, job.Output)
	}
	wantDir := filepath.Join(installDir, "runtimes", "node-v"+managedNodeVersion+"-"+fx.plat)
	if got != wantDir || !nodeRuntimeUsable(got) {
		t.Fatalf("runtime dir = %q (usable=%v), want %q", got, nodeRuntimeUsable(got), wantDir)
	}
	if _, err := os.Stat(nodeNpmCommand(got)); err != nil {
		t.Fatalf("npm missing in managed runtime: %v", err)
	}
	for _, want := range []string{"downloading Node 22.14.0\n", "extracting Node\n"} {
		if !strings.Contains(job.Output, want) {
			t.Errorf("job output lacks %q:\n%s", want, job.Output)
		}
	}
	if n := fx.archiveHits.Load(); n != 1 {
		t.Fatalf("archive requests = %d, want 1", n)
	}
	noLeftoverDownloads(t, installDir)

	if _, err := (&Server{}).ensureNodeRuntime(context.Background(), job, installDir); err != nil {
		t.Fatalf("second call (cache hit): %v", err)
	}
	if n := fx.archiveHits.Load(); n != 1 {
		t.Fatalf("archive requests after cache hit = %d, want 1", n)
	}
}

func TestEnsureNodeRuntimeChecksumMismatch(t *testing.T) {
	isolateDataDir(t)
	fx := newRuntimeFixture(t)
	fx.sums = strings.Repeat("0", 64) + "  " + fx.archive + "\n"
	startDist(t, fx)
	installDir := t.TempDir()
	_, err := (&Server{}).ensureNodeRuntime(context.Background(), &lspJob{}, installDir)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch for "+fx.archive) {
		t.Fatalf("err = %v, want checksum mismatch for %s", err, fx.archive)
	}
	if _, serr := os.Stat(filepath.Join(installDir, "runtimes")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("runtimes dir should not exist after mismatch, stat err = %v", serr)
	}
	noLeftoverDownloads(t, installDir)
}

func TestEnsureNodeRuntimeNoChecksumEntry(t *testing.T) {
	isolateDataDir(t)
	fx := newRuntimeFixture(t)
	fx.sums = strings.Repeat("ab", 32) + "  some-other-file.zip\n"
	startDist(t, fx)
	_, err := (&Server{}).ensureNodeRuntime(context.Background(), &lspJob{}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "has no entry for "+fx.archive) {
		t.Fatalf("err = %v, want missing checksum entry", err)
	}
	if n := fx.archiveHits.Load(); n != 0 {
		t.Fatalf("archive must not be downloaded without a checksum, requests = %d", n)
	}
}

func TestEnsureNodeRuntimeDownloadHTTPError(t *testing.T) {
	isolateDataDir(t)
	fx := newRuntimeFixture(t)
	fx.body = nil // 归档路径返回 404
	startDist(t, fx)
	installDir := t.TempDir()
	_, err := (&Server{}).ensureNodeRuntime(context.Background(), &lspJob{}, installDir)
	if err == nil || !strings.Contains(err.Error(), "download "+fx.archive) || !strings.Contains(err.Error(), "status code 404") {
		t.Fatalf("err = %v, want download %s: status code 404", err, fx.archive)
	}
	noLeftoverDownloads(t, installDir)
}

// TestExtractRejectsUnsafeEntries：zip 与 tar.gz 里的越界条目一律拒绝（原版 "unsafe archive entry %q"）。
func TestExtractRejectsUnsafeEntries(t *testing.T) {
	for _, ext := range []string{".zip", ".tar.gz"} {
		for _, name := range []string{"../evil", "/abs/evil", "C:/evil", "dir\\..\\evil"} {
			archive := filepath.Join(t.TempDir(), "archive"+ext)
			if err := os.WriteFile(archive, archiveBytes(t, ext, []archiveEntry{{Name: name, Body: "x"}}), 0o644); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(t.TempDir(), "out")
			err := extractRuntimeArchive(archive, dst, ext)
			if err == nil || !strings.Contains(err.Error(), "unsafe archive entry") {
				t.Errorf("%s entry %q: err = %v, want unsafe archive entry", ext, name, err)
			}
		}
	}
}

// TestExtractTarGzPlainEntries：tar.gz 的目录与普通文件条目能正确解压。Windows 上运行时本身走 zip，
// 所以这里显式测 tar.gz 分支；符号链接另见下一条（仅 tar.gz 平台可跑）。
func TestExtractTarGzPlainEntries(t *testing.T) {
	top := "node-v" + managedNodeVersion + "-linux-x64"
	archive := filepath.Join(t.TempDir(), "node.tar.gz")
	body := archiveBytes(t, ".tar.gz", []archiveEntry{
		{Name: top + "/", Dir: true},
		{Name: top + "/bin/", Dir: true},
		{Name: top + "/bin/node", Body: "#!/bin/sh\nexit 0\n"},
		{Name: top + "/lib/x.js", Body: "// x\n"},
	})
	if err := os.WriteFile(archive, body, 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if err := extractRuntimeArchive(archive, dst, ".tar.gz"); err != nil {
		t.Fatalf("extract: %v", err)
	}
	for name, want := range map[string]string{top + "/bin/node": "#!/bin/sh\nexit 0\n", top + "/lib/x.js": "// x\n"} {
		got, err := os.ReadFile(filepath.Join(dst, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if st, err := os.Stat(filepath.Join(dst, top, "bin")); err != nil || !st.IsDir() {
		t.Errorf("bin dir: %v, %v", st, err)
	}
	if err := extractRuntimeArchive(filepath.Join(t.TempDir(), "x"), dst, ".7z"); err == nil {
		t.Error("unsupported archive ext should fail")
	}
}

// TestExtractTarGzKeepsSymlinks：Node 的 tar.gz 用相对符号链接提供 bin/npm，解压后必须仍是指向归档内的链接；
// 指向归档外的链接按越界处理。
func TestExtractTarGzKeepsSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Node 在 Windows 用 zip；符号链接分支只在 tar.gz 平台生效")
	}
	top := "node-v" + managedNodeVersion + "-linux-x64"
	build := func(link string) string {
		archive := filepath.Join(t.TempDir(), "node.tar.gz")
		body := archiveBytes(t, ".tar.gz", []archiveEntry{
			{Name: top + "/bin/node", Body: "#!/bin/sh\nexit 0\n"},
			{Name: top + "/bin/npm", Link: link},
			{Name: top + "/lib/node_modules/npm/bin/npm-cli.js"},
		})
		if err := os.WriteFile(archive, body, 0o644); err != nil {
			t.Fatal(err)
		}
		return archive
	}
	archive := build("../lib/node_modules/npm/bin/npm-cli.js")
	dst := filepath.Join(t.TempDir(), "out")
	if err := extractRuntimeArchive(archive, dst, ".tar.gz"); err != nil {
		t.Fatalf("extract: %v", err)
	}
	link, err := os.Readlink(filepath.Join(dst, top, "bin", "npm"))
	if err != nil || link != "../lib/node_modules/npm/bin/npm-cli.js" {
		t.Fatalf("bin/npm link = %q, %v", link, err)
	}
	if st, err := os.Stat(filepath.Join(dst, top, "bin", "node")); err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("bin/node should be executable: %v, %v", st, err)
	}

	if err := extractRuntimeArchive(build("../../../etc/passwd"), filepath.Join(t.TempDir(), "out"), ".tar.gz"); err == nil ||
		!strings.Contains(err.Error(), "unsafe archive entry") {
		t.Fatalf("escaping symlink: err = %v, want unsafe archive entry", err)
	}
}

func TestAgentProxyURL(t *testing.T) {
	cases := []struct {
		name string
		cfg  map[string]any
		want string
	}{
		{"no config", nil, ""},
		{"agent_proxy enabled", map[string]any{"agent_proxy": map[string]any{"enabled": true, "url": "http://127.0.0.1:7890"}}, "http://127.0.0.1:7890"},
		{"agent_proxy disabled", map[string]any{"agent_proxy": map[string]any{"enabled": false, "url": "http://127.0.0.1:7890"}}, ""},
		{"agent_proxy https_proxy", map[string]any{"agent_proxy": map[string]any{"https_proxy": "http://127.0.0.1:7891"}}, "http://127.0.0.1:7891"},
		{"options.proxy", map[string]any{"options": map[string]any{"proxy": map[string]any{"http_proxy": "http://127.0.0.1:7892"}}}, "http://127.0.0.1:7892"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := isolateDataDir(t)
			if c.cfg != nil {
				writeGlobalConfig(t, dir, c.cfg)
			}
			if got := agentProxyURL(NewConfigStore("")); got != c.want {
				t.Fatalf("agentProxyURL = %q, want %q", got, c.want)
			}
		})
	}
}

// systemOnlyPath 返回一个不含 node / npm 的 PATH（Windows 只留 System32）。
func systemOnlyPath() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("SystemRoot"), "System32")
	}
	return "/usr/bin:/bin"
}

// TestInstallNodeServerFallsBackToManagedRuntime：系统 PATH 里没有 npm 时，安装改用下载来的托管运行时里的 npm。
func TestInstallNodeServerFallsBackToManagedRuntime(t *testing.T) {
	isolateDataDir(t)
	fx := newRuntimeFixture(t)
	startDist(t, fx)
	t.Setenv("PATH", systemOnlyPath())
	if _, err := exec.LookPath("npm"); err == nil {
		t.Skip("npm is still resolvable on the system-only PATH")
	}
	spec, ok := lspSpecByName("bashls")
	if !ok {
		t.Fatal("bashls spec missing")
	}
	dir := t.TempDir()
	job := &lspJob{}
	bin, err := (&Server{}).installNodeServer(context.Background(), job, dir, spec)
	if err != nil {
		t.Fatalf("installNodeServer: %v\njob output:\n%s", err, job.Output)
	}
	if want := filepath.Join(dir, "npm", spec.Name); !strings.HasPrefix(bin, want) {
		t.Fatalf("binary = %q, want under %q", bin, want)
	}
	runtimeDir := filepath.Join(dir, "runtimes", "node-v"+managedNodeVersion+"-"+fx.plat)
	argsFile := filepath.Join(filepath.Dir(nodeNpmCommand(runtimeDir)), "npm-args.txt")
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("managed npm was not run: %v\njob output:\n%s", err, job.Output)
	}
	args := string(raw)
	for _, want := range []string{"install", "--no-audit", "--prefix", spec.Pkg + "@" + spec.Version} {
		if !strings.Contains(args, want) {
			t.Errorf("npm args %q lack %q", args, want)
		}
	}
	if job.Step != "npm_install" {
		t.Fatalf("job step = %q, want npm_install", job.Step)
	}
}
