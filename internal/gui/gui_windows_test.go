package gui

import (
	"context"
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"core-burner/internal/runner"
	"golang.org/x/sys/windows"
)

const (
	testMinimize = 6 // SW_MINIMIZE
	testRestore  = 9 // SW_RESTORE
)

var (
	testGUIUser32      = windows.NewLazySystemDLL("user32.dll")
	testGetFocus       = testGUIUser32.NewProc("GetFocus")
	testGetAncestor    = testGUIUser32.NewProc("GetAncestor")
	testGetWindow      = testGUIUser32.NewProc("GetWindow")
	testGetWindowPID   = testGUIUser32.NewProc("GetWindowThreadProcessId")
	testWindowEnabled  = testGUIUser32.NewProc("IsWindowEnabled")
	testWindowVisible  = testGUIUser32.NewProc("IsWindowVisible")
	testEnumWindows    = testGUIUser32.NewProc("EnumWindows")
	testSetWinEvent    = testGUIUser32.NewProc("SetWinEventHook")
	testUnhookWinEvent = testGUIUser32.NewProc("UnhookWinEvent")
	testSetCBT         = testGUIUser32.NewProc("SetWindowsHookExW")
	testUnhookCBT      = testGUIUser32.NewProc("UnhookWindowsHookEx")
	testNextCBT        = testGUIUser32.NewProc("CallNextHookEx")
	testSetWndProc     = testGUIUser32.NewProc("SetWindowLongPtrW")
	testCallWndProc    = testGUIUser32.NewProc("CallWindowProcW")
	testGetUpdateRect  = testGUIUser32.NewProc("GetUpdateRect")
	testSetFocus       = testGUIUser32.NewProc("SetFocus")
	testGUIResources   = testGUIUser32.NewProc("GetGuiResources")
	testCurrentThread  = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCurrentThreadId")
)

func TestNativeGUIRepeatedTeardown(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cycle := func() {
		a := newGUITestApp(t)
		createGUITestWindow(t, a)
		a.show()
		pumpMessages()
		if a.buffer.dc == 0 {
			t.Fatal("visible window did not allocate its GDI back buffer")
		}
		hwnd := a.hwnd
		closeGUITestApp(a)
		if a.hwnd != 0 || windowsByHandle[hwnd] != nil || a.buffer.dc != 0 || a.timer {
			t.Fatalf("teardown left window state: hwnd=%#x, DC=%#x, timer=%t", a.hwnd, a.buffer.dc, a.timer)
		}
	}
	counts := func() [2]uintptr {
		var result [2]uintptr
		for i := range result { // GR_GDIOBJECTS, GR_USEROBJECTS
			n, _, err := testGUIResources.Call(uintptr(windows.CurrentProcess()), uintptr(i))
			if n == 0 && err != windows.ERROR_SUCCESS {
				t.Fatalf("GetGuiResources(%d): %v", i, err)
			}
			result[i] = n
		}
		return result
	}
	// Let native controls initialize shared resources before taking a baseline.
	for range 4 {
		cycle()
	}
	before := counts()
	for range 5 {
		cycle()
	}
	if after := counts(); after[0] > before[0] || after[1] > before[1] {
		t.Fatalf("GDI/USER handles grew after repeated open/close: %v → %v", before, after)
	}
	t.Logf("steady-state GDI/USER handle counts: %v → %v", before, counts())
}

func TestNativeGUIMinimized(t *testing.T) {
	t.Run("Worker", func(t *testing.T) { testNativeGUIMinimized(t, runner.ModeWorker) })
	t.Run("InProcess", func(t *testing.T) { testNativeGUIMinimized(t, runner.ModeInProcess) })
}

