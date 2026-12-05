/*
 * Tauri IPC 兼容层。
 *
 * 业务前端（src/）通过 window.__TAURI__.core.invoke / window.__TAURI__.event.listen
 * 调用桌面能力。Go 宿主把这些调用统一转发到 main.App.TauriInvoke，并把 Wails 事件
 * 适配成 Tauri 的 { event, payload } 回调形状。
 *
 * 必须在业务脚本之前加载。
 */
(function () {
  "use strict";

  function binding() {
    var root = window.go;
    return root && root.main && root.main.App ? root.main.App : null;
  }

  function encodeArgs(args) {
    if (!args || typeof args !== "object") return "{}";
    try {
      return JSON.stringify(args);
    } catch (_) {
      return "{}";
    }
  }

  function invoke(command, args) {
    var api = binding();
    if (!api || typeof api.TauriInvoke !== "function") {
      return Promise.reject("Go 桌面桥接尚未就绪：" + command);
    }
    return api.TauriInvoke(String(command), encodeArgs(args)).then(function (raw) {
      if (raw === null || raw === undefined || raw === "") return null;
      if (typeof raw !== "string") return raw;
      try {
        return JSON.parse(raw);
      } catch (_) {
        return raw;
      }
    });
  }

  function listen(name, handler) {
    var runtime = window.runtime;
    if (!runtime || typeof runtime.EventsOn !== "function") {
      return Promise.resolve(function () {});
    }
    var eventName = String(name);
    runtime.EventsOn(eventName, function (data) {
      try {
        handler({ event: eventName, payload: data });
      } catch (error) {
        console.error("[tauri-shim] 事件回调失败:", eventName, error);
      }
    });
    return Promise.resolve(function () {
      try {
        if (typeof runtime.EventsOff === "function") runtime.EventsOff(eventName);
      } catch (_) {}
    });
  }

  var api = { core: { invoke: invoke }, event: { listen: listen } };
  // 业务前端两套写法都读，全部指向同一实现。
  window.__TAURI__ = api;
  window.__TAURI_INTERNALS__ = { invoke: invoke, listen: listen };
})();