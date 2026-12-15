package analysis

import (
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
)

// goProblems returns what the editor shows for a lone Go file while it is typed: its syntax
// errors, or else the errors of the type checker.
func goProblems(t *testing.T, src string) (string, []Diagnostic) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	typed, _ := AnalyzeGoPackage(osFS, filepath.Dir(file), file, src, nil, true)
	return file, MergeDiagnostics(AnalyzeFile(file, src), typed)
}

// goFindings returns what the analyzers say about a lone Go file after it is saved.
func goFindings(t *testing.T, src string, style bool) []Diagnostic {
	t.Helper()
	file := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return AnalyzeGoVet(osFS, filepath.Dir(file), file, src, nil, GoChecks{Style: style})[file]
}

// applied returns src with the fix of d.
func applied(t *testing.T, src string, d Diagnostic) string {
	t.Helper()
	if d.Fix == nil {
		t.Fatalf("no fix for %+v", d)
	}
	lines, ok := d.Fix.Apply(strings.Split(src, "\n"))
	if !ok {
		t.Fatalf("the fix of %+v does not apply", d)
	}
	return strings.Join(lines, "\n")
}

func messages(diags []Diagnostic) []string {
	var out []string
	for _, d := range diags {
		out = append(out, d.Message)
	}
	return out
}

func TestGoErrorsAreTheTypeCheckers(t *testing.T) {
	src := `package main

import "fmt"

func demo(paramUnused int, ch chan int) {
	outerUnused := 10
	fn := func(outerUnused int) { fmt.Println(outerUnused) } // shadows it
	fn(1)

	writeOnly := 0
	writeOnly = 42

	incUsed := 0
	incUsed++

	var localUnused string

	items := []int{1, 2}
	for idx, val := range items {
		_, _ = idx, val
	}
	for unusedKey := range items {
	}
	switch v := any(1).(type) {
	case int:
		_ = v
	}
	select {
	case recv := <-ch:
		_ = recv
	default:
	}

	type pt struct{ x int }
	x := 99
	fmt.Println(pt{x: 1}) // a field, not the variable

	dup := 1
	dup := 2
	_ = dup
}

func missingReturn(x int) int {
	if x > 0 {
		return x
	}
}

func terminates(cond bool) int {
	if cond {
		return 1
	} else {
		return 2
	}
}

func flow(n int) (int, int) {
	a, b := 1
	_, _ = a, b
	break
unusedLabel:
	for i := 0; i < n; i++ {
	}
	switch n {
	default:
	default:
	}
	return 1
}

func helper() {}
func helper() {}
func init()   {}
func init()   {}
`
	_, diags := goProblems(t, src)
	want := []string{
		"declared and not used: outerUnused",
		"declared and not used: writeOnly",
		"declared and not used: localUnused",
		"declared and not used: unusedKey",
		"declared and not used: x",
		"no new variables on left side of :=",
		"missing return",
		"assignment mismatch: 2 variables but 1 value",
		"break not in for, switch, or select statement",
		"label unusedLabel declared and not used",
		"multiple defaults (first at line 65:2)",
		"not enough return values; have (number); want (int, int)",
		"helper redeclared in this block (other declaration of helper at line 71)",
	}
	got := messages(diags)
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			t.Errorf("missing %q", w)
		}
	}
	if len(got) != len(want) || t.Failed() {
		t.Errorf("got %d errors, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for _, d := range diags {
		if d.Severity != SevError || strings.ContainsAny(d.Message, "\n\t") {
			t.Errorf("not a one-line error: %+v", d)
		}
	}
}

func TestGoSyntaxErrorsComeAlone(t *testing.T) {
	src := "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tx := 1\n\tfmt.Println(\n}\n\nfunc other() {\n\ty := )\n}\n"
	_, diags := goProblems(t, src)
	if len(diags) < 2 {
		t.Fatalf("want each syntax error, got %+v", diags)
	}
	for _, d := range diags {
		if d.Code != "GO-SYNTAX" {
			t.Errorf("a file that does not parse is not type-checked: %+v", d)
		}
	}
	if diags[0].Line != 8 || diags[len(diags)-1].Line < 11 {
		t.Errorf("want the errors of both functions, from line 8 and from line 11 on: %+v", diags)
	}
}