func testNativeGUIMinimized(t *testing.T, mode runner.ExecutionMode) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	a := newGUITestApp(t)
	if a.cpu.LogicalCores < 2 {
		t.Skip("the two-stage test requires at least two logical processors")
	}
	if mode == runner.ModeWorker {
		a.cfg.WorkerPath = buildGUITestWorker(t)
	} else {
		a.cfg.WorkerPath = filepath.Join(t.TempDir(), "unavailable-worker.exe")
	}
	a.cfg.OutputDir = t.TempDir()
	createGUITestWindow(t, a)
	defer closeGUITestApp(a)
	paint := traceGUIParentPaint(t, a.hwnd)
	defer paint.close()
	a.show()
	guiAwait(t, "initial parent paint", func() bool { return paint.dirtyPaints > 0 })
	watch := watchGUIPopups(t, a.hwnd)
	defer watch.close()

	c := a.controls
	if worker, local := text(c.modeWorker), text(c.modeInProcess); worker != "独立子进程" || local != "同进程" {
		t.Fatalf("mode button captions: got %q and %q", worker, local)
	}
	assertGUIMode(t, a, runner.ModeWorker, true, "Worker 未启动")
	testSetFocus.Call(c.fps)
	dispatchMessage(&message{hwnd: c.fps, message: wmKeyDown, wParam: 0x09}) // VK_TAB
	if focus, _, _ := testGetFocus.Call(); focus != c.modeWorker {
		t.Fatalf("Tab from FPS: focus %#x, want Worker mode %#x", focus, c.modeWorker)
	}
	dispatchMessage(&message{hwnd: c.modeWorker, message: wmKeyDown, wParam: 0x09}) // VK_TAB
	if focus, _, _ := testGetFocus.Call(); focus != c.modeInProcess {
		t.Fatalf("Tab from Worker mode: focus %#x, want InProcess mode %#x", focus, c.modeInProcess)
	}
	dispatchMessage(&message{hwnd: c.modeInProcess, message: wmKeyDown, wParam: 0x0d}) // VK_RETURN
	assertGUIMode(t, a, runner.ModeInProcess, true, "同进程模式")
	guiClick(c.modeWorker)
	assertGUIMode(t, a, runner.ModeWorker, true, "Worker 未启动")
	otherButton, idleStatus := c.modeInProcess, "Worker 未启动"
	if mode == runner.ModeInProcess {
		guiClick(c.modeInProcess)
		otherButton, idleStatus = c.modeWorker, "同进程模式"
	}
	assertGUIMode(t, a, mode, true, idleStatus)

	testSetFocus.Call(c.duration)
	dispatchMessage(&message{hwnd: c.duration, message: wmKeyDown, wParam: 0x09}) // VK_TAB
	if focus, _, _ := testGetFocus.Call(); focus != c.preset10 {
		t.Fatalf("Tab from duration: focus %#x, want first preset %#x", focus, c.preset10)
	}
	dispatchMessage(&message{hwnd: c.directory, message: wmKeyDown, wParam: 0x0d}) // VK_RETURN
	pumpMessages()
	if got := text(c.directory); got != a.cfg.OutputDir {
		t.Fatalf("Enter altered the single-line directory: %q", got)
	}
	for _, preset := range []struct {
		button uintptr
		want   string
	}{{c.preset10, "10"}, {c.preset60, "60"}, {c.preset300, "300"}} {
		guiClick(preset.button)
		if got := text(c.duration); got != preset.want {
			t.Fatalf("duration preset set %q, want %q", got, preset.want)
		}
	}
	setText(c.end, "1") // An inverted range on a machine of any tested topology.
	for _, bad := range []struct {
		name, value, good string
		control           uintptr
	}{
		{"overflowing duration", "9223372037", "1", c.duration},
		{"inverted core range", "2", "1", c.start},
		{"out-of-range FPS", "21", "10", c.fps},
		{"empty output directory", "   ", a.cfg.OutputDir, c.directory},
	} {
		guiClick(c.preset10) // Clear feedback left by the preceding invalid submission.
		setText(c.duration, "1")
		setText(bad.control, bad.value)
		guiClick(c.primary)
		watch.assertNoViolation(t)
		if a.run != nil || a.status == "" {
			t.Fatalf("%s: expected inline validation without starting a worker; status=%q", bad.name, a.status)
		}
		if a.layout.run.bottom-a.layout.run.top != runErrorH || int(a.layout.grid.top-a.layout.run.bottom) != gridTopGap {
			t.Fatal("inline validation did not reserve space above the live grid")
		}
		setText(bad.control, bad.good)
	}
	setText(c.end, "2")
	guiClick(c.primary)
	watch.assertNoViolation(t)
	if a.run == nil || a.stageDuration != time.Second || a.status != "" {
		t.Fatalf("Start did not accept the edited controls: snapshot=%+v status=%q", a.snapshot, a.status)
	}
	if a.layout.run.bottom-a.layout.run.top != runH {
		t.Fatal("successful submission did not restore the compact run card")
	}
	assertGUIControls(t, a, false, "停止并保存")
	guiClick(otherButton) // A disabled segment must not change the selection.
	assertGUIMode(t, a, mode, false, runningGUIStatus(mode, a.snapshot.WorkerPID))
	uUpdateWindow.Call(a.hwnd) // Finish pending control-change paint before minimizing.

	// Use the OS action, not an injected WM_SIZE. Only the test restores it.
	uShowWindow.Call(a.hwnd, testMinimize)
	uiTime := a.now
	watch.observeForeground(t)
	paint.iconicExpected = true
	// Exercise the guard even if Windows itself never queues paint/timer work
	// for our iconic window; a queued message just before minimizing is legal.
	// Drop the old back buffer so any actual WM_PAINT rendering while iconic
	// would recreate it. Windows itself can dirty an update region during
	// minimization; validating that region is not rendering.
	a.buffer.close()
	uSendMessage.Call(a.hwnd, wmPaint, 0, 0)
	uSendMessage.Call(a.hwnd, wmTimer, uiTimer, 0)
	assertIconicPrintSuppressed(t, a.hwnd)
	paints := paint.dirtyPaints

	var stages [3]bool
	var workerPID int
	var done runner.Snapshot
	guiAwait(t, "both stages, CSV completion and delivery of the completion message", func() bool {
		s := a.runner.Snapshot()
		if s.Mode != mode {
			t.Fatalf("GUI selected mode %v, runner snapshot has mode %v", mode, s.Mode)
		}
		if mode == runner.ModeWorker && s.WorkerPID != 0 {
			if workerPID != 0 && s.WorkerPID != workerPID {
				t.Fatalf("worker PID changed during staircase: %d → %d", workerPID, s.WorkerPID)
			}
			if workerPID == 0 {
				assertDirectChild(t, s.WorkerPID)
			}
			workerPID = s.WorkerPID
		}
		watch.assertBackground(t, workerPID)
		if a.timer || a.now != uiTime || a.buffer.dc != 0 || paint.restoredUnexpectedly {
			t.Fatalf("minimized UI work: timer=%t; buffer=%#x; tick ran=%t; transient restore=%t", a.timer, a.buffer.dc, a.now != uiTime, paint.restoredUnexpectedly)
		}
		switch s.State {
		case runner.Running:
			if mode == runner.ModeInProcess && s.WorkerPID != os.Getpid() {
				t.Fatalf("in-process workload PID = %d, want GUI PID %d", s.WorkerPID, os.Getpid())
			}
			if s.Stage < 1 || s.Stage > 2 || s.TargetCores != s.Stage || s.TotalStages != 2 || s.StageEndsAt.Sub(s.StageStartedAt) != time.Second {
				t.Fatalf("unexpected live stage: %+v", s)
			}
			stages[s.Stage] = true
		case runner.Failed, runner.Stopped:
			t.Fatalf("background run did not complete successfully: %+v", s)
		case runner.Completed:
			done = s
			return a.run == nil
		}
		return false
	})
	if !stages[1] || !stages[2] || (mode == runner.ModeWorker && workerPID <= 0) {
		t.Fatalf("did not observe both live stages in mode %v: stages=%v worker PID=%d", mode, stages, workerPID)
	}
	if done.Err != nil || done.Stage != 2 || done.TotalStages != 2 || done.TargetCores != 2 || done.WorkerPID != 0 {
		t.Fatalf("unexpected completion: %+v", done)
	}
	// Read the finalized recording while still iconic, then dispatch anything
	// Windows queued during completion before allowing the explicit restore.
	checkMinimizedCSV(t, done, a.cfg.OutputDir, a.cpu.LogicalCores)
	pumpMessages()
	watch.assertBackground(t, workerPID)
	if a.timer || a.now != uiTime || a.buffer.dc != 0 || paint.restoredUnexpectedly {
		t.Fatalf("minimized completion woke the UI: timer=%t buffer=%#x tick ran=%t transient restore=%t", a.timer, a.buffer.dc, a.now != uiTime, paint.restoredUnexpectedly)
	}
	watch.close()
	paint.iconicExpected = false

	uShowWindow.Call(a.hwnd, testRestore)
	guiAwait(t, "restored paint, completed state and resumed native idle sampling", func() bool {
		return !a.iconic() && a.timer && paint.dirtyPaints > paints && a.buffer.dc != 0 && a.snapshot.State == runner.Completed &&
			len(a.values) == a.cpu.LogicalCores
	})
	if a.snapshot.CSVPath != done.CSVPath || a.snapshot.Frames != done.Frames || a.snapshot.Stage != done.Stage {
		t.Fatalf("restored UI did not catch up: got %+v; runner finished %+v", a.snapshot, done)
	}
	assertGUIControls(t, a, true, "开始烤机")
	assertGUIMode(t, a, mode, true, idleStatus)
	measureVisibleIdle(t, a)

	// Repeat with a manual stop and enough time to see the running capsule.
	setText(c.duration, "30")
	setText(c.end, "1")
	guiClick(c.primary)
	guiAwait(t, "visibly running with recorded samples", func() bool {
		if a.run == nil {
			t.Fatalf("second run failed: %+v; status=%q", a.snapshot, a.status)
		}
		return a.snapshot.State == runner.Running && a.snapshot.Frames > 0
	})
	assertGUIMode(t, a, mode, false, runningGUIStatus(mode, a.snapshot.WorkerPID))
	guiClick(c.primary)
	guiAwait(t, "manual stop and enabled inputs", func() bool { return a.run == nil })
	if a.snapshot.State != runner.Stopped || a.snapshot.CSVPath == "" {
		t.Fatalf("Stop did not finalize the active run: %+v", a.snapshot)
	}
	assertGUIControls(t, a, true, "开始烤机")
	assertGUIMode(t, a, mode, true, idleStatus)
	guiClick(otherButton)
	if mode == runner.ModeWorker {
		assertGUIMode(t, a, runner.ModeInProcess, true, "同进程模式")
	} else {
		assertGUIMode(t, a, runner.ModeWorker, true, "Worker 未启动")
	}
}

