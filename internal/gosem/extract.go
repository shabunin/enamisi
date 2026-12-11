package gosem

import (
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/scanner"
	"go/token"
	"go/types"
	"sort"
	"strings"
)

// Span is a selection in a file: 0-based lines and byte columns.
type Span struct{ Line, Col, EndLine, EndCol int }

// selection is the code a refactoring works on: an expression, or statements that follow each
// other.
type selection struct {
	*refactoring
	start, end int
	expr       ast.Expr   // the expression, if it is one
	stmts      []ast.Stmt // the statements, if not
	path       []ast.Node // what is around it, innermost first
}

func (r *refactoring) off(p token.Pos) int { return r.s.e.fset.Position(p).Offset }

func (sel *selection) contains(p token.Pos) bool {
	off := sel.off(p)
	return sel.start <= off && off < sel.end
}

// selected finds out what code is selected.
func (s *Snapshot) selected(file string, span Span, block bool) (*selection, error) {
	if span.EndLine < span.Line || span.EndLine == span.Line && span.EndCol < span.Col {
		span = Span{span.EndLine, span.EndCol, span.Line, span.Col}
	}
	r, err := s.refactorSoon(file, span.Line, span.Col, block)
	if err != nil {
		return nil, err
	}
	a, b := offsetOf(r.src, span.Line, span.Col), offsetOf(r.src, span.EndLine, span.EndCol)
	// The character under the cursor looks selected, too.
	for _, end := range []int{b + 1, b} {
		if end > len(r.src) {
			continue
		}
		start := a
		for start < end && strings.IndexByte(" \t\r\n;", r.src[start]) >= 0 {
			start++
		}
		for start < end && strings.IndexByte(" \t\r\n;", r.src[end-1]) >= 0 {
			end--
		}
		if start == end {
			continue
		}
		sel := &selection{refactoring: r, start: start, end: end}
		if sel.findExpr() || sel.findStmts() {
			return sel, nil
		}
	}
	return nil, errors.New("select an expression or whole statements")
}

// walk visits the nodes of the file with what is around them, innermost first.
func (r *refactoring) walk(root ast.Node, visit func(n ast.Node, path []ast.Node) bool) {
	var stack []ast.Node
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		path := make([]ast.Node, len(stack))
		for i, p := range stack {
			path[len(stack)-1-i] = p
		}
		if !visit(n, path) {
			return false
		}
		stack = append(stack, n)
		return true
	})
}

func (sel *selection) findExpr() bool {
	sel.walk(sel.f, func(n ast.Node, path []ast.Node) bool {
		if sel.expr != nil || sel.off(n.End()) < sel.start || sel.off(n.Pos()) > sel.end {
			return false
		}
		e, ok := n.(ast.Expr)
		if !ok || sel.off(n.Pos()) != sel.start || sel.off(n.End()) != sel.end {
			return true
		}
		tv, ok := sel.view.Info.Types[e]
		if id, isID := e.(*ast.Ident); isID && !ok {
			if v, isVar := sel.view.Info.Uses[id].(*types.Var); isVar {
				tv, ok = types.TypeAndValue{Type: v.Type()}, true
			}
		}
		if !ok || tv.IsType() || tv.IsBuiltin() {
			return true
		}
		sel.expr, sel.path = e, path
		return false
	})
	return sel.expr != nil
}

// stmtList returns the statements that n consists of, and the offsets they are between.
func (r *refactoring) stmtList(n ast.Node) (list []ast.Stmt, from, to token.Pos) {
	switch n := n.(type) {
	case *ast.BlockStmt:
		for _, st := range n.List {
			switch st.(type) {
			case *ast.CaseClause, *ast.CommClause:
				return nil, token.NoPos, token.NoPos // the cases of a switch are no statements
			}
		}
		return n.List, n.Lbrace + 1, n.Rbrace
	case *ast.CaseClause:
		return n.Body, n.Colon + 1, n.End()
	case *ast.CommClause:
		return n.Body, n.Colon + 1, n.End()
	}
	return nil, token.NoPos, token.NoPos
}

func (sel *selection) findStmts() bool {
	sel.walk(sel.f, func(n ast.Node, path []ast.Node) bool {
		if sel.stmts != nil || sel.off(n.End()) < sel.start || sel.off(n.Pos()) > sel.end {
			return false
		}
		list, from, _ := sel.stmtList(n)
		if !from.IsValid() || sel.off(from) > sel.start {
			return true
		}
		var in []ast.Stmt
		for _, st := range list {
			a, b := sel.off(st.Pos()), sel.off(st.End())
			switch {
			case sel.start <= a && b <= sel.end:
				in = append(in, st)
			case a < sel.end && b > sel.start:
				return true // only a part of it is selected, perhaps of what is inside
			}
		}
		if len(in) == 0 {
			return true
		}
		at := sel.start
		for _, st := range append(in, nil) {
			next := sel.end
			if st != nil {
				next = sel.off(st.Pos())
			}
			if at < next && !onlyComments(sel.src[at:next]) {
				return true
			}
			if st != nil {
				at = sel.off(st.End())
			}
		}
		sel.stmts, sel.path = in, append([]ast.Node{n}, path...)
		return false
	})
	return sel.stmts != nil
}

// onlyComments reports whether there is nothing but comments in text.
func onlyComments(text string) bool {
	fset := token.NewFileSet()
	var sc scanner.Scanner
	ok := true
	sc.Init(fset.AddFile("", fset.Base(), len(text)), []byte(text), func(token.Position, string) { ok = false }, 0)
	for {
		switch _, tok, _ := sc.Scan(); tok {
		case token.EOF:
			return ok
		case token.SEMICOLON:
		default:
			return false
		}
	}
}

// around returns the function declaration that the selection is in, and the innermost function.
func (sel *selection) around() (decl *ast.FuncDecl, owner ast.Node) {
	for _, n := range sel.path {
		switch n := n.(type) {
		case *ast.FuncLit:
			if owner == nil {
				owner = n
			}
		case *ast.FuncDecl:
			if owner == nil {
				owner = n
			}
			decl = n
		}
	}
	return decl, owner
}

// Extractable returns what the selected code can be made: "extract-function", "extract-variable".
func (s *Snapshot) Extractable(file string, span Span) []string {
	sel, err := s.selected(file, span, false)
	if err != nil {
		return nil
	}
	var out []string
	if _, owner := sel.around(); owner != nil {
		out = append(out, "extract-function")
	}
	if sel.expr != nil {
		out = append(out, "extract-variable")
	}
	return out
}

// --- Extract a variable ---

