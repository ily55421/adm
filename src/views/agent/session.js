// 会话管理：列表 / 选择 / 新建 / 消息刷新 / 上下文估算
import { t as _t } from "../../i18n.js";
import { S, invoke, store } from "./store.js";
import { api } from "./api.js";
import { escapeHtml, formatTime } from "./utils.js";
import { renderWorkspaceTree } from "./ws_tree.js";
import { showError, showConfirm, showInfo, reportError, exitManualScrollMode, clearErrorNotices, updateContextUsage, updateStatusBar, updateSendButton, clearSendSafetyTimer } from "./ui.js";
import { getErrorMessage } from "./error.js";
import { renderMessages, renderTodos, roundOutlineEntries, expandRound } from "./render.js";
import { resetPermissionState } from "./permission.js";
import { log } from "./log.js";
import { updateDecisionModeUI, clearDecisionMode, clearDecisionModes } from "./decision_mode.js";

// 会话列表的并发请求按 workspace 隔离；较旧请求不能覆盖后续刷新。
var conversationLoadTokens = new Map();
var conversationLoading = new Set();
var conversationLoadErrors = new Set();
var LAST_SESSION_STORAGE_KEY = "admx_last_session_by_workdir_v1";
var currentSessionSyncQueue = Promise.resolve();
var conversationLoadPromises = new Map();

function normalizedWorkdir(path) {
  var value = String(path || "").replace(/\\/g, "/").replace(/\/+$/, "");
  return /^[a-z]:\//i.test(value) || value.indexOf("//") === 0 ? value.toLowerCase() : value;
}

function workdirForWorkspace(wsId) {
	if (S.workspaceInfo && S.workspaceInfo.id === wsId && S.workspaceInfo.path) return S.workspaceInfo.path;
	if (S.activeWsId === wsId && S.workspaceInfo && S.workspaceInfo.path === "默认") return "__default__";
	var paths = Object.keys(S.wsIdByPath || {});
	for (var i = 0; i < paths.length; i++) if (S.wsIdByPath[paths[i]] === wsId) return paths[i];
	return "ws:" + wsId;
}
function readLastSessions() {
	try { return JSON.parse(localStorage.getItem(LAST_SESSION_STORAGE_KEY) || "{}"); }
	catch (_) { return {}; }
}
function rememberLastSession(wsId, sessionId) {
	var path = workdirForWorkspace(wsId);
	if (!path) return;
	var values = readLastSessions();
	if (sessionId) values[normalizedWorkdir(path)] = sessionId;
	else delete values[normalizedWorkdir(path)];
	try { localStorage.setItem(LAST_SESSION_STORAGE_KEY, JSON.stringify(values)); } catch (_) {}
}
function lastSessionForWorkspace(wsId) {
	var path = workdirForWorkspace(wsId);
	return path ? (readLastSessions()[normalizedWorkdir(path)] || null) : null;
}
function sessionRecency(session) {
	var value = session && (session.updated_at || session.created_at);
	var numeric = typeof value === "number" ? value : (typeof value === "string" && /^\d+$/.test(value) ? Number(value) : NaN);
	if (Number.isFinite(numeric)) return numeric < 1e12 ? numeric * 1000 : numeric;
	var parsed = typeof value === "string" ? Date.parse(value) : NaN;
	return Number.isFinite(parsed) ? parsed : 0;
}

export function invalidateConversationSelection() { selectConversationSeq++; }
export function cancelConversationLoad(wsId) {
  conversationLoadTokens.set(wsId, (conversationLoadTokens.get(wsId) || 0) + 1);
  conversationLoading.delete(wsId);
  conversationLoadErrors.delete(wsId);
  renderConversationList();
}
export function isConversationListLoading(wsId) { return conversationLoading.has(wsId); }
export function hasConversationListError(wsId) { return conversationLoadErrors.has(wsId); }

// 一键清除是否进行中：期间禁用「清除全部」按钮，防重复点击后对已删会话再次 DELETE
var clearAllInFlight = false;
var selectConversationSeq = 0;
var refreshMessagesPromise = null;
var refreshMessagesAgain = false;

/** 树内「🗑 清除全部」按钮的禁用态（清空中禁点，避免重复提交） */
export function isClearAllInFlight() {
  return clearAllInFlight;
}

// 同步当前会话 ID 给微信 Bridge；排队串行化，避免快速切换的迟到 IPC 覆盖新会话。
var wxFollowSyncQueue = Promise.resolve();
export function syncWxFollowSession() {
	var sessionId = S.currentConvId || "";
	wxFollowSyncQueue = wxFollowSyncQueue.catch(function() {}).then(function() {
		return invoke("set_ilink_current_session", { sessionId: sessionId }).catch(function() {});
	});
}

