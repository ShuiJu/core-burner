package sampler

import (
	"fmt"
	"syscall"
	"unsafe"

	"core-burner/internal/sysinfo"

	"golang.org/x/sys/windows"
)

const systemProcessorPerformanceInformation = 8

var (
	ntdll         = windows.NewLazySystemDLL("ntdll.dll")
	querySystem   = ntdll.NewProc("NtQuerySystemInformation")
	querySystemEx = ntdll.NewProc("NtQuerySystemInformationEx")
)

// SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION has a 48-byte stride. The first
// three LARGE_INTEGERs are followed by two more LARGE_INTEGERs (DPC and
// interrupt times), a ULONG interrupt count, and four bytes of tail padding.
// https://www.geoffchappell.com/studies/windows/km/ntoskrnl/api/ex/sysinfo/processor_performance.htm
type processorPerformance struct {
	Idle, Kernel, User int64
	_                  [2]int64
	_                  uint32
	_                  [4]byte
}

const processorPerformanceSize = uint32(unsafe.Sizeof(processorPerformance{}))

type processorQuery func(group uint16, buf []processorPerformance) (returnedBytes uint32, err error)

type systemReader struct {
	groupCounts []int
	coreCount   int
	query       processorQuery
	buf         []processorPerformance
}

// NewSystem samples all active logical processors in ascending group number
// and then group-local processor order, without changing affinity. The sampler
// uses the processor topology captured at construction.
func NewSystem() (*Sampler, error) {
	groups, err := sysinfo.ActiveProcessorGroups()
	if err != nil {
		return nil, fmt.Errorf("sampler processor groups: %w", err)
	}
	query, err := resolveProcessorQuery(len(groups) > 1)
	if err != nil {
		return nil, err
	}
	r := newSystemReader(groups, query)
	return New(r, r.coreCount)
}

func resolveProcessorQuery(grouped bool) (processorQuery, error) {
	// Use class 8 with the legacy entry point only when there is one group.
	// On multi-group systems the Ex entry point takes a pointer to a USHORT
	// group number and a byte length of 2. This selects the group independently
	// of the calling thread, including under Windows 11's multi-group scheduling.
	// https://www.geoffchappell.com/studies/windows/km/ntoskrnl/api/ex/sysinfo/queryex.htm#SystemProcessorPerformanceInformation
	// https://github.com/winsiderss/systeminformer/blob/master/SystemInformer/procprv.c (PhpUpdateCpuInformation)
	proc := querySystem
	if grouped {
		proc = querySystemEx
	}
	name := proc.Name
	if err := proc.Find(); err != nil {
		return nil, fmt.Errorf("resolve %s: %w", name, err)
	}
	addr := proc.Addr()
	return func(group uint16, buf []processorPerformance) (uint32, error) {
		var returned uint32 // ULONG ReturnLength is a byte count, not a row count.
		var status uintptr
		bytes := uintptr(len(buf)) * uintptr(processorPerformanceSize)
		// Pass pointer conversions directly to SyscallN so Go keeps them live
		// across the call. Check NTSTATUS; GetLastError is not meaningful here.
		if grouped {
			status, _, _ = syscall.SyscallN(addr, systemProcessorPerformanceInformation,
				uintptr(unsafe.Pointer(&group)), unsafe.Sizeof(group),
				uintptr(unsafe.Pointer(&buf[0])), bytes, uintptr(unsafe.Pointer(&returned)))
		} else {
			status, _, _ = syscall.SyscallN(addr, systemProcessorPerformanceInformation,
				uintptr(unsafe.Pointer(&buf[0])), bytes, uintptr(unsafe.Pointer(&returned)))
		}
		if int32(status) < 0 { // !NT_SUCCESS
			return 0, fmt.Errorf("%s: %w", name, windows.NTStatus(uint32(status)))
		}
		return returned, nil
	}, nil
}

func newSystemReader(groupCounts []int, query processorQuery) *systemReader {
	maxCount, total := 0, 0
	for _, n := range groupCounts {
		maxCount = max(maxCount, n)
		total += n
	}
	return &systemReader{
		groupCounts: groupCounts,
		coreCount:   total,
		query:       query,
		// Class 8 can succeed with a truncated array. Leave room for one
		// extra record so a group that grew is detected, not silently truncated.
		buf: make([]processorPerformance, maxCount+1),
	}
}

func (r *systemReader) Read(dst []Times) error {
	offset := 0
	for group, n := range r.groupCounts {
		returned, err := r.query(uint16(group), r.buf[:n+1])
		if err != nil {
			return fmt.Errorf("read processor group %d: %w", group, err)
		}
		if expected := uint32(n) * processorPerformanceSize; returned != expected {
			return fmt.Errorf("processor group %d returned %d bytes; expected %d", group, returned, expected)
		}
		for i, p := range r.buf[:n] {
			dst[offset+i] = Times{Idle: p.Idle, Kernel: p.Kernel, User: p.User}
		}
		offset += n
	}
	return nil
}
