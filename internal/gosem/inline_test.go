package gosem

import (
	"strings"
	"testing"
)

func TestInlineFunction(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  map[string]string
		note  string
		err   string
	}{
		{"one call", map[string]string{
			"a.go": "package sample\n\n// double doubles.\nfunc double(n int) int { return n * 2 }\n\nfunc f(k int) int {\n\treturn doub«»le(k+1) + double(k)\n}\n"},
			map[string]string{"a.go": "package sample\n\n// double doubles.\nfunc double(n int) int { return n * 2 }\n\nfunc f(k int) int {\n\treturn (k+1)*2 + double(k)\n}\n"}, "", ""},
		{"all calls, in every package", map[string]string{
			"a.go":     "package sample\n\nimport \"strings\"\n\n// Up is it.\nfunc «»Up(s string) string { return strings.ToUpper(s) }\n\nfunc f() string { return Up(Up(\"a\")) }\n",
			"sub/b.go": "package sub\n\nimport \"sample\"\n\nvar x = sample.Up(\"b\")\n\nvar y = sample.Up(\"c\")\n"},
			map[string]string{
				"a.go":     "package sample\n\nimport \"strings\"\n\nfunc f() string { return strings.ToUpper(strings.ToUpper(\"a\")) }\n",
				"sub/b.go": "package sub\n\nimport \"strings\"\n\nvar x = strings.ToUpper(\"b\")\n\nvar y = strings.ToUpper(\"c\")\n"}, "", ""},
		{"a method", map[string]string{
			"a.go": "package sample\n\ntype T struct{ n int }\n\nfunc (t *T) «»add(k int) { t.n += k }\n\nfunc f(t *T) {\n\tt.add(2)\n}\n"},
			map[string]string{"a.go": "package sample\n\ntype T struct{ n int }\n\nfunc f(t *T) {\n\tt.n += 2\n}\n"}, "", ""},
		{"also used as a value", map[string]string{
			"a.go": "package sample\n\nfunc «»one() int { return 1 }\n\nvar x = one()\n\nvar f = one\n"},
			map[string]string{"a.go": "package sample\n\nfunc one() int { return 1 }\n\nvar x = 1\n\nvar f = one\n"}, "1 use(s)", ""},
		{"unused", map[string]string{"a.go": "package sample\n\nfunc «»one() int { return 1 }\n"}, nil, "", "not called anywhere"},
		{"an interface", map[string]string{"a.go": "package sample\n\ntype I interface{ M() }\n\nfunc f(i I) { i.«»M() }\n"}, nil, "", "interface"},
		{"another module", map[string]string{"a.go": "package sample\n\nimport \"strings\"\n\nvar x = strings.«»ToUpper(\"a\")\n"}, nil, "", "outside this project"},
		{"a variable still works", map[string]string{"a.go": "package sample\n\nfunc f() int {\n\t«»n := 1\n\treturn n + 2\n}\n"},
			map[string]string{"a.go": "package sample\n\nfunc f() int {\n\treturn int(1) + 2\n}\n"}, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, change, err := changeIn(t, c.files, func(s *Snapshot, file string, line, col int) (*Change, error) {
				return s.Inline(file, line, col)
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
