package gosem

import (
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"hash/fnv"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/fuzzy"

	"golang.org/x/tools/go/ast/astutil"
	"golang.org/x/tools/go/types/typeutil"
)

// Completion is one candidate for the text at the cursor.
type Completion struct {
	Label   string
	Kind    string // func, method, struct, interface, type, const, var, field, package, keyword
	Detail  string // its type or signature
	Doc     string
	Insert  string
	Import  string // import path to add to the file when the candidate is accepted
	Replace int    // bytes before the cursor that Insert replaces; -1 for the identifier being typed
	Score   int
}

// candidate is a completion before it is matched against what was typed.
type candidate struct {
	label, kind, detail, insert string
	imp                         string
	base                        int       // rank among candidates that match equally well
	pos                         token.Pos // declaration, for the documentation
	doc                         string
	docDone                     bool
	whenTyped                   int // shown only once this many characters are typed
}

// placeholder stands for the identifier that is about to be typed.
const placeholder = "charmCursorHere"

var goKeywords = []string{
	"break", "case", "chan", "const", "continue", "default", "defer", "else", "fallthrough", "for",
	"func", "go", "goto", "if", "import", "interface", "map", "package", "range", "return",
	"select", "struct", "switch", "type", "var",
}

func isIdentRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// identStart returns where the identifier that ends at off begins.
func identStart(src string, off int) int {
	start := off
	for start > 0 {
		r, n := utf8.DecodeLastRuneInString(src[:start])
		if !isIdentRune(r) {
			break
		}
		start -= n
	}
	return start
}

// lexContext says whether off is inside a comment or a string literal, where a string starts,
// and whether it is the path of an import.
func lexContext(src string, off int) (in token.Token, litStart int, importing bool) {
	fs := token.NewFileSet()
	f := fs.AddFile("", -1, len(src))
	var sc scanner.Scanner
	sc.Init(f, []byte(src), nil, scanner.ScanComments)
	state := 0 // 1 after "import", 2 inside "import ("
	for {
		pos, tok, lit := sc.Scan()
		if tok == token.EOF {
			return token.ILLEGAL, 0, false
		}
		o := f.Offset(pos)
		if o >= off {
			return token.ILLEGAL, 0, false
		}
		end := o + len(lit)
		switch tok {
		case token.COMMENT:
			if off < end || (strings.HasPrefix(lit, "//") && off == end) || (strings.HasPrefix(lit, "/*") && !strings.HasSuffix(lit, "*/")) {
				return token.COMMENT, o, false
			}
		case token.STRING, token.CHAR:
			closed := len(lit) >= 2 && lit[len(lit)-1] == lit[0]
			if off < end || (!closed && off == end) {
				return token.STRING, o, state != 0 && tok == token.STRING
			}
			if state == 1 {
				state = 0
			}
		case token.IMPORT:
			state = 1
		case token.LPAREN:
			if state == 1 {
				state = 2
			}
		case token.RPAREN:
			if state == 2 {
				state = 0
			}
		case token.SEMICOLON:
			if state == 1 {
				state = 0
			}
		}
	}
}

func hashString(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return h.Sum64()
}

