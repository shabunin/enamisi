package gosem

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"sort"
	"strings"
)

// entity is a declaration together with those that must keep the same name and signature: a
// method with the interface methods it implements and their other implementations, a type with
// the fields that embed it.
type entity struct {
	name  string
	view  *View // the view the declaration was found in
	keys  map[objKey]bool
	local bool     // nothing outside of the file can refer to it
	wide  bool     // other packages may depend on it
	dirs  []string // the directories to look for uses in, unless it is local
	// outside names the interfaces of other modules that the methods implement.
	outside []string
}

// entityOf returns the declarations that belong together with obj, which view sees.
func (s *Snapshot) entityOf(view *View, obj types.Object) (*entity, bool) {
	key, ok := s.e.keyOf(obj.Pos())
	if !ok {
		return nil, false
	}
	ent := &entity{name: obj.Name(), view: view, keys: map[objKey]bool{key: true}}
	if isLocal(obj) {
		ent.local = true
		return ent, true
	}
	ent.wide = obj.Exported()
	ent.dirs = s.searchDirs(obj)

	var links map[objKey][]objKey
	switch o := obj.(type) {
	case *types.Func:
		if isMethodObj(o) {
			links, ent.outside = s.methodLinks(o, ent)
		}
	case *types.TypeName:
		links = s.embeddingLinks(ent)
	case *types.Var:
		if o.Embedded() {
			links = s.embeddingLinks(ent)
		}
	}
	for work := []objKey{key}; len(work) > 0; {
		k := work[0]
		work = work[1:]
		for _, l := range links[k] {
			if !ent.keys[l] {
				ent.keys[l] = true
				work = append(work, l)
			}
		}
	}
	return ent, true
}

// views returns the views in which the entity may be used.
func (s *Snapshot) entityViews(ent *entity) []*View {
	if ent.local {
		return []*View{ent.view}
	}
	var out []*View
	for _, dir := range ent.dirs {
		out = append(out, s.packageViews(dir, true)...)
	}
	return out
}

// occurrences returns where the names of the entity stand, by file, in order.
func (s *Snapshot) occurrences(ent *entity) map[string][]int {
	seen := map[objKey]bool{}
	var refs []Reference
	lc := &lineCache{s: s}
	for _, v := range s.entityViews(ent) {
		v.collect(ent.name, ent.keys, lc, seen, &refs)
	}
	out := map[string][]int{}
	for k := range seen {
		out[k.file] = append(out[k.file], k.off)
	}
	for _, offs := range out {
		sort.Ints(offs)
	}
	return out
}

func linkKeys(links map[objKey][]objKey, a, b objKey) {
	if a != b {
		links[a] = append(links[a], b)
		links[b] = append(links[b], a)
	}
}

// embeddingLinks joins types with the fields that embed them, which are named after them.
func (s *Snapshot) embeddingLinks(ent *entity) map[objKey][]objKey {
	links := map[objKey][]objKey{}
	for _, v := range s.entityViews(ent) {
		for id, obj := range v.Info.Defs {
			field, ok := obj.(*types.Var)
			if !ok || id.Name != ent.name || !field.Embedded() {
				continue
			}
			tn, ok := v.Info.Uses[id].(*types.TypeName)
			if !ok {
				continue
			}
			a, okA := s.e.keyOf(field.Pos())
			b, okB := s.e.keyOf(tn.Pos())
			if okA && okB {
				linkKeys(links, a, b)
			}
		}
	}
	return links
}

