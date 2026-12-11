package analysis

import (
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"charm-ide/internal/fs"
)

// Workspace remembers what was derived from each file of a project: its symbols, its run
// targets and the words it contains. A scan re-reads only the files that changed since the last
// one, and the facts are kept on disk so that opening a project again does not parse it again.
type Workspace struct {
	root string

	mu     sync.Mutex
	facts  map[string]*fileFacts
	loaded bool // the cache on disk was read
	dirty  bool // facts differ from the cache on disk
}

// fileFacts is what one file says on its own, for the content that Stamp identifies.
type fileFacts struct {
	Stamp   string
	Symbols []Symbol
	Targets []RunTarget
	Words   []uint64 // sorted hashes of the identifiers in the file

	lint    []Diagnostic // AnalyzeFile of the file; not stored on disk
	hasLint bool
}

var (
	workspaceMu sync.Mutex
	workspaces  = map[string]*Workspace{}
)

// WorkspaceFor returns the fact store of the project at root.
func WorkspaceFor(root string) *Workspace {
	if abs, err := filepath.Abs(root); err == nil && root != "" {
		root = abs
	}
	workspaceMu.Lock()
	defer workspaceMu.Unlock()
	w := workspaces[root]
	if w == nil {
		w = &Workspace{root: root, facts: make(map[string]*fileFacts)}
		workspaces[root] = w
	}
	return w
}

// ScanResult is the outcome of Workspace.Scan.
type ScanResult struct {
	Index   *ProjectIndex
	Targets map[string][]RunTarget
	// Lint holds the single-file diagnostics (AnalyzeFile) of every analyzed file; nil unless asked for.
	Lint map[string][]Diagnostic
	// Parsed is how many files had to be read and parsed; the rest were unchanged.
	Parsed int
}

// diskStamp identifies the content of a file on disk without reading it.
func diskStamp(fsys fs.FileSystem, p string) (string, bool) {
	if !fsys.IsOS() {
		return "", false
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return "", false
	}
	return fmt.Sprintf("d%d.%d", st.Size(), st.ModTime().UnixNano()), true
}

func contentStamp(src string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(src))
	return fmt.Sprintf("o%d.%x", len(src), h.Sum64())
}

// Scan brings the facts up to date with files, whose unsaved contents are in overrides, and
// returns the index built from them. With lint it also returns the single-file diagnostics.
// It may be called from any goroutine.
func (w *Workspace) Scan(fsys fs.FileSystem, files []string, overrides map[string]string, lint bool) ScanResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.loaded {
		w.loaded = true
		w.loadLocked(fsys)
	}

	res := ScanResult{
		Index:   EmptyIndex(fsys, w.root),
		Targets: make(map[string][]RunTarget),
	}
	res.Index.StdlibDocs = WarmStdlibDocs(fsys)
	if lint {
		res.Lint = make(map[string][]Diagnostic)
	}
	live := make(map[string]bool, len(files))
	idx := res.Index
	for _, fp := range files {
		source, http := IsSupportedSource(fp), IsHTTPFile(fp)
		if !source && !http {
			continue
		}
		live[fp] = true
		src, unsaved := overrides[fp]
		stamp, known := "", false
		if unsaved {
			stamp, known = contentStamp(src), true
		} else {
			stamp, known = diskStamp(fsys, fp)
		}
		f := w.facts[fp]
		if f == nil || !known || f.Stamp != stamp {
			if !unsaved {
				var err error
				if src, err = fsys.ReadFile(fp); err != nil {
					delete(w.facts, fp)
					continue
				}
				if !known {
					stamp = contentStamp(src)
				}
			}
			if f == nil || f.Stamp != stamp {
				f = &fileFacts{Stamp: stamp, Targets: FindRunTargets(fp, src), Words: wordHashes(src)}
				if source {
					f.Symbols = ExtractFileSymbols(fp, src)
				}
				w.facts[fp] = f
				w.dirty = true
				res.Parsed++
			}
		}
		if lint {
			// What a file says on its own is as good as the content it was computed from. (The
			// native checkers key their own caches by content in the same way.)
			if !f.hasLint {
				if !unsaved && src == "" {
					src, _ = fsys.ReadFile(fp)
				}
				f.lint, f.hasLint = AnalyzeFile(fp, src), true
			}
			res.Lint[fp] = f.lint
		}
		res.Targets[fp] = f.Targets
		if !source {
			continue
		}
		idx.FileCount++
		if len(f.Symbols) > 0 {
			idx.ByFile[fp] = f.Symbols
			idx.Symbols = append(idx.Symbols, f.Symbols...)
		}
	}
	for fp := range w.facts {
		if !live[fp] {
			delete(w.facts, fp)
			w.dirty = true
		}
	}
	for _, sym := range idx.Symbols {
		idx.ByName[sym.Name] = append(idx.ByName[sym.Name], sym)
		if sym.Receiver != "" {
			recv := strings.TrimPrefix(sym.Receiver, "*")
			idx.ByReceiver[recv] = append(idx.ByReceiver[recv], sym)
		}
	}
	sort.SliceStable(idx.Symbols, func(i, j int) bool {
		if idx.Symbols[i].Name != idx.Symbols[j].Name {
			return idx.Symbols[i].Name < idx.Symbols[j].Name
		}
		return idx.Symbols[i].FilePath < idx.Symbols[j].FilePath
	})
	return res
}