// Complete returns up to limit candidates for the cursor at a 0-based line and column of file,
// best first. It does not wait for packages that are still loading: it returns ErrNotReady.
func (s *Snapshot) Complete(file string, line, col, limit int) ([]Completion, error) {
	file = filepath.Clean(file)
	src := s.Source(file)
	off := offsetOf(src, line, col)
	start := identStart(src, off)
	prefix := src[start:off]
	if prefix != "" && prefix[0] >= '0' && prefix[0] <= '9' {
		return nil, nil
	}
	switch in, litStart, importing := lexContext(src, off); in {
	case token.COMMENT:
		return nil, nil
	case token.STRING:
		if importing {
			return s.importCompletions(file, src, litStart, off, limit), nil
		}
		return nil, nil
	}

	e := s.e
	before, after := hashString(src[:start]), hashString(src[off:])
	e.mu.Lock()
	cc := e.compl
	e.mu.Unlock()
	if cc == nil || cc.file != file || cc.start != start || cc.before != before || cc.after != after {
		cands, err := s.candidates(file, src, start, off)
		if err != nil {
			return nil, err
		}
		cc = &complCache{file: file, start: start, before: before, after: after, cands: cands}
		e.mu.Lock()
		e.compl = cc
		e.mu.Unlock()
	}

	type scored struct {
		i     int
		score int
	}
	var hits []scored
	lowPrefix := strings.ToLower(prefix)
	for i := range cc.cands {
		c := &cc.cands[i]
		if utf8.RuneCountInString(prefix) < c.whenTyped {
			continue
		}
		score := c.base * 10
		if prefix != "" {
			if !strings.Contains(strings.ToLower(c.label), lowPrefix[:1]) {
				continue
			}
			res := fuzzy.Match(prefix, c.label)
			if !res.Matched {
				continue
			}
			score += res.Score
			if c.label[0] == prefix[0] {
				score += 40
			}
		}
		hits = append(hits, scored{i, score})
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].score != hits[b].score {
			return hits[a].score > hits[b].score
		}
		return cc.cands[hits[a].i].label < cc.cands[hits[b].i].label
	})
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]Completion, 0, len(hits))
	for _, h := range hits {
		cc.docMu.Lock()
		doc, done := cc.cands[h.i].doc, cc.cands[h.i].docDone
		cc.docMu.Unlock()
		c := &cc.cands[h.i]
		if !done {
			if c.pos.IsValid() && c.kind != "package" && c.kind != "keyword" {
				if p := e.fset.Position(c.pos); p.Filename != "" {
					doc = s.docAt(p.Filename, p.Offset)
				}
			}
			cc.docMu.Lock()
			if !cc.cands[h.i].docDone {
				cc.cands[h.i].doc = doc
				cc.cands[h.i].docDone = true
			} else {
				doc = cc.cands[h.i].doc
			}
			cc.docMu.Unlock()
		}
		out = append(out, Completion{
			Label: c.label, Kind: c.kind, Detail: c.detail, Doc: doc, Insert: c.insert,
			Import: c.imp, Replace: -1, Score: h.score,
		})
	}
	return out, nil
}

// candidates computes everything that could be completed at the identifier starting at start.
func (s *Snapshot) candidates(file, src string, start, off int) ([]candidate, error) {
	e := s.e
	j := start
	for j > 0 && (src[j-1] == ' ' || src[j-1] == '\t' || src[j-1] == '\n' || src[j-1] == '\r') {
		j--
	}
	dot := -1
	if j > 0 && src[j-1] == '.' && (j < 2 || src[j-2] != '.') {
		dot = j - 1
	}

	var view *View
	var pf *parsedFile
	var err error
	if start == off {
		// Nothing typed yet: give the parser an identifier to hold on to.
		pf = e.parseSource(file, []byte(src[:off]+placeholder+src[off:]), false)
		pf.stamp = "completion"
		defer e.fset.RemoveFile(pf.tok)
		view, err = s.view(viewReq{kind: viewCursor, file: file, offset: start, override: pf}, false)
	} else {
		view, err = s.view(viewReq{kind: viewCursor, file: file, offset: start}, false)
		if view != nil {
			pf = view.file(file)
		}
	}
	if err != nil {
		return nil, err
	}
	f := view.syntax[file]
	if pf == nil || pf.tok == nil || f == nil {
		return nil, nil
	}
	pos := token.Pos(pf.tok.Base() + clamp(start, 0, pf.tok.Size()))
	path, _ := astutil.PathEnclosingInterval(f, pos, pos)
	id, _ := first(path).(*ast.Ident)
	if id != nil {
		if _, declaring := view.Info.Defs[id]; declaring || id == f.Name {
			return nil, nil // a new name is being written
		}
	}
	var cands []candidate
	if dot >= 0 {
		var x ast.Expr
		exprPath := path
		if id != nil && len(path) > 1 {
			if sel, ok := path[1].(*ast.SelectorExpr); ok && sel.Sel == id {
				x = sel.X
				exprPath = path[1:]
			}
		}
		exp, _ := view.expected(exprPath)
		cands = s.selectorCandidates(view, pos, x, src[:dot], exp)
	} else {
		cands = s.scopeCandidates(view, pos, path, id)
	}
	if start == off && pf.tok != nil {
		// pf.tok leaves e.fset on return, so resolve documentation offsets for local declarations now.
		base, end := pf.tok.Pos(0), pf.tok.Pos(pf.tok.Size())
		for i := range cands {
			c := &cands[i]
			if !c.docDone && c.pos >= base && c.pos <= end && c.kind != "package" && c.kind != "keyword" {
				declOff := pf.tok.Offset(c.pos)
				if declOff > off {
					declOff -= len(placeholder)
				}
				c.doc = s.docAt(file, declOff)
				c.docDone = true
			}
		}
	}
	return cands, nil
}

