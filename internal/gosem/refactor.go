package gosem

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Change is the outcome of a refactoring: edits to files as they are in the snapshot, and files
// to create. Every refactoring checks its Change before returning it: the packages it touches
// must have no type error that they did not have before.
type Change struct {
	Title  string
	Edits  []Edit
	Create map[string]string
	Count  int      // the names or calls that were changed
	Notes  []string // places to have a look at, which were left alone
}

// UsedError says why a declaration cannot be deleted.
type UsedError struct {
	Name string
	Refs []Reference // the uses that remain
	Why  string      // another reason, when there are no uses
}

func (e *UsedError) Error() string {
	if e.Why != "" {
		return fmt.Sprintf("%s cannot be deleted: %s", e.Name, e.Why)
	}
	return fmt.Sprintf("%s is still used in %d place(s)", e.Name, len(e.Refs))
}

// refactoring is the context a refactoring starts from: the cursor, in a checked file.
type refactoring struct {
	s    *Snapshot
	h    *hit
	view *View
	pf   *parsedFile
	f    *ast.File
	src  string
}

func (s *Snapshot) refactorAt(file string, line, col int) (*refactoring, error) {
	return s.refactorSoon(file, line, col, true)
}

// refactorSoon is refactorAt, which fails if it would have to wait for packages to load unless
// block is set.
func (s *Snapshot) refactorSoon(file string, line, col int, block bool) (*refactoring, error) {
	h, err := s.at(filepath.Clean(file), line, col, block)
	if err != nil {
		return nil, err
	}
	if len(h.pf.errs) > 0 {
		return nil, errors.New("the file has syntax errors")
	}
	f := h.view.syntax[h.pf.path]
	if f == nil || h.view.Pkg == nil {
		return nil, errors.New("the file is not part of a package")
	}
	return &refactoring{s: s, h: h, view: h.view, pf: h.pf, f: f, src: string(h.pf.src)}, nil
}

// --- Text helpers ---

func lineStartAt(src string, off int) int { return strings.LastIndexByte(src[:off], '\n') + 1 }

// lineEndAt returns the offset after the newline that ends the line of off.
func lineEndAt(src string, off int) int {
	if i := strings.IndexByte(src[off:], '\n'); i >= 0 {
		return off + i + 1
	}
	return len(src)
}

// wholeLines widens [start, end) to whole lines when nothing else but space, and at most a
// comment after it, shares them.
func wholeLines(src string, start, end int) (int, int) {
	ls := lineStartAt(src, start)
	if strings.TrimSpace(src[ls:start]) != "" {
		return start, end
	}
	le := lineEndAt(src, end)
	rest := strings.TrimSpace(src[end:le])
	if rest != "" && !strings.HasPrefix(rest, "//") {
		return start, end
	}
	return ls, le
}

// declLines is wholeLines for a declaration that is being taken out: a blank line that set it
// apart from what follows goes with it.
func declLines(src string, start, end int) (int, int) {
	s, e := wholeLines(src, start, end)
	if e < len(src) && s == lineStartAt(src, s) {
		next := lineEndAt(src, e)
		blankAfter := strings.TrimSpace(src[e:next]) == ""
		blankBefore := s == 0 || strings.TrimSpace(src[lineStartAt(src, s-1):s]) == ""
		if blankAfter && blankBefore {
			e = next
		}
	}
	return s, e
}

func indentOf(src string, off int) string {
	ls := lineStartAt(src, off)
	i := ls
	for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	return src[ls:i]
}

// --- Checking a change ---

// apply returns the new content of every file the change touches.
func (s *Snapshot) apply(c *Change) (map[string]string, error) {
	byFile := map[string][]Edit{}
	for _, ed := range c.Edits {
		byFile[ed.File] = append(byFile[ed.File], ed)
	}
	out := make(map[string]string, len(byFile)+len(c.Create))
	for file, edits := range byFile {
		next, ok := ApplyEdits(s.Source(file), edits)
		if !ok {
			return nil, fmt.Errorf("internal error: overlapping edits in %s", filepath.Base(file))
		}
		out[file] = next
	}
	for file, content := range c.Create {
		out[file] = content
	}
	return out, nil
}

// Apply returns the new content of every file the change touches.
func (s *Snapshot) Apply(c *Change) (map[string]string, error) { return s.apply(c) }

// check refuses a change after which a touched package has a syntax or type error that it did
// not have before.
func (s *Snapshot) check(c *Change) error {
	_, err := s.checkAlso(c, nil, nil)
	return err
}

// checkAlso is check for a change that can break the packages in dirs, too, even if it does not
// touch them. reword says how a message that there was before reads after the change. It returns
// the project with the change made.
func (s *Snapshot) checkAlso(c *Change, dirs []string, reword func(string) string) (*Snapshot, error) {
	files, err := s.apply(c)
	if err != nil {
		return nil, err
	}
	ov := make(map[string]string, len(s.ov)+len(files))
	for p, o := range s.ov {
		ov[p] = o.src
	}
	all := map[string]bool{}
	for _, dir := range dirs {
		all[dir] = true
	}
	for p, content := range files {
		if _, err := parser.ParseFile(token.NewFileSet(), p, content, parser.SkipObjectResolution); err != nil {
			return nil, fmt.Errorf("the result would not parse: %v", err)
		}
		ov[p] = content
		all[filepath.Dir(p)] = true
	}
	sorted := make([]string, 0, len(all))
	for dir := range all {
		sorted = append(sorted, dir)
	}
	sort.Strings(sorted)
	if reword == nil {
		reword = func(msg string) string { return msg }
	}
	// All of what is there now comes first: going back and forth would check everything anew.
	had := map[string]map[string]int{}
	for _, dir := range sorted {
		before, _ := s.PackageDiagnostics(dir, true)
		had[dir] = map[string]int{}
		for _, list := range before {
			for _, d := range list {
				had[dir][reword(d.Message)]++
			}
		}
	}
	next := s.e.Snapshot(ov)
	for _, dir := range sorted {
		after, _ := next.PackageDiagnostics(dir, true)
		for _, list := range after {
			for _, d := range list {
				if had[dir][d.Message] > 0 {
					had[dir][d.Message]--
					continue
				}
				return nil, fmt.Errorf("this would break %s:%d: %s", filepath.Base(d.File), d.Line, d.Message)
			}
		}
	}
	return next, nil
}

// --- Looking things up ---

func (v *View) pkgNameOf(is *ast.ImportSpec) *types.PkgName {
	if is.Name != nil {
		pn, _ := v.Info.Defs[is.Name].(*types.PkgName)
		return pn
	}
	pn, _ := v.Info.Implicits[is].(*types.PkgName)
	return pn
}

