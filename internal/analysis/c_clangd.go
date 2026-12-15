package analysis

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/cbuild"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/lsp"
	"github.com/shabunin/enamisi/internal/platform"
)

// C is understood by clangd, if it is installed. Otherwise, and until it is ready, what is below
// returns nothing, and the indexes have to do.

var clangds struct {
	mu   sync.Mutex
	on   bool
	news func(file string)
	by   map[string]*cServer // by root of the project
}

type cServer struct {
	client  *lsp.Client
	started time.Time
	starts  int
}

// UseClangd has clangd answer questions about C. news is called, on any goroutine, when it has
// found something wrong, or right, with a file.
func UseClangd(news func(file string)) {
	clangds.mu.Lock()
	defer clangds.mu.Unlock()
	clangds.on, clangds.news = true, news
	if clangds.by == nil {
		clangds.by = make(map[string]*cServer)
	}
}

// StopClangd ends all that is running.
func StopClangd() {
	clangds.mu.Lock()
	defer clangds.mu.Unlock()
	for _, s := range clangds.by {
		if s.client != nil {
			s.client.Stop()
		}
	}
	clangds.by, clangds.on = nil, false
}

// clangdFor returns the clangd of a project, which is started if it is not running, or nil.
func clangdFor(root string) *lsp.Client {
	clangds.mu.Lock()
	defer clangds.mu.Unlock()
	if !clangds.on {
		return nil
	}
	s := clangds.by[root]
	if s == nil {
		s = &cServer{}
		clangds.by[root] = s
	}
	if s.client != nil && s.client.Running() {
		return s.client
	}
	bin := platform.ResolveTool("clangd")
	// One that does not stay up is not started over and over.
	if bin == "" || s.starts >= 5 && time.Since(s.started) < time.Minute {
		return nil
	}
	if time.Since(s.started) > time.Minute {
		s.starts = 0
	}
	if s.client != nil {
		s.client.Stop()
	}
	s.started = time.Now()
	s.starts++
	s.client, _ = lsp.Start(lsp.Clangd(bin), root, clangds.news)
	return s.client
}

// ClangdReady reports whether clangd answers questions about a project.
func ClangdReady(root string) bool {
	clangds.mu.Lock()
	defer clangds.mu.Unlock()
	s := clangds.by[cRoot(root, "")]
	return s != nil && s.client != nil && s.client.Ready()
}

func cRoot(root, file string) string {
	if root == "" {
		root = filepath.Dir(file)
	}
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return root
}

// cCommand returns how a C file is compiled, for clangd to know, or nil if it knows.
func cCommand(file string) []string {
	if cbuild.Listed(file) {
		return nil
	}
	cc, _ := platform.ResolveCCompiler()
	if cc == "" {
		cc = "cc"
	}
	argv := append([]string{cc, "-Wall", "-Wextra"}, CIncludeFlags(file)...)
	if filepath.Ext(file) == ".h" {
		return append(argv, "-x", "c-header", file)
	}
	return append(argv, "-c", file)
}

// WarmC starts clangd for a project and has it read the sources, of which files are the list. It
// waits until clangd answers: call it off the UI thread.
func WarmC(fsys fs.FileSystem, root string, files []string) {
	if fsys != nil && !fsys.IsOS() {
		return
	}
	root = cRoot(root, "")
	client := clangdFor(root)
	if client == nil {
		return
	}
	commands := make(map[string][]string)
	var list []string
	for _, fp := range files {
		if DetectLang(fp) != LangC || !filepath.IsAbs(fp) {
			continue
		}
		list = append(list, fp)
		if filepath.Ext(fp) == ".c" {
			if argv := cCommand(fp); argv != nil {
				commands[fp] = argv
			}
		}
	}
	client.Commands(commands)
	if !client.Project(list) {
		client.Stop()
		if client = clangdFor(root); client != nil {
			client.Commands(commands)
			client.Project(list)
		}
	}
}

