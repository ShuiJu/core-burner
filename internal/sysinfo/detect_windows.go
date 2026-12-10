package sysinfo

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const allProcessorGroups = 0xffff

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procGetActiveGroupCount  = kernel32.NewProc("GetActiveProcessorGroupCount")
	procGetActiveCount       = kernel32.NewProc("GetActiveProcessorCount")
	procGetProcessorTopology = kernel32.NewProc("GetLogicalProcessorInformationEx")
)

// Detect reads the CPU model from the registry and enumerates the active
// logical processors in every processor group.
func Detect() (CPU, error) {
	model, err := cpuModel()
	if err != nil {
		return CPU{}, err
	}
	cores, err := readCoreTopology()
	if err != nil {
		return CPU{}, err
	}
	return CPU{Model: model, LogicalCores: len(cores), Cores: cores}, nil
}

// ActiveProcessorGroups returns the active processor count in each Windows
// processor group. The slice index is the group number.
func ActiveProcessorGroups() ([]int, error) {
	r, _, _ := procGetActiveGroupCount.Call()
	groups := int(uint16(r))
	if groups == 0 {
		return nil, fmt.Errorf("GetActiveProcessorGroupCount returned zero")
	}
	counts := make([]int, groups)
	for group := range counts {
		n, err := activeProcessorCount(group)
		if err != nil {
			return nil, err
		}
		counts[group] = n
	}
	return counts, nil
}

// LogicalCoreCount returns the total active logical processor count across
// all groups without reading the CPU model or enumerating the topology.
func LogicalCoreCount() (int, error) {
	return activeProcessorCount(allProcessorGroups)
}

func activeProcessorCount(group int) (int, error) {
	r, _, err := procGetActiveCount.Call(uintptr(group))
	if n := uint32(r); n != 0 {
		return int(n), nil
	}
	return 0, fmt.Errorf("GetActiveProcessorCount(%d): %w", group, err)
}

func cpuModel() (string, error) {
	const key = `HARDWARE\DESCRIPTION\System\CentralProcessor\0`
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, key, registry.QUERY_VALUE)
	if err != nil {
		return "", fmt.Errorf("open HKLM\\%s: %w", key, err)
	}
	defer k.Close()
	model, _, err := k.GetStringValue("ProcessorNameString")
	if err != nil {
		return "", fmt.Errorf("read ProcessorNameString: %w", err)
	}
	model = readableModel(model)
	if model == "" {
		return "", fmt.Errorf("empty ProcessorNameString")
	}
	return model, nil
}

func readCoreTopology() ([]LogicalCore, error) {
	// A nil buffer asks for the required size. Retry only when Windows reports
	// that more space is needed (the topology can change between calls).
	var buf []byte
	for {
		n := uint32(len(buf))
		r, _, err := procGetProcessorTopology.Call(
			relationProcessorCore,
			uintptr(unsafe.Pointer(unsafe.SliceData(buf))),
			uintptr(unsafe.Pointer(&n)),
		)
		if r != 0 {
			return parseCoreTopology(buf[:n], int(unsafe.Sizeof(uintptr(0))))
		}
		if err != windows.ERROR_INSUFFICIENT_BUFFER {
			return nil, fmt.Errorf("GetLogicalProcessorInformationEx: %w", err)
		}
		buf = make([]byte, n)
	}
}
