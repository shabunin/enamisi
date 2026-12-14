package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// project writes files, and returns the directory they are in.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// find returns what is found as "file:line text", with the places in brackets.
func find(t *testing.T, root string, q Query, edited map[string]string) string {
	t.Helper()
	res, err := Find(context.Background(), NewTree(root), q, edited, 100)
	if err != nil {
		return "error: " + err.Error()
	}
	var out []string
	for _, m := range res.Lines {
		text := m.Text
		for _, s := range slices.Backward(m.Spans) {
			text = text[:s[0]] + "[" + text[s[0]:s[1]] + "]" + text[s[1]:]
		}
		rel, _ := filepath.Rel(root, m.Path)
		out = append(out, fmt.Sprintf("%s:%d %s", filepath.ToSlash(rel), m.Line, text))
	}
	return strings.Join(out, "\n")
}

func TestFind(t *testing.T) {
	root := project(t, map[string]string{
		"a.go":               "Foo foo\nfood\n\n\tx := a.b(c)\n",
		"sub/b.c":            "crlf foo\r\nend\r\n",
		"sub/deep/c.txt":     "їжак foo\n-foo",
		".github/ci.yml":     "foo: 1\n",
		".git/config":        "foo\n",
		"node_modules/x.js":  "foo\n",
		"out/CMakeCache.txt": "foo\n",
		"out/in/x.txt":       "foo\n",
		"binary.bin":         "foo\x00foo\n",
		"empty":              "",
	})
	all := []string{".github/ci.yml:1 [foo]: 1", "a.go:1 [Foo] [foo]", "a.go:2 [foo]d",
		"sub/b.c:1 crlf [foo]", "sub/deep/c.txt:1 їжак [foo]", "sub/deep/c.txt:2 -[foo]"}
	for _, c := range []struct {
		q    Query
		want []string
	}{
		{Query{Text: "foo"}, all},
		{Query{Text: "FOO"}, nil},
		{Query{Text: "Foo"}, []string{"a.go:1 [Foo] foo"}},
		{Query{Text: "foo", Case: true, Files: "*.go"}, []string{"a.go:1 Foo [foo]", "a.go:2 [foo]d"}},
		{Query{Text: "foo", Word: true, Files: "*.go"}, []string{"a.go:1 [Foo] [foo]"}},
		{Query{Text: "foo", Files: "sub"}, all[3:]},
		{Query{Text: "foo", Files: "./sub/deep/"}, all[4:]},
		{Query{Text: "foo", Files: "deep"}, all[4:]},
		{Query{Text: "foo", Files: "*.{go,c}, !sub"}, all[1:3]},
		{Query{Text: "foo", Files: "!*.go,!*.yml"}, all[3:]},
		{Query{Text: "a.b("}, []string{"a.go:4 \tx := [a.b(]c)"}},
		{Query{Text: "A.B("}, nil},
		{Query{Text: "-foo"}, []string{"sub/deep/c.txt:2 [-foo]"}},
		{Query{Text: `fo+$`, Regexp: true, Files: "*.c"}, []string{"sub/b.c:1 crlf [foo]"}},
		{Query{Text: `^$`, Regexp: true}, []string{"a.go:3 []"}},
		{Query{Text: `^foo`, Regexp: true, Case: true}, []string{".github/ci.yml:1 [foo]: 1", "a.go:2 [foo]d"}},
		{Query{Text: `\Wfoo`, Regexp: true}, []string{"a.go:1 Foo[ foo]", "sub/b.c:1 crlf[ foo]", "sub/deep/c.txt:1 їжак[ foo]", "sub/deep/c.txt:2 [-foo]"}},
		{Query{Text: `[^a]oo`, Regexp: true, Files: "deep"}, []string{"sub/deep/c.txt:1 їжак [foo]", "sub/deep/c.txt:2 -[foo]"}},
		{Query{Text: `end\s*`, Regexp: true}, []string{"sub/b.c:2 [end]"}},
		{Query{Text: `foo|food`, Regexp: true, Word: true, Files: "*.go"}, []string{"a.go:1 [Foo] [foo]", "a.go:2 [food]"}},
		{Query{Text: "ЇЖАК"}, nil},
		{Query{Text: "жак"}, []string{"sub/deep/c.txt:1 ї[жак] foo"}},
		{Query{Text: "жак", Word: true}, nil},
		{Query{Text: "їжак", Word: true}, []string{"sub/deep/c.txt:1 [їжак] foo"}},
		{Query{Text: "(x", Regexp: true}, []string{"error: missing closing ): `(x`"}},
		{Query{Text: "foo", Files: "*.{"}, []string{"error: not a pattern of file names: *.{"}},
		{Query{}, nil},
	} {
		if got := find(t, root, c.q, nil); got != strings.Join(c.want, "\n") {
			t.Errorf("%+v:\n%s", c.q, got)
		}
	}

	// What is being edited counts, not what is on disk.
	got := find(t, root, Query{Text: "foo", Files: "*.go,new"}, map[string]string{
		filepath.Join(root, "a.go"):      "one foo\n",
		filepath.Join(root, "new/n.c"):   "two foo\n",
		filepath.Join(root, "sub/b.c"):   "not among them: foo\n",
		filepath.Join(root, "../x/b.go"): "foo\n",
	})
	if got != "a.go:1 one [foo]\nnew/n.c:1 two [foo]" {
		t.Errorf("edited files:\n%s", got)
	}

	for limit := range len(all) + 1 {
		res, err := Find(context.Background(), NewTree(root), Query{Text: "foo"}, nil, limit)
		if len(res.Lines) != limit || res.More != (limit < len(all)) || err != nil {
			t.Errorf("limit %d: %+v %v", limit, res, err)
		}
		if limit > 0 && res.Lines[limit-1].Text != regexp.MustCompile(`^\S+ `).ReplaceAllString(strings.NewReplacer("[", "", "]", "").Replace(all[limit-1]), "") {
			t.Errorf("limit %d: these are not the first ones: %+v", limit, res.Lines)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Find(ctx, NewTree(root), Query{Text: "foo"}, nil, 100); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}

	// The project may have been opened by a link.
	link := filepath.Join(t.TempDir(), "link")
	if os.Symlink(root, link) == nil {
		if got := find(t, link, Query{Text: "foo"}, nil); got != strings.Join(all, "\n") {
			t.Errorf("by a link:\n%s", got)
		}
	}
}

func TestFindLeavesOutWhatGitIgnores(t *testing.T) {
	root := project(t, map[string]string{
		".gitignore":     "*.log\n/gen/\n",
		"a.log":          "foo",
		"tracked.log":    "foo",
		"gen/x.c":        "foo",
		"src/gen/x.c":    "foo",
		"src/.gitignore": "local\n",
		"src/local":      "foo",
		"src/ї new.c":    "foo",
	})
	for _, args := range [][]string{{"init", "-q"}, {"add", "-f", "tracked.log"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if err := cmd.Run(); err != nil {
			t.Skip("git:", err)
		}
	}
	if got := find(t, root, Query{Text: "foo"}, nil); got != "src/gen/x.c:1 [foo]\nsrc/ї new.c:1 [foo]\ntracked.log:1 [foo]" {
		t.Errorf("found:\n%s", got)
	}
	if got := find(t, filepath.Join(root, "src"), Query{Text: "foo"}, nil); got != "gen/x.c:1 [foo]\nї new.c:1 [foo]" {
		t.Errorf("found in a part of a repository:\n%s", got)
	}
}

func TestFindInLongLines(t *testing.T) {
	root := project(t, map[string]string{"min.js": strings.Repeat("ї", 9000) + "foo" + strings.Repeat("ї", 9000) + "\n"})
	res, err := Find(context.Background(), NewTree(root), Query{Text: "foo"}, nil, 10)
	if err != nil || len(res.Lines) != 1 {
		t.Fatal(res, err)
	}
	m := res.Lines[0]
	if !m.Cut || len(m.Text) > 1000 || m.Text[m.Spans[0][0]:m.Spans[0][1]] != "foo" || strings.ContainsRune(m.Text, '\uFFFD') {
		t.Errorf("%+v", m)
	}

	big := filepath.Join(root, "big")
	if err := os.WriteFile(big, []byte("foo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, bigFile+1); err != nil {
		t.Fatal(err)
	}
	if res, _ := Find(context.Background(), NewTree(root), Query{Text: "foo"}, nil, 10); res.Big != 1 {
		t.Errorf("%d big files", res.Big)
	}
}

func TestMask(t *testing.T) {
	for _, c := range []struct {
		mask     string
		has, not string
	}{
		{"", "a.go x/b", ""},
		{"*.go", "a.go x/y/a.go", "a.gone go x.go.txt"},
		{"x", "x x/a y/x/a", "xx/a ax"},
		{"/x", "x x/a", "y/x/a"},
		{"a/b", "a/b a/b/c", "x/a/b a/bb"},
		{"a/*.c", "a/x.c", "a/b/x.c x.c"},
		{"a/**/*.c", "a/x.c a/b/c/x.c", "x.c"},
		{"**/t", "t a/t a/b/t/c", "at"},
		{"a/**", "a/b a/b/c", "ab/c"},
		{"*.{c,h}", "x.c y/x.h", "x.ch x.cpp"},
		{"[a-c]?.go", "a1.go cc.go", "d1.go a.go"},
		{"[!a]x", "bx", "ax"},
		{"a+b.(c)", "a+b.(c)", "aab.c"},
		{"ї*.c", "їж.c", "ж.c"},
		{"*.go, !*_test.go,!vendor", "a.go", "a_test.go vendor/a.go x/vendor/a.go"},
		{" , ,", "a", ""},
	} {
		m, err := parseMask(c.mask)
		if err != nil {
			t.Errorf("%q: %v", c.mask, err)
			continue
		}
		for _, name := range strings.Fields(c.has) {
			if !m.has(name) {
				t.Errorf("%q has not %s", c.mask, name)
			}
		}
		for _, name := range strings.Fields(c.not) {
			if m.has(name) {
				t.Errorf("%q has %s", c.mask, name)
			}
		}
	}
}

func TestReplace(t *testing.T) {
	for _, c := range []struct {
		q     Query
		with  string
		lines []string
		want  []string
	}{
		{Query{Text: "a.b"}, "$1x", []string{"a.b axb", "no", "", "A.b"}, []string{"$1x axb", "no", "", "$1x"}},
		{Query{Text: `(\w+)=(\w+)`, Regexp: true}, "${2}_$1!", []string{"  x=y z", ""}, []string{"  y_x! z", ""}},
		{Query{Text: "foo", Word: true, Case: true}, "", []string{"foo Foo food", "foo"}, []string{" Foo food", ""}},
		{Query{Text: "x$", Regexp: true}, "\tz", []string{"xx"}, []string{"x\tz"}},
		{Query{Text: "a"}, "ї", []string{"\xffa"}, []string{"\xffї"}},
		{Query{Text: "aa"}, "a", []string{"aaaaa"}, []string{"aaa"}},
		{Query{Text: "їж"}, "x", []string{"ЇЖ їж"}, []string{"x x"}},
		{Query{Text: "a"}, "b", nil, []string{}},
		{Query{Text: ""}, "x", []string{"abc", ""}, []string{"abc", ""}},
		{Query{Text: "", Word: true}, "x", []string{"abc"}, []string{"abc"}},
	} {
		got, err := Replace(c.q, c.lines, c.with)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%+v → %q: %.100q %v", c.q, c.with, got, err)
		}
	}
}

// FuzzLines compares the search in a whole file with the one line by line.
func FuzzLines(f *testing.F) {
	f.Add("foo", "a foo\nFoo\r\n\nbar", false, false, false)
	f.Add("o*$", "a foo\nFoo\r\n\nbar\n", true, false, true)
	f.Add("[^a]", "a\nba\n\n", true, true, false)
	f.Add("^|\\s", "a\n\n b", true, false, false)
	f.Fuzz(func(t *testing.T, text, content string, expr, word, capital bool) {
		if strings.Contains(text, "\n") || text == "" || strings.Contains(text, `\A`) || strings.Contains(text, `\z`) || strings.Contains(text, "(?") {
			return
		}
		m, err := Query{Text: text, Regexp: expr, Word: word, Case: capital}.compile()
		if err != nil {
			return
		}
		var want []string
		list := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
		if list[len(list)-1] == "" {
			list = list[:len(list)-1]
		}
		for i, ln := range list {
			hay := []byte(ln)
			if m.fold {
				hay = lower(nil, hay)
			}
			if spans := m.spans([]byte(ln), hay); len(spans) > 0 {
				want = append(want, fmt.Sprint(i+1, ln, spans))
			}
		}
		var got []string
		var small []byte
		for _, found := range m.lines([]byte(content), &small, 1<<20) {
			if found.Cut {
				return
			}
			got = append(got, fmt.Sprint(found.Line, found.Text, found.Spans))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q in %q:\n%q\nwant\n%q", text, content, got, want)
		}
	})
}

func BenchmarkFind(b *testing.B) {
	root := os.Getenv("SEARCH_ROOT")
	if root == "" {
		b.Skip("SEARCH_ROOT is not set")
	}
	tree := NewTree(root)
	tree.list()
	for name, q := range map[string]Query{
		"text":   {Text: "zslfreenode"},
		"case":   {Text: "zslFreeNode", Case: true},
		"word":   {Text: "node", Word: true},
		"regexp": {Text: `zsl\w+\(zsl, `, Regexp: true},
		"none":   {Text: `[a-z]+_nothing_like_it`, Regexp: true},
	} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if _, err := Find(context.Background(), tree, q, nil, 5000); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
