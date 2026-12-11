package analysis

import (
	"os"
	"path/filepath"
	"strings"

	"charm-ide/internal/fs"
)

// DocScanProgress reports real-time progress while indexing Go stdlib, Python stdlib, or C headers.
type DocScanProgress struct {
	Stage        string // "go", "python", "c"
	Label        string // human label e.g. "Go stdlib", "Python 3 stdlib", "C system headers"
	Current      int
	Total        int
	Item         string // current package / module / header
	SymbolsSoFar int
	Done         bool
}

// DocProgressFunc receives live progress updates during a real documentation scan.
type DocProgressFunc func(DocScanProgress)

// DocCacheItemStatus describes whether a single language's real documentation cache is available and cached on disk.
type DocCacheItemStatus struct {
	Key       string // "go", "python", "c"
	Label     string
	Available bool
	Cached    bool
	CachePath string
}

// DocCacheSummary summarizes all language doc caches for first-start detection.
type DocCacheSummary struct {
	Items []DocCacheItemStatus
}

// MissingAvailable returns the language caches whose real toolchain is installed on this host
// but whose on-disk gob cache has not been scanned yet.
func (s DocCacheSummary) MissingAvailable() []DocCacheItemStatus {
	var out []DocCacheItemStatus
	for _, it := range s.Items {
		if it.Available && !it.Cached {
			out = append(out, it)
		}
	}
	return out
}

// AnyAvailable reports whether at least one supported toolchain/docs source is installed on this machine.
func (s DocCacheSummary) AnyAvailable() bool {
	for _, it := range s.Items {
		if it.Available {
			return true
		}
	}
	return false
}

func fileExistsNonEmpty(p string) bool {
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// InspectDocCaches checks which native documentation sources (Go GOROOT/src, Python 3, C /usr/include)
// are installed on the current host and whether their persistent gob caches already exist.
func InspectDocCaches(fsys fs.FileSystem) DocCacheSummary {
	goRootSrc := GoRootSrcDir(fsys)
	goAvail := goRootSrc != "" && fsys != nil && fsys.IsDir(goRootSrc)
	goCache := StdlibCachePath()

	pyAvail := ResolveNativeTool("python3") != ""
	pyCache := nativeCachePath("python-docs.gob")

	cAvail := cIncludeFingerprint() != ""
	cCache := nativeCachePath("c-headers.gob")

	return DocCacheSummary{
		Items: []DocCacheItemStatus{
			{
				Key:       "go",
				Label:     "Go stdlib",
				Available: goAvail,
				Cached:    fileExistsNonEmpty(goCache),
				CachePath: goCache,
			},
			{
				Key:       "python",
				Label:     "Python 3 stdlib",
				Available: pyAvail,
				Cached:    fileExistsNonEmpty(pyCache),
				CachePath: pyCache,
			},
			{
				Key:       "c",
				Label:     "C system headers",
				Available: cAvail,
				Cached:    fileExistsNonEmpty(cCache),
				CachePath: cCache,
			},
		},
	}
}

func docPromptDismissedMarkerPath() string {
	if custom := strings.TrimSpace(os.Getenv("CHARM_IDE_DOC_PROMPT_MARKER")); custom != "" {
		return custom
	}
	return nativeCachePath("doc-prompt-dismissed")
}

// IsDocPromptDismissed reports whether the user previously chose "Don't ask again" for the first-start doc scan prompt.
func IsDocPromptDismissed() bool {
	_, err := os.Stat(docPromptDismissedMarkerPath())
	return err == nil
}

// SetDocPromptDismissed persists (or clears) the "Don't ask again" choice for the first-start doc scan prompt.
func SetDocPromptDismissed(dismissed bool) error {
	p := docPromptDismissedMarkerPath()
	if !dismissed {
		err := os.Remove(p)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte("dismissed\n"), 0o644)
}
