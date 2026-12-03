// 前端统一日志封装：Rust 端只记录 [CATEGORY][level] 元信息，不写入 message 正文。
// debug_logging 关闭时保留 warn/error；日志格式与落盘由 Rust JSONL logger 负责。
//
// 不依赖 store.js：直接用 window.__adm_invoke 避免循环依赖
// （store.js imports log, log 不能同时 import store）

var _invoke = window.__adm_invoke;

var LEVELS = { debug: 0, info: 1, warn: 2, error: 3 };
// 初始保持静默，等 Agent 设置加载后再应用 DEBUG / WARN 阈值。
var currentLevel = 99;

export function setLogEnabled(enabled) {
  currentLevel = enabled ? LEVELS.debug : LEVELS.warn;
}

function write(level, category, msg) {
  var line = "[" + category + "][" + level + "]";
  console.log("[agent][" + category + "] " + msg);
  if (_invoke && LEVELS[level] >= currentLevel) _invoke("agent_debug_log", { line: line }).catch(function() {});
}


export const log = {
  debug: function(cat, msg) { write("debug", cat, msg); },
  info:  function(cat, msg) { write("info", cat, msg); },
  warn:  function(cat, msg) { write("warn", cat, msg); },
  error: function(cat, msg) { write("error", cat, msg); },
};