// One line that is not finished is one mistake, whatever the parser makes of the rest of the file.
func TestOneMistakeIsOneSyntaxError(t *testing.T) {
	rest := "\tif true {\n\t\tfmt.Println(1)\n\t}\n}\n\n// next is told about below.\nfunc next() *bytes.Buffer {\n" +
		strings.Repeat("\tif true {\n\t\tfmt.Println(2)\n\t}\n", 6) + "\treturn nil\n}\n"
	head := "package main\n\nimport (\n\t\"bytes\"\n\t\"fmt\"\n)\n\nfunc main() {\n"
	// The typed line is the ninth; what is open at the end of main is told on its last line, 13.
	for typed, line := range map[string]int{"\tfmt.": 10, "\tfmt.Println(": 10, "\tif true {": 13} {
		diags := goSyntaxErrors("main.go", head+typed+"\n"+rest)
		if len(diags) != 1 || diags[0].Line != line {
			t.Errorf("%q: want one error on line %d, got %+v", typed, line, diags)
		}
		if _, err := parser.ParseFile(token.NewFileSet(), "main.go", head+typed+"\n"+rest, 0); err == nil {
			t.Errorf("%q is no mistake, so this tests nothing", typed)
		} else if list, _ := err.(scanner.ErrorList); typed == "\tfmt.Println(" && len(list) < 5 {
			t.Errorf("%q: the parser reports %d errors by itself, so this tests little", typed, len(list))
		}
	}
	// A word that starts a declaration is none inside a string over several lines.
	src := "package main\n\nconst text = `\nfunc (\n`\n\nfunc main() {\n\tx := )\n}\n"
	if diags := goSyntaxErrors("main.go", src); len(diags) != 1 || diags[0].Line != 8 {
		t.Errorf("want the one error on line 8, got %+v", diags)
	}
	if diags := goSyntaxErrors("main.go", "package main\n\nfunc main() {}\n"); len(diags) != 0 {
		t.Errorf("a file that parses has no syntax error: %+v", diags)
	}
}

func TestGoErrorsAreFixedInPlace(t *testing.T) {
	src := "package main\n\nfunc main() {\n\thello, friend := 1, 2\n}\n"
	file, diags := goProblems(t, src)
	if len(diags) != 2 || diags[0].Col != 2 || diags[1].Col != 9 {
		t.Fatalf("want hello and friend unused, got %+v", diags)
	}
	ctx := AnalyzeCodeActions(nil, file, src, 3, 1, 3, 1, 3, 1, false, nil, diags, nil)
	fixes := 0
	for _, act := range ctx.Actions {
		if act.Kind == ActionKindDiagnosticFix {
			fixes++
		}
	}
	if fixes != 2 {
		t.Errorf("want a fix for each name on the line, got %d", fixes)
	}
	// One name after the other; when nothing new is declared any more, := becomes =.
	src = applied(t, src, diags[0])
	if !strings.Contains(src, "\t_, friend := 1, 2\n") {
		t.Fatalf("after the first fix:\n%s", src)
	}
	_, diags = goProblems(t, src)
	if len(diags) != 1 {
		t.Fatalf("want friend unused, got %+v", diags)
	}
	src = applied(t, src, diags[0])
	if !strings.Contains(src, "\t_, _ = 1, 2\n") {
		t.Fatalf("after the second fix:\n%s", src)
	}
	if _, diags = goProblems(t, src); len(diags) != 0 {
		t.Fatalf("errors remain: %+v", diags)
	}

	// Every fix leaves a file that has that error no more, and no new one.
	for _, c := range []struct{ name, src, want string }{
		{"range", "package main\n\nfunc main() {\n\tfor i, v := range []int{1} {\n\t\t_ = v\n\t}\n}\n", "\tfor _, v := range []int{1} {\n"},
		{"range of nothing", "package main\n\nfunc main() {\n\tfor i := range []int{1} {\n\t}\n}\n", "\tfor _ = range []int{1} {\n"},
		{"var", "package main\n\nfunc main() {\n\tvar s string\n}\n", "\tvar _ string\n"},
		{"type switch", "package main\n\nfunc main() {\n\tswitch v := any(1).(type) {\n\tcase int:\n\t}\n}\n", "\tswitch any(1).(type) {\n"},
		{"label on its line", "package main\n\nfunc main() {\nouter:\n\tfor {\n\t}\n}\n", "func main() {\n\tfor {\n"},
		{"label before code", "package main\n\nfunc main() {\n\touter: for {\n\t}\n}\n", "\tfor {\n"},
		{"no new variables", "package main\n\nfunc main() {\n\ta := 1\n\ta := 2\n\t_ = a\n}\n", "\ta = 2\n"},
		{"select", "package main\n\nfunc main() {\n\tch := make(chan int)\n\tselect {\n\tcase v := <-ch:\n\t}\n}\n", "\tcase _ = <-ch:\n"},
	} {
		_, diags := goProblems(t, c.src)
		if len(diags) != 1 {
			t.Errorf("%s: want one error, got %+v", c.name, diags)
			continue
		}
		fixed := applied(t, c.src, diags[0])
		if !strings.Contains(fixed, c.want) {
			t.Errorf("%s: want %q in:\n%s", c.name, c.want, fixed)
		}
		if _, after := goProblems(t, fixed); len(after) != 0 {
			t.Errorf("%s: after the fix: %+v", c.name, after)
		}
	}
}

