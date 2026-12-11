package gosem

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"
)

// newParam is one parameter of the signature asked for.
type newParam struct {
	name, typ string // typ has no "..."
	variadic  bool
	def       string // what calls pass for it, if it is new
	from      int    // index among the old parameters, or -1 if it is new
}

func (p newParam) typeText() string {
	if p.variadic {
		return "..." + p.typ
	}
	return p.typ
}

// oldParam is one parameter of a declaration as it is.
type oldParam struct {
	id       *ast.Ident // nil if it has no name
	typ      ast.Expr   // without "..."
	text     string     // typ as it is written
	variadic bool
}

func (p oldParam) name() string {
	if p.id == nil {
		return ""
	}
	return p.id.Name
}

// splitParams splits a parameter list at its commas, and each parameter from its default value.
func splitParams(spec string) (params, defaults []string, err error) {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(spec))
	var sc scanner.Scanner
	sc.Init(file, []byte(spec), nil, 0)
	depth, start, eq := 0, 0, -1
	cut := func(end int) {
		text, def := spec[start:end], ""
		if eq >= 0 {
			text, def = spec[start:eq], spec[eq+1:end]
		}
		params = append(params, strings.TrimSpace(text))
		defaults = append(defaults, strings.TrimSpace(def))
		start, eq = end+1, -1
	}
	for {
		pos, tok, _ := sc.Scan()
		if tok == token.EOF {
			break
		}
		off := file.Offset(pos)
		switch tok {
		case token.LPAREN, token.LBRACK, token.LBRACE:
			depth++
		case token.RPAREN, token.RBRACK, token.RBRACE:
			depth--
			if depth < 0 {
				return nil, nil, errors.New("only the parameters can be changed: write them as in a declaration, for example ctx context.Context, n int = 1")
			}
		case token.COMMA:
			if depth == 0 {
				cut(off)
			}
		case token.ASSIGN:
			if depth == 0 && eq < 0 {
				eq = off
			}
		}
	}
	if strings.TrimSpace(spec[start:]) != "" {
		cut(len(spec))
	}
	return params, defaults, nil
}

// parseParams reads the parameters of a function as the user wrote them, with default values.
func parseParams(spec string) ([]newParam, string, error) {
	spec = strings.TrimSpace(spec)
	if strings.HasPrefix(spec, "(") && strings.HasSuffix(spec, ")") {
		if _, err := parser.ParseFile(token.NewFileSet(), "", "package p\nfunc _"+stripDefaults(spec[1:len(spec)-1], true), 0); err == nil {
			spec = spec[1 : len(spec)-1]
		}
	}
	segs, defs, err := splitParams(spec)
	if err != nil {
		return nil, "", err
	}
	list := strings.Join(segs, ", ")
	src := "package p\nfunc _(" + list + ")"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, "", fmt.Errorf("these are not parameters: %s", list)
	}
	var out []newParam
	for _, field := range f.Decls[0].(*ast.FuncDecl).Type.Params.List {
		p := newParam{from: -1}
		t := field.Type
		if el, ok := t.(*ast.Ellipsis); ok {
			p.variadic, t = true, el.Elt
		}
		p.typ = src[fset.Position(t.Pos()).Offset:fset.Position(t.End()).Offset]
		if len(field.Names) == 0 {
			out = append(out, p)
		}
		for _, id := range field.Names {
			p.name = id.Name
			out = append(out, p)
		}
	}
	if len(out) != len(defs) {
		return nil, "", fmt.Errorf("these are not parameters: %s", list)
	}
	for i := range out {
		out[i].def = defs[i]
		if defs[i] != "" {
			if _, err := parser.ParseExpr(defs[i]); err != nil {
				return nil, "", fmt.Errorf("%s is not an expression", defs[i])
			}
		}
		if out[i].variadic && i != len(out)-1 {
			return nil, "", errors.New("only the last parameter can be variadic")
		}
	}
	return out, list, nil
}

// stripDefaults returns a parameter list without its default values.
func stripDefaults(spec string, parens bool) string {
	segs, _, err := splitParams(spec)
	if err != nil {
		return "!"
	}
	if parens {
		return "(" + strings.Join(segs, ", ") + ")"
	}
	return strings.Join(segs, ", ")
}