// InvalidateC tells the clangd of a project that files on disk may have changed.
func InvalidateC(root string) {
	clangds.mu.Lock()
	var cl *lsp.Client
	if s := clangds.by[cRoot(root, "")]; s != nil {
		cl = s.client
	}
	clangds.mu.Unlock()
	if cl != nil {
		go cl.Saved()
	}
}

// cQuery is a question about a C file.
type cQuery struct {
	*lsp.Client
	ctx   context.Context
	files lsp.Files
	file  string
	at    lsp.Position
}

// answerWithin is how long a question to clangd may hold up the one who asks, unless Sem.Wait says
// otherwise.
const answerWithin = 700 * time.Millisecond

// clangd returns a question about a file that clangd can answer, or nil.
func (s Sem) clangd(file, src string, line, col int) (*cQuery, context.CancelFunc) {
	if DetectLang(file) != LangC || s.FS != nil && !s.FS.IsOS() || !filepath.IsAbs(file) {
		return nil, nil
	}
	client := clangdFor(cRoot(s.Root, file))
	if client == nil || !client.Ready() {
		return nil, nil
	}
	if argv := cCommand(file); argv != nil {
		client.Commands(map[string][]string{file: argv})
	}
	q := &cQuery{Client: client, file: file, at: lsp.Position{Line: line, Col: col}, files: lsp.Files{file: src}}
	for fp, content := range s.Unsaved {
		if fp != file && DetectLang(fp) == LangC {
			q.files[fp] = content
		}
	}
	wait := s.Wait
	if wait == 0 {
		wait = answerWithin
	}
	var cancel context.CancelFunc
	q.ctx, cancel = context.WithTimeout(context.Background(), wait)
	return q, cancel
}

