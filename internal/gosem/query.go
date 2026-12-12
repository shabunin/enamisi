package gosem

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/ast/astutil"
)

// Object describes a declaration to the editor.
type Object struct {
	Name      string
	Kind      string // func, method, struct, interface, type, const, var, field, package, label
	Pkg       string // package name
	PkgPath   string
	Receiver  string // the receiver type of a method, with * for pointer receivers
	Signature string // how it is declared
	Doc       string
	Decl      Loc
	Std       bool // declared in the standard library
}

// pos converts a 0-based line and byte column to a position in the file, clamped to it.
func (pf *parsedFile) pos(line, col int) token.Pos {
	tok := pf.tok
	end := tok.Base() + tok.Size()
	n := tok.LineCount()
	if line < 0 {
		line = 0
	}
	if line >= n {
		return token.Pos(end)
	}
	start := int(tok.LineStart(line + 1))
	lineEnd := end
	if line+2 <= n {
		lineEnd = int(tok.LineStart(line+2)) - 1
	}
	return token.Pos(clamp(start+col, start, lineEnd))
}

// offsetOf converts a 0-based line and byte column to an offset in src.
func offsetOf(src string, line, col int) int {
	off := 0
	for i := 0; i < line; i++ {
		nl := strings.IndexByte(src[off:], '\n')
		if nl < 0 {
			return len(src)
		}
		off += nl + 1
	}
	end := strings.IndexByte(src[off:], '\n')
	if end < 0 {
		end = len(src) - off
	}
	return off + clamp(col, 0, end)
}

// hit is what is under the cursor.
type hit struct {
	view  *View
	pf    *parsedFile
	pos   token.Pos
	path  []ast.Node // innermost first
	ident *ast.Ident
	obj   types.Object
}

// at finds the identifier and object at a 0-based line and column of file.
func (s *Snapshot) at(file string, line, col int, block bool) (*hit, error) {
	view, pf, err := s.fileView(file, block)
	if err != nil {
		return nil, err
	}
	return view.hitAt(pf, pf.pos(line, col)), nil
}

func (v *View) hitAt(pf *parsedFile, pos token.Pos) *hit {
	h := &hit{view: v, pf: pf, pos: pos}
	f := v.syntax[pf.path]
	if f == nil {
		return h
	}
	path, _ := astutil.PathEnclosingInterval(f, pos, pos)
	if _, ok := first(path).(*ast.Ident); !ok && pos > f.FileStart {
		// The cursor may be right after the name.
		if p2, _ := astutil.PathEnclosingInterval(f, pos-1, pos-1); len(p2) > 0 {
			if _, ok := p2[0].(*ast.Ident); ok {
				path = p2
			}
		}
	}
	h.path = path
	if len(path) == 0 {
		return h
	}
	if id, ok := path[0].(*ast.Ident); ok {
		h.ident = id
		h.obj = v.objectOf(id, path)
		return h
	}
	// An import path, or the name it is imported under.
	for _, n := range path {
		if spec, ok := n.(*ast.ImportSpec); ok {
			if obj := v.Info.Implicits[spec]; obj != nil {
				h.obj = obj
			} else if spec.Name != nil {
				h.obj = v.Info.Defs[spec.Name]
			}
			break
		}
	}
	return h
}

func first(path []ast.Node) ast.Node {
	if len(path) == 0 {
		return nil
	}
	return path[0]
}

// objectOf returns what id denotes.
func (v *View) objectOf(id *ast.Ident, path []ast.Node) types.Object {
	if obj := v.Info.Uses[id]; obj != nil {
		return obj
	}
	if obj := v.Info.Defs[id]; obj != nil {
		return obj
	}
	// The variable of a type switch has one object per clause; any of them will do.
	for _, n := range path {
		if ts, ok := n.(*ast.TypeSwitchStmt); ok {
			if as, ok := ts.Assign.(*ast.AssignStmt); ok && len(as.Lhs) == 1 && as.Lhs[0] == id {
				for _, c := range ts.Body.List {
					if obj := v.Info.Implicits[c]; obj != nil {
						return obj
					}
				}
			}
		}
	}
	return nil
}

// qualifier writes other packages by their name, and the view's own package not at all.
func (v *View) qualifier() types.Qualifier {
	return func(p *types.Package) string {
		if p == v.Pkg || p.Path() == v.Pkg.Path() {
			return ""
		}
		return p.Name()
	}
}

