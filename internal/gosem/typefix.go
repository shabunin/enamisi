package gosem

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ast/astutil"
)

// fixesFor returns the changes that resolve a type error, where there is an obvious one that
// leaves the rest of the code as it is: a variable or a label that is not used, a := that
// declares nothing.
func (v *View) fixesFor(te types.Error, msg string) []Fix {
	file := v.syntax[v.e.fset.Position(te.Pos).Filename]
	if file == nil || !te.Pos.IsValid() {
		return nil
	}
	path, _ := astutil.PathEnclosingInterval(file, te.Pos, te.Pos)
	if len(path) == 0 {
		return nil
	}
	fset := v.e.fset
	name := fset.Position(te.Pos).Filename
	edit := func(from, to token.Pos, text string) Edit {
		return Edit{File: name, Start: fset.Position(from).Offset, End: fset.Position(to).Offset, New: text}
	}
	one := func(title string, edits ...Edit) []Fix { return []Fix{{Title: title, Edits: edits}} }

	switch {
	case strings.HasPrefix(msg, "declared and not used: "):
		id, ok := path[0].(*ast.Ident)
		if !ok || len(path) < 2 || id.Name != strings.TrimPrefix(msg, "declared and not used: ") {
			return nil
		}
		blank := edit(id.Pos(), id.End(), "_")
		title := fmt.Sprintf("Replace unused %q with `_`", id.Name)
		switch parent := path[1].(type) {
		case *ast.AssignStmt:
			if parent.Tok != token.DEFINE {
				return nil
			}
			if othersBlank(parent.Lhs, id) {
				return one(title, blank, edit(parent.TokPos, parent.TokPos+2, "=")) // nothing new is declared any more
			}
			return one(title, blank)
		case *ast.RangeStmt:
			if parent.Tok != token.DEFINE {
				return nil
			}
			if othersBlank([]ast.Expr{parent.Key, parent.Value}, id) {
				return one(title, blank, edit(parent.TokPos, parent.TokPos+2, "="))
			}
			return one(title, blank)
		case *ast.ValueSpec:
			return one(title, blank)
		}
	case strings.HasPrefix(msg, "label ") && strings.HasSuffix(msg, " declared and not used"):
		for _, n := range path {
			ls, ok := n.(*ast.LabeledStmt)
			if !ok || ls.Label.Pos() != te.Pos || ls.Stmt == nil {
				continue
			}
			// A label on a line of its own goes with the line; otherwise up to its statement.
			from, to := fset.Position(ls.Pos()).Offset, fset.Position(ls.Stmt.Pos()).Offset
			if pf := v.file(name); pf != nil && to <= len(pf.src) {
				src := string(pf.src)
				lineStart := strings.LastIndexByte(src[:from], '\n') + 1
				if nl := strings.IndexByte(src[from:to], '\n'); nl >= 0 && strings.TrimSpace(src[lineStart:from]) == "" &&
					strings.TrimSpace(src[from+len(ls.Label.Name)+1:from+nl]) == "" {
					from, to = lineStart, from+nl+1
				}
			}
			return one("Remove unused label "+ls.Label.Name, Edit{File: name, Start: from, End: to})
		}
	case strings.HasSuffix(msg, " declared and not used"):
		// The variable of a type switch cannot be _: the name goes.
		id, ok := path[0].(*ast.Ident)
		if !ok || len(path) < 3 || id.Name != strings.TrimSuffix(msg, " declared and not used") {
			return nil
		}
		assign, _ := path[1].(*ast.AssignStmt)
		if ts, ok := path[2].(*ast.TypeSwitchStmt); ok && assign != nil && ts.Assign == assign && len(assign.Rhs) == 1 {
			return one(fmt.Sprintf("Remove unused %q", id.Name), edit(assign.Pos(), assign.Rhs[0].Pos(), ""))
		}
	case strings.HasPrefix(msg, "no new variables on left side of :="):
		for _, n := range path {
			switch st := n.(type) {
			case *ast.AssignStmt:
				if st.Tok == token.DEFINE {
					return one("Use = instead of :=", edit(st.TokPos, st.TokPos+2, "="))
				}
			case *ast.RangeStmt:
				if st.Tok == token.DEFINE {
					return one("Use = instead of :=", edit(st.TokPos, st.TokPos+2, "="))
				}
			}
		}
	}
	return nil
}

// othersBlank reports whether every expression of list but id is the blank identifier, or absent.
func othersBlank(list []ast.Expr, id *ast.Ident) bool {
	for _, e := range list {
		if e == nil || e == ast.Expr(id) {
			continue
		}
		if other, ok := e.(*ast.Ident); !ok || other.Name != "_" {
			return false
		}
	}
	return true
}
