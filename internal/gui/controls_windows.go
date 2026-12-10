package gui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"core-burner/internal/runner"
	"golang.org/x/sys/windows"
)

const (
	idDuration = 100 + iota
	idStart
	idEnd
	idFPS
	idDirectory
	idPreset10
	idPreset60
	idPreset300
	idBrowse
	idOpenDir
	idModeWorker
	idModeInProcess
	idPrimary
	idReplay
)

const (
	esAutoHScroll = 0x0080
	esNumber      = 0x2000
	bsOwnerDraw   = 0x000b
	bmClick       = 0x00f5
	emSetMargins  = 0x00d3
	emLimitText   = 0x00c5
)

var (
	uPostMessage = user32.NewProc("PostMessageW")
	gSetBkColor  = gdi32.NewProc("SetBkColor")
)

type controls struct {
	duration, start, end, fps, directory                          uintptr
	preset10, preset60, preset300, browse, openDir, primary, replay uintptr
	modeWorker, modeInProcess                                      uintptr
	editHeight                                                     int
}

type controlRef struct {
	id   int
	hwnd uintptr
}

func (c controlRef) isEdit() bool { return c.id >= idDuration && c.id <= idDirectory }

func (c controls) order() [14]controlRef {
	return [...]controlRef{
		{idDuration, c.duration}, {idPreset10, c.preset10}, {idPreset60, c.preset60}, {idPreset300, c.preset300},
		{idStart, c.start}, {idEnd, c.end}, {idFPS, c.fps},
		{idModeWorker, c.modeWorker}, {idModeInProcess, c.modeInProcess},
		{idDirectory, c.directory}, {idBrowse, c.browse}, {idOpenDir, c.openDir}, {idPrimary, c.primary}, {idReplay, c.replay},
	}
}

func (c controls) inputs() [11]uintptr {
	return [...]uintptr{c.duration, c.start, c.end, c.fps, c.directory, c.preset10, c.preset60, c.preset300, c.browse, c.modeWorker, c.modeInProcess}
}

func modeButton(id int) (runner.ExecutionMode, bool) {
	switch id {
	case idModeWorker:
		return runner.ModeWorker, true
	case idModeInProcess:
		return runner.ModeInProcess, true
	default:
		return runner.ModeWorker, false
	}
}

func (a *app) visibleMode() runner.ExecutionMode {
	if a.run != nil {
		return a.snapshot.Mode
	}
	return a.cfg.Mode
}

func (c controls) redrawModeSwitch() {
	uInvalidateRect.Call(c.modeWorker, 0, 0)
	uInvalidateRect.Call(c.modeInProcess, 0, 0)
}

func (a *app) createControls() error {
	c := &a.controls
	for _, spec := range [...]struct {
		id    int
		hwnd  *uintptr
		label string
		edit  bool
	}{
		{idDuration, &c.duration, strconv.FormatInt(int64(a.cfg.StageDuration/time.Second), 10), true},
		{idPreset10, &c.preset10, "10s", false}, {idPreset60, &c.preset60, "60s", false}, {idPreset300, &c.preset300, "300s", false},
		{idStart, &c.start, strconv.Itoa(a.cfg.StartCores), true}, {idEnd, &c.end, strconv.Itoa(a.cfg.EndCores), true},
		{idFPS, &c.fps, strconv.Itoa(a.cfg.SampleFPS), true},
		{idModeWorker, &c.modeWorker, "独立子进程", false}, {idModeInProcess, &c.modeInProcess, "同进程", false},
		{idDirectory, &c.directory, a.cfg.OutputDir, true},
		{idBrowse, &c.browse, "浏览", false}, {idOpenDir, &c.openDir, "打开目录", false},
		{idPrimary, &c.primary, "开始烤机", false}, {idReplay, &c.replay, "打开回放网页", false},
	} {
		class := "BUTTON"
		style := uintptr(wsChild | wsTabStop | wsVisible | bsOwnerDraw)
		if spec.edit {
			class = "EDIT"
			style = wsChild | wsTabStop | wsVisible | esAutoHScroll
			if spec.id != idDirectory {
				style |= esNumber
			}
		}
		hwnd, _, err := uCreateWindow.Call(0, uintptr(unsafe.Pointer(wide(class))), uintptr(unsafe.Pointer(wide(spec.label))),
			style, 0, 0, 0, 0, a.hwnd, uintptr(spec.id), instance, 0)
		if hwnd == 0 {
			return fmt.Errorf("create %s: %w", class, err)
		}
		*spec.hwnd = hwnd
		if spec.edit {
			limit := uintptr(15) // Whole seconds fitting within a time.Duration use at most ten digits.
			if spec.id == idDirectory {
				limit = 32767
			}
			uSendMessage.Call(hwnd, emLimitText, limit, 0)
		}
	}
	a.applyFonts()
	return nil
}