// ExtractVariable gives the selected expression a name: it declares a variable, or a constant,
// before the statement that the expression is in.
func (s *Snapshot) ExtractVariable(file string, span Span, name string) (*Change, error) {
	if !token.IsIdentifier(name) || name == "_" {
		return nil, fmt.Errorf("%q is not a valid Go identifier", name)
	}
	sel, err := s.selected(file, span, true)
	if err != nil {
		return nil, err
	}
	e := sel.expr
	if e == nil && len(sel.stmts) == 1 {
		if es, ok := sel.stmts[0].(*ast.ExprStmt); ok {
			e = es.X
		}
	}
	if e == nil {
		return nil, errors.New("select an expression")
	}
	tv := sel.view.Info.Types[e]
	switch t := tv.Type.(type) {
	case *types.Tuple:
		return nil, errors.New("the call has several results, or none")
	case *types.Basic:
		if t.Kind() == types.UntypedNil {
			return nil, errors.New("nil has no type of its own")
		}
	}
	text := sel.src[sel.start:sel.end]
	pos := e.Pos()
	if scope := sel.view.Pkg.Scope().Innermost(pos); scope != nil {
		if in, obj := scope.LookupParent(name, pos); obj != nil && in != types.Universe && in != sel.view.Pkg.Scope() {
			return nil, fmt.Errorf("there is a %s already", name)
		}
	}

	title := fmt.Sprintf("Extracted %s", name)
	decl := name + " := " + text
	if tv.Value != nil {
		decl = "const " + name + " = " + text
	}
	// The statement before which it goes is the innermost one that is in a list.
	var stmt ast.Stmt
	var inner ast.Node = e
	for _, n := range sel.path {
		if list, from, _ := sel.stmtList(n); from.IsValid() {
			for _, st := range list {
				if st == inner {
					stmt = st
				}
			}
		}
		if stmt != nil {
			break
		}
		inner = n
	}
	c := &Change{Title: title, Count: 1}
	if stmt == nil {
		if _, owner := sel.around(); owner != nil {
			return nil, errors.New("there is no place for a variable here")
		}
		var gd *ast.GenDecl
		for _, n := range sel.path {
			if d, ok := n.(*ast.GenDecl); ok {
				gd = d
			}
		}
		if gd == nil {
			return nil, errors.New("there is no place for a variable here")
		}
		if sel.view.Pkg.Scope().Lookup(name) != nil {
			return nil, fmt.Errorf("there is a %s already", name)
		}
		if tv.Value == nil {
			decl = "var " + name + " = " + text
		}
		at := sel.off(docStart(gd.Doc, gd.Pos()))
		c.Edits = []Edit{{File: sel.pf.path, Start: at, End: at, New: decl + "\n\n"}, {File: sel.pf.path, Start: sel.start, End: sel.end, New: name}}
		return c, s.check(c)
	}
	if es, ok := stmt.(*ast.ExprStmt); ok && es.X == e {
		// It is used by what is yet to be written.
		c.Edits = []Edit{{File: sel.pf.path, Start: sel.start, End: sel.start, New: name + " := "}}
		return c, nil
	}
	if err := sel.movable(e, stmt); err != nil && tv.Value == nil {
		return nil, err
	}
	at := sel.off(stmt.Pos())
	c.Edits = []Edit{
		{File: sel.pf.path, Start: at, End: at, New: decl + "\n" + indentOf(sel.src, at)},
		{File: sel.pf.path, Start: sel.start, End: sel.end, New: name},
	}
	return c, s.check(c)
}

// movable says why the expression e cannot be evaluated before the statement it is in.
func (sel *selection) movable(e ast.Expr, stmt ast.Stmt) error {
	var problem error
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if obj, ok := sel.view.Info.Uses[id].(*types.Var); ok && !obj.IsField() && obj.Pos() >= stmt.Pos() && obj.Pos() < e.Pos() {
				problem = fmt.Errorf("%s is declared in the same statement", id.Name)
			}
		}
		return problem == nil
	})
	if problem != nil {
		return problem
	}
	safe := sel.pure(e) && cannotPanic(sel.view.Info, e)
	var inner ast.Node = e
	for _, n := range sel.path {
		switch p := n.(type) {
		case *ast.ForStmt:
			if inner == p.Cond || inner == p.Post {
				return errors.New("it is evaluated in every iteration of the loop")
			}
		case *ast.BinaryExpr:
			if (p.Op == token.LAND || p.Op == token.LOR) && inner == p.Y && !safe {
				return errors.New("it is evaluated only if what is before it allows that")
			}
		case *ast.IfStmt:
			if inner == p.Else && !safe {
				return errors.New("it is evaluated only if the first condition is false")
			}
			if inner == p.Cond && p.Init != nil && !safe {
				return errors.New("the statement does something before it")
			}
		case *ast.CaseClause:
			if !safe {
				return errors.New("it is evaluated only if the cases before do not apply")
			}
		case *ast.CommClause:
			return errors.New("it is part of a select")
		case *ast.UnaryExpr:
			if p.Op == token.AND {
				return errors.New("its address is taken")
			}
		case *ast.AssignStmt:
			for _, l := range p.Lhs {
				if l == inner {
					return errors.New("it is assigned to")
				}
			}
		case *ast.IncDecStmt:
			return errors.New("it is assigned to")
		case *ast.RangeStmt:
			if inner == p.Key || inner == p.Value {
				return errors.New("it is assigned to")
			}
		}
		if n == stmt {
			return nil
		}
		inner = n
	}
	return nil
}

// cannotPanic reports whether evaluating e, which has no calls, is always possible.
func cannotPanic(info *types.Info, e ast.Expr) bool {
	ok := true
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.StarExpr, *ast.IndexExpr, *ast.SliceExpr, *ast.TypeAssertExpr:
			ok = false
		case *ast.SelectorExpr:
			if t := info.TypeOf(n.X); t != nil {
				switch t.Underlying().(type) {
				case *types.Pointer, *types.Interface:
					ok = false
				}
			}
		case *ast.BinaryExpr:
			if n.Op == token.QUO || n.Op == token.REM || n.Op == token.SHL || n.Op == token.SHR {
				ok = info.Types[n.Y].Value != nil
			}
		}
		return ok
	})
	return ok
}

// --- Extract a function ---

// passed is a variable that the selected code shares with the rest of its function.
type passed struct {
	obj     types.Object // a variable or a constant
	inside  bool         // it is declared in the selection
	read    bool         // the selection needs its value
	set     bool         // the selection assigns to it, or declares it
	address bool         // the selection needs the variable itself
	after   bool         // what is outside of the selection uses what it is set to
	outside bool         // it is used outside of the selection at all
	param   bool
	result  bool
	fresh   bool // the selection sets it before anything else, so it is declared there
	ids     []*ast.Ident
}

func (p *passed) name() string { return p.obj.Name() }

// extraction is the making of a function from a selection.
type extraction struct {
	*selection
	name   string
	decl   *ast.FuncDecl
	owner  ast.Node // the function that the selection is in, *ast.FuncDecl or *ast.FuncLit
	sig    *types.Signature
	vars   []*passed // by where they are declared
	recv   *passed   // the receiver, if the new function is to be a method
	parent map[ast.Node]ast.Node
	qf     types.Qualifier
	need   map[string]bool
	edits  []Edit // to the selected text, at offsets in the file
}

