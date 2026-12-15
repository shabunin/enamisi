package analysis

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/gosem"
)

// Sem answers questions about what source code means: what a name refers to, what can be typed
// at the cursor, where something is used. Go is answered by the type checker (package gosem), C by
// clangd if it is installed, the other languages by their indexes. Every editor feature asks through it, so a language
// gets smarter in one place.
type Sem struct {
	FS    fs.FileSystem
	Root  string
	Index *ProjectIndex
	// Unsaved holds the content of open buffers that differ from the files on disk.
	Unsaved map[string]string
	// Wait is how long another program may take for an answer, if not a moment.
	Wait time.Duration
	// Ctx, if not nil, ends questions to other programs when it is done.
	Ctx context.Context
}

// osFS is the real filesystem, which is the only one the Go engine reads.
var osFS fs.FileSystem = fs.NewOSFS()

const maxGoEngines = 8

var (
	goEngineMu    sync.Mutex
	goEngines     = map[string]*gosem.Engine{}
	goEngineOrder []string
)

// GoEngine returns the semantic engine of the project at root, creating it on first use.
func GoEngine(root string) *gosem.Engine {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	goEngineMu.Lock()
	var evicted []*gosem.Engine
	e := goEngines[root]
	if e == nil {
		for len(goEngines) >= maxGoEngines && len(goEngineOrder) > 0 {
			oldRoot := goEngineOrder[0]
			goEngineOrder = goEngineOrder[1:]
			if old := goEngines[oldRoot]; old != nil {
				evicted = append(evicted, old)
			}
			delete(goEngines, oldRoot)
		}
		ws := WorkspaceFor(root)
		e = gosem.New(gosem.Options{Root: root, HasWord: func(p, word string) (bool, bool) {
			return ws.HasWord(osFS, p, word)
		}})
		goEngines[root] = e
		goEngineOrder = append(goEngineOrder, root)
	} else {
		for i, r := range goEngineOrder {
			if r == root {
				goEngineOrder = append(append(goEngineOrder[:i], goEngineOrder[i+1:]...), root)
				break
			}
		}
	}
	goEngineMu.Unlock()
	for _, old := range evicted {
		old.Close()
	}
	return e
}

