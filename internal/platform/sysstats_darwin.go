package platform

import (
	"encoding/binary"
	"os"
	"syscall"
	"time"
)

// systemStats tells how long the system has been running, and how much of its memory is in use: what
// it keeps of files, and what programs let it drop, is free for who needs it.
func systemStats() (SysStats, bool) {
	boot, total := sysctlUint64("kern.boottime"), sysctlUint64("hw.memsize") // a struct timeval begins with the seconds
	if boot == 0 || total == 0 {
		return SysStats{}, false
	}
	pages := uint64(0)
	for _, name := range []string{"vm.page_free_count", "vm.page_pageable_external_count", "vm.page_purgeable_count"} {
		n, err := syscall.SysctlUint32(name)
		if err != nil {
			return SysStats{}, false
		}
		pages += uint64(n)
	}
	free := min(pages*uint64(os.Getpagesize()), total)
	return SysStats{Uptime: time.Since(time.Unix(int64(boot), 0)), MemUsedBytes: total - free, MemTotalBytes: total}, true
}

// sysctlUint64 reads the first eight bytes of what the system tells by a name, or 0.
func sysctlUint64(name string) uint64 {
	s, err := syscall.Sysctl(name)
	if err != nil {
		return 0
	}
	var b [8]byte // Sysctl takes it for a string, and leaves out a zero at its end
	copy(b[:], s)
	return binary.LittleEndian.Uint64(b[:])
}
