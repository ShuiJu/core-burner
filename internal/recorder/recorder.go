// Package recorder writes per-core utilization samples to CSV.
package recorder

import (
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"core-burner/internal/sysinfo"
)

const timestampLayout = "2006-01-02T15:04:05.000-07:00"

// Recorder's owner must call Finish exactly once, even if a Write fails.
// A background ticker flushes buffered rows even when no samples are arriving.
type Recorder struct {
	mu         sync.Mutex
	stopFlush  chan struct{}
	flushDone  chan struct{}
	file       *os.File
	csv        *csv.Writer
	row        []string
	namePrefix string
	totalCores int
	startCores int
	hasFrames  bool
	finished   bool
	writeErr   error
}

// New opens a uniquely named temporary CSV in dir, which must already exist.
func New(dir, cpuModel string, totalCores, startCores int) (*Recorder, error) {
	if totalCores < 1 || startCores < 1 || startCores > totalCores {
		return nil, fmt.Errorf("invalid core counts: start %d, total %d", startCores, totalCores)
	}
	f, err := os.CreateTemp(dir, "core-burner-*.csv.tmp")
	if err != nil {
		return nil, err
	}
	w := csv.NewWriter(f)
	w.UseCRLF = true
	row := make([]string, 4+totalCores)
	copy(row, []string{"timestamp", "elapsed_sec", "stage", "target_cores"})
	for i := range totalCores {
		row[4+i] = "core_" + strconv.Itoa(i)
	}
	if err := w.Write(row); err != nil {
		return nil, fmt.Errorf("write header to %q: %w", f.Name(), errors.Join(err, f.Close(), os.Remove(f.Name())))
	}
	r := &Recorder{
		file: f, csv: w, row: row, totalCores: totalCores, startCores: startCores,
		namePrefix: fmt.Sprintf("%s_%dC_Test%d-", sysinfo.SanitizeModelForFilename(cpuModel), totalCores, startCores),
		stopFlush:  make(chan struct{}), flushDone: make(chan struct{}),
	}
	go r.flushPeriodically()
	return r, nil
}

// Write buffers one frame. Invalid frames do not modify the recording.
func (r *Recorder) Write(timestamp time.Time, elapsed time.Duration, stage, targetCores int, utilization []float64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return errors.New("recorder already finished")
	}
	if r.writeErr != nil {
		return r.writeErr
	}
	if len(utilization) != r.totalCores {
		return fmt.Errorf("expected %d core utilization values, got %d", r.totalCores, len(utilization))
	}
	if elapsed < 0 || stage < 1 || targetCores < 1 || targetCores > r.totalCores {
		return fmt.Errorf("invalid frame: elapsed %v, stage %d, target cores %d", elapsed, stage, targetCores)
	}
	for i, value := range utilization {
		if math.IsNaN(value) || value < 0 || value > 100 {
			return fmt.Errorf("invalid utilization for core %d: %v", i, value)
		}
		// Normalize negative zero so that it is recorded as 0.0.
		r.row[4+i] = strconv.FormatFloat(math.Abs(value), 'f', 1, 64)
	}
	r.row[0] = timestamp.Local().Format(timestampLayout)
	r.row[1] = strconv.FormatFloat(elapsed.Seconds(), 'f', 2, 64)
	r.row[2] = strconv.Itoa(stage)
	r.row[3] = strconv.Itoa(targetCores)
	if err := r.csv.Write(r.row); err != nil {
		r.writeErr = fmt.Errorf("write sample to %q: %w", r.file.Name(), err)
	} else {
		r.hasFrames = true
	}
	return r.writeErr
}

func (r *Recorder) flushPeriodically() {
	ticker := time.NewTicker(time.Second)
	defer close(r.flushDone)
	defer ticker.Stop()
	for {
		select {
		case <-r.stopFlush:
			return
		case <-ticker.C:
			r.mu.Lock()
			if !r.finished && r.hasFrames {
				r.flush()
			}
			r.mu.Unlock()
		}
	}
}

// flush requires mu to be held; the first I/O error is retained for Finish.
func (r *Recorder) flush() {
	if r.writeErr == nil {
		r.csv.Flush()
		if err := r.csv.Error(); err != nil {
			r.writeErr = fmt.Errorf("flush %q: %w", r.file.Name(), err)
		}
	}
}

// Finish closes the recording. It returns the published CSV path, an empty
// path for a recording with no frames, or the temporary path on failure.
// actualEnd is the last stage's target core count, not the stage number.
func (r *Recorder) Finish(actualEnd int, endedAt time.Time) (path string, err error) {
	r.mu.Lock()
	if r.finished {
		r.mu.Unlock()
		return "", errors.New("recorder already finished")
	}
	r.finished = true
	close(r.stopFlush)
	defer func() {
		r.mu.Unlock()
		<-r.flushDone
	}()
	tmp := r.file.Name()
	if r.hasFrames {
		r.flush()
	}
	if err := errors.Join(r.writeErr, r.file.Close()); err != nil {
		return tmp, fmt.Errorf("finalize %q: %w", tmp, err)
	}
	if !r.hasFrames {
		if err := os.Remove(tmp); err != nil {
			return tmp, err
		}
		return "", nil
	}
	if actualEnd < r.startCores || actualEnd > r.totalCores {
		return tmp, fmt.Errorf("invalid final core count %d (want %d–%d); kept %q", actualEnd, r.startCores, r.totalCores, tmp)
	}
	name := fmt.Sprintf("%s%dC_%s.csv", r.namePrefix, actualEnd, endedAt.Local().Format("20060102_150405"))
	final := filepath.Join(filepath.Dir(tmp), name)
	return publish(tmp, final)
}