func flattenParams(src string, off func(token.Pos) int, ft *ast.FuncType) []oldParam {
	var out []oldParam
	if ft.Params == nil {
		return nil
	}
	for _, field := range ft.Params.List {
		p := oldParam{typ: field.Type}
		if el, ok := field.Type.(*ast.Ellipsis); ok {
			p.variadic, p.typ = true, el.Elt
		}
		p.text = src[off(p.typ.Pos()):off(p.typ.End())]
		if len(field.Names) == 0 {
			out = append(out, p)
		}
		for _, id := range field.Names {
			p.id = id
			out = append(out, p)
		}
	}
	return out
}

// matchParams finds out which of the old parameters each new one is: the one of the same name,
// else the one at the same place, which is then renamed.
func matchParams(old []oldParam, params []newParam) {
	taken := make([]bool, len(old))
	for i := range params {
		for j, o := range old {
			if !taken[j] && o.name() != "" && o.name() != "_" && o.name() == params[i].name {
				params[i].from, taken[j] = j, true
				break
			}
		}
	}
	for i := range params {
		if params[i].from >= 0 || i >= len(old) || taken[i] || params[i].def != "" {
			continue
		}
		if len(params) == len(old) || old[i].text == params[i].typ {
			params[i].from, taken[i] = i, true
		}
	}
}

// Parameters returns the parameters of the function at the cursor as they are written.
func (s *Snapshot) Parameters(file string, line, col int) (name, params string, err error) {
	r, err := s.refactorAt(file, line, col)
	if err != nil {
		return "", "", err
	}
	fn, err := r.funcAtCursor()
	if err != nil {
		return "", "", err
	}
	key, _ := s.e.keyOf(fn.Pos())
	for _, v := range s.packageViews(filepath.Dir(key.file), true) {
		if ft, _ := v.declOf(key); ft != nil {
			src := s.Source(key.file)
			a, b := s.e.fset.Position(ft.Params.Opening).Offset+1, s.e.fset.Position(ft.Params.Closing).Offset
			return fn.Name(), strings.Join(strings.Fields(strings.TrimSuffix(strings.TrimSpace(src[a:b]), ",")), " "), nil
		}
	}
	return "", "", fmt.Errorf("cannot find the declaration of %s", fn.Name())
}

// funcAtCursor returns the function that the cursor is on the name of, or else is in.
func (r *refactoring) funcAtCursor() (*types.Func, error) {
	if fn, ok := r.h.obj.(*types.Func); ok {
		return fn.Origin(), nil
	}
	for _, n := range r.h.path {
		if fd, ok := n.(*ast.FuncDecl); ok {
			if fn, ok := r.view.Info.Defs[fd.Name].(*types.Func); ok {
				return fn, nil
			}
		}
	}
	return nil, errors.New("put the cursor on a function")
}

// sigChange is a change of signature as it is being worked out.
type sigChange struct {
	s      *Snapshot
	ent    *entity
	fn     *types.Func
	home   *View // the package of the function
	homeF  *ast.File
	params []newParam
	old    []oldParam
	edits  map[string][]Edit
	need   map[string]map[string]string // file -> path of an import it needs -> its name, if it has one
}