// ===== 会话管理 =====
export function loadConversations(restoreCurrent, workspaceIdOverride, workspaceReady) {
	var workspaceId = workspaceIdOverride || (S.serverInfo && S.serverInfo.workspace_id);
	if (!workspaceId || !store.workspaces.has(workspaceId)) return Promise.resolve();
	var promise = loadConversationsForWorkspace(restoreCurrent, workspaceId, workspaceReady);
	conversationLoadPromises.set(workspaceId, promise);
	function clearPromise() {
		if (conversationLoadPromises.get(workspaceId) === promise) conversationLoadPromises.delete(workspaceId);
	}
	promise.then(clearPromise, clearPromise);
	return promise;
}

async function loadConversationsForWorkspace(restoreCurrent, workspaceId, workspaceReady) {
	var requestToken = (conversationLoadTokens.get(workspaceId) || 0) + 1;
	conversationLoadTokens.set(workspaceId, requestToken);
	conversationLoading.add(workspaceId);
	conversationLoadErrors.delete(workspaceId);
	renderConversationList();

	var resp = null;
	var lastErr = null;
	for (var attempt = 1; attempt <= 3; attempt++) {
		try {
			resp = await api("GET", "/v1/workspaces/" + workspaceId + "/sessions");
			lastErr = null;
			break;
		} catch (e) {
			lastErr = e;
			console.error("[agent] 加载会话列表失败(第" + attempt + "次):", e);
			if (attempt < 3) await new Promise(function(resolve) { setTimeout(resolve, 500); });
		}
	}
	if (conversationLoadTokens.get(workspaceId) !== requestToken) return;
	if (lastErr !== null) {
		conversationLoadErrors.add(workspaceId);
		conversationLoading.delete(workspaceId);
		renderConversationList();
		if (S.activeWsId === workspaceId) reportError(lastErr, { prefix: _t("加载会话列表失败: ") });
		return;
	}

	var list = Array.isArray(resp) ? resp : (resp && Array.isArray(resp.sessions) ? resp.sessions : null);
	if (!Array.isArray(list)) {
		console.error("[agent] 会话列表响应格式异常:", JSON.stringify(resp).substring(0, 200));
		conversationLoadErrors.add(workspaceId);
		conversationLoading.delete(workspaceId);
		renderConversationList();
		if (S.activeWsId === workspaceId) reportError(new Error("invalid sessions response"), { prefix: _t("加载会话列表失败: ") });
		return;
	}
	store.setConversations(workspaceId, list);
	if (workspaceReady) {
		var workspaceSwitched = await workspaceReady;
		if (conversationLoadTokens.get(workspaceId) !== requestToken) return;
		if (!workspaceSwitched) {
			conversationLoading.delete(workspaceId);
			renderConversationList();
			return;
		}
	}
	conversationLoading.delete(workspaceId);
	conversationLoadErrors.delete(workspaceId);
	renderConversationList();
	if (S.activeWsId !== workspaceId || !S.serverInfo || S.serverInfo.workspace_id !== workspaceId) return;

	var currentId = S.currentConvId;
	var currentExists = currentId && list.some(function(conv) { return conv.id === currentId; });
	var preferredId = currentExists ? currentId : null;
	if (!preferredId) {
		var rememberedId = lastSessionForWorkspace(workspaceId);
		if (rememberedId && list.some(function(conv) { return conv.id === rememberedId; })) preferredId = rememberedId;
	}
	if (!preferredId && list.length > 0) {
		var mostRecent = list[0];
		for (var i = 1; i < list.length; i++) {
			if (sessionRecency(list[i]) > sessionRecency(mostRecent)) mostRecent = list[i];
		}
		preferredId = mostRecent.id;
	}

	if (preferredId) {
		if (preferredId !== currentId || restoreCurrent) await selectConversation(preferredId);
		return;
	}

	if (currentId) {
		store.setCurrentConvId(workspaceId, null);
		store.setCurrentConv(workspaceId, null);
		store.setMessages(workspaceId, []);
		rememberLastSession(workspaceId, null);
		syncWxFollowSession();
		document.getElementById("agent-conv-title").textContent = _t("选择或创建一个会话");
		renderMessages();
		renderTodos([]);
		updateSendButton();
	}
}

export function renderConversationList() {
  // 会话列表已并入左侧「工作区分组树」（ws_tree.js）：本函数保留为兼容入口，
  // 切换工作区/会话增删/SSE 刷新等既有调用点无需改动。
  // 工作区树内部按 workspace 状态池取各目录的会话（激活工作区取 S.conversations 最新值）。
  renderWorkspaceTree();
}

