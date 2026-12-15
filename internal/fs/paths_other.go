//go:build !windows

package fs

import (
	"path/filepath"
	"sync"
)

func sameName(a, b string) bool { return a == b }

// links has the folders of projects that the user came to over a link, by where they really are.
var links struct {
	sync.RWMutex
	given map[string]string
}

// KnownAs says that the user knows the folder of a project by this name. If a link is on the way to it,
// as /tmp is one to /private/tmp on macOS, then compilers, debuggers and language servers name its files
// otherwise: Native gives them the names that begin with this one.
func KnownAs(root string) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(root) {
		return
	}
	root = filepath.Clean(root)
	links.Lock()
	defer links.Unlock()
	if real == root {
		delete(links.given, real) // now it is this one that the user goes by
		return
	}
	if links.given == nil {
		links.given = make(map[string]string)
	}
	links.given[real] = root
}

// Real returns the name of a file of a project without the link that KnownAs was told of.
func Real(p string) string {
	links.RLock()
	defer links.RUnlock()
	best := ""
	out := p
	for real, given := range links.given {
		if rest, ok := below(given, p); ok && len(given) > len(best) {
			best, out = given, real+rest
		}
	}
	return out
}

func nativeName(p string) string {
	links.RLock()
	defer links.RUnlock()
	best := ""
	out := p
	for real, given := range links.given {
		if rest, ok := below(real, p); ok && len(real) > len(best) {
			best, out = real, given+rest
		}
	}
	return out
}

// below returns what follows the name of a folder in that of a file in it, or of itself.
func below(dir, p string) (rest string, ok bool) {
	if p == dir {
		return "", true
	}
	rest, ok = Inside(dir, p)
	return string(filepath.Separator) + rest, ok
}

// diskName returns the name of a file as it is given: here a file has no other ones.
func diskName(p string) (string, bool) { return p, true }
