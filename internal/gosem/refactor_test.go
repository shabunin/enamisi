package gosem

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// refactorIn writes a one-package project, runs fn at needle (+off) of main.go and returns the
// new content of each file, by base name.
func refactorIn(t *testing.T, files map[string]string, needle string, off int, fn func(s *Snapshot, file string, line, col int) (*Change, error)) (map[string]string, error) {
	t.Helper()
	tree := map[string]string{"go.mod": "module sample\n\ngo 1.24\n"}
	for name, content := range files {
		tree[name] = content
	}
	root := writeTree(t, tree)
	s := New(Options{Root: root}).Snapshot(nil)
	main := filepath.Join(root, "main.go")
	line, col := cursor(t, files["main.go"], needle, off)
	c, err := fn(s, main, line, col)
	if err != nil {
		return nil, err
	}
	got, err := s.Apply(c)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for p, content := range got {
		out[filepath.Base(p)] = content
	}
	return out, nil
}

func wantText(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestImplementInterface(t *testing.T) {
	src := `package main

type Buf struct{ data []byte }

func (b *Buf) Len() int { return len(b.data) }

func main() {}
`
	got, err := refactorIn(t, map[string]string{"main.go": src}, "Buf struct", 0, func(s *Snapshot, f string, l, c int) (*Change, error) {
		return s.ImplementInterface(f, l, c, "io.ReadWriter")
	})
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, got["main.go"], `package main

type Buf struct{ data []byte }

func (b *Buf) Len() int { return len(b.data) }

// Read implements io.ReadWriter.
func (b *Buf) Read(p []byte) (n int, err error) {
	panic("not implemented")
}

// Write implements io.ReadWriter.
func (b *Buf) Write(p []byte) (n int, err error) {
	panic("not implemented")
}

func main() {}
`)

	// A method that is there is left alone; a type from another package brings its import.
	src2 := `package main

type Srv struct{}

func main() {}
`
	got, err = refactorIn(t, map[string]string{"main.go": src2}, "Srv", 0, func(s *Snapshot, f string, l, c int) (*Change, error) {
		return s.ImplementInterface(f, l, c, "net/http.Handler")
	})
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, got["main.go"], `package main

import "net/http"

type Srv struct{}

// ServeHTTP implements http.Handler.
func (s *Srv) ServeHTTP(http.ResponseWriter, *http.Request) {
	panic("not implemented")
}

func main() {}
`)

	_, err = refactorIn(t, map[string]string{"main.go": src}, "Buf struct", 0, func(s *Snapshot, f string, l, c int) (*Change, error) {
		return s.ImplementInterface(f, l, c, "fmt.Formatter2")
	})
	if err == nil {
		t.Error("an interface that does not exist was accepted")
	}
}

