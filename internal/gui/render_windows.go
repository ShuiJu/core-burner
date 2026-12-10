package gui

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"core-burner/internal/runner"
	"core-burner/internal/sysinfo"
)

var (
	canvas      = rgb(0xf3f6fb)
	surface     = rgb(0xffffff)
	ink         = rgb(0x152640)
	secondary   = rgb(0x455975)
	muted       = rgb(0x536782)
	border      = rgb(0xd8e1ed)
	editBorder  = rgb(0xafbfd3)
	track       = rgb(0xe4ebf4)
	blue        = rgb(0x2053bc)
	bluePressed = rgb(0x183f93)
	blueTint    = rgb(0xe9f0ff)
	teal        = rgb(0x077a64)
	tealTint    = rgb(0xe3f5ef)
	amber       = rgb(0xa35a05)
	amberTint   = rgb(0xfff0d7)
	red         = rgb(0xa83140)
	redPressed  = rgb(0x802134)
	redTint     = rgb(0xfce9ed)
	lowLoad     = rgb(0x718bad)
	midLoad     = rgb(0xd28516)
	highLoad    = rgb(0x0b9672)
	guiPID      = os.Getpid()
	guiPIDLabel = "GUI PID " + strconv.Itoa(guiPID)
)

func (a *app) device(r rect) rect {
	return rect{int32(a.px(int(r.left))), int32(a.px(int(r.top))), int32(a.px(int(r.right))), int32(a.px(int(r.bottom)))}
}

// uiPaint converts layout coordinates once at each primitive's boundary.
// DRAWITEM takes a different path because the control already uses pixels.
type uiPaint struct {
	*app
	*painter
}

func (p uiPaint) text(r rect, value string, font uintptr, c color, align uintptr) {
	p.label(p.device(r), value, font, c, align)
}

func (p uiPaint) shape(r rect, diameter int, fill, outline color) {
	p.round(p.device(r), p.px(diameter), fill, outline)
}

func (p uiPaint) longLabel(r rect, value string, font, fallback uintptr, c color) {
	p.adaptive(p.device(r), value, font, fallback, c)
}

func (a *app) render(dc uintptr) {
	saved, _, _ := gSaveDC.Call(dc)
	if saved == 0 {
		return
	}
	defer gRestoreDC.Call(dc, saved)
	base := newPainter(dc)
	p := uiPaint{a, &base}
	l := a.layout
	// Logical client dimensions are floored; cover the residual device pixel
	// at fractional DPI without expanding the layout or the scroll viewport.
	background := a.device(box(0, 0, l.width, l.height))
	background.right += int32(max(1, a.px(1)))
	background.bottom += int32(max(1, a.px(1)))
	p.fill(background, canvas)
	p.header()
	p.parameters()
	p.execution()
	p.liveGrid()
}

func phaseChip(state runner.State) (string, color, color) {
	switch state {
	case runner.Starting:
		return "正在启动", blue, blueTint
	case runner.Running:
		return "运行中", teal, tealTint
	case runner.Stopping:
		return "正在保存", amber, amberTint
	case runner.Completed:
		return "已完成", teal, tealTint
	case runner.Stopped:
		return "已停止", secondary, track
	case runner.Failed:
		return "运行失败", red, redTint
	default:
		return "空闲", secondary, track
	}
}

func (p uiPaint) capsule(r rect, value string, foreground, background color, dot bool) {
	p.shape(r, int(r.bottom-r.top), background, background)
	if dot {
		p.shape(box(int(r.left)+11, int(r.top)+10, 7, 7), 7, foreground, foreground)
		r.left += 15
	}
	p.text(r, value, p.fonts.small, foreground, dtCenter)
}

func (p uiPaint) header() {
	l := p.layout
	right := l.width - panelMargin
	p.shape(box(panelMargin, 22, 4, 17), 4, blue, blue)
	p.text(box(panelMargin+13, 19, 170, 23), "硬件概览", p.fonts.body, blue, 0)

	model := p.cpu.Model
	if model == "" {
		model = "处理器型号未知"
	}
	p.longLabel(box(panelMargin, 42, right-panelMargin, 45), model, p.fonts.title, p.fonts.section, ink)

	x := right - 365
	if p.cpu.LogicalCores > 0 {
		var performance, efficiency int
		for _, core := range p.cpu.Cores {
			switch core.Kind {
			case sysinfo.CorePerformance:
				performance++
			case sysinfo.CoreEfficiency:
				efficiency++
			}
		}
		summary := fmt.Sprintf("%d 个逻辑核心", p.cpu.LogicalCores)
		if performance != 0 && efficiency != 0 {
			summary += fmt.Sprintf("  ·  %dP + %dE", performance, efficiency)
		}
		p.text(box(panelMargin, 89, x-panelMargin-8, 26), summary, p.fonts.control, secondary, 0)
	}
	state, stateInk, stateTint := phaseChip(p.snapshot.State)
	p.capsule(box(x, 89, 88, 27), state, stateInk, stateTint, true)
	p.capsule(box(x+98, 89, 111, 27), guiPIDLabel, secondary, surface, false)
	p.text(box(x+209, 89, 24, 27), "→", p.fonts.control, muted, dtCenter)
	label, active := p.processStatus()
	foreground, background := secondary, surface
	if active {
		foreground, background = teal, tealTint
	}
	p.capsule(box(x+233, 89, 132, 27), label, foreground, background, false)
}

