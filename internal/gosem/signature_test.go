package gosem

import (
	"path/filepath"
	"strings"
	"testing"
)

// changeIn runs fn on a project whose cursor is at the mark "«»" in one of its files, and returns
// the new content of the files it changes, by path from the root.
func changeIn(t *testing.T, files map[string]string, fn func(s *Snapshot, file string, line, col int) (*Change, error)) (map[string]string, *Change, error) {
	t.Helper()
	tree := map[string]string{"go.mod": "module sample\n\ngo 1.24\n"}
	active, line, col := "", 0, 0
	for name, src := range files {
		if at := strings.Index(src, "«»"); at >= 0 {
			active = name
			line = strings.Count(src[:at], "\n")
			col = at - strings.LastIndex(src[:at], "\n") - 1
			src = strings.Replace(src, "«»", "", 1)
		}
		tree[name] = src
	}
	root := writeTree(t, tree)
	s := New(Options{Root: root}).Snapshot(nil)
	c, err := fn(s, filepath.Join(root, active), line, col)
	if err != nil {
		return nil, nil, err
	}
	got, err := s.Apply(c)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for p, content := range got {
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = content
	}
	return out, c, nil
}

func TestChangeSignature(t *testing.T) {
	for _, c := range []struct {
		name  string
		spec  string
		files map[string]string
		want  map[string]string
		err   string
	}{
		{"reorder, add and namesakes", "b int, a int, scale int = 2", map[string]string{
			"a.go":     "package sample\n\nimport \"strings\"\n\nfunc «»Index(a int, b int) int {\n\treturn a + b\n}\n\nvar x = Index(1, 2) + strings.Index(\"a\", \"b\")\n\ntype T struct{}\n\nfunc (T) Index(a, b int) int { return T{}.Index(3, 4) }\n",
			"sub/b.go": "package sub\n\nimport \"sample\"\n\nvar y = sample.Index(sample.Index(1, 2), 3)\n"},
			map[string]string{
				"a.go":     "package sample\n\nimport \"strings\"\n\nfunc Index(b int, a int, scale int) int {\n\treturn a + b\n}\n\nvar x = Index(2, 1, 2) + strings.Index(\"a\", \"b\")\n\ntype T struct{}\n\nfunc (T) Index(a, b int) int { return T{}.Index(3, 4) }\n",
				"sub/b.go": "package sub\n\nimport \"sample\"\n\nvar y = sample.Index(3, sample.Index(2, 1, 2), 2)\n"}, ""},
		{"context", "ctx context.Context, s string", map[string]string{
			"a.go": "package sample\n\nfunc «»load(s string) {}\n\nfunc f() { load(\"x\") }\n",
			"b.go": "package sample\n\nimport \"context\"\n\nfunc g(ctx context.Context) {\n\tload(\n\t\t\"y\",\n\t)\n}\n"},
			map[string]string{
				"a.go": "package sample\n\nimport \"context\"\n\nfunc load(ctx context.Context, s string) {}\n\nfunc f() { load(context.TODO(), \"x\") }\n",
				"b.go": "package sample\n\nimport \"context\"\n\nfunc g(ctx context.Context) {\n\tload(ctx, \"y\")\n}\n"}, ""},
		{"append keeps the layout", "s string, deep bool", map[string]string{
			"a.go": "package sample\n\nfunc «»load(s string) {}\n\nfunc f() {\n\tload(\n\t\t\"x\", // why\n\t)\n\tload(func() string { load(\"in\"); return \"\" }())\n}\n"},
			map[string]string{
				"a.go": "package sample\n\nfunc load(s string, deep bool) {}\n\nfunc f() {\n\tload(\n\t\t\"x\", false, // why\n\t)\n\tload(func() string { load(\"in\", false); return \"\" }(), false)\n}\n"}, ""},
		{"interface and implementations", "key string, n int = 1", map[string]string{
			"a.go":     "package sample\n\ntype Store interface {\n\t«»Get(key string) int\n}\n\ntype mem struct{}\n\nfunc (m *mem) Get(k string) int { return len(k) }\n\nfunc use(s Store) int { return s.Get(\"x\") + (*mem).Get(nil, \"y\") }\n",
			"sub/b.go": "package sub\n\nimport \"sample\"\n\ntype Disk struct{}\n\nfunc (Disk) Get(string) int { return 0 }\n\nvar _ sample.Store = Disk{}\n\ntype Other struct{}\n\nfunc (Other) Get(int) int { return Other{}.Get(1) }\n"},
			map[string]string{
				"a.go":     "package sample\n\ntype Store interface {\n\tGet(key string, n int) int\n}\n\ntype mem struct{}\n\nfunc (m *mem) Get(k string, n int) int { return len(k) }\n\nfunc use(s Store) int { return s.Get(\"x\", 1) + (*mem).Get(nil, \"y\", 1) }\n",
				"sub/b.go": "package sub\n\nimport \"sample\"\n\ntype Disk struct{}\n\nfunc (Disk) Get(string, int) int { return 0 }\n\nvar _ sample.Store = Disk{}\n\ntype Other struct{}\n\nfunc (Other) Get(int) int { return Other{}.Get(1) }\n"}, ""},
		{"rename a parameter", "total int", map[string]string{
			"a.go": "package sample\n\nfunc «»f(n int) int {\n\tif n > 1 {\n\t\treturn f(n - 1)\n\t}\n\treturn n\n}\n"},
			map[string]string{"a.go": "package sample\n\nfunc f(total int) int {\n\tif total > 1 {\n\t\treturn f(total - 1)\n\t}\n\treturn total\n}\n"}, ""},
		{"remove", "b int", map[string]string{
			"a.go": "package sample\n\nfunc «»f(a, b int) int { return b }\n\nvar x = f(1, 2)\n"},
			map[string]string{"a.go": "package sample\n\nfunc f(b int) int { return b }\n\nvar x = f(2)\n"}, ""},
		{"remove what is used", "b int", map[string]string{
			"a.go": "package sample\n\nfunc «»f(a, b int) int { return a + b }\n\nvar x = f(1, 2)\n"}, nil, "undefined: a"},
		{"remove an effect", "b int", map[string]string{
			"a.go": "package sample\n\nfunc g() int { return 1 }\n\nfunc «»f(a, b int) int { return b }\n\nvar x = f(g(), 2)\n"}, nil, "does something"},
		{"variadic", "prefix string = \"p\", args ...any", map[string]string{
			"a.go": "package sample\n\nfunc «»logf(args ...any) {}\n\nfunc f(list []any) {\n\tlogf()\n\tlogf(1, 2)\n\tlogf(list...)\n}\n"},
			map[string]string{"a.go": "package sample\n\nfunc logf(prefix string, args ...any) {}\n\nfunc f(list []any) {\n\tlogf(\"p\")\n\tlogf(\"p\", 1, 2)\n\tlogf(\"p\", list...)\n}\n"}, ""},
		{"used as a value", "a int, b int", map[string]string{
			"a.go": "package sample\n\nfunc «»f(a int) {}\n\nvar x func(int) = f\n"}, nil, "this would break a.go:5"},
		{"a default of the package", "a int, o Opts = Default", map[string]string{
			"a.go":     "package sample\n\ntype Opts struct{ n int }\n\nvar Default Opts\n\nfunc «»F(a int) {}\n",
			"sub/b.go": "package sub\n\nimport s \"sample\"\n\nfunc f() { s.F(1) }\n"},
			map[string]string{
				"a.go":     "package sample\n\ntype Opts struct{ n int }\n\nvar Default Opts\n\nfunc F(a int, o Opts) {}\n",
				"sub/b.go": "package sub\n\nimport s \"sample\"\n\nfunc f() { s.F(1, s.Default) }\n"}, ""},
		{"no such type", "a Nope", map[string]string{"a.go": "package sample\n\nfunc «»f() {}\n"}, nil, "no type Nope"},
		{"nonsense", "a int) (b", map[string]string{"a.go": "package sample\n\nfunc «»f() {}\n"}, nil, "only the parameters"},
		{"foreign", "a int", map[string]string{"a.go": "package sample\n\nimport \"strings\"\n\nvar x = strings.«»Index(\"a\", \"b\")\n"}, nil, "outside this project"},
		{"from the body", "a string", map[string]string{"a.go": "package sample\n\nfunc f(b int) {\n\t«»\n}\n\nfunc g() { f(1) }\n"}, nil, "this would break"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := changeIn(t, c.files, func(s *Snapshot, file string, line, col int) (*Change, error) {
				return s.ChangeSignature(file, line, col, c.spec)
			})
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q (got %v)", err, c.err, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Errorf("changed %d files, want %d", len(got), len(c.want))
			}
			for name, want := range c.want {
				if got[name] != want {
					t.Errorf("%s:\n%s\nwant:\n%s", name, got[name], want)
				}
			}
		})
	}
}