// ChangeSignature gives the function at the cursor the parameters in spec, which is written as in
// a declaration, and changes the calls accordingly. Parameters are recognized by their names, so
// that they can be reordered; one that is new may be given the value that calls pass for it, as in
// "n int = 1". The methods that must have the same signature are changed, too.
func (s *Snapshot) ChangeSignature(file string, line, col int, spec string) (*Change, error) {
	params, list, err := parseParams(spec)
	if err != nil {
		return nil, err
	}
	r, err := s.refactorAt(file, line, col)
	if err != nil {
		return nil, err
	}
	fn, err := r.funcAtCursor()
	if err != nil {
		return nil, err
	}
	ent, ok := s.entityOf(r.view, fn)
	if !ok || !s.inProject(ent) {
		return nil, fmt.Errorf("%s is declared outside this project", fn.Name())
	}
	key, _ := s.e.keyOf(fn.Pos())
	sc := &sigChange{s: s, ent: ent, fn: fn, params: params, edits: map[string][]Edit{}, need: map[string]map[string]string{}}

	views := s.entityViews(ent)
	type decl struct {
		key  objKey
		view *View
		ft   *ast.FuncType
		f    *ast.File
	}
	var decls []decl
	for k := range ent.keys {
		found := false
		for _, v := range views {
			if ft, f := v.declOf(k); ft != nil {
				decls = append(decls, decl{k, v, ft, f})
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("cannot find a declaration of %s in %s", fn.Name(), filepath.Base(k.file))
		}
	}
	for _, d := range decls {
		if d.key == key {
			sc.home, sc.homeF = d.view, d.f
			src := s.Source(key.file)
			sc.old = flattenParams(src, sc.off, d.ft)
		}
	}
	if sc.home == nil {
		return nil, fmt.Errorf("cannot find the declaration of %s", fn.Name())
	}
	matchParams(sc.old, params)
	if err := sc.checkNew(); err != nil {
		return nil, err
	}
	for _, d := range decls {
		if err := sc.declaration(d.key, d.view, d.ft, d.f, list); err != nil {
			return nil, err
		}
	}
	calls := 0
	for _, v := range views {
		n, err := sc.calls(v)
		if err != nil {
			return nil, err
		}
		calls += n
	}

	c := &Change{Title: fmt.Sprintf("Changed the signature of %s and %d call(s)", fn.Name(), calls), Count: calls, Notes: s.unbuiltMentions(ent)}
	if n := len(decls); n > 1 {
		c.Title += fmt.Sprintf(", and of %d method(s) that go with it", n-1)
	}
	for fp, edits := range sc.edits {
		c.Edits = append(c.Edits, edits...)
		c.Edits = append(c.Edits, sc.imports(fp)...)
	}
	if len(c.Edits) == 0 {
		return nil, fmt.Errorf("%s has these parameters already", fn.Name())
	}
	_, err = s.checkAlso(c, s.dependentDirs(ent), nil)
	return c, err
}

func (sc *sigChange) off(p token.Pos) int { return sc.s.e.fset.Position(p).Offset }

func (sc *sigChange) add(file string, start, end int, text string) {
	sc.edits[file] = append(sc.edits[file], Edit{File: file, Start: start, End: end, New: text})
}

// where is a place for an error message.
func (sc *sigChange) where(p token.Pos) string {
	at := sc.s.e.fset.Position(p)
	return fmt.Sprintf("%s:%d", filepath.Base(at.Filename), at.Line)
}

// checkNew makes sure that the types and values that were typed in mean something.
func (sc *sigChange) checkNew() error {
	for _, p := range sc.params {
		if p.from >= 0 && sc.old[p.from].text == p.typ {
			continue
		}
		if _, err := sc.typeOf(p.typ); err != nil {
			return err
		}
	}
	return nil
}

// findPackage returns the import path that name stands for in the file of the function: that of
// an import, or else of a package that could be imported.
func (sc *sigChange) findPackage(name, member string) (*types.Package, string) {
	for _, is := range sc.homeF.Imports {
		if pn := sc.home.pkgNameOf(is); pn != nil && pn.Name() == name {
			return pn.Imported(), pn.Imported().Path()
		}
	}
	e := sc.s.e
	var refs []pkgRef
	for _, ref := range e.importable(sc.home.dir) {
		if ref.name == name {
			refs = append(refs, ref)
		}
	}
	sort.SliceStable(refs, func(i, j int) bool { return len(refs[i].path) < len(refs[j].path) })
	for _, ref := range refs {
		e.lockBuild(true)
		d, err := sc.s.newBuild(true).ensureDecl(ref.dir, vPlain, e.ctxFor(sc.home.dir))
		e.unlockBuild()
		if err == nil && d != nil && d.types != nil && (member == "" || d.types.Scope().Lookup(member) != nil) {
			return d.types, ref.path
		}
	}
	return nil, ""
}

// typeOf works out a type that was typed in, as it is meant in the file of the function. For a
// type made up of others only the kind matters, so that of an incomplete one is enough.
func (sc *sigChange) typeOf(text string) (types.Type, error) {
	expr, err := parser.ParseExpr(text)
	if err != nil {
		return nil, fmt.Errorf("%s is not a type", text)
	}
	any := types.Universe.Lookup("any").Type()
	switch x := ast.Unparen(expr).(type) {
	case *ast.StarExpr:
		return types.NewPointer(any), nil
	case *ast.ArrayType:
		if x.Len == nil {
			return types.NewSlice(any), nil
		}
	case *ast.MapType:
		return types.NewMap(types.Typ[types.String], any), nil
	case *ast.ChanType:
		return types.NewChan(types.SendRecv, any), nil
	case *ast.FuncType:
		return types.NewSignatureType(nil, nil, nil, nil, nil, false), nil
	case *ast.InterfaceType:
		return any, nil
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			p, _ := sc.findPackage(id.Name, x.Sel.Name)
			if p == nil {
				return nil, fmt.Errorf("cannot find %s", text)
			}
			if tn, ok := p.Scope().Lookup(x.Sel.Name).(*types.TypeName); ok {
				return tn.Type(), nil
			}
			return nil, fmt.Errorf("%s is not a type", text)
		}
	case *ast.Ident:
		scope := sc.home.Pkg.Scope()
		if inner := scope.Innermost(sc.fn.Pos()); inner != nil {
			scope = inner
		}
		_, obj := scope.LookupParent(x.Name, token.NoPos)
		if tn, ok := obj.(*types.TypeName); ok {
			return tn.Type(), nil
		}
		// A type parameter is declared in the scope of the function itself.
		sig := sc.fn.Signature()
		for _, list := range []*types.TypeParamList{sig.TypeParams(), sig.RecvTypeParams()} {
			for tp := range list.TypeParams() {
				if tp.Obj().Name() == x.Name {
					return tp, nil
				}
			}
		}
		return nil, fmt.Errorf("there is no type %s here", x.Name)
	}
	tv, err := types.Eval(sc.s.e.fset, sc.home.Pkg, sc.fn.Pos(), text)
	if err != nil || !tv.IsType() {
		return nil, fmt.Errorf("%s is not a type", text)
	}
	return tv.Type, nil
}

