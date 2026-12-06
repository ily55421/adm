import { readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { pathToFileURL } from "node:url";

const percentile = (values, p) => {
  if (values.length === 0) return null;
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.max(0, Math.min(sorted.length - 1, Math.ceil(sorted.length * p) - 1))];
};

const increment = (map, key) => {
  const name = key && key !== "unknown" ? String(key) : "unknown";
  map.set(name, (map.get(name) || 0) + 1);
};

const numeric = (value) => {
  const parsed = Number(value);
  return Number.isFinite(parsed) && parsed >= 0 ? parsed : null;
};

const distribution = (values) => ({
  count: values.length,
  p50: percentile(values, 0.5),
  p95: percentile(values, 0.95),
  p99: percentile(values, 0.99),
  max: values.length ? Math.max(...values) : null,
});

const emptyGroup = () => ({
  streams: 0,
  outcomes: new Map(),
  terminals: new Map(),
  errors: new Map(),
  ttft: [],
  firstEvent: [],
  preRequest: [],
  firstReasoning: [],
  firstTool: [],
  firstText: [],
  gapMax: [],
  gapP95: [],
});

const addStream = (group, record) => {
  group.streams++;
  increment(group.outcomes, record.stream_outcome);
  increment(group.terminals, record.terminal_signal);
  increment(group.errors, record.error_kind || "none");
  for (const [key, target] of [
    ["ttft_ms", group.ttft],
    ["first_event_ms", group.firstEvent],
    ["pre_request_ms", group.preRequest],
    ["first_reasoning_ms", group.firstReasoning],
    ["first_tool_ms", group.firstTool],
    ["first_text_ms", group.firstText],
    ["event_gap_max_ms", group.gapMax],
    ["event_gap_p95_ms", group.gapP95],
  ]) {
    const value = numeric(record[key]);
    if (value !== null) target.push(value);
  }
};

const finishGroup = (group) => ({
  streams: group.streams,
  outcomes: Object.fromEntries([...group.outcomes].sort()),
  terminals: Object.fromEntries([...group.terminals].sort()),
  errors: Object.fromEntries([...group.errors].sort()),
  ttft_ms: distribution(group.ttft),
  first_event_ms: distribution(group.firstEvent),
  pre_request_ms: distribution(group.preRequest),
  first_reasoning_ms: distribution(group.firstReasoning),
  first_tool_ms: distribution(group.firstTool),
  first_text_ms: distribution(group.firstText),
  event_gap_max_ms: distribution(group.gapMax),
  event_gap_p95_ms: distribution(group.gapP95),
});

export function analyzeRecords(records) {
  const overall = emptyGroup();
  const providers = new Map();
  const models = new Map();
  const activeRuns = [];
  const queueDepths = [];
  const admissionWaits = [];
  let ignored = 0;

  for (const record of records) {
    if (!record || typeof record !== "object") {
      ignored++;
      continue;
    }
    if (record.evt === "llm.stream.finish") {
      addStream(overall, record);
      const providerKey = record.provider || "unknown";
      const provider = providers.get(providerKey) || emptyGroup();
      addStream(provider, record);
      providers.set(providerKey, provider);
      const modelKey = record.model || "unknown";
      const model = models.get(modelKey) || emptyGroup();
      addStream(model, record);
      models.set(modelKey, model);
    } else if (record.evt === "agent.turn.start") {
      const value = numeric(record.active_runs);
      if (value !== null) activeRuns.push(value);
    } else if (record.evt === "agent.prompt.queued") {
      const value = numeric(record.queue_depth);
      if (value !== null) queueDepths.push(value);
    } else if (record.evt === "llm.admission.wait") {
      const value = numeric(record.wait_ms);
      if (value !== null) admissionWaits.push(value);
    } else {
      ignored++;
    }
  }

  return {
    overall: finishGroup(overall),
    by_provider: Object.fromEntries([...providers].sort().map(([key, value]) => [key, finishGroup(value)])),
    by_model: Object.fromEntries([...models].sort().map(([key, value]) => [key, finishGroup(value)])),
    active_runs: distribution(activeRuns),
    queue_depth: distribution(queueDepths),
    admission_wait_ms: distribution(admissionWaits),
    ignored_records: ignored,
  };
}

export async function readLogRecords(logDir) {
  const names = (await readdir(logDir))
    .filter((name) => name === "adm-server.jsonl" || /^adm-server\.jsonl\.\d+$/.test(name))
    .sort();
  const records = [];
  for (const name of names) {
    const text = await readFile(path.join(logDir, name), "utf8");
    for (const line of text.split(/\r?\n/)) {
      if (!line.trim()) continue;
      try {
        records.push(JSON.parse(line));
      } catch {
        records.push(null);
      }
    }
  }
  return records;
}

async function main() {
  const args = process.argv.slice(2);
  if (args.length !== 1) {
    console.error("usage: node scripts/analyze-llm-stream-metrics.mjs <server-log-dir>");
    process.exitCode = 2;
    return;
  }
  const result = analyzeRecords(await readLogRecords(args[0]));
  console.log(JSON.stringify(result, null, 2));
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  await main();
}
