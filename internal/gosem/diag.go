package gosem

import (
	"fmt"
	"go/ast"
	"go/types"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/appends"
	"golang.org/x/tools/go/analysis/passes/asmdecl"
	"golang.org/x/tools/go/analysis/passes/assign"
	"golang.org/x/tools/go/analysis/passes/atomic"
	"golang.org/x/tools/go/analysis/passes/bools"
	"golang.org/x/tools/go/analysis/passes/buildtag"
	"golang.org/x/tools/go/analysis/passes/composite"
	"golang.org/x/tools/go/analysis/passes/copylock"
	"golang.org/x/tools/go/analysis/passes/deepequalerrors"
	"golang.org/x/tools/go/analysis/passes/defers"
	"golang.org/x/tools/go/analysis/passes/directive"
	"golang.org/x/tools/go/analysis/passes/errorsas"
	"golang.org/x/tools/go/analysis/passes/fieldalignment"
	"golang.org/x/tools/go/analysis/passes/framepointer"
	"golang.org/x/tools/go/analysis/passes/hostport"
	"golang.org/x/tools/go/analysis/passes/httpmux"
	"golang.org/x/tools/go/analysis/passes/httpresponse"
	"golang.org/x/tools/go/analysis/passes/ifaceassert"
	"golang.org/x/tools/go/analysis/passes/loopclosure"
	"golang.org/x/tools/go/analysis/passes/lostcancel"
	"golang.org/x/tools/go/analysis/passes/modernize"
	"golang.org/x/tools/go/analysis/passes/nilfunc"
	"golang.org/x/tools/go/analysis/passes/nilness"
	"golang.org/x/tools/go/analysis/passes/printf"
	"golang.org/x/tools/go/analysis/passes/reflectvaluecompare"
	"golang.org/x/tools/go/analysis/passes/scannererr"
	"golang.org/x/tools/go/analysis/passes/shift"
	"golang.org/x/tools/go/analysis/passes/sigchanyzer"
	"golang.org/x/tools/go/analysis/passes/slog"
	"golang.org/x/tools/go/analysis/passes/sortslice"
	"golang.org/x/tools/go/analysis/passes/sqlrowserr"
	"golang.org/x/tools/go/analysis/passes/stdmethods"
	"golang.org/x/tools/go/analysis/passes/stdversion"
	"golang.org/x/tools/go/analysis/passes/stringintconv"
	"golang.org/x/tools/go/analysis/passes/structtag"
	"golang.org/x/tools/go/analysis/passes/testinggoroutine"
	"golang.org/x/tools/go/analysis/passes/tests"
	"golang.org/x/tools/go/analysis/passes/timeformat"
	"golang.org/x/tools/go/analysis/passes/unmarshal"
	"golang.org/x/tools/go/analysis/passes/unreachable"
	"golang.org/x/tools/go/analysis/passes/unsafeptr"
	"golang.org/x/tools/go/analysis/passes/unusedresult"
	"golang.org/x/tools/go/analysis/passes/unusedwrite"
	"golang.org/x/tools/go/analysis/passes/waitgroup"
)

// Edit replaces the bytes [Start, End) of File with New.
type Edit struct {
	File       string
	Start, End int
	New        string
}

// Fix is a change that resolves a diagnostic.
type Fix struct {
	Title string
	Edits []Edit
}

// Diagnostic is a problem found in the source.
type Diagnostic struct {
	Loc
	Message  string
	Severity string // error, warning, info
	Source   string // "types", or the analyzer that found it
	Fixes    []Fix

	about string // the function whose error is not checked, by its full name
}

// Diagnostics returns the type errors of file. Without block it returns ErrNotReady rather than
// load packages. Errors that only follow from an import or a sibling file that could not be
// read are left out.
func (s *Snapshot) Diagnostics(file string, block bool) ([]Diagnostic, error) {
	view, pf, err := s.fileView(file, block)
	if err != nil {
		return nil, err
	}
	if len(pf.errs) > 0 || !pf.match {
		// A file that does not parse is reported by its syntax errors alone, and one that is not
		// built on this platform is not checked.
		return nil, nil
	}
	return view.typeErrors(pf.path), nil
}