// in rewrites an expression or type that was typed for the file of the function so that it
// means the same in another file: names of the function's package get a qualifier there, and
// the packages it names are imported.
func (sc *sigChange) in(text string, v *View, file string) (string, error) {
	fset := token.NewFileSet()
	expr, err := parser.ParseExprFrom(fset, "", text, 0)
	if err != nil {
		return text, nil
	}
	f := v.syntax[file]
	skip := map[*ast.Ident]bool{}
	var edits []Edit
	var problem error
	require := func(path, name string) string {
		for _, is := range f.Imports {
			if pn := v.pkgNameOf(is); pn != nil && pn.Imported().Path() == path {
				return pn.Name()
			}
		}
		if sc.need[file] == nil {
			sc.need[file] = map[string]string{}
		}
		sc.need[file][path] = ""
		if guessPkgName(path) != name {
			sc.need[file][path] = name
		}
		return name
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			skip[n.Sel] = true
			id, ok := n.X.(*ast.Ident)
			if !ok {
				return true
			}
			if _, obj := sc.home.Pkg.Scope().LookupParent(id.Name, token.NoPos); obj != nil {
				return true // a variable
			}
			if p, path := sc.findPackage(id.Name, n.Sel.Name); p != nil {
				skip[id] = true
				if path == v.path {
					problem = fmt.Errorf("%s cannot import itself for %s", filepath.Base(file), text)
					return false
				}
				if name := require(path, id.Name); name != id.Name {
					at := fset.Position(id.Pos()).Offset
					edits = append(edits, Edit{Start: at, End: at + len(id.Name), New: name})
				}
			}
		case *ast.KeyValueExpr:
			if id, ok := n.Key.(*ast.Ident); ok {
				skip[id] = true
			}
		case *ast.Field:
			for _, id := range n.Names {
				skip[id] = true
			}
		case *ast.Ident:
			if skip[n] || v.path == sc.home.path || strings.TrimSuffix(v.path, "_test") == sc.home.path && v.variant != vXTest {
				return true
			}
			obj := sc.home.Pkg.Scope().Lookup(n.Name)
			if obj == nil {
				return true
			}
			if !obj.Exported() {
				problem = fmt.Errorf("%s needs %s, which is not exported", filepath.Base(file), n.Name)
				return false
			}
			at := fset.Position(n.Pos()).Offset
			edits = append(edits, Edit{Start: at, End: at, New: require(sc.home.path, sc.home.Pkg.Name()) + "."})
		}
		return true
	})
	if problem != nil {
		return "", problem
	}
	out, _ := ApplyEdits(text, edits)
	return out, nil
}

