// 会话工作台的导航与插件面板；业务控件保留原有事件和状态归属。
import { t as _t } from "../../i18n.js";

/** @param {HTMLElement} host @returns {() => void} */
export function bindAgentLayout(host) {
  /** @param {string} selector @returns {HTMLElement | null} */
  var find = function(selector) { return host.querySelector(selector); };
  var root = find(".agent-root");
  var sidebar = find("#agent-sidebar");
  var sidebarToggle = find("#agent-sidebar-toggle");
  var tools = find("#agent-tools-section");
  var more = find("#agent-composer-extra");
  var moreToggle = find("#agent-composer-more");
  if (!root || !sidebar || !sidebarToggle || !tools || !more || !moreToggle) return function() {};
  var toolsOpener = find("#agent-tools-toggle");
  var storageKey = "admx_agent_sidebar_collapsed_v1";

  function setSidebar(collapsed) {
    root.classList.toggle("agent-sidebar-collapsed", collapsed);
    sidebarToggle.setAttribute("aria-expanded", String(!collapsed));
    var label = collapsed ? _t("展开侧栏") : _t("收起侧栏");
    sidebarToggle.setAttribute("aria-label", label);
    sidebarToggle.setAttribute("title", label);
    try { localStorage.setItem(storageKey, String(collapsed)); } catch (_) {}
  }
  // 窄屏初始收起，用户展开后可直接访问全部目录和会话。
  var collapsed = window.innerWidth <= 560;
  try { var saved = localStorage.getItem(storageKey); if (saved !== null) collapsed = saved === "true"; } catch (_) {}
  setSidebar(collapsed);

  function setTools(open, returnFocus) {
    tools.hidden = !open;
    root.classList.toggle("agent-plugins-open", open);
    host.dispatchEvent(new CustomEvent("agent-plugins-visibility", { detail: { open: open } }));
    host.querySelectorAll("[data-agent-tools-toggle]").forEach(function(btn) { btn.setAttribute("aria-expanded", String(open)); });
    if (!open && returnFocus && toolsOpener) toolsOpener.focus();
  }
  function setMore(open, returnFocus) {
    more.hidden = !open;
    moreToggle.setAttribute("aria-expanded", String(open));
    if (!open && returnFocus) moreToggle.focus();
  }
  function onClick(e) {
    var target = e.target instanceof Element ? e.target : null;
    if (!target) return;
    if (target.closest("#agent-sidebar-toggle")) {
      setSidebar(!root.classList.contains("agent-sidebar-collapsed"));
    } else if (target.closest("[data-agent-tools-toggle]")) {
      toolsOpener = /** @type {HTMLElement} */ (target.closest("[data-agent-tools-toggle]"));
      setMore(false, false);
      var outline = find("#agent-outline-fab.active");
      if (outline) outline.click();
      setTools(tools.hidden, false);
      if (!tools.hidden) find("#agent-tools-close").focus();
    } else if (target.closest("#agent-tools-close")) {
      setTools(false, true);
    } else if (target.closest("#agent-composer-more")) {
      if (window.innerWidth < 1100) setTools(false, false);
      setMore(more.hidden, false);
    } else if (target.closest("#agent-outline-fab")) {
      setTools(false, false);
      setMore(false, false);
    } else if (target.closest("#agent-composer-extra button")) {
      setMore(false, false);
    } else if (window.innerWidth <= 560 && target.closest(".ws-session-item") && !target.closest("button")) {
      setSidebar(true);
    }
  }
  function onOutside(e) {
    var target = e.target instanceof Element ? e.target : null;
    if (!target) return;
    if (window.innerWidth <= 560 && !root.classList.contains("agent-sidebar-collapsed") && !sidebar.contains(target) && !target.closest("#agent-sidebar-toggle")) setSidebar(true);
    if (window.innerWidth < 1100 && !tools.hidden && !tools.contains(target) && !target.closest("[data-agent-tools-toggle]")) setTools(false, false);
    if (!more.hidden && !more.contains(target) && !target.closest("#agent-composer-more")) setMore(false, false);
  }
  function onKeydown(e) {
    if (e.key !== "Escape" || e.defaultPrevented) return;
    if (!more.hidden) setMore(false, more.contains(document.activeElement));
    if (!tools.hidden) setTools(false, tools.contains(document.activeElement));
    if (window.innerWidth <= 560 && !root.classList.contains("agent-sidebar-collapsed")) {
      var sidebarFocused = sidebar.contains(document.activeElement);
      setSidebar(true);
      if (sidebarFocused) sidebarToggle.focus();
    }
  }
  host.addEventListener("click", onClick);
  document.addEventListener("pointerdown", onOutside);
  document.addEventListener("keydown", onKeydown);
  return function() {
    host.removeEventListener("click", onClick);
    document.removeEventListener("pointerdown", onOutside);
    document.removeEventListener("keydown", onKeydown);
  };
}