func (v *View) typeErrors(file string) []Diagnostic {
	if v.dir == filepath.Join(v.e.env().gorootSrc, "builtin") {
		return nil // documentation in the shape of a package, which declares int as int
	}
	var out []Diagnostic
	unparsed := map[string]bool{}
	for _, pf := range v.files {
		if len(pf.errs) > 0 {
			unparsed[pf.path] = true // reported by its syntax errors alone
		}
	}
	for _, te := range v.errs {
		p := v.e.fset.Position(te.Pos)
		if p.Filename == "" || (file != "" && p.Filename != file) || !v.bodies[p.Filename] || unparsed[p.Filename] {
			continue
		}
		msg := strings.TrimSpace(te.Msg)
		if v.broken && (strings.Contains(msg, "undefined:") || strings.Contains(msg, "has no field or method")) {
			continue
		}
		// The type checker says where the other declaration is in an error of its own, which
		// follows: that belongs to the message.
		if strings.HasPrefix(te.Msg, "\t") {
			if n := len(out); n > 0 && !strings.Contains(out[n-1].Message, msg) {
				where := fmt.Sprintf("line %d", p.Line)
				if p.Filename != out[n-1].File {
					where = fmt.Sprintf("%s:%d", filepath.Base(p.Filename), p.Line)
				}
				out[n-1].Message += fmt.Sprintf(" (%s at %s)", msg, where)
			}
			continue
		}
		msg = readableTypeError(msg, p.Filename)
		out = append(out, Diagnostic{
			Loc: Loc{File: p.Filename, Line: max(1, p.Line), Col: max(1, p.Column)}, Message: msg,
			Severity: "error", Source: "types", Fixes: v.fixesFor(te, msg),
		})
	}
	return out
}

// readableTypeError makes a message of the type checker fit one line of the file it is shown in:
// what it has and wants follows a semicolon, and places are told by line, or by file name.
func readableTypeError(msg, file string) string {
	msg = strings.ReplaceAll(msg, "\n\t", "; ")
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.ReplaceAll(msg, file+":", "line ")
	return strings.ReplaceAll(msg, filepath.Dir(file)+string(filepath.Separator), "")
}

// diagEntry remembers the type errors of a package, so that asking again for a package that has
// not changed costs nothing even after its view was dropped.
type diagEntry struct {
	stamp  string
	deps   map[string]*declPkg
	byFile map[string][]Diagnostic
}