func (a *app) applyFonts() {
	a.controls.editHeight = a.editLineHeight()
	margin := uintptr(a.px(8))
	for _, c := range a.controls.order() {
		uSendMessage.Call(c.hwnd, wmSetFont, a.fonts.control, 0)
		if c.isEdit() {
			uSendMessage.Call(c.hwnd, emSetMargins, 3, margin|margin<<16)
		}
	}
}

func (a *app) changeDPI(dpi uint32, bounds uintptr) {
	if dpi == 0 || dpi == a.dpi {
		return
	}
	// During minimization don't move children or replace fonts. The current
	// monitor DPI will be synchronized before the first restored paint.
	if a.iconic() {
		return
	}
	a.setDPI(dpi)
	r := *(*rect)(nativePointer(bounds))
	uSetWindowPos.Call(a.hwnd, 0, uintptr(r.left), uintptr(r.top), uintptr(r.right-r.left), uintptr(r.bottom-r.top), swpNoActivate|swpNoZOrder)
	a.resize()
	a.invalidate()
}

func (a *app) setDPI(dpi uint32) {
	old := a.fonts
	a.dpi = dpi
	a.fonts = newFonts(dpi)
	a.applyFonts()
	old.close()
}

func enable(hwnd uintptr, value bool) {
	v := uintptr(0)
	if value {
		v = 1
	}
	uEnableWindow.Call(hwnd, v)
}

func (a *app) refreshControls() {
	if a.iconic() {
		return
	}
	active := a.run != nil
	for _, hwnd := range a.controls.inputs() {
		enable(hwnd, !active)
	}
	a.controls.redrawModeSwitch()
	label := "开始烤机"
	canStart := a.runner != nil
	if active {
		label = "停止并保存"
		canStart = a.snapshot.State != runner.Stopping && !a.closing
	}
	// Repeated WM_SIZE does not need to invalidate a button with identical text.
	if text(a.controls.primary) != label {
		setText(a.controls.primary, label)
	}
	enable(a.controls.primary, canStart)
}

func (a *app) ownerDraw(data uintptr) {
	d := (*drawItem)(nativePointer(data))
	if d.controlType == 4 { // ODT_BUTTON
		a.drawButton(d.dc, int(d.id), d.area, d.state, text(d.hwnd))
	}
}

func (a *app) editBrush(hwnd, dc uintptr) uintptr {
	c := a.controls
	if hwnd == 0 || (hwnd != c.duration && hwnd != c.start && hwnd != c.end && hwnd != c.fps && hwnd != c.directory) {
		return 0
	}
	gSetBkColor.Call(dc, uintptr(surface))
	return stock(0) // WHITE_BRUSH
}

