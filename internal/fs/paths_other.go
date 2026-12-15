//go:build !windows

package fs

func sameName(a, b string) bool { return a == b }

func nativeName(p string) string { return p }

// diskName returns the name of a file as it is given: here a file has no other ones.
func diskName(p string) (string, bool) { return p, true }
