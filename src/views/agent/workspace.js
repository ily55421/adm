// 工作区切换 / 选择器 / 自动压缩配置
import { t as _t } from "../../i18n.js";
import { S, invoke, store } from "./store.js";
import { api } from "./api.js";
import { updateContextUsage, exitManualScrollMode, clearErrorNotices, reportError, clearSendSafetyTimer, updateStatusBar, updateSendButton } from "./ui.js";
import { log } from "./log.js";
import { renderMessages, renderTodos } from "./render.js";
import { loadConversations, renderConversationList, syncWxFollowSession, invalidateConversationSelection, cancelConversationLoad } from "./session.js";
import { loadTools } from "./tools.js";
import { refreshAgentInfo, refreshServerProviders, updateModelDropdown } from "./model.js";
import { resetPermissionState, syncModeToServer } from "./permission.js";
import { reconcilePdfBatching } from "./pdf_batch.js";
import { updateDecisionModeUI } from "./decision_mode.js";

// 全局默认开启自动压缩；工作区 ID 显式传入，避免切换期间误写到另一个工作区。
export async function enableAutoCompact(workspaceIdOverride) {
  var workspaceId = workspaceIdOverride || (S.serverInfo && S.serverInfo.workspace_id);
  if (!workspaceId) return;
  try {
    await api("POST", "/v1/workspaces/" + workspaceId + "/config/compact", { scope: 0, enabled: true });
    console.log("[agent] 自动压缩（Compact 模式）已开启");
  } catch (e) {
    console.warn("[agent] 开启自动压缩失败:", e);
  }
}

// 按 workspace 共用初始化 Promise，避免首次进入后快速切换再返回时重复 /agent/init。
var workspaceSwitchSeq = 0;
var workspaceInitPromises = S.workspaceInitPromises;
var initializedWorkspaceIds = new Set();
var failedWorkspaceInits = new Set();
var rustWorkspaceSwitchQueue = Promise.resolve();

function initializeWorkspace(wsId) {
  if (workspaceInitPromises.has(wsId)) return workspaceInitPromises.get(wsId);
  var promise = api("POST", "/v1/workspaces/" + wsId + "/agent/init").then(function() {
    failedWorkspaceInits.delete(wsId);
    initializedWorkspaceIds.add(wsId);
    return Promise.allSettled([
      syncModeToServer(wsId),
      enableAutoCompact(wsId),
    ]);
  }).catch(function(e) {
    failedWorkspaceInits.add(wsId);
    console.warn("[agent] 初始化工作区失败:", e);
    return null;
  }).finally(function() {
    if (workspaceInitPromises.get(wsId) === promise) workspaceInitPromises.delete(wsId);
  });
  workspaceInitPromises.set(wsId, promise);
  return promise;
}
function syncConvTitle() {
	var titleEl = document.getElementById("agent-conv-title");
	if (!titleEl) return;
	if (!S.currentConvId) {
		titleEl.textContent = _t("选择或创建一个会话");
		return;
	}
	var list = S.conversations || [];
	var conv = list.find(function(item) { return item && item.id === S.currentConvId; }) || S.currentConv;
	titleEl.textContent = conv && conv.title ? conv.title : _t("选择或创建一个会话");
}

