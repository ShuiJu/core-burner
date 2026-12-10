package sysinfo

import (
	"encoding/binary"
	"slices"
	"testing"
)

// coreRecord encodes a RelationProcessorCore record with one GROUP_AFFINITY.
// A real core is contained in one group; multiple groups appear in separate records.
func coreRecord(maskBytes int, class uint8, group uint16, mask uint64) []byte {
	size := 40 + maskBytes
	record := make([]byte, size)
	binary.LittleEndian.PutUint32(record[4:], uint32(size))
	record[9] = class
	binary.LittleEndian.PutUint16(record[30:], 1)
	if maskBytes == 8 {
		binary.LittleEndian.PutUint64(record[32:], mask)
	} else {
		binary.LittleEndian.PutUint32(record[32:], uint32(mask))
	}
	binary.LittleEndian.PutUint16(record[32+maskBytes:], group)
	return record
}

func TestParseCoreTopologyMixedGroups(t *testing.T) {
	// Deliberately use noncontiguous bits and return groups out of order.
	// An extended record makes sure the parser advances by Size rather than
	// assuming the minimum processor record size.
	input := append(coreRecord(8, 10, 1, 1<<63|1<<32), make([]byte, 8)...)
	binary.LittleEndian.PutUint32(input[4:], uint32(len(input)))
	input = append(input, coreRecord(8, 2, 0, 1<<32)...)
	input = append(input, coreRecord(8, 7, 0, 1<<6)...)
	input = append(input, coreRecord(8, 10, 0, 1<<5|1<<3)...)
	input = append(input, coreRecord(8, 2, 1, 1<<0)...)
	want := []LogicalCore{
		{Group: 0, Number: 3, PhysicalCore: 3, EfficiencyClass: 10, Kind: CorePerformance},
		{Group: 0, Number: 5, PhysicalCore: 3, EfficiencyClass: 10, Kind: CorePerformance},
		{Group: 0, Number: 6, PhysicalCore: 2, EfficiencyClass: 7, Kind: CoreUnknown},
		{Group: 0, Number: 32, PhysicalCore: 1, EfficiencyClass: 2, Kind: CoreEfficiency},
		{Group: 1, Number: 0, PhysicalCore: 4, EfficiencyClass: 2, Kind: CoreEfficiency},
		{Group: 1, Number: 32, PhysicalCore: 0, EfficiencyClass: 10, Kind: CorePerformance},
		{Group: 1, Number: 63, PhysicalCore: 0, EfficiencyClass: 10, Kind: CorePerformance},
	}
	got, err := parseCoreTopology(input, 8)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("cores = %+v; want %+v", got, want)
	}
}

func TestParseCoreTopology32BitMask(t *testing.T) {
	input := append(coreRecord(4, 1, 1, 1<<31), coreRecord(4, 0, 0, 1<<4)...)
	want := []LogicalCore{
		{Group: 0, Number: 4, PhysicalCore: 1, EfficiencyClass: 0, Kind: CoreEfficiency},
		{Group: 1, Number: 31, PhysicalCore: 0, EfficiencyClass: 1, Kind: CorePerformance},
	}
	got, err := parseCoreTopology(input, 4)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("cores = %+v (%v); want %+v", got, err, want)
	}
}

func TestParseCoreTopologyHomogeneous(t *testing.T) {
	for _, class := range []uint8{0, 3} {
		input := append(coreRecord(8, class, 0, 0b0101), coreRecord(8, class, 0, 0b0010)...)
		got, err := parseCoreTopology(input, 8)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range got {
			if c.Kind != CoreUnknown || c.EfficiencyClass != class {
				t.Errorf("homogeneous class %d: unexpected classification %+v", class, c)
			}
		}
	}
}

func TestParseCoreTopologyRejectsMalformedRecords(t *testing.T) {
	valid := coreRecord(8, 0, 0, 1)
	withDWORD := func(offset int, value uint32) []byte {
		b := slices.Clone(valid)
		binary.LittleEndian.PutUint32(b[offset:], value)
		return b
	}
	withGroupCount := func(count uint16) []byte {
		b := slices.Clone(valid)
		binary.LittleEndian.PutUint16(b[30:], count)
		return b
	}
	for _, tc := range []struct {
		name string
		buf  []byte
	}{
		{"empty buffer", nil},
		{"short prefix", valid[:31]},
		{"short affinity", valid[:47]},
		{"wrong relationship", withDWORD(0, 3)},
		{"zero size", withDWORD(4, 0)},
		{"oversized record", withDWORD(4, ^uint32(0))},
		{"no affinities", withGroupCount(0)},
		{"missing second affinity", withGroupCount(2)},
		{"zero mask", coreRecord(8, 0, 0, 0)},
		{"duplicate processor", append(slices.Clone(valid), valid...)},
		{"trailing partial record", append(slices.Clone(valid), 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := parseCoreTopology(tc.buf, 8); err == nil || got != nil {
				t.Fatalf("cores = %+v, error = %v; want no cores and an error", got, err)
			}
		})
	}
	if _, err := parseCoreTopology(valid, 3); err == nil {
		t.Fatal("accepted an invalid KAFFINITY width")
	}
}
