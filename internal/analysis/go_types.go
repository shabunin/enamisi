package analysis

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"charm-ide/internal/fs"
	"charm-ide/internal/platform"
)

var (
	goTypeMu          sync.RWMutex
	goTypeLoadMu      sync.Mutex
	goTypeSharedFset  = token.NewFileSet()
	goTypeBaseImp     = importer.ForCompiler(goTypeSharedFset, "source", nil)
	goTypeCache       = make(map[string]*types.Package)
	goTypeFailed      = make(map[string]bool)
	goTypeWarmStarted bool
)

var defaultWarmStdlibPkgs = []string{
	"fmt", "os", "strings", "sync", "runtime", "testing",
	"errors", "io", "context", "time", "math", "sort",
	"bytes", "strconv", "path", "path/filepath", "regexp", "unicode",
}

// WarmGoStdlibTypes preloads common Go standard library packages into the in-process
// go/types importer cache so interactive keystroke type checking runs in microseconds.
func WarmGoStdlibTypes() {
	goTypeMu.Lock()
	if goTypeWarmStarted {
		goTypeMu.Unlock()
		return
	}
	goTypeWarmStarted = true
	goTypeMu.Unlock()

	WarmGoImportPaths(defaultWarmStdlibPkgs)
}

// WarmGoImportPaths loads the requested import paths into the shared go/types package cache.
func WarmGoImportPaths(imports []string) {
	if goTypeBaseImp == nil {
		return
	}
	for _, impPath := range imports {
		if impPath == "" || impPath == "C" || impPath == "unsafe" {
			continue
		}
		goTypeMu.RLock()
		_, cached := goTypeCache[impPath]
		failed := goTypeFailed[impPath]
		goTypeMu.RUnlock()
		if cached || failed {
			continue
		}

		goTypeLoadMu.Lock()
		pkg, err := goTypeBaseImp.Import(impPath)
		goTypeLoadMu.Unlock()

		goTypeMu.Lock()
		if err == nil && pkg != nil && pkg.Complete() {
			goTypeCache[impPath] = pkg
		} else {
			goTypeFailed[impPath] = true
		}
		goTypeMu.Unlock()
	}
}

type packageTypeImporter struct {
	fsys          fs.FileSystem
	projectRoot   string
	modPath       string
	modRoot       string
	allowWarmSync bool
	missing       []string
	hadBrokenImp  bool
	localPkgs     map[string]*types.Package
	localVisiting map[string]bool
	localBroken   map[string]bool // workspace packages that had an unresolved import themselves
}

func (p *packageTypeImporter) Import(importPath string) (*types.Package, error) {
	if importPath == "unsafe" {
		return types.Unsafe, nil
	}
	if pkg, ok := p.localPkgs[importPath]; ok {
		if p.localBroken[importPath] {
			p.hadBrokenImp = true
		}
		return pkg, nil
	}
	// Check workspace module subpackage first if go.mod matches
	if p.fsys != nil && p.isWorkspacePath(importPath) {
		rel := strings.TrimPrefix(importPath, p.modPath)
		rel = strings.TrimPrefix(rel, "/")
		subDir := p.modRoot
		if rel != "" {
			subDir = path.Join(p.modRoot, rel)
		}
		if pkg, err := p.checkWorkspaceDir(importPath, subDir); err == nil && pkg != nil {
			p.localPkgs[importPath] = pkg
			return pkg, nil
		}
	}

	goTypeMu.RLock()
	pkg, ok := goTypeCache[importPath]
	failed := goTypeFailed[importPath]
	goTypeMu.RUnlock()
	if ok && pkg != nil {
		return pkg, nil
	}
	if failed || goTypeBaseImp == nil {
		p.hadBrokenImp = true
		return nil, fmt.Errorf("could not import %s", importPath)
	}
	if !p.allowWarmSync {
		p.missing = append(p.missing, importPath)
		p.hadBrokenImp = true
		return nil, fmt.Errorf("stdlib package %s warming", importPath)
	}

	WarmGoImportPaths([]string{importPath})

	goTypeMu.RLock()
	pkg, ok = goTypeCache[importPath]
	goTypeMu.RUnlock()
	if ok && pkg != nil {
		return pkg, nil
	}
	p.hadBrokenImp = true
	return nil, fmt.Errorf("could not import %s", importPath)
}