// selectorCandidates lists the members of what stands before a dot.
func (s *Snapshot) selectorCandidates(view *View, pos token.Pos, x ast.Expr, before string, exp types.Type) []candidate {
	var t types.Type
	isType := false
	scope := view.Pkg.Scope().Innermost(pos)
	if scope == nil {
		scope = view.Pkg.Scope()
	}
	classify := func(name string) (cands []candidate, done bool) {
		_, obj := scope.LookupParent(name, pos)
		switch obj := obj.(type) {
		case *types.PkgName:
			return s.packageMembers(view, obj.Imported(), "", exp), true
		case nil:
			return s.unimportedMembers(view, name, exp), true
		}
		return nil, false
	}
	if x != nil {
		if xid, ok := x.(*ast.Ident); ok {
			if cands, done := classify(xid.Name); done {
				return cands
			}
		}
		if tv, ok := view.Info.Types[x]; ok && tv.Type != nil {
			t, isType = tv.Type, tv.IsType()
		}
	}
	if !validType(t) {
		// The parser may have lost the selector; type the text before the dot on its own.
		text := exprBefore(before)
		if text == "" {
			return nil
		}
		expr, err := parser.ParseExpr(text)
		if err != nil {
			return nil
		}
		if xid, ok := expr.(*ast.Ident); ok {
			if cands, done := classify(xid.Name); done {
				return cands
			}
		}
		info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue)}
		if err := types.CheckExpr(s.e.fset, view.Pkg, pos, expr, info); err != nil {
			return nil
		}
		tv := info.Types[expr]
		t, isType = tv.Type, tv.IsType()
	}
	if !validType(t) {
		return nil
	}
	return s.memberCandidates(view, t, isType, exp)
}

func validType(t types.Type) bool {
	if t == nil {
		return false
	}
	if b, ok := t.(*types.Basic); ok && b.Kind() == types.Invalid {
		return false
	}
	return true
}

