// 页签统一控制可见内容；浏览器的宽度与最大化不改变其它工具页尺寸。
import { t as _t } from "../../i18n.js";
import { S } from "./store.js";
import { activateToolsTab } from "./tools.js";
import { loadSessionTools } from "./session_tools.js";
import { bindBrowserPanel } from "./browser.js";

export function bindPluginPanel(host) {
  const tabs = host.querySelector("#agent-tools-tabs");
  if (!tabs) return function() {};
  const tools = host.querySelector("#agent-tools-section"), root = host.querySelector(".agent-root");
  const body = host.querySelector(".agent-body"), sidebar = host.querySelector("#agent-sidebar");
  const browser = bindBrowserPanel(host), widthKey = "admx_agent_browser_width_v1";
  let maximized = false, preferredWidth = null, drag = null;
  try {const saved = Number(localStorage.getItem(widthKey));if (saved >= 240 && saved <= 2400) preferredWidth = saved;} catch (_) {}
  const handle = document.createElement("div");handle.id = "agent-browser-resize";handle.className = "agent-browser-resize";
  handle.setAttribute("role","separator");handle.setAttribute("aria-orientation","vertical");handle.setAttribute("aria-label",_t("调整浏览器宽度"));
  handle.setAttribute("aria-controls","agent-tools-section");handle.tabIndex = 0;handle.hidden = true;
  handle.title = _t("拖动调整宽度；方向键微调，双击恢复默认");tools.prepend(handle);
  const notifyLayout = () => host.dispatchEvent(new CustomEvent("agent-browser-layout"));
  function limits() {
    const total = body.getBoundingClientRect().width;
    const available = Math.max(0,total - sidebar.getBoundingClientRect().width);
    const max = Math.max(0,Math.floor(available - Math.min(320,available * .4)));
    return {min:Math.min(360,max),max,initial:total * .48};
  }
  function size() {
    const browserMode = S.toolsTab === "browser", limit = limits();
    handle.hidden = !browserMode || maximized || innerWidth < 1100;
    if (!browserMode || limit.max <= 0) return;
    const width = Math.round(Math.min(limit.max,Math.max(limit.min,preferredWidth ?? limit.initial)));
    const value = width + "px";
    if (tools.style.getPropertyValue("--agent-browser-width") !== value) tools.style.setProperty("--agent-browser-width",value);
    handle.setAttribute("aria-valuemin",String(limit.min));handle.setAttribute("aria-valuemax",String(limit.max));handle.setAttribute("aria-valuenow",String(width));
    handle.setAttribute("aria-valuetext",width + " " + _t("像素"));notifyLayout();
  }
  function saveWidth() {
    try {if (preferredWidth === null) localStorage.removeItem(widthKey);else localStorage.setItem(widthKey,String(preferredWidth));} catch (_) {}
  }
  function endDrag() {
    if (!drag) return;
    const pointerId = drag.pointerId;drag = null;
    root.classList.remove("agent-browser-resizing");tools.classList.remove("agent-browser-dragging");
    if (handle.hasPointerCapture(pointerId)) handle.releasePointerCapture(pointerId);
    saveWidth();notifyLayout();
  }
  function sync() {
    const tab = S.toolsTab, browserMode = tab === "browser";
    if (!browserMode) endDrag();
    host.querySelector("#agent-tools-list").style.display = tab === "session" || browserMode ? "none" : "";
    host.querySelector("#agent-session-tools").style.display = tab === "session" ? "block" : "none";
    host.querySelector("#agent-browser-panel").hidden = !browserMode;
    host.querySelector("#agent-lsp-autofix-row").style.display = tab === "lsp" ? "flex" : "none";
    host.querySelector("#agent-tools-count").hidden = browserMode || tab === "session";
    tools.classList.toggle("agent-browser-mode",browserMode);
    tools.classList.toggle("agent-browser-maximized",browserMode && maximized);
    tabs.querySelectorAll(".tools-tab").forEach(button => {
      const active = button.getAttribute("data-tab") === tab;
      button.classList.toggle("active",active);button.setAttribute("aria-selected",String(active));button.tabIndex = active ? 0 : -1;
    });
    if (tab === "session") loadSessionTools();
    size();browser.visibilityChanged();
  }
  function click(event) {
    const tab = event.target instanceof Element ? event.target.closest(".tools-tab") : null;
    if (tab && tab.getAttribute("data-tab") !== S.toolsTab) activateToolsTab(tab.getAttribute("data-tab"));
  }
  function keyboard(event) {
    if (!["ArrowLeft","ArrowRight","Home","End"].includes(event.key)) return;
    const buttons = [...tabs.querySelectorAll(".tools-tab")], index = buttons.indexOf(document.activeElement);
    if (index < 0) return;
    event.preventDefault();
    const next = event.key === "Home" ? 0 : event.key === "End" ? buttons.length - 1 : (index + (event.key === "ArrowRight" ? 1 : -1) + buttons.length) % buttons.length;
    buttons[next].click();buttons[next].focus();
  }
  function maximize(event) {
    if (!(event.target instanceof Element) || !event.target.closest('[data-browser-layout="maximize"]')) return;
    endDrag();maximized = !maximized;
    tools.classList.toggle("agent-browser-maximized",maximized);
    const button = host.querySelector("#agent-browser-maximize"), label = maximized ? _t("恢复浏览器宽度") : _t("最大化浏览器");
    button.setAttribute("aria-pressed",String(maximized));button.setAttribute("aria-label",label);button.title = label;
    size();notifyLayout();
  }
  function pointerDown(event) {
    if (event.button !== 0 || handle.hidden || innerWidth < 1100) return;
    event.preventDefault();
    drag = {pointerId:event.pointerId,x:event.clientX,width:tools.getBoundingClientRect().width};
    handle.setPointerCapture(event.pointerId);handle.focus();
    root.classList.add("agent-browser-resizing");tools.classList.add("agent-browser-dragging");notifyLayout();
  }
  function pointerMove(event) {
    if (!drag || drag.pointerId !== event.pointerId) return;
    const limit = limits();preferredWidth = Math.min(limit.max,Math.max(limit.min,drag.width + drag.x - event.clientX));size();
  }
  function resizeKeyboard(event) {
    if (!["ArrowLeft","ArrowRight","Home","End"].includes(event.key)) return;
    event.preventDefault();const limit = limits(), current = tools.getBoundingClientRect().width;
    preferredWidth = event.key === "Home" ? limit.min : event.key === "End" ? limit.max : Math.min(limit.max,Math.max(limit.min,current + (event.key === "ArrowLeft" ? 24 : -24)));
    size();saveWidth();
  }
  function resetWidth() {preferredWidth = null;size();saveWidth();}
  function conversationChanged() {if (S.toolsTab === "session") loadSessionTools();}
  function visibility(event) {if (!event.detail.open) endDrag();size();browser.visibilityChanged();}
  tabs.addEventListener("click",click);tabs.addEventListener("keydown",keyboard);tools.addEventListener("click",maximize);
  handle.addEventListener("pointerdown",pointerDown);handle.addEventListener("pointermove",pointerMove);
  handle.addEventListener("pointerup",endDrag);handle.addEventListener("pointercancel",endDrag);handle.addEventListener("lostpointercapture",endDrag);
  handle.addEventListener("keydown",resizeKeyboard);handle.addEventListener("dblclick",resetWidth);
  window.addEventListener("blur",endDrag);window.addEventListener("resize",size);
  document.addEventListener("agent-tools-tab-activated",sync);
  document.addEventListener("agent-conversation-changed",conversationChanged);
  host.addEventListener("agent-plugins-visibility",visibility);
  const resize = new ResizeObserver(size);resize.observe(body);resize.observe(sidebar);
  sync();
  return function() {
    endDrag();resize.disconnect();browser.dispose();
    tabs.removeEventListener("click",click);tabs.removeEventListener("keydown",keyboard);tools.removeEventListener("click",maximize);
    handle.removeEventListener("pointerdown",pointerDown);handle.removeEventListener("pointermove",pointerMove);
    handle.removeEventListener("pointerup",endDrag);handle.removeEventListener("pointercancel",endDrag);handle.removeEventListener("lostpointercapture",endDrag);
    handle.removeEventListener("keydown",resizeKeyboard);handle.removeEventListener("dblclick",resetWidth);handle.remove();
    window.removeEventListener("blur",endDrag);window.removeEventListener("resize",size);
    document.removeEventListener("agent-tools-tab-activated",sync);
    document.removeEventListener("agent-conversation-changed",conversationChanged);
    host.removeEventListener("agent-plugins-visibility",visibility);
    tools.classList.remove("agent-browser-mode","agent-browser-maximized");tools.style.removeProperty("--agent-browser-width");
  };
}
