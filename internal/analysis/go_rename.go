package analysis

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path"
	"sort"
	"strings"

	"charm-ide/internal/fs"
)

// RenameResult is a proposed rename: new contents by file, and how many identifiers changed.
type RenameResult struct {
	Files map[string]string
	Count int
	Left  []string // places that may mean the same, but were not changed
}

// RenameGo renames the Go identifier at line/col (0-based, byte column) of filePath, changing
// exactly the identifiers that refer to the same declaration. If the cursor is not on oldName, the
// package-level declaration with that name is renamed.
//
// The result is type-checked again before it is returned, so a rename that would not compile, or
// that would make a name refer to something else, is refused.
func RenameGo(fsys fs.FileSystem, projectRoot string, files []string, overrides map[string]string, filePath string, line, col int, oldName, newName string) (RenameResult, error) {
	var none RenameResult
	if !token.IsIdentifier(newName) || newName == "_" {
		return none, fmt.Errorf("%q is not a valid Go identifier", newName)
	}
	sources, err := renameSources(fsys, files, overrides, filePath)
	if err != nil {
		return none, err
	}
	dir := path.Dir(filePath)
	before := checkGoModule(fsys, projectRoot, filePath, sources, dir)
	if perr := before.parseErrs[filePath]; perr != nil {
		return none, fmt.Errorf("fix the syntax error first: %v", perr)
	}

	start, err := before.identAt(filePath, line, col, oldName)
	if err != nil {
		return none, err
	}
	only := dir
	if !before.localTo(start, dir) {
		// Other packages may use it as well.
		only = ""
		before = checkGoModule(fsys, projectRoot, filePath, sources, only)
		if start, err = before.identAt(filePath, line, col, oldName); err != nil {
			return none, err
		}
	}
	targets := before.sameEntity(start)

	edits := make(map[string][]int) // file -> byte offsets of identifiers to change
	for _, u := range before.idents {
		if u.ident.Name == oldName && targets[u.decl] {
			p := before.fset.Position(u.ident.Pos())
			edits[p.Filename] = append(edits[p.Filename], p.Offset)
		}
	}
	res := RenameResult{Files: make(map[string]string)}
	renamed := make(map[string]string, len(sources))
	for fp, src := range sources {
		renamed[fp] = src
	}
	for fp, offs := range edits {
		if perr := before.parseErrs[fp]; perr != nil {
			return none, fmt.Errorf("%s has a syntax error", path.Base(fp))
		}
		offs = sortedUnique(offs)
		edits[fp] = offs
		res.Count += len(offs)
		next := replaceAt(sources[fp], offs, len(oldName), newName)
		renamed[fp] = next
		res.Files[fp] = next
	}
	if res.Count == 0 {
		return none, fmt.Errorf("no occurrences of %s found", oldName)
	}

	if err := verifyRename(fsys, projectRoot, filePath, only, before, renamed, edits, oldName, newName); err != nil {
		return none, err
	}
	return res, nil
}

// renameSources loads the Go files of filePath's module.
func renameSources(fsys fs.FileSystem, files []string, overrides map[string]string, filePath string) (map[string]string, error) {
	_, modRoot := findGoModModule(fsys, path.Dir(filePath))
	if modRoot == "" {
		modRoot = path.Dir(filePath)
	}
	out := make(map[string]string)
	add := func(fp string) error {
		if _, done := out[fp]; done || DetectLang(fp) != LangGo {
			return nil
		}
		src, ok := overrides[fp]
		if !ok {
			var err error
			if src, err = fsys.ReadFile(fp); err != nil {
				return err
			}
		}
		out[fp] = strings.ReplaceAll(src, "\r\n", "\n")
		return nil
	}
	for _, fp := range files {
		if fp == filePath || strings.HasPrefix(fp, strings.TrimSuffix(modRoot, "/")+"/") {
			if err := add(fp); err != nil {
				return nil, err
			}
		}
	}
	return out, add(filePath)
}

// goModuleCheck is the type information of every package of a module.
type goModuleCheck struct {
	fset      *token.FileSet
	idents    []goIdentUse
	parseErrs map[string]error
	typeErrs  []types.Error
	// links joins declarations that must share a name: an embedded field and its type, or a
	// method and the interface methods it implements.
	links   map[token.Pos][]token.Pos
	methods map[string][]*types.Func
	ifaces  map[string][]*types.Func
}

type goIdentUse struct {
	ident *ast.Ident
	decl  token.Pos // position of the declaration it refers to
	obj   types.Object
}