// fileQualifier writes packages the way f names them. Packages that f does not import are
// written by their own name and added to need.
func (v *View) fileQualifier(f *ast.File, need map[string]bool) types.Qualifier {
	names := map[string]string{}
	for _, is := range f.Imports {
		if pn := v.pkgNameOf(is); pn != nil && pn.Name() != "_" {
			names[pn.Imported().Path()] = pn.Name()
		}
	}
	return func(p *types.Package) string {
		if p == v.Pkg || p.Path() == v.Pkg.Path() {
			return ""
		}
		if name, ok := names[p.Path()]; ok {
			if name == "." {
				return ""
			}
			return name
		}
		need[p.Path()] = true
		return p.Name()
	}
}

func recvIdent(fd *ast.FuncDecl) *ast.Ident {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return nil
	}
	t := fd.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.ParenExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.Ident:
			return x
		default:
			return nil
		}
	}
}

// typeAtCursor returns the named type of the view's package that the cursor is on or in.
func (r *refactoring) typeAtCursor() (*types.TypeName, error) {
	own := func(obj types.Object) *types.TypeName {
		tn, _ := obj.(*types.TypeName)
		if tn == nil || tn.Pkg() != r.view.Pkg || tn.Parent() != r.view.Pkg.Scope() || tn.IsAlias() {
			return nil
		}
		return tn
	}
	if tn := own(r.h.obj); tn != nil {
		return tn, nil
	}
	for _, n := range r.h.path {
		switch n := n.(type) {
		case *ast.TypeSpec:
			if tn := own(r.view.Info.Defs[n.Name]); tn != nil {
				return tn, nil
			}
		case *ast.FuncDecl:
			if id := recvIdent(n); id != nil {
				if tn := own(r.view.Info.Uses[id]); tn != nil {
					return tn, nil
				}
			}
		}
	}
	if r.h.obj != nil {
		if tn := own(namedObject(r.h.obj.Type())); tn != nil {
			return tn, nil
		}
	}
	return nil, errors.New("put the cursor on a type declared in this package")
}

// typeDecl finds where tn is declared: the file, the declaration and the spec.
func (r *refactoring) typeDecl(tn *types.TypeName) (*parsedFile, *ast.GenDecl, *ast.TypeSpec) {
	for _, pf := range r.view.files {
		if pf.file == nil {
			continue
		}
		for _, d := range pf.file.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok && r.view.Info.Defs[ts.Name] == tn {
					return pf, gd, ts
				}
			}
		}
	}
	return nil, nil, nil
}

// methodDecls returns the methods declared on tn, with the files they are in.
func (r *refactoring) methodDecls(tn *types.TypeName) (out []*ast.FuncDecl, in []*parsedFile) {
	for _, pf := range r.view.files {
		if pf.file == nil {
			continue
		}
		for _, d := range pf.file.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if id := recvIdent(fd); id != nil && r.view.Info.Uses[id] == tn {
				out = append(out, fd)
				in = append(in, pf)
			}
		}
	}
	return out, in
}

func docStart(doc *ast.CommentGroup, pos token.Pos) token.Pos {
	if doc != nil {
		return doc.Pos()
	}
	return pos
}

// importEdits returns the edit that makes file, whose content is src, import paths.
func importEdits(file, src string, paths map[string]bool) []Edit {
	var sorted []string
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	next := src
	for _, p := range sorted {
		next, _ = AddImport(next, "", p)
	}
	return diffEdit(file, src, next)
}

// diffEdit returns the one edit that turns src into next, or none if they are equal.
func diffEdit(file, src, next string) []Edit {
	if src == next {
		return nil
	}
	a := 0
	for a < len(src) && a < len(next) && src[a] == next[a] {
		a++
	}
	b := 0
	for b < len(src)-a && b < len(next)-a && src[len(src)-1-b] == next[len(next)-1-b] {
		b++
	}
	return []Edit{{File: file, Start: a, End: len(src) - b, New: next[a : len(next)-b]}}
}

// lookupInterface resolves "Name", "pkg.Name" or "import/path.Name" to an interface type.
func (r *refactoring) lookupInterface(spec string) (*types.TypeName, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, errors.New("name the interface, for example io.Reader")
	}
	asInterface := func(obj types.Object) (*types.TypeName, error) {
		tn, _ := obj.(*types.TypeName)
		if tn == nil {
			return nil, fmt.Errorf("%s is not a type", spec)
		}
		if !types.IsInterface(tn.Type()) {
			return nil, fmt.Errorf("%s is not an interface", spec)
		}
		if n, ok := types.Unalias(tn.Type()).(*types.Named); ok && n.TypeParams().Len() > 0 {
			return nil, fmt.Errorf("%s is generic, which is not supported", spec)
		}
		return tn, nil
	}
	dot := strings.LastIndexByte(spec, '.')
	if dot < 0 {
		if obj := r.view.Pkg.Scope().Lookup(spec); obj != nil {
			return asInterface(obj)
		}
		if obj := types.Universe.Lookup(spec); obj != nil {
			return asInterface(obj)
		}
		return nil, fmt.Errorf("there is no %s in this package", spec)
	}
	pkgPart, name := spec[:dot], spec[dot+1:]
	if !token.IsExported(name) {
		return nil, fmt.Errorf("%s is not exported", spec)
	}
	for _, is := range r.f.Imports {
		if pn := r.view.pkgNameOf(is); pn != nil && (pn.Name() == pkgPart || pn.Imported().Path() == pkgPart) {
			if obj := pn.Imported().Scope().Lookup(name); obj != nil {
				return asInterface(obj)
			}
		}
	}
	e := r.s.e
	var refs []pkgRef
	for _, ref := range e.importable(r.view.dir) {
		if ref.name == pkgPart || ref.path == pkgPart {
			refs = append(refs, ref)
		}
	}
	sort.SliceStable(refs, func(i, j int) bool { return len(refs[i].path) < len(refs[j].path) })
	for _, ref := range refs {
		e.lockBuild(true)
		d, err := r.s.newBuild(true).ensureDecl(ref.dir, vPlain, e.ctxFor(r.view.dir))
		e.unlockBuild()
		if err != nil || d == nil || d.types == nil {
			continue
		}
		if obj := d.types.Scope().Lookup(name); obj != nil {
			return asInterface(obj)
		}
	}
	return nil, fmt.Errorf("cannot find %s", spec)
}

// --- Implement an interface ---

