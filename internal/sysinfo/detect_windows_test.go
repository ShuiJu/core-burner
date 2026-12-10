package sysinfo

import (
	"slices"
	"strings"
	"testing"
)

func TestDetectWindows(t *testing.T) {
	// These APIs are independent Win32 queries. Compare their views of the
	// actual machine without assuming a hybrid CPU or multiple groups.
	cpu, err := Detect()
	if err != nil {
		t.Fatal(err)
	}
	total, err := LogicalCoreCount()
	if err != nil {
		t.Fatal(err)
	}
	groups, err := ActiveProcessorGroups()
	if err != nil {
		t.Fatal(err)
	}
	if total <= 0 || cpu.LogicalCores != total || len(cpu.Cores) != total {
		t.Fatalf("active count API: %d; Detect count: %d, topology entries: %d", total, cpu.LogicalCores, len(cpu.Cores))
	}

	counts := make([]int, len(groups))
	physical := make(map[int]LogicalCore)
	for i, core := range cpu.Cores {
		if int(core.Group) >= len(groups) || core.Number < 0 || core.Number >= 64 {
			t.Fatalf("invalid processor identity: %+v (active groups %v)", core, groups)
		}
		if i > 0 {
			prev := cpu.Cores[i-1]
			if prev.Group > core.Group || (prev.Group == core.Group && prev.Number >= core.Number) {
				t.Fatalf("topology not strictly sorted by group then bit index: %+v before %+v", prev, core)
			}
		}
		counts[core.Group]++
		if prev, ok := physical[core.PhysicalCore]; ok && (prev.Group != core.Group || prev.EfficiencyClass != core.EfficiencyClass || prev.Kind != core.Kind) {
			t.Errorf("logical processors on physical core %d disagree: %+v, %+v", core.PhysicalCore, prev, core)
		}
		physical[core.PhysicalCore] = core
	}
	if !slices.Equal(counts, groups) {
		t.Errorf("topology counts by group %v; active processor counts %v", counts, groups)
	}
	for i := range len(physical) {
		if _, ok := physical[i]; !ok {
			t.Errorf("missing physical core index %d", i)
		}
	}

	if cpu.Model == "" || strings.Join(strings.Fields(cpu.Model), " ") != cpu.Model {
		t.Errorf("Detect returned an empty or unnormalized CPU model: %q", cpu.Model)
	}
}
