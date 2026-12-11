package analysis

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"charm-ide/internal/fs"
	"charm-ide/internal/fuzzy"
)

// SymbolKind classifies an indexed Go symbol.
type SymbolKind string

const (
	SymFunc      SymbolKind = "func"
	SymMethod    SymbolKind = "method"
	SymStruct    SymbolKind = "struct"
	SymInterface SymbolKind = "interface"
	SymType      SymbolKind = "type"
	SymConst     SymbolKind = "const"
	SymVar       SymbolKind = "var"
	SymField     SymbolKind = "field"
	SymPackage   SymbolKind = "package"
)

// Symbol describes a Go declaration extracted via go/ast or from the stdlib catalog.
type Symbol struct {
	Name      string
	Kind      SymbolKind
	Package   string
	Receiver  string
	Signature string
	Doc       string
	FilePath  string
	Line      int
	Col       int
	Stdlib    bool
}

// DiagnosticSeverity classifies static analysis issues.
type DiagnosticSeverity string

const (
	SevError   DiagnosticSeverity = "error"
	SevWarning DiagnosticSeverity = "warning"
	SevInfo    DiagnosticSeverity = "info"
)

// QuickFix represents a single-line or file-level automated fix.
type QuickFix struct {
	Title       string
	Line        int // 1-indexed
	Replacement string
	// Was is what the fix replaces: whole lines. If it is empty, the fix replaces one line.
	Was string
}

// Apply returns lines with the fix applied. It fails if they have changed since it was made.
func (f *QuickFix) Apply(lines []string) ([]string, bool) {
	first, n := f.Line-1, 1
	if f.Was != "" {
		n = strings.Count(f.Was, "\n") + 1
	}
	if first < 0 || first+n > len(lines) || f.Was != "" && strings.Join(lines[first:first+n], "\n") != f.Was {
		return lines, false
	}
	return slices.Replace(slices.Clone(lines), first, first+n, strings.Split(f.Replacement, "\n")...), true
}

// Diagnostic represents a real syntax or AST-level static analysis finding.
type Diagnostic struct {
	Code     string
	Severity DiagnosticSeverity
	Message  string
	FilePath string
	Line     int // 1-indexed
	Col      int // 1-indexed
	Fix      *QuickFix
}

// TargetKind identifies runnable code lenses in Go source files.
type TargetKind string

const (
	TargetMain    TargetKind = "main"
	TargetTest    TargetKind = "test"
	TargetBench   TargetKind = "bench"
	TargetFuzz    TargetKind = "fuzz"
	TargetExample TargetKind = "example"
)

// RunTarget represents an executable main, Test, Benchmark, Fuzz, or Example function.
type RunTarget struct {
	Name     string
	Kind     TargetKind
	FilePath string
	Line     int // 1-indexed
	HasRace  bool
}

// CompletionItem represents a ranked IDE autocomplete candidate.
type CompletionItem struct {
	Label      string
	Kind       SymbolKind
	Detail     string
	Doc        string
	InsertText string
	Score      int
	// AddImport is an import path to add to the file when the item is accepted.
	AddImport string
	// Edits are what else is to be changed, above the cursor, when the item is accepted.
	Edits []TextEdit
	// ReplaceLen is how many bytes before the cursor InsertText replaces. Zero or less means
	// the identifier being typed.
	ReplaceLen int
}

// ProjectIndex holds the AST-indexed symbols and diagnostics for the active project.
type ProjectIndex struct {
	FS          fs.FileSystem
	ProjectRoot string
	Symbols     []Symbol
	ByName      map[string][]Symbol
	ByFile      map[string][]Symbol
	ByReceiver  map[string][]Symbol
	StdlibDocs  *StdlibDocIndex
	FileCount   int
}

// IndexProject parses every supported source file in projectRoot using Go's real go/parser and go/ast,
// and loads or warms the real Go stdlib documentation cache from GOROOT/src.
func IndexProject(fsys fs.FileSystem, projectRoot string) *ProjectIndex {
	files, err := fsys.WalkFiles(projectRoot)
	if err != nil {
		return EmptyIndex(fsys, projectRoot)
	}
	return IndexFiles(fsys, projectRoot, files)
}

// EmptyIndex returns an index without symbols, used until the first background scan completes.
func EmptyIndex(fsys fs.FileSystem, projectRoot string) *ProjectIndex {
	return &ProjectIndex{
		FS:          fsys,
		ProjectRoot: projectRoot,
		ByName:      make(map[string][]Symbol),
		ByFile:      make(map[string][]Symbol),
		ByReceiver:  make(map[string][]Symbol),
	}
}

// IndexFiles indexes an already-walked list of project files.
func IndexFiles(fsys fs.FileSystem, projectRoot string, files []string) *ProjectIndex {
	idx := &ProjectIndex{
		FS:          fsys,
		ProjectRoot: projectRoot,
		ByName:      make(map[string][]Symbol),
		ByFile:      make(map[string][]Symbol),
		ByReceiver:  make(map[string][]Symbol),
		StdlibDocs:  WarmStdlibDocs(fsys),
	}

	for _, filePath := range files {
		if !IsSupportedSource(filePath) {
			continue
		}
		src, readErr := fsys.ReadFile(filePath)
		if readErr != nil {
			continue
		}
		idx.FileCount++
		syms := ExtractFileSymbols(filePath, src)
		for _, sym := range syms {
			idx.Symbols = append(idx.Symbols, sym)
			idx.ByName[sym.Name] = append(idx.ByName[sym.Name], sym)
			idx.ByFile[filePath] = append(idx.ByFile[filePath], sym)
			if sym.Receiver != "" {
				recv := strings.TrimPrefix(sym.Receiver, "*")
				idx.ByReceiver[recv] = append(idx.ByReceiver[recv], sym)
			}
		}
	}

	sort.Slice(idx.Symbols, func(i, j int) bool {
		if idx.Symbols[i].Name != idx.Symbols[j].Name {
			return idx.Symbols[i].Name < idx.Symbols[j].Name
		}
		return idx.Symbols[i].FilePath < idx.Symbols[j].FilePath
	})
	return idx
}

// ExtractFileSymbols parses a Go, C, Python, or Assembly source file into Symbols.
func ExtractFileSymbols(filePath, src string) []Symbol {
	switch DetectLang(filePath) {
	case LangC:
		return extractCSymbols(filePath, src)
	case LangPython:
		return ExtractPythonSymbolsNative(filePath, src)
	case LangASM:
		return extractAsmSymbols(filePath, src)
	case LangGo:
	default:
		return nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, src, parser.ParseComments)
	if file == nil {
		_ = err
		return nil
	}

	pkgName := ""
	if file.Name != nil {
		pkgName = file.Name.Name
	}

	var out []Symbol
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			pos := fset.Position(d.Pos())
			recvType := ""
			kind := SymFunc
			if d.Recv != nil && len(d.Recv.List) > 0 {
				kind = SymMethod
				recvType = exprToString(fset, d.Recv.List[0].Type)
			}
			sig := formatFuncSignature(fset, d)
			doc := strings.TrimSpace(d.Doc.Text())
			if doc == "" {
				doc = fmt.Sprintf("%s %s in package %s.", kind, d.Name.Name, pkgName)
			}
			out = append(out, Symbol{
				Name:      d.Name.Name,
				Kind:      kind,
				Package:   pkgName,
				Receiver:  recvType,
				Signature: sig,
				Doc:       doc,
				FilePath:  filePath,
				Line:      pos.Line,
				Col:       pos.Column,
			})

		case *ast.GenDecl:
			groupDoc := strings.TrimSpace(d.Doc.Text())
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					pos := fset.Position(s.Pos())
					kind := SymType
					sig := "type " + s.Name.Name + " " + exprToString(fset, s.Type)
					if st, ok := s.Type.(*ast.StructType); ok {
						kind = SymStruct
						sig = fmt.Sprintf("type %s struct { %d fields }", s.Name.Name, countFields(st.Fields))
						if st.Fields != nil {
							for _, fl := range st.Fields.List {
								ft := exprToString(fset, fl.Type)
								fpos := fset.Position(fl.Pos())
								for _, nm := range fl.Names {
									out = append(out, Symbol{
										Name:      nm.Name,
										Kind:      SymField,
										Package:   pkgName,
										Receiver:  s.Name.Name,
										Signature: fmt.Sprintf("%s.%s %s", s.Name.Name, nm.Name, ft),
										Doc:       strings.TrimSpace(fl.Doc.Text()),
										FilePath:  filePath,
										Line:      fpos.Line,
										Col:       fpos.Column,
									})
								}
							}
						}
					} else if iface, ok := s.Type.(*ast.InterfaceType); ok {
						kind = SymInterface
						sig = fmt.Sprintf("type %s interface { %d methods }", s.Name.Name, countFields(iface.Methods))
					}
					doc := strings.TrimSpace(s.Doc.Text())
					if doc == "" {
						doc = groupDoc
					}
					out = append(out, Symbol{
						Name:      s.Name.Name,
						Kind:      kind,
						Package:   pkgName,
						Signature: sig,
						Doc:       doc,
						FilePath:  filePath,
						Line:      pos.Line,
						Col:       pos.Column,
					})

				case *ast.ValueSpec:
					kind := SymVar
					if d.Tok == token.CONST {
						kind = SymConst
					}
					typStr := ""
					if s.Type != nil {
						typStr = " " + exprToString(fset, s.Type)
					}
					doc := strings.TrimSpace(s.Doc.Text())
					if doc == "" {
						doc = groupDoc
					}
					for _, nm := range s.Names {
						if nm.Name == "_" {
							continue
						}
						pos := fset.Position(nm.Pos())
						out = append(out, Symbol{
							Name:      nm.Name,
							Kind:      kind,
							Package:   pkgName,
							Signature: fmt.Sprintf("%s %s%s", kind, nm.Name, typStr),
							Doc:       doc,
							FilePath:  filePath,
							Line:      pos.Line,
							Col:       pos.Column,
						})
					}
				}
			}
		}
	}
	return out
}