// ExtractFunction turns the selected expression or statements into a function that is called in
// their place, or into a method if they use the receiver.
func (s *Snapshot) ExtractFunction(file string, span Span, name string) (*Change, error) {
	if !token.IsIdentifier(name) || name == "_" {
		return nil, fmt.Errorf("%q is not a valid Go identifier", name)
	}
	sel, err := s.selected(file, span, true)
	if err != nil {
		return nil, err
	}
	x := &extraction{selection: sel, name: name, parent: sel.parents(), need: map[string]bool{}}
	if x.expr != nil {
		if st, ok := x.parent[x.expr].(*ast.ExprStmt); ok {
			if list, _, _ := x.stmtList(x.parent[st]); list != nil {
				x.expr, x.stmts, x.path = nil, []ast.Stmt{st}, x.path[1:]
			}
		}
	}
	x.decl, x.owner = x.around()
	if x.decl == nil || x.owner == nil {
		return nil, errors.New("select code in the body of a function")
	}
	if x.decl.Body == nil || !x.decl.Body.Pos().IsValid() || x.off(x.decl.Body.Pos()) >= x.start {
		return nil, errors.New("select code in the body of a function")
	}
	x.qf = x.view.fileQualifier(x.f, x.need)
	switch o := x.owner.(type) {
	case *ast.FuncDecl:
		if fn, ok := x.view.Info.Defs[o.Name].(*types.Func); ok {
			x.sig = fn.Signature()
		}
	case *ast.FuncLit:
		x.sig, _ = x.view.Info.TypeOf(o).(*types.Signature)
	}
	if x.sig == nil {
		return nil, errors.New("fix the type errors of the function first")
	}
	if err := x.canLeave(); err != nil {
		return nil, err
	}
	if err := x.findVars(); err != nil {
		return nil, err
	}
	call, fn, err := x.build()
	if err != nil {
		return nil, err
	}
	src, err := format.Source([]byte(fn))
	if err != nil {
		return nil, fmt.Errorf("the result would not parse: %v", err)
	}
	at := lineEndAt(x.src, x.off(x.decl.End()))
	gap := "\n"
	if x.src[at-1] != '\n' {
		gap = "\n\n"
	}
	c := &Change{Title: "Extracted " + name, Count: 1, Edits: []Edit{
		{File: x.pf.path, Start: x.start, End: x.end, New: call},
		{File: x.pf.path, Start: at, End: at, New: gap + string(src)},
	}}
	c.Edits = append(c.Edits, importEdits(x.pf.path, x.src, x.need)...)
	return c, s.check(c)
}

// roots are the nodes that were selected.
func (x *extraction) roots() []ast.Node {
	if x.expr != nil {
		return []ast.Node{x.expr}
	}
	var out []ast.Node
	for _, st := range x.stmts {
		out = append(out, st)
	}
	return out
}

// ownFunc reports whether n, which is in the selection, runs as part of the function around the
// selection and not of a function literal in it.
func (x *extraction) ownFunc(n ast.Node) bool {
	for p := x.parent[n]; p != nil; p = x.parent[p] {
		if p == x.owner {
			return true
		}
		if _, ok := p.(*ast.FuncLit); ok {
			return false
		}
	}
	return false
}

// atEnd reports whether the function ends with the selection.
func (x *extraction) atEnd() bool {
	if len(x.stmts) == 0 {
		return false
	}
	var body *ast.BlockStmt
	switch o := x.owner.(type) {
	case *ast.FuncDecl:
		body = o.Body
	case *ast.FuncLit:
		body = o.Body
	}
	return len(body.List) > 0 && body.List[len(body.List)-1] == x.stmts[len(x.stmts)-1]
}

// canLeave says why the selected code cannot be in a function of its own.
func (x *extraction) canLeave() error {
	var problem error
	refuse := func(format string, args ...any) {
		if problem == nil {
			problem = fmt.Errorf(format, args...)
		}
	}
	for _, root := range x.roots() {
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BranchStmt:
				if n.Label != nil {
					if obj := x.view.Info.Uses[n.Label]; obj == nil || !x.contains(obj.Pos()) {
						refuse("%s %s leaves the selection", n.Tok, n.Label.Name)
					}
					return true
				}
				for p := x.parent[n]; ; p = x.parent[p] {
					if p == nil || !x.contains(p.Pos()) || p == x.owner {
						refuse("%s leaves the selection", n.Tok)
						return true
					}
					switch p.(type) {
					case *ast.ForStmt, *ast.RangeStmt:
						if n.Tok != token.FALLTHROUGH {
							return true
						}
					case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
						if n.Tok != token.CONTINUE {
							return true
						}
					}
				}
			case *ast.DeferStmt:
				if x.ownFunc(n) && (!x.atEnd() || x.namedResults() != nil) {
					refuse("a deferred call would run too early")
				}
			case *ast.CallExpr:
				if id, ok := ast.Unparen(n.Fun).(*ast.Ident); ok && id.Name == "recover" && x.ownFunc(n) {
					if _, isBuiltin := x.view.Info.Uses[id].(*types.Builtin); isBuiltin {
						refuse("recover works only in the deferred function itself")
					}
				}
			}
			return true
		})
	}
	ast.Inspect(x.decl, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && !x.contains(id.Pos()) {
			if l, ok := x.view.Info.Uses[id].(*types.Label); ok && x.contains(l.Pos()) {
				refuse("%s is jumped to from outside", l.Name())
			}
		}
		return true
	})
	if x.expr != nil {
		if tv := x.view.Info.Types[x.expr]; tv.Type != nil {
			if _, ok := tv.Type.(*types.Tuple); ok {
				refuse("select the whole statement")
			}
			if b, ok := tv.Type.(*types.Basic); ok && b.Kind() == types.UntypedNil {
				refuse("nil has no type of its own")
			}
		}
		switch p := x.parent[x.expr].(type) {
		case *ast.AssignStmt:
			for _, l := range p.Lhs {
				if l == x.expr {
					refuse("it is assigned to")
				}
			}
		case *ast.IncDecStmt:
			refuse("it is assigned to")
		case *ast.UnaryExpr:
			if p.Op == token.AND {
				refuse("its address is taken")
			}
		}
	}
	return problem
}

// namedResults returns the result parameters of the function around, if they have names.
func (x *extraction) namedResults() []*types.Var {
	var out []*types.Var
	for v := range x.sig.Results().Variables() {
		if v.Name() == "" {
			return nil
		}
		out = append(out, v)
	}
	return out
}

