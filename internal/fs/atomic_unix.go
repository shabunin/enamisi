//go:build unix

package fs

import (
	"os"
	"sync"
	"syscall"
)

// mustWriteInPlace reports whether replacing the file by rename would break hard links or change its owner.
func mustWriteInPlace(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return st.Nlink > 1 || int(st.Uid) != os.Geteuid()
}

// processUmask reads the umask once. syscall.Umask can only be read by setting it, so this is
// done a single time rather than on every save.
var processUmask = sync.OnceValue(func() os.FileMode {
	m := syscall.Umask(0o022)
	syscall.Umask(m)
	return os.FileMode(m)
})