func (a *app) command(id int) {
	if a.iconic() && id != idPrimary {
		return
	}
	switch id {
	case idPrimary:
		if a.run == nil {
			a.startRun()
		} else {
			a.run.Stop()
			a.refreshControls()
		}
	case idModeWorker, idModeInProcess:
		if mode, _ := modeButton(id); a.run == nil && mode != a.cfg.Mode {
			a.cfg.Mode = mode
			a.status = ""
			a.controls.redrawModeSwitch()
		}
	case idPreset10, idPreset60, idPreset300:
		if a.run == nil {
			setText(a.controls.duration, [...]string{"10", "60", "300"}[id-idPreset10])
			a.status = ""
		}
	case idBrowse:
		if a.run == nil {
			dir, err := pickFolder(a.hwnd, text(a.controls.directory))
			if err != nil {
				a.status = "无法打开文件夹选择器。"
			} else if dir != "" {
				setText(a.controls.directory, dir)
				a.status = ""
			}
		}
	case idOpenDir:
		dir, err := a.outputDir()
		if err != nil {
			a.status = err.Error()
		} else if err := os.MkdirAll(dir, 0o755); err != nil || a.openPath(dir) != nil {
			a.status = "无法打开输出目录。请检查位置或权限。"
		} else {
			a.status = ""
		}
	case idReplay:
		path := filepath.Join(a.exeDir, "visualizer.html")
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			a.status = "程序目录中未找到 visualizer.html。"
		} else if err := a.openPath(path); err != nil {
			a.status = "无法打开回放网页。请检查默认浏览器设置。"
		} else {
			a.status = ""
		}
	}
	a.invalidate()
}

func (a *app) openPath(path string) error {
	return windows.ShellExecute(windows.Handle(a.hwnd), wide("open"), wide(path), nil, nil, swShowNormal)
}

func (a *app) outputDir() (string, error) {
	dir := strings.TrimSpace(text(a.controls.directory))
	if dir == "" {
		return "", errors.New("请选择或输入输出目录。")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", errors.New("无法识别输出目录。")
	}
	return dir, nil
}

func parseConfig(cfg runner.Config, total int, duration, start, end, fps string) (runner.Config, error) {
	parse := func(s string) (int64, error) { return strconv.ParseInt(strings.TrimSpace(s), 10, 64) }
	seconds, err := parse(duration)
	if err != nil || seconds < 1 || seconds > int64((1<<63-1)/time.Second) {
		return cfg, errors.New("请输入有效的每阶段秒数。")
	}
	first, errStart := parse(start)
	last, errEnd := parse(end)
	if errStart != nil || errEnd != nil || first < 1 || last < first || last > int64(total) {
		return cfg, fmt.Errorf("请检查起始和结束核心数。本机有 %d 个逻辑核心。", total)
	}
	rate, err := parse(fps)
	if err != nil || rate < 1 || rate > 20 {
		return cfg, errors.New("采样频率请选择 1–20 FPS。")
	}
	cfg.StageDuration = time.Duration(seconds) * time.Second
	cfg.StartCores, cfg.EndCores, cfg.SampleFPS = int(first), int(last), int(rate)
	return cfg, nil
}

func (a *app) startRun() {
	if a.runner == nil {
		return
	}
	c := a.controls
	cfg, err := parseConfig(a.cfg, a.cpu.LogicalCores, text(c.duration), text(c.start), text(c.end), text(c.fps))
	if err != nil {
		a.status = err.Error()
		return
	}
	cfg.OutputDir, err = a.outputDir()
	if err != nil {
		a.status = err.Error()
		return
	}
	latest := new(atomic.Pointer[runner.Frame])
	cfg.OnFrame = func(f runner.Frame) { latest.Store(&f) }
	win, err := a.runner.Start(context.Background(), cfg)
	if err != nil {
		a.status = "无法开始烤机。"
		return
	}
	a.status = ""
	a.run, a.latest, a.stageDuration = win, latest, cfg.StageDuration
	a.snapshot = a.runner.Snapshot()
	a.refreshControls()
	go func(hwnd uintptr, run *runner.Run) {
		run.Wait()
		uPostMessage.Call(hwnd, wmRunDone, 0, 0)
	}(a.hwnd, win)
}
