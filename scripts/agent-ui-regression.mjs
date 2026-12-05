// 运行 node scripts/agent-ui-regression.mjs，在浏览器打开输出地址。
// 页面仅使用合成数据，加载真实业务模块；控制台执行 await runAgentRegressions()。
import http from "node:http";
import { readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import path from "node:path";

const project = fileURLToPath(new URL("../", import.meta.url));
const shell = await readFile(path.join(project, "src/index.html"), "utf8");
const css = shell.match(/<style>([\s\S]*?)<\/style>/)[1];
const page = `<!doctype html><html lang="zh-CN" data-theme="vscode"><meta charset="utf-8"><title>ADMX 界面回归</title>
<style>${css}html,body,#fixture{width:100%;height:100%;overflow:hidden}</style>
<body><div id="fixture"></div><script type="module">
const listeners = new Map();
const wsID = 'test-workspace', sid = 'test-session';
window.__adm_state = {};
window.__adm_listen = async (name, fn) => { listeners.set(name, fn); return () => listeners.delete(name); };
window.__adm_invoke = async (cmd, args) => {
  if (cmd === 'agent_subscribe_events') {
    if (!listeners.has('agent-sse-event') || !listeners.has('agent-sse-error')) throw Error('SSE 订阅前未注册监听');
    return null;
  }
  if (cmd === 'agent_http_request') return args.path.endsWith('/messages') || args.path.endsWith('/sessions') ? [] : {};
  return null;
};
const {template} = await import('/src/views/agent/template.js');
const {bindAgentLayout} = await import('/src/views/agent/layout.js');
const {S,store} = await import('/src/views/agent/store.js');
const render = await import('/src/views/agent/render.js');
const session = await import('/src/views/agent/session.js');
const ui = await import('/src/views/agent/ui.js');
const {setupSSEListener} = await import('/src/views/agent/sse.js');
document.getElementById('fixture').innerHTML = template;
bindAgentLayout(document.getElementById('fixture'));
S.serverInfo = {host:'fixture',workspace_id:wsID}; S.clientId = 'fixture-client';
S.workspaceInfo = {id:wsID,path:'D:/example/workspace',name:'workspace'};
S.workdirs = [{path:'D:/example/workspace',is_default:true},{path:'D:/example/other'}];
S.wsIdByPath = {'D:/example/workspace':wsID};
store.setActive(wsID);
store.setSession(wsID,{currentConvId:sid,currentConv:{id:sid,title:'会话工作台'},conversations:[{id:sid,title:'会话工作台'},{id:'history',title:'项目结构与构建流程'}]});
store.setContextUsage(wsID,3260,128000,false);
ui.updateStatusBar('ready',S.workspaceInfo.path,3260);ui.updateContextUsage();
document.getElementById('agent-model-name').textContent = 'test-model';
document.getElementById('agent-conv-title').textContent = '会话工作台';
document.getElementById('agent-outline-fab').addEventListener('click',session.toggleOutlinePanel);
document.getElementById('agent-outline-close').addEventListener('click',()=>session.setOutlinePanelOpen(false));
await setupSSEListener();
const message = (id,text,role='assistant') => ({id,session_id:sid,role,created_at:Math.floor(Date.now()/1000),parts:[{type:'text',data:{text}}]});
const emit = (msg,inner='updated',workspace=wsID) => listeners.get('agent-sse-event')({payload:{workspace_id:workspace,data:{type:'message',payload:{type:inner,payload:msg}}}});
const wait = ms => new Promise(resolve=>setTimeout(resolve,ms));
const sampleMetrics = { ttft_ms:1300, generation_ms:1000, prompt_tokens:1200000, completion_tokens:186, cached_prompt_tokens:1140000 };
function recordedMessages() {
  const reply=message('recorded-reply','这轮的性能与用量已随对话保存，重新打开后仍可查看。');
  reply.parts.push({type:'finish',data:{reason:'stop',model_metrics:sampleMetrics}});
  return [message('recorded-user','记录这一轮的首字时间、速度、Token 和缓存命中率。','user'),reply];
}
window.showRecordedMetrics = () => { store.cancelRun(wsID);store.setMessages(wsID,recordedMessages());render.renderMessages();ui.updateSendButton(); };
window.showDesignPreview = (theme='light') => {
  document.documentElement.dataset.theme=theme;store.cancelRun(wsID);
  store.setSession(wsID,{currentConvId:sid,currentConv:{id:sid,title:'Agent 界面优化'},conversations:[{id:sid,title:'Agent 界面优化'},{id:'history',title:'项目结构与构建流程'}]});
  const reply=message('design-reply','当前项目的界面已经按设计稿整理：'+String.fromCharCode(10,10)+'1. 工作区和会话集中在左侧，常用入口更清晰。'+String.fromCharCode(10)+'2. 回复卡片与工具记录分层呈现，保留完整执行详情。'+String.fromCharCode(10)+'3. 输入框下方固定显示本轮性能，滚动时仍可查看。');reply.model='test-model';reply.provider='fixture';
  reply.parts.unshift({type:'tool_call',data:{id:'design-tool',name:'view',input:'{"path":"src/views/agent/template.js"}',finished:true}},{type:'tool_result',data:{tool_call_id:'design-tool',name:'view',content:'已读取当前 Agent 视图模板。'}});
  reply.parts.push({type:'finish',data:{reason:'stop',model_metrics:sampleMetrics}});
  store.setMessages(wsID,[message('design-user','参考设计稿优化 Agent 的界面，并保留当前的业务交互。','user'),reply]);render.renderMessages();ui.updateSendButton();session.renderConversationList();
  document.getElementById('agent-conv-title').textContent='Agent 界面优化';
  const round=document.querySelector('.msg-round');if(round.classList.contains('msg-round-collapsed'))round.querySelector('.msg-round-header').click();
};
function seed() {
  store.startRun(wsID,sid,'test-run');
  store.setMessages(wsID,[message('user','请整理工作区、会话和输入操作，并保持回复实时显示。','user'),message('reply','## 会话工作台\\n\\n左侧浏览工作区与会话，右上角打开工具与扩展。\\n\\n- 会话导航可以收起\\n- 模型、推理强度与技能保留在输入区\\n- 项目记忆与上下文压缩收进更多操作')]);
  render.renderMessages();ui.updateSendButton();session.renderConversationList();
}
seed();
document.getElementById('agent-new-session').addEventListener('click',()=>{store.cancelRun(wsID);store.setMessages(wsID,[]);render.renderMessages();ui.updateSendButton()});
window.runAgentRegressions = async () => {
  const results = [], check = (name,pass) => results.push({name,pass:!!pass});
  const by = id => document.getElementById(id);
  const realRAF = window.requestAnimationFrame, realCancel = window.cancelAnimationFrame;
  const frames = new Map(); let id = 100000;
  store.startRun(wsID,sid,'test-run');
  await new Promise(realRAF);
  window.requestAnimationFrame = fn => { frames.set(++id,fn);return id; };
  window.cancelAnimationFrame = id => frames.delete(id);
  const drain = () => { for(let n=0;n<5&&frames.size;n++){const pending=[...frames.values()];frames.clear();for(const fn of pending) fn(performance.now());} };
  try {
    store.setMessages(wsID,[message('u','首段显示','user')]);render.renderMessages();
    emit({...message('a',''),parts:[]},'created');emit(message('a','首段无需后续事件'));
    drain();check('created 与 updated 同帧后直接停顿',by('agent-msg-area').textContent.includes('首段无需后续事件'));
    store.setMessages(wsID,[message('u-equal','等长替换','user'),message('a-equal','abc')]);render.renderMessages();
    emit(message('a-equal','xyz'));drain();await wait(100);
    check('等长文本 abc → xyz',document.querySelector('[data-msgid="a-equal"]').textContent.includes('xyz'));
  } finally { window.requestAnimationFrame=realRAF;window.cancelAnimationFrame=realCancel; }
  try {
    store.setMessages(wsID,[message('u-md','尾段测试','user'),message('a-md','**开始**')]);render.renderMessages();
    emit(message('a-md','**开始**\\n\\n最后一段'));await wait(140);
    check('Markdown 尾段无后续事件仍显示',document.querySelector('[data-msgid="a-md"]').textContent.includes('最后一段'));
    render.beginSelectGuard();emit(message('a-md','选择结束后补绘'));await wait(30);
    check('拖拽选择期间保护选区',!document.querySelector('[data-msgid="a-md"]').textContent.includes('选择结束后补绘'));
    render.endSelectGuard();await wait(100);
    check('选择结束后补绘',document.querySelector('[data-msgid="a-md"]').textContent.includes('选择结束后补绘'));
    store.registerWorkspace('background');store.setCurrentConvId('background','background-session');
    emit({...message('background-msg','后台消息'),session_id:'background-session'},'created','background');await wait(30);
    check('后台工作区消息不串入当前正文',!by('agent-msg-area').textContent.includes('后台消息'));
    by('agent-sidebar-toggle').click();
    const collapsed = by('agent-sidebar-toggle').getAttribute('aria-expanded')==='false';
    check('侧栏状态与可见性一致',(getComputedStyle(by('agent-sidebar')).display==='none')===collapsed);
    by('agent-sidebar-toggle').click();
    by('agent-tools-toggle').click();check('工具面板展开',!by('agent-tools-section').hidden);
    by('agent-tools-close').click();check('工具面板关闭后返回焦点',by('agent-tools-section').hidden&&document.activeElement===by('agent-tools-toggle'));
    by('agent-composer-more').click();check('更多操作保留记忆、压缩和微信',!by('agent-composer-extra').hidden&&by('agent-composer-extra').querySelectorAll('button').length===3);
    document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}));check('Esc 关闭更多操作',by('agent-composer-extra').hidden);
    check('当前窗口无横向溢出',document.documentElement.scrollWidth<=innerWidth);
    store.setMessages(wsID,recordedMessages());render.renderMessages();
    const value = key => document.querySelector('.msg-round-stats [data-metric="'+key+'"] .msg-round-metric-value').textContent;
    const pinned = key => by('agent-performance-metrics').querySelector('[data-metric="'+key+'"] .msg-round-metric-value').textContent;
    check('记录 TTFT、实际 Token、速度与缓存率',value('ttft')==='1.3s'&&value('speed')==='186 tok/s'&&value('tokens')==='1.2M'&&value('cache')==='95%');
    check('固定底栏与轮级记录数值一致',['ttft','speed','tokens','cache'].every(key=>pinned(key)===value(key)));
    document.querySelector('.msg-round-header').click();
    check('折叠对话仍可见性能记录',getComputedStyle(document.querySelector('.msg-round-stats')).display!=='none'&&value('cache')==='95%');
    check('折叠轮次不隐藏固定底栏',by('agent-performance-metrics').getBoundingClientRect().height>0&&pinned('cache')==='95%');
    store.setMessages(wsID,JSON.parse(JSON.stringify(recordedMessages())));render.renderMessages();
    check('历史消息重新载入后保留性能记录',value('ttft')==='1.3s'&&value('tokens')==='1.2M'&&value('cache')==='95%');
    check('历史重新载入后恢复固定底栏',pinned('ttft')==='1.3s'&&pinned('tokens')==='1.2M'&&pinned('cache')==='95%');
    const live = message('metric-live','实时首段');live.parts[0].data.model_metrics={ttft_ms:47};
    store.setMessages(wsID,[message('live-user','实时TTFT','user'),live]);render.renderMessages();
    check('首段立即展示TTFT，未返回用量保持缺省',value('ttft')==='47ms'&&value('speed')==='—'&&value('cache')==='—');
    check('新轮实时指标同步到底栏，不沿用上一轮',pinned('ttft')==='47ms'&&pinned('speed')==='—'&&pinned('cache')==='—'&&pinned('tokens')!=='1.2M');
    store.cancelRun(wsID);
    store.setMessages(wsID,[...recordedMessages(),message('latest-user','下一轮','user'),message('latest-reply','没有实测数据的历史回复')]);render.renderMessages();
    check('底栏只显示最新一轮，不回退到早期实测值',pinned('ttft')==='—'&&pinned('speed')==='—'&&pinned('cache')==='—'&&pinned('tokens').startsWith('~'));
    const longMessages=recordedMessages();longMessages[1].parts[0].data.text=('长对话滚动验证。'+String.fromCharCode(10,10)).repeat(150);
    store.setMessages(wsID,longMessages);render.renderMessages();
    const round=document.querySelector('.msg-round');if(round.classList.contains('msg-round-collapsed')) round.querySelector('.msg-round-header').click();
    await wait(120);
    const area=by('agent-msg-area'),fixed=by('agent-performance-metrics');
    const scroller=area.scrollHeight>area.clientHeight?area:round;
    scroller.scrollTop=scroller.scrollHeight;const oldScroll=scroller.scrollTop,bottom=fixed.getBoundingClientRect().bottom;
    scroller.scrollTop=0;await new Promise(realRAF);
    check('滚动长对话时性能栏固定在输入框下方',oldScroll>0&&scroller.scrollTop===0&&!area.contains(fixed)&&Math.abs(fixed.getBoundingClientRect().bottom-bottom)<1&&fixed.getBoundingClientRect().top>=by('agent-input').getBoundingClientRect().bottom);
    store.setSession(wsID,{currentConvId:'empty-session',currentConv:{id:'empty-session',title:'空会话'}});store.setMessages(wsID,[]);render.renderMessages();
    check('切换空会话后固定栏清空四项',['ttft','speed','tokens','cache'].every(key=>pinned(key)==='—'));
    store.setSession(wsID,{currentConvId:sid,currentConv:{id:sid,title:'会话工作台'}});store.setMessages(wsID,recordedMessages());render.renderMessages();
    check('切回会话恢复其固定栏，数值不串会话',pinned('ttft')==='1.3s'&&pinned('speed')==='186 tok/s'&&pinned('cache')==='95%');
  } finally { store.setSession(wsID,{currentConvId:sid,currentConv:{id:sid,title:'会话工作台'}});S.manualScrollMode=false;render.endSelectGuard();seed(); }
  console.table(results);
  window.agentRegressionResults=results;
  if(results.some(result=>!result.pass)) throw Error('界面回归失败：'+results.filter(result=>!result.pass).map(result=>result.name).join('；'));
  return results;
};
window.runAgentRedesignRegressions = async () => {
  const results=await runAgentRegressions(),check=(name,pass)=>results.push({name,pass:!!pass});
  const oldClipboard=Object.getOwnPropertyDescriptor(navigator,'clipboard');let copied='';
  Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async text=>{copied=text;}}});
  try {
    store.startRun(wsID,sid,'design-test');
    const first=message('copy-reply','第一版回复');first.model='test-model';
    store.setMessages(wsID,[message('copy-user','验证复制','user'),first]);render.renderMessages();
    const original=document.querySelector('[data-msgid="copy-reply"]'),heading=original.querySelector('.agent-message-header'),part=original.querySelector(':scope > [data-pk]');
    emit({...first,parts:[{type:'text',data:{text:'第二版回复'}}]});await wait(130);
    const current=document.querySelector('[data-msgid="copy-reply"]');
    check('回复卡片保留直属 part 与标题节点',current===original&&current.querySelector('.agent-message-header')===heading&&current.querySelector(':scope > [data-pk]')===part&&part.classList.contains('agent-answer-content'));
    current.querySelector('.agent-message-copy').click();await wait(20);
    check('复制回复读取最新流式正文',copied==='第二版回复'&&current.querySelector('.agent-assistant-model').textContent==='test-model');
    const legacy={...message('legacy-reply',''),parts:[],content:'旧格式的实时正文',_streaming:true};
    store.setMessages(wsID,[message('legacy-user','旧格式','user'),legacy]);render.renderMessages();document.querySelector('.agent-message-copy').click();await wait(20);
    check('旧格式流式正文仍有卡片并可复制',copied==='旧格式的实时正文'&&!!document.querySelector('.agent-answer-content'));
    const tool={...message('tool-reply',''),parts:[{type:'tool_call',data:{id:'tool-stream',name:'view',input:'{"path":"src"}',finished:false}}]};
    store.setMessages(wsID,[message('tool-user','工具详情','user'),tool]);render.renderMessages();
    const detail=document.querySelector('[data-ptype="tool_call"]');detail.open=true;
    emit({...tool,parts:[{type:'tool_call',data:{id:'tool-stream',name:'view',input:'{"path":"src/views"}',finished:false}}]});await wait(130);
    check('工具增量保留展开详情且独立于正文卡片',detail===document.querySelector('[data-ptype="tool_call"]')&&detail.open&&detail.textContent.includes('src/views')&&!!detail.closest('.agent-activity-message'));
  } finally {
    if(oldClipboard)Object.defineProperty(navigator,'clipboard',oldClipboard);else delete navigator.clipboard;
    seed();
  }
  window.agentRegressionResults=results;
  if(results.some(result=>!result.pass))throw Error('改版回归失败：'+results.filter(result=>!result.pass).map(result=>result.name).join('；'));
  return results;
};
window.agentFixtureReady=true;
</script></body></html>`;

http.createServer(async (req, res) => {
  const url = new URL(req.url, "http://localhost");
  if (url.pathname === "/") {
    res.writeHead(200, { "Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store" });
    res.end(page);
    return;
  }
  try {
    const file = path.resolve(project, "." + decodeURIComponent(url.pathname));
    if (!file.startsWith(path.join(project, "src") + path.sep)) throw new Error("路径不在源码目录内");
    const body = await readFile(file);
    res.writeHead(200, { "Content-Type": "text/javascript; charset=utf-8", "Cache-Control": "no-store" });
    res.end(body);
  } catch {
    res.writeHead(404);
    res.end();
  }
}).listen(19486, "127.0.0.1", () => console.log("界面与流式回归：http://127.0.0.1:19486/；在浏览器执行 await runAgentRegressions()"));
