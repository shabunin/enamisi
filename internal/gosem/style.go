package gosem

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/fieldalignment"
	"golang.org/x/tools/go/analysis/passes/modernize"
	"golang.org/x/tools/go/types/typeutil"
)

// styleAnalyzers are right about the code, but the code they report is not wrong: they suggest a
// way to write it that many prefer. They run only when asked for.
var styleAnalyzers = []*analysis.Analyzer{fieldalignment.Analyzer, ctxFirstAnalyzer, errWrapAnalyzer}

// ctxFirstAnalyzer reports a context.Context that is not the first parameter of its function.
var ctxFirstAnalyzer = &analysis.Analyzer{
	Name: "ctxfirst",
	Doc:  "report a context.Context that is not the first parameter",
	Run: func(pass *analysis.Pass) (any, error) {
		for _, f := range pass.Files {
			for _, d := range f.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				obj, _ := pass.TypesInfo.Defs[fn.Name].(*types.Func)
				if obj == nil {
					continue
				}
				// Tests pass *testing.T before it.
				params := obj.Signature().Params()
				lead := 0
				for lead < params.Len() && isTestingParam(params.At(lead).Type()) {
					lead++
				}
				for i := range params.Len() {
					if p := params.At(i); isNamedType(p.Type(), "context", "Context") {
						if i > lead && p.Pos().IsValid() {
							pass.Reportf(p.Pos(), "context.Context should be the first parameter of %s", fn.Name.Name)
						}
						break
					}
				}
			}
		}
		return nil, nil
	},
}

// isTestingParam reports whether t is what tests pass first: *testing.T and its like.
func isTestingParam(t types.Type) bool {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	for _, name := range []string{"T", "B", "F", "TB"} {
		if isNamedType(t, "testing", name) {
			return true
		}
	}
	return false
}

func isNamedType(t types.Type, pkg, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Name() == name && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg
}

var errorInterface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

// errWrapAnalyzer reports a fmt.Errorf that formats an error with %v or %s, which hides it from
// errors.Is and errors.As, and offers %w.
var errWrapAnalyzer = &analysis.Analyzer{
	Name: "errwrap",
	Doc:  "report fmt.Errorf that formats an error without %w",
	Run: func(pass *analysis.Pass) (any, error) {
		for _, f := range pass.Files {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) < 2 || call.Ellipsis.IsValid() {
					return true
				}
				if fn, _ := typeutil.Callee(pass.TypesInfo, call).(*types.Func); fn == nil || fn.FullName() != "fmt.Errorf" {
					return true
				}
				tv := pass.TypesInfo.Types[call.Args[0]]
				if tv.Value == nil || tv.Value.Kind() != constant.String {
					return true
				}
				verbs, ok := formatVerbs(constant.StringVal(tv.Value))
				if !ok || len(verbs) != len(call.Args)-1 {
					return true
				}
				at := -1
				for i, v := range verbs {
					if v.verb == 'w' {
						return true // it wraps already
					}
					t := pass.TypesInfo.TypeOf(call.Args[i+1])
					if t == nil || !types.Implements(t, errorInterface) {
						continue
					}
					if at >= 0 || !v.plain || v.verb != 'v' && v.verb != 's' {
						return true // more than one error, or one that is formatted in its own way
					}
					at = i
				}
				if at < 0 {
					return true
				}
				d := analysis.Diagnostic{
					Pos: call.Args[at+1].Pos(), End: call.Args[at+1].End(),
					Message: "fmt.Errorf formats this error with %" + string(verbs[at].verb) + "; with %w, errors.Is and errors.As see it",
				}
				// The verb is replaced where it stands in the source, if it can be found there.
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING && len(lit.Value) >= 2 {
					if raw, ok := formatVerbs(lit.Value[1 : len(lit.Value)-1]); ok && sameVerbs(raw, verbs) {
						start := lit.Pos() + token.Pos(1+raw[at].start)
						d.SuggestedFixes = []analysis.SuggestedFix{{
							Message:   "Wrap error with %w in fmt.Errorf",
							TextEdits: []analysis.TextEdit{{Pos: start, End: start + 2, NewText: []byte("%w")}},
						}}
					}
				}
				pass.Report(d)
				return true
			})
		}
		return nil, nil
	},
}

// formatVerb is a verb of a format string: where it starts, and whether it is the bare %x.
type formatVerb struct {
	start int
	verb  rune
	plain bool
}

// formatVerbs returns the verbs of a format string that take one argument each, in order. It
// fails for a format that picks its arguments by index or takes a width from them.
func formatVerbs(format string) ([]formatVerb, bool) {
	var out []formatVerb
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		start := i
		i++
		for i < len(format) && strings.IndexByte("+-# 0123456789.", format[i]) >= 0 {
			i++
		}
		if i >= len(format) || format[i] == '[' || format[i] == '*' {
			return nil, false
		}
		r, size := utf8.DecodeRuneInString(format[i:])
		if r != '%' {
			out = append(out, formatVerb{start: start, verb: r, plain: i == start+1})
		}
		i += size - 1
	}
	return out, true
}

func sameVerbs(a, b []formatVerb) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].verb != b[i].verb || a[i].plain != b[i].plain {
			return false
		}
	}
	return true
}

var (
	reGeneratedLine = regexp.MustCompile(`(?m)^// Code generated .* DO NOT EDIT\.$`)
	rePackageClause = regexp.MustCompile(`(?m)^package\s`)
)

// isGenerated reports whether src says, before its package clause, that a program wrote it.
func isGenerated(src string) bool {
	head := src
	if loc := rePackageClause.FindStringIndex(src); loc != nil {
		head = src[:loc[0]]
	}
	return reGeneratedLine.MatchString(head)
}

// quietFindings leaves out the findings of analyzers that nobody can act on, or that were
// answered already: those in generated files, and those on lines that say //nolint.
func (s *Snapshot) quietFindings(file string, list []Diagnostic) []Diagnostic {
	quiet := Quiet(file, s.Source(file))
	kept := list[:0:0]
	for _, d := range list {
		if !quiet(d.Line) {
			kept = append(kept, d)
		}
	}
	return kept
}

// Quiet returns, for a file and its text, whether the findings on a line are left out: all those
// of a generated Go file, and those on lines that say //nolint. Lines count from 1.
func Quiet(file, src string) func(line int) bool {
	if strings.HasSuffix(file, ".go") && isGenerated(src) {
		return func(int) bool { return true }
	}
	if !strings.Contains(src, "//nolint") {
		return func(int) bool { return false }
	}
	lines := strings.Split(src, "\n")
	return func(line int) bool {
		return line >= 1 && line <= len(lines) && strings.Contains(lines[line-1], "//nolint")
	}
}

// RunsAnalyzer reports whether Analyze runs an analyzer of this name, with or without the ones
// that are a matter of taste.
func RunsAnalyzer(name string) bool {
	for _, list := range [][]*analysis.Analyzer{vetAnalyzers, modernize.Suite, styleAnalyzers} {
		for _, a := range list {
			if a.Name == name {
				return true
			}
		}
	}
	return false
}