func assertDirectChild(t *testing.T, pid int) {
	t.Helper()
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(h, &entry); err == nil; err = windows.Process32Next(h, &entry) {
		if int(entry.ProcessID) == pid {
			if int(entry.ParentProcessID) != os.Getpid() {
				t.Fatalf("Worker PID %d parent = %d, want GUI PID %d", pid, entry.ParentProcessID, os.Getpid())
			}
			return
		}
	}
	t.Fatalf("Worker PID %d absent from native process snapshot", pid)
}

func newGUITestApp(t *testing.T) *app {
	t.Helper()
	if err := initUI(); err != nil {
		t.Fatal(err)
	}
	a, err := newApp()
	if err != nil {
		t.Fatal(err)
	}
	if a.runner == nil || a.idle == nil {
		t.Fatalf("native runner and idle sampler must be available; status=%q", a.status)
	}
	return a
}

func createGUITestWindow(t *testing.T, a *app) {
	t.Helper()
	if err := a.createWindow(); err != nil {
		pumpMessages() // createWindow may have destroyed a partially initialized HWND.
		t.Fatal(err)
	}
}

func closeGUITestApp(a *app) {
	a.destroy()
	pumpMessages() // Consume the production WM_QUIT before releasing the UI thread.
}

func guiClick(hwnd uintptr) { uSendMessage.Call(hwnd, bmClick, 0, 0) }