// moduleImporter type-checks packages of the module from sources, with function bodies.
type moduleImporter struct {
	*packageTypeImporter
	check   *goModuleCheck
	dirs    map[string][]goSource
	done    map[string]*types.Package
	running map[string]bool
}

func (m *moduleImporter) Import(importPath string) (*types.Package, error) {
	if m.isWorkspacePath(importPath) {
		dir := path.Join(m.modRoot, strings.TrimPrefix(strings.TrimPrefix(importPath, m.modPath), "/"))
		if pkg := m.checkDir(dir, importPath); pkg != nil {
			return pkg, nil
		}
		if len(m.dirs[dir]) > 0 {
			return nil, fmt.Errorf("could not import %s", importPath)
		}
	}
	return m.packageTypeImporter.Import(importPath)
}

func (m *moduleImporter) config() *types.Config {
	return &types.Config{Importer: m, FakeImportC: true, Error: func(err error) {
		if te, ok := err.(types.Error); ok {
			m.check.typeErrs = append(m.check.typeErrs, te)
		}
	}}
}

// checkDir checks the non-test files of dir once, and its tests after them.
func (m *moduleImporter) checkDir(dir, importPath string) *types.Package {
	if pkg, ok := m.done[dir]; ok {
		return pkg
	}
	if m.running[dir] {
		return nil
	}
	m.running[dir] = true
	byPkg := make(map[string][]*ast.File)
	for _, s := range m.dirs[dir] {
		if !s.test {
			byPkg[s.file.Name.Name] = append(byPkg[s.file.Name.Name], s.file)
		}
	}
	var main *types.Package
	best := 0
	for _, name := range sortedKeys(byPkg) {
		pkg := m.run(importPath, byPkg[name])
		if n := len(byPkg[name]); n > best {
			main, best = pkg, n
		}
	}
	m.done[dir] = main
	return main
}

// checkTests checks dir's test files: in-package ones together with the package's own files.
func (m *moduleImporter) checkTests(dir, importPath string) {
	byPkg := make(map[string][]*ast.File)
	tests := make(map[string]bool)
	for _, s := range m.dirs[dir] {
		name := s.file.Name.Name
		byPkg[name] = append(byPkg[name], s.file)
		tests[name] = tests[name] || s.test
	}
	for _, name := range sortedKeys(byPkg) {
		if !tests[name] {
			continue
		}
		p := importPath
		if strings.HasSuffix(name, "_test") {
			p += "_test"
		}
		m.run(p, byPkg[name])
	}
}

func (m *moduleImporter) run(importPath string, asts []*ast.File) *types.Package {
	info := &types.Info{
		Defs: make(map[*ast.Ident]types.Object),
		Uses: make(map[*ast.Ident]types.Object),
	}
	pkg, _ := m.config().Check(importPath, m.check.fset, asts, info)
	c := m.check
	// Objects of other modules have positions in another file set, which must not be mistaken for ours.
	ours := func(obj types.Object) token.Pos {
		if p := obj.Pkg(); p == nil || (p != pkg && !m.isWorkspacePath(p.Path())) {
			return token.NoPos
		}
		return obj.Pos()
	}
	for id, obj := range info.Uses {
		c.idents = append(c.idents, goIdentUse{id, ours(obj), obj})
	}
	for id, obj := range info.Defs {
		if obj == nil {
			// The symbolic variable of a type switch; its per-clause objects share this position.
			c.idents = append(c.idents, goIdentUse{id, id.Pos(), nil})
			continue
		}
		c.idents = append(c.idents, goIdentUse{id, obj.Pos(), obj})
		if v, ok := obj.(*types.Var); ok && v.Embedded() {
			if tn, ok := info.Uses[id].(*types.TypeName); ok {
				c.link(v.Pos(), ours(tn))
			}
		}
		if fn, ok := obj.(*types.Func); ok {
			if recv := fn.Signature().Recv(); recv != nil {
				if types.IsInterface(recv.Type()) {
					c.ifaces[fn.Name()] = append(c.ifaces[fn.Name()], fn)
				} else {
					c.methods[fn.Name()] = append(c.methods[fn.Name()], fn)
				}
			}
		}
	}
	return pkg
}

func (c *goModuleCheck) link(x, y token.Pos) {
	if x != y && x.IsValid() && y.IsValid() {
		c.links[x] = append(c.links[x], y)
		c.links[y] = append(c.links[y], x)
	}
}