// ===== 一键清除所有对话（当前工作区） =====
// 服务端无批量删除接口，逐个 DELETE（服务端会先取消该会话内正在运行的 run）；
// 删除期间用户可能切换工作区/会话，因此状态池按启动时的 wsId 更新，DOM 仅在
// 仍处于该工作区时更新，避免误清新工作区的界面。
export function clearAllConversations() {
  if (clearAllInFlight || !S.serverInfo || !S.serverInfo.workspace_id) return;
  var wsId = S.serverInfo.workspace_id;
  var ids = (S.conversations || [])
    .map(function(c) { return c.id; })
    .filter(function(id) { return id !== undefined && id !== null && id !== ""; });
  if (ids.length === 0) {
    showInfo(_t("当前没有可清除的对话"));
    return;
  }
  showConfirm(_t("确定清除全部对话？共 ") + ids.length + _t(" 个会话，删除后不可恢复"), function() {
    doClearAllConversations(wsId, ids);
  });
}

async function doClearAllConversations(wsId, ids) {
  log.debug("SESSION", "clearAllConversations ws=" + wsId.slice(0, 8) + " count=" + ids.length);
  clearAllInFlight = true;
  renderConversationList();
  var deleted = {};
  var failed = 0;
  for (var i = 0; i < ids.length; i++) {
    try {
      await api("DELETE", "/v1/workspaces/" + wsId + "/sessions/" + ids[i]);
      deleted[ids[i]] = true;
    } catch (e) {
      failed++;
      console.error("[agent] 清除会话失败:", ids[i], e);
    }
  }
  clearAllInFlight = false;
  clearDecisionModes(wsId, Object.keys(deleted));

  // 本地状态收尾：列表按实际删除结果过滤；被删的当前会话清空消息；被删会话内
  // 的 run 服务端已取消，本地同步解除发送态（否则界面一直显示运行中）
  var wsState = store.workspaces.get(wsId);
  var runCleared = false;
  if (wsState) {
    store.setConversations(wsId, wsState.conversations.filter(function(c) { return !deleted[c.id]; }));
    if (wsState.currentConvId && deleted[wsState.currentConvId]) {
      store.setCurrentConvId(wsId, null);
      updateDecisionModeUI();
      store.setCurrentConv(wsId, null);
      store.setMessages(wsId, []);
    }
    // 被删会话内的 run 服务端已取消，本地按会话注销其登记（其它并行会话不受影响）
    var deletedIds = Object.keys(deleted);
    runCleared = deletedIds.some(function(id) { return store.hasRun(wsId, id) || store.isQueued(wsId, id); });
    if (runCleared) {
      deletedIds.forEach(function(id) { store.cancelRun(wsId, id); });
      // 安全计时器只服务当前激活工作区的运行，清空其它工作区时不得误清
      if (wsId === S.activeWsId && !S.isSending) clearSendSafetyTimer();
    }
  }

  // 仅当仍停留在该工作区时更新界面
  if (S.serverInfo && S.serverInfo.workspace_id === wsId) {
    renderConversationList();
    // 本工作区已无运行在飞才切回就绪（同工作区其它会话可能仍在并行运行）
    if (runCleared && !S.isSending) updateStatusBar("ready", null, S.contextUsage.used);
    if (!S.currentConvId) {
      resetPermissionState();
      syncWxFollowSession();
      clearErrorNotices();
      store.setContextUsage(wsId, 0, S.contextUsage.max, false);
      document.getElementById("agent-conv-title").textContent = _t("选择或创建一个会话");
      renderMessages();
      renderTodos([]);
      updateContextUsage();
      updateSendButton();
    }
  }

  if (failed > 0) {
    showError(_t("部分对话清除失败（") + failed + _t(" 个），请重试"));
    loadConversations();
    return;
  }
  showInfo(_t("已清除全部对话"));
}

// ===== 右侧「对话记录」大纲面板（轮级索引） =====
// 只列「每个对话容器的标题」（一条 user 消息 = 一轮 = 一个 .msg-round 容器），
// 不再逐条列 agent 消息：一轮里动辄几十条工具/思考消息，逐条列会把面板淹掉，
// 而用户要跳转的粒度是「第几轮在聊什么」。点击项 → 定位到该轮容器并闪烁高亮。
//
// 旧实现每次全量重建（innerHTML 清空 + 逐条 innerHTML + 逐条监听），SSE 流式期间
// 每个 delta 都会触发一次，是长会话下的主要渲染开销之一。现改为：
//   1) scheduleMessageOutline 做 rAF 合并，单帧最多渲染一次；
//   2) 按 data-round-key 复用节点，仅就地更新变化的标题 / 时间 / 序号；
//   3) 容器级事件委托，替代逐条 click 监听。

