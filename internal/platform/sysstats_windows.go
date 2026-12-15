package platform

import (
	"time"
	"unsafe"
)

var (
	procGetTickCount64       = kernel32.NewProc("GetTickCount64")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
)

// systemStats tells how long the system has been running, and how much of its memory is in use.
func systemStats() (SysStats, bool) {
	var mem struct { // MEMORYSTATUSEX
		size, load  uint32
		total, free uint64
		_           [5]uint64 // of the page file, and of this program
	}
	mem.size = uint32(unsafe.Sizeof(mem))
	if ok, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&mem))); ok == 0 {
		return SysStats{}, false
	}
	ms, _, _ := procGetTickCount64.Call()
	return SysStats{Uptime: time.Duration(ms) * time.Millisecond, MemUsedBytes: mem.total - mem.free, MemTotalBytes: mem.total}, true
}
