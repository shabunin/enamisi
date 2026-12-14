package gosem

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/ast/astutil"
	"golang.org/x/tools/go/types/typeutil"
)

// Signature describes the call the cursor is in.
type Signature struct {
	Label  string   // func name(a int, b string) error
	Params []string // a int, b string
	Spans  [][2]int // where each parameter is in Label
	Active int      // the parameter being written, -1 if there is none
	Doc    string
}

// SignatureHelp describes the innermost call around the cursor and which argument is being
// written. It waits for the packages it needs, and is for the background.
func (s *Snapshot) SignatureHelp(file string, line, col int) (*Signature, error) {
	file = filepath.Clean(file)
	src := s.Source(file)
	off := offsetOf(src, line, col)
	// It waits for a check of the package that is going on. Asked not to wait it had no answer
	// whenever the file was being checked, which for a large file is whenever typing pauses:
	// the moment a signature is looked at.
	view, err := s.view(viewReq{kind: viewCursor, file: file, offset: off}, true)
	if err != nil {
		return nil, err
	}
	pf := view.file(file)
	f := view.syntax[file]
	if pf == nil || pf.tok == nil || f == nil {
		return nil, nil
	}
	pos := token.Pos(pf.tok.Base() + clamp(off, 0, pf.tok.Size()))
	path, _ := astutil.PathEnclosingInterval(f, pos, pos)
	var call *ast.CallExpr
	for _, n := range path {
		if c, ok := n.(*ast.CallExpr); ok && c.Lparen < pos && (!c.Rparen.IsValid() || pos <= c.Rparen) {
			call = c
			break
		}
		if _, ok := n.(*ast.FuncLit); ok {
			break // inside a function literal that is an argument: not writing the call any more
		}
	}
	if call == nil {
		return nil, nil
	}
	active := 0
	for i, arg := range call.Args {
		if pos > arg.End() {
			active = i + 1
		}
	}
	tv, ok := view.Info.Types[call.Fun]
	if !ok || tv.IsType() {
		return nil, nil
	}
	name := ""
	doc := ""
	callee := typeutil.Callee(view.Info, call)
	if callee != nil {
		name = callee.Name()
	}
	if b, ok := callee.(*types.Builtin); ok {
		o := &Object{Name: b.Name()}
		s.describeBuiltin(o)
		if o.Signature == "" {
			return nil, nil
		}
		return builtinSignature(o, active), nil
	}
	sig, ok := tv.Type.Underlying().(*types.Signature)
	if !ok {
		return nil, nil
	}
	if callee != nil && callee.Pos().IsValid() {
		if p := s.e.fset.Position(callee.Pos()); p.Filename != "" {
			doc = firstSentence(s.docAt(p.Filename, p.Offset))
		}
	}
	q := view.qualifier()
	out := &Signature{Active: -1, Doc: doc}
	var b strings.Builder
	b.WriteString("func " + name + "(")
	params := sig.Params()
	for i := range params.Len() {
		if i > 0 {
			b.WriteString(", ")
		}
		p := params.At(i)
		ts := types.TypeString(p.Type(), q)
		if sig.Variadic() && i == params.Len()-1 {
			ts = "..." + strings.TrimPrefix(ts, "[]")
		}
		text := ts
		if p.Name() != "" {
			text = p.Name() + " " + ts
		}
		out.Spans = append(out.Spans, [2]int{b.Len(), b.Len() + len(text)})
		out.Params = append(out.Params, text)
		b.WriteString(text)
	}
	b.WriteString(")")
	switch res := sig.Results(); res.Len() {
	case 0:
	case 1:
		if res.At(0).Name() == "" {
			b.WriteString(" " + types.TypeString(res.At(0).Type(), q))
			break
		}
		fallthrough
	default:
		b.WriteString(" " + types.TypeString(res, q))
	}
	out.Label = b.String()
	if n := params.Len(); n > 0 {
		out.Active = min(active, n-1)
		if active >= n && !sig.Variadic() {
			out.Active = -1
		}
	}
	return out, nil
}

func builtinSignature(o *Object, active int) *Signature {
	out := &Signature{Label: o.Signature, Active: -1, Doc: firstSentence(o.Doc)}
	open := strings.Index(o.Signature, "(")
	closing := strings.LastIndex(o.Signature, ")")
	if i := strings.Index(o.Signature, ") "); i > open {
		closing = i
	}
	if open < 0 || closing <= open {
		return out
	}
	at := open + 1
	for _, part := range strings.Split(o.Signature[open+1:closing], ", ") {
		out.Params = append(out.Params, part)
		out.Spans = append(out.Spans, [2]int{at, at + len(part)})
		at += len(part) + 2
	}
	if n := len(out.Params); n > 0 && out.Params[0] != "" {
		out.Active = min(active, n-1)
	}
	return out
}

func firstSentence(doc string) string {
	doc = strings.TrimSpace(doc)
	if i := strings.Index(doc, "\n\n"); i >= 0 {
		doc = doc[:i]
	}
	doc = strings.Join(strings.Fields(doc), " ")
	if i := strings.Index(doc, ". "); i >= 0 {
		doc = doc[:i+1]
	}
	return doc
}

// Hint is a type that the source leaves out, to be shown next to the name it belongs to.
type Hint struct {
	Line int // 1-based
	Col  int // 1-based, right after the name
	Name string
	Type string
}

