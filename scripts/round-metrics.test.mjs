import test from "node:test";
import assert from "node:assert/strict";
import { collectRoundMetrics, formatRoundTTFT } from "../src/views/agent/round_metrics.js";

const user = { id: "u", role: "user", created_at: 1700000000, parts: [{ type: "text", data: { text: "任务" } }] };
function assistant(id, metrics, extra = {}) {
  return { id, role: "assistant", created_at: 1700000001, updated_at: 1700000003,
    parts: [{ type: "text", data: { text: "答复" } }, { type: "finish", data: { reason: "stop", ...(metrics ? { model_metrics: metrics } : {}) } }], ...extra };
}
const measured = { ttft_ms: 1300, pre_request_ms: 40, first_reasoning_ms: 1300, first_tool_ms: -1, first_text_ms: 1800, generation_ms: 1000, prompt_tokens: 1000, completion_tokens: 186, cached_prompt_tokens: 950 };

test("实际用量、TTFT、速度与缓存率从保存的消息读取", () => {
  const result = collectRoundMetrics([user, assistant("a", measured)], false);
  assert.equal(result.ttftMs, 1300);
  assert.equal(result.preRequestMs, 40);
  assert.equal(result.firstReasoningMs, 1300);
  assert.equal(result.firstToolMs, null);
  assert.equal(result.firstTextMs, 1800);
  assert.equal(result.actualTokens, 1186);
  assert.equal(result.usageComplete, true);
  assert.equal(result.tokensPerSecond, 186);
  assert.equal(result.cacheHitRate, 0.95);
  assert.equal(formatRoundTTFT(result.ttftMs), "1.3s");
});

test("跨请求按总量加权，不能平均速度或缓存百分比", () => {
  const result = collectRoundMetrics([user, assistant("a", measured), assistant("b", { ...measured, ttft_ms: 9000, generation_ms: 3000, prompt_tokens: 9000, completion_tokens: 14, cached_prompt_tokens: 0 })], false);
  assert.equal(result.ttftMs, 1300);
  assert.equal(result.actualTokens, 10200);
  assert.equal(result.tokensPerSecond, 50);
  assert.equal(result.cacheHitRate, 0.095);
});

test("旧记录不伪造实测值，文本估算继续可用", () => {
  const result = collectRoundMetrics([user, assistant("old")], false);
  assert.equal(result.actualTokens, null);
  assert.equal(result.ttftMs, null);
  assert.equal(result.tokensPerSecond, null);
  assert.equal(result.cacheHitRate, null);
  assert.ok(result.tokens > 0);
});

test("真实零、未返回缓存和零输入分开处理", () => {
  const zero = collectRoundMetrics([user, assistant("zero", { ttft_ms: 0, generation_ms: 1000, prompt_tokens: 100, completion_tokens: 0, cached_prompt_tokens: 0 })], false);
  assert.equal(zero.ttftMs, 0);
  assert.equal(formatRoundTTFT(zero.ttftMs), "0ms");
  assert.equal(zero.tokensPerSecond, 0);
  assert.equal(zero.cacheHitRate, 0);
  const missing = collectRoundMetrics([user, assistant("unknown-cache", { ...measured, cached_prompt_tokens: undefined })], false);
  assert.equal(missing.cacheHitRate, null);
  const empty = collectRoundMetrics([user, assistant("zero-input", { ...measured, prompt_tokens: 0, completion_tokens: 0, cached_prompt_tokens: 0 })], false);
  assert.equal(empty.actualTokens, 0);
  assert.equal(empty.cacheHitRate, null);
});

test("有未返回用量的调用时不冒充完整总量和速度", () => {
  const result = collectRoundMetrics([user, assistant("known", measured), assistant("unknown")], true);
  assert.equal(result.actualTokens, 1186);
  assert.equal(result.usageRequests, 1);
  assert.equal(result.usageComplete, false);
  assert.equal(result.tokensPerSecond, null);
  assert.equal(result.cacheHitRate, null);
});

test("流式首段携带TTFT且不需要finish，最终重载后仍保持相同统计", () => {
  const live = assistant("live", null, { parts: [{ type: "reasoning", data: { thinking: "思考", model_metrics: { ttft_ms: 47 } } }] });
  const active = collectRoundMetrics([user, live], true);
  assert.equal(active.ttftMs, 47);
  assert.equal(active.actualTokens, null);
  const history = [user, assistant("final", measured)];
  assert.deepEqual(collectRoundMetrics(JSON.parse(JSON.stringify(history)), false), collectRoundMetrics(history, false));
});

test("错误、本地临时消息和异常指标不污染单轮统计", () => {
  const invalid = assistant("bad", { ttft_ms: null, generation_ms: -1, prompt_tokens: "100", completion_tokens: 20, cached_prompt_tokens: 999 });
  const result = collectRoundMetrics([user, invalid, assistant("local", measured, { _temp: true }), { role: "error", content: "错误" }], false);
  assert.equal(result.requests, 1);
  assert.equal(result.actualTokens, null);
  assert.equal(result.ttftMs, null);
  assert.equal(result.cacheHitRate, null);
});
