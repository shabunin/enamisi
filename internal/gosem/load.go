package gosem

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"go/version"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// parsedFile is one parsed Go file. It is immutable once stored.
type parsedFile struct {
	path     string
	stamp    string
	src      []byte    // kept for project files only
	file     *ast.File // nil once dropped: external files after their package was checked
	tok      *token.File
	name     string // package name, "" if the package clause is unreadable
	imports  []string
	test     bool
	match    bool // takes part in a build for this platform
	errs     scanner.ErrorList
	external bool
}

// retired is a token.File of a parse that was replaced. Results computed from the old parse may
// still be read for a moment, so it is removed from the file set only after a while.
type retired struct {
	tok  *token.File
	when time.Time
}

var (
	retireMu   sync.Mutex
	retireList = map[*Engine][]retired{}
)

func (e *Engine) retire(tok *token.File) {
	if tok == nil {
		return
	}
	now := time.Now()
	retireMu.Lock()
	retireList[e] = append(retireList[e], retired{tok, now})
	for eng, list := range retireList {
		keep := list[:0]
		for _, r := range list {
			if now.Sub(r.when) > 30*time.Second {
				eng.fset.RemoveFile(r.tok)
			} else {
				keep = append(keep, r)
			}
		}
		if len(keep) == 0 {
			delete(retireList, eng)
		} else {
			retireList[eng] = keep
		}
	}
	retireMu.Unlock()
}

// Close releases any retired token.File references held in the global retirement queue so an
// evicted or closed Engine can be garbage-collected immediately.
func (e *Engine) Close() {
	if e == nil {
		return
	}
	retireMu.Lock()
	for _, r := range retireList[e] {
		e.fset.RemoveFile(r.tok)
	}
	delete(retireList, e)
	retireMu.Unlock()
}

// parse returns the parsed file at path as of this snapshot, from the cache when its content is
// unchanged. With needAST it parses again a file whose syntax tree was dropped.
func (s *Snapshot) parse(path string, external, needAST bool) *parsedFile {
	e := s.e
	stamp := ""
	if ov, ok := s.ov[path]; ok {
		stamp = ov.stamp
	} else if external {
		stamp = "x"
	} else {
		st, err := os.Stat(path)
		if err != nil {
			e.mu.Lock()
			old := e.files[path]
			delete(e.files, path)
			delete(e.diags, path)
			delete(e.docs, path)
			e.mu.Unlock()
			if old != nil {
				e.retire(old.tok)
			}
			return nil
		}
		stamp = fmt.Sprintf("%d.%d", st.Size(), st.ModTime().UnixNano())
	}
	e.mu.Lock()
	pf := e.files[path]
	e.mu.Unlock()
	if pf != nil && pf.stamp == stamp && (pf.file != nil || !needAST) {
		return pf
	}
	src, err := s.read(path)
	if err != nil {
		return nil
	}
	npf := e.parseSource(path, src, external)
	npf.stamp = stamp

	e.mu.Lock()
	cur := e.files[path]
	if cur != nil && cur.stamp == stamp && cur.file != nil {
		e.mu.Unlock()
		e.fset.RemoveFile(npf.tok) // someone else parsed the same content meanwhile
		return cur
	}
	e.files[path] = npf
	e.mu.Unlock()
	if cur != nil {
		e.retire(cur.tok)
	}
	return npf
}

// parseSource parses src without touching the cache.
func (e *Engine) parseSource(path string, src []byte, external bool) *parsedFile {
	// With AllErrors the parser goes on to the end of a file. Without it, it gives the whole file
	// up after ten errors, package clause and all, and a line that is being typed can make that
	// many: the file would then be no part of its package.
	mode := parser.SkipObjectResolution | parser.AllErrors
	if !external {
		mode |= parser.ParseComments
	}
	f, perr := parser.ParseFile(e.fset, path, src, mode)
	pf := &parsedFile{path: path, external: external, test: strings.HasSuffix(path, "_test.go")}
	if f != nil {
		pf.file = f
		pf.tok = e.fset.File(f.FileStart)
		if f.Name != nil {
			pf.name = f.Name.Name
		}
		for _, spec := range f.Imports {
			if spec.Path == nil {
				continue
			}
			if p, err := strconv.Unquote(spec.Path.Value); err == nil && p != "" {
				pf.imports = append(pf.imports, p)
			}
		}
	}
	if el, ok := perr.(scanner.ErrorList); ok {
		pf.errs = el
	}
	pf.match = e.matchFile(path, src)
	if !external {
		pf.src = src
	}
	return pf
}

