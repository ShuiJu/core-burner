// Package sysinfo describes the CPU topology and naming used by CoreBurner.
package sysinfo

// CPU describes the system's active logical processors.
type CPU struct {
	Model        string
	LogicalCores int
	Cores        []LogicalCore // Ordered by processor group, then by group-local number.
}

// CoreKind is a relative classification derived from the observed efficiency classes.
type CoreKind string

const (
	CoreUnknown     CoreKind = "?"
	CorePerformance CoreKind = "P"
	CoreEfficiency  CoreKind = "E"
)

// LogicalCore identifies a logical processor and the physical core it belongs to.
type LogicalCore struct {
	Group           uint16
	Number          int // Bit index within the group's processor affinity mask.
	PhysicalCore    int // Zero-based index of the physical core in the Windows topology response.
	EfficiencyClass uint8
	Kind            CoreKind
}
