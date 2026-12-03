package server

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// 托管 Node 运行时：系统里没有可用 npm 时，安装 npm 类语言服务器前自动下载官方 Node 发行版。
//
// 原版证据（0.4.7 二进制的静态符号与字符串；真实下载流程未联网对拍）：
// internal/lsp/managed.(*Manager).ensureNodeRuntime / downloadNode / downloadFile / verifyNodeChecksum /
// extractZip / extractTarGz，字符串 "downloading Node 22.14.0"、"https://nodejs.org/dist"、
// "/SHASUMS256.txt"、"checksum mismatch for %s"、"extracting Node"、"unsafe archive entry %q"。
// 原版没有 Python / Go 运行时的下载链路（无对应符号），这里同样不做。
//
// 以下是内嵌自己的取舍（原版不可观测）：安装位置 <install_dir>/runtimes/<归档顶层目录>、
// 校验和缺条目时的文案、ADMAGENT_NODE_DIST_URL 镜像覆盖（原版写死官方源）。

const (
	managedNodeVersion     = "22.14.0"
	managedNodeDistURLEnv  = "ADMAGENT_NODE_DIST_URL"
	managedRuntimeMaxBytes = 256 << 20
)

// lspNodeDownloadMu 串行化运行时下载，避免两个安装任务同时往同一目录写（原版有 "waiting for install lock"）。
// 与 lsp.go 里探测缓存用的 lspRuntimeMu 无关。
var lspNodeDownloadMu sync.Mutex

// managedNodePlatform 给出 Node 官方发行版的平台后缀与归档格式。
func managedNodePlatform(goos, goarch string) (plat, ext string, ok bool) {
	var arch string
	switch goarch {
	case "amd64":
		arch = "x64"
	case "arm64":
		arch = "arm64"
	default:
		return "", "", false
	}
	switch goos {
	case "windows":
		return "win-" + arch, ".zip", true
	case "linux", "darwin":
		return goos + "-" + arch, ".tar.gz", true
	}
	return "", "", false
}

// managedNodeArchiveName 是归档文件名，例如 node-v22.14.0-win-x64.zip。
func managedNodeArchiveName(plat, ext string) string {
	return "node-v" + managedNodeVersion + "-" + plat + ext
}

// nodeDistBaseURL 返回 Node 发行版根地址：默认官方源，可用 ADMAGENT_NODE_DIST_URL 指到镜像或测试夹具。
func nodeDistBaseURL() string {
	if v := strings.TrimRight(os.Getenv(managedNodeDistURLEnv), "/"); v != "" {
		return v
	}
	return "https://nodejs.org/dist"
}

// nodeBinDir 是运行时目录里放可执行文件的子目录（Windows 的 zip 平铺在根，tar.gz 在 bin/ 下）。
func nodeBinDir(runtimeDir string) string {
	if runtime.GOOS == "windows" {
		return runtimeDir
	}
	return filepath.Join(runtimeDir, "bin")
}

// nodeNpmCommand 是运行时目录里 npm 的路径。
func nodeNpmCommand(runtimeDir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(runtimeDir, "npm.cmd")
	}
	return filepath.Join(runtimeDir, "bin", "npm")
}

// nodeRuntimeUsable 判断托管运行时目录是否已带 node 可执行文件。
func nodeRuntimeUsable(runtimeDir string) bool {
	name := "node"
	if runtime.GOOS == "windows" {
		name = "node.exe"
	}
	st, err := os.Stat(filepath.Join(nodeBinDir(runtimeDir), name))
	return err == nil && st.Mode().IsRegular()
}

