package gui

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
	"unsafe"

	"core-burner/internal/runner"
	"core-burner/internal/sampler"
	"core-burner/internal/sysinfo"
)

const (
	uiTimer      = 1
	uiIntervalMS = 100
	wmRunDone    = 0x8001
)

type app struct {
	hwnd                      uintptr
	cpu                       sysinfo.CPU
	runner                    *runner.Runner
	run                       *runner.Run
	cfg                       runner.Config
	controls                  controls
	layout                    layout
	dpi                       uint32
	fonts                     fonts
	buffer                    backBuffer
	idle                      *sampler.Sampler
	idleValues                []float64
	latest                    *atomic.Pointer[runner.Frame]
	values                    []float64
	snapshot                  runner.Snapshot
	stageDuration             time.Duration
	now                       time.Time
	status, lastCSV           string
	exeDir                    string
	minimized, closing, timer bool
	gridOffset, wheelDelta    int
}

// Only the locked GUI thread reads or writes this window registry. Worker
// completion posts a window message but never accesses GUI-owned state.
var windowsByHandle = make(map[uintptr]*app)

func newApp() (*app, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	a := &app{exeDir: filepath.Dir(exe), snapshot: runner.Snapshot{State: runner.Idle}}
	a.runner, err = runner.New()
	if err == nil {
		a.cpu = a.runner.CPU()
	} else {
		a.cpu.Model = "无法读取处理器信息"
		a.status = "读取硬件信息失败。"
	}
	a.cfg = runner.DefaultConfig(a.cpu.LogicalCores)
	a.cfg.OutputDir = filepath.Join(a.exeDir, "records")
	a.cfg.WorkerPath = filepath.Join(a.exeDir, "CoreBurnerWorker.exe")
	a.stageDuration = a.cfg.StageDuration
	if a.runner != nil {
		a.initIdle()
	}
	return a, nil
}

func (a *app) initIdle() {
	s, err := sampler.NewSystem()
	if err == nil && s.CoreCount() == a.cpu.LogicalCores {
		a.idle = s
		a.idleValues = make([]float64, s.CoreCount())
	} else {
		a.status = "无法读取实时占用率。"
	}
}

func (a *app) createWindow() error {
	dpi, _, _ := uGetSystemDPI.Call()
	if dpi == 0 {
		dpi = 96
	}
	initial := windowSize(defaultWidth, defaultHeight, uint32(dpi))
	var work rect
	if ok, _, _ := uSystemParameters.Call(0x0030, 0, uintptr(unsafe.Pointer(&work)), 0); ok != 0 { // SPI_GETWORKAREA
		initial.right = initial.left + min(initial.right-initial.left, work.right-work.left)
		initial.bottom = initial.top + min(initial.bottom-initial.top, work.bottom-work.top)
	}
	hwnd, _, err := uCreateWindow.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(wide("CoreBurner"))),
		wsOverlappedWindow|wsClipChildren, 0x80000000, 0x80000000,
		uintptr(initial.right-initial.left), uintptr(initial.bottom-initial.top), 0, 0, instance, 0)
	if hwnd == 0 {
		return fmt.Errorf("create main window: %w", err)
	}
	a.hwnd = hwnd
	windowsByHandle[hwnd] = a
	dpi, _, _ = uGetWindowDPI.Call(hwnd)
	a.dpi = uint32(dpi)
	if a.dpi == 0 {
		a.dpi = 96
	}
	a.fonts = newFonts(a.dpi)
	if err := a.createControls(); err != nil {
		a.destroy()
		return err
	}
	a.resize()
	a.refreshControls()
	return nil
}

func (a *app) px(n int) int { return scaled(n, a.dpi) }

func (a *app) show() {
	uShowWindow.Call(a.hwnd, swShowNormal)
	a.wake()
	uUpdateWindow.Call(a.hwnd)
}

func (a *app) destroy() {
	if a.run != nil {
		a.run.Stop()
		a.run.Wait()
		a.run = nil
	}
	if a.hwnd != 0 {
		uDestroyWindow.Call(a.hwnd)
	}
}

func (a *app) iconic() bool {
	if a.minimized {
		return true
	}
	v, _, _ := uIsIconic.Call(a.hwnd)
	return v != 0
}

func (a *app) sleep() {
	if a.timer {
		uKillTimer.Call(a.hwnd, uiTimer)
		a.timer = false
	}
}

func (a *app) wake() {
	if a.iconic() {
		return
	}
	if !a.timer {
		if a.run == nil && a.idle != nil {
			if err := a.idle.Reset(); err != nil {
				a.status = "实时采样暂不可用。"
			}
		}
		a.tick()
		if a.hwnd != 0 {
			id, _, _ := uSetTimer.Call(a.hwnd, uiTimer, uiIntervalMS, 0)
			a.timer = id != 0
		}
	}
}

func (a *app) resize() {
	var r rect
	uGetClientRect.Call(a.hwnd, uintptr(unsafe.Pointer(&r)))
	a.layout = makeLayout(int(r.right)*96/int(a.dpi), int(r.bottom)*96/int(a.dpi), a.cpu.LogicalCores, a.runMessage() != "")
	a.clampScroll()
	for _, c := range a.controls.order() {
		if c.hwnd == 0 {
			continue
		}
		b := a.layout.control(c.id)
		x, y, right, bottom := a.px(int(b.left)), a.px(int(b.top)), a.px(int(b.right)), a.px(int(b.bottom))
		if c.isEdit() {
			height := min(bottom-y, a.controls.editHeight)
			y += (bottom - y - height) / 2
			bottom = y + height
		}
		uSetWindowPos.Call(c.hwnd, 0, uintptr(x), uintptr(y), uintptr(right-x), uintptr(bottom-y), swpNoActivate|swpNoZOrder)
	}
}

