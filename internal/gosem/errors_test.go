package gosem

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestUncheckedErrors(t *testing.T) {
	src := `package main

import (
	"fmt"
	"os"
)

func main() {
	os.WriteFile("out.txt", nil, 0o644)
	f, _ := os.Open("in.txt")
	defer f.Close()
	f.Close()
	fmt.Fprintln(os.Stdout, "done")
	os.Remove("tmp")
	go save()
	os.Chdir("/") //nolint
	fmt.Println(f.Name())
	if err := os.Chdir("/"); err != nil {
		return
	}
	f.Write(nil)
}

func save() error { return nil }
`
	root := writeTree(t, map[string]string{
		"go.mod": "module sample\n\ngo 1.24\n", "main.go": src,
		"main_test.go": "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestIt(t *testing.T) { os.Chdir(\"/\") }\n",
	})
	e := New(Options{Root: root})
	main := filepath.Join(root, "main.go")
	told := func(c Checks) (string, []Diagnostic) {
		found, err := e.Snapshot(nil).Analyze(main, c)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		var list []Diagnostic
		for file, diags := range found {
			for _, d := range diags {
				if d.Source == "errcheck" {
					lines = append(lines, fmt.Sprintf("%s:%d:%d %s %s", filepath.Base(file), d.Line, d.Col, d.Severity, d.Message))
					list = append(list, d)
				}
			}
		}
		return strings.Join(lines, "\n"), list
	}
	// What is closed, printed, cleared away or put off is left alone, by custom; so is a test,
	// and a line that says so.
	want := `main.go:9:2 info the error that os.WriteFile returns is not checked
main.go:15:5 info the error that save returns is not checked
main.go:21:2 info the error that f.Write returns is not checked`
	got, list := told(Checks{Errors: true})
	if got != want {
		t.Fatalf("told:\n%s\nwant:\n%s", got, want)
	}
	// A call that is a statement by itself can be said to be left alone on purpose.
	if len(list[0].Fixes) != 1 || len(list[1].Fixes) != 0 || len(list[2].Fixes) != 1 {
		t.Fatalf("fixes: %+v", list)
	}
	fixed, ok := ApplyEdits(src, append(list[0].Fixes[0].Edits, list[2].Fixes[0].Edits...))
	if !ok || !strings.Contains(fixed, "\t_ = os.WriteFile(") || !strings.Contains(fixed, "\t_, _ = f.Write(nil)") {
		t.Errorf("fixed:\n%s", fixed)
	}
	if got, _ := e.Snapshot(map[string]string{main: fixed}).Analyze(main, Checks{Errors: true}); strings.Contains(fmt.Sprint(got), "os.WriteFile") {
		t.Errorf("after the fix: %v", got)
	}
	// It is not looked for unless asked.
	if got, _ := told(Checks{}); got != "" {
		t.Errorf("not asked for:\n%s", got)
	}
}
