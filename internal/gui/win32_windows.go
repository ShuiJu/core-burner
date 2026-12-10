package gui

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmDestroy          = 0x0002
	wmSize             = 0x0005
	wmPaint            = 0x000f
	wmClose            = 0x0010
	wmEraseBkgnd       = 0x0014
	wmSetFont          = 0x0030
	wmGetMinMaxInfo    = 0x0024
	wmDrawItem         = 0x002b
	wmCommand          = 0x0111
	wmTimer            = 0x0113
	wmCtlColorEdit     = 0x0133
	wmCtlColorStatic   = 0x0138
	wmNCDestroy        = 0x0082
	wmKeyDown          = 0x0100
	wmMouseWheel       = 0x020a
	wmDPIChanged       = 0x02e0
	wmPrintClient      = 0x0318
	wsOverlappedWindow = 0x00cf0000
	wsClipChildren     = 0x02000000
	wsChild            = 0x40000000
	wsVisible          = 0x10000000
	wsTabStop          = 0x00010000
	sizeRestored       = 0
	sizeMinimized      = 1
	sizeMaximized      = 2
	swShowNormal       = 1
	swpNoZOrder        = 0x0004
	swpNoActivate      = 0x0010
	minimumWidth       = 740
	minimumHeight      = 640
	defaultWidth       = 1030
	defaultHeight      = 800
)

var (
	user32            = windows.NewLazySystemDLL("user32.dll")
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	uRegisterClass    = user32.NewProc("RegisterClassExW")
	uCreateWindow     = user32.NewProc("CreateWindowExW")
	uDefWindowProc    = user32.NewProc("DefWindowProcW")
	uDestroyWindow    = user32.NewProc("DestroyWindow")
	uShowWindow       = user32.NewProc("ShowWindow")
	uUpdateWindow     = user32.NewProc("UpdateWindow")
	uPostQuit         = user32.NewProc("PostQuitMessage")
	uGetMessage       = user32.NewProc("GetMessageW")
	uTranslate        = user32.NewProc("TranslateMessage")
	uDispatch         = user32.NewProc("DispatchMessageW")
	uIsDialogMessage  = user32.NewProc("IsDialogMessageW")
	uSendMessage      = user32.NewProc("SendMessageW")
	uGetClientRect    = user32.NewProc("GetClientRect")
	uGetDC            = user32.NewProc("GetDC")
	uReleaseDC        = user32.NewProc("ReleaseDC")
	uSetWindowPos     = user32.NewProc("SetWindowPos")
	uIsIconic         = user32.NewProc("IsIconic")
	uBeginPaint       = user32.NewProc("BeginPaint")
	uEndPaint         = user32.NewProc("EndPaint")
	uInvalidateRect   = user32.NewProc("InvalidateRect")
	uSetTimer         = user32.NewProc("SetTimer")
	uKillTimer        = user32.NewProc("KillTimer")
	uLoadCursor       = user32.NewProc("LoadCursorW")
	uLoadIcon         = user32.NewProc("LoadIconW")
	uSetProcessDPI    = user32.NewProc("SetProcessDpiAwarenessContext")
	uGetThreadDPI     = user32.NewProc("GetThreadDpiAwarenessContext")
	uEqualDPI         = user32.NewProc("AreDpiAwarenessContextsEqual")
	uGetWindowDPI     = user32.NewProc("GetDpiForWindow")
	uGetSystemDPI     = user32.NewProc("GetDpiForSystem")
	uAdjustRectDPI    = user32.NewProc("AdjustWindowRectExForDpi")
	uSystemParameters = user32.NewProc("SystemParametersInfoW")
	uEnableWindow     = user32.NewProc("EnableWindow")
	uSetText          = user32.NewProc("SetWindowTextW")
	uGetText          = user32.NewProc("GetWindowTextW")
	uGetTextLength    = user32.NewProc("GetWindowTextLengthW")
	kGetModule        = kernel32.NewProc("GetModuleHandleW")
)

type point struct{ x, y int32 }
type rect struct{ left, top, right, bottom int32 }

func box(x, y, w, h int) rect { return rect{int32(x), int32(y), int32(x + w), int32(y + h)} }

type message struct {
	hwnd           uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	pt             point
	private        uint32
}

type windowClass struct {
	size, style                        uint32
	proc                               uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background uintptr
	menuName, name                     *uint16
	iconSmall                          uintptr
}

