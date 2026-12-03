#!/usr/bin/env python3
"""从 0.4.9 隔离实例的 fake LLM 抓包生成工具目录与系统提示词模板。"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
from pathlib import Path


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("capture", type=Path, help="fake-llm-*.jsonl 抓包文件")
    parser.add_argument("--server-root", type=Path, default=Path(__file__).resolve().parents[2] / "server")
    args = parser.parse_args()

    records = [json.loads(line) for line in args.capture.read_text(encoding="utf-8").splitlines() if line.strip()]
    request = next(
        record["body"]
        for record in records
        if isinstance(record.get("body"), dict)
        and isinstance(record["body"].get("tools"), list)
        and record["body"]["tools"]
    )
    tools = request["tools"]
    if len(tools) != 26:
        raise SystemExit(f"expected 26 tools, got {len(tools)}")

    catalogue = []
    for tool in tools:
        function = tool["function"]
        description = function["description"].replace(
            "Assisted-by: admAgent:fake-model", "Assisted-by: admAgent:{{model}}"
        )
        catalogue.append(
            {
                "name": function["name"],
                "description": description,
                "parameters": function["parameters"],
            }
        )

    prompt = request["messages"][0]["content"]
    prompt = re.sub(r"(?m)^Working directory: .*$", "Working directory: {{WORKDIR}}", prompt)
    prompt = re.sub(r"(?m)^Is directory a git repo: .*$", "Is directory a git repo: {{GIT_REPO}}", prompt)
    prompt = re.sub(r"(?m)^Today's date: .*$", "Today's date: {{TODAY}}", prompt)
    prompt = re.sub(r"(?ms)^<project_structure>.*?^</project_structure>", "<project_structure>\n{{PROJECT_STRUCTURE}}\n</project_structure>", prompt)
    prompt = re.sub(r"(?ms)^<available_skills>.*?^</available_skills>", "<available_skills>\n{{AVAILABLE_SKILLS}}\n</available_skills>", prompt)

    server_root = args.server_root.resolve()
    catalogue_path = server_root / "toolcatalogue.json"
    prompt_path = server_root / "systemprompt.txt"
    catalogue_path.write_text(json.dumps({"tools": catalogue}, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    prompt_path.write_text(prompt, encoding="utf-8")

    for path in (catalogue_path, prompt_path):
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
        print(f"{path}: sha256={digest}")


if __name__ == "__main__":
    main()
