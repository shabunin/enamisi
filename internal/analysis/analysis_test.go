package analysis

import (
	"path/filepath"
	"strings"
	"testing"

	"charm-ide/internal/fs"
)

func TestAnalyzeFileGoUnusedVarsAndScopes(t *testing.T) {
	t.Run("detects multiple unused vars like screenshot hello friend", func(t *testing.T) {
		src := `package main

import (
	"fmt"
	"runtime"
)

func main() {
	calc := NewCalculator(2)
	sum := Add(19, 23)
	fib10 := Fib(10)

	hello, friend := 1, 2

	fmt.Printf("Running Go %s on %s/%s inside\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	fmt.Println(calc.Compute("Add(19, 23)", sum))
	fmt.Println(calc.Compute("Fib(10)", fib10))
}
`
		diags := AnalyzeFile("/workspace/go/main.go", src)
		var unused []Diagnostic
		for _, d := range diags {
			if d.Code == "GO-UNUSED" {
				unused = append(unused, d)
			}
		}
		if len(unused) != 2 {
			t.Fatalf("expected 2 GO-UNUSED diagnostics, got %d: %+v", len(unused), diags)
		}
		if unused[0].Line != 13 || unused[0].Col != 2 || unused[0].Message != "declared and not used: hello" {
			t.Fatalf("unexpected first GO-UNUSED: %+v", unused[0])
		}
		if unused[1].Line != 13 || unused[1].Col != 9 || unused[1].Message != "declared and not used: friend" {
			t.Fatalf("unexpected second GO-UNUSED: %+v", unused[1])
		}
		if unused[0].Fix == nil || unused[0].Fix.Replacement != "\t_, friend := 1, 2" {
			t.Fatalf("unexpected fix for hello: %+v", unused[0].Fix)
		}

		// Apply first QuickFix -> only friend remains unused, and its QuickFix must turn `:=` into `=`
		lines := strings.Split(src, "\n")
		lines[unused[0].Line-1] = unused[0].Fix.Replacement
		srcAfter1 := strings.Join(lines, "\n")
		diags2 := AnalyzeFile("/workspace/go/main.go", srcAfter1)
		if len(diags2) != 1 || diags2[0].Code != "GO-UNUSED" || diags2[0].Message != "declared and not used: friend" {
			t.Fatalf("expected only friend unused after first fix, got %+v", diags2)
		}
		if diags2[0].Fix == nil || diags2[0].Fix.Replacement != "\t_, _ = 1, 2" {
			t.Fatalf("expected second fix to convert := to = when all LHS blank, got %+v", diags2[0].Fix)
		}

		lines[diags2[0].Line-1] = diags2[0].Fix.Replacement
		diags3 := AnalyzeFile("/workspace/go/main.go", strings.Join(lines, "\n"))
		if len(diags3) != 0 {
			t.Fatalf("expected 0 diagnostics after fixing both unused vars, got %+v", diags3)
		}
	})

	t.Run("handles shadowing closures write-only assign range switch select and redeclarations", func(t *testing.T) {
		src := `package main

import "fmt"

func demo(paramUnused int, ch chan int) {
	outerUnused := 10
	// Closure param shadows outerUnused; outerUnused must remain unused
	fn := func(outerUnused int) {
		fmt.Println(outerUnused)
	}
	fn(1)

	// Pure write-only assignment does not count as usage
	writeOnly := 0
	writeOnly = 42

	// IncDec and compound assignments count as usage
	incUsed := 0
	incUsed++
	compUsed := 1
	compUsed += 2

	// Local var declaration unused vs used
	var localVarUnused string

	// Loop & range scopes
	for i := 0; i < 3; i++ {
	}
	items := []int{1, 2}
	for idx, val := range items {
		_ = idx
		_ = val
	}
	for k, v := range items {
		_ = k
		_ = v
	}
	for unusedKey := range items {
	}

	// Switch / select scopes
	switch v := any(1).(type) {
	case int:
		_ = v
	}
	select {
	case recv := <-ch:
		_ = recv
	default:
	}

	// Struct literal field key must not mark local variable with same name used
	type pt struct{ x int }
	x := 99
	p := pt{x: 1}
	fmt.Println(p)

	// No new variables on left side of :=
	dup := 1
	dup := 2
	_ = dup
	_ = localVarUnused
}
`
		// Re-check keeping localVarUnused actually unused, and dup := 2 flagged
		src = strings.Replace(src, "\t_ = localVarUnused\n", "", 1)

		diags := AnalyzeFile("/workspace/demo.go", src)
		wantMsgs := map[string]bool{
			"declared and not used: outerUnused":    false,
			"declared and not used: writeOnly":      false,
			"declared and not used: localVarUnused": false,
			"declared and not used: unusedKey":      false,
			"declared and not used: x":              false,
			"no new variables on left side of :=":   false,
		}
		for _, d := range diags {
			if _, ok := wantMsgs[d.Message]; !ok {
				t.Fatalf("unexpected diagnostic: %+v", d)
			}
			wantMsgs[d.Message] = true
		}
		for msg, seen := range wantMsgs {
			if !seen {
				t.Fatalf("missing expected diagnostic %q; got %+v", msg, diags)
			}
		}
	})

	t.Run("detects redeclarations and avoids false positives on init and methods", func(t *testing.T) {
		src := `package main

type Box struct{ v int }

func (b *Box) Val() int { return b.v }
func (b Box) Val2() int { return b.v }

func init() {}
func init() {}

func helper() {}
func helper() {}
`
		diags := AnalyzeFile("/workspace/redecl.go", src)
		if len(diags) != 1 || diags[0].Code != "GO-REDECL" || diags[0].Message != "helper redeclared in this block" {
			t.Fatalf("expected exactly 1 GO-REDECL for helper, got %+v", diags)
		}
	})

	t.Run("does not emit false unused locals while line syntax is incomplete", func(t *testing.T) {
		src := `package main

import "fmt"

func main() {
	x := 1
	fmt.Println(
}
`
		diags := AnalyzeFile("/workspace/partial.go", src)
		for _, d := range diags {
			if d.Code == "GO-UNUSED" || d.Code == "GO-DECL" {
				t.Fatalf("did not expect %s during incomplete syntax: %+v", d.Code, d)
			}
		}
	})

	t.Run("exposes multiple GO-UNUSED QuickFixes on the same line", func(t *testing.T) {
		src := "package main\nfunc main() {\n\thello, friend := 1, 2\n}\n"
		diags := AnalyzeFile("/workspace/main.go", src)
		ctx := AnalyzeCodeActions(nil, "/workspace/main.go", src, 2, 1, 2, 1, 2, 1, false, nil, diags, nil)
		fixCount := 0
		for _, act := range ctx.Actions {
			if act.Kind == ActionKindDiagnosticFix {
				fixCount++
			}
		}
		if fixCount != 2 {
			t.Fatalf("expected 2 distinct QuickFix actions on same line, got %d (%+v)", fixCount, ctx.Actions)
		}
	})
}

