package analysis

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/jedi"
	"github.com/shabunin/enamisi/internal/platform"
)

// Python is understood by Jedi, if it is installed. Otherwise, and until it is ready, what is below
// returns nothing, and the indexes have to do.

var jedis struct {
	mu      sync.Mutex
	on      bool
	client  *jedi.Client
	python  []string // those that may have Jedi, of which the first is what runs
	started time.Time
	starts  int
}

// UseJedi has Jedi answer questions about Python.
func UseJedi() {
	jedis.mu.Lock()
	defer jedis.mu.Unlock()
	jedis.on, jedis.python, jedis.starts = true, pythons(), 0
}

// StopJedi ends it.
func StopJedi() {
	jedis.mu.Lock()
	defer jedis.mu.Unlock()
	if jedis.client != nil {
		jedis.client.Stop()
	}
	jedis.on, jedis.client = false, nil
}

// pythons returns the Pythons to look for Jedi in. What is not in a virtual environment may be in
// the Python of the system.
func pythons() []string {
	var out []string
	for _, bin := range []string{platform.ResolveTool("python3"), "/usr/bin/python3"} {
		if info, err := os.Stat(bin); err == nil && !info.IsDir() && (len(out) == 0 || out[0] != bin) {
			out = append(out, bin)
		}
	}
	return out
}

// jediClient returns Jedi, which is started if it is not running, or nil.
func jediClient() *jedi.Client {
	jedis.mu.Lock()
	defer jedis.mu.Unlock()
	if c := jedis.client; c != nil {
		err := c.Err()
		if err == nil {
			return c
		}
		jedis.client = nil
		if errors.Is(err, jedi.ErrMissing) && len(jedis.python) > 0 {
			jedis.python = jedis.python[1:]
		}
	}
	// One that does not stay up is not started over and over.
	if !jedis.on || len(jedis.python) == 0 || jedis.starts >= 5 && time.Since(jedis.started) < time.Minute {
		return nil
	}
	if time.Since(jedis.started) > time.Minute {
		jedis.starts = 0
	}
	jedis.started = time.Now()
	jedis.starts++
	jedis.client, _ = jedi.Start(jedis.python[0])
	return jedis.client
}

// JediReady reports whether Jedi answers questions.
func JediReady() bool {
	jedis.mu.Lock()
	defer jedis.mu.Unlock()
	return jedis.client != nil && jedis.client.Ready()
}

// WarmPython starts Jedi and has it read what a file imports. It waits until that is done: call it
// off the UI thread.
func WarmPython(fsys fs.FileSystem, root, file, src string) {
	if fsys != nil && !fsys.IsOS() {
		return
	}
	for range 2 {
		client := jediClient()
		if client == nil {
			return
		}
		if err := client.Wait(); err == nil {
			break
		}
	}
	s := Sem{FS: fsys, Root: root, Wait: 10 * time.Second}
	if q, cancel := s.jedi(file, src, 0, 0); q != nil {
		defer cancel()
		var done bool
		_ = q.ask("warm", &done)
	}
}

// pyImportDirs returns where else than from the project, and what Python has, files of it import
// from: its virtual environment, and src.
func pyImportDirs(root string) []string {
	var out []string
	add := func(dir string) {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			out = append(out, dir)
		}
	}
	add(filepath.Join(root, "src"))
	for _, env := range []string{os.Getenv("VIRTUAL_ENV"), filepath.Join(root, ".venv"), filepath.Join(root, "venv")} {
		if env == "" {
			continue
		}
		sites, _ := filepath.Glob(filepath.Join(env, "lib", "python3*", "site-packages"))
		if runtime.GOOS == "windows" {
			sites = []string{filepath.Join(env, "Lib", "site-packages")}
		}
		for _, site := range sites {
			add(site)
			// What is installed to be edited is elsewhere.
			links, _ := filepath.Glob(filepath.Join(site, "*.pth"))
			for _, link := range links {
				text, _ := os.ReadFile(link)
				for ln := range strings.Lines(string(text)) {
					if dir := strings.TrimSpace(ln); filepath.IsAbs(dir) {
						add(dir)
					}
				}
			}
		}
		if len(sites) > 0 {
			break
		}
	}
	return out
}

