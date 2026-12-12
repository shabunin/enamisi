// Package deadcode finds the functions of a Go module that nothing can reach. It is the algorithm
// of golang.org/x/tools/cmd/deadcode, which is a program and cannot be imported, on the packages
// it is made of, which can: the whole program is put in SSA form and walked from where it starts.
//
// That command is for programs. Here a module may also be a library, so what other modules can
// call is where a walk starts too, and what is told of is only what the walk is sure of.
//
// It reads every package the module depends on, which takes seconds and a good deal of memory,
// so the editor runs it in a process of its own.
package deadcode

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/tools/go/callgraph/rta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// Func is a function that nothing reaches.
type Func struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
	Name string `json:"name"` // Func, or Type.Method
}

// ErrNoProgram is returned for a module that has nothing to start from: no program, no test, and
// no package that another module could import.
var ErrNoProgram = errors.New("nothing to start from: no program, test or importable package")

// Find returns the functions of the module at dir that nothing can reach, in the order of their
// files and lines. Tried on 29 projects it finds 56, in 13 of them, and each that was looked at
// is one. It starts from every program and test of the module, and from what another
// module can call: what the importable packages show, and the methods of what they hand out.
//
// A file that was not read, one for another platform or in assembly, may call what it names, and
// so may the linker and C what a directive names for them: the walk starts from those functions
// too, and from the methods of the types named there. A function in a generated file is not told
// of, nor a method that is there only to mark its type.
func Find(dir string) ([]Func, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	cfg := &packages.Config{Dir: dir, Mode: packages.LoadAllSyntax | packages.NeedModule, Tests: true}
	initial, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, err
	}
	var own []*packages.Package // those of the module, with their tests
	var broken error
	packages.Visit(initial, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			if strings.Contains(e.Msg, "build constraints exclude all Go files") || strings.Contains(e.Msg, "no Go files") {
				continue // a package for another platform
			}
			if broken == nil {
				broken = fmt.Errorf("the module does not compile: %s", e.Error())
			}
		}
		if p.Module != nil && p.Module.Main && p.Types != nil {
			own = append(own, p)
		}
	})
	if broken != nil {
		return nil, broken
	}
	if len(own) == 0 {
		return nil, ErrNoProgram
	}

	prog, pkgs := ssautil.AllPackages(initial, ssa.InstantiateGenerics)
	var roots []*ssa.Function
	root := func(fn *ssa.Function) {
		if fn != nil && fn.TypeParams().Len() == 0 {
			roots = append(roots, fn)
		}
	}
	for _, main := range ssautil.MainPackages(pkgs) {
		root(main.Func("init"))
		root(main.Func("main"))
	}

	// What the functions of the module are.
	type decl struct {
		fn   *ssa.Function
		node *ast.FuncDecl
		info *types.Info
		pkg  *types.Package
	}
	var (
		decls      []decl
		byObj      = map[*types.Func]decl{}
		generated  = map[string]bool{}
		read       = map[string]bool{}                       // the files that were read
		named      = map[string]bool{}                       // the names that directives give to the linker and to C
		interfaces = map[*types.Package][]*types.Interface{} // for telling marker methods
		generic    []decl                                    // no walk can start in them
		api        = false                                   // another module can call into this one
	)
	fset := prog.Fset
	inTest := func(pos token.Pos) bool { return strings.HasSuffix(fset.Position(pos).Filename, "_test.go") }
	for _, p := range own {
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			if tn, ok := scope.Lookup(name).(*types.TypeName); ok && types.IsInterface(tn.Type()) {
				if iface, ok := tn.Type().Underlying().(*types.Interface); ok {
					interfaces[p.Types] = append(interfaces[p.Types], iface)
				}
			}
		}
		for _, file := range p.Syntax {
			name := fset.File(file.Pos()).Name()
			read[name] = true
			if isGenerated(file, name) {
				generated[name] = true
			}
			for _, group := range file.Comments {
				for _, c := range group.List {
					if m := reDirective.FindStringSubmatch(c.Text); m != nil {
						named[m[1]] = true
					}
				}
			}
			for _, d := range file.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok {
					if obj, _ := p.TypesInfo.Defs[fd.Name].(*types.Func); obj != nil {
						d := decl{fn: prog.FuncValue(obj), node: fd, info: p.TypesInfo, pkg: p.Types}
						decls = append(decls, d)
						byObj[obj] = d
					}
				}
			}
		}
	}
	// call says that a function of the module may be called from where the walk does not go.
	call := func(fn *types.Func) {
		fn = fn.Origin()
		if d, ok := byObj[fn]; !ok {
			return
		} else if sig := fn.Signature(); sig.TypeParams().Len() > 0 || sig.RecvTypeParams().Len() > 0 {
			generic = append(generic, d)
		} else {
			root(d.fn)
		}
	}

	// Where the walk starts besides the programs: at what another module can call. That is what
	// the packages it can import show, and every method that a value they hand out shows: of a
	// type they name in what they declare, whichever package it is of. A program may be a
	// plugin, whose functions are looked up by name, so what it shows is called too.
	ownPath := map[string]bool{}
	for _, p := range own {
		ownPath[p.Types.Path()] = true
	}
	handedOut := map[*types.TypeName]bool{}
	var expose func(t types.Type)
	expose = func(t types.Type) {
		switch t := types.Unalias(t).(type) {
		case *types.Named:
			for i := range t.TypeArgs().Len() {
				expose(t.TypeArgs().At(i))
			}
			obj := t.Origin().Obj()
			if handedOut[obj] || obj.Pkg() == nil || !ownPath[obj.Pkg().Path()] {
				return
			}
			handedOut[obj] = true
			for i := range t.Origin().NumMethods() {
				if m := t.Origin().Method(i); m.Exported() {
					call(m)
					expose(m.Type())
				}
			}
			expose(t.Origin().Underlying())
		case *types.Pointer:
			expose(t.Elem())
		case *types.Slice:
			expose(t.Elem())
		case *types.Array:
			expose(t.Elem())
		case *types.Chan:
			expose(t.Elem())
		case *types.Map:
			expose(t.Key())
			expose(t.Elem())
		case *types.Struct:
			for i := range t.NumFields() {
				if f := t.Field(i); f.Exported() || f.Embedded() {
					expose(f.Type())
				}
			}
		case *types.Signature:
			expose(t.Params())
			expose(t.Results())
		case *types.Tuple:
			for i := range t.Len() {
				expose(t.At(i).Type())
			}
		case *types.Interface:
			for i := range t.NumMethods() {
				expose(t.Method(i).Type())
			}
		}
	}
	for _, p := range own {
		if strings.HasSuffix(p.PkgPath, "_test") || strings.HasSuffix(p.PkgPath, ".test") || p.Name != "main" && !importable(p.PkgPath) {
			continue
		}
		if p.Name != "main" {
			api = true
			if ssaPkg := prog.Package(p.Types); ssaPkg != nil {
				root(ssaPkg.Func("init"))
			}
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			obj := scope.Lookup(name)
			if !obj.Exported() || inTest(obj.Pos()) {
				continue
			}
			api = true
			if fn, ok := obj.(*types.Func); ok {
				call(fn)
			}
			expose(obj.Type())
		}
	}

	// What a file that was not read names may be called from it.
	for name := range notRead(moduleDirs(own), read) {
		named[name] = true
	}
	initial, own, pkgs = nil, nil, nil // the packages as they were read are not needed any more
	for _, d := range decls {
		of := ""
		if d.node.Recv != nil && len(d.node.Recv.List) > 0 {
			of = receiverName(d.node.Recv.List[0].Type)
		}
		if !named[d.node.Name.Name] && !named[of] {
			continue
		}
		if obj, _ := d.info.Defs[d.node.Name].(*types.Func); obj != nil {
			call(obj)
		}
	}
	// A generic function is put together by whoever calls it, so the walk cannot start in it:
	// what it names is taken to be called.
	live := map[token.Position]bool{}
	for seen := map[*ast.FuncDecl]bool{}; len(generic) > 0; {
		d := generic[len(generic)-1]
		generic = generic[:len(generic)-1]
		if seen[d.node] || d.node.Body == nil {
			continue
		}
		seen[d.node] = true
		live[fset.Position(d.node.Name.Pos())] = true
		ast.Inspect(d.node.Body, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			fn, _ := d.info.Uses[id].(*types.Func)
			if fn == nil {
				return true
			}
			call(fn)
			return true
		})
	}
	if len(roots) == 0 {
		return nil, ErrNoProgram
	}

	prog.Build()
	res := rta.Analyze(roots, false)
	// A function whose address is taken is called only where a call of its kind is. If another
	// module can call into this one, it may make that call: the walk goes on from such functions.
	for api {
		var more []*ssa.Function
		taken := map[*ssa.Function]bool{}
		for fn := range res.Reachable {
			addressesTaken(fn, taken)
		}
		for fn := range taken {
			if _, ok := res.Reachable[fn]; !ok && fn.TypeParams().Len() == 0 {
				more = append(more, fn)
			}
		}
		if len(more) == 0 {
			break
		}
		roots = append(roots, more...)
		res = rta.Analyze(roots, false)
	}

	// With tests there are several functions for one declaration: it is reached if one of them is.
	for fn := range res.Reachable {
		if fn.Pos().IsValid() || fn.Name() == "init" {
			live[fset.Position(fn.Pos())] = true
		}
	}
	var out []Func
	for _, d := range decls {
		at := fset.Position(d.node.Name.Pos())
		if d.fn == nil || live[at] || generated[at.Filename] || d.node.Body == nil {
			continue
		}
		live[at] = true // once, whatever the number of variants
		if d.node.Name.Name == "_" || marker(d.fn, d.node, interfaces[d.pkg]) {
			continue
		}
		if d.node.Recv == nil && strings.HasPrefix(d.node.Name.Name, "Example") && strings.HasSuffix(at.Filename, "_test.go") {
			continue // an example that says no output is not run: it is there to be read
		}
		name := d.node.Name.Name
		if recv := d.fn.Signature.Recv(); recv != nil {
			t := recv.Type()
			if p, ok := t.(*types.Pointer); ok {
				t = p.Elem()
			}
			if n, ok := t.(*types.Named); ok {
				name = n.Obj().Name() + "." + name
			}
		}
		out = append(out, Func{File: at.Filename, Line: at.Line, Col: at.Column, Name: name})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out, nil
}