func TestExtractInterface(t *testing.T) {
	src := `package main

import "io"

// Store keeps things.
type Store struct{}

func (s *Store) Get(key string) (string, bool) { return "", false }
func (s *Store) Dump(w io.Writer) error       { return nil }
func (s *Store) reset()                       {}

func main() {}
`
	got, err := refactorIn(t, map[string]string{"main.go": src}, "Store struct", 0, func(s *Snapshot, f string, l, c int) (*Change, error) {
		return s.ExtractInterface(f, l, c, "Getter")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got["main.go"], `// Getter is the set of methods of Store.
type Getter interface {
	Dump(w io.Writer) error
	Get(key string) (string, bool)
}

// Store keeps things.
type Store struct{}
`) {
		t.Errorf("got:\n%s", got["main.go"])
	}
	_, err = refactorIn(t, map[string]string{"main.go": src}, "Store struct", 0, func(s *Snapshot, f string, l, c int) (*Change, error) {
		return s.ExtractInterface(f, l, c, "Store")
	})
	if err == nil {
		t.Error("a name that is taken was accepted")
	}
}

func TestFillStruct(t *testing.T) {
	src := `package main

import "time"

type Opt struct {
	Name    string
	Retries int
	Timeout time.Duration
	At      time.Time
	Tags    []string
	next    *Opt
}

func main() {
	a := Opt{}
	b := Opt{Name: "x"}
	c := Opt{
		Name: "y",
	}
	_, _, _ = a, b, c
}
`
	fill := func(s *Snapshot, f string, l, c int) (*Change, error) { return s.FillStruct(f, l, c) }
	got, err := refactorIn(t, map[string]string{"main.go": src}, "Opt{}", 4, fill)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got["main.go"], "\ta := Opt{\n\t\tName: \"\",\n\t\tRetries: 0,\n\t\tTimeout: 0,\n\t\tAt: time.Time{},\n\t\tTags: nil,\n\t\tnext: nil,\n\t}\n") {
		t.Errorf("empty literal:\n%s", got["main.go"])
	}
	got, err = refactorIn(t, map[string]string{"main.go": src}, `Opt{Name: "x"}`, 4, fill)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got["main.go"], `b := Opt{Name: "x", Retries: 0, Timeout: 0, At: time.Time{}, Tags: nil, next: nil}`) {
		t.Errorf("one-line literal:\n%s", got["main.go"])
	}
	got, err = refactorIn(t, map[string]string{"main.go": src}, `Name: "y"`, 0, fill)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got["main.go"], "\tc := Opt{\n\t\tName: \"y\",\n\t\tRetries: 0,\n\t\tTimeout: 0,\n\t\tAt: time.Time{},\n\t\tTags: nil,\n\t\tnext: nil,\n\t}\n") {
		t.Errorf("multi-line literal:\n%s", got["main.go"])
	}
}

func TestInlineVariable(t *testing.T) {
	inline := func(s *Snapshot, f string, l, c int) (*Change, error) { return s.InlineVariable(f, l, c) }
	src := `package main

import "fmt"

func area(w, h int) int {
	size := w * h
	fmt.Println(size)
	return size / 2
}

func main() { area(1, 2) }
`
	got, err := refactorIn(t, map[string]string{"main.go": src}, "size :=", 0, inline)
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, got["main.go"], `package main

import "fmt"

func area(w, h int) int {
	fmt.Println(w * h)
	return (w * h) / 2
}

func main() { area(1, 2) }
`)

	refused := []struct{ name, src, needle string }{
		{"reassigned", "package main\n\nfunc main() {\n\tn := 1\n\tn++\n\tprintln(n)\n}\n", "n :="},
		{"side effects used twice", "package main\n\nfunc f() int { return 1 }\n\nfunc main() {\n\tv := f()\n\tprintln(v, v)\n}\n", "v :="},
		{"side effects used later", "package main\n\nfunc f() int { return 1 }\n\nfunc main() {\n\tv := f()\n\tprintln(1)\n\tprintln(v)\n}\n", "v :="},
		{"operand changes", "package main\n\nfunc main() {\n\ta := 1\n\tb := a + 1\n\ta = 5\n\tprintln(b)\n}\n", "b :="},
		{"shadowed", "package main\n\nfunc main() {\n\ta := 1\n\tb := a + 1\n\t{\n\t\ta := \"s\"\n\t\tprintln(a, b)\n\t}\n}\n", "b :="},
		{"parameter", "package main\n\nfunc g(p int) int { return p }\n\nfunc main() { g(1) }\n", "p int"},
	}
	for _, c := range refused {
		if _, err := refactorIn(t, map[string]string{"main.go": c.src}, c.needle, 0, inline); err == nil {
			t.Errorf("%s: inlined", c.name)
		}
	}

	// A call may move into the very next statement; a declared type is kept as a conversion.
	src2 := `package main

func f() int { return 1 }

func main() {
	v := f()
	println(v)
	var d float64 = 2
	println(d / 4)
}
`
	got, err = refactorIn(t, map[string]string{"main.go": src2}, "v :=", 0, inline)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got["main.go"], "func main() {\n\tprintln(f())\n") {
		t.Errorf("call:\n%s", got["main.go"])
	}
	got, err = refactorIn(t, map[string]string{"main.go": src2}, "d float64", 0, inline)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got["main.go"], "\tprintln(float64(2) / 4)\n") || strings.Contains(got["main.go"], "var d") {
		t.Errorf("typed:\n%s", got["main.go"])
	}
}

