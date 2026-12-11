package analysis

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"sync"

	"charm-ide/internal/fs"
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

// AnalyzeGoFiles type-checks every package that contains one of files, parsing and checking each
// package only once. Results are keyed by file; uncached imports are returned for warming.
func AnalyzeGoFiles(fsys fs.FileSystem, projectRoot string, files []string, overrides map[string]string) (map[string][]Diagnostic, []string) {
	out := make(map[string][]Diagnostic)
	byDir := make(map[string][]string)
	for _, fp := range files {
		byDir[path.Dir(fp)] = append(byDir[path.Dir(fp)], fp)
	}
	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	var missing []string
	importers := make(map[string]*packageTypeImporter) // one per module, so local packages are shared
	for _, dir := range dirs {
		fset := token.NewFileSet()
		byPkg := make(map[string][]goSource)
		parseBroken := false
		for _, fp := range byDir[dir] {
			src, ok := overrides[fp]
			if !ok || src == "" {
				var err error
				if src, err = fsys.ReadFile(fp); err != nil {
					continue
				}
			}
			if !goFileMatchesBuild(fp, src) {
				continue
			}
			f, err := parser.ParseFile(fset, fp, src, parser.SkipObjectResolution)
			if err != nil || f == nil || f.Name == nil {
				parseBroken = true
				continue
			}
			byPkg[f.Name.Name] = append(byPkg[f.Name.Name], goSource{fp, f, strings.HasSuffix(fp, "_test.go")})
		}
		_, modRoot := findGoModModule(fsys, dir)
		imp := importers[modRoot]
		if imp == nil {
			imp = newPackageImporter(fsys, projectRoot, dir, false)
			importers[modRoot] = imp
		}
		for name, srcs := range byPkg {
			var prod, all []*ast.File
			wantProd, wantTest := make(map[string]bool), make(map[string]bool)
			for _, s := range srcs {
				all = append(all, s.file)
				if s.test {
					wantTest[s.path] = true
				} else {
					prod = append(prod, s.file)
					wantProd[s.path] = true
				}
			}
			check := func(asts []*ast.File, want map[string]bool) {
				imp.hadBrokenImp = false
				var errs []types.Error
				conf := types.Config{Importer: imp, FakeImportC: true, Error: func(err error) {
					if te, ok := err.(types.Error); ok {
						errs = append(errs, te)
					}
				}}
				_, _ = conf.Check(name, fset, asts, nil)
				for _, te := range errs {
					pos := fset.Position(te.Pos)
					if !want[pos.Filename] {
						continue
					}
					if d, ok := goDiagnostic(te, pos, imp.hadBrokenImp || parseBroken); ok {
						out[pos.Filename] = append(out[pos.Filename], d)
					}
				}
			}
			if len(prod) > 0 {
				check(prod, wantProd)
			}
			if len(wantTest) > 0 {
				check(all, wantTest)
			}
		}
	}
	for _, imp := range importers {
		missing = append(missing, imp.missing...)
	}
	return out, missing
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
