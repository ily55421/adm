// Agent 设计稿视觉层：仅作用于 .agent-root，不修改宿主主题或业务 DOM。
// 复用 --c-* 语义变量，让消息 part 的既有内联样式也遵循当前 Agent 配色。
export const redesignStyles = `
  .agent-root {
    --agent-reading-width: 850px;
    --agent-gutter: 32px;
    --agent-answer-inset: 41px;
    --agent-primary: #6e8dff;
    --agent-primary-hover: #829cff;
    --agent-blue-soft: #202d49;
    --agent-blue-line: #394a70;
    --agent-user-bg: #202d4a;
    --agent-user-text: #e5ebff;
    --agent-violet: #9e7eff;
    --agent-violet-rgb: 158,126,255;
    --agent-accent-gradient: linear-gradient(112deg,#62b4ff 0%,#788bff 48%,#b27bff 100%);
    --agent-success: #6dd6a5;
    --agent-success-soft: #1e382f;
    --agent-warning: #f2c477;
    --agent-warning-soft: #3a3022;
    --agent-danger: #ff8f9b;
    --agent-danger-soft: #3e2732;
    --agent-shadow: 0 18px 48px rgba(0,0,0,.32), 0 2px 8px rgba(0,0,0,.2);
    --agent-card-shadow: 0 14px 34px rgba(0,0,0,.18), 0 2px 8px rgba(0,0,0,.12);
    --agent-popover-shadow: 0 22px 60px rgba(0,0,0,.42), 0 0 0 1px rgba(147,166,255,.06);
    --agent-scrim: rgba(8,10,20,.62);
    --c-bg: #11131c;
    --c-bg-deep: #0d1018;
    --c-panel: #191d29;
    --c-panel-2: #202536;
    --c-raise: #252a3a;
    --c-raise-2: #30364a;
    --c-border: #30364a;
    --c-border-soft: #272c3c;
    --c-border-hi: #424963;
    --c-accent: #9bb4ff;
    --c-accent-2: #bac8ff;
    --c-accent-rgb: 155,180,255;
    --c-text: #edf0fa;
    --c-text-hi: #fafaff;
    --c-text-2: #bec6db;
    --c-text-3: #9da7c0;
    --c-text-4: #828da8;
    --c-overlay: rgba(177,191,255,.07);
    --c-overlay-strong: rgba(177,191,255,.14);
    min-width: 0;
    min-height: 0;
    background: var(--c-bg);
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "Microsoft YaHei", sans-serif;
    font-size: 13px;
    -webkit-font-smoothing: antialiased;
    color-scheme: dark;
  }

  html[data-theme="light"] .agent-root {
    --agent-accent-gradient: linear-gradient(112deg,#398df5 0%,#6578f3 52%,#9a66df 100%);
    --agent-blue-soft: #edf4ff;
    --agent-blue-line: #dce8fc;
    --agent-user-bg: #f0f6ff;
    --agent-user-text: #27364d;
    --agent-success: #288653;
    --agent-success-soft: #eaf7f0;
    --agent-warning: #98661e;
    --agent-warning-soft: #fff7e8;
    --agent-danger: #c74c53;
    --agent-danger-soft: #fff1f2;
    --agent-shadow: 0 10px 34px rgba(23,35,58,.055), 0 1px 3px rgba(23,35,58,.04);
    --agent-card-shadow: 0 4px 18px rgba(29,42,64,.035);
    --agent-popover-shadow: 0 12px 36px rgba(23,35,58,.12);
    --agent-scrim: rgba(25,35,50,.18);
    --c-bg: #fbfcfd;
    --c-bg-deep: #f6f7f9;
    --c-panel: #fff;
    --c-panel-2: #fcfdfe;
    --c-raise: #f8f9fb;
    --c-raise-2: #f1f3f6;
    --c-border: #e8ebf0;
    --c-border-soft: #edf0f4;
    --c-border-hi: #dce2ea;
    --c-accent: #3478f6;
    --c-accent-2: #2468e7;
    --c-accent-rgb: 52,120,246;
    --c-text: #202631;
    --c-text-hi: #26303d;
    --c-text-2: #596779;
    --c-text-3: #687385;
    --c-text-4: #7d8796;
    --c-overlay: rgba(43,63,91,.035);
    --c-overlay-strong: rgba(43,63,91,.075);
    color-scheme: light;
  }

  html[data-theme="sepia"] .agent-root {
    --agent-accent-gradient: linear-gradient(112deg,#477fc5 0%,#687dc2 52%,#9875b8 100%);
    --agent-blue-soft: #eaf0fa;
    --agent-blue-line: #d6dfed;
    --agent-user-bg: #eef2fa;
    --agent-user-text: #33445c;
    --agent-success: #47754f;
    --agent-success-soft: #eef2e6;
    --agent-warning: #95641d;
    --agent-warning-soft: #fbefda;
    --agent-danger: #b24d4d;
    --agent-danger-soft: #f9eae6;
    --agent-shadow: 0 10px 34px rgba(63,50,22,.055), 0 1px 3px rgba(63,50,22,.04);
    --agent-card-shadow: 0 4px 18px rgba(63,50,22,.035);
    --agent-popover-shadow: 0 12px 36px rgba(63,50,22,.12);
    --agent-scrim: rgba(65,55,34,.20);
    --c-bg: #fbf7ed;
    --c-bg-deep: #f5efdf;
    --c-panel: #fffdf8;
    --c-panel-2: #fbf8f0;
    --c-raise: #f6f1e6;
    --c-raise-2: #eee8db;
    --c-border: #e4dccb;
    --c-border-soft: #ece5d7;
    --c-border-hi: #d7cebb;
    --c-accent: #346ccc;
    --c-accent-2: #285bb3;
    --c-accent-rgb: 52,108,204;
    --c-text: #42483f;
    --c-text-hi: #303b35;
    --c-text-2: #616859;
    --c-text-3: #6f705f;
    --c-text-4: #7c7c6b;
    --c-overlay: rgba(101,90,40,.04);
    --c-overlay-strong: rgba(101,90,40,.08);
    color-scheme: light;
  }

  .agent-root .agent-body { position: relative; min-width: 0; }
  .agent-root .agent-main { position: relative; min-height: 0; background: var(--c-bg); }
  .agent-root button { font-family: inherit; }
  .agent-root :is(button, summary, [role="button"], [tabindex], input, select, textarea):focus-visible {
    outline: 2px solid var(--c-accent);
    outline-offset: 2px;
  }
  .agent-root button:disabled { opacity: .45; cursor: not-allowed; }
  .agent-root button:active:not(:disabled) { filter: brightness(.96); }
  .agent-root .agent-ui-icon {
    display: inline-block;
    width: 16px;
    height: 16px;
    flex: 0 0 auto;
    vertical-align: middle;
    fill: none;
    stroke: currentColor;
    stroke-width: 1.7;
    stroke-linecap: round;
    stroke-linejoin: round;
    pointer-events: none;
  }

  /* 导航：品牌与标题栏同高，工作区树保留原状态和固定操作占位。 */
  .agent-root .agent-sidebar { width: 264px; background: var(--c-panel); border-right-color: var(--c-border); }
  .agent-root.agent-sidebar-collapsed .agent-sidebar { display: none; }
  .agent-root .agent-brand { display: flex; align-items: center; gap: 10px; height: 66px; flex: 0 0 66px; padding: 0 18px; }
  .agent-root .agent-brand-mark { display: grid; place-items: center; width: 31px; height: 31px; border-radius: 10px; color: #fff; background: linear-gradient(145deg,#5ea0ff,#3478f6); box-shadow: 0 4px 10px rgba(52,120,246,.20); font-size: 15px; font-weight: 750; letter-spacing: -.5px; }
  .agent-root .agent-brand-name { color: var(--c-text-hi); font-size: 16px; font-weight: 700; letter-spacing: -.35px; }
  .agent-root .agent-brand-caption { margin-left: auto; color: var(--c-text-4); font-size: 10px; font-weight: 650; letter-spacing: .11em; }
  .agent-root .agent-new-session-btn { display: flex; align-items: center; gap: 10px; width: calc(100% - 24px); min-height: 42px; margin: 0 12px 12px; padding: 8px 12px; border: 1px solid var(--c-border); border-radius: 11px; background: var(--c-panel); box-shadow: 0 1px 2px rgba(23,35,58,.025); color: var(--c-text); font-size: 13px; font-weight: 600; text-align: left; cursor: pointer; transition: border-color 140ms ease-out, background-color 140ms ease-out, color 140ms ease-out; }
  .agent-root .agent-new-session-btn > .agent-ui-icon { color: var(--c-accent); }
  .agent-root .agent-new-session-btn:hover { color: var(--c-accent); background: var(--agent-blue-soft); border-color: var(--agent-blue-line); }
  .agent-root .ws-tree-header { min-height: 44px; padding: 12px 14px 8px; gap: 7px; }
  .agent-root .ws-tree-title { color: var(--c-text-3); font-size: 11px; font-weight: 650; letter-spacing: .045em; }
  .agent-root .ws-tree-count { display: inline-grid; place-items: center; min-width: 19px; height: 18px; padding: 0 5px; background: var(--c-raise-2); color: var(--c-text-3); font-size: 10px; }
  .agent-root .ws-tree-add-btn { display: inline-grid; place-items: center; width: 28px; height: 28px; padding: 0; border-radius: 8px; }
  .agent-root .ws-tree-add-btn:hover { background: var(--c-raise-2); color: var(--c-text-hi); }
  .agent-root .ws-tree { padding: 0 12px 16px; scrollbar-width: thin; scrollbar-color: var(--c-border-hi) transparent; }
  .agent-root .ws-group { margin-bottom: 8px; animation: agent-redesign-enter 180ms cubic-bezier(.16,1,.3,1) both; }
  .agent-root .ws-group:nth-child(2) { animation-delay: 20ms; }
  .agent-root .ws-group:nth-child(3) { animation-delay: 40ms; }
  .agent-root .ws-row { min-width: 0; min-height: 36px; padding: 7px 8px; border-radius: 8px; gap: 7px; }
  .agent-root .ws-row.active { background: transparent; box-shadow: none; }
  .agent-root .ws-row:hover { background: var(--c-raise); }
  .agent-root .ws-name { font-size: 12px; font-weight: 600; color: var(--c-text-2); }
  .agent-root .ws-row.active .ws-name { font-weight: 650; color: var(--c-text-hi); }
  .agent-root .ws-avatar { width: 21px; height: 21px; border-radius: 7px; font-size: 10px; }
  .agent-root .ws-sessions { margin: 1px 0 5px 23px; padding: 1px 0 2px 9px; border-left-color: var(--c-border-soft); }
  .agent-root .ws-session-item { min-width: 0; min-height: 34px; padding: 7px 8px; border-radius: 8px; }
  .agent-root .ws-session-title { font-size: 12px; color: var(--c-text-2); }
  .agent-root .ws-session-item.current { background: var(--agent-blue-soft); box-shadow: none; }
  .agent-root .ws-session-item.current .ws-session-title { color: var(--c-accent); font-weight: 600; }
  .agent-root .ws-session-dot { width: 6px; height: 6px; }
  .agent-root .ws-session-dot.current { background: var(--c-accent); box-shadow: 0 0 0 3px rgba(var(--c-accent-rgb),.10); }
  .agent-root .ws-action-btn:hover { color: var(--c-text-hi); background: var(--c-overlay-strong); }
  .agent-root .ws-action-btn.danger:hover { color: var(--agent-danger); background: var(--agent-danger-soft); }
  .agent-root .ws-more-btn { padding: 7px 8px; font-size: 11px; }
  .agent-root .ws-empty-hint { padding: 8px; color: var(--c-text-3); font-size: 11px; }
  .agent-root .sidebar-footer { flex-direction: row; gap: 8px; padding: 12px; border-top-color: var(--c-border); }
  .agent-root .settings-btn-sidebar { flex: 1; min-width: 0; width: auto; min-height: 36px; padding: 6px; gap: 6px; border: 1px solid var(--c-border); border-radius: 9px; background: var(--c-panel); font-size: 11px; line-height: 1.4; transition: background-color 140ms ease-out, border-color 140ms ease-out, color 140ms ease-out; }
  .agent-root .settings-btn-sidebar .agent-ui-icon { width: 14px; height: 14px; }
  .agent-root .settings-btn-sidebar:hover { color: var(--c-text-hi); background: var(--c-raise); border-color: var(--c-border-hi); }
  .agent-root .settings-btn-sidebar[aria-expanded="true"] { color: var(--c-accent); border-color: var(--agent-blue-line); background: var(--agent-blue-soft); }

  /* 顶栏：真实工作目录、会话标题、运行状态和现有面板入口。 */
  .agent-root .chat-header { height: 66px; min-height: 66px; flex: 0 0 66px; padding: 0 27px; gap: 13px; background: var(--c-panel); border-bottom-color: var(--c-border); }
  .agent-root .agent-header-context { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 3px; }
  .agent-root .agent-header-workspace { color: var(--c-text-4); font-size: 10px; line-height: 1.4; letter-spacing: .01em; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .agent-root .chat-header-title { flex: none; min-width: 0; color: var(--c-text-hi); font-size: 14px; line-height: 1.5; font-weight: 650; }
  .agent-root .agent-header-actions { display: flex; align-items: center; flex-shrink: 0; gap: 8px; }
  .agent-root .agent-header-state { display: flex; align-items: center; gap: 7px; margin-right: 4px; color: var(--c-text-3); font-size: 11px; white-space: nowrap; }
  .agent-root .chat-header-status { width: 7px; height: 7px; background: var(--agent-success); box-shadow: 0 0 0 3px var(--agent-success-soft); }
  .agent-root .chat-header-status.busy { background: var(--agent-warning); box-shadow: 0 0 0 3px var(--agent-warning-soft); }
  .agent-root .chat-header-status.error { background: var(--agent-danger); box-shadow: 0 0 0 3px var(--agent-danger-soft); }
  .agent-root :is(.agent-icon-btn,.agent-header-btn,.agent-outline-fab) { display: inline-flex; align-items: center; justify-content: center; flex-shrink: 0; gap: 7px; min-height: 33px; border: 1px solid var(--c-border); border-radius: 9px; background: var(--c-panel); color: var(--c-text-2); font-size: 11px; font-weight: 500; line-height: 1.4; cursor: pointer; transition: background-color 140ms ease-out, border-color 140ms ease-out, color 140ms ease-out; }
  .agent-root .agent-icon-btn { width: 32px; padding: 0; }
  .agent-root .agent-header-btn { padding: 0 10px; }
  .agent-root :is(.agent-icon-btn,.agent-header-btn):hover { background: var(--c-raise); color: var(--c-text-hi); border-color: var(--c-border-hi); }
  .agent-root .agent-header-btn[aria-expanded="true"] { background: var(--agent-blue-soft); color: var(--c-accent); border-color: var(--agent-blue-line); }
  .agent-root .agent-outline-fab { position: relative; inset: auto; transform: none; width: auto; height: 33px; padding: 0 10px; border-color: var(--agent-blue-line); background: var(--agent-blue-soft); color: var(--c-accent); box-shadow: none; }
  .agent-root .agent-outline-fab:hover, .agent-root .agent-outline-fab.active { background: var(--agent-blue-soft); color: var(--c-accent); border-color: var(--c-accent); }
  .agent-root .agent-outline-fab .outline-fab-badge { position: static; display: inline-grid; place-items: center; min-width: 17px; height: 17px; padding: 0 4px; background: var(--agent-primary); font-size: 9px; line-height: 1; box-shadow: none; }

  /* 阅读区：轮容器继续独立滚动和折叠，正文 part 保持为 .msg 的直属子节点。 */
  .agent-root .msg-area { min-width: 0; padding: 28px var(--agent-gutter) 20px; gap: 24px; scrollbar-width: thin; scrollbar-color: var(--c-border-hi) transparent; }
  .agent-root .msg-round { box-sizing: border-box; width: min(100%,var(--agent-reading-width)); min-width: 0; margin: 0 auto; padding: 0 4px; gap: 16px; border: 0; border-radius: 0; background: transparent; scrollbar-width: thin; scrollbar-color: var(--c-border-hi) transparent; }
  .agent-root .msg-round-header { min-height: 35px; margin: 0; padding: 8px 2px; gap: 8px; border-radius: 0; border-bottom: 1px solid var(--c-border-soft); background: var(--c-bg); }
  .agent-root .msg-round-header:hover { background: var(--c-raise); }
  .agent-root .msg-round-title { color: var(--c-text-3); font-size: 11px; font-weight: 500; }
  .agent-root .msg-round-chevron { color: var(--c-text-4); font-size: 10px; }
  .agent-root .msg-round-undo { width: 26px; height: 26px; border-radius: 7px; background: var(--c-panel); }
  .agent-root .msg-round-undo:focus-visible { opacity: 1; }
  .agent-root .msg-round-undo-blocked:focus-visible { opacity: .5; }
  .agent-root .msg-round-body { min-width: 0; padding: 4px 0 8px; gap: 24px; }
  .agent-root .msg { min-width: 0; font-size: 14px; line-height: 1.75; overflow-wrap: anywhere; }
  .agent-root .msg.user { width: fit-content; max-width: min(78%,540px); padding: 12px 16px; border: 1px solid var(--agent-blue-line); border-radius: 15px 15px 5px 15px; background: var(--agent-user-bg); color: var(--agent-user-text); box-shadow: 0 2px 5px rgba(40,94,176,.025); font-size: 14px; line-height: 1.7; }
  .agent-root .msg.user .msg-meta { margin: 6px 0 0; text-align: right; color: var(--c-text-3); }
  .agent-root .msg.assistant { position: relative; align-self: stretch; width: 100%; max-width: 100%; padding: 0; border: 0; border-radius: 0; background: transparent; white-space: normal; contain: layout style; }
  .agent-root .agent-message-header { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 8px; min-height: 29px; margin: 0 0 12px var(--agent-answer-inset); white-space: normal; }
  .agent-root .agent-assistant-avatar { position: absolute; top: 0; left: 0; display: grid; place-items: center; width: 29px; height: 29px; border: 1px solid var(--agent-blue-line); border-radius: 10px; background: var(--agent-blue-soft); color: var(--c-accent); }
  .agent-root .agent-assistant-avatar svg { width: 17px; height: 17px; }
  .agent-root .agent-assistant-identity { color: var(--c-text-hi); font-size: 12px; line-height: 1.5; font-weight: 700; }
  .agent-root .agent-assistant-model { max-width: 100%; padding: 3px 7px; border-radius: 20px; background: var(--c-raise-2); color: var(--c-text-3); font-size: 10px; line-height: 1.4; overflow-wrap: anywhere; }
  .agent-root .msg.assistant > :is(.agent-answer-content,.msg-text) { box-sizing: border-box; max-width: calc(100% - var(--agent-answer-inset)); min-width: 0; margin: 0 0 12px var(--agent-answer-inset); padding: 18px 20px; border: 1px solid var(--c-border); border-radius: 4px 15px 15px 15px; background: var(--c-panel-2); color: var(--c-text); box-shadow: var(--agent-card-shadow); }
  .agent-root .msg.assistant > :is(.agent-answer-content,.msg-text):last-child { margin-bottom: 0; }
  .agent-root .agent-answer-content > .decision-card:first-child { margin-top: 0; }
  .agent-root .agent-answer-content > .decision-card:last-child { margin-bottom: 0; }
  .agent-root .msg.assistant > .msg-decision { min-width: 0; max-width: calc(100% - var(--agent-answer-inset)); margin-left: var(--agent-answer-inset); }
  .agent-root .msg.assistant > :is(.msg-reasoning,.msg-tool-call,.msg-tool-result) { min-width: 0; max-width: calc(100% - var(--agent-answer-inset)); margin: 0 0 12px var(--agent-answer-inset); padding: 9px 12px; border: 1px solid var(--c-border); border-radius: 10px; background: var(--c-panel); color: var(--c-text-3); font-size: 11px; line-height: 1.6; }
  .agent-root .msg.assistant > :is(.msg-reasoning,.msg-tool-call,.msg-tool-result):last-child { margin-bottom: 0; }
  .agent-root .msg.assistant > details > summary { padding: 1px 0; overflow-wrap: anywhere; }
  .agent-root .msg-tool-input { overflow-wrap: anywhere; }
  .agent-root .msg.assistant > .msg-finish { margin-left: var(--agent-answer-inset); }
  .agent-root .msg.assistant > .msg-meta { margin: 8px 0 0 var(--agent-answer-inset); color: var(--c-text-4); font-size: 11px; line-height: 1.5; }
  .agent-root .agent-message-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 4px; min-height: 28px; margin: 6px 0 0 var(--agent-answer-inset); }
  .agent-root .agent-message-copy { display: inline-flex; align-items: center; gap: 5px; min-height: 28px; padding: 5px 8px; border: 1px solid transparent; border-radius: 7px; background: transparent; color: var(--c-text-3); font-size: 11px; line-height: 1.4; cursor: pointer; transition: background-color 120ms ease-out, color 120ms ease-out; }
  .agent-root .agent-message-copy svg { width: 13px; height: 13px; flex-shrink: 0; }
  .agent-root :is(.agent-assistant-avatar,.agent-message-copy) svg { stroke-linecap: round; stroke-linejoin: round; }
  .agent-root .agent-message-copy:hover { color: var(--c-text-hi); background: var(--c-raise-2); }
  .agent-root .agent-activity-message { font-size: 12px; }
  .agent-root .agent-answer-skeleton { display: flex; align-items: center; gap: 8px; min-height: 52px; color: var(--c-text-3); font-size: 12px; }
  .agent-root .agent-skeleton-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--c-accent); animation: agent-skeleton-pulse 1.2s ease-in-out infinite; }
  @keyframes agent-skeleton-pulse { 0%, 100% { opacity: .35; transform: scale(.85); } 50% { opacity: 1; transform: scale(1); } }
  .agent-root .agent-markdown { font-size: inherit; line-height: 1.85; }
  .agent-root .agent-markdown :is(h1,h2,h3) { font-weight: 650; letter-spacing: -.02em; }
  .agent-root .agent-markdown p { margin-bottom: 14px; }
  .agent-root .agent-markdown li { margin: 6px 0; }
  .agent-root .agent-markdown li::marker { color: var(--c-accent); }
  .agent-root .agent-answer-content > .agent-markdown > ol { display: grid; gap: 9px; padding: 0; list-style-position: inside; }
  .agent-root .agent-answer-content > .agent-markdown > ol > li { margin: 0; padding: 10px 12px; border: 1px solid var(--c-border-soft); border-radius: 10px; background: var(--c-panel-2); color: var(--c-text-2); line-height: 1.7; }
  .agent-root .agent-answer-content > .agent-markdown > ol > li::marker { color: var(--c-accent); font-size: 11px; font-weight: 700; }
  .agent-root .agent-answer-content > .agent-markdown > ol > li > p:first-child { display: inline; }
  .agent-root .agent-answer-content > .agent-markdown > ol > li > :is(ul,ol) { margin-top: 8px; }
  .agent-root .agent-markdown pre { border-radius: 10px; background: var(--c-bg-deep); }
  .agent-root .agent-markdown pre code { color: var(--c-text-2); }
  .agent-root .agent-markdown img, .agent-root .msg > img { max-width: 100% !important; height: auto; }
  .agent-root .msg.error { border: 1px solid var(--agent-danger); background: var(--agent-danger-soft); color: var(--agent-danger); }
  .agent-root .msg.warn { border: 1px solid var(--agent-warning); background: var(--agent-warning-soft); color: var(--agent-warning); }
  .agent-root .msg.info { border: 1px solid var(--agent-blue-line); background: var(--agent-blue-soft); color: var(--c-accent); }
  .agent-root .working-indicator { width: min(100%,var(--agent-reading-width)); min-width: 0; margin: 0 auto; padding: 12px 0 12px var(--agent-answer-inset); font-size: 12px; animation: agent-redesign-enter 180ms cubic-bezier(.16,1,.3,1); }
  .agent-root .working-indicator-text { min-width: 0; flex-wrap: wrap; }
  .agent-root .working-indicator-dot { width: 6px; height: 6px; box-shadow: none; }

  /* 每轮统计与固定性能底栏保持同一读数层级，不移动其挂载位置。 */
  .agent-root .msg-round-stats { margin: 0 0 0 var(--agent-answer-inset); padding: 11px 2px 14px; gap: 6px; border-top: 1px solid var(--c-border); border-radius: 0; background: transparent; font-size: 11px; }
  .agent-root :is(.msg-round-performance,.msg-round-record) { min-width: 0; gap: 6px 18px; }
  .agent-root .msg-round-performance { font-size: 12px; }
  .agent-root .msg-round-record { font-size: 11px; }
  .agent-root .msg-round-metric { gap: 5px; max-width: 100%; }
  .agent-root .msg-round-metric-label { color: var(--c-text-3); }
  .agent-root .msg-round-metric-value { color: var(--c-text-2); font-variant-numeric: tabular-nums; }
  .agent-root .msg-round-performance .msg-round-metric-value { color: var(--c-text-2); font-weight: 600; }
  .agent-root .msg-round-performance :is([data-metric="ttft"],[data-metric="speed"]) .msg-round-metric-value { color: var(--c-accent); }
  .agent-root .msg-round-collapsed { gap: 0; }
  .agent-root .msg-round-collapsed .msg-round-stats { margin-left: 0; padding: 9px 2px 11px; border-top: 0; }
  .agent-root .todos-panel { box-sizing: border-box; width: min(calc(100% - 2 * var(--agent-gutter)),var(--agent-reading-width)); margin: 0 auto 10px; border: 1px solid var(--c-border); border-radius: 11px; background: var(--c-panel); }
  .agent-root .todos-panel-header { min-height: 37px; padding: 8px 12px; border-radius: 10px; color: var(--c-text-2); font-size: 11px; gap: 8px; }
  .agent-root .todos-panel-header > span:first-child { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; min-width: 0; }
  .agent-root .todos-panel-header:hover { background: var(--c-raise); }
  .agent-root .todos-panel-list { max-height: min(150px,22vh); padding: 0 12px 10px; }
  .agent-root .todo-item { gap: 8px; padding: 4px 0; }
  .agent-root .todo-item-text { min-width: 0; overflow-wrap: anywhere; }
  .agent-root .todo-item.completed .todo-item-icon { color: var(--agent-success); }
  .agent-root .todo-item.in_progress { color: var(--agent-warning); }

  /* 输入卡：控件按实际可用宽度换行，发送和停止始终占用自己的布局空间。 */
  .agent-root .agent-composer-dock { box-sizing: border-box; width: min(calc(100% - 2 * var(--agent-gutter)),var(--agent-reading-width)); min-width: 0; margin: 0 auto 10px; padding-left: var(--agent-answer-inset); flex-shrink: 0; }
  .agent-root .input-area { position: relative; width: 100%; margin: 0; border: 1px solid var(--c-border-hi); border-radius: 15px; background: var(--c-panel); box-shadow: var(--agent-shadow); transition: border-color 150ms ease-out, box-shadow 150ms ease-out; }
  .agent-root .input-area:focus-within { border-color: #8fb5fb; box-shadow: 0 0 0 3px rgba(52,120,246,.08), var(--agent-shadow); }
  .agent-root .input-area.drag-over { background: var(--agent-blue-soft); border-color: var(--c-accent); }
  .agent-root .input-textarea { min-height: 64px; max-height: min(200px,28vh); padding: 16px 17px 8px; color: var(--c-text); font-size: 13px; line-height: 1.6; }
  .agent-root .input-textarea::placeholder { color: var(--c-text-4); }
  .agent-root .input-textarea:focus-visible { outline: 0; }
  .agent-root .agent-input-toolbar { min-width: 0; padding: 2px 9px 9px; gap: 5px 6px; border-top: 0; flex-wrap: wrap; }
  .agent-root .agent-composer-settings { display: flex; align-items: center; flex-wrap: wrap; flex: 0 1 auto; gap: 2px; min-width: 0; max-width: 100%; }
  .agent-root :is(.toolbar-model-selector,.toolbar-reasoning-selector,.toolbar-decision-selector,.toolbar-skill-selector) { position: static; min-width: 0; max-width: 100%; }
  .agent-root .model-current { min-width: 0; max-width: 100%; min-height: 30px; padding: 4px 8px; gap: 6px; border: 1px solid transparent; border-radius: 8px; background: transparent; color: var(--c-text-3); font-size: 11px; line-height: 1.4; transition: border-color 120ms ease-out, background-color 120ms ease-out, color 120ms ease-out; }
  .agent-root .model-current:hover:not(:disabled) { background: var(--c-raise); border-color: var(--c-border); color: var(--c-text-hi); }
  .agent-root .toolbar-model-selector .model-current { color: var(--c-text-2); font-weight: 650; }
  .agent-root #agent-model-name { max-width: 190px; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .agent-root #agent-skill-name { max-width: 140px; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .agent-root .agent-model-gem { display: inline-grid; place-items: center; width: 18px; height: 18px; flex-shrink: 0; border-radius: 6px; color: var(--c-accent); background: var(--agent-blue-soft); }
  .agent-root .agent-model-gem .agent-ui-icon { width: 12px; height: 12px; }
  .agent-root :is(.reasoning-icon,.decision-mode-icon,.toolbar-skill-icon,.compact-icon,.wx-icon) { display: inline-flex; align-items: center; justify-content: center; flex-shrink: 0; }
  .agent-root .reasoning-icon { color: #aa89de; }
  .agent-root .decision-mode-icon { color: var(--c-accent); }
  .agent-root .toolbar-skill-icon { color: var(--agent-success); }
  .agent-root .model-current .agent-ui-icon { width: 13px; height: 13px; }
  .agent-root .dropdown-arrow { display: inline-flex; flex-shrink: 0; color: var(--c-text-4); }
  .agent-root .dropdown-arrow .agent-ui-icon { width: 11px; height: 11px; }
  .agent-root :is(.toolbar-skill-btn.has-skill,.toolbar-decision-mode-btn.on) { border-color: var(--agent-blue-line); background: var(--agent-blue-soft); color: var(--c-accent); }
  .agent-root .agent-composer-more { position: relative; flex: 0 0 auto; }
  .agent-root #agent-composer-more { width: 30px; min-height: 30px; padding: 0; border-color: transparent; border-radius: 8px; background: transparent; color: var(--c-text-3); }
  .agent-root #agent-composer-more:is(:hover,[aria-expanded="true"]) { background: var(--c-raise); border-color: var(--c-border); color: var(--c-text-hi); }
  .agent-root .toolbar-actions { flex: 0 0 auto; margin-left: auto; min-width: 0; gap: 6px; }
  .agent-root .toolbar-attach-btn { width: 30px; height: 32px; border: 1px solid transparent; border-radius: 8px; background: transparent; color: var(--c-text-3); transition: border-color 120ms ease-out, background-color 120ms ease-out, color 120ms ease-out; }
  .agent-root .toolbar-attach-btn:hover { color: var(--c-text-hi); border-color: var(--c-border); background: var(--c-raise); }
  .agent-root :is(.toolbar-send-btn,.toolbar-stop-btn) { min-height: 32px; padding: 6px 12px; border-radius: 9px; font-size: 11px; font-weight: 600; line-height: 1.4; gap: 7px; transition: background-color 120ms ease-out, border-color 120ms ease-out, box-shadow 120ms ease-out; }
  .agent-root .toolbar-send-btn { background: var(--agent-primary); color: #fff; box-shadow: 0 3px 8px rgba(52,120,246,.17); }
  .agent-root .toolbar-send-btn:hover:not(:disabled) { background: var(--agent-primary-hover); }
  .agent-root .toolbar-send-btn:disabled { background: var(--agent-primary); box-shadow: none; }
  .agent-root .toolbar-stop-btn, .agent-root .toolbar-send-btn.cancel { border: 1px solid var(--agent-danger); background: var(--agent-danger-soft); color: var(--agent-danger); box-shadow: none; }
  .agent-root .toolbar-stop-btn:hover, .agent-root .toolbar-send-btn.cancel:hover { background: var(--agent-danger-soft); color: var(--agent-danger); border-color: var(--agent-danger); box-shadow: 0 0 0 2px var(--agent-danger-soft); }
  .agent-root .agent-composer-footer { display: flex; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 4px 16px; min-height: 24px; padding: 8px 3px 0; color: var(--c-text-3); font-size: 11px; line-height: 1.7; }
  .agent-root .agent-performance-metrics { display: flex; align-items: center; flex: 1 1 340px; flex-wrap: wrap; gap: 4px 14px; min-width: 0; font-variant-numeric: tabular-nums; }
  .agent-root .agent-performance-metric { display: inline-flex; align-items: center; flex: 0 1 auto; flex-wrap: wrap; gap: 4px; max-width: 100%; min-width: 0; white-space: normal; }
  .agent-root .agent-performance-metric svg { width: 12px; height: 12px; flex-shrink: 0; fill: none; stroke: currentColor; stroke-width: 1.6; stroke-linecap: round; stroke-linejoin: round; }
  .agent-root .agent-performance-metric .msg-round-metric-value { color: var(--c-text-2); white-space: normal; overflow-wrap: anywhere; }
  .agent-root .agent-performance-metric:is([data-metric="ttft"],[data-metric="speed"]) .msg-round-metric-value { color: var(--c-accent); }
  .agent-root .toolbar-context-usage { flex: 0 1 auto; flex-wrap: wrap; gap: 3px; min-width: 0; margin-left: auto; padding: 0; background: transparent; color: var(--c-text-3); font-family: inherit; font-size: 11px; white-space: normal; }
  .agent-root .agent-context-label { margin-right: 3px; }
  .agent-root .toolbar-context-usage.warning { color: var(--agent-warning); }
  .agent-root .toolbar-context-usage.danger { color: var(--agent-danger); }
  .agent-root .attach-preview-area { min-width: 0; padding: 4px 12px 8px; gap: 8px; }
  .agent-root .attach-preview-item { max-width: min(220px,100%); background: var(--c-raise); border-color: var(--c-border); border-radius: 9px; }
  .agent-root .attach-preview-item .attach-name { min-width: 0; }

  /* 浮层：保留原 show/hidden 状态与 ID，关闭入口固定在面板头部。 */
  .agent-root .tools-section { position: absolute; top: 78px; right: 16px; bottom: 16px; z-index: 20; width: min(360px,calc(100% - 32px)); height: auto; border: 1px solid var(--c-border); border-radius: 14px; background: var(--c-panel); box-shadow: var(--agent-popover-shadow); overflow: hidden; }
  .agent-root .tools-section[hidden], .agent-root .agent-composer-extra[hidden] { display: none; }
  .agent-root .tools-section:not([hidden]) { animation: agent-redesign-enter 180ms cubic-bezier(.16,1,.3,1); }
  .agent-root .tools-header { min-height: 56px; padding: 12px 14px; gap: 8px; color: var(--c-text-hi); font-size: 12px; font-weight: 650; text-transform: none; letter-spacing: 0; border-bottom-color: var(--c-border); }
  .agent-root .tools-header-right { min-width: 0; gap: 7px; }
  .agent-root .tools-count { font-size: 10px; color: var(--c-text-3); }
  .agent-root .tools-add-btn { min-height: 26px; padding: 3px 7px; border-radius: 7px; color: var(--c-text-2); transition: border-color 120ms ease-out, color 120ms ease-out; }
  .agent-root .tools-tabs { padding: 0 12px; gap: 8px; border-bottom-color: var(--c-border); }
  .agent-root .tools-tab { padding: 11px 0; background: transparent; border-top: 0; border-left: 0; border-right: 0; color: var(--c-text-3); font-family: inherit; font-size: 11px; transition: border-color 120ms ease-out, color 120ms ease-out; }
  .agent-root .tools-tab.active { color: var(--c-accent); font-weight: 650; }
  .agent-root .tool-item { min-width: 0; padding: 11px 14px; gap: 8px; font-size: 12px; }
  .agent-root .tool-name { min-width: 0; }
  .agent-root .tool-status { background: var(--c-raise); }
  .agent-root .tool-status.green, .agent-root .tool-dot.green { color: var(--agent-success); }
  .agent-root .tool-dot.green { background: var(--agent-success); }
  .agent-root .tool-edit-hint { font-size: 10px; }
  .agent-root .tool-item:focus-within .tool-edit-hint { opacity: 1; }
  .agent-root .agent-outline-panel { top: 12px; right: 16px; bottom: 16px; width: min(320px,calc(100% - 32px)); border-color: var(--c-border); border-radius: 14px; background: var(--c-panel); box-shadow: var(--agent-popover-shadow); animation: agent-redesign-enter 180ms cubic-bezier(.16,1,.3,1); }
  .agent-root .agent-outline-header { min-height: 52px; padding: 10px 12px; border-bottom-color: var(--c-border); }
  .agent-root .agent-outline-title { color: var(--c-text-hi); font-size: 12px; }
  .agent-root .agent-outline-count { margin-left: 3px; color: var(--c-text-3); background: var(--c-raise-2); }
  .agent-root .agent-outline-close { display: inline-grid; place-items: center; width: 30px; height: 30px; flex-shrink: 0; padding: 0; border-radius: 8px; }
  .agent-root .agent-outline-close:hover { background: var(--c-raise); color: var(--c-text-hi); }
  .agent-root .outline-item { padding: 10px 12px 10px 0; border-bottom-color: var(--c-border-soft); }
  .agent-root .outline-item.active { background: var(--agent-blue-soft); }
  .agent-root .outline-item-body { gap: 4px; }
  .agent-root .outline-item-meta { color: var(--c-text-3); }
  .agent-root .outline-item-title { color: var(--c-text-2); font-size: 12px; line-height: 1.6; }
  .agent-root .outline-item.active .outline-item-title { color: var(--c-accent); }
  .agent-root .agent-composer-extra { position: absolute; bottom: calc(100% + 10px); right: 0; z-index: 30; width: 210px; max-width: calc(100vw - 32px); padding: 6px; display: flex; flex-direction: column; gap: 3px; border: 1px solid var(--c-border); border-radius: 11px; background: var(--c-panel); box-shadow: var(--agent-popover-shadow); }
  .agent-root .agent-composer-extra:not([hidden]) { animation: agent-redesign-enter 160ms cubic-bezier(.16,1,.3,1); }
  .agent-root .agent-composer-extra button { justify-content: flex-start; width: 100%; min-height: 36px; padding: 8px 10px; gap: 9px; border: 0; border-radius: 7px; background: transparent; color: var(--c-text-2); font-size: 12px; transition: background-color 120ms ease-out, color 120ms ease-out; }
  .agent-root .agent-composer-extra button:hover:not(:disabled) { background: var(--c-raise); color: var(--c-text-hi); }
  .agent-root .agent-composer-extra .compact-text { font-size: 12px; }
  .agent-root .agent-composer-extra .toolbar-wx-btn.on { background: var(--agent-success-soft); color: var(--agent-success); }
  .agent-root .agent-composer-extra .toolbar-compact-btn.compacting { background: var(--agent-blue-soft); color: var(--c-accent); }
  .agent-root .model-dropdown { left: 9px; right: auto; bottom: 100%; margin-bottom: 8px; min-width: min(180px,calc(100% - 18px)); max-width: min(460px,calc(100% - 18px)); max-height: min(320px,45vh); border-color: var(--c-border); border-radius: 11px; background: var(--c-panel); box-shadow: var(--agent-popover-shadow); }
  .agent-root #agent-model-dropdown { max-width: min(460px,calc(100% - 18px)); }
  .agent-root .model-dropdown.show { animation: agent-redesign-enter 160ms cubic-bezier(.16,1,.3,1); }
  .agent-root .reasoning-dropdown { min-width: 130px; }
  .agent-root #agent-skill-dropdown { width: 320px; }
  .agent-root .model-item { padding: 9px 12px; font-size: 12px; }
  .agent-root .model-item:hover, .agent-root .model-item.selected { background: var(--agent-blue-soft); color: var(--c-accent); }
  .agent-root .skill-dropdown-header { padding: 10px 12px; background: var(--c-panel); border-bottom-color: var(--c-border); }
  .agent-root .skill-item { padding: 10px 12px; }
  .agent-root .skill-item-source.global { color: var(--agent-success); background: var(--agent-success-soft); }
  .agent-root .skill-item-source.project { color: var(--c-accent); background: var(--agent-blue-soft); }
  .agent-root .agent-ws-menu { background: var(--c-panel); border-color: var(--c-border); box-shadow: var(--agent-popover-shadow); }
  .agent-root .scroll-bottom-btn { width: 34px; height: 34px; border: 1px solid var(--c-border); background: var(--c-panel); color: var(--c-text-2); box-shadow: var(--agent-shadow); }
  .agent-root .scroll-bottom-btn:hover { background: var(--agent-blue-soft); color: var(--c-accent); }

  .agent-root .agent-status-bar { min-height: 27px; padding: 4px 20px; gap: 14px; background: var(--c-panel); border-top-color: var(--c-border); color: var(--c-text-3); font-size: 10px; }
  .agent-root .agent-status-bar .status-item { min-width: 0; padding: 0; }
  .agent-root .agent-status-bar .status-separator, .agent-root #agent-status-workdir, .agent-root #agent-status-tokens { display: none; }
  .agent-root #agent-status-toolcalls { margin-left: auto; }
  .agent-root .status-state-dot.ready { background: var(--agent-success); }
  .agent-root .status-state-dot.busy { background: var(--agent-warning); }
  .agent-root .status-state-dot.error { background: var(--agent-danger); }
  .agent-root .empty-state { align-items: flex-start; justify-content: center; box-sizing: border-box; width: min(100%,var(--agent-reading-width)); margin: auto; padding: 32px var(--agent-answer-inset); gap: 16px; }
  .agent-root .empty-state-icon { display: grid; place-items: center; width: 44px; height: 44px; border: 1px solid var(--agent-blue-line); border-radius: 14px; background: var(--agent-blue-soft); color: var(--c-accent); font-size: 20px; font-weight: 700; }
  .agent-root .empty-state-text { color: var(--c-text-hi); font-size: 24px; font-weight: 600; line-height: 1.5; letter-spacing: -.5px; }
  .agent-root .agent-empty-description { max-width: 400px; color: var(--c-text-3); font-size: 13px; line-height: 1.8; }
  .agent-root .skeleton-line { background-image: linear-gradient(90deg,var(--c-raise) 0%,var(--c-raise-2) 50%,var(--c-raise) 100%); }
  .agent-root .skeleton-conv-item { padding: 12px 8px; border: 0; }
  .agent-root :is(.loading-spinner,.agent-loading-spinner,.agent-init-progress-spinner,.ws-session-dot.running,.skill-dropdown-refresh.loading) { animation-timing-function: cubic-bezier(.45,0,.55,1); }

  /* 模板内的设置/记忆/MCP 弹窗也置于 Agent 容器，主题变量不会泄漏到其它页面。 */
  .agent-root :is(.settings-overlay,.add-model-overlay,.permission-overlay) { background: var(--agent-scrim); padding: 16px; }
  .agent-root :is(.settings-modal,.permission-modal) { max-width: 100%; border-color: var(--c-border); border-radius: 15px; box-shadow: var(--agent-popover-shadow); }
  .agent-root :is(.settings-header,.permission-header) { min-height: 58px; padding: 14px 20px; }
  .agent-root .settings-title { font-size: 15px; font-weight: 650; }
  .agent-root .settings-close { display: inline-grid; place-items: center; width: 30px; height: 30px; padding: 0; border-radius: 8px; }
  .agent-root .settings-close:hover { background: var(--c-raise); color: var(--c-text-hi); }
  .agent-root .settings-body { padding: 20px; }
  .agent-root .param-input { min-width: 0; }
  .agent-root .param-desc { color: var(--c-text-3); line-height: 1.6; }
  .agent-root .settings-btn { transition: background-color 120ms ease-out, color 120ms ease-out; }
  .agent-root .settings-btn-primary { background: var(--agent-primary); color: #fff; }
  .agent-root .settings-btn-primary:hover { background: var(--agent-primary-hover); }

  @keyframes agent-redesign-enter {
    from { opacity: 0; transform: translateY(5px); }
    to { opacity: 1; transform: translateY(0); }
  }

  @media (max-width: 1023px) {
    .agent-root { --agent-gutter: 20px; --agent-answer-inset: 32px; }
    .agent-root .agent-sidebar { width: 232px; }
    .agent-root .chat-header { padding: 0 17px; gap: 11px; }
    .agent-root .agent-header-state { margin-right: 0; }
    .agent-root .agent-header-btn-label { display: none; }
    .agent-root #agent-tools-toggle { width: 33px; padding: 0; }
    .agent-root .msg-area { padding-top: 22px; }
    .agent-root .agent-assistant-avatar { width: 25px; height: 25px; border-radius: 8px; }
    .agent-root .agent-assistant-avatar svg { width: 15px; height: 15px; }
    .agent-root .agent-message-header { min-height: 25px; }
    .agent-root .agent-composer-dock { padding-left: 0; }
    .agent-root .agent-performance-metrics { column-gap: 11px; }
  }
  @media (max-width: 760px) {
    .agent-root { --agent-gutter: 16px; --agent-answer-inset: 0px; }
    .agent-root .agent-sidebar { width: 208px; }
    .agent-root .chat-header { padding: 0 12px; gap: 10px; }
    .agent-root .agent-header-state { display: none; }
    .agent-root .agent-header-actions { gap: 5px; }
    .agent-root .chat-header-title { font-size: 13px; }
    .agent-root .agent-outline-fab { padding: 0 8px; gap: 5px; }
    .agent-root .agent-brand { padding: 0 14px; }
    .agent-root .agent-brand-caption { font-size: 9px; }
    .agent-root .sidebar-footer { flex-direction: column; gap: 6px; }
    .agent-root .settings-btn-sidebar { justify-content: flex-start; padding: 8px 10px; }
    .agent-root .msg-area { padding-top: 18px; padding-bottom: 16px; gap: 18px; }
    .agent-root .msg-round { gap: 14px; padding: 0 2px; }
    .agent-root .msg-round-body { gap: 20px; }
    .agent-root .msg.user { max-width: 88%; padding: 10px 14px; font-size: 13px; }
    .agent-root .agent-message-header { gap: 6px; margin-bottom: 10px; }
    .agent-root .agent-assistant-avatar { position: static; width: 25px; height: 25px; }
    .agent-root .agent-assistant-identity { font-size: 11px; }
    .agent-root .agent-assistant-model { font-size: 9px; }
    .agent-root .msg.assistant > :is(.agent-answer-content,.msg-text) { padding: 15px 14px; border-radius: 4px 13px 13px 13px; }
    .agent-root .msg-round-stats { gap: 5px; padding: 10px 0; }
    .agent-root :is(.msg-round-performance,.msg-round-record) { gap: 5px 12px; }
    .agent-root .msg-round-metric { flex-wrap: wrap; gap: 3px; }
    .agent-root .input-area { border-radius: 13px; }
    .agent-root .input-textarea { min-height: 58px; padding: 13px 13px 7px; }
    .agent-root .agent-input-toolbar { padding: 2px 7px 8px; gap: 5px; }
    .agent-root .agent-composer-settings { gap: 2px; flex: 1 1 100%; }
    .agent-root .model-current { padding: 4px 6px; font-size: 10px; gap: 4px; }
    .agent-root #agent-model-name { max-width: 160px; }
    .agent-root .agent-performance-metrics { gap: 4px 10px; }
    .agent-root .agent-composer-footer { gap: 3px 10px; font-size: 10px; }
    .agent-root .agent-context-label { margin-right: 1px; }
    .agent-root .agent-composer-extra { left: 0; right: auto; }
    .agent-root .tools-section { right: 12px; bottom: 12px; width: min(360px,calc(100% - 24px)); }
    .agent-root .agent-outline-panel { right: 12px; bottom: 12px; width: min(320px,calc(100% - 24px)); }
    .agent-root .agent-status-bar { padding: 4px 12px; gap: 10px; }
    .agent-root .empty-state { padding: 24px 8px; }
    .agent-root .empty-state-text { font-size: 22px; }
    .agent-root .settings-body { padding: 16px; }
    .agent-root .param-label { width: 84px; font-size: 12px; }
  }
  @media (max-width: 560px) {
    .agent-root { --agent-gutter: 14px; }
    .agent-root .agent-sidebar { position: absolute; top: 0; bottom: 0; left: 0; z-index: 25; width: min(264px,calc(100% - 64px)); box-shadow: 10px 0 30px rgba(0,0,0,.16); }
    .agent-root:not(.agent-sidebar-collapsed) .agent-main::after { content: ""; position: absolute; inset: 0; z-index: 24; background: var(--agent-scrim); pointer-events: none; }
    .agent-root:not(.agent-sidebar-collapsed) #agent-sidebar-toggle { position: absolute; top: 16px; left: calc(min(264px,calc(100vw - 64px)) + 8px); z-index: 26; margin: 0; box-shadow: var(--agent-shadow); }
    .agent-root .agent-outline-fab { min-width: 32px; padding: 0 6px; }
    .agent-root .agent-outline-label { display: none; }
    .agent-root .sidebar-footer { flex-direction: row; }
    .agent-root .settings-btn-sidebar { justify-content: center; padding: 6px; }
    .agent-root .agent-composer-extra { width: 210px; }
    .agent-root .model-dropdown { min-width: 150px; }
    .agent-root .reasoning-dropdown { min-width: 130px; }
    .agent-root .agent-status-bar { gap: 9px; font-size: 9px; }
    .agent-root :is(.settings-header,.permission-header) { padding: 12px 16px; }
  }
  /* Midnight Aurora：提升深色工作台的氛围、材质和重点状态，不改变布局/DOM。 */
  .agent-root .agent-main {
    background: radial-gradient(ellipse at 78% -8%,rgba(var(--c-accent-rgb),.13),transparent 38%),radial-gradient(ellipse at 16% 72%,rgba(var(--agent-violet-rgb),.055),transparent 34%),var(--c-bg);
  }
  .agent-root .agent-sidebar {
    position: relative;
    z-index: 1;
    background: linear-gradient(180deg,color-mix(in srgb,var(--c-panel) 94%,var(--c-accent)) 0%,var(--c-panel) 32%);
    box-shadow: 10px 0 36px rgba(0,0,0,.08);
  }
  .agent-root .agent-brand-mark {
    width: 34px;
    height: 34px;
    border-radius: 11px;
    background: var(--agent-accent-gradient);
    box-shadow: 0 6px 18px rgba(var(--c-accent-rgb),.28);
  }
  .agent-root .agent-new-session-btn {
    border-color: color-mix(in srgb,var(--c-border) 72%,var(--c-accent));
    background: linear-gradient(105deg,rgba(var(--c-accent-rgb),.07),transparent 72%),var(--c-panel);
    box-shadow: 0 6px 18px rgba(0,0,0,.08);
  }
  .agent-root .agent-new-session-btn:hover {
    background: linear-gradient(105deg,rgba(var(--c-accent-rgb),.16),rgba(var(--agent-violet-rgb),.09)),var(--c-panel);
    border-color: rgba(var(--c-accent-rgb),.38);
    box-shadow: 0 8px 22px rgba(var(--c-accent-rgb),.12);
  }
  .agent-root .ws-session-item.current {
    border: 1px solid rgba(var(--c-accent-rgb),.2);
    background: linear-gradient(105deg,rgba(var(--c-accent-rgb),.18),rgba(var(--agent-violet-rgb),.11));
    box-shadow: inset 2px 0 0 var(--c-accent),0 5px 18px rgba(var(--c-accent-rgb),.07);
  }
  .agent-root .ws-session-item.current .ws-session-title { color: var(--c-accent-2); font-weight: 650; }
  .agent-root .chat-header {
    position: relative;
    isolation: isolate;
    background: color-mix(in srgb,var(--c-panel) 90%,transparent);
    backdrop-filter: blur(18px) saturate(130%);
    border-bottom-color: transparent;
  }
  .agent-root .chat-header::after {
    content: "";
    position: absolute;
    z-index: 1;
    right: 0;
    bottom: 0;
    left: 0;
    height: 1px;
    background: linear-gradient(90deg,transparent,rgba(var(--c-accent-rgb),.42),rgba(var(--agent-violet-rgb),.36),transparent);
    pointer-events: none;
  }
  .agent-root .msg.user {
    border: 1px solid rgba(var(--c-accent-rgb),.28);
    border-radius: 17px 17px 6px 17px;
    background: linear-gradient(132deg,rgba(var(--c-accent-rgb),.22),rgba(var(--agent-violet-rgb),.16)),var(--agent-user-bg);
    box-shadow: 0 8px 24px rgba(var(--c-accent-rgb),.09),inset 0 1px rgba(255,255,255,.08);
  }
  .agent-root .agent-assistant-avatar {
    border-color: rgba(var(--c-accent-rgb),.32);
    background: linear-gradient(145deg,rgba(var(--c-accent-rgb),.22),rgba(var(--agent-violet-rgb),.16));
    box-shadow: 0 5px 16px rgba(var(--c-accent-rgb),.12),inset 0 1px rgba(255,255,255,.08);
  }
  .agent-root .agent-assistant-model {
    border: 1px solid var(--c-border-soft);
    background: linear-gradient(100deg,var(--c-raise-2),var(--c-panel-2));
  }
  .agent-root .msg.assistant > :is(.agent-answer-content,.msg-text) {
    border-color: color-mix(in srgb,var(--c-border-hi) 78%,var(--c-accent));
    border-radius: 5px 17px 17px 17px;
    background: linear-gradient(145deg,color-mix(in srgb,var(--c-panel-2) 92%,var(--c-accent)) 0%,var(--c-panel-2) 48%,var(--c-panel) 100%);
    box-shadow: var(--agent-card-shadow),inset 0 1px rgba(255,255,255,.035);
  }
  .agent-root .msg.assistant > :is(.msg-reasoning,.msg-tool-call,.msg-tool-result) {
    border-radius: 11px;
    background: linear-gradient(110deg,rgba(var(--agent-violet-rgb),.08),var(--c-panel) 38%);
  }
  .agent-root .msg-round-performance .msg-round-metric,
  .agent-root .agent-performance-metric {
    padding: 4px 8px;
    border: 1px solid rgba(var(--c-accent-rgb),.15);
    border-radius: 999px;
    background: linear-gradient(105deg,rgba(var(--c-accent-rgb),.075),rgba(var(--agent-violet-rgb),.045));
  }
  .agent-root .msg-round-performance .msg-round-metric-value { color: var(--c-accent-2); }
  .agent-root .agent-performance-metric:is([data-metric="ttft"],[data-metric="speed"]) {
    border-color: rgba(var(--c-accent-rgb),.26);
    background: linear-gradient(105deg,rgba(var(--c-accent-rgb),.14),rgba(var(--agent-violet-rgb),.09));
  }
  .agent-root .agent-performance-metric:is([data-metric="ttft"],[data-metric="speed"]) .msg-round-metric-value { color: var(--c-accent-2); }
  .agent-root .toolbar-context-usage {
    padding: 4px 9px;
    border: 1px solid var(--c-border-soft);
    border-radius: 999px;
    background: var(--c-panel);
  }
  .agent-root .input-area {
    border-color: color-mix(in srgb,var(--c-border-hi) 70%,var(--c-accent));
    border-radius: 18px;
    background: linear-gradient(145deg,color-mix(in srgb,var(--c-panel) 94%,var(--c-accent)) 0%,var(--c-panel) 58%,var(--c-panel) 100%);
    box-shadow: var(--agent-shadow),inset 0 1px rgba(255,255,255,.035);
    transition: border-color 180ms ease,box-shadow 180ms ease,transform 180ms ease;
  }
  .agent-root .input-area:focus-within {
    border-color: var(--c-accent);
    box-shadow: 0 0 0 3px rgba(var(--c-accent-rgb),.12),0 18px 50px rgba(var(--c-accent-rgb),.12),var(--agent-shadow);
  }
  .agent-root .toolbar-send-btn {
    background: var(--agent-accent-gradient);
    box-shadow: 0 5px 16px rgba(var(--c-accent-rgb),.3),inset 0 1px rgba(255,255,255,.2);
  }
  .agent-root .toolbar-send-btn:hover:not(:disabled) {
    background: var(--agent-accent-gradient);
    filter: brightness(1.09);
    box-shadow: 0 7px 22px rgba(var(--c-accent-rgb),.4),inset 0 1px rgba(255,255,255,.24);
    transform: translateY(-1px);
  }
  .agent-root .tools-section {
    border-color: color-mix(in srgb,var(--c-border-hi) 75%,var(--c-accent));
    border-radius: 17px;
    background: color-mix(in srgb,var(--c-panel) 92%,transparent);
    backdrop-filter: blur(22px) saturate(130%);
  }
  .agent-root .agent-status-bar {
    background: linear-gradient(90deg,color-mix(in srgb,var(--c-panel) 95%,var(--c-accent)),var(--c-panel) 45%,var(--c-panel));
  }
  .agent-root :is(.agent-icon-btn,.agent-header-btn,.agent-outline-fab,.settings-btn-sidebar,.ws-session-item,.tool-item) {
    transition: background-color 160ms ease,border-color 160ms ease,color 160ms ease,box-shadow 160ms ease,transform 160ms ease;
  }
  .agent-root .ws-session-item:hover:not(.current),.agent-root .settings-btn-sidebar:hover,.agent-root .tool-item:hover { transform: translateY(-1px); }
  @media (max-width: 760px) {
    .agent-root .msg-round-performance .msg-round-metric,.agent-root .agent-performance-metric { padding: 3px 7px; }
  }
  @media (prefers-reduced-motion: reduce) {
    .agent-root *, .agent-root *::before, .agent-root *::after { animation-duration: .01ms !important; animation-iteration-count: 1 !important; transition-duration: .01ms !important; scroll-behavior: auto !important; }
  }
`;
