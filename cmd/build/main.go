package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	appVersion       = "0.8.5"
	agentPlaceholder = "placeholder; run go run ./cmd/build to embed the current platform Agent server\n"
	wailsCLIModule   = "github.com/wailsapp/wails/v2/cmd/wails@v2.17.1"
	goToolchainEnv   = "go1.26.4"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "Go 桌面构建失败：", err)
		os.Exit(1)
	}
}

func run(args []string) (runErr error) {
	root, err := filepath.Abs(".")
	if err != nil {
		return err
	}
	mode := "build"
	if len(args) > 0 {
		mode, args = args[0], args[1:]
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	if len(args) > 0 {
		platform = args[0]
	}
	if mode == "agent" {
		output, err := compileAgentServer(root, platform)
		if err == nil {
			fmt.Printf("Agent server 构建完成：%s\n", output)
		}
		return err
	}
	goDir := filepath.Join(root, "desktop-go")
	if mode == "bindings" {
		if err := runGoCommand(goDir, "go", "mod", "tidy"); err != nil {
			return err
		}
		return runWails(root, goDir, "generate", "module")
	}
	if mode != "build" && mode != "dev" && mode != "nsis" {
		return fmt.Errorf("未知构建模式 %q；可用：build [os/arch]、nsis、dev、agent、bindings", mode)
	}
	if mode == "nsis" {
		platform = "windows/amd64"
	}
	frontendDir := filepath.Join(goDir, "frontend")
	if _, err := os.Stat(filepath.Join(goDir, "wails.json")); err != nil {
		return fmt.Errorf("找不到 desktop-go/wails.json：%w", err)
	}
	if err := runCommand(frontendDir, "pnpm", "install", "--frozen-lockfile"); err != nil {
		return err
	}
	if err := runCommand(frontendDir, "pnpm", "typecheck"); err != nil {
		return err
	}
	restoreDist, err := prepareFrontendDist(frontendDir)
	if err != nil {
		return err
	}
	defer func() {
		if err := restoreDist(); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("恢复前端 embed 目录失败：%w", err))
		}
	}()
	// 完整包：把 src/ 业务前端（含 Tauri IPC 兼容层）复制进 dist，替代验证页。
	if err := populateBusinessFrontend(root, filepath.Join(frontendDir, "dist")); err != nil {
		return err
	}
	restoreAgent, err := embedAgentServer(root, platform)
	if err != nil {
		return err
	}
	defer func() {
		if err := restoreAgent(); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("恢复 Agent server 源码资源失败：%w", err))
		}
	}()
	if err := runGoCommand(goDir, "go", "mod", "tidy"); err != nil {
		return err
	}
	if err := runWails(root, goDir, "generate", "module"); err != nil {
		return err
	}
	switch mode {
	case "build":
		return runWails(root, goDir, "build", "-clean", "-m", "-nosyncgomod", "-platform", platform, "-ldflags", "-X main.appVersion="+appVersion)
	case "nsis":
		// 用户级安装：装到 %LOCALAPPDATA%\Programs\ADMX 并覆盖「当前用户桌面」的同名快捷方式，
		// 避免机器级安装把图标只写到公共桌面、而用户桌面残留指向旧版 Tauri 的 lnk。
		if err := runWails(root, goDir, "build", "-clean", "-m", "-nosyncgomod", "-platform", platform, "-nsis", "-installscope", "user", "-ldflags", "-X main.appVersion="+appVersion); err != nil {
			return err
		}
		installer := filepath.Join(goDir, "build", "bin", "ADMX-amd64-installer.exe")
		info, err := os.Stat(installer)
		if err != nil || info.Size() == 0 {
			return fmt.Errorf("Wails 未生成 NSIS 安装器 %s（请确认已安装 makensis）", installer)
		}
		return nil
	default:
		return runWails(root, goDir, "dev")
	}
}

func runWails(root, dir string, args ...string) error {
	toolEnv := withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": goToolchainEnv})
	binDir := filepath.Join(root, "Temp", "cache", "go-bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return err
	}
	binary := "wails"
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	path := filepath.Join(binDir, binary)
	versionPath := path + ".version"
	version, _ := os.ReadFile(versionPath)
	_, binaryErr := os.Stat(path)
	if string(version) != "v2.17.1" || binaryErr != nil {
		cmd := exec.Command("go", "install", wailsCLIModule)
		cmd.Env = withEnv(toolEnv, map[string]string{"GOBIN": binDir})
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("安装固定版本 Wails CLI 失败：%w", err)
		}
		if err := os.WriteFile(versionPath, []byte("v2.17.1"), 0o644); err != nil {
			return fmt.Errorf("写入 Wails CLI 版本标记失败：%w", err)
		}
	}
	return runCommandWithEnv(dir, toolEnv, path, args...)
}