// ImplementInterface generates the methods that the type at the cursor lacks to implement the
// interface named iface ("Name", "pkg.Name" or "import/path.Name").
func (s *Snapshot) ImplementInterface(file string, line, col int, iface string) (*Change, error) {
	r, err := s.refactorAt(file, line, col)
	if err != nil {
		return nil, err
	}
	tn, err := r.typeAtCursor()
	if err != nil {
		return nil, err
	}
	named, _ := tn.Type().(*types.Named)
	if named == nil || named.TypeParams().Len() > 0 {
		return nil, fmt.Errorf("%s is generic, which is not supported", tn.Name())
	}
	if types.IsInterface(named) {
		return nil, fmt.Errorf("%s is an interface itself", tn.Name())
	}
	itn, err := r.lookupInterface(iface)
	if err != nil {
		return nil, err
	}
	it, _ := itn.Type().Underlying().(*types.Interface)
	if it == nil {
		return nil, fmt.Errorf("%s is not an interface", iface)
	}
	tpf, gd, _ := r.typeDecl(tn)
	if tpf == nil {
		return nil, fmt.Errorf("cannot find the declaration of %s", tn.Name())
	}
	tsrc := string(tpf.src)

	// The receiver follows the methods the type already has.
	recvName := strings.ToLower(tn.Name()[:1])
	_, isStruct := named.Underlying().(*types.Struct)
	pointer := isStruct
	methods, in := r.methodDecls(tn)
	insertAt := tpf.tok.Offset(gd.End())
	for i, fd := range methods {
		if i == 0 {
			if names := fd.Recv.List[0].Names; len(names) > 0 && names[0].Name != "_" {
				recvName = names[0].Name
			}
			_, pointer = fd.Recv.List[0].Type.(*ast.StarExpr)
		}
		if in[i] == tpf {
			if end := tpf.tok.Offset(fd.End()); end > insertAt {
				insertAt = end
			}
		}
	}
	recv := tn.Name()
	if pointer {
		recv = "*" + recv
	}

	need := map[string]bool{}
	qf := r.view.fileQualifier(r.view.syntax[tpf.path], need)
	ifaceName := itn.Name()
	if itn.Pkg() != nil {
		if q := qf(itn.Pkg()); q != "" {
			ifaceName = q + "." + ifaceName
		}
	}
	delete(need, pathOf(itn.Pkg())) // only the doc comments name the interface
	var b strings.Builder
	added := 0
	for i := 0; i < it.NumMethods(); i++ {
		m := it.Method(i)
		if !m.Exported() && m.Pkg() != r.view.Pkg {
			return nil, fmt.Errorf("%s has the unexported method %s, so only its own package can implement it", iface, m.Name())
		}
		have, _, _ := types.LookupFieldOrMethod(types.NewPointer(named), true, r.view.Pkg, m.Name())
		if _, isFunc := have.(*types.Func); isFunc {
			continue
		}
		if have != nil {
			return nil, fmt.Errorf("%s has a field named %s", tn.Name(), m.Name())
		}
		sig := strings.TrimPrefix(types.TypeString(m.Type(), qf), "func")
		fmt.Fprintf(&b, "\n\n// %s implements %s.\nfunc (%s %s) %s%s {\n\tpanic(\"not implemented\")\n}", m.Name(), ifaceName, recvName, recv, m.Name(), sig)
		added++
	}
	if added == 0 {
		return nil, fmt.Errorf("%s already has every method of %s", tn.Name(), iface)
	}
	c := &Change{
		Title: fmt.Sprintf("Added %d method(s) of %s to %s", added, ifaceName, tn.Name()),
		Edits: append(importEdits(tpf.path, tsrc, need), Edit{File: tpf.path, Start: insertAt, End: insertAt, New: b.String()}),
	}
	return c, s.check(c)
}

func pathOf(p *types.Package) string {
	if p == nil {
		return ""
	}
	return p.Path()
}

// --- Extract an interface ---

// ExtractInterface declares an interface named name with the exported methods of the type at
// the cursor, right before the type.
func (s *Snapshot) ExtractInterface(file string, line, col int, name string) (*Change, error) {
	r, err := s.refactorAt(file, line, col)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if !token.IsIdentifier(name) || name == "_" {
		return nil, fmt.Errorf("%q is not a valid name", name)
	}
	if r.view.Pkg.Scope().Lookup(name) != nil {
		return nil, fmt.Errorf("%s is already declared in this package", name)
	}
	tn, err := r.typeAtCursor()
	if err != nil {
		return nil, err
	}
	named, _ := tn.Type().(*types.Named)
	if named == nil || named.TypeParams().Len() > 0 {
		return nil, fmt.Errorf("%s is generic, which is not supported", tn.Name())
	}
	tpf, gd, _ := r.typeDecl(tn)
	if tpf == nil {
		return nil, fmt.Errorf("cannot find the declaration of %s", tn.Name())
	}
	tsrc := string(tpf.src)
	need := map[string]bool{}
	qf := r.view.fileQualifier(r.view.syntax[tpf.path], need)
	var b strings.Builder
	fmt.Fprintf(&b, "// %s is the set of methods of %s.\ntype %s interface {\n", name, tn.Name(), name)
	n := 0
	mset := types.NewMethodSet(types.NewPointer(named))
	for i := 0; i < mset.Len(); i++ {
		sel := mset.At(i)
		m, _ := sel.Obj().(*types.Func)
		if m == nil || !m.Exported() || len(sel.Index()) != 1 {
			continue // unexported, or promoted from an embedded field
		}
		fmt.Fprintf(&b, "\t%s%s\n", m.Name(), strings.TrimPrefix(types.TypeString(m.Type(), qf), "func"))
		n++
	}
	if n == 0 {
		return nil, fmt.Errorf("%s has no exported methods", tn.Name())
	}
	b.WriteString("}\n\n")
	at := lineStartAt(tsrc, tpf.tok.Offset(docStart(gd.Doc, gd.Pos())))
	c := &Change{
		Title: fmt.Sprintf("Declared interface %s with %d method(s) of %s", name, n, tn.Name()),
		Edits: append(importEdits(tpf.path, tsrc, need), Edit{File: tpf.path, Start: at, End: at, New: b.String()}),
	}
	return c, s.check(c)
}

// --- Fill a struct literal ---

// zeroValue writes the zero value of t.
func zeroValue(t types.Type, qf types.Qualifier) string {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsBoolean != 0:
			return "false"
		case u.Info()&types.IsString != 0:
			return `""`
		case u.Info()&types.IsNumeric != 0:
			return "0"
		}
		return "nil"
	case *types.Struct, *types.Array:
		return types.TypeString(t, qf) + "{}"
	case *types.Pointer, *types.Slice, *types.Map, *types.Chan, *types.Signature, *types.Interface:
		if _, isParam := types.Unalias(t).(*types.TypeParam); !isParam {
			return "nil"
		}
	}
	return "*new(" + types.TypeString(t, qf) + ")"
}

