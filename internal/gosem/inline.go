package gosem

import (
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inline"
)

func init() {
	// A variable for an argument is better than no inlining.
	_ = inline.Analyzer.Flags.Set("allow_binding_decl", "true")
}

// inlineMark tells the analyzer which function to inline.
const inlineMark = "//go:fix inline\n"

// Inline replaces what the cursor is on with what it stands for: a local variable or constant with
// its value, a call with the body of the function. On the declaration of a function, all calls are
// replaced, and the declaration is removed if nothing else uses it.
func (s *Snapshot) Inline(file string, line, col int) (*Change, error) {
	r, err := s.refactorAt(file, line, col)
	if err != nil {
		return nil, err
	}
	fn, ok := r.h.obj.(*types.Func)
	if !ok {
		return s.InlineVariable(file, line, col)
	}
	fn = fn.Origin()
	key, ok := s.e.keyOf(fn.Pos())
	if !ok || !under(key.file, s.e.root) || s.e.isExternal(filepath.Dir(key.file)) {
		return nil, fmt.Errorf("%s is declared outside this project", fn.Name())
	}
	in := &inliner{s: s, e: s.e, fn: fn, key: key, files: map[string]string{}}
	if r.h.ident != nil && r.h.ident.Pos() == fn.Pos() {
		return in.all()
	}
	return in.one(r)
}

// inliner replaces the calls of a function.
type inliner struct {
	s     *Snapshot // the project as it is
	e     *Engine
	fn    *types.Func
	key   objKey            // where the function is declared in s
	files map[string]string // the new content of files
}

// now returns the project with what has been done so far.
func (in *inliner) now() *Snapshot { return in.with("", "") }

func (in *inliner) with(file, content string) *Snapshot {
	ov := map[string]string{}
	for p, o := range in.s.ov {
		ov[p] = o.src
	}
	for p, c := range in.files {
		ov[p] = c
	}
	if file != "" {
		ov[file] = content
	}
	return in.e.Snapshot(ov)
}

// decl finds the declaration of the function in the project as it is now. It stays the only one of
// its name and receiver in its file.
func (in *inliner) decl(s *Snapshot) (*ast.FuncDecl, error) {
	v, pf, err := s.fileView(in.key.file, true)
	if err != nil {
		return nil, err
	}
	for _, d := range v.syntax[pf.path].Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != in.fn.Name() {
			continue
		}
		fn, ok := v.Info.Defs[fd.Name].(*types.Func)
		if ok && fn.FullName() == in.fn.FullName() {
			if fd.Body == nil {
				return nil, fmt.Errorf("%s has no body", fd.Name.Name)
			}
			return fd, nil
		}
	}
	return nil, fmt.Errorf("%s is a method of an interface: what it does depends on the value", in.fn.Name())
}

// fixes returns what inlining does to each call in the packages in dirs, by where the call begins.
// problem is why some calls cannot be inlined.
func (in *inliner) fixes(dirs []string) (found []Diagnostic, problem string, err error) {
	s := in.now()
	fd, err := in.decl(s)
	if err != nil {
		return nil, "", err
	}
	src := s.Source(in.key.file)
	at := s.e.fset.Position(fd.Pos()).Offset
	if at != lineStartAt(src, at) {
		return nil, "", errors.New("the declaration does not begin on a line of its own")
	}
	marked := in.with(in.key.file, src[:at]+inlineMark+src[at:])
	back := func(off int) int {
		if off > at {
			return off - len(inlineMark)
		}
		return off
	}
	home := filepath.Dir(in.key.file)
	order := []string{home}
	for _, d := range dirs {
		if d != home {
			order = append(order, d)
		}
	}
	facts := map[factKey]analysis.Fact{}
	seen := map[string]bool{}
	for _, dir := range order {
		for _, v := range marked.packageViews(dir, true) {
			for _, d := range marked.runAnalyzers(v, []*analysis.Analyzer{inline.Analyzer}, "info", facts) {
				id := fmt.Sprint(d.Loc, d.Message)
				if seen[id] {
					continue
				}
				seen[id] = true
				if len(d.Fixes) == 0 {
					problem = d.Message
					continue
				}
				for i, ed := range d.Fixes[0].Edits {
					if ed.File == in.key.file {
						d.Fixes[0].Edits[i].Start, d.Fixes[0].Edits[i].End = back(ed.Start), back(ed.End)
					}
				}
				if d.File == in.key.file && d.Line > strings.Count(src[:at], "\n")+1 {
					d.Line--
				}
				found = append(found, d)
			}
		}
	}
	return found, strings.TrimPrefix(problem, "invalid inlining candidate: "), nil
}

