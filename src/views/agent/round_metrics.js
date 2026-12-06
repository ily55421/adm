// 单轮消息统计：模型实测指标与旧消息文本估算分开，均只统计本轮消息。

/** @param {unknown} value @returns {number} 毫秒时间戳，缺失或无效时为 0 */
export function messageTimeMs(value) {
  if (value == null || value === "") return 0;
  var numeric = typeof value === "number" ? value
    : typeof value === "string" && /^\d+(?:\.\d+)?$/.test(value) ? Number(value) : NaN;
  var timestamp = Number.isFinite(numeric) ? (numeric < 1e12 ? numeric * 1000 : numeric)
    : typeof value === "string" ? Date.parse(value) : NaN;
  return Number.isFinite(timestamp) && timestamp > 0 && timestamp <= 8640000000000000 ? timestamp : 0;
}

/** @param {number} timestamp @returns {string} */
export function formatRoundTime(timestamp) {
  if (!timestamp) return "—";
  return new Date(timestamp).toLocaleString("zh-CN", {
    month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false,
  });
}

/** @param {number|null} milliseconds @returns {string} */
export function formatRoundDuration(milliseconds) {
  if (milliseconds == null || !Number.isFinite(milliseconds) || milliseconds < 0) return "—";
  var seconds = Math.floor(milliseconds / 1000);
  if (seconds < 60) return seconds + "秒";
  var minutes = Math.floor(seconds / 60);
  if (minutes < 60) return minutes + "分" + String(seconds % 60).padStart(2, "0") + "秒";
  return Math.floor(minutes / 60) + "时" + String(minutes % 60).padStart(2, "0") + "分" + String(seconds % 60).padStart(2, "0") + "秒";
}

/** @param {number|null} milliseconds @returns {string} */
export function formatRoundTTFT(milliseconds) {
  if (milliseconds == null || !Number.isFinite(milliseconds) || milliseconds < 0) return "—";
  return milliseconds < 1000 ? Math.round(milliseconds) + "ms" : (milliseconds / 1000).toFixed(1) + "s";
}

// 不把 null、空字符串或非法数字转换为 0，真实 0 则保持可见。
function measuredNumber(value) {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : null;
}
function measuredTokens(value) {
  return Number.isSafeInteger(value) && value >= 0 ? value : null;
}

// SSE 每次用新消息对象替换旧对象；WeakMap 使历史长文本只扫描一次，并随消息回收。
var messageMetricsCache = new WeakMap();

/** @param {unknown} value @returns {number} */
function estimateTextTokens(value) {
  if (typeof value !== "string" || !value) return 0;
  var cjk = (value.match(/[\u3400-\u9fff\uf900-\ufaff]/g) || []).length;
  return Math.ceil(cjk + (value.length - cjk) / 4);
}

/** @param {any} message */
function messageMetrics(message) {
  var cached = messageMetricsCache.get(message);
  if (cached) return cached;
  var tokens = 0;
  var tools = 0;
  var updatedAt = Math.max(messageTimeMs(message.updated_at), messageTimeMs(message.created_at));
  var parts = Array.isArray(message.parts) ? message.parts : [];
  var recorded = null;
  if (!parts.length) tokens = estimateTextTokens(message.content);
  parts.forEach(function(part) {
    if (!part) return;
    var data = part.data || {};
    if (data.model_metrics && typeof data.model_metrics === "object") recorded = data.model_metrics;
    switch (part.type) {
      case "text": tokens += estimateTextTokens(data.text); break;
      case "reasoning": tokens += estimateTextTokens(data.thinking); break;
      case "tool_call": tools++; tokens += estimateTextTokens(data.input); break;
      case "tool_result": tokens += estimateTextTokens(data.content); break;
      case "shell_command": tokens += estimateTextTokens(data.command) + estimateTextTokens(data.output); break;
    }
  });
  var measured = recorded && message.role === "assistant" ? {
    ttftMs: measuredNumber(recorded.ttft_ms),
    preRequestMs: measuredNumber(recorded.pre_request_ms),
    firstReasoningMs: measuredNumber(recorded.first_reasoning_ms),
    firstToolMs: measuredNumber(recorded.first_tool_ms),
    firstTextMs: measuredNumber(recorded.first_text_ms),
    generationMs: measuredNumber(recorded.generation_ms),
    promptTokens: measuredTokens(recorded.prompt_tokens),
    completionTokens: measuredTokens(recorded.completion_tokens),
    cachedPromptTokens: measuredTokens(recorded.cached_prompt_tokens),
  } : null;
  var result = { tokens: tokens, tools: tools, updatedAt: updatedAt, requests: message.role === "assistant" ? 1 : 0, measured: measured };
  messageMetricsCache.set(message, result);
  return result;
}