// findVars finds the variables that the selection has in common with what is around it.
func (x *extraction) findVars() error {
	info := x.view.Info
	byObj := map[types.Object]*passed{}
	get := func(obj types.Object) *passed {
		p := byObj[obj]
		if p == nil {
			p = &passed{obj: obj, inside: x.contains(obj.Pos())}
			byObj[obj] = p
			x.vars = append(x.vars, p)
		}
		return p
	}
	// local returns the variable or constant of the function that id refers to.
	local := func(id *ast.Ident) types.Object {
		obj := info.Uses[id]
		if obj == nil {
			obj = info.Defs[id]
		}
		switch o := obj.(type) {
		case *types.Var:
			if o.IsField() {
				return nil
			}
		case *types.Const:
		default:
			return nil
		}
		if obj.Pos() < x.decl.Pos() || obj.Pos() >= x.decl.End() || obj.Name() == "_" {
			return nil
		}
		return obj
	}
	var problem error
	for _, root := range x.roots() {
		ast.Inspect(root, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			if tn, ok := info.Uses[id].(*types.TypeName); ok && tn.Pos() >= x.decl.Body.Pos() && tn.Pos() < x.decl.End() && !x.contains(tn.Pos()) {
				problem = fmt.Errorf("%s is declared in the function", tn.Name())
			}
			if obj := local(id); obj != nil {
				p := get(obj)
				if !p.inside {
					x.use(p, id)
				} else if info.Defs[id] == obj {
					p.set = true
				}
			}
			return true
		})
	}
	if problem != nil {
		return problem
	}
	// A return without values returns those of the named results.
	results := x.namedResults()
	for _, ret := range x.returns() {
		if len(ret.Results) == 0 {
			for _, v := range results {
				get(v).read = true
			}
		}
	}

	// What of that matters outside of the selection.
	hasGoto := false
	ast.Inspect(x.decl, func(n ast.Node) bool {
		if b, ok := n.(*ast.BranchStmt); ok && b.Tok == token.GOTO {
			hasGoto = true
		}
		return !hasGoto
	})
	ast.Inspect(x.decl, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || x.contains(id.Pos()) {
			return true
		}
		obj := local(id)
		if obj == nil || byObj[obj] == nil || obj.Pos() == id.Pos() {
			return true
		}
		p := byObj[obj]
		p.outside = true
		if hasGoto || x.off(id.Pos()) >= x.end || x.runsAgain(obj, id) {
			p.after = true
		}
		// A function literal that was selected sees what happens to it later.
		if x.off(id.Pos()) >= x.end && p.read && x.inLiteral(p) && x.written(id, x.parent) {
			p.address = true
		}
		return true
	})
	for _, v := range results {
		if p := byObj[v]; p != nil {
			p.after, p.outside = true, true
		}
	}

	sort.Slice(x.vars, func(i, j int) bool { return x.vars[i].obj.Pos() < x.vars[j].obj.Pos() })
	for _, p := range x.vars {
		if p.set && !p.inside && p.after && x.inLiteral(p) {
			p.address = true // it may be set after the function has returned
		}
		p.fresh = !p.inside && !p.address && p.set && p.outside && x.setFirst(p)
		p.param = !p.inside && !p.fresh
		p.result = p.set && p.after && !p.address
	}
	return nil
}

// use notes what the selection does with a variable that is declared outside of it.
func (x *extraction) use(p *passed, id *ast.Ident) {
	p.ids = append(p.ids, id)
	info := x.view.Info
	var n ast.Node = id
	whole := true
	for {
		switch q := x.parent[n].(type) {
		case *ast.ParenExpr:
			n = q
			continue
		case *ast.SelectorExpr:
			if q.X != n {
				break
			}
			sel := info.Selections[q]
			if sel == nil {
				break
			}
			_, isPtr := info.TypeOf(q.X).Underlying().(*types.Pointer)
			switch sel.Kind() {
			case types.MethodVal:
				if sig, ok := sel.Obj().Type().(*types.Signature); ok && sig.Recv() != nil && !isPtr && !sel.Indirect() {
					if _, ptrRecv := sig.Recv().Type().(*types.Pointer); ptrRecv {
						p.address = true
					}
				}
			case types.FieldVal:
				if !isPtr && !sel.Indirect() {
					n, whole = q, false
					continue
				}
			}
		case *ast.IndexExpr:
			if _, isArray := info.TypeOf(q.X).Underlying().(*types.Array); q.X == n && isArray {
				n, whole = q, false
				continue
			}
		case *ast.SliceExpr:
			if _, isArray := info.TypeOf(q.X).Underlying().(*types.Array); q.X == n && isArray {
				p.address = true
			}
		case *ast.UnaryExpr:
			if q.Op == token.AND {
				p.address = true
			}
		case *ast.IncDecStmt:
			p.set = true
		case *ast.RangeStmt:
			if q.Key == n || q.Value == n {
				p.set = true
			}
		case *ast.AssignStmt:
			for _, l := range q.Lhs {
				if l == n {
					p.set = true
					if whole && (q.Tok == token.ASSIGN || q.Tok == token.DEFINE) {
						return // what it was does not matter here
					}
				}
			}
		}
		p.read = true
		return
	}
}

// inLiteral reports whether a function literal in the selection uses a variable from outside.
func (x *extraction) inLiteral(p *passed) bool {
	for _, id := range p.ids {
		if !x.ownFunc(id) {
			return true
		}
	}
	return false
}

// runsAgain reports whether id, which is before the selection, may be evaluated after it.
func (x *extraction) runsAgain(obj types.Object, id *ast.Ident) bool {
	if obj.Pos() < x.owner.Pos() {
		return true // it belongs to the function around this function literal
	}
	if !x.ownFunc(id) {
		return true // it is in a function literal
	}
	for _, n := range x.path {
		if n == x.owner {
			return false
		}
		var body *ast.BlockStmt
		switch l := n.(type) {
		case *ast.ForStmt:
			body = l.Body
		case *ast.RangeStmt:
			body = l.Body
		default:
			continue
		}
		if id.Pos() >= n.Pos() && obj.Pos() < body.Pos() {
			return true
		}
	}
	return false
}

// setFirst reports whether the selection sets p before it does anything else with it.
func (x *extraction) setFirst(p *passed) bool {
	for _, st := range x.stmts {
		var in []*ast.Ident
		for _, id := range p.ids {
			if id.Pos() >= st.Pos() && id.Pos() < st.End() {
				in = append(in, id)
			}
		}
		if len(in) == 0 {
			continue
		}
		as, ok := st.(*ast.AssignStmt)
		if !ok || len(in) != 1 || as.Tok != token.ASSIGN && as.Tok != token.DEFINE {
			return false
		}
		for _, l := range as.Lhs {
			if l == in[0] {
				return true
			}
		}
		return false
	}
	return false
}

// returns lists the return statements of the function that were selected.
func (x *extraction) returns() []*ast.ReturnStmt {
	var out []*ast.ReturnStmt
	for _, root := range x.roots() {
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				out = append(out, n)
			}
			return true
		})
	}
	return out
}

func (x *extraction) edit(start, end token.Pos, text string) {
	x.edits = append(x.edits, Edit{Start: x.off(start) - x.start, End: x.off(end) - x.start, New: text})
}

func (x *extraction) typ(t types.Type) string { return types.TypeString(types.Default(t), x.qf) }

func (x *extraction) zero(t types.Type) string { return zeroValue(t, x.qf) }

// unique returns a name that means nothing yet where the selection is.
func (x *extraction) unique(name string) string {
	taken := func(n string) bool {
		for _, p := range x.vars {
			if p.name() == n {
				return true
			}
		}
		scope := x.view.Pkg.Scope().Innermost(x.view.syntaxPos(x.f, x.start))
		if scope == nil {
			return false
		}
		_, obj := scope.LookupParent(n, token.NoPos)
		return obj != nil
	}
	for i, n := 1, name; ; i++ {
		if !taken(n) {
			return n
		}
		n = fmt.Sprintf("%s%d", name, i+1)
	}
}

// syntaxPos converts an offset in f to a position.
func (v *View) syntaxPos(f *ast.File, off int) token.Pos {
	return v.e.fset.File(f.FileStart).Pos(off)
}

