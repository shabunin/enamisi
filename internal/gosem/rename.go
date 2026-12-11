package gosem

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"
)

// Rename gives a new name to what the name at the cursor refers to, wherever it is used in the
// project, and to what must keep the same name: the implementations of an interface method, the
// fields that embed a type. If the cursor is not on oldName, the package-level declaration of
// that name is renamed.
//
// The result is type-checked: a rename after which the program would not compile, or would make
// a name refer to something else, is refused.
func (s *Snapshot) Rename(file string, line, col int, oldName, newName string) (*Change, error) {
	if !token.IsIdentifier(newName) || newName == "_" {
		return nil, fmt.Errorf("%q is not a valid Go identifier", newName)
	}
	h, err := s.at(filepath.Clean(file), line, col, true)
	if err != nil {
		return nil, err
	}
	if len(h.pf.errs) > 0 {
		return nil, fmt.Errorf("fix the syntax error first: %v", h.pf.errs[0])
	}
	obj := h.obj
	if h.ident == nil || h.ident.Name != oldName {
		h.ident = nil
		if obj = h.view.Pkg.Scope().Lookup(oldName); obj == nil {
			return nil, fmt.Errorf("cannot tell what %s refers to here", oldName)
		}
	}
	if err := renameable(h, obj, oldName); err != nil {
		return nil, err
	}
	ent, ok := s.entityOf(h.view, obj)
	if !ok || !s.inProject(ent) {
		return nil, fmt.Errorf("%s is declared outside this project", oldName)
	}

	// A name that becomes exported may turn up in other packages.
	ent.wide = ent.wide || !ent.local && token.IsExported(newName)

	c := &Change{Title: fmt.Sprintf("Renamed %s to %s", oldName, newName)}
	found := s.occurrences(ent)
	for fp, offs := range found {
		src := s.Source(fp)
		for _, off := range offs {
			if !strings.HasPrefix(src[min(off, len(src)):], oldName) {
				return nil, fmt.Errorf("%s is generated from another file", filepath.Base(fp))
			}
			c.Edits = append(c.Edits, Edit{File: fp, Start: off, End: off + len(oldName), New: newName})
			c.Count++
		}
	}
	if c.Count == 0 {
		return nil, fmt.Errorf("no occurrences of %s found", oldName)
	}
	if !ent.local {
		c.Edits = append(c.Edits, s.docEdits(ent, newName)...)
		c.Notes = s.unbuiltMentions(ent)
	}
	if err := s.verifyRename(ent, c, found, newName); err != nil {
		return nil, err
	}
	// The assembly of the package names it too, and is linked by that name.
	if !ent.local {
		if uses := s.asmUsesOf(obj, newName); len(uses) > 0 {
			return nil, fmt.Errorf("%s already names %s on line %d", filepath.Base(uses[0].File), newName, uses[0].Line)
		}
		for _, u := range s.asmUses(obj) {
			c.Edits = append(c.Edits, Edit{File: u.File, Start: u.start, End: u.end, New: newName})
			c.Count++
		}
		if fn, ok := obj.(*types.Func); ok {
			c.Edits = append(c.Edits, s.asmSignatureEdits(fn, newName)...)
		}
	}
	// What is found out at run time is not checked by the compiler.
	if len(ent.outside) > 0 {
		c.Notes = append(c.Notes, fmt.Sprintf("%s, which it does not implement any more", ent.outside[0]))
	}
	return c, nil
}

// renameable says why obj, which the cursor is on, cannot be renamed.
func renameable(h *hit, obj types.Object, name string) error {
	switch o := obj.(type) {
	case nil:
		if f := h.view.syntax[h.pf.path]; f != nil && f.Name == h.ident {
			return fmt.Errorf("renaming package %s is not supported", name)
		}
		return fmt.Errorf("cannot tell what %s refers to here (fix type errors first?)", name)
	case *types.PkgName:
		// Without a name of its own there is no declaration in the source to rename.
		if o.Name() == o.Imported().Name() {
			return fmt.Errorf("%s is an imported package; renaming packages is not supported", name)
		}
	case *types.Func:
		if !isMethodObj(o) && (name == "init" || name == "main" && o.Pkg().Name() == "main") {
			return errors.New("the program starts there")
		}
	}
	if obj.Pkg() == nil {
		return fmt.Errorf("%s is predeclared by Go", name)
	}
	return nil
}