// matchFile reports whether the file is built on this platform: GOOS/GOARCH name suffixes and
// //go:build lines.
func (e *Engine) matchFile(path string, src []byte) bool {
	ctxt := e.env().ctxt
	ctxt.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
	ok, err := ctxt.MatchFile(filepath.Dir(path), filepath.Base(path))
	return err != nil || ok
}

// dirList is the Go files of one directory.
type dirList struct {
	dir       string
	files     []*parsedFile // by name; includes files excluded by build constraints
	diskGen   uint64
	ovStamp   string
	ovNames   string // the files of ovStamp, without what is in them
	withTests bool
	external  bool
}

// listDir parses the Go files of dir. Test files of external packages are left out unless asked for.
func (s *Snapshot) listDir(dir string, wantTests bool) *dirList {
	e := s.e
	external := e.isExternal(dir)
	if !external {
		wantTests = true
	}
	ovStamp := s.dirOverlayStamp(dir)
	e.mu.Lock()
	l := e.lists[dir]
	gen := e.diskGen
	e.mu.Unlock()
	if l != nil && (l.withTests || !wantTests) && (external || (l.diskGen == gen && l.ovStamp == ovStamp)) {
		return l
	}
	// A key typed in an unsaved buffer changes only that buffer: the directory is as it was
	// (nothing on disk is known to have changed), and its other files too. They are not
	// listed and looked at on disk again for each key, only the buffers are parsed anew.
	ovNames := s.dirOverlayNames(dir)
	if l != nil && (l.withTests || !wantTests) && !external && l.diskGen == gen && l.ovNames == ovNames {
		nl := &dirList{dir: dir, diskGen: gen, ovStamp: ovStamp, ovNames: ovNames, withTests: l.withTests, external: false}
		for _, pf := range l.files {
			if _, ok := s.ov[pf.path]; ok {
				pf = s.parse(pf.path, false, true)
			}
			if pf != nil {
				nl.files = append(nl.files, pf)
			}
		}
		e.mu.Lock()
		e.lists[dir] = nl
		e.mu.Unlock()
		return nl
	}

	seen := map[string]bool{}
	var paths []string
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, ent := range entries {
			name := ent.Name()
			if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
				continue
			}
			if !wantTests && strings.HasSuffix(name, "_test.go") {
				continue
			}
			p := filepath.Join(dir, name)
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, p := range s.byDir[dir] {
		if !seen[p] {
			paths = append(paths, p) // a new, unsaved file
		}
	}
	if len(paths) == 0 && err != nil {
		return nil
	}
	sort.Strings(paths)

	parsed := make([]*parsedFile, len(paths))
	if external && len(paths) > 2 {
		var wg sync.WaitGroup
		for i, p := range paths {
			wg.Add(1)
			parseSem <- struct{}{}
			go func() {
				defer func() { <-parseSem; wg.Done() }()
				parsed[i] = s.parse(p, true, true)
			}()
		}
		wg.Wait()
	} else {
		for i, p := range paths {
			parsed[i] = s.parse(p, external, true)
		}
	}
	nl := &dirList{dir: dir, diskGen: gen, ovStamp: ovStamp, ovNames: ovNames, withTests: wantTests, external: external}
	for _, pf := range parsed {
		if pf != nil {
			nl.files = append(nl.files, pf)
		}
	}
	e.mu.Lock()
	e.lists[dir] = nl
	e.mu.Unlock()
	return nl
}

var parseSem = make(chan struct{}, max(2, runtime.GOMAXPROCS(0)))

// dropSyntax forgets the syntax trees of an external directory once its package is checked;
// positions stay valid, and a file is parsed again if someone opens it.
func (e *Engine) dropSyntax(l *dirList) {
	nl := *l
	nl.files = make([]*parsedFile, len(l.files))
	e.mu.Lock()
	for i, pf := range l.files {
		c := *pf
		c.file = nil
		nl.files[i] = &c
		if cur := e.files[pf.path]; cur == pf {
			e.files[pf.path] = &c
		}
	}
	if e.lists[l.dir] == l {
		e.lists[l.dir] = &nl
	}
	e.mu.Unlock()
}

// variant says which files of a directory make up a package.
type variant int