// exprBefore returns the expression that text ends with: names, selectors, calls and indexes.
func exprBefore(text string) string {
	i := len(text)
	for i > 0 {
		c := text[i-1]
		switch {
		case c == ')' || c == ']' || c == '}':
			open := map[byte]byte{')': '(', ']': '[', '}': '{'}[c]
			depth := 0
			k := i
			for k > 0 {
				k--
				if text[k] == c {
					depth++
				} else if text[k] == open {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			if depth != 0 {
				return strings.TrimSpace(text[i:])
			}
			i = k
		case c == '.' || c == '_' || c >= 0x80 || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
			i--
		case (c == ' ' || c == '\t' || c == '\n') && i < len(text) && text[i] == '.':
			i-- // a chain continued on the next line
		default:
			return strings.TrimSpace(text[i:])
		}
	}
	return strings.TrimSpace(text[i:])
}

// memberCandidates lists the fields and methods of t that the view's package may use.
func (s *Snapshot) memberCandidates(view *View, t types.Type, isType bool, exp types.Type) []candidate {
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		t = ptr.Elem()
	}
	names := map[string]bool{}
	if !isType {
		seen := map[types.Type]bool{}
		queue := []types.Type{t}
		for len(queue) > 0 && len(seen) < 64 {
			cur := queue[0]
			queue = queue[1:]
			if p, ok := types.Unalias(cur).(*types.Pointer); ok {
				cur = p.Elem()
			}
			if seen[cur] {
				continue
			}
			seen[cur] = true
			st, ok := cur.Underlying().(*types.Struct)
			if !ok {
				continue
			}
			for i := range st.NumFields() {
				f := st.Field(i)
				names[f.Name()] = true
				if f.Embedded() {
					queue = append(queue, f.Type())
				}
			}
		}
	}
	for _, sel := range typeutil.IntuitiveMethodSet(t, nil) {
		names[sel.Obj().Name()] = true
	}
	var out []candidate
	for name := range names {
		obj, _, _ := types.LookupFieldOrMethod(t, true, view.Pkg, name)
		if obj == nil {
			continue
		}
		base := 50
		if _, isField := obj.(*types.Var); isField {
			base = 55
		}
		c := view.objCandidate(obj, base+typeBonus(obj, exp, false))
		out = append(out, c)
	}
	return out
}

// packageMembers lists the exported names of pkg; imp is set when the package is not imported yet.
func (s *Snapshot) packageMembers(view *View, pkg *types.Package, imp string, exp types.Type) []candidate {
	var out []candidate
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if obj == nil || !obj.Exported() {
			continue
		}
		c := view.objCandidate(obj, 50+typeBonus(obj, exp, false))
		c.imp = imp
		if imp != "" {
			c.detail = strings.TrimSpace(c.detail + "  (import " + strconv.Quote(imp) + ")")
		}
		out = append(out, c)
	}
	return out
}

// unimportedMembers completes after the name of a package that the file does not import yet.
func (s *Snapshot) unimportedMembers(view *View, name string, exp types.Type) []candidate {
	e := s.e
	var refs []pkgRef
	for _, ref := range e.importable(view.dir) {
		if ref.name == name {
			refs = append(refs, ref)
		}
	}
	sort.SliceStable(refs, func(i, j int) bool { return len(refs[i].path) < len(refs[j].path) })
	if len(refs) > 3 {
		refs = refs[:3]
	}
	var out []candidate
	for rank, ref := range refs {
		if !e.lockBuild(false) {
			break // a long build is running; the candidates come next time
		}
		d, err := s.newBuild(true).ensureDecl(ref.dir, vPlain, e.ctxFor(view.dir))
		e.unlockBuild()
		if err != nil || d == nil || d.types == nil || d.types.Name() != name {
			continue
		}
		for _, c := range s.packageMembers(view, d.types, ref.path, exp) {
			c.base -= rank * 5
			out = append(out, c)
		}
	}
	return out
}

// scopeCandidates lists the names that are visible at pos.
func (s *Snapshot) scopeCandidates(view *View, pos token.Pos, path []ast.Node, id *ast.Ident) []candidate {
	exp, wantType := view.expected(path)
	out := view.literalFields(path, id)
	scope := view.Pkg.Scope().Innermost(pos)
	if scope == nil {
		scope = view.Pkg.Scope()
	}
	seen := map[string]bool{}
	imported := map[string]bool{}
	depth := 0
	for sc := scope; sc != nil; sc = sc.Parent() {
		for _, name := range sc.Names() {
			if seen[name] || name == "_" || name == placeholder {
				continue
			}
			_, obj := scope.LookupParent(name, pos)
			if obj == nil {
				continue
			}
			seen[name] = true
			if obj.Pos() == pos {
				continue // the identifier being typed
			}
			base := max(60, 90-depth*3)
			switch {
			case sc == types.Universe:
				base = 20
			case sc == view.Pkg.Scope():
				base = 50
			case sc.Parent() == view.Pkg.Scope():
				base = 45
			}
			if pn, ok := obj.(*types.PkgName); ok {
				imported[pn.Imported().Path()] = true
			}
			out = append(out, view.objCandidate(obj, base+typeBonus(obj, exp, wantType)))
		}
		depth++
	}
	for _, kw := range goKeywords {
		if !seen[kw] {
			out = append(out, candidate{label: kw, kind: "keyword", insert: kw, base: 40, whenTyped: 1})
		}
	}
	// Packages that are not imported yet; accepting one adds the import.
	for _, ref := range s.e.importable(view.dir) {
		if imported[ref.path] || seen[ref.name] {
			continue
		}
		out = append(out, candidate{
			label: ref.name, kind: "package", insert: ref.name, imp: ref.path,
			detail: strconv.Quote(ref.path) + "  (add import)", base: 5, whenTyped: 2,
		})
	}
	return out
}

