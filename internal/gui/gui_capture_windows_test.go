package gui

import (
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
	"unsafe"

	"core-burner/internal/runner"
	"golang.org/x/sys/windows"
)

const (
	guiCaptureWidth  = defaultWidth
	guiCaptureHeight = defaultHeight
	guiPrintFlags    = 0x04 | 0x08 // PRF_CLIENT | PRF_ERASEBKGND
)

var (
	testGUIGDI          = windows.NewLazySystemDLL("gdi32.dll")
	testGUICreateDC     = testGUIGDI.NewProc("CreateCompatibleDC")
	testGUIDeleteDC     = testGUIGDI.NewProc("DeleteDC")
	testGUICreateDIB    = testGUIGDI.NewProc("CreateDIBSection")
	testGUISelectObject = testGUIGDI.NewProc("SelectObject")
	testGUIDeleteObject = testGUIGDI.NewProc("DeleteObject")
	testGUIGDIFlush     = testGUIGDI.NewProc("GdiFlush")
	testGUISaveDC       = testGUIGDI.NewProc("SaveDC")
	testGUIRestoreDC    = testGUIGDI.NewProc("RestoreDC")
	testGUIClipRect     = testGUIGDI.NewProc("IntersectClipRect")
	testGUIViewport     = testGUIGDI.NewProc("SetViewportOrgEx")
	testGUIMapWindow    = testGUIUser32.NewProc("MapWindowPoints")
)

// TestNativeGUICapture exports the production client area, including native
// child controls, without depending on desktop size or window occlusion. All
// utilization shown comes from the native sampler (no synthetic grid values).
func TestNativeGUICapture(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	a := newGUITestApp(t)
	if a.cpu.LogicalCores < 3 {
		t.Skip("the running screenshot requires a real three-core worker stage")
	}
	a.cfg.WorkerPath = buildGUITestWorker(t)
	artifacts := filepath.Join(guiRepoRoot(t), "build-verify", "gui-states")
	if err := os.MkdirAll(artifacts, 0o755); err != nil {
		t.Fatal(err)
	}
	// Use a real isolated output directory but show a short, editable path.
	t.Chdir(t.TempDir())
	a.cfg.OutputDir = "records"
	createGUITestWindow(t, a)
	defer closeGUITestApp(a)
	a.show()
	forceGUICaptureSize(t, a)
	assertCenteredEdits(t, a)
	initialTick := a.now
	guiAwait(t, "native idle utilization", func() bool {
		return !a.iconic() && a.snapshot.State == runner.Idle && a.now.After(initialTick) && len(a.values) == a.cpu.LogicalCores
	})
	writeGUICapture(t, a, filepath.Join(artifacts, "01_idle.png"))

	c := a.controls
	guiClick(c.preset60)
	setText(c.start, "2")
	setText(c.end, strconv.Itoa(min(8, a.cpu.LogicalCores)))
	setText(c.fps, "12")
	writeGUICapture(t, a, filepath.Join(artifacts, "03_custom_range.png"))

	// Capture a real three-core stage and let the staircase finish naturally.
	setText(c.duration, "2")
	setText(c.start, "3")
	setText(c.end, strconv.Itoa(min(4, a.cpu.LogicalCores)))
	setText(c.fps, "10")
	cpuStart, wallStart := guiCPUTime(t), time.Now()
	guiClick(c.primary)
	if a.run == nil {
		t.Fatalf("start screenshot workload via native controls: %s", a.status)
	}
	guiAwait(t, "three-core workload with live native frames", func() bool {
		s := a.snapshot
		if s.State == runner.Failed || s.State == runner.Completed || s.State == runner.Stopped {
			t.Fatalf("worker exited before capturing the running state: %+v", s)
		}
		if s.State != runner.Running || s.TargetCores != 3 || s.WorkerPID <= 0 {
			return false
		}
		f := a.latest.Load()
		return s.Frames >= 7 && f != nil && f.TargetCores == 3 && len(a.values) == a.cpu.LogicalCores
	})
	assertGUIControls(t, a, false, "停止并保存")
	beforeCaptureCPU, beforeCaptureWall := guiCPUTime(t), time.Now()
	writeGUICapture(t, a, filepath.Join(artifacts, "02_running_3c.png"))
	captureCPU, captureWall := guiCPUTime(t)-beforeCaptureCPU, time.Since(beforeCaptureWall)

	guiAwait(t, "completed staircase and resumed idle sampling", func() bool {
		if a.snapshot.State == runner.Failed || a.snapshot.State == runner.Stopped {
			t.Fatalf("finish screenshot workload: %+v", a.snapshot)
		}
		return a.run == nil && a.snapshot.State == runner.Completed && len(a.values) == a.cpu.LogicalCores
	})
	if _, err := os.Stat(a.snapshot.CSVPath); err != nil {
		t.Fatalf("no published CSV for completed screenshot: %v", err)
	}
	assertGUIControls(t, a, true, "开始烤机")
	activeCPU := 100 * float64(guiCPUTime(t)-cpuStart-captureCPU) / float64(time.Since(wallStart)-captureWall) / float64(a.cpu.LogicalCores)
	t.Logf("visible UI + active recording: %.3f%% of %d logical processors", activeCPU, a.cpu.LogicalCores)
	if a.cpu.LogicalCores == 24 && activeCPU >= 1.5 {
		t.Errorf("visible GUI + sampling/CSV used %.3f%% CPU; want <1.5%%", activeCPU)
	}
	writeGUICapture(t, a, filepath.Join(artifacts, "04_finished.png"))

	guiClick(c.modeInProcess)
	assertGUIMode(t, a, runner.ModeInProcess, true, "同进程模式")
	setText(c.duration, "4")
	setText(c.end, "3")
	guiClick(c.primary)
	guiAwait(t, "three-core in-process workload with live native frames", func() bool {
		s := a.snapshot
		if a.run == nil {
			t.Fatalf("in-process workload exited before capture: %+v; status=%q", s, a.status)
		}
		return s.State == runner.Running && s.Mode == runner.ModeInProcess && s.TargetCores == 3 && s.Frames >= 7 && len(a.values) == a.cpu.LogicalCores
	})
	assertGUIControls(t, a, false, "停止并保存")
	assertGUIMode(t, a, runner.ModeInProcess, false, "同进程运行中")
	writeGUICapture(t, a, filepath.Join(artifacts, "05_inprocess_running.png"))
	guiClick(c.primary)
	guiAwait(t, "in-process workload stopped after capture", func() bool { return a.run == nil })
}