// Definition returns what the name at a 0-based line and column of file refers to.
func (s *Snapshot) Definition(file string, line, col int) (*Object, error) {
	h, err := s.at(file, line, col, true)
	if err != nil {
		return nil, err
	}
	if h.obj == nil {
		return nil, nil
	}
	return s.describe(h.view, h.obj, true), nil
}

// TypeDefinition returns the declaration of the type of what is at the cursor.
func (s *Snapshot) TypeDefinition(file string, line, col int) (*Object, error) {
	h, err := s.at(file, line, col, true)
	if err != nil {
		return nil, err
	}
	var t types.Type
	switch {
	case h.obj != nil:
		t = h.obj.Type()
	case len(h.path) > 0:
		if e, ok := h.path[0].(ast.Expr); ok {
			t = h.view.Info.TypeOf(e)
		}
	}
	if tn := namedObject(t); tn != nil {
		return s.describe(h.view, tn, true), nil
	}
	return nil, nil
}

// namedObject returns the type name that t, behind pointers and containers, is declared as.
func namedObject(t types.Type) *types.TypeName {
	for i := 0; t != nil && i < 8; i++ {
		switch u := types.Unalias(t).(type) {
		case *types.Named:
			return u.Obj()
		case *types.TypeParam:
			return u.Obj()
		case *types.Pointer:
			t = u.Elem()
		case *types.Slice:
			t = u.Elem()
		case *types.Array:
			t = u.Elem()
		case *types.Chan:
			t = u.Elem()
		case *types.Map:
			t = u.Elem()
		default:
			return nil
		}
	}
	return nil
}

// describe renders obj for the editor. With doc it also reads the documentation comment.
func (s *Snapshot) describe(v *View, obj types.Object, doc bool) *Object {
	e := s.e
	q := v.qualifier()
	o := &Object{Name: obj.Name(), Decl: e.loc(obj.Pos())}
	if p := obj.Pkg(); p != nil {
		o.Pkg, o.PkgPath = p.Name(), p.Path()
	}
	switch obj := obj.(type) {
	case *types.Func:
		o.Kind = "func"
		sig, _ := obj.Type().(*types.Signature)
		recv := ""
		if sig != nil && sig.Recv() != nil {
			o.Kind = "method"
			rt := sig.Recv().Type()
			o.Receiver = types.TypeString(rt, q)
			if !types.IsInterface(rt) {
				name := sig.Recv().Name()
				if name == "" || name == "_" {
					recv = "(" + o.Receiver + ") "
				} else {
					recv = "(" + name + " " + o.Receiver + ") "
				}
			} else {
				recv = "(" + o.Receiver + ") "
			}
		}
		o.Signature = "func " + recv + obj.Name() + strings.TrimPrefix(types.TypeString(obj.Type(), q), "func")
	case *types.TypeName:
		o.Kind = "type"
		o.Signature = typeDecl(obj, q)
		if !obj.IsAlias() {
			switch obj.Type().Underlying().(type) {
			case *types.Struct:
				o.Kind = "struct"
			case *types.Interface:
				if _, isParam := obj.Type().(*types.TypeParam); !isParam {
					o.Kind = "interface"
				}
			}
		}
	case *types.Const:
		o.Kind = "const"
		o.Signature = "const " + obj.Name() + " " + types.TypeString(obj.Type(), q)
		if val := obj.Val(); val != nil {
			if vs := val.ExactString(); len(vs) <= 80 {
				o.Signature += " = " + vs
			}
		}
	case *types.Var:
		o.Kind = "var"
		kw := "var "
		if obj.IsField() {
			o.Kind, kw = "field", "field "
		}
		o.Signature = kw + obj.Name() + " " + types.TypeString(obj.Type(), q)
	case *types.PkgName:
		o.Kind = "package"
		imp := obj.Imported()
		o.Pkg, o.PkgPath = imp.Name(), imp.Path()
		o.Signature = fmt.Sprintf("package %s (%q)", imp.Name(), imp.Path())
		if d := v.deps[imp.Path()]; d != nil {
			if file := s.primaryFile(d.dir); file != "" {
				o.Decl = Loc{File: file, Line: 1, Col: 1}
			}
		}
	case *types.Builtin:
		o.Kind = "func"
		o.Signature = "func " + obj.Name() + "(...)"
	case *types.Nil:
		o.Kind = "const"
		o.Signature = "nil"
	case *types.Label:
		o.Kind = "label"
		o.Signature = "label " + obj.Name()
	}
	if !o.Decl.Valid() && obj.Pkg() == nil {
		s.describeBuiltin(o) // a predeclared name: documented in package builtin
	} else if obj.Pkg() == types.Unsafe {
		s.describeIn(o, filepath.Join(e.env().gorootSrc, "unsafe", "unsafe.go"))
	}
	if o.Decl.Valid() {
		o.Std = e.isStd(filepath.Dir(o.Decl.File))
		if doc && o.Doc == "" && o.Kind != "package" {
			if p := e.fset.Position(obj.Pos()); p.Filename != "" {
				o.Doc = s.docAt(p.Filename, p.Offset)
			}
		}
		if doc && o.Kind == "package" {
			o.Doc = s.packageDoc(filepath.Dir(o.Decl.File))
		}
	}
	return o
}