const (
	vPlain variant = iota // the package as importers see it
	vTest                 // the package together with its in-package tests
	vXTest                // the external test package (name_test)
)

// baseName returns the package name most non-test files of the directory declare.
func (l *dirList) baseName() string {
	count := map[string]int{}
	best := ""
	for _, pf := range l.files {
		if pf.test || !pf.match || pf.name == "" {
			continue
		}
		count[pf.name]++
		if best == "" || count[pf.name] > count[best] {
			best = pf.name
		}
	}
	if best != "" {
		return best
	}
	for _, pf := range l.files {
		if pf.match && pf.name != "" {
			return strings.TrimSuffix(pf.name, "_test")
		}
	}
	return ""
}

func (l *dirList) hasNonTest(name string) bool {
	for _, pf := range l.files {
		if !pf.test && pf.match && pf.name == name {
			return true
		}
	}
	return false
}

// pick returns the files of the package called name in variant v.
func (l *dirList) pick(name string, v variant) []*parsedFile {
	var out []*parsedFile
	for _, pf := range l.files {
		if !pf.match || pf.name == "" {
			continue
		}
		switch v {
		case vPlain:
			if !pf.test && pf.name == name {
				out = append(out, pf)
			}
		case vTest:
			if pf.name == name {
				out = append(out, pf)
			}
		case vXTest:
			if pf.test && pf.name == name+"_test" {
				out = append(out, pf)
			}
		}
	}
	return out
}

func filesStamp(files []*parsedFile) string {
	var b strings.Builder
	for _, pf := range files {
		b.WriteString(filepath.Base(pf.path))
		b.WriteByte('=')
		b.WriteString(pf.stamp)
		if pf.tok != nil {
			fmt.Fprintf(&b, "@%d", pf.tok.Base())
		}
		b.WriteByte(';')
	}
	return b.String()
}