func TestAnalyzeFileGoAssignReturnFlowSwitch(t *testing.T) {
	src := `package main

func missingRet(x int) int {
	if x > 0 {
		return x
	}
}

func voidRet() {
	return 1
}

func badExplicitRet() (int, int) {
	return 1
}

func validTerminating(cond bool) int {
	if cond {
		return 1
	} else {
		return 2
	}
}

func validLoop(m map[string]int, pair func() (int, int)) (a int) {
	x, ok := m["k"]
	p1, p2 := pair()
	_, _, _ = x, ok, p1
	_ = p2
	for {
		return
	}
}

func badFlowAndAssign(n int) {
	a, b := 1
	_, _ = a, b

	break
	continue
unusedLbl:
	for i := 0; i < n; i++ {
		if i == 1 {
			break
		}
	}
dupLbl:
	goto missingLbl
dupLbl:
	_ = validTerminating(true)

	switch n {
	case 1:
	default:
	default:
	}
}
`
	diags := AnalyzeFile("/workspace/flow.go", src)
	want := map[string]bool{
		"missing return":                                false,
		"too many return values":                        false,
		"not enough return values":                      false,
		"assignment mismatch: 2 variables but 1 values": false,
		"break is not in a loop, switch, or select":     false,
		"continue is not in a loop":                     false,
		"label unusedLbl defined and not used":          false,
		"label dupLbl defined and not used":             false,
		"label dupLbl already defined":                  false,
		"label missingLbl not defined":                  false,
		"multiple defaults in switch":                   false,
	}
	for _, d := range diags {
		if _, expected := want[d.Message]; expected {
			want[d.Message] = true
		} else if d.Code != "GO-UNUSED" {
			t.Fatalf("unexpected diagnostic: %+v", d)
		}
	}
	for msg, seen := range want {
		if !seen {
			t.Fatalf("missing expected diagnostic %q; got %+v", msg, diags)
		}
	}
}