func guiAwait(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if !pumpMessages() {
			t.Fatalf("window quit while waiting for %s", what)
		}
		if ready() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func assertGUIControls(t *testing.T, a *app, inputsEnabled bool, primary string) {
	t.Helper()
	for _, hwnd := range a.controls.inputs() {
		enabled, _, _ := testWindowEnabled.Call(hwnd)
		if (enabled != 0) != inputsEnabled {
			t.Errorf("input %q enabled=%t, want %t", text(hwnd), enabled != 0, inputsEnabled)
		}
	}
	enabled, _, _ := testWindowEnabled.Call(a.controls.primary)
	if got := text(a.controls.primary); enabled == 0 || got != primary {
		t.Fatalf("primary button enabled=%t caption=%q, want enabled and %q", enabled != 0, got, primary)
	}
}

func runningGUIStatus(mode runner.ExecutionMode, workerPID int) string {
	if mode == runner.ModeInProcess {
		return "同进程运行中"
	}
	if workerPID > 0 {
		return "Worker PID " + strconv.Itoa(workerPID)
	}
	return "Worker 未启动"
}

func assertGUIMode(t *testing.T, a *app, mode runner.ExecutionMode, enabled bool, status string) {
	t.Helper()
	if got := a.cfg.Mode; got != mode {
		t.Fatalf("configured mode = %v, want %v", got, mode)
	}
	if got, _ := a.processStatus(); got != status {
		t.Fatalf("process capsule = %q, want %q", got, status)
	}
	selected := blue
	if !enabled {
		selected = blueTint
	}
	for _, c := range [...]controlRef{{idModeWorker, a.controls.modeWorker}, {idModeInProcess, a.controls.modeInProcess}} {
		var r rect
		uGetClientRect.Call(c.hwnd, uintptr(unsafe.Pointer(&r)))
		w, h := int(r.right), int(r.bottom)
		sample := a.px(7) // Past the corner, before the centered text.
		if w <= sample || h <= sample {
			t.Fatalf("mode button %q has invalid dimensions %dx%d", text(c.hwnd), w, h)
		}
		d := newGUIDIB(t, w, h)
		printGUIButton(a.hwnd, d.dc, c, r)
		ok, _, err := testGUIGDIFlush.Call()
		if ok == 0 {
			d.close()
			t.Fatalf("flush owner-drawn mode button %q: %v", text(c.hwnd), err)
		}
		i := 4 * (sample*w + sample)
		got := color(d.pixels[i+2]) | color(d.pixels[i+1])<<8 | color(d.pixels[i])<<16
		d.close()
		want := track
		if buttonMode, _ := modeButton(c.id); buttonMode == mode {
			want = selected
		}
		if got != want {
			t.Errorf("button %q selection fill = %#06x, want %#06x", text(c.hwnd), got, want)
		}
	}
}

func guiRepoRoot(t *testing.T) string {
	t.Helper()
	_, source, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(source), "..", "..")
	if !filepath.IsAbs(root) {
		// Under -trimpath the source path is module-relative, but go test still
		// runs the executable in the package directory.
		var err error
		root, err = filepath.Abs(filepath.Join("..", ".."))
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("locate repository from test source %q: %v", source, err)
	}
	return root
}

