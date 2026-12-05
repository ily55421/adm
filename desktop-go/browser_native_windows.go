//go:build windows

package main

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// 只封装已核对的基础 WebView2 COM 槽位，避免依赖生成绑定中的 ABI 错误。
// Controller 和 Core 的所有调用只能在其专用 STA 线程执行。
type browserNativeCOM struct{ vtable *[80]uintptr }

//go:uintptrescapes
func (p *browserNativeCOM) call(index int, args ...uintptr) error {
	if p == nil {
		return fmt.Errorf("浏览器原生对象已关闭")
	}
	values := append([]uintptr{uintptr(unsafe.Pointer(p))}, args...)
	hr, _, _ := syscall.SyscallN(p.vtable[index], values...)
	runtime.KeepAlive(p)
	if int32(hr) < 0 {
		return fmt.Errorf("WebView2 HRESULT 0x%08X", uint32(hr))
	}
	return nil
}

func (p *browserNativeCOM) addRef() {
	if p != nil {
		_ = p.call(1)
	}
}
func (p *browserNativeCOM) release() {
	if p != nil {
		_ = p.call(2)
	}
}
func (p *browserNativeCOM) object(index int, args ...uintptr) (*browserNativeCOM, error) {
	var out *browserNativeCOM
	var pin runtime.Pinner
	pin.Pin(&out)
	defer pin.Unpin()
	args = append(args, uintptr(unsafe.Pointer(&out)))
	err := p.call(index, args...)
	return out, err
}
func (p *browserNativeCOM) text(index, limit int) (string, error) {
	var out *uint16
	if err := p.call(index, uintptr(unsafe.Pointer(&out))); err != nil {
		return "", err
	}
	if out == nil {
		return "", nil
	}
	defer browserCoTaskMemFree.Call(uintptr(unsafe.Pointer(out)))
	return browserNativeText(out, limit), nil
}
func (p *browserNativeCOM) boolean(index int) bool {
	var value int32
	_ = p.call(index, uintptr(unsafe.Pointer(&value)))
	return value != 0
}
func (p *browserNativeCOM) navigate(raw string) error {
	text, err := windows.UTF16PtrFromString(raw)
	if err != nil {
		return err
	}
	return p.call(5, uintptr(unsafe.Pointer(text)))
}

// 原生字符串在回调返回前复制；大小有界，不能把浏览器内容留作悬垂指针。
func browserNativeText(p *uint16, max int) string {
	if p == nil {
		return ""
	}
	units := make([]uint16, 0, 256)
	for i := 0; i < max; i++ {
		value := *(*uint16)(unsafe.Add(unsafe.Pointer(p), i*2))
		if value == 0 {
			break
		}
		units = append(units, value)
	}
	return windows.UTF16ToString(units)
}

type browserNativeCallback struct {
	vtable *[4]uintptr
	refs   atomic.Int32
	pin    runtime.Pinner
	invoke func(uintptr, unsafe.Pointer)
}