// FillStruct adds the fields that the struct literal at the cursor leaves out, with their zero
// values.
func (s *Snapshot) FillStruct(file string, line, col int) (*Change, error) {
	r, err := s.refactorAt(file, line, col)
	if err != nil {
		return nil, err
	}
	var lit *ast.CompositeLit
	var st *types.Struct
	for _, n := range r.h.path {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			continue
		}
		if t := r.view.Info.TypeOf(cl); t != nil {
			if u, ok := t.Underlying().(*types.Struct); ok {
				lit, st = cl, u
				break
			}
		}
	}
	if lit == nil {
		return nil, errors.New("put the cursor in a struct literal")
	}
	have := map[string]bool{}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return nil, errors.New("the literal lists its values without field names")
		}
		if id, ok := kv.Key.(*ast.Ident); ok {
			have[id.Name] = true
		}
	}
	need := map[string]bool{}
	qf := r.view.fileQualifier(r.f, need)
	var fields []string
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		if have[f.Name()] || (!f.Exported() && f.Pkg() != r.view.Pkg) {
			continue
		}
		fields = append(fields, f.Name()+": "+zeroValue(f.Type(), qf))
	}
	if len(fields) == 0 {
		return nil, errors.New("the literal already names every field")
	}
	off := r.pf.tok.Offset
	lb, rb := off(lit.Lbrace), off(lit.Rbrace)
	var ed Edit
	switch oneLine := !strings.Contains(r.src[lb:rb], "\n"); {
	case oneLine && len(lit.Elts) == 0:
		indent := indentOf(r.src, lb)
		ed = Edit{Start: lb + 1, End: rb, New: "\n" + indent + "\t" + strings.Join(fields, ",\n"+indent+"\t") + ",\n" + indent}
	case oneLine:
		at := off(lit.Elts[len(lit.Elts)-1].End())
		ed = Edit{Start: at, End: at, New: ", " + strings.Join(fields, ", ")}
	default:
		indent := indentOf(r.src, rb)
		at := lineStartAt(r.src, rb)
		text := ""
		if len(lit.Elts) > 0 {
			// The last element may be on the line of the closing brace.
			if last := off(lit.Elts[len(lit.Elts)-1].End()); last > at {
				at, text = last, ",\n"
			}
		}
		for _, f := range fields {
			text += indent + "\t" + f + ",\n"
		}
		if strings.HasPrefix(text, ",\n") {
			text = strings.TrimSuffix(text, "\n") + "\n" + indent
			ed = Edit{Start: at, End: rb, New: text}
		} else {
			ed = Edit{Start: at, End: at, New: text}
		}
	}
	ed.File = r.pf.path
	c := &Change{
		Title: fmt.Sprintf("Filled in %d field(s)", len(fields)),
		Edits: append(importEdits(r.pf.path, r.src, need), ed),
	}
	return c, s.check(c)
}

// --- Inline a variable ---

func (r *refactoring) parents() map[ast.Node]ast.Node {
	m := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(r.f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if len(stack) > 0 {
			m[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})
	return m
}

// written reports whether the identifier id is assigned to, or has its address taken, where it
// stands: directly, or through a field or element of the value it names.
func (r *refactoring) written(id *ast.Ident, parent map[ast.Node]ast.Node) bool {
	var n ast.Node = id
	through := false
	for {
		switch p := parent[n].(type) {
		case *ast.ParenExpr:
			n = p
			continue
		case *ast.SelectorExpr:
			if p.X != n {
				return false
			}
			// A method with a pointer receiver called on a variable takes its address.
			if sel := r.view.Info.Selections[p]; sel != nil && sel.Kind() == types.MethodVal {
				if sig, _ := sel.Obj().Type().(*types.Signature); sig != nil && sig.Recv() != nil {
					_, ptrRecv := sig.Recv().Type().(*types.Pointer)
					_, ptrVar := sel.Recv().Underlying().(*types.Pointer)
					return ptrRecv && !ptrVar
				}
				return false
			}
			n, through = p, true
			continue
		case *ast.IndexExpr:
			if p.X != n {
				return false
			}
			n, through = p, true
			continue
		case *ast.AssignStmt:
			for _, l := range p.Lhs {
				if l == n {
					return !through || !sharesStorage(r.view.Info.TypeOf(id))
				}
			}
		case *ast.IncDecStmt:
			return !through || !sharesStorage(r.view.Info.TypeOf(id))
		case *ast.UnaryExpr:
			return p.Op == token.AND
		case *ast.RangeStmt:
			return p.Key == n || p.Value == n
		}
		return false
	}
}

// mutates reports whether id is written to — directly or through any field or indexed element
// (including slice, map, and pointer targets) — or has its address taken, or is passed to a
// mutating builtin (delete, clear, or copy's destination).
func (r *refactoring) mutates(id *ast.Ident, parent map[ast.Node]ast.Node) bool {
	var n ast.Node = id
	for {
		switch p := parent[n].(type) {
		case *ast.ParenExpr:
			n = p
			continue
		case *ast.SelectorExpr:
			if p.X != n {
				return false
			}
			if sel := r.view.Info.Selections[p]; sel != nil && sel.Kind() == types.MethodVal {
				if sig, _ := sel.Obj().Type().(*types.Signature); sig != nil && sig.Recv() != nil {
					_, ptrRecv := sig.Recv().Type().(*types.Pointer)
					return ptrRecv
				}
				return false
			}
			n = p
			continue
		case *ast.IndexExpr:
			if p.X != n {
				return false
			}
			n = p
			continue
		case *ast.StarExpr:
			n = p
			continue
		case *ast.AssignStmt:
			for _, l := range p.Lhs {
				if l == n {
					return true
				}
			}
		case *ast.IncDecStmt:
			return true
		case *ast.UnaryExpr:
			return p.Op == token.AND
		case *ast.RangeStmt:
			return p.Key == n || p.Value == n
		case *ast.CallExpr:
			if len(p.Args) > 0 && p.Args[0] == n {
				if fn, isID := ast.Unparen(p.Fun).(*ast.Ident); isID {
					if b, isB := r.view.Info.Uses[fn].(*types.Builtin); isB {
						switch b.Name() {
						case "delete", "clear", "copy":
							return true
						}
					}
				}
			}
		}
		return false
	}
}

// readsSharedState reports whether e reads memory that a function call or pointer write can alter:
// a package-level variable, a pointer dereference, or an element of a slice or map.
func (r *refactoring) readsSharedState(e ast.Expr, selNames map[*ast.Ident]bool) bool {
	shared := false
	info := r.view.Info
	ast.Inspect(e, func(n ast.Node) bool {
		if shared || n == nil {
			return false
		}
		switch n := n.(type) {
		case *ast.StarExpr:
			if tv, ok := info.Types[n]; !ok || !tv.IsType() {
				shared = true
			}
		case *ast.SelectorExpr:
			if sel := info.Selections[n]; sel != nil && sel.Indirect() {
				shared = true
			}
		case *ast.IndexExpr:
			if sharesStorage(info.TypeOf(n.X)) {
				shared = true
			}
		case *ast.Ident:
			if !selNames[n] {
				if v, ok := info.Uses[n].(*types.Var); ok && !v.IsField() && v.Pkg() != nil && v.Parent() == v.Pkg().Scope() {
					shared = true
				}
			}
		}
		return !shared
	})
	return shared
}

// sharesStorage reports whether a copy of a value of type t refers to the same elements.
func sharesStorage(t types.Type) bool {
	if t == nil {
		return false
	}
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Map, *types.Slice:
		return true
	}
	return false
}