var outlineRenderScheduled = false;
export function scheduleMessageOutline() {
  if (outlineRenderScheduled) return;
  outlineRenderScheduled = true;
  requestAnimationFrame(function() {
    outlineRenderScheduled = false;
    // rAF 回调不在 SSE 处理器 try/catch 内，异常需在此兜底上报（保持与同步渲染一致的错误可见性）
    try {
      renderMessageOutline();
    } catch (e) {
      reportError(e, { prefix: _t("大纲渲染失败: ") });
    }
  });
}

// 事件委托只挂一次（容器在视图生命周期内复用；重新挂载后 DOM 换新会自动重挂）
function ensureOutlineDelegation(container) {
  var cref = /** @type {any} */ (container);
  if (cref._admOutlineDelegated) return;
  cref._admOutlineDelegated = true;
  container.addEventListener("click", function(e) {
    var target = e.target instanceof Element ? e.target : null;
    var item = target ? target.closest(".outline-item") : null;
    if (!item || !container.contains(item)) return;
    setOutlinePanelOpen(false);
    scrollToRound(item.getAttribute("data-round-key") || "", item);
  });
}

export function renderMessageOutline() {
  var container = document.getElementById("agent-outline-list");
  if (!container) return;
  ensureOutlineDelegation(container);

  // 过滤：只取有 user 消息的轮（前导轮无标题可展示）
  var visible = roundOutlineEntries(S.messages);

  // 同步 header 计数
  var countEl = document.getElementById("agent-outline-count");
  if (countEl && countEl.textContent !== String(visible.length)) countEl.textContent = String(visible.length);
  updateOutlineFabBadge(visible.length);

  var cref = /** @type {any} */ (container);
  if (visible.length === 0) {
    container.querySelectorAll(".outline-item").forEach(function(el) { el.remove(); });
    cref._admNodes = {};
    if (!container.querySelector(".agent-outline-empty")) {
      container.innerHTML =
        '<div class="agent-outline-empty">' +
          '<div class="agent-outline-empty-icon">📑</div>' +
          '<div>' + _t("暂无对话记录") + '</div>' +
          '<div style="margin-top:6px;font-size:11px;">' + _t("在左侧开始对话后将自动出现") + '</div>' +
        '</div>';
    }
    return;
  }
  var emptyEl = container.querySelector(".agent-outline-empty");
  if (emptyEl) emptyEl.remove();

  var nodes = cref._admNodes || (cref._admNodes = {});
  var used = {};
  // 从后向前插入/校正顺序：node.nextSibling 即期望位置，已就位的节点零移动
  var nextRef = null;
  for (var j = visible.length - 1; j >= 0; j--) {
    var it = visible[j];
    var node = nodes[it.key];
    if (!node) {
      node = buildOutlineItem(it, j);
      nodes[it.key] = node;
    } else {
      updateOutlineItem(node, it, j);
    }
    used[it.key] = true;
    // 新建节点（尚未在容器内）或其位置不对时插入到期望位置
    if (node.parentNode !== container || node.nextSibling !== nextRef) container.insertBefore(node, nextRef);
    nextRef = node;
  }
  // 移除已不在列表中的旧节点
  Object.keys(nodes).forEach(function(k) {
    if (!used[k]) {
      var stale = nodes[k];
      if (stale && stale.parentNode) stale.remove();
      delete nodes[k];
    }
  });
}

// 构建大纲项：左侧色条 + meta（序号 · 时间）+ 轮标题（最多两行）
function buildOutlineItem(item, idx) {
  var node = document.createElement("div");
  node.className = "outline-item";
  node.setAttribute("data-round-key", item.key);
  var bar = document.createElement("span");
  bar.className = "outline-item-bar";
  var body = document.createElement("div");
  body.className = "outline-item-body";
  var meta = document.createElement("div");
  meta.className = "outline-item-meta";
  var idxEl = document.createElement("span");
  idxEl.className = "outline-item-idx";
  var timeEl = document.createElement("span");
  timeEl.style.cssText = "margin-left:auto;color:var(--c-text-4);";
  meta.appendChild(idxEl);
  meta.appendChild(timeEl);
  var titleEl = document.createElement("div");
  titleEl.className = "outline-item-title";
  body.appendChild(meta);
  body.appendChild(titleEl);
  node.appendChild(bar);
  node.appendChild(body);
  /** @type {any} */ (node)._adm = { idxEl: idxEl, timeEl: timeEl, titleEl: titleEl, rawTime: "", idx: -1, title: null };
  updateOutlineItem(node, item, idx);
  return node;
}