func TestSafeDelete(t *testing.T) {
	del := func(s *Snapshot, f string, l, c int) (*Change, error) { return s.SafeDelete(f, l, c) }
	files := map[string]string{
		"main.go": `package main

import "fmt"

// unused does nothing.
func unused() {}

func used() {}

// Temp is a temperature.
type Temp float64

func (t Temp) String() string { return fmt.Sprint(float64(t)) }

type Old struct{ n int }

// Bump is only used by Old itself.
func (o *Old) Bump() { o.n++; o.twice() }

func main() { used() }
`,
		"more.go": "package main\n\nfunc (o *Old) twice() { o.Bump() }\n",
	}
	got, err := refactorIn(t, files, "unused()", 0, del)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got["main.go"], "unused") || !strings.Contains(got["main.go"], "import \"fmt\"\n\nfunc used() {}\n") {
		t.Errorf("function:\n%s", got["main.go"])
	}

	var used *UsedError
	if _, err = refactorIn(t, files, "func used", 5, del); !errors.As(err, &used) || len(used.Refs) != 1 {
		t.Errorf("a used function: %v", err)
	}
	if _, err = refactorIn(t, files, "String()", 0, del); !errors.As(err, &used) || !strings.Contains(used.Why, "Stringer") {
		t.Errorf("a method that implements fmt.Stringer: %v", err)
	}
	if _, err = refactorIn(t, files, "main()", 0, del); !errors.As(err, &used) {
		t.Errorf("main: %v", err)
	}

	// A type goes with its methods, in every file, when only they use each other.
	got, err = refactorIn(t, files, "Old struct", 0, del)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got["main.go"], "Old") || strings.Contains(got["main.go"], "Bump") || strings.Contains(got["more.go"], "twice") {
		t.Errorf("type:\n%s\n---\n%s", got["main.go"], got["more.go"])
	}
}

func TestMoveDeclaration(t *testing.T) {
	files := map[string]string{
		"main.go": `package main

import (
	"fmt"
	"os"
	"strings"
)

// shout prints s loudly.
func shout(s string) {
	fmt.Fprintln(os.Stderr, strings.ToUpper(s))
}

func main() {
	shout("hi")
	fmt.Println("done")
}
`,
		"util.go": "package main\n\nimport \"os\"\n\nfunc home() string { return os.Getenv(\"HOME\") }\n",
	}
	got, err := refactorIn(t, files, "shout(s string)", 0, func(s *Snapshot, f string, l, c int) (*Change, error) {
		return s.MoveDeclaration(f, l, c, "util.go")
	})
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, got["main.go"], `package main

import (
	"fmt"
)

func main() {
	shout("hi")
	fmt.Println("done")
}
`)
	wantText(t, got["util.go"], `package main

import (
	"fmt"
	"os"
	"strings"
)

func home() string { return os.Getenv("HOME") }

// shout prints s loudly.
func shout(s string) {
	fmt.Fprintln(os.Stderr, strings.ToUpper(s))
}
`)

	// A file that does not exist is created, with the package clause and the imports.
	got, err = refactorIn(t, files, "shout(s string)", 0, func(s *Snapshot, f string, l, c int) (*Change, error) {
		return s.MoveDeclaration(f, l, c, "loud")
	})
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, got["loud.go"], `package main

import (
	"fmt"
	"os"
	"strings"
)

// shout prints s loudly.
func shout(s string) {
	fmt.Fprintln(os.Stderr, strings.ToUpper(s))
}
`)

	if _, err = refactorIn(t, files, "shout(s string)", 0, func(s *Snapshot, f string, l, c int) (*Change, error) {
		return s.MoveDeclaration(f, l, c, "sub/util.go")
	}); err == nil {
		t.Error("moved to another directory")
	}
}