var browserNativeCallbacks sync.Map
var browserIUnknown = windows.GUID{Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
var browserCallbackVtable = [4]uintptr{
	windows.NewCallback(func(c *browserNativeCallback, iid *windows.GUID, out *unsafe.Pointer) uintptr {
		if out == nil {
			return 0x80004003
		}
		*out = nil
		// 不谎报 IAgileObject；回调与控制器仍属于创建它们的 STA。
		if iid == nil || *iid != browserIUnknown {
			return 0x80004002
		}
		*out = unsafe.Pointer(c)
		c.refs.Add(1)
		return 0
	}),
	windows.NewCallback(func(c *browserNativeCallback) uintptr { return uintptr(c.refs.Add(1)) }),
	windows.NewCallback(func(c *browserNativeCallback) uintptr {
		refs := c.refs.Add(-1)
		if refs == 0 {
			browserNativeCallbacks.Delete(c)
			c.pin.Unpin()
		}
		return uintptr(refs)
	}),
	windows.NewCallback(func(c *browserNativeCallback, first uintptr, second unsafe.Pointer) uintptr {
		c.invoke(first, second)
		return 0
	}),
}

func newBrowserNativeCallback(fn func(uintptr, unsafe.Pointer)) *browserNativeCallback {
	c := &browserNativeCallback{vtable: &browserCallbackVtable, invoke: fn}
	c.refs.Store(1)
	c.pin.Pin(c)
	browserNativeCallbacks.Store(c, struct{}{})
	return c
}
func (c *browserNativeCallback) release() {
	refs := c.refs.Add(-1)
	if refs == 0 {
		browserNativeCallbacks.Delete(c)
		c.pin.Unpin()
	}
}

type browserNativeEvent struct {
	source *browserNativeCOM
	remove int
	token  int64
}

func (t *browserNativeTab) on(source *browserNativeCOM, add int, fn func(*browserNativeCOM)) error {
	callback := newBrowserNativeCallback(func(_ uintptr, ptr unsafe.Pointer) {
		if !t.closed && !t.workspace.closed {
			fn((*browserNativeCOM)(ptr))
		}
	})
	var token int64
	err := source.call(add, uintptr(unsafe.Pointer(callback)), uintptr(unsafe.Pointer(&token)))
	callback.release()
	if err == nil {
		t.events = append(t.events, browserNativeEvent{source, add + 1, token})
	}
	return err
}

var (
	browserUser32            = windows.NewLazySystemDLL("user32.dll")
	browserOle32             = windows.NewLazySystemDLL("ole32.dll")
	browserCoInit            = browserOle32.NewProc("CoInitializeEx")
	browserCoUninit          = browserOle32.NewProc("CoUninitialize")
	browserCoTaskMemFree     = browserOle32.NewProc("CoTaskMemFree")
	browserGetMessage        = browserUser32.NewProc("GetMessageW")
	browserPeekMessage       = browserUser32.NewProc("PeekMessageW")
	browserTranslateMessage  = browserUser32.NewProc("TranslateMessage")
	browserDispatchMessage   = browserUser32.NewProc("DispatchMessageW")
	browserPostThreadMessage = browserUser32.NewProc("PostThreadMessageW")
	browserCreateWindow      = browserUser32.NewProc("CreateWindowExW")
	browserDestroyWindow     = browserUser32.NewProc("DestroyWindow")
	browserSetWindowPos      = browserUser32.NewProc("SetWindowPos")
	browserShowWindow        = browserUser32.NewProc("ShowWindow")
	browserGetClientRect     = browserUser32.NewProc("GetClientRect")
	browserEnumWindows       = browserUser32.NewProc("EnumWindows")
	browserGetWindowPID      = browserUser32.NewProc("GetWindowThreadProcessId")
	browserGetClassName      = browserUser32.NewProc("GetClassNameW")
	browserGetKeyState       = browserUser32.NewProc("GetKeyState")
	browserGetAsyncKeyState  = browserUser32.NewProc("GetAsyncKeyState")
	browserPostWindowMessage = browserUser32.NewProc("PostMessageW")
)

const browserTaskMessage = 0x8000 + 173

type browserWinRect struct{ Left, Top, Right, Bottom int32 }
type browserWinMessage struct {
	Hwnd           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Point          struct{ X, Y int32 }
	Private        uint32
}

func browserFindParent() uintptr {
	var parent uintptr
	callback := windows.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		var pid uint32
		browserGetWindowPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid != windows.GetCurrentProcessId() {
			return 1
		}
		name := make([]uint16, 128)
		browserGetClassName.Call(hwnd, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
		if windows.UTF16ToString(name) == "wailsWindow" {
			parent = hwnd
			return 0
		}
		return 1
	})
	browserEnumWindows.Call(callback, 0)
	return parent
}

func browserCreateChild(parent uintptr) (uintptr, error) {
	class, _ := windows.UTF16PtrFromString("STATIC")
	title, _ := windows.UTF16PtrFromString("ADMX Embedded Browser")
	// 原生子窗口拥有自己的 STA；外部网页不注册 Wails IPC、host object 或资源桥。
	hwnd, _, err := browserCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)), 0x40000000|0x02000000|0x04000000, 0, 0, 1, 1, parent, 0, 0, 0)
	if hwnd == 0 {
		return 0, fmt.Errorf("创建浏览器子窗口失败：%v", err)
	}
	return hwnd, nil
}

func browserKeyDown(key uintptr) bool {
	value, _, _ := browserGetKeyState.Call(key)
	// WebView2 的键盘事件可能来自另一条输入队列；补充当前物理组合键状态。
	physical, _, _ := browserGetAsyncKeyState.Call(key)
	return int16(value) < 0 || int16(physical) < 0
}
