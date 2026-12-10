package recorder

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newRecorder(t *testing.T, dir string, total, start int) *Recorder {
	t.Helper()
	r, err := New(dir, "Example CPU", total, start)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !r.finished {
			_, _ = r.Finish(start, time.Now())
		}
	})
	return r
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestFinishStoppedCSV(t *testing.T) {
	dir := t.TempDir()
	r := newRecorder(t, dir, 3, 2)
	ts := time.Date(2026, 12, 10, 15, 30, 0, 100987654, time.Local)
	_, offset := ts.Zone()
	sign := "+"
	if offset < 0 {
		sign = "-"
		offset = -offset
	}
	zone := sign + time.Date(2000, 1, 1, offset/3600, offset/60%60, 0, 0, time.UTC).Format("15:04")
	if err := r.Write(ts.UTC(), 100*time.Millisecond, 1, 2, []float64{0, 98.76, 100}); err != nil {
		t.Fatal(err)
	}
	if err := r.Write(ts.Add(time.Second), 1100*time.Millisecond, 1, 2, []float64{1.25, 99, 50.01}); err != nil {
		t.Fatal(err)
	}
	path, err := r.Finish(2, ts.Add(15*time.Second).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "Example_CPU_3C_Test2-2C_20261210_153015.csv"); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	const header = "timestamp,elapsed_sec,stage,target_cores,core_0,core_1,core_2\r\n"
	want := header + "2026-12-10T15:30:00.100" + zone + ",0.10,1,2,0.0,98.8,100.0\r\n" +
		"2026-12-10T15:30:01.100" + zone + ",1.10,1,2,1.2,99.0,50.0\r\n"
	if got := readFile(t, path); got != want {
		t.Fatalf("CSV = %q, want %q", got, want)
	}
	if _, err := os.Stat(r.file.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary file still present or stat failed: %v", err)
	}
	if _, err := r.Finish(2, ts); err == nil {
		t.Fatal("second Finish succeeded")
	}
	if err := r.Write(ts, 0, 1, 2, []float64{1, 2, 3}); err == nil {
		t.Fatal("Write after Finish succeeded")
	}
}

func TestFinishWithoutFrames(t *testing.T) {
	dir := t.TempDir()
	r := newRecorder(t, dir, 1, 1)
	if path, err := r.Finish(0, time.Now()); path != "" || err != nil {
		t.Fatalf("Finish = (%q, %v), want empty path and no error", path, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("want empty recording directory; got %v, %v", entries, err)
	}
}

func TestInvalidRowsAndFlushWithoutMoreFrames(t *testing.T) {
	r := newRecorder(t, t.TempDir(), 2, 1)
	ts := time.Now()
	for _, row := range [][]float64{{10}, {10, 20, 30}, {10, math.NaN()}, {10, math.Inf(1)}, {10, -1}, {10, 101}} {
		if err := r.Write(ts, 0, 1, 1, row); err == nil {
			t.Fatalf("accepted invalid row %v", row)
		}
	}
	for _, metadata := range []struct {
		elapsed       time.Duration
		stage, target int
	}{{-time.Second, 1, 1}, {0, 0, 1}, {0, 1, 0}, {0, 1, 3}} {
		if err := r.Write(ts, metadata.elapsed, metadata.stage, metadata.target, []float64{10, 20}); err == nil {
			t.Fatalf("accepted invalid metadata %+v", metadata)
		}
	}
	if err := r.Write(ts, 0, 1, 1, []float64{12.34, 56.78}); err != nil {
		t.Fatal(err)
	}
	const prefix = "timestamp,elapsed_sec,stage,target_cores,core_0,core_1\r\n"
	want := prefix + ts.Local().Format(timestampLayout) + ",0.00,1,1,12.3,56.8\r\n"
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatalf("temporary CSV did not flush without another frame: got %q, want %q", readFile(t, r.file.Name()), want)
		case <-poll.C:
			if readFile(t, r.file.Name()) == want {
				return
			}
		}
	}
}

func TestFinishCollisionKeepsBothRecordings(t *testing.T) {
	dir := t.TempDir()
	ts := time.Now()
	first := newRecorder(t, dir, 1, 1)
	second := newRecorder(t, dir, 1, 1)
	for i, r := range []*Recorder{first, second} {
		if err := r.Write(ts, 0, 1, 1, []float64{float64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	path, err := first.Finish(1, ts)
	if err != nil {
		t.Fatal(err)
	}
	original := readFile(t, path)
	tmp, err := second.Finish(1, ts)
	if err == nil || tmp != second.file.Name() || !strings.HasSuffix(tmp, ".csv.tmp") {
		t.Fatalf("second Finish = (%q, %v), want retained temp path and collision error", tmp, err)
	}
	if got := readFile(t, path); got != original {
		t.Fatalf("original CSV replaced: %q", got)
	}
	if got := readFile(t, tmp); !strings.HasSuffix(got, ",1.0\r\n") {
		t.Fatalf("temporary file missing second recording: %q", got)
	}
}

func TestFinishFlushErrorKeepsTemp(t *testing.T) {
	r := newRecorder(t, t.TempDir(), 1, 1)
	if err := r.Write(time.Now(), 0, 1, 1, []float64{42}); err != nil {
		t.Fatal(err)
	}
	if err := r.file.Close(); err != nil {
		t.Fatal(err)
	}
	path, err := r.Finish(1, time.Now())
	if err == nil || path != r.file.Name() {
		t.Fatalf("Finish = (%q, %v), want temporary path and finalization error", path, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("temporary file not retained: %v", err)
	}
}
