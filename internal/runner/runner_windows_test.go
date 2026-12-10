package runner

import (
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"core-burner/internal/protocol"
	"core-burner/internal/sysinfo"
	"golang.org/x/sys/windows"
)

func TestIntegration(t *testing.T) {
	worker := filepath.Join(t.TempDir(), "CoreBurnerWorker.exe")
	cmd := exec.Command("go", "build", "-o", worker, "../../cmd/coreburner-worker")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build real worker: %v\n%s", err, out)
	}
	for _, test := range []struct {
		name string
		run  func(*testing.T, string)
	}{
		{"CompletedStaircaseNative", testCompletedStaircaseNative},
		{"ConcurrentStopAndBlockedCallback", testConcurrentStopAndBlockedCallback},
		{"StopAfterPartialStaircase", testStopAfterPartialStaircase},
		{"UnexpectedWorkerExitKeepsCSV", testUnexpectedWorkerExitKeepsCSV},
		{"StartupFailureAndCancelBeforeFirstFrame", testStartupFailureAndCancelBeforeFirstFrame},
		{"WorkerExitsOnStdinEOF", testWorkerExitsOnStdinEOF},
		{"WorkerExitsWhenParentKilled", testWorkerExitsWhenParentKilled},
	} {
		t.Run(test.name, func(t *testing.T) { test.run(t, worker) })
	}
}

func TestValidationAndSamplingGrid(t *testing.T) {
	good := DefaultConfig(24)
	if err := good.Validate(24); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.Mode = ExecutionMode(255) },
		func(c *Config) { c.StartCores = 0 }, func(c *Config) { c.StartCores = 8; c.EndCores = 7 },
		func(c *Config) { c.EndCores = 25 }, func(c *Config) { c.StageDuration = time.Second - 1 },
		func(c *Config) { c.SampleFPS = 0 }, func(c *Config) { c.SampleFPS = 21 },
	} {
		bad := good
		mutate(&bad)
		if err := bad.Validate(24); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	for fps := 1; fps <= 20; fps++ {
		for tick := int64(1); tick < 1000; tick++ {
			due := time.Duration(tick * int64(time.Second) / int64(fps))
			if nextGridOffset(due-1, fps) != due || nextGridOffset(due, fps) != gridOffset(tick+1, fps) {
				t.Fatalf("fps %d tick %d: fixed grid did not advance", fps, tick)
			}
		}
	}
}

func setupRun(t *testing.T, worker string, stages int) (*Runner, Config) {
	t.Helper()
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig(r.CPU().LogicalCores)
	cfg.EndCores = min(cfg.EndCores, stages)
	cfg.StageDuration = time.Second
	cfg.WorkerPath, cfg.OutputDir = worker, t.TempDir()
	return r, cfg
}

func start(t *testing.T, r *Runner, cfg Config) *Run {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	t.Cleanup(cancel)
	run, err := r.Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { run.Stop(); run.Wait() })
	return run
}

func await(t *testing.T, r *Runner, pred func(Snapshot) bool) Snapshot {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(6 * time.Second)
	defer timeout.Stop()
	for {
		s := r.Snapshot()
		if pred(s) {
			return s
		}
		if s.State == Failed || s.State == Completed || s.State == Stopped {
			t.Fatalf("unexpected final state: %+v", s)
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("timed out in state %+v", s)
		}
	}
}