// FindRunTargets locates executable entry points and tests across Go, C, Python, and Assembly files.
func FindRunTargets(filePath, src string) []RunTarget {
	if IsHTTPFile(filePath) {
		return FindHTTPRunTargets(filePath, src)
	}
	switch DetectLang(filePath) {
	case LangC:
		return findCRunTargets(filePath, src)
	case LangPython:
		return findPythonRunTargets(filePath, src)
	case LangASM:
		return findAsmRunTargets(filePath, src)
	case LangGo:
	default:
		return nil
	}
	fset := token.NewFileSet()
	file, _ := parser.ParseFile(fset, filePath, src, parser.ParseComments)
	if file == nil {
		return nil
	}

	var targets []RunTarget
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name == nil {
			continue
		}
		name := fn.Name.Name
		line := fset.Position(fn.Pos()).Line
		hasGoStmt := false
		if fn.Body != nil {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if _, isGo := n.(*ast.GoStmt); isGo {
					hasGoStmt = true
					return false
				}
				return true
			})
		}

		switch {
		case name == "main":
			targets = append(targets, RunTarget{Name: name, Kind: TargetMain, FilePath: filePath, Line: line, HasRace: hasGoStmt})
		case strings.HasPrefix(name, "Test") && len(name) > 4:
			targets = append(targets, RunTarget{Name: name, Kind: TargetTest, FilePath: filePath, Line: line, HasRace: hasGoStmt})
		case strings.HasPrefix(name, "Benchmark") && len(name) > 9:
			targets = append(targets, RunTarget{Name: name, Kind: TargetBench, FilePath: filePath, Line: line, HasRace: hasGoStmt})
		case strings.HasPrefix(name, "Fuzz") && len(name) > 4:
			targets = append(targets, RunTarget{Name: name, Kind: TargetFuzz, FilePath: filePath, Line: line, HasRace: hasGoStmt})
		case strings.HasPrefix(name, "Example"):
			targets = append(targets, RunTarget{Name: name, Kind: TargetExample, FilePath: filePath, Line: line})
		}
	}
	return targets
}

// AnalyzeFile runs static diagnostics across Go, C, Python, and Assembly files.
func AnalyzeFile(filePath, src string) []Diagnostic {
	switch DetectLang(filePath) {
	case LangC:
		return AnalyzeCNative(filePath, src)
	case LangPython:
		return AnalyzePythonNative(filePath, src)
	case LangASM:
		return AnalyzeAsmNative(filePath, src)
	case LangGo:
	default:
		return nil
	}
	var diags []Diagnostic
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, src, parser.ParseComments)
	if err != nil {
		line := 1
		col := 1
		msg := err.Error()
		// Parse standard go/scanner error format "file:line:col: msg"
		parts := strings.SplitN(msg, ":", 4)
		if len(parts) >= 4 {
			_, _ = fmt.Sscanf(parts[1], "%d", &line)
			_, _ = fmt.Sscanf(parts[2], "%d", &col)
			msg = strings.TrimSpace(parts[3])
		}
		diags = append(diags, Diagnostic{
			Code:     "GO-SYNTAX",
			Severity: SevError,
			Message:  msg,
			FilePath: filePath,
			Line:     line,
			Col:      col,
		})
	}
	if file == nil {
		return diags
	}

	lines := strings.Split(src, "\n")

	// 1. Detect unused imports
	usedSelectors := make(map[string]bool)
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok {
				usedSelectors[id.Name] = true
			}
		}
		return true
	})
	for _, imp := range file.Imports {
		rawPath := strings.Trim(imp.Path.Value, `"`)
		key := path.Base(rawPath)
		if imp.Name != nil {
			key = imp.Name.Name
		}
		if key == "_" || key == "." {
			continue
		}
		if !usedSelectors[key] {
			pos := fset.Position(imp.Pos())
			diags = append(diags, Diagnostic{
				Code:     "GO-IMPORT",
				Severity: SevWarning,
				Message:  fmt.Sprintf("imported and not used: %q (run :imports)", rawPath),
				FilePath: filePath,
				Line:     pos.Line,
				Col:      pos.Column,
			})
		}
	}

	// 2. Inspect functions for race hazards, unused locals, discarded errors, and mutex leaks.
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}

		// Track outer variables mutated inside `go func()` without mutex/atomic
		outerVars := make(map[string]bool)
		hasSyncProtection := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				if x.Tok == token.DEFINE {
					for _, lhs := range x.Lhs {
						if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
							outerVars[id.Name] = true
						}
					}
				}
			case *ast.SelectorExpr:
				if x.Sel.Name == "Lock" || strings.HasPrefix(x.Sel.Name, "AddInt") || strings.HasPrefix(x.Sel.Name, "Store") {
					hasSyncProtection = true
				}
			}
			return true
		})

		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.GoStmt:
				if !hasSyncProtection {
					ast.Inspect(node.Call, func(inner ast.Node) bool {
						switch m := inner.(type) {
						case *ast.IncDecStmt:
							if id, ok := m.X.(*ast.Ident); ok && outerVars[id.Name] {
								pos := fset.Position(m.Pos())
								diags = append(diags, Diagnostic{
									Code:     "GO-RACE01",
									Severity: SevWarning,
									Message:  fmt.Sprintf("potential DATA RACE: unsynchronized write to captured %q inside goroutine", id.Name),
									FilePath: filePath,
									Line:     pos.Line,
									Col:      pos.Column,
								})
							}
						case *ast.AssignStmt:
							if m.Tok != token.DEFINE {
								for _, lhs := range m.Lhs {
									if id, ok := lhs.(*ast.Ident); ok && outerVars[id.Name] {
										pos := fset.Position(m.Pos())
										diags = append(diags, Diagnostic{
											Code:     "GO-RACE01",
											Severity: SevWarning,
											Message:  fmt.Sprintf("potential DATA RACE: concurrent write to %q in goroutine", id.Name),
											FilePath: filePath,
											Line:     pos.Line,
											Col:      pos.Column,
										})
									}
								}
							}
						}
						return true
					})
				}

			case *ast.CallExpr:
				// Detect redundant fmt.Sprintf("%s", x)
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf" && len(node.Args) == 2 {
						if lit, ok := node.Args[0].(*ast.BasicLit); ok && lit.Value == `"%s"` {
							pos := fset.Position(node.Pos())
							diags = append(diags, Diagnostic{
								Code:     "GO-PERF02",
								Severity: SevInfo,
								Message:  "redundant fmt.Sprintf(\"%s\", x); pass string value directly",
								FilePath: filePath,
								Line:     pos.Line,
								Col:      pos.Column,
							})
						}
					}
				}
			}
			return true
		})

		// Check Lock() without defer Unlock()
		hasLock := false
		hasDeferUnlock := false
		lockLine := 0
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Lock" {
					hasLock = true
					lockLine = fset.Position(x.Pos()).Line
				}
			case *ast.DeferStmt:
				if sel, ok := x.Call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Unlock" {
					hasDeferUnlock = true
				}
			}
			return true
		})
		if hasLock && !hasDeferUnlock && lockLine > 0 {
			diags = append(diags, Diagnostic{
				Code:     "GO-CONC02",
				Severity: SevWarning,
				Message:  "Mutex.Lock() called without matching defer Unlock()",
				FilePath: filePath,
				Line:     lockLine,
				Col:      1,
			})
		}
	}

	// 3. When syntax parses cleanly, detect unused local variables, invalid := redeclarations,
	// and duplicate top-level / block declarations in real time.
	if err == nil {
		topSeen := make(map[string]token.Pos)
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name != nil && d.Name.Name != "_" && d.Name.Name != "init" {
					if _, exists := topSeen[d.Name.Name]; exists {
						pos := fset.Position(d.Name.Pos())
						diags = append(diags, Diagnostic{
							Code:     "GO-REDECL",
							Severity: SevError,
							Message:  fmt.Sprintf("%s redeclared in this block", d.Name.Name),
							FilePath: filePath,
							Line:     pos.Line,
							Col:      pos.Column,
						})
					} else {
						topSeen[d.Name.Name] = d.Name.Pos()
					}
				}
				if d.Body != nil {
					diags = append(diags, analyzeGoFuncLocals(fset, filePath, lines, d.Recv, d.Type, d.Body)...)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if s.Name != nil && s.Name.Name != "_" {
							if _, exists := topSeen[s.Name.Name]; exists {
								pos := fset.Position(s.Name.Pos())
								diags = append(diags, Diagnostic{
									Code:     "GO-REDECL",
									Severity: SevError,
									Message:  fmt.Sprintf("%s redeclared in this block", s.Name.Name),
									FilePath: filePath,
									Line:     pos.Line,
									Col:      pos.Column,
								})
							} else {
								topSeen[s.Name.Name] = s.Name.Pos()
							}
						}
					case *ast.ValueSpec:
						for _, nm := range s.Names {
							if nm.Name == "_" || nm.Name == "init" {
								continue
							}
							if _, exists := topSeen[nm.Name]; exists {
								pos := fset.Position(nm.Pos())
								diags = append(diags, Diagnostic{
									Code:     "GO-REDECL",
									Severity: SevError,
									Message:  fmt.Sprintf("%s redeclared in this block", nm.Name),
									FilePath: filePath,
									Line:     pos.Line,
									Col:      pos.Column,
								})
							} else {
								topSeen[nm.Name] = nm.Pos()
							}
						}
					}
				}
			}
		}
		diags = append(diags, analyzeGoStructuralAudit(fset, filePath, lines, file)...)
	}

	// Sort deterministically by line, col, then code
	sort.Slice(diags, func(i, j int) bool {
		if diags[i].Line != diags[j].Line {
			return diags[i].Line < diags[j].Line
		}
		if diags[i].Col != diags[j].Col {
			return diags[i].Col < diags[j].Col
		}
		return diags[i].Code < diags[j].Code
	})
	return diags
}

type localVarDecl struct {
	name    string
	line    int
	col     int
	used    bool
	isParam bool
}

type labelDef struct {
	pos  token.Pos
	used bool
}

type labelRef struct {
	name string
	pos  token.Pos
}

type funcScopeCtx struct {
	retCount     int
	namedResults bool
	loopDepth    int
	switchDepth  int
	selectDepth  int
	labels       map[string]*labelDef
	labelRefs    []labelRef
}

type localScopeWalker struct {
	fset     *token.FileSet
	filePath string
	lines    []string
	scopes   []map[string]*localVarDecl
	allVars  []*localVarDecl
	funcs    []*funcScopeCtx
	diags    []Diagnostic
}

func newFuncScopeCtx(ft *ast.FuncType) *funcScopeCtx {
	rc := 0
	named := false
	if ft != nil && ft.Results != nil {
		rc = countFields(ft.Results)
		if len(ft.Results.List) > 0 && len(ft.Results.List[0].Names) > 0 {
			named = true
		}
	}
	return &funcScopeCtx{
		retCount:     rc,
		namedResults: named,
		labels:       make(map[string]*labelDef),
	}
}

func (w *localScopeWalker) curFunc() *funcScopeCtx {
	if len(w.funcs) == 0 {
		return nil
	}
	return w.funcs[len(w.funcs)-1]
}

func (w *localScopeWalker) pushFunc(ft *ast.FuncType) *funcScopeCtx {
	fc := newFuncScopeCtx(ft)
	w.funcs = append(w.funcs, fc)
	return fc
}

