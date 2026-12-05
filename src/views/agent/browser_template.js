// 原生网页层只挂在空视口上；截图和页面提取结果仅出现在折叠工具区。
import { t as _t } from "../../i18n.js";

const icon = path => `<svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">${path}</svg>`;
const arrow = icon('<path d="m14 6-6 6 6 6M8 12h12"/>');
const reload = icon('<path d="M20 10a8 8 0 1 0-2 8M20 4v6h-6"/>');
const plus = icon('<path d="M12 5v14M5 12h14"/>');
const close = icon('<path d="m6 6 12 12M6 18 18 6"/>');
const expand = icon('<path d="M9 4H4v5m11-5h5v5M4 15v5h5m11-5v5h-5"/>');

export const browserPanelTemplate = `
<div class="agent-browser-panel" id="agent-browser-panel" role="region" aria-label="${_t("浏览器工作区")}" aria-busy="false" hidden>
  <div class="agent-browser-tabbar">
    <div id="agent-browser-tabs" class="agent-browser-tabs" role="tablist" aria-label="${_t("浏览器标签页")}"></div>
    <button class="agent-browser-icon" type="button" data-browser-action="new_tab" aria-label="${_t("新建标签页")}" title="${_t("新建标签页")} (Ctrl+T)">${plus}</button>
    <button class="agent-browser-icon" id="agent-browser-maximize" type="button" data-browser-layout="maximize" aria-label="${_t("最大化浏览器")}" aria-pressed="false" title="${_t("最大化浏览器")}">${expand}</button>
  </div>
  <div class="agent-browser-toolbar">
    <button class="agent-browser-icon" type="button" data-browser-action="back" aria-label="${_t("后退")}" title="${_t("后退")}">${arrow}</button>
    <button class="agent-browser-icon agent-browser-forward" type="button" data-browser-action="forward" aria-label="${_t("前进")}" title="${_t("前进")}">${arrow}</button>
    <button class="agent-browser-icon" id="agent-browser-reload" type="button" data-browser-action="reload" aria-label="${_t("刷新")}" title="${_t("刷新")} (Ctrl+R)">${reload}</button>
    <form id="agent-browser-navigate" class="agent-browser-url-row" role="search" aria-label="${_t("打开网页")}">
      <input id="agent-browser-url" type="text" inputmode="url" aria-label="${_t("网页地址")}" aria-describedby="agent-browser-feedback" placeholder="${_t("输入网址或 localhost:3000")}" maxlength="8192" autocomplete="off" autocapitalize="off" spellcheck="false">
      <button class="agent-browser-icon" type="submit" aria-label="${_t("打开地址")}" title="${_t("打开地址")}">${icon('<path d="M5 12h14m-6-6 6 6-6 6"/>')}</button>
    </form>
    <details class="agent-browser-menu" id="agent-browser-menu">
      <summary class="agent-browser-icon" aria-label="${_t("浏览器菜单")}" title="${_t("浏览器菜单")}">${icon('<circle cx="5" cy="12" r="1"/><circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/>')}</summary>
      <div class="agent-browser-menu-popup" data-browser-overlay>
        <div class="agent-browser-zoom" role="group" aria-label="${_t("网页缩放")}">
          <span>${_t("缩放")}</span>
          <button type="button" data-browser-action="zoom_out" aria-label="${_t("缩小")}" title="Ctrl+−">−</button>
          <button type="button" data-browser-action="zoom_reset" id="agent-browser-zoom" aria-label="${_t("重置缩放")}" title="Ctrl+0">100%</button>
          <button type="button" data-browser-action="zoom_in" aria-label="${_t("放大")}" title="Ctrl++">＋</button>
        </div>
        <button type="button" data-browser-action="find_open">${_t("在网页中查找")}<kbd>Ctrl+F</kbd></button>
        <button type="button" data-browser-action="pick_file">${_t("打开本地文件")}</button>
        <button type="button" data-browser-action="open_external">${_t("在系统浏览器打开")}</button>
        <button type="button" data-browser-action="devtools">${_t("开发者工具")}</button>
        <button type="button" data-browser-action="close_workspace">${_t("关闭此工作区的全部标签")}</button>
      </div>
    </details>
  </div>
  <form id="agent-browser-find" class="agent-browser-find" aria-label="${_t("在网页中查找")}" hidden>
    <input id="agent-browser-find-text" type="search" placeholder="${_t("查找网页内容")}" aria-label="${_t("查找文字")}" autocomplete="off" maxlength="512">
    <button class="agent-browser-icon" type="button" data-browser-action="find_previous" aria-label="${_t("上一个匹配")}" title="Shift+Enter">↑</button>
    <button class="agent-browser-icon" type="submit" aria-label="${_t("下一个匹配")}" title="Enter">↓</button>
    <button class="agent-browser-icon" type="button" data-browser-action="find_close" aria-label="${_t("关闭查找")}" title="Esc">${close}</button>
  </form>
  <div class="agent-browser-surface">
    <div id="agent-browser-viewport" class="agent-browser-viewport" role="tabpanel" tabindex="0" aria-label="${_t("当前网页，按 Tab 移至浏览器控件")}"></div>
    <div id="agent-browser-start" class="agent-browser-start">
      <div class="agent-browser-start-mark" aria-hidden="true">${icon('<circle cx="12" cy="12" r="9"/><ellipse cx="12" cy="12" rx="4" ry="9"/><path d="M3 12h18"/>')}</div>
      <strong id="agent-browser-start-title">${_t("新标签页")}</strong>
      <p id="agent-browser-start-note">${_t("在上方输入网址，开始浏览。也可以打开本地文件。")}</p>
      <div class="agent-browser-actions">
        <button type="button" data-browser-action="address">${_t("输入网址")} <kbd>Ctrl+L</kbd></button>
        <button type="button" data-browser-action="new_tab" id="agent-browser-empty-new" hidden>${_t("新建标签页")}</button>
        <button type="button" data-browser-action="status" id="agent-browser-retry" hidden>${_t("重试连接")}</button>
      </div>
      <span class="agent-browser-start-hint">${_t("Ctrl+T 新标签 · Ctrl+W 关闭标签")}</span>
    </div>
  </div>
  <div class="agent-browser-status"><span id="agent-browser-state">${_t("未连接")}</span><p id="agent-browser-feedback" class="agent-browser-feedback" role="status" aria-live="polite">${_t("打开浏览器后自动创建空标签页。")}</p></div>
  <details class="agent-browser-tools" id="agent-browser-tools">
    <summary>${_t("页面工具")}<span>${_t("读取 · 截图 · 控制台 · 元素操作")}</span></summary>
    <div class="agent-browser-tool-body">
      <div class="agent-browser-actions">
        <button type="button" data-browser-tool="read" data-browser-live>${_t("读取页面")}</button>
        <button type="button" data-browser-tool="screenshot" data-browser-live>${_t("查看截图")}</button>
        <button type="button" data-browser-tool="console" data-browser-live>${_t("控制台")}</button>
      </div>
      <figure class="agent-browser-preview" id="agent-browser-preview" hidden><img id="agent-browser-image" alt="${_t("页面工具生成的当前网页截图")}"><figcaption id="agent-browser-title"></figcaption></figure>
      <label class="agent-browser-label" for="agent-browser-selector">${_t("目标元素（CSS 选择器）")}</label>
      <input id="agent-browser-selector" class="agent-browser-field" placeholder="#submit 或 input[name=email]" maxlength="1024" spellcheck="false">
      <div class="agent-browser-elements" id="agent-browser-elements" aria-label="${_t("页面可操作元素")}"></div>
      <label class="agent-browser-label" for="agent-browser-text">${_t("填写内容")}</label>
      <textarea id="agent-browser-text" class="agent-browser-field" rows="2" maxlength="16384"></textarea>
      <div class="agent-browser-actions">
        <button type="button" data-browser-tool="click" data-browser-live>${_t("点击元素")}</button>
        <button type="button" data-browser-tool="fill" data-browser-live>${_t("填写元素")}</button>
      </div>
      <pre id="agent-browser-output" class="agent-browser-output" aria-live="polite">${_t("尚未读取页面。")}</pre>
    </div>
  </details>
</div>`;