// What the editor once guessed from the syntax alone, and was wrong about.
func TestGoCodeThatIsRightIsLeftAlone(t *testing.T) {
	src := `package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"
)

type counter struct {
	mu sync.Mutex
	n  int
}

func (c *counter) add() {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
}

func size(path string, ok bool) int64 {
	if st, err := os.Stat(path); !ok || err != nil || st.Size() == 0 {
		return 0
	} else {
		return st.Size()
	}
}

func work(do func() error) error {
	ch := make(chan error, 1)
	go func() {
		err := fmt.Errorf("internal error")
		defer func() { ch <- err }()
		err = do()
	}()
	return <-ch
}

func poll(ctx context.Context, files []string) {
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			continue
		}
		defer f.Close()
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return
		}
	}
	go func() {
		for {
			time.Sleep(time.Hour)
		}
	}()
	_ = context.Background()
}

func main() {
	var c counter
	c.add()
	fmt.Println(size("x", true), work(func() error { return nil }), c.n)
	poll(context.Background(), nil)
}
`
	if _, diags := goProblems(t, src); len(diags) != 0 {
		t.Errorf("errors in code that compiles: %+v", diags)
	}
	for _, d := range goFindings(t, src, false) {
		if d.Severity != SevInfo {
			t.Errorf("a warning about code that is right: %+v", d)
		}
	}
}

func TestGoAnalyzersFindRealMistakes(t *testing.T) {
	src := `package main

import (
	"fmt"
	"os"
	"sync"
)

type record struct{ n int }

func load(path string) *record {
	var r *record
	if path == "" {
		fmt.Println(r.n)
	}
	return r
}

func locked(mu sync.Mutex) {}

func main() {
	fmt.Printf("%d\n", "text")
	info, err := os.Stat("x")
	if err != nil {
		fmt.Println(info.Size())
	}
	load("")
	locked(sync.Mutex{})
}
`
	found := goFindings(t, src, false)
	for _, want := range []string{"nil dereference", "passes lock by value", "has arg \"text\" of wrong type"} {
		ok := false
		for _, d := range found {
			ok = ok || d.Severity == SevWarning && strings.Contains(d.Message, want)
		}
		if !ok {
			t.Errorf("no warning with %q in %v", want, messages(found))
		}
	}
}

func TestGoStyleIsAskedFor(t *testing.T) {
	src := `package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
)

type padded struct {
	a bool
	n int64
	b bool
	s []string
	c bool
}

func worker(name string, ctx context.Context) error {
	if _, err := os.Stat(name); err != nil {
		return fmt.Errorf("stat %s failed: %v", name, err)
	}
	return ctx.Err()
}

func helper(t *testing.T, ctx context.Context) {}

func wrapped(err error) error  { return fmt.Errorf("again: %w", err) }
func text(err error) error     { return fmt.Errorf("text: %s", err.Error()) }
func detailed(err error) error { return fmt.Errorf("stack: %+v", err) }

func main() {
	fmt.Println(worker("x", context.Background()), wrapped(errors.New("e")), text(nil), detailed(nil), padded{})
	helper(nil, nil)
}
`
	for _, d := range goFindings(t, src, false) {
		if strings.Contains(d.Code, "CTXFIRST") || strings.Contains(d.Code, "ERRWRAP") || strings.Contains(d.Code, "FIELDALIGNMENT") {
			t.Errorf("style was not asked for: %+v", d)
		}
	}
	byCode := map[string][]Diagnostic{}
	for _, d := range goFindings(t, src, true) {
		if d.Severity != SevInfo {
			t.Errorf("style is a suggestion: %+v", d)
		}
		byCode[d.Code] = append(byCode[d.Code], d)
	}
	if got := byCode["GO-VET-CTXFIRST"]; len(got) != 1 || got[0].Line != 19 {
		t.Errorf("context first: want worker alone, got %+v", got)
	}
	if got := byCode["GO-VET-FIELDALIGNMENT"]; len(got) != 1 || got[0].Line != 11 || got[0].Fix != nil {
		t.Errorf("field order: want padded, without a fix, got %+v", got)
	}
	got := byCode["GO-VET-ERRWRAP"]
	if len(got) != 1 || got[0].Line != 21 {
		t.Fatalf("error wrapping: want the %%v of worker alone, got %+v", got)
	}
	if fixed := applied(t, src, got[0]); !strings.Contains(fixed, `fmt.Errorf("stat %s failed: %w", name, err)`) {
		t.Errorf("after the fix:\n%s", fixed)
	}
}

