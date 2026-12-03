// 模型切换与 provider 列表
import { t as _t } from "../../i18n.js";
import { S, invoke, store } from "./store.js";
import { api } from "./api.js";
import { escapeHtml, formatTokens, slugifyModelId, getRequestReasoningEffort, normalizeReasoningEffort } from "./utils.js";
import { reportError, updateContextUsage } from "./ui.js";
import { log } from "./log.js";

// 重载服务端 Agent 配置。/agent/update 报 "agent configuration is missing" 说明 coordinator
// 已被一次失败的 /agent/init 置空（如曾切到服务端未加载的 provider），此时改调
// /agent/init 重建 coordinator（重建时会用当前 active model，配置已修复则成功）。
export async function reloadAgentConfig() {
  var ws = "/v1/workspaces/" + S.serverInfo.workspace_id;
  try {
    await api("POST", ws + "/agent/update");
  } catch (e) {
    if (String(e).indexOf("agent configuration is missing") < 0) throw e;
    console.warn("[agent] coordinator 已失效，改用 /agent/init 重建");
    await api("POST", ws + "/agent/init");
  }
}

// ===== 模型切换 =====
// 切换模型：保存设置 → 通知服务端重新加载 → 刷新 agentInfo → 更新 UI
export async function switchModel(providerKey, displayName, ctxLen) {
  log.info("MODEL", "switchModel provider=" + providerKey + " name=" + displayName + " ctxLen=" + (ctxLen || "?"));
  S.settings.agent_default_provider = providerKey;
  if (ctxLen && S.serverInfo && S.serverInfo.workspace_id) store.setContextUsage(S.serverInfo.workspace_id, S.contextUsage.used, ctxLen, S.contextUsage.estimated);

  var dropdown = document.getElementById("agent-model-dropdown");
  if (dropdown) dropdown.classList.remove("show");

  // 立即更新按钮文字（用户选择的名称）
  var nameEl = document.getElementById("agent-model-name");
  if (nameEl) nameEl.textContent = displayName;
  updateContextUsage();

  // 轻量级保存：只写 agent_default_provider 等字段到 config.json，不依赖设置弹窗 DOM
  try {
    var s = await invoke("load_settings");
    s.agent_default_provider = S.settings.agent_default_provider || "local";
    s.agent_thinking_enabled = S.settings.agent_thinking_enabled !== false;
    s.agent_reasoning_effort = normalizeReasoningEffort(S.settings.agent_reasoning_effort);
    s.agent_temperature = S.settings.agent_temperature || null;
    await invoke("save_settings", { settings: s });
  } catch (e) {
    reportError(e, { prefix: _t("保存设置失败: ") });
  }

  // 通知服务端 Agent 切换模型并重新加载配置（关键！）
  // 必须先调 /config/model 把首选模型写进 admAgent 的配置（agent_default_provider
  // 只存在 ADM 自己的 config.json 里，admAgent 服务端不读它），再调 /agent/update 重载，
  // 否则服务端会一直用 admAgent.json 里旧的 model 字段。
  if (S.serverInfo && S.serverInfo.workspace_id) {
    try {
      var target = resolveAgentModel(providerKey);
      var modelCfg = { provider: target.provider, model: target.model };
      modelCfg.reasoning_effort = getRequestReasoningEffort(S.settings.agent_thinking_enabled, S.settings.agent_reasoning_effort);
      if (typeof S.settings.agent_temperature === "number") modelCfg.temperature = S.settings.agent_temperature;
      await api("POST", "/v1/workspaces/" + S.serverInfo.workspace_id + "/config/model", {
        scope: 0,
        model: modelCfg
      });
      try {
        await reloadAgentConfig();
        S.pendingModelReload = false;
        // 刷新 agentInfo 以获取服务端确认后的实际模型（updateModelBtn 优先显示 agentInfo.model.id）
        await refreshAgentInfo();
      } catch (updErr) {
        // 会话繁忙等原因 reload 失败：config/model 已写入，挂起到 run_complete / 下次发消息前重试，
        // 否则服务端会继续用旧模型（表现为对话中途切换模型不生效）
        S.pendingModelReload = true;
        console.warn("[agent] /agent/update 失败，挂起待重试:", updErr);
      }
    } catch (e) {
      reportError(e, { prefix: _t("通知 Agent 切换模型失败: ") });
    }
  }
}