type minMaxInfo struct{ reserved, maxSize, maxPosition, minTrack, maxTrack point }
type paintStruct struct {
	dc                 uintptr
	erase              int32
	area               rect
	restore, incUpdate int32
	reserved           [32]byte
}

type drawItem struct {
	controlType, id, item, action, state uint32
	hwnd, dc                             uintptr
	area                                 rect
	data                                 uintptr
}

var (
	className  = wide("CoreBurner.Window")
	windowProc = windows.NewCallback(wndProc)
	instance   uintptr
)

func wide(s string) *uint16 { return windows.StringToUTF16Ptr(s) }

// Some Win32 messages carry an OS-owned pointer in LPARAM. It is valid only
// during the synchronous window callback; do not retain it.
func nativePointer(address uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&address))
}

func initUI() error {
	const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	if ok, _, err := uSetProcessDPI.Call(perMonitorV2); ok == 0 {
		current, _, _ := uGetThreadDPI.Call()
		if equal, _, _ := uEqualDPI.Call(current, perMonitorV2); equal == 0 {
			return fmt.Errorf("set Per-Monitor V2 DPI awareness: %w", err)
		}
	}
	if instance != 0 {
		return nil
	}
	hModule, _, err := kGetModule.Call(0)
	if hModule == 0 {
		return err
	}
	cursor, _, _ := uLoadCursor.Call(0, 32512) // IDC_ARROW
	icon, _, _ := uLoadIcon.Call(0, 32512)     // IDI_APPLICATION
	wc := windowClass{proc: windowProc, instance: hModule, icon: icon, cursor: cursor, name: className}
	wc.size = uint32(unsafe.Sizeof(wc))
	if ok, _, err := uRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
		return fmt.Errorf("register window class: %w", err)
	}
	instance = hModule
	return nil
}

// Run owns the native message loop. Win32 windows and GDI state are confined to
// the calling OS thread; runner retains ownership of background sampling.
func Run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := initUI(); err != nil {
		return err
	}
	a, err := newApp()
	if err != nil {
		return err
	}
	if err := a.createWindow(); err != nil {
		return err
	}
	defer a.destroy()
	a.show()
	for {
		var msg message
		r, _, err := uGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		switch int32(r) {
		case -1:
			return fmt.Errorf("read window message: %w", err)
		case 0:
			return nil
		}
		dispatchMessage(&msg)
	}
}

func dispatchMessage(msg *message) {
	// Let native controls handle Tab and Shift-Tab, and route Page Up/Down
	// to the grid even when an edit or button owns keyboard focus.
	if msg.message >= 0x0100 && msg.message <= 0x0109 { // WM_KEYFIRST..WM_KEYLAST
		for _, a := range windowsByHandle {
			for _, control := range a.controls.order() {
				if control.hwnd == msg.hwnd {
					if msg.message == wmKeyDown && a.pageKey(msg.wParam) {
						return
					}
					// Owner-drawn buttons do not participate in the dialog's
					// default pushbutton handling. Enter selects the focused mode.
					if msg.message == wmKeyDown && msg.wParam == 0x0d { // VK_RETURN
						if _, ok := modeButton(control.id); ok {
							uSendMessage.Call(control.hwnd, bmClick, 0, 0)
							return
						}
					}
					if handled, _, _ := uIsDialogMessage.Call(a.hwnd, uintptr(unsafe.Pointer(msg))); handled != 0 {
						return
					}
					break
				}
			}
		}
	}
	uTranslate.Call(uintptr(unsafe.Pointer(msg)))
	uDispatch.Call(uintptr(unsafe.Pointer(msg)))
}

func scaled(n int, dpi uint32) int { return (n*int(dpi) + 48) / 96 }

func windowSize(w, h int, dpi uint32) rect {
	r := box(0, 0, scaled(w, dpi), scaled(h, dpi))
	uAdjustRectDPI.Call(uintptr(unsafe.Pointer(&r)), wsOverlappedWindow|wsClipChildren, 0, 0, uintptr(dpi))
	return r
}

func text(hwnd uintptr) string {
	n, _, _ := uGetTextLength.Call(hwnd)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	uGetText.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf)
}

func setText(hwnd uintptr, value string) {
	uSetText.Call(hwnd, uintptr(unsafe.Pointer(wide(value))))
}
