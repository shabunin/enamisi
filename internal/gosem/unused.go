package gosem

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"sort"
)

// reKeepDirective matches the directives that make a name known outside of Go code, or of this
// package: to the linker, to C.
var reKeepDirective = regexp.MustCompile(`(?m)^//(?:go:linkname|go:wasmexport|export|go:cgo_export_static|go:cgo_export_dynamic)[ \t]+(\w+)`)

// unusedDecl is a declaration of the package that could be unused.
type unusedDecl struct {
	obj   types.Object
	ident *ast.Ident
	what  string     // how the message names it
	own   []ast.Node // where a mention of it is not a use: its declaration, and for a type its methods
	group *ast.GenDecl
	recv  types.Object // the type of a method
}

// unusedDecls finds the declarations of the package of view that nothing refers to: functions,
// methods, types, constants and variables that other packages cannot see. It reports only what it
// is sure of. A name is taken to be used if anything mentions it outside its own declaration: Go
// code of the package and its tests, assembly, a file built for another platform, a directive for
// the linker. A method is also used if an interface asks for one of its name, and a variable if
// setting it up calls something, which may be what it is there for.
func (s *Snapshot) unusedDecls(view *View) []Diagnostic {
	if view.Pkg == nil || view.Info == nil {
		return nil
	}
	if root := s.e.env().gorootSrc; root != "" && under(view.dir, root) {
		return nil // the compiler and the linker call into the standard library by name
	}
	kept := map[string]bool{}
	for _, pf := range view.files {
		for _, imp := range pf.imports {
			if imp == "C" {
				return nil // C code may name anything
			}
		}
		for _, m := range reKeepDirective.FindAllSubmatch(pf.src, -1) {
			kept[string(m[1])] = true
		}
	}

	scope := view.Pkg.Scope()
	var decls []*unusedDecl
	byObj := map[types.Object]*unusedDecl{}
	methods := map[types.Object][]ast.Node{} // type -> the declarations of its methods
	add := func(d *unusedDecl) {
		if d.obj == nil || d.ident.Name == "_" || ast.IsExported(d.ident.Name) || kept[d.ident.Name] {
			return
		}
		decls = append(decls, d)
		byObj[d.obj] = d
	}
	asked := map[string]bool{} // the names of the methods that interfaces ask for
	for path, file := range view.syntax {
		if !view.bodies[path] {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if it, ok := n.(*ast.InterfaceType); ok {
				if iface, ok := view.Info.TypeOf(it).(*types.Interface); ok {
					for m := range iface.Methods() {
						asked[m.Name()] = true
					}
				}
			}
			return true
		})
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				fn, _ := view.Info.Defs[d.Name].(*types.Func)
				if fn == nil {
					continue
				}
				if recv := fn.Signature().Recv(); recv != nil {
					tn := receiverType(recv.Type())
					if tn == nil {
						continue
					}
					methods[tn] = append(methods[tn], d)
					if d.Body != nil {
						add(&unusedDecl{obj: fn, ident: d.Name, what: "method " + tn.Name() + "." + d.Name.Name, own: []ast.Node{d}, recv: tn})
					}
					continue
				}
				if d.Body == nil || d.Name.Name == "init" || d.Name.Name == "main" && view.Pkg.Name() == "main" {
					continue // written elsewhere, or called by the runtime
				}
				add(&unusedDecl{obj: fn, ident: d.Name, what: "func " + d.Name.Name, own: []ast.Node{d}})
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						if obj := view.Info.Defs[spec.Name]; obj != nil && obj.Parent() == scope {
							add(&unusedDecl{obj: obj, ident: spec.Name, what: "type " + spec.Name.Name, own: []ast.Node{spec}})
						}
					case *ast.ValueSpec:
						if d.Tok == token.VAR && hasEffect(view.Info, spec.Values) {
							continue
						}
						for _, name := range spec.Names {
							obj := view.Info.Defs[name]
							if obj == nil || obj.Parent() != scope {
								continue
							}
							ud := &unusedDecl{obj: obj, ident: name, what: "var " + name.Name, own: []ast.Node{spec}}
							if d.Tok == token.CONST {
								ud.what, ud.group = "const "+name.Name, d
							}
							add(ud)
						}
					}
				}
			}
		}
	}
	if len(decls) == 0 {
		return nil
	}
	for _, d := range decls {
		if _, ok := d.obj.(*types.TypeName); ok {
			d.own = append(d.own, methods[d.obj]...)
		}
	}

	used := map[types.Object]bool{}
	for id, obj := range view.Info.Uses {
		switch o := obj.(type) {
		case *types.Func:
			obj = o.Origin()
		case *types.Var:
			obj = o.Origin()
		}
		d := byObj[obj]
		if d == nil || used[obj] {
			continue
		}
		inside := false
		for _, n := range d.own {
			inside = inside || n.Pos() <= id.Pos() && id.Pos() < n.End()
		}
		if !inside {
			used[obj] = true
		}
	}
	// A group of constants is a list of what there is: one that is used, or seen from outside,
	// keeps the others.
	liveGroup := map[*ast.GenDecl]bool{}
	for _, file := range view.syntax {
		for _, d := range file.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST || !gd.Lparen.IsValid() {
				continue
			}
			for _, spec := range gd.Specs {
				for _, name := range spec.(*ast.ValueSpec).Names {
					if obj := view.Info.Defs[name]; name.Name != "_" && (ast.IsExported(name.Name) || kept[name.Name] || obj != nil && used[obj]) {
						liveGroup[gd] = true
					}
				}
			}
		}
	}

	// What Go code does not mention, something else may.
	var elsewhere []string
	if list := s.listDir(view.dir, true); list != nil {
		for _, pf := range list.files {
			if !pf.match {
				elsewhere = append(elsewhere, string(pf.src))
			}
		}
	}
	var out []Diagnostic
	for _, d := range decls {
		if used[d.obj] || d.group != nil && liveGroup[d.group] {
			continue
		}
		if d.recv != nil && (asked[d.ident.Name] || byObj[d.recv] != nil && !used[d.recv]) {
			continue // an interface may call it; or its type is unused, which says it all
		}
		mentioned := false
		for _, src := range elsewhere {
			mentioned = mentioned || len(wordsAt(src, d.ident.Name)) > 0
		}
		if mentioned || len(s.asmUses(d.obj)) > 0 {
			continue
		}
		p := s.e.fset.Position(d.ident.Pos())
		if p.Filename == "" {
			continue
		}
		out = append(out, Diagnostic{
			Loc: Loc{File: p.Filename, Line: p.Line, Col: p.Column}, Severity: "warning", Source: "unused",
			Message: fmt.Sprintf("%s is unused", d.what),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out
}

// receiverType returns the type that a method with a receiver of type t belongs to.
func receiverType(t types.Type) types.Object {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		return n.Origin().Obj()
	}
	return nil
}

// pureFuncs are functions that make a value and do nothing else.
var pureFuncs = map[string]bool{"errors.New": true, "fmt.Errorf": true, "fmt.Sprintf": true, "fmt.Sprint": true}

// hasEffect reports whether evaluating values may do more than make them: it calls something
// that is not known to only make a value.
func hasEffect(info *types.Info, values []ast.Expr) bool {
	effect := false
	for _, v := range values {
		ast.Inspect(v, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false // made, not called
			case *ast.UnaryExpr:
				effect = effect || n.Op == token.ARROW
			case *ast.CallExpr:
				if tv, ok := info.Types[n.Fun]; ok && (tv.IsType() || tv.IsBuiltin()) {
					return true
				}
				if fn, _ := calleeOf(info, n).(*types.Func); fn == nil || !pureFuncs[fn.FullName()] {
					effect = true
				}
			}
			return !effect
		})
	}
	return effect
}

// calleeOf returns the function or method that call calls, if it names one.
func calleeOf(info *types.Info, call *ast.CallExpr) types.Object {
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return info.Uses[fun]
	case *ast.SelectorExpr:
		return info.Uses[fun.Sel]
	}
	return nil
}