// obvious reports whether the type of e can be read off the expression itself.
func obvious(e ast.Expr) bool {
	switch x := ast.Unparen(e).(type) {
	case *ast.BasicLit, *ast.CompositeLit, *ast.FuncLit, *ast.TypeAssertExpr:
		return true
	case *ast.UnaryExpr:
		return obvious(x.X)
	case *ast.Ident:
		return x.Name == "true" || x.Name == "false" || x.Name == "nil"
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && (id.Name == "new" || id.Name == "make") {
			return true
		}
		switch x.Fun.(type) {
		case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.InterfaceType, *ast.StructType:
			return true
		}
	}
	return false
}

// InlayHints returns the types of the variables of file that are declared without one, where
// the type is not evident from the right-hand side. It does not wait for loading packages.
func (s *Snapshot) InlayHints(file string) ([]Hint, error) {
	view, pf, err := s.fileView(file, false)
	if err != nil {
		return nil, err
	}
	e := s.e
	q := view.qualifier()
	var out []Hint
	add := func(id *ast.Ident) {
		if id == nil || id.Name == "_" {
			return
		}
		obj := view.Info.Defs[id]
		if obj == nil || !validType(obj.Type()) {
			return
		}
		ts := types.TypeString(obj.Type(), q)
		if len(ts) > 48 {
			ts = ts[:45] + "..."
		}
		p := e.fset.Position(id.End())
		out = append(out, Hint{Line: p.Line, Col: p.Column, Name: id.Name, Type: ts})
	}
	ast.Inspect(view.syntax[pf.path], func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			if st.Tok != token.DEFINE {
				break
			}
			for i, lhs := range st.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				if len(st.Rhs) == len(st.Lhs) && obvious(st.Rhs[i]) {
					continue
				}
				add(id)
			}
		case *ast.RangeStmt:
			if st.Tok != token.DEFINE {
				break
			}
			if id, ok := st.Key.(*ast.Ident); ok {
				if t := view.Info.TypeOf(st.X); t == nil || !isIntLike(t) {
					add(id)
				}
			}
			if id, ok := st.Value.(*ast.Ident); ok {
				add(id)
			}
		case *ast.ValueSpec:
			if st.Type != nil || len(st.Values) == 0 {
				break
			}
			if _, isConst := view.Info.Defs[st.Names[0]].(*types.Const); isConst {
				break
			}
			for i, id := range st.Names {
				if len(st.Values) == len(st.Names) && obvious(st.Values[i]) {
					continue
				}
				add(id)
			}
		}
		return true
	})
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Col < out[j].Col
	})
	return out, nil
}

// isIntLike reports whether ranging over t yields plain indexes, which need no hint.
func isIntLike(t types.Type) bool {
	switch u := t.Underlying().(type) {
	case *types.Slice, *types.Array:
		return true
	case *types.Basic:
		return u.Info()&(types.IsInteger|types.IsString) != 0
	case *types.Pointer:
		_, ok := u.Elem().Underlying().(*types.Array)
		return ok
	}
	return false
}

// Token classifies one identifier for highlighting.
type Token struct {
	Line int    // 0-based
	Col  int    // 0-based byte column
	Name string // the identifier, so that a stale token can be told from a current one
	Kind string // type, interface, typeparam, func, method, param, field, const, global, package, builtin
}

// SemanticTokens classifies the identifiers of file by what they denote. Local variables are
// left out. It does not wait for packages that are still loading.
func (s *Snapshot) SemanticTokens(file string) ([]Token, error) {
	view, pf, err := s.fileView(file, false)
	if err != nil {
		return nil, err
	}
	var out []Token
	lo, hi := token.Pos(pf.tok.Base()), token.Pos(pf.tok.Base()+pf.tok.Size())
	add := func(id *ast.Ident, obj types.Object) {
		if obj == nil || id.Pos() < lo || id.Pos() > hi || id.Name == "_" {
			return
		}
		kind := ""
		switch o := obj.(type) {
		case *types.TypeName:
			kind = "type"
			if _, ok := types.Unalias(o.Type()).(*types.TypeParam); ok {
				kind = "typeparam"
			} else if o.Pkg() == nil {
				kind = "builtin"
			} else if types.IsInterface(o.Type()) {
				kind = "interface"
			}
		case *types.Func:
			kind = "func"
			if sig, ok := o.Type().(*types.Signature); ok && sig.Recv() != nil {
				kind = "method"
			}
		case *types.Var:
			switch o.Kind() {
			case types.FieldVar:
				kind = "field"
			case types.ParamVar, types.RecvVar, types.ResultVar:
				kind = "param"
			case types.PackageVar:
				kind = "global"
			}
		case *types.Const:
			kind = "const"
			if o.Pkg() == nil {
				kind = "builtin"
			}
		case *types.PkgName:
			kind = "package"
		case *types.Builtin, *types.Nil:
			kind = "builtin"
		}
		if kind == "" {
			return
		}
		p := s.e.fset.Position(id.Pos())
		out = append(out, Token{Line: p.Line - 1, Col: p.Column - 1, Name: id.Name, Kind: kind})
	}
	for id, obj := range view.Info.Defs {
		add(id, obj)
	}
	for id, obj := range view.Info.Uses {
		add(id, obj)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Col < out[j].Col
	})
	return out, nil
}
