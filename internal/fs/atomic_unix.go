//go:build unix

package fs

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// mustWriteInPlace reports whether replacing the file by rename would break hard links or change its owner.
func mustWriteInPlace(_ *os.File, info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return st.Nlink > 1 || int(st.Uid) != os.Geteuid()
}

// preserveIdentity keeps the file's group on tmp when it differs from the process's effective group.
// It reports false when the user cannot set that group, so the caller can write in place instead.
func preserveIdentity(tmp *os.File, _ string, info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Gid) == os.Getegid() {
		return true
	}
	return tmp.Chown(-1, int(st.Gid)) == nil
}

// canFallbackInPlace reports whether a temp-file or rename error means the parent directory cannot
// hold a temporary file (for instance a writable bind-mounted file in a read-only directory), as
// opposed to a resource failure such as ENOSPC or EDQUOT where overwriting in place risks truncation.
func canFallbackInPlace(err error) bool {
	return errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EROFS)
}

// replaceFile gives tmp the name of the file.
func replaceFile(tmp, p string) error { return os.Rename(tmp, p) }

// inUse reports whether an error means that another program is in the way. None can be here.
func inUse(error) bool { return false }

// shortenFirst would have a file made shorter before it is written, and not after.
const shortenFirst = false

// processUmask reads the umask once. On Linux /proc/self/status reports it without mutating
// process-wide kernel state; other Unix systems fall back to syscall.Umask once.
var processUmask = sync.OnceValue(func() os.FileMode {
	if m, ok := readProcUmask("/proc/self/status"); ok {
		return m
	}
	m := syscall.Umask(0o022)
	syscall.Umask(m)
	return os.FileMode(m)
})

func readProcUmask(statusPath string) (os.FileMode, bool) {
	b, err := os.ReadFile(statusPath)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "Umask:"); ok {
			v, err := strconv.ParseUint(strings.TrimSpace(rest), 8, 32)
			if err == nil {
				return os.FileMode(v) & os.ModePerm, true
			}
		}
	}
	return 0, false
}
