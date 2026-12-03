#!/usr/bin/env node
// 假 LLM：把收到的每个请求记成 JSONL，并返回 OpenAI 兼容的回复（流式 SSE 或非流式 JSON）。
// 用途：对原版 admAgent.exe 做运行时契约取证（system 提示词、content 数组形状、<system_info> 注入、标题生成请求）。
// 配套编排：scripts/parity/capture-runtime-contract.ps1。
//
// 环境变量：
//   FAKE_LLM_PORT   监听端口（默认 0 = 随机端口，实际端口以 stdout 的 {"port":N} 一行给出）
//   FAKE_LLM_LOG    请求日志 JSONL 路径（必填，追加写）
//   FAKE_LLM_REPLY  回复文本（默认 "ok"）
"use strict";

// 仓库 package.json 声明了 "type": "module"，这里的 .js 按 ES 模块加载，须用 import。
import http from "node:http";
import fs from "node:fs";

const port = Number(process.env.FAKE_LLM_PORT || 0);
const log = process.env.FAKE_LLM_LOG;
const reply = process.env.FAKE_LLM_REPLY || "ok";
// 可选：第一条非标题请求返回一次 tool_calls（取证工具行为用，例如 bash 的 auto_background_after）。
// 值为 JSON：{"name":"bash","arguments":{"command":"sleep 30","auto_background_after":1}}
const toolCallSpec = process.env.FAKE_LLM_TOOLCALL ? JSON.parse(process.env.FAKE_LLM_TOOLCALL) : null;
let toolCallSent = false;
if (!log) {
  console.error("FAKE_LLM_LOG is required");
  process.exit(2);
}
const out = fs.createWriteStream(log, { flags: "a" });
let seq = 0;

function chunk(model, delta, finish, usage) {
  const c = {
    id: "chatcmpl-fake",
    object: "chat.completion.chunk",
    created: 1700000000,
    model: model,
    choices: [{ index: 0, delta: delta, finish_reason: finish || null }],
  };
  if (usage) c.usage = usage;
  return c;
}

const server = http.createServer((req, res) => {
  const chunks = [];
  req.on("data", (c) => chunks.push(c));
  req.on("end", () => {
    const body = Buffer.concat(chunks).toString("utf8");
    let parsed = null;
    try {
      parsed = JSON.parse(body);
    } catch (_) {
      parsed = null;
    }
    seq += 1;
    const record = {
      seq: seq,
      ts: Date.now(),
      method: req.method,
      path: req.url,
      headers: req.headers,
      body: parsed,
    };
    if (!parsed && body) record.raw = body;
    out.write(JSON.stringify(record) + "\n");

    const usage = { prompt_tokens: 100, completion_tokens: 5, total_tokens: 105 };
    const model = (parsed && parsed.model) || "fake";
    if (!/\/chat\/completions$/.test(req.url || "")) {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end("{}");
      return;
    }
    // 只有带 tools 的请求（主请求）才回 tool_calls：每轮还有标题请求与不带 tools 的归档检索改写请求，
    // 它们都不应消耗这条取证响应。
    if (toolCallSpec && !toolCallSent && parsed && Array.isArray(parsed.tools) && parsed.tools.length > 0) {
      toolCallSent = true;
      const args = typeof toolCallSpec.arguments === "string" ? toolCallSpec.arguments : JSON.stringify(toolCallSpec.arguments);
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      res.write("data: " + JSON.stringify(chunk(model, { role: "assistant" })) + "\n\n");
      res.write("data: " + JSON.stringify({
        id: "chatcmpl-fake", object: "chat.completion.chunk", created: 1700000000, model: model,
        choices: [{ index: 0, delta: { tool_calls: [{ index: 0, id: "call-fake-1", type: "function", function: { name: toolCallSpec.name, arguments: args } }] }, finish_reason: null }],
      }) + "\n\n");
      res.write("data: " + JSON.stringify(chunk(model, {}, "tool_calls", usage)) + "\n\n");
      res.write("data: [DONE]\n\n");
      res.end();
      return;
    }
    if (parsed && parsed.stream) {
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      res.write("data: " + JSON.stringify(chunk(model, { role: "assistant", content: reply })) + "\n\n");
      res.write("data: " + JSON.stringify(chunk(model, {}, "stop", usage)) + "\n\n");
      res.write("data: [DONE]\n\n");
      res.end();
      return;
    }
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({
      id: "chatcmpl-fake",
      object: "chat.completion",
      created: 1700000000,
      model: model,
      choices: [{ index: 0, message: { role: "assistant", content: reply }, finish_reason: "stop" }],
      usage: usage,
    }));
  });
});

server.listen(port, "127.0.0.1", () => {
  console.log(JSON.stringify({ port: server.address().port }));
});