// --- The words of a file ---

func isWordByte(c byte) bool {
	return c == '_' || c >= 0x80 || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func hashWord(word string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(word); i++ {
		h ^= uint64(word[i])
		h *= 1099511628211
	}
	return h
}

// wordHashes returns the sorted hashes of the distinct identifiers of src.
func wordHashes(src string) []uint64 {
	seen := make(map[uint64]struct{}, 256)
	for i := 0; i < len(src); {
		if !isWordByte(src[i]) {
			i++
			continue
		}
		start := i
		for i < len(src) && isWordByte(src[i]) {
			i++
		}
		if c := src[start]; c >= '0' && c <= '9' {
			continue // a number
		}
		seen[hashWord(src[start:i])] = struct{}{}
	}
	out := make([]uint64, 0, len(seen))
	for h := range seen {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (f *fileFacts) hasWord(h uint64) bool {
	i := sort.Search(len(f.Words), func(i int) bool { return f.Words[i] >= h })
	return i < len(f.Words) && f.Words[i] == h
}

// HasWord reports whether the file on disk at path contains the identifier word. known is
// false when the file was not scanned, or changed since: then it has to be read.
func (w *Workspace) HasWord(fsys fs.FileSystem, path, word string) (has, known bool) {
	stamp, ok := diskStamp(fsys, path)
	if !ok {
		return false, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	f := w.facts[path]
	if f == nil || f.Stamp != stamp {
		return false, false
	}
	return f.hasWord(hashWord(word)), true
}

// FilesWithWord returns the scanned files that contain the identifier word, sorted. The answer
// is as of the last scan.
func (w *Workspace) FilesWithWord(word string) []string {
	h := hashWord(word)
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for fp, f := range w.facts {
		if f.hasWord(h) {
			out = append(out, fp)
		}
	}
	sort.Strings(out)
	return out
}

// --- The cache on disk ---

// indexCacheVersion changes when the stored facts change shape.
const indexCacheVersion = 1

type indexCacheFile struct {
	Version int
	Builder string // identifies the program that derived the facts
	Root    string
	Facts   map[string]*fileFacts
}

// indexCacheDir is where index caches are kept. CHARM_IDE_INDEX_CACHE_DIR names another place,
// or "off" for none.
var indexCacheDir = func() string {
	if dir := os.Getenv("CHARM_IDE_INDEX_CACHE_DIR"); dir != "" {
		if dir == "off" {
			return ""
		}
		return dir
	}
	// As for the other caches: XDG_CACHE_HOME wins on every platform, which also keeps tests
	// out of the user's own cache.
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" {
		return filepath.Join(xdg, "charm-ide", "index")
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		return ""
	}
	return filepath.Join(base, "charm-ide", "index")
}

var (
	builderOnce sync.Once
	builderID   string
)

// builderStamp identifies this build of the program, so facts derived by another build, whose
// parsers may differ, are not trusted.
func builderStamp() string {
	builderOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		if st, err := os.Stat(exe); err == nil {
			builderID = fmt.Sprintf("%d.%d", st.Size(), st.ModTime().UnixNano())
		}
	})
	return builderID
}

func (w *Workspace) cachePath() string {
	dir := indexCacheDir()
	if dir == "" || w.root == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(w.root))
	return filepath.Join(dir, hex.EncodeToString(sum[:12])+".gob")
}

func (w *Workspace) loadLocked(fsys fs.FileSystem) {
	p := w.cachePath()
	if p == "" || !fsys.IsOS() || builderStamp() == "" {
		return
	}
	f, err := os.Open(p)
	if err != nil {
		return
	}
	defer f.Close()
	var c indexCacheFile
	if err := gob.NewDecoder(f).Decode(&c); err != nil {
		return
	}
	if c.Version != indexCacheVersion || c.Builder != builderStamp() || c.Root != w.root || c.Facts == nil {
		return
	}
	for fp, facts := range c.Facts {
		if facts != nil && strings.HasPrefix(facts.Stamp, "d") {
			if _, ok := w.facts[fp]; !ok {
				w.facts[fp] = facts
			}
		}
	}
}

// Save stores the facts on disk if they changed since they were loaded or last saved. Facts
// about unsaved content are left out. It is safe to call from any goroutine.
func (w *Workspace) Save(fsys fs.FileSystem) error {
	p := w.cachePath()
	if p == "" || !fsys.IsOS() || builderStamp() == "" {
		return nil
	}
	w.mu.Lock()
	if !w.dirty {
		w.mu.Unlock()
		return nil
	}
	c := indexCacheFile{Version: indexCacheVersion, Builder: builderStamp(), Root: w.root, Facts: make(map[string]*fileFacts, len(w.facts))}
	for fp, facts := range w.facts {
		if strings.HasPrefix(facts.Stamp, "d") {
			c.Facts[fp] = facts
		}
	}
	w.dirty = false
	w.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), "index-*.tmp")
	if err != nil {
		return err
	}
	err = gob.NewEncoder(tmp).Encode(&c)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}