// pure reports whether evaluating e again, or later, gives the same value and does nothing else.
func (r *refactoring) pure(e ast.Expr) bool {
	ok := true
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if tv, found := r.view.Info.Types[n.Fun]; found && tv.IsType() {
				return true // a conversion
			}
			if id, isID := ast.Unparen(n.Fun).(*ast.Ident); isID {
				if b, isBuiltin := r.view.Info.Uses[id].(*types.Builtin); isBuiltin {
					switch b.Name() {
					case "len", "cap", "min", "max", "real", "imag", "complex":
						return true
					}
				}
			}
			ok = false
		case *ast.UnaryExpr:
			if n.Op == token.ARROW || n.Op == token.AND {
				ok = false
			}
		case *ast.FuncLit:
			ok = false
		case *ast.CompositeLit:
			if sharesStorage(r.view.Info.TypeOf(n)) {
				ok = false // every evaluation makes a new one
			}
		}
		return ok
	})
	return ok
}

// InlineVariable replaces the uses of the local variable or constant at the cursor with the
// expression it is initialized with, and removes its declaration.
func (s *Snapshot) InlineVariable(file string, line, col int) (*Change, error) {
	r, err := s.refactorAt(file, line, col)
	if err != nil {
		return nil, err
	}
	obj := r.h.obj
	switch o := obj.(type) {
	case *types.Var:
		if o.IsField() {
			return nil, errors.New("a field cannot be inlined")
		}
	case *types.Const:
	default:
		return nil, errors.New("put the cursor on a local variable or constant")
	}
	if obj.Pkg() == nil || obj.Parent() == nil || obj.Parent() == obj.Pkg().Scope() {
		return nil, errors.New("only local variables and constants can be inlined")
	}
	info := r.view.Info
	parent := r.parents()
	var declIdent *ast.Ident
	for id, o := range info.Defs {
		if o == obj {
			declIdent = id
		}
	}
	if declIdent == nil {
		return nil, fmt.Errorf("cannot find the declaration of %s", obj.Name())
	}
	var stmt ast.Stmt
	var value, typ ast.Expr
	switch p := parent[declIdent].(type) {
	case *ast.AssignStmt:
		if p.Tok != token.DEFINE || len(p.Lhs) != 1 || len(p.Rhs) != 1 {
			return nil, fmt.Errorf("%s is declared together with other variables", obj.Name())
		}
		stmt, value = p, p.Rhs[0]
	case *ast.ValueSpec:
		gd, _ := parent[p].(*ast.GenDecl)
		ds, _ := parent[gd].(*ast.DeclStmt)
		if gd == nil || ds == nil || len(gd.Specs) != 1 || len(p.Names) != 1 {
			return nil, fmt.Errorf("%s is declared together with other names", obj.Name())
		}
		if len(p.Values) != 1 {
			return nil, fmt.Errorf("%s has no initial value", obj.Name())
		}
		stmt, value, typ = ds, p.Values[0], p.Type
	default:
		return nil, errors.New("parameters, results and loop variables cannot be inlined")
	}
	switch parent[stmt].(type) {
	case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
	default:
		return nil, fmt.Errorf("%s is declared in the header of a statement", obj.Name())
	}

	var uses []*ast.Ident
	for id, o := range info.Uses {
		if o == obj {
			uses = append(uses, id)
		}
	}
	sort.Slice(uses, func(i, j int) bool { return uses[i].Pos() < uses[j].Pos() })
	if len(uses) == 0 {
		return nil, fmt.Errorf("%s is not used", obj.Name())
	}
	for _, id := range uses {
		if r.written(id, parent) {
			return nil, fmt.Errorf("%s is changed after it is declared (line %d)", obj.Name(), r.s.e.fset.Position(id.Pos()).Line)
		}
	}

	if !r.pure(value) {
		// It must still be evaluated once, and before anything else happens.
		if len(uses) > 1 {
			return nil, fmt.Errorf("the value of %s has side effects, and it is used %d times", obj.Name(), len(uses))
		}
		next := followingStmt(parent[stmt], stmt)
		if next == nil || uses[0].Pos() < next.Pos() || uses[0].End() > next.End() {
			return nil, fmt.Errorf("the value of %s has side effects, and it is not used by the very next statement", obj.Name())
		}
		for n := ast.Node(uses[0]); n != nil && n != next; n = parent[n] {
			switch n.(type) {
			case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit:
				return nil, fmt.Errorf("the value of %s has side effects, and it is used in a loop or a function literal", obj.Name())
			}
		}
	}

	// Determine how far execution can reach before all uses of obj have been evaluated.
	enclosing := parent[stmt]
	for n := enclosing; n != nil; n = parent[n] {
		if _, isFn := n.(*ast.FuncDecl); isFn {
			enclosing = n
			break
		}
		if _, isLit := n.(*ast.FuncLit); isLit {
			enclosing = n
		}
	}
	inClosure := false
	checkEnd := uses[len(uses)-1].Pos()
	ast.Inspect(enclosing, func(n ast.Node) bool {
		if br, ok := n.(*ast.BranchStmt); ok && br.Tok == token.GOTO {
			checkEnd = max(checkEnd, enclosing.End())
		}
		return true
	})
	for _, u := range uses {
		for n := parent[u]; n != nil && n != parent[stmt]; n = parent[n] {
			switch n.(type) {
			case *ast.FuncLit:
				inClosure = true
				checkEnd = max(checkEnd, enclosing.End())
			case *ast.ForStmt, *ast.RangeStmt:
				checkEnd = max(checkEnd, n.End())
			}
		}
	}

	// Check whether any non-pure call, channel op, or indirect pointer store runs in (stmt.End(), checkEnd).
	hasCallBetween, hasPtrStoreBetween := false, false
	checkFrom := stmt.End()
	if inClosure {
		checkFrom = enclosing.Pos()
	}
	ast.Inspect(enclosing, func(n ast.Node) bool {
		if n == nil || n.End() <= checkFrom || n.Pos() >= checkEnd {
			return false
		}
		if n == stmt {
			return false
		}
		switch n := n.(type) {
		case *ast.CallExpr:
			if n.Pos() > checkFrom && n.Pos() < checkEnd && !r.pure(n) {
				hasCallBetween = true
			}
		case *ast.UnaryExpr:
			if n.Op == token.ARROW && n.Pos() > checkFrom && n.Pos() < checkEnd {
				hasCallBetween = true
			}
		case *ast.SendStmt:
			if n.Pos() > checkFrom && n.Pos() < checkEnd {
				hasCallBetween = true
			}
		case *ast.AssignStmt:
			if n.Pos() > checkFrom && n.Pos() < checkEnd {
				for _, l := range n.Lhs {
					if _, star := ast.Unparen(l).(*ast.StarExpr); star {
						hasPtrStoreBetween = true
					}
				}
			}
		case *ast.IncDecStmt:
			if n.Pos() > checkFrom && n.Pos() < checkEnd {
				if _, star := ast.Unparen(n.X).(*ast.StarExpr); star {
					hasPtrStoreBetween = true
				}
			}
		}
		return true
	})

	// What the expression names must mean the same, and hold the same, where it is put.
	selNames := map[*ast.Ident]bool{}
	ast.Inspect(value, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			selNames[sel.Sel] = true
		}
		return true
	})
	if r.readsSharedState(value, selNames) && (hasCallBetween || hasPtrStoreBetween) {
		return nil, fmt.Errorf("what %s reads may change before it is used", obj.Name())
	}
	var problem error
	ast.Inspect(value, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || selNames[id] || problem != nil {
			return problem == nil
		}
		dep := info.Uses[id]
		if dep == nil {
			return true
		}
		if v, isVar := dep.(*types.Var); isVar && v.IsField() {
			return true // a field name in a literal
		}
		for _, use := range uses {
			if inner := r.view.Pkg.Scope().Innermost(use.Pos()); inner != nil {
				if _, found := inner.LookupParent(id.Name, use.Pos()); found != dep {
					problem = fmt.Errorf("%s means something else on line %d", id.Name, r.s.e.fset.Position(use.Pos()).Line)
					return false
				}
			}
		}
		if v, isVar := dep.(*types.Var); isVar && v.Pkg() != nil {
			for other, o := range info.Uses {
				if o != dep {
					continue
				}
				if u, isUnary := parent[other].(*ast.UnaryExpr); isUnary && u.Op == token.AND && other.Pos() < checkEnd && (hasCallBetween || hasPtrStoreBetween || inClosure) {
					problem = fmt.Errorf("%s may change through a pointer before %s is used", id.Name, obj.Name())
					return false
				}
				if other.Pos() > checkFrom && other.Pos() < checkEnd && r.mutates(other, parent) {
					problem = fmt.Errorf("%s changes between the declaration of %s and its use", id.Name, obj.Name())
					return false
				}
			}
		}
		return true
	})
	if problem != nil {
		return nil, problem
	}

	off := r.pf.tok.Offset
	text := r.src[off(value.Pos()):off(value.End())]
	simple := false
	switch value.(type) {
	case *ast.Ident, *ast.BasicLit, *ast.SelectorExpr, *ast.CallExpr, *ast.IndexExpr, *ast.IndexListExpr,
		*ast.CompositeLit, *ast.ParenExpr, *ast.TypeAssertExpr, *ast.SliceExpr:
		simple = true
	}
	tv := info.Types[value]
	_, isVar := obj.(*types.Var)
	c := &Change{Title: fmt.Sprintf("Inlined %s into %d place(s)", obj.Name(), len(uses))}
	for _, id := range uses {
		repl := text
		switch {
		case typ != nil:
			// The declared type is part of the meaning.
			repl = r.src[off(typ.Pos()):off(typ.End())] + "(" + text + ")"
		case isVar && tv.Value != nil && constantContext(id, parent, info):
			// An untyped constant among constants would be computed differently than the variable.
			repl = types.TypeString(obj.Type(), r.view.fileQualifier(r.f, map[string]bool{})) + "(" + text + ")"
		case !simple && bindsTighter(id, parent):
			repl = "(" + text + ")"
		}
		c.Edits = append(c.Edits, Edit{File: r.pf.path, Start: off(id.Pos()), End: off(id.End()), New: repl})
	}
	start, end := wholeLines(r.src, off(stmt.Pos()), off(stmt.End()))
	c.Edits = append(c.Edits, Edit{File: r.pf.path, Start: start, End: end})
	return c, s.check(c)
}