func embedAgentServer(root, platform string) (func() error, error) {
	output, err := compileAgentServer(root, platform)
	if err != nil {
		return nil, err
	}
	return embedAgentBinary(output, filepath.Join(root, "desktop-go", "frontend"), copyFile)
}

func embedAgentBinary(output, frontendDir string, copy func(string, string, os.FileMode) error) (func() error, error) {
	publicPath := filepath.Join(frontendDir, "public", "admxAgent.bin")
	distPath := filepath.Join(frontendDir, "dist", "admxAgent.bin")
	publicPrevious, err := snapshotFile(publicPath)
	if err != nil {
		return nil, fmt.Errorf("读取 Agent server 占位资源失败：%w", err)
	}
	distPrevious, err := snapshotFile(distPath)
	if err != nil {
		return nil, fmt.Errorf("读取 Wails embed Agent server 占位资源失败：%w", err)
	}
	rollback := func(cause error) (func() error, error) {
		restoreErr := errors.Join(restoreFile(publicPath, publicPrevious), restoreFile(distPath, distPrevious))
		return nil, errors.Join(cause, restoreErr)
	}
	if err := copy(output, publicPath, 0o644); err != nil {
		return rollback(fmt.Errorf("准备 Vite 内嵌 Agent server 失败：%w", err))
	}
	if err := copy(output, distPath, 0o644); err != nil {
		return rollback(fmt.Errorf("准备 Wails embed Agent server 失败：%w", err))
	}
	return func() error {
		return errors.Join(restoreFile(publicPath, publicPrevious), restoreFile(distPath, distPrevious))
	}, nil
}

type fileSnapshot struct {
	contents []byte
	mode     os.FileMode
	exists   bool
}

func snapshotFile(path string) (fileSnapshot, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fileSnapshot{}, nil
	}
	if err != nil {
		return fileSnapshot{}, err
	}
	if !info.Mode().IsRegular() {
		return fileSnapshot{}, fmt.Errorf("%s 不是普通文件", path)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return fileSnapshot{}, err
	}
	return fileSnapshot{contents: contents, mode: info.Mode().Perm(), exists: true}, nil
}

func restoreFile(path string, previous fileSnapshot) error {
	if !previous.exists {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, previous.contents, previous.mode); err != nil {
		return err
	}
	return os.Chmod(path, previous.mode)
}

func prepareFrontendDist(frontendDir string) (func() error, error) {
	distDir := filepath.Join(frontendDir, "dist")
	backupDir, err := os.MkdirTemp(frontendDir, ".dist-backup-")
	if err != nil {
		return nil, fmt.Errorf("创建前端 embed 备份目录失败：%w", err)
	}
	backupPath := filepath.Join(backupDir, "dist")
	hadDist := false
	if _, err := os.Lstat(distDir); err == nil {
		if err := os.Rename(distDir, backupPath); err != nil {
			cleanupErr := os.RemoveAll(backupDir)
			return nil, errors.Join(fmt.Errorf("备份前端 embed 目录失败：%w", err), cleanupErr)
		}
		hadDist = true
	} else if !errors.Is(err, os.ErrNotExist) {
		cleanupErr := os.RemoveAll(backupDir)
		return nil, errors.Join(fmt.Errorf("检查前端 embed 目录失败：%w", err), cleanupErr)
	}
	restored := false
	cleaned := false
	restore := func() error {
		if cleaned {
			return nil
		}
		if !restored {
			if err := os.RemoveAll(distDir); err != nil {
				return fmt.Errorf("清理构建后的前端 embed 目录：%w", err)
			}
			if hadDist {
				if err := os.Rename(backupPath, distDir); err != nil {
					return fmt.Errorf("还原原前端 embed 目录：%w", err)
				}
			}
			restored = true
		}
		if err := os.RemoveAll(backupDir); err != nil {
			return fmt.Errorf("清理前端 embed 备份目录：%w", err)
		}
		cleaned = true
		return nil
	}
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		return nil, errors.Join(fmt.Errorf("创建前端 embed 目录失败：%w", err), restore())
	}
	if err := os.WriteFile(filepath.Join(distDir, ".gitkeep"), nil, 0o644); err != nil {
		return nil, errors.Join(fmt.Errorf("创建前端 embed 占位文件失败：%w", err), restore())
	}
	return restore, nil
}

