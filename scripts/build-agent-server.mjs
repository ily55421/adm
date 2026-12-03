// Tauri 构建前从本仓库 server/ 源码编译 admAgent 服务，不再下载或解压 adm-binaries 官方 sidecar。
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const SERVER_DIR = path.join(ROOT, "server");
const BINARIES_DIR = path.join(ROOT, "src-tauri", "binaries");

function targetSpec() {
  const triple = process.env.TAURI_ENV_TARGET_TRIPLE ||
    (process.platform === "win32" ? "x86_64-pc-windows-msvc" :
      process.platform === "darwin" ? (process.arch === "arm64" ? "aarch64-apple-darwin" : "x86_64-apple-darwin") :
        `${process.arch === "arm64" ? "aarch64" : "x86_64"}-unknown-linux-gnu`);
  if (triple.includes("windows") && triple.startsWith("x86_64-")) return { triple, goos: "windows", goarch: "amd64", ext: ".exe" };
  if (triple === "aarch64-apple-darwin") return { triple, goos: "darwin", goarch: "arm64", ext: "" };
  if (triple === "x86_64-apple-darwin") return { triple, goos: "darwin", goarch: "amd64", ext: "" };
  if (triple === "x86_64-unknown-linux-gnu") return { triple, goos: "linux", goarch: "amd64", ext: "" };
  if (triple === "aarch64-unknown-linux-gnu") return { triple, goos: "linux", goarch: "arm64", ext: "" };
  throw new Error(`不支持的 Go 服务端构建目标: ${triple}`);
}

function main() {
  const spec = targetSpec();
  const output = path.join(BINARIES_DIR, `admxAgent-${spec.triple}${spec.ext}`);
  fs.mkdirSync(BINARIES_DIR, { recursive: true });
  const env = {
    ...process.env,
    GOOS: spec.goos,
    GOARCH: spec.goarch,
    CGO_ENABLED: "0",
  };
  console.log(`[agent-server] 从 server/ 源码构建 ${spec.triple} -> ${path.relative(ROOT, output)}`);
  execFileSync("go", ["build", "-trimpath", "-ldflags", "-s -w", "-o", output, "./cmd/admAgent"], {
    cwd: SERVER_DIR,
    env,
    stdio: "inherit",
  });
  const stat = fs.statSync(output);
  console.log(`[agent-server] 构建完成，${(stat.size / 1024 / 1024).toFixed(1)} MiB`);
}

try {
  main();
} catch (error) {
  console.error(`[agent-server] 构建失败: ${error.message}`);
  process.exit(1);
}
