#!/usr/bin/env python3
"""在私有目录中用假 LLM 采集 0.4.9 的提示词、记忆、召回和工具契约。"""
from __future__ import annotations
import argparse
import hashlib
import json
import os
from pathlib import Path
import socket
import subprocess
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--exe", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--turns", type=int, default=8)
    parser.add_argument("--workspace-data-name", default=".admAgent")
    parser.add_argument("--recall-query", default="CedarGateway retries failed calls 4 times CG-RETRY-4")
    parser.add_argument("--recall-probe", action="store_true", help="创建固定多主题归档并比较主动召回排名")
    parser.add_argument("--source-context-window", action="store_true", help="为源码夹具额外设置 context_window")
    args = parser.parse_args()
    root = args.out.resolve()
    if root.exists():
        raise SystemExit("输出目录必须是新目录，避免残留配置串场")
    ws, home, global_dir = root / "ws", root / "home", root / "global"
    for directory in (ws, home, global_dir):
        directory.mkdir(parents=True, exist_ok=True)

    files = {
        "AGENTS.md": "# Project rules\nAlways keep API compatibility.\n",
        "CLAUDE.md": "# Extra rules\nUse pnpm.\n",
        ".cursor/rules/one.mdc": "# Cursor rule\nDo not rename stable symbols.\n",
        "src/a.go": "package main\nfunc Alpha() {}\n",
        "src/deep/x/b.go": "package x\nfunc Beta() {}\n",
        "z.txt": "last\n",
        "node_modules/hidden.txt": "ignored\n",
        ".agents/skills/zeta/SKILL.md": "---\nname: zeta\ndescription: Zeta custom rule.\n---\nZeta body\n",
        ".agents/skills/alpha/SKILL.md": "---\nname: alpha\ndescription: Alpha <&> custom rule.\n---\nAlpha body\n",
    }
    for name, text in files.items():
        path = ws / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")
    user_rules = home / "global.md"
    user_rules.write_text("# Global rules\nNever leak secrets.\n", encoding="utf-8")
    workspace_data = ws / args.workspace_data_name
    workspace_data.mkdir()
    seed = [
        {"kind": "constraint", "key": "constraint:always preserve APIs", "value": "always preserve APIs", "why": "compatibility", "source": "fixture", "salience": 0.9, "updated_at": 1700000000},
        {"kind": "decision", "key": "decision:use SQLite", "value": "use SQLite", "source": "fixture", "salience": 0.8, "updated_at": 1700000000},
    ]
    recall_records = [
        "CedarGateway connection timeout is 17 seconds; tag CG-TIMEOUT-17.",
        "CedarGateway retries failed calls 4 times; tag CG-RETRY-4.",
        "QuartzWorker connection timeout is 17 seconds; tag QW-TIMEOUT-17.",
        "QuartzWorker batch size is 32; tag QW-BATCH-32.",
        "LumenCache entry TTL is 6 minutes; tag LC-TTL-6.",
        "LumenCache eviction policy is FIFO; tag LC-FIFO.",
        "NebulaIndex stores 3-gram terms; tag NI-NGRAM-3.",
        "NebulaIndex rebuild interval is 12 hours; tag NI-REBUILD-12.",
    ]
    (workspace_data / "project_memory.json").write_text(json.dumps(seed), encoding="utf-8")
    records, lock = [], threading.Lock()

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
            with lock:
                records.append(body)
            messages = body.get("messages") or []
            probe_requested = args.recall_probe and any(
                message.get("role") == "user" and isinstance(message.get("content"), str) and "RECALL_PROBE:" in message["content"]
                for message in messages
            )
            recall_args = [
                json.loads(call.get("function", {}).get("arguments") or "{}")
                for message in messages if message.get("role") == "assistant"
                for call in message.get("tool_calls") or []
                if call.get("function", {}).get("name") == "recall"
            ]
            probe_query_called = any(isinstance(value, dict) and "query" in value for value in recall_args)
            probe_range_called = any(isinstance(value, dict) and "range" in value for value in recall_args)
            if body.get("max_tokens") == 40:
                chunks = [{"choices": [{"index": 0, "delta": {"content": "Fixture title"}, "finish_reason": None}]}]
                finish_reason = "stop"
            elif body.get("max_tokens") == 256:
                rewrite = "Alpha Beta SQLite API compatibility"
                if args.recall_probe:
                    rewrite = args.recall_query
                chunks = [{"choices": [{"index": 0, "delta": {"content": rewrite}, "finish_reason": None}]}]
                finish_reason = "stop"
            elif body.get("tools") and probe_requested and probe_range_called:
                chunks = [{"choices": [{"index": 0, "delta": {"content": "Recall probe complete"}, "finish_reason": None}]}]
                finish_reason = "stop"
            elif body.get("tools") and probe_requested and probe_query_called:
                arguments = json.dumps({"range": [1, 40], "page": 1})
                call = {"index": 0, "id": "call-recall-range", "type": "function", "function": {"name": "recall", "arguments": arguments}}
                chunks = [{"choices": [{"index": 0, "delta": {"tool_calls": [call]}, "finish_reason": None}]}]
                finish_reason = "tool_calls"
            elif body.get("tools") and messages and messages[-1].get("role") == "tool":
                chunks = [{"choices": [{"index": 0, "delta": {"content": "Fixture complete"}, "finish_reason": None}]}]
                finish_reason = "stop"
            elif body.get("tools") and probe_requested:
                arguments = json.dumps({"query": args.recall_query, "max_results": 8})
                call = {"index": 0, "id": "call-recall-probe", "type": "function", "function": {"name": "recall", "arguments": arguments}}
                chunks = [{"choices": [{"index": 0, "delta": {"tool_calls": [call]}, "finish_reason": None}]}]
                finish_reason = "tool_calls"
            elif body.get("tools"):
                arguments = json.dumps({"file_path": "AGENTS.md"})
                call = {"index": 0, "id": "call-view-fixture", "type": "function", "function": {"name": "view", "arguments": arguments}}
                chunks = [{"choices": [{"index": 0, "delta": {"tool_calls": [call]}, "finish_reason": None}]}]
                finish_reason = "tool_calls"
            else:
                chunks = [{"choices": [{"index": 0, "delta": {"content": "Fixture complete"}, "finish_reason": None}]}]
                finish_reason = "stop"
            finish = {"choices": [{"index": 0, "delta": {}, "finish_reason": finish_reason}], "usage": {"prompt_tokens": 100, "completion_tokens": 5}}
            raw = "".join("data: " + json.dumps(chunk) + "\n\n" for chunk in chunks)
            raw += "data: " + json.dumps(finish) + "\n\ndata: [DONE]\n\n"
            encoded = raw.encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(encoded)))
            self.end_headers()
            self.wfile.write(encoded)

    llm = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=llm.serve_forever, daemon=True).start()
    model = {"id": "fake-model", "name": "Fake Model", "ctx_size": 128000, "supports_images": False, "can_reason": False, "options": {}}
    if args.source_context_window:
        model["context_window"] = 128000
    config = {
        "model": {"provider": "fake", "model": "fake-model"},
        "providers": {
            "fake": {
                "id": "fake", "name": "Fake", "type": "openai-compat",
                "base_url": f"http://127.0.0.1:{llm.server_port}/v1", "api_key": "test",
                "discover_models": False,
                "models": [model],
            }
        },
        "options": {
            "global_context_paths": [str(user_rules)],
            "skills_paths": [str(ws / ".agents/skills")],
            "project_tree_depth": 3,
            "project_memory_sync": True,
        },
    }
    (global_dir / "admAgent.json").write_text(json.dumps(config), encoding="utf-8")
    sock = socket.socket()
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]
    sock.close()
    env = os.environ.copy()
    env.update({"LOCALAPPDATA": str(root), "HOME": str(home), "USERPROFILE": str(home), "ADMAGENT_GLOBAL_DATA": str(global_dir), "ADMAGENT_DISABLE_METRICS": "1", "TMP": str(root), "TEMP": str(root)})
    stdout_file = (root / "stdout.log").open("wb")
    stderr_file = (root / "stderr.log").open("wb")
    proc = subprocess.Popen([str(args.exe.resolve()), "server", "--host", f"tcp://127.0.0.1:{port}", "--cwd", str(ws), "--data-dir", str(global_dir)], env=env, stdout=stdout_file, stderr=stderr_file)
    base = f"http://127.0.0.1:{port}"

    def request(method, path, body=None):
        req = urllib.request.Request(base + path, data=None if body is None else json.dumps(body).encode(), method=method, headers={"Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=30) as resp:
                return resp.status, resp.read().decode()
        except urllib.error.HTTPError as resp:
            return resp.code, resp.read().decode()

    summary = {"exe_sha256": hashlib.sha256(args.exe.read_bytes()).hexdigest()}
    try:
        for _ in range(100):
            try:
                if request("GET", "/v1/health")[0] == 200:
                    break
            except (OSError, ValueError):
                pass
            time.sleep(.1)
        status, body = request("POST", "/v1/workspaces", {"path": str(ws), "client_id": "11111111-1111-1111-1111-111111111111", "yolo": True})
        if status != 200:
            raise RuntimeError(body)
        prefix = "/v1/workspaces/" + json.loads(body)["id"]
        request("POST", prefix + "/agent/init", {})
        status, body = request("POST", prefix + "/sessions", {})
        sid = json.loads(body)["id"]
        for number in range(args.turns):
            if args.recall_probe:
                prompt = recall_records[number % len(recall_records)]
            else:
                prompt = f"本项目必须保持 API 向后兼容，决定采用 SQLite。检查 Alpha 第 {number} 轮。"
            status, body = request("POST", prefix + "/agent", {"session_id": sid, "prompt": prompt})
            if status != 202:
                raise RuntimeError(body)
            for _ in range(200):
                time.sleep(.05)
                _, body = request("GET", prefix + "/agent/sessions/" + sid)
                if not json.loads(body).get("is_busy"):
                    break
        status, body = request("POST", prefix + "/agent/sessions/" + sid + "/summarize", {})
        summary["summarize"] = {"status": status, "body": body}
        if args.recall_probe:
            probe_prompt = f"RECALL_PROBE: 查找历史归档：{args.recall_query}"
            probe_status, probe_body = request("POST", prefix + "/agent", {"session_id": sid, "prompt": probe_prompt})
            if probe_status != 202:
                raise RuntimeError(probe_body)
            for _ in range(200):
                time.sleep(.05)
                _, probe_body = request("GET", prefix + "/agent/sessions/" + sid)
                if not json.loads(probe_body).get("is_busy"):
                    break
            summary["recall_probe"] = {"prompt": probe_prompt, "status": probe_status}
        summary["project_memory"] = json.loads((workspace_data / "project_memory.json").read_text(encoding="utf-8"))
        status, body = request("GET", prefix + "/sessions/" + sid + "/messages")
        summary["messages"] = json.loads(body)
        with lock:
            (root / "requests.json").write_text(json.dumps(records, ensure_ascii=False, indent=2), encoding="utf-8")
        (root / "summary.json").write_text(json.dumps(summary, ensure_ascii=False, indent=2), encoding="utf-8")
        main_request = next(record for record in records if record.get("tools"))
        (root / "system.txt").write_text(next(message["content"] for message in main_request["messages"] if message["role"] == "system"), encoding="utf-8")
        print(json.dumps({"out": str(root), "requests": len(records), "memory": summary["project_memory"], "summarize": summary["summarize"]}, ensure_ascii=False, indent=2))
    finally:
        proc.terminate()
        try:
            proc.wait(5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
        stdout_file.close()
        stderr_file.close()
        llm.shutdown()
        llm.server_close()


if __name__ == "__main__":
    main()
