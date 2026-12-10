package sampler

import (
	"errors"
	"math"
	"slices"
	"testing"
)

type readFunc func([]Times) error

func (f readFunc) Read(dst []Times) error { return f(dst) }

func TestSampleDeltas(t *testing.T) {
	const big = 1 << 60
	cases := []struct {
		name       string
		start, end Times
		want       float64
	}{
		{"idle included in kernel", Times{200, 300, 100}, Times{225, 360, 140}, 75},
		{"idle", Times{}, Times{100, 100, 0}, 0},
		{"busy", Times{}, Times{0, 60, 40}, 100},
		{"idle exceeds total", Times{}, Times{101, 100, 0}, 0},
		{"negative idle delta", Times{20, 50, 20}, Times{19, 51, 21}, 100},
		{"unchanged counters", Times{20, 50, 20}, Times{20, 50, 20}, 0},
		{"nonpositive total", Times{20, 50, 20}, Times{10, 40, 25}, 0},
		{"small delta at high uptime", Times{big, big, big}, Times{big + 1, big + 2, big}, 50},
		{"large total delta", Times{}, Times{math.MaxInt64, math.MaxInt64, math.MaxInt64}, 50},
	}
	base, curr := make([]Times, len(cases)), make([]Times, len(cases))
	for i, tc := range cases {
		base[i], curr[i] = tc.start, tc.end
	}
	r := readFunc(func(dst []Times) error {
		copy(dst, base)
		return nil
	})
	s, err := New(r, len(cases))
	if err != nil {
		t.Fatal(err)
	}
	if s.CoreCount() != len(cases) {
		t.Fatalf("CoreCount = %d, want %d", s.CoreCount(), len(cases))
	}
	base = curr
	dst := make([]float64, len(cases)+1)
	dst[len(cases)] = -1
	if err := s.Sample(dst); err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		if dst[i] != tc.want {
			t.Errorf("%s: Sample[%d] = %g, want %g", tc.name, i, dst[i], tc.want)
		}
	}
	if dst[len(cases)] != -1 {
		t.Fatal("Sample overwrote the buffer tail")
	}
}

func TestSampleRebases(t *testing.T) {
	for _, reset := range []bool{false, true} {
		name := "sample"
		if reset {
			name = "reset"
		}
		t.Run(name, func(t *testing.T) {
			now := Times{20, 100, 0}
			s, err := New(readFunc(func(dst []Times) error {
				dst[0] = now
				return nil
			}), 1)
			if err != nil {
				t.Fatal(err)
			}
			dst := []float64{-1}
			now = Times{90, 200, 0}
			if reset {
				err = s.Reset()
			} else {
				err = s.Sample(dst)
			}
			if err != nil {
				t.Fatal(err)
			}
			now = Times{140, 300, 0}
			if err := s.Sample(dst); err != nil {
				t.Fatal(err)
			}
			if dst[0] != 50 {
				t.Errorf("Sample = %g, want 50 after %s", dst[0], name)
			}
		})
	}
}

func TestNewErrors(t *testing.T) {
	boom := errors.New("test read failure")
	invalidCountReads := 0
	invalidCountReader := readFunc(func([]Times) error {
		invalidCountReads++
		return nil
	})
	for _, tc := range []struct {
		name  string
		r     Reader
		count int
		want  error
	}{
		{"nil reader", nil, 1, nil},
		{"zero processors", invalidCountReader, 0, nil},
		{"negative processors", invalidCountReader, -1, nil},
		{"baseline failure", readFunc(func([]Times) error { return boom }), 1, boom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := New(tc.r, tc.count)
			if s != nil || err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("New = (%v, %v), want no sampler and an error (cause: %v)", s, err, tc.want)
			}
		})
	}
	if invalidCountReads != 0 {
		t.Error("New called the reader with an invalid processor count")
	}
}

func TestSampleAndResetErrorsKeepLastGoodBaseline(t *testing.T) {
	boom := errors.New("test read failure")
	now := []Times{{20, 100, 0}, {10, 100, 0}}
	calls := 0
	var readErr error
	s, err := New(readFunc(func(dst []Times) error {
		calls++
		copy(dst, now) // The reader can write output even when it fails.
		return readErr
	}), len(now))
	if err != nil {
		t.Fatal(err)
	}
	dst := []float64{-1, -2}
	if err := s.Sample(dst[:1]); err == nil {
		t.Fatal("Sample did not reject short buffer")
	}
	if calls != 1 {
		t.Fatal("short buffer triggered a read")
	}
	now[0], now[1] = Times{90, 200, 0}, Times{60, 200, 0}
	readErr = boom
	if err := s.Sample(dst); !errors.Is(err, boom) {
		t.Fatalf("Sample error = %v, want %v", err, boom)
	}
	if err := s.Reset(); !errors.Is(err, boom) {
		t.Fatalf("Reset error = %v, want %v", err, boom)
	}
	if !slices.Equal(dst, []float64{-1, -2}) {
		t.Fatalf("failed sample changed output: %v", dst)
	}
	readErr = nil
	now[0], now[1] = Times{120, 300, 0}, Times{60, 300, 0}
	if err := s.Sample(dst); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dst, []float64{50, 75}) {
		t.Errorf("Sample = %v, want [50 75] from last good baseline", dst)
	}
}
