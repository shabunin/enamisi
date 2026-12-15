package fs

import (
	"os"
	"path/filepath"
	"strings"
)

// Inside returns the way to p from a folder, if p is in that folder or below it. A folder is not
// inside itself.
func Inside(dir, p string) (rest string, ok bool) {
	if dir == "" {
		return "", false
	}
	if !os.IsPathSeparator(dir[len(dir)-1]) { // only a root ends with one
		dir += string(filepath.Separator)
	}
	if len(p) <= len(dir) || !sameName(p[:len(dir)], dir) {
		return "", false
	}
	return p[len(dir):], true
}

// Rel returns the name that a file of a project is shown, searched for and kept by: from the root of
// the project, and with slashes on every system. What is not in the project has its full name.
func Rel(root, p string) string {
	if rest, ok := Inside(root, p); ok {
		return filepath.ToSlash(rest)
	}
	return p
}

// Native returns a full name of a file, as a compiler or a debugger has written it, in the one
// spelling that the editor knows files by. On Windows such programs write C:/a/b.c, c:\a\b.c and
// mixtures of both. Elsewhere they write where a file really is, when a link is on the way to its
// project: see KnownAs.
func Native(p string) string { return nativeName(p) }

// onDisk spells the name of a file that may not be there yet as the disk spells what is there.
func onDisk(p string) string {
	rest := ""
	for d := p; ; {
		if name, ok := diskName(d); ok {
			return filepath.Join(name, rest)
		}
		up := filepath.Dir(d)
		if up == d {
			return p
		}
		d, rest = up, filepath.Join(filepath.Base(d), rest)
	}
}

// underHome returns what a name that begins with the sign of the home folder says after it.
func underHome(target string) (rest string, ok bool) {
	if !strings.HasPrefix(target, "~") || len(target) > 1 && !os.IsPathSeparator(target[1]) {
		return "", false
	}
	return strings.TrimLeft(target[1:], `/`+string(filepath.Separator)), true
}

// SameFile reports whether two names are of one file that is there, and differ in small and capital
// letters only: where the disk does not tell these apart, to give a file the other name is not to
// put it over another file.
func SameFile(a, b string) bool {
	if a == b || !strings.EqualFold(a, b) {
		return false
	}
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}
