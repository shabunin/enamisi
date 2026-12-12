package gosem

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"github.com/kisielk/errcheck/errcheck"
	"golang.org/x/tools/go/packages"
)

// errcheckQuiet names what errcheck is not to tell of besides its own list: writes that cannot
// fail for what they write to.
var errcheckQuiet = append([]string{
	"encoding/binary.Write(*bytes.Buffer)",
	"io.WriteString(*bytes.Buffer)",
	"io.WriteString(*strings.Builder)",
}, errcheck.DefaultExcludedSymbols...)

// reErrorByTheWay matches the functions whose error is left alone by custom, with nothing to be
// done about it where they are called: closing, printing to a writer, clearing away, a deadline
// on a connection, an answer to a request. Measured on 27 projects they are half of what
// errcheck finds, and a call that is put off, which cannot look at its error, a sixth.
var reErrorByTheWay = regexp.MustCompile(`\.Close$|^fmt\.Fprint(f|ln)?$|^os\.(Remove|RemoveAll|Setenv|Unsetenv)$|\.Set(Read|Write)?Deadline$|^\(net/http\.ResponseWriter\)\.Write$`)

// uncheckedErrors is what errcheck finds in the package of view: a call that returns an error
// which nothing looks at. It is a suggestion: whether an error matters, only its reader knows.
// Tests are left alone, where a failure shows by itself.
func (s *Snapshot) uncheckedErrors(view *View) []Diagnostic {
	if view.Pkg == nil || view.Info == nil {
		return nil
	}
	e := s.e
	var files []*ast.File
	calls := map[token.Pos]*ast.CallExpr{} // by their opening parenthesis, where errcheck points
	alone := map[token.Pos]bool{}          // those that are a statement by themselves
	for _, pf := range view.files {
		f := view.syntax[pf.path]
		if f == nil || !view.bodies[pf.path] || strings.HasSuffix(pf.path, "_test.go") {
			continue
		}
		files = append(files, f)
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				calls[n.Lparen] = n
			case *ast.ExprStmt:
				if call, ok := n.X.(*ast.CallExpr); ok {
					alone[call.Lparen] = true
				}
			}
			return true
		})
		// A call that is put off cannot look at its error: it is not told of.
		ast.Inspect(f, func(n ast.Node) bool {
			if d, ok := n.(*ast.DeferStmt); ok {
				delete(calls, d.Call.Lparen)
			}
			return true
		})
	}
	if len(files) == 0 {
		return nil
	}
	checker := errcheck.Checker{Exclusions: errcheck.Exclusions{Symbols: errcheckQuiet, BlankAssignments: true, TypeAssertions: true}}
	found := checker.CheckPackage(&packages.Package{Fset: e.fset, Syntax: files, TypesInfo: view.Info})
	byName := map[string]*token.File{}
	for _, f := range files {
		if tf := e.fset.File(f.Pos()); tf != nil {
			byName[tf.Name()] = tf
		}
	}
	var out []Diagnostic
	for _, u := range found.UncheckedErrors {
		tf := byName[u.Pos.Filename]
		if tf == nil || u.Pos.Offset > tf.Size() || reErrorByTheWay.MatchString(u.FuncName) {
			continue
		}
		call := calls[tf.Pos(u.Pos.Offset)]
		if call == nil {
			continue
		}
		at := e.fset.Position(call.Pos())
		name := u.SelectorName
		if name == "" {
			name = types.ExprString(call.Fun)
		}
		d := Diagnostic{
			Loc:      Loc{File: at.Filename, Line: max(1, at.Line), Col: max(1, at.Column)},
			Message:  fmt.Sprintf("the error that %s returns is not checked", name),
			Severity: "info", Source: "errcheck", about: u.FuncName,
		}
		if alone[call.Lparen] {
			// Said to be left alone on purpose, it is no longer told of.
			blanks := "_"
			if tuple, ok := view.Info.TypeOf(call).(*types.Tuple); ok && tuple.Len() > 1 {
				blanks += strings.Repeat(", _", tuple.Len()-1)
			}
			d.Fixes = []Fix{{Title: "Leave the error alone on purpose: " + blanks + " = …", Edits: []Edit{{File: at.Filename, Start: at.Offset, End: at.Offset, New: blanks + " = "}}}}
		}
		out = append(out, d)
	}
	return out
}