// linkMethods joins methods called name with the module's interface methods they implement.
func (c *goModuleCheck) linkMethods(name string) {
	impls := append(append([]*types.Func(nil), c.methods[name]...), c.ifaces[name]...)
	for _, im := range c.ifaces[name] {
		iface, ok := im.Signature().Recv().Type().Underlying().(*types.Interface)
		if !ok {
			continue
		}
		for _, fn := range impls {
			t := fn.Signature().Recv().Type()
			if types.Implements(t, iface) || (!types.IsInterface(t) && types.Implements(types.NewPointer(t), iface)) || sameMethodSet(t, iface) {
				c.link(im.Pos(), fn.Pos())
			}
		}
	}
}

// sameMethodSet is a fallback for types seen through different type-checking passes (a package
// and its test variant), where identical types are distinct objects: it compares method names.
func sameMethodSet(t types.Type, iface *types.Interface) bool {
	ms := types.NewMethodSet(t)
	if _, isPtr := t.(*types.Pointer); !isPtr && !types.IsInterface(t) {
		ms = types.NewMethodSet(types.NewPointer(t))
	}
	for i := range iface.NumMethods() {
		m := iface.Method(i)
		sel := ms.Lookup(m.Pkg(), m.Name())
		if sel == nil {
			return false
		}
		q := func(p *types.Package) string { return p.Path() }
		if types.TypeString(sel.Type(), q) != types.TypeString(m.Type(), q) {
			return false
		}
	}
	return iface.NumMethods() > 0
}

// sameEntity returns the declarations that must be renamed together with the one at pos.
func (c *goModuleCheck) sameEntity(u goIdentUse) map[token.Pos]bool {
	c.linkMethods(u.ident.Name)
	set := map[token.Pos]bool{u.decl: true}
	work := []token.Pos{u.decl}
	for len(work) > 0 {
		p := work[0]
		work = work[1:]
		for _, q := range c.links[p] {
			if !set[q] {
				set[q] = true
				work = append(work, q)
			}
		}
	}
	return set
}

// identAt finds the identifier under the cursor, or failing that, the package-level declaration
// of name in the file's package.
func (c *goModuleCheck) identAt(filePath string, line, col int, name string) (goIdentUse, error) {
	var found *goIdentUse
	for i, u := range c.idents {
		if u.ident.Name != name {
			continue
		}
		p := c.fset.Position(u.ident.Pos())
		if p.Filename == filePath && p.Line == line+1 && p.Column-1 <= col && col <= p.Column-1+len(name) {
			found = &c.idents[i]
			break
		}
	}
	if found == nil {
		for i, u := range c.idents {
			if u.ident.Name == name && u.obj != nil && u.obj.Pkg() != nil && u.obj.Parent() == u.obj.Pkg().Scope() &&
				u.decl == u.ident.Pos() && path.Dir(c.fset.Position(u.decl).Filename) == path.Dir(filePath) {
				found = &c.idents[i]
				break
			}
		}
	}
	switch {
	case found == nil:
		return goIdentUse{}, fmt.Errorf("cannot tell what %s refers to here (fix type errors first?)", name)
	case found.obj == nil && !c.isSwitchVar(*found):
		return goIdentUse{}, fmt.Errorf("renaming package %s is not supported", name)
	}
	if found.obj == nil {
		return *found, nil
	}
	if pn, ok := found.obj.(*types.PkgName); ok {
		// Without an explicit alias there is no declaration in the source to rename.
		if pn.Name() == pn.Imported().Name() {
			return goIdentUse{}, fmt.Errorf("%s is an imported package; renaming packages is not supported", name)
		}
		return *found, nil
	}
	if found.obj.Pkg() == nil {
		return goIdentUse{}, fmt.Errorf("%s is predeclared by Go", name)
	}
	if !c.ownsDecl(*found) {
		return goIdentUse{}, fmt.Errorf("%s is declared outside this project", name)
	}
	return *found, nil
}

func (c *goModuleCheck) isSwitchVar(u goIdentUse) bool {
	for _, o := range c.idents {
		if o.obj != nil && o.decl == u.decl {
			return true
		}
	}
	return false
}

// ownsDecl reports whether the declaration is an identifier in the checked sources.
func (c *goModuleCheck) ownsDecl(u goIdentUse) bool {
	for _, o := range c.idents {
		if u.decl.IsValid() && o.ident.Pos() == u.decl {
			return true
		}
	}
	return false
}

// localTo reports whether nothing outside dir can refer to the declaration.
func (c *goModuleCheck) localTo(u goIdentUse, dir string) bool {
	return !token.IsExported(u.ident.Name) && path.Dir(c.fset.Position(u.decl).Filename) == dir
}