// objCandidate renders obj as a completion candidate.
func (v *View) objCandidate(obj types.Object, base int) candidate {
	q := v.qualifier()
	c := candidate{label: obj.Name(), insert: obj.Name(), base: base, pos: obj.Pos(), kind: "var"}
	switch o := obj.(type) {
	case *types.Func:
		c.kind = "func"
		if sig, ok := o.Type().(*types.Signature); ok && sig.Recv() != nil {
			c.kind = "method"
		}
		c.detail = types.TypeString(o.Type(), q)
		c.insert = o.Name() + "()"
	case *types.Var:
		if o.IsField() {
			c.kind = "field"
		}
		c.detail = types.TypeString(o.Type(), q)
	case *types.Const:
		c.kind = "const"
		c.detail = types.TypeString(o.Type(), q)
		if val := o.Val(); val != nil {
			if vs := val.ExactString(); len(vs) <= 24 {
				c.detail += " = " + vs
			}
		}
	case *types.TypeName:
		c.kind = "type"
		switch u := o.Type().Underlying().(type) {
		case *types.Struct:
			c.kind, c.detail = "struct", "struct"
		case *types.Interface:
			c.kind, c.detail = "interface", "interface"
		default:
			c.detail = types.TypeString(u, q)
		}
		if o.Pkg() == nil {
			c.detail = "builtin type"
		}
	case *types.PkgName:
		c.kind = "package"
		c.detail = strconv.Quote(o.Imported().Path())
		c.pos = token.NoPos
	case *types.Builtin:
		c.kind = "func"
		c.detail = "builtin"
		c.insert = o.Name() + "()"
	case *types.Nil:
		c.kind = "const"
		c.detail = "nil"
	}
	if len(c.detail) > 120 {
		c.detail = c.detail[:117] + "..."
	}
	return c
}

// typeBonus ranks obj higher when it fits the type the context expects.
func typeBonus(obj types.Object, exp types.Type, wantType bool) int {
	if wantType {
		switch obj.(type) {
		case *types.TypeName:
			return 40
		case *types.PkgName:
			return 10
		}
		return -30
	}
	if !validType(exp) {
		return 0
	}
	if iface, ok := exp.Underlying().(*types.Interface); ok && iface.Empty() {
		return 0 // anything fits
	}
	fits := func(t types.Type) bool {
		if !validType(t) {
			return false
		}
		if b, ok := t.(*types.Basic); ok && b.Kind() == types.UntypedNil {
			return false
		}
		return types.AssignableTo(t, exp)
	}
	switch o := obj.(type) {
	case *types.Var, *types.Const:
		if fits(o.Type()) {
			return 60
		}
	case *types.Func:
		if fits(o.Type()) {
			return 60
		}
		if sig, ok := o.Type().(*types.Signature); ok && sig.Results().Len() == 1 && fits(sig.Results().At(0).Type()) {
			return 45
		}
	case *types.Nil:
		switch exp.Underlying().(type) {
		case *types.Pointer, *types.Slice, *types.Map, *types.Chan, *types.Signature, *types.Interface:
			return 30
		}
	case *types.TypeName:
		if types.Identical(o.Type(), exp) {
			return 35
		}
		if p, ok := exp.Underlying().(*types.Pointer); ok && types.Identical(o.Type(), p.Elem()) {
			return 30
		}
	}
	return 0
}