// build returns the code that takes the place of the selection, and the function.
func (x *extraction) build() (call, fn string, err error) {
	var results []*passed
	for _, p := range x.vars {
		if p.result {
			results = append(results, p)
		}
	}
	names := map[string]bool{}
	for _, p := range results {
		if names[p.name()] {
			return "", "", fmt.Errorf("two variables called %s are set here", p.name())
		}
		names[p.name()] = true
	}
	if err := x.pickReceiver(results); err != nil {
		return "", "", err
	}

	// The parameters.
	var params, args []string
	paramTypes := []types.Type{}
	for _, p := range x.vars {
		if !p.param || p == x.recv {
			continue
		}
		if v, ok := p.obj.(*types.Var); ok {
			if _, bad := v.Type().(*types.Tuple); bad {
				continue
			}
		}
		if p.address {
			params, args = append(params, p.name()+" *"+x.typ(p.obj.Type())), append(args, "&"+p.name())
			if err := x.throughPointer(p); err != nil {
				return "", "", err
			}
		} else {
			params, args = append(params, p.name()+" "+x.typ(p.obj.Type())), append(args, p.name())
		}
		paramTypes = append(paramTypes, p.obj.Type())
	}
	for _, p := range x.vars {
		if p.param || p.result || p.fresh {
			if name := x.localType(p.obj.Type()); name != "" {
				return "", "", fmt.Errorf("%s is of type %s, which is declared in the function", p.name(), name)
			}
		}
	}
	if x.expr != nil {
		if name := x.localType(x.view.Info.TypeOf(x.expr)); name != "" {
			return "", "", fmt.Errorf("it is of type %s, which is declared in the function", name)
		}
	}
	callee := x.name
	recv := ""
	if x.recv != nil {
		callee = x.recv.name() + "." + x.name
		r := x.decl.Recv
		recv = "(" + x.src[x.off(r.Opening)+1:x.off(r.Closing)] + ") "
	} else if x.view.Pkg.Scope().Lookup(x.name) != nil {
		return "", "", fmt.Errorf("there is a %s already", x.name)
	} else if scope := x.view.Pkg.Scope().Innermost(x.view.syntaxPos(x.f, x.start)); scope != nil {
		if _, obj := scope.LookupParent(x.name, token.NoPos); obj != nil {
			return "", "", fmt.Errorf("there is a %s already", x.name)
		}
	}

	var resultTypes, finals []string
	for _, p := range results {
		resultTypes, finals = append(resultTypes, x.typ(p.obj.Type())), append(finals, p.name())
	}
	head := x.freshVars()
	returns := x.returns()
	do := callee + "(" + strings.Join(args, ", ") + ")"
	indent := indentOf(x.src, x.start)
	lines := func(ls ...string) string { return strings.Join(ls, "\n"+indent) }
	tail := ""

	switch {
	case x.expr != nil:
		t := x.view.Info.TypeOf(x.expr)
		if t == nil {
			return "", "", errors.New("fix the type errors first")
		}
		resultTypes = []string{x.typ(t)}
		call = do
	case len(returns) == 0:
		call = x.assign(results, nil, do)
		if len(results) > 0 {
			tail = "return " + strings.Join(finals, ", ")
		}
	case terminates(x.stmts):
		// It always returns: so does what takes its place.
		for _, p := range results {
			if !x.isResult(p.obj) {
				return "", "", fmt.Errorf("%s is set here and used later", p.name())
			}
		}
		resultTypes = nil
		for v := range x.sig.Results().Variables() {
			resultTypes = append(resultTypes, x.typ(v.Type()))
		}
		x.nameReturns(returns, "", "")
		call = do
		if len(resultTypes) > 0 {
			call = "return " + do
		} else if !x.atEnd() {
			call = lines(do, "return")
		}
	case x.sig.Results().Len() == 0 && x.atEnd():
		for _, p := range results {
			return "", "", fmt.Errorf("%s is set here and used later", p.name())
		}
		call = do
	default:
		call, resultTypes, tail, err = x.earlyReturn(results, returns, do)
		if err != nil {
			return "", "", err
		}
	}

	body, ok := ApplyEdits(x.src[x.start:x.end], x.edits)
	if !ok {
		return "", "", errors.New("internal error: overlapping edits")
	}
	if x.expr != nil {
		body = "return " + body
	}
	typeParams, inst := x.typeParams(paramTypes)
	if inst != "" {
		call = strings.Replace(call, callee+"(", callee+inst+"(", 1)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "func %s%s%s(%s)", recv, x.name, typeParams, strings.Join(params, ", "))
	switch len(resultTypes) {
	case 0:
	case 1:
		b.WriteString(" " + resultTypes[0])
	default:
		b.WriteString(" (" + strings.Join(resultTypes, ", ") + ")")
	}
	b.WriteString(" {\n" + head + body + "\n")
	if tail != "" {
		b.WriteString(tail + "\n")
	}
	b.WriteString("}\n")
	return call, b.String(), nil
}

// localType returns the name of a type declared in the function that t is made of.
func (x *extraction) localType(t types.Type) string {
	name := ""
	anyType(t, func(t types.Type) bool {
		if n, ok := t.(*types.Named); ok && n.Obj().Pos() >= x.decl.Body.Pos() && n.Obj().Pos() < x.decl.Body.End() {
			name = n.Obj().Name()
		}
		return name != ""
	})
	return name
}

func (x *extraction) isResult(obj types.Object) bool {
	for _, v := range x.namedResults() {
		if v == obj {
			return true
		}
	}
	return false
}

// pickReceiver makes the function a method if it needs the receiver, or its type parameters.
func (x *extraction) pickReceiver(results []*passed) error {
	if x.decl.Recv == nil || len(x.decl.Recv.List) == 0 {
		return nil
	}
	var obj types.Object
	if ns := x.decl.Recv.List[0].Names; len(ns) == 1 {
		obj = x.view.Info.Defs[ns[0]]
	}
	var recv *passed
	for _, p := range x.vars {
		if obj != nil && p.obj == obj {
			recv = p
		}
	}
	if recv != nil && (recv.address || recv.result || recv.fresh || !recv.param) {
		return nil // it is set: a parameter like the others
	}
	if recv == nil {
		fn, _ := x.view.Info.Defs[x.decl.Name].(*types.Func)
		if fn == nil || !x.mentionsParams(fn.Signature().RecvTypeParams()) {
			return nil
		}
		if obj == nil || obj.Name() == "_" {
			return errors.New("it needs the type parameters of the receiver, which has no name")
		}
		recv = &passed{obj: obj, param: true}
	}
	m, _, _ := types.LookupFieldOrMethod(obj.Type(), true, x.view.Pkg, x.name)
	if m != nil {
		return fmt.Errorf("there is a %s already", x.name)
	}
	x.recv = recv
	return nil
}

// mentionsParams reports whether the function needs one of the type parameters in list.
func (x *extraction) mentionsParams(list *types.TypeParamList) bool {
	for tp := range list.TypeParams() {
		for _, root := range x.roots() {
			found := false
			ast.Inspect(root, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					if tn, ok := x.view.Info.Uses[id].(*types.TypeName); ok && tn.Type() == types.Type(tp) {
						found = true
					}
				}
				return !found
			})
			if found {
				return true
			}
		}
		for _, p := range x.vars {
			if (p.param || p.result || p.fresh) && mentionsType(p.obj.Type(), tp) {
				return true
			}
		}
		if x.expr != nil && mentionsType(x.view.Info.TypeOf(x.expr), tp) {
			return true
		}
		if len(x.returns()) > 0 && mentionsType(x.sig.Results(), tp) {
			return true
		}
	}
	return false
}

