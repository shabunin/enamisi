package analysis_test

import (
	"path/filepath"
	"strings"
	"testing"

	"charm-ide/internal/analysis"
	"charm-ide/internal/fs"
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
