package gosem

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
)

// AddImport adds an import of path, under name if name is not empty, to Go source unless path
// is already imported. Only the import section is read, so it works on a file that is being
// typed and does not parse yet.
func AddImport(src, name, path string) (string, bool) {
	ed, ok := importEdit(src, name, path)
	if !ok {
		return src, false
	}
	next := src[:ed.Start] + ed.New + src[ed.End:]
	if ed.End > ed.Start {
		// A lone import was made into a block; now the new one can join it.
		return AddImport(next, name, path)
	}
	return next, true
}

// importEdit returns the insertion that adds the import, with File left empty, or the
// replacement that prepares for it (its End is then past its Start).
func importEdit(src, name, importPath string) (Edit, bool) {
	fset := token.NewFileSet()
	f, _ := parser.ParseFile(fset, "", src, parser.ImportsOnly|parser.ParseComments)
	if f == nil || f.Name == nil || !f.Name.Pos().IsValid() {
		return Edit{}, false
	}
	var decls []*ast.GenDecl
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.IMPORT {
			continue
		}
		decls = append(decls, gd)
		for _, spec := range gd.Specs {
			if is, ok := spec.(*ast.ImportSpec); ok && is.Path != nil {
				if p, err := strconv.Unquote(is.Path.Value); err == nil && p == importPath {
					return Edit{}, false
				}
			}
		}
	}
	offset := func(p token.Pos) int { return fset.Position(p).Offset }
	lineStart := func(off int) int { return strings.LastIndex(src[:off], "\n") + 1 }
	lineEnd := func(off int) int {
		if i := strings.IndexByte(src[off:], '\n'); i >= 0 {
			return off + i + 1
		}
		return len(src)
	}
	quoted := strconv.Quote(importPath)
	if name != "" {
		quoted = name + " " + quoted
	}
	isStd := func(p string) bool {
		first, _, _ := strings.Cut(p, "/")
		return !strings.Contains(first, ".")
	}
	insert := func(at int, text string) (Edit, bool) { return Edit{Start: at, End: at, New: text}, true }

	// A parenthesized block: put it among the imports of its kind, in order.
	for _, gd := range decls {
		if !gd.Lparen.IsValid() || !gd.Rparen.IsValid() {
			continue
		}
		at := -1 // offset of the line to insert before
		lastOfKind := -1
		for _, spec := range gd.Specs {
			is, ok := spec.(*ast.ImportSpec)
			if !ok || is.Path == nil {
				continue
			}
			p, err := strconv.Unquote(is.Path.Value)
			if err != nil || isStd(p) != isStd(importPath) {
				continue
			}
			if p > importPath && at < 0 {
				at = lineStart(offset(is.Pos()))
			}
			lastOfKind = lineEnd(offset(is.End()))
		}
		line := "\t" + quoted + "\n"
		switch {
		case at >= 0:
		case lastOfKind >= 0:
			at = lastOfKind
		case len(gd.Specs) == 0:
			at = lineStart(offset(gd.Rparen))
			if at <= offset(gd.Lparen) { // "import ()" on one line
				return insert(offset(gd.Rparen), "\n"+line)
			}
		case isStd(importPath):
			// Only third-party imports so far: the standard ones go first, in their own group.
			at = lineStart(offset(gd.Specs[0].Pos()))
			line += "\n"
		default:
			at = lineStart(offset(gd.Rparen))
			line = "\n" + line
		}
		return insert(at, line)
	}
	if n := len(decls); n > 0 {
		// Only single imports so far: the last becomes a block, which the caller then adds to.
		gd := decls[n-1]
		if len(gd.Specs) == 1 {
			start, end := offset(gd.Specs[0].Pos()), offset(gd.Specs[0].End())
			return Edit{Start: offset(gd.Pos()), End: offset(gd.End()), New: "import (\n\t" + src[start:end] + "\n)"}, true
		}
		at := lineEnd(offset(gd.End()))
		line := "import " + quoted + "\n"
		if at == len(src) && !strings.HasSuffix(src, "\n") {
			line = "\n" + line
		}
		return insert(at, line)
	}
	at := lineEnd(offset(f.Name.End()))
	block := "\nimport " + quoted + "\n"
	if at == len(src) && !strings.HasSuffix(src, "\n") {
		block = "\n" + block
	}
	return insert(at, block)
}