func testCompletedStaircaseNative(t *testing.T, worker string) {
	r, cfg := setupRun(t, worker, 2)
	run := start(t, r, cfg)
	s := await(t, r, func(s Snapshot) bool { return s.State == Running })
	if parent, err := parentPID(s.WorkerPID); err != nil || parent != os.Getpid() {
		t.Fatalf("worker %d parent = %d, %v; want %d", s.WorkerPID, parent, err, os.Getpid())
	}
	if _, err := r.Start(context.Background(), cfg); err == nil {
		t.Fatal("allowed overlapping runs")
	}
	if cfg.EndCores > 1 {
		next := await(t, r, func(s Snapshot) bool { return s.Stage == 2 })
		if next.WorkerPID != s.WorkerPID {
			t.Fatal("PID changed between stages")
		}
	}
	s = run.Wait()
	if s.State != Completed || s.Err != nil || s.WorkerPID != 0 || s.Stage != cfg.EndCores {
		t.Fatalf("final state: %+v", s)
	}
	stats := checkCSV(t, r, cfg, s)
	if stats.peak < 50 {
		t.Fatalf("no sustained native per-core load observed (peak %.1f%%)", stats.peak)
	}
	for stage := 1; stage <= cfg.EndCores; stage++ {
		if stats.frames[stage] < 8 || stats.frames[stage] > 10 {
			t.Fatalf("stage %d: %d frames, expected ~10", stage, stats.frames[stage])
		}
	}
	t.Logf("%d logical processors: native load peak %.1f%%; maximum within-stage interval error %s", r.CPU().LogicalCores, stats.peak, stats.maxIntervalError)
	if r.CPU().LogicalCores == 24 && stats.maxIntervalError >= 5*time.Millisecond {
		t.Fatalf("24-core sampling interval error %s (want <5ms)", stats.maxIntervalError)
	}
}

func testConcurrentStopAndBlockedCallback(t *testing.T, worker string) {
	r, cfg := setupRun(t, worker, 3)
	cfg.StageDuration = 10 * time.Second
	entered, unblock := make(chan struct{}), make(chan struct{})
	var once sync.Once
	cfg.OnFrame = func(f Frame) {
		once.Do(func() { close(entered) })
		<-unblock
		f.Utilization[0] = -999 // callback owns a copy, never the sampler or CSV buffer
	}
	defer close(unblock)
	run := start(t, r, cfg)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("callback not called")
	}
	await(t, r, func(s Snapshot) bool { return s.Frames >= 3 })
	const clients = 48
	var group sync.WaitGroup
	for range clients {
		group.Go(func() {
			for range 100 {
				_ = r.Snapshot()
			}
			run.Stop()
			if s := run.Wait(); s.State != Stopped || s.Err != nil {
				t.Errorf("concurrent stop: %+v", s)
			}
		})
	}
	group.Wait()
	s := r.Snapshot()
	if s.TargetCores != cfg.StartCores || s.Frames < 3 {
		t.Fatalf("stop state = %+v", s)
	}
	checkCSV(t, r, cfg, s)
}

func testStopAfterPartialStaircase(t *testing.T, worker string) {
	r, cfg := setupRun(t, worker, 4)
	if cfg.EndCores < 4 {
		t.Skip("requires at least four logical cores")
	}
	cfg.StartCores = 2
	run := start(t, r, cfg)
	stage := await(t, r, func(s Snapshot) bool { return s.Stage == 2 })
	await(t, r, func(s Snapshot) bool { return s.Stage == 2 && s.Frames >= stage.Frames+2 })
	stopAt := time.Now()
	run.Stop()
	end := run.Wait()
	if end.State != Stopped || end.Err != nil || end.TargetCores != 3 || end.EndedAt.Before(stopAt) || end.EndedAt.After(time.Now()) {
		t.Fatalf("invalid partial stop: %+v", end)
	}
	if stats := checkCSV(t, r, cfg, end); stats.frames[1] == 0 || stats.frames[2] < 2 {
		t.Fatalf("missing pre-stop frames: %v", stats.frames)
	}
}

func testUnexpectedWorkerExitKeepsCSV(t *testing.T, worker string) {
	r, cfg := setupRun(t, worker, 1)
	cfg.StageDuration = 5 * time.Second
	run := start(t, r, cfg)
	s := await(t, r, func(s Snapshot) bool { return s.Frames >= 2 })
	killPID(t, s.WorkerPID)
	s = run.Wait()
	if s.State != Failed || s.Err == nil || s.WorkerPID != 0 {
		t.Fatalf("unexpected final result: %+v", s)
	}
	checkCSV(t, r, cfg, s)
}

