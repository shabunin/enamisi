package fs

import (
	"path/filepath"
	"strings"
	"syscall"
)

// sameName compares names of files, in which Windows does not tell small letters from capital ones.
func sameName(a, b string) bool { return strings.EqualFold(a, b) }

func nativeName(p string) string {
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	if len(p) > 1 && p[1] == ':' && 'a' <= p[0] && p[0] <= 'z' {
		p = string(p[0]-'a'+'A') + p[1:]
	}
	return p
}

// diskName returns the name of a file that is there as its folders spell it. Windows finds Main.go by
// the names main.go and MAIN~1.GO as well, and a file that the editor knew by two names would be two
// files to it.
func diskName(p string) (string, bool) {
	name, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return "", false
	}
	for size := uint32(syscall.MAX_PATH); ; {
		buf := make([]uint16, size)
		n, err := syscall.GetLongPathName(name, &buf[0], size)
		if err != nil {
			return "", false
		}
		if n <= size {
			return nativeName(syscall.UTF16ToString(buf[:n])), true
		}
		size = n
	}
}

// KnownAs is for systems where programs name a file by where it is, and not as they were told.
func KnownAs(string) {}

// Real returns the name of a file as it is given.
func Real(p string) string { return p }
