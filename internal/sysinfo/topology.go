package sysinfo

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"
)

const relationProcessorCore = 0

// parseCoreTopology decodes the variable-sized Win32 records without relying on
// Go struct layout or alignment. maskBytes is the size of the caller's KAFFINITY.
func parseCoreTopology(buf []byte, maskBytes int) ([]LogicalCore, error) {
	// SYSTEM_LOGICAL_PROCESSOR_INFORMATION_EX begins with two DWORDs
	// (relationship and size). PROCESSOR_RELATIONSHIP adds 24 bytes before
	// GroupMask, including EfficiencyClass at offset 1 and GroupCount at 22.
	const affinityOffset = 32
	if maskBytes != 4 && maskBytes != 8 {
		return nil, fmt.Errorf("invalid KAFFINITY size %d", maskBytes)
	}
	// A GROUP_AFFINITY consists of a KAFFINITY, a group WORD, and 3 reserved WORDs.
	stride := maskBytes + 8
	var cores []LogicalCore
	low, high := uint8(255), uint8(0)
	for offset, physical := 0, 0; offset < len(buf); physical++ {
		record := buf[offset:]
		if len(record) < affinityOffset {
			return nil, fmt.Errorf("truncated processor record at byte %d", offset)
		}
		if rel := binary.LittleEndian.Uint32(record); rel != relationProcessorCore {
			return nil, fmt.Errorf("unexpected processor relationship %d at byte %d", rel, offset)
		}
		size := binary.LittleEndian.Uint32(record[4:])
		if size < affinityOffset || uint64(size) > uint64(len(record)) {
			return nil, fmt.Errorf("invalid processor record size %d at byte %d", size, offset)
		}
		record = record[:size]
		groupCount := int(binary.LittleEndian.Uint16(record[30:]))
		if groupCount == 0 || groupCount > (len(record)-affinityOffset)/stride {
			return nil, fmt.Errorf("invalid core group count %d at byte %d", groupCount, offset)
		}

		class := record[9]
		low, high = min(low, class), max(high, class)
		affinity := record[affinityOffset:]
		for range groupCount {
			var mask uint64
			if maskBytes == 8 {
				mask = binary.LittleEndian.Uint64(affinity)
			} else {
				mask = uint64(binary.LittleEndian.Uint32(affinity))
			}
			group := binary.LittleEndian.Uint16(affinity[maskBytes:])
			if mask == 0 {
				return nil, fmt.Errorf("empty group %d affinity at byte %d", group, offset)
			}
			for ; mask != 0; mask &= mask - 1 {
				cores = append(cores, LogicalCore{
					Group:           group,
					Number:          bits.TrailingZeros64(mask),
					PhysicalCore:    physical,
					EfficiencyClass: class,
					Kind:            CoreUnknown,
				})
			}
			affinity = affinity[stride:]
		}
		offset += int(size)
	}
	if len(cores) == 0 {
		return nil, fmt.Errorf("empty core topology")
	}

	slices.SortFunc(cores, func(a, b LogicalCore) int {
		if a.Group != b.Group {
			return int(a.Group) - int(b.Group)
		}
		return a.Number - b.Number
	})
	for i := range cores {
		c := &cores[i]
		if i > 0 && cores[i-1].Group == c.Group && cores[i-1].Number == c.Number {
			return nil, fmt.Errorf("duplicate logical processor %d:%d", c.Group, c.Number)
		}
		// Windows orders classes from most efficient to most performant. A
		// single observed class gives no basis for a P/E label, and intermediate
		// classes in a multi-tier topology cannot be labeled unambiguously.
		if low != high {
			switch c.EfficiencyClass {
			case low:
				c.Kind = CoreEfficiency
			case high:
				c.Kind = CorePerformance
			}
		}
	}
	return cores, nil
}