// 就地更新大纲项：只写变化的字段；.active 高亮类由 scrollToRound 维护，不在此清除
function updateOutlineItem(node, item, idx) {
  var st = /** @type {any} */ (node)._adm;
  if (st.idx !== idx) {
    st.idx = idx;
    st.idxEl.textContent = "#" + (idx + 1);
  }
  var rawTime = item.createdAt || "";
  if (st.rawTime !== rawTime) {
    st.rawTime = rawTime;
    var time = formatTime(rawTime);
    st.timeEl.textContent = time ? "· " + time : "";
    st.timeEl.style.display = time ? "" : "none";
  }
  if (st.title !== item.title) {
    st.title = item.title;
    st.titleEl.textContent = item.title;
  }
}

// 滚动消息区到指定轮容器（roundKey = data-roundkey），展开并短暂闪烁高亮。
// 折叠的轮先展开：否则滚过去只看得到标题条，等于没跳转。
function scrollToRound(roundKey, sourceItem) {
  var area = document.getElementById("agent-msg-area");
  if (!area) return;
  var target = area.querySelector('.msg-round[data-roundkey="' + cssEscape(roundKey) + '"]');
  if (!target) {
    showError(_t("未找到对应轮次（可能已被删除）"));
    return;
  }
  expandRound(target);
  // 轮内独立滚动：回到本轮开头，让用户从这轮的提问开始读
  target.scrollTop = 0;
  // 退出手动滚动模式 + 跳到底部命令互斥状态，确保后续 scroll 事件判定为程序触发。
  // 注意：programmaticScroll 必须有界——早先在此置 true 后不复位，onAreaScroll 见到该标志
  // 会直接 return，导致跳转后用户的所有滚动都不再更新手动/自动模式（滚回底部也无法恢复
  // 自动跟随）。平滑滚动约 0.3~0.5s，动画结束后复位；若期间已有更新的程序滚动重设过
  // 时间窗（渲染钉底/提示插入等），说明标志已由它们接管，此处不再干预。
  var jumpTs = Date.now();
  S.programmaticScroll = true;
  S.lastProgrammaticScroll = jumpTs;
  S.manualScrollMode = false;
  try {
    target.scrollIntoView({ behavior: "smooth", block: "center" });
  } catch (_) {
    target.scrollIntoView();
  }
  setTimeout(function() {
    if (S.lastProgrammaticScroll === jumpTs) S.programmaticScroll = false;
  }, 500);
  // 闪烁高亮轮容器：复用模板内 .msg-round.flash-highlight 动画
  target.classList.remove("flash-highlight");
  // 强制重排，确保重新触发动画
  /** @type {any} */ (target).offsetWidth;
  target.classList.add("flash-highlight");
  setTimeout(function() { try { target.classList.remove("flash-highlight"); } catch (_) {} }, 1300);
  // 大纲面板里临时高亮当前项
  if (sourceItem) {
    var prev = sourceItem.parentNode && sourceItem.parentNode.querySelector(".outline-item.active");
    if (prev && prev !== sourceItem) prev.classList.remove("active");
    sourceItem.classList.add("active");
  }
  // 调用 ui.js 的同步刷新让悬浮回到底部圆球的显隐与新滚动位置一致
  try {
    // 通过动态 import 避免 session.js 与 ui.js 形成新循环依赖（store.js 已经引用过 utils.js）
    import("./ui.js").then(function(ui) { ui.updateScrollBottomBtn(); }).catch(function() {});
  } catch (_) {}
}

// 简单的 CSS.escape 兼容（旧 WebView 可能没有 CSS.escape）
function cssEscape(s) {
  if (typeof CSS !== "undefined" && typeof CSS.escape === "function") {
    try { return CSS.escape(String(s)); } catch (_) {}
  }
  return String(s).replace(/[^a-zA-Z0-9_\-]/g, function(c) { return "\\" + c; });
}

// 同步 FAB 角标：与面板里展示的大纲项数一致（面板按轮计数，故角标也是「轮数」），
// 否则用户看到角标是「总消息数」、打开后却少很多条，体感不一致。
// total 由 renderMessageOutline 传入（同一轮已统计），避免重复扫描 S.messages。
function updateOutlineFabBadge(total) {
  var badge = document.getElementById("agent-outline-fab-badge");
  if (!badge) return;
  if (total > 0) {
    var text = total > 99 ? "99+" : String(total);
    if (badge.textContent !== text) badge.textContent = text;
    if (badge.style.display === "none") badge.style.display = "";
  } else if (badge.style.display !== "none") {
    badge.style.display = "none";
  }
}