// CloseProject releases cached semantic state for a project root that is no longer open.
func CloseProject(root string) {
	if root == "" {
		return
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	goEngineMu.Lock()
	old := goEngines[root]
	delete(goEngines, root)
	for i, r := range goEngineOrder {
		if r == root {
			goEngineOrder = append(goEngineOrder[:i], goEngineOrder[i+1:]...)
			break
		}
	}
	goEngineMu.Unlock()
	if old != nil {
		old.Close()
	}
	dropWorkspace(root)
}

// InvalidateGo tells the engine of root that files on disk may have changed.
func InvalidateGo(root string) {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	goEngineMu.Lock()
	e := goEngines[root]
	goEngineMu.Unlock()
	if e != nil {
		e.Invalidate()
	}
}

// goSnapshot returns the project as the type checker should see it: the files on disk, with
// overlays and the given content of file in their place. It is nil for anything but Go on disk.
func goSnapshot(fsys fs.FileSystem, root, file, src string, overlays map[string]string) *gosem.Snapshot {
	return goSnapshotOpt(fsys, root, file, src, true, overlays)
}

func goSnapshotOpt(fsys fs.FileSystem, root, file, src string, haveSrc bool, overlays map[string]string) *gosem.Snapshot {
	if file == "" || DetectLang(file) != LangGo || (fsys != nil && !fsys.IsOS()) || !filepath.IsAbs(file) {
		return nil
	}
	if root == "" {
		root = filepath.Dir(file)
	}
	ov := make(map[string]string, len(overlays)+1)
	for p, content := range overlays {
		ov[p] = strings.ReplaceAll(content, "\r\n", "\n")
	}
	if haveSrc {
		ov[file] = strings.ReplaceAll(src, "\r\n", "\n")
	}
	return GoEngine(root).Snapshot(ov)
}

func (s Sem) goSnap(file, src string) *gosem.Snapshot {
	return goSnapshot(s.FS, s.Root, file, src, s.Unsaved)
}

// WarmGo loads the packages that files depend on. It can take a second or two for a project
// that was just opened; call it off the UI thread.
func WarmGo(fsys fs.FileSystem, root string, files []string, overlays map[string]string) {
	for _, fp := range files {
		src, haveSrc := overlays[fp]
		if snap := goSnapshotOpt(fsys, root, fp, src, haveSrc, overlays); snap != nil {
			_ = snap.Warm(fp)
		}
	}
}

func symbolKind(kind string) SymbolKind {
	switch kind {
	case "func", "method", "struct", "interface", "type", "const", "var", "field", "package":
		return SymbolKind(kind)
	case "keyword":
		return SymType
	}
	return SymVar
}

func objectSymbol(o *gosem.Object) *Symbol {
	if o == nil {
		return nil
	}
	return &Symbol{
		Name: o.Name, Kind: symbolKind(o.Kind), Package: o.Pkg, Receiver: o.Receiver,
		Signature: o.Signature, Doc: o.Doc, FilePath: o.Decl.File, Line: o.Decl.Line, Col: o.Decl.Col,
		Stdlib: o.Std,
	}
}

// Definition returns the declaration of the name at a 0-based line and byte column.
func (s Sem) Definition(file, src string, line, col int) *Symbol {
	if snap := s.goSnap(file, src); snap != nil {
		if o, err := snap.Definition(file, line, col); err == nil && o != nil && o.Decl.Valid() {
			return objectSymbol(o)
		}
	}
	if q, cancel := s.clangd(file, src, line, col); q != nil {
		defer cancel()
		if sym := q.definition(); sym != nil {
			return sym
		}
	}
	if q, cancel := s.jedi(file, src, line, col); q != nil {
		defer cancel()
		if sym := q.definition(); sym != nil {
			return sym
		}
	}
	if _, o := s.goAsmDecl(file, src, line, col); o != nil {
		return objectSymbol(o)
	}
	return ResolveDefinition(s.FS, file, src, line, col, s.Index)
}

// TypeDefinition returns the declaration of the type of what is at the cursor.
func (s Sem) TypeDefinition(file, src string, line, col int) *Symbol {
	if snap := s.goSnap(file, src); snap != nil {
		if o, err := snap.TypeDefinition(file, line, col); err == nil && o != nil && o.Decl.Valid() {
			return objectSymbol(o)
		}
	}
	if q, cancel := s.clangd(file, src, line, col); q != nil {
		defer cancel()
		return q.typeDefinition()
	}
	if q, cancel := s.jedi(file, src, line, col); q != nil {
		defer cancel()
		return q.typeDefinition()
	}
	return nil
}

// Hover returns the declaration and documentation of the name at the cursor.
func (s Sem) Hover(file, src string, line, col int) *Symbol {
	if snap := s.goSnap(file, src); snap != nil {
		if o, err := snap.Hover(file, line, col); err == nil && o != nil {
			return objectSymbol(o)
		}
	}
	if q, cancel := s.clangd(file, src, line, col); q != nil {
		defer cancel()
		if sym := q.hover(); sym != nil {
			return sym
		}
	}
	if q, cancel := s.jedi(file, src, line, col); q != nil {
		defer cancel()
		if sym := q.hover(); sym != nil {
			return sym
		}
	}
	if _, o := s.goAsmDecl(file, src, line, col); o != nil {
		return objectSymbol(o)
	}
	return ResolveHover(s.FS, file, src, line, col, s.Index)
}

// maxCompletions bounds the candidates handed to the popup, which scrolls.
const maxCompletions = 60

// Complete returns completion candidates for the cursor. ready is false when the Go packages
// are still loading and the answer came from the name index instead; WarmGo then helps. For
// Python it is false when Jedi takes longer than s.Wait: then there is nothing.
func (s Sem) Complete(file, src string, line, col int) (items []CompletionItem, ready bool) {
	if q, cancel := s.clangd(file, src, line, col); q != nil {
		defer cancel()
		if items, err := q.complete(); err == nil {
			return items, true
		}
	}
	if q, cancel := s.jedi(file, src, line, col); q != nil {
		defer cancel()
		items, err := q.complete()
		if err == nil {
			return items, true
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, false // what it would be is better guessed by Jedi, given time
		}
	}
	switch DetectLang(file) {
	case LangASM, LangC, LangPython:
		return CompleteNative(file, src, line, col, s.Index), true
	}
	if snap := s.goSnap(file, src); snap != nil {
		got, err := snap.Complete(file, line, col, maxCompletions)
		if err == nil {
			for _, c := range got {
				kind := symbolKind(c.Kind)
				detail := c.Detail
				if c.Kind == "keyword" {
					detail = "keyword"
				}
				items = append(items, CompletionItem{
					Label: c.Label, Kind: kind, Detail: detail, Doc: c.Doc, InsertText: c.Insert,
					Score: c.Score, AddImport: c.Import, ReplaceLen: c.Replace,
				})
			}
			return items, true
		}
		if err != gosem.ErrNotReady {
			return nil, true
		}
		return CompleteWithFS(s.FS, src, line, col, s.Index), false
	}
	return CompleteWithFS(s.FS, src, line, col, s.Index), true
}

// SemReference is a use of a name, as found by the type checker.
type SemReference struct {
	Reference
	Decl bool   // the declaration itself
	Func string // the enclosing function
}

// References finds the uses of the name at the cursor. For Go, for C with clangd and for Python with
// Jedi, these are the identifiers that denote the same declaration; otherwise, the occurrences of
// the name.
func (s Sem) References(file, src string, line, col int) (name string, refs []SemReference) {
	snap := s.goSnap(file, src)
	if asmSnap, o := s.goAsmDecl(file, src, line, col); o != nil {
		snap, file, line, col = asmSnap, o.Decl.File, o.Decl.Line-1, o.Decl.Col-1 // as at its Go declaration
	}
	if snap != nil {
		if target, found, err := snap.References(file, line, col); err == nil && target != nil {
			for _, r := range found {
				refs = append(refs, SemReference{
					Reference: Reference{FilePath: r.File, Line: r.Line, Col: r.Col, Preview: r.Preview},
					Decl:      r.Decl, Func: r.Func,
				})
			}
			return target.Name, refs
		}
	}
	if q, cancel := s.clangd(file, src, line, col); q != nil {
		defer cancel()
		if refs := q.references(); len(refs) > 0 {
			return NameAt(src, line, col), refs
		}
	}
	if q, cancel := s.jedi(file, src, line, col); q != nil {
		defer cancel()
		if refs := q.references(); len(refs) > 0 {
			return NameAt(src, line, col), refs
		}
	}
	name = WordAt(src, line, col)
	if name == "" {
		return "", nil
	}
	for _, r := range FindReferences(s.FS, s.Root, name) {
		refs = append(refs, SemReference{Reference: r})
	}
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	return name, refs
}

// Implementations relates the type or method at the cursor to the interfaces it implements or
// the types that implement it; in Python, to the classes it extends and those that extend it.
func (s Sem) Implementations(file, src string, line, col int) (string, []ImplementationMatch) {
	snap := s.goSnap(file, src)
	if asmSnap, o := s.goAsmDecl(file, src, line, col); o != nil {
		snap, file, line, col = asmSnap, o.Decl.File, o.Decl.Line-1, o.Decl.Col-1
	}
	if snap != nil {
		if target, found, err := snap.Implementations(file, line, col); err == nil && target != nil {
			var out []ImplementationMatch
			onType := target.Kind == "interface" || target.Kind == "struct" || target.Kind == "type"
			for _, im := range found {
				label, detail := im.Name, im.Detail
				where := fmt.Sprintf("%s:%d", filepath.Base(im.File), im.Line)
				switch {
				case im.Kind == "asm":
					label, detail = "TEXT ·"+im.Name, "assembly"
				case im.Relation == "implemented-by":
					label, detail = fmt.Sprintf("%s %s (implements %s)", im.Kind, im.Name, target.Name), where
				case im.Relation == "extends":
					label, detail = fmt.Sprintf("interface %s (includes %s)", im.Name, target.Name), where
				case im.Relation == "implements":
					label, detail = fmt.Sprintf("interface %s", im.Name), where
				case im.Relation == "method-impl":
					recv, name, _ := strings.Cut(im.Name, ".")
					label = fmt.Sprintf("func (%s) %s", recv, name)
					if onType {
						label = "  " + label // listed under its type
					}
				}
				out = append(out, ImplementationMatch{
					Label: label, Detail: detail, Relation: im.Relation,
					FilePath: im.File, Line: im.Line, Col: im.Col,
				})
			}
			return target.Name, out
		}
	}
	if q, cancel := s.jedi(file, src, line, col); q != nil {
		// Jedi knows which class is which. A guess from the text would add those that only have
		// a name like it.
		defer cancel()
		name, found, _ := q.classes()
		return name, found
	}
	return FindImplementations(s.FS, s.Root, s.Index, file, src, line, col)
}

// CallHierarchy returns the callers and callees of the function at, or around, the cursor.
func (s Sem) CallHierarchy(file, src string, line, col int) CallHierarchyResult {
	if snap := s.goSnap(file, src); snap != nil {
		if target, callers, callees, err := snap.CallHierarchy(file, line, col); err == nil && target != nil {
			res := CallHierarchyResult{TargetName: target.Name, TargetFile: target.Decl.File, TargetLine: target.Decl.Line}
			edge := func(c gosem.Call) CallHierarchyEdge {
				return CallHierarchyEdge{FuncName: c.Name, Receiver: c.Receiver, FilePath: c.File, Line: c.Line, Col: c.Col, FuncLine: c.FuncLine, Preview: c.Preview}
			}
			for _, c := range callers {
				res.Callers = append(res.Callers, edge(c))
			}
			for _, c := range callees {
				res.Callees = append(res.Callees, edge(c))
			}
			return res
		}
	}
	if q, cancel := s.clangd(file, src, line, col); q != nil {
		defer cancel()
		if res, ok := q.callHierarchy(); ok {
			return res
		}
	}
	if q, cancel := s.jedi(file, src, line, col); q != nil {
		defer cancel()
		if res, ok := q.callHierarchy(); ok {
			return res
		}
	}
	return BuildCallHierarchy(s.FS, s.Root, s.Index, file, src, line, col)
}

// SignatureInfo describes the call being written.
type SignatureInfo struct {
	Label  string
	Spans  [][2]int // byte ranges of the parameters in Label
	Active int      // index of the parameter at the cursor, or -1
	Doc    string
}

// SignatureHelp describes the call around the cursor, or returns nil.
func (s Sem) SignatureHelp(file, src string, line, col int) *SignatureInfo {
	if q, cancel := s.clangd(file, src, line, col); q != nil {
		defer cancel()
		return q.signature()
	}
	if q, cancel := s.jedi(file, src, line, col); q != nil {
		defer cancel()
		return q.signature()
	}
	snap := s.goSnap(file, src)
	if snap == nil {
		return nil
	}
	sig, err := snap.SignatureHelp(file, line, col)
	if err != nil || sig == nil {
		return nil
	}
	return &SignatureInfo{Label: sig.Label, Spans: sig.Spans, Active: sig.Active, Doc: sig.Doc}
}

// InlayHint is the type of variables declared on a line without one.
type InlayHint struct {
	Line int // 0-based
	Text string
}

// InlayHints returns, by line, the types that declarations in file leave to be inferred.
func (s Sem) InlayHints(file, src string) []InlayHint {
	snap := s.goSnap(file, src)
	if snap == nil {
		return nil
	}
	hints, err := snap.InlayHints(file)
	if err != nil {
		return nil
	}
	var out []InlayHint
	for _, h := range hints {
		text := h.Name + " " + h.Type
		if n := len(out); n > 0 && out[n-1].Line == h.Line-1 {
			out[n-1].Text += ", " + text
			continue
		}
		out = append(out, InlayHint{Line: h.Line - 1, Text: text})
	}
	return out
}

// SemToken says what an identifier denotes, for highlighting.
type SemToken struct {
	Col  int // 0-based byte column
	Name string
	Kind string // type, interface, typeparam, func, method, param, field, const, global, package, builtin, macro, inactive
}

// SemanticTokens classifies the identifiers of file, by 0-based line. ok is false when there is
// no answer (yet), in which case the caller keeps what it has.
func (s Sem) SemanticTokens(file, src string) (byLine map[int][]SemToken, ok bool) {
	if q, cancel := s.clangd(file, src, 0, 0); q != nil {
		defer cancel()
		return q.tokens()
	}
	snap := s.goSnap(file, src)
	if snap == nil {
		return nil, false
	}
	toks, err := snap.SemanticTokens(file)
	if err != nil {
		return nil, false
	}
	byLine = make(map[int][]SemToken)
	for _, t := range toks {
		byLine[t.Line] = append(byLine[t.Line], SemToken{Col: t.Col, Name: t.Name, Kind: t.Kind})
	}
	return byLine, true
}

// goTypeDiagnostics converts the engine's type errors.
// goTypeDiagnostics turns the type errors of snap into diagnostics, with the fix of each that has
// an obvious one.
func goTypeDiagnostics(snap *gosem.Snapshot, list []gosem.Diagnostic) []Diagnostic {
	var out []Diagnostic
	for _, d := range list {
		diag := Diagnostic{
			Code: classifyGoTypeError(d.Message), Severity: SevError, Message: d.Message,
			FilePath: d.File, Line: d.Line, Col: d.Col,
		}
		for _, fix := range d.Fixes {
			if qf := lineFix(snap.Source(d.File), d.File, fix); qf != nil {
				diag.Fix = qf
				break
			}
		}
		out = append(out, diag)
	}
	return out
}

// GoChecks says which findings of AnalyzeGoVet are wanted besides those that are always made.
type GoChecks = gosem.Checks

// AnalyzeGoVet runs the vet and modernize analyzers on the package of file, and with style those
// for matters of taste, and returns their findings by file, with the fixes for those that can be
// fixed in the file itself. It loads what it needs, so call it off the UI thread.
func AnalyzeGoVet(fsys fs.FileSystem, root, file, src string, overlays map[string]string, checks GoChecks) map[string][]Diagnostic {
	snap := goSnapshot(fsys, root, file, src, overlays)
	if snap == nil {
		// Go assembly is checked with its package, against the Go declarations of its functions.
		snap = Sem{FS: fsys, Root: root, Unsaved: overlays}.goAsmSnapshot(file, src)
	}
	if snap == nil {
		return nil
	}
	found, err := snap.Analyze(file, checks)
	if err != nil {
		return nil
	}
	out := make(map[string][]Diagnostic, len(found))
	for fp, list := range found {
		content := snap.Source(fp)
		for _, d := range list {
			sev := SevWarning
			if d.Severity == "info" {
				sev = SevInfo
			}
			diag := Diagnostic{
				Code: "GO-VET-" + strings.ToUpper(d.Source), Severity: sev, Message: d.Message,
				FilePath: fp, Line: d.Line, Col: d.Col,
			}
			for _, fix := range d.Fixes {
				if qf := lineFix(content, fp, fix); qf != nil {
					diag.Fix = qf
					break
				}
			}
			out[fp] = append(out[fp], diag)
		}
		sort.SliceStable(out[fp], func(i, j int) bool { return out[fp][i].Line < out[fp][j].Line })
	}
	return out
}

// lineFix turns an analyzer's fix of fp into a QuickFix.
func lineFix(content, fp string, fix gosem.Fix) *QuickFix {
	for _, ed := range fix.Edits {
		if ed.File != fp {
			return nil
		}
	}
	next, ok := gosem.ApplyEdits(content, fix.Edits)
	if !ok {
		return nil
	}
	title := fix.Title
	if title == "" {
		title = "Apply fix"
	}
	return linesFix(title, content, next)
}

// linesFix returns the QuickFix that makes the text next of content.
func linesFix(title, content, next string) *QuickFix {
	if next == content {
		return nil
	}
	oldLines, newLines := strings.Split(content, "\n"), strings.Split(next, "\n")
	first := 0
	for first < len(oldLines) && first < len(newLines) && oldLines[first] == newLines[first] {
		first++
	}
	tail := 0
	for tail < len(oldLines)-first && tail < len(newLines)-first && oldLines[len(oldLines)-1-tail] == newLines[len(newLines)-1-tail] {
		tail++
	}
	// Lines that are only added or removed need one to stand for them.
	if first+tail >= len(oldLines) || first+tail >= len(newLines) {
		if tail > 0 {
			tail--
		} else {
			first--
		}
	}
	return &QuickFix{Title: title, Line: first + 1, Replacement: strings.Join(newLines[first:len(newLines)-tail], "\n"),
		Was: strings.Join(oldLines[first:len(oldLines)-tail], "\n"), hasWas: true}
}

// RefactorResult is what a refactoring changes: the new content of files, and the files among
// them that did not exist.
type RefactorResult struct {
	Title   string
	Files   map[string]string
	Created map[string]bool
	Left    []string // places to have a look at, which were not changed
}

// StillUsedError says that a declaration cannot be deleted, and what uses it.
type StillUsedError struct {
	Name string
	Refs []SemReference
	Why  string
}

func (e *StillUsedError) Error() string {
	if e.Why != "" {
		return fmt.Sprintf("%s cannot be deleted: %s", e.Name, e.Why)
	}
	return fmt.Sprintf("%s is still used in %d place(s)", e.Name, len(e.Refs))
}

// Selection is a part of a file: 0-based lines and byte columns.
type Selection struct{ Line, Col, EndLine, EndCol int }

// Refactorings names the type-aware refactorings of Go, in the order they are offered.
var Refactorings = []string{"extract-function", "extract-variable", "fillstruct", "inline", "signature", "implement", "extract-interface", "move", "safe-delete"}

// RefactoringsAt returns the refactorings that make sense at the cursor.
func (s Sem) RefactoringsAt(file, src string, line, col int) []string {
	snap := s.goSnap(file, src)
	if snap == nil {
		return nil
	}
	return snap.Applicable(file, line, col)
}

// Parameters returns the parameters of the Go function that the cursor is on or in, as they are
// written.
func (s Sem) Parameters(file, src string, line, col int) (string, error) {
	snap := s.goSnap(file, src)
	if snap == nil {
		return "", errors.New("signatures can be changed in Go files")
	}
	_, params, err := snap.Parameters(file, line, col)
	return params, err
}

// ExtractionsAt returns the refactorings that make sense for selected code.
func (s Sem) ExtractionsAt(file, src string, sel Selection) []string {
	snap := s.goSnap(file, src)
	if snap == nil {
		return nil
	}
	return snap.Extractable(file, gosem.Span(sel))
}

// Refactor computes one of Refactorings at the cursor. arg is the interface to implement, the
// name of the interface to extract, the file to move to, or the new parameters of a function. sel
// is the selected code, for what extracts it: arg is the name then. The result was type-checked: a
// change after which the program would not compile is refused.
func (s Sem) Refactor(kind, file, src string, line, col int, sel Selection, arg string) (RefactorResult, error) {
	var none RefactorResult
	if DetectLang(file) == LangC && kind == "extract-variable" {
		q, cancel := s.clangd(file, src, line, col)
		if q == nil {
			return none, errors.New("for this in C, clangd has to be installed")
		}
		defer cancel()
		return q.extractVariable(sel, arg)
	}
	if DetectLang(file) == LangPython {
		return refactorPython(kind, file, src, line, col, sel, arg)
	}
	snap := s.goSnap(file, src)
	if snap == nil {
		return none, errors.New("this refactoring is for Go files")
	}
	var c *gosem.Change
	var err error
	switch kind {
	case "implement":
		c, err = snap.ImplementInterface(file, line, col, arg)
	case "extract-interface":
		c, err = snap.ExtractInterface(file, line, col, arg)
	case "fillstruct":
		c, err = snap.FillStruct(file, line, col)
	case "inline":
		c, err = snap.Inline(file, line, col)
	case "safe-delete":
		c, err = snap.SafeDelete(file, line, col)
	case "move":
		c, err = snap.MoveDeclaration(file, line, col, arg)
	case "signature":
		c, err = snap.ChangeSignature(file, line, col, arg)
	case "extract-function":
		c, err = snap.ExtractFunction(file, gosem.Span(sel), arg)
	case "extract-variable":
		c, err = snap.ExtractVariable(file, gosem.Span(sel), arg)
	default:
		return none, fmt.Errorf("unknown refactoring %q", kind)
	}
	if err != nil {
		var used *gosem.UsedError
		if errors.As(err, &used) {
			out := &StillUsedError{Name: used.Name, Why: used.Why}
			for _, r := range used.Refs {
				out.Refs = append(out.Refs, SemReference{
					Reference: Reference{FilePath: r.File, Line: r.Line, Col: r.Col, Preview: r.Preview},
					Func:      r.Func,
				})
			}
			return none, out
		}
		return none, err
	}
	files, err := changedFiles(snap, c)
	if err != nil {
		return none, err
	}
	res := RefactorResult{Title: c.Title, Files: files, Created: make(map[string]bool), Left: c.Notes}
	for p := range c.Create {
		res.Created[p] = true
	}
	return res, nil
}