// checkGoModule type-checks the module's packages, or just the one in directory only (and what it imports).
func checkGoModule(fsys fs.FileSystem, projectRoot, filePath string, sources map[string]string, only string) *goModuleCheck {
	c := &goModuleCheck{
		fset:      token.NewFileSet(),
		parseErrs: make(map[string]error),
		links:     make(map[token.Pos][]token.Pos),
		methods:   make(map[string][]*types.Func),
		ifaces:    make(map[string][]*types.Func),
	}
	m := &moduleImporter{
		packageTypeImporter: newPackageImporter(fsys, projectRoot, path.Dir(filePath), true),
		check:               c,
		dirs:                make(map[string][]goSource),
		done:                make(map[string]*types.Package),
		running:             make(map[string]bool),
	}
	for _, fp := range sortedKeys(sources) {
		if fp != filePath && !goFileMatchesBuild(fp, sources[fp]) {
			continue
		}
		f, err := parser.ParseFile(c.fset, fp, sources[fp], parser.SkipObjectResolution)
		if err != nil {
			c.parseErrs[fp] = err
		}
		if f != nil && f.Name != nil {
			m.dirs[path.Dir(fp)] = append(m.dirs[path.Dir(fp)], goSource{fp, f, strings.HasSuffix(fp, "_test.go")})
		}
	}
	importPathOf := func(dir string) string {
		if m.modRoot == "" || m.modPath == "" {
			return dir
		}
		return path.Join(m.modPath, strings.TrimPrefix(strings.TrimPrefix(dir, m.modRoot), "/"))
	}
	dirs := sortedKeys(m.dirs)
	if only != "" {
		dirs = []string{only}
	}
	for _, dir := range dirs {
		m.checkDir(dir, importPathOf(dir))
	}
	for _, dir := range dirs {
		m.checkTests(dir, importPathOf(dir))
	}
	return c
}

// verifyRename type-checks the renamed sources and makes sure that no new errors appeared and
// that exactly the renamed identifiers refer to the renamed declaration.
func verifyRename(fsys fs.FileSystem, projectRoot, filePath, only string, before *goModuleCheck, renamed map[string]string, edits map[string][]int, oldName, newName string) error {
	after := checkGoModule(fsys, projectRoot, filePath, renamed, only)
	seen := make(map[string]int)
	key := func(te types.Error, fset *token.FileSet) string {
		p := fset.Position(te.Pos)
		return fmt.Sprintf("%s:%d:%s", p.Filename, p.Line, strings.ReplaceAll(te.Msg, oldName, newName))
	}
	for _, te := range before.typeErrs {
		seen[key(te, before.fset)]++
	}
	for _, te := range after.typeErrs {
		k := key(te, after.fset)
		if seen[k] > 0 {
			seen[k]--
			continue
		}
		p := after.fset.Position(te.Pos)
		return fmt.Errorf("would break %s:%d: %s", path.Base(p.Filename), p.Line, te.Msg)
	}

	// Offsets move by the length difference for every earlier edit in the same file.
	shifted := make(map[string]map[int]bool)
	delta := len(newName) - len(oldName)
	for fp, offs := range edits {
		shifted[fp] = make(map[int]bool)
		for i, off := range offs {
			shifted[fp][off+i*delta] = true
		}
	}
	at := func(u goIdentUse) (token.Position, bool) {
		p := after.fset.Position(u.ident.Pos())
		return p, shifted[p.Filename][p.Offset]
	}
	decls := make(map[token.Pos]bool)
	for _, u := range after.idents {
		if u.ident.Name == newName && u.ident.Pos() == u.decl {
			if _, ok := at(u); ok {
				decls[u.decl] = true
			}
		}
	}
	for _, u := range after.idents {
		if u.ident.Name != newName {
			continue
		}
		if p, wasRenamed := at(u); wasRenamed != decls[u.decl] {
			return fmt.Errorf("%s would conflict with another %s at %s:%d", oldName, newName, path.Base(p.Filename), p.Line)
		}
	}
	return nil
}

func sortedUnique(v []int) []int {
	sort.Ints(v)
	out := v[:0]
	for i, x := range v {
		if i == 0 || x != out[len(out)-1] {
			out = append(out, x)
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// replaceAt replaces n bytes at each of the sorted offsets with s.
func replaceAt(src string, offs []int, n int, s string) string {
	var b strings.Builder
	last := 0
	for _, off := range offs {
		b.WriteString(src[last:off])
		b.WriteString(s)
		last = off + n
	}
	b.WriteString(src[last:])
	return b.String()
}
