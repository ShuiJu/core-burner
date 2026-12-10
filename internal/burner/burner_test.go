package burner

import (
	"errors"
	"math"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"testing"
	"time"
)

func gcSettings() (int64, int64) {
	samples := []metrics.Sample{{Name: "/gc/gogc:percent"}, {Name: "/gc/gomemlimit:bytes"}}
	metrics.Read(samples)
	return int64(samples[0].Value.Uint64()), int64(samples[1].Value.Uint64())
}

func assertProcs(t *testing.T, want int) {
	t.Helper()
	if got := runtime.GOMAXPROCS(0); got != want {
		t.Fatalf("GOMAXPROCS = %d, want %d", got, want)
	}
}

// These tests deliberately do not run in parallel with each other: the
// runtime's GC and scheduler settings apply to the entire process.
func TestStagesAndGC(t *testing.T) {
	const idleGC = 87
	const idleLimit = 128 << 20
	oldProcs := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(oldProcs) })
	oldGC, oldLimit := debug.SetGCPercent(idleGC), debug.SetMemoryLimit(idleLimit)
	t.Cleanup(func() {
		debug.SetGCPercent(oldGC)
		debug.SetMemoryLimit(oldLimit)
	})

	e := New(2)
	t.Cleanup(e.Close)
	assertGC := func(percent, limit int64) {
		t.Helper()
		if gotPercent, gotLimit := gcSettings(); gotPercent != percent || gotLimit != limit {
			t.Fatalf("GC settings = (%d, %d), want (%d, %d)", gotPercent, gotLimit, percent, limit)
		}
	}
	assertGC(idleGC, idleLimit)

	var previous *workload
	for _, want := range []int{1, 2, 2, 1} {
		active, err := e.SetThreads(want)
		if err != nil || active != want {
			t.Fatalf("SetThreads(%d) = (%d, %v)", want, active, err)
		}
		if current := e.current; current == previous || current.stopping.Load() {
			t.Fatal("stage switch did not install a fresh workload")
		}
		if previous != nil && !previous.stopping.Load() {
			t.Fatal("stage switch left previous workload running")
		}
		previous = e.current
		assertGC(-1, math.MaxInt64)
		assertProcs(t, 1)
	}
	for _, invalid := range []int{0, 3} {
		if _, err := e.SetThreads(invalid); err == nil {
			t.Fatalf("accepted invalid thread count %d", invalid)
		}
		if e.current != previous || previous.stopping.Load() {
			t.Fatal("invalid command disturbed the running stage")
		}
	}

	// Closing one engine must not restore GC while a different one is active.
	other := New(1)
	t.Cleanup(other.Close)
	if _, err := other.SetThreads(1); err != nil {
		t.Fatal(err)
	}
	e.Close()
	assertGC(-1, math.MaxInt64)
	other.Close()
	assertGC(idleGC, idleLimit)
	assertProcs(t, 1)
}

func TestHeadroomKeepsGCAndPreservesLargerOriginal(t *testing.T) {
	const idleGC = 87
	const idleLimit = 128 << 20
	oldGC, oldLimit := debug.SetGCPercent(idleGC), debug.SetMemoryLimit(idleLimit)
	t.Cleanup(func() {
		debug.SetGCPercent(oldGC)
		debug.SetMemoryLimit(oldLimit)
	})
	for _, tc := range []struct {
		name     string
		original int
		extra    int
		active   int
	}{
		{"zero options", 1, 0, 1},
		{"negative extra procs", 1, -2, 1},
		{"raise to floor", 1, 2, 5},
		{"keep larger original", 7, 2, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldProcs := runtime.GOMAXPROCS(tc.original)
			t.Cleanup(func() { runtime.GOMAXPROCS(oldProcs) })
			e := NewWithOptions(3, Options{ExtraProcs: tc.extra})
			t.Cleanup(e.Close)
			assertProcs(t, tc.original)
			if _, err := e.SetThreads(4); err == nil {
				t.Fatal("accepted invalid thread count")
			}
			assertProcs(t, tc.original)
			assertGC := func() {
				t.Helper()
				if gc, limit := gcSettings(); gc != idleGC || limit != idleLimit {
					t.Fatalf("GC settings = (%d, %d), want (%d, %d)", gc, limit, idleGC, idleLimit)
				}
			}
			assertGC()
			for _, want := range []int{1, 3, 1} {
				if active, err := e.SetThreads(want); err != nil || active != want {
					t.Fatalf("SetThreads(%d) = (%d, %v)", want, active, err)
				}
				assertProcs(t, tc.active)
				assertGC()
			}
			e.Close()
			assertProcs(t, tc.original)
			assertGC()
		})
	}
}

