package analysis_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/fs"
)

func TestComputeSelectionLadderAndExtend(t *testing.T) {
	src := `package main

import "fmt"

func Compute(a, b int) int {
	if a > 0 {
		sum := a + b
		fmt.Println(sum)
		return sum
	}
	return 0
}
`
	// Cursor on "sum" inside `fmt.Println(sum)` on line 7 (0-indexed)
	ladder := analysis.ComputeSelectionLadder("main.go", src, 7, 15)
	if len(ladder) < 5 {
		t.Fatalf("expected rich AST selection ladder (>=5 levels), got %d: %+v", len(ladder), ladder)
	}
	if !strings.Contains(ladder[0].Label, "sum") {
		t.Fatalf("expected innermost span to be identifier sum, got %q", ladder[0].Label)
	}

	// Step through NextExtendedSelection from no selection up to the full file
	curStartL, curStartC, curEndL, curEndC := 0, 0, 0, 0
	hasSel := false
	steps := 0
	for {
		sp, ok := analysis.NextExtendedSelection("main.go", src, 7, 15, curStartL, curStartC, curEndL, curEndC, hasSel)
		if !ok {
			break
		}
		hasSel = true
		curStartL, curStartC, curEndL, curEndC = sp.StartLine, sp.StartCol, sp.EndLine, sp.EndCol
		steps++
		if steps > 20 {
			t.Fatalf("selection ladder did not terminate")
		}
	}
	if steps < 4 {
		t.Fatalf("expected at least 4 progressive AST expansion steps, got %d", steps)
	}
}

func TestPostfixCompletionGoCAndPython(t *testing.T) {
	// 1. Go `.nn`
	goLines := []string{"package main", "func main() {", "\terr.nn", "}"}
	res := analysis.TryExpandPostfix("main.go", goLines, 2, len(goLines[2]), "\t")
	if !res.Applied || !strings.Contains(strings.Join(res.NewLines, "\n"), "if err != nil {") {
		t.Fatalf("expected Go err.nn postfix expansion, got applied=%v lines=%v", res.Applied, res.NewLines)
	}

	// 2. Go `.for`
	goFor := []string{"\tusers.for"}
	resFor := analysis.TryExpandPostfix("main.go", goFor, 0, len(goFor[0]), "\t")
	if !resFor.Applied || !strings.Contains(resFor.NewLines[0], "for _, user := range users {") {
		t.Fatalf("expected Go users.for postfix expansion, got %v", resFor.NewLines)
	}

	// 3. C `.nn`
	cLines := []string{"    ptr.nn"}
	resC := analysis.TryExpandPostfix("main.c", cLines, 0, len(cLines[0]), "    ")
	if !resC.Applied || !strings.Contains(resC.NewLines[0], "if (ptr != NULL) {") {
		t.Fatalf("expected C ptr.nn postfix expansion, got %v", resC.NewLines)
	}

	// 4. Python `.print`
	pyLines := []string{"    total.print"}
	resPy := analysis.TryExpandPostfix("app.py", pyLines, 0, len(pyLines[0]), "    ")
	if !resPy.Applied || resPy.NewLines[0] != "    print(total)" {
		t.Fatalf("expected Python total.print expansion, got %v", resPy.NewLines)
	}
}

func TestCallHierarchyAndImplementations(t *testing.T) {
	root := t.TempDir()
	osfs := fs.NewOSFS()
	code := `package main

type Adder interface {
	Add(a int, b int) int
}

type FastCalc struct{}

func (f *FastCalc) Add(a int, b int) int {
	return helperAdd(a, b)
}

func helperAdd(x, y int) int {
	return x + y
}

func main() {
	c := &FastCalc{}
	_ = c.Add(2, 3)
}
`
	fp := filepath.Join(root, "main.go")
	_ = osfs.WriteFile(fp, code)
	idx := analysis.IndexProject(osfs, root)

	// 1. Call Hierarchy on Add (line 8, 0-indexed, col 19)
	ch := analysis.BuildCallHierarchy(osfs, root, idx, fp, code, 8, 20)
	if ch.TargetName != "Add" {
		t.Fatalf("expected target Add, got %q", ch.TargetName)
	}
	if len(ch.Callers) == 0 || ch.Callers[0].FuncName != "main" {
		t.Fatalf("expected main to be incoming caller of Add, got %+v", ch.Callers)
	}
	if len(ch.Callees) == 0 || ch.Callees[0].FuncName != "helperAdd" {
		t.Fatalf("expected helperAdd to be outgoing callee of Add, got %+v", ch.Callees)
	}

	// 2. FindImplementations on Adder interface (line 2, col 6)
	target, impls := analysis.FindImplementations(osfs, root, idx, fp, code, 2, 6)
	if target != "Adder" || len(impls) == 0 {
		t.Fatalf("expected FastCalc to implement Adder, got target=%q impls=%+v", target, impls)
	}
	foundStruct := false
	for _, im := range impls {
		if strings.Contains(im.Label, "FastCalc") {
			foundStruct = true
		}
	}
	if !foundStruct {
		t.Fatalf("expected FastCalc in Adder implementations: %+v", impls)
	}
}

func TestNativeHTTPClientScratchAndTodos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","method":"` + r.Method + `"}`))
	}))
	defer srv.Close()

	httpSrc := "### Health Check\nGET " + srv.URL + "/health\nAccept: application/json\n"
	lines, summary := analysis.ExecuteHTTPRequestAt(httpSrc, 2)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(summary, "200 OK") || !strings.Contains(joined, `"status": "ok"`) {
		t.Fatalf("expected real HTTP 200 OK with pretty JSON body, got summary=%q body=%q", summary, joined)
	}

	// Scratch file creation
	t.Setenv("ENAMISI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	scratchPath, err := analysis.CreateOrOpenScratchFile("go", `fmt.Println("scratch test")`)
	if err != nil || !strings.HasSuffix(scratchPath, "scratch.go") {
		t.Fatalf("expected scratch.go creation, got path=%q err=%v", scratchPath, err)
	}

	// TODO scanner
	root := t.TempDir()
	osfs := fs.NewOSFS()
	_ = osfs.WriteFile(filepath.Join(root, "task.go"), "package main\n// TODO: optimize loop\n// FIXME: handle nil\n")
	todos := analysis.ScanWorkspaceTodos(osfs, root, nil)
	if len(todos) != 2 || todos[0].Tag != "TODO" || todos[1].Tag != "FIXME" {
		t.Fatalf("expected 2 workspace TODOs, got %+v", todos)
	}
}