// 切换 / 设置大纲面板的展开状态
export function setOutlinePanelOpen(open) {
  var panel = document.getElementById("agent-outline-panel");
  var fab = document.getElementById("agent-outline-fab");
  if (!panel || !fab) return;
  if (open) {
    panel.classList.add("show");
    fab.classList.add("active");
  } else {
    panel.classList.remove("show");
    fab.classList.remove("active");
  }
}

export function isOutlinePanelOpen() {
  var panel = document.getElementById("agent-outline-panel");
  return !!(panel && panel.classList.contains("show"));
}

export function toggleOutlinePanel() {
  setOutlinePanelOpen(!isOutlinePanelOpen());
}

export function handleConvAction(action, convId) {
  switch (action) {
    case "rename":
      var oldConv = S.conversations.find(function(c) { return c.id === convId; });
      var defaultName = oldConv ? (oldConv.title || oldConv.name || "") : "";
      var newName = prompt(_t("重命名会话:"), defaultName);
      if (newName && newName !== defaultName) {
        // 服务端 PUT 是整行更新且 session id 取自 body（忽略路径 sid），
        // 必须回传完整会话字段，否则报 sql: no rows / token 统计被清零。
        // 服务端按 Go 字段名解码（大小写不敏感但不做下划线映射），
        // 因此 token 类字段需用驼峰别名传递。
        var body = {
          id: convId,
          title: newName,
          cost: oldConv ? (oldConv.cost || 0) : 0,
          todos: oldConv ? (oldConv.todos || []) : [],
          PromptTokens: oldConv ? (oldConv.prompt_tokens || 0) : 0,
          CompletionTokens: oldConv ? (oldConv.completion_tokens || 0) : 0,
          SummaryMessageID: oldConv ? (oldConv.summary_message_id || "") : ""
        };
        api("PUT", "/v1/workspaces/" + S.serverInfo.workspace_id + "/sessions/" + convId, body)
          .then(function() {
            // 更新会话列表与当前会话快照中的标题（列表项与 currentConv 分开维护，都走 Store）
            var renamedList = S.conversations.map(function(c) {
              if (c.id === convId) return Object.assign({}, c, { title: newName, name: newName });
              return c;
            });
            store.setConversations(S.serverInfo.workspace_id, renamedList);
            if (S.currentConvId === convId && S.currentConv) {
              store.setCurrentConv(S.serverInfo.workspace_id, Object.assign({}, S.currentConv, { title: newName }));
            }
            renderConversationList();
            if (S.currentConvId === convId) {
              document.getElementById("agent-conv-title").textContent = newName;
            }
          })
          .catch(function(e) { reportError(e, { prefix: _t("重命名失败: ") }); });
      }
      break;
    case "delete":
      showConfirm(_t("确定删除此会话？"), function() {
        api("DELETE", "/v1/workspaces/" + S.serverInfo.workspace_id + "/sessions/" + convId)
          .then(function() {
            clearDecisionMode(S.serverInfo.workspace_id, convId);
            if (S.currentConvId === convId) {
              resetPermissionState();
              store.setCurrentConvId(S.serverInfo.workspace_id, null);
              updateDecisionModeUI();
              syncWxFollowSession();
              store.setCurrentConv(S.serverInfo.workspace_id, null);
              store.setMessages(S.serverInfo.workspace_id, []);
              renderMessages();
              renderTodos([]);
              document.getElementById("agent-conv-title").textContent = _t("选择或创建一个会话");
            }
            loadConversations();
          })
          .catch(function(e) { reportError(e, { prefix: _t("删除失败: ") }); });
      });
      break;
  }
}