func compileAgentServer(root, platform string) (string, error) {
	goos, goarch, ext, err := parsePlatform(platform)
	if err != nil {
		return "", err
	}
	cacheDir := filepath.Join(root, "Temp", "cache", "go-desktop")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", err
	}
	output := filepath.Join(cacheDir, "admxAgent-"+goos+"-"+goarch+ext)
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", output, "./cmd/admAgent")
	cmd.Dir = filepath.Join(root, "server")
	cmd.Env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": goToolchainEnv, "GOOS": goos, "GOARCH": goarch, "CGO_ENABLED": "0"})
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("从 server/ 编译 %s Agent server 失败：%w", platform, err)
	}
	return output, nil
}

func parsePlatform(platform string) (goos, goarch, ext string, err error) {
	parts := strings.Split(platform, "/")
	if len(parts) != 2 {
		return "", "", "", fmt.Errorf("平台格式应为 os/arch，收到 %q", platform)
	}
	goos, goarch = parts[0], parts[1]
	switch goos {
	case "windows":
		if goarch == "amd64" {
			return goos, goarch, ".exe", nil
		}
	case "darwin":
		if goarch == "amd64" || goarch == "arm64" {
			return goos, goarch, "", nil
		}
	case "linux":
		if goarch == "amd64" || goarch == "arm64" {
			return goos, goarch, "", nil
		}
	}
	return "", "", "", fmt.Errorf("不支持 Agent server 构建目标 %q", platform)
}

func withEnv(source []string, overrides map[string]string) []string {
	result := make([]string, 0, len(source)+len(overrides))
	for _, entry := range source {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, replaced := overrides[strings.ToUpper(key)]; replaced {
				continue
			}
		}
		result = append(result, entry)
	}
	for key, value := range overrides {
		result = append(result, key+"="+value)
	}
	return result
}

func copyFile(source, destination string, mode os.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func runGoCommand(dir, name string, args ...string) error {
	return runCommandWithEnv(dir, withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": goToolchainEnv}), name, args...)
}

func runCommand(dir, name string, args ...string) error {
	return runCommandWithEnv(dir, os.Environ(), name, args...)
}

func runCommandWithEnv(dir string, env []string, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("命令超时：%s %s", name, strings.Join(args, " "))
		}
		return fmt.Errorf("执行 %s %s：%w", name, strings.Join(args, " "), err)
	}
	return nil
}

// populateBusinessFrontend 把 src/ 业务前端与 Tauri IPC 兼容层写入 embed 目录。
func populateBusinessFrontend(root, distDir string) error {
	srcDir := filepath.Join(root, "src")
	if info, err := os.Stat(filepath.Join(srcDir, "index.html")); err != nil || info.IsDir() {
		return fmt.Errorf("找不到业务前端 src/index.html：%w", err)
	}
	if err := copyTree(srcDir, distDir); err != nil {
		return fmt.Errorf("复制业务前端失败：%w", err)
	}
	shimSource := filepath.Join(root, "desktop-go", "frontend", "public", "tauri-shim.js")
	if err := copyFile(shimSource, filepath.Join(distDir, "tauri-shim.js"), 0o644); err != nil {
		return fmt.Errorf("写入 Tauri IPC 兼容层失败：%w", err)
	}
	return injectShimScript(filepath.Join(distDir, "index.html"))
}

// copyTree 递归复制目录内容，保留相对结构。
func copyTree(sourceDir, targetDir string) error {
	return filepath.WalkDir(sourceDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(sourceDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(targetDir, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(path, target, 0o644)
	})
}

// injectShimScript 在业务 index.html 的 </head> 前插入兼容层脚本。
func injectShimScript(indexPath string) error {
	payload, err := os.ReadFile(indexPath)
	if err != nil {
		return fmt.Errorf("读取业务 index.html 失败：%w", err)
	}
	html := string(payload)
	if strings.Contains(html, "tauri-shim.js") {
		return nil
	}
	const marker = "</head>"
	position := strings.Index(html, marker)
	if position < 0 {
		return fmt.Errorf("业务 index.html 缺少 </head>，无法注入 Tauri IPC 兼容层")
	}
	injected := html[:position] + "  <script src=\"./tauri-shim.js\"></script>\n  " + html[position:]
	if err := os.WriteFile(indexPath, []byte(injected), 0o644); err != nil {
		return fmt.Errorf("写入注入后的业务 index.html 失败：%w", err)
	}
	return nil
}
