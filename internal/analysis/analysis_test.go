package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm-ide/internal/fs"
)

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

// A call that is not closed yet makes more syntax errors than the parser reports before it gives
// a file up; the outline and the run targets must stay.
func TestOutlineOfAFileThatIsBeingTyped(t *testing.T) {
	src := "package main\n\nfunc first() {}\n\nfunc main() {\n\tprintln(first.\n" +
		strings.Repeat("\tif true {\n\t\treturn\n\t}\n", 12) + "}\n"
	names := map[string]bool{}
	for _, s := range ExtractFileSymbols("/tmp/typed.go", src) {
		names[s.Name] = true
	}
	if !names["first"] || !names["main"] {
		t.Errorf("outline of a file with an open call: %v", names)
	}
	if got := FindRunTargets("/tmp/typed.go", src); len(got) == 0 {
		t.Error("no run target in a file with an open call")
	}
}

func TestScratchFileRejectsPathTraversal(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("safe"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"x/../../victim", "../evil", "a/b", `a\b`, "..", ".hidden"} {
		if p, err := CreateOrOpenScratchFile(bad, "overwritten"); err == nil {
			t.Fatalf("kind %q unexpectedly succeeded with path %q", bad, p)
		}
	}
	if b, _ := os.ReadFile(victim); string(b) != "safe" {
		t.Fatalf("victim was modified: %q", b)
	}
	p, err := CreateOrOpenScratchFile("sql", "SELECT 1;")
	if err != nil || filepath.Base(p) != "scratch.sql" {
		t.Fatalf("valid custom scratch kind failed: %q (%v)", p, err)
	}
}