func testStartupFailureAndCancelBeforeFirstFrame(t *testing.T, worker string) {
	r, cfg := setupRun(t, worker, 1)
	bad := cfg
	bad.WorkerPath = filepath.Join(cfg.OutputDir, "does-not-exist.exe")
	if s := start(t, r, bad).Wait(); s.State != Failed || s.Err == nil || s.CSVPath != "" {
		t.Fatalf("launch failure: %+v", s)
	}
	cfg.SampleFPS = 1
	run := start(t, r, cfg)
	await(t, r, func(s Snapshot) bool { return s.Stage == 1 })
	run.Stop()
	if s := run.Wait(); s.State != Stopped || s.Frames != 0 || s.CSVPath != "" {
		t.Fatalf("empty stop: %+v", s)
	}
	if entries, err := os.ReadDir(cfg.OutputDir); err != nil || len(entries) != 0 {
		t.Fatalf("output directory: %v, %v", entries, err)
	}
}

func testWorkerExitsOnStdinEOF(t *testing.T, worker string) {
	p := launchActive(t, worker)
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(p.cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	started := time.Now()
	if err := p.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	waitProcess(t, h, 20)
	<-p.exited
	if p.waitErr != nil {
		t.Fatal(p.waitErr)
	}
	if elapsed := p.endedAt.Sub(started); elapsed >= 20*time.Millisecond {
		t.Errorf("closing stdin to worker exit took %s; want <20ms", elapsed)
	}
	t.Logf("live worker exited after stdin EOF in %s", p.endedAt.Sub(started))
}

// The helper holds the child's command pipe open until its own process dies,
// exactly as a crashed parent would. It does not use a job object.
func TestWorkerParentHelper(t *testing.T) {
	path := os.Getenv("COREBURNER_TEST_PARENT")
	if path == "" {
		t.Skip("child-parent helper")
	}
	p := launchActive(t, path)
	fmt.Fprintln(os.Stdout, p.cmd.Process.Pid)
	<-p.exited
}

func testWorkerExitsWhenParentKilled(t *testing.T, path string) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestWorkerParentHelper$")
	cmd.Env = append(os.Environ(), "COREBURNER_TEST_PARENT="+path)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	var pid int
	if _, err := fmt.Fscan(bufio.NewReader(out), &pid); err != nil {
		t.Fatal(err)
	}
	child, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(child)
	defer windows.TerminateProcess(child, 1) // cleanup if assertion fails
	if parent, err := parentPID(pid); err != nil || parent != cmd.Process.Pid {
		t.Fatalf("parent PID = %d, %v; want %d", parent, err, cmd.Process.Pid)
	}
	startKill := time.Now()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitProcess(t, child, 500)
	elapsed := time.Since(startKill)
	t.Logf("parent kill to live worker exit %s", elapsed)
	if elapsed >= 500*time.Millisecond {
		t.Errorf("parent kill to live worker exit took %s; want <500ms", elapsed)
	}
}

func launchActive(t *testing.T, path string) *workerProcess {
	t.Helper()
	p, err := launchWorker(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.abort(); p.closePipes() })
	ready := expectEvent(t, p, protocol.Ready)
	if ready.PID != p.cmd.Process.Pid {
		t.Fatalf("ready = %+v", ready)
	}
	threads := min(ready.LogicalCores, 2)
	if err := p.encoder.WriteCommand(protocol.Command{Cmd: protocol.SetStage, Stage: 1, Threads: threads}); err != nil {
		t.Fatal(err)
	}
	if event := expectEvent(t, p, protocol.StageActive); event.ActiveThreads != threads {
		t.Fatalf("stage active = %+v", event)
	}
	return p
}

func expectEvent(t *testing.T, p *workerProcess, event string) protocol.Event {
	t.Helper()
	select {
	case got := <-p.events:
		if got.err != nil || got.event.Event != event {
			t.Fatalf("want %s, got %+v", event, got)
		}
		return got.event
	case <-time.After(5 * time.Second):
		t.Fatalf("waiting for %s timed out", event)
	}
	return protocol.Event{}
}

func waitProcess(t *testing.T, handle windows.Handle, timeout uint32) {
	t.Helper()
	if status, err := windows.WaitForSingleObject(handle, timeout); status != windows.WAIT_OBJECT_0 || err != nil {
		t.Fatalf("process not signaled within %d ms (status %d, %v)", timeout, status, err)
	}
}