// typeParams returns the type parameters the function needs, and what instantiates it in a call
// that does not imply them.
func (x *extraction) typeParams(params []types.Type) (decl, inst string) {
	list := x.decl.Type.TypeParams
	fn, _ := x.view.Info.Defs[x.decl.Name].(*types.Func)
	if list == nil || fn == nil || !x.mentionsParams(fn.Signature().TypeParams()) {
		return "", ""
	}
	decl = x.src[x.off(list.Opening) : x.off(list.Closing)+1]
	var names []string
	implied := true
	for tp := range fn.Signature().TypeParams().TypeParams() {
		names = append(names, tp.Obj().Name())
		found := false
		for _, t := range params {
			found = found || mentionsType(t, tp)
		}
		implied = implied && found
	}
	if !implied {
		inst = "[" + strings.Join(names, ", ") + "]"
	}
	return decl, inst
}

// mentionsType reports whether t is made of want.
func mentionsType(t, want types.Type) bool {
	return anyType(t, func(t types.Type) bool { return t == want })
}

// anyType reports whether is holds for t or one of the types it is made of.
func anyType(t types.Type, is func(types.Type) bool) bool {
	seen := map[types.Type]bool{}
	var in func(types.Type) bool
	list := func(l *types.TypeList) bool {
		for a := range l.Types() {
			if in(a) {
				return true
			}
		}
		return false
	}
	in = func(t types.Type) bool {
		if t == nil || seen[t] {
			return false
		}
		if is(t) {
			return true
		}
		seen[t] = true
		switch t := t.(type) {
		case *types.Alias:
			return list(t.TypeArgs()) || in(t.Rhs())
		case *types.Named:
			return list(t.TypeArgs())
		case *types.Pointer:
			return in(t.Elem())
		case *types.Slice:
			return in(t.Elem())
		case *types.Array:
			return in(t.Elem())
		case *types.Chan:
			return in(t.Elem())
		case *types.Map:
			return in(t.Key()) || in(t.Elem())
		case *types.Tuple:
			for v := range t.Variables() {
				if in(v.Type()) {
					return true
				}
			}
		case *types.Signature:
			return in(t.Params()) || in(t.Results())
		case *types.Struct:
			for f := range t.Fields() {
				if in(f.Type()) {
					return true
				}
			}
		case *types.Interface:
			for m := range t.ExplicitMethods() {
				if in(m.Type()) {
					return true
				}
			}
		}
		return false
	}
	return in(t)
}

// throughPointer rewrites the uses of a variable that the function gets a pointer to.
func (x *extraction) throughPointer(p *passed) error {
	for _, id := range p.ids {
		switch q := x.parent[id].(type) {
		case *ast.UnaryExpr:
			if q.Op == token.AND {
				x.edit(q.Pos(), q.End(), p.name())
				continue
			}
		case *ast.SelectorExpr:
			if !types.IsInterface(p.obj.Type()) {
				if _, isPtr := p.obj.Type().Underlying().(*types.Pointer); !isPtr {
					continue // it is the same through a pointer
				}
			}
			x.edit(id.Pos(), id.End(), "(*"+p.name()+")")
			continue
		case *ast.IndexExpr:
			if q.X == id {
				x.edit(id.Pos(), id.End(), "(*"+p.name()+")")
				continue
			}
		case *ast.SliceExpr:
			if q.X == id {
				x.edit(id.Pos(), id.End(), "(*"+p.name()+")")
				continue
			}
		case *ast.CallExpr:
			if q.Fun == id {
				x.edit(id.Pos(), id.End(), "(*"+p.name()+")")
				continue
			}
		case *ast.TypeAssertExpr, *ast.StarExpr:
			x.edit(id.Pos(), id.End(), "(*"+p.name()+")")
			continue
		case *ast.AssignStmt:
			if q.Tok == token.DEFINE {
				for _, l := range q.Lhs {
					if l == ast.Expr(id) {
						return fmt.Errorf("%s is set together with a new variable", p.name())
					}
				}
			}
		}
		x.edit(id.Pos(), id.End(), "*"+p.name())
	}
	return nil
}

// freshVars declares the variables that the function sets before it uses them. It returns what
// goes at the top of its body.
func (x *extraction) freshVars() string {
	head := ""
	for _, st := range x.stmts {
		as, ok := st.(*ast.AssignStmt)
		if !ok || as.Tok != token.ASSIGN {
			continue
		}
		var first []*passed
		for _, p := range x.vars {
			if p.fresh && x.setBy(p, as) {
				first = append(first, p)
			}
		}
		if len(first) == 0 {
			continue
		}
		blank := 0
		for _, l := range as.Lhs {
			if id, ok := l.(*ast.Ident); ok && id.Name == "_" {
				blank++
			}
		}
		if len(first)+blank == len(as.Lhs) && x.impliesTypes(as) {
			x.edit(as.TokPos, as.TokPos+1, ":=")
			continue
		}
		for _, p := range first {
			head += "var " + p.name() + " " + x.typ(p.obj.Type()) + "\n"
		}
	}
	return head
}

// impliesTypes reports whether the variables that as sets would have the types they have if it
// declared them.
func (x *extraction) impliesTypes(as *ast.AssignStmt) bool {
	info := x.view.Info
	for i, l := range as.Lhs {
		id, ok := l.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		t := info.TypeOf(id)
		if len(as.Rhs) != len(as.Lhs) {
			tuple, ok := info.TypeOf(as.Rhs[0]).(*types.Tuple)
			if !ok || i >= tuple.Len() || t == nil || !types.Identical(t, tuple.At(i).Type()) {
				return false
			}
			continue
		}
		rhs := ast.Unparen(as.Rhs[i])
		tv := info.Types[rhs]
		if t == nil || tv.IsNil() || tv.Type == nil || !types.Identical(t, tv.Type) {
			return false
		}
		basic, isBasic := t.(*types.Basic)
		switch {
		case tv.Value == nil && !isBasic:
			// Of an untyped value we are only told what it is converted to.
			if _, isBasic := t.Underlying().(*types.Basic); isBasic {
				return false
			}
		case tv.Value != nil:
			lit, ok := rhs.(*ast.BasicLit)
			kinds := map[types.BasicKind]token.Token{types.Int: token.INT, types.Float64: token.FLOAT, types.String: token.STRING}
			if !ok || !isBasic || kinds[basic.Kind()] != lit.Kind {
				return false
			}
		}
	}
	return true
}

// setBy reports whether as is the first statement that has to do with p.
func (x *extraction) setBy(p *passed, as *ast.AssignStmt) bool {
	return len(p.ids) > 0 && p.ids[0].Pos() >= as.Pos() && p.ids[0].Pos() < as.End()
}