func buildGUITestWorker(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "CoreBurnerWorker.exe")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", path, "./cmd/coreburner-worker")
	cmd.Dir = guiRepoRoot(t)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build real worker: %v\n%s", err, out)
	}
	return path
}

func checkMinimizedCSV(t *testing.T, done runner.Snapshot, dir string, cores int) {
	t.Helper()
	if filepath.Dir(done.CSVPath) != dir || filepath.Ext(done.CSVPath) != ".csv" || !strings.Contains(filepath.Base(done.CSVPath), "_Test1-2C_") {
		t.Fatalf("unexpected finalized CSV path %q, want a Test1-2C CSV in %q", done.CSVPath, dir)
	}
	f, err := os.Open(done.CSVPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"timestamp", "elapsed_sec", "stage", "target_cores"}
	for core := range cores {
		want = append(want, "core_"+strconv.Itoa(core))
	}
	if len(rows) == 0 || !slices.Equal(rows[0], want) {
		t.Fatalf("CSV header mismatch: want %v", want)
	}
	if uint64(len(rows)-1) != done.Frames {
		t.Fatalf("CSV has %d data rows, runner counted %d", len(rows)-1, done.Frames)
	}
	var frames [3]int
	var elapsed, peak float64
	stage := 1
	for i, row := range rows[1:] {
		if _, err := time.Parse(time.RFC3339Nano, row[0]); err != nil {
			t.Fatalf("row %d: invalid timestamp %q: %v", i+2, row[0], err)
		}
		s, stageErr := strconv.Atoi(row[2])
		if stageErr != nil || s < stage || s > 2 || row[3] != row[2] {
			t.Fatalf("row %d: invalid stage/target %q/%q after stage %d", i+2, row[2], row[3], stage)
		}
		stage = s
		frames[s]++
		seconds, err := strconv.ParseFloat(row[1], 64)
		if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= elapsed {
			t.Fatalf("row %d: invalid elapsed time %q after %.2f seconds", i+2, row[1], elapsed)
		}
		elapsed = seconds
		for core, value := range row[4:] {
			p, err := strconv.ParseFloat(value, 64)
			if err != nil || math.IsNaN(p) || p < 0 || p > 100 {
				t.Fatalf("row %d core %d: invalid usage %q", i+2, core, value)
			}
			peak = max(peak, p)
		}
	}
	for stage := 1; stage <= 2; stage++ {
		if n := frames[stage]; n < 8 || n > 10 {
			t.Errorf("stage %d: got %d frames, want about 10 at 10 Hz for one second", stage, n)
		}
	}
	if peak == 0 {
		t.Error("no native CPU activity recorded in either workload stage")
	}
}

