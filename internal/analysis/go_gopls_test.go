package analysis

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/lsp"
	"github.com/shabunin/enamisi/internal/platform"
)

// goplsProject writes a small module for gopls to look at, and returns its root and main file.
func goplsProject(t *testing.T, src string) (root, file string) {
	t.Helper()
	if platform.ResolveTool("gopls") == "" {
		t.Skip("gopls is not installed")
	}
	root = t.TempDir()
	file = filepath.Join(root, "main.go")
	for name, text := range map[string]string{"go.mod": "module demo\n\ngo 1.22\n", "main.go": src} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, file
}

const goplsDemo = `package main

import (
	"fmt"
	"io/ioutil"
	"os"
)

func greet(name string /* имя 𝄞 */, loud bool) string {
	return "hello, " + name
}

func size(path string) int {
	data, _ := ioutil.ReadFile(path)
	return len(data)
}

func quiet(n int, spare int) int { //nolint
	return n
}

func main() {
	fmt.Printf("%d\n", greet("Ünïcödé", true), size(os.Args[0]), quiet(1, 2))
}
`

func TestGoplsAddsWhatWeDoNotFind(t *testing.T) {
	root, file := goplsProject(t, goplsDemo)
	ours := AnalyzeGoVet(osFS, root, file, goplsDemo, nil, GoChecks{})[file]
	if !strings.Contains(codes(ours), "GO-VET-PRINTF") {
		t.Fatalf("our analyzers find the wrong Printf: %s", codes(ours))
	}
	for _, mode := range []string{GoplsSave, GoplsLive} {
		found := GoplsFindings(mode, root, file, goplsDemo, nil, []string{file}, ours)
		got := codes(found)
		if !strings.Contains(got, "GOPLS-UNUSEDPARAMS:9") || !strings.Contains(got, "GOPLS-DEPRECATED:14") {
			t.Fatalf("%s: gopls finds the unused parameter and the deprecated call: %s", mode, got)
		}
		// What is ours, or the type checker's, or was answered, is not told twice.
		if strings.Contains(got, "PRINTF") || strings.Contains(got, ":17") || strings.Contains(got, "COMPILER") {
			t.Errorf("%s: told what was not asked: %s", mode, got)
		}
		for _, d := range found {
			if d.Severity != SevInfo {
				t.Errorf("%s: advice is not a problem: %+v", mode, d)
			}
			if d.Code != "GOPLS-UNUSEDPARAMS" {
				continue
			}
			if want := strings.Index(strings.Split(goplsDemo, "\n")[8], "loud") + 1; d.Col != want {
				t.Errorf("%s: column of loud is %d, in bytes: %d", mode, want, d.Col)
			}
			if d.Fix == nil {
				t.Fatalf("%s: no fix for %s", mode, d.Message)
			}
			if next := applied(t, goplsDemo, d); !strings.Contains(next, "func greet(name string /* имя 𝄞 */, _ bool) string {") {
				t.Errorf("%s: fix %q gave:\n%s", mode, d.Fix.Title, next)
			}
		}
		if running := GoplsRunning(); running != (mode == GoplsLive) {
			t.Errorf("%s: gopls kept running: %v", mode, running)
		}
	}
	// Turned off, it is not asked, and the one that was kept is let go.
	if found := GoplsFindings(GoplsOff, root, file, goplsDemo, nil, nil, ours); found != nil || GoplsRunning() {
		t.Errorf("off: %v, running %v", found, GoplsRunning())
	}
}