func (w *localScopeWalker) popFunc() {
	if len(w.funcs) == 0 {
		return
	}
	fc := w.funcs[len(w.funcs)-1]
	w.funcs = w.funcs[:len(w.funcs)-1]
	for _, ref := range fc.labelRefs {
		if ld, ok := fc.labels[ref.name]; ok {
			ld.used = true
		} else {
			pos := w.fset.Position(ref.pos)
			w.diags = append(w.diags, Diagnostic{
				Code:     "GO-FLOW",
				Severity: SevError,
				Message:  fmt.Sprintf("label %s not defined", ref.name),
				FilePath: w.filePath,
				Line:     pos.Line,
				Col:      pos.Column,
			})
		}
	}
	for name, ld := range fc.labels {
		if !ld.used {
			pos := w.fset.Position(ld.pos)
			w.diags = append(w.diags, Diagnostic{
				Code:     "GO-FLOW",
				Severity: SevError,
				Message:  fmt.Sprintf("label %s defined and not used", name),
				FilePath: w.filePath,
				Line:     pos.Line,
				Col:      pos.Column,
			})
		}
	}
}

func (w *localScopeWalker) push() {
	w.scopes = append(w.scopes, make(map[string]*localVarDecl))
}

func (w *localScopeWalker) pop() {
	if len(w.scopes) > 0 {
		w.scopes = w.scopes[:len(w.scopes)-1]
	}
}

func (w *localScopeWalker) curScope() map[string]*localVarDecl {
	if len(w.scopes) == 0 {
		return nil
	}
	return w.scopes[len(w.scopes)-1]
}

func (w *localScopeWalker) declare(id *ast.Ident, isParam bool, checkRedecl bool) (declaredNew bool) {
	if id == nil || id.Name == "" || id.Name == "_" {
		return false
	}
	sc := w.curScope()
	if sc == nil {
		return false
	}
	pos := w.fset.Position(id.Pos())
	if _, exists := sc[id.Name]; exists {
		if checkRedecl {
			w.diags = append(w.diags, Diagnostic{
				Code:     "GO-REDECL",
				Severity: SevError,
				Message:  fmt.Sprintf("%s redeclared in this block", id.Name),
				FilePath: w.filePath,
				Line:     pos.Line,
				Col:      pos.Column,
			})
		}
		return false
	}
	v := &localVarDecl{
		name:    id.Name,
		line:    pos.Line,
		col:     pos.Column,
		used:    isParam,
		isParam: isParam,
	}
	sc[id.Name] = v
	if !isParam {
		w.allVars = append(w.allVars, v)
	}
	return true
}

func (w *localScopeWalker) declareFieldList(fl *ast.FieldList) {
	if fl == nil {
		return
	}
	for _, f := range fl.List {
		for _, nm := range f.Names {
			w.declare(nm, true, false)
		}
	}
}

func (w *localScopeWalker) markUse(name string) {
	if name == "" || name == "_" {
		return
	}
	for i := len(w.scopes) - 1; i >= 0; i-- {
		if v, ok := w.scopes[i][name]; ok {
			v.used = true
			return
		}
	}
}

func (w *localScopeWalker) visitAssignTarget(e ast.Expr) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *ast.Ident:
		// Bare identifier on LHS of `=` / `+=` etc. is a write target, not a read use.
		return
	case *ast.ParenExpr:
		w.visitAssignTarget(x.X)
	default:
		// e.g. arr[i] = val, *ptr = val, obj.field = val: arr, i, ptr, obj ARE read.
		w.visitExpr(e)
	}
}

func unwrapParens(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok || p == nil {
			return e
		}
		e = p.X
	}
}

func isMultiValueRHS(e ast.Expr) bool {
	switch x := unwrapParens(e).(type) {
	case *ast.CallExpr, *ast.IndexExpr, *ast.TypeAssertExpr:
		return true
	case *ast.UnaryExpr:
		return x.Op == token.ARROW
	default:
		return false
	}
}

func isCallExpr(e ast.Expr) bool {
	_, ok := unwrapParens(e).(*ast.CallExpr)
	return ok
}

func (w *localScopeWalker) visitExpr(e ast.Expr) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *ast.Ident:
		w.markUse(x.Name)
	case *ast.SelectorExpr:
		w.visitExpr(x.X)
	case *ast.ParenExpr:
		w.visitExpr(x.X)
	case *ast.StarExpr:
		w.visitExpr(x.X)
	case *ast.UnaryExpr:
		w.visitExpr(x.X)
	case *ast.BinaryExpr:
		w.visitExpr(x.X)
		w.visitExpr(x.Y)
	case *ast.CallExpr:
		w.visitExpr(x.Fun)
		for _, a := range x.Args {
			w.visitExpr(a)
		}
	case *ast.IndexExpr:
		w.visitExpr(x.X)
		w.visitExpr(x.Index)
	case *ast.IndexListExpr:
		w.visitExpr(x.X)
		for _, idx := range x.Indices {
			w.visitExpr(idx)
		}
	case *ast.SliceExpr:
		w.visitExpr(x.X)
		w.visitExpr(x.Low)
		w.visitExpr(x.High)
		w.visitExpr(x.Max)
	case *ast.TypeAssertExpr:
		w.visitExpr(x.X)
	case *ast.KeyValueExpr:
		w.visitExpr(x.Key)
		w.visitExpr(x.Value)
	case *ast.CompositeLit:
		w.visitExpr(x.Type)
		_, isMap := x.Type.(*ast.MapType)
		for _, elt := range x.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if isMap {
					w.visitExpr(kv.Key)
				} else if _, bareField := kv.Key.(*ast.Ident); !bareField {
					w.visitExpr(kv.Key)
				}
				w.visitExpr(kv.Value)
			} else {
				w.visitExpr(elt)
			}
		}
	case *ast.FuncLit:
		w.push()
		fc := w.pushFunc(x.Type)
		if x.Type != nil {
			w.declareFieldList(x.Type.Params)
			w.declareFieldList(x.Type.Results)
		}
		w.visitBlock(x.Body)
		if fc.retCount > 0 && x.Body != nil && !stmtTerminates(x.Body) {
			pos := w.fset.Position(x.Body.Rbrace)
			w.diags = append(w.diags, Diagnostic{
				Code:     "GO-RETURN",
				Severity: SevError,
				Message:  "missing return",
				FilePath: w.filePath,
				Line:     pos.Line,
				Col:      pos.Column,
			})
		}
		w.popFunc()
		w.pop()
	case *ast.ArrayType:
		w.visitExpr(x.Len)
		w.visitExpr(x.Elt)
	case *ast.MapType:
		w.visitExpr(x.Key)
		w.visitExpr(x.Value)
	case *ast.ChanType:
		w.visitExpr(x.Value)
	case *ast.Ellipsis:
		w.visitExpr(x.Elt)
	}
}

func (w *localScopeWalker) visitBlock(b *ast.BlockStmt) {
	if b == nil {
		return
	}
	w.push()
	for _, s := range b.List {
		w.visitStmt(s)
	}
	w.pop()
}

