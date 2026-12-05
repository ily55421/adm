// 网页由 browser_workspace 原生层显示；browser_automation 只服务于折叠页面工具。
import { t as _t } from "../../i18n.js";
import { S, invoke, listen } from "./store.js";
import { getErrorMessage } from "./error.js";

// 模块内跨重新绑定递增；时间前缀也避免刷新前端后从零开始覆盖旧宿主布局。
let layoutSequence = Date.now() * 1024;
const modalSelector = '[role="dialog"],[aria-modal="true"],dialog[open],.settings-overlay,.permission-overlay,.add-model-overlay,.cloud-dialog-overlay,.confirm-overlay,.modal-overlay,.skills-overlay,#update-overlay';
const menuSelector = '[role="menu"],[role="listbox"],[data-browser-overlay],.model-dropdown.show,.agent-ws-menu,.agent-composer-extra:not([hidden])';
const overlaySelector = modalSelector + "," + menuSelector;
const blankPage = tab => !tab || !tab.url || tab.url === "about:blank";
const zoomLevels = [.25,.33,.5,.67,.75,.8,.9,1,1.1,1.25,1.5,1.75,2,2.5,3];

function normalizeAddress(value) {
  let text = value.trim();
  if (!text) throw Error(_t("请输入网页地址。"));
  if (text === "about:blank") return text;
  // 带端口的本地主机不是协议；局域网/IP/单标签开发主机也默认 HTTP。
  if (!/^[a-z][a-z\d+.-]*:\/\//i.test(text)) {
    const authority = text.split(/[/?#]/)[0];
    const local = /^(localhost|[\w-]+\.localhost|\[[\da-f:]+\]|\d+(?:\.\d+){3}|[\w-]+)(?::\d+)?$/i.test(authority);
    if (/^[a-z][a-z\d+.-]*:/i.test(text) && !/^[^/:]+:\d+(?:[/?#]|$)/.test(text) && !text.startsWith("[")) throw Error(_t("请输入 HTTP(S) 地址，或通过菜单打开本地文件。"));
    text = (local ? "http://" : "https://") + text;
  }
  let url;
  if (/^file:\/\//i.test(text)) {
    try { const file = new URL(text); if (file.hostname && file.hostname !== "localhost") throw Error(); return file.href; }
    catch (_) { throw Error(_t("本地文件地址无效，请通过菜单选择文件。")); }
  }
  try { url = new URL(text); } catch (_) { throw Error(_t("网页地址无效，请检查后重试。")); }
  if (!["http:","https:"].includes(url.protocol) || !url.hostname || url.username || url.password) throw Error(_t("请输入有效的 HTTP(S) 地址；地址中不能包含登录凭据。"));
  return url.href;
}

export function bindBrowserPanel(host) {
  const panel = host.querySelector("#agent-browser-panel");
  if (!panel) return { refresh() {}, visibilityChanged() {}, dispose() {} };
  const by = id => host.querySelector("#agent-browser-" + id);
  const tools = host.querySelector("#agent-tools-section"), viewport = by("viewport");
  const tabNodes = new Map(), cleanups = [];
  let workspace = "", epoch = 0, disposed = false, pending = 0, automation = null;
  let state = { supported:null, activeTabId:"", tabs:[] }, eventVersion = 0;
  const commandTails = new Map();
  let query = null, frame = 0, lastLayout = "", wasVisible = false;
  let addressDirty = false, addressTab = "", tabSerial = 0, findTimer = 0, fileDialog = false;
  const currentWorkspace = () => String(S.activeWsId || "");
  const activeTab = () => state.tabs.find(tab => tab.id === state.activeTabId);
  const context = () => ({ workspace, epoch });
  const valid = op => !disposed && op.epoch === epoch && op.workspace === workspace && op.workspace === currentWorkspace();
  function feedback(text, error = false) {
    by("feedback").textContent = text;
    by("feedback").classList.toggle("error", error);
  }
  function elementVisible(element) {
    if (!element || !element.isConnected || !element.getClientRects().length) return false;
    if (element.closest("details:not([open])") && !element.closest("summary")) return false;
    for (let node = element; node instanceof Element; node = node.parentElement) {
      if (node.hasAttribute("hidden") || node.hasAttribute("inert") || node.getAttribute("aria-hidden") === "true" || node.classList.contains("view-leaving")) return false;
      const style = getComputedStyle(node);
      if (style.display === "none" || style.visibility === "hidden" || style.visibility === "collapse" || style.opacity === "0") return false;
    }
    return true;
  }
  function panelVisible() {
    return !disposed && !document.hidden && S.toolsTab === "browser" && !tools.hidden && !panel.hidden && elementVisible(panel);
  }
  function covered(rect, modalsOnly = false) {
    return [...document.querySelectorAll(modalsOnly ? modalSelector : overlaySelector)].some(element => {
      // 顶栏、常驻导航不是遮挡层；下拉框必须确实覆盖网页矩形才暂时隐藏网页。
      if (!elementVisible(element)) return false;
      if (element.matches(modalSelector)) return true;
      const other = element.getBoundingClientRect();
      return other.right > rect.left && other.left < rect.right && other.bottom > rect.top && other.top < rect.bottom;
    });
  }
  function sendLayout(id, visible, bounds, force = false) {
    if (!id || layoutSequence >= Number.MAX_SAFE_INTEGER) return;
    const signature = JSON.stringify({workspaceId:id, visible, ...(visible ? {bounds} : {})});
    if (!force && signature === lastLayout) return;
    lastLayout = signature;
    // 布局不排在导航后面等待。宿主按全局 sequence 丢弃乱序请求，只保留一个活动工作区。
    const sentEpoch = epoch, sequence = ++layoutSequence;
    Promise.resolve(invoke("browser_workspace", {workspaceId:id, action:"layout", visible, ...(visible ? {bounds} : {}), sequence})).catch(error => {
      if (sequence === layoutSequence && signature === lastLayout) lastLayout = "";
      if (!disposed && sentEpoch === epoch && id === workspace && visible && sequence === layoutSequence) feedback(_t("网页布局同步失败：") + getErrorMessage(error),true);
    });
  }
  function hideNative(id = workspace, force = false) { sendLayout(id, false, null, force); }
  function syncLayout() {
    frame = 0;
    if (disposed) return;
    const changed = resetWorkspace();
    const visible = panelVisible();
    if (visible && (!wasVisible || changed)) refresh();
    wasVisible = visible;
    if (visible && by("menu").open) {
      const popup = by("menu").querySelector(".agent-browser-menu-popup");
      const available = Math.min(innerHeight,tools.getBoundingClientRect().bottom) - popup.getBoundingClientRect().top - 8;
      const maxHeight = Math.max(0,Math.floor(Math.min(440,available))) + "px";
      if (popup.style.maxHeight !== maxHeight) popup.style.maxHeight = maxHeight;
    }
    const rect = viewport.getBoundingClientRect(), tab = activeTab();
    // 完整矩形必须处于视口内；被外部滚动裁切时隐藏，避免原生窗口盖到 HTML 控件上。
    const inside = rect.left >= -.5 && rect.top >= -.5 && rect.right <= innerWidth + .5 && rect.bottom <= innerHeight + .5;
    const show = visible && state.supported === true && !!tab && !blankPage(tab) && !fileDialog && !tools.classList.contains("agent-browser-dragging") && rect.width >= 1 && rect.height >= 1 && inside && !covered(rect);
    const round = n => Math.round(n * 100) / 100;
    sendLayout(workspace, show, {x:round(rect.x), y:round(rect.y), width:round(rect.width), height:round(rect.height), scale:window.devicePixelRatio || 1});
  }
  function scheduleLayout() { if (!disposed && !frame) frame = requestAnimationFrame(syncLayout); }
  function clearPage(clearInput = false) {
    by("image").removeAttribute("src"); by("preview").hidden = true;
    by("title").textContent = ""; by("elements").replaceChildren();
    by("output").textContent = _t("尚未读取页面。");
    if (clearInput) { by("selector").value = ""; by("text").value = ""; }
  }
  function resetFind() {
    clearTimeout(findTimer); findTimer = 0;
    by("find").hidden = true; by("find-text").value = "";
  }
  function resetWorkspace() {
    if (workspace === currentWorkspace()) return false;
    hideNative(); epoch++; workspace = currentWorkspace();
    state = {supported:null, activeTabId:"", tabs:[]}; eventVersion++;
    pending = 0; automation = null; query = null; fileDialog = false;
    addressDirty = false; addressTab = ""; by("url").value = "";
    by("menu").open = false; resetFind(); clearPage(true);
    feedback(workspace ? _t("正在连接浏览器…") : _t("请先选择工作区。"));
    render(); return true;
  }
  function renderTabs() {
    const container = by("tabs"), ids = new Set(state.tabs.map(tab => tab.id));
    for (const [id, node] of tabNodes) if (!ids.has(id)) {node.remove();tabNodes.delete(id);}
    state.tabs.forEach((tab, index) => {
      let node = tabNodes.get(tab.id);
      if (!node) {
        node = document.createElement("div");node.className = "agent-browser-tab-item";node.setAttribute("role","presentation");
        node.style.animationDelay = Math.min(index, 5) * 18 + "ms";
        const select = document.createElement("button");select.type = "button";select.className = "agent-browser-tab-select";
        select.setAttribute("role","tab");select.setAttribute("aria-controls",viewport.id);select.id = "agent-browser-tab-" + (++tabSerial);
        select.dataset.browserAction = "activate_tab";select.dataset.browserTab = tab.id;
        const dot = document.createElement("span");dot.className = "agent-browser-tab-indicator";dot.setAttribute("aria-hidden","true");
        const title = document.createElement("span");title.className = "agent-browser-tab-title";
        select.append(dot,title);
        const close = document.createElement("button");close.type = "button";close.className = "agent-browser-tab-close";close.textContent = "×";
        close.dataset.browserAction = "close_tab";close.dataset.browserTab = tab.id;
        node.append(select,close);tabNodes.set(tab.id,node);
      }
      const selected = tab.id === state.activeTabId, title = tab.title || (blankPage(tab) ? _t("新标签页") : tab.url);
      node.classList.toggle("active",selected);node.setAttribute("aria-busy",String(tab.loading));node.dataset.error = String(!!tab.error);
      const select = node.firstElementChild, close = node.lastElementChild;
      select.querySelector(".agent-browser-tab-title").textContent = title;
      select.setAttribute("aria-label",title + (tab.loading ? " · " + _t("加载中") : ""));select.setAttribute("aria-selected",String(selected));
      select.tabIndex = selected ? 0 : -1;select.title = title + "\n" + tab.url;
      close.setAttribute("aria-label",_t("关闭标签页") + " · " + title);close.title = _t("关闭标签页");
      if (selected) viewport.setAttribute("aria-labelledby",select.id);
      if (container.children[index] !== node) container.insertBefore(node,container.children[index] || null);
    });
    if (!activeTab()) viewport.removeAttribute("aria-labelledby");
  }
  function render() {
    const tab = activeTab(), supported = state.supported === true, busy = pending > 0 || !!automation;
    panel.setAttribute("aria-busy",String(busy));renderTabs();
    if (addressTab !== state.activeTabId) {
      addressTab = state.activeTabId; addressDirty = false;
      by("url").value = blankPage(tab) ? "" : tab.url;
    } else if (!addressDirty && document.activeElement !== by("url")) by("url").value = blankPage(tab) ? "" : tab.url;
    by("state").textContent = !workspace ? _t("无工作区") : state.supported === false ? _t("不可用") : !supported ? pending ? _t("连接中") : _t("未连接") : automation ? _t("工具运行中") : tab?.loading ? _t("加载中") : tab ? _t("就绪") : _t("无标签页");
    by("zoom").textContent = Math.round((tab?.zoom || 1) * 100) + "%";
    by("start").hidden = supported && !!tab && !blankPage(tab);
    by("start-title").textContent = !workspace ? _t("选择一个工作区") : state.supported === false ? _t("当前平台暂不支持内嵌浏览器") : !supported ? _t("连接浏览器") : tab ? _t("新标签页") : _t("开始浏览");
    by("start-note").textContent = state.supported === false ? state.message || _t("请使用支持内嵌浏览器的桌面版本。") : !workspace ? _t("浏览器标签与当前工作区关联。") : !supported ? _t("通过下方按钮重新连接浏览器。") : _t("在上方输入网址，开始浏览。也可以从菜单打开本地文件。");
    by("empty-new").hidden = !supported || !!tab;
    by("retry").hidden = !workspace || supported;
    by("url").disabled = !workspace || state.supported === false;
    by("navigate").querySelector("button").disabled = !workspace || !supported;
    panel.querySelectorAll("[data-browser-action]").forEach(button => {
      const action = button.dataset.browserAction;
      let enabled = !!workspace && supported;
      if (action === "status") enabled = !!workspace && !pending;
      else if (action === "address") enabled = !!workspace && state.supported !== false;
      else if (["new_tab","pick_file"].includes(action)) enabled = enabled && !pending;
      else if (action === "back") enabled = enabled && !!tab?.canGoBack;
      else if (action === "forward") enabled = enabled && !!tab?.canGoForward;
      else if (action === "zoom_in") enabled = enabled && !!tab && tab.zoom < 3;
      else if (action === "zoom_out") enabled = enabled && !!tab && tab.zoom > .25;
      else if (!["activate_tab","close_tab","close_workspace"].includes(action)) enabled = enabled && !!tab;
      if (action === "close_workspace") enabled = enabled && state.tabs.length > 0;
      if (action === "open_external") enabled = enabled && !blankPage(tab);
      button.disabled = !enabled;
    });
    const reload = by("reload");reload.dataset.browserAction = tab?.loading ? "stop_loading" : "reload";
    const reloadLabel = tab?.loading ? _t("停止加载") : _t("刷新");
    reload.setAttribute("aria-label",reloadLabel);reload.title = reloadLabel + (tab?.loading ? "" : " (Ctrl+R)");
    reload.innerHTML = tab?.loading ? '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="6" y="6" width="12" height="12" rx="1" fill="currentColor"/></svg>' : '<svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="M20 10a8 8 0 1 0-2 8M20 4v6h-6"/></svg>';
    panel.querySelectorAll("[data-browser-tool]").forEach(button => {button.disabled = !workspace || !supported || !tab || !!automation || pending > 0;});
    scheduleLayout();
  }
  function applyState(result) {
    if (!result || typeof result.supported !== "boolean") throw Error(_t("浏览器宿主返回了无效状态。"));
    if (result.workspaceId && result.workspaceId !== workspace) return false;
    if (result.supported && (result.workspaceId !== workspace || !Array.isArray(result.tabs) || result.tabs.some(tab => !tab || typeof tab.id !== "string" || !tab.id))) throw Error(_t("浏览器宿主返回了无效标签页。"));
    const previous = activeTab(), previousId = state.activeTabId;
    state = result.supported ? {...result, tabs:result.tabs.map(tab => ({...tab,url:String(tab.url || "about:blank"),title:String(tab.title || ""),loading:!!tab.loading,canGoBack:!!tab.canGoBack,canGoForward:!!tab.canGoForward,zoom:Number.isFinite(tab.zoom) ? Math.min(3,Math.max(.25,tab.zoom)) : 1}))} : {...result,activeTabId:"",tabs:[]};
    const tab = activeTab();
    if (previousId !== state.activeTabId || previous?.url !== tab?.url) {clearPage(previousId !== state.activeTabId);automation = null;resetFind();}
    if (!state.supported) feedback(state.message || _t("此平台暂不支持内嵌浏览器。"));
    else if (tab?.error) feedback(_t("网页加载失败：") + String(tab.error),true);
    else if (state.message) feedback(String(state.message));
    else if (previousId !== state.activeTabId || previous?.url !== tab?.url || previous?.error !== tab?.error || previous?.loading !== tab?.loading) feedback(tab?.loading ? _t("正在加载网页…") : tab ? _t("可直接在网页中操作。") : _t("新建标签页以继续浏览。"));
    render();return true;
  }
  // 串行保存用户动作，令牌同时校验 workspace 与切换代数（含 A→B→A）。
  function command(action, extra = {}, quiet = false) {
    resetWorkspace();
    const op = context();
    if (!op.workspace || disposed) return Promise.resolve(null);
    pending++;render();
    const run = async () => {
      if (!valid(op)) return null;
      const version = eventVersion;
      try {
        if (action === "focus" && (!panelVisible() || document.activeElement !== viewport)) return null;
        if (action === "focus_toolbar" && (!panelVisible() || document.activeElement === viewport)) return null;
        const result = await invoke("browser_workspace", {workspaceId:op.workspace,action,...extra});
        if (!valid(op)) return null;
        // 事件是当前宿主状态，不能被事件之前发起的迟到回复倒写。
        if (result?.workspaceId && result.workspaceId !== op.workspace) return null;
        if (version === eventVersion && !applyState(result)) return null;
        if (!quiet && state.supported && !activeTab()?.error) feedback(_t("操作完成。"));
        return result;
      } catch (error) {
        if (valid(op)) {
          if (action !== "status") {
            const recoveryVersion = eventVersion;
            try {
              const result = await invoke("browser_workspace", {workspaceId:op.workspace,action:"status"});
              if (valid(op) && recoveryVersion === eventVersion) applyState(result);
            } catch (_) {}
          }
          if (valid(op)) feedback(_t("浏览器操作失败：") + getErrorMessage(error),true);
        }
        return null;
      } finally {if (valid(op)) {pending = Math.max(0,pending - 1);render();}}
    };
    const tail = commandTails.get(op.workspace) || Promise.resolve();
    const result = tail.then(run,run), settled = result.then(() => {},() => {});
    commandTails.set(op.workspace,settled);
    settled.then(() => {if (commandTails.get(op.workspace) === settled) commandTails.delete(op.workspace);});
    return result;
  }
  async function refresh() {
    resetWorkspace();scheduleLayout();
    if (!workspace || !panelVisible()) return;
    if (query) return query;
    const op = context();
    const promise = (async () => {
      await eventsReady;
      if (!valid(op) || !panelVisible()) return;
      const result = await command("status",{},true);
      if (result && valid(op) && panelVisible() && state.supported && !state.tabs.length) {
        await command("new_tab",{},true);
        if (valid(op) && panelVisible()) focusAddress();
      }
    })();
    query = promise;
    try { await promise; } finally {if (query === promise) query = null;}
  }
  function focusAddress() {by("menu").open = false;by("url").focus();by("url").select();}
  function focusPage() {
    const tab = activeTab();
    if (panelVisible() && tab && !blankPage(tab) && !covered(viewport.getBoundingClientRect())) command("focus",{tabId:tab.id},true);
  }
  function openFind() {
    if (!activeTab()) return;
    by("menu").open = false;
    by("find").hidden = false;by("find-text").focus();by("find-text").select();scheduleLayout();
  }
  function find(direction = "next") {
    clearTimeout(findTimer);findTimer = 0;
    if (activeTab()) command("find",{tabId:activeTab().id,text:by("find-text").value,direction},true);
  }
  function closeFind(focus = true) {
    if (activeTab() && !by("find").hidden) command("find",{tabId:activeTab().id,text:""},true);
    resetFind();scheduleLayout();if (focus) viewport.focus();
  }
  async function navigate(event) {
    event.preventDefault();resetWorkspace();
    const op = context();let url;
    try {url = normalizeAddress(by("url").value);} catch (error) {feedback(getErrorMessage(error),true);focusAddress();return;}
    if (!workspace || state.supported !== true) return;
    if (!activeTab()) await command("new_tab",{},true);
    if (!valid(op) || !activeTab()) return;
    closeFind(false);addressDirty = false;by("url").value = url;
    feedback(_t("正在打开网页…"));
    const result = await command("navigate",{tabId:activeTab().id,url},true);
    if (result && valid(op) && panelVisible() && !activeTab()?.error) viewport.focus();
  }
  async function action(name, tabId) {
    resetWorkspace();const tab = activeTab(), op = context();
    if (!workspace || disposed) return;
    if (!name.startsWith("zoom_")) by("menu").open = false;
    if (name === "address") {focusAddress();return;}
    if (name === "status") {await refresh();return;}
    if (name === "find_open") {openFind();return;}
    if (name === "find_close") {closeFind();return;}
    if (name === "find_next" || name === "find_previous") {find(name === "find_next" ? "next" : "previous");return;}
    if (state.supported !== true) return;
    if (name.startsWith("zoom_") && tab) {
      const zoom = name === "zoom_reset" ? 1 : name === "zoom_in" ? zoomLevels.find(level => level > tab.zoom + .001) || 3 : [...zoomLevels].reverse().find(level => level < tab.zoom - .001) || .25;
      await command("zoom",{tabId:tab.id,zoom},true);return;
    }
    if (name === "new_tab") {
      closeFind(false);await command(name,{},true);
      if (valid(op) && panelVisible()) focusAddress();return;
    }
    if (name === "activate_tab" || name === "close_tab") {
      if (!state.tabs.some(item => item.id === tabId)) return;
      const restoreFocus = by("tabs").contains(document.activeElement);
      closeFind(false);await command(name,{tabId},true);
      if (valid(op) && restoreFocus) (tabNodes.get(state.activeTabId)?.firstElementChild || by("url")).focus();
      return;
    }
    if (name === "pick_file") {
      // 系统文件对话框也必须盖在网页之上；直到 IPC 完成才恢复原生可见性。
      fileDialog = true;hideNative();
      try {await command(name,tab ? {tabId:tab.id} : {},true);} finally {if (valid(op)) {fileDialog = false;scheduleLayout();}}
      return;
    }
    if (["back","forward","reload","stop_loading","devtools","open_external","close_workspace"].includes(name)) {
      if (!tab && name !== "close_workspace") return;
      if (["back","forward","reload","close_workspace"].includes(name)) closeFind(false);
      await command(name,tab && name !== "close_workspace" ? {tabId:tab.id} : {},name !== "open_external");
    }
  }
  function applyAutomation(result, name) {
    if (!result || typeof result.running !== "boolean") throw Error(_t("页面工具返回了无效状态。"));
    if (!result.running) throw Error(result.message || _t("浏览器连接已中断，请新建标签页后重试。"));
    if (result.tabId !== activeTab()?.id) throw Error(_t("页面工具返回了无效的标签页状态。"));
    if (name === "read") {by("elements").replaceChildren();by("output").textContent = _t("页面没有可读正文。");}
    if (name === "console") by("output").textContent = _t("当前没有控制台记录。");
    by("title").textContent = String(result.title || result.url || "");
    if (typeof result.screenshot === "string" && result.screenshot) {by("image").src = "data:image/png;base64," + result.screenshot;by("preview").hidden = false;}
    if (typeof result.text === "string") by("output").textContent = result.text;
    if (Array.isArray(result.console)) by("output").textContent = result.console.map(entry => "[" + entry.level + "] " + entry.text).join("\n") || _t("当前没有控制台记录。");
    if (Array.isArray(result.elements)) {
      by("elements").replaceChildren();
      result.elements.slice(0,100).forEach(element => {
        if (!element || !element.selector) return;
        const button = document.createElement("button");button.type = "button";
        button.textContent = (element.tag || _t("元素")) + " · " + (element.text || element.type || element.selector);button.title = element.selector;
        button.addEventListener("click",() => {by("selector").value = element.selector;by("selector").focus();});by("elements").append(button);
      });
    }
  }
  async function automate(name) {
    resetWorkspace();const tab = activeTab();
    if (!workspace || !tab || state.supported !== true || automation || !["read","screenshot","console","click","fill"].includes(name)) return;
    const selector = by("selector").value.trim(), text = by("text").value;
    if ((name === "click" || name === "fill") && !selector) {feedback(_t("请先输入或选择目标元素。"),true);by("selector").focus();return;}
    const op = {...context(),tabId:tab.id,url:tab.url};automation = op;render();feedback(_t("正在运行页面工具…"));
    const live = () => valid(op) && automation === op && activeTab()?.id === op.tabId && activeTab()?.url === op.url;
    const run = async (action, extra = {}) => {
      const result = await invoke("browser_automation",{workspaceId:op.workspace,tabId:op.tabId,action,...extra});
      if (!live()) return null;
      applyAutomation(result,action);return result;
    };
    try {
      await run(name,name === "click" || name === "fill" ? {selector,...(name === "fill" ? {text} : {})} : {});
      if (!live()) return;
      if (name === "click" || name === "fill") {await run("read");if (!live()) return;}
      feedback(_t("页面工具操作完成。"));
    } catch (error) {
      if (live()) {
        // 普通元素错误保留输入和截图；断连后用同一原生工作区的状态恢复控件。
        const version = eventVersion;
        try {const result = await invoke("browser_workspace",{workspaceId:op.workspace,action:"status"});if (valid(op) && version === eventVersion) applyState(result);} catch (_) {}
        if (valid(op) && activeTab()?.id === op.tabId) feedback(_t("页面工具操作失败：") + getErrorMessage(error),true);
        else if (valid(op) && !activeTab()) feedback(_t("页面工具操作失败：") + getErrorMessage(error),true);
      }
    } finally {if (automation === op) {automation = null;render();}}
  }
  function click(event) {
    const button = event.target instanceof Element ? event.target.closest("[data-browser-action],[data-browser-tool]") : null;
    if (!button || button.disabled) return;
    if (button.dataset.browserTool) automate(button.dataset.browserTool);
    else action(button.dataset.browserAction,button.dataset.browserTab);
  }
  function shortcut(name, native = false) {
    if (!panelVisible() || covered(viewport.getBoundingClientRect(),true)) return false;
    const op = context();
    // 先设置主文档目标，再由主窗口线程恢复 Controller 焦点，避免旧视口回调抢回网页。
    const handoff = () => {if (native && valid(op) && panelVisible()) command("focus_toolbar",{},true);};
    if (name === "address") {focusAddress();handoff();}
    else if (name === "find") {openFind();handoff();}
    else if (name === "new_tab") action("new_tab").then(handoff);
    else if (name === "close_tab") {if (activeTab()) action("close_tab",activeTab().id).then(() => {if (native && valid(op)) {focusAddress();handoff();}});}
    else return false;
    return true;
  }
  function keyboard(event) {
    if (!panelVisible() || event.defaultPrevented || event.isComposing || covered(viewport.getBoundingClientRect(),true)) return;
    if (event.key === "Escape") {
      if (by("menu").open) {event.preventDefault();event.stopPropagation();by("menu").open = false;by("menu").querySelector("summary").focus();return;}
      if (!by("find").hidden) {event.preventDefault();event.stopPropagation();closeFind();return;}
    }
    if (event.target === by("find-text") && event.key === "Enter") {event.preventDefault();find(event.shiftKey ? "previous" : "next");return;}
    if (event.target instanceof Element && event.target.closest("#agent-browser-tabs") && ["ArrowLeft","ArrowRight","Home","End"].includes(event.key)) {
      const index = state.tabs.findIndex(tab => tab.id === state.activeTabId);
      const next = event.key === "Home" ? 0 : event.key === "End" ? state.tabs.length - 1 : (index + (event.key === "ArrowRight" ? 1 : -1) + state.tabs.length) % state.tabs.length;
      if (state.tabs[next]) {event.preventDefault();action("activate_tab",state.tabs[next].id);}return;
    }
    if (!(event.ctrlKey || event.metaKey) || event.altKey || covered(viewport.getBoundingClientRect(),true)) return;
    const key = event.key.toLowerCase(), names = {l:"address",f:"find",t:"new_tab",w:"close_tab"};
    if (!event.shiftKey && names[key] && shortcut(names[key])) {event.preventDefault();return;}
    if (key === "r" && !event.shiftKey) {event.preventDefault();action("reload");}
    else if (["+","=","-","_","0"].includes(key)) {event.preventDefault();action(key === "0" ? "zoom_reset" : key === "-" || key === "_" ? "zoom_out" : "zoom_in");}
  }
  function findInput() {clearTimeout(findTimer);findTimer = setTimeout(() => find(),140);}
  function findSubmit(event) {event.preventDefault();find();}
  function addressInput() {addressDirty = true;}
  function outside(event) {
    if (by("menu").open && event.target instanceof Node && !by("menu").contains(event.target)) {by("menu").open = false;scheduleLayout();}
  }
  function visibilityChanged() {
    const changed = resetWorkspace(), visible = panelVisible();
    if (!visible || tools.classList.contains("agent-browser-dragging")) {hideNative();if (!visible) by("menu").open = false;}
    if (visible && (!wasVisible || changed)) refresh();
    wasVisible = visible;scheduleLayout();
  }
  function observeMutation(records) {
    const relevant = records.some(record => {
      const target = record.target;
      if (target instanceof Element && (target === panel || target.contains(panel) || target.matches(overlaySelector) || target.closest("[data-browser-overlay]"))) return true;
      return [...record.addedNodes,...record.removedNodes].some(node => node instanceof Element && (node === panel || node.contains(panel) || node.matches(overlaySelector) || node.querySelector(overlaySelector)));
    });
    if (relevant) visibilityChanged();
  }
  function bind(target, name, fn, options) {target.addEventListener(name,fn,options);cleanups.push(() => target.removeEventListener(name,fn,options));}
  const eventsReady = Promise.all(/** @type {[string, (event: any) => void][]} */ ([
    ["browser-workspace-state",event => {
      const result = event.payload;
      if (disposed || !result || result.workspaceId !== currentWorkspace()) return;
      resetWorkspace();eventVersion++;
      try {applyState(result);} catch (error) {feedback(getErrorMessage(error),true);}
    }],
    ["browser-workspace-shortcut",event => {
      if (!disposed && event.payload?.workspaceId === currentWorkspace()) {resetWorkspace();shortcut(event.payload.action,true);}
    }],
  ]).map(async ([name, handler]) => {
    try {const unlisten = await listen(name,handler);if (disposed) unlisten();else cleanups.push(unlisten);} catch (error) {if (!disposed) feedback(_t("浏览器事件订阅失败：") + getErrorMessage(error),true);}
  }));
  bind(panel,"click",click);bind(by("navigate"),"submit",navigate);bind(by("url"),"input",addressInput);
  bind(by("find"),"submit",findSubmit);bind(by("find-text"),"input",findInput);
  bind(by("menu"),"toggle",scheduleLayout);bind(by("tools"),"toggle",scheduleLayout);
  bind(viewport,"focus",focusPage);
  bind(document,"keydown",keyboard,true);bind(document,"pointerdown",outside,true);
  bind(document,"agent-messages-changed",visibilityChanged);bind(document,"agent-conversation-changed",visibilityChanged);
  bind(document,"visibilitychange",visibilityChanged);bind(document,"scroll",scheduleLayout,true);
  bind(window,"resize",scheduleLayout);bind(window,"pagehide",() => hideNative(workspace,true));
  bind(host,"agent-browser-layout",scheduleLayout);
  bind(document,"transitionend",scheduleLayout,true);bind(document,"animationend",scheduleLayout,true);
  if (window.visualViewport) {bind(window.visualViewport,"resize",scheduleLayout);bind(window.visualViewport,"scroll",scheduleLayout);}
  const resize = new ResizeObserver(scheduleLayout);resize.observe(viewport);resize.observe(tools);resize.observe(host);
  const mutations = new MutationObserver(observeMutation);mutations.observe(document.body,{subtree:true,attributes:true,attributeFilter:["hidden","inert","aria-hidden","style","class","open"],childList:true});
  resetWorkspace();render();scheduleLayout();
  return {
    refresh, visibilityChanged,
    dispose() {
      if (disposed) return;
      hideNative(workspace,true);disposed = true;epoch++;automation = null;pending = 0;
      cancelAnimationFrame(frame);clearTimeout(findTimer);resize.disconnect();mutations.disconnect();
      cleanups.splice(0).forEach(cleanup => cleanup());clearPage(true);tabNodes.clear();by("tabs").replaceChildren();viewport.removeAttribute("aria-labelledby");
    },
  };
}