// docEdits renames the entity where its own documentation speaks of it: in the first word, in
// [brackets] and `quotes`, and everywhere if the name is capitalized.
func (s *Snapshot) docEdits(ent *entity, newName string) []Edit {
	var out []Edit
	for fp, groups := range s.docComments(ent) {
		for _, g := range groups {
			for i, c := range g.List {
				base := s.e.fset.Position(c.Pos()).Offset
				for _, at := range wordsAt(c.Text, ent.name) {
					before, after := c.Text[:at], c.Text[at+len(ent.name):]
					first := i == 0 && strings.Trim(before, "/* \t") == ""
					quoted := (strings.HasSuffix(before, "[") && strings.HasPrefix(after, "]")) ||
						(strings.HasSuffix(before, "`") && strings.HasPrefix(after, "`"))
					if first || quoted || token.IsExported(ent.name) {
						out = append(out, Edit{File: fp, Start: base + at, End: base + at + len(ent.name), New: newName})
					}
				}
			}
		}
	}
	return out
}

// verifyRename makes sure that the change breaks nothing, and that afterwards exactly the names
// that were changed refer to the renamed declarations.
func (s *Snapshot) verifyRename(ent *entity, c *Change, found map[string][]int, newName string) error {
	next, err := s.checkAlso(c, s.dependentDirs(ent), func(msg string) string { return replaceWord(msg, ent.name, newName) })
	if err != nil {
		return err
	}
	byFile := map[string][]Edit{}
	for _, ed := range c.Edits {
		byFile[ed.File] = append(byFile[ed.File], ed)
	}
	for _, edits := range byFile {
		sort.Slice(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	}
	shifted := func(k objKey) objKey {
		off := k.off
		for _, ed := range byFile[k.file] {
			if ed.End > k.off {
				break
			}
			off += len(ed.New) - (ed.End - ed.Start)
		}
		return objKey{k.file, off}
	}
	keys := map[objKey]bool{}
	for k := range ent.keys {
		keys[shifted(k)] = true
	}
	want := map[objKey]bool{}
	for fp, offs := range found {
		for _, off := range offs {
			want[shifted(objKey{fp, off})] = true
		}
	}

	var views []*View
	if ent.local {
		for fp := range found {
			v, _, err := next.fileView(fp, true)
			if err != nil {
				return err
			}
			views = append(views, v)
		}
	} else {
		dirs := map[string]bool{}
		for _, d := range ent.dirs {
			dirs[d] = true
		}
		if ent.wide {
			for _, d := range next.e.workspaceDirs() {
				if next.dirMentions(d, newName) {
					dirs[d] = true
				}
			}
		}
		for d := range dirs {
			views = append(views, next.packageViews(d, true)...)
		}
	}
	got := map[objKey]bool{}
	var refs []Reference
	for _, v := range views {
		v.collect(newName, keys, &lineCache{s: next}, got, &refs)
	}
	conflict := func(k objKey) error {
		src := next.Source(k.file)
		return fmt.Errorf("%s would conflict with another %s at %s:%d", ent.name, newName, filepath.Base(k.file), strings.Count(src[:min(k.off, len(src))], "\n")+1)
	}
	for k := range want {
		if !got[k] {
			return conflict(k)
		}
	}
	for k := range got {
		if !want[k] {
			return conflict(k)
		}
	}
	return nil
}

// dependentDirs returns the directories whose packages a change to the entity could break.
func (s *Snapshot) dependentDirs(ent *entity) []string {
	if ent.wide {
		return s.e.workspaceDirs()
	}
	return ent.dirs
}

// declOf finds the function type of the function or interface method declared at key.
func (v *View) declOf(key objKey) (*ast.FuncType, *ast.File) {
	f := v.syntax[key.file]
	if f == nil || !v.bodies[key.file] {
		return nil, nil
	}
	is := func(id *ast.Ident) bool {
		k, ok := v.e.keyOf(id.Pos())
		return ok && k == key
	}
	var found *ast.FuncType
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if is(n.Name) {
				found = n.Type
			}
		case *ast.Field:
			if ft, ok := n.Type.(*ast.FuncType); ok && len(n.Names) == 1 && is(n.Names[0]) {
				found = ft
			}
		}
		return found == nil
	})
	return found, f
}