// agentProxyURL 返回配置里的代理地址（顶层 agent_proxy 或 options.proxy）；未启用或未配置返回空串。
func agentProxyURL(cs *ConfigStore) string {
	if cs == nil {
		return ""
	}
	m := cs.Merged()
	pick := func(raw map[string]any) string {
		if en, ok := raw["enabled"].(bool); ok && !en {
			return ""
		}
		for _, key := range []string{"url", "http_proxy", "https_proxy", "all_proxy"} {
			if v, ok := raw[key].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	if raw, ok := m["agent_proxy"].(map[string]any); ok {
		if v := pick(raw); v != "" {
			return v
		}
	}
	if opts, ok := m["options"].(map[string]any); ok {
		if raw, ok := opts["proxy"].(map[string]any); ok {
			if v := pick(raw); v != "" {
				return v
			}
		}
	}
	return ""
}

// ensureNodeRuntime 保证托管 Node 运行时可用并返回其目录：已有则复用，否则下载、校验、解压。
func (s *Server) ensureNodeRuntime(ctx context.Context, job *lspJob, installDir string) (string, error) {
	plat, ext, ok := managedNodePlatform(runtime.GOOS, runtime.GOARCH)
	if !ok {
		return "", fmt.Errorf("managed runtime download is not implemented yet (%s/%s)", runtime.GOOS, runtime.GOARCH)
	}
	runtimeDir := filepath.Join(installDir, "runtimes", "node-v"+managedNodeVersion+"-"+plat)
	if nodeRuntimeUsable(runtimeDir) {
		return runtimeDir, nil
	}
	lspNodeDownloadMu.Lock()
	defer lspNodeDownloadMu.Unlock()
	if nodeRuntimeUsable(runtimeDir) { // 等锁期间别的任务已装好
		return runtimeDir, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	base := nodeDistBaseURL() + "/v" + managedNodeVersion
	archive := managedNodeArchiveName(plat, ext)
	client := &http.Client{
		Timeout:   15 * time.Minute,
		Transport: lspDownloadTransport(agentProxyURL(NewConfigStore(""))),
	}
	s.appendLSPJobOutput(job, fmt.Sprintf("downloading Node %s\n", managedNodeVersion))

	sums, err := httpGetText(ctx, client, base+"/SHASUMS256.txt", 1<<20)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", "SHASUMS256.txt", err)
	}
	want, ok := sha256For(sums, archive)
	if !ok {
		return "", fmt.Errorf("SHASUMS256.txt has no entry for %s", archive)
	}

	tmp, err := os.MkdirTemp(installDir, ".node-download-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	got, err := downloadFile(ctx, client, base+"/"+archive, filepath.Join(tmp, "archive"), managedRuntimeMaxBytes)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", archive, err)
	}
	if got != want {
		return "", fmt.Errorf("checksum mismatch for %s", archive)
	}

	s.appendLSPJobOutput(job, "extracting Node\n")
	staging := filepath.Join(tmp, "extract")
	if err := extractRuntimeArchive(filepath.Join(tmp, "archive"), staging, ext); err != nil {
		return "", err
	}
	src := filepath.Join(staging, "node-v"+managedNodeVersion+"-"+plat)
	if st, err := os.Stat(src); err != nil || !st.IsDir() {
		return "", fmt.Errorf("archive does not contain node-v%s-%s", managedNodeVersion, plat)
	}
	if err := os.RemoveAll(runtimeDir); err != nil { // 只可能是上次中断留下的残缺目录
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(runtimeDir), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(src, runtimeDir); err != nil {
		return "", err
	}
	return runtimeDir, nil
}

// lspDownloadTransport 返回下载用的传输：配置了代理就走代理，否则保留环境变量代理行为。
func lspDownloadTransport(proxy string) http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	tr := base.Clone()
	if u, err := url.Parse(proxy); err == nil && u.Scheme != "" && u.Host != "" {
		tr.Proxy = http.ProxyURL(u)
	}
	return tr
}

func clientDo(ctx context.Context, client *http.Client, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("status code %d", resp.StatusCode)
	}
	return resp, nil
}

// httpGetText 下载一个小文本，带大小上限。
func httpGetText(ctx context.Context, client *http.Client, rawURL string, max int64) (string, error) {
	resp, err := clientDo(ctx, client, rawURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return "", err
	}
	if int64(len(b)) > max {
		return "", errors.New("response too large")
	}
	return string(b), nil
}

// downloadFile 把 URL 内容写入 dst（带大小上限），边写边算 SHA-256 并返回十六进制摘要。
func downloadFile(ctx context.Context, client *http.Client, rawURL, dst string, max int64) (string, error) {
	resp, err := clientDo(ctx, client, rawURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, max+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if n > max {
		return "", errors.New("response too large")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sha256For 从 SHASUMS256.txt 里取某个文件名的摘要（行格式 "<hex>  <file>"）。
func sha256For(sums, file string) (string, bool) {
	for _, line := range strings.Split(sums, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || strings.TrimPrefix(f[1], "*") != file {
			continue
		}
		sum := strings.ToLower(f[0])
		if len(sum) != 64 {
			continue
		}
		return sum, true
	}
	return "", false
}

// safeArchivePath 校验归档条目名并返回相对目标路径；绝对路径、盘符、..、反斜杠一律判为越界。
func safeArchivePath(name string) (string, bool) {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, ":") {
		return "", false
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return filepath.FromSlash(clean), true
}

// extractRuntimeArchive 把 Node 发行版解压到 dst（zip 或 tar.gz），拒绝越界条目。
func extractRuntimeArchive(archivePath, dst, ext string) error {
	switch ext {
	case ".zip":
		return extractZipArchive(archivePath, dst)
	case ".tar.gz":
		return extractTarGzArchive(archivePath, dst)
	}
	return fmt.Errorf("unsupported runtime archive %q", ext)
}

func extractZipArchive(archivePath, dst string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, zf := range zr.File {
		rel, ok := safeArchivePath(zf.Name)
		if !ok {
			return fmt.Errorf("unsafe archive entry %q", zf.Name)
		}
		target := filepath.Join(dst, rel)
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		err = writeArchiveFile(target, rc, zf.Mode().Perm())
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func extractTarGzArchive(archivePath, dst string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		rel, ok := safeArchivePath(hdr.Name)
		if !ok {
			return fmt.Errorf("unsafe archive entry %q", hdr.Name)
		}
		target := filepath.Join(dst, rel)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := writeArchiveFile(target, tr, hdr.FileInfo().Mode().Perm()); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if runtime.GOOS == "windows" { // Node 在 Windows 用 zip，这里不会走到
				continue
			}
			// Node 用相对符号链接提供 bin/npm 等；目标解析后必须仍在归档内
			resolved := path.Clean(path.Join(path.Dir(hdr.Name), hdr.Linkname))
			if path.IsAbs(hdr.Linkname) || strings.HasPrefix(resolved, "../") {
				return fmt.Errorf("unsafe archive entry %q", hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported archive entry %q", hdr.Name)
		}
	}
}

func writeArchiveFile(target string, r io.Reader, perm os.FileMode) error {
	if perm == 0 {
		perm = 0o644
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