// typeDecl renders a type declaration, with the fields of a struct or the methods of an interface.
func typeDecl(obj *types.TypeName, q types.Qualifier) string {
	name := obj.Name()
	if named, ok := obj.Type().(*types.Named); ok && named.TypeParams().Len() > 0 {
		var ps []string
		tp := named.TypeParams()
		for i := range tp.Len() {
			ps = append(ps, tp.At(i).Obj().Name()+" "+types.TypeString(tp.At(i).Constraint(), q))
		}
		name += "[" + strings.Join(ps, ", ") + "]"
	}
	if obj.IsAlias() {
		return "type " + name + " = " + types.TypeString(types.Unalias(obj.Type()), q)
	}
	if _, ok := obj.Type().(*types.TypeParam); ok {
		return "type parameter " + name + " " + types.TypeString(obj.Type().Underlying(), q)
	}
	const maxMembers = 16
	switch u := obj.Type().Underlying().(type) {
	case *types.Struct:
		var b strings.Builder
		b.WriteString("type " + name + " struct {")
		for i := range u.NumFields() {
			if i == maxMembers {
				fmt.Fprintf(&b, "\n\t// ... %d more fields", u.NumFields()-i)
				break
			}
			f := u.Field(i)
			if f.Embedded() {
				b.WriteString("\n\t" + types.TypeString(f.Type(), q))
			} else {
				b.WriteString("\n\t" + f.Name() + " " + types.TypeString(f.Type(), q))
			}
		}
		if u.NumFields() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("}")
		return b.String()
	case *types.Interface:
		var b strings.Builder
		b.WriteString("type " + name + " interface {")
		n := 0
		for i := range u.NumEmbeddeds() {
			b.WriteString("\n\t" + types.TypeString(u.EmbeddedType(i), q))
			n++
		}
		for i := range u.NumExplicitMethods() {
			if n == maxMembers {
				fmt.Fprintf(&b, "\n\t// ... %d more methods", u.NumExplicitMethods()-i)
				break
			}
			m := u.ExplicitMethod(i)
			b.WriteString("\n\t" + m.Name() + strings.TrimPrefix(types.TypeString(m.Type(), q), "func"))
			n++
		}
		if n > 0 {
			b.WriteString("\n")
		}
		b.WriteString("}")
		return b.String()
	}
	return "type " + name + " " + types.TypeString(obj.Type().Underlying(), q)
}

// primaryFile picks the file that best introduces the package in dir.
func (s *Snapshot) primaryFile(dir string) string {
	list := s.listDir(dir, false)
	if list == nil {
		return ""
	}
	base := list.baseName()
	best := ""
	for _, pf := range list.pick(base, vPlain) {
		name := filepath.Base(pf.path)
		switch {
		case name == "doc.go":
			return pf.path
		case name == base+".go":
			best = pf.path
		case best == "":
			best = pf.path
		}
	}
	return best
}

// describeBuiltin fills in where a predeclared name is documented.
func (s *Snapshot) describeBuiltin(o *Object) {
	s.describeIn(o, filepath.Join(s.e.env().gorootSrc, "builtin", "builtin.go"))
}

func (s *Snapshot) describeIn(o *Object, file string) {
	df := s.docFile(file)
	if df == nil {
		return
	}
	for _, d := range df.file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Name.Name == o.Name {
				p := df.fset.Position(d.Name.Pos())
				o.Decl = Loc{File: file, Line: p.Line, Col: p.Column}
				o.Doc = strings.TrimSpace(d.Doc.Text())
				o.Signature = strings.TrimSpace(string(df.src[df.fset.Position(d.Pos()).Offset:df.fset.Position(d.End()).Offset]))
				return
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				var names []*ast.Ident
				var doc *ast.CommentGroup
				switch sp := spec.(type) {
				case *ast.TypeSpec:
					names, doc = []*ast.Ident{sp.Name}, sp.Doc
				case *ast.ValueSpec:
					names, doc = sp.Names, sp.Doc
				}
				for _, n := range names {
					if n.Name == o.Name {
						p := df.fset.Position(n.Pos())
						o.Decl = Loc{File: file, Line: p.Line, Col: p.Column}
						if doc == nil {
							doc = d.Doc
						}
						o.Doc = strings.TrimSpace(doc.Text())
						return
					}
				}
			}
		}
	}
}