func killPID(t *testing.T, pid int) {
	t.Helper()
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := windows.TerminateProcess(h, 123); err != nil {
		t.Fatal(err)
	}
}

func parentPID(pid int) (int, error) {
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(h, &entry); ; err = windows.Process32Next(h, &entry) {
		if err != nil {
			return 0, err
		}
		if int(entry.ProcessID) == pid {
			return int(entry.ParentProcessID), nil
		}
	}
}

type csvStats struct {
	frames           map[int]int
	peak             float64
	maxIntervalError time.Duration
}

func checkCSV(t *testing.T, r *Runner, cfg Config, end Snapshot) csvStats {
	t.Helper()
	cpu := r.CPU()
	want := fmt.Sprintf("%s_%dC_Test%d-%dC_%s.csv", sysinfo.SanitizeModelForFilename(cpu.Model), cpu.LogicalCores, cfg.StartCores, end.TargetCores, end.EndedAt.Local().Format("20060102_150405"))
	if filepath.Base(end.CSVPath) != want {
		t.Fatalf("CSV path %s, want %s", end.CSVPath, want)
	}
	entries, err := os.ReadDir(cfg.OutputDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != want {
		t.Fatalf("directory entries: %v, %v", entries, err)
	}
	f, err := os.Open(end.CSVPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	header := []string{"timestamp", "elapsed_sec", "stage", "target_cores"}
	for i := range cpu.LogicalCores {
		header = append(header, fmt.Sprintf("core_%d", i))
	}
	if len(rows) == 0 || !slices.Equal(rows[0], header) || uint64(len(rows)-1) != end.Frames {
		t.Fatalf("bad CSV header or row count (%d)", len(rows))
	}
	stats := csvStats{frames: make(map[int]int)}
	var last time.Time
	lastStage := 0
	secFormat := regexp.MustCompile(`^\d+\.\d{2}$`)
	utilFormat := regexp.MustCompile(`^\d+\.\d$`)
	for _, row := range rows[1:] {
		stamp, err := time.Parse("2006-01-02T15:04:05.000-07:00", row[0])
		if err != nil || stamp.Before(last) || !secFormat.MatchString(row[1]) {
			t.Fatalf("invalid time in %v: %v", row[:2], err)
		}
		seconds, err := strconv.ParseFloat(row[1], 64)
		if err != nil || max(seconds-stamp.Sub(end.StartedAt).Seconds(), stamp.Sub(end.StartedAt).Seconds()-seconds) > 0.0061 {
			t.Fatalf("elapsed value %q inconsistent with timestamp %s and start %s", row[1], stamp, end.StartedAt)
		}
		stage, stageErr := strconv.Atoi(row[2])
		target, targetErr := strconv.Atoi(row[3])
		if stageErr != nil || targetErr != nil || stage < 1 || stage < lastStage || stage > end.Stage || target != cfg.StartCores+stage-1 {
			t.Fatalf("bad stage metadata: %v", row[:4])
		}
		if lastStage == stage {
			delta := stamp.Sub(last) - time.Second/time.Duration(cfg.SampleFPS)
			if delta < 0 {
				delta = -delta
			}
			stats.maxIntervalError = max(stats.maxIntervalError, delta)
		}
		last, lastStage = stamp, stage
		stats.frames[stage]++
		for _, field := range row[4:] {
			value, err := strconv.ParseFloat(field, 64)
			if err != nil || !utilFormat.MatchString(field) || value < 0 || value > 100 {
				t.Fatalf("invalid utilization %q", field)
			}
			stats.peak = max(stats.peak, value)
		}
	}
	return stats
}

func TestSamplerFailure(t *testing.T) {
	r, cfg := setupRun(t, "unused-worker.exe", 1)
	failure := errors.New("processor counters unavailable")
	r.openSource = func() (source, error) { return nil, failure }
	if s := start(t, r, cfg).Wait(); s.State != Failed || !errors.Is(s.Err, failure) || s.WorkerPID != 0 {
		t.Fatalf("sampler failure: %+v", s)
	}
}