func (in *inliner) refusal(problem string) error {
	if problem != "" {
		return errors.New(problem)
	}
	return fmt.Errorf("the call of %s cannot be written without a function", in.fn.Name())
}

// one inlines the call that the cursor is on.
func (in *inliner) one(r *refactoring) (*Change, error) {
	var call *ast.CallExpr
	for _, n := range r.h.path {
		if c, ok := n.(*ast.CallExpr); ok && c.Fun.Pos() <= r.h.ident.Pos() && r.h.ident.Pos() < c.Fun.End() {
			call = c
			break
		}
	}
	if call == nil {
		return nil, fmt.Errorf("%s is not called here", in.fn.Name())
	}
	found, problem, err := in.fixes([]string{filepath.Dir(r.pf.path)})
	if err != nil {
		return nil, err
	}
	at := r.s.e.loc(call.Pos())
	for _, d := range found {
		if d.File == at.File && d.Line == at.Line && d.Col == at.Col {
			c := &Change{Title: "Inlined the call of " + in.fn.Name(), Edits: d.Fixes[0].Edits, Count: 1}
			if in.files, err = in.s.Apply(c); err != nil {
				return nil, err
			}
			c.Edits = in.edits()
			return c, in.s.check(c)
		}
	}
	return nil, in.refusal(problem)
}

// all inlines every call, and removes the declaration.
func (in *inliner) all() (*Change, error) {
	s := in.s
	dirs := s.searchDirs(in.fn)
	count := 0
	problem := ""
	// The arguments of a call may be calls themselves, so it takes several rounds.
	for range 30 {
		found, why, err := in.fixes(dirs)
		if err != nil {
			return nil, err
		}
		problem = why
		byFile := map[string][]Edit{}
		for _, d := range found {
			if fits(byFile, d.Fixes[0].Edits) {
				for _, ed := range d.Fixes[0].Edits {
					byFile[ed.File] = append(byFile[ed.File], ed)
				}
				count++
			}
		}
		if len(byFile) == 0 {
			break
		}
		now := in.now()
		for file, edits := range byFile {
			next, ok := ApplyEdits(now.Source(file), edits)
			if !ok {
				return nil, errors.New("internal error: overlapping edits")
			}
			in.files[file] = next
		}
	}
	c := &Change{Title: fmt.Sprintf("Inlined %d call(s) of %s", count, in.fn.Name()), Count: count}
	after := in.now()
	fd, err := in.decl(after)
	if err != nil {
		return nil, err
	}
	p := after.e.fset.Position(fd.Name.Pos())
	del, err := after.SafeDelete(in.key.file, p.Line-1, p.Column-1)
	var used *UsedError
	switch {
	case err == nil && count > 0:
		gone, err := after.Apply(del)
		if err != nil {
			return nil, err
		}
		for file, content := range gone {
			in.files[file] = content
		}
	case count == 0:
		if err == nil {
			return nil, fmt.Errorf("%s is not called anywhere", in.fn.Name())
		}
		return nil, in.refusal(problem)
	case errors.As(err, &used) && len(used.Refs) > 0:
		c.Notes = append(c.Notes, fmt.Sprintf("%d use(s) that are left", len(used.Refs)))
	}
	c.Edits = in.edits()
	_, err = s.checkAlso(c, dirs, nil)
	return c, err
}

// edits returns what turns the files as they were into what they are now, formatted if they were.
func (in *inliner) edits() []Edit {
	var out []Edit
	for file, next := range in.files {
		src := in.s.Source(file)
		if was, err := format.Source([]byte(src)); err == nil && string(was) == src {
			if is, err := format.Source([]byte(next)); err == nil {
				next = string(is)
			}
		}
		out = append(out, diffEdit(file, src, next)...)
	}
	return out
}

// fits reports whether edits can be made together with those in byFile.
func fits(byFile map[string][]Edit, edits []Edit) bool {
	for _, ed := range edits {
		for _, have := range byFile[ed.File] {
			if ed.Start <= have.End && have.Start <= ed.End {
				return false
			}
		}
	}
	return true
}
