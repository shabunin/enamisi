package gosem

import (
	"bytes"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/types/typeutil"
)

// Reference is one use of a declaration.
type Reference struct {
	Loc
	Preview string // the line, trimmed
	Decl    bool   // the declaration itself
	Func    string // the function it is in, as Name or Recv.Name
	// FuncLine is the line on which that function begins.
	FuncLine int
	Call     bool // the name is being called here
}

// isLocal reports whether obj can only be named inside the file that declares it.
func isLocal(obj types.Object) bool {
	switch obj.(type) {
	case *types.PkgName, *types.Label:
		return true
	}
	if obj.Pkg() == nil {
		return false
	}
	if v, ok := obj.(*types.Var); ok && v.IsField() {
		return false
	}
	if f, ok := obj.(*types.Func); ok {
		if sig, ok := f.Type().(*types.Signature); ok && sig.Recv() != nil {
			return false
		}
	}
	return obj.Parent() != obj.Pkg().Scope()
}

// dirMentions reports whether a Go file of dir contains word.
func (s *Snapshot) dirMentions(dir, word string) bool {
	needle := []byte(word)
	for _, p := range s.byDir[dir] {
		if strings.Contains(s.ov[p].src, word) {
			return true
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") {
			continue
		}
		p := filepath.Join(dir, ent.Name())
		if _, unsaved := s.ov[p]; unsaved {
			continue
		}
		if hasWord := s.e.envOpt.HasWord; hasWord != nil {
			if has, known := hasWord(p, word); known {
				if has {
					return true
				}
				continue
			}
		}
		if data, err := os.ReadFile(p); err == nil && bytes.Contains(data, needle) {
			return true
		}
	}
	return false
}

// searchDirs returns the directories in which obj could be used.
func (s *Snapshot) searchDirs(obj types.Object) []string {
	e := s.e
	declDir := ""
	if p := e.fset.Position(obj.Pos()); p.Filename != "" {
		declDir = filepath.Dir(p.Filename)
	}
	if obj.Pkg() != nil && !obj.Exported() {
		if declDir == "" {
			return nil
		}
		return []string{declDir}
	}
	var dirs []string
	seen := map[string]bool{}
	for _, d := range append([]string{declDir}, e.workspaceDirs()...) {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		if s.dirMentions(d, obj.Name()) {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// funcRanges names the function declarations of a file by position.
type funcRange struct {
	start, end token.Pos
	name       string
}

func funcRangesOf(f *ast.File) []funcRange {
	var out []funcRange
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name := fn.Name.Name
		if fn.Recv != nil && len(fn.Recv.List) > 0 {
			name = recvTypeName(fn.Recv.List[0].Type) + "." + name
		}
		out = append(out, funcRange{fn.Pos(), fn.End(), name})
	}
	return out
}

func recvTypeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return recvTypeName(t.X)
	case *ast.ParenExpr:
		return recvTypeName(t.X)
	case *ast.IndexExpr:
		return recvTypeName(t.X)
	case *ast.IndexListExpr:
		return recvTypeName(t.X)
	case *ast.Ident:
		return t.Name
	}
	return ""
}

// lineCache reads the lines of files once per query.
type lineCache struct {
	s     *Snapshot
	lines map[string][]string
}

func (c *lineCache) preview(file string, line int) string {
	if c.lines == nil {
		c.lines = make(map[string][]string)
	}
	ls, ok := c.lines[file]
	if !ok {
		ls = strings.Split(c.s.Source(file), "\n")
		c.lines[file] = ls
	}
	if line < 1 || line > len(ls) {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(ls[line-1], "\r"))
}

