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

	// 3. Select statements inside `compute` (lines 16..17, 0-indexed) -> Extract function with AST-analyzed params (a int, b int)!
	exCtx := analysis.AnalyzeCodeActions(osfs, fp, src, 16, 1, 16, 1, 17, 14, true, idx, nil, nil)
	var exAct *analysis.CodeAction
	for i := range exCtx.Actions {
		if exCtx.Actions[i].ID == "extract-func" {
			exAct = &exCtx.Actions[i]
			break
		}
	}
	if exAct == nil || exAct.Edit == nil {
		t.Fatalf("expected extract-func action for selected statements inside compute, got %+v", exCtx.Actions)
	}
	if !strings.Contains(exAct.Edit.NewText, "func computeHelper(a int, b int)") {
		t.Fatalf("expected AST free-variable analysis to infer `(a int, b int)` params, got:\n%s", exAct.Edit.NewText)
	}

	// 4. Token-accurate RenameSymbolInSource skips comments & string literals!
	renameSrc := "package p\n// sum comment\nvar s = \"sum\"\nfunc f() int { sum := 1; return sum }\n"
	renamed, n := analysis.RenameSymbolInSource("f.go", renameSrc, "sum", "total")
	if n != 2 {
		t.Fatalf("expected exactly 2 identifier occurrences renamed (not comment/string), got %d:\n%s", n, renamed)
	}
	if !strings.Contains(renamed, `var s = "sum"`) || !strings.Contains(renamed, "// sum comment") || !strings.Contains(renamed, "total := 1; return total") {
		t.Fatalf("unexpected rename output:\n%s", renamed)
	}
}

func TestApplyChangeSignatureAcrossWorkspace(t *testing.T) {
	root := t.TempDir()
	osfs := fs.NewOSFS()
	calcSrc := `package demo

func Add(a int, b int) int {
	return a + b
}
`
	callerSrc := `package demo

func Run() int {
	return Add(19, 23)
}
`
	calcFile := filepath.Join(root, "calc.go")
	callerFile := filepath.Join(root, "caller.go")
	if err := osfs.WriteFile(calcFile, calcSrc); err != nil {
		t.Fatal(err)
	}
	if err := osfs.WriteFile(callerFile, callerSrc); err != nil {
		t.Fatal(err)
	}

	// Reorder parameters (b int, a int) and add a new parameter with default (scale int = 2)
	updated, fnName, calls, files := analysis.ApplyChangeSignature(osfs, root, calcFile, calcSrc, 2, "b int, a int, scale int = 2")
	if fnName != "Add" || calls != 1 || files != 2 {
		t.Fatalf("expected fnName=Add, calls=1, files=2; got fn=%q calls=%d files=%d", fnName, calls, files)
	}
	if !strings.Contains(updated[calcFile], "func Add(b int, a int, scale int) int") {
		t.Fatalf("expected updated declaration in calc.go, got:\n%s", updated[calcFile])
	}
	if !strings.Contains(updated[callerFile], "Add(23, 19, 2)") {
		t.Fatalf("expected reordered + default-filled call site Add(23, 19, 2) in caller.go, got:\n%s", updated[callerFile])
	}
}