export async function selectConversation(convId) {
  var requestSeq = ++selectConversationSeq;
  var workspaceId = S.serverInfo && S.serverInfo.workspace_id;
  log.debug("SESSION", "selectConversation convId=" + (convId || "").slice(0, 8));
  if (!workspaceId) return;
  if (convId !== S.currentConvId) { resetPermissionState(); exitManualScrollMode(); clearErrorNotices(); }
	store.setCurrentConvId(workspaceId, convId);
	rememberLastSession(workspaceId, convId);
  updateDecisionModeUI();
  syncWxFollowSession();
  renderConversationList();
  // 切换后同步按钮语义（运行中→取消 / 排队中→取消排队 / 其它→发送），
  // 并提示用户当前工作区的运行状态，避免误把发送当取消
  updateSendButton();
  var otherRuns = (S.runs || []).filter(function(r) { return r.sessionId !== convId && !r.queued; });
  var isCurrentQueued = !!(S.queuedRun && S.queuedRun.sessionId === convId);
  if (isCurrentQueued) {
    var stateElQ = document.getElementById("agent-status-state");
    if (stateElQ) {
      stateElQ.innerHTML = '<span class="status-state-dot busy"></span>' + _t('排队中');
    }
    showInfo(_t("当前会话有消息排队中，将在本轮结束后自动执行"));
  } else if (otherRuns.length > 0) {
    var otherNames = otherRuns.map(function(r) {
      var conv = S.conversations.find(function(c) { return c.id === r.sessionId; });
      return conv ? (conv.title || conv.name || _t("其它会话")) : _t("其它会话");
    });
    updateStatusBar("busy", null, S.contextUsage.used);
    var stateEl = document.getElementById("agent-status-state");
    if (stateEl) {
      stateEl.innerHTML = '<span class="status-state-dot busy"></span>' + escapeHtml(otherNames[0]) + " " + _t("运行中");
    }
    // 同目录多会话并行开关决定当前会话能否直接开跑，提示语必须区分，
    // 否则关闭开关时用户会以为消息会像以前一样排队
    showInfo(S.settings.agent_concurrent_sessions === true
      ? _t("同工作区已有会话在运行（") + otherNames.join(_t("、")) + _t("）：当前会话可正常发送并与之并行执行")
      : _t("会话「") + otherNames[0] + _t("」正在运行，且已关闭「同目录多会话并行」：当前会话需等其结束后才能发送"));
  }
	try {
	currentSessionSyncQueue = currentSessionSyncQueue.catch(function() {}).then(function() {
		if (requestSeq !== selectConversationSeq || S.activeWsId !== workspaceId || S.currentConvId !== convId) return;
		return api("POST", "/v1/workspaces/" + workspaceId + "/current-session?client_id=" + S.clientId, {
			session_id: convId
		}).catch(function() {});
	});
	await currentSessionSyncQueue;
	if (requestSeq !== selectConversationSeq || S.activeWsId !== workspaceId || S.currentConvId !== convId) return;
	var results = await Promise.all([
		api("GET", "/v1/workspaces/" + workspaceId + "/sessions/" + convId),
		api("GET", "/v1/workspaces/" + workspaceId + "/sessions/" + convId + "/messages")
	]);
	if (requestSeq !== selectConversationSeq || S.activeWsId !== workspaceId || !S.serverInfo || S.serverInfo.workspace_id !== workspaceId || S.currentConvId !== convId) return;
	var conv = results[0];
	var msgs = results[1];
    store.setCurrentConv(workspaceId, conv);
    document.getElementById("agent-conv-title").textContent = S.currentConv.title || _t("会话");
    if (!Array.isArray(msgs)) msgs = msgs.messages || [];
    store.setMessagesKeepPending(workspaceId, msgs, convId);
    renderMessages();

    // 更新上下文用量（服务端重启后 context_tokens 不持久化会归 0，回退为本地估算）
    if (S.currentConv.context_tokens) {
      store.setContextUsage(S.serverInfo.workspace_id, S.currentConv.context_tokens, S.contextUsage.max, false);
    } else {
      store.setContextUsage(S.serverInfo.workspace_id, estimateContextTokens(S.messages), S.contextUsage.max, true);
    }
    updateContextUsage();

    // 渲染 Todo 列表
    renderTodos(S.currentConv.todos);

    // 通知手动压缩按钮刷新可用性（消息数 / 当前会话已变化）
    document.dispatchEvent(new CustomEvent("agent-conversation-changed"));
    document.dispatchEvent(new CustomEvent("agent-messages-changed"));
	} catch (e) {
		if (requestSeq !== selectConversationSeq || S.activeWsId !== workspaceId || !S.serverInfo || S.serverInfo.workspace_id !== workspaceId || S.currentConvId !== convId) return
		console.error("[agent] 加载会话失败:", convId, e)
		var errText = getErrorMessage(e)
		var isGone = errText.indexOf("no rows") !== -1 || errText.indexOf("404") !== -1
			|| (e && (e.status === 404 || e.code === 404))
		if (!isGone) {
			reportError(e, { prefix: _t("加载会话失败: ") })
			return
		}
		var filtered = S.conversations.filter(function(c) { return c.id !== convId })
		store.setConversations(workspaceId, filtered)
		if (S.currentConvId === convId) {
			rememberLastSession(workspaceId, null)
			store.setCurrentConvId(workspaceId, null)
			updateDecisionModeUI()
			store.setCurrentConv(workspaceId, null)
			store.setMessages(workspaceId, [])
			syncWxFollowSession()
		}
		renderConversationList()
		if (!S.currentConvId && filtered.length > 0) {
			await selectConversation(filtered[0].id)
		} else if (!S.currentConvId) {
			document.getElementById("agent-conv-title").textContent = _t("选择或创建一个会话")
			renderMessages()
			renderTodos([])
			updateSendButton()
		}
	}
}