// collect finds the identifiers of view that denote one of keys.
func (v *View) collect(name string, keys map[objKey]bool, lc *lineCache, seen map[objKey]bool, out *[]Reference) {
	e := v.e
	ranges := map[string][]funcRange{}
	calls := map[*ast.Ident]bool{}
	for _, f := range v.syntax {
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				switch fun := ast.Unparen(call.Fun).(type) {
				case *ast.Ident:
					calls[fun] = true
				case *ast.SelectorExpr:
					calls[fun.Sel] = true
				case *ast.IndexExpr:
					if id, ok := fun.X.(*ast.Ident); ok {
						calls[id] = true
					}
				}
			}
			return true
		})
	}
	add := func(id *ast.Ident, obj types.Object, decl bool) {
		if id.Name != name || obj == nil {
			return
		}
		k, ok := e.keyOf(obj.Pos())
		if !ok || !keys[k] {
			return
		}
		p := e.fset.Position(id.Pos())
		if p.Filename == "" || !v.bodies[p.Filename] {
			return
		}
		at := objKey{p.Filename, p.Offset}
		if seen[at] {
			return
		}
		seen[at] = true
		rs, ok := ranges[p.Filename]
		if !ok {
			if f := v.syntax[p.Filename]; f != nil {
				rs = funcRangesOf(f)
			}
			ranges[p.Filename] = rs
		}
		fn, fnLine := "", 0
		for _, r := range rs {
			if r.start <= id.Pos() && id.Pos() < r.end {
				fn, fnLine = r.name, e.fset.Position(r.start).Line
				break
			}
		}
		*out = append(*out, Reference{
			Loc: Loc{File: p.Filename, Line: p.Line, Col: p.Column}, Preview: lc.preview(p.Filename, p.Line),
			Decl: decl, Func: fn, FuncLine: fnLine, Call: calls[id],
		})
	}
	for id, obj := range v.Info.Defs {
		if obj == nil && id.Name == name {
			// The variable of a type switch: its clauses each have an object at this position.
			if k, ok := e.keyOf(id.Pos()); ok && keys[k] && v.bodies[k.file] && !seen[k] {
				seen[k] = true
				p := e.fset.Position(id.Pos())
				*out = append(*out, Reference{Loc: Loc{File: p.Filename, Line: p.Line, Col: p.Column}, Preview: lc.preview(p.Filename, p.Line), Decl: true})
			}
			continue
		}
		add(id, obj, true)
	}
	for id, obj := range v.Info.Uses {
		add(id, obj, false)
	}
}

func sortRefs(refs []Reference) {
	sort.SliceStable(refs, func(i, j int) bool {
		a, b := refs[i], refs[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Col < b.Col
	})
}

// References finds every use of what is at the cursor: in the file for a local name, in the
// package for an unexported one, and in the whole project otherwise.
func (s *Snapshot) References(file string, line, col int) (*Object, []Reference, error) {
	h, err := s.at(file, line, col, true)
	if err != nil {
		return nil, nil, err
	}
	if h.obj == nil {
		return nil, nil, nil
	}
	target := s.describe(h.view, h.obj, false)
	refs := s.referencesTo(h.view, h.obj)
	if !isLocal(h.obj) {
		refs = append(refs, s.asmReferences(h.obj)...)
		sortRefs(refs)
	}
	return target, refs, nil
}

func (s *Snapshot) referencesTo(view *View, obj types.Object) []Reference {
	e := s.e
	key, ok := e.keyOf(obj.Pos())
	if !ok {
		if obj.Pkg() != nil {
			return nil
		}
		// A predeclared name has no position of its own; match it by identity instead.
		return s.referencesToBuiltin(obj)
	}
	keys := map[objKey]bool{key: true}
	lc := &lineCache{s: s}
	seen := map[objKey]bool{}
	var refs []Reference
	if isLocal(obj) {
		view.collect(obj.Name(), keys, lc, seen, &refs)
	} else {
		for _, dir := range s.searchDirs(obj) {
			for _, v := range s.packageViews(dir, true) {
				v.collect(obj.Name(), keys, lc, seen, &refs)
			}
		}
	}
	sortRefs(refs)
	return refs
}

func (s *Snapshot) referencesToBuiltin(obj types.Object) []Reference {
	lc := &lineCache{s: s}
	var refs []Reference
	for _, dir := range s.e.workspaceDirs() {
		if !s.dirMentions(dir, obj.Name()) {
			continue
		}
		for _, v := range s.packageViews(dir, true) {
			for id, o := range v.Info.Uses {
				if o != obj {
					continue
				}
				p := s.e.fset.Position(id.Pos())
				if p.Filename == "" {
					continue
				}
				refs = append(refs, Reference{Loc: Loc{File: p.Filename, Line: p.Line, Col: p.Column}, Preview: lc.preview(p.Filename, p.Line)})
			}
		}
	}
	sortRefs(refs)
	return refs
}

// Implementation relates a type or method to the one at the cursor.
type Implementation struct {
	Loc
	Name     string // Type or Type.Method
	Kind     string
	Relation string // implemented-by, implements, extends, method-impl, method-of
	Detail   string
}

// declTwin returns the object that importers of obj's package see for a package-level type.
// Types of a view and of the declaration packages are distinct, and only the latter can be
// compared across packages.
func (s *Snapshot) declTwin(view *View, tn *types.TypeName) *types.TypeName {
	if tn.Pkg() == nil || tn.Pkg() != view.Pkg || tn.Parent() != view.Pkg.Scope() {
		return tn
	}
	e := s.e
	for _, v := range []variant{vPlain, vTest} {
		e.lockBuild(true)
		d, err := s.newBuild(true).ensureDecl(view.dir, v, e.ctxFor(view.dir))
		e.unlockBuild()
		if err != nil || d == nil || d.types == nil {
			continue
		}
		if twin, ok := d.types.Scope().Lookup(tn.Name()).(*types.TypeName); ok {
			return twin
		}
	}
	return tn
}

// workspaceDecls checks every package of the project.
func (s *Snapshot) workspaceDecls() []*declPkg {
	e := s.e
	var out []*declPkg
	e.lockBuild(true)
	defer e.unlockBuild()
	st := s.newBuild(true)
	for _, dir := range e.workspaceDirs() {
		if d, err := st.ensureDecl(dir, vPlain, e.ctxFor(dir)); err == nil && d != nil && d.types != nil {
			out = append(out, d)
		}
	}
	return out
}

func implements(t types.Type, iface *types.Interface) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	if types.Implements(t, iface) {
		return true
	}
	if _, isPtr := t.(*types.Pointer); !isPtr && !types.IsInterface(t) {
		return types.Implements(types.NewPointer(t), iface)
	}
	return false
}