// scope returns the block that the selection stands in.
func (x *extraction) scope() *types.Scope {
	pos := x.view.syntaxPos(x.f, x.start)
	if len(x.stmts) > 0 {
		_, pos, _ = x.stmtList(x.path[0])
	}
	return x.view.Pkg.Scope().Innermost(pos)
}

// assign returns the statement that assigns the results of a call to variables: those in vars,
// and new ones called extra.
func (x *extraction) assign(vars []*passed, extra []string, call string) string {
	if len(vars)+len(extra) == 0 {
		return call
	}
	var lhs []string
	fresh, sameScope := len(extra) > 0, true
	scope := x.scope()
	for _, p := range vars {
		lhs = append(lhs, p.name())
		if p.inside {
			fresh = true
		} else if p.obj.Parent() != scope {
			sameScope = false
		}
	}
	lhs = append(lhs, extra...)
	list := strings.Join(lhs, ", ")
	switch {
	case !fresh:
		return list + " = " + call
	case sameScope:
		return list + " := " + call
	}
	indent := indentOf(x.src, x.start)
	out := ""
	for _, p := range vars {
		if p.inside {
			out += "var " + p.name() + " " + x.typ(p.obj.Type()) + "\n" + indent
		}
	}
	for i, name := range extra {
		out += "var " + name + " " + x.extraTypes()[i] + "\n" + indent
	}
	return out + list + " = " + call
}

// extraTypes are the types of what an early return passes on: the results, and whether there are
// any.
func (x *extraction) extraTypes() []string {
	var out []string
	for v := range x.sig.Results().Variables() {
		out = append(out, x.typ(v.Type()))
	}
	return append(out, "bool")
}

// nameReturns adds values before and after those of return statements, and writes out the ones of
// named results.
func (x *extraction) nameReturns(returns []*ast.ReturnStmt, before, after string) {
	var named []string
	for _, v := range x.namedResults() {
		named = append(named, v.Name())
	}
	for _, ret := range returns {
		values := len(ret.Results) > 0
		text := before
		if !values {
			for _, n := range named {
				if text != "" {
					text += ", "
				}
				text += n
			}
		}
		end := after
		if end != "" && (values || text != "") {
			end = ", " + end
		}
		at := ret.Return + token.Pos(len("return"))
		if !values {
			if text+end != "" {
				x.edit(at, at, " "+text+end)
			}
			continue
		}
		if text != "" {
			x.edit(at, at, " "+text+",")
		}
		if end != "" {
			x.edit(ret.End(), ret.End(), end)
		}
	}
}

// earlyReturn is for code that returns in some cases and in others not. The function tells its
// caller which it is: by an error, if that is when the code returns, or else by a boolean.
func (x *extraction) earlyReturn(results []*passed, returns []*ast.ReturnStmt, do string) (call string, resultTypes []string, tail string, err error) {
	sig := x.sig.Results()
	indent := indentOf(x.src, x.start)
	for _, ret := range returns {
		if sig.Len() > 1 && len(ret.Results) == 1 {
			return "", nil, "", errors.New("it returns the results of another call")
		}
	}
	if c, t, tl, ok := x.errorReturn(results, returns, do); ok {
		return c, t, tl, nil
	}
	var zeros, finals []string
	for _, p := range results {
		resultTypes = append(resultTypes, x.typ(p.obj.Type()))
		zeros = append(zeros, x.zero(p.obj.Type()))
		finals = append(finals, p.name())
	}
	var extra []string
	i := 0
	for v := range sig.Variables() {
		resultTypes = append(resultTypes, x.typ(v.Type()))
		finals = append(finals, x.zero(v.Type()))
		i++
		name := "result"
		if sig.Len() > 1 {
			name = fmt.Sprintf("result%d", i)
		}
		extra = append(extra, x.unique(name))
	}
	resultTypes = append(resultTypes, "bool")
	finals = append(finals, "false")
	x.nameReturns(returns, strings.Join(zeros, ", "), "true")
	ret := strings.TrimSpace("return " + strings.Join(extra, ", "))
	body := " {\n" + indent + "\t" + ret + "\n" + indent + "}"
	done := x.unique("done")
	switch {
	case len(results) == 0 && len(extra) == 0:
		call = "if " + do + body
	case len(results) == 0:
		call = "if " + strings.Join(append(extra, done), ", ") + " := " + do + "; " + done + body
	default:
		call = x.assign(results, append(extra, done), do) + "\n" + indent + "if " + done + body
	}
	return call, resultTypes, "return " + strings.Join(finals, ", "), nil
}

// errorReturn is earlyReturn for code that returns only with an error.
func (x *extraction) errorReturn(results []*passed, returns []*ast.ReturnStmt, do string) (call string, resultTypes []string, tail string, ok bool) {
	sig := x.sig.Results()
	n := sig.Len()
	if n == 0 || !types.Identical(sig.At(n-1).Type(), types.Universe.Lookup("error").Type()) {
		return "", nil, "", false
	}
	others := ""
	for i, ret := range returns {
		if len(ret.Results) != n || !x.isError(ret) {
			return "", nil, "", false
		}
		var same []string
		for _, e := range ret.Results[:n-1] {
			if !x.constant(e) {
				return "", nil, "", false
			}
			same = append(same, x.src[x.off(e.Pos()):x.off(e.End())])
		}
		if text := strings.Join(same, ", "); i == 0 {
			others = text
		} else if text != others {
			return "", nil, "", false
		}
	}
	// The variable for the error may be one that the code sets anyway.
	errName := "err"
	var rest []*passed
	for _, p := range results {
		if p.name() != errName {
			rest = append(rest, p)
		}
	}
	if len(rest) != len(results) && !x.endsWithoutError(errName) {
		return "", nil, "", false
	}
	extraErr := len(rest) == len(results)
	scope := x.scope()
	declared := false // there is an err in the same block: it can be set, but not declared
	if scope != nil {
		if obj := scope.Lookup(errName); obj != nil && obj.Pos() < x.view.syntaxPos(x.f, x.start) {
			declared = true
			if !types.Identical(obj.Type(), types.Universe.Lookup("error").Type()) {
				return "", nil, "", false
			}
			if extraErr && x.usedLater(obj) {
				return "", nil, "", false // it keeps the value it has
			}
		}
	}
	var zeros, finals, lhs []string
	fresh, sameScope := !declared, true
	for _, p := range rest {
		resultTypes = append(resultTypes, x.typ(p.obj.Type()))
		zeros = append(zeros, x.zero(p.obj.Type()))
		finals = append(finals, p.name())
		lhs = append(lhs, p.name())
		if p.inside {
			fresh = true
		} else if p.obj.Parent() != scope {
			sameScope = false
		}
	}
	for _, p := range results {
		if p.name() == errName && !p.inside && p.obj.Parent() != scope {
			sameScope = false // an err that is used later, from an outer block
		}
	}
	resultTypes = append(resultTypes, "error")
	finals = append(finals, "nil")
	lhs = append(lhs, errName)
	for _, ret := range returns {
		from := ret.Results[0].Pos()
		text := ""
		if len(zeros) > 0 {
			text = strings.Join(zeros, ", ") + ", "
		}
		if to := ret.Results[n-1].Pos(); text != "" || to != from {
			x.edit(from, to, text)
		}
	}
	indent := indentOf(x.src, x.start)
	if others != "" {
		others += ", "
	}
	body := " {\n" + indent + "\treturn " + others + errName + "\n" + indent + "}"
	test := "if err != nil" + body
	switch {
	case len(rest) == 0 && extraErr:
		call = "if err := " + do + "; err != nil" + body
	case sameScope && fresh:
		call = strings.Join(lhs, ", ") + " := " + do + "\n" + indent + test
	case sameScope:
		call = strings.Join(lhs, ", ") + " = " + do + "\n" + indent + test
	default:
		for _, p := range rest {
			if p.inside {
				call += "var " + p.name() + " " + x.typ(p.obj.Type()) + "\n" + indent
			}
		}
		if extraErr && !declared {
			call += "var err error\n" + indent
		}
		call += strings.Join(lhs, ", ") + " = " + do + "\n" + indent + test
	}
	return call, resultTypes, "return " + strings.Join(finals, ", "), true
}