export async function newConversation() {
	var workspaceId = S.serverInfo && S.serverInfo.workspace_id;
	if (!workspaceId) return;
	console.log("[agent] 创建新会话, workspace:", workspaceId);
	try {
		var resp = await api("POST", "/v1/workspaces/" + workspaceId + "/sessions", {
			title: _t("新会话 ") + new Date().toLocaleTimeString("zh-CN", { hour12: false }),
		});
		if (!resp || !resp.id) {
			if (S.activeWsId === workspaceId) showError(_t("创建会话失败: 服务端返回无效响应"));
			return;
		}
		store.setCurrentConvId(workspaceId, resp.id);
		store.setMessages(workspaceId, []);
		store.setCurrentConv(workspaceId, resp);
		var state = store.workspaces.get(workspaceId);
		store.setContextUsage(workspaceId, 0, state ? state.contextUsage.max : 0, false);
		rememberLastSession(workspaceId, resp.id);
		if (S.activeWsId !== workspaceId || !S.serverInfo || S.serverInfo.workspace_id !== workspaceId) {
			loadConversations(false, workspaceId);
			return;
		}
		resetPermissionState();
		exitManualScrollMode();
		clearErrorNotices();
		updateDecisionModeUI();
		syncWxFollowSession();
		renderConversationList();
		await loadConversations(false, workspaceId);
		if (S.activeWsId !== workspaceId || S.currentConvId !== resp.id) return;
		renderMessages();
		renderTodos([]);
		document.getElementById("agent-conv-title").textContent = resp.title || _t("新会话");
		updateContextUsage();
	} catch (e) {
		if (S.activeWsId === workspaceId) reportError(e, { prefix: _t("创建会话失败: ") });
	}
}

// 刷新当前会话的消息列表（合并保留本地待落库的临时气泡，见 selectConversation 说明）
export function refreshMessages() {
  if (!S.currentConvId || !S.serverInfo) return Promise.resolve();
  if (refreshMessagesPromise) {
    refreshMessagesAgain = true;
    return refreshMessagesPromise;
  }
  refreshMessagesPromise = (async function() {
    do {
      refreshMessagesAgain = false;
      var workspaceId = S.serverInfo && S.serverInfo.workspace_id;
      var convId = S.currentConvId;
      if (!workspaceId || !convId) break;
      try {
        var msgs = await api("GET", "/v1/workspaces/" + workspaceId + "/sessions/" + convId + "/messages");
        if (S.serverInfo && S.serverInfo.workspace_id === workspaceId && S.currentConvId === convId) {
          if (!Array.isArray(msgs)) msgs = msgs.messages || [];
          store.setMessagesKeepPending(workspaceId, msgs, convId);
          renderMessages();
        }
      } catch (_) {}
    } while (refreshMessagesAgain);
  })().finally(function() { refreshMessagesPromise = null; });
  return refreshMessagesPromise;
}

// 本地估算历史消息占用的上下文 token 数。
// 服务端的 context_tokens 仅存内存，重启后加载历史会话会返回 0，此时用字符数估算：
// CJK 字符 ≈ 1 token/字，其他字符 ≈ 4 字符/token，另加每条消息固定开销。
function estimateContextTokens(msgs) {
  if (!Array.isArray(msgs) || msgs.length === 0) return 0;

  // 已压缩会话：只统计摘要消息（含）之后的消息
  var start = 0;
  if (S.currentConv && S.currentConv.summary_message_id) {
    var idx = msgs.findIndex(function(m) { return m.id === S.currentConv.summary_message_id; });
    if (idx >= 0) start = idx;
  }

  var cjkRe = /[\u3000-\u9fff\uac00-\ud7af\uff00-\uffef]/;
  function countText(text) {
    if (!text) return 0;
    var cjk = 0, other = 0;
    for (var i = 0; i < text.length; i++) {
      if (cjkRe.test(text[i])) cjk++; else other++;
    }
    return cjk + Math.ceil(other / 4);
  }

  var total = 0;
  for (var m = start; m < msgs.length; m++) {
    var msg = msgs[m];
    total += 4; // 每条消息的角色/分隔符开销
    if (msg.content) total += countText(msg.content);
    if (!msg.parts || !Array.isArray(msg.parts)) continue;
    msg.parts.forEach(function(p) {
      if (!p || !p.data) return;
      switch (p.type) {
        case "text": total += countText(p.data.text); break;
        case "tool_call": total += countText(p.data.name) + countText(p.data.input); break;
        case "tool_result": total += countText(p.data.content); break;
        case "shell_command": total += countText(p.data.command) + countText(p.data.output); break;
        // reasoning 一般不回传上下文，finish/image/binary 忽略
      }
    });
  }
  return total;
}