/** 切换立即恢复缓存 UI；首次初始化及远端刷新后台运行，完成后按 workspace 校验再更新。 */
export async function switchToWorkspace(wsId, wsPath) {
  if (!wsId) return false;
  var seq = ++workspaceSwitchSeq;
  var previousWsId = (S.serverInfo && S.serverInfo.workspace_id) || S.activeWsId;
  var previousWorkspaceInfo = S.workspaceInfo;
  var isFirstVisit = !store.workspaces.has(wsId) || failedWorkspaceInits.has(wsId);
  var shouldInitialize = isFirstVisit || (workspaceInitPromises.has(wsId) && !initializedWorkspaceIds.has(wsId));
  var initPromise = shouldInitialize ? initializeWorkspace(wsId) : workspaceInitPromises.get(wsId);
  log.debug("WS", "workspace.switchTo: " + wsId + " path=" + wsPath);

  // 同步恢复状态池与聊天 UI，不等待 Rust IPC 或网络初始化。
  invalidateConversationSelection();
  store.setActive(wsId);
  S.workspaceInfo = {
    id: wsId,
    path: wsPath || "",
    name: wsPath ? wsPath.split(/[\\/]/).pop() : _t("默认工作区"),
  };
  if (wsPath) S.wsIdByPath[wsPath] = wsId;
  resetPermissionState();
  exitManualScrollMode();
  clearErrorNotices();
  if (isFirstVisit) clearSendSafetyTimer();
  updateDecisionModeUI();
  renderMessages();
  renderTodos(S.currentConv && Array.isArray(S.currentConv.todos) ? S.currentConv.todos : []);
  syncConvTitle();
  updateContextUsage();
  updateStatusBar(S.isSending ? "busy" : "ready", wsPath || null, S.contextUsage.used);
  updateSendButton();
  renderConversationList();
  reconcilePdfBatching();

  var switchOk = true;
  var switchPromise = rustWorkspaceSwitchQueue.catch(function() {}).then(function() {
    if (seq !== workspaceSwitchSeq) return false;
    return invoke("switch_workspace", { workspaceId: wsId }).then(function() { return true; }).catch(function(e) {
      switchOk = false;
      console.warn("[agent] 通知 Rust 切换工作区失败:", e);
      return false;
    });
  });
  rustWorkspaceSwitchQueue = switchPromise.then(function() {});
  S.workspaceSwitchPromises.set(wsId, switchPromise);
  switchPromise.then(function() {
    if (S.workspaceSwitchPromises.get(wsId) === switchPromise) S.workspaceSwitchPromises.delete(wsId);
  });
  var workspaceReady = switchPromise.then(function(switched) {
    if (!switched) return false;
    return initPromise ? initPromise.then(function() { return true; }) : true;
  });

  // 列表请求先于 switch_workspace 完成启动；空列表仅在收到空响应后才标作“暂无会话”。
  loadConversations(true, wsId, workspaceReady);
  await switchPromise;
  if (seq !== workspaceSwitchSeq) return false;
  if (!switchOk) {
    cancelConversationLoad(wsId);
    if (previousWsId && store.workspaces.has(previousWsId)) {
      invalidateConversationSelection();
      store.setActive(previousWsId);
      S.workspaceInfo = previousWorkspaceInfo || { id: previousWsId, path: "", name: _t("默认工作区") };
      renderMessages();
      renderTodos(S.currentConv && Array.isArray(S.currentConv.todos) ? S.currentConv.todos : []);
      syncConvTitle();
      updateContextUsage();
      updateStatusBar(S.isSending ? "busy" : "ready", S.workspaceInfo.path || null, S.contextUsage.used);
      updateSendButton();
      syncWxFollowSession();
      renderConversationList();
      refreshAgentInfo(previousWsId);
    }
    reportError(new Error("Rust workspace switch failed"), { prefix: _t("切换工作区失败: ") });
    return false;
  }

  syncWxFollowSession();
  if (initPromise) initPromise.then(function() {
    if (seq === workspaceSwitchSeq && S.activeWsId === wsId && !failedWorkspaceInits.has(wsId)) {
      refreshAgentInfo(wsId);
      loadTools(wsId);
    }
  });
  else {
    refreshAgentInfo(wsId);
    loadTools(wsId);
  }
  refreshProvidersOnSwitch(wsId);
  updateWorkspaceSelector();
  return true;
}

async function refreshProvidersOnSwitch(wsId) {
  try {
    var providers = await invoke("list_cloud_providers");
    if (S.activeWsId !== wsId || !S.serverInfo || S.serverInfo.workspace_id !== wsId) return;
    if (Array.isArray(providers)) S.providers = providers;
  } catch (_) {}
  if (S.activeWsId !== wsId || !S.serverInfo || S.serverInfo.workspace_id !== wsId) return;
  S.serverProviders = [];
  S.serverProvidersLoaded = false;
  await refreshServerProviders(wsId);
  if (S.activeWsId === wsId && S.serverInfo && S.serverInfo.workspace_id === wsId) updateModelDropdown();
}

// 工作目录列表由 Rust 持久化，树组件从此缓存渲染。
export async function fetchWorkdirs() {
  try {
    var workdirs = await invoke("get_workdirs");
    if (Array.isArray(workdirs)) S.workdirs = workdirs;
  } catch (e) {
    console.warn("[agent] 加载工作目录列表失败:", e);
    if (!Array.isArray(S.workdirs)) S.workdirs = [];
  }
  renderConversationList();
}

// 创建/复用 workspace；先切换并反馈，再异步保存默认工作目录。
export async function doSwitchWorkDir(path) {
  try {
    if (!S.serverInfo || !S.serverInfo.workspace_id) {
      reportError(new Error("server not ready"), { prefix: _t("切换工作目录失败: ") });
      return false;
    }
    var wsInfo = await invoke("create_workspace", { path: path, clientId: S.clientId });
    if (!wsInfo || !wsInfo.workspace_id) {
      reportError(new Error("server returned no workspace id"), { prefix: _t("切换工作目录失败: ") });
      return false;
    }
    var switched = await switchToWorkspace(wsInfo.workspace_id, path);
    if (!switched) return false;
    invoke("set_default_workdir", { path: path }).catch(function(e) {
      console.warn("[agent] 更新默认工作目录失败:", e);
    });
    return true;
  } catch (e) {
    reportError(e, { prefix: _t("切换工作目录失败: ") });
    return false;
  }
}

// 启动时验证工作目录列表（移除不存在的路径）。
export async function validateWorkDirs() {
  try {
    var removed = await invoke("validate_workdirs");
    if (removed && removed.length > 0) {
      removed.forEach(function(path) {
        var staleWsId = S.wsIdByPath[path];
        if (staleWsId) {
          store.removeWorkspace(staleWsId);
          delete S.wsIdByPath[path];
        }
        console.warn("[agent] 工作目录不存在，已从配置移除:", path);
      });
    }
    await fetchWorkdirs();
  } catch (e) {
    console.warn("[agent] 验证工作目录失败:", e);
  }
}

// 兼容现有调用点；工作区树本身从 Store 推导激活态。
export function updateWorkspaceSelector() {}
