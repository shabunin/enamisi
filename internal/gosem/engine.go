// Package gosem is CharmIDE's in-process Go semantic engine: it parses and type-checks Go
// packages from source and answers what a name refers to, what type an expression has, and where
// something is used. It runs no external service; the go command is only asked for its
// environment, and for a package directory when go.mod does not say where it is.
//
// The engine keeps three caches. Parsed files are keyed by path and content stamp. Declaration
// packages are the exported shape of a package (function bodies skipped) and are what importers
// see. Views add function bodies and full type information for one file or one package, and are
// what editor features query. Objects are compared by where they are declared (file and offset),
// so the same declaration is recognized across all of them.
package gosem

import (
	"errors"
	"fmt"
	"go/token"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrNotReady reports that a non-blocking request needs packages that are not loaded yet.
// Call Warm (off the UI thread) and ask again.
var ErrNotReady = errors.New("gosem: packages are still loading")

// Options configures an Engine.
type Options struct {
	Root   string // project root
	GOROOT string // overrides `go env GOROOT` when set
	// HasWord, when set, says whether the file on disk at path contains the identifier word,
	// from an index. known is false when the index cannot tell and the file must be read.
	HasWord func(path, word string) (has, known bool)
}

// Engine holds the caches for one project. All methods are safe for concurrent use.
type Engine struct {
	root string
	fset *token.FileSet

	envOnce sync.Once
	envOpt  Options
	envVal  *goEnv

	// buildMu serializes the checking of declaration packages, which recurses through imports.
	buildMu   sync.Mutex
	buildFrom atomic.Int64 // when buildMu was taken, in Unix nanoseconds

	mu       sync.Mutex
	diskGen  uint64 // bumped by Invalidate: files on disk may have changed
	files    map[string]*parsedFile
	lists    map[string]*dirList
	decls    map[string]*declPkg
	views    map[string]*View
	viewSeq  uint64
	mods     map[string]*goModule // by module root; nil when there is no usable go.mod
	modOf    map[string]string    // directory -> module root, "" for none
	modGen   uint64
	resolved map[string]string // context + import path -> directory, "" when not found
	notFound map[string]bool   // import paths the go command could not find either
	work     *workspace
	workGen  uint64
	wsDirs   []string
	wsGen    uint64
	wsValid  bool
	docs     map[string]*docFile
	diags    map[string]*diagEntry
	compl    *complCache
}

// New returns an engine for the project at root.
func New(opts Options) *Engine {
	root := opts.Root
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	return &Engine{
		root:     filepath.Clean(root),
		fset:     token.NewFileSet(),
		envOpt:   opts,
		diskGen:  1,
		files:    make(map[string]*parsedFile),
		lists:    make(map[string]*dirList),
		decls:    make(map[string]*declPkg),
		views:    make(map[string]*View),
		mods:     make(map[string]*goModule),
		modOf:    make(map[string]string),
		resolved: make(map[string]string),
		notFound: make(map[string]bool),
		docs:     make(map[string]*docFile),
		diags:    make(map[string]*diagEntry),
	}
}

// Invalidate tells the engine that files on disk may have changed. Cached results are
// revalidated against file sizes and modification times the next time they are needed.
func (e *Engine) Invalidate() {
	e.mu.Lock()
	e.diskGen++
	e.mu.Unlock()
}

// Snapshot is the project as of one moment: the files on disk plus the unsaved buffers given.
// Queries are made on a snapshot, so that concurrent requests with different buffer contents do
// not see each other's text.
type Snapshot struct {
	e     *Engine
	ov    map[string]overlay
	byDir map[string][]string
}

type overlay struct {
	src   string
	stamp string
}

// Snapshot returns a snapshot in which the files of overlays (absolute path -> content) replace
// what is on disk.
func (e *Engine) Snapshot(overlays map[string]string) *Snapshot {
	s := &Snapshot{e: e, ov: make(map[string]overlay, len(overlays)), byDir: make(map[string][]string)}
	for p, src := range overlays {
		isGo := strings.HasSuffix(p, ".go")
		if !isGo && !strings.HasSuffix(p, ".s") {
			continue
		}
		p = filepath.Clean(p)
		h := fnv.New64a()
		h.Write([]byte(src))
		s.ov[p] = overlay{src: src, stamp: fmt.Sprintf("o%d.%x", len(src), h.Sum64())}
		if isGo {
			dir := filepath.Dir(p)
			s.byDir[dir] = append(s.byDir[dir], p)
		}
	}
	for _, list := range s.byDir {
		sort.Strings(list)
	}
	return s
}

// dirOverlayStamp fingerprints the unsaved files of dir.
func (s *Snapshot) dirOverlayStamp(dir string) string {
	list := s.byDir[dir]
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	for _, p := range list {
		b.WriteString(filepath.Base(p))
		b.WriteByte('=')
		b.WriteString(s.ov[p].stamp)
		b.WriteByte(';')
	}
	return b.String()
}

// dirOverlayNames names the unsaved buffers of dir, as dirOverlayStamp does without their content.
func (s *Snapshot) dirOverlayNames(dir string) string {
	var b strings.Builder
	for _, p := range s.byDir[dir] {
		b.WriteString(filepath.Base(p))
		b.WriteByte(';')
	}
	return b.String()
}

// read returns the content of path in this snapshot.
func (s *Snapshot) read(path string) ([]byte, error) {
	if ov, ok := s.ov[path]; ok {
		return []byte(ov.src), nil
	}
	return os.ReadFile(path)
}

// Source returns the content of path in this snapshot, or "" if it cannot be read.
func (s *Snapshot) Source(path string) string {
	b, err := s.read(filepath.Clean(path))
	if err != nil {
		return ""
	}
	return string(b)
}

// Loc is a place in a file. Line and Col are 1-based; Col counts bytes.
type Loc struct {
	File string
	Line int
	Col  int
}

// Valid reports whether the location names a file.
func (l Loc) Valid() bool { return l.File != "" && l.Line > 0 }

func (e *Engine) loc(pos token.Pos) Loc {
	if !pos.IsValid() {
		return Loc{}
	}
	p := e.fset.Position(pos)
	return Loc{File: p.Filename, Line: p.Line, Col: p.Column}
}

// objKey identifies a declaration independently of which type-checking pass produced the object.
type objKey struct {
	file string
	off  int
}

func (e *Engine) keyOf(pos token.Pos) (objKey, bool) {
	if !pos.IsValid() {
		return objKey{}, false
	}
	p := e.fset.Position(pos)
	if p.Filename == "" {
		return objKey{}, false
	}
	return objKey{p.Filename, p.Offset}, true
}

// under reports whether path is dir or inside it.
func under(path, dir string) bool {
	if dir == "" {
		return false
	}
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// complCache remembers the candidates of the last completion, so that typing more of the same
// identifier only filters them again.
type complCache struct {
	file   string
	start  int
	before uint64
	after  uint64
	docMu  sync.Mutex
	cands  []candidate
}

// patience is how long a caller that must not wait still waits for a build that has just
// started: most builds only confirm that nothing changed.
const patience = 3 * time.Millisecond

// lockBuild takes buildMu. Without block it gives up, returning false, once the build that holds
// the lock has run for longer than patience.
func (e *Engine) lockBuild(block bool) bool {
	if block {
		e.buildMu.Lock()
	} else {
		for !e.buildMu.TryLock() {
			if from := e.buildFrom.Load(); from != 0 && time.Since(time.Unix(0, from)) > patience {
				return false
			}
			time.Sleep(100 * time.Microsecond)
		}
	}
	e.buildFrom.Store(time.Now().UnixNano())
	return true
}

func (e *Engine) unlockBuild() {
	e.buildFrom.Store(0)
	e.buildMu.Unlock()
}