func (a *app) processStatus() (label string, active bool) {
	running := a.run != nil && pending(a.snapshot.State)
	if a.visibleMode() == runner.ModeInProcess {
		if running {
			return "同进程运行中", true
		}
		return "同进程模式", false
	}
	if pid := a.snapshot.WorkerPID; running && pid > 0 && pid != guiPID {
		return "Worker PID " + strconv.Itoa(pid), true
	}
	return "Worker 未启动", false
}

func (p uiPaint) parameters() {
	l := p.layout
	r := l.parameters
	p.shape(r, 16, surface, border)
	x := int(r.left) + panelInset
	p.text(box(x, int(r.top)+12, 150, 26), "测试参数", p.fonts.section, ink, 0)
	p.text(l.modeLabel, "烤机模式", p.fonts.small, secondary, dtRight)
	p.shape(l.modeSwitch, 11, track, track)
	for _, spec := range [...]struct {
		id    int
		label string
		width int
	}{
		{idDuration, "每阶段时长（秒）", 135}, {idStart, "逻辑核心数（起止）", 168},
		{idFPS, "采样频率（FPS）", 132}, {idDirectory, "输出目录", 120},
	} {
		field := l.control(spec.id)
		p.text(box(int(field.left), int(field.top)-26, spec.width, 22), spec.label, p.fonts.small, secondary, 0)
	}
	for _, id := range [...]int{idDuration, idStart, idEnd, idFPS, idDirectory} {
		field := l.control(id)
		field.left--
		field.top--
		field.right++
		field.bottom++
		p.shape(field, 3, surface, editBorder)
	}
	start, end := l.control(idStart), l.control(idEnd)
	p.text(rect{start.right + 4, start.top, end.left - 4, start.bottom}, "→", p.fonts.control, muted, dtCenter)
}

func phaseDetails(s runner.Snapshot, now time.Time) string {
	if s.Stage > 0 && s.TotalStages > 0 {
		phase := fmt.Sprintf("阶段 %d/%d  ·  %d 核负载", s.Stage, s.TotalStages, s.TargetCores)
		if s.State == runner.Running && !s.StageEndsAt.IsZero() {
			remaining := max(0, s.StageEndsAt.Sub(now))
			seconds := int64(remaining / time.Second)
			if remaining%time.Second != 0 {
				seconds++
			}
			if seconds >= 3600 {
				return fmt.Sprintf("%s  ·  剩余 %d:%02d:%02d", phase, seconds/3600, seconds/60%60, seconds%60)
			}
			return fmt.Sprintf("%s  ·  剩余 %02d:%02d", phase, seconds/60, seconds%60)
		}
		if s.State == runner.Completed {
			return fmt.Sprintf("已完成 %d 个阶段  ·  最终 %d 核负载", s.TotalStages, s.TargetCores)
		}
		return phase
	}
	switch s.State {
	case runner.Starting:
		return "正在准备采样与负载…"
	case runner.Stopping:
		return "正在结束测试…"
	case runner.Stopped:
		return "未开始采样，已停止测试"
	case runner.Failed:
		return "测试未能开始"
	default:
		return "等待开始测试"
	}
}

func progress(s runner.Snapshot, now time.Time, duration time.Duration) (phase, total float64) {
	if s.State == runner.Completed {
		return 1, 1
	}
	if s.Stage <= 0 || s.TotalStages <= 0 || s.StageStartedAt.IsZero() {
		return 0, 0
	}
	if !s.EndedAt.IsZero() {
		now = s.EndedAt
	}
	if actual := s.StageEndsAt.Sub(s.StageStartedAt); !s.StageEndsAt.IsZero() && actual > 0 {
		duration = actual
	}
	if duration > 0 {
		phase = min(1, max(0, float64(now.Sub(s.StageStartedAt))/float64(duration)))
	}
	return phase, min(1, (float64(s.Stage-1)+phase)/float64(s.TotalStages))
}

