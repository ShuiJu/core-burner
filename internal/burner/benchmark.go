package burner

import (
	"runtime"
	"sync"
	"time"
)

const iterationsPerBatch = 256

// Measurement describes one wall-clock window shared by all benchmark threads.
type Measurement struct {
	StartedAt           time.Time `json:"started_at"`
	EndedAt             time.Time `json:"ended_at"`
	Seconds             float64   `json:"elapsed_seconds"`
	Threads             int       `json:"threads"`
	Iterations          uint64    `json:"iterations"`
	IterationsPerSecond float64   `json:"iterations_per_second"`
}

// Benchmark measures the existing compute kernel. Batches that cross a window
// boundary are omitted; workers use private counters to avoid cache-line contention.
func Benchmark(threads int, warmup, duration time.Duration) Measurement {
	if threads < 1 || warmup < 0 || duration <= 0 {
		return Measurement{}
	}

	runtimeState.Lock()
	acquireGCLeaseLocked()
	runtimeState.Unlock()
	defer func() {
		runtimeState.Lock()
		releaseGCLeaseLocked()
		runtimeState.Unlock()
	}()

	const batchesPerPoll = 32
	var ready, done sync.WaitGroup
	ready.Add(threads)
	done.Add(threads)
	start := make(chan struct{})
	counts := make([]uint64, threads)
	var started, ended time.Time
	for i := range counts {
		go func() {
			defer done.Done()
			runtime.LockOSThread()
			ready.Done()
			<-start
			x, y := uint64(i)+1, 0.5
			var batches uint64
			for now := time.Now(); now.Before(ended); {
				for range batchesPerPoll {
					x, y = computeBatch(x, y)
				}
				next := time.Now()
				if !now.Before(started) && !next.After(ended) {
					batches += batchesPerPoll
				}
				now = next
			}
			counts[i] = batches
			publishResult(x, y)
		}()
	}
	ready.Wait()
	started = time.Now().Add(warmup)
	ended = started.Add(duration)
	close(start)
	done.Wait()
	var iterations uint64
	for _, n := range counts {
		iterations += n * iterationsPerBatch
	}
	return Measurement{started.UTC(), ended.UTC(), duration.Seconds(), threads, iterations, float64(iterations) / duration.Seconds()}
}