// 刷新 agentInfo（带序号竞态保护：并发请求只应用最后一次发起的结果，
// 避免 run_complete 的旧响应把切换模型后的 agentInfo 覆盖回旧模型）
	export async function refreshAgentInfo(workspaceIdOverride) {
	var workspaceId = workspaceIdOverride || (S.serverInfo && S.serverInfo.workspace_id);
	if (!workspaceId) return null;
	var seq = ++S.agentInfoSeq;
	try {
		var info = await api("GET", "/v1/workspaces/" + workspaceId + "/agent");
		if (S.activeWsId !== workspaceId || !S.serverInfo || S.serverInfo.workspace_id !== workspaceId) return null;
		if (seq !== S.agentInfoSeq) return null;
		store.setAgentInfo(workspaceId, info);
		if (info && info.model && info.model.context_window) {
			store.setContextUsage(workspaceId, S.contextUsage.used, info.model.context_window, S.contextUsage.estimated);
			updateContextUsage();
		}
		updateModelBtn();
		return info;
	} catch (_) { return null; }
}

// 从 admAgent 服务端拉取完整 provider 列表（含编译内置的 provider，
// admAgent.json 里没有、仅 CLI 能看到的内置模型也在其中）
export async function refreshServerProviders(workspaceIdOverride) {
	var workspaceId = workspaceIdOverride || (S.serverInfo && S.serverInfo.workspace_id);
	if (!workspaceId) return false;
	var url = "/v1/workspaces/" + workspaceId + "/providers";
	try {
		var list = await api("GET", url);
		if (!Array.isArray(list)) return false;
		if (await cleanupDuplicatedProviderModels(list, workspaceId)) {
			var relist = await api("GET", url);
			if (Array.isArray(relist)) list = relist;
		}
		if (S.activeWsId !== workspaceId || !S.serverInfo || S.serverInfo.workspace_id !== workspaceId) return false;
		S.serverProviders = list;
		S.serverProvidersLoaded = true;
		Object.keys(S.pendingProviderKeys).forEach(function(key) {
			if (list.some(function(provider) { return provider && provider.id === key; })) delete S.pendingProviderKeys[key];
		});
		return true;
	} catch (_) { return false; }
}

async function cleanupDuplicatedProviderModels(list, workspaceId) {
	var cleaned = false;
	for (var i = 0; i < list.length; i++) {
		var provider = list[i];
		if (!provider || !Array.isArray(provider.models)) continue;
		if (!S.providers.some(function(item) { return item.key === provider.id; })) continue;
		var seen = {};
		var hasDup = provider.models.some(function(model) {
			if (!model || !model.id) return false;
			if (seen[model.id]) return true;
			seen[model.id] = true;
			return false;
		});
		if (!hasDup) continue;
		try {
			await api("POST", "/v1/workspaces/" + workspaceId + "/config/remove", { scope: 0, key: "providers." + provider.id + ".models" });
			cleaned = true;
		} catch (e) { console.warn("[agent] 清理重复 provider models 失败:", provider.id, e); }
	}
	return cleaned;
}


// 把前端 providerKey（"local" / "local:xxx" / "provider/model" / 云端 provider key）解析成
// admAgent /config/model 接口需要的 { provider, model }
export function resolveAgentModel(providerKey) {
  if (providerKey === "local" || providerKey.startsWith("local:")) {
    // 本地模型统一走 admAgent.json 里自动维护的 local provider（唯一 model id 为 localModel）
    return { provider: "local", model: "localModel" };
  }
  // "provider/model" 复合 key（服务端 provider 列表条目，含内置模型）
  var slash = providerKey.indexOf("/");
  if (slash > 0) {
    return { provider: providerKey.slice(0, slash), model: providerKey.slice(slash + 1) };
  }
  var p = S.providers.find(function(x) { return x.key === providerKey; });
  if (p && p.model_id) return { provider: providerKey, model: p.model_id };
  // 回退：与后端 slugify_model_id 一致的派生规则
  return { provider: providerKey, model: slugifyModelId(p ? p.name : providerKey) };
}

// 内置隐藏模型名单：不再展示在 Agent 模型下拉中
// 用数组 + indexOf 逐项精确匹配，避免对象属性查找命中 Object 原型链成员（constructor/toString 等）；
// 任一项参数（model id / name / provider key）命中即隐藏。
var HIDDEN_BUILTIN_MODELS = ["ghost"];

function isHiddenBuiltinModel(a, b, c) {
  var vals = [a, b, c];
  for (var i = 0; i < vals.length; i++) {
    if (!vals[i]) continue;
    if (HIDDEN_BUILTIN_MODELS.indexOf(String(vals[i]).toLowerCase()) !== -1) return true;
  }
  return false;
}

// 下拉底部「添加云端模型」入口的回调：由 agent.js 注入（云端模型管理已独立成页，
// 回调里跳转 #/cloud?add=1；用注入而不是直接 import 可避免 model.js ↔ 视图入口循环依赖）
var addCloudModelHandler = null;

export function setAddCloudModelHandler(fn) {
  addCloudModelHandler = fn;
}