// pyQuery is a question about a Python file.
type pyQuery struct {
	client *jedi.Client
	ctx    context.Context
	about  jedi.Question
}

// jedi returns a question about a file that Jedi can answer, or nil.
func (s Sem) jedi(file, src string, line, col int) (*pyQuery, context.CancelFunc) {
	if DetectLang(file) != LangPython || s.FS != nil && !s.FS.IsOS() || !filepath.IsAbs(file) || !JediReady() {
		return nil, nil
	}
	client := jediClient()
	if client == nil {
		return nil, nil
	}
	root := cRoot(s.Root, file)
	q := &pyQuery{client: client, about: jedi.Question{
		Root: root, Extra: pyImportDirs(root), Path: file, Src: src, Line: line + 1, Col: col,
	}}
	for fp, content := range s.Unsaved {
		if DetectLang(fp) == LangPython {
			if q.about.Unsaved == nil {
				q.about.Unsaved = make(map[string]string)
			}
			q.about.Unsaved[fp] = content
		}
	}
	wait := s.Wait
	if wait == 0 {
		wait = answerWithin
	}
	parent := s.Ctx
	if parent == nil {
		parent = context.Background()
	}
	var cancel context.CancelFunc
	q.ctx, cancel = context.WithTimeout(parent, wait)
	return q, cancel
}

func (q *pyQuery) ask(what string, result any) error {
	q.about.Do = what
	return q.client.Ask(q.ctx, q.about, result)
}

func pyKind(kind string) SymbolKind {
	switch kind {
	case "function":
		return SymFunc
	case "class":
		return SymClass
	case "module", "namespace":
		return SymPackage
	case "property":
		return SymField
	}
	return SymVar
}

// place returns the first of the places found as a symbol to go to, other than where one is.
func (q *pyQuery) place(what string) *Symbol {
	var found []jedi.Place
	if err := q.ask(what, &found); err != nil || len(found) == 0 {
		return nil
	}
	p := found[0]
	for _, other := range found {
		if other.Path != q.about.Path || other.Line != q.about.Line {
			p = other
			break
		}
	}
	return &Symbol{Name: p.Name, Kind: pyKind(p.Kind), FilePath: p.Path, Line: p.Line, Col: p.Col + 1}
}

func (q *pyQuery) definition() *Symbol     { return q.place("definition") }
func (q *pyQuery) typeDefinition() *Symbol { return q.place("type_definition") }

func (q *pyQuery) hover() *Symbol {
	var d *jedi.Description
	if err := q.ask("hover", &d); err != nil || d == nil {
		return nil
	}
	// Of a thing with several signatures, the others are told about below.
	sig, others, _ := strings.Cut(d.Signature, "\n")
	return &Symbol{
		Name: d.Name, Kind: pyKind(d.Kind), Package: d.Module, Signature: sig,
		Doc: strings.TrimSpace(others + "\n\n" + d.Doc), FilePath: d.Path, Line: d.Line, Col: d.Col + 1,
	}
}

func (q *pyQuery) complete() ([]CompletionItem, error) {
	if q.client.Busy() {
		if deadline, _ := q.ctx.Deadline(); time.Until(deadline) < time.Second {
			return nil, context.DeadlineExceeded // it would take too long
		}
	}
	var found []jedi.Completion
	if err := q.ask("complete", &found); err != nil {
		return nil, err
	}
	// Where a function is not called.
	before := ""
	if lines := strings.Split(q.about.Src, "\n"); q.about.Line <= len(lines) {
		before = lines[q.about.Line-1][:min(q.about.Col, len(lines[q.about.Line-1]))]
		before = strings.TrimSpace(before[strings.LastIndex(before, ";")+1:])
	}
	named := strings.HasPrefix(before, "from ") || strings.HasPrefix(before, "import ") || strings.HasPrefix(before, "@")
	var items []CompletionItem
	for i, c := range found {
		if len(items) == maxCompletions {
			break
		}
		it := CompletionItem{Label: c.Name, Kind: pyKind(c.Kind), Detail: c.Detail, InsertText: c.Name, Score: 1000 - i, ReplaceLen: c.Typed}
		if c.Kind == "function" && !named {
			it.InsertText += "()"
		}
		items = append(items, it)
	}
	return items, nil
}

