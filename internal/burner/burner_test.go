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

// These tests deliberately do not run in parallel with each other: the
// runtime's GC settings apply to the entire process.
func TestStagesAndGC(t *testing.T) {
	const idleGC = 87
	const idleLimit = 128 << 20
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
}

func TestConcurrentSwitchAndClose(t *testing.T) {
	beforeGC, beforeLimit := gcSettings()
	oldProcs := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(oldProcs) })
	e := New(2)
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