func TestAnalyzeGoPackageTypesAndCompilerParser(t *testing.T) {
	root := t.TempDir()
	osfs := fs.NewOSFS()
	calcSrc := `package main

func Add(a, b int) int { return a + b }
`
	mainSrc := `package main

import "fmt"

func main() {
	ok := Add(1, 2)
	var n int = "oops"
	fmt.Println(ok, n, unknownVar, Add(1))
}
`
	calcPath := filepath.Join(root, "calculator.go")
	mainPath := filepath.Join(root, "main.go")
	if err := osfs.WriteFile(calcPath, calcSrc); err != nil {
		t.Fatal(err)
	}
	if err := osfs.WriteFile(mainPath, mainSrc); err != nil {
		t.Fatal(err)
	}

	diags, _ := AnalyzeGoPackage(osfs, root, mainPath, mainSrc, nil, true)
	var hasType, hasUndef, hasArgs bool
	for _, d := range diags {
		if d.Code == "GO-UNDEF" && strings.Contains(d.Message, "Add") {
			t.Fatalf("sibling file function Add should resolve without undefined error: %+v", d)
		}
		if d.Code == "GO-TYPE" && strings.Contains(d.Message, "cannot use") {
			hasType = true
		}
		if d.Code == "GO-UNDEF" && strings.Contains(d.Message, "unknownVar") {
			hasUndef = true
		}
		if strings.Contains(d.Message, "not enough arguments") {
			hasArgs = true
		}
	}
	if !hasType || !hasUndef || !hasArgs {
		t.Fatalf("expected type mismatch, undefined var, and arg-count diagnostics; got %+v", diags)
	}

	// Compiler stderr parser
	parsed := ParseCompilerOutputDiagnostics(root, mainPath, []string{
		"# demo",
		"./main.go:7:2: declared and not used: hello",
		"./main.go:8:14: cannot use \"oops\" as int value",
	})
	if len(parsed[mainPath]) != 2 {
		t.Fatalf("expected 2 parsed compiler diagnostics for %s, got %+v", mainPath, parsed)
	}
}