// literalFields offers the fields of the struct literal the cursor is in that are not set yet.
func (v *View) literalFields(path []ast.Node, id *ast.Ident) []candidate {
	if id == nil || len(path) < 2 {
		return nil
	}
	var lit *ast.CompositeLit
	switch p := path[1].(type) {
	case *ast.CompositeLit:
		for _, elt := range p.Elts {
			if elt == ast.Expr(id) {
				lit = p
			}
		}
	case *ast.KeyValueExpr:
		if p.Key == ast.Expr(id) && len(path) > 2 {
			lit, _ = path[2].(*ast.CompositeLit)
		}
	}
	if lit == nil {
		return nil
	}
	t := v.Info.TypeOf(lit)
	if !validType(t) {
		return nil
	}
	if p, ok := types.Unalias(t).Underlying().(*types.Pointer); ok {
		t = p.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	set := map[string]bool{}
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok && k != id {
				set[k.Name] = true
			}
		}
	}
	q := v.qualifier()
	var out []candidate
	for i := range st.NumFields() {
		f := st.Field(i)
		if set[f.Name()] || (!f.Exported() && f.Pkg() != nil && f.Pkg().Path() != v.Pkg.Path()) {
			continue
		}
		out = append(out, candidate{
			label: f.Name(), kind: "field", insert: f.Name() + ": ", detail: types.TypeString(f.Type(), q),
			base: 130, pos: f.Pos(),
		})
	}
	return out
}