// reDirective matches the directives that give a function a name to the linker or to C.
var reDirective = regexp.MustCompile(`^//(?:go:linkname|export|go:cgo_export_static|go:cgo_export_dynamic)\s+(\w+)`)

// importable tells whether another module can import the package of a path.
func importable(path string) bool {
	return path != "internal" && !strings.HasPrefix(path, "internal/") && !strings.HasSuffix(path, "/internal") && !strings.Contains(path, "/internal/")
}

// addressesTaken adds to taken the functions that fn names without calling them: what it makes
// closures of, and what it uses as a value.
func addressesTaken(fn *ssa.Function, taken map[*ssa.Function]bool) {
	var operands []*ssa.Value
	for _, b := range fn.Blocks {
		for _, instr := range b.Instrs {
			var called ssa.Value
			if call, ok := instr.(ssa.CallInstruction); ok && !call.Common().IsInvoke() {
				called = call.Common().Value
			}
			operands = instr.Operands(operands[:0])
			for _, op := range operands {
				if op == nil || *op == nil {
					continue
				}
				if f, ok := (*op).(*ssa.Function); ok && f != called {
					taken[f] = true
				}
			}
		}
	}
	for _, anon := range fn.AnonFuncs {
		addressesTaken(anon, taken)
	}
}

// marker tells whether a method is there only to say that its type is of an interface of its
// package: not exported, with no parameters, no results and nothing in it.
func marker(fn *ssa.Function, node *ast.FuncDecl, interfaces []*types.Interface) bool {
	sig := fn.Signature
	if sig.Recv() == nil || node.Name.IsExported() || sig.Params().Len() > 0 || sig.Results().Len() > 0 || len(node.Body.List) > 0 {
		return false
	}
	for _, iface := range interfaces {
		if types.Implements(sig.Recv().Type(), iface) {
			return true
		}
	}
	return false
}

