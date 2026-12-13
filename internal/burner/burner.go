// Package burner manages CPU-bound stages on dedicated OS threads.
package burner

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

var ErrClosed = errors.New("burner closed")

// Options controls the process-wide settings leased while an Engine is active.
type Options struct {
	// DisableGC suppresses GC, including collections triggered by GOMEMLIMIT.
	DisableGC bool
	// ExtraProcs, when positive, sets a GOMAXPROCS floor of maxThreads plus
	// ExtraProcs. Concurrent engines share the highest requested floor.
	// The last lease restores the previous numeric value, not automatic sizing.
	ExtraProcs int
}

// Engine owns one stage at a time. It is safe to use concurrently and must
// not be copied. Close it to join the last stage and release its runtime settings.
type Engine struct {
	maxThreads int
	opts       Options
	canceled   atomic.Bool
	mu         sync.Mutex
	current    *workload
}

// New creates a worker engine that suppresses GC without changing GOMAXPROCS.
func New(maxThreads int) *Engine {
	return NewWithOptions(maxThreads, Options{DisableGC: true})
}

// NewWithOptions creates an engine without changing any runtime settings until
// its first stage starts.
func NewWithOptions(maxThreads int, opts Options) *Engine {
	return &Engine{maxThreads: maxThreads, opts: opts}
}

// SetThreads replaces the workload even when threads equals the previous
// target. It returns after every new burner goroutine has locked its thread.
func (e *Engine) SetThreads(threads int) (int, error) {
	if threads < 1 || threads > e.maxThreads {
		return 0, fmt.Errorf("threads %d outside 1..%d", threads, e.maxThreads)
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.canceled.Load() {
		return 0, ErrClosed
	}

	if e.current != nil {
		e.current.stopAndWait()
	} else {
		// GOMAXPROCS takes an int, but the runtime stores it as an int32.
		if e.opts.ExtraProcs > 0 && e.opts.ExtraProcs > math.MaxInt32-e.maxThreads {
			return 0, fmt.Errorf("GOMAXPROCS floor for %d threads and %d extra procs exceeds %d", e.maxThreads, e.opts.ExtraProcs, math.MaxInt32)
		}
		e.acquireRuntimeSettings()
	}

	stage := new(workload)
	e.current = stage
	for i := 0; i < threads && !e.canceled.Load(); i++ {
		stage.started.Add(1)
		stage.done.Add(1)
		go stage.run(&e.canceled, uint64(i)+1)
	}
	stage.started.Wait()
	if e.canceled.Load() {
		e.clear()
		return 0, ErrClosed
	}
	return threads, nil
}

// Cancel permanently requests shutdown. It never waits for a stage switch,
// so a pipe reader can stop the hot loops even while control is blocked.
func (e *Engine) Cancel() { e.canceled.Store(true) }

// Close cancels and joins the workload and releases its runtime settings.
func (e *Engine) Close() {
	e.Cancel()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clear()
}

func (e *Engine) clear() {
	if e.current != nil {
		e.current.stopAndWait()
		e.current = nil
		e.releaseRuntimeSettings()
	}
}

type workload struct {
	stopping atomic.Bool
	started  sync.WaitGroup
	done     sync.WaitGroup
}

func (s *workload) stopAndWait() {
	s.stopping.Store(true)
	s.done.Wait()
}

// Publish the result to keep both accumulators live, once per goroutine.
var resultSink atomic.Uint64

func (s *workload) run(canceled *atomic.Bool, x uint64) {
	defer s.done.Done()
	if canceled.Load() {
		s.started.Done()
		return
	}
	runtime.LockOSThread()
	s.started.Done()

	y := 0.5
	for !canceled.Load() && !s.stopping.Load() {
		x, y = computeBatch(x, y)
	}
	publishResult(x, y)
	// Never unlock: upon return Go retires this OS thread rather than
	// reusing it for the next stage. The join above waits for computation
	// to end, not for the runtime's subsequent native thread teardown.
}

func publishResult(x uint64, y float64) {
	resultSink.Add(x ^ math.Float64bits(y))
}

// Bound the amount of computation between cancellation checks without putting
// clocks, system calls, shared writes, or allocations in the hot path.
func computeBatch(x uint64, y float64) (uint64, float64) {
	for range iterationsPerBatch {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		y = y*0.99999 + float64(x&0xffff)*0x1p-16
	}
	return x, y
}

// Runtime settings are process-wide. Engines lease them independently of one
// another and keep their leases across stage replacements.
var runtimeState struct {
	sync.Mutex
	gcUsers    int
	oldPercent int
	oldLimit   int64
	oldProcs   int
	procFloors map[*Engine]int
}

func (e *Engine) acquireRuntimeSettings() {
	if !e.opts.DisableGC && e.opts.ExtraProcs <= 0 {
		return
	}
	runtimeState.Lock()
	defer runtimeState.Unlock()
	if e.opts.DisableGC {
		acquireGCLeaseLocked()
	}
	if e.opts.ExtraProcs > 0 {
		first := len(runtimeState.procFloors) == 0
		if first {
			runtimeState.oldProcs = runtime.GOMAXPROCS(0)
		}
		if runtimeState.procFloors == nil {
			runtimeState.procFloors = make(map[*Engine]int)
		}
		runtimeState.procFloors[e] = e.maxThreads + e.opts.ExtraProcs
		applyProcFloors(first)
	}
}

func (e *Engine) releaseRuntimeSettings() {
	if !e.opts.DisableGC && e.opts.ExtraProcs <= 0 {
		return
	}
	runtimeState.Lock()
	defer runtimeState.Unlock()
	if e.opts.ExtraProcs > 0 {
		delete(runtimeState.procFloors, e)
		applyProcFloors(false)
	}
	if e.opts.DisableGC {
		releaseGCLeaseLocked()
	}
}

func acquireGCLeaseLocked() {
	if runtimeState.gcUsers == 0 {
		// A configured GOMEMLIMIT would otherwise trigger GC even with GOGC off.
		runtimeState.oldLimit = debug.SetMemoryLimit(math.MaxInt64)
		runtimeState.oldPercent = debug.SetGCPercent(-1)
	}
	runtimeState.gcUsers++
}

func releaseGCLeaseLocked() {
	runtimeState.gcUsers--
	if runtimeState.gcUsers == 0 {
		debug.SetGCPercent(runtimeState.oldPercent)
		debug.SetMemoryLimit(runtimeState.oldLimit)
	}
}

// applyProcFloors is called with runtimeState locked. Pin even an unchanged
// value on first acquisition so runtime auto-sizing cannot drop below the
// floor. Go does not expose whether the saved value was automatic or explicit;
// restoring the exact value leaves automatic sizing disabled.
func applyProcFloors(pin bool) {
	target := runtimeState.oldProcs
	for _, floor := range runtimeState.procFloors {
		target = max(target, floor)
	}
	if pin || target != runtime.GOMAXPROCS(0) {
		runtime.GOMAXPROCS(target)
	}
}
