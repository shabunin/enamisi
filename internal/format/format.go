// Package format formats source files and organizes their imports with the tools of each language.
package format

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

// Result holds formatted code and metadata about what changed.
type Result struct {
	Code    string
	Changed bool
	Added   []string
	Removed []string
	Err     error
}

func failed(src string, err error) Result { return Result{Code: src, Err: err} }

func formatted(src, code string) Result { return Result{Code: code, Changed: code != src} }

var toolTimeout = 20 * time.Second // the tests give more

// pipe runs a tool in the directory of a file with src as its input and returns its output.
func pipe(filePath, src, bin string, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), toolTimeout)
	defer cancel()
	cmd := platform.Background(ctx, bin, args...)
	if dir := filepath.Dir(filePath); filepath.IsAbs(dir) {
		if _, err := os.Stat(dir); err == nil {
			cmd.Dir = dir
		}
	}
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	cmd.Stdin = strings.NewReader(src)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	var exit *exec.ExitError
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("%s took longer than %v", strings.TrimSuffix(filepath.Base(bin), ".exe"), toolTimeout)
	} else if errors.As(err, &exit) {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			err = errors.New(msg)
		}
	}
	return out.String(), errOut.String(), err
}

// filter runs a tool that writes the new source to its output.
func filter(filePath, src, bin string, args ...string) Result {
	out, _, err := pipe(filePath, src, bin, args...)
	if err != nil {
		return failed(src, err)
	}
	return formatted(src, out)
}

// Gofmt formats Go source as gofmt does.
func Gofmt(src string) Result {
	out, err := format.Source([]byte(src))
	if err != nil {
		return failed(src, err)
	}
	return formatted(src, string(out))
}

var noGoimports bool // for tests

// GoImports adds the missing imports of a Go file, removes the unused ones, and formats it: with
// goimports if that is installed.
func GoImports(filePath, src string) Result {
	fset := token.NewFileSet()
	before, err := parser.ParseFile(fset, filePath, src, parser.ParseComments)
	if err != nil {
		return failed(src, err)
	}
	var res Result
	if bin := platform.ResolveTool("goimports"); bin != "" && !noGoimports {
		res = filter(filePath, src, bin, "-srcdir", filePath)
	} else {
		res = fixImports(fset, before, filePath, src)
	}
	if res.Err != nil {
		return res
	}
	after, err := parser.ParseFile(token.NewFileSet(), filePath, res.Code, parser.ImportsOnly)
	if err != nil {
		return failed(src, err)
	}
	old, now := importPaths(before), importPaths(after)
	for _, p := range now {
		if !slices.Contains(old, p) {
			res.Added = append(res.Added, p)
		}
	}
	for _, p := range old {
		if !slices.Contains(now, p) {
			res.Removed = append(res.Removed, p)
		}
	}
	return res
}