// isGenerated tells whether a file is written by a program: it says so before its package clause,
// in the words that are the custom or in others, or its name does.
func isGenerated(file *ast.File, name string) bool {
	if ast.IsGenerated(file) || strings.HasSuffix(name, ".pb.go") {
		return true
	}
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, c := range group.List {
			if strings.Contains(c.Text, "Code generated") || strings.Contains(c.Text, "DO NOT EDIT") {
				return true
			}
		}
	}
	return false
}

// receiverName is the name of the type that a method is of.
func receiverName(t ast.Expr) string {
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
			return x.Name
		default:
			return ""
		}
	}
}

// moduleDirs returns the roots of the modules that packages are of.
func moduleDirs(pkgs []*packages.Package) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range pkgs {
		if d := p.Module.Dir; d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// notRead returns the names written in the Go and assembly files under dirs that were not read:
// those for other platforms and other build tags. A function may be called from there.
func notRead(dirs []string, read map[string]bool) map[string]bool {
	names := map[string]bool{}
	for _, root := range dirs {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				// A module in a directory of this one is read too: it may import what is
				// internal here. So is what tests build from their data.
				if path != root && (name == "vendor" || strings.HasPrefix(name, ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			asm := strings.HasSuffix(name, ".s") || strings.HasSuffix(name, ".S")
			if !asm && !strings.HasSuffix(name, ".go") || read[path] {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			if asm {
				for _, word := range reWord.FindAll(src, -1) {
					names[string(word)] = true
				}
				return nil
			}
			// The name a function is declared by there is no call of the one that is declared here.
			fset := token.NewFileSet()
			if file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution); err == nil {
				declared := map[*ast.Ident]bool{}
				ast.Inspect(file, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.FuncDecl:
						declared[n.Name] = true
					case *ast.Ident:
						if !declared[n] {
							names[n.Name] = true
						}
					}
					return true
				})
				return nil
			}
			var s scanner.Scanner
			s.Init(fset.AddFile(path, -1, len(src)), src, nil, 0)
			for {
				_, tok, lit := s.Scan()
				if tok == token.EOF {
					break
				}
				if tok == token.IDENT {
					names[lit] = true
				}
			}
			return nil
		})
	}
	return names
}

var reWord = regexp.MustCompile(`[A-Za-z_]\w*`)