func (sc *sigChange) imports(file string) []Edit {
	src := sc.s.Source(file)
	next := src
	var paths []string
	for p := range sc.need[file] {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		next, _ = AddImport(next, sc.need[file][p], p)
	}
	return diffEdit(file, src, next)
}

// declaration changes the parameters of one declaration. list is the new parameters of the
// function itself as they were typed; the methods that go with it keep their own names.
func (sc *sigChange) declaration(key objKey, v *View, ft *ast.FuncType, f *ast.File, list string) error {
	src := sc.s.Source(key.file)
	own := flattenParams(src, sc.off, ft)
	if len(own) != len(sc.old) {
		return fmt.Errorf("%s in %s has other parameters", sc.fn.Name(), filepath.Base(key.file))
	}
	main, _ := sc.s.e.keyOf(sc.fn.Pos())
	named := len(own) == 0
	for _, p := range own {
		named = named || p.id != nil
	}
	var parts []string
	for _, p := range sc.params {
		name, typ := p.name, p.typeText()
		if key == main {
			t, err := sc.in(p.typ, v, key.file) // for the imports
			if err != nil {
				return err
			}
			_ = t
		} else {
			if p.from >= 0 && own[p.from].id != nil {
				name = own[p.from].name()
			}
			if p.from >= 0 && sc.old[p.from].text == p.typ && sc.old[p.from].variadic == p.variadic {
				typ = own[p.from].text
				if p.variadic {
					typ = "..." + typ
				}
			} else {
				t, err := sc.in(p.typ, v, key.file)
				if err != nil {
					return err
				}
				typ = t
				if p.variadic {
					typ = "..." + typ
				}
			}
		}
		switch {
		case !named || name == "":
			parts = append(parts, typ)
		default:
			parts = append(parts, name+" "+typ)
		}
	}
	text := strings.Join(parts, ", ")
	if key == main {
		text = list
	}
	start, end := sc.off(ft.Params.Opening)+1, sc.off(ft.Params.Closing)
	if strings.Join(strings.Fields(strings.TrimSuffix(strings.TrimSpace(src[start:end]), ",")), " ") != strings.Join(strings.Fields(text), " ") {
		sc.add(key.file, start, end, text)
	}
	if key != main {
		return nil
	}
	// Parameters that were given another name are also called so in the body.
	for _, p := range sc.params {
		if p.from < 0 || own[p.from].id == nil || p.name == "" || own[p.from].name() == "_" || own[p.from].name() == p.name {
			continue
		}
		obj := v.Info.Defs[own[p.from].id]
		for id, o := range v.Info.Uses {
			if o != nil && o == obj {
				sc.add(key.file, sc.off(id.Pos()), sc.off(id.End()), p.name)
			}
		}
	}
	return nil
}

// calls changes the calls of the function that view sees.
func (sc *sigChange) calls(v *View) (int, error) {
	e := sc.s.e
	type call struct {
		*ast.CallExpr
		file  string
		shift int // 1 if the first argument is the receiver
	}
	var found []call
	for path, f := range v.syntax {
		if !v.bodies[path] {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ce, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fun := ast.Unparen(ce.Fun)
			switch x := fun.(type) {
			case *ast.IndexExpr:
				fun = ast.Unparen(x.X)
			case *ast.IndexListExpr:
				fun = ast.Unparen(x.X)
			}
			c := call{CallExpr: ce, file: path}
			var id *ast.Ident
			switch x := fun.(type) {
			case *ast.Ident:
				id = x
			case *ast.SelectorExpr:
				id = x.Sel
				if sel := v.Info.Selections[x]; sel != nil && sel.Kind() == types.MethodExpr {
					c.shift = 1
				}
			default:
				return true
			}
			obj := v.Info.Uses[id]
			if obj == nil || id.Name != sc.ent.name {
				return true
			}
			if k, ok := e.keyOf(obj.Pos()); ok && sc.ent.keys[k] {
				found = append(found, c)
			}
			return true
		})
	}
	// The inner ones first: the arguments of a call may be such calls themselves.
	sort.SliceStable(found, func(i, j int) bool { return found[i].End()-found[i].Pos() < found[j].End()-found[j].Pos() })
	for _, c := range found {
		if err := sc.call(v, c.file, c.CallExpr, c.shift); err != nil {
			return 0, err
		}
	}
	return len(found), nil
}

