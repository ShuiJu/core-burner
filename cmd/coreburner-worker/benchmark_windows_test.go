package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"core-burner/internal/burner"
)

const benchmarkTestDuration = 20 * time.Millisecond

func TestRunBenchmarkValidJSON(t *testing.T) {
	var output bytes.Buffer
	err := runBenchmark([]string{
		"-threads=1",
		"-warmup=1ms",
		"-duration=" + benchmarkTestDuration.String(),
	}, &output, 1)
	if err != nil {
		t.Fatalf("runBenchmark() error = %v", err)
	}

	got := decodeBenchmarkMeasurement(t, output.Bytes(), benchmarkTestDuration, 1)
	if got.StartedAt.IsZero() || got.EndedAt.IsZero() {
		t.Fatalf("benchmark timestamps are not populated: %#v", got)
	}
}

func TestRunBenchmarkRejectsInvalidArguments(t *testing.T) {
	const want = "require 1..2 threads, nonnegative warmup, positive duration, and no positional arguments"
	cases := []struct {
		name string
		args []string
	}{
		{name: "zero threads", args: []string{"-threads=0"}},
		{name: "too many threads", args: []string{"-threads=3"}},
		{name: "negative warmup", args: []string{"-warmup=-1ms"}},
		{name: "zero duration", args: []string{"-duration=0s"}},
		{name: "negative duration", args: []string{"-duration=-1ms"}},
		{name: "positional argument", args: []string{"unexpected"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			err := runBenchmark(tc.args, &output, 2)
			if err == nil {
				t.Fatal("runBenchmark() error = nil, want an error")
			}
			if err.Error() != want {
				t.Errorf("runBenchmark() error = %q, want %q", err, want)
			}
			if output.Len() != 0 {
				t.Errorf("runBenchmark() wrote %d bytes on error", output.Len())
			}
		})
	}
}

func TestBenchmarkMainHelp(t *testing.T) {
	for _, arg := range []string{"-h", "-help"} {
		t.Run(strings.TrimPrefix(arg, "-"), func(t *testing.T) {
			oldArgs := os.Args
			os.Args = []string{"CoreBurnerWorker.exe", "benchmark", arg}
			t.Cleanup(func() { os.Args = oldArgs })

			if got := benchmarkMain(1, nil); got != 0 {
				t.Errorf("benchmarkMain() = %d, want 0 for %s", got, arg)
			}
		})
	}
}

func TestWorkerBenchmarkExecutable(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the worker executable can only run on Windows")
	}

	executable := filepath.Join(t.TempDir(), "CoreBurnerWorker.exe")
	build := exec.Command("go", "build", "-trimpath", "-o", executable, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows", "GOARCH=amd64")
	buildOutput, err := build.CombinedOutput()
	if err != nil {
		t.Fatalf("go build worker: %v\n%s", err, buildOutput)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	run := exec.CommandContext(ctx, executable,
		"benchmark",
		"-threads=1",
		"-warmup=1ms",
		"-duration="+benchmarkTestDuration.String(),
	)
	run.Stdout = &stdout
	run.Stderr = &stderr
	err = run.Run()
	if err != nil {
		if ctx.Err() != nil {
			t.Fatalf("worker benchmark timed out: %v", ctx.Err())
		}
		var startErr *exec.Error
		var pathErr *os.PathError
		if errors.As(err, &startErr) || errors.As(err, &pathErr) {
			t.Skipf("cross-built worker executable could not run: %v", err)
		}
		t.Fatalf("worker benchmark: %v\n%s", err, stderr.Bytes())
	}

	decodeBenchmarkMeasurement(t, stdout.Bytes(), benchmarkTestDuration, 1)
}

func decodeBenchmarkMeasurement(t *testing.T, output []byte, wantDuration time.Duration, wantThreads int) burner.Measurement {
	t.Helper()
	if bytes.Count(output, []byte{'\n'}) != 1 || !bytes.HasSuffix(output, []byte{'\n'}) {
		t.Fatalf("benchmark output must contain exactly one JSON line, got %q", output)
	}
	line := bytes.TrimSuffix(output, []byte{'\n'})

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		t.Fatalf("benchmark output is not valid JSON: %v", err)
	}
	for _, key := range []string{
		"started_at",
		"ended_at",
		"elapsed_seconds",
		"threads",
		"iterations",
		"iterations_per_second",
	} {
		if _, ok := fields[key]; !ok {
			t.Errorf("benchmark JSON is missing %q", key)
		}
	}

	var got burner.Measurement
	if err := json.Unmarshal(line, &got); err != nil {
		t.Fatalf("decode benchmark measurement: %v", err)
	}
	if got.Threads != wantThreads {
		t.Errorf("Threads = %d, want %d", got.Threads, wantThreads)
	}
	if got.Seconds != wantDuration.Seconds() {
		t.Errorf("Seconds = %v, want %v", got.Seconds, wantDuration.Seconds())
	}
	if got.EndedAt.Sub(got.StartedAt) != wantDuration {
		t.Errorf("timestamp duration = %s, want %s", got.EndedAt.Sub(got.StartedAt), wantDuration)
	}
	if got.Iterations == 0 {
		t.Error("Iterations = 0, want a positive value")
	}
	if got.IterationsPerSecond <= 0 || math.IsNaN(got.IterationsPerSecond) || math.IsInf(got.IterationsPerSecond, 0) {
		t.Errorf("IterationsPerSecond = %v, want a finite positive value", got.IterationsPerSecond)
	}
	if want := float64(got.Iterations) / wantDuration.Seconds(); got.IterationsPerSecond != want {
		t.Errorf("IterationsPerSecond = %v, want %v", got.IterationsPerSecond, want)
	}
	return got
}
