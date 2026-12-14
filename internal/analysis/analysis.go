package analysis

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"go/types"
	"hash/maphash"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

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
	// Was is what the fix replaces: whole lines. If it is empty and hasWas is false, the fix replaces one line.
	Was    string
	hasWas bool
}

// Apply returns lines with the fix applied. It fails if they have changed since it was made.
func (f *QuickFix) Apply(lines []string) ([]string, bool) {
	first, n := f.Line-1, 1
	checkWas := f.hasWas || f.Was != ""
	if checkWas {
		n = strings.Count(f.Was, "\n") + 1
	}
	if first < 0 || first+n > len(lines) || checkWas && strings.Join(lines[first:first+n], "\n") != f.Was {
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
	EndCol   int // 1-indexed, where it ends on its line; 0 when that is not known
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

// lastGoText is the syntax tree of the Go text that was parsed last. Whether a file parses, its
// outline and what can be run in it are asked one after the other of the same text, at each key
// that changes it: the text is parsed once for all three.
var lastGoText struct {
	sync.Mutex
	path, src string
	fset      *token.FileSet
	file      *ast.File
	err       error
}

// parseGoText parses a Go file for what is read off it and never changed. The tree may be nil.
// AllErrors: a line that is being typed must not cost the file its outline (the parser gives a
// file up after ten errors otherwise). Nothing that is read off the tree asks what a name
// stands for, so the parser does not work that out.
func parseGoText(filePath, src string) (*token.FileSet, *ast.File) {
	fset, file, _ := parseGoTextErr(filePath, src)
	return fset, file
}

// parseGoTextErr is parseGoText with what the parser said. Nobody waits here for a file that
// another goroutine is parsing: the scan of a project must not hold up a key.
func parseGoTextErr(filePath, src string) (*token.FileSet, *ast.File, error) {
	last := &lastGoText
	last.Lock()
	if last.fset != nil && last.path == filePath && last.src == src {
		defer last.Unlock()
		return last.fset, last.file, last.err
	}
	last.Unlock()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, src, parser.ParseComments|parser.AllErrors|parser.SkipObjectResolution)
	last.Lock()
	last.path, last.src, last.fset, last.file, last.err = filePath, src, fset, file, err
	last.Unlock()
	return fset, file, err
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
	fset, file := parseGoText(filePath, src)
	if file == nil {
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
			sig := formatFuncSignature(d)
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
					var fields []Symbol // after the struct they are of, as they stand in the file
					if st, ok := s.Type.(*ast.StructType); ok {
						kind = SymStruct
						sig = fmt.Sprintf("type %s struct { %d fields }", s.Name.Name, countFields(st.Fields))
						if st.Fields != nil {
							for _, fl := range st.Fields.List {
								ft := exprToString(fset, fl.Type)
								fpos := fset.Position(fl.Pos())
								for _, nm := range fl.Names {
									fields = append(fields, Symbol{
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
					out = append(out, fields...)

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
	fset, file := parseGoText(filePath, src)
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

// AnalyzeFile checks a file as far as its own text tells: C, Python and assembly with their own
// tools, and Go for its syntax. What Go code means is checked with its package: the type checker
// finds the errors (AnalyzeGoPackage) and the analyzers the likely mistakes (AnalyzeGoVet).
func AnalyzeFile(filePath, src string) []Diagnostic {
	switch DetectLang(filePath) {
	case LangC:
		return AnalyzeCNative(filePath, src)
	case LangPython:
		return AnalyzePythonNative(filePath, src)
	case LangASM:
		return AnalyzeAsmNative(filePath, src)
	case LangGo:
		return goSyntaxErrors(filePath, src)
	}
	return nil
}

// goSyntaxErrors returns the syntax errors of a Go file: one for each mistake, as far as that can
// be told. After its first error the parser has lost its place, and what it reports from there
// on, often into the next function, follows from the first and is not there to be fixed: one
// line that is not finished yet makes four errors on average. So each declaration of the file is
// parsed on its own, and the first error of each that does not parse alone is the one told.
func goSyntaxErrors(filePath, src string) []Diagnostic {
	// Whether a file parses at all does not depend on how it is parsed, and most do.
	if _, _, err := parseGoTextErr(filePath, src); err == nil {
		return nil
	}
	diag := func(line, col int, msg string) Diagnostic {
		return Diagnostic{
			Code: "GO-SYNTAX", Severity: SevError, Message: msg,
			FilePath: filePath, Line: max(1, line), Col: max(1, col),
		}
	}
	var diags []Diagnostic
	starts := goDeclStarts(src)
	line := 0 // the lines before the chunk
	for i, start := range starts {
		end := len(src)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		if i > 0 {
			line += strings.Count(src[starts[i-1]:start], "\n")
		} else {
			line = strings.Count(src[:start], "\n")
		}
		if e := goChunkError(src[start:end], i == 0); e.bad {
			diags = append(diags, diag(e.line+line, e.col, e.msg))
		}
	}
	if len(diags) == 0 {
		// Each part parses alone: what is wrong lies between them.
		_, err := parser.ParseFile(token.NewFileSet(), filePath, src, parser.SkipObjectResolution)
		var list scanner.ErrorList
		if !errors.As(err, &list) || len(list) == 0 {
			return nil
		}
		diags = append(diags, diag(list[0].Pos.Line, list[0].Pos.Column, list[0].Msg))
	}
	return diags
}

// goChunkErr is the first error of a declaration parsed alone, by its line in the declaration
// from 0.
type goChunkErr struct {
	bad       bool
	line, col int
	msg       string
}

// goChunks remembers what the declarations that were parsed alone came to. A file that does not
// parse is asked about at each key until its line is finished, and all its declarations but
// the one being typed are as they were at the key before.
var goChunks = struct {
	sync.Mutex
	seed maphash.Seed
	seen map[goChunkKey]goChunkErr
}{seed: maphash.MakeSeed(), seen: make(map[goChunkKey]goChunkErr)}

type goChunkKey struct {
	hash  uint64
	size  int
	first bool
}

// goChunkError parses one declaration of a file alone; first tells the one that holds the
// package clause.
func goChunkError(chunk string, first bool) goChunkErr {
	key := goChunkKey{hash: maphash.String(goChunks.seed, chunk), size: len(chunk), first: first}
	goChunks.Lock()
	e, ok := goChunks.seen[key]
	goChunks.Unlock()
	if ok {
		return e
	}
	text, lead := chunk, 0
	if !first {
		text, lead = "package p\n"+chunk, 1
	}
	_, err := parser.ParseFile(token.NewFileSet(), "", text, parser.SkipObjectResolution)
	var part scanner.ErrorList
	if errors.As(err, &part) && len(part) > 0 {
		at := part[0]
		if rest := withoutTrailingComment(text); at.Pos.Offset >= len(rest) {
			// Something is still open where the declaration ends: that is told on its last
			// line, not on the comment of the next one or on its first line.
			at.Pos.Line = strings.Count(rest, "\n") + 1
			at.Pos.Column = len(rest) - strings.LastIndexByte(rest, '\n')
		}
		e = goChunkErr{bad: true, line: at.Pos.Line - lead, col: at.Pos.Column, msg: at.Msg}
	}
	goChunks.Lock()
	if len(goChunks.seen) > 1<<15 {
		clear(goChunks.seen) // of files that were closed long ago, for the most part
	}
	goChunks.seen[key] = e
	goChunks.Unlock()
	return e
}

// withoutTrailingComment cuts the empty lines and the line comments that a declaration ends
// with: they belong to the declaration that follows.
func withoutTrailingComment(chunk string) string {
	for {
		chunk = strings.TrimRight(chunk, " \t\r\n")
		nl := strings.LastIndexByte(chunk, '\n')
		if nl < 0 || !strings.HasPrefix(chunk[nl+1:], "//") {
			return chunk
		}
		chunk = chunk[:nl]
	}
}

// goDeclStarts returns where the declarations of a Go file begin, as offsets: the start of the
// file, and each func, type, var, const or import that stands at the start of a line, where gofmt
// puts a declaration and nothing else. It goes by the words the scanner finds, so that one inside
// a comment or a string over several lines does not count.
func goDeclStarts(src string) []int {
	starts := []int{0}
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var sc scanner.Scanner
	sc.Init(file, []byte(src), nil, 0)
	for {
		pos, tok, _ := sc.Scan()
		if tok == token.EOF {
			return starts
		}
		switch tok {
		case token.FUNC, token.TYPE, token.VAR, token.CONST, token.IMPORT:
			if off := file.Offset(pos); off > 0 && src[off-1] == '\n' {
				starts = append(starts, off)
			}
		}
	}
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
	return hoverSymbolIn("", word, idx)
}

// hoverSymbolIn is HoverSymbol for a name in a file of one language: the documentation of
// another language says nothing about it. A variable sum in Go is not the sum of Python, nor is
// len in Python the len of Go. Without a language, every one is asked.
func hoverSymbolIn(lang Lang, word string, idx *ProjectIndex) *Symbol {
	if word == "" || idx == nil {
		return nil
	}
	in := func(l Lang) bool { return lang == "" || lang == l }
	// Check exact project symbol first: one of the same language, if there is one
	if syms := idx.ByName[word]; len(syms) > 0 {
		s := syms[0]
		for _, c := range syms {
			if lang != "" && DetectLang(c.FilePath) == lang {
				s = c
				break
			}
		}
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
	if in(LangGo) {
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
	}
	// Live native lookups: Python inspect stdlib, C /usr/include headers, and AArch64 ISA
	if in(LangPython) {
		if py := GetPythonDocIndex(false); py != nil {
			if e, ok := py.ByName[word]; ok {
				return pyDocEntryToSymbol(e)
			}
		}
	}
	if in(LangC) {
		if ch := GetCHeaderIndex(false); ch != nil {
			if e, ok := ch.ByName[word]; ok {
				return &Symbol{
					Name: e.Name, Kind: SymFunc, Package: e.Module, Signature: e.Signature,
					Doc: e.Doc, FilePath: e.FilePath, Line: max(1, e.Line), Col: 1, Stdlib: true,
				}
			}
		}
	}
	if in(LangASM) {
		if sig, doc, ok := LookupAsmDoc(word); ok {
			return &Symbol{Name: word, Kind: SymFunc, Package: "aarch64/asm", Signature: sig, Doc: doc, Stdlib: true}
		}
	}
	return nil
}

// FindDefinition locates the primary workspace definition for a symbol name.
func FindDefinition(word string, idx *ProjectIndex) *Symbol {
	return findDefinitionFrom(word, "", "", idx)
}

// findDefinitionFrom is FindDefinition for a name used in a file. Where several declarations
// have the name and no type checker says which is meant, it is, in this order: the one a
// Python file imports it from, the one of the file itself, one of its directory in its
// language, one in its language, the first. The first of the project was taken whatever the
// file, so a jump from a use of total went to the total of another file.
func findDefinitionFrom(word, file, src string, idx *ProjectIndex) *Symbol {
	if word == "" || idx == nil {
		return nil
	}
	if strings.Contains(word, ".") {
		parts := strings.SplitN(word, ".", 2)
		word = parts[1]
	}
	module := ""
	if file != "" && DetectLang(file) == LangPython {
		if mod, name := pyImportedFrom(src, word); mod != "" {
			module, word = "/"+strings.ReplaceAll(mod, ".", "/"), name
		}
	}
	syms := idx.ByName[word]
	if len(syms) == 0 {
		return nil
	}
	lang, dir := DetectLang(file), path.Dir(file)
	best, bestRank := 0, -1
	for i, s := range syms {
		rank := 0
		switch {
		case file == "":
		case module != "" && (strings.HasSuffix(s.FilePath, module+".py") || strings.HasSuffix(s.FilePath, module+"/__init__.py")):
			rank = 4
		case s.FilePath == file:
			rank = 3
		case DetectLang(s.FilePath) == lang && path.Dir(s.FilePath) == dir:
			rank = 2
		case DetectLang(s.FilePath) == lang:
			rank = 1
		}
		if rank > bestRank {
			best, bestRank = i, rank
		}
	}
	s := syms[best]
	return &s
}

var rePyFromImport = regexp.MustCompile(`^\s*from\s+\.*([A-Za-z_][A-Za-z0-9_.]*)\s+import\s+(.*)$`)

// pyImportedFrom returns the module a Python file imports a name from and the name it has
// there, as in "from pkg.mod import total as t", or nothing.
func pyImportedFrom(src, name string) (module, original string) {
	lines := strings.Split(src, "\n")
	for i := 0; i < len(lines); i++ {
		m := rePyFromImport.FindStringSubmatch(stripLineComment(lines[i], "#"))
		if m == nil {
			continue
		}
		names := m[2]
		for strings.Contains(names, "(") && !strings.Contains(names, ")") && i+1 < len(lines) {
			i++ // the names go on in brackets over the lines that follow
			names += " " + stripLineComment(lines[i], "#")
		}
		for _, one := range strings.Split(strings.Trim(strings.TrimSpace(names), "()"), ",") {
			switch f := strings.Fields(one); {
			case len(f) == 1 && f[0] == name:
				return m[1], name
			case len(f) == 3 && f[1] == "as" && f[2] == name:
				return m[1], f[0]
			}
		}
	}
	return "", ""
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
	word, _, _, ok := runeSpanAt(lines[line], col, true)
	if !ok {
		return ""
	}
	return strings.Trim(word, ".")
}

// runeSpanAt decodes full UTF-8 runes around byte offset col so multi-byte identifiers are never
// sliced mid-codepoint.
func runeSpanAt(s string, col int, allowDot bool) (word string, start, end int, ok bool) {
	if len(s) == 0 {
		return "", 0, 0, false
	}
	if col >= len(s) {
		col = len(s) - 1
	}
	if col < 0 {
		col = 0
	}
	for col > 0 && !utf8.RuneStart(s[col]) {
		col--
	}
	isChar := func(r rune) bool {
		return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || (allowDot && r == '.'))
	}
	r, w := utf8.DecodeRuneInString(s[col:])
	if !isChar(r) && col > 0 {
		pr, pw := utf8.DecodeLastRuneInString(s[:col])
		if isChar(pr) {
			col -= pw
			r, w = pr, pw
		}
	}
	if !isChar(r) {
		return "", col, col, false
	}
	start = col
	for start > 0 {
		pr, pw := utf8.DecodeLastRuneInString(s[:start])
		if !isChar(pr) {
			break
		}
		start -= pw
	}
	end = col + w
	for end < len(s) {
		nr, nw := utf8.DecodeRuneInString(s[end:])
		if !isChar(nr) {
			break
		}
		end += nw
	}
	return s[start:end], start, end, true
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

// formatFuncSignature writes the signature of a function on one line. It is asked of each
// function of a file at each key that changes the file, so it writes the types itself, where
// go/printer set up a formatter for each: of the 65,543 functions of the standard library and
// of this program, 44 read differently, in the spaces within a struct, an interface or the
// length of an array, or in that they were written over several lines.
func formatFuncSignature(fn *ast.FuncDecl) string {
	var b strings.Builder
	b.WriteString("func ")
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		b.WriteString("(" + types.ExprString(fn.Recv.List[0].Type) + ") ")
	}
	b.WriteString(fn.Name.Name)
	if tp := fn.Type.TypeParams; tp != nil {
		b.WriteByte('[')
		writeSignatureFields(&b, tp)
		b.WriteByte(']')
	}
	b.WriteByte('(')
	writeSignatureFields(&b, fn.Type.Params)
	b.WriteByte(')')
	if res := fn.Type.Results; res != nil && len(res.List) > 0 {
		if len(res.List) == 1 && len(res.List[0].Names) == 0 {
			b.WriteString(" " + types.ExprString(res.List[0].Type))
		} else {
			b.WriteString(" (")
			writeSignatureFields(&b, res)
			b.WriteByte(')')
		}
	}
	return b.String()
}

func writeSignatureFields(b *strings.Builder, fl *ast.FieldList) {
	if fl == nil {
		return
	}
	for i, f := range fl.List {
		if i > 0 {
			b.WriteString(", ")
		}
		for j, n := range f.Names {
			if j > 0 {
				b.WriteString(", ")
			}
			b.WriteString(n.Name)
		}
		if len(f.Names) > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(types.ExprString(f.Type))
	}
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
		r, w := utf8.DecodeLastRuneInString(s[:i])
		if r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
			i -= w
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