func TestGoFindingsAreQuietWhereAsked(t *testing.T) {
	src := "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Printf(\"%d\\n\", \"a\")\n\tfmt.Printf(\"%d\\n\", \"b\") //nolint:printf\n}\n"
	found := goFindings(t, src, false)
	if len(found) != 1 || found[0].Line != 6 {
		t.Errorf("want the finding of line 6 alone, got %+v", found)
	}
	generated := "// Code generated by a tool. DO NOT EDIT.\n\n" + src
	if found := goFindings(t, generated, false); len(found) != 0 {
		t.Errorf("findings in a generated file: %+v", found)
	}
	// Errors are told everywhere.
	broken := strings.Replace(generated, "\"a\")", "\"a\", undefined)", 1)
	if _, diags := goProblems(t, broken); len(diags) != 1 {
		t.Errorf("want the error of a generated file, got %+v", diags)
	}
}

func TestGoUnusedDeclarationsAreFound(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module demo\n\ngo 1.22\n",
		"main.go": `package main

import "fmt"

type used struct{}

func (used) call()          {}
func (used) dead()          {}
func (used) String() string { return "" }

type deadType struct{ n int }

func (d deadType) m() {}

type shape interface{ area() int }
type sq struct{}

func (sq) area() int { return 1 }

type box[T any] struct{ v T }

func (b box[T]) get() T { return b.v }

const (
	first = iota
	second
)
const lonely = 3

var counter int
var hook = register()
var errGone = fmt.Errorf("gone")

func register() int        { return 1 }
func helper()              {}
func recursive()           { recursive() }
func onlyInTests()         {}
func onlyOnWindows()       {}
func fromAssembly() int
func implemented()         {}
func live()                { used{}.call(); fmt.Println(first, shape(sq{}), box[int]{}.get()) }

//go:linkname pushed runtime.pushed
func pushed() {}

func main() { live() }
`,
		"main_test.go":    "package main\n\nimport \"testing\"\n\nfunc TestIt(t *testing.T) { onlyInTests() }\n",
		"main_windows.go": "package main\n\nfunc init() { onlyOnWindows() }\n",
		"impl_amd64.s":    "TEXT ·fromAssembly(SB), 0, $0-8\n\tCALL ·implemented(SB)\n\tRET\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "main.go")
	var got []string
	for _, d := range AnalyzeGoVet(osFS, dir, file, files["main.go"], nil, GoChecks{})[file] {
		if d.Code == "GO-VET-UNUSED" {
			if d.Severity != SevWarning {
				t.Errorf("unused code is a warning: %+v", d)
			}
			got = append(got, d.Message)
		}
	}
	want := []string{
		"method used.dead is unused", "type deadType is unused", "const lonely is unused", "var counter is unused",
		"var errGone is unused", "func helper is unused", "func recursive is unused",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A clean package has no problems, with or without the unsaved content of one of its files. A
// file that is not in the overrides is read from the disk, and not taken for an empty one.
func TestAnalyzeGoFilesCleanPackage(t *testing.T) {
	root := t.TempDir()
	aSrc := "package m\n\nfunc X() int { return 1 }\n"
	bSrc := "package m\n\nfunc Y() int { return X() }\n"
	a, b := filepath.Join(root, "a.go"), filepath.Join(root, "b.go")
	for name, content := range map[string]string{filepath.Join(root, "go.mod"): "module m\n\ngo 1.22\n", a: aSrc, b: bSrc} {
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, overrides := range map[string]map[string]string{
		"no overrides":     nil,
		"only b.go edited": {b: bSrc},
	} {
		// The packages are loaded first: what is not loaded yet is not checked at all.
		WarmGo(fs.NewOSFS(), root, []string{a, b}, overrides)
		found, notLoaded := AnalyzeGoFiles(fs.NewOSFS(), root, []string{a, b}, overrides)
		if len(notLoaded) > 0 {
			t.Fatalf("%s: not checked, as not loaded: %v", name, notLoaded)
		}
		for fp, list := range found {
			if len(list) > 0 {
				t.Errorf("%s: %s: %d problems in a clean package, first: %+v", name, filepath.Base(fp), len(list), list[0])
			}
		}
	}
}
