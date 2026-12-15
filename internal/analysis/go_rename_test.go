package analysis_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/fs"
)

// rename runs RenameGo on a throwaway module. The cursor is at the «|» marker in one of the files.
func rename(t *testing.T, files map[string]string, oldName, newName string) (map[string]string, error) {
	t.Helper()
	root := t.TempDir()
	all := map[string]string{"go.mod": "module m\n\ngo 1.22\n"}
	for k, v := range files {
		all[k] = v
	}
	var paths []string
	active, line, col := "", 0, 0
	for name, src := range all {
		fp := filepath.Join(root, name)
		if i := strings.Index(src, "|"); i >= 0 && strings.HasSuffix(name, ".go") {
			active, line, col = fp, strings.Count(src[:i], "\n"), i-strings.LastIndex(src[:i], "\n")-1
			src = src[:i] + src[i+1:]
		}
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, fp)
	}
	res, err := analysis.RenameGo(fs.NewOSFS(), root, paths, nil, active, line, col, oldName, newName)
	out := map[string]string{}
	for fp, src := range res.Files {
		rel, _ := filepath.Rel(root, fp)
		out[filepath.ToSlash(rel)] = src
	}
	return out, err
}

func TestRenameGoScopes(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		old, new string
		want     map[string]string // exact results; files left out must be untouched
		err      string
	}{
		{"local only", map[string]string{"a.go": "package m\n\nfunc f() int {\n\t|n := 1\n\treturn n\n}\n\nfunc g() int {\n\tn := 2 // n\n\treturn n\n}\n"}, "n", "count",
			map[string]string{"a.go": "package m\n\nfunc f() int {\n\tcount := 1\n\treturn count\n}\n\nfunc g() int {\n\tn := 2 // n\n\treturn n\n}\n"}, ""},
		{"shadowed", map[string]string{"a.go": "package m\n\nvar |x = 1\n\nfunc f() int {\n\ty := x\n\tx := 2\n\treturn x + y\n}\n"}, "x", "z",
			map[string]string{"a.go": "package m\n\nvar z = 1\n\nfunc f() int {\n\ty := z\n\tx := 2\n\treturn x + y\n}\n"}, ""},
		{"capture refused", map[string]string{"a.go": "package m\n\nvar |x = 1\n\nfunc f() int {\n\ty := 2\n\treturn x + y\n}\n"}, "x", "y", nil, "conflict"},
		{"redeclaration refused", map[string]string{"a.go": "package m\n\nfunc |x() {}\nfunc y() {}\n"}, "x", "y", nil, "would"},
		{"across packages", map[string]string{
			"a.go":        "package m\n\nfunc |Do() {}\n",
			"sub/b.go":    "package sub\n\nimport \"m\"\n\nfunc Do() { m.Do() }\n",
			"a_test.go":   "package m\n\nfunc helper() { Do() }\n",
			"ext_test.go": "package m_test\n\nimport \"m\"\n\nfunc helper() { m.Do() }\n"}, "Do", "Run",
			map[string]string{
				"a.go":        "package m\n\nfunc Run() {}\n",
				"sub/b.go":    "package sub\n\nimport \"m\"\n\nfunc Do() { m.Run() }\n",
				"a_test.go":   "package m\n\nfunc helper() { Run() }\n",
				"ext_test.go": "package m_test\n\nimport \"m\"\n\nfunc helper() { m.Run() }\n"}, ""},
		{"field vs variable", map[string]string{"a.go": "package m\n\ntype T struct{ |id int }\n\nfunc f(t T) int {\n\tid := t.id\n\treturn id + T{id: id}.id\n}\n"}, "id", "key",
			map[string]string{"a.go": "package m\n\ntype T struct{ key int }\n\nfunc f(t T) int {\n\tid := t.key\n\treturn id + T{key: id}.key\n}\n"}, ""},
		{"embedded type", map[string]string{"a.go": "package m\n\ntype |Base struct{}\n\ntype T struct{ Base }\n\nvar b = T{}.Base\n"}, "Base", "Root",
			map[string]string{"a.go": "package m\n\ntype Root struct{}\n\ntype T struct{ Root }\n\nvar b = T{}.Root\n"}, ""},
		{"interface method", map[string]string{
			"a.go":     "package m\n\ntype I interface{ |Go() }\n",
			"sub/b.go": "package sub\n\nimport \"m\"\n\ntype T struct{}\n\nfunc (*T) Go() {}\n\nvar _ m.I = (*T)(nil)\n\ntype U struct{}\n\nfunc (U) Go(int) {}\n"}, "Go", "Run",
			map[string]string{
				"a.go":     "package m\n\ntype I interface{ Run() }\n",
				"sub/b.go": "package sub\n\nimport \"m\"\n\ntype T struct{}\n\nfunc (*T) Run() {}\n\nvar _ m.I = (*T)(nil)\n\ntype U struct{}\n\nfunc (U) Go(int) {}\n"}, ""},
		{"foreign interface refused", map[string]string{"a.go": "package m\n\ntype E struct{}\n\nfunc (E) |Error() string { return \"\" }\n\nvar _ error = E{}\n"}, "Error", "Text", nil, "would break"},
		{"type switch", map[string]string{"a.go": "package m\n\nfunc f(a any) any {\n\tswitch |v := a.(type) {\n\tcase int:\n\t\treturn v + 1\n\tcase string:\n\t\treturn v\n\t}\n\treturn nil\n}\n"}, "v", "val",
			map[string]string{"a.go": "package m\n\nfunc f(a any) any {\n\tswitch val := a.(type) {\n\tcase int:\n\t\treturn val + 1\n\tcase string:\n\t\treturn val\n\t}\n\treturn nil\n}\n"}, ""},
		{"standard library refused", map[string]string{"a.go": "package m\n\nimport \"errors\"\n\nvar e = errors.|New(\"x\")\n"}, "New", "Make", nil, "outside"},
		{"package refused", map[string]string{"a.go": "package m\n\nimport \"errors\"\n\nvar e = |errors.New(\"x\")\n"}, "errors", "errs", nil, "package"},
		{"keyword refused", map[string]string{"a.go": "package m\n\nvar |x int\n"}, "x", "func", nil, "valid"},
		{"generic", map[string]string{"a.go": "package m\n\ntype L[T any] struct{ |head T }\n\nfunc (l L[T]) Get() T { return l.head }\n\nvar s = L[int]{head: 1}.head\n"}, "head", "top",
			map[string]string{"a.go": "package m\n\ntype L[T any] struct{ top T }\n\nfunc (l L[T]) Get() T { return l.top }\n\nvar s = L[int]{top: 1}.top\n"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := rename(t, c.files, c.old, c.new)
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
				t.Errorf("changed files %v, want %v", got, c.want)
			}
			for fp, want := range c.want {
				if got[fp] != want {
					t.Errorf("%s:\n%s\nwant:\n%s", fp, got[fp], want)
				}
			}
		})
	}
}
