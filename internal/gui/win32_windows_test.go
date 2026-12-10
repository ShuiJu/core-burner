package gui

import (
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	uGetForegroundWindow = user32.NewProc("GetForegroundWindow")
	uGetWindowRect       = user32.NewProc("GetWindowRect")
	uPeekMessage         = user32.NewProc("PeekMessageW")
)

func pumpMessages() bool {
	for {
		var msg message
		if ok, _, _ := uPeekMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 1); ok == 0 { // PM_REMOVE
			return true
		}
		if msg.message == 0x0012 { // WM_QUIT
			return false
		}
		dispatchMessage(&msg)
	}
}

// Measure a real window's process CPU time rather than estimates from task
// manager display rounding. Report, rather than fail on, machine-specific cost.
func measureVisibleIdle(t *testing.T, a *app) {
	t.Helper()
	startCPU, start := guiCPUTime(t), time.Now()
	for time.Since(start) < time.Second {
		if !pumpMessages() || a.iconic() {
			t.Fatal("window unavailable for idle CPU measurement")
		}
		time.Sleep(10 * time.Millisecond)
	}
	percent := 100 * float64(guiCPUTime(t)-startCPU) / float64(time.Since(start))
	t.Logf("visible UI + native idle sampler CPU: %.3f%% of %d logical processors (%.2f%% of one core)",
		percent/float64(a.cpu.LogicalCores), a.cpu.LogicalCores, percent)
}

func guiCPUTime(t *testing.T) time.Duration {
	t.Helper()
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &user); err != nil {
		t.Fatal(err)
	}
	units := func(v windows.Filetime) uint64 { return uint64(v.HighDateTime)<<32 | uint64(v.LowDateTime) }
	return time.Duration(units(kernel)+units(user)) * 100
}