func (p *packageTypeImporter) checkWorkspaceDir(importPath, dir string) (*types.Package, error) {
	if p.localVisiting[importPath] {
		return nil, fmt.Errorf("import cycle %s", importPath)
	}
	p.localVisiting[importPath] = true
	defer delete(p.localVisiting, importPath)

	stamp, cacheable := dirStamp(p.fsys, dir)
	if cacheable {
		if pkg, ok := p.cachedLocalPackage(dir, stamp); ok {
			return pkg, nil
		}
	}
	outerBroken := p.hadBrokenImp
	p.hadBrokenImp = false
	defer func() { p.hadBrokenImp = p.hadBrokenImp || outerBroken }()

	entries, err := p.fsys.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var astFiles []*ast.File
	pkgName := ""
	for _, entry := range entries {
		if entry.IsDir || !strings.HasSuffix(entry.Name, ".go") || strings.HasSuffix(entry.Name, "_test.go") {
			continue
		}
		fp := path.Join(dir, entry.Name)
		src, rerr := p.fsys.ReadFile(fp)
		if rerr != nil || !goFileMatchesBuild(fp, src) {
			continue
		}
		f, perr := parser.ParseFile(fset, fp, src, parser.SkipObjectResolution)
		if perr != nil || f == nil || f.Name == nil {
			continue
		}
		if pkgName == "" {
			pkgName = f.Name.Name
		} else if f.Name.Name != pkgName {
			continue
		}
		astFiles = append(astFiles, f)
	}
	if len(astFiles) == 0 {
		return nil, fmt.Errorf("no go files in %s", dir)
	}
	conf := types.Config{
		Importer:         p,
		Error:            func(error) {},
		IgnoreFuncBodies: true,
		FakeImportC:      true,
	}
	pkg, err := conf.Check(importPath, fset, astFiles, nil)
	if pkg != nil {
		if p.hadBrokenImp {
			p.localBroken[importPath] = true
		} else if cacheable {
			p.storeLocalPackage(dir, stamp, pkg)
		}
		return pkg, nil
	}
	return nil, err
}

// AnalyzeGoPackage type-checks a Go file (along with same-package sibling files in its directory)
// using Go's real go/types compiler frontend and cached stdlib source importer.
// When allowWarmSync is false, uncached stdlib imports are returned in missingImports instead of blocking.
func AnalyzeGoPackage(fsys fs.FileSystem, projectRoot, filePath, src string, overrides map[string]string, allowWarmSync bool) (diags []Diagnostic, missingImports []string) {
	if DetectLang(filePath) != LangGo {
		return nil, nil
	}
	fset := token.NewFileSet()
	activeAST, parseErr := parser.ParseFile(fset, filePath, src, parser.ParseComments)
	if parseErr != nil || activeAST == nil || activeAST.Name == nil {
		return nil, nil
	}
	if !goFileMatchesBuild(filePath, src) {
		return nil, nil
	}

	pkgName := activeAST.Name.Name
	isActiveTest := strings.HasSuffix(filePath, "_test.go")
	astFiles := []*ast.File{activeAST}
	fileByName := map[string]bool{filePath: true}
	siblingBroken := false

	if fsys != nil {
		dir := path.Dir(filePath)
		if entries, err := fsys.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir || !strings.HasSuffix(e.Name, ".go") {
					continue
				}
				sibPath := path.Join(dir, e.Name)
				if fileByName[sibPath] {
					continue
				}
				if strings.HasSuffix(e.Name, "_test.go") && !isActiveTest {
					continue
				}
				sibSrc := ""
				if overrides != nil {
					if ov, ok := overrides[sibPath]; ok {
						sibSrc = ov
					}
				}
				if sibSrc == "" {
					var rerr error
					sibSrc, rerr = fsys.ReadFile(sibPath)
					if rerr != nil {
						continue
					}
				}
				if !goFileMatchesBuild(sibPath, sibSrc) {
					continue
				}
				sibAST, serr := parser.ParseFile(fset, sibPath, sibSrc, parser.SkipObjectResolution)
				if serr != nil || sibAST == nil || sibAST.Name == nil {
					siblingBroken = true
					continue
				}
				stripFuncBodies(sibAST)
				if sibAST.Name.Name != pkgName {
					continue
				}
				fileByName[sibPath] = true
				astFiles = append(astFiles, sibAST)
			}
		}
	}

	imp := newPackageImporter(fsys, projectRoot, path.Dir(filePath), allowWarmSync)

	var typeErrs []types.Error
	conf := types.Config{
		Importer:    imp,
		FakeImportC: true,
		Error: func(err error) {
			if te, ok := err.(types.Error); ok {
				typeErrs = append(typeErrs, te)
			}
		},
	}
	_, _ = conf.Check(pkgName, fset, astFiles, nil)

	missingImports = imp.missing
	// If an uncached/external package couldn't be loaded, suppress secondary cascade errors
	// (such as "undefined: pkg") until warmed.
	for _, te := range typeErrs {
		pos := fset.Position(te.Pos)
		if pos.Filename == "" {
			pos.Filename = filePath
		}
		if pos.Filename != filePath {
			continue
		}
		if d, ok := goDiagnostic(te, pos, imp.hadBrokenImp || siblingBroken); ok {
			diags = append(diags, d)
		}
	}
	return diags, missingImports
}