func TestOverlappingRuntimeLeases(t *testing.T) {
	for _, tc := range []struct {
		name           string
		closeHighFirst bool
	}{
		{"release higher floor", true},
		{"retain higher floor", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const idleGC = 87
			oldGC := debug.SetGCPercent(idleGC)
			t.Cleanup(func() { debug.SetGCPercent(oldGC) })
			oldProcs := runtime.GOMAXPROCS(1)
			t.Cleanup(func() { runtime.GOMAXPROCS(oldProcs) })

			low := NewWithOptions(2, Options{DisableGC: true, ExtraProcs: 1})
			t.Cleanup(low.Close)
			high := NewWithOptions(2, Options{ExtraProcs: 3})
			t.Cleanup(high.Close)
			if _, err := low.SetThreads(1); err != nil {
				t.Fatal(err)
			}
			assertProcs(t, 3)
			if _, err := high.SetThreads(1); err != nil {
				t.Fatal(err)
			}
			assertProcs(t, 5)
			if _, err := low.SetThreads(2); err != nil {
				t.Fatal(err)
			}
			assertProcs(t, 5)
			if tc.closeHighFirst {
				high.Close()
				high.Close()
				assertProcs(t, 3)
				if gc, _ := gcSettings(); gc != -1 {
					t.Fatalf("GC setting with suppressing engine still active = %d, want -1", gc)
				}
				low.Close()
			} else {
				low.Close()
				low.Close()
				assertProcs(t, 5)
				if gc, _ := gcSettings(); gc != idleGC {
					t.Fatalf("GC setting with nonsuppressing engine still active = %d, want %d", gc, idleGC)
				}
				high.Close()
			}
			assertProcs(t, 1)
			if gc, _ := gcSettings(); gc != idleGC {
				t.Fatalf("GC setting after closing both engines = %d, want %d", gc, idleGC)
			}
		})
	}
}

func TestCanceledEngineDoesNotAcquireRuntimeLeases(t *testing.T) {
	beforeGC, beforeLimit := gcSettings()
	oldProcs := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(oldProcs) })
	e := NewWithOptions(4, Options{DisableGC: true, ExtraProcs: 1})
	t.Cleanup(e.Close)
	e.Cancel()
	if active, err := e.SetThreads(4); active != 0 || !errors.Is(err, ErrClosed) {
		t.Fatalf("SetThreads on canceled engine = (%d, %v)", active, err)
	}
	assertProcs(t, 1)
	if gc, limit := gcSettings(); gc != beforeGC || limit != beforeLimit {
		t.Fatalf("GC settings after canceled start = (%d, %d), want (%d, %d)", gc, limit, beforeGC, beforeLimit)
	}
}

func TestConcurrentSwitchAndClose(t *testing.T) {
	beforeGC, beforeLimit := gcSettings()
	oldProcs := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(oldProcs) })
	e := NewWithOptions(2, Options{DisableGC: true, ExtraProcs: 1})
	t.Cleanup(e.Close)

	var tasks sync.WaitGroup
	for i := range 4 {
		tasks.Go(func() {
			for range 8 {
				want := 1 + i%2
				if active, err := e.SetThreads(want); err != nil || active != want {
					t.Errorf("SetThreads(%d) = (%d, %v)", want, active, err)
					return
				}
			}
		})
	}
	tasks.Wait()
	assertProcs(t, 3)

	start := make(chan struct{})
	for range 4 {
		tasks.Go(func() {
			<-start
			active, err := e.SetThreads(2)
			if !errors.Is(err, ErrClosed) && (err != nil || active != 2) {
				t.Errorf("SetThreads during close = (%d, %v)", active, err)
			}
		})
		tasks.Go(func() {
			<-start
			e.Close()
		})
	}
	close(start)
	tasks.Wait()
	if active, err := e.SetThreads(1); active != 0 || !errors.Is(err, ErrClosed) {
		t.Fatalf("SetThreads on closed engine = (%d, %v)", active, err)
	}
	assertProcs(t, 2)
	if gc, limit := gcSettings(); gc != beforeGC || limit != beforeLimit {
		t.Fatalf("GC settings after concurrent close = (%d, %d), want (%d, %d)", gc, limit, beforeGC, beforeLimit)
	}
}

func TestCancelStopsComputeWithoutEngineLock(t *testing.T) {
	e := New(2)
	t.Cleanup(e.Close)
	if _, err := e.SetThreads(2); err != nil {
		t.Fatal(err)
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	stage := e.current
	done := make(chan struct{})
	go func() {
		e.Cancel()
		stage.done.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not join the burners while control was busy")
	}
}

func TestComputeBatchAllocs(t *testing.T) {
	x, y := uint64(17), 0.5
	allocs := testing.AllocsPerRun(1_000, func() { x, y = computeBatch(x, y) })
	if allocs != 0 {
		t.Fatalf("computeBatch allocated %g objects per batch", allocs)
	}
	if x == 17 || y == 0.5 || math.IsNaN(y) || math.IsInf(y, 0) {
		t.Fatalf("computeBatch did not produce useful mixed state: %d, %g", x, y)
	}
}