// followingStmt returns the statement right after stmt in the block or clause in.
func followingStmt(in ast.Node, stmt ast.Stmt) ast.Stmt {
	var list []ast.Stmt
	switch b := in.(type) {
	case *ast.BlockStmt:
		list = b.List
	case *ast.CaseClause:
		list = b.Body
	case *ast.CommClause:
		list = b.Body
	}
	for i, st := range list {
		if st == stmt && i+1 < len(list) {
			return list[i+1]
		}
	}
	return nil
}

// bindsTighter reports whether what surrounds id would take apart an expression put in its place.
func bindsTighter(id *ast.Ident, parent map[ast.Node]ast.Node) bool {
	switch p := parent[id].(type) {
	case *ast.BinaryExpr, *ast.UnaryExpr, *ast.StarExpr:
		return true
	case *ast.SelectorExpr:
		return p.X == id
	case *ast.CallExpr:
		return p.Fun == id
	case *ast.IndexExpr:
		return p.X == id
	case *ast.SliceExpr:
		return p.X == id
	case *ast.TypeAssertExpr:
		return p.X == id
	}
	return false
}

// constantContext reports whether id is an operand next to another constant, where an untyped
// constant in its place would change how the expression is computed.
func constantContext(id *ast.Ident, parent map[ast.Node]ast.Node, info *types.Info) bool {
	be, ok := parent[id].(*ast.BinaryExpr)
	if !ok {
		return false
	}
	other := be.X
	if other == id {
		other = be.Y
	}
	return info.Types[other].Value != nil
}

// --- Safe delete ---

type span struct {
	file       string
	start, end int
}

func inSpans(spans []span, file string, off int) bool {
	for _, sp := range spans {
		if sp.file == file && off >= sp.start && off < sp.end {
			return true
		}
	}
	return false
}

