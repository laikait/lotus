//go:build windows

package server

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	procGetProcessMemory    = kernel32.NewProc("K32GetProcessMemoryInfo")
	procGetProcessHandleCnt = kernel32.NewProc("GetProcessHandleCount")
)

// processMemoryCounters is PROCESS_MEMORY_COUNTERS of the Windows API.
type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

// filetimeTicks turns a FILETIME (100 ns units) into seconds.
func filetimeTicks(ft windows.Filetime) float64 {
	return float64(uint64(ft.HighDateTime)<<32|uint64(ft.LowDateTime)) / 1e7
}

// readProcess asks Windows for this process's working set, handle count, CPU
// time and start time. A call that fails leaves its figure out.
func readProcess() processStats {
	var st processStats
	h, err := windows.GetCurrentProcess()
	if err != nil {
		return st
	}
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err == nil {
		st.CPUSeconds, st.HasCPU = filetimeTicks(kernel)+filetimeTicks(user), true
		// FILETIME counts from 1601-01-01; the Unix epoch is 11644473600 s later.
		st.StartTimeSeconds, st.HasStartTime = filetimeTicks(creation)-11644473600, true
	}
	var mc processMemoryCounters
	mc.CB = uint32(unsafe.Sizeof(mc))
	if r, _, _ := procGetProcessMemory.Call(uintptr(h), uintptr(unsafe.Pointer(&mc)), uintptr(mc.CB)); r != 0 {
		st.ResidentBytes, st.HasResident = float64(mc.WorkingSetSize), true
	}
	var handles uint32
	if r, _, _ := procGetProcessHandleCnt.Call(uintptr(h), uintptr(unsafe.Pointer(&handles))); r != 0 {
		st.OpenFDs, st.HasOpenFDs = float64(handles), true
	}
	return st
}
