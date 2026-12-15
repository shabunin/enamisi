package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/fs"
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

// What Python documents says nothing about a name in a Go file, and the other way round.
func TestDocumentationOfAnotherLanguageIsNotTold(t *testing.T) {
	nativeDocsMu.Lock()
	old := pyDocsGlobal
	pyDocsGlobal = &NativeDocIndex{ByName: map[string]NativeDocEntry{
		"sum": {Name: "sum", Module: "builtins", Kind: "func", Signature: "sum(iterable, /, start=0)"},
	}}
	nativeDocsMu.Unlock()
	defer func() {
		nativeDocsMu.Lock()
		pyDocsGlobal = old
		nativeDocsMu.Unlock()
	}()
	idx := EmptyIndex(fs.NewOSFS(), t.TempDir())
	goSrc := "package main\n\nfunc main() {\n\tsum := 1\n\t_ = sum\n}\n"
	if sym := ResolveHover(idx.FS, "/tmp/nowhere/main.go", goSrc, 3, 2, idx); sym != nil && strings.Contains(sym.Signature, "iterable") {
		t.Errorf("a variable of a Go file is told as the sum of Python: %+v", sym)
	}
	if sym := hoverSymbolIn(LangPython, "sum", idx); sym == nil || !strings.Contains(sym.Signature, "iterable") {
		t.Errorf("sum in a Python file: %+v", sym)
	}
	if sym := hoverSymbolIn(LangPython, "len", idx); sym != nil && strings.Contains(sym.Signature, "func len") {
		t.Errorf("len of a Python file is told as the len of Go: %+v", sym)
	}
	if sym := HoverSymbol("sum", idx); sym == nil {
		t.Error("asked without a language, every documentation is looked in")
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

func TestUTF8WordScanningEmptyOverlayAndBlankLineQuickFix(t *testing.T) {
	// 1. Multi-byte UTF-8 identifiers and surrounding emoji/CJK must never slice mid-rune.
	const line = "/* 😀 */ привіт_світ.поле + café_2"
	for col := range len(line) + 1 {
		w := WordAt(line, 0, col)
		if !utf8.ValidString(w) {
			t.Fatalf("WordAt at byte %d returned invalid UTF-8 %q", col, w)
		}
		tok, s, e := TokenBoundsAt(line, 0, col)
		if !utf8.ValidString(tok) || (s >= 0 && line[s:e] != tok) {
			t.Fatalf("TokenBoundsAt at byte %d returned %q [%d,%d)", col, tok, s, e)
		}
	}
	idx := strings.Index(line, "привіт_світ")
	if got := WordAt(line, 0, idx+1); got != "привіт_світ.поле" { // mid-rune byte offset!
		t.Fatalf("WordAt mid-rune = %q, want привіт_світ.поле", got)
	}
	if tok, _, _ := TokenBoundsAt(line, 0, idx+1); tok != "привіт_світ" {
		t.Fatalf("TokenBoundsAt mid-rune = %q, want привіт_світ", tok)
	}
	if got := extractTrailingIdent("x + café_2"); got != "café_2" {
		t.Fatalf("extractTrailingIdent = %q, want café_2", got)
	}

	// 2. Empty buffer src == "" must override stale disk file in goSnapshot rather than falling back to disk.
	root := t.TempDir()
	goFile := filepath.Join(root, "main.go")
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module m\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goFile, []byte("package main\n\nfunc DiskOnly() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap := goSnapshot(fs.NewOSFS(), root, goFile, "", nil)
	if snap == nil || snap.Source(goFile) != "" {
		t.Fatalf("empty buffer fell back to disk content: %q", snap.Source(goFile))
	}

	// 3. linesFix over a blank anchor line must refuse Apply if that line changed to non-blank code.
	fix := linesFix("insert import", "package main\n\nfunc main() {}\n", "package main\nimport \"fmt\"\nfunc main() {}\n")
	if fix == nil {
		t.Fatal("expected linesFix")
	}
	if _, ok := fix.Apply([]string{"package main", "var changed = 1", "func main() {}", ""}); ok {
		t.Fatal("blank-line QuickFix overwrote a line that changed since the fix was computed")
	}
	if applied, ok := fix.Apply([]string{"package main", "", "func main() {}", ""}); !ok || applied[1] != `import "fmt"` {
		t.Fatalf("QuickFix failed on matching blank line: ok=%v %v", ok, applied)
	}

	// 4. LRU cap and CloseProject keep goEngines & workspaces bounded.
	for range maxGoEngines + 4 {
		_ = GoEngine(t.TempDir())
	}
	goEngineMu.Lock()
	nEng := len(goEngines)
	goEngineMu.Unlock()
	if nEng > maxGoEngines {
		t.Fatalf("goEngines grew past cap %d: %d", maxGoEngines, nEng)
	}
	CloseProject(root)
}