func runError(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	switch {
	case strings.Contains(message, "output directory"), strings.Contains(message, "open CSV"),
		strings.Contains(message, "finish CSV"), strings.Contains(message, "write CSV frame"):
		return "记录文件写入失败。请检查输出目录、写入权限与剩余空间。"
	case strings.Contains(message, "launch worker"):
		return "无法启动工作进程。请确认程序目录中有可运行的 CoreBurnerWorker.exe。"
	case errors.Is(err, fs.ErrPermission):
		return "操作被拒绝。请检查程序和输出目录的访问权限。"
	default:
		return "测试异常中断。请重新开始；若再次失败，请重启程序后重试。"
	}
}

func (a *app) runMessage() string {
	if a.status != "" {
		return a.status
	}
	return runError(a.snapshot.Err)
}

func (p uiPaint) execution() {
	l, s := p.layout, p.snapshot
	r := l.run
	x, y, right := int(r.left)+panelInset, int(r.top), int(r.right)-panelInset
	p.shape(r, 16, surface, border)
	p.text(box(x, y+12, 142, 34), "运行与记录", p.fonts.section, ink, 0)

	now := p.now
	if now.IsZero() {
		now = time.Now()
	}
	frames := "已记录 " + strconv.FormatUint(s.Frames, 10) + " 帧"
	frameWidth := max(132, 48+8*len(strconv.FormatUint(s.Frames, 10)))
	p.longLabel(box(x, y+47, right-x-frameWidth-9, 29), phaseDetails(s, now), p.fonts.data, p.fonts.small, ink)
	p.text(box(right-frameWidth, y+47, frameWidth, 29), frames, p.fonts.small, secondary, dtRight)
	phase, total := progress(s, now, p.stageDuration)
	w := (right - x - 24) / 2
	for _, metric := range [...]struct {
		left  int
		label string
		value float64
		color color
	}{
		{x, "阶段进度", phase, blue}, {x + w + 24, "总进度", total, teal},
	} {
		labelRect := box(metric.left, y+78, w, 20)
		p.text(labelRect, metric.label, p.fonts.small, secondary, 0)
		pct := strconv.Itoa(int(metric.value*100)) + "%"
		p.text(labelRect, pct, p.fonts.small, secondary, dtRight)
		p.meter(box(metric.left, y+102, w, 6), metric.value, metric.color)
	}

	path := s.CSVPath
	if path == "" {
		path = p.lastCSV
	}
	fileLabel, name := "最近保存", "尚未保存 CSV"
	if path != "" {
		name = filepath.Base(path)
		if strings.EqualFold(filepath.Ext(path), ".tmp") {
			fileLabel = "保留文件"
		}
	}
	p.text(box(x, y+115, 59, 31), fileLabel, p.fonts.small, secondary, 0)
	p.longLabel(box(x+66, y+115, right-x-66, 31), name, p.fonts.small, p.fonts.compact, ink)

	if message := p.runMessage(); message != "" {
		p.shape(box(x, y+148, 4, 21), 4, red, red)
		p.longLabel(box(x+11, y+145, right-x-11, 27), message, p.fonts.small, p.fonts.compact, red)
	}
}

func (p uiPaint) meter(r rect, ratio float64, accent color) {
	diameter := int(r.bottom - r.top)
	p.shape(r, diameter, track, track)
	if n := int(math.Round(float64(r.right-r.left) * ratio)); n > 0 {
		r.right = r.left + int32(n)
		p.shape(r, diameter, accent, accent)
	}
}

func (p uiPaint) liveGrid() {
	l := p.layout
	r := l.grid
	headY := int(r.top) - 38
	p.text(box(int(r.left), headY, 170, 28), "实时核心占用", p.fonts.section, ink, 0)
	for i, item := range [...]struct {
		label string
		color color
	}{{"低载", lowLoad}, {"中载", midLoad}, {"高载", highLoad}} {
		x := int(r.right) - 155 + i*53
		p.shape(box(x, headY+10, 8, 8), 8, item.color, item.color)
		p.text(box(x+12, headY, 37, 28), item.label, p.fonts.small, secondary, 0)
	}
	if r.right <= r.left || r.bottom <= r.top {
		return
	}
	if p.cpu.LogicalCores == 0 {
		p.text(box(int(r.left), int(r.top), int(r.right-r.left), 36), "无可用核心数据", p.fonts.small, secondary, 0)
		return
	}

	viewHeight := int(r.bottom - r.top)
	offset := min(max(0, p.gridOffset), max(0, l.gridHeight-viewHeight))
	// The outer render saved this DC. The grid is its last draw operation,
	// so its clip does not need a second GDI SaveDC/RestoreDC pair.
	clip := p.device(r)
	gIntersectClipRect.Call(p.dc, uintptr(clip.left), uintptr(clip.top), uintptr(clip.right), uintptr(clip.bottom))
	for row := offset / (gridCardH + gridGap); ; row++ {
		first := row * l.columns
		if first >= p.cpu.LogicalCores || l.gridTile(row, 0, offset).top >= r.bottom {
			break
		}
		for col := 0; col < l.columns && first+col < p.cpu.LogicalCores; col++ {
			p.coreTile(l.gridTile(row, col, offset), first+col)
		}
	}
	if l.gridHeight > viewHeight {
		x := int(r.right) - 4
		thumb := min(viewHeight, max(18, viewHeight*viewHeight/l.gridHeight))
		y := int(r.top) + (viewHeight-thumb)*offset/(l.gridHeight-viewHeight)
		p.shape(box(x, int(r.top), 4, viewHeight), 4, track, track)
		p.shape(box(x, y, 4, thumb), 4, lowLoad, lowLoad)
	}
}

