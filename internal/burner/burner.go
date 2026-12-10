// Package burner manages CPU-bound stages in a dedicated worker process.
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

// Engine owns one stage at a time. It is safe to use concurrently and must
// not be copied. Close it to join the last stage and restore idle GC settings.
type Engine struct {
	maxThreads int
	canceled   atomic.Bool
	mu         sync.Mutex
	current    *workload
}

func New(maxThreads int) *Engine { return &Engine{maxThreads: maxThreads} }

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
		pauseGC()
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

// Close cancels and joins the workload and releases the GC suppression.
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
		resumeGC()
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
	resultSink.Add(x ^ math.Float64bits(y))
	// Never unlock: upon return Go retires this OS thread rather than
	// reusing it for the next stage. The join above waits for computation
	// to end, not for the runtime's subsequent native thread teardown.
}

// Bound the amount of computation between cancellation checks without putting
// clocks, system calls, shared writes, or allocations in the hot path.
func computeBatch(x uint64, y float64) (uint64, float64) {
	for range 256 {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		y = y*0.99999 + float64(x&0xffff)*0x1p-16
	}
	return x, y
}

// The GC settings are process-wide. Keep them suppressed across stage
// replacements and until the last active engine has joined its workload.
var gcState struct {
	sync.Mutex
	users      int
	oldPercent int
	oldLimit   int64
}

func pauseGC() {
	gcState.Lock()
	defer gcState.Unlock()
	if gcState.users == 0 {
		// A configured GOMEMLIMIT would otherwise trigger GC even with GOGC off.
		gcState.oldLimit = debug.SetMemoryLimit(math.MaxInt64)
		gcState.oldPercent = debug.SetGCPercent(-1)
	}
	gcState.users++
}

func resumeGC() {
	gcState.Lock()
	defer gcState.Unlock()
	gcState.users--
	if gcState.users == 0 {
		debug.SetGCPercent(gcState.oldPercent)
		debug.SetMemoryLimit(gcState.oldLimit)
	}
}