// render returns the source between two offsets with the edits made so far.
func (sc *sigChange) render(file, src string, start, end int) string {
	var inside []Edit
	for _, ed := range sc.edits[file] {
		if ed.Start >= start && ed.End <= end {
			ed.Start -= start
			ed.End -= start
			inside = append(inside, ed)
		}
	}
	out, ok := ApplyEdits(src[start:end], inside)
	if !ok {
		return src[start:end]
	}
	return out
}

func (sc *sigChange) call(v *View, file string, ce *ast.CallExpr, shift int) error {
	src := sc.s.Source(file)
	args := ce.Args[min(shift, len(ce.Args)):]
	vi := len(sc.old) // index of the variadic parameter
	if vi > 0 && sc.old[vi-1].variadic {
		vi--
	}
	same := len(sc.params) == len(sc.old)
	for i, p := range sc.params {
		same = same && p.from == i && p.variadic == sc.old[i].variadic
	}
	if same {
		return nil // only names or types change
	}
	if len(args) == 1 && len(sc.old) > 1 {
		if _, ok := v.Info.TypeOf(args[0]).(*types.Tuple); ok {
			return fmt.Errorf("%s passes the results of another call", sc.where(ce.Pos()))
		}
	}
	argsOf := func(i int) []ast.Expr {
		switch {
		case i < vi && i < len(args):
			return args[i : i+1]
		case i == vi && i < len(args):
			return args[i:]
		}
		return nil
	}
	used := make([]bool, len(sc.old))
	var texts []string
	var order []ast.Expr // the arguments that stay, as long as they are the first ones
	spread := false
	for _, p := range sc.params {
		if p.from < 0 {
			if p.variadic && p.def == "" {
				continue
			}
			text, err := sc.value(v, file, ce, p)
			if err != nil {
				return err
			}
			texts = append(texts, text)
			continue
		}
		used[p.from] = true
		list := argsOf(p.from)
		wasVariadic := p.from == vi && vi < len(sc.old)
		for _, a := range list {
			texts = append(texts, sc.render(file, src, sc.off(a.Pos()), sc.off(a.End())))
		}
		switch {
		case wasVariadic && p.variadic:
			spread = ce.Ellipsis.IsValid()
		case wasVariadic && !ce.Ellipsis.IsValid():
			// What was listed is now passed as one value.
			n := len(texts) - len(list)
			switch {
			case strings.HasPrefix(p.typ, "[]") && len(list) == 0:
				texts = append(texts, "nil")
			case strings.HasPrefix(p.typ, "[]"):
				t, err := sc.in(p.typ, v, file)
				if err != nil {
					return err
				}
				texts = append(texts[:n], t+"{"+strings.Join(texts[n:], ", ")+"}")
			case len(list) != 1:
				return fmt.Errorf("%s passes %d values for %s", sc.where(ce.Pos()), len(list), p.name)
			}
			list = nil
		case !wasVariadic && p.variadic && strings.HasPrefix(sc.old[p.from].text, "[]"):
			spread, list = true, nil
		}
		if len(order)+len(list) == len(texts) {
			order = append(order, list...)
		}
	}
	for i, u := range used {
		if u {
			continue
		}
		for _, a := range argsOf(i) {
			if hasEffects(v.Info, a) {
				return fmt.Errorf("the argument that would be dropped at %s does something", sc.where(a.Pos()))
			}
		}
	}

	lp, rp := sc.off(ce.Lparen)+1, sc.off(ce.Rparen)
	if len(order) == len(args) && len(texts) >= len(args) && !spread && !ce.Ellipsis.IsValid() {
		// Arguments are only added: the rest stays as it is laid out.
		if len(texts) == len(args) {
			return nil
		}
		inOrder := true
		for i, a := range args {
			inOrder = inOrder && order[i] == a
		}
		if inOrder {
			added := strings.Join(texts[len(args):], ", ")
			if len(ce.Args) == 0 {
				sc.add(file, lp, lp, added)
				return nil
			}
			at := sc.off(ce.Args[len(ce.Args)-1].End())
			sc.add(file, at, at, ", "+added)
			return nil
		}
	}
	for _, a := range ce.Args[:min(shift, len(ce.Args))] {
		texts = append([]string{sc.render(file, src, sc.off(a.Pos()), sc.off(a.End()))}, texts...)
	}
	if spread && len(texts) > 0 {
		texts[len(texts)-1] += "..."
	}
	text := strings.Join(texts, ", ")
	if len(ce.Args) > 1 && strings.Contains(src[lp:sc.off(ce.Args[0].Pos())], "\n") && len(texts) > 0 {
		indent := indentOf(src, rp)
		text = "\n" + indent + "\t" + strings.Join(texts, ",\n"+indent+"\t") + ",\n" + indent
	}
	// The edits inside are part of the new text now.
	keep := sc.edits[file][:0]
	for _, ed := range sc.edits[file] {
		if ed.Start < lp || ed.End > rp {
			keep = append(keep, ed)
		}
	}
	sc.edits[file] = keep
	sc.add(file, lp, rp, text)
	return nil
}