func importPaths(f *ast.File) []string {
	var out []string
	for _, spec := range f.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err == nil {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// fixImports does what goimports does, with what `go list` knows.
func fixImports(fset *token.FileSet, file *ast.File, filePath, src string) Result {
	goBin := platform.ResolveTool("go")
	if goBin == "" {
		return failed(src, errors.New("go is not installed"))
	}
	used := make(map[string]bool) // what may be names of packages
	unresolved := make(map[*ast.Ident]bool)
	for _, id := range file.Unresolved {
		unresolved[id] = true
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && unresolved[id] {
				used[id.Name] = true
			}
		}
		return true
	})
	// Not those that other files of the package declare.
	siblings, _ := filepath.Glob(filepath.Join(filepath.Dir(filePath), "*.go"))
	for _, s := range siblings {
		f, err := parser.ParseFile(token.NewFileSet(), s, nil, parser.SkipObjectResolution)
		if err != nil || s == filePath || f.Name.Name != file.Name.Name {
			continue
		}
		for _, d := range f.Decls {
			gen, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					for _, id := range v.Names {
						delete(used, id.Name)
					}
				}
			}
		}
	}

	list := func(args ...string) (map[string][]string, error) { // import paths by package name
		out, _, err := pipe(filePath, "", goBin, append([]string{"list", "-e", "-f", "{{.Name}} {{.ImportPath}}"}, args...)...)
		byName := make(map[string][]string)
		for _, ln := range strings.Split(out, "\n") {
			if name, p, ok := strings.Cut(ln, " "); ok && name != "" && name != "main" {
				byName[name] = append(byName[name], p)
			}
		}
		return byName, err
	}
	var paths []string
	for _, p := range importPaths(file) {
		if p != "C" {
			paths = append(paths, p)
		}
	}
	nameOf := make(map[string]string)
	if len(paths) > 0 {
		byName, err := list(append([]string{"--"}, paths...)...)
		if err != nil {
			return failed(src, err)
		}
		for name, ps := range byName {
			for _, p := range ps {
				nameOf[p] = name
			}
		}
	}

	type change struct {
		start, end int
		text       string
	}
	var changes []change
	lineStart := func(off int) (int, bool) {
		i := strings.LastIndexByte(src[:off], '\n') + 1
		for j := i; j < off; j++ {
			if src[j] != ' ' && src[j] != '\t' {
				return off, false
			}
		}
		return i, true
	}
	specSpan := func(start, end, limit int) (int, int) {
		for end < limit && (src[end] == ' ' || src[end] == '\t') {
			end++
		}
		if end < limit && src[end] == ';' {
			end++
			for end < limit && (src[end] == ' ' || src[end] == '\t') {
				end++
			}
		}
		if ls, wholeStart := lineStart(start); wholeStart {
			e := end
			if e < len(src) && src[e] == '\r' {
				e++
			}
			if e < len(src) && src[e] == '\n' {
				return ls, e + 1
			}
		}
		return start, end
	}
	lineEnd := func(off int) int {
		if i := strings.IndexByte(src[off:], '\n'); i >= 0 {
			return off + i + 1
		}
		return len(src)
	}
	offset := func(p token.Pos) int { return fset.Position(p).Offset }
	var block *ast.GenDecl
	for _, d := range file.Decls {
		gen, ok := d.(*ast.GenDecl)
		if !ok || gen.Tok != token.IMPORT {
			continue
		}
		var drop []*ast.ImportSpec
		for _, s := range gen.Specs {
			spec := s.(*ast.ImportSpec)
			p, _ := strconv.Unquote(spec.Path.Value)
			name := nameOf[p]
			if spec.Name != nil {
				name = spec.Name.Name
			}
			if name == "" || name == "_" || name == "." || p == "C" || used[name] {
				delete(used, name)
				continue // also if it is not known what it is called
			}
			drop = append(drop, spec)
		}
		if len(drop) == len(gen.Specs) && len(drop) > 0 {
			s, e := specSpan(offset(gen.Pos()), offset(gen.End()), len(src))
			changes = append(changes, change{s, e, ""})
			continue
		}
		limit := len(src)
		if gen.Rparen.IsValid() {
			limit = offset(gen.Rparen)
		}
		for _, spec := range drop {
			s := offset(spec.Pos())
			if spec.Doc != nil {
				s = offset(spec.Doc.Pos())
			}
			e := offset(spec.End())
			if spec.Comment != nil && offset(spec.Comment.End()) <= limit {
				e = max(e, offset(spec.Comment.End()))
			}
			s, e = specSpan(s, e, limit)
			changes = append(changes, change{s, e, ""})
		}
		if block == nil && gen.Lparen.IsValid() {
			block = gen
		}
	}

	if len(used) > 0 {
		byName, err := list("std")
		if err != nil {
			return failed(src, err)
		}
		own, _ := list("./...")
		if root := moduleRoot(filePath); root != "" {
			if more, _, err := pipe(filepath.Join(root, "go.mod"), "", goBin, "list", "-e", "-f", "{{.Name}} {{.ImportPath}}", "./..."); err == nil {
				for _, ln := range strings.Split(more, "\n") {
					if name, p, ok := strings.Cut(ln, " "); ok && name != "main" && !slices.Contains(own[name], p) {
						own[name] = append(own[name], p)
					}
				}
			}
		}
		var missing []string
		for name := range used {
			var found []string
			for _, p := range byName[name] {
				if !strings.Contains("/"+p+"/", "/internal/") && !strings.HasPrefix(p, "vendor/") {
					found = append(found, p)
				}
			}
			found = append(found, own[name]...)
			sort.SliceStable(found, func(i, j int) bool { return strings.Count(found[i], "/") < strings.Count(found[j], "/") })
			if len(found) > 0 {
				missing = append(missing, found[0])
			}
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			var text strings.Builder
			for _, p := range missing {
				if block != nil {
					fmt.Fprintf(&text, "\t%q\n", p)
				} else {
					fmt.Fprintf(&text, "import %q\n", p)
				}
			}
			at := lineEnd(offset(file.Name.End()))
			ins := text.String()
			if block != nil {
				at = offset(block.Lparen) + 1
				if at < len(src) && (src[at] == '\n' || src[at] == '\r') {
					ins = "\n" + strings.TrimSuffix(ins, "\n")
				} else {
					ins = "\n" + ins
				}
			} else {
				ins += "\n"
			}
			changes = append(changes, change{at, at, ins})
		}
	}
	sort.SliceStable(changes, func(i, j int) bool {
		if changes[i].start != changes[j].start {
			return changes[i].start < changes[j].start
		}
		return changes[i].end < changes[j].end
	})
	var b strings.Builder
	done := 0
	for _, c := range changes {
		if c.start < done {
			if c.end <= done && c.text == "" {
				continue
			}
			c.start = done
		}
		b.WriteString(src[done:c.start])
		b.WriteString(c.text)
		done = max(c.start, c.end)
	}
	b.WriteString(src[done:])
	out := b.String()
	res := Gofmt(out)
	if res.Err != nil {
		return failed(src, res.Err)
	}
	return formatted(src, res.Code)
}

func moduleRoot(file string) string {
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

func baseName(filePath string) string { return path.Base(filepath.ToSlash(filePath)) }