func (p uiPaint) coreTile(r rect, core int) {
	x, y, w := int(r.left), int(r.top), int(r.right-r.left)
	p.shape(r, 12, surface, border)
	var number, percent [24]byte
	name := strconv.AppendInt(append(number[:0], 'C'), int64(core), 10)
	p.text(box(x+10, y+5, 65, 26), string(name), p.fonts.data, ink, 0)
	value, valueText, accent, valueInk := 0.0, "—", lowLoad, secondary
	if core < len(p.values) && !math.IsNaN(p.values[core]) && !math.IsInf(p.values[core], 0) {
		value = min(100, max(0, p.values[core]))
		valueText = string(append(strconv.AppendFloat(percent[:0], value, 'f', 1, 64), '%'))
		switch {
		case value >= 70:
			accent, valueInk = highLoad, teal
		case value >= 35:
			accent = midLoad
		}
	}
	end := x + w - 10
	if core < len(p.cpu.Cores) {
		kind := p.cpu.Cores[core].Kind
		if kind == sysinfo.CorePerformance || kind == sysinfo.CoreEfficiency {
			chip := box(end-18, y+9, 18, 18)
			chipInk, chipTint := blue, blueTint
			if kind == sysinfo.CoreEfficiency {
				chipInk, chipTint = teal, tealTint
			}
			p.shape(chip, 6, chipTint, chipTint)
			p.text(chip, string(kind), p.fonts.small, chipInk, dtCenter)
			end -= 23
		}
	}
	p.text(box(end-58, y+5, 58, 26), valueText, p.fonts.small, valueInk, dtRight)
	p.meter(box(x+10, y+36, w-20, 6), value/100, accent)
}

func (a *app) drawButton(dc uintptr, id int, r rect, state uint32, label string) {
	const (
		odsSelected = 0x0001
		odsDisabled = 0x0004
		odsFocus    = 0x0010
		odsNoFocus  = 0x0200
	)
	saved, _, _ := gSaveDC.Call(dc)
	if saved == 0 {
		return
	}
	defer gRestoreDC.Call(dc, saved)
	p := newPainter(dc)
	fill, outline, foreground := surface, editBorder, ink
	background := surface
	if mode, isMode := modeButton(id); isMode {
		background = track
		fill, outline, foreground = track, track, secondary
		if mode == a.visibleMode() {
			fill, outline, foreground = blue, blue, surface
			if state&odsSelected != 0 {
				fill, outline = bluePressed, bluePressed
			}
			if state&odsDisabled != 0 {
				fill, outline, foreground = blueTint, editBorder, blue
			}
		} else if state&odsDisabled != 0 {
			foreground = muted
		} else if state&odsSelected != 0 {
			fill, outline, foreground = blueTint, blueTint, blue
		}
	} else {
		switch {
		case id == idPrimary:
			accent, pressed := blue, bluePressed
			if label == "停止并保存" {
				accent, pressed = red, redPressed
			}
			if state&odsSelected != 0 {
				accent = pressed
			}
			fill, outline, foreground = accent, accent, surface
		case state&odsSelected != 0:
			fill, outline, foreground = track, blue, blue
		case id >= idPreset10 && id <= idPreset300:
			fill, outline, foreground = blueTint, blueTint, blue
		}
		if state&odsDisabled != 0 {
			fill, outline, foreground = canvas, border, muted
		}
	}
	p.fill(r, background)
	p.round(r, a.px(9), fill, outline)
	if state&odsFocus != 0 && state&odsNoFocus == 0 {
		d := int32(a.px(2))
		focus := rect{r.left + d, r.top + d, r.right - d, r.bottom - d}
		p.round(focus, a.px(7), fill, foreground)
	}
	p.label(r, label, a.fonts.body, foreground, dtCenter)
}