// methodLinks joins the methods called like fn with the interface methods they implement. It
// also names the interfaces of other modules that fn itself helps to implement.
func (s *Snapshot) methodLinks(fn *types.Func, ent *entity) (links map[objKey][]objKey, outside []string) {
	e := s.e
	name := fn.Name()
	links = map[objKey][]objKey{}

	type concrete struct {
		t   types.Type
		key objKey
	}
	type abstract struct {
		iface *types.Interface
		key   objKey
	}
	var types_ []concrete
	var ifaces []abstract
	seenType, seenIface := map[objKey]bool{}, map[*types.Interface]bool{}
	addIface := func(iface *types.Interface) {
		if iface == nil || seenIface[iface] {
			return
		}
		seenIface[iface] = true
		for m := range iface.Methods() {
			if m.Name() != name {
				continue
			}
			if key, ok := e.keyOf(m.Pos()); ok {
				ifaces = append(ifaces, abstract{iface, key})
			}
		}
	}
	addType := func(tn *types.TypeName) {
		k, ok := e.keyOf(tn.Pos())
		if !ok || tn.IsAlias() || seenType[k] {
			return
		}
		seenType[k] = true
		named, ok := tn.Type().(*types.Named)
		if !ok {
			return
		}
		if iface, ok := named.Underlying().(*types.Interface); ok {
			addIface(iface)
			return
		}
		ptr := types.NewPointer(named)
		m, _, _ := types.LookupFieldOrMethod(ptr, true, tn.Pkg(), name)
		if m, ok := m.(*types.Func); ok {
			if key, ok := e.keyOf(m.Pos()); ok {
				types_ = append(types_, concrete{ptr, key})
			}
		}
	}
	for _, v := range s.entityViews(ent) {
		for id, obj := range v.Info.Defs {
			switch o := obj.(type) {
			case *types.TypeName:
				addType(o)
			case *types.Func:
				// Interfaces without a name of their own are seen by their methods.
				if id.Name == name {
					if sig, _ := o.Type().(*types.Signature); sig != nil && sig.Recv() != nil {
						iface, _ := sig.Recv().Type().Underlying().(*types.Interface)
						addIface(iface)
					}
				}
			}
		}
	}
	if ent.wide {
		// A type elsewhere may have the method without mentioning it, by embedding.
		for _, d := range s.workspaceDecls() {
			scope := d.types.Scope()
			for _, n := range scope.Names() {
				if tn, ok := scope.Lookup(n).(*types.TypeName); ok {
					addType(tn)
				}
			}
		}
	}
	for _, im := range ifaces {
		for _, t := range types_ {
			if satisfies(t.t, im.iface) {
				linkKeys(links, im.key, t.key)
			}
		}
		for _, other := range ifaces {
			if other.key != im.key && satisfies(other.iface, im.iface) {
				linkKeys(links, im.key, other.key)
			}
		}
	}

	recv := fn.Signature().Recv().Type()
	if types.IsInterface(recv) {
		return links, nil
	}
	if _, isPtr := recv.(*types.Pointer); !isPtr {
		recv = types.NewPointer(recv)
	}
	e.mu.Lock()
	var pkgs []*types.Package
	for _, d := range e.decls {
		if d.external && d.types != nil {
			pkgs = append(pkgs, d.types)
		}
	}
	e.mu.Unlock()
	found := map[string]bool{}
	for _, p := range append(pkgs, nil) {
		scope := types.Universe
		if p != nil {
			scope = p.Scope()
		}
		for _, n := range scope.Names() {
			tn, ok := scope.Lookup(n).(*types.TypeName)
			if !ok || (p != nil && !tn.Exported()) {
				continue
			}
			if named, ok := tn.Type().(*types.Named); !ok || named.TypeParams().Len() > 0 {
				continue
			}
			iface, ok := tn.Type().Underlying().(*types.Interface)
			if !ok || !iface.IsMethodSet() {
				continue
			}
			has := false
			for m := range iface.Methods() {
				has = has || m.Name() == name
			}
			if has && satisfies(recv, iface) {
				label := tn.Name()
				if p != nil {
					label = p.Name() + "." + label
				}
				found[label] = true
			}
		}
	}
	for label := range found {
		outside = append(outside, label)
	}
	sort.Slice(outside, func(i, j int) bool {
		if len(outside[i]) != len(outside[j]) {
			return len(outside[i]) < len(outside[j])
		}
		return outside[i] < outside[j]
	})
	return links, outside
}