// PackageDiagnostics returns the type errors of every file of dir, by file.
func (s *Snapshot) PackageDiagnostics(dir string, block bool) (map[string][]Diagnostic, error) {
	e := s.e
	dir = filepath.Clean(dir)
	out := make(map[string][]Diagnostic)
	var firstErr error
	for _, v := range []variant{vTest, vXTest} {
		p, err := s.prepare(viewReq{kind: viewFull, dir: dir, variant: v}, block)
		if err != nil {
			if err == ErrNotReady {
				return nil, err
			}
			if firstErr == nil && v == vTest {
				firstErr = err
			}
			continue
		}
		e.mu.Lock()
		cached := e.diags[p.key]
		e.mu.Unlock()
		if cached == nil || cached.stamp != p.stamp || !sameDeps(cached.deps, p.deps) {
			view, err := s.build(p)
			if err != nil {
				continue
			}
			cached = &diagEntry{stamp: p.stamp, deps: p.deps, byFile: make(map[string][]Diagnostic)}
			for _, d := range view.typeErrors("") {
				cached.byFile[d.File] = append(cached.byFile[d.File], d)
			}
			e.mu.Lock()
			e.diags[p.key] = cached
			e.mu.Unlock()
		}
		for f, list := range cached.byFile {
			out[f] = append(out[f], list...)
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// vetAnalyzers find likely mistakes; modernizers suggest newer ways to write the same thing.
var vetAnalyzers = []*analysis.Analyzer{
	appends.Analyzer, assign.Analyzer, atomic.Analyzer, bools.Analyzer, composite.Analyzer,
	copylock.Analyzer, deepequalerrors.Analyzer, defers.Analyzer, directive.Analyzer,
	errorsas.Analyzer, hostport.Analyzer, httpresponse.Analyzer, ifaceassert.Analyzer,
	loopclosure.Analyzer, lostcancel.Analyzer, nilfunc.Analyzer, nilness.Analyzer, printf.Analyzer,
	reflectvaluecompare.Analyzer, shift.Analyzer, sigchanyzer.Analyzer, slog.Analyzer,
	sortslice.Analyzer, stdmethods.Analyzer, stringintconv.Analyzer, structtag.Analyzer,
	testinggoroutine.Analyzer, tests.Analyzer, timeformat.Analyzer, unmarshal.Analyzer,
	unreachable.Analyzer, unsafeptr.Analyzer, unusedresult.Analyzer, unusedwrite.Analyzer,
	waitgroup.Analyzer, httpmux.Analyzer, scannererr.Analyzer, sqlrowserr.Analyzer,
	asmdecl.Analyzer, framepointer.Analyzer, buildtag.Analyzer, stdversion.Analyzer,
}

// Checks says which findings are wanted besides those that are always made.
type Checks struct {
	Style  bool // matters of taste
	Errors bool // calls whose error nothing looks at
}

// Analyze runs the vet and modernize analyzers on the package of file and returns their findings
// by file. A package that does not type-check is not analyzed. It loads what it needs and can
// take a moment on a large package, so call it off the UI thread.
//
// The findings are warnings for likely mistakes and infos for what could be written in a newer
// way; with style, also infos for matters of taste. Generated files and lines that say //nolint
// are left alone.
func (s *Snapshot) Analyze(file string, c Checks) (map[string][]Diagnostic, error) {
	file = filepath.Clean(file)
	out := make(map[string][]Diagnostic)
	for _, view := range s.packageViews(filepath.Dir(file), true) {
		if len(view.errs) > 0 || view.broken {
			continue
		}
		for _, d := range s.runAnalyzers(view, vetAnalyzers, "warning", nil) {
			out[d.File] = append(out[d.File], d)
		}
		for _, d := range s.runAnalyzers(view, modernize.Suite, "info", nil) {
			out[d.File] = append(out[d.File], d)
		}
		for _, d := range s.unusedDecls(view) {
			out[d.File] = append(out[d.File], d)
		}
		if c.Errors {
			for _, d := range s.uncheckedErrors(view) {
				out[d.File] = append(out[d.File], d)
			}
		}
		if !c.Style {
			continue
		}
		for _, d := range s.runAnalyzers(view, styleAnalyzers, "info", nil) {
			if d.Source == fieldalignment.Analyzer.Name {
				if !strings.Contains(d.Message, "leading to a waste") {
					continue // no memory to gain: the allocator rounds the size up, or it is about what the collector scans
				}
				d.Fixes = nil // its fix drops the comments of the fields
			}
			out[d.File] = append(out[d.File], d)
		}
	}
	for f, list := range out {
		if list = s.quietFindings(f, list); len(list) == 0 {
			delete(out, f)
		} else {
			out[f] = list
		}
	}
	for _, list := range out {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].Line != list[j].Line {
				return list[i].Line < list[j].Line
			}
			return list[i].Col < list[j].Col
		})
	}
	return out, nil
}

type factKey struct {
	obj types.Object
	at  objKey // in place of obj where it has a position, which is the same in every package
	pkg *types.Package
	typ reflect.Type
}

