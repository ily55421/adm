//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func (t *browserNativeTab) cdp(ctx context.Context, method string, params any, done func(json.RawMessage, error)) {
	if err := ctx.Err(); err != nil {
		done(nil, err)
		return
	}
	if t.closed || t.core == nil {
		done(nil, fmt.Errorf("浏览器标签页已关闭"))
		return
	}
	encoded, err := json.Marshal(params)
	if err != nil {
		done(nil, err)
		return
	}
	name, _ := windows.UTF16PtrFromString(method)
	payload, _ := windows.UTF16PtrFromString(string(encoded))
	callback := newBrowserNativeCallback(func(code uintptr, ptr unsafe.Pointer) {
		if err := ctx.Err(); err != nil {
			done(nil, err)
			return
		}
		if t.closed {
			done(nil, fmt.Errorf("浏览器标签页已关闭"))
			return
		}
		if int32(code) < 0 {
			done(nil, fmt.Errorf("浏览器操作失败：0x%08X", uint32(code)))
			return
		}
		text := browserNativeText((*uint16)(ptr), browserMaxWireMessage)
		if len(text) > browserMaxWireMessage || !json.Valid([]byte(text)) {
			done(nil, fmt.Errorf("浏览器返回结果过大或无效"))
			return
		}
		done(json.RawMessage(text), nil)
	})
	err = t.core.call(36, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(payload)), uintptr(unsafe.Pointer(callback)))
	callback.release()
	if err != nil {
		done(nil, err)
	}
}

func (h *windowsBrowserWorkspace) cdp(ctx context.Context, workspace, tabID, method string, params any) (json.RawMessage, error) {
	value, err := h.request(ctx, func(done func(any, error)) {
		ws := h.workspaces[workspace]
		if ws == nil {
			done(nil, fmt.Errorf("浏览器工作区已关闭"))
			return
		}
		tab := ws.tab(tabID)
		if tab == nil {
			done(nil, fmt.Errorf("浏览器标签页已关闭"))
			return
		}
		tab.cdp(ctx, method, params, func(data json.RawMessage, err error) { done(data, err) })
	})
	if err != nil {
		return nil, err
	}
	return value.(json.RawMessage), nil
}

func (h *windowsBrowserWorkspace) evaluate(ctx context.Context, workspace, tabID, script string, out any) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(browserOperationTimeout)
	}
	data, err := h.cdp(ctx, workspace, tabID, "Runtime.evaluate", map[string]any{"expression": script, "returnByValue": true, "awaitPromise": false, "userGesture": true, "timeout": max(1, time.Until(deadline).Milliseconds())})
	if err != nil {
		return err
	}
	var response struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	if json.Unmarshal(data, &response) != nil || (len(response.Exception) > 0 && string(response.Exception) != "null") || len(response.Result.Value) == 0 {
		return fmt.Errorf("页面执行失败或执行上下文已变化")
	}
	if err := json.Unmarshal(response.Result.Value, out); err != nil {
		return fmt.Errorf("页面返回结果无效：%w", err)
	}
	return nil
}

func (h *windowsBrowserWorkspace) waitDocument(ctx context.Context, workspace, tabID string) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("等待页面就绪超时：%w", ctx.Err())
		case <-ticker.C:
		}
		value, err := h.request(ctx, func(done func(any, error)) {
			ws := h.workspaces[workspace]
			if ws == nil {
				done(nil, fmt.Errorf("浏览器工作区已关闭"))
				return
			}
			tab := ws.tab(tabID)
			if tab == nil {
				done(nil, fmt.Errorf("浏览器标签页已关闭"))
				return
			}
			done(tab.state, nil)
		})
		if err != nil {
			return err
		}
		state := value.(browserWorkspaceTab)
		if state.Loading {
			continue
		}
		if state.Error != "" {
			return fmt.Errorf("%s", state.Error)
		}
		var ready bool
		if err := h.evaluate(ctx, workspace, tabID, `document.readyState === "interactive" || document.readyState === "complete"`, &ready); err == nil && ready {
			return nil
		}
		select {
		case <-h.done:
			return fmt.Errorf("浏览器线程已退出")
		default:
		}
	}
}