// usedLater reports whether obj is used after the selection.
func (x *extraction) usedLater(obj types.Object) bool {
	for id, o := range x.view.Info.Uses {
		if o == obj && x.off(id.Pos()) >= x.end {
			return true
		}
	}
	return false
}

// constant reports whether e means the same in any function of the file.
func (x *extraction) constant(e ast.Expr) bool {
	switch e := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return true
	case *ast.CompositeLit:
		return len(e.Elts) == 0
	case *ast.Ident:
		obj := x.view.Info.Uses[e]
		_, isConst := obj.(*types.Const)
		_, isNil := obj.(*types.Nil)
		return isNil || isConst && (obj.Parent() == types.Universe || obj.Parent() == x.view.Pkg.Scope())
	case *ast.UnaryExpr:
		return e.Op == token.SUB && x.constant(e.X)
	}
	return false
}

// isError reports whether a return statement is sure to return an error.
func (x *extraction) isError(ret *ast.ReturnStmt) bool {
	switch e := ast.Unparen(ret.Results[len(ret.Results)-1]).(type) {
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			if fn, ok := x.view.Info.Uses[sel.Sel].(*types.Func); ok {
				return fn.FullName() == "fmt.Errorf" || fn.FullName() == "errors.New"
			}
		}
	case *ast.UnaryExpr:
		return e.Op == token.AND
	case *ast.CompositeLit:
		return true
	case *ast.Ident:
		obj := x.view.Info.Uses[e]
		block, _ := x.parent[ret].(*ast.BlockStmt)
		ifs, _ := x.parent[block].(*ast.IfStmt)
		if ifs == nil || ifs.Body != block || !x.contains(ifs.Pos()) {
			return false
		}
		// Nothing may have set it to something else meanwhile.
		for _, st := range block.List {
			again := false
			ast.Inspect(st, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && x.view.Info.Uses[id] == obj && x.written(id, x.parent) {
					again = true
				}
				return !again
			})
			if again {
				return false
			}
		}
		return x.testsNotNil(ifs.Cond, obj)
	}
	return false
}

// testsNotNil reports whether cond is true only if obj is not nil.
func (x *extraction) testsNotNil(cond ast.Expr, obj types.Object) bool {
	b, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok || obj == nil {
		return false
	}
	switch b.Op {
	case token.LAND:
		return x.testsNotNil(b.X, obj) || x.testsNotNil(b.Y, obj)
	case token.NEQ:
		id, ok := ast.Unparen(b.X).(*ast.Ident)
		nilID, isNil := ast.Unparen(b.Y).(*ast.Ident)
		if !ok || !isNil || x.view.Info.Uses[id] != obj {
			return false
		}
		_, isNil = x.view.Info.Uses[nilID].(*types.Nil)
		return isNil
	}
	return false
}

// endsWithoutError reports whether the variable called name is nil when the selected statements
// have run: the last to have to do with it is a test after which they return.
func (x *extraction) endsWithoutError(name string) bool {
	for i := len(x.stmts) - 1; i >= 0; i-- {
		mentioned := false
		ast.Inspect(x.stmts[i], func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == name {
				mentioned = true
			}
			return !mentioned
		})
		if !mentioned {
			continue
		}
		ifs, ok := x.stmts[i].(*ast.IfStmt)
		if !ok || ifs.Else != nil || ifs.Init != nil || !terminates(ifs.Body.List) {
			return false
		}
		b, ok := ast.Unparen(ifs.Cond).(*ast.BinaryExpr)
		if !ok || b.Op != token.NEQ {
			return false
		}
		id, ok := ast.Unparen(b.X).(*ast.Ident)
		return ok && id.Name == name && x.testsNotNil(b, x.view.Info.Uses[id])
	}
	return false
}

// terminates reports whether control never reaches the end of a list of statements.
func terminates(list []ast.Stmt) bool {
	for len(list) > 0 {
		if _, empty := list[len(list)-1].(*ast.EmptyStmt); !empty {
			break
		}
		list = list[:len(list)-1]
	}
	if len(list) == 0 {
		return false
	}
	switch st := list[len(list)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return st.Tok == token.GOTO
	case *ast.ExprStmt:
		if call, ok := ast.Unparen(st.X).(*ast.CallExpr); ok {
			id, ok := call.Fun.(*ast.Ident)
			return ok && id.Name == "panic"
		}
	case *ast.BlockStmt:
		return terminates(st.List)
	case *ast.LabeledStmt:
		return terminates([]ast.Stmt{st.Stmt}) && !breaks(st.Stmt, st.Label.Name)
	case *ast.IfStmt:
		return st.Else != nil && terminates(st.Body.List) && terminates([]ast.Stmt{st.Else})
	case *ast.ForStmt:
		return st.Cond == nil && !breaks(st.Body, "")
	case *ast.SwitchStmt:
		return clausesTerminate(st.Body)
	case *ast.TypeSwitchStmt:
		return clausesTerminate(st.Body)
	case *ast.SelectStmt:
		for _, c := range st.Body.List {
			if body := c.(*ast.CommClause).Body; !terminates(body) || breaks(&ast.BlockStmt{List: body}, "") {
				return false
			}
		}
		return true
	}
	return false
}

func clausesTerminate(body *ast.BlockStmt) bool {
	hasDefault := false
	for _, c := range body.List {
		cc := c.(*ast.CaseClause)
		hasDefault = hasDefault || cc.List == nil
		through := false
		if len(cc.Body) > 0 {
			b, ok := cc.Body[len(cc.Body)-1].(*ast.BranchStmt)
			through = ok && b.Tok == token.FALLTHROUGH
		}
		if !through && !terminates(cc.Body) || breaks(&ast.BlockStmt{List: cc.Body}, "") {
			return false
		}
	}
	return hasDefault
}

// breaks reports whether there is a break out of n: one with the label, or if that is empty one
// without.
func breaks(n ast.Node, label string) bool {
	found := false
	ast.Inspect(n, func(m ast.Node) bool {
		switch m := m.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			return label != "" || m == n
		case *ast.BranchStmt:
			if m.Tok == token.BREAK && (label == "" && m.Label == nil || m.Label != nil && m.Label.Name == label) {
				found = true
			}
		}
		return !found
	})
	return found
}