// MergeDiagnostics merges secondary compiler/typechecker diagnostics onto base AST diagnostics,
// preserving existing QuickFixes and deduplicating equivalent findings on the same line.
func MergeDiagnostics(base []Diagnostic, extra []Diagnostic) []Diagnostic {
	if len(extra) == 0 {
		return base
	}
	out := append([]Diagnostic(nil), base...)
	for _, ed := range extra {
		dup := false
		for _, bd := range out {
			if bd.FilePath == ed.FilePath && bd.Line == ed.Line {
				if bd.Message == ed.Message {
					dup = true
					break
				}
				if bd.Code == "GO-IMPORT" && strings.Contains(ed.Message, "imported and not used") {
					dup = true
					break
				}
				if bd.Code == ed.Code && (bd.Code == "GO-UNUSED" || bd.Code == "GO-DECL" || bd.Code == "GO-REDECL" || bd.Code == "GO-ASSIGN" || bd.Code == "GO-RETURN") {
					dup = true
					break
				}
			}
		}
		if !dup {
			out = append(out, ed)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		if out[i].Col != out[j].Col {
			return out[i].Col < out[j].Col
		}
		return out[i].Code < out[j].Code
	})
	return out
}

var (
	reGoCompilerErr = regexp.MustCompile(`^([^:\s][^:\n]*(?:\.(?:go|c|h|py|s|S|asm|mk|cmake)|[Mm]akefile|CMakeLists\.txt)):(\d+):(?:(\d+):)?\s*(.+)$`)

	reCMakeMessage = regexp.MustCompile(`^CMake (Error|Warning)(?: \(dev\))? at ([^:]+):(\d+)`)
	reMakeEnters   = regexp.MustCompile(`: Entering directory '(.*)'$`)
)