func (q *pyQuery) references() []SemReference {
	var found []jedi.Place
	if err := q.ask("references", &found); err != nil {
		return nil
	}
	var refs, others []SemReference
	for _, p := range found {
		r := SemReference{
			Reference: Reference{FilePath: p.Path, Line: p.Line, Col: p.Col + 1, Preview: p.Preview}, Decl: p.Decl, Func: p.Func,
		}
		if p.Path == q.about.Path {
			refs = append(refs, r)
		} else {
			others = append(others, r)
		}
	}
	return append(refs, others...)
}

func (q *pyQuery) callHierarchy() (res CallHierarchyResult, ok bool) {
	var found *jedi.Calls
	if err := q.ask("calls", &found); err != nil || found == nil {
		return res, false
	}
	res = CallHierarchyResult{TargetName: found.Target.Name, TargetFile: found.Target.Path, TargetLine: found.Target.Line}
	edge := func(p jedi.Place) CallHierarchyEdge {
		return CallHierarchyEdge{FuncName: p.Func, FilePath: p.Path, Line: p.Line, Col: p.Col + 1, FuncLine: p.FuncLine, Preview: p.Preview}
	}
	for _, p := range found.Callers {
		res.Callers = append(res.Callers, edge(p))
	}
	for _, p := range found.Callees {
		res.Callees = append(res.Callees, edge(p))
	}
	return res, true
}

// classes lists the classes that the one at the cursor extends, nearest first, and then those
// that extend it, each under the one it extends. At a method it lists the methods of these that
// it overrides, and that override it. It fails if the cursor is at neither.
func (q *pyQuery) classes() (string, []ImplementationMatch, bool) {
	var found *jedi.Classes
	if err := q.ask("classes", &found); err != nil || found == nil {
		return "", nil, false
	}
	name := found.Target.Name
	if found.Method != "" {
		name += "." + found.Method
	}
	var out []ImplementationMatch
	add := func(c jedi.Class, relation, methodRelation string) {
		indent := strings.Repeat("  ", max(c.Depth-1, 0))
		m := ImplementationMatch{Label: indent + "class " + c.Name, Relation: relation, FilePath: c.Path, Line: c.Line, Col: c.Col + 1}
		if i, j := strings.Index(c.Preview, "("), strings.LastIndex(c.Preview, ")"); i >= 0 && j > i {
			m.Detail = c.Preview[i : j+1]
		}
		if found.Method != "" {
			if c.MethodLine == 0 {
				return
			}
			m.Label, m.Detail = indent+"def "+c.Name+"."+found.Method, ""
			m.Relation, m.Line, m.Col = methodRelation, c.MethodLine, c.MethodCol+1
		}
		out = append(out, m)
	}
	for _, c := range found.Supers {
		add(c, "superclass", "overridden")
	}
	for _, c := range found.Subs {
		add(c, "subclass", "overrides")
	}
	return name, out, true
}

func (q *pyQuery) signature() *SignatureInfo {
	var sig *jedi.Signature
	if err := q.ask("signature", &sig); err != nil || sig == nil {
		return nil
	}
	return &SignatureInfo{Label: sig.Label, Spans: paramSpans(sig.Label, sig.Params), Active: sig.Index, Doc: sig.Doc}
}

// paramSpans returns where the parameters are in what a call looks like.
func paramSpans(label string, params []string) [][2]int {
	var spans [][2]int
	from := max(strings.Index(label, "("), 0)
	for _, prm := range params {
		i := strings.Index(label[from:], prm)
		if i < 0 {
			spans = append(spans, [2]int{})
			continue
		}
		i += from
		from = i + len(prm)
		spans = append(spans, [2]int{i, from})
	}
	return spans
}
