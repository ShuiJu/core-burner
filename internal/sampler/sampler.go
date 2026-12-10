// Package sampler measures time-based utilization of each logical processor.
package sampler

import (
	"errors"
	"fmt"
)

// Times holds nonnegative, cumulative CPU times in 100 ns units. Kernel includes Idle.
type Times struct {
	Idle, Kernel, User int64
}

// Reader fills one Times per logical processor in a consistent order. It must not
// retain the slice. On error the caller discards the entire read.
type Reader interface {
	Read([]Times) error
}

// Sampler tracks consecutive processor snapshots. It is not safe for concurrent
// use and must not be copied after construction.
type Sampler struct {
	reader Reader
	prev   []Times
	next   []Times
}

// New allocates buffers for logicalCores processors and reads the initial baseline.
func New(reader Reader, logicalCores int) (*Sampler, error) {
	if reader == nil {
		return nil, errors.New("sampler requires a reader")
	}
	if logicalCores <= 0 {
		return nil, fmt.Errorf("invalid logical processor count: %d", logicalCores)
	}
	s := &Sampler{reader: reader, prev: make([]Times, logicalCores), next: make([]Times, logicalCores)}
	if err := s.Reset(); err != nil {
		return nil, err
	}
	return s, nil
}

// CoreCount returns the number of logical processors sampled.
func (s *Sampler) CoreCount() int { return len(s.prev) }

// Reset takes a fresh baseline without reporting utilization. On read failure,
// the previous baseline is kept.
func (s *Sampler) Reset() error {
	if err := s.reader.Read(s.next); err != nil {
		return fmt.Errorf("read sampler baseline: %w", err)
	}
	s.prev, s.next = s.next, s.prev
	return nil
}

// Sample writes a percentage in [0, 100] per logical processor, relative to
// the last successful read. A nonpositive total delta yields 0%. The destination
// must have at least CoreCount entries; excess entries are left untouched. On
// error, dst and the baseline are unchanged.
func (s *Sampler) Sample(dst []float64) error {
	if len(dst) < s.CoreCount() {
		return fmt.Errorf("sampler buffer has %d entries; need %d", len(dst), s.CoreCount())
	}
	if err := s.reader.Read(s.next); err != nil {
		return fmt.Errorf("read sampler counters: %w", err)
	}
	for i, now := range s.next {
		prev := s.prev[i]
		// Subtract before converting so large cumulative counters do not hide
		// small deltas. Kernel already includes idle, so do not add it again.
		idle := float64(now.Idle - prev.Idle)
		total := float64(now.Kernel-prev.Kernel) + float64(now.User-prev.User)
		percent := 0.0
		if total > 0 {
			percent = min(100, max(0, (1-idle/total)*100))
		}
		dst[i] = percent
	}
	s.prev, s.next = s.next, s.prev
	return nil
}
