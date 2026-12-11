package analysis

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/token"
	"go/types"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"sync"

	"charm-ide/internal/fs"
	"charm-ide/internal/gosem"
)

// goFileMatchesBuild reports whether fp takes part in a build for the host platform, honoring
// GOOS/GOARCH file suffixes and //go:build lines. src is the (possibly unsaved) file content.
func goFileMatchesBuild(fp, src string) bool {
	ctxt := build.Default
	ctxt.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(src)), nil }
	ok, err := ctxt.MatchFile(path.Dir(fp), path.Base(fp))
	return err != nil || ok
}

func newPackageImporter(fsys fs.FileSystem, projectRoot, dir string, allowWarmSync bool) *packageTypeImporter {
	modPath, modRoot := findGoModModule(fsys, dir)
	return &packageTypeImporter{
		fsys:          fsys,
		projectRoot:   projectRoot,
		modPath:       modPath,
		modRoot:       modRoot,
		allowWarmSync: allowWarmSync,
		localPkgs:     make(map[string]*types.Package),
		localVisiting: make(map[string]bool),
		localBroken:   make(map[string]bool),
	}
}

// goDiagnostic converts a type-checker error, or returns false when it is a consequence of an
// import or sibling file that could not be loaded.
func goDiagnostic(te types.Error, pos token.Position, suppressUndefined bool) (Diagnostic, bool) {
	msg := strings.TrimSpace(te.Msg)
	if suppressUndefined && (strings.Contains(msg, "could not import") || strings.Contains(msg, "undefined:")) {
		return Diagnostic{}, false
	}
	return Diagnostic{
		Code:     classifyGoTypeError(msg),
		Severity: SevError,
		Message:  msg,
		FilePath: pos.Filename,
		Line:     max(1, pos.Line),
		Col:      max(1, pos.Column),
	}, true
}

// goSource is one parsed file of a package directory.
type goSource struct {
	path string
	file *ast.File
	test bool
}

// AnalyzeGoFiles type-checks every package that contains one of files and returns the errors by
// file. A package that did not change since it was last asked about costs nothing. Files whose
// packages depend on something that is not loaded yet are returned in notLoaded, for WarmGo.
func AnalyzeGoFiles(fsys fs.FileSystem, projectRoot string, files []string, overrides map[string]string) (map[string][]Diagnostic, []string) {
	out := make(map[string][]Diagnostic)
	byDir := make(map[string]string)
	want := make(map[string]bool, len(files))
	var dirs []string
	for _, fp := range files {
		want[fp] = true
		d := path.Dir(fp)
		if _, ok := byDir[d]; !ok {
			byDir[d] = fp
			dirs = append(dirs, d)
		}
	}
	sort.Strings(dirs)
	var notLoaded []string
	for _, dir := range dirs {
		snap := goSnapshot(fsys, projectRoot, byDir[dir], overrides[byDir[dir]], overrides)
		if snap == nil {
			continue
		}
		found, err := snap.PackageDiagnostics(dir, false)
		if err == gosem.ErrNotReady {
			notLoaded = append(notLoaded, byDir[dir])
			continue
		}
		for fp, list := range found {
			if want[fp] {
				out[fp] = append(out[fp], goTypeDiagnostics(list)...)
			}
		}
	}
	return out, notLoaded
}

// stripFuncBodies drops function bodies so that type-checking a sibling costs only its declarations.
func stripFuncBodies(f *ast.File) {
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			fn.Body = nil
		}
	}
}

// --- Cache of type-checked workspace packages (declarations only) ---

type localPkgEntry struct {
	stamp string
	pkg   *types.Package
	deps  map[string]*types.Package // workspace packages this one was checked against
}

var (
	localPkgMu    sync.Mutex
	localPkgCache = make(map[string]localPkgEntry) // key: directory
)

// dirStamp fingerprints the Go sources of dir by name, size, and modification time.
func dirStamp(fsys fs.FileSystem, dir string) (string, bool) {
	if fsys == nil || !fsys.IsOS() {
		return "", false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	var b strings.Builder
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return "", false
		}
		fmt.Fprintf(&b, "%s|%d|%d\n", e.Name(), fi.Size(), fi.ModTime().UnixNano())
	}
	return b.String(), true
}

// cachedLocalPackage returns the cached package for dir if neither it nor its workspace dependencies changed.
func (p *packageTypeImporter) cachedLocalPackage(dir, stamp string) (*types.Package, bool) {
	localPkgMu.Lock()
	e, ok := localPkgCache[dir]
	localPkgMu.Unlock()
	if !ok || e.stamp != stamp {
		return nil, false
	}
	for depPath, depPkg := range e.deps {
		if cur, err := p.Import(depPath); err != nil || cur != depPkg {
			return nil, false
		}
	}
	return e.pkg, true
}

func (p *packageTypeImporter) storeLocalPackage(dir, stamp string, pkg *types.Package) {
	deps := make(map[string]*types.Package)
	for _, imp := range pkg.Imports() {
		if p.isWorkspacePath(imp.Path()) {
			deps[imp.Path()] = imp
		}
	}
	localPkgMu.Lock()
	localPkgCache[dir] = localPkgEntry{stamp: stamp, pkg: pkg, deps: deps}
	localPkgMu.Unlock()
}

func (p *packageTypeImporter) isWorkspacePath(importPath string) bool {
	return p.modPath != "" && (importPath == p.modPath || strings.HasPrefix(importPath, p.modPath+"/"))
}