// value returns what a call passes for a new parameter: the value that was given, a variable of
// the same name and type that the caller has, or the zero value.
func (sc *sigChange) value(v *View, file string, ce *ast.CallExpr, p newParam) (string, error) {
	if p.def != "" {
		return sc.in(p.def, v, file)
	}
	t, err := sc.typeOf(p.typ)
	if err != nil {
		return "", err
	}
	if inner := v.Pkg.Scope().Innermost(ce.Pos()); inner != nil && p.name != "" {
		if scope, obj := inner.LookupParent(p.name, ce.Pos()); obj != nil && scope != v.Pkg.Scope() && scope != types.Universe {
			if local, ok := obj.(*types.Var); ok {
				if have, want := types.TypeString(local.Type(), fullName), types.TypeString(t, fullName); have == want && simpleType(p.typ) || writtenAlike(local.Type(), p.typ) {
					return p.name, nil
				}
			}
		}
	}
	if tn := namedObject(t); tn != nil && tn.Pkg() != nil && tn.Pkg().Path() == "context" && tn.Name() == "Context" {
		return sc.in("context.TODO()", v, file)
	}
	need := map[string]bool{}
	text := zeroValue(t, v.fileQualifier(v.syntax[file], need))
	for path := range need {
		if sc.need[file] == nil {
			sc.need[file] = map[string]string{}
		}
		sc.need[file][path] = ""
	}
	return text, nil
}

// simpleType reports whether typeOf knows the type that is written so completely.
func simpleType(text string) bool {
	expr, err := parser.ParseExpr(text)
	if err != nil {
		return false
	}
	switch expr.(type) {
	case *ast.Ident, *ast.SelectorExpr:
		return true
	}
	return false
}

// writtenAlike reports whether t would be written like text where packages go by their names.
func writtenAlike(t types.Type, text string) bool {
	bare := types.TypeString(t, func(*types.Package) string { return "" })
	named := types.TypeString(t, func(p *types.Package) string { return p.Name() })
	return text == bare || text == named
}

// hasEffects reports whether evaluating e may do more than give a value.
func hasEffects(info *types.Info, e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false // it is not called
		case *ast.CallExpr:
			tv := info.Types[n.Fun]
			if !tv.IsType() && !tv.IsBuiltin() {
				found = true
			}
			if id, ok := ast.Unparen(n.Fun).(*ast.Ident); ok && tv.IsBuiltin() {
				switch id.Name {
				case "len", "cap", "min", "max", "new", "make", "complex", "real", "imag":
				default:
					found = true
				}
			}
		case *ast.UnaryExpr:
			if n.Op == token.ARROW {
				found = true
			}
		}
		return !found
	})
	return found
}
