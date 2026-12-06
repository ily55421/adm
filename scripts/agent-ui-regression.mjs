// 运行 node scripts/agent-ui-regression.mjs，在浏览器打开输出地址。
// 仅使用合成数据；运行 runAgentRedesignRegressions / runAgentPerformanceRegressions / runAgentPluginRegressions。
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
// 所有网页都是合成数据；此 DOM 层只模拟原生布局，不请求 URL，也不使用 iframe/截图。
const workspaceCalls=[],automationCalls=[];
window.agentWorkspaceCalls=workspaceCalls;window.agentAutomationCalls=automationCalls;
const copy=value=>JSON.parse(JSON.stringify(value));
window.agentBrowserFixture=(()=>{
  const workspaces=new Map();let serial=0,latestSequence=-1,layer=null;
  const api={workspaces,layout:null,autoComplete:true};
  api.workspace=id=>{if(!workspaces.has(id))workspaces.set(id,{supported:true,workspaceId:id,activeTabId:'',tabs:[]});return workspaces.get(id);};
  api.snapshot=id=>{const ws=api.workspace(id);return ws.supported?{supported:true,workspaceId:id,activeTabId:ws.activeTabId,tabs:ws.tabs.map(({id,url,title,loading,canGoBack,canGoForward,zoom,error})=>({id,url,title,loading,canGoBack,canGoForward,zoom,...(error?{error}:{})}))}:{supported:false,workspaceId:id,message:ws.message||'演示平台不支持内嵌浏览器'};};
  api.active=id=>{const ws=api.workspace(id);return ws.tabs.find(tab=>tab.id===ws.activeTabId);};
  function nativeLayer(){
    const layout=api.layout,tab=layout&&api.active(layout.workspaceId),viewport=document.getElementById('agent-browser-viewport');
    if(!viewport)return;
    if(!layer||!layer.isConnected){
      layer=document.createElement('div');layer.id='agent-browser-native-mock';layer.setAttribute('role','group');layer.setAttribute('aria-label','演示网页：原生宿主 mock');
      layer.style.cssText='position:fixed;z-index:30;background:#f5f7fb;color:#26334a;padding:32px;overflow:auto;box-sizing:border-box;font:14px/1.65 system-ui';
      layer.innerHTML='<div style="max-width:560px;margin:auto"><small style="color:#64748b">演示网页 · 原生宿主 mock</small><h2 style="margin:20px 0 8px" data-native-title></h2><p data-native-url style="overflow-wrap:anywhere"></p><p>此区域模拟可交互网页，所有内容均为本地合成数据。</p><label style="display:block;margin:24px 0 8px" for="browser-demo-input">示例输入</label><input id="browser-demo-input" placeholder="在演示网页中输入文字" style="width:100%;padding:10px;border:1px solid #ccd5e3;border-radius:6px;box-sizing:border-box"><button type="button" style="margin-top:12px;padding:8px 16px" data-native-test>测试网页交互</button><p data-native-result role="status"></p></div>';
      layer.querySelector('[data-native-test]').addEventListener('click',()=>{layer.querySelector('[data-native-result]').textContent='演示操作成功：'+layer.querySelector('input').value;});
      viewport.parentElement.append(layer);
    }
    layer.hidden=!layout?.visible||!tab||tab.url==='about:blank'||!api.workspace(layout.workspaceId).supported;
    if(layer.hidden)return;
    Object.assign(layer.style,{left:layout.bounds.x+'px',top:layout.bounds.y+'px',width:layout.bounds.width+'px',height:layout.bounds.height+'px'});
    layer.querySelector('[data-native-title]').textContent=tab.title;layer.querySelector('[data-native-url]').textContent=tab.url;
  }
  api.emit=id=>{listeners.get('browser-workspace-state')?.({event:'browser-workspace-state',payload:api.snapshot(id)});nativeLayer();};
  api.shortcut=(action,workspaceId=wsID)=>listeners.get('browser-workspace-shortcut')?.({event:'browser-workspace-shortcut',payload:{workspaceId,action}});
  function complete(ws,tab){
    tab.loading=true;const navigation=++tab.navigation;
    if(api.autoComplete)setTimeout(()=>{if(workspaces.get(ws.workspaceId)===ws&&ws.tabs.includes(tab)&&tab.navigation===navigation){tab.loading=false;api.emit(ws.workspaceId);}},60);
  }
  function history(tab){tab.url=tab.history[tab.index];tab.title=tab.url==='about:blank'?'新标签页':'演示网页 · '+new URL(tab.url).hostname;tab.canGoBack=tab.index>0;tab.canGoForward=tab.index<tab.history.length-1;}
  api.invoke=async args=>{
    const ws=api.workspace(args.workspaceId);let tab=args.tabId?ws.tabs.find(tab=>tab.id===args.tabId):api.active(args.workspaceId);
    if(args.action==='layout'){
      if(!Number.isSafeInteger(args.sequence)||args.sequence<0)throw Error('布局 sequence 必须是非负安全整数');
      if(args.sequence>latestSequence){latestSequence=args.sequence;api.layout=copy(args);nativeLayer();}
      return api.snapshot(args.workspaceId);
    }
    if(args.action==='focus_toolbar'){api.toolbarFocusTarget=document.activeElement?.id;return api.snapshot(args.workspaceId);}
    if(!ws.supported)return api.snapshot(args.workspaceId);
    if(args.action==='new_tab'){
      const url=args.url||'about:blank';tab={id:'fixture-tab-'+(++serial),url,title:'新标签页',loading:false,canGoBack:false,canGoForward:false,zoom:1,history:[url],index:0,navigation:0};ws.tabs.push(tab);ws.activeTabId=tab.id;
    }else if(args.action==='activate_tab'){
      if(!tab)throw Error('标签页不存在');ws.activeTabId=tab.id;
    }else if(args.action==='close_tab'){
      if(!tab)throw Error('标签页不存在');const index=ws.tabs.indexOf(tab);ws.tabs.splice(index,1);if(ws.activeTabId===tab.id)ws.activeTabId=ws.tabs[Math.max(0,index-1)]?.id||'';
    }else if(args.action==='close_workspace'){ws.tabs=[];ws.activeTabId='';}
    else if(args.action==='navigate'){
      if(!tab)throw Error('标签页不存在');tab.history.splice(tab.index+1);tab.history.push(args.url);tab.index=tab.history.length-1;delete tab.error;history(tab);complete(ws,tab);
    }else if(args.action==='back'||args.action==='forward'){
      if(!tab)throw Error('标签页不存在');tab.index=Math.max(0,Math.min(tab.history.length-1,tab.index+(args.action==='back'?-1:1)));history(tab);complete(ws,tab);
    }else if(args.action==='reload'){if(!tab)throw Error('标签页不存在');complete(ws,tab);}
    else if(args.action==='stop_loading'){if(tab){tab.loading=false;tab.navigation++;}}
    else if(args.action==='zoom'){if(!tab||typeof args.zoom!=='number'||args.zoom<.25||args.zoom>3)throw Error('缩放超出范围');tab.zoom=args.zoom;}
    else if(args.action==='pick_file'){
      if(!tab){await api.invoke({workspaceId:ws.workspaceId,action:'new_tab'});tab=api.active(ws.workspaceId);}tab.url='file:///fixture/demo.html';tab.title='演示本地文件';
    }else if(!['status','find','devtools','focus','open_external'].includes(args.action))throw Error('未知的浏览器工作区操作：'+args.action);
    if(args.action!=='status')api.emit(args.workspaceId);return api.snapshot(args.workspaceId);
  };
  api.automation=async args=>{
    const tab=api.active(args.workspaceId);if(!tab||tab.id!==args.tabId)throw Error('页面工具必须绑定原生活动标签页');
    return {running:true,tabId:tab.id,url:tab.url,title:tab.title,...(args.action==='read'?{text:'合成页面内容',elements:[{selector:'#test',tag:'input',text:'测试输入'}]}:{}),...(args.action==='console'?{console:[{level:'info',text:'合成控制台记录'}]}:{}),...(args.action==='screenshot'?{screenshot:'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jR5kAAAAASUVORK5CYII='}:{})};
  };
  api.reset=()=>{workspaces.clear();api.layout=null;api.autoComplete=true;workspaceCalls.length=0;automationCalls.length=0;if(layer)layer.hidden=true;};
  return api;
})();
window.__adm_invoke = async (cmd, args) => {
  if (cmd === 'browser_workspace') { workspaceCalls.push(copy(args));return window.agentWorkspaceMock ? window.agentWorkspaceMock(args) : window.agentBrowserFixture.invoke(args); }
  if (cmd === 'browser_automation') { automationCalls.push(copy(args));return window.agentBrowserMock ? window.agentBrowserMock(args) : window.agentBrowserFixture.automation(args); }
  if (cmd === 'agent_subscribe_events') {
    if (!listeners.has('agent-sse-event') || !listeners.has('agent-sse-error')) throw Error('SSE 订阅前未注册监听');
    return null;
  }
  if (cmd === 'agent_http_request') return window.agentHTTPFixture ? window.agentHTTPFixture(args) : (args.path.endsWith('/messages') || args.path.endsWith('/sessions') ? [] : {});
  return null;
};
const {template} = await import('/src/views/agent/template.js');
const {bindAgentLayout} = await import('/src/views/agent/layout.js');
const {S,store} = await import('/src/views/agent/store.js');
const {bindPluginPanel} = await import('/src/views/agent/plugin_panel.js');
const render = await import('/src/views/agent/render.js');
const session = await import('/src/views/agent/session.js');
const ui = await import('/src/views/agent/ui.js');
const {setupSSEListener} = await import('/src/views/agent/sse.js');
document.getElementById('fixture').innerHTML = template;
bindAgentLayout(document.getElementById('fixture'));
S.serverInfo = {host:'fixture',workspace_id:wsID}; S.clientId = 'fixture-client';
S.settings = {};
S.workspaceInfo = {id:wsID,path:'D:/example/workspace',name:'workspace'};
S.workdirs = [{path:'D:/example/workspace',is_default:true},{path:'D:/example/other'}];
S.wsIdByPath = {'D:/example/workspace':wsID};
store.setActive(wsID);
store.setSession(wsID,{currentConvId:sid,currentConv:{id:sid,title:'会话工作台'},conversations:[{id:sid,title:'会话工作台'},{id:'history',title:'项目结构与构建流程'}]});
store.setContextUsage(wsID,3260,128000,false);
ui.updateStatusBar('ready',S.workspaceInfo.path,3260);ui.updateContextUsage();
S.toolsTab='skill';let disposePluginPanel=bindPluginPanel(document.getElementById('fixture'));
document.getElementById('agent-model-name').textContent = 'test-model';
document.getElementById('agent-conv-title').textContent = '会话工作台';
document.getElementById('agent-outline-fab').addEventListener('click',session.toggleOutlinePanel);
document.getElementById('agent-outline-close').addEventListener('click',()=>session.setOutlinePanelOpen(false));
await setupSSEListener();
const message = (id,text,role='assistant') => ({id,session_id:sid,role,created_at:Math.floor(Date.now()/1000),parts:[{type:'text',data:{text}}]});
const emit = (msg,inner='updated',workspace=wsID) => listeners.get('agent-sse-event')({payload:{workspace_id:workspace,data:{type:'message',payload:{type:inner,payload:msg}}}});
const wait = ms => new Promise(resolve=>setTimeout(resolve,ms));
const until = async (predicate,timeout=1800) => { const start=performance.now();while(!predicate()&&performance.now()-start<timeout)await wait(20);return !!predicate(); };
const sampleMetrics = { ttft_ms:1300, pre_request_ms:40, first_reasoning_ms:1300, first_tool_ms:-1, first_text_ms:1800, generation_ms:1000, prompt_tokens:1200000, completion_tokens:186, cached_prompt_tokens:1140000 };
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
    emit(message('a-md','**开始**\\n\\n最后一段'));await until(()=>document.querySelector('[data-msgid="a-md"]').textContent.includes('最后一段'));
    check('Markdown 尾段无后续事件仍显示',document.querySelector('[data-msgid="a-md"]').textContent.includes('最后一段'));
    render.beginSelectGuard();emit(message('a-md','选择结束后补绘'));await wait(30);
    check('拖拽选择期间保护选区',!document.querySelector('[data-msgid="a-md"]').textContent.includes('选择结束后补绘'));
    render.endSelectGuard();await until(()=>document.querySelector('[data-msgid="a-md"]').textContent.includes('选择结束后补绘'));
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
    check('记录首推理、首正文、实际 Token、速度与缓存率',value('ttft')==='1.3s→1.8s'&&value('speed')==='186 tok/s'&&value('tokens')==='1.2M'&&value('cache')==='95%');
    check('固定底栏与轮级记录数值一致',['ttft','speed','tokens','cache'].every(key=>pinned(key)===value(key)));
    document.querySelector('.msg-round-header').click();
    check('折叠对话仍可见性能记录',getComputedStyle(document.querySelector('.msg-round-stats')).display!=='none'&&value('cache')==='95%');
    check('折叠轮次不隐藏固定底栏',by('agent-performance-metrics').getBoundingClientRect().height>0&&pinned('cache')==='95%');
    store.setMessages(wsID,JSON.parse(JSON.stringify(recordedMessages())));render.renderMessages();
    check('历史消息重新载入后保留性能记录',value('ttft')==='1.3s→1.8s'&&value('tokens')==='1.2M'&&value('cache')==='95%');
    check('历史重新载入后恢复固定底栏',pinned('ttft')==='1.3s→1.8s'&&pinned('tokens')==='1.2M'&&pinned('cache')==='95%');
    const live = message('metric-live','实时首段');live.parts[0].data.model_metrics={ttft_ms:47,first_reasoning_ms:47,first_text_ms:null};
    store.setMessages(wsID,[message('live-user','实时TTFT','user'),live]);render.renderMessages();
    check('首段立即展示首推理，未返回正文时显示缺省',value('ttft')==='47ms'&&value('speed')==='—'&&value('cache')==='—');
    const textOnlyLive = {...live,parts:[{...live.parts[0],data:{...live.parts[0].data,model_metrics:{ttft_ms:47,first_reasoning_ms:-1,first_text_ms:47}}}]};
    store.setMessages(wsID,[message('live-user','实时TTFT','user'),textOnlyLive]);render.renderMessages();
    check('无推理模型不重复首正文时间',value('ttft')==='—→47ms');
    store.setMessages(wsID,[message('live-user','实时TTFT','user'),live]);render.renderMessages();
    check('新轮实时指标同步到底栏，不沿用上一轮',pinned('ttft')==='47ms'&&pinned('speed')==='—'&&pinned('cache')==='—'&&pinned('tokens')!=='1.2M');
    store.cancelRun(wsID);
    store.setMessages(wsID,[...recordedMessages(),message('latest-user','下一轮','user'),message('latest-reply','没有实测数据的历史回复')]);render.renderMessages();
    check('底栏只显示最新一轮，不回退到早期实测值',pinned('ttft')==='—'&&pinned('speed')==='—'&&pinned('cache')==='—'&&pinned('tokens').startsWith('~'));
    const longMessages=recordedMessages();longMessages[1].parts[0].data.text=('长对话滚动验证。'+String.fromCharCode(10,10)).repeat(150);
    store.setMessages(wsID,longMessages);render.renderMessages();
    const round=document.querySelector('.msg-round');if(round.classList.contains('msg-round-collapsed')) round.querySelector('.msg-round-header').click();
    await until(()=>round.textContent.length>1000);
    const area=by('agent-msg-area'),fixed=by('agent-performance-metrics');
    const scroller=area.scrollHeight>area.clientHeight?area:round;
    scroller.scrollTop=scroller.scrollHeight;const oldScroll=scroller.scrollTop,bottom=fixed.getBoundingClientRect().bottom;
    S.manualScrollMode=true;scroller.scrollTop=0;render.onAreaScroll(scroller);await new Promise(realRAF);
    check('滚动长对话时性能栏固定在输入框下方',oldScroll>0&&scroller.scrollTop===0&&!area.contains(fixed)&&Math.abs(fixed.getBoundingClientRect().bottom-bottom)<1&&fixed.getBoundingClientRect().top>=by('agent-input').getBoundingClientRect().bottom);
    store.setSession(wsID,{currentConvId:'empty-session',currentConv:{id:'empty-session',title:'空会话'}});store.setMessages(wsID,[]);render.renderMessages();
    check('切换空会话后固定栏清空四项',['ttft','speed','tokens','cache'].every(key=>pinned(key)==='—'));
    store.setSession(wsID,{currentConvId:sid,currentConv:{id:sid,title:'会话工作台'}});store.setMessages(wsID,recordedMessages());render.renderMessages();
    check('切回会话恢复其固定栏，数值不串会话',pinned('ttft')==='1.3s→1.8s'&&pinned('speed')==='186 tok/s'&&pinned('cache')==='95%');

    store.startRun(wsID,sid,'skeleton-run');
    store.setMessages(wsID,[message('skeleton-user','触发稳定骨架','user')]);render.renderMessages();
    emit({...message('skeleton-assistant',''),parts:[]},'created');
    await until(()=>document.querySelector('[data-msgid="skeleton-assistant"] .agent-answer-skeleton'));
    check('assistant created 立即显示稳定卡片骨架',!!document.querySelector('[data-msgid="skeleton-assistant"] .agent-answer-skeleton'));
    check('骨架显示推理或工具执行状态',by('agent-msg-area').textContent.includes('正在推理/执行工具'));
    await until(()=>window.__adm_ssePerf && window.__adm_ssePerf.last && window.__adm_ssePerf.last.messageId==='skeleton-assistant');
    check('SSE 到 DOM 首屏时序可观测',!!(window.__adm_ssePerf && window.__adm_ssePerf.last && Number.isFinite(window.__adm_ssePerf.last.sseToDomMs) && window.__adm_ssePerf.last.sseToDomMs>=0));
    const reasoningMessage = {...message('skeleton-assistant',''),parts:[{type:'reasoning',data:{thinking:'推理内容持续可见'}}]};
    emit(reasoningMessage);
    await until(()=>document.querySelector('[data-msgid="skeleton-assistant"] .msg-reasoning'));
    check('首推理到达后替换骨架并保持展开',!!document.querySelector('[data-msgid="skeleton-assistant"] .msg-reasoning[open]')&&by('agent-msg-area').textContent.includes('推理内容持续可见'));
    emit({...reasoningMessage,parts:[{type:'reasoning',data:{thinking:'推理内容持续可见'}},{type:'text',data:{text:'骨架后的正文'}}]});
    await until(()=>by('agent-msg-area').textContent.includes('骨架后的正文'));
    check('正文到达后推理过程仍保持展开',!!document.querySelector('[data-msgid="skeleton-assistant"] .msg-reasoning[open]')&&by('agent-msg-area').textContent.includes('推理内容持续可见'));
    check('正文到达后替换骨架',!document.querySelector('[data-msgid="skeleton-assistant"] .agent-answer-skeleton')&&by('agent-msg-area').textContent.includes('骨架后的正文'));
    store.cancelRun(wsID);render.renderMessages();
    check('完成态结构重建后推理过程仍默认展开',!!document.querySelector('[data-msgid="skeleton-assistant"] .msg-reasoning[open]')&&by('agent-msg-area').textContent.includes('推理内容持续可见'));

    await wait(180);
    store.startRun(wsID,sid,'raf-run');
    store.setMessages(wsID,[message('raf-user','rAF 兜底','user'),message('raf-assistant','旧正文')]);render.renderMessages();
    render.cancelScheduledRenderMessages();
    window.requestAnimationFrame = () => 0;
    emit(message('raf-assistant','RAF_FALLBACK_OK'));
    await wait(260);
    check('rAF 被后台节流时定时器兜底首屏',by('agent-msg-area').textContent.includes('RAF_FALLBACK_OK'));
    window.requestAnimationFrame = realRAF;
    render.cancelScheduledRenderMessages();
    render.renderMessages();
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
    emit({...tool,parts:[{type:'tool_call',data:{id:'tool-stream',name:'view',input:'{"path":"src/views"}',finished:false}}]});
    await until(()=>detail.textContent.includes('src/views'));
    check('工具增量保留展开详情且独立于正文卡片',detail===document.querySelector('[data-ptype="tool_call"]')&&detail.open&&detail.textContent.includes('src/views')&&!!detail.closest('.agent-activity-message'));
  } finally {
    if(oldClipboard)Object.defineProperty(navigator,'clipboard',oldClipboard);else delete navigator.clipboard;
    seed();
  }
  window.agentRegressionResults=results;
  if(results.some(result=>!result.pass))throw Error('改版回归失败：'+results.filter(result=>!result.pass).map(result=>result.name).join('；'));
  return results;
};
window.runAgentReliabilityRegressions = async () => {
  const results=[],check=(name,pass)=>results.push({name,pass:!!pass}),originalHTTP=window.agentHTTPFixture;
  window.agentHTTPFixture=args=>args.path.endsWith('/sessions')?[{id:sid,title:'保存验证'}]:[];
  const complete=data=>listeners.get('agent-sse-event')({payload:{workspace_id:wsID,data:{type:'run_complete',payload:{type:'updated',payload:{session_id:sid,run_id:'reliability-test',message_id:'reliability-reply',...data}}}}});
  try {
    for(const persistError of [true,false]){
      store.cancelRun(wsID);store.setSession(wsID,{currentConvId:sid,currentConv:{id:sid,title:'保存验证'}});
      store.startRun(wsID,sid,'reliability-test');
      const reply=message('reliability-reply','保存故障时仍保留的回复');reply.parts.push({type:'finish',data:{reason:'stop',model_metrics:{...sampleMetrics,terminal_signal:'done',stream_outcome:'complete',first_event_ms:47}}});
      store.setMessages(wsID,[message('reliability-user','验证可靠收尾','user'),reply]);render.renderMessages();ui.updateSendButton();
      complete(persistError?{persist_error:true,text:'保存故障时仍保留的回复',future_optional_field:'兼容'}:{persist_degraded:true,text:'保存故障时仍保留的回复'});
      await wait(180);
      check(persistError?'保存失败仍结束运行':'checkpoint降级仍结束运行',!S.isSending);
      if(persistError){
        check('保存失败保留内存回复',S.messages.some(m=>m.id==='reliability-reply'));
        check('保存失败显示常驻复制提示',document.body.textContent.includes('请先复制重要内容'));
        store.setMessagesKeepPending(wsID,[message('reliability-reply','旧检查点')],sid);
        check('迟到刷新不能覆盖未保存快照',S.messages.find(m=>m.id==='reliability-reply')?.parts[0].data.text==='保存故障时仍保留的回复');
      }else check('最终保存成功显示恢复提示',document.body.textContent.includes('最终回复已保存'));
    }
  } finally {window.agentHTTPFixture=originalHTTP;store.cancelRun(wsID);store.setSession(wsID,{currentConvId:sid,currentConv:{id:sid,title:'会话工作台'}});seed();}
  window.agentReliabilityRegressionResults=results;
  if(results.some(result=>!result.pass))throw Error('可靠性回归失败：'+results.filter(result=>!result.pass).map(result=>result.name).join('；'));
  return results;
};
window.runAgentPluginRegressions = async () => {
  const results=[],check=(name,pass)=>results.push({name,pass:!!pass}),by=id=>document.getElementById('agent-browser-'+id);
  window.agentPluginRegressionResults=results;
  const fx=window.agentBrowserFixture,tools=document.getElementById('agent-tools-section'),toggle=document.getElementById('agent-tools-toggle'),fixture=document.getElementById('fixture');
  const button=name=>by('panel').querySelector('[data-browser-action="'+name+'"]'),tool=name=>by('panel').querySelector('[data-browser-tool="'+name+'"]');
  const tabButton=(id,action='activate_tab')=>[...by('tabs').querySelectorAll('button')].find(button=>button.dataset.browserTab===id&&button.dataset.browserAction===action);
  const idle=predicate=>until(()=>by('panel').getAttribute('aria-busy')==='false'&&(!predicate||predicate()));
  const submit=value=>{by('url').value=value;by('url').dispatchEvent(new Event('input',{bubbles:true}));by('navigate').dispatchEvent(new Event('submit',{bubbles:true,cancelable:true}));};
  const go=async(value,expected)=>{submit(value);await idle(()=>fx.active(S.activeWsId)?.url===expected);await until(()=>!fx.active(S.activeWsId)?.loading);await wait(30);};
  const key=(key,extra={})=>document.dispatchEvent(new KeyboardEvent('keydown',{key,ctrlKey:true,bubbles:true,cancelable:true,...extra}));
  const emitState=payload=>listeners.get('browser-workspace-state')?.({event:'browser-workspace-state',payload});
  const overlays=[];let disposed=false,finishAutomation=null,finishCommand=null;
  const widthKey='admx_agent_browser_width_v1',oldWidth=localStorage.getItem(widthKey),hiddenDescriptor=Object.getOwnPropertyDescriptor(document,'hidden');
  window.agentWorkspaceMock=null;window.agentBrowserMock=null;fx.reset();store.setActive(wsID);
  if(S.toolsTab==='browser')document.querySelector('[data-tab="skill"]').click();
  try {
    if(tools.hidden)toggle.click();document.querySelector('[data-tab="browser"]').click();
    if(!await idle(()=>by('tabs').querySelectorAll('[role="tab"]').length===1))throw Error('浏览器 mock 未完成初始化');
    const first=fx.active(wsID).id;
    check('浏览器页签可见且隐藏工具列表',!by('panel').hidden&&document.getElementById('agent-tools-list').style.display==='none'&&document.querySelector('[data-tab="browser"]').getAttribute('aria-selected')==='true');
    check('首次打开自动创建一个空标签，地址输入获得焦点',workspaceCalls.filter(call=>call.action==='new_tab').length===1&&!workspaceCalls.find(call=>call.action==='new_tab').url&&fx.active(wsID).url==='about:blank'&&!by('start').hidden&&document.activeElement===by('url'));
    check('主视口是空原生占位，截图只在默认折叠工具区',by('viewport').childNodes.length===0&&!by('panel').querySelector('iframe')&&!by('viewport').querySelector('img')&&by('tools').contains(by('preview'))&&!by('tools').open);
    await go('example.test','https://example.test/');await until(()=>fx.layout?.visible);
    check('域名补全 HTTPS，导航调用原生工作区而不自动截图',workspaceCalls.some(call=>call.action==='navigate'&&call.url==='https://example.test/'&&call.tabId===first&&call.workspaceId===wsID)&&automationCalls.length===0&&by('start').hidden);
    const rect=by('viewport').getBoundingClientRect(),bounds=fx.layout?.bounds;
    check('原生层使用 CSS 像素边界与设备缩放',fx.layout?.visible&&Math.abs(bounds.x-rect.x)<1&&Math.abs(bounds.y-rect.y)<1&&Math.abs(bounds.width-rect.width)<1&&Math.abs(bounds.height-rect.height)<1&&bounds.scale===devicePixelRatio);
    by('url').value='正在编辑的地址';by('url').dispatchEvent(new Event('input',{bubbles:true}));fx.active(wsID).title='可读的网页标题';fx.emit(wsID);
    check('宿主标题事件更新标签但保留正在编辑的地址',by('tabs').textContent.includes('可读的网页标题')&&by('url').value==='正在编辑的地址');
    await go('localhost:3000/demo','http://localhost:3000/demo');
    check('本地 host 自动补 HTTP 并启用后退',!button('back').disabled&&workspaceCalls.some(call=>call.action==='navigate'&&call.url==='http://localhost:3000/demo'));
    button('back').click();await idle(()=>fx.active(wsID).url==='https://example.test/');await until(()=>!fx.active(wsID).loading);
    check('后退恢复上一页并可前进',!button('forward').disabled&&fx.active(wsID).url==='https://example.test/');
    button('forward').click();await idle(()=>fx.active(wsID).url==='http://localhost:3000/demo');await until(()=>!fx.active(wsID).loading);
    check('前进恢复下一页',fx.active(wsID).url==='http://localhost:3000/demo'&&workspaceCalls.some(call=>call.action==='forward'));
    fx.autoComplete=false;button('reload').click();await idle(()=>fx.active(wsID).loading);
    check('刷新期间显示停止加载按钮与标签加载状态',by('reload').dataset.browserAction==='stop_loading'&&by('tabs').querySelector('[aria-busy="true"]')&&by('state').textContent==='加载中');
    by('reload').click();await idle(()=>!fx.active(wsID).loading);fx.autoComplete=true;
    check('停止加载保留网页并恢复刷新入口',workspaceCalls.some(call=>call.action==='stop_loading')&&by('reload').dataset.browserAction==='reload'&&by('start').hidden);
    const navigations=workspaceCalls.filter(call=>call.action==='navigate').length;
    submit('http://[');await wait(30);
    check('无效 URL 显示可恢复错误且不发送导航',by('feedback').classList.contains('error')&&workspaceCalls.filter(call=>call.action==='navigate').length===navigations&&!by('url').disabled);
    await go('recovered.test','https://recovered.test/');
    check('修正 URL 后继续浏览并清除错误',!by('feedback').classList.contains('error')&&fx.active(wsID).url==='https://recovered.test/');
    button('new_tab').click();await idle(()=>fx.workspace(wsID).tabs.length===2);await until(()=>fx.layout?.visible===false);
    const second=fx.active(wsID).id;
    check('新建标签显示 HTML 起始页并隐藏原生空白页',!by('start').hidden&&by('url').value===''&&fx.layout?.visible===false&&by('tabs').querySelectorAll('[role="tab"]').length===2);
    tabButton(first).click();await idle(()=>fx.workspace(wsID).activeTabId===first);await until(()=>fx.layout?.visible);
    check('切换标签恢复各自地址并保留标签顺序',by('url').value==='https://recovered.test/'&&[...by('tabs').querySelectorAll('[role="tab"]')].map(tab=>tab.dataset.browserTab).join(',')===[first,second].join(',')&&tabButton(first).getAttribute('aria-selected')==='true');
    tabButton(second,'close_tab').click();await idle(()=>fx.workspace(wsID).tabs.length===1);
    check('关闭非活动标签不改变当前网页',fx.workspace(wsID).activeTabId===first&&by('url').value==='https://recovered.test/');
    fx.shortcut('new_tab');await idle(()=>fx.workspace(wsID).tabs.length===2);fx.shortcut('close_tab');await idle(()=>fx.workspace(wsID).tabs.length===1);
    check('原生 Ctrl+T/W 转发可新建和关闭活动标签',fx.workspace(wsID).activeTabId===first&&by('tabs').querySelectorAll('[role="tab"]').length===1);
    const focusCount=workspaceCalls.filter(call=>call.action==='focus').length;
    by('viewport').focus();fx.shortcut('address');await idle();
    check('原生 Ctrl+L 聚焦并全选地址',document.activeElement===by('url')&&by('url').selectionEnd===by('url').value.length);
    check('选好工具栏目标后才交接原生焦点并丢弃旧视口请求',fx.toolbarFocusTarget===by('url').id&&workspaceCalls.filter(call=>call.action==='focus').length===focusCount);
    fx.shortcut('find');await idle();check('原生 Ctrl+F 转发打开网页查找',!by('find').hidden&&document.activeElement===by('find-text')&&fx.toolbarFocusTarget===by('find-text').id);button('find_close').click();await idle();
    const tabCount=fx.workspace(wsID).tabs.length;fx.shortcut('new_tab','inactive-workspace');await wait(30);
    check('其它工作区的原生快捷键被丢弃',fx.workspace(wsID).tabs.length===tabCount);
    key('t');await idle(()=>fx.workspace(wsID).tabs.length===2);key('w');await idle(()=>fx.workspace(wsID).tabs.length===1);key('l');
    check('HTML Ctrl+L/T/W 与原生快捷键行为一致',document.activeElement===by('url')&&fx.workspace(wsID).activeTabId===first);
    key('f');check('Ctrl+F 打开可聚焦的网页查找条',!by('find').hidden&&document.activeElement===by('find-text'));
    by('find-text').value='演示查找';by('find-text').dispatchEvent(new Event('input',{bubbles:true}));await until(()=>workspaceCalls.some(call=>call.action==='find'&&call.text==='演示查找'));
    by('find-text').dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',shiftKey:true,bubbles:true,cancelable:true}));await idle();
    check('查找支持文字与上一个匹配',workspaceCalls.some(call=>call.action==='find'&&call.text==='演示查找'&&call.direction==='previous'&&call.tabId===first));
    document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}));await idle();
    check('Esc 清除查找并保留浏览器面板',by('find').hidden&&!tools.hidden&&workspaceCalls.some(call=>call.action==='find'&&call.text===''));
    key('+');await idle(()=>fx.active(wsID).zoom>1);key('0');await idle(()=>fx.active(wsID).zoom===1);key('-');await idle(()=>fx.active(wsID).zoom<1);
    check('缩放快捷键使用数值参数并可重置',workspaceCalls.filter(call=>call.action==='zoom').every(call=>typeof call.zoom==='number'&&call.zoom>=.25&&call.zoom<=3)&&by('zoom').textContent==='90%');
    fx.active(wsID).zoom=3;fx.emit(wsID);check('缩放上限禁用放大控件',button('zoom_in').disabled);fx.active(wsID).zoom=1;fx.emit(wsID);
    key('r');await idle();await until(()=>!fx.active(wsID).loading);check('Ctrl+R 刷新当前标签',workspaceCalls.filter(call=>call.action==='reload').length>=2);
    by('menu').open=true;await until(()=>fx.layout?.visible===false);
    check('浏览器菜单展开时隐藏原生网页',fx.layout?.visible===false&&!document.getElementById('agent-browser-native-mock').getClientRects().length);
    button('devtools').click();await idle();await until(()=>fx.layout?.visible);
    by('menu').open=true;button('open_external').click();await idle();
    check('开发者工具和系统外开调用当前原生标签',workspaceCalls.some(call=>call.action==='devtools'&&call.tabId===first)&&workspaceCalls.some(call=>call.action==='open_external'&&call.tabId===first));
    const beforeFile=workspaceCalls.length;by('menu').open=true;button('pick_file').click();await idle(()=>fx.active(wsID).url.startsWith('file:'));await until(()=>fx.layout?.visible);
    check('本地文件由宿主选择且对话框期间隐藏网页',workspaceCalls.slice(beforeFile).some(call=>call.action==='layout'&&!call.visible)&&workspaceCalls.slice(beforeFile).some(call=>call.action==='pick_file'&&call.tabId===first)&&by('url').value==='file:///fixture/demo.html');
    await go('recovered.test','https://recovered.test/');
    const modal=document.createElement('div');modal.className='permission-overlay show';modal.textContent='合成权限弹窗';fixture.querySelector('.agent-root').append(modal);overlays.push(modal);await until(()=>fx.layout?.visible===false);
    check('项目实际 overlay 类出现时隐藏网页',fx.layout?.visible===false);modal.remove();await until(()=>fx.layout?.visible);
    const dialog=document.createElement('div');dialog.setAttribute('role','dialog');dialog.style.cssText='position:fixed;inset:20px;background:var(--c-panel);z-index:80';dialog.textContent='合成对话框';document.body.append(dialog);overlays.push(dialog);await until(()=>fx.layout?.visible===false);
    check('语义对话框出现时隐藏网页',fx.layout?.visible===false);dialog.remove();await until(()=>fx.layout?.visible);
    const menu=document.createElement('div');menu.setAttribute('role','menu');menu.style.cssText='position:fixed;top:0;left:0;width:20px;height:20px;z-index:80';menu.textContent='菜单';document.body.append(menu);overlays.push(menu);await wait(70);
    check('不覆盖网页的顶栏菜单不误隐藏网页',fx.layout?.visible===true);
    const currentRect=by('viewport').getBoundingClientRect();menu.style.left=currentRect.left+8+'px';menu.style.top=currentRect.top+8+'px';await until(()=>fx.layout?.visible===false);
    check('覆盖网页的下拉菜单暂时隐藏网页',fx.layout?.visible===false);menu.remove();await until(()=>fx.layout?.visible);
    const layoutCount=workspaceCalls.filter(call=>call.action==='layout').length;
    for(let i=0;i<20;i++){window.dispatchEvent(new Event('resize'));document.dispatchEvent(new Event('scroll'));}await wait(100);
    check('相同边界的 resize/scroll 合并且不逐帧 IPC',workspaceCalls.filter(call=>call.action==='layout').length-layoutCount<=1);
    const oldBrowserWidth=tools.getBoundingClientRect().width;by('maximize').click();await wait(40);
    check('最大化覆盖工作台且没有横向溢出',by('maximize').getAttribute('aria-pressed')==='true'&&Math.abs(tools.getBoundingClientRect().width-fixture.querySelector('.agent-body').getBoundingClientRect().width)<2&&document.documentElement.scrollWidth<=innerWidth);
    by('maximize').click();await wait(40);check('恢复最大化前的浏览器宽度',Math.abs(tools.getBoundingClientRect().width-oldBrowserWidth)<2);
    if(innerWidth>=1100){
      const handle=by('resize');handle.focus();handle.dispatchEvent(new KeyboardEvent('keydown',{key:'End',bubbles:true,cancelable:true}));await wait(30);
      check('键盘调整宽度夹限并保留对话空间',Number(handle.getAttribute('aria-valuenow'))<=Number(handle.getAttribute('aria-valuemax'))&&fixture.querySelector('.agent-main').getBoundingClientRect().width>=300&&document.documentElement.scrollWidth<=innerWidth);
      handle.dispatchEvent(new MouseEvent('dblclick',{bubbles:true}));
    }else check('窄屏浏览器浮层全高且分隔线隐藏',getComputedStyle(by('resize')).display==='none'&&Math.abs(tools.getBoundingClientRect().height-fixture.querySelector('.agent-body').getBoundingClientRect().height)<2);
    document.querySelector('[data-tab="session"]').click();await until(()=>fx.layout?.visible===false);
    check('会话工具保留原页签行为并隐藏原生网页',by('panel').hidden&&document.getElementById('agent-session-tools').style.display==='block'&&!tools.classList.contains('agent-browser-mode')&&fx.layout?.visible===false);
    document.querySelector('[data-tab="lsp"]').click();check('LSP 自动修复行保留',document.getElementById('agent-lsp-autofix-row').style.display==='flex');
    document.querySelector('[data-tab="skill"]').click();check('其它工具页恢复原宽度和列表',getComputedStyle(tools).position===(innerWidth>=1100?'relative':'absolute')&&document.getElementById('agent-tools-list').style.display===''&&!tools.classList.contains('agent-browser-mode'));
    document.querySelector('[data-tab="browser"]').click();await idle();await until(()=>fx.layout?.visible);
    document.getElementById('agent-input').dispatchEvent(new PointerEvent('pointerdown',{bubbles:true}));
    check('点击对话区按窗口宽度处理面板',tools.hidden===(innerWidth<1100));if(tools.hidden)toggle.click();await idle();
    document.getElementById('agent-tools-close').click();await until(()=>fx.layout?.visible===false);
    check('关闭插件面板恢复入口焦点并隐藏原生网页',tools.hidden&&document.activeElement===toggle&&fx.layout?.visible===false);
    const newBefore=workspaceCalls.filter(call=>call.action==='new_tab').length;toggle.click();await idle();await until(()=>fx.layout?.visible);
    check('重新展开保留原有标签而不重复创建',workspaceCalls.filter(call=>call.action==='new_tab').length===newBefore&&fx.workspace(wsID).activeTabId===first);
    fixture.hidden=true;fixture.inert=true;await until(()=>fx.layout?.visible===false);check('离开 Agent 页面时隐藏原生层',fx.layout?.visible===false);fixture.hidden=false;fixture.inert=false;await until(()=>fx.layout?.visible);
    Object.defineProperty(document,'hidden',{configurable:true,value:true});document.dispatchEvent(new Event('visibilitychange'));await until(()=>fx.layout?.visible===false);check('文档不可见时隐藏原生层',fx.layout?.visible===false);
    if(hiddenDescriptor)Object.defineProperty(document,'hidden',hiddenDescriptor);else delete document.hidden;document.dispatchEvent(new Event('visibilitychange'));await until(()=>fx.layout?.visible);
    by('tools').open=true;tool('read').click();await idle(()=>by('output').textContent==='合成页面内容');tool('screenshot').click();await idle(()=>!by('preview').hidden);
    check('页面读取与截图仅更新工具区',by('output').textContent==='合成页面内容'&&!by('preview').hidden&&by('viewport').childNodes.length===0&&by('tools').contains(by('image')));
    by('elements').querySelector('button').click();by('text').value='填写内容';tool('fill').click();await idle();
    check('选择页面元素并填写内容绑定当前原生标签',automationCalls.some(call=>call.action==='fill'&&call.selector==='#test'&&call.text==='填写内容'&&call.workspaceId===wsID&&call.tabId===first));
    window.agentBrowserMock=async args=>{if(args.action==='click')throw Error('目标元素不存在');return fx.automation(args);};tool('click').click();await idle();
    check('元素操作失败后保留会话、输入与截图且可继续读取',by('feedback').textContent.includes('目标元素不存在')&&by('state').textContent==='就绪'&&!tool('read').disabled&&!by('preview').hidden&&by('selector').value==='#test'&&by('text').value==='填写内容');
    window.agentBrowserMock=null;tool('click').click();await idle();check('修正元素操作后可以继续读取',!by('feedback').classList.contains('error')&&by('output').textContent==='合成页面内容');
    tool('console').click();await idle();check('控制台输出使用合成记录',by('output').textContent.includes('[info] 合成控制台记录'));
    window.agentBrowserMock=args=>args.action==='read'?new Promise(resolve=>{finishAutomation=()=>resolve({running:true,tabId:args.tabId,url:'https://old.test/',text:'旧工作区结果',screenshot:'old'});}):fx.automation(args);
    tool('read').click();if(!await until(()=>!!finishAutomation))throw Error('旧工作区读取请求未发出，状态='+by('state').textContent+' busy='+by('panel').getAttribute('aria-busy'));store.registerWorkspace('browser-other');store.setActive('browser-other');render.renderMessages();await idle(()=>!!fx.active('browser-other'));
    finishAutomation();finishAutomation=null;await wait(40);
    check('工作区切换清空敏感预览且丢弃迟到结果',by('preview').hidden&&!by('output').textContent.includes('旧工作区结果')&&by('selector').value===''&&by('text').value==='');
    window.agentBrowserMock=null;await go('other.test','https://other.test/');await until(()=>fx.layout?.workspaceId==='browser-other'&&fx.layout?.visible);
    emitState({supported:true,workspaceId:wsID,activeTabId:'stale',tabs:[{id:'stale',url:'https://stale.test/',title:'旧事件',zoom:1}]});await wait(30);
    check('非活动工作区事件不覆盖标签或布局',!by('tabs').textContent.includes('旧事件')&&by('url').value==='https://other.test/'&&fx.layout?.workspaceId==='browser-other');
    window.agentWorkspaceMock=args=>args.action==='navigate'&&args.workspaceId==='browser-other'?new Promise(resolve=>{finishCommand=()=>resolve({supported:true,workspaceId:'browser-other',activeTabId:'late',tabs:[{id:'late',url:'https://late.test/',title:'迟到工作区',zoom:1}]});}):fx.invoke(args);
    submit('late.test');await until(()=>!!finishCommand);store.setActive(wsID);render.renderMessages();await idle(()=>by('tabs').textContent.includes('演示网页')&&by('url').value==='https://recovered.test/');
    check('慢工作区命令不阻塞其它工作区状态恢复',by('url').value==='https://recovered.test/'&&by('tabs').querySelectorAll('[role="tab"]').length===1);
    finishCommand();finishCommand=null;await wait(40);window.agentWorkspaceMock=null;
    check('迟到工作区命令结果被丢弃',!by('tabs').textContent.includes('迟到工作区')&&by('url').value==='https://recovered.test/');
    const stale=fx.snapshot(wsID);stale.tabs[0].title='过期状态回复';window.agentWorkspaceMock=args=>args.action==='reload'?new Promise(resolve=>{finishCommand=()=>resolve(stale);}):fx.invoke(args);
    button('reload').click();await until(()=>!!finishCommand);fx.active(wsID).title='事件中的最新标题';fx.emit(wsID);finishCommand();finishCommand=null;await idle();window.agentWorkspaceMock=null;
    check('迟到回复不能覆盖更新的宿主状态事件',by('tabs').textContent.includes('事件中的最新标题')&&!by('tabs').textContent.includes('过期状态回复'));
    const comeback=fx.snapshot(wsID);comeback.tabs[0].title='A 切换前的过期回复';window.agentWorkspaceMock=args=>args.action==='reload'&&args.workspaceId===wsID?new Promise(resolve=>{finishCommand=()=>resolve(comeback);}):fx.invoke(args);
    button('reload').click();await until(()=>!!finishCommand);const switchStart=workspaceCalls.length;
    store.setActive('browser-other');render.renderMessages();await idle(()=>by('url').value==='https://other.test/');store.setActive(wsID);render.renderMessages();fx.active(wsID).title='A 返回后的有效状态';fx.emit(wsID);
    finishCommand();finishCommand=null;await idle();window.agentWorkspaceMock=null;
    check('A→B→A 切换代数丢弃同名工作区的旧请求',by('tabs').textContent.includes('A 返回后的有效状态')&&!by('tabs').textContent.includes('A 切换前的过期回复'));
    check('工作区切换先隐藏旧原生布局',workspaceCalls.slice(switchStart).some(call=>call.action==='layout'&&call.workspaceId===wsID&&!call.visible)&&workspaceCalls.slice(switchStart).some(call=>call.action==='layout'&&call.workspaceId==='browser-other'&&!call.visible));
    window.agentBrowserMock=args=>args.action==='read'?new Promise(resolve=>{finishAutomation=()=>resolve({running:true,tabId:args.tabId,text:'旧标签页结果'});}):fx.automation(args);
    by('tools').open=true;if(!await until(()=>{if(finishAutomation)return true;if(tool('read').disabled)return false;tool('read').click();return !!finishAutomation;}))throw Error('切标签前的读取请求未发出');button('new_tab').click();await idle(()=>fx.workspace(wsID).tabs.length===2);finishAutomation();finishAutomation=null;await wait(30);
    check('切换标签后丢弃旧标签的自动化结果',!by('output').textContent.includes('旧标签页结果')&&by('preview').hidden&&by('selector').value==='');
    window.agentBrowserMock=null;fx.shortcut('close_tab');await idle(()=>fx.workspace(wsID).tabs.length===1);
    window.agentBrowserMock=async()=>{throw Error('模拟浏览器断连');};window.agentWorkspaceMock=args=>{if(args.action==='status'){fx.workspace(wsID).tabs=[];fx.workspace(wsID).activeTabId='';}return fx.invoke(args);};tool('read').click();await idle();
    check('断连后核对原生状态并允许新建标签恢复',by('feedback').textContent.includes('模拟浏览器断连')&&by('state').textContent==='无标签页'&&by('preview').hidden&&!button('new_tab').disabled);
    window.agentBrowserMock=null;window.agentWorkspaceMock=null;button('new_tab').click();await idle(()=>fx.workspace(wsID).tabs.length===1);await go('reconnect.test','https://reconnect.test/');
    check('断连后新标签可继续导航',by('url').value==='https://reconnect.test/'&&!by('feedback').classList.contains('error'));
    const beforeCloseAll=workspaceCalls.filter(call=>call.action==='new_tab').length;button('close_workspace').click();await idle(()=>fx.workspace(wsID).tabs.length===0);await until(()=>fx.layout?.visible===false);await wait(50);
    check('关闭整个浏览器工作区后显示空态而不自动重建标签',!by('start').hidden&&by('tabs').querySelectorAll('[role="tab"]').length===0&&workspaceCalls.filter(call=>call.action==='new_tab').length===beforeCloseAll);
    button('new_tab').click();await idle(()=>fx.workspace(wsID).tabs.length===1);fx.shortcut('close_tab');await idle(()=>fx.workspace(wsID).tabs.length===0);
    check('关闭最后一个标签后仍能新建并继续使用',!button('new_tab').disabled&&!by('start').hidden&&by('url').value==='');
    button('new_tab').click();await idle(()=>fx.workspace(wsID).tabs.length===1);await go('reconnect.test','https://reconnect.test/');
    fx.workspace(wsID).supported=false;fx.workspace(wsID).message='演示平台暂不支持';fx.emit(wsID);await until(()=>fx.layout?.visible===false);
    check('不支持的平台显示原因并禁用网页控件',by('start-note').textContent==='演示平台暂不支持'&&by('url').disabled&&button('new_tab').disabled&&!by('retry').hidden&&fx.layout?.visible===false);
    fx.workspace(wsID).supported=true;by('retry').click();await idle(()=>!by('url').disabled);await until(()=>fx.layout?.visible);
    const layouts=workspaceCalls.filter(call=>call.action==='layout');check('所有工作区布局 sequence 全局严格递增且为安全整数',layouts.every((call,index)=>Number.isSafeInteger(call.sequence)&&call.sequence>=0&&(!index||call.sequence>layouts[index-1].sequence)));
    disposePluginPanel();disposed=true;const afterDispose=workspaceCalls.filter(call=>call.action==='layout').length;window.dispatchEvent(new Event('resize'));document.dispatchEvent(new Event('scroll'));await wait(80);
    check('dispose 隐藏原生层并清除事件、观察器和布局监听',fx.layout?.visible===false&&!listeners.has('browser-workspace-state')&&!listeners.has('browser-workspace-shortcut')&&workspaceCalls.filter(call=>call.action==='layout').length===afterDispose);
  } finally {
    if(finishAutomation)finishAutomation();if(finishCommand)finishCommand();overlays.forEach(element=>element.remove());fixture.hidden=false;fixture.inert=false;
    if(hiddenDescriptor)Object.defineProperty(document,'hidden',hiddenDescriptor);else delete document.hidden;
    window.agentBrowserMock=null;window.agentWorkspaceMock=null;store.setActive(wsID);if(!disposed)disposePluginPanel();
    S.toolsTab='skill';fx.reset();disposePluginPanel=bindPluginPanel(fixture);if(!tools.hidden)document.getElementById('agent-tools-close').click();
    if(oldWidth===null)localStorage.removeItem(widthKey);else localStorage.setItem(widthKey,oldWidth);seed();
  }
  console.table(results);window.agentPluginRegressionResults=results;if(results.some(item=>!item.pass))throw Error(JSON.stringify(results));return results;
};
window.runAgentBrowserWorkspaceRegressions=window.runAgentPluginRegressions;
window.showBrowserWorkspacePreview=async(theme='light')=>{
  document.documentElement.dataset.theme=theme;window.agentWorkspaceMock=null;window.agentBrowserMock=null;store.setActive(wsID);window.agentBrowserFixture.reset();window.agentBrowserFixture.emit(wsID);
  if(S.toolsTab==='browser')document.querySelector('[data-tab="skill"]').click();if(document.getElementById('agent-tools-section').hidden)document.getElementById('agent-tools-toggle').click();document.querySelector('[data-tab="browser"]').click();
  await until(()=>!!window.agentBrowserFixture.active(wsID)&&document.getElementById('agent-browser-panel').getAttribute('aria-busy')==='false');
  document.getElementById('agent-browser-url').value='preview.test';document.getElementById('agent-browser-navigate').dispatchEvent(new Event('submit',{bubbles:true,cancelable:true}));await until(()=>window.agentBrowserFixture.layout?.visible);return window.agentBrowserFixture.snapshot(wsID);
};
window.runAgentPerformanceRegressions = async () => {
  const results=[],check=(name,pass)=>results.push({name,pass:!!pass});
  const first=recordedMessages(),last=[message('cache-u','新轮','user'),message('cache-a','首段')];
  store.cancelRun(wsID);store.setMessages(wsID,[...first,...last]);render.renderMessages();
  const round=document.querySelector('.msg-round');render.expandRound(round);
  const original=round.querySelector('[data-msgid="recorded-reply"]'),stats=round.querySelector('.msg-round-stats');
  const observer=new MutationObserver(()=>{});observer.observe(stats,{subtree:true,attributes:true,childList:true,characterData:true});
  try {
    store.updateMessage(wsID,{...last[1],parts:[{type:'text',data:{text:'末次'}}]});render.renderMessages();
    check('末轮更新保留历史正文节点且不写历史统计',original===round.querySelector('[data-msgid="recorded-reply"]')&&observer.takeRecords().length===0);
    const changed={...first[1],parts:[{type:'text',data:{text:'等长替换'}},{type:'finish',data:{reason:'stop',model_metrics:{...sampleMetrics,prompt_tokens:100,completion_tokens:20,cached_prompt_tokens:50}}}]};
    store.updateMessage(wsID,changed);render.renderMessages();await until(()=>round.textContent.includes('等长替换'));
    check('历史消息替换同步正文与统计',round.textContent.includes('等长替换')&&stats.querySelector('[data-metric="cache"] .msg-round-metric-value').textContent==='50%');
    store.startRun(wsID,'parallel-session','parallel-run');render.renderMessages();
    check('历史缓存不阻止其它会话运行时禁用撤销',round.querySelector('.msg-round-undo').classList.contains('msg-round-undo-blocked'));
    store.cancelRun(wsID);render.renderMessages();
    check('运行结束后历史撤销恢复',!round.querySelector('.msg-round-undo').classList.contains('msg-round-undo-blocked'));
  } finally {observer.disconnect();store.cancelRun(wsID);seed();}
  if(results.some(item=>!item.pass))throw Error(JSON.stringify(results));return results;
};
// 同一页面、相同模板和合成消息，用于修改前后的重复测量。
window.runAgentRenderBenchmark = async ({counts=[500,1000,2000],iterations=21}={}) => {
  const samples=[],area=document.getElementById('agent-msg-area');
  const stats=values=>{const sorted=[...values].sort((a,b)=>a-b);return {median:sorted[Math.floor(sorted.length/2)],p95:sorted[Math.ceil(sorted.length*.95)-1]};};
  try {
    for(const count of counts) {
      store.startRun(wsID,sid,'benchmark');S.manualScrollMode=false;
      const messages=Array.from({length:count},(_,i)=>message('bench-'+i,i%2?'合成回复 '+i+'：保留流式正文、轮级性能和历史记录。':'请检查合成任务 '+i,i%2?'assistant':'user'));
      for(let i=1;i<count-1;i+=2)messages[i].parts.push({type:'finish',data:{reason:'stop',model_metrics:sampleMetrics}});
      const cold=[];
      for(let n=0;n<3;n++) {
        area.replaceChildren();store.setMessages(wsID,messages);
        const start=performance.now();render.renderMessages();area.getBoundingClientRect();cold.push(performance.now()-start);
        await wait(30);
      }
      const updates=[];
      for(let n=0;n<iterations+3;n++) {
        const last={...messages[count-1],parts:[{type:'text',data:{text:'末条流式更新 '+n}}]};
        const next=messages.slice();next[count-1]=last;store.setMessages(wsID,next);
        const start=performance.now();render.renderMessages();area.getBoundingClientRect();const elapsed=performance.now()-start;
        if(n>=3)updates.push(elapsed);
        await wait(20);
      }
      samples.push({messages:count,rounds:Math.ceil(count/2),initial:stats(cold),update:stats(updates)});
    }
  } finally {seed();}
  const result={userAgent:navigator.userAgent,viewport:[innerWidth,innerHeight],iterations,samples};
  window.agentRenderBenchmark=result;return result;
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
}).listen(19486, "127.0.0.1", () => console.log("UI mock 回归：http://127.0.0.1:19486/；运行 await runAgentRedesignRegressions()、await runAgentPerformanceRegressions()、await runAgentPluginRegressions()；演示 await showBrowserWorkspacePreview('light')"));