// WinEvent delivery is out-of-context on the installing UI thread. The CBT
// hook is thread-local and sees synchronous activation or popup creation even
// when the offending window disappears before an asynchronous notification.
// This also keeps an accidental modal dialog from blocking the test's pump.
type minimizedGUIWatch struct {
	hwnd, foregroundHook, showHook, cbtHook uintptr
	workerPID                               int
	violation                               string
}

var (
	guiWatch        *minimizedGUIWatch // accessed only on the owning test UI thread
	guiForegroundCB = windows.NewCallback(guiForegroundEvent)
	guiCBTCB        = windows.NewCallback(guiCBTEvent)
	guiEnumCB       = windows.NewCallback(guiEnumWindow)
)

func watchGUIPopups(t *testing.T, hwnd uintptr) *minimizedGUIWatch {
	t.Helper()
	const eventObjectShow = 0x8002
	w := &minimizedGUIWatch{hwnd: hwnd}
	var err error
	// Filter SHOW to this process to catch cross-thread owned windows
	// without observing accessibility traffic from unrelated applications.
	w.showHook, _, err = testSetWinEvent.Call(eventObjectShow, eventObjectShow, 0, guiForegroundCB, uintptr(os.Getpid()), 0, 0)
	if w.showHook == 0 {
		w.close()
		t.Fatalf("install WinEvent popup observation: %v", err)
	}
	thread, _, _ := testCurrentThread.Call()
	w.cbtHook, _, err = testSetCBT.Call(5, guiCBTCB, 0, thread) // WH_CBT
	if w.cbtHook == 0 {
		w.close()
		t.Fatalf("install thread-local CBT observation: %v", err)
	}
	guiWatch = w
	return w
}

func (w *minimizedGUIWatch) observeForeground(t *testing.T) {
	t.Helper()
	const eventSystemForeground = 3
	var err error
	w.foregroundHook, _, err = testSetWinEvent.Call(eventSystemForeground, eventSystemForeground, 0, guiForegroundCB, 0, 0, 0)
	if w.foregroundHook == 0 {
		t.Fatalf("install WinEvent foreground observation: %v", err)
	}
}

func (w *minimizedGUIWatch) close() {
	if w.cbtHook != 0 {
		testUnhookCBT.Call(w.cbtHook)
		w.cbtHook = 0
	}
	if w.foregroundHook != 0 {
		testUnhookWinEvent.Call(w.foregroundHook)
		w.foregroundHook = 0
	}
	if w.showHook != 0 {
		testUnhookWinEvent.Call(w.showHook)
		w.showHook = 0
	}
	guiWatch = nil
}

func (w *minimizedGUIWatch) assertBackground(t *testing.T, workerPID int) {
	t.Helper()
	w.workerPID = workerPID
	iconic, _, _ := uIsIconic.Call(w.hwnd)
	foreground, _, _ := uGetForegroundWindow.Call()
	focus, _, _ := testGetFocus.Call()
	root, _, _ := testGetAncestor.Call(focus, 2) // GA_ROOT (walks parents, not owners)
	// An input queue can retain a last active HWND in an isolated desktop;
	// it is neither the system foreground window nor the keyboard focus.
	if iconic == 0 || foreground == w.hwnd || root == w.hwnd {
		t.Fatalf("not strictly background: iconic=%t GUI=%#x foreground=%#x focus=%#x", iconic != 0, w.hwnd, foreground, focus)
	}
	if enabled, _, _ := testWindowEnabled.Call(w.hwnd); enabled == 0 {
		t.Fatal("minimized GUI was disabled (possible modal popup)")
	}
	testEnumWindows.Call(guiEnumCB, 0)
	w.assertNoViolation(t)
}

func (w *minimizedGUIWatch) assertNoViolation(t *testing.T) {
	t.Helper()
	if w.violation != "" {
		t.Fatal(w.violation)
	}
}