func (h *windowsBrowserWorkspace) Automate(ctx context.Context, req browserAutomationRequest) (browserAutomationResult, error) {
	var result browserAutomationResult
	if err := req.validate(); err != nil {
		return result, err
	}
	state, err := h.Execute(ctx, browserWorkspaceRequest{WorkspaceID: req.WorkspaceID, Action: "status"})
	if err != nil {
		return result, err
	}
	if req.Action == "stop" {
		_, err = h.Execute(ctx, browserWorkspaceRequest{WorkspaceID: req.WorkspaceID, Action: "close_workspace"})
		return result, err
	}
	if len(state.Tabs) == 0 && req.Action == "start" {
		state, err = h.Execute(ctx, browserWorkspaceRequest{WorkspaceID: req.WorkspaceID, Action: "new_tab", URL: req.URL})
		if err != nil {
			return result, err
		}
	}
	tabID := req.TabID
	if tabID == "" {
		tabID = state.ActiveTabID
	}
	var tab browserWorkspaceTab
	found := false
	for _, item := range state.Tabs {
		if item.ID == tabID {
			tab = item
			found = true
			break
		}
	}
	if !found {
		if req.Action == "status" {
			return result, nil
		}
		return result, fmt.Errorf("当前工作区没有可操作的浏览器标签页")
	}
	result = browserAutomationResult{Running: true, TabID: tabID, URL: tab.URL, Title: tab.Title}
	if req.Action == "status" {
		return result, nil
	}
	if (req.Action == "start" || req.Action == "navigate") && req.URL != "" {
		_, err = h.Execute(ctx, browserWorkspaceRequest{WorkspaceID: req.WorkspaceID, Action: "navigate", TabID: tabID, URL: req.URL})
		if err != nil {
			return result, err
		}
	}
	if err = h.waitDocument(ctx, req.WorkspaceID, tabID); err != nil {
		return result, err
	}
	switch req.Action {
	case "read":
		if err = h.evaluate(ctx, req.WorkspaceID, tabID, browserReadScript, &result); err != nil {
			return result, err
		}
		result.Text = browserBoundText(result.Text, browserMaxBodyText)
		if len(result.Elements) > browserMaxElements {
			result.Elements = result.Elements[:browserMaxElements]
		}
		kept := result.Elements[:0]
		for _, el := range result.Elements {
			if el.Selector == "" || len(el.Selector) > browserMaxSelector {
				continue
			}
			el.Text = browserBoundText(el.Text, browserMaxElementText)
			el.Tag = browserBoundText(el.Tag, 32)
			el.Type = browserBoundText(el.Type, 32)
			kept = append(kept, el)
		}
		result.Elements = kept
	case "click", "fill":
		var action struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		}
		if err = h.evaluate(ctx, req.WorkspaceID, tabID, browserDOMActionScript(req, true), &action); err != nil {
			return result, err
		}
		if !action.OK {
			return result, browserElementError("浏览器操作失败：" + browserBoundText(action.Message, 300))
		}
		if err = h.waitDocument(ctx, req.WorkspaceID, tabID); err != nil {
			return result, err
		}
	case "screenshot":
		data, err := h.cdp(ctx, req.WorkspaceID, tabID, "Page.captureScreenshot", map[string]any{"format": "png", "fromSurface": true, "captureBeyondViewport": false})
		if err != nil {
			return result, err
		}
		var shot struct {
			Data string `json:"data"`
		}
		if json.Unmarshal(data, &shot) != nil || len(shot.Data) > base64.StdEncoding.EncodedLen(browserMaxScreenshot) {
			return result, fmt.Errorf("浏览器截图过大或无效")
		}
		image, err := base64.StdEncoding.DecodeString(shot.Data)
		if err != nil || len(image) > browserMaxScreenshot {
			return result, fmt.Errorf("浏览器未返回有效 PNG")
		}
		config, err := png.DecodeConfig(bytes.NewReader(image))
		if err != nil || config.Width < 1 || config.Height < 1 || config.Width > 16384 || config.Height > 16384 {
			return result, fmt.Errorf("浏览器 PNG 尺寸无效")
		}
		result.Screenshot = shot.Data
	case "console":
		value, err := h.request(ctx, func(done func(any, error)) {
			ws := h.workspaces[req.WorkspaceID]
			if ws == nil {
				done(nil, fmt.Errorf("浏览器工作区已关闭"))
				return
			}
			t := ws.tab(tabID)
			if t == nil {
				done(nil, fmt.Errorf("浏览器标签页已关闭"))
				return
			}
			done(append([]browserAutomationConsole{}, t.console...), nil)
		})
		if err != nil {
			return result, err
		}
		result.Console = value.([]browserAutomationConsole)
	}
	var metadata struct{ URL, Title string }
	if err = h.evaluate(ctx, req.WorkspaceID, tabID, browserMetadataScript, &metadata); err != nil {
		return result, err
	}
	result.Running = true
	result.TabID = tabID
	result.URL = browserBoundText(metadata.URL, browserMaxURL)
	result.Title = browserBoundText(metadata.Title, 512)
	return result, nil
}

// 内嵌页保留原生新窗口行为；本地链接仍由 NavigationStarting 的目录授权校验。
func browserDOMActionScript(req browserAutomationRequest, embedded bool) string {
	if !embedded {
		return browserActionScript(req)
	}
	payload, _ := json.Marshal(struct {
		Action   string `json:"action"`
		Selector string `json:"selector"`
		Text     string `json:"text"`
	}{req.Action, req.Selector, req.Text})
	return `((p)=>{try{
    const el=document.querySelector(p.selector);
    if(!el)return {ok:false,message:"未找到匹配元素"};
    if(el.disabled||!el.getClientRects().length||getComputedStyle(el).visibility==="hidden")return {ok:false,message:"元素不可操作"};
    el.scrollIntoView({block:"center",inline:"center"});
    if(p.action==="click"){el.click();return {ok:true};}
    if(el.readOnly)return {ok:false,message:"元素只读"};
    el.focus();
    if(el instanceof HTMLInputElement||el instanceof HTMLTextAreaElement){
      if(el instanceof HTMLInputElement&&["file","checkbox","radio","button","submit","reset","image","hidden"].includes(el.type))return {ok:false,message:"该输入类型不支持 fill"};
      const proto=el instanceof HTMLTextAreaElement?HTMLTextAreaElement.prototype:HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto,"value").set.call(el,p.text);
    }else if(el instanceof HTMLSelectElement){
      if(![...el.options].some(o=>o.value===p.text))return {ok:false,message:"未找到对应选项"};
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype,"value").set.call(el,p.text);
    }else if(el.isContentEditable)el.textContent=p.text;
    else return {ok:false,message:"元素不是可填写控件"};
    el.dispatchEvent(new Event("input",{bubbles:true}));el.dispatchEvent(new Event("change",{bubbles:true}));return {ok:true};
  }catch(_){return {ok:false,message:"选择器无效或元素操作失败"};}})(` + string(payload) + `)`
}