// satisfies reports whether t has the methods of iface. Unlike types.Implements it recognizes
// types of one package seen through different passes of the type checker, which are distinct
// objects, by how they are written.
func satisfies(t types.Type, iface *types.Interface) bool {
	if iface.NumMethods() == 0 {
		return false
	}
	if types.Implements(t, iface) {
		return true
	}
	ms := types.NewMethodSet(t)
	for m := range iface.Methods() {
		sel := ms.Lookup(m.Pkg(), m.Name())
		if sel == nil {
			return false
		}
		have, _ := sel.Type().(*types.Signature)
		want, _ := m.Type().(*types.Signature)
		if have == nil || want == nil || signatureKey(have) != signatureKey(want) {
			return false
		}
	}
	return true
}

func fullName(p *types.Package) string { return p.Path() }

// signatureKey writes the types of a signature, without the names of its parameters.
func signatureKey(sig *types.Signature) string {
	var b strings.Builder
	write := func(t *types.Tuple) {
		for v := range t.Variables() {
			b.WriteString(types.TypeString(v.Type(), fullName))
			b.WriteByte(',')
		}
	}
	write(sig.Params())
	b.WriteByte(')')
	write(sig.Results())
	if sig.Variadic() {
		b.WriteString("...")
	}
	return b.String()
}

// inProject reports whether every declaration of the entity is in the project, where it can be
// changed.
func (s *Snapshot) inProject(ent *entity) bool {
	for k := range ent.keys {
		if !under(k.file, s.e.root) || s.e.isExternal(filepath.Dir(k.file)) {
			return false
		}
	}
	return true
}

// unbuiltMentions names the files in the directories of the entity that mention it but are not
// built on this platform, so that nothing is known about them.
func (s *Snapshot) unbuiltMentions(ent *entity) []string {
	var out []string
	for _, dir := range ent.dirs {
		list := s.listDir(dir, true)
		if list == nil {
			continue
		}
		for _, pf := range list.files {
			if !pf.match && len(wordsAt(string(pf.src), ent.name)) > 0 {
				out = append(out, filepath.Base(pf.path)+" (not built on this platform)")
			}
		}
	}
	return out
}

// wordsAt returns the offsets at which word stands on its own in text.
func wordsAt(text, word string) []int {
	var out []int
	for at := 0; ; {
		i := strings.Index(text[at:], word)
		if i < 0 {
			return out
		}
		start, end := at+i, at+i+len(word)
		at = end
		if start > 0 && isWordByte(text[start-1]) || end < len(text) && isWordByte(text[end]) {
			continue
		}
		out = append(out, start)
	}
}

func isWordByte(c byte) bool {
	return c == '_' || c >= 0x80 || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// replaceWord replaces old with new in text where it stands on its own.
func replaceWord(text, old, new string) string {
	var b strings.Builder
	last := 0
	for _, at := range wordsAt(text, old) {
		b.WriteString(text[last:at])
		b.WriteString(new)
		last = at + len(old)
	}
	return b.String() + text[last:]
}

// docComments returns the documentation comments of the declarations of the entity, with the
// files they are in.
func (s *Snapshot) docComments(ent *entity) map[string][]*ast.CommentGroup {
	out := map[string][]*ast.CommentGroup{}
	seen := map[*ast.CommentGroup]bool{}
	for _, v := range s.entityViews(ent) {
		for path, f := range v.syntax {
			if !v.bodies[path] {
				continue
			}
			add := func(id *ast.Ident, doc *ast.CommentGroup) {
				if doc == nil || seen[doc] || id.Name != ent.name {
					return
				}
				if k, ok := s.e.keyOf(id.Pos()); ok && ent.keys[k] {
					seen[doc] = true
					out[path] = append(out[path], doc)
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncDecl:
					add(n.Name, n.Doc)
				case *ast.Field:
					for _, id := range n.Names {
						add(id, n.Doc)
					}
				case *ast.GenDecl:
					for _, spec := range n.Specs {
						switch spec := spec.(type) {
						case *ast.TypeSpec:
							add(spec.Name, spec.Doc)
							if len(n.Specs) == 1 {
								add(spec.Name, n.Doc)
							}
						case *ast.ValueSpec:
							for _, id := range spec.Names {
								add(id, spec.Doc)
								if len(n.Specs) == 1 {
									add(id, n.Doc)
								}
							}
						}
					}
				}
				return true
			})
		}
	}
	return out
}