func TestGoplsSeesWhatChanged(t *testing.T) {
	const mainSrc = "package main\n\nimport \"demo/lib\"\n\nfunc main() { lib.Old() }\n"
	root, file := goplsProject(t, mainSrc)
	other := filepath.Join(root, "lib", "lib.go")
	write := func(src string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(other, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	defer StopGopls()
	check := func(src string) string {
		return codes(GoplsFindings(GoplsLive, root, file, src, nil, []string{file, other}, nil))
	}
	write("package lib\n\n// Deprecated: use New.\nfunc Old() {}\n")
	if got := check(mainSrc); got != "GOPLS-DEPRECATED:5" {
		t.Fatalf("deprecated call: %q", got)
	}
	// A file that is not open changes on disk while gopls runs.
	write("package lib\n\n// Old is as good as new.\nfunc Old() {}\n")
	if got := check(mainSrc); got != "" {
		t.Errorf("the call is not deprecated any more: %q", got)
	}
	// And the text that is being edited changes.
	edited := mainSrc + "\nfunc spare(m int) { println() }\n"
	if got := check(edited); !strings.Contains(got, "GOPLS-UNUSEDPARAMS:7") {
		t.Errorf("unused parameter of the text being edited: %q", got)
	}
}

func TestGoplsDoesNotRepeatUs(t *testing.T) {
	at := lsp.Range{Start: lsp.Position{Line: 2, Col: 4}}
	for _, c := range []struct {
		source   string
		severity int
		code     string
		sev      DiagnosticSeverity
	}{
		{"compiler", 1, "", ""},   // the type checker's
		{"go list", 1, "", ""},    // and the loader's
		{"unusedfunc", 3, "", ""}, // we know of assembly
		{"printf", 2, "", ""},     // we run it
		{"copylocks", 2, "", ""},  // under another name
		{"minmax", 4, "", ""},     // and those that modernize
		{"SA4010", 2, "GOPLS-SA4010", SevWarning},
		{"SA4010", 3, "GOPLS-SA4010", SevInfo},
		{"SA4006", 2, "GOPLS-SA4006", SevInfo}, // a value that nothing reads is seldom a mistake
		{"SA6002", 2, "GOPLS-SA6002", SevInfo}, // and what could run faster is none
		{"unusedparams", 3, "GOPLS-UNUSEDPARAMS", SevInfo},
		{"writestring", 2, "GOPLS-WRITESTRING", SevInfo}, // advice, whatever it is called there
		{"QF1003", 3, "GOPLS-QF1003", SevInfo},
	} {
		d, ok := goplsFinding("a.go", lsp.Diagnostic{Source: c.source, Severity: c.severity, Message: "words\nand more", Range: at})
		if ok != (c.code != "") || ok && (d.Code != c.code || d.Severity != c.sev || d.Line != 3 || d.Col != 5 || d.Message != "words") {
			t.Errorf("%s: %+v, %v", c.source, d, ok)
		}
	}
	ours := []Diagnostic{{Code: "GO-VET-HTTPMUX", Line: 3, Message: "words"}}
	if !sameFinding(ours, Diagnostic{Code: "GOPLS-OTHER", Line: 3, Message: "words"}) || sameFinding(ours, Diagnostic{Code: "GOPLS-OTHER", Line: 4, Message: "words"}) {
		t.Error("the same words on the same line are the same finding")
	}
}

// codes lists findings as CODE:line.
func codes(list []Diagnostic) string {
	var out []string
	for _, d := range list {
		out = append(out, d.Code+":"+strconv.Itoa(d.Line))
	}
	return strings.Join(out, " ")
}

func TestGoplsLooksDeeper(t *testing.T) {
	const src = `package main

import (
	"os"
	"regexp"
)

var word = regexp.MustCompile("a(b")

func count(args []string) int {
	n := len(args)
	n = 2
	return n
}

func forever(n int) int { return forever(n) }

func main() { os.Exit(count(os.Args) + forever(len(word.String()))) }
`
	root, file := goplsProject(t, src)
	ours := AnalyzeGoVet(osFS, root, file, src, nil, GoChecks{})[file]
	found := GoplsFindings(GoplsSave, root, file, src, nil, []string{file}, ours)
	// What gopls leaves off for its cost: a pattern that does not parse and a call that never
	// returns are mistakes, a value that nothing reads is advice.
	want := map[string]DiagnosticSeverity{"GOPLS-SA1000:8": SevWarning, "GOPLS-SA5007:16": SevWarning, "GOPLS-SA4006:11": SevInfo}
	for _, d := range found {
		at := d.Code + ":" + strconv.Itoa(d.Line)
		if sev, ok := want[at]; ok && sev != d.Severity {
			t.Errorf("%s is %v: %s", at, d.Severity, d.Message)
		}
		delete(want, at)
	}
	if len(want) > 0 {
		t.Errorf("not found: %v in %s", want, codes(found))
	}
}