// source returns the lines of a file as it is now.
func (q *cQuery) source(file string) string {
	if content, ok := q.files[file]; ok {
		return content
	}
	b, _ := os.ReadFile(file)
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

// preview returns the text of lines in files.
func (q *cQuery) preview() func(file string, line int) string {
	lines := make(map[string][]string)
	return func(file string, line int) string {
		if lines[file] == nil {
			lines[file] = strings.Split(q.source(file), "\n")
		}
		if line < 0 || line >= len(lines[file]) {
			return ""
		}
		return strings.TrimSpace(lines[file][line])
	}
}

// symbolAt returns a place as a symbol to go to.
func (q *cQuery) symbolAt(list []lsp.Location, err error) *Symbol {
	if err != nil || len(list) == 0 {
		return nil
	}
	l := list[0]
	name := NameAt(q.source(l.Path), l.Range.Start.Line, l.Range.Start.Col)
	if name == "" {
		name = filepath.Base(l.Path) // the file of an #include
	}
	return &Symbol{Name: name, Kind: SymVar, FilePath: l.Path, Line: l.Range.Start.Line + 1, Col: l.Range.Start.Col + 1}
}

func (q *cQuery) definition() *Symbol {
	return q.symbolAt(q.Definition(q.ctx, q.files, q.file, q.at))
}

func (q *cQuery) typeDefinition() *Symbol {
	return q.symbolAt(q.TypeDefinition(q.ctx, q.files, q.file, q.at))
}

var reHoverHead = regexp.MustCompile("(?m)^### (\\S+)(?: `(.*)`)?\\s*$")

// hover describes what is at the cursor. clangd writes Markdown:
//
//	### function `name`
//	provided by `<header.h>`
//	---
//	→ `int`
//	Parameters:
//	- `int a`
//	what the comment says
//	---
//	```cpp
//	// In struct s
//	int name(int a)
//	```
func (q *cQuery) hover() *Symbol {
	text, err := q.Hover(q.ctx, q.files, q.file, q.at)
	if err != nil || text == "" {
		return nil
	}
	sym := &Symbol{Kind: SymVar, Package: "C"}
	head := reHoverHead.FindStringSubmatch(text)
	if head == nil {
		return nil
	}
	text = strings.Replace(text, head[0], "", 1)
	sym.Name = head[2]
	if sym.Name == "" {
		sym.Name = strings.Trim(head[1], "`")
	}
	switch head[1] {
	case "function":
		sym.Kind = SymFunc
	case "struct", "union", "enum", "type-alias":
		sym.Kind = SymType
	case "macro", "enumerator":
		sym.Kind = SymConst
	case "field":
		sym.Kind = SymField
	}
	var doc, code []string
	for i, part := range strings.Split(text, "```") {
		if i%2 == 1 {
			_, body, _ := strings.Cut(part, "\n")
			code = strings.Split(strings.TrimSpace(body), "\n")
			continue
		}
		for _, ln := range strings.Split(part, "\n") {
			plain := strings.TrimSpace(strings.NewReplacer("`", "", `\`, "").Replace(ln))
			switch {
			case plain == "---" || strings.HasPrefix(plain, "→") || plain == "Parameters:" || strings.HasPrefix(ln, "- `"):
			case strings.HasPrefix(plain, "provided by "):
				sym.Package = strings.Trim(strings.TrimPrefix(plain, "provided by "), `"<>`)
			case sym.Kind != SymType && strings.HasPrefix(plain, "Type: ") && !strings.Contains(plain, "aka"):
			case plain != "" || len(doc) > 0 && doc[len(doc)-1] != "":
				doc = append(doc, plain)
			}
		}
	}
	if i := slices.Index(code, "// Expands to"); i >= 0 {
		doc = append(doc, "Expands to: "+strings.Join(code[i+1:], " "))
		code = code[:i]
	}
	for _, ln := range code {
		if in, ok := strings.CutPrefix(ln, "// In "); ok {
			doc = append(doc, "In "+in)
		} else if ln != "" && sym.Signature == "" {
			sym.Signature = strings.TrimPrefix(ln, "public: ")
		}
	}
	if sym.Signature == "" {
		sym.Signature = sym.Name
	}
	if where := q.definition(); where != nil {
		sym.FilePath, sym.Line, sym.Col = where.FilePath, where.Line, where.Col
		if strings.HasSuffix(sym.Signature, " {}") {
			// Of a struct it is of interest what is in it.
			doc = append(doc, braced(strings.Split(q.source(where.FilePath), "\n"), where.Line-1)...)
			sym.Signature = strings.TrimSuffix(sym.Signature, " {}")
		}
	}
	sym.Doc = strings.TrimSpace(strings.Join(doc, "\n"))
	return sym
}

// braced returns the lines from one on to where the braces on it are closed.
func braced(lines []string, line int) []string {
	var out []string
	depth := 0
	for ; line >= 0 && line < len(lines) && len(out) < 40; line++ {
		ln := strings.TrimRight(lines[line], " \t")
		out = append(out, strings.ReplaceAll(ln, "\t", "  "))
		depth += strings.Count(ln, "{") - strings.Count(ln, "}")
		if depth <= 0 && strings.Contains(ln, "}") || strings.HasSuffix(ln, ";") && depth == 0 {
			break
		}
	}
	return out
}

var cPrivate = strings.NewReplacer("_Nonnull", "", "_Nullable", "", "__restrict", "restrict", "•", "")

func (q *cQuery) complete() ([]CompletionItem, error) {
	list, err := q.Complete(q.ctx, q.files, q.file, q.at)
	if err != nil {
		return nil, err
	}
	var items []CompletionItem
	for i, c := range list {
		if len(items) == maxCompletions {
			break
		}
		it := CompletionItem{Label: c.Filter, InsertText: c.Insert, Detail: c.Detail, Doc: c.Doc.Value, Score: 1000 - i, Kind: SymVar}
		label := strings.Join(strings.Fields(cPrivate.Replace(c.Label)), " ")
		if it.Label == "" {
			it.Label = label
		}
		if c.Edit != nil {
			it.InsertText = c.Edit.NewText
			if c.Edit.Range.Start.Line == q.at.Line && c.Edit.Range.Start.Col < q.at.Col {
				it.ReplaceLen = q.at.Col - c.Edit.Range.Start.Col
			}
		}
		params, callable := strings.CutPrefix(label, c.Filter)
		callable = callable && strings.HasPrefix(params, "(")
		switch c.Kind {
		case lsp.KindFunction:
			it.Kind = SymFunc
		case lsp.KindText:
			it.Kind = SymConst
			if it.Detail == "" {
				it.Detail = "macro"
			}
		case lsp.KindField:
			it.Kind = SymField
		case lsp.KindEnumMember:
			it.Kind = SymConst
		case lsp.KindStruct, lsp.KindClass, lsp.KindEnum:
			it.Kind = SymType
		case lsp.KindKeyword:
			it.Kind, it.Detail = SymType, "keyword"
		case lsp.KindFile, lsp.KindFolder:
			it.Detail = "header"
		}
		if callable {
			it.Detail = strings.TrimSpace(it.Detail + " " + params)
			if !strings.Contains(it.InsertText, "(") {
				it.InsertText += "()"
			}
		}
		for _, e := range c.Edits {
			it.Edits = append(it.Edits, TextEdit{
				StartLine: e.Range.Start.Line, StartCol: e.Range.Start.Col,
				EndLine: e.Range.End.Line, EndCol: e.Range.End.Col, NewText: e.NewText,
			})
			it.Detail = strings.TrimSpace(it.Detail + "  " + strings.TrimSpace(e.NewText))
		}
		items = append(items, it)
	}
	return items, nil
}

func (q *cQuery) references() (refs []SemReference) {
	all, err := q.References(q.ctx, q.files, q.file, q.at, true)
	if err != nil {
		return nil
	}
	uses, err := q.References(q.ctx, q.files, q.file, q.at, false)
	if err != nil {
		return nil
	}
	isUse := make(map[lsp.Location]bool, len(uses))
	for _, l := range uses {
		l.In = ""
		isUse[l] = true
	}
	preview := q.preview()
	for _, l := range all {
		in := l.In
		l.In = ""
		refs = append(refs, SemReference{
			Reference: Reference{FilePath: l.Path, Line: l.Range.Start.Line + 1, Col: l.Range.Start.Col + 1, Preview: preview(l.Path, l.Range.Start.Line)},
			Decl:      !isUse[l], Func: in,
		})
	}
	sort.SliceStable(refs, func(i, j int) bool {
		a, b := refs[i], refs[j]
		if a.FilePath != b.FilePath {
			return (a.FilePath == q.file) != (b.FilePath == q.file) && a.FilePath == q.file || a.FilePath < b.FilePath && b.FilePath != q.file
		}
		return a.Line < b.Line || a.Line == b.Line && a.Col < b.Col
	})
	return refs
}

func (q *cQuery) callHierarchy() (CallHierarchyResult, bool) {
	var res CallHierarchyResult
	target, callers, callees, err := q.Calls(q.ctx, q.files, q.file, q.at)
	if err != nil {
		return res, false
	}
	res = CallHierarchyResult{TargetName: target.Name, TargetFile: target.At.Path, TargetLine: target.At.Range.Start.Line + 1}
	preview := q.preview()
	for _, c := range callers {
		for _, site := range c.Sites {
			res.Callers = append(res.Callers, CallHierarchyEdge{FuncName: c.Name, FilePath: c.At.Path, Line: site.Start.Line + 1, Col: site.Start.Col + 1,
				FuncLine: c.At.Range.Start.Line + 1, Preview: preview(c.At.Path, site.Start.Line)})
		}
	}
	for _, c := range callees {
		p := c.At.Range.Start
		res.Callees = append(res.Callees, CallHierarchyEdge{FuncName: c.Name, FilePath: c.At.Path, Line: p.Line + 1, Col: p.Col + 1, Preview: preview(c.At.Path, p.Line)})
	}
	return res, true
}

// signature returns the call that is being written. clangd says "name(int a, int b) -> int".
func (q *cQuery) signature() *SignatureInfo {
	sig, err := q.Signature(q.ctx, q.files, q.file, q.at)
	if err != nil || sig == nil {
		return nil
	}
	label, result, _ := strings.Cut(sig.Label, ") -> ")
	if result != "" {
		if !strings.HasSuffix(result, "*") {
			result += " "
		}
		label = result + label + ")"
	}
	return &SignatureInfo{Label: label, Spans: paramSpans(label, sig.Params), Active: sig.Active, Doc: sig.Doc}
}

func (q *cQuery) tokens() (map[int][]SemToken, bool) {
	toks, err := q.Tokens(q.ctx, q.files, q.file)
	if err != nil {
		return nil, false
	}
	lines := strings.Split(q.files[q.file], "\n")
	out := make(map[int][]SemToken)
	for _, t := range toks {
		kind := ""
		switch t.Type {
		case "variable":
			if slices.Contains(t.Mods, "globalScope") || slices.Contains(t.Mods, "fileScope") {
				kind = "global"
			}
		case "parameter":
			kind = "param"
		case "function", "method":
			kind = "func"
		case "property":
			kind = "field"
		case "enumMember":
			kind = "const"
		case "macro":
			kind = "macro"
		case "class", "enum", "type", "interface":
			kind = "type"
		case "comment":
			kind = "inactive" // what #if leaves out
		}
		if kind != "" && t.Line < len(lines) && t.Col+t.Len <= len(lines[t.Line]) {
			out[t.Line] = append(out[t.Line], SemToken{Col: t.Col, Name: lines[t.Line][t.Col : t.Col+t.Len], Kind: kind})
		}
	}
	return out, true
}

// --- Changes ---

var reCWord = regexp.MustCompile(`^[A-Za-z_]\w*$`)

func (q *cQuery) selected(sel Selection) lsp.Range {
	return lsp.Range{Start: lsp.Position{Line: sel.Line, Col: sel.Col}, End: lsp.Position{Line: sel.EndLine, Col: sel.EndCol}}
}

// run makes the change that an action is.
func (q *cQuery) run(a lsp.Action, rename func(string) string) (RefactorResult, error) {
	res := RefactorResult{Title: a.Title, Files: make(map[string]string)}
	edits, err := q.Run(q.ctx, q.files, a)
	if err != nil {
		return res, err
	}
	for fp, list := range edits {
		for i := range list {
			if rename != nil {
				list[i].NewText = rename(list[i].NewText)
			}
		}
		res.Files[fp] = lsp.Apply(q.source(fp), list)
	}
	return res, nil
}

// extractVariable gives the selected expression a name.
func (q *cQuery) extractVariable(sel Selection, name string) (RefactorResult, error) {
	if !reCWord.MatchString(name) || isCKeyword(name) {
		return RefactorResult{}, fmt.Errorf("%q is not a valid C name", name)
	}
	list, err := q.Actions(q.ctx, q.files, q.file, q.selected(sel))
	if err != nil {
		return RefactorResult{}, err
	}
	for _, a := range list {
		if a.Tweak() != "ExtractVariable" {
			continue
		}
		re := regexp.MustCompile(`\bplaceholder\b`)
		res, err := q.run(a, func(text string) string {
			if text == "placeholder" {
				return name
			}
			// Only rename the declared variable on the LHS of `=`, never occurrences inside the extracted RHS.
			if eq := strings.Index(text, "="); eq >= 0 {
				return re.ReplaceAllLiteralString(text[:eq], name) + text[eq:]
			}
			return re.ReplaceAllLiteralString(text, name)
		})
		res.Title = "Extracted the variable " + name
		return res, err
	}
	return RefactorResult{}, errors.New("this cannot be put into a variable: select an expression in a function")
}

// CActions returns what clangd can do with the selected code, or with what is at the cursor.
func (s Sem) CActions(file, src string, sel Selection) []CodeAction {
	q, cancel := s.clangd(file, src, sel.Line, sel.Col)
	if q == nil {
		return nil
	}
	defer cancel()
	list, err := q.Actions(q.ctx, q.files, q.file, q.selected(sel))
	if err != nil {
		return nil
	}
	var out []CodeAction
	for _, a := range list {
		tweak := a.Tweak()
		switch {
		case tweak == "SwapBinaryOperands":
			continue
		case tweak == "ExtractVariable":
			if sel.Line == sel.EndLine && sel.Col == sel.EndCol {
				continue
			}
			out = append(out, CodeAction{ID: "c-" + tweak, Title: "Extract a variable (:extract-variable name)", Category: "Refactor",
				Detail: "Gives the selected expression a name", Kind: ActionKindExCommand, Payload: "extract-variable "})
			continue
		}
		out = append(out, CodeAction{ID: "c-" + tweak, Title: a.Title, Category: "Refactor", Kind: ActionKindChange,
			Do: func() (RefactorResult, error) {
				s.Wait = 10 * time.Second
				q, cancel := s.clangd(file, src, sel.Line, sel.Col)
				if q == nil {
					return RefactorResult{}, lsp.ErrNotRunning
				}
				defer cancel()
				return q.run(a, nil)
			}})
	}
	return out
}

// --- Diagnostics ---

// CDiagnostics returns what clangd has found wrong with a file, and the content in which. It fails
// if that is not known.
func CDiagnostics(root, file string) (diags []Diagnostic, content string, ok bool) {
	clangds.mu.Lock()
	var cl *lsp.Client
	if s := clangds.by[cRoot(root, file)]; s != nil {
		cl = s.client
	}
	clangds.mu.Unlock()
	if cl == nil {
		return nil, "", false
	}
	list, content, ok := cl.Diagnostics(file)
	if !ok {
		return nil, "", false
	}
	for _, d := range list {
		diags = append(diags, cDiagnosticFromLSP(file, content, d))
	}
	return diags, content, true
}

func cDiagnosticFromLSP(file, content string, d lsp.Diagnostic) Diagnostic {
	out := Diagnostic{
		Code: "CLANG", Severity: SevWarning, FilePath: file, Line: d.Range.Start.Line + 1, Col: d.Range.Start.Col + 1,
		EndCol: endColOf(d.Range),
	}
	out.Message, _, _ = strings.Cut(d.Message, "\n")
	out.Message = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(out.Message, "(fix available)"), "(fixes available)"))
	if code := strings.Trim(string(d.Code), `"`); code != "" {
		out.Code = "CLANG-" + strings.ToUpper(strings.TrimPrefix(code, "-W"))
	}
	switch d.Severity {
	case 1:
		out.Severity = SevError
	case 3, 4:
		out.Severity = SevInfo
	}
	for _, a := range d.Actions {
		if a.Edit == nil {
			continue
		}
		if edits, ok := a.Edit.Only(file); ok {
			out.Fix = linesFix(a.Title, content, lsp.Apply(content, edits))
			break
		}
	}
	return out
}

// MergeCDiagnostics adds what clangd has found to what the compiler has. Where both have
// something to say about a line, it is most likely the same; but clangd may know how to mend it.
func MergeCDiagnostics(compiler, found []Diagnostic) []Diagnostic {
	out := slices.Clone(compiler)
	for _, d := range found {
		known := false
		for i := range out {
			if out[i].Line != d.Line {
				continue
			}
			known = true
			if out[i].Fix == nil {
				out[i].Fix = d.Fix
			}
		}
		if !known {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}

// ApplyTextEdits returns a text with edits made, which refer to the text as it was.
func ApplyTextEdits(src string, edits []TextEdit) string {
	list := make([]lsp.TextEdit, len(edits))
	for i, e := range edits {
		list[i] = lsp.TextEdit{NewText: e.NewText, Range: lsp.Range{
			Start: lsp.Position{Line: e.StartLine, Col: e.StartCol}, End: lsp.Position{Line: e.EndLine, Col: e.EndCol}}}
	}
	return lsp.Apply(src, list)
}