// expected infers the type that the expression at path[0] should have from where it stands, and
// whether a type rather than a value is wanted there.
func (v *View) expected(path []ast.Node) (types.Type, bool) {
	if len(path) < 2 {
		return nil, false
	}
	expr, ok := path[0].(ast.Expr)
	if !ok {
		return nil, false
	}
	i := 1
	for i < len(path) {
		if p, ok := path[i].(*ast.ParenExpr); ok {
			expr = p
			i++
			continue
		}
		break
	}
	if i >= len(path) {
		return nil, false
	}
	typeOf := func(e ast.Expr) types.Type {
		if e == nil {
			return nil
		}
		t := v.Info.TypeOf(e)
		if !validType(t) {
			return nil
		}
		return types.Default(t)
	}
	index := func(list []ast.Expr) int {
		for k, e := range list {
			if e == expr {
				return k
			}
		}
		return -1
	}
	boolType := types.Typ[types.Bool]
	switch p := path[i].(type) {
	case *ast.AssignStmt:
		if k := index(p.Rhs); k >= 0 && p.Tok != token.DEFINE {
			if len(p.Lhs) == len(p.Rhs) {
				return typeOf(p.Lhs[k]), false
			}
			if len(p.Lhs) == 1 {
				return typeOf(p.Lhs[0]), false
			}
		}
	case *ast.ValueSpec:
		if p.Type == expr {
			return nil, true
		}
		if index(p.Values) >= 0 && p.Type != nil {
			return typeOf(p.Type), false
		}
	case *ast.CallExpr:
		k := index(p.Args)
		if k < 0 {
			return nil, false
		}
		tv, ok := v.Info.Types[p.Fun]
		if !ok || tv.Type == nil {
			return nil, false
		}
		if tv.IsType() {
			return tv.Type, false // a conversion
		}
		sig, ok := tv.Type.Underlying().(*types.Signature)
		if !ok {
			return nil, false
		}
		params := sig.Params()
		switch {
		case sig.Variadic() && k >= params.Len()-1:
			if sl, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
				return sl.Elem(), false
			}
		case k < params.Len():
			return params.At(k).Type(), false
		}
	case *ast.ReturnStmt:
		k := index(p.Results)
		for _, n := range path[i:] {
			var sig *types.Signature
			switch fn := n.(type) {
			case *ast.FuncLit:
				sig, _ = v.Info.TypeOf(fn).(*types.Signature)
			case *ast.FuncDecl:
				if obj := v.Info.Defs[fn.Name]; obj != nil {
					sig, _ = obj.Type().(*types.Signature)
				}
			default:
				continue
			}
			if sig != nil && k >= 0 && k < sig.Results().Len() && len(p.Results) == sig.Results().Len() {
				return sig.Results().At(k).Type(), false
			}
			break
		}
	case *ast.BinaryExpr:
		if p.Op == token.LAND || p.Op == token.LOR {
			return boolType, false
		}
		other := p.X
		if p.X == expr {
			other = p.Y
		}
		if p.Op == token.SHL || p.Op == token.SHR {
			return nil, false
		}
		return typeOf(other), false
	case *ast.UnaryExpr:
		if p.Op == token.NOT {
			return boolType, false
		}
	case *ast.IfStmt:
		if p.Cond == expr {
			return boolType, false
		}
	case *ast.ForStmt:
		if p.Cond == expr {
			return boolType, false
		}
	case *ast.SendStmt:
		if p.Value == expr {
			if t := typeOf(p.Chan); t != nil {
				if ch, ok := t.Underlying().(*types.Chan); ok {
					return ch.Elem(), false
				}
			}
		}
	case *ast.IndexExpr:
		if p.Index == expr {
			if t := typeOf(p.X); t != nil {
				if m, ok := t.Underlying().(*types.Map); ok {
					return m.Key(), false
				}
				return types.Typ[types.Int], false
			}
		}
	case *ast.KeyValueExpr:
		if i+1 >= len(path) {
			return nil, false
		}
		lit, ok := path[i+1].(*ast.CompositeLit)
		if !ok {
			return nil, false
		}
		t := typeOf(lit)
		if t == nil {
			return nil, false
		}
		if ptr, ok := t.Underlying().(*types.Pointer); ok {
			t = ptr.Elem()
		}
		switch u := t.Underlying().(type) {
		case *types.Struct:
			if key, ok := p.Key.(*ast.Ident); ok && p.Value == expr {
				for k := range u.NumFields() {
					if u.Field(k).Name() == key.Name {
						return u.Field(k).Type(), false
					}
				}
			}
		case *types.Map:
			if p.Value == expr {
				return u.Elem(), false
			}
			return u.Key(), false
		case *types.Slice:
			if p.Value == expr {
				return u.Elem(), false
			}
		case *types.Array:
			if p.Value == expr {
				return u.Elem(), false
			}
		}
	case *ast.CompositeLit:
		if p.Type == expr {
			return nil, true
		}
		k := index(p.Elts)
		t := typeOf(p)
		if k < 0 || t == nil {
			return nil, false
		}
		switch u := t.Underlying().(type) {
		case *types.Slice:
			return u.Elem(), false
		case *types.Array:
			return u.Elem(), false
		case *types.Map:
			return u.Key(), false
		}
	case *ast.CaseClause:
		if index(p.List) < 0 {
			return nil, false
		}
		for _, n := range path[i:] {
			switch sw := n.(type) {
			case *ast.SwitchStmt:
				return typeOf(sw.Tag), false
			case *ast.TypeSwitchStmt:
				return nil, true
			}
		}
	case *ast.Field:
		return nil, p.Type == expr
	case *ast.TypeSpec:
		return nil, p.Type == expr
	case *ast.StarExpr, *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.Ellipsis:
		// Part of a type expression if the enclosing one is.
		if _, want := v.expected(path[i:]); want {
			return nil, true
		}
		switch p.(type) {
		case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.Ellipsis:
			return nil, true
		}
	case *ast.TypeAssertExpr:
		return nil, p.Type == expr
	}
	return nil, false
}

// importCompletions completes an import path inside its string literal.
func (s *Snapshot) importCompletions(file, src string, litStart, off, limit int) []Completion {
	typed := src[min(litStart+1, off):off]
	closing := `"`
	if off < len(src) && src[off] == '"' {
		closing = ""
	}
	var out []Completion
	seen := map[string]bool{}
	for _, ref := range s.e.importable(filepath.Dir(file)) {
		if seen[ref.path] {
			continue
		}
		score := 0
		switch {
		case strings.HasPrefix(ref.path, typed):
			score = 2000 - len(ref.path)
		case typed != "" && strings.HasPrefix(ref.name, typed):
			score = 1000 - len(ref.path)
		default:
			continue
		}
		seen[ref.path] = true
		out = append(out, Completion{
			Label: ref.path, Kind: "package", Detail: "package " + ref.name, Insert: ref.path + closing,
			Replace: len(typed), Score: score,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Label < out[j].Label
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
