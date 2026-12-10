package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func setupInProcess(t *testing.T, stages int) (*Runner, Config) {
	t.Helper()
	r, cfg := setupRun(t, "", stages)
	cfg.Mode = ModeInProcess
	// A local run must succeed even if no Worker executable can be opened.
	cfg.WorkerPath = filepath.Join(cfg.OutputDir, "missing", "CoreBurnerWorker.exe")
	return r, cfg
}

func TestInProcessCompletesNativeStaircase(t *testing.T) {
	before := runtime.GOMAXPROCS(0)
	r, cfg := setupInProcess(t, 3)
	frames := make(chan Frame, 1)
	cfg.OnFrame = func(f Frame) {
		select {
		case frames <- f:
		default:
		}
	}
	run := start(t, r, cfg)
	total := r.CPU().LogicalCores
	for stage := 1; stage <= cfg.EndCores; stage++ {
		s := await(t, r, func(s Snapshot) bool { return s.Stage == stage })
		if s.Mode != ModeInProcess || s.State != Running || s.WorkerPID != os.Getpid() || s.TargetCores != stage {
			t.Fatalf("local stage %d: %+v", stage, s)
		}
		if procs := runtime.GOMAXPROCS(0); procs < max(before, total+2) {
			t.Fatalf("local stage %d has GOMAXPROCS=%d, want at least %d", stage, procs, max(before, total+2))
		}
		assertNoWorkerChild(t)
	}
	end := run.Wait()
	if end.State != Completed || end.Err != nil || end.Mode != ModeInProcess || end.WorkerPID != 0 || end.Stage != cfg.EndCores {
		t.Fatalf("completed local run: %+v", end)
	}
	if got := runtime.GOMAXPROCS(0); got != before {
		t.Fatalf("GOMAXPROCS after completion = %d, want %d", got, before)
	}
	select {
	case f := <-frames:
		if f.Stage < 1 || f.TargetCores != f.Stage || len(f.Utilization) != total {
			t.Fatalf("invalid local callback frame: %+v", f)
		}
	default:
		t.Fatal("local run did not deliver a live frame")
	}
	stats := checkCSV(t, r, cfg, end)
	if stats.peak < 50 {
		t.Fatalf("no native per-core load observed (peak %.1f%%)", stats.peak)
	}
	for stage := 1; stage <= cfg.EndCores; stage++ {
		if n := stats.frames[stage]; n < 8 || n > 10 {
			t.Errorf("local stage %d has %d frames, want ~10", stage, n)
		}
	}
	t.Logf("local native peak %.1f%%, 10 FPS maximum within-stage interval error %s", stats.peak, stats.maxIntervalError)
	if total == 24 && stats.maxIntervalError >= 5*time.Millisecond {
		t.Errorf("10 FPS interval error = %s, want <5 ms", stats.maxIntervalError)
	}
}

func TestInProcessStopSavesPartialStaircase(t *testing.T) {
	before := runtime.GOMAXPROCS(0)
	r, cfg := setupInProcess(t, 4)
	if cfg.EndCores < 4 {
		t.Skip("requires at least four logical cores")
	}
	cfg.StartCores = 2
	run := start(t, r, cfg)
	s := await(t, r, func(s Snapshot) bool { return s.Stage == 2 })
	await(t, r, func(next Snapshot) bool { return next.Stage == 2 && next.Frames >= s.Frames+2 })
	run.Stop()
	end := run.Wait()
	if end.State != Stopped || end.Err != nil || end.Mode != ModeInProcess || end.Stage != 2 || end.TargetCores != 3 || end.WorkerPID != 0 {
		t.Fatalf("partial local staircase stopped incorrectly: %+v", end)
	}
	if stats := checkCSV(t, r, cfg, end); stats.frames[1] == 0 || stats.frames[2] < 2 {
		t.Fatalf("partial local CSV lost stage data: %v", stats.frames)
	}
	if got := runtime.GOMAXPROCS(0); got != before {
		t.Errorf("GOMAXPROCS after stop = %d, want %d", got, before)
	}
}

func TestInProcessFullLoadConcurrentSnapshotAndStop(t *testing.T) {
	before := runtime.GOMAXPROCS(0)
	r, cfg := setupInProcess(t, 1)
	total := r.CPU().LogicalCores
	cfg.StartCores, cfg.EndCores = total, total
	cfg.StageDuration = 8 * time.Second
	block, entered := make(chan struct{}), make(chan struct{})
	var once sync.Once
	cfg.OnFrame = func(f Frame) {
		once.Do(func() { close(entered) })
		<-block
		f.Utilization[0] = -999 // callback never owns the recorder's slice
	}
	defer close(block)
	run := start(t, r, cfg)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("full local load starved live frame delivery")
	}
	await(t, r, func(s Snapshot) bool { return s.Frames >= 3 })
	assertNoWorkerChild(t)
	if _, err := r.Start(context.Background(), cfg); err == nil {
		t.Fatal("started a second run during local load")
	}

	var clients sync.WaitGroup
	for range 48 {
		clients.Go(func() {
			for range 200 {
				s := r.Snapshot()
				active := (s.State == Running || s.State == Stopping) && s.WorkerPID == os.Getpid()
				stopped := s.State == Stopped && s.WorkerPID == 0
				if s.Mode != ModeInProcess || s.TargetCores != total || (!active && !stopped) {
					t.Errorf("inconsistent local snapshot: %+v", s)
					break
				}
			}
			run.Stop()
			if s := run.Wait(); s.State != Stopped || s.Err != nil {
				t.Errorf("concurrent local stop: %+v", s)
			}
		})
	}
	clients.Wait()
	end := r.Snapshot()
	if end.Frames < 3 || end.WorkerPID != 0 || runtime.GOMAXPROCS(0) != before {
		t.Fatalf("local full-load stop did not preserve frames and restore runtime: %+v (GOMAXPROCS=%d, want %d)", end, runtime.GOMAXPROCS(0), before)
	}
	checkCSV(t, r, cfg, end)
	assertNoWorkerChild(t)
}

func TestInProcessSamplerResetFailureRestoresProcs(t *testing.T) {
	before := runtime.GOMAXPROCS(0)
	r, cfg := setupInProcess(t, 1)
	open := r.openSource
	failure := errors.New("cannot establish stage baseline")
	r.openSource = func() (source, error) {
		s, err := open()
		if err != nil {
			return nil, err
		}
		return resetFailureSource{source: s, err: failure}, nil
	}
	s := start(t, r, cfg).Wait()
	if s.State != Failed || !errors.Is(s.Err, failure) || s.WorkerPID != 0 || s.CSVPath != "" {
		t.Fatalf("local sampler failure did not shut down: %+v", s)
	}
	if got := runtime.GOMAXPROCS(0); got != before {
		t.Errorf("GOMAXPROCS after local sampler failure = %d, want %d", got, before)
	}
	if entries, err := os.ReadDir(cfg.OutputDir); err != nil || len(entries) != 0 {
		t.Errorf("sampler failure left output files: %v, %v", entries, err)
	}
}

type resetFailureSource struct {
	source
	err error
}

func (s resetFailureSource) Reset() error { return s.err }

func assertNoWorkerChild(t *testing.T) {
	t.Helper()
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(h, &entry); err == nil; err = windows.Process32Next(h, &entry) {
		if int(entry.ParentProcessID) == os.Getpid() && strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), "CoreBurnerWorker.exe") {
			t.Fatalf("in-process run unexpectedly started worker PID %d", entry.ProcessID)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		t.Fatal(err)
	}
}