func TestModeSwitchLayout(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 192, 240} {
		for _, size := range [...]point{{minimumWidth, minimumHeight}, {defaultWidth, defaultHeight}} {
			t.Run(fmt.Sprintf("%dx%d_%dDPI", size.x, size.y, dpi), func(t *testing.T) {
				runtime.LockOSThread()
				defer runtime.UnlockOSThread()
				a := app{dpi: dpi, layout: makeLayout(int(size.x), int(size.y), 24, false), fonts: newFonts(dpi)}
				defer a.fonts.close()
				d := newGUIDIB(t, 1, 1)
				defer d.close()
				p := newPainter(d.dc)
				l := a.layout
				worker, local := a.device(l.control(idModeWorker)), a.device(l.control(idModeInProcess))
				parameters, group := a.device(l.parameters), a.device(l.modeSwitch)
				label := a.device(l.modeLabel)
				start := a.device(l.control(idDuration))
				inside := func(outer, inner rect) bool {
					return inner.left >= outer.left && inner.right <= outer.right && inner.top >= outer.top && inner.bottom <= outer.bottom
				}
				if !inside(parameters, group) || !inside(parameters, label) || !inside(group, worker) || !inside(group, local) ||
					worker.right >= local.left || label.right >= group.left || group.bottom >= start.top || label.left <= start.right {
					t.Fatalf("mode switch intrudes on another control or leaves the parameter card: label=%+v group=%+v", label, group)
				}
				for _, caption := range [...]struct {
					text string
					r    rect
					font uintptr
				}{
					{"烤机模式", label, a.fonts.small}, {"独立子进程", worker, a.fonts.body}, {"同进程", local, a.fonts.body},
				} {
					units := appendWide(nil, caption.text)
					if p.fitting(units, caption.r.right-caption.r.left, caption.font) != len(units) {
						t.Errorf("%q is clipped by %+v", caption.text, caption.r)
					}
				}
			})
		}
	}
}