// SafeDelete removes the package-level declaration or method at the cursor, with what belongs
// to it (the methods of a type), if nothing else in the project uses it. Otherwise it returns a
// *UsedError that says what does.
func (s *Snapshot) SafeDelete(file string, line, col int) (*Change, error) {
	r, err := s.refactorAt(file, line, col)
	if err != nil {
		return nil, err
	}
	obj := r.h.obj
	if obj == nil || obj.Pkg() == nil {
		return nil, errors.New("put the cursor on a declaration")
	}
	if obj.Pkg() != r.view.Pkg {
		return nil, fmt.Errorf("%s is declared in another package; delete it there", obj.Name())
	}
	info := r.view.Info
	var spans []span
	var objs []types.Object
	addDecl := func(pf *parsedFile, doc *ast.CommentGroup, pos, end token.Pos) {
		src := string(pf.src)
		a, b := declLines(src, pf.tok.Offset(docStart(doc, pos)), pf.tok.Offset(end))
		spans = append(spans, span{pf.path, a, b})
	}
	// find locates the declaration of o among the files of the package.
	find := func(o types.Object) (found bool, err error) {
		for _, pf := range r.view.files {
			if pf.file == nil {
				continue
			}
			for _, d := range pf.file.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					if info.Defs[d.Name] == o {
						addDecl(pf, d.Doc, d.Pos(), d.End())
						return true, nil
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						switch sp := spec.(type) {
						case *ast.TypeSpec:
							if info.Defs[sp.Name] != o {
								continue
							}
							if len(d.Specs) == 1 {
								addDecl(pf, d.Doc, d.Pos(), d.End())
							} else {
								addDecl(pf, sp.Doc, sp.Pos(), sp.End())
							}
							return true, nil
						case *ast.ValueSpec:
							for _, name := range sp.Names {
								if info.Defs[name] != o {
									continue
								}
								if len(sp.Names) != 1 {
									return false, fmt.Errorf("%s is declared together with other names", o.Name())
								}
								if len(d.Specs) == 1 {
									addDecl(pf, d.Doc, d.Pos(), d.End())
								} else {
									addDecl(pf, sp.Doc, sp.Pos(), sp.End())
								}
								return true, nil
							}
						}
					}
				}
			}
		}
		return false, nil
	}

	name := obj.Name()
	switch o := obj.(type) {
	case *types.Func:
		sig, _ := o.Type().(*types.Signature)
		isMethod := sig != nil && sig.Recv() != nil
		isTest := strings.HasSuffix(r.s.e.fset.Position(o.Pos()).Filename, "_test.go")
		switch {
		case !isMethod && (name == "init" || (name == "main" && r.view.Pkg.Name() == "main")):
			return nil, &UsedError{Name: name, Why: "the program starts there"}
		case !isMethod && isTest && (strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Benchmark") || strings.HasPrefix(name, "Fuzz") || strings.HasPrefix(name, "Example")):
			return nil, &UsedError{Name: name, Why: "go test runs it"}
		}
		if isMethod {
			if tn := namedObject(sig.Recv().Type()); tn != nil {
				name = tn.Name() + "." + name
			}
			_, impls, _ := s.Implementations(file, line, col)
			for _, im := range impls {
				if im.Relation == "method-of" {
					return nil, &UsedError{Name: name, Why: "it is needed to implement " + strings.TrimSuffix(im.Name, "."+obj.Name())}
				}
			}
		}
		objs = append(objs, o)
	case *types.TypeName:
		if o.Parent() != r.view.Pkg.Scope() {
			return nil, errors.New("only package-level declarations and methods can be deleted this way")
		}
		objs = append(objs, o)
		methods, _ := r.methodDecls(o)
		for _, fd := range methods {
			if m := info.Defs[fd.Name]; m != nil {
				objs = append(objs, m)
			}
		}
	case *types.Var, *types.Const:
		if v, isVar := o.(*types.Var); (isVar && v.IsField()) || o.Parent() != r.view.Pkg.Scope() {
			return nil, errors.New("only package-level declarations and methods can be deleted this way")
		}
		objs = append(objs, o)
	default:
		return nil, errors.New("only package-level declarations and methods can be deleted this way")
	}
	for _, o := range objs {
		found, err := find(o)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("cannot find the declaration of %s", o.Name())
		}
	}

	// Uses inside what is deleted go with it; any other use keeps the declaration.
	var left []Reference
	sources := map[string]string{}
	for _, o := range objs {
		for _, ref := range s.referencesTo(r.view, o) {
			if ref.Decl {
				continue
			}
			src, ok := sources[ref.File]
			if !ok {
				src = s.Source(ref.File)
				sources[ref.File] = src
			}
			if !inSpans(spans, ref.File, offsetOf(src, ref.Line-1, ref.Col-1)) {
				left = append(left, ref)
			}
		}
	}
	if len(left) > 0 {
		return nil, &UsedError{Name: name, Refs: left}
	}
	c := &Change{Title: "Deleted " + name}
	if len(spans) > 1 {
		c.Title += fmt.Sprintf(" and its %d method(s)", len(spans)-1)
	}
	for _, sp := range spans {
		c.Edits = append(c.Edits, Edit{File: sp.file, Start: sp.start, End: sp.end})
	}
	return c, s.check(c)
}

// --- Move a declaration ---