/**
 * 历史结束时间取最后一条保存消息的更新时间；缺少回复不虚构结束时间。
 * 实际 Token 为各次主模型请求的输入+输出；速度为总输出/总生成耗时；缓存率为缓存输入/总输入。
 * @param {any[]} items @param {boolean} running @param {number} [now]
 */
export function collectRoundMetrics(items, running, now = Date.now()) {
  var user = items.find(function(message) { return message && message.role === "user"; });
  var startedAt = user ? messageTimeMs(user.created_at) : 0;
  var endedAt = 0, tokens = 0, tools = 0, requests = 0;
  var promptTokens = 0, completionTokens = 0, cachedPromptTokens = 0;
  var usageRequests = 0, speedRequests = 0, cacheRequests = 0, generationMs = 0;
  var ttftMs = null;
  var preRequestMs = null, firstReasoningMs = null, firstToolMs = null, firstTextMs = null;
  var hasReply = false;
  items.forEach(function(message) {
    if (!message || typeof message !== "object" || message._temp || message._error || message.role === "error") return;
    var metrics = messageMetrics(message);
    tokens += metrics.tokens;
    tools += metrics.tools;
    if (metrics.requests) {
      var measured = metrics.measured;
      if (requests === 0 && measured) {
        ttftMs = measured.ttftMs;
        preRequestMs = measured.preRequestMs;
        firstReasoningMs = measured.firstReasoningMs;
        firstToolMs = measured.firstToolMs;
        firstTextMs = measured.firstTextMs;
      }
      requests++;
      if (measured && measured.promptTokens !== null && measured.completionTokens !== null) {
        usageRequests++;
        promptTokens += measured.promptTokens;
        completionTokens += measured.completionTokens;
        if (measured.generationMs !== null && measured.generationMs > 0) {
          speedRequests++;
          generationMs += measured.generationMs;
        }
        if (measured.cachedPromptTokens !== null && measured.cachedPromptTokens <= measured.promptTokens) {
          cacheRequests++;
          cachedPromptTokens += measured.cachedPromptTokens;
        }
      }
    }
    if (message.role !== "user" && metrics.updatedAt) {
      hasReply = true;
      endedAt = Math.max(endedAt, metrics.updatedAt);
    }
  });
  if (!hasReply || (startedAt && endedAt < startedAt)) endedAt = 0;
  return {
    startedAt: startedAt, endedAt: running ? 0 : endedAt, tokens: tokens, tools: tools, requests: requests,
    durationMs: startedAt && (running || endedAt) ? Math.max(0, (running ? now : endedAt) - startedAt) : null,
    ttftMs: ttftMs,
    preRequestMs: preRequestMs,
    firstReasoningMs: firstReasoningMs,
    firstToolMs: firstToolMs,
    firstTextMs: firstTextMs,
    actualTokens: usageRequests > 0 ? promptTokens + completionTokens : null,
    usageComplete: requests > 0 && usageRequests === requests,
    usageRequests: usageRequests, promptTokens: promptTokens, completionTokens: completionTokens,
    cachedPromptTokens: cachedPromptTokens,
    tokensPerSecond: requests > 0 && speedRequests === requests && generationMs > 0 ? completionTokens * 1000 / generationMs : null,
    cacheHitRate: requests > 0 && cacheRequests === requests && promptTokens > 0 ? cachedPromptTokens / promptTokens : null,
  };
}