// 合并本地模型 + 云端模型渲染下拉列表
export function updateModelDropdown() {
  var dropdown = document.getElementById("agent-model-dropdown");
  if (!dropdown) return;

  dropdown.innerHTML = "";

  var currentProvider = S.settings.agent_default_provider || "local";

  // 本地模型 - 统一显示一条入口（同时只能启动 1 个模型，所以不显示数量前缀）
  var localItem = document.createElement("div");
  var isLocalSelected = currentProvider === "local" || currentProvider.startsWith("local:");
  localItem.className = "model-item" + (isLocalSelected ? " selected" : "");
  localItem.innerHTML = '<span class="model-item-name">🏠 Local Models</span><span class="model-item-ctx">' + _t("本地") + '</span>';
  localItem.addEventListener("click", function() {
    switchModel("local", "Local Model", 0);
  });
  dropdown.appendChild(localItem);

  // 云端模型：与「云端模型管理」页同源，只列 admAgent.json 中已管理的 provider
  // （每个 provider 一条，名称/模型ID/上下文/多模态取 models[0] 或回退值，
  //  数据由 list_cloud_providers 提供，两处逐项一致）。
  // 不用服务端 /providers 快照展开：运行中的服务会把 provider.base_url 的
  // /models 探测结果并入快照（同一 provider 可能返回几十个模型），下拉因此
  // 列出管理页没有的条目。快照也不作为可用性过滤依据——它是否包含某 provider
  // 受服务端加载状态影响（实测重启后 step5preview 暂不在快照里，而 8894
  // 端点正常），按它过滤会让下拉比管理页少条目。可用性交由 switchModel 报错兜底。
  var cloudEntries = [];
  S.providers.forEach(function(p) {
    if (S.pendingProviderKeys[p.key]) return;
    // 磁盘配置下 model_id 取的是 providers.<key>.models[0]（见 list_cloud_providers），
    // 每个 provider 只能启动该模型，故命中即隐藏整个 provider 行。
    if (isHiddenBuiltinModel(p.key, p.model_id || "", p.name || "")) return;
    cloudEntries.push({ key: p.key, providerId: p.key, name: p.name, context_window: p.context_window || 0, supports_images: p.supports_images === true });
  });

  // 保持 S.providers 的原顺序（Rust 侧按 provider key 序列出），与云端模型管理页一致
  cloudEntries.forEach(function(p) {
    var item = document.createElement("div");
    // 选中态与管理页 renderList 一致：兼容旧设置里的 "provider/model" 复合 key
    var isSelected = currentProvider === p.key || currentProvider.indexOf(p.key + "/") === 0;
    item.className = "model-item" + (isSelected ? " selected" : "");
    var ctxStr = p.context_window ? formatTokens(p.context_window) : "";
    item.innerHTML = '<span class="model-item-name">☁ ' + escapeHtml(p.name) + (p.supports_images ? ' 📷' : '') + '</span>' +
      (ctxStr ? '<span class="model-item-ctx">' + ctxStr + '</span>' : '');
    item.addEventListener("click", function() {
      switchModel(p.key, p.name, p.context_window || 0);
    });
    dropdown.appendChild(item);
  });

  // 固定在列表最底部：打开「添加云端模型」弹窗（与设置里的「+ 添加云端模型」同一逻辑）
  var addItem = document.createElement("div");
  addItem.className = "model-item model-add";
  addItem.id = "agent-model-add-cloud";
  addItem.innerHTML = '<span class="model-item-name">+ ' + _t("添加云端模型") + '</span>';
  addItem.addEventListener("click", function() {
    if (addCloudModelHandler) addCloudModelHandler();
  });
  dropdown.appendChild(addItem);

  updateModelBtn();
}

export function updateModelBtn() {
  var nameEl = document.getElementById("agent-model-name");
  if (!nameEl) return;

  // 优先使用 agentInfo（服务端实际运行的模型），保持与消息元信息一致
  if (S.agentInfo && S.agentInfo.model && S.agentInfo.model.id) {
    // 本地模型内部 id 为 localModel，统一显示可读名称（与 switchModel 保持一致）
    if (S.agentInfo.model.id === "localModel") {
      nameEl.textContent = "Local Model";
    } else {
      // 优先用可读名称，无名称时回退 id
      nameEl.textContent = S.agentInfo.model.name || S.agentInfo.model.id;
    }
    return;
  }

  // 回退到设置中的默认 provider（初始加载或 agentInfo 不可用时）
  var provider = S.settings.agent_default_provider || "local";

  // 检查是否是本地模型
  if (provider === "local" || provider.startsWith("local:")) {
    nameEl.textContent = "Local Model";
  } else if (provider.indexOf("/") > 0) {
    // "provider/model" 复合 key（服务端列表条目）：显示 model 部分
    nameEl.textContent = provider.slice(provider.indexOf("/") + 1);
  } else {
    var p = S.providers.find(function(x) { return x.key === provider; });
    nameEl.textContent = p ? p.name : provider;
  }
}
