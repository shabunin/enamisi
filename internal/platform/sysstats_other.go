//go:build !windows

package platform

// systemStats is for a system that does not tell it in /proc.
func systemStats() (SysStats, bool) { return SysStats{}, false }