// Implementations finds, for an interface (or one of its methods), the types that implement it,
// and for another type (or method), the interfaces it implements.
func (s *Snapshot) Implementations(file string, line, col int) (*Object, []Implementation, error) {
	h, err := s.at(file, line, col, true)
	if err != nil {
		return nil, nil, err
	}
	if h.obj == nil {
		return nil, nil, nil
	}
	var tn *types.TypeName
	method := ""
	switch obj := h.obj.(type) {
	case *types.TypeName:
		tn = obj
	case *types.Func:
		sig, _ := obj.Type().(*types.Signature)
		if sig == nil || sig.Recv() == nil {
			// A function without a body has its bodies in assembly, one for each processor.
			var out []Implementation
			for _, u := range s.asmUses(obj) {
				if u.def {
					out = append(out, Implementation{Loc: u.Loc, Name: obj.Name(), Kind: "asm", Relation: "implemented-by", Detail: u.text})
				}
			}
			return s.describe(h.view, h.obj, false), out, nil
		}
		method = obj.Name()
		tn = namedObject(sig.Recv().Type())
	default:
		tn = namedObject(h.obj.Type())
	}
	if tn == nil {
		return s.describe(h.view, h.obj, false), nil, nil
	}
	target := s.describe(h.view, h.obj, false)
	tn = s.declTwin(h.view, tn)
	named, ok := types.Unalias(tn.Type()).(*types.Named)
	if !ok || named.TypeParams().Len() > 0 {
		return target, nil, nil
	}
	e := s.e
	q := func(p *types.Package) string { return p.Name() }
	var out []Implementation
	add := func(obj types.Object, name, kind, relation, detail string) {
		loc := e.loc(obj.Pos())
		if !loc.Valid() {
			return
		}
		out = append(out, Implementation{Loc: loc, Name: name, Kind: kind, Relation: relation, Detail: detail})
	}
	kindOf := func(t types.Type) string {
		switch t.Underlying().(type) {
		case *types.Struct:
			return "struct"
		case *types.Interface:
			return "interface"
		}
		return "type"
	}
	eachNamed := func(pkgs []*types.Package, fn func(*types.TypeName, *types.Named)) {
		for _, pkg := range pkgs {
			scope := pkg.Scope()
			for _, name := range scope.Names() {
				cand, ok := scope.Lookup(name).(*types.TypeName)
				if !ok || cand.IsAlias() || cand == tn {
					continue
				}
				n, ok := cand.Type().(*types.Named)
				if !ok || n.TypeParams().Len() > 0 {
					continue
				}
				fn(cand, n)
			}
		}
	}
	var wsPkgs []*types.Package
	for _, d := range s.workspaceDecls() {
		wsPkgs = append(wsPkgs, d.types)
	}

	if iface, ok := named.Underlying().(*types.Interface); ok {
		if iface.NumMethods() == 0 {
			return target, nil, nil
		}
		eachNamed(wsPkgs, func(cand *types.TypeName, n *types.Named) {
			if !implements(n, iface) {
				return
			}
			relation := "implemented-by"
			if types.IsInterface(n) {
				relation = "extends"
			}
			if method == "" {
				add(cand, cand.Name(), kindOf(n), relation, cand.Pkg().Name()+"."+cand.Name())
				// A concrete type is followed by its methods that satisfy the interface.
				for i := 0; i < iface.NumMethods() && i < 6 && relation == "implemented-by"; i++ {
					im := iface.Method(i)
					if m, _, _ := types.LookupFieldOrMethod(n, true, cand.Pkg(), im.Name()); m != nil {
						if _, ok := m.(*types.Func); ok {
							add(m, cand.Name()+"."+im.Name(), "method", "method-impl", types.TypeString(m.Type(), q))
						}
					}
				}
				return
			}
			if m, _, _ := types.LookupFieldOrMethod(n, true, cand.Pkg(), method); m != nil {
				if _, ok := m.(*types.Func); ok {
					add(m, cand.Name()+"."+method, "method", "method-impl", types.TypeString(m.Type(), q))
				}
			}
		})
	} else {
		pkgs := wsPkgs
		seenPkg := map[*types.Package]bool{}
		for _, p := range wsPkgs {
			seenPkg[p] = true
		}
		e.mu.Lock()
		for _, d := range e.decls {
			if d.external && d.types != nil && !seenPkg[d.types] {
				seenPkg[d.types] = true
				pkgs = append(pkgs, d.types)
			}
		}
		e.mu.Unlock()
		eachNamed(pkgs, func(cand *types.TypeName, n *types.Named) {
			iface, ok := n.Underlying().(*types.Interface)
			if !ok || iface.NumMethods() == 0 || !iface.IsMethodSet() {
				return
			}
			if !cand.Exported() && cand.Pkg() != tn.Pkg() {
				return
			}
			if !implements(named, iface) {
				return
			}
			if method == "" {
				add(cand, cand.Pkg().Name()+"."+cand.Name(), "interface", "implements", cand.Pkg().Path())
				return
			}
			if m, _, _ := types.LookupFieldOrMethod(n, false, cand.Pkg(), method); m != nil {
				add(m, cand.Pkg().Name()+"."+cand.Name()+"."+method, "method", "method-of", types.TypeString(m.Type(), q))
			}
		})
	}
	root := e.root
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ai, bi := under(a.File, root), under(b.File, root); ai != bi {
			return ai
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return target, out, nil
}

// Call is one edge of a call hierarchy.
type Call struct {
	Loc             // the call site for a caller, the declaration for a callee
	Name     string // the calling function, or the function called
	Receiver string
	FuncLine int // where the calling function begins, 0 if the call is in none
	Preview  string
}

// CallHierarchy returns who calls the function at the cursor (or the one the cursor is in) and
// what it calls.
func (s *Snapshot) CallHierarchy(file string, line, col int) (target *Object, callers, callees []Call, err error) {
	h, err := s.at(file, line, col, true)
	if err != nil {
		return nil, nil, nil, err
	}
	fn, _ := h.obj.(*types.Func)
	if fn == nil {
		// Not on a function name: take the function around the cursor.
		for _, n := range h.path {
			if fd, ok := n.(*ast.FuncDecl); ok {
				fn, _ = h.view.Info.Defs[fd.Name].(*types.Func)
				break
			}
		}
	}
	if fn == nil {
		return nil, nil, nil, nil
	}
	target = s.describe(h.view, fn, false)
	for _, r := range s.referencesTo(h.view, fn) {
		if r.Decl {
			continue
		}
		name, recv := r.Func, ""
		if i := strings.Index(name, "."); i >= 0 {
			recv, name = name[:i], name[i+1:]
		}
		if name == "" {
			name = "(package level)"
		}
		callers = append(callers, Call{Loc: r.Loc, Name: name, Receiver: recv, FuncLine: r.FuncLine, Preview: r.Preview})
	}

	// The callees are read from the body of the declaration.
	declFile := target.Decl.File
	if declFile == "" {
		return target, callers, nil, nil
	}
	view, pf, err := s.fileView(declFile, true)
	if err != nil {
		return target, callers, nil, nil
	}
	key, _ := s.e.keyOf(fn.Pos())
	lc := &lineCache{s: s}
	seen := map[objKey]bool{}
	for _, d := range view.syntax[pf.path].Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		if k, ok := s.e.keyOf(fd.Name.Pos()); !ok || k != key {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			callee, _ := typeutil.Callee(view.Info, call).(*types.Func)
			if callee == nil {
				return true
			}
			ck, ok := s.e.keyOf(callee.Pos())
			if !ok || seen[ck] {
				return true
			}
			seen[ck] = true
			loc := s.e.loc(callee.Pos())
			recv := ""
			if sig, ok := callee.Type().(*types.Signature); ok && sig.Recv() != nil {
				if tn := namedObject(sig.Recv().Type()); tn != nil {
					recv = tn.Name()
				}
			} else if callee.Pkg() != nil && callee.Pkg() != view.Pkg {
				recv = callee.Pkg().Name()
			}
			callees = append(callees, Call{Loc: loc, Name: callee.Name(), Receiver: recv, Preview: lc.preview(loc.File, loc.Line)})
			return true
		})
	}
	return target, callers, callees, nil
}
