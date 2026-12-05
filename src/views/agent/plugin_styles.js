// 复用 Agent 语义色与字体；浏览器按 4/8px 节奏排布，原生视口不参与 CSS 位移动画。
export const pluginStyles = `
  .agent-root .tools-section { position: relative; inset: auto; flex: 0 0 clamp(320px,30vw,420px); width: clamp(320px,30vw,420px); min-width: 0; height: 100%; border: 0; border-left: 1px solid var(--c-border); border-radius: 0; box-shadow: none; display: flex; flex-direction: column; }
  .agent-root .tools-section[hidden], .agent-root .agent-browser-panel [hidden], .agent-root [hidden].agent-browser-panel, .agent-root .agent-browser-resize[hidden] { display: none; }
  .agent-root .tools-header, .agent-root .tools-tabs { flex-shrink: 0; }
  .agent-root .tools-tabs { display: flex; gap: 14px; overflow-x: auto; }
  .agent-root .tools-tab { flex-shrink: 0; }
  .agent-root .tools-list { min-height: 0; flex: 1 1 auto; overflow-y: auto; }
  .agent-root .tools-section.agent-browser-mode { flex-basis: var(--agent-browser-width,48%); width: var(--agent-browser-width,48%); max-width: 100%; overflow: visible; animation: none; }
  .agent-root .tools-section.agent-browser-maximized { position: absolute; inset: 0; z-index: 29; width: 100%; height: 100%; border-left: 0; }
  .agent-root .agent-browser-resize { position: absolute; z-index: 31; top: 0; bottom: 0; left: -5px; width: 10px; cursor: col-resize; touch-action: none; }
  .agent-root .agent-browser-resize::after { content: ''; position: absolute; inset: 0 4px; background: transparent; }
  .agent-root .agent-browser-resize:hover::after, .agent-root .agent-browser-resize:focus-visible::after, .agent-root.agent-browser-resizing .agent-browser-resize::after { background: var(--c-accent); }
  .agent-root.agent-browser-resizing { cursor: col-resize; user-select: none; }
  .agent-root .agent-browser-resize:focus-visible { outline: 2px solid var(--c-accent); outline-offset: -2px; }
  .agent-root .agent-browser-panel { min-width: 0; min-height: 0; display: flex; flex: 1 1 0; flex-direction: column; color: var(--c-text); background: var(--c-bg); font-size: 12px; }
  .agent-root .agent-browser-panel :is(button,input,textarea,summary):focus-visible { outline: 2px solid var(--c-accent); outline-offset: 2px; }
  .agent-root .agent-browser-panel button { font: inherit; cursor: pointer; }
  .agent-root .agent-browser-panel button:disabled { cursor: default; opacity: .42; }
  .agent-root .agent-browser-panel button:active:not(:disabled) { background: var(--agent-blue-soft); color: var(--c-accent); }
  .agent-root .agent-browser-icon { display: inline-flex; align-items: center; justify-content: center; flex: 0 0 32px; width: 32px; height: 32px; min-width: 0; padding: 7px; border: 1px solid transparent; border-radius: 6px; background: transparent; color: var(--c-text-2); list-style: none; cursor: pointer; }
  .agent-root .agent-browser-icon svg { width: 18px; height: 18px; flex-shrink: 0; }
  .agent-root .agent-browser-icon:hover:not(:disabled) { background: var(--c-raise-2); color: var(--c-text-hi); }
  .agent-root .agent-browser-icon[aria-pressed=true] { background: var(--agent-blue-soft); color: var(--c-accent); }
  .agent-root .agent-browser-forward svg { transform: rotate(180deg); }
  .agent-root .agent-browser-tabbar { display: flex; align-items: center; gap: 4px; min-width: 0; flex-shrink: 0; padding: 4px 8px 0; background: var(--c-raise); border-bottom: 1px solid var(--c-border); }
  .agent-root .agent-browser-tabs { display: flex; align-items: stretch; gap: 4px; min-width: 0; flex: 1; overflow-x: auto; padding: 4px 2px; scrollbar-width: thin; }
  .agent-root .agent-browser-tab-item { display: flex; align-items: center; flex: 0 0 156px; max-width: 200px; min-width: 112px; border: 1px solid transparent; border-radius: 8px; color: var(--c-text-3); animation: agent-browser-tab-enter 150ms cubic-bezier(.2,.8,.2,1.1) both; }
  .agent-root .agent-browser-tab-item.active { border-color: var(--c-border); background: var(--c-panel); color: var(--c-text-hi); }
  .agent-root .agent-browser-tab-item:hover { background: var(--c-panel); }
  .agent-root .agent-browser-tab-select { display: flex; align-items: center; gap: 8px; flex: 1; min-width: 0; height: 30px; padding: 4px 0 4px 8px; border: 0; border-radius: 6px; background: transparent; color: inherit; text-align: left; }
  .agent-root .agent-browser-tab-title { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; min-width: 0; }
  .agent-root .agent-browser-tab-indicator { width: 8px; flex: 0 0 8px; height: 8px; border: 1px solid var(--c-text-4); border-radius: 50%; }
  .agent-root .agent-browser-tab-item[aria-busy=true] .agent-browser-tab-indicator { background: var(--c-accent); border-color: var(--c-accent); }
  .agent-root .agent-browser-tab-item[data-error=true] .agent-browser-tab-indicator { background: var(--agent-danger); border-color: var(--agent-danger); }
  .agent-root .agent-browser-tab-close { flex: 0 0 24px; width: 24px; height: 24px; margin: 2px; padding: 0; border: 0; border-radius: 4px; background: transparent; color: var(--c-text-3); font-size: 16px; }
  .agent-root .agent-browser-tab-close:hover { background: var(--c-raise-2); color: var(--c-text-hi); }
  .agent-root .agent-browser-toolbar { display: flex; align-items: center; flex-shrink: 0; gap: 4px; padding: 8px; min-width: 0; border-bottom: 1px solid var(--c-border); background: var(--c-panel); }
  .agent-root .agent-browser-url-row { display: flex; align-items: center; gap: 0; flex: 1; min-width: 0; padding: 0 2px 0 8px; border: 1px solid var(--c-border); border-radius: 8px; background: var(--c-bg); }
  .agent-root .agent-browser-url-row:focus-within { border-color: var(--c-accent); box-shadow: 0 0 0 1px var(--c-accent); }
  .agent-root #agent-browser-url { flex: 1; width: 0; min-width: 0; height: 32px; padding: 4px 0; border: 0; outline: 0; background: transparent; color: var(--c-text); font: inherit; }
  .agent-root #agent-browser-url:focus-visible { outline: 0; }
  .agent-root .agent-browser-menu { position: relative; flex-shrink: 0; }
  .agent-root .agent-browser-menu summary::-webkit-details-marker { display: none; }
  .agent-root .agent-browser-menu-popup { position: absolute; top: calc(100% + 8px); right: 0; z-index: 33; display: flex; flex-direction: column; gap: 4px; width: min(264px,calc(100vw - 24px)); max-height: min(440px,65vh); overflow-y: auto; padding: 8px; border: 1px solid var(--c-border-hi); border-radius: 10px; background: var(--c-panel); box-shadow: var(--agent-popover-shadow); }
  .agent-root .agent-browser-menu-popup > button { display: flex; justify-content: space-between; align-items: center; gap: 8px; width: 100%; padding: 8px; min-height: 36px; border: 0; border-radius: 6px; background: transparent; color: var(--c-text-2); text-align: left; }
  .agent-root .agent-browser-menu-popup > button:hover:not(:disabled) { background: var(--agent-blue-soft); color: var(--c-accent); }
  .agent-root .agent-browser-zoom { display: flex; align-items: center; gap: 4px; padding: 4px 0 8px; border-bottom: 1px solid var(--c-border); }
  .agent-root .agent-browser-zoom > span { flex: 1; padding-left: 8px; color: var(--c-text-3); }
  .agent-root .agent-browser-zoom button { min-width: 32px; height: 30px; padding: 4px; border: 1px solid var(--c-border); border-radius: 6px; background: var(--c-bg); color: var(--c-text); }
  .agent-root #agent-browser-zoom { min-width: 52px; }
  .agent-root .agent-browser-find { display: flex; align-items: center; flex-shrink: 0; min-width: 0; gap: 4px; padding: 4px 8px; border-bottom: 1px solid var(--c-border); background: var(--c-panel); }
  .agent-root #agent-browser-find-text { flex: 1; min-width: 0; width: 0; border: 1px solid var(--c-border); border-radius: 6px; padding: 7px 8px; background: var(--c-bg); color: var(--c-text); font: inherit; }
  .agent-root .agent-browser-surface { position: relative; flex: 1 1 0; min-width: 0; min-height: 0; background: var(--c-bg); }
  .agent-root .agent-browser-viewport { position: absolute; inset: 0; }
  .agent-root .agent-browser-viewport:focus-visible { outline: 2px solid var(--c-accent); outline-offset: -2px; }
  .agent-root .agent-browser-start { position: absolute; inset: 0; display: flex; align-items: center; justify-content: safe center; flex-direction: column; gap: 16px; padding: 24px; overflow-y: auto; text-align: center; background: var(--c-bg); }
  .agent-root .agent-browser-start > * { flex-shrink: 0; }
  .agent-root .agent-browser-start-mark { display: flex; padding: 16px; border: 1px solid var(--agent-blue-line); border-radius: 16px; background: var(--agent-blue-soft); color: var(--c-accent); }
  .agent-root .agent-browser-start-mark svg { width: 32px; height: 32px; }
  .agent-root .agent-browser-start strong { font-size: 18px; font-weight: 600; color: var(--c-text-hi); }
  .agent-root .agent-browser-start p { max-width: 320px; margin: 0; color: var(--c-text-3); line-height: 1.75; overflow-wrap: anywhere; }
  .agent-root .agent-browser-start-hint { color: var(--c-text-4); font-size: 11px; }
  .agent-root .agent-browser-panel kbd { color: var(--c-text-4); font: inherit; font-size: 10px; white-space: nowrap; }
  .agent-root .agent-browser-status { display: flex; align-items: baseline; flex-shrink: 0; gap: 8px; min-width: 0; padding: 6px 12px; border-top: 1px solid var(--c-border); background: var(--c-panel); font-size: 11px; }
  .agent-root #agent-browser-state { flex-shrink: 0; color: var(--c-accent); }
  .agent-root .agent-browser-feedback { flex: 1; min-width: 0; margin: 0; overflow-wrap: anywhere; line-height: 1.6; color: var(--c-text-3); }
  .agent-root .agent-browser-feedback.error { color: var(--agent-danger); }
  .agent-root .agent-browser-tools { flex: 0 1 auto; min-height: 0; border-top: 1px solid var(--c-border); background: var(--c-panel); }
  .agent-root .agent-browser-tools > summary { display: flex; align-items: center; gap: 8px; padding: 10px 12px; min-height: 36px; cursor: pointer; color: var(--c-text-2); list-style: none; }
  .agent-root .agent-browser-tools > summary::before { content: '›'; font-size: 16px; width: 8px; }
  .agent-root .agent-browser-tools[open] > summary::before { transform: rotate(90deg); }
  .agent-root .agent-browser-tools > summary span { color: var(--c-text-4); font-size: 10px; min-width: 0; overflow-wrap: anywhere; }
  .agent-root .agent-browser-tools > summary::-webkit-details-marker { display: none; }
  .agent-root .agent-browser-tool-body { display: flex; flex-direction: column; gap: 8px; max-height: min(340px,38vh); overflow-y: auto; padding: 4px 12px 12px; border-top: 1px solid var(--c-border-soft); }
  .agent-root .agent-browser-actions { display: flex; flex-wrap: wrap; gap: 8px; }
  .agent-root .agent-browser-actions button { min-height: 32px; padding: 6px 10px; border: 1px solid var(--c-border); border-radius: 6px; background: var(--c-panel); color: var(--c-text-2); }
  .agent-root .agent-browser-actions button:hover:not(:disabled) { background: var(--agent-blue-soft); border-color: var(--agent-blue-line); color: var(--c-accent); }
  .agent-root .agent-browser-label { font-size: 11px; color: var(--c-text-3); }
  .agent-root .agent-browser-field { width: 100%; min-width: 0; flex-shrink: 0; border: 1px solid var(--c-border); border-radius: 6px; padding: 8px; background: var(--c-bg); color: var(--c-text); font: inherit; resize: vertical; }
  .agent-root .agent-browser-preview { flex-shrink: 0; margin: 0; padding: 4px; border: 1px solid var(--c-border); border-radius: 8px; background: var(--c-bg); }
  .agent-root .agent-browser-preview img { display: block; width: 100%; max-height: 240px; object-fit: contain; }
  .agent-root .agent-browser-preview figcaption { padding: 6px 4px; color: var(--c-text-3); overflow-wrap: anywhere; }
  .agent-root .agent-browser-elements { display: flex; flex-wrap: wrap; gap: 4px; max-height: 144px; overflow-y: auto; flex-shrink: 0; }
  .agent-root .agent-browser-elements button { max-width: 100%; border: 1px solid var(--c-border); border-radius: 4px; background: var(--c-raise); color: var(--c-text-2); padding: 4px 6px; font-size: 11px; overflow-wrap: anywhere; text-align: left; }
  .agent-root .agent-browser-output { flex-shrink: 0; margin: 0; max-height: 240px; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; font-size: 11px; line-height: 1.65; color: var(--c-text-2); padding: 8px; background: var(--c-bg); border-radius: 6px; }
  @keyframes agent-browser-tab-enter { from { opacity: 0; transform: translateY(3px); } to { opacity: 1; transform: translateY(0); } }
  @media (max-width: 1099px) {
    .agent-root .tools-section { position: absolute; top: 8px; right: 8px; bottom: 8px; z-index: 28; width: min(400px,calc(100% - 16px)); height: auto; border: 1px solid var(--c-border); border-radius: 12px; box-shadow: var(--agent-popover-shadow); }
    .agent-root .tools-section.agent-browser-mode { inset: 0; width: 100%; height: 100%; border: 0; border-radius: 0; }
    .agent-root .agent-browser-resize { display: none; }
  }
  @media (max-width: 420px) {
    .agent-root .agent-browser-toolbar { gap: 0; padding: 4px; }
    .agent-root .agent-browser-toolbar > .agent-browser-icon { flex-basis: 28px; width: 28px; padding: 5px; }
    .agent-root .agent-browser-tabbar { padding-left: 4px; padding-right: 4px; }
    .agent-root .agent-browser-start { padding: 16px; gap: 12px; }
  }
  @media (prefers-reduced-motion: reduce) {
    .agent-root .agent-browser-panel *, .agent-root .tools-section.agent-browser-mode { animation: none; transition: none; }
  }
`;
