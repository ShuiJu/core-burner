package sampler

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestSystemReaderGroups(t *testing.T) {
	const stride = 48
	if processorPerformanceSize != stride {
		t.Fatalf("record stride = %d, want %d", processorPerformanceSize, stride)
	}
	groups := []int{2, 1, 3}
	var seen []uint16
	r := newSystemReader(groups, func(group uint16, buf []processorPerformance) (uint32, error) {
		seen = append(seen, group)
		if int(group) >= len(groups) || len(buf) != groups[group]+1 {
			t.Fatalf("unexpected query: group %d, %d records of capacity", group, len(buf))
		}
		// Write the native layout independently of the Go struct definition.
		raw := unsafe.Slice((*byte)(unsafe.Pointer(&buf[0])), stride*len(buf))
		for i := range buf {
			row := raw[i*stride:][:stride]
			idle := uint64(100*int(group) + i + 1)
			binary.LittleEndian.PutUint64(row[0:], idle)
			binary.LittleEndian.PutUint64(row[8:], idle+1000)
			binary.LittleEndian.PutUint64(row[16:], idle+2000)
			binary.LittleEndian.PutUint64(row[24:], 0xdeadbeef)
		}
		return uint32(stride * groups[group]), nil
	})
	dst := make([]Times, r.coreCount)
	if err := r.Read(dst); err != nil {
		t.Fatal(err)
	}
	want := []Times{{1, 1001, 2001}, {2, 1002, 2002}, {101, 1101, 2101}, {201, 1201, 2201}, {202, 1202, 2202}, {203, 1203, 2203}}
	if !slices.Equal(seen, []uint16{0, 1, 2}) || !slices.Equal(dst, want) {
		t.Errorf("queried groups %v and read %v; want groups [0 1 2] and %v", seen, dst, want)
	}
}

func TestSystemReaderGroupErrors(t *testing.T) {
	boom := errors.New("test query failure")
	for _, tc := range []struct {
		name     string
		returned uint32
		err      error
	}{
		{"short", processorPerformanceSize, nil},
		{"partial record", 2*processorPerformanceSize - 1, nil},
		{"extra record", 3 * processorPerformanceSize, nil},
		{"query failure", 0, boom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSystemReader([]int{1, 2}, func(group uint16, buf []processorPerformance) (uint32, error) {
				if group == 0 {
					return processorPerformanceSize, nil
				}
				return tc.returned, tc.err
			})
			_, err := New(r, r.coreCount)
			if err == nil || !strings.Contains(err.Error(), "processor group 1") || tc.err != nil && !errors.Is(err, tc.err) {
				t.Errorf("New error = %v, want a failure for processor group 1 (cause: %v)", err, tc.err)
			}
		})
	}
}

func TestSystemSample(t *testing.T) {
	s, err := NewSystem()
	if err != nil {
		t.Fatal(err)
	}
	if want := int(windows.GetActiveProcessorCount(windows.ALL_PROCESSOR_GROUPS)); s.CoreCount() != want {
		t.Fatalf("CoreCount = %d, want %d", s.CoreCount(), want)
	}
	checkNativeCounters(t, s.prev)
	dst := make([]float64, s.CoreCount())
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	for i := range dst {
		dst[i] = math.NaN()
	}
	if err := s.Sample(dst); err != nil {
		t.Fatal(err)
	}
	for i, pct := range dst {
		if !(0 <= pct && pct <= 100) {
			t.Errorf("Sample[%d] = %g outside [0, 100]", i, pct)
		}
	}
	assertZeroSampleAllocs(t, s, dst)
}

func TestSystemGroupSelector(t *testing.T) {
	// Exercise the real Ex ABI even when NewSystem uses the single-group path.
	query, err := resolveProcessorQuery(true)
	if err != nil {
		t.Fatal(err)
	}
	n := int(windows.GetActiveProcessorCount(0))
	if n == 0 {
		t.Fatal("GetActiveProcessorCount(0) returned zero")
	}
	r := newSystemReader([]int{n}, query)
	s, err := New(r, n)
	if err != nil {
		t.Fatal(err)
	}
	checkNativeCounters(t, s.prev)
	assertZeroSampleAllocs(t, s, make([]float64, n))
}

func checkNativeCounters(t *testing.T, counters []Times) {
	t.Helper()
	observed := false
	for i, c := range counters {
		if c.Idle < 0 || c.Kernel < 0 || c.User < 0 {
			t.Errorf("processor %d: invalid cumulative counters: %+v", i, c)
		}
		observed = observed || c.Kernel != 0 || c.User != 0
	}
	if !observed {
		t.Error("all native counters are zero")
	}
}

func assertZeroSampleAllocs(t *testing.T, s *Sampler, dst []float64) {
	t.Helper()
	allocs := testing.AllocsPerRun(100, func() {
		if err := s.Sample(dst); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Errorf("Sample allocated %g objects per call, want zero", allocs)
	}
}