// docFile is a file parsed with its comments, for documentation lookups.
type docFile struct {
	stamp string
	fset  *token.FileSet
	file  *ast.File
	src   []byte
}

const maxDocFiles = 96

func (s *Snapshot) docFile(path string) *docFile {
	e := s.e
	stamp := "x"
	if ov, ok := s.ov[path]; ok {
		stamp = ov.stamp
	} else if !e.isExternal(filepath.Dir(path)) {
		st, err := os.Stat(path)
		if err != nil {
			return nil
		}
		stamp = fmt.Sprintf("%d.%d", st.Size(), st.ModTime().UnixNano())
	}
	e.mu.Lock()
	df := e.docs[path]
	e.mu.Unlock()
	if df != nil && df.stamp == stamp {
		return df
	}
	src, err := s.read(path)
	if err != nil {
		return nil
	}
	fset := token.NewFileSet()
	f, _ := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if f == nil {
		return nil
	}
	df = &docFile{stamp: stamp, fset: fset, file: f, src: src}
	e.mu.Lock()
	if len(e.docs) >= maxDocFiles {
		for k := range e.docs {
			delete(e.docs, k)
			break
		}
	}
	e.docs[path] = df
	e.mu.Unlock()
	return df
}

// docAt returns the documentation comment of the declaration whose name is at offset of file.
func (s *Snapshot) docAt(file string, offset int) string {
	df := s.docFile(file)
	if df == nil {
		return ""
	}
	tok := df.fset.File(df.file.FileStart)
	if tok == nil || offset < 0 || offset > tok.Size() {
		return ""
	}
	pos := tok.Pos(offset)
	path, _ := astutil.PathEnclosingInterval(df.file, pos, pos)
	for i, n := range path {
		var doc string
		switch n := n.(type) {
		case *ast.Field:
			doc = n.Doc.Text()
			if doc == "" {
				doc = n.Comment.Text()
			}
		case *ast.FuncDecl:
			if n.Name == nil || n.Name.Pos() > pos || pos > n.Name.End() {
				return "" // inside the function, not its name
			}
			doc = n.Doc.Text()
		case *ast.TypeSpec:
			doc = n.Doc.Text()
			if doc == "" {
				doc = n.Comment.Text()
			}
			if doc == "" && i+1 < len(path) {
				if gd, ok := path[i+1].(*ast.GenDecl); ok {
					doc = gd.Doc.Text()
				}
			}
		case *ast.ValueSpec:
			doc = n.Doc.Text()
			if doc == "" {
				doc = n.Comment.Text()
			}
			if doc == "" && i+1 < len(path) {
				if gd, ok := path[i+1].(*ast.GenDecl); ok {
					doc = gd.Doc.Text()
				}
			}
		case *ast.BlockStmt, *ast.FuncLit:
			return "" // a local declaration
		default:
			continue
		}
		return strings.TrimSpace(doc)
	}
	return ""
}

// packageDoc returns the package comment of the package in dir.
func (s *Snapshot) packageDoc(dir string) string {
	list := s.listDir(dir, false)
	if list == nil {
		return ""
	}
	best := ""
	for _, pf := range list.pick(list.baseName(), vPlain) {
		df := s.docFile(pf.path)
		if df == nil || df.file.Doc == nil {
			continue
		}
		doc := strings.TrimSpace(df.file.Doc.Text())
		if filepath.Base(pf.path) == "doc.go" {
			return doc
		}
		if len(doc) > len(best) {
			best = doc
		}
	}
	return best
}

// Hover returns the declaration and documentation of what is at the cursor. For an expression
// that is not a name it reports the expression's type.
func (s *Snapshot) Hover(file string, line, col int) (*Object, error) {
	h, err := s.at(file, line, col, true)
	if err != nil {
		return nil, err
	}
	if h.obj != nil {
		o := s.describe(h.view, h.obj, true)
		// Say what a generic function or type was instantiated with here.
		if h.ident != nil {
			if inst, ok := h.view.Info.Instances[h.ident]; ok && inst.Type != nil {
				o.Signature += "\n// here: " + types.TypeString(inst.Type, h.view.qualifier())
			}
		}
		if note := s.layout(h); note != "" {
			o.Signature += "\n" + note
		}
		return o, nil
	}
	return nil, nil
}
