package gosem

import (
	"fmt"
	"go/parser"
	"go/token"
	"math/bits"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTree creates the files (relative path -> content) in a new temporary directory.
func writeTree(t testing.TB, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// cursor finds needle in src and returns the 0-based line and column off bytes into it.
func cursor(t testing.TB, src, needle string, off int) (line, col int) {
	t.Helper()
	i := strings.Index(src, needle)
	if i < 0 {
		t.Fatalf("%q not found in source", needle)
	}
	i += off
	line = strings.Count(src[:i], "\n")
	col = i - (strings.LastIndex(src[:i], "\n") + 1)
	return line, col
}

const shapesSrc = `// Package shapes has shapes.
package shapes

// Circle is round.
type Circle struct{ R float64 }

// Area of a circle.
func (c Circle) Area() float64 { return 3.14 * c.R * c.R }

// Square has four sides.
type Square struct {
	// S is the side.
	S float64
}

// Area of a square.
func (s Square) Area() float64 { return s.S * s.S }

// Make makes a square.
func Make() Square { return Square{2} }

// Shape is anything with an area.
type Shape interface {
	Area() float64
}
`

const mainSrc = `package main

import (
	"fmt"
	"strings"

	"sample/shapes"
)

type item struct {
	b strings.Builder
}

func total(list []shapes.Shape) (sum float64) {
	for _, sh := range list {
		sum += sh.Area()
	}
	return sum
}

func main() {
	sq := shapes.Make()
	fmt.Println(sq.Area())
	var it item
	it.b.WriteString("x")
	r := strings.NewReader("abc")
	r.Len()
	fmt.Println(total([]shapes.Shape{sq, shapes.Circle{R: 1}}), len(it.b.String()))
}
`

func sampleProject(t testing.TB) (root string, e *Engine) {
	root = writeTree(t, map[string]string{
		"go.mod":           "module sample\n\ngo 1.24\n",
		"shapes/shapes.go": shapesSrc,
		"main.go":          mainSrc,
	})
	return root, New(Options{Root: root})
}

func TestDefinition(t *testing.T) {
	root, e := sampleProject(t)
	s := e.Snapshot(nil)
	main := filepath.Join(root, "main.go")
	cases := []struct {
		needle string
		off    int
		name   string
		kind   string
		recv   string
		file   string // suffix
	}{
		{"sq.Area", 3, "Area", "method", "Square", "shapes/shapes.go"},
		{"sh.Area", 3, "Area", "method", "Shape", "shapes/shapes.go"},
		{"shapes.Make", 7, "Make", "func", "", "shapes/shapes.go"},
		{"shapes.Make", 0, "shapes", "package", "", "shapes/shapes.go"},
		{"WriteString", 0, "WriteString", "method", "*Builder", "strings/builder.go"},
		{"r.Len", 2, "Len", "method", "*Reader", "strings/reader.go"},
		{"it.b.", 3, "b", "field", "", "main.go"},
		{"sum += ", 0, "sum", "var", "", "main.go"},
		{"len(it", 0, "len", "func", "", "builtin/builtin.go"},
		{"R: 1", 0, "R", "field", "", "shapes/shapes.go"},
	}
	for _, c := range cases {
		line, col := cursor(t, mainSrc, c.needle, c.off)
		o, err := s.Definition(main, line, col)
		if err != nil || o == nil {
			t.Errorf("%s: no definition (%v)", c.needle, err)
			continue
		}
		recv := strings.TrimPrefix(o.Receiver, "shapes.")
		recv = strings.TrimPrefix(strings.Replace(recv, "strings.", "", 1), "")
		if o.Name != c.name || o.Kind != c.kind || recv != c.recv || !strings.HasSuffix(filepath.ToSlash(o.Decl.File), c.file) {
			t.Errorf("%s: got %s %s recv=%q at %s:%d, want %s %s recv=%q in %s", c.needle, o.Kind, o.Name, o.Receiver, o.Decl.File, o.Decl.Line, c.kind, c.name, c.recv, c.file)
		}
	}
}

func TestHoverDoc(t *testing.T) {
	root, e := sampleProject(t)
	s := e.Snapshot(nil)
	main := filepath.Join(root, "main.go")
	line, col := cursor(t, mainSrc, "sq.Area", 3)
	o, err := s.Hover(main, line, col)
	if err != nil || o == nil {
		t.Fatalf("no hover: %v", err)
	}
	if o.Doc != "Area of a square." || o.Signature != "func (s shapes.Square) Area() float64" {
		t.Errorf("got doc %q, signature %q", o.Doc, o.Signature)
	}
	line, col = cursor(t, mainSrc, "fmt.Println", 4)
	o, _ = s.Hover(main, line, col)
	if o == nil || !strings.HasPrefix(o.Doc, "Println formats") || !o.Std {
		t.Errorf("fmt.Println: %+v", o)
	}
	line, col = cursor(t, mainSrc, "shapes.Shape", 7)
	o, _ = s.Hover(main, line, col)
	if o == nil || o.Kind != "interface" || !strings.Contains(o.Signature, "Area() float64") || o.Doc != "Shape is anything with an area." {
		t.Errorf("shapes.Shape: %+v", o)
	}
}

func TestOverlayChangesAnswer(t *testing.T) {
	root, e := sampleProject(t)
	main := filepath.Join(root, "main.go")
	shapes := filepath.Join(root, "shapes", "shapes.go")
	// An unsaved edit in another package is seen at once: Make now returns a Circle.
	edited := strings.Replace(shapesSrc, "func Make() Square { return Square{2} }", "func Make() Circle { return Circle{2} }", 1)
	s := e.Snapshot(map[string]string{shapes: edited})
	line, col := cursor(t, mainSrc, "sq.Area", 3)
	o, err := s.Definition(main, line, col)
	if err != nil || o == nil || o.Receiver != "shapes.Circle" {
		t.Fatalf("with overlay: %+v, %v", o, err)
	}
	// And the saved state is still answered correctly afterwards.
	o, _ = e.Snapshot(nil).Definition(main, line, col)
	if o == nil || o.Receiver != "shapes.Square" {
		t.Fatalf("without overlay: %+v", o)
	}
}

// complete returns the labels offered when `insert` is typed at the marker "/*HERE*/" of main.go.
func completeAt(t *testing.T, mainBody, insert string) ([]Completion, []string) {
	t.Helper()
	root := writeTree(t, map[string]string{
		"go.mod":           "module sample\n\ngo 1.24\n",
		"shapes/shapes.go": shapesSrc,
		"main.go":          mainBody,
	})
	e := New(Options{Root: root})
	main := filepath.Join(root, "main.go")
	if err := e.Snapshot(nil).Warm(main); err != nil {
		t.Fatal(err)
	}
	at := strings.Index(mainBody, "/*HERE*/")
	if at < 0 {
		t.Fatal("no marker")
	}
	src := strings.Replace(mainBody, "/*HERE*/", insert, 1)
	at += len(insert)
	line := strings.Count(src[:at], "\n")
	col := at - (strings.LastIndex(src[:at], "\n") + 1)
	items, err := e.Snapshot(map[string]string{main: src}).Complete(main, line, col, 400)
	if err != nil {
		t.Fatalf("complete %q: %v", insert, err)
	}
	var labels []string
	for _, it := range items {
		labels = append(labels, it.Label)
	}
	return items, labels
}

const complSrc = `package main

import (
	"fmt"
	"strings"

	"sample/shapes"
)

type item struct {
	name  string
	count int
	b     strings.Builder
}

func (it *item) Describe() string { return it.name }

func width() int { return 3 }

func label() string { return "x" }

func main() {
	sq := shapes.Make()
	var it item
	limit := 10
	title := "t"
	r := strings.NewReader("abc")
	/*HERE*/
	fmt.Println(sq, it, limit, title, r)
}
`

func has(list []string, want ...string) bool {
	set := map[string]bool{}
	for _, l := range list {
		set[l] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

func TestCompleteMembers(t *testing.T) {
	_, got := completeAt(t, complSrc, "sq.")
	if !has(got, "Area", "S") || has(got, "R") {
		t.Errorf("sq. -> %v", got)
	}
	_, got = completeAt(t, complSrc, "it.")
	if !has(got, "name", "count", "b", "Describe") {
		t.Errorf("it. -> %v", got)
	}
	_, got = completeAt(t, complSrc, "it.b.")
	if !has(got, "WriteString", "Len", "String") {
		t.Errorf("it.b. -> %v", got)
	}
	_, got = completeAt(t, complSrc, "r.")
	if !has(got, "Len", "Read", "ReadByte") {
		t.Errorf("r. -> %v", got)
	}
	_, got = completeAt(t, complSrc, "it.b.Wri")
	if len(got) == 0 || got[0] != "Write" || !has(got, "WriteString", "WriteByte") {
		t.Errorf("it.b.Wri -> %v", got)
	}
	// A call result, where the parser has little to hold on to.
	_, got = completeAt(t, complSrc, "shapes.Make().")
	if !has(got, "Area", "S") {
		t.Errorf("shapes.Make(). -> %v", got)
	}
}

func TestCompletePackages(t *testing.T) {
	items, got := completeAt(t, complSrc, "shapes.")
	if !has(got, "Make", "Circle", "Square", "Shape") {
		t.Errorf("shapes. -> %v", got)
	}
	for _, it := range items {
		if it.Label == "Make" && (it.Doc != "Make makes a square." || it.Insert != "Make()" || it.Detail != "func() shapes.Square") {
			t.Errorf("Make: %+v", it)
		}
	}
	// A standard package that is not imported: its members come with the import to add.
	items, got = completeAt(t, complSrc, "os.")
	if !has(got, "Args", "Open", "ReadFile") {
		t.Fatalf("os. -> %v", got)
	}
	if items[0].Import != "os" {
		t.Errorf("os.: import %q", items[0].Import)
	}
	items, got = completeAt(t, complSrc, "filep")
	if len(items) == 0 || items[0].Label != "filepath" || items[0].Import != "path/filepath" {
		t.Errorf("filep -> %v", got)
	}
}

func TestCompleteScopeAndExpectedType(t *testing.T) {
	_, got := completeAt(t, complSrc, "li")
	if len(got) == 0 || got[0] != "limit" {
		t.Errorf("li -> %v", got)
	}
	// What fits the expected type comes first: an int is wanted here.
	_, got = completeAt(t, complSrc, "var n int = ")
	if len(got) < 2 || !has(got[:3], "limit", "width") {
		t.Errorf("var n int = -> %v", got)
	}
	_, got = completeAt(t, complSrc, "var s string = ")
	if len(got) < 2 || !has(got[:3], "title", "label") {
		t.Errorf("var s string = -> %v", got)
	}
	_, got = completeAt(t, complSrc, "strings.Repeat(title, ")
	if len(got) == 0 || got[0] != "limit" {
		t.Errorf("strings.Repeat(title, -> %v", got)
	}
	// Keywords, and no candidates where a new name is declared.
	_, got = completeAt(t, complSrc, "ret")
	if len(got) == 0 || got[0] != "return" {
		t.Errorf("ret -> %v", got)
	}
	_, got = completeAt(t, complSrc, "newName := ")
	if has(got, "newName") {
		t.Errorf("offers the name being declared: %v", got)
	}
	_, got = completeAt(t, complSrc, "// see lim")
	if len(got) != 0 {
		t.Errorf("in a comment -> %v", got)
	}
	_, got = completeAt(t, complSrc, `_ = "lim`)
	if len(got) != 0 {
		t.Errorf("in a string -> %v", got)
	}
}

func TestCompleteStructLiteralAndImports(t *testing.T) {
	items, got := completeAt(t, complSrc, "_ = item{name: title, ")
	if len(got) < 2 || !has(got[:2], "count", "b") || items[0].Insert != items[0].Label+": " {
		t.Errorf("item{name: title, -> %v", got)
	}
	src := strings.Replace(complSrc, `"strings"`, `"strings"`+"\n\t"+`"/*IMP*/"`, 1)
	src = strings.Replace(src, "/*HERE*/", "", 1)
	src = strings.Replace(src, `"/*IMP*/"`, `"/*HERE*/"`, 1)
	items, got = completeAt(t, src, "path/f")
	if len(items) == 0 || items[0].Label != "path/filepath" || items[0].Replace != len("path/f") {
		t.Errorf("import path -> %v", got)
	}
}

// A line that is not finished yet can leave the parser with more errors than it reports before it
// gives the file up, and then the file would be no part of its package: nothing to complete.
func TestCompleteWhereTheParserGivesUp(t *testing.T) {
	// What follows the cursor is what the parser stumbles over, one error for each statement.
	src := strings.Replace(complSrc, "\t/*HERE*/\n", "\t/*HERE*/\n"+strings.Repeat("\tif limit > 1 {\n\t\treturn\n\t}\n", 12), 1)
	for _, typed := range []string{"fmt.Println(it.", "fmt.Println(sq.", "fmt.Println(strings."} {
		broken := strings.Replace(src, "/*HERE*/", typed, 1)
		f, _ := parser.ParseFile(token.NewFileSet(), "main.go", broken, parser.SkipObjectResolution)
		if f != nil && f.Name != nil && f.Name.Name != "" {
			t.Fatalf("%q: the parser kept the file, so this tests nothing", typed)
		}
	}
	_, got := completeAt(t, src, "fmt.Println(it.")
	if !has(got, "name", "count", "b", "Describe") {
		t.Errorf("fmt.Println(it. -> %v", got)
	}
	_, got = completeAt(t, src, "fmt.Println(sq.")
	if !has(got, "Area", "S") {
		t.Errorf("fmt.Println(sq. -> %v", got)
	}
	_, got = completeAt(t, src, "fmt.Println(strings.")
	if !has(got, "NewReader", "Builder") {
		t.Errorf("fmt.Println(strings. -> %v", got)
	}
}

const refsSrc = `package main

import (
	"fmt"

	"sample/shapes"
)

type box struct{ w, h float64 }

func (b box) Area() float64 { return b.w * b.h }

func describe(s shapes.Shape) string {
	switch v := s.(type) {
	case shapes.Square:
		return fmt.Sprint("square ", v.S)
	case box:
		return fmt.Sprint("box ", v.w)
	}
	return ""
}

func main() {
	sq := shapes.Make()
	c := shapes.Circle{R: 1}
	b := box{1, 2}
	fmt.Println(sq.Area(), c.Area(), b.Area(), describe(sq), describe(b))
}
`

func refsProject(t testing.TB) (string, *Engine) {
	root := writeTree(t, map[string]string{
		"go.mod":                "module sample\n\ngo 1.24\n",
		"shapes/shapes.go":      shapesSrc,
		"shapes/shapes_test.go": "package shapes\n\nimport \"testing\"\n\nfunc TestArea(t *testing.T) {\n\tif Make().Area() != 4 {\n\t\tt.Fail()\n\t}\n}\n",
		"shapes/x_test.go":      "package shapes_test\n\nimport (\n\t\"testing\"\n\n\t\"sample/shapes\"\n)\n\nfunc TestX(t *testing.T) {\n\t_ = shapes.Square{}.Area()\n}\n",
		"main.go":               refsSrc,
	})
	return root, New(Options{Root: root})
}

func TestReferences(t *testing.T) {
	root, e := refsProject(t)
	s := e.Snapshot(nil)
	main := filepath.Join(root, "main.go")
	// Square.Area: the declaration, one use here, one in each kind of test; not Circle.Area or box.Area.
	line, col := cursor(t, refsSrc, "sq.Area", 3)
	target, refs, err := s.References(main, line, col)
	if err != nil || target == nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range refs {
		rel, _ := filepath.Rel(root, r.File)
		got = append(got, fmt.Sprintf("%s:%d decl=%v", filepath.ToSlash(rel), r.Line, r.Decl))
	}
	want := []string{"main.go:27 decl=false", "shapes/shapes.go:17 decl=true", "shapes/shapes_test.go:6 decl=false", "shapes/x_test.go:10 decl=false"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("Square.Area:\n got %v\nwant %v", got, want)
	}
	// A local variable is searched in its file only; a type switch variable has all its clauses.
	line, col = cursor(t, refsSrc, "v := s", 0)
	_, refs, _ = s.References(main, line, col)
	if len(refs) != 3 {
		t.Errorf("type switch variable: %d references, want 3: %+v", len(refs), refs)
	}
	// An unexported field.
	line, col = cursor(t, refsSrc, "b.w * ", 2)
	_, refs, _ = s.References(main, line, col)
	if len(refs) != 3 {
		t.Errorf("field w: %d references, want 3: %+v", len(refs), refs)
	}
}

func TestImplementations(t *testing.T) {
	root, e := refsProject(t)
	s := e.Snapshot(nil)
	main := filepath.Join(root, "main.go")
	names := func(list []Implementation) string {
		var out []string
		for _, im := range list {
			out = append(out, im.Relation+":"+im.Name)
		}
		return strings.Join(out, " ")
	}
	line, col := cursor(t, refsSrc, "shapes.Shape", 7)
	_, impls, err := s.Implementations(main, line, col)
	if err != nil {
		t.Fatal(err)
	}
	// Each implementing type is followed by its methods that satisfy the interface.
	if got := names(impls); got != "implemented-by:box method-impl:box.Area implemented-by:Circle method-impl:Circle.Area implemented-by:Square method-impl:Square.Area" {
		t.Errorf("Shape: %s", got)
	}
	line, col = cursor(t, refsSrc, "type box", 5)
	_, impls, _ = s.Implementations(main, line, col)
	if got := names(impls); got != "implements:shapes.Shape" {
		t.Errorf("box: %s", got)
	}
	line, col = cursor(t, refsSrc, "(b box) Area", 8)
	_, impls, _ = s.Implementations(main, line, col)
	if got := names(impls); got != "method-of:shapes.Shape.Area" {
		t.Errorf("box.Area: %s", got)
	}
}

func TestCallHierarchy(t *testing.T) {
	root, e := refsProject(t)
	s := e.Snapshot(nil)
	main := filepath.Join(root, "main.go")
	line, col := cursor(t, refsSrc, "func describe", 5)
	target, callers, callees, err := s.CallHierarchy(main, line, col)
	if err != nil || target == nil || target.Name != "describe" {
		t.Fatalf("%+v %v", target, err)
	}
	if len(callers) != 2 || callers[0].Name != "main" {
		t.Errorf("callers: %+v", callers)
	}
	if len(callees) != 1 || callees[0].Name != "Sprint" || callees[0].Receiver != "fmt" {
		t.Errorf("callees: %+v", callees)
	}
	// What calls the caller is found from where that begins.
	if up, _, _, err := s.CallHierarchy(main, callers[0].FuncLine-1, 0); err != nil || up == nil || up.Name != "main" {
		t.Errorf("the function at the caller: %+v %v", up, err)
	}
}

func TestSignatureHintsTokens(t *testing.T) {
	root, e := sampleProject(t)
	main := filepath.Join(root, "main.go")
	src := strings.Replace(mainSrc, `r.Len()`, `r.Len()`+"\n\t"+`_ = strings.Repeat("ab", )`, 1)
	s := e.Snapshot(map[string]string{main: src})
	if err := s.Warm(main); err != nil {
		t.Fatal(err)
	}
	line, col := cursor(t, src, `Repeat("ab", `, len(`Repeat("ab", `))
	sig, err := s.SignatureHelp(main, line, col)
	if err != nil || sig == nil {
		t.Fatalf("no signature: %v", err)
	}
	if sig.Label != "func Repeat(s string, count int) string" || sig.Active != 1 || sig.Params[1] != "count int" || sig.Label[sig.Spans[1][0]:sig.Spans[1][1]] != "count int" {
		t.Errorf("signature: %+v", sig)
	}
	hints, err := s.InlayHints(main)
	if err != nil {
		t.Fatal(err)
	}
	var hs []string
	for _, h := range hints {
		hs = append(hs, h.Name+" "+h.Type)
	}
	if got := strings.Join(hs, ", "); got != "sh shapes.Shape, sq shapes.Square, r *strings.Reader" {
		t.Errorf("hints: %s", got)
	}
	toks, err := s.SemanticTokens(main)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, tk := range toks {
		kinds[tk.Name] = tk.Kind
	}
	for name, want := range map[string]string{"shapes": "package", "Shape": "interface", "Builder": "type", "Area": "method", "total": "func", "list": "param", "b": "field", "float64": "builtin", "len": "builtin"} {
		if kinds[name] != want {
			t.Errorf("token %s: %q, want %q", name, kinds[name], want)
		}
	}
}

func TestDiagnosticsAndAnalyzers(t *testing.T) {
	src := `package main

import "fmt"

func main() {
	var n int = "text"
	fmt.Printf("%d\n", "not a number")
	for i := 0; i < 3; i++ {
		fmt.Println(i)
	}
}
`
	root := writeTree(t, map[string]string{"go.mod": "module sample\n\ngo 1.24\n", "main.go": src})
	e := New(Options{Root: root})
	main := filepath.Join(root, "main.go")
	diags, err := e.Snapshot(nil).Diagnostics(main, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(diags) != 2 || diags[0].Line != 6 || !strings.Contains(diags[0].Message, "cannot use") {
		t.Errorf("type errors: %+v", diags)
	}
	// Once it compiles, the analyzers have their say.
	fixed := strings.Replace(src, `var n int = "text"`, "n := 1\n\t_ = n", 1)
	found, err := e.Snapshot(map[string]string{main: fixed}).Analyze(main, Checks{})
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, d := range found[main] {
		sources = append(sources, d.Source)
		if d.Source == "rangeint" {
			if len(d.Fixes) == 0 {
				t.Errorf("rangeint has no fix")
				continue
			}
			out, ok := ApplyEdits(fixed, d.Fixes[0].Edits)
			if !ok || !strings.Contains(out, "for i := range 3 {") {
				t.Errorf("rangeint fix: %q", out)
			}
		}
	}
	if got := strings.Join(sources, ","); !strings.Contains(got, "printf") || !strings.Contains(got, "rangeint") {
		t.Errorf("analyzers: %s (%+v)", got, found[main])
	}
}

func TestHoverSaysHowAStructIsLaidOut(t *testing.T) {
	if bits.UintSize != 64 {
		t.Skip("the sizes are those of a 64-bit platform")
	}
	const src = `package main

type Inner struct {
	a bool
	b int64
}

type Outer struct {
	flag bool
	in   Inner
	name string
	*Inner
}

type Pair[T any] struct {
	left  T
	right *T
}

type Named int

func main() {
	var o Outer
	o.in.b = 1
	o.a = true
	_ = Outer{name: "x"}
	_ = Pair[int32]{}
	var n Named
	_ = n
}
`
	root := writeTree(t, map[string]string{"go.mod": "module layout\n\ngo 1.24\n", "main.go": src})
	s := New(Options{Root: root}).Snapshot(nil)
	for _, c := range []struct {
		needle string
		off    int
		want   string // the last line of what is shown, or "" if nothing is said of sizes
	}{
		{"Inner struct", 0, "// 16 bytes, 7 of them padding"},
		{"Outer struct", 0, "// 48 bytes, 7 of them padding"},
		{"in   Inner", 0, "// at offset 8, 16 bytes"},
		{"o.in.b", 5, "// at offset 8, 8 bytes"},
		{"o.a = true", 2, "// at offset 0, 1 byte"}, // in the struct it is promoted from
		{"name: \"x\"", 0, "// at offset 24, 16 bytes"},
		{"Pair[int32]{}", 0, "// 16 bytes, 4 of them padding"}, // with its types given
		{"Pair[T any]", 0, ""},
		{"left  T", 0, ""},
		{"Named int", 0, ""},
		{"var o Outer", 4, ""},
	} {
		line, col := cursor(t, src, c.needle, c.off)
		o, err := s.Hover(filepath.Join(root, "main.go"), line, col)
		if err != nil || o == nil {
			t.Fatalf("%s: no hover: %v", c.needle, err)
		}
		lines := strings.Split(o.Signature, "\n")
		got := lines[len(lines)-1]
		if c.want == "" && (strings.Contains(o.Signature, "bytes") || strings.Contains(o.Signature, "offset")) || c.want != "" && got != c.want {
			t.Errorf("%s: %q, want %q", c.needle, o.Signature, c.want)
		}
	}
}

func TestCompleteConcurrentDocRaceAndEmptyPrefixLocalDoc(t *testing.T) {
	const src = `package main

// localHelper computes the magic answer.
func localHelper() int { return 42 }

func main() {
	_ = 
}
`
	root := writeTree(t, map[string]string{"go.mod": "module sample\n\ngo 1.24\n", "main.go": src})
	file := filepath.Join(root, "main.go")
	eng := New(Options{Root: root})

	// Empty prefix (start == off, right after "_ = "): local declaration doc must survive pf.tok removal.
	line, col := cursor(t, src, "_ = ", len("_ = "))
	items, err := eng.Snapshot(map[string]string{file: src}).Complete(file, line, col, 50)
	if err != nil {
		t.Fatal(err)
	}
	foundDoc := ""
	for _, it := range items {
		if it.Label == "localHelper" {
			foundDoc = it.Doc
		}
	}
	if !strings.Contains(foundDoc, "magic answer") {
		t.Fatalf("empty-prefix local candidate lost its doc: %q", foundDoc)
	}

	// Concurrent Complete calls sharing the same complCache must not race on candidate doc fields.
	typedSrc := strings.Replace(src, "_ = ", "_ = l", 1)
	tLine, tCol := cursor(t, typedSrc, "_ = l", len("_ = l"))
	// Seed complCache first, then hammer with different prefix lengths on the same start offset.
	_, _ = eng.Snapshot(map[string]string{file: typedSrc}).Complete(file, tLine, tCol, 1)
	done := make(chan error, 16)
	for g := range 16 {
		go func(k int) {
			s2 := typedSrc
			c2 := tCol
			if k%2 == 1 {
				s2 = strings.Replace(src, "_ = ", "_ = lo", 1)
				c2 = tCol + 1
			}
			_, cerr := eng.Snapshot(map[string]string{file: s2}).Complete(file, tLine, c2, 50)
			done <- cerr
		}(g)
	}
	for range 16 {
		if cerr := <-done; cerr != nil {
			t.Fatal(cerr)
		}
	}
}

func TestEngineCloseUnpinsRetireListAndGenericAliasAsmHeader(t *testing.T) {
	const src = `package p

type Box[T any] = struct {
	V T
}

type Concrete struct {
	A int64
}
`
	root := writeTree(t, map[string]string{"go.mod": "module sample\n\ngo 1.24\n", "p.go": src})
	file := filepath.Join(root, "p.go")
	eng := New(Options{Root: root})

	// Generic type aliases must be skipped cleanly in AsmHeader without panicking in sizes.Sizeof.
	hdr, err := eng.Snapshot(nil).AsmHeader(root, "amd64")
	if err != nil || !strings.Contains(hdr, "Concrete__size") || strings.Contains(hdr, "Box__size") {
		t.Fatalf("AsmHeader = %q (err=%v)", hdr, err)
	}

	// Trigger a reparse so eng enters retireList, then verify Close() immediately removes eng from retireList.
	_, _ = eng.Snapshot(map[string]string{file: src + "\n// edit 1\n"}).Diagnostics(file, false)
	_, _ = eng.Snapshot(map[string]string{file: src + "\n// edit 2\n"}).Diagnostics(file, false)
	eng.Close()
	retireMu.Lock()
	_, pinned := retireList[eng]
	retireMu.Unlock()
	if pinned {
		t.Fatal("closed Engine remained pinned in global retireList")
	}
}