func TestRenameAlsoChanges(t *testing.T) {
	for _, c := range []struct {
		name  string
		to    string
		old   string
		files map[string]string
		want  map[string]string
		note  string
		err   string
	}{
		{"documentation", "Fetch", "Load", map[string]string{
			"a.go": "package sample\n\n// Load loads. See [Load] and Loader.\nfunc «»Load() {}\n\n// Load is named here by another.\nfunc Other() { Load() }\n"},
			map[string]string{"a.go": "package sample\n\n// Fetch loads. See [Fetch] and Loader.\nfunc Fetch() {}\n\n// Load is named here by another.\nfunc Other() { Fetch() }\n"}, "", ""},
		{"a lower case name in documentation", "key", "id", map[string]string{
			"a.go": "package sample\n\n// id is the id of a thing, see `id`.\nvar «»id int\n"},
			map[string]string{"a.go": "package sample\n\n// key is the id of a thing, see `key`.\nvar key int\n"}, "", ""},
		{"a file for another system", "fetch", "load", map[string]string{
			"a.go": "package sample\n\nfunc «»load() {}\n", "b_plan9.go": "package sample\n\nfunc init() { load() }\n"},
			map[string]string{"a.go": "package sample\n\nfunc fetch() {}\n"}, "b_plan9.go", ""},
		{"a method of a well-known interface", "Text", "String", map[string]string{
			"a.go": "package sample\n\nimport \"fmt\"\n\ntype T struct{}\n\nfunc (T) «»String() string { return \"\" }\n\nfunc f() { fmt.Println(T{}) }\n"},
			map[string]string{"a.go": "package sample\n\nimport \"fmt\"\n\ntype T struct{}\n\nfunc (T) Text() string { return \"\" }\n\nfunc f() { fmt.Println(T{}) }\n"}, "fmt.Stringer", ""},
		{"promoted method", "Run", "Go", map[string]string{
			"a.go":     "package sample\n\ntype I interface{ «»Go() }\n",
			"sub/b.go": "package sub\n\nimport \"sample\"\n\ntype base struct{}\n\nfunc (base) Go() {}\n\ntype T struct{ base }\n\nvar _ sample.I = T{}\n"},
			map[string]string{
				"a.go":     "package sample\n\ntype I interface{ Run() }\n",
				"sub/b.go": "package sub\n\nimport \"sample\"\n\ntype base struct{}\n\nfunc (base) Run() {}\n\ntype T struct{ base }\n\nvar _ sample.I = T{}\n"}, "", ""},
		{"a test type implements it", "Run", "Go", map[string]string{
			"a.go":      "package sample\n\ntype I interface{ «»Go(T) }\n\ntype T struct{}\n",
			"a_test.go": "package sample_test\n\nimport \"sample\"\n\ntype fake struct{}\n\nfunc (fake) Go(t sample.T) {}\n\nvar _ sample.I = fake{}\n"},
			map[string]string{
				"a.go":      "package sample\n\ntype I interface{ Run(T) }\n\ntype T struct{}\n",
				"a_test.go": "package sample_test\n\nimport \"sample\"\n\ntype fake struct{}\n\nfunc (fake) Run(t sample.T) {}\n\nvar _ sample.I = fake{}\n"}, "", ""},
		{"it would hide a promoted one", "Name", "id", map[string]string{
			"a.go":     "package sample\n\ntype Base struct{ Name string }\n\ntype T struct {\n\tBase\n\t«»id string\n}\n",
			"sub/b.go": "package sub\n\nimport \"sample\"\n\nvar x = sample.T{}.Name\n"}, nil, "", "conflict"},
		{"main", "start", "main", map[string]string{"a.go": "package main\n\nfunc «»main() {}\n"}, nil, "", "starts there"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, change, err := changeIn(t, c.files, func(s *Snapshot, file string, line, col int) (*Change, error) {
				return s.Rename(file, line, col, c.old, c.to)
			})
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err = %v, want %q (got %v)", err, c.err, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Errorf("changed %d files, want %d", len(got), len(c.want))
			}
			for name, want := range c.want {
				if got[name] != want {
					t.Errorf("%s:\n%s\nwant:\n%s", name, got[name], want)
				}
			}
			if notes := strings.Join(change.Notes, "; "); (c.note == "") != (notes == "") || !strings.Contains(notes, c.note) {
				t.Errorf("notes = %q, want %q", notes, c.note)
			}
		})
	}
}
