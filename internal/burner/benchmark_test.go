package burner

import (
	"math"
	"runtime/debug"
	"sync"
	"testing"
	"time"
)

func TestBenchmarkMeasurements(t *testing.T) {
	for _, tc := range []struct {
		name    string
		threads int
		warmup  time.Duration
	}{
		{name: "single without warmup", threads: 1},
		{name: "multiple with warmup", threads: 2, warmup: 2 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const duration = 8 * time.Millisecond
			got := Benchmark(tc.threads, tc.warmup, duration)
			if got.Threads != tc.threads {
				t.Fatalf("Threads = %d, want %d", got.Threads, tc.threads)
			}
			if got.Iterations == 0 {
				t.Fatal("Iterations = 0")
			}
			if got.EndedAt.Sub(got.StartedAt) != duration {
				t.Fatalf("measurement window = %s, want %s", got.EndedAt.Sub(got.StartedAt), duration)
			}
			if math.IsNaN(got.IterationsPerSecond) || math.IsInf(got.IterationsPerSecond, 0) {
				t.Fatalf("IterationsPerSecond = %v", got.IterationsPerSecond)
			}
			wantRate := float64(got.Iterations) / got.Seconds
			if got.IterationsPerSecond != wantRate {
				t.Fatalf("IterationsPerSecond = %v, want %v", got.IterationsPerSecond, wantRate)
			}
		})
	}
}

func TestBenchmarkRejectsInvalidArguments(t *testing.T) {
	for _, tc := range []struct {
		name     string
		threads  int
		warmup   time.Duration
		duration time.Duration
	}{
		{name: "zero threads", threads: 0, duration: time.Millisecond},
		{name: "negative threads", threads: -1, duration: time.Millisecond},
		{name: "negative warmup", threads: 1, warmup: -time.Millisecond, duration: time.Millisecond},
		{name: "zero duration", threads: 1},
		{name: "negative duration", threads: 1, duration: -time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Benchmark(tc.threads, tc.warmup, tc.duration)
			if got != (Measurement{}) {
				t.Fatalf("Benchmark returned non-zero measurement: %+v", got)
			}
			if math.IsNaN(got.Seconds) || math.IsInf(got.Seconds, 0) || math.IsNaN(got.IterationsPerSecond) || math.IsInf(got.IterationsPerSecond, 0) {
				t.Fatalf("invalid numeric result: %+v", got)
			}
		})
	}
}

func TestBenchmarkConcurrentCalls(t *testing.T) {
	const calls = 2
	results := make(chan Measurement, calls)
	var group sync.WaitGroup
	group.Add(calls)
	for range calls {
		go func() {
			defer group.Done()
			results <- Benchmark(1, 0, 5*time.Millisecond)
		}()
	}
	group.Wait()
	close(results)
	for got := range results {
		if got.Iterations == 0 || got.EndedAt.Sub(got.StartedAt) != 5*time.Millisecond {
			t.Fatalf("invalid concurrent measurement: %+v", got)
		}
	}
}

func TestBenchmarkRestoresGC(t *testing.T) {
	oldGC := debug.SetGCPercent(73)
	t.Cleanup(func() { debug.SetGCPercent(oldGC) })

	var group sync.WaitGroup
	for range 2 {
		group.Go(func() { Benchmark(1, 0, 5*time.Millisecond) })
	}
	group.Wait()
	gc, _ := gcSettings()
	if gc != 73 {
		t.Fatalf("GC percentage after benchmark = %d, want 73", gc)
	}
}
