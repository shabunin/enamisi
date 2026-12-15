package platform

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// SysStats holds real OS uptime and memory usage metrics for the IDE status bar.
type SysStats struct {
	Uptime        time.Duration
	MemUsedBytes  uint64
	MemTotalBytes uint64
	FromProcFS    bool
}

// ReadSysStats reads real system uptime (/proc/uptime) and memory usage (/proc/meminfo) on Linux,
// and asks macOS and Windows for both, falling back to process uptime since startedAt and Go runtime memory stats
// on other platforms.
func ReadSysStats(startedAt time.Time) SysStats {
	if st, ok := systemStats(); ok {
		return st
	}
	st := SysStats{
		Uptime: time.Since(startedAt),
	}
	if up, ok := readProcUptime("/proc/uptime"); ok {
		st.Uptime = up
		st.FromProcFS = true
	}
	if used, total, ok := readProcMemInfo("/proc/meminfo"); ok {
		st.MemUsedBytes = used
		st.MemTotalBytes = total
		st.FromProcFS = true
		return st
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	st.MemUsedBytes = ms.Alloc
	st.MemTotalBytes = ms.Sys
	return st
}

func readProcUptime(path string) (time.Duration, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, false
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || secs < 0 {
		return 0, false
	}
	return time.Duration(secs * float64(time.Second)), true
}

func readProcMemInfo(path string) (usedBytes, totalBytes uint64, ok bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	var memTotalKB, memAvailKB, memFreeKB, buffersKB, cachedKB uint64
	hasAvail := false
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		val, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			memTotalKB = val
		case "MemAvailable:":
			memAvailKB = val
			hasAvail = true
		case "MemFree:":
			memFreeKB = val
		case "Buffers:":
			buffersKB = val
		case "Cached:":
			cachedKB = val
		}
	}
	if memTotalKB == 0 {
		return 0, 0, false
	}
	availKB := memAvailKB
	if !hasAvail {
		availKB = memFreeKB + buffersKB + cachedKB
	}
	if availKB > memTotalKB {
		availKB = memTotalKB
	}
	usedKB := memTotalKB - availKB
	return usedKB * 1024, memTotalKB * 1024, true
}

// FormatUptime formats a duration concisely for a terminal status bar (e.g. "45s", "12m", "2h05m", "3d04h").
func FormatUptime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSec := int64(d.Seconds())
	if totalSec < 60 {
		return fmt.Sprintf("%ds", totalSec)
	}
	mins := totalSec / 60
	if mins < 60 {
		return fmt.Sprintf("%dm", mins)
	}
	hours := mins / 60
	remMins := mins % 60
	if hours < 24 {
		return fmt.Sprintf("%dh%02dm", hours, remMins)
	}
	days := hours / 24
	remHours := hours % 24
	return fmt.Sprintf("%dd%02dh", days, remHours)
}

// FormatMemUsage formats memory usage compactly (e.g. "142M/768M" or "1.4G/4.0G").
func FormatMemUsage(used, total uint64) string {
	const mib = 1024 * 1024
	const gib = 1024 * mib
	fmtUnit := func(b uint64) string {
		if b >= gib {
			return fmt.Sprintf("%.1fG", float64(b)/float64(gib))
		}
		return fmt.Sprintf("%dM", (b+mib/2)/mib)
	}
	if total == 0 {
		return fmtUnit(used)
	}
	return fmtUnit(used) + "/" + fmtUnit(total)
}