func (a *app) clampScroll() {
	a.gridOffset = min(max(a.gridOffset, 0), max(0, a.layout.gridHeight-int(a.layout.grid.bottom-a.layout.grid.top)))
}

func (a *app) scroll(delta int) {
	if a.iconic() {
		return
	}
	prev := a.gridOffset
	a.gridOffset += delta
	a.clampScroll()
	if prev != a.gridOffset {
		a.invalidate()
	}
}

func (a *app) pageKey(key uintptr) bool {
	switch key {
	case 0x21: // VK_PRIOR
		a.scroll(-int(a.layout.grid.bottom - a.layout.grid.top))
	case 0x22: // VK_NEXT
		a.scroll(int(a.layout.grid.bottom - a.layout.grid.top))
	default:
		return false
	}
	return true
}

func (a *app) invalidate() {
	if a.hwnd != 0 && !a.iconic() {
		if a.layout.fitRunCard(a.runMessage() != "") {
			a.clampScroll()
		}
		uInvalidateRect.Call(a.hwnd, 0, 0)
	}
}

func pending(s runner.State) bool {
	return s == runner.Starting || s == runner.Running || s == runner.Stopping
}

func (a *app) tick() {
	if a.iconic() {
		return
	}
	a.now = time.Now()
	if a.run != nil {
		snap := a.runner.Snapshot()
		if pending(snap.State) {
			if f := a.latest.Load(); f != nil {
				a.values = f.Utilization
			}
			changed := snap.State != a.snapshot.State
			a.snapshot = snap
			if changed {
				a.refreshControls()
			}
		} else {
			a.complete(snap)
			if a.hwnd == 0 {
				return
			}
		}
	}
	if a.run == nil && a.idle != nil {
		if err := a.idle.Sample(a.idleValues); err != nil {
			a.status = "实时采样暂不可用。"
			a.values = nil
		} else {
			if a.status == "实时采样暂不可用。" {
				a.status = ""
			}
			a.values = a.idleValues
		}
	}
	a.invalidate()
}

func (a *app) complete(snap runner.Snapshot) {
	a.run, a.latest, a.values = nil, nil, nil
	a.snapshot = snap
	if snap.CSVPath != "" {
		a.lastCSV = snap.CSVPath
	}
	if a.closing {
		a.destroy()
		return
	}
	if a.iconic() {
		return
	}
	if a.idle != nil {
		if err := a.idle.Reset(); err != nil {
			a.status = "实时采样暂不可用。"
		}
	}
	a.refreshControls()
}

func wndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	a := windowsByHandle[hwnd]
	if a == nil {
		r, _, _ := uDefWindowProc.Call(hwnd, uintptr(msg), wParam, lParam)
		return r
	}
	switch msg {
	case wmSize:
		switch wParam {
		case sizeMinimized:
			a.minimized = true
			a.sleep()
		case sizeRestored, sizeMaximized:
			a.minimized = false
			if dpi, _, _ := uGetWindowDPI.Call(hwnd); dpi != 0 && uint32(dpi) != a.dpi {
				a.setDPI(uint32(dpi))
			}
			a.resize()
			a.refreshControls()
			a.wake()
			a.invalidate()
		}
		return 0
	case wmGetMinMaxInfo:
		r := windowSize(minimumWidth, minimumHeight, a.dpi)
		(*minMaxInfo)(nativePointer(lParam)).minTrack = point{r.right - r.left, r.bottom - r.top}
		return 0
	case wmDPIChanged:
		a.changeDPI(uint32(wParam&0xffff), lParam)
		return 0
	case wmEraseBkgnd:
		return 1 // Only the buffered renderer erases/fills the client area.
	case wmPaint:
		var p paintStruct
		dc, _, _ := uBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&p)))
		if dc != 0 && !a.iconic() {
			var r rect
			uGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
			if r.right > 0 && r.bottom > 0 {
				a.buffer.draw(a, dc, int(r.right), int(r.bottom))
			}
		}
		uEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&p)))
		return 0
	case wmPrintClient:
		if !a.iconic() {
			a.render(wParam)
		}
		return 0
	case wmDrawItem:
		if !a.iconic() {
			a.ownerDraw(lParam)
		}
		return 1
	case wmCtlColorEdit, wmCtlColorStatic:
		if brush := a.editBrush(lParam, wParam); brush != 0 {
			return brush
		}
	case wmCommand:
		if wParam>>16 == 0 && lParam != 0 {
			a.command(int(wParam & 0xffff))
		}
		return 0
	case wmTimer:
		if wParam == uiTimer {
			a.tick()
			return 0
		}
	case wmRunDone:
		if a.run != nil {
			snap := a.runner.Snapshot()
			if !pending(snap.State) {
				a.complete(snap)
				a.invalidate()
			}
		}
		return 0
	case wmMouseWheel:
		a.wheelDelta += int(int16(wParam >> 16))
		a.scroll(-72 * (a.wheelDelta / 120))
		a.wheelDelta %= 120
		return 0
	case wmKeyDown:
		if a.pageKey(wParam) {
			return 0
		}
	case wmClose:
		if a.run != nil {
			a.closing = true
			a.run.Stop()
		} else {
			a.destroy()
		}
		return 0
	case wmDestroy:
		a.sleep()
		uPostQuit.Call(0)
		return 0
	case wmNCDestroy:
		// Native children keep the WM_SETFONT handle until they are destroyed.
		a.buffer.close()
		a.fonts.close()
		delete(windowsByHandle, hwnd)
		a.hwnd = 0
	}
	r, _, _ := uDefWindowProc.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}