func importsOf(files []*parsedFile) []string {
	seen := map[string]bool{}
	var out []string
	for _, pf := range files {
		for _, p := range pf.imports {
			if p == "C" || p == "unsafe" || seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// declPkg is a package as its importers see it: type-checked without function bodies.
type declPkg struct {
	key      string
	dir      string
	path     string
	variant  variant
	stamp    string
	deps     map[string]*declPkg // by import path; nil where the import could not be loaded
	types    *types.Package
	external bool
	nerrs    int
}

func sameDeps(a, b map[string]*declPkg) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

type mapImporter map[string]*declPkg

func (m mapImporter) Import(path string) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	if d := m[path]; d != nil && d.types != nil {
		return d.types, nil
	}
	return nil, fmt.Errorf("could not import %s", path)
}

// buildState is one walk over the import graph.
type buildState struct {
	s        *Snapshot
	block    bool
	visiting map[string]bool
	done     map[string]*declPkg
}

func (s *Snapshot) newBuild(block bool) *buildState {
	return &buildState{s: s, block: block, visiting: map[string]bool{}, done: map[string]*declPkg{}}
}

func (e *Engine) goVersionFor(dir string) string {
	if m := e.moduleAt(e.moduleRootOf(dir)); m != nil && m.goVersion != "" {
		if v := "go" + m.goVersion; version.IsValid(v) {
			return v
		}
	}
	return ""
}

// ensureDecl returns the declaration package of dir, checking it and what it imports if they are
// not cached or have changed. e.buildMu must be held.
func (st *buildState) ensureDecl(dir string, v variant, ctx *resCtx) (*declPkg, error) {
	e := st.s.e
	external := e.isExternal(dir)
	key := dir
	switch {
	case !external:
		key = fmt.Sprintf("%s|%d", dir, v)
		ctx = e.ctxFor(dir)
	case !e.isStd(dir):
		key = dir + "|" + ctx.key
	}
	if d, ok := st.done[key]; ok {
		if d == nil {
			return nil, errNotFound
		}
		return d, nil
	}
	e.mu.Lock()
	cached := e.decls[key]
	e.mu.Unlock()
	if cached != nil && external {
		st.done[key] = cached
		return cached, nil
	}
	if external && !st.block {
		return nil, ErrNotReady
	}
	if st.visiting[key] {
		return nil, fmt.Errorf("import cycle through %s", dir)
	}
	st.visiting[key] = true
	defer delete(st.visiting, key)

	list := st.s.listDir(dir, false)
	if list == nil {
		st.done[key] = nil
		return nil, errNotFound
	}
	name := list.baseName()
	files := list.pick(name, v)
	if len(files) == 0 {
		st.done[key] = nil
		return nil, fmt.Errorf("no Go files in %s", dir)
	}
	deps, err := st.ensureImports(files, dir, ctx, nil)
	if err != nil {
		return nil, err
	}
	stamp := filesStamp(files)
	if cached != nil && cached.stamp == stamp && sameDeps(cached.deps, deps) {
		st.done[key] = cached
		return cached, nil
	}

	d := &declPkg{key: key, dir: dir, path: e.importPathOf(dir), variant: v, stamp: stamp, deps: deps, external: external}
	asts := make([]*ast.File, 0, len(files))
	for _, pf := range files {
		if pf.file == nil {
			pf = st.s.parse(pf.path, external, true)
		}
		if pf != nil && pf.file != nil {
			asts = append(asts, pf.file)
		}
	}
	conf := types.Config{
		Importer:         mapImporter(deps),
		IgnoreFuncBodies: true,
		FakeImportC:      true,
		Error:            func(error) { d.nerrs++ },
	}
	if !external {
		conf.GoVersion = e.goVersionFor(dir)
	}
	d.types, _ = conf.Check(d.path, e.fset, asts, nil)
	if d.types == nil {
		st.done[key] = nil
		return nil, fmt.Errorf("cannot check %s", dir)
	}
	e.mu.Lock()
	e.decls[key] = d
	e.mu.Unlock()
	if external {
		e.dropSyntax(list)
	}
	st.done[key] = d
	return d, nil
}

// ensureImports loads what files import. self, when set, maps an import path to a directory and
// variant that replace the usual ones (a test package importing the package it tests).
func (st *buildState) ensureImports(files []*parsedFile, dir string, ctx *resCtx, self map[string]variant) (map[string]*declPkg, error) {
	e := st.s.e
	deps := make(map[string]*declPkg)
	for _, imp := range importsOf(files) {
		if v, ok := self[imp]; ok {
			dep, err := st.ensureDecl(dir, v, ctx)
			if err == ErrNotReady {
				return nil, err
			}
			deps[imp] = dep
			continue
		}
		depDir, err := e.resolveImport(imp, dir, ctx, st.block)
		if err == ErrNotReady {
			return nil, err
		}
		if err != nil || depDir == dir {
			deps[imp] = nil
			continue
		}
		dep, err := st.ensureDecl(depDir, vPlain, ctx)
		if err == ErrNotReady {
			return nil, err
		}
		deps[imp] = dep // nil when it could not be loaded
	}
	return deps, nil
}

// --- Views ---

type viewKind int

const (
	viewFile   viewKind = iota // the bodies of one file; other files contribute declarations
	viewCursor                 // only the function around an offset
	viewFull                   // every body of the package
)

// View is a type-checked package with full type information for some of its function bodies.
type View struct {
	e       *Engine
	key     string
	seq     uint64
	stamp   string
	deps    map[string]*declPkg
	dir     string
	path    string
	variant variant
	kind    viewKind

	Pkg  *types.Package
	Info *types.Info

	files  []*parsedFile        // the files of the package
	syntax map[string]*ast.File // path -> what was checked (function bodies may be stripped)
	bodies map[string]bool      // files whose bodies were checked
	errs   []types.Error
	broken bool // an import could not be loaded, so some errors are consequences of that
}

// file returns the parsed file of the view at path.
func (v *View) file(path string) *parsedFile {
	for _, pf := range v.files {
		if pf.path == path {
			return pf
		}
	}
	return nil
}

func newInfo() *types.Info {
	return &types.Info{
		Types:        make(map[ast.Expr]types.TypeAndValue),
		Defs:         make(map[*ast.Ident]types.Object),
		Uses:         make(map[*ast.Ident]types.Object),
		Implicits:    make(map[ast.Node]types.Object),
		Selections:   make(map[*ast.SelectorExpr]*types.Selection),
		Scopes:       make(map[ast.Node]*types.Scope),
		Instances:    make(map[*ast.Ident]types.Instance),
		FileVersions: make(map[*ast.File]string),
	}
}

// stripBodies returns a shallow copy of f without the function bodies that keep rejects.
func stripBodies(f *ast.File, keep func(*ast.FuncDecl) bool) *ast.File {
	c := *f
	c.Decls = make([]ast.Decl, len(f.Decls))
	for i, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil && (keep == nil || !keep(fn)) {
			fc := *fn
			fc.Body = nil
			c.Decls[i] = &fc
			continue
		}
		c.Decls[i] = d
	}
	return &c
}

// viewReq says which view is wanted.
type viewReq struct {
	kind     viewKind
	file     string      // for viewFile and viewCursor
	offset   int         // for viewCursor
	override *parsedFile // replaces file's content; such views are not cached
	dir      string      // for viewFull
	variant  variant     // for viewFull
}

const maxViews = 32

// prepared is what a view would be built from; it is cheap to compute and tells whether a cached
// result is still good.
type prepared struct {
	req   viewReq
	dir   string
	key   string
	stamp string
	files []*parsedFile
	v     variant
	deps  map[string]*declPkg
}

// prepare chooses the files of a view and loads what they import. Without block it fails with
// ErrNotReady rather than wait for another build or load external packages.
func (s *Snapshot) prepare(req viewReq, block bool) (*prepared, error) {
	e := s.e
	dir := req.dir
	if req.file != "" {
		dir = filepath.Dir(req.file)
	}
	if !e.lockBuild(block) {
		return nil, ErrNotReady
	}
	files, v, deps, err := s.viewFiles(req, dir, block)
	e.unlockBuild()
	if err != nil {
		return nil, err
	}
	p := &prepared{req: req, dir: dir, files: files, v: v, deps: deps, stamp: filesStamp(files)}
	switch req.kind {
	case viewFile:
		p.key = "f|" + req.file
	case viewCursor:
		p.key = "c|" + req.file
		p.stamp += fmt.Sprintf("@%d", cursorFuncStart(files, req.file, req.offset))
	case viewFull:
		p.key = fmt.Sprintf("p|%s|%d", dir, v)
	}
	return p, nil
}

// view builds or reuses a view.
func (s *Snapshot) view(req viewReq, block bool) (*View, error) {
	p, err := s.prepare(req, block)
	if err != nil {
		return nil, err
	}
	return s.build(p)
}

func (s *Snapshot) build(p *prepared) (*View, error) {
	e := s.e
	req, dir, files, deps, key, stamp, v := p.req, p.dir, p.files, p.deps, p.key, p.stamp, p.v
	if req.override == nil {
		e.mu.Lock()
		cached := e.views[key]
		e.mu.Unlock()
		if cached != nil && cached.stamp == stamp && sameDeps(cached.deps, deps) {
			return cached, nil
		}
	}

	view := &View{
		e: e, key: key, stamp: stamp, deps: deps, dir: dir, variant: v, kind: req.kind,
		files: files, syntax: make(map[string]*ast.File), bodies: make(map[string]bool),
		Info: newInfo(),
	}
	view.path = e.importPathOf(dir)
	if v == vXTest {
		view.path += "_test"
	}
	for _, d := range deps {
		if d == nil {
			view.broken = true
		}
	}
	var asts []*ast.File
	for i, pf := range files {
		if pf.file == nil {
			if pf = s.parse(pf.path, pf.external, true); pf == nil || pf.file == nil {
				continue
			}
			files[i] = pf
		}
		if len(pf.errs) > 0 && pf.path != req.file {
			view.broken = true // a sibling with a syntax error may be missing declarations
		}
		f := pf.file
		switch {
		case req.kind == viewFull:
			view.bodies[pf.path] = true
		case pf.path != req.file:
			f = stripBodies(f, nil)
		case req.kind == viewCursor:
			pos := token.Pos(pf.tok.Base() + clamp(req.offset, 0, pf.tok.Size()))
			f = stripBodies(f, func(fn *ast.FuncDecl) bool { return fn.Pos() <= pos && pos <= fn.End() })
		default:
			view.bodies[pf.path] = true
		}
		view.syntax[pf.path] = f
		asts = append(asts, f)
	}
	conf := types.Config{
		Importer:    mapImporter(deps),
		FakeImportC: true,
		GoVersion:   e.goVersionFor(dir),
		Error: func(err error) {
			if te, ok := err.(types.Error); ok {
				view.errs = append(view.errs, te)
			}
		},
	}
	if e.isExternal(dir) {
		conf.GoVersion = ""
	}
	view.Pkg, _ = conf.Check(view.path, e.fset, asts, view.Info)
	if view.Pkg == nil {
		return nil, fmt.Errorf("cannot check %s", dir)
	}
	if req.override == nil {
		e.mu.Lock()
		e.viewSeq++
		view.seq = e.viewSeq
		e.views[key] = view
		if len(e.views) > maxViews {
			oldest := ""
			for k, c := range e.views {
				if oldest == "" || c.seq < e.views[oldest].seq {
					oldest = k
				}
			}
			delete(e.views, oldest)
		}
		e.mu.Unlock()
	}
	return view, nil
}

// viewFiles chooses the files of a view and loads what they import. e.buildMu must be held.
func (s *Snapshot) viewFiles(req viewReq, dir string, block bool) (files []*parsedFile, v variant, deps map[string]*declPkg, err error) {
	e := s.e
	list := s.listDir(dir, true)
	if list == nil {
		return nil, 0, nil, fmt.Errorf("cannot read %s", dir)
	}
	base := list.baseName()
	v = req.variant
	if req.file != "" {
		var pf *parsedFile
		for _, c := range list.files {
			if c.path == req.file {
				pf = c
			}
		}
		if req.override != nil {
			pf = req.override
		}
		if pf == nil || pf.name == "" {
			return nil, 0, nil, fmt.Errorf("%s is not a Go file of a package", filepath.Base(req.file))
		}
		switch {
		case !pf.match:
			files = []*parsedFile{pf} // excluded by build constraints: on its own
		case pf.test && strings.HasSuffix(pf.name, "_test") && !list.hasNonTest(pf.name):
			v = vXTest
			base = strings.TrimSuffix(pf.name, "_test")
			files = list.pick(base, vXTest)
		case pf.test:
			v, base = vTest, pf.name
			files = list.pick(base, vTest)
		default:
			v, base = vPlain, pf.name
			files = list.pick(base, vPlain)
		}
		if req.override != nil {
			for i, c := range files {
				if c.path == req.file {
					files = append([]*parsedFile(nil), files...)
					files[i] = req.override
				}
			}
		}
	} else {
		files = list.pick(base, v)
	}
	if len(files) == 0 {
		return nil, 0, nil, fmt.Errorf("no Go files in %s", dir)
	}
	var self map[string]variant
	if v == vXTest {
		// The package under test, with what its in-package tests export for this purpose.
		self = map[string]variant{e.importPathOf(dir): vTest}
	}
	st := s.newBuild(block)
	deps, err = st.ensureImports(files, dir, e.ctxFor(dir), self)
	return files, v, deps, err
}

// cursorFuncStart identifies the function declaration around offset, so that a cursor view is
// reused while the cursor stays in it.
func cursorFuncStart(files []*parsedFile, file string, offset int) int {
	for _, pf := range files {
		if pf.path != file || pf.file == nil || pf.tok == nil {
			continue
		}
		pos := token.Pos(pf.tok.Base() + clamp(offset, 0, pf.tok.Size()))
		for _, d := range pf.file.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Pos() <= pos && pos <= fn.End() {
				return pf.tok.Offset(fn.Pos())
			}
		}
	}
	return -1
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// fileView returns the view used for queries about file: its bodies checked against the
// declarations of the rest of its package.
func (s *Snapshot) fileView(file string, block bool) (*View, *parsedFile, error) {
	file = filepath.Clean(file)
	v, err := s.view(viewReq{kind: viewFile, file: file}, block)
	if err != nil {
		return nil, nil, err
	}
	pf := v.file(file)
	if pf == nil || pf.file == nil || pf.tok == nil {
		return nil, nil, fmt.Errorf("%s is not part of its package on this platform", filepath.Base(file))
	}
	return v, pf, nil
}

// packageViews returns the views that together hold every file of dir with all bodies: the
// package with its in-package tests, and the external test package if there is one.
func (s *Snapshot) packageViews(dir string, block bool) []*View {
	var out []*View
	for _, v := range []variant{vTest, vXTest} {
		if view, err := s.view(viewReq{kind: viewFull, dir: dir, variant: v}, block); err == nil {
			out = append(out, view)
		}
	}
	return out
}

// Warm loads everything the package of file depends on. It may take a second or two the first
// time a project is opened, and is meant to be called off the UI thread.
func (s *Snapshot) Warm(file string) error {
	_, _, err := s.fileView(file, true)
	return err
}