func TestAnalyzePythonNativeUndefAndUnused(t *testing.T) {
	if ResolveNativeTool("python3") == "" {
		t.Skip("python3 not installed")
	}
	src := `import os

class Greeter:
    def greet(self, name):
        unused_temp = 42
        items = [x * 2 for x in range(3)]
        return f"hi {name} {len(items)} {missing_ident} {os.getpid()}"
`
	diags := AnalyzePythonNative("/workspace/app.py", src)
	var hasUndef, hasUnused bool
	for _, d := range diags {
		if d.Code == "PY-UNDEF" && strings.Contains(d.Message, "'missing_ident'") {
			hasUndef = true
		}
		if d.Code == "PY-UNUSED" && strings.Contains(d.Message, "'unused_temp'") {
			hasUnused = true
		}
		for _, allowed := range []string{"'len'", "'items'", "'os'", "'name'", "'x'"} {
			if d.Code == "PY-UNDEF" && strings.Contains(d.Message, allowed) {
				t.Fatalf("false positive PY-UNDEF: %+v", d)
			}
		}
	}
	if !hasUndef || !hasUnused {
		t.Fatalf("expected PY-UNDEF for missing_ident and PY-UNUSED for unused_temp; got %+v", diags)
	}
}

func TestAnalyzeGoStructuralAuditOhMyGoRules(t *testing.T) {
	src := `package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"
)

type Counter struct {
	mu sync.Mutex
}

func (m sync.Mutex) BadRecv() {}

func Worker(name string, ctx context.Context, lock sync.RWMutex) error {
	_ = name
	_ = lock
	for i := 0; i < 3; i++ {
		f, _ := os.Open("test.txt")
		defer f.Close()
		<-time.After(time.Second)
	}
	go func() {
		for {
			_ = 1
		}
	}()
	c2 := context.Background()
	_ = c2
	_, err := os.Stat("missing")
	if err != nil {
		return fmt.Errorf("stat failed: %v", err)
	}
	return nil
}
`
	diags := AnalyzeFile("/workspace/audit_demo.go", src)
	wantCodes := map[string]bool{
		"GO-MUTEX-COPY":     false,
		"GO-CTX-ORDER":      false,
		"GO-DEFER-LOOP":     false,
		"GO-TIME-AFTER":     false,
		"GO-GOROUTINE-LEAK": false,
		"GO-CTX-BG":         false,
		"GO-ERR-WRAP":       false,
	}
	var wrapFix *QuickFix
	for _, d := range diags {
		if _, ok := wantCodes[d.Code]; ok {
			wantCodes[d.Code] = true
		}
		if d.Code == "GO-ERR-WRAP" && d.Fix != nil {
			wrapFix = d.Fix
		}
	}
	for code, seen := range wantCodes {
		if !seen {
			t.Fatalf("expected structural audit diagnostic %s, got: %+v", code, diags)
		}
	}
	if wrapFix == nil || !strings.Contains(wrapFix.Replacement, `"stat failed: %w"`) {
		t.Fatalf("expected automatic %%w QuickFix on GO-ERR-WRAP, got: %+v", wrapFix)
	}
}

func TestAnalyzeGoNilDerefAndStructPadding(t *testing.T) {
	src := `package main

import "os"

type PaddedRecord struct {
	flagA bool
	count int64
	flagB bool
	items []string
	flagC uint8
}

func InspectFile(path string) int {
	info, err := os.Stat(path)
	sz := info.Size()
	if err != nil {
		return 0
	}
	var ptr *PaddedRecord
	if ptr == nil {
		_ = ptr.count
	}
	return int(sz)
}
`
	diags := AnalyzeFile("/workspace/nil_pad.go", src)
	var nilCount int
	var hasPad bool
	var padMsg string
	for _, d := range diags {
		switch d.Code {
		case "GO-NIL-DEREF":
			nilCount++
		case "GO-STRUCT-PAD":
			hasPad = true
			padMsg = d.Message
		}
	}
	if nilCount < 2 {
		t.Fatalf("expected at least 2 GO-NIL-DEREF diagnostics (unchecked err + inside nil branch), got %d: %+v", nilCount, diags)
	}
	if !hasPad || !strings.Contains(padMsg, "56B") || !strings.Contains(padMsg, "40B") {
		t.Fatalf("expected GO-STRUCT-PAD showing 56B -> 40B, got hasPad=%v msg=%q (diags=%+v)", hasPad, padMsg, diags)
	}
}