// MoveDeclaration moves the top-level declaration at the cursor to target, another file of the
// same package, which is created if it does not exist. The imports the declaration needs are
// added there, and those that nothing else needed are removed here.
func (s *Snapshot) MoveDeclaration(file string, line, col int, target string) (*Change, error) {
	r, err := s.refactorAt(file, line, col)
	if err != nil {
		return nil, err
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, errors.New("name the file to move it to, for example :move store.go")
	}
	if !strings.HasSuffix(target, ".go") {
		target += ".go"
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(r.view.dir, target)
	}
	target = filepath.Clean(target)
	switch {
	case filepath.Dir(target) != r.view.dir:
		return nil, errors.New("the file must be in the directory of the package; moving between packages is not supported")
	case target == r.pf.path:
		return nil, errors.New("it is in that file already")
	case strings.HasSuffix(target, "_test.go") && !strings.HasSuffix(r.pf.path, "_test.go"):
		return nil, errors.New("a test file is not part of the package when it is built")
	}

	var decl ast.Decl
	for _, n := range r.h.path {
		if d, ok := n.(ast.Decl); ok {
			decl = d // the outermost one wins
		}
	}
	var doc *ast.CommentGroup
	what := "declaration"
	switch d := decl.(type) {
	case *ast.FuncDecl:
		doc, what = d.Doc, d.Name.Name
	case *ast.GenDecl:
		if d.Tok == token.IMPORT {
			return nil, errors.New("put the cursor on a declaration, not on an import")
		}
		doc = d.Doc
		if len(d.Specs) == 1 {
			switch sp := d.Specs[0].(type) {
			case *ast.TypeSpec:
				what = sp.Name.Name
			case *ast.ValueSpec:
				what = sp.Names[0].Name
			}
		}
	default:
		return nil, errors.New("put the cursor on a top-level declaration")
	}
	off := r.pf.tok.Offset
	textStart, textEnd := off(docStart(doc, decl.Pos())), off(decl.End())
	if le := lineEndAt(r.src, textEnd); strings.HasPrefix(strings.TrimSpace(r.src[textEnd:le]), "//") {
		textEnd = len(strings.TrimRight(r.src[:le], "\n")) // a comment on its last line goes along
	}
	text := r.src[textStart:textEnd]
	delStart, delEnd := declLines(r.src, textStart, textEnd)

	// The packages the declaration names, and the imports only it needed.
	type imp struct{ name, path string }
	var needed []imp
	inside := map[*types.PkgName]int{}
	outside := map[*types.PkgName]int{}
	for id, o := range r.view.Info.Uses {
		pn, ok := o.(*types.PkgName)
		if !ok || id.Pos() < r.f.Pos() || id.Pos() >= r.f.End() {
			continue
		}
		if id.Pos() >= decl.Pos() && id.Pos() < decl.End() {
			inside[pn]++
		} else {
			outside[pn]++
		}
	}
	c := &Change{Title: fmt.Sprintf("Moved %s to %s", what, filepath.Base(target))}
	for _, d := range r.f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.IMPORT {
			continue
		}
		var drop []*ast.ImportSpec
		for _, spec := range gd.Specs {
			is := spec.(*ast.ImportSpec)
			pn := r.view.pkgNameOf(is)
			if pn == nil || inside[pn] == 0 {
				continue
			}
			alias := ""
			if pn.Name() != pn.Imported().Name() {
				alias = pn.Name()
			}
			needed = append(needed, imp{alias, pn.Imported().Path()})
			if outside[pn] == 0 {
				drop = append(drop, is)
			}
		}
		if len(drop) == len(gd.Specs) {
			a, b := declLines(r.src, off(docStart(gd.Doc, gd.Pos())), off(gd.End()))
			c.Edits = append(c.Edits, Edit{File: r.pf.path, Start: a, End: b})
			continue
		}
		for _, is := range drop {
			a, b := wholeLines(r.src, off(docStart(is.Doc, is.Pos())), off(is.End()))
			c.Edits = append(c.Edits, Edit{File: r.pf.path, Start: a, End: b})
		}
	}
	sort.Slice(needed, func(i, j int) bool { return needed[i].path < needed[j].path })
	c.Edits = append(c.Edits, Edit{File: r.pf.path, Start: delStart, End: delEnd})

	tpf := s.parse(target, false, true)
	if tpf == nil {
		content := "package " + r.pf.name + "\n\n" + text + "\n"
		for _, im := range needed {
			content, _ = AddImport(content, im.name, im.path)
		}
		c.Create = map[string]string{target: content}
		return c, s.check(c)
	}
	if tpf.name != r.pf.name {
		return nil, fmt.Errorf("%s belongs to package %s", filepath.Base(target), tpf.name)
	}
	if len(tpf.errs) > 0 || tpf.file == nil {
		return nil, fmt.Errorf("%s has syntax errors", filepath.Base(target))
	}
	tsrc := s.Source(target)
	withImports := tsrc
	for _, im := range needed {
		local := im.name
		if local == "" {
			local = guessPkgName(im.path)
		}
		there := false
		for _, is := range tpf.file.Imports {
			p, err := strconv.Unquote(is.Path.Value)
			if err != nil || p != im.path {
				continue
			}
			there = true
			if is.Name != nil && is.Name.Name != local {
				return nil, fmt.Errorf("%s imports %q as %s", filepath.Base(target), im.path, is.Name.Name)
			}
			if is.Name == nil && im.name != "" {
				return nil, fmt.Errorf("%s imports %q without the name %s", filepath.Base(target), im.path, im.name)
			}
		}
		if !there {
			withImports, _ = AddImport(withImports, im.name, im.path)
		}
	}
	c.Edits = append(c.Edits, diffEdit(target, tsrc, withImports)...)
	sep := "\n"
	if !strings.HasSuffix(tsrc, "\n") {
		sep = "\n\n"
	}
	c.Edits = append(c.Edits, Edit{File: target, Start: len(tsrc), End: len(tsrc), New: sep + text + "\n"})
	return c, s.check(c)
}

// Applicable lists the refactorings that make sense at the cursor, by the names "fillstruct",
// "inline", "safe-delete", "move", "implement" and "extract-interface". It is a quick look, not
// a promise that they will be allowed, and it does not wait for packages that are loading.
func (s *Snapshot) Applicable(file string, line, col int) []string {
	h, err := s.at(filepath.Clean(file), line, col, false)
	if err != nil || len(h.pf.errs) > 0 || h.view.Pkg == nil {
		return nil
	}
	v := h.view
	var out []string
	for _, n := range h.path {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			continue
		}
		t := v.Info.TypeOf(cl)
		if t == nil {
			continue
		}
		st, ok := t.Underlying().(*types.Struct)
		if !ok {
			continue
		}
		keyed := true
		for _, elt := range cl.Elts {
			if _, isKV := elt.(*ast.KeyValueExpr); !isKV {
				keyed = false
			}
		}
		if keyed && len(cl.Elts) < st.NumFields() {
			out = append(out, "fillstruct")
		}
		break
	}
	obj := h.obj
	if obj == nil || obj.Pkg() != v.Pkg {
		return out
	}
	pkgLevel := obj.Parent() == v.Pkg.Scope()
	onDecl := h.ident != nil && h.ident.Pos() == obj.Pos()
	// A local name is inlined only if it is used, never changed, and its value means the same
	// where it is used: what would be refused is not offered.
	inlines := func() bool {
		_, err := s.InlineVariable(file, line, col)
		return err == nil
	}
	switch o := obj.(type) {
	case *types.Var:
		switch {
		case o.Kind() == types.LocalVar:
			if inlines() {
				out = append(out, "inline")
			}
		case pkgLevel:
			out = append(out, "safe-delete")
		}
	case *types.Const:
		if pkgLevel {
			out = append(out, "safe-delete")
		} else if inlines() {
			out = append(out, "inline")
		}
	case *types.Func:
		out = append(out, "inline", "signature", "safe-delete")
	case *types.TypeName:
		if pkgLevel && !o.IsAlias() {
			out = append(out, "safe-delete")
			if !types.IsInterface(o.Type()) {
				out = append(out, "implement", "extract-interface")
			}
		}
	}
	if onDecl && (pkgLevel || isMethodObj(obj)) {
		out = append(out, "move")
	}
	return out
}

func isMethodObj(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok {
		return false
	}
	sig, _ := fn.Type().(*types.Signature)
	return sig != nil && sig.Recv() != nil
}