// runAnalyzers is a small driver for go/analysis: one package, facts kept only within it, or in
// facts if that is not nil.
func (s *Snapshot) runAnalyzers(view *View, analyzers []*analysis.Analyzer, severity string, facts map[factKey]analysis.Fact) []Diagnostic {
	e := s.e
	var files []*ast.File
	for _, pf := range view.files {
		if f := view.syntax[pf.path]; f != nil {
			files = append(files, f)
		}
	}
	var mod *analysis.Module
	if m := e.moduleAt(e.moduleRootOf(view.dir)); m != nil {
		mod = &analysis.Module{Path: m.path, GoVersion: m.goVersion}
	}
	sizes := types.SizesFor("gc", runtime.GOARCH)
	var others []string // the assembly of the package, which declares its functions in Go
	if view.variant != vXTest {
		others = s.asmFiles(view.dir)
	}
	if facts == nil {
		facts = map[factKey]analysis.Fact{}
	}
	about := func(obj types.Object, fact analysis.Fact) factKey {
		if at, ok := e.keyOf(obj.Pos()); ok {
			return factKey{at: at, typ: reflect.TypeOf(fact)}
		}
		return factKey{obj: obj, typ: reflect.TypeOf(fact)}
	}
	results := map[*analysis.Analyzer]any{}
	failed := map[*analysis.Analyzer]bool{}
	var out []Diagnostic
	wanted := map[*analysis.Analyzer]bool{}
	for _, a := range analyzers {
		wanted[a] = true
	}

	var run func(a *analysis.Analyzer) bool
	run = func(a *analysis.Analyzer) (ok bool) {
		if _, done := results[a]; done {
			return true
		}
		if failed[a] {
			return false
		}
		failed[a] = true // until it succeeds; also stops a cycle
		pass := &analysis.Pass{
			Analyzer:   a,
			Fset:       e.fset,
			Files:      files,
			Pkg:        view.Pkg,
			TypesInfo:  view.Info,
			TypesSizes: sizes,
			Module:     mod,
			OtherFiles: others,
			ResultOf:   map[*analysis.Analyzer]any{},
			ReadFile:   func(name string) ([]byte, error) { return s.read(filepath.Clean(name)) },
			ImportObjectFact: func(obj types.Object, fact analysis.Fact) bool {
				return loadFact(facts, about(obj, fact), fact)
			},
			ImportPackageFact: func(pkg *types.Package, fact analysis.Fact) bool {
				return loadFact(facts, factKey{pkg: pkg, typ: reflect.TypeOf(fact)}, fact)
			},
			ExportObjectFact: func(obj types.Object, fact analysis.Fact) {
				facts[about(obj, fact)] = fact
			},
			AllObjectFacts:  func() []analysis.ObjectFact { return nil },
			AllPackageFacts: func() []analysis.PackageFact { return nil },
		}
		pass.ExportPackageFact = func(fact analysis.Fact) {
			facts[factKey{pkg: view.Pkg, typ: reflect.TypeOf(fact)}] = fact
		}
		pass.Report = func(d analysis.Diagnostic) {
			if !wanted[a] {
				return
			}
			if diag, ok := s.convertDiagnostic(a, d, severity); ok {
				out = append(out, diag)
			}
		}
		for _, req := range a.Requires {
			if !run(req) {
				return false
			}
			pass.ResultOf[req] = results[req]
		}
		defer func() {
			if recover() != nil {
				ok = false // an analyzer that cannot cope with this code says nothing
			}
		}()
		res, err := a.Run(pass)
		if err != nil {
			return false
		}
		results[a] = res
		delete(failed, a)
		return true
	}
	for _, a := range analyzers {
		run(a)
	}
	return out
}

func loadFact(facts map[factKey]analysis.Fact, key factKey, into analysis.Fact) bool {
	stored, ok := facts[key]
	if !ok {
		return false
	}
	dst, src := reflect.ValueOf(into), reflect.ValueOf(stored)
	if dst.Kind() != reflect.Pointer || src.Kind() != reflect.Pointer {
		return false
	}
	dst.Elem().Set(src.Elem())
	return true
}

func (s *Snapshot) convertDiagnostic(a *analysis.Analyzer, d analysis.Diagnostic, severity string) (Diagnostic, bool) {
	e := s.e
	p := e.fset.Position(d.Pos)
	if p.Filename == "" {
		return Diagnostic{}, false
	}
	out := Diagnostic{
		Loc: Loc{File: p.Filename, Line: max(1, p.Line), Col: max(1, p.Column)}, Message: d.Message,
		Severity: severity, Source: a.Name,
	}
	for _, sf := range d.SuggestedFixes {
		fix := Fix{Title: sf.Message}
		usable := len(sf.TextEdits) > 0
		for _, te := range sf.TextEdits {
			start := e.fset.Position(te.Pos)
			end := start
			if te.End.IsValid() {
				end = e.fset.Position(te.End)
			}
			if start.Filename == "" || end.Filename != start.Filename {
				usable = false
				break
			}
			fix.Edits = append(fix.Edits, Edit{File: start.Filename, Start: start.Offset, End: end.Offset, New: string(te.NewText)})
		}
		if usable {
			if fix.Title == "" {
				fix.Title = fmt.Sprintf("Fix (%s)", a.Name)
			}
			out.Fixes = append(out.Fixes, fix)
		}
	}
	return out, true
}

// ApplyEdits applies edits (of one file, non-overlapping) to src.
func ApplyEdits(src string, edits []Edit) (string, bool) {
	sorted := append([]Edit(nil), edits...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Start != sorted[j].Start {
			return sorted[i].Start < sorted[j].Start
		}
		return sorted[i].End < sorted[j].End
	})
	var b strings.Builder
	at := 0
	for _, ed := range sorted {
		if ed.Start < at || ed.End < ed.Start || ed.End > len(src) {
			return "", false
		}
		b.WriteString(src[at:ed.Start])
		b.WriteString(ed.New)
		at = ed.End
	}
	b.WriteString(src[at:])
	return b.String(), true
}