func (w *localScopeWalker) visitStmt(s ast.Stmt) {
	if s == nil {
		return
	}
	fc := w.curFunc()
	switch x := s.(type) {
	case *ast.BlockStmt:
		w.visitBlock(x)
	case *ast.ExprStmt:
		w.visitExpr(x.X)
	case *ast.SendStmt:
		w.visitExpr(x.Chan)
		w.visitExpr(x.Value)
	case *ast.IncDecStmt:
		w.visitExpr(x.X)
	case *ast.ReturnStmt:
		for _, r := range x.Results {
			w.visitExpr(r)
		}
		if fc != nil {
			pos := w.fset.Position(x.Pos())
			got := len(x.Results)
			want := fc.retCount
			if want == 0 && got > 0 {
				w.diags = append(w.diags, Diagnostic{
					Code:     "GO-RETURN",
					Severity: SevError,
					Message:  "too many return values",
					FilePath: w.filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			} else if want > 0 && got == 0 && !fc.namedResults {
				w.diags = append(w.diags, Diagnostic{
					Code:     "GO-RETURN",
					Severity: SevError,
					Message:  "not enough return values",
					FilePath: w.filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			} else if want > 1 && got == 1 && !isCallExpr(x.Results[0]) {
				w.diags = append(w.diags, Diagnostic{
					Code:     "GO-RETURN",
					Severity: SevError,
					Message:  "not enough return values",
					FilePath: w.filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			} else if want > 0 && got > 1 && got != want {
				msg := "not enough return values"
				if got > want {
					msg = "too many return values"
				}
				w.diags = append(w.diags, Diagnostic{
					Code:     "GO-RETURN",
					Severity: SevError,
					Message:  msg,
					FilePath: w.filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			}
		}
	case *ast.GoStmt:
		if x.Call != nil {
			w.visitExpr(x.Call)
		}
	case *ast.DeferStmt:
		if x.Call != nil {
			w.visitExpr(x.Call)
		}
	case *ast.LabeledStmt:
		if fc != nil && x.Label != nil && x.Label.Name != "_" {
			if _, exists := fc.labels[x.Label.Name]; exists {
				pos := w.fset.Position(x.Label.Pos())
				w.diags = append(w.diags, Diagnostic{
					Code:     "GO-FLOW",
					Severity: SevError,
					Message:  fmt.Sprintf("label %s already defined", x.Label.Name),
					FilePath: w.filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			} else {
				fc.labels[x.Label.Name] = &labelDef{pos: x.Label.Pos()}
			}
		}
		w.visitStmt(x.Stmt)
	case *ast.BranchStmt:
		if fc != nil {
			pos := w.fset.Position(x.Pos())
			if x.Label != nil {
				fc.labelRefs = append(fc.labelRefs, labelRef{name: x.Label.Name, pos: x.Label.Pos()})
			} else {
				switch x.Tok {
				case token.BREAK:
					if fc.loopDepth+fc.switchDepth+fc.selectDepth == 0 {
						w.diags = append(w.diags, Diagnostic{
							Code:     "GO-FLOW",
							Severity: SevError,
							Message:  "break is not in a loop, switch, or select",
							FilePath: w.filePath,
							Line:     pos.Line,
							Col:      pos.Column,
						})
					}
				case token.CONTINUE:
					if fc.loopDepth == 0 {
						w.diags = append(w.diags, Diagnostic{
							Code:     "GO-FLOW",
							Severity: SevError,
							Message:  "continue is not in a loop",
							FilePath: w.filePath,
							Line:     pos.Line,
							Col:      pos.Column,
						})
					}
				}
			}
		}
	case *ast.AssignStmt:
		for _, r := range x.Rhs {
			w.visitExpr(r)
		}
		if (x.Tok == token.DEFINE || x.Tok == token.ASSIGN) && len(x.Lhs) > 0 && len(x.Rhs) > 0 {
			lhsCount := len(x.Lhs)
			rhsCount := len(x.Rhs)
			mismatch := false
			if rhsCount > 1 && lhsCount != rhsCount {
				mismatch = true
			} else if rhsCount == 1 && lhsCount > 1 && !isMultiValueRHS(x.Rhs[0]) {
				mismatch = true
			}
			if mismatch {
				pos := w.fset.Position(x.Pos())
				w.diags = append(w.diags, Diagnostic{
					Code:     "GO-ASSIGN",
					Severity: SevError,
					Message:  fmt.Sprintf("assignment mismatch: %d variables but %d values", lhsCount, rhsCount),
					FilePath: w.filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			}
		}
		if x.Tok == token.DEFINE {
			newCount := 0
			hasIdentLHS := false
			for _, lhs := range x.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					hasIdentLHS = true
					if id.Name != "_" && w.declare(id, false, false) {
						newCount++
					}
				} else {
					w.visitAssignTarget(lhs)
				}
			}
			if hasIdentLHS && newCount == 0 {
				pos := w.fset.Position(x.Pos())
				w.diags = append(w.diags, Diagnostic{
					Code:     "GO-DECL",
					Severity: SevError,
					Message:  "no new variables on left side of :=",
					FilePath: w.filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			}
		} else if x.Tok == token.ASSIGN {
			for _, lhs := range x.Lhs {
				w.visitAssignTarget(lhs)
			}
		} else {
			// Compound assignments (+=, -=, etc.) read and write LHS
			for _, lhs := range x.Lhs {
				w.visitExpr(lhs)
			}
		}
	case *ast.DeclStmt:
		if gd, ok := x.Decl.(*ast.GenDecl); ok {
			for _, sp := range gd.Specs {
				if vs, ok := sp.(*ast.ValueSpec); ok {
					for _, val := range vs.Values {
						w.visitExpr(val)
					}
					if gd.Tok == token.VAR {
						for _, nm := range vs.Names {
							w.declare(nm, false, true)
						}
					}
				}
			}
		}
	case *ast.IfStmt:
		w.push()
		if x.Init != nil {
			w.visitStmt(x.Init)
		}
		w.visitExpr(x.Cond)
		w.visitBlock(x.Body)
		if x.Else != nil {
			w.visitStmt(x.Else)
		}
		w.pop()
	case *ast.ForStmt:
		w.push()
		if x.Init != nil {
			w.visitStmt(x.Init)
		}
		w.visitExpr(x.Cond)
		if x.Post != nil {
			w.visitStmt(x.Post)
		}
		if fc != nil {
			fc.loopDepth++
		}
		w.visitBlock(x.Body)
		if fc != nil {
			fc.loopDepth--
		}
		w.pop()
	case *ast.RangeStmt:
		w.visitExpr(x.X)
		w.push()
		if x.Tok == token.DEFINE {
			if id, ok := x.Key.(*ast.Ident); ok {
				w.declare(id, false, false)
			}
			if id, ok := x.Value.(*ast.Ident); ok {
				w.declare(id, false, false)
			}
		} else {
			w.visitAssignTarget(x.Key)
			w.visitAssignTarget(x.Value)
		}
		if fc != nil {
			fc.loopDepth++
		}
		w.visitBlock(x.Body)
		if fc != nil {
			fc.loopDepth--
		}
		w.pop()
	case *ast.SwitchStmt:
		w.push()
		if x.Init != nil {
			w.visitStmt(x.Init)
		}
		w.visitExpr(x.Tag)
		w.checkSwitchDefaults(x.Body, "switch")
		if fc != nil {
			fc.switchDepth++
		}
		w.visitBlock(x.Body)
		if fc != nil {
			fc.switchDepth--
		}
		w.pop()
	case *ast.TypeSwitchStmt:
		w.push()
		if x.Init != nil {
			w.visitStmt(x.Init)
		}
		if as, ok := x.Assign.(*ast.AssignStmt); ok && as.Tok == token.DEFINE {
			for _, r := range as.Rhs {
				w.visitExpr(r)
			}
			for _, lhs := range as.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					w.declare(id, false, false)
				}
			}
		} else {
			w.visitStmt(x.Assign)
		}
		w.checkSwitchDefaults(x.Body, "switch")
		if fc != nil {
			fc.switchDepth++
		}
		w.visitBlock(x.Body)
		if fc != nil {
			fc.switchDepth--
		}
		w.pop()
	case *ast.CaseClause:
		for _, expr := range x.List {
			w.visitExpr(expr)
		}
		w.push()
		for _, bodyStmt := range x.Body {
			w.visitStmt(bodyStmt)
		}
		w.pop()
	case *ast.SelectStmt:
		w.checkSelectDefaults(x.Body)
		if fc != nil {
			fc.selectDepth++
		}
		w.visitBlock(x.Body)
		if fc != nil {
			fc.selectDepth--
		}
	case *ast.CommClause:
		w.push()
		if x.Comm != nil {
			w.visitStmt(x.Comm)
		}
		for _, bodyStmt := range x.Body {
			w.visitStmt(bodyStmt)
		}
		w.pop()
	}
}

func (w *localScopeWalker) checkSwitchDefaults(body *ast.BlockStmt, kind string) {
	if body == nil {
		return
	}
	defaults := 0
	for _, st := range body.List {
		if cc, ok := st.(*ast.CaseClause); ok && len(cc.List) == 0 {
			defaults++
			if defaults > 1 {
				pos := w.fset.Position(cc.Pos())
				w.diags = append(w.diags, Diagnostic{
					Code:     "GO-SWITCH",
					Severity: SevError,
					Message:  fmt.Sprintf("multiple defaults in %s", kind),
					FilePath: w.filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			}
		}
	}
}

func (w *localScopeWalker) checkSelectDefaults(body *ast.BlockStmt) {
	if body == nil {
		return
	}
	defaults := 0
	for _, st := range body.List {
		if cc, ok := st.(*ast.CommClause); ok && cc.Comm == nil {
			defaults++
			if defaults > 1 {
				pos := w.fset.Position(cc.Pos())
				w.diags = append(w.diags, Diagnostic{
					Code:     "GO-SWITCH",
					Severity: SevError,
					Message:  "multiple defaults in select",
					FilePath: w.filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			}
		}
	}
}

func stmtHasBreakOut(s ast.Stmt) bool {
	if s == nil {
		return false
	}
	switch x := s.(type) {
	case *ast.BranchStmt:
		return x.Tok == token.BREAK
	case *ast.BlockStmt:
		for _, st := range x.List {
			if stmtHasBreakOut(st) {
				return true
			}
		}
	case *ast.IfStmt:
		if stmtHasBreakOut(x.Body) || stmtHasBreakOut(x.Else) {
			return true
		}
	case *ast.LabeledStmt:
		return stmtHasBreakOut(x.Stmt)
	case *ast.CaseClause:
		for _, st := range x.Body {
			if b, ok := st.(*ast.BranchStmt); ok && b.Tok == token.BREAK && b.Label != nil {
				return true
			}
			if _, ok := st.(*ast.BranchStmt); !ok && stmtHasBreakOut(st) {
				return true
			}
		}
	case *ast.CommClause:
		for _, st := range x.Body {
			if b, ok := st.(*ast.BranchStmt); ok && b.Tok == token.BREAK && b.Label != nil {
				return true
			}
			if _, ok := st.(*ast.BranchStmt); !ok && stmtHasBreakOut(st) {
				return true
			}
		}
	case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		// Unlabeled break inside nested loop/switch only exits inner construct, not outer loop;
		// conservative check for labeled break is handled cleanly below.
		found := false
		ast.Inspect(x, func(n ast.Node) bool {
			if b, ok := n.(*ast.BranchStmt); ok && b.Tok == token.BREAK && b.Label != nil {
				found = true
				return false
			}
			return true
		})
		return found
	}
	return false
}

func stmtListTerminates(list []ast.Stmt) bool {
	for i := len(list) - 1; i >= 0; i-- {
		if _, isEmpty := list[i].(*ast.EmptyStmt); isEmpty {
			continue
		}
		return stmtTerminates(list[i])
	}
	return false
}

func stmtTerminates(s ast.Stmt) bool {
	if s == nil {
		return false
	}
	switch x := s.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.ExprStmt:
		if call, ok := unwrapParens(x.X).(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
				return true
			}
		}
		return false
	case *ast.BlockStmt:
		return stmtListTerminates(x.List)
	case *ast.LabeledStmt:
		return stmtTerminates(x.Stmt)
	case *ast.BranchStmt:
		return x.Tok == token.GOTO
	case *ast.IfStmt:
		return stmtTerminates(x.Body) && x.Else != nil && stmtTerminates(x.Else)
	case *ast.ForStmt:
		return x.Cond == nil && !stmtHasBreakOut(x.Body)
	case *ast.SwitchStmt:
		if x.Body == nil {
			return false
		}
		hasDefault := false
		for i, st := range x.Body.List {
			cc, ok := st.(*ast.CaseClause)
			if !ok {
				continue
			}
			if len(cc.List) == 0 {
				hasDefault = true
			}
			// Explicit fallthrough relies on next clause
			if len(cc.Body) > 0 {
				if br, ok := cc.Body[len(cc.Body)-1].(*ast.BranchStmt); ok && br.Tok == token.FALLTHROUGH && i+1 < len(x.Body.List) {
					continue
				}
			}
			if !stmtListTerminates(cc.Body) || stmtHasBreakOut(cc) {
				return false
			}
		}
		return hasDefault
	case *ast.TypeSwitchStmt:
		if x.Body == nil {
			return false
		}
		hasDefault := false
		for _, st := range x.Body.List {
			cc, ok := st.(*ast.CaseClause)
			if !ok {
				continue
			}
			if len(cc.List) == 0 {
				hasDefault = true
			}
			if !stmtListTerminates(cc.Body) || stmtHasBreakOut(cc) {
				return false
			}
		}
		return hasDefault
	case *ast.SelectStmt:
		if x.Body == nil || len(x.Body.List) == 0 {
			return false
		}
		for _, st := range x.Body.List {
			cc, ok := st.(*ast.CommClause)
			if !ok {
				continue
			}
			if !stmtListTerminates(cc.Body) || stmtHasBreakOut(cc) {
				return false
			}
		}
		return true
	}
	return false
}

func analyzeGoFuncLocals(fset *token.FileSet, filePath string, lines []string, recv *ast.FieldList, fnType *ast.FuncType, body *ast.BlockStmt) []Diagnostic {
	w := localScopeWalker{
		fset:     fset,
		filePath: filePath,
		lines:    lines,
	}
	// Outer parameter / receiver scope (params may be unused in Go and shadow inside closures)
	w.push()
	fc := w.pushFunc(fnType)
	w.declareFieldList(recv)
	if fnType != nil {
		w.declareFieldList(fnType.Params)
		w.declareFieldList(fnType.Results)
	}
	w.visitBlock(body)
	if fc.retCount > 0 && body != nil && !stmtTerminates(body) {
		pos := fset.Position(body.Rbrace)
		w.diags = append(w.diags, Diagnostic{
			Code:     "GO-RETURN",
			Severity: SevError,
			Message:  "missing return",
			FilePath: filePath,
			Line:     pos.Line,
			Col:      pos.Column,
		})
	}
	w.popFunc()
	w.pop()

	for _, v := range w.allVars {
		if v.used {
			continue
		}
		var fix *QuickFix
		if v.line-1 >= 0 && v.line-1 < len(lines) {
			ln := lines[v.line-1]
			idx := v.col - 1
			if idx >= 0 && idx+len(v.name) <= len(ln) && ln[idx:idx+len(v.name)] == v.name {
				repl := ln[:idx] + "_" + ln[idx+len(v.name):]
				if relEq := strings.Index(repl[idx:], ":="); relEq >= 0 {
					eqIdx := idx + relEq
					if allBlankAssignLHS(repl[:eqIdx]) {
						repl = repl[:eqIdx] + "=" + repl[eqIdx+2:]
					}
				}
				fix = &QuickFix{
					Title:       fmt.Sprintf("Replace unused %q with `_`", v.name),
					Line:        v.line,
					Replacement: repl,
				}
			}
		}
		w.diags = append(w.diags, Diagnostic{
			Code:     "GO-UNUSED",
			Severity: SevError,
			Message:  fmt.Sprintf("declared and not used: %s", v.name),
			FilePath: filePath,
			Line:     v.line,
			Col:      v.col,
			Fix:      fix,
		})
	}
	return w.diags
}

func allBlankAssignLHS(lhs string) bool {
	s := strings.TrimSpace(lhs)
	for _, kw := range []string{"for ", "for\t", "if ", "if\t"} {
		if strings.HasPrefix(s, kw) {
			s = strings.TrimSpace(s[len(kw):])
			break
		}
	}
	parts := strings.Split(s, ",")
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		if strings.TrimSpace(p) != "_" {
			return false
		}
	}
	return true
}

// Complete produces context-aware Go AST completions at (line, col) (0-indexed).
func Complete(src string, line, col int, idx *ProjectIndex) []CompletionItem {
	lines := strings.Split(src, "\n")
	if line < 0 || line >= len(lines) {
		return nil
	}
	curLine := lines[line]
	if col > len(curLine) {
		col = len(curLine)
	}
	before := curLine[:col]

	// Check for selector expression "prefix.member"
	dotIdx := strings.LastIndex(before, ".")
	if dotIdx > 0 {
		memberPrefix := before[dotIdx+1:]
		if isIdentPrefix(memberPrefix) {
			recvName := extractTrailingIdent(before[:dotIdx])
			if recvName != "" {
				return completeSelector(recvName, memberPrefix, src, idx)
			}
		}
	}

	prefix := extractTrailingIdent(before)
	var items []CompletionItem
	seen := make(map[string]bool)

	// Project symbols
	if idx != nil {
		for _, sym := range idx.Symbols {
			if seen[sym.Name] {
				continue
			}
			if prefix == "" {
				seen[sym.Name] = true
				insert := sym.Name
				if sym.Kind == SymFunc || sym.Kind == SymMethod {
					insert = sym.Name + "()"
				}
				items = append(items, CompletionItem{
					Label:      sym.Name,
					Kind:       sym.Kind,
					Detail:     sym.Signature,
					Doc:        sym.Doc,
					InsertText: insert,
					Score:      100,
				})
			} else if res := fuzzy.Match(prefix, sym.Name); res.Matched {
				seen[sym.Name] = true
				insert := sym.Name
				if sym.Kind == SymFunc || sym.Kind == SymMethod {
					insert = sym.Name + "()"
				}
				items = append(items, CompletionItem{
					Label:      sym.Name,
					Kind:       sym.Kind,
					Detail:     sym.Signature,
					Doc:        sym.Doc,
					InsertText: insert,
					Score:      res.Score + 500,
				})
			}
		}
		// Stdlib package names from real cached GOROOT/src index
		if stdDocs := idx.activeStdlibDocs(); stdDocs != nil {
			for short, impPaths := range stdDocs.ByShortName {
				if seen[short] || short == "builtin" || len(impPaths) == 0 {
					continue
				}
				if prefix == "" || strings.HasPrefix(short, strings.ToLower(prefix)) {
					seen[short] = true
					impPath := impPaths[0]
					doc := stdDocs.PackageDocs[impPath]
					if doc == "" {
						doc = fmt.Sprintf("Go standard library package %q.", impPath)
					}
					items = append(items, CompletionItem{
						Label:      short,
						Kind:       SymPackage,
						Detail:     "stdlib " + impPath,
						Doc:        doc,
						InsertText: short + ".",
						Score:      scoreMatch(short, prefix) + 10,
					})
				}
			}
		}
	}

	// Go keywords & builtins
	for _, kw := range goKeywords {
		if seen[kw] {
			continue
		}
		if prefix != "" && strings.HasPrefix(kw, strings.ToLower(prefix)) {
			seen[kw] = true
			items = append(items, CompletionItem{
				Label:      kw,
				Kind:       SymType,
				Detail:     "Go keyword",
				Doc:        "Go language keyword.",
				InsertText: kw,
				Score:      scoreMatch(kw, prefix),
			})
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].Label < items[j].Label
	})
	if len(items) > 14 {
		items = items[:14]
	}
	return items
}

func completeSelector(recvName, memberPrefix, src string, idx *ProjectIndex) []CompletionItem {
	var items []CompletionItem
	if idx == nil {
		return nil
	}

	// 1. Check Go stdlib package selector (e.g. fmt., strings., sync., http.) from real cached GOROOT/src index
	if stdDocs := idx.activeStdlibDocs(); stdDocs != nil {
		if _, stdSyms, _ := stdDocs.LookupPackage(recvName); len(stdSyms) > 0 {
			for _, sym := range stdSyms {
				if sym.Receiver != "" || sym.Kind == SymField {
					continue
				}
				if memberPrefix == "" {
					insert := sym.Name
					if sym.Kind == SymFunc {
						insert += "()"
					}
					items = append(items, CompletionItem{
						Label:      sym.Name,
						Kind:       sym.Kind,
						Detail:     sym.Signature,
						Doc:        sym.Doc,
						InsertText: insert,
						Score:      100,
					})
				} else if res := fuzzy.Match(memberPrefix, sym.Name); res.Matched {
					insert := sym.Name
					if sym.Kind == SymFunc {
						insert += "()"
					}
					items = append(items, CompletionItem{
						Label:      sym.Name,
						Kind:       sym.Kind,
						Detail:     sym.Signature,
						Doc:        sym.Doc,
						InsertText: insert,
						Score:      res.Score + 300,
					})
				}
			}
		}
	}

	// 2. Infer local variable receiver type from source (e.g. calc := NewCalculator(...) -> Calculator)
	inferredType := inferLocalType(src, recvName, idx)
	for _, candidateType := range []string{recvName, inferredType} {
		if candidateType == "" {
			continue
		}
		for _, sym := range idx.ByReceiver[candidateType] {
			if memberPrefix == "" {
				insert := sym.Name
				if sym.Kind == SymMethod {
					insert += "()"
				}
				items = append(items, CompletionItem{
					Label:      sym.Name,
					Kind:       sym.Kind,
					Detail:     sym.Signature,
					Doc:        sym.Doc,
					InsertText: insert,
					Score:      150,
				})
			} else if res := fuzzy.Match(memberPrefix, sym.Name); res.Matched {
				insert := sym.Name
				if sym.Kind == SymMethod {
					insert += "()"
				}
				items = append(items, CompletionItem{
					Label:      sym.Name,
					Kind:       sym.Kind,
					Detail:     sym.Signature,
					Doc:        sym.Doc,
					InsertText: insert,
					Score:      res.Score + 600,
				})
			}
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].Label < items[j].Label
	})
	if len(items) > 14 {
		items = items[:14]
	}
	return items
}

func (idx *ProjectIndex) activeStdlibDocs() *StdlibDocIndex {
	if live := GetStdlibDocIndex(); live != nil {
		return live
	}
	if idx != nil {
		return idx.StdlibDocs
	}
	return nil
}

// HoverSymbol returns documentation for the identifier under the cursor from project AST
// or real parsed Go stdlib sources (cached in stdlib-docs.gob or parsed on demand from GOROOT/src).
func HoverSymbol(word string, idx *ProjectIndex) *Symbol {
	if word == "" || idx == nil {
		return nil
	}
	// Check exact project symbol first
	if syms := idx.ByName[word]; len(syms) > 0 {
		s := syms[0]
		return &s
	}
	// Check project receiver method (e.g. Calculator.Add)
	if strings.Contains(word, ".") {
		parts := strings.SplitN(word, ".", 2)
		if recvList, ok := idx.ByReceiver[parts[0]]; ok {
			for _, sym := range recvList {
				if sym.Name == parts[1] {
					s := sym
					return &s
				}
			}
		}
	}
	// Check real parsed Go stdlib index (from disk cache or background scan)
	if stdDocs := idx.activeStdlibDocs(); stdDocs != nil {
		if sym := stdDocs.LookupSymbol(word); sym != nil {
			return sym
		}
	}
	// On-demand single-package parse from GOROOT/src if full background scan hasn't finished yet
	if idx.FS != nil {
		if sym := lookupStdlibOnDemand(idx.FS, word); sym != nil {
			return sym
		}
	}
	// Live native lookups: Python inspect stdlib, C /usr/include headers, and AArch64 ISA
	if py := GetPythonDocIndex(false); py != nil {
		if e, ok := py.ByName[word]; ok {
			return pyDocEntryToSymbol(e)
		}
	}
	if ch := GetCHeaderIndex(false); ch != nil {
		if e, ok := ch.ByName[word]; ok {
			return &Symbol{
				Name: e.Name, Kind: SymFunc, Package: e.Module, Signature: e.Signature,
				Doc: e.Doc, FilePath: e.FilePath, Line: max(1, e.Line), Col: 1, Stdlib: true,
			}
		}
	}
	if sig, doc, ok := LookupAsmDoc(word); ok {
		return &Symbol{Name: word, Kind: SymFunc, Package: "aarch64/asm", Signature: sig, Doc: doc, Stdlib: true}
	}
	return nil
}

// FindDefinition locates the primary workspace definition for a symbol name.
func FindDefinition(word string, idx *ProjectIndex) *Symbol {
	if word == "" || idx == nil {
		return nil
	}
	if strings.Contains(word, ".") {
		parts := strings.SplitN(word, ".", 2)
		word = parts[1]
	}
	if syms := idx.ByName[word]; len(syms) > 0 {
		s := syms[0]
		return &s
	}
	return nil
}

// Reference describes an exact identifier occurrence across the Go project.
type Reference struct {
	FilePath string
	Line     int // 1-indexed
	Col      int // 1-indexed
	Preview  string
}

// FindReferences scans every .go file in projectRoot using Go's real go/scanner to find exact identifier references.
func FindReferences(fsys fs.FileSystem, projectRoot, symbolName string) []Reference {
	if symbolName == "" {
		return nil
	}
	if strings.Contains(symbolName, ".") {
		parts := strings.SplitN(symbolName, ".", 2)
		symbolName = parts[1]
	}
	files, err := fsys.WalkFiles(projectRoot)
	if err != nil {
		return nil
	}
	var refs []Reference
	ws := WorkspaceFor(projectRoot)
	for _, fp := range files {
		lang := DetectLang(fp)
		if lang == LangOther {
			continue
		}
		if has, known := ws.HasWord(fsys, fp, symbolName); known && !has {
			continue // the word index says the file does not mention it
		}
		src, readErr := fsys.ReadFile(fp)
		if readErr != nil {
			continue
		}
		lines := strings.Split(src, "\n")
		if lang == LangGo {
			fset := token.NewFileSet()
			file := fset.AddFile(fp, fset.Base(), len(src))
			var sc scanner.Scanner
			sc.Init(file, []byte(src), nil, 0)
			for {
				pos, tok, lit := sc.Scan()
				if tok == token.EOF {
					break
				}
				if tok == token.IDENT && lit == symbolName {
					p := fset.Position(pos)
					preview := ""
					if p.Line-1 >= 0 && p.Line-1 < len(lines) {
						preview = strings.TrimSpace(lines[p.Line-1])
					}
					refs = append(refs, Reference{
						FilePath: fp,
						Line:     p.Line,
						Col:      p.Column,
						Preview:  preview,
					})
				}
			}
			continue
		}
		// Comment- and string-safe identifier scan for C, Python, and Assembly files
		refs = append(refs, findIdentRefsTokenAware(lang, fp, src, symbolName)...)
	}
	return refs
}

// NameAt returns the identifier under (line, col).
func NameAt(src string, line, col int) string {
	lines := strings.Split(src, "\n")
	if line < 0 || line >= len(lines) {
		return ""
	}
	name, _, _ := identAt(lines[line], col)
	return name
}

// WordAt extracts the identifier (or pkg.Ident selector) under (line, col).
func WordAt(src string, line, col int) string {
	lines := strings.Split(src, "\n")
	if line < 0 || line >= len(lines) {
		return ""
	}
	s := lines[line]
	if len(s) == 0 {
		return ""
	}
	if col >= len(s) {
		col = len(s) - 1
	}
	if col < 0 {
		col = 0
	}
	isWordChar := func(b byte) bool {
		return unicode.IsLetter(rune(b)) || unicode.IsDigit(rune(b)) || b == '_' || b == '.'
	}
	if !isWordChar(s[col]) && col > 0 && isWordChar(s[col-1]) {
		col--
	}
	if !isWordChar(s[col]) {
		return ""
	}
	start := col
	for start > 0 && isWordChar(s[start-1]) {
		start--
	}
	end := col
	for end+1 < len(s) && isWordChar(s[end+1]) {
		end++
	}
	return strings.Trim(s[start:end+1], ".")
}

func inferLocalType(src, varName string, idx *ProjectIndex) string {
	fset := token.NewFileSet()
	file, _ := parser.ParseFile(fset, "infer.go", src, 0)
	if file == nil {
		return ""
	}
	found := ""
	ast.Inspect(file, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == varName && i < len(x.Rhs) {
					switch rhs := x.Rhs[i].(type) {
					case *ast.CallExpr:
						if fnId, ok := rhs.Fun.(*ast.Ident); ok {
							if strings.HasPrefix(fnId.Name, "New") {
								found = strings.TrimPrefix(fnId.Name, "New")
							} else if syms := idx.ByName[fnId.Name]; len(syms) > 0 {
								found = extractReturnStruct(syms[0].Signature)
							}
						}
					case *ast.UnaryExpr:
						if comp, ok := rhs.X.(*ast.CompositeLit); ok {
							found = exprToString(fset, comp.Type)
						}
					case *ast.CompositeLit:
						found = exprToString(fset, rhs.Type)
					}
				}
			}
		case *ast.FuncDecl:
			if x.Recv != nil {
				for _, fl := range x.Recv.List {
					for _, nm := range fl.Names {
						if nm.Name == varName {
							found = strings.TrimPrefix(exprToString(fset, fl.Type), "*")
						}
					}
				}
			}
		}
		return true
	})
	return strings.TrimPrefix(found, "*")
}

func extractReturnStruct(sig string) string {
	idx := strings.LastIndex(sig, ")")
	if idx < 0 || idx+1 >= len(sig) {
		return ""
	}
	ret := strings.TrimSpace(sig[idx+1:])
	ret = strings.TrimPrefix(ret, "*")
	fields := strings.Fields(ret)
	if len(fields) > 0 {
		return strings.Trim(fields[0], "(),*")
	}
	return ""
}

func formatFuncSignature(fset *token.FileSet, fn *ast.FuncDecl) string {
	var b bytes.Buffer
	b.WriteString("func ")
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		b.WriteString("(")
		_ = printer.Fprint(&b, fset, fn.Recv.List[0].Type)
		b.WriteString(") ")
	}
	b.WriteString(fn.Name.Name)
	_ = printer.Fprint(&b, fset, fn.Type)
	// Remove leading duplicate "func" produced by printer.Fprint(fn.Type)
	res := b.String()
	res = strings.Replace(res, fn.Name.Name+"func", fn.Name.Name, 1)
	return res
}

func exprToString(fset *token.FileSet, e ast.Expr) string {
	if e == nil {
		return ""
	}
	var b bytes.Buffer
	_ = printer.Fprint(&b, fset, e)
	return b.String()
}

func countFields(fl *ast.FieldList) int {
	if fl == nil {
		return 0
	}
	n := 0
	for _, f := range fl.List {
		if len(f.Names) == 0 {
			n++
		} else {
			n += len(f.Names)
		}
	}
	return n
}

func isIdentPrefix(s string) bool {
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

func extractTrailingIdent(s string) string {
	i := len(s)
	for i > 0 {
		r := rune(s[i-1])
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			i--
		} else {
			break
		}
	}
	return s[i:]
}

func scoreMatch(candidate, prefix string) int {
	if prefix == "" {
		return 10
	}
	if candidate == prefix {
		return 100
	}
	if strings.HasPrefix(candidate, prefix) {
		return 80 - len(candidate)/4
	}
	return 50 - len(candidate)/4
}

var goKeywords = []string{
	"break", "case", "chan", "const", "continue", "default", "defer", "else",
	"fallthrough", "for", "func", "go", "goto", "if", "import", "interface",
	"map", "package", "range", "return", "select", "struct", "switch", "type", "var",
	"append", "cap", "clear", "close", "copy", "delete", "len", "make", "max", "min", "new", "panic", "recover",
}

// analyzeGoStructuralAudit runs zero-compile AST structural checks inspired by ohmyGO and GoLand:
// - GO-MUTEX-COPY: sync.Mutex/RWMutex/WaitGroup/Once/Cond passed or received by value
// - GO-DEFER-LOOP: defer inside a for/range loop body
// - GO-TIME-AFTER: time.After inside a for/range loop body
// - GO-GOROUTINE-LEAK: go func() with an unbounded for {} loop and no exit path
// - GO-ERR-WRAP: fmt.Errorf formatting an error variable with %v/%s instead of %w (with automatic %w QuickFix)
// - GO-CTX-ORDER / GO-CTX-BG: context.Context parameter order and unguarded context.Background() inside a ctx-receiving function
// - GO-NIL-DEREF: flow-sensitive nil pointer dereference before error/nil guard or inside nil branch
// - GO-STRUCT-PAD: 64-bit struct field alignment & padding analyzer (fieldalignment)
func analyzeGoStructuralAudit(fset *token.FileSet, filePath string, lines []string, file *ast.File) []Diagnostic {
	if file == nil || strings.HasSuffix(filePath, "_test.go") {
		return nil
	}
	var diags []Diagnostic
	var stack []ast.Node

	isSyncLockType := func(e ast.Expr) (string, bool) {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name != "sync" {
			return "", false
		}
		switch sel.Sel.Name {
		case "Mutex", "RWMutex", "WaitGroup", "Once", "Cond":
			return sel.Sel.Name, true
		}
		return "", false
	}

	isCtxType := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && id.Name == "context" && sel.Sel.Name == "Context"
	}

	inLoop := func() bool {
		for i := len(stack) - 2; i >= 0; i-- {
			switch stack[i].(type) {
			case *ast.FuncLit, *ast.FuncDecl:
				return false
			case *ast.ForStmt, *ast.RangeStmt:
				return true
			}
		}
		return false
	}

	enclosingCtxParamName := func() string {
		for i := len(stack) - 2; i >= 0; i-- {
			var ft *ast.FuncType
			switch f := stack[i].(type) {
			case *ast.FuncDecl:
				ft = f.Type
			case *ast.FuncLit:
				ft = f.Type
			default:
				continue
			}
			if ft != nil && ft.Params != nil {
				for _, p := range ft.Params.List {
					if isCtxType(p.Type) {
						if len(p.Names) > 0 && p.Names[0].Name != "_" {
							return p.Names[0].Name
						}
						return "ctx"
					}
				}
			}
		}
		return ""
	}

	inNilCtxGuard := func(ctxName string) bool {
		for i := len(stack) - 2; i >= 0; i-- {
			switch n := stack[i].(type) {
			case *ast.FuncLit, *ast.FuncDecl:
				return false
			case *ast.IfStmt:
				if bin, ok := n.Cond.(*ast.BinaryExpr); ok && bin.Op == token.EQL {
					if l, lok := bin.X.(*ast.Ident); lok && l.Name == ctxName {
						if r, rok := bin.Y.(*ast.Ident); rok && r.Name == "nil" {
							return true
						}
					}
					if r, rok := bin.Y.(*ast.Ident); rok && r.Name == ctxName {
						if l, lok := bin.X.(*ast.Ident); lok && l.Name == "nil" {
							return true
						}
					}
				}
			}
		}
		return false
	}

	checkParams := func(ft *ast.FuncType) {
		if ft == nil || ft.Params == nil {
			return
		}
		for i, p := range ft.Params.List {
			if lockName, ok := isSyncLockType(p.Type); ok {
				pos := fset.Position(p.Pos())
				diags = append(diags, Diagnostic{
					Code:     "GO-MUTEX-COPY",
					Severity: SevError,
					Message:  fmt.Sprintf("sync.%s passed by value copies lock state; pass *sync.%s", lockName, lockName),
					FilePath: filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			}
			if isCtxType(p.Type) && i != 0 {
				pos := fset.Position(p.Pos())
				diags = append(diags, Diagnostic{
					Code:     "GO-CTX-ORDER",
					Severity: SevInfo,
					Message:  "context.Context should be the first parameter",
					FilePath: filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			}
		}
	}

	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch node := n.(type) {
		case *ast.FuncDecl:
			if node.Recv != nil {
				for _, r := range node.Recv.List {
					if lockName, ok := isSyncLockType(r.Type); ok {
						pos := fset.Position(r.Pos())
						diags = append(diags, Diagnostic{
							Code:     "GO-MUTEX-COPY",
							Severity: SevError,
							Message:  fmt.Sprintf("sync.%s used as a value receiver; use a pointer receiver (*sync.%s)", lockName, lockName),
							FilePath: filePath,
							Line:     pos.Line,
							Col:      pos.Column,
						})
					}
				}
			}
			checkParams(node.Type)
			if node.Body != nil {
				diags = append(diags, checkGoNilDeref(fset, filePath, node.Body)...)
			}
		case *ast.FuncLit:
			checkParams(node.Type)
			if node.Body != nil {
				diags = append(diags, checkGoNilDeref(fset, filePath, node.Body)...)
			}
		case *ast.TypeSpec:
			if diag, ok := checkGoStructPadding(fset, filePath, node); ok {
				diags = append(diags, diag)
			}
		case *ast.DeferStmt:
			if inLoop() {
				pos := fset.Position(node.Pos())
				diags = append(diags, Diagnostic{
					Code:     "GO-DEFER-LOOP",
					Severity: SevWarning,
					Message:  "defer inside a loop runs at function exit, not iteration end",
					FilePath: filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			}
		case *ast.GoStmt:
			if lit, ok := node.Call.Fun.(*ast.FuncLit); ok && hasUnboundedInfiniteLoop(lit.Body) {
				pos := fset.Position(node.Pos())
				diags = append(diags, Diagnostic{
					Code:     "GO-GOROUTINE-LEAK",
					Severity: SevWarning,
					Message:  "goroutine runs an infinite loop with no return, break, or channel exit",
					FilePath: filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			}
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkgID, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			switch {
			case pkgID.Name == "time" && sel.Sel.Name == "After" && inLoop():
				pos := fset.Position(node.Pos())
				diags = append(diags, Diagnostic{
					Code:     "GO-TIME-AFTER",
					Severity: SevWarning,
					Message:  "time.After inside a loop allocates a timer per iteration; reuse time.NewTimer",
					FilePath: filePath,
					Line:     pos.Line,
					Col:      pos.Column,
				})
			case pkgID.Name == "context" && (sel.Sel.Name == "Background" || sel.Sel.Name == "TODO"):
				if ctxName := enclosingCtxParamName(); ctxName != "" && !inNilCtxGuard(ctxName) {
					pos := fset.Position(node.Pos())
					diags = append(diags, Diagnostic{
						Code:     "GO-CTX-BG",
						Severity: SevWarning,
						Message:  fmt.Sprintf("context.%s() called inside a function that already receives %s", sel.Sel.Name, ctxName),
						FilePath: filePath,
						Line:     pos.Line,
						Col:      pos.Column,
					})
				}
			case pkgID.Name == "fmt" && sel.Sel.Name == "Errorf":
				if diag, ok := checkErrorfWrap(fset, filePath, lines, node); ok {
					diags = append(diags, diag)
				}
			}
		}
		return true
	})
	return diags
}

func hasUnboundedInfiniteLoop(body *ast.BlockStmt) bool {
	if body == nil {
		return false
	}
	for _, stmt := range body.List {
		f, ok := stmt.(*ast.ForStmt)
		if !ok || f.Cond != nil || f.Init != nil || f.Post != nil || f.Body == nil {
			continue
		}
		exits := false
		ast.Inspect(f.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ReturnStmt, *ast.SelectStmt, *ast.RangeStmt:
				exits = true
			case *ast.BranchStmt:
				if x.Tok == token.BREAK || x.Tok == token.GOTO {
					exits = true
				}
			case *ast.UnaryExpr:
				if x.Op == token.ARROW {
					exits = true
				}
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" && sel.Sel.Name == "Exit" {
						exits = true
					}
				}
			}
			return !exits
		})
		if !exits {
			return true
		}
	}
	return false
}

func isErrorVarIdent(name string) bool {
	return name == "err" || strings.HasSuffix(name, "Err") || strings.HasPrefix(name, "err")
}

func checkErrorfWrap(fset *token.FileSet, filePath string, lines []string, c *ast.CallExpr) (Diagnostic, bool) {
	if len(c.Args) < 2 {
		return Diagnostic{}, false
	}
	lit, ok := c.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return Diagnostic{}, false
	}
	formatStr, err := strconv.Unquote(lit.Value)
	if err != nil || strings.Contains(formatStr, "%w") {
		return Diagnostic{}, false
	}
	errArgName := ""
	for _, a := range c.Args[1:] {
		if id, ok := a.(*ast.Ident); ok && isErrorVarIdent(id.Name) {
			errArgName = id.Name
			break
		}
	}
	if errArgName == "" {
		return Diagnostic{}, false
	}
	pos := fset.Position(c.Pos())
	diag := Diagnostic{
		Code:     "GO-ERR-WRAP",
		Severity: SevInfo,
		Message:  fmt.Sprintf("fmt.Errorf formats %s without %%w; wrap with %%w so errors.Is/As work", errArgName),
		FilePath: filePath,
		Line:     pos.Line,
		Col:      pos.Column,
	}
	if newLit, ok := rewriteErrorfFormatLiteral(c, lit, formatStr); ok {
		litStart := fset.Position(lit.Pos())
		litEnd := fset.Position(lit.End())
		if litStart.Line == pos.Line && litEnd.Line == pos.Line && pos.Line >= 1 && pos.Line <= len(lines) {
			srcLine := lines[pos.Line-1]
			sCol := litStart.Column - 1
			eCol := litEnd.Column - 1
			if sCol >= 0 && eCol <= len(srcLine) && sCol < eCol && srcLine[sCol:eCol] == lit.Value {
				rewrittenLine := srcLine[:sCol] + newLit + srcLine[eCol:]
				diag.Fix = &QuickFix{
					Title:       "Wrap error with %w in fmt.Errorf",
					Line:        pos.Line,
					Replacement: rewrittenLine,
				}
			}
		}
	}
	return diag, true
}

func rewriteErrorfFormatLiteral(c *ast.CallExpr, lit *ast.BasicLit, formatStr string) (string, bool) {
	type printfVerb struct {
		start, end int
		plain      string
	}
	var verbs []printfVerb
	for i := 0; i < len(formatStr); i++ {
		if formatStr[i] != '%' {
			continue
		}
		start := i
		i++
		if i < len(formatStr) && formatStr[i] == '%' {
			continue
		}
		for i < len(formatStr) && strings.IndexByte("+-# 0123456789.", formatStr[i]) >= 0 {
			i++
		}
		if i >= len(formatStr) || formatStr[i] == '[' || formatStr[i] == '*' {
			return "", false
		}
		verbs = append(verbs, printfVerb{start: start, end: i + 1, plain: formatStr[start : i+1]})
	}
	if len(verbs) != len(c.Args)-1 {
		return "", false
	}
	target := -1
	for i, a := range c.Args[1:] {
		if id, ok := a.(*ast.Ident); ok && isErrorVarIdent(id.Name) {
			if target >= 0 {
				return "", false
			}
			target = i
		}
	}
	if target < 0 {
		return "", false
	}
	v := verbs[target]
	if v.plain != "%v" && v.plain != "%s" {
		return "", false
	}
	newFormat := formatStr[:v.start] + "%w" + formatStr[v.end:]
	if strings.HasPrefix(lit.Value, "`") {
		if strings.Contains(newFormat, "`") {
			return "", false
		}
		return "`" + newFormat + "`", true
	}
	return strconv.Quote(newFormat), true
}

type goNilVarState struct {
	definitelyNil bool
	errVar        string
}

func checkGoNilDeref(fset *token.FileSet, filePath string, body *ast.BlockStmt) []Diagnostic {
	if body == nil {
		return nil
	}
	var diags []Diagnostic
	state := make(map[string]goNilVarState)
	checkGoNilDerefStmts(fset, filePath, body.List, state, &diags)
	return diags
}

func cloneNilState(src map[string]goNilVarState) map[string]goNilVarState {
	dst := make(map[string]goNilVarState, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func isExplicitNilExpr(e ast.Expr) bool {
	e = unwrapParens(e)
	if id, ok := e.(*ast.Ident); ok && id.Name == "nil" {
		return true
	}
	if call, ok := e.(*ast.CallExpr); ok && len(call.Args) == 1 {
		if id, ok := unwrapParens(call.Args[0]).(*ast.Ident); ok && id.Name == "nil" {
			return true
		}
	}
	return false
}

func exprMentionsIdent(e ast.Expr, targets ...string) bool {
	if e == nil {
		return false
	}
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			for _, t := range targets {
				if t != "" && id.Name == t {
					found = true
					return false
				}
			}
		}
		return !found
	})
	return found
}

func matchNilEqualityCond(e ast.Expr) (varName string, isEqNil bool, ok bool) {
	bin, isBin := unwrapParens(e).(*ast.BinaryExpr)
	if !isBin || (bin.Op != token.EQL && bin.Op != token.NEQ) {
		return "", false, false
	}
	if l, lok := unwrapParens(bin.X).(*ast.Ident); lok {
		if r, rok := unwrapParens(bin.Y).(*ast.Ident); rok && r.Name == "nil" && l.Name != "nil" {
			return l.Name, bin.Op == token.EQL, true
		}
	}
	if r, rok := unwrapParens(bin.Y).(*ast.Ident); rok {
		if l, lok := unwrapParens(bin.X).(*ast.Ident); lok && l.Name == "nil" && r.Name != "nil" {
			return r.Name, bin.Op == token.EQL, true
		}
	}
	return "", false, false
}

func blockExitsEarly(b *ast.BlockStmt) bool {
	if b == nil || len(b.List) == 0 {
		return false
	}
	if stmtTerminates(b) {
		return true
	}
	for _, st := range b.List {
		switch x := st.(type) {
		case *ast.ReturnStmt, *ast.BranchStmt:
			return true
		case *ast.ExprStmt:
			if call, ok := x.X.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "panic" {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					name := sel.Sel.Name
					if name == "Exit" || strings.HasPrefix(name, "Fatal") || strings.HasPrefix(name, "Panic") {
						return true
					}
				}
			}
		}
	}
	return false
}

func scanNodeForNilDeref(fset *token.FileSet, filePath string, root ast.Node, state map[string]goNilVarState, diags *[]Diagnostic) {
	if root == nil || len(state) == 0 {
		return
	}
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		// Do not descend into nested closures or sub-blocks handled separately
		switch n.(type) {
		case *ast.FuncLit, *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			if n != root {
				return false
			}
		}
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := unwrapParens(x.X).(*ast.Ident); ok {
				if st, tracked := state[id.Name]; tracked {
					pos := fset.Position(x.Pos())
					msg := fmt.Sprintf("nil pointer dereference: %s.%s accessed while %s is nil", id.Name, x.Sel.Name, id.Name)
					if !st.definitelyNil && st.errVar != "" {
						msg = fmt.Sprintf("potential nil pointer dereference: %s.%s accessed before checking %s != nil", id.Name, x.Sel.Name, st.errVar)
					}
					*diags = append(*diags, Diagnostic{
						Code:     "GO-NIL-DEREF",
						Severity: SevWarning,
						Message:  msg,
						FilePath: filePath,
						Line:     pos.Line,
						Col:      pos.Column,
					})
					delete(state, id.Name)
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.MUL {
				if id, ok := unwrapParens(x.X).(*ast.Ident); ok {
					if st, tracked := state[id.Name]; tracked {
						pos := fset.Position(x.Pos())
						msg := fmt.Sprintf("nil pointer dereference: *%s dereferenced while %s is nil", id.Name, id.Name)
						if !st.definitelyNil && st.errVar != "" {
							msg = fmt.Sprintf("potential nil pointer dereference: *%s dereferenced before checking %s != nil", id.Name, st.errVar)
						}
						*diags = append(*diags, Diagnostic{
							Code:     "GO-NIL-DEREF",
							Severity: SevWarning,
							Message:  msg,
							FilePath: filePath,
							Line:     pos.Line,
							Col:      pos.Column,
						})
						delete(state, id.Name)
					}
				}
			} else if x.Op == token.AND {
				if id, ok := unwrapParens(x.X).(*ast.Ident); ok {
					delete(state, id.Name)
				}
			}
		}
		return true
	})
}

func checkGoNilDerefStmts(fset *token.FileSet, filePath string, stmts []ast.Stmt, state map[string]goNilVarState, diags *[]Diagnostic) {
	for _, st := range stmts {
		switch s := st.(type) {
		case *ast.ReturnStmt, *ast.BranchStmt:
			scanNodeForNilDeref(fset, filePath, s, state, diags)
			return

		case *ast.DeclStmt:
			gd, ok := s.Decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, val := range vs.Values {
					scanNodeForNilDeref(fset, filePath, val, state, diags)
				}
				_, isPtrType := vs.Type.(*ast.StarExpr)
				for i, nm := range vs.Names {
					if nm.Name == "_" {
						continue
					}
					if len(vs.Values) == 0 && isPtrType {
						state[nm.Name] = goNilVarState{definitelyNil: true}
					} else if i < len(vs.Values) && isExplicitNilExpr(vs.Values[i]) {
						state[nm.Name] = goNilVarState{definitelyNil: true}
					} else {
						delete(state, nm.Name)
					}
				}
			}

		case *ast.AssignStmt:
			for _, rhs := range s.Rhs {
				scanNodeForNilDeref(fset, filePath, rhs, state, diags)
			}
			for _, lhs := range s.Lhs {
				if _, isIdent := lhs.(*ast.Ident); !isIdent {
					scanNodeForNilDeref(fset, filePath, lhs, state, diags)
				}
			}
			if len(s.Lhs) == 2 && len(s.Rhs) == 1 {
				if _, isCall := unwrapParens(s.Rhs[0]).(*ast.CallExpr); isCall {
					id0, ok0 := s.Lhs[0].(*ast.Ident)
					id1, ok1 := s.Lhs[1].(*ast.Ident)
					if ok0 && ok1 && id0.Name != "_" && id1.Name != "_" && isErrorVarIdent(id1.Name) {
						state[id0.Name] = goNilVarState{errVar: id1.Name}
						continue
					}
				}
			}
			for i, lhs := range s.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
					if i < len(s.Rhs) && isExplicitNilExpr(s.Rhs[i]) {
						state[id.Name] = goNilVarState{definitelyNil: true}
					} else {
						delete(state, id.Name)
					}
				}
			}

		case *ast.IfStmt:
			if s.Init != nil {
				checkGoNilDerefStmts(fset, filePath, []ast.Stmt{s.Init}, state, diags)
			}
			scanNodeForNilDeref(fset, filePath, s.Cond, state, diags)

			// Clear any unchecked (ptr, err) variable whose err or ptr is inspected in s.Cond
			condVar, isEqNil, isSimpleNilCond := matchNilEqualityCond(s.Cond)
			thenState := cloneNilState(state)
			elseState := cloneNilState(state)

			for ptrName, stInfo := range state {
				if exprMentionsIdent(s.Cond, ptrName, stInfo.errVar) {
					delete(thenState, ptrName)
					delete(elseState, ptrName)
					// If condition is `if err != nil` and body does NOT exit early, ptr remains unchecked after the if!
					// If body exits early (or condition checks ptr/err cleanly), clear from outer state.
					if stInfo.errVar != "" && condVar == stInfo.errVar && !isEqNil && !blockExitsEarly(s.Body) {
						// `if err != nil { log.Println(err) }` without return: ptr is still unsafe!
						state[ptrName] = stInfo
					} else {
						delete(state, ptrName)
					}
				}
			}
			if isSimpleNilCond && condVar != "" && !isErrorVarIdent(condVar) {
				if isEqNil {
					// Inside `if ptr == nil { ... }`, ptr is definitely nil until reassigned or returned
					thenState[condVar] = goNilVarState{definitelyNil: true}
					delete(elseState, condVar)
					if blockExitsEarly(s.Body) {
						delete(state, condVar)
					}
				} else {
					delete(thenState, condVar)
				}
			}
			if s.Body != nil {
				checkGoNilDerefStmts(fset, filePath, s.Body.List, thenState, diags)
			}
			if s.Else != nil {
				switch eb := s.Else.(type) {
				case *ast.BlockStmt:
					checkGoNilDerefStmts(fset, filePath, eb.List, elseState, diags)
				case *ast.IfStmt:
					checkGoNilDerefStmts(fset, filePath, []ast.Stmt{eb}, elseState, diags)
				}
			}

		default:
			scanNodeForNilDeref(fset, filePath, s, state, diags)
		}
	}
}