func guiForegroundEvent(hook, _, hwnd, objectID, childID, _, _ uintptr) uintptr {
	w := guiWatch
	if w == nil {
		return 0
	}
	if hook == w.foregroundHook && hwnd == w.hwnd {
		w.violation = "WinEvent observed the minimized GUI become foreground"
	}
	if hook == w.showHook && objectID == 0 && childID == 0 && hwnd != w.hwnd && ownedByGUI(hwnd, w.hwnd) {
		w.violation = fmt.Sprintf("WinEvent observed an owned popup %#x show while GUI was minimized", hwnd)
	}
	return 0
}

func guiCBTEvent(code, hwnd, data uintptr) uintptr {
	if w := guiWatch; w != nil {
		switch code {
		case 3: // HCBT_CREATEWND; the payload starts with a pointer to CREATESTRUCTW.
			type createHeader struct {
				params, instance, menu, parent uintptr
				cy, cx, y, x, style            int32
			}
			p := *(**createHeader)(nativePointer(data))
			if uint32(p.style)&wsChild == 0 {
				w.violation = fmt.Sprintf("unexpected new top-level window %#x (owner %#x) on GUI thread", hwnd, p.parent)
				return 1 // Veto creation so a modal loop cannot hang the test.
			}
		case 5: // HCBT_ACTIVATE
			if w.foregroundHook != 0 && hwnd == w.hwnd {
				w.violation = "CBT observed activation of the minimized GUI"
			}
		}
	}
	r, _, _ := testNextCBT.Call(0, code, hwnd, data)
	return r
}

func guiEnumWindow(hwnd, _ uintptr) uintptr {
	w := guiWatch
	if w == nil || hwnd == w.hwnd {
		return 1
	}
	// An edit can own pre-existing hidden system windows (e.g. IME). The
	// show and CBT hooks separately catch even transient visible popups.
	visible, _, _ := testWindowVisible.Call(hwnd)
	if visible != 0 && ownedByGUI(hwnd, w.hwnd) {
		w.violation = fmt.Sprintf("owned popup %#x exists while GUI is minimized", hwnd)
		return 0
	}
	if w.workerPID != 0 {
		var pid uint32
		testGetWindowPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if int(pid) == w.workerPID {
			w.violation = fmt.Sprintf("worker %d created a top-level window %#x", pid, hwnd)
			return 0
		}
	}
	return 1
}

func ownedByGUI(hwnd, gui uintptr) bool {
	for hwnd != 0 {
		hwnd, _, _ = testGetWindow.Call(hwnd, 4) // GW_OWNER
		if hwnd == gui {
			return true
		}
	}
	return false
}

type guiPaintTrace struct {
	hwnd, previous                       uintptr
	dirtyPaints                          int
	iconicExpected, restoredUnexpectedly bool
}

var (
	guiPaintObserver *guiPaintTrace
	guiTraceCallback = windows.NewCallback(guiTraceWndProc)
)

func traceGUIParentPaint(t *testing.T, hwnd uintptr) *guiPaintTrace {
	t.Helper()
	if runtime.GOARCH == "386" || runtime.GOARCH == "arm" {
		testSetWndProc = testGUIUser32.NewProc("SetWindowLongW")
	}
	previous, _, err := testSetWndProc.Call(hwnd, ^uintptr(3), guiTraceCallback) // GWLP_WNDPROC = -4
	if previous == 0 {
		t.Fatalf("subclass test GUI window: %v", err)
	}
	p := &guiPaintTrace{hwnd: hwnd, previous: previous}
	guiPaintObserver = p
	return p
}

func (p *guiPaintTrace) close() {
	testSetWndProc.Call(p.hwnd, ^uintptr(3), p.previous)
	guiPaintObserver = nil
}

func guiTraceWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	p := guiPaintObserver
	if p == nil || p.hwnd != hwnd {
		r, _, _ := uDefWindowProc.Call(hwnd, msg, wParam, lParam)
		return r
	}
	if msg == wmPaint {
		// A sent/queued WM_PAINT with an empty update region only validates;
		// count window invalidations reaching paint, not such empty messages.
		if dirty, _, _ := testGetUpdateRect.Call(hwnd, 0, 0); dirty != 0 {
			p.dirtyPaints++
		}
	}
	if p.iconicExpected && msg == wmSize && wParam != sizeMinimized {
		if iconic, _, _ := uIsIconic.Call(hwnd); iconic == 0 {
			p.restoredUnexpectedly = true
		}
	}
	r, _, _ := testCallWndProc.Call(p.previous, hwnd, msg, wParam, lParam)
	return r
}