func assertCenteredEdits(t *testing.T, a *app) {
	t.Helper()
	for _, c := range a.controls.order() {
		if !c.isEdit() {
			continue
		}
		var r rect
		if ok, _, err := uGetWindowRect.Call(c.hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
			t.Fatalf("read bounds of native EDIT %d: %v", c.id, err)
		}
		testGUIMapWindow.Call(0, a.hwnd, uintptr(unsafe.Pointer(&r)), 2)
		field := a.device(a.layout.control(c.id))
		top, bottom := r.top-field.top, field.bottom-r.bottom
		if top < 1 || bottom < 1 || top-bottom > 1 || bottom-top > 1 || r.bottom-r.top != int32(a.controls.editHeight) {
			t.Errorf("EDIT %d is not centered: height %d, margins %d/%d", c.id, r.bottom-r.top, top, bottom)
		}
	}
}

func forceGUICaptureSize(t *testing.T, a *app) {
	t.Helper()
	w, h := a.px(guiCaptureWidth), a.px(guiCaptureHeight)
	outer := windowSize(guiCaptureWidth, guiCaptureHeight, a.dpi)
	if ok, _, err := uSetWindowPos.Call(a.hwnd, 0, 0, 0, uintptr(outer.right-outer.left), uintptr(outer.bottom-outer.top), 0x0002|swpNoActivate|swpNoZOrder); ok == 0 { // SWP_NOMOVE
		t.Fatalf("set capture client size: %v", err)
	}
	var client rect
	uGetClientRect.Call(a.hwnd, uintptr(unsafe.Pointer(&client)))
	if client.right != int32(w) || client.bottom != int32(h) {
		t.Fatalf("capture client=%dx%d at %d DPI, want %dx%d", client.right, client.bottom, a.dpi, w, h)
	}
}

// This is the Win32 BITMAPINFOHEADER layout. A negative height selects a
// top-down DIB, and BI_RGB/32 bpp stores pixels as B, G, R, unused in memory.
type guiDIBHeader struct {
	size                        uint32
	width, height               int32
	planes, bitCount            uint16
	compression, imageSize      uint32
	xPixelsPerM, yPixelsPerM    int32
	colorsUsed, colorsImportant uint32
}

type guiDIB struct {
	dc, bitmap, previous uintptr
	pixels               []byte
}

func newGUIDIB(t *testing.T, width, height int) *guiDIB {
	t.Helper()
	dc, _, err := testGUICreateDC.Call(0)
	if dc == 0 {
		t.Fatalf("create capture memory DC: %v", err)
	}
	info := guiDIBHeader{size: uint32(unsafe.Sizeof(guiDIBHeader{})), width: int32(width), height: -int32(height), planes: 1, bitCount: 32}
	var bits unsafe.Pointer
	bmp, _, err := testGUICreateDIB.Call(dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		if bmp != 0 {
			testGUIDeleteObject.Call(bmp)
		}
		testGUIDeleteDC.Call(dc)
		t.Fatalf("create capture DIB: %v", err)
	}
	old, _, err := testGUISelectObject.Call(dc, bmp)
	if old == 0 || old == ^uintptr(0) {
		testGUIDeleteObject.Call(bmp)
		testGUIDeleteDC.Call(dc)
		t.Fatalf("select capture DIB: %v", err)
	}
	return &guiDIB{dc: dc, bitmap: bmp, previous: old, pixels: unsafe.Slice((*byte)(bits), width*height*4)}
}

