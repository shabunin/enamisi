package analysis_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/fs"
)

func TestAnalyzeGoCodeActionsForIfStructFuncAndExtract(t *testing.T) {
	root := t.TempDir()
	osfs := fs.NewOSFS()
	src := `package demo

type User struct {
	UserID   int
	FullName string
}

func check(n int, label string) int {
	if n > 0 {
		return n * 2
	} else {
		return -n
	}
}

func compute(a int, b int) int {
	sum := a + b
	prod := a * b
	return sum + prod
}
`
	fp := filepath.Join(root, "demo.go")
	if err := osfs.WriteFile(fp, src); err != nil {
		t.Fatal(err)
	}
	idx := analysis.IndexProject(osfs, root)

	// 1. Select the whole `if` block (lines 8..12, 0-indexed) -> Invert if + Flatten redundant else!
	ifCtx := analysis.AnalyzeCodeActions(osfs, fp, src, 8, 1, 8, 1, 12, 2, true, idx, nil, nil)
	if ifCtx.NodeKind != "if" {
		t.Fatalf("expected NodeKind=if for selected if block, got %q (summary=%q)", ifCtx.NodeKind, ifCtx.Summary)
	}
	var invertAct, flattenAct *analysis.CodeAction
	for i := range ifCtx.Actions {
		switch ifCtx.Actions[i].ID {
		case "invert-if":
			invertAct = &ifCtx.Actions[i]
		case "flatten-else":
			flattenAct = &ifCtx.Actions[i]
		}
	}
	if invertAct == nil || invertAct.Edit == nil {
		t.Fatalf("expected invert-if action on selected if/else block, got %+v", ifCtx.Actions)
	}
	if !strings.Contains(invertAct.Edit.NewText, "if n <= 0") {
		t.Fatalf("expected invert-if to negate `n > 0` to `n <= 0`, got:\n%s", invertAct.Edit.NewText)
	}
	if flattenAct == nil || flattenAct.Edit == nil {
		t.Fatalf("expected flatten-else action when if-branch ends in return")
	}
	if strings.Contains(flattenAct.Edit.NewText, "} else {") {
		t.Fatalf("expected flatten-else to remove redundant else block, got:\n%s", flattenAct.Edit.NewText)
	}

	// 2. Cursor on struct name `User` (line 2, col 5) -> Constructor, Stringer, JSON tags!
	stCtx := analysis.AnalyzeCodeActions(osfs, fp, src, 2, 5, 0, 0, 0, 0, false, idx, nil, nil)
	var ctorAct, jsonAct *analysis.CodeAction
	for i := range stCtx.Actions {
		switch stCtx.Actions[i].ID {
		case "gen-ctor:User":
			ctorAct = &stCtx.Actions[i]
		case "gen-json-tags:User":
			jsonAct = &stCtx.Actions[i]
		}
	}
	if ctorAct == nil || !strings.Contains(ctorAct.Edit.NewText, "func NewUser(userID int, fullName string) *User") {
		t.Fatalf("expected NewUser constructor from real AST struct fields, got %+v", ctorAct)
	}
	if jsonAct == nil || !strings.Contains(jsonAct.Edit.NewText, "`json:\"user_id\"`") || !strings.Contains(jsonAct.Edit.NewText, "`json:\"full_name\"`") {
		t.Fatalf("expected snake_case json tags on User fields, got %+v", jsonAct)
	}
}

// A variable is not called and implements nothing: the list offers what the name can have.
func TestQuickActionsFitWhatTheNameIs(t *testing.T) {
	root := t.TempDir()
	osfs := fs.NewOSFS()
	src := "package demo\n\ntype User struct{ ID int }\n\nfunc compute(a int, b int) int {\n\tsum := a + b\n\treturn sum\n}\n"
	fp := filepath.Join(root, "demo.go")
	if err := osfs.WriteFile(filepath.Join(root, "go.mod"), "module demo\n\ngo 1.24\n"); err != nil {
		t.Fatal(err)
	}
	if err := osfs.WriteFile(fp, src); err != nil {
		t.Fatal(err)
	}
	idx := analysis.IndexProject(osfs, root)
	analysis.WarmGo(osfs, root, []string{fp}, nil)
	offered := func(line, col int) string {
		var ids []string
		for _, a := range analysis.AnalyzeCodeActions(osfs, fp, src, line, col, 0, 0, 0, 0, false, idx, nil, nil).Actions {
			if a.ID == "call-hierarchy" || a.ID == "find-impls" || a.ID == "find-refs" {
				ids = append(ids, a.ID)
			}
		}
		return strings.Join(ids, " ")
	}
	for _, tc := range []struct {
		what      string
		line, col int
		want      string
	}{
		{"the local variable sum", 5, 2, "find-refs"},
		{"the parameter a", 4, 13, "find-refs"},
		{"the function compute", 4, 6, "find-refs call-hierarchy find-impls"},
		{"the struct User", 2, 6, "find-refs find-impls"},
		{"the field ID", 2, 18, "find-refs"},
	} {
		if got := offered(tc.line, tc.col); got != tc.want {
			t.Errorf("on %s: %q, want %q", tc.what, got, tc.want)
		}
	}
}

func TestJSONTagsBeforeTrailingComment(t *testing.T) {
	osfs := fs.NewOSFS()
	src := "package demo\n\ntype User struct {\n\tFirstName string // user name\n}\n"
	ctx := analysis.AnalyzeCodeActions(osfs, "/tmp/demo.go", src, 2, 6, 0, 0, 0, 0, false, nil, nil, nil)
	for _, a := range ctx.Actions {
		if strings.HasPrefix(a.ID, "gen-json-tags:") && a.Edit != nil {
			if !strings.Contains(a.Edit.NewText, "`json:\"first_name\"` // user name") {
				t.Fatalf("JSON tag was placed inside trailing comment:\n%s", a.Edit.NewText)
			}
			return
		}
	}
	t.Fatal("gen-json-tags action not offered")
}