// Inlining is offered for a local name only where it would be done: not for one that is not
// used, that is changed, or that is a parameter.
func TestInlineIsOfferedWhereItWorks(t *testing.T) {
	src := `package main

func main() {
	used := 1 + 2
	println(used)
	changed := 1
	changed++
	println(changed)
	const twice = 2
	println(twice)
}

func g(param int) int { return param }
`
	root := writeTree(t, map[string]string{"go.mod": "module sample\n\ngo 1.24\n", "main.go": src})
	file := filepath.Join(root, "main.go")
	offered := func(src, needle string) bool {
		t.Helper()
		line, col := cursor(t, src, needle, 0)
		return slices.Contains(New(Options{Root: root}).Snapshot(map[string]string{file: src}).Applicable(file, line, col), "inline")
	}
	for needle, want := range map[string]bool{"used :=": true, "twice =": true, "changed :=": false, "param int": false} {
		if got := offered(src, needle); got != want {
			t.Errorf("%q: inline offered %v, want %v", needle, got, want)
		}
	}
	// One that nothing uses: the file does not compile, and is looked at all the same.
	unused := strings.Replace(src, "\tprintln(used)\n", "", 1)
	if offered(unused, "used :=") {
		t.Error("inline is offered for a variable that is not used")
	}
}

func TestInlineVariableRefusesSharedMutationsLoopsAndClosures(t *testing.T) {
	inline := func(s *Snapshot, f string, l, c int) (*Change, error) { return s.InlineVariable(f, l, c) }
	cases := []struct {
		name, src, needle string
	}{
		{
			"slice element mutated",
			"package main\n\nfunc main() {\n\tbuf := []byte(\"abc\")\n\tfirst := buf[0]\n\tbuf[0] = 'X'\n\tprintln(first)\n}\n",
			"first :=",
		},
		{
			"map element deleted",
			"package main\n\nfunc main() {\n\tm := map[string]int{\"k\": 1}\n\tv := m[\"k\"]\n\tdelete(m, \"k\")\n\tprintln(v)\n}\n",
			"v :=",
		},
		{
			"pointer field mutated",
			"package main\n\ntype S struct{ n int }\n\nfunc f(p *S) {\n\tv := p.n\n\tp.n = 9\n\tprintln(v)\n}\n",
			"v :=",
		},
		{
			"package global mutated",
			"package main\n\nvar g = 1\n\nfunc main() {\n\tv := g\n\tg = 2\n\tprintln(v)\n}\n",
			"v :=",
		},
		{
			"defer closure captures variable mutated after defer",
			"package main\n\nfunc main() {\n\ta := 1\n\tx := a\n\tdefer func() { println(x) }()\n\ta = 2\n}\n",
			"x :=",
		},
		{
			"loop body mutates after use",
			"package main\n\nfunc main() {\n\ta := 1\n\tx := a\n\tfor i := 0; i < 2; i++ {\n\t\tprintln(x, i)\n\t\ta++\n\t}\n}\n",
			"x :=",
		},
		{
			"aliased via pointer taken earlier",
			"package main\n\nfunc main() {\n\ta := 1\n\tp := &a\n\tx := a\n\t*p = 5\n\tprintln(x)\n}\n",
			"x :=",
		},
	}
	for _, tc := range cases {
		if _, err := refactorIn(t, map[string]string{"main.go": tc.src}, tc.needle, 0, inline); err == nil {
			t.Errorf("%s: unexpectedly inlined and altered semantics", tc.name)
		}
	}
}