func (d *guiDIB) close() {
	testGUISelectObject.Call(d.dc, d.previous)
	testGUIDeleteObject.Call(d.bitmap)
	testGUIDeleteDC.Call(d.dc)
}

func assertIconicPrintSuppressed(t *testing.T, hwnd uintptr) {
	t.Helper()
	d := newGUIDIB(t, 8, 8)
	defer d.close()
	for i := range d.pixels {
		d.pixels[i] = 0xf1
	}
	uSendMessage.Call(hwnd, wmPrintClient, d.dc, guiPrintFlags)
	testGUIGDIFlush.Call()
	for _, v := range d.pixels {
		if v != 0xf1 {
			t.Fatal("parent WM_PRINTCLIENT modified the DC while minimized")
		}
	}
}

func writeGUICapture(t *testing.T, a *app, path string) {
	t.Helper()
	w, h := a.px(guiCaptureWidth), a.px(guiCaptureHeight)
	d := newGUIDIB(t, w, h)
	defer d.close()
	// Explicitly print the parent and then the child windows. Screen capture
	// would include other windows and cannot work on a smaller desktop.
	uSendMessage.Call(a.hwnd, wmPrintClient, d.dc, guiPrintFlags)
	for _, c := range a.controls.order() {
		printGUIControl(t, a.hwnd, d.dc, c)
	}
	if ok, _, err := testGUIGDIFlush.Call(); ok == 0 {
		t.Fatalf("flush GDI capture: %v", err)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var colorsDiffer bool
	for i := 0; i < len(d.pixels); i += 4 {
		b, g, r := d.pixels[i], d.pixels[i+1], d.pixels[i+2]
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = r, g, b, 0xff
		colorsDiffer = colorsDiffer || b != d.pixels[0] || g != d.pixels[1] || r != d.pixels[2]
	}
	if !colorsDiffer || d.pixels[0]|d.pixels[1]|d.pixels[2] == 0 {
		t.Fatalf("capture %q did not render the shaded client area", path)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(png.Encode(f, img), f.Close()); err != nil {
		t.Fatalf("encode screenshot %s: %v", path, err)
	}
	t.Logf("wrote %s", path)
}

func printGUIControl(t *testing.T, parent, dc uintptr, c controlRef) {
	t.Helper()
	var r rect
	if ok, _, err := uGetWindowRect.Call(c.hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
		t.Fatalf("read bounds of native control %d: %v", c.id, err)
	}
	testGUIMapWindow.Call(0, parent, uintptr(unsafe.Pointer(&r)), 2)
	width, height := r.right-r.left, r.bottom-r.top
	if width <= 0 || height <= 0 {
		t.Fatalf("native control %d has empty bounds: %+v", c.id, r)
	}
	saved, _, err := testGUISaveDC.Call(dc)
	if saved == 0 {
		t.Fatalf("save device context for control %d: %v", c.id, err)
	}
	defer testGUIRestoreDC.Call(dc, saved)
	testGUIViewport.Call(dc, uintptr(r.left), uintptr(r.top), 0)
	testGUIClipRect.Call(dc, 0, 0, uintptr(width), uintptr(height))
	if c.isEdit() {
		uSendMessage.Call(c.hwnd, wmPrintClient, dc, guiPrintFlags)
		return
	}
	printGUIButton(parent, dc, c, box(0, 0, int(width), int(height)))
}

func printGUIButton(parent, dc uintptr, c controlRef, area rect) {
	// Standard BUTTON printing does not consistently request owner-draw on
	// memory DCs. Send the exact notification to the production parent using
	// the real child HWND, dimensions, text, and enabled state.
	d := drawItem{controlType: 4, id: uint32(c.id), action: 1, hwnd: c.hwnd, dc: dc, area: area}
	if enabled, _, _ := testWindowEnabled.Call(c.hwnd); enabled == 0 {
		d.state |= 0x04 // ODS_DISABLED
	}
	uSendMessage.Call(parent, wmDrawItem, uintptr(c.id), uintptr(unsafe.Pointer(&d)))
}