// ParseCompilerOutputDiagnostics extracts file:line:col errors from build/run stderr output.
func ParseCompilerOutputDiagnostics(projectRoot, activeFile string, lines []string) map[string][]Diagnostic {
	out := make(map[string][]Diagnostic)
	seen := make(map[string]bool)
	dirs := []string{projectRoot} // where make is
	locate := func(file string) string {
		if path.IsAbs(file) {
			return path.Clean(file)
		}
		tries := append(slices.Clone(dirs), path.Dir(activeFile))
		slices.Reverse(tries[:len(dirs)])
		for _, dir := range tries {
			if _, err := os.Stat(path.Join(dir, file)); err == nil {
				return path.Join(dir, file)
			}
		}
		return path.Join(projectRoot, file)
	}
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if m := reMakeEnters.FindStringSubmatch(trimmed); m != nil {
			dirs = append(dirs, m[1])
		} else if strings.Contains(trimmed, ": Leaving directory '") && len(dirs) > 1 {
			dirs = dirs[:len(dirs)-1]
		}
		if m := reCMakeMessage.FindStringSubmatch(trimmed); m != nil {
			msg := "" // the paragraphs below, which are indented
			for _, next := range lines[i+1:] {
				if strings.TrimSpace(next) == "" {
					continue
				}
				if !strings.HasPrefix(next, " ") {
					break
				}
				msg = strings.TrimSpace(msg + " " + strings.TrimSpace(next))
			}
			d := Diagnostic{Code: "CMAKE", Severity: SevError, Message: msg, FilePath: locate(m[2]), Col: 1}
			d.Line, _ = strconv.Atoi(m[3])
			if m[1] == "Warning" {
				d.Severity = SevWarning
			}
			out[d.FilePath] = append(out[d.FilePath], d)
			continue
		}
		m := reGoCompilerErr.FindStringSubmatch(trimmed)
		if len(m) != 5 {
			continue
		}
		rawFile := m[1]
		ln, _ := strconv.Atoi(m[2])
		col := 1
		if m[3] != "" {
			if c, err := strconv.Atoi(m[3]); err == nil && c > 0 {
				col = c
			}
		}
		msg := strings.TrimSpace(m[4])
		if msg == "" {
			continue
		}
		severity := SevError
		if strings.HasPrefix(msg, "note:") {
			continue
		} else if strings.HasPrefix(msg, "warning:") {
			severity = SevWarning
		}
		fp := locate(rawFile)
		if ext := path.Ext(fp); ext == ".c" || ext == ".h" {
			if cc, _ := platform.ResolveCCompiler(); platform.IsGCC(cc) {
				col = byteColumn(fp, ln, col)
			}
		}
		key := fmt.Sprintf("%s:%d:%d:%s", fp, ln, col, msg)
		if seen[key] {
			continue
		}
		seen[key] = true
		code := classifyGoTypeError(msg)
		if strings.HasSuffix(fp, ".c") || strings.HasSuffix(fp, ".h") {
			code = "GCC-ERR"
		} else if strings.HasSuffix(fp, ".s") || strings.HasSuffix(fp, ".asm") {
			code = "AS-ERR"
		} else if !strings.HasSuffix(fp, ".go") && !strings.HasSuffix(fp, ".py") {
			code = "MAKE"
		}
		out[fp] = append(out[fp], Diagnostic{
			Code:     code,
			Severity: severity,
			Message:  msg,
			FilePath: fp,
			Line:     max(1, ln),
			Col:      max(1, col),
		})
	}
	return out
}

// byteColumn converts a column as it is displayed, with tabs of 8, to one in bytes.
func byteColumn(file string, line, col int) int {
	src, err := os.ReadFile(file)
	if err != nil {
		return col
	}
	lines := strings.Split(string(src), "\n")
	if line < 1 || line > len(lines) {
		return col
	}
	shown := 1
	for i, r := range lines[line-1] {
		if shown >= col {
			return i + 1
		}
		if r == '\t' {
			shown += 8 - (shown-1)%8
		} else {
			shown++
		}
	}
	return col
}

func classifyGoTypeError(msg string) string {
	switch {
	case strings.Contains(msg, "declared and not used"):
		return "GO-UNUSED"
	case strings.Contains(msg, "imported and not used"):
		return "GO-IMPORT"
	case strings.Contains(msg, "no new variables on left side of :="):
		return "GO-DECL"
	case strings.Contains(msg, "redeclared in this block"):
		return "GO-REDECL"
	case strings.Contains(msg, "assignment mismatch"):
		return "GO-ASSIGN"
	case strings.Contains(msg, "missing return") || strings.Contains(msg, "return values"):
		return "GO-RETURN"
	case strings.HasPrefix(msg, "undefined:") || strings.Contains(msg, "undefined ("):
		return "GO-UNDEF"
	default:
		return "GO-TYPE"
	}
}

func findGoModModule(fsys fs.FileSystem, dir string) (modPath, modRoot string) {
	if fsys == nil || dir == "" {
		return "", ""
	}
	cur := path.Clean(dir)
	for i := 0; i < 8; i++ {
		gm := path.Join(cur, "go.mod")
		if raw, err := fsys.ReadFile(gm); err == nil {
			for _, ln := range strings.Split(raw, "\n") {
				t := strings.TrimSpace(ln)
				if strings.HasPrefix(t, "module ") {
					return strings.TrimSpace(strings.TrimPrefix(t, "module ")), cur
				}
			}
			return "", cur
		}
		parent := path.Dir(cur)
		if parent == cur || parent == "." {
			break
		}
		cur = parent
	}
	return "", ""
}