func checkGoStructPadding(fset *token.FileSet, filePath string, ts *ast.TypeSpec) (Diagnostic, bool) {
	if ts == nil || ts.Name == nil {
		return Diagnostic{}, false
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok || st.Fields == nil || len(st.Fields.List) < 3 {
		return Diagnostic{}, false
	}
	type fieldMetric struct {
		size  int
		align int
	}
	var fields []fieldMetric
	for _, f := range st.Fields.List {
		sz, al, known := estimateGoTypeSizeAlign64(f.Type)
		if !known {
			return Diagnostic{}, false
		}
		count := len(f.Names)
		if count == 0 {
			count = 1
		}
		for i := 0; i < count; i++ {
			fields = append(fields, fieldMetric{size: sz, align: al})
		}
	}
	if len(fields) < 3 {
		return Diagnostic{}, false
	}

	calcLayout := func(list []fieldMetric) (totalSize int, padding int) {
		offset := 0
		maxAlign := 1
		sumData := 0
		for _, fm := range list {
			if fm.align > maxAlign {
				maxAlign = fm.align
			}
			if fm.align > 1 && offset%fm.align != 0 {
				offset += fm.align - (offset % fm.align)
			}
			offset += fm.size
			sumData += fm.size
		}
		if maxAlign > 1 && offset%maxAlign != 0 {
			offset += maxAlign - (offset % maxAlign)
		}
		return offset, offset - sumData
	}

	actualSize, actualPad := calcLayout(fields)
	sorted := make([]fieldMetric, len(fields))
	copy(sorted, fields)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].align != sorted[j].align {
			return sorted[i].align > sorted[j].align
		}
		return sorted[i].size > sorted[j].size
	})
	optimalSize, _ := calcLayout(sorted)
	saved := actualSize - optimalSize
	if saved < 8 {
		return Diagnostic{}, false
	}
	pos := fset.Position(ts.Name.Pos())
	return Diagnostic{
		Code:     "GO-STRUCT-PAD",
		Severity: SevInfo,
		Message:  fmt.Sprintf("struct %s is %dB (%dB padding) on 64-bit; reordering fields by alignment shrinks it to %dB (saves %dB)", ts.Name.Name, actualSize, actualPad, optimalSize, saved),
		FilePath: filePath,
		Line:     pos.Line,
		Col:      pos.Column,
	}, true
}

