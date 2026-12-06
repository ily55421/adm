import test from "node:test";
import assert from "node:assert/strict";
import { analyzeRecords } from "./analyze-llm-stream-metrics.mjs";

test("stream metrics aggregate bounded fields without identifiers", () => {
  const records = [
    {
      evt: "llm.stream.finish",
      session_id: "secret-session",
      run_id: "secret-run",
      message_id: "secret-message",
      model: "model-a",
      provider: "provider-a",
      ttft_ms: 100,
      first_event_ms: 80,
      pre_request_ms: 9000,
      first_reasoning_ms: 100,
      first_tool_ms: -1,
      first_text_ms: 300,
      event_gap_max_ms: 1000,
      event_gap_p95_ms: 900,
      terminal_signal: "done",
      stream_outcome: "complete",
      error_kind: "",
    },
    {
      evt: "llm.stream.finish",
      model: "model-a",
      provider: "provider-a",
      ttft_ms: 300,
      first_event_ms: 250,
      event_gap_max_ms: 2000,
      event_gap_p95_ms: 1800,
      terminal_signal: "eof_only",
      stream_outcome: "truncated",
      error_kind: "",
    },
    { evt: "agent.turn.start", active_runs: 2 },
    { evt: "agent.turn.start", active_runs: 4 },
    { evt: "agent.prompt.queued", queue_depth: 3 },
    { evt: "llm.admission.wait", wait_ms: 1200 },
    { evt: "unrelated", payload: "sensitive-payload" },
  ];

  const result = analyzeRecords(records);
  assert.equal(result.overall.streams, 2);
  assert.equal(result.overall.outcomes.complete, 1);
  assert.equal(result.overall.outcomes.truncated, 1);
  assert.equal(result.overall.ttft_ms.p50, 100);
  assert.equal(result.overall.ttft_ms.p95, 300);
  assert.equal(result.overall.ttft_ms.max, 300);
  assert.equal(result.overall.first_event_ms.p99, 250);
  assert.equal(result.overall.pre_request_ms.max, 9000);
  assert.equal(result.overall.first_reasoning_ms.max, 100);
  assert.equal(result.overall.first_tool_ms.count, 0);
  assert.equal(result.overall.first_text_ms.max, 300);
  assert.equal(result.by_provider["provider-a"].streams, 2);
  assert.equal(result.by_model["model-a"].streams, 2);
  assert.equal(result.active_runs.max, 4);
  assert.equal(result.queue_depth.max, 3);
  assert.equal(result.admission_wait_ms.max, 1200);
  assert.equal(result.ignored_records, 1);

  const encoded = JSON.stringify(result);
  assert.equal(encoded.includes("secret-session"), false);
  assert.equal(encoded.includes("secret-run"), false);
  assert.equal(encoded.includes("secret-message"), false);
  assert.equal(encoded.includes("sensitive-payload"), false);
});

test("missing and invalid measurements stay unknown", () => {
  const result = analyzeRecords([
    { evt: "llm.stream.finish", ttft_ms: -1, first_event_ms: "bad", event_gap_max_ms: null },
  ]);
  assert.equal(result.overall.streams, 1);
  assert.equal(result.overall.ttft_ms.count, 0);
  assert.equal(result.overall.ttft_ms.p50, null);
  assert.equal(result.by_provider.unknown.streams, 1);
  assert.equal(result.by_model.unknown.streams, 1);
});