func estimateGoTypeSizeAlign64(e ast.Expr) (size int, align int, ok bool) {
	switch t := unwrapParens(e).(type) {
	case *ast.Ident:
		switch t.Name {
		case "bool", "byte", "uint8", "int8":
			return 1, 1, true
		case "uint16", "int16":
			return 2, 2, true
		case "uint32", "int32", "float32", "rune":
			return 4, 4, true
		case "int", "uint", "int64", "uint64", "float64", "uintptr", "complex64":
			return 8, 8, true
		case "string", "error", "any", "complex128":
			return 16, 8, true
		}
		return 0, 0, false
	case *ast.StarExpr, *ast.MapType, *ast.ChanType, *ast.FuncType:
		return 8, 8, true
	case *ast.InterfaceType:
		return 16, 8, true
	case *ast.ArrayType:
		if t.Len == nil {
			// Slice header: Data uintptr + Len int + Cap int = 24B
			return 24, 8, true
		}
		lit, isLit := t.Len.(*ast.BasicLit)
		if !isLit || lit.Kind != token.INT {
			return 0, 0, false
		}
		n, err := strconv.Atoi(lit.Value)
		if err != nil || n < 0 {
			return 0, 0, false
		}
		elemSz, elemAl, elemOK := estimateGoTypeSizeAlign64(t.Elt)
		if !elemOK {
			return 0, 0, false
		}
		return n * elemSz, elemAl, true
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			switch id.Name + "." + t.Sel.Name {
			case "time.Duration":
				return 8, 8, true
			case "time.Time":
				return 24, 8, true
			case "sync.Mutex", "sync.Once":
				return 8, 4, true
			case "sync.RWMutex":
				return 24, 4, true
			case "sync.WaitGroup":
				return 12, 4, true
			}
		}
		return 0, 0, false
	}
	return 0, 0, false
}
