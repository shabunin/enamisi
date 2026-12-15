package analysis

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/lsp"
	"github.com/shabunin/enamisi/internal/platform"
)

// withClangd writes a C project and waits until clangd has started.
func withClangd(t *testing.T, files map[string]string) (sem Sem, path func(string) string) {
	t.Helper()
	if platform.ResolveTool("clangd") == "" {
		t.Skip("clangd is not installed")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root := t.TempDir()
	path = func(name string) string { return filepath.Join(root, name) }
	var all []string
	for name, content := range files {
		if err := os.WriteFile(path(name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		all = append(all, path(name))
	}
	UseClangd(nil)
	t.Cleanup(StopClangd)
	fsys := fs.NewOSFS()
	WarmC(fsys, root, all)
	if !ClangdReady(root) {
		t.Fatal("clangd is not ready")
	}
	return Sem{FS: fsys, Root: root, Wait: 20 * time.Second}, path
}

// eventually calls fn until it is content, as clangd reads files in its own time.
func eventually(fn func() bool) bool {
	for range 100 {
		if fn() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// spot returns the content without the mark | and where that was.
func spot(t *testing.T, marked string) (src string, line, col int) {
	t.Helper()
	before, after, ok := strings.Cut(marked, "|")
	if !ok {
		t.Fatalf("no mark in %q", marked)
	}
	return before + after, strings.Count(before, "\n"), len(before) - strings.LastIndex(before, "\n") - 1
}

const boxHeader = `#ifndef BOX_H
#define BOX_H

/* A box of numbers. */
struct box {
	int count; /* how many there are */
	struct box *next;
};

#define TWICE(x) ((x) * 2)

// Adds up what is in a box.
int box_sum(const struct box *b, int start);
#endif
`

const boxSource = `#include "box.h"

static int helper(int n) { return n + 1; }

int box_sum(const struct box *b, int start)
{
	return helper(b->count) + start;
}
`

func TestClangd(t *testing.T) {
	const use = `#include "box.h"

struct other { int count; };

static int helper(int n) { return n - 1; }

int main(void)
{
	struct box b = { .count = TWICE(2) };
	struct other o = { 1 };
	int count = o.count;
	return helper(count) + box_sum(&b, b.count);
}
`
	sem, path := withClangd(t, map[string]string{"box.h": boxHeader, "box.c": boxSource, "use.c": use})
	at := func(needle string, plus int) (line, col int) {
		i := strings.Index(use, needle) + plus
		return strings.Count(use[:i], "\n"), i - strings.LastIndex(use[:i], "\n") - 1
	}

	t.Run("definition", func(t *testing.T) {
		for _, c := range []struct {
			needle string
			plus   int
			file   string
			line   int
		}{
			{"b.count", 2, "box.h", 6},      // not the field of the other struct
			{"o.count", 2, "use.c", 3},      // nor that of the box
			{"count) +", 0, "use.c", 11},    // nor any, but the local variable
			{"helper(count", 0, "use.c", 5}, // not the one of the other file
			{"TWICE", 0, "box.h", 10},       // a macro
			{`"box.h"`, 2, "box.h", 1},      // a header
			{".count = TW", 1, "box.h", 6},  // in an initializer
			{"struct box b", 8, "box.h", 5}, // a tag
			{"box_sum(&b", 0, "box.c", 5},   // in another file
		} {
			line, col := at(c.needle, c.plus)
			var sym *Symbol
			if !eventually(func() bool {
				sym = sem.Definition(path("use.c"), use, line, col)
				return sym != nil && sym.FilePath == path(c.file) && sym.Line == c.line
			}) {
				t.Errorf("%q: %+v, want %s:%d", c.needle, sym, c.file, c.line)
			}
		}
	})

	t.Run("hover", func(t *testing.T) {
		for needle, want := range map[string][2]string{
			"box_sum(&b": {"int box_sum(const struct box *b, int start)", "Adds up what is in a box."},
			"TWICE":      {"#define TWICE(x) ((x) * 2)", "Expands to: ((2) * 2)"},
			"box b = {":  {"struct box", "A box of numbers.\n\nstruct box {\n  int count; /* how many there are */"},
		} {
			line, col := at(needle, 0)
			sym := sem.Hover(path("use.c"), use, line, col)
			if sym == nil || sym.Signature != want[0] || !strings.Contains(sym.Doc, want[1]) {
				t.Errorf("%q: %+v", needle, sym)
			}
		}
	})

	t.Run("references", func(t *testing.T) {
		line, col := at("b.count", 2)
		want := []string{
			"use.c struct box b = { .count = TWICE(2) };",
			"use.c return helper(count) + box_sum(&b, b.count);",
			"box.c return helper(b->count) + start;",
			"box.h int count; /* how many there are */ decl",
		}
		var got []string
		if !eventually(func() bool {
			got = nil
			_, refs := sem.References(path("use.c"), use, line, col)
			for _, r := range refs {
				got = append(got, filepath.Base(r.FilePath)+" "+r.Preview+map[bool]string{true: " decl"}[r.Decl])
			}
			return slices.Equal(got, want)
		}) {
			t.Errorf("%q", got)
		}
	})

	t.Run("call hierarchy", func(t *testing.T) {
		line, col := at("int count =", 4) // somewhere in main
		res := sem.CallHierarchy(path("use.c"), use, line, col)
		var got []string
		for _, c := range res.Callees {
			got = append(got, c.FuncName)
		}
		slices.Sort(got)
		if res.TargetName != "main" || !slices.Equal(got, []string{"box_sum", "helper"}) {
			t.Errorf("%+v", res)
		}
		line, col = at("static int helper", 12)
		res = sem.CallHierarchy(path("use.c"), use, line, col)
		if len(res.Callers) != 1 || res.Callers[0].FuncName != "main" || res.Callers[0].FuncLine != 7 || res.Callers[0].Line != 12 {
			t.Errorf("%+v", res)
		}
	})
}

func TestClangdCompletion(t *testing.T) {
	sem, path := withClangd(t, map[string]string{"box.h": boxHeader, "use.c": ""})
	const head = "#include \"box.h\"\nstruct pair { struct box in, *to; };\nstruct pair *get(void);\n"
	for _, c := range []struct {
		body string
		want string // sorted
		text string // inserted for the first
	}{
		{"void f(struct pair *p) { p->in.| }", "count next", "count"},
		{"void f(void) { get()->to->| }", "count next", "count"},
		{"void f(struct box a[]) { a[0].next->co| }", "count", "count"},
		{"void f(struct pair *p) { (*p).to->next->| }", "count next", "count"},
		{"void f(void) { int local_one = 1; local_| }", "local_one", "local_one"},
		{"void f(struct pair *p) { p.t| }", "to", "->to"},
		{"void f(void) { box_su| }", "box_sum", "box_sum()"},
		{"void f(void) { struct box b = { .ne| }; }", "next", "next"},
	} {
		src, line, col := spot(t, head+c.body+"\n")
		items, _ := sem.Complete(path("use.c"), src, line, col)
		slices.SortFunc(items, func(a, b CompletionItem) int { return strings.Compare(a.Label, b.Label) })
		var got []string
		for _, it := range items {
			got = append(got, it.Label)
		}
		if strings.Join(got, " ") != c.want || items[0].InsertText != c.text {
			t.Errorf("%s: %+v", c.body, items)
		}
	}
	// A function of a header that is not included yet.
	src, line, col := spot(t, "void f(void) { callo| }\n")
	var items []CompletionItem
	if !eventually(func() bool {
		items, _ = sem.Complete(path("use.c"), src, line, col)
		return len(items) > 0 && len(items[0].Edits) == 1 && ApplyTextEdits(src, items[0].Edits) == "#include <stdlib.h>\n"+src
	}) {
		t.Errorf("calloc: %+v", items)
	}

	src, line, col = spot(t, "char *find(const char *where, int what, ...);\nvoid f(void) { find(\"a\", | ); }\n")
	sig := sem.SignatureHelp(path("use.c"), src, line, col)
	if sig == nil || sig.Label != "char *find(const char *where, int what, ...)" || sig.Active != 1 || len(sig.Spans) < 2 ||
		sig.Label[sig.Spans[1][0]:sig.Spans[1][1]] != "int what" {
		t.Errorf("signature: %+v", sig)
	}
}

func TestClangdChanges(t *testing.T) {
	sem, path := withClangd(t, map[string]string{"use.c": "", "own.h": "#ifndef OWN_H\n#define OWN_H\nint own(void);\n#endif\n"})
	file := path("use.c")

	// What is wrong, and how to mend it.
	unused := "<string.h>"
	if runtime.GOOS == "darwin" { // where the one of the system only includes another, and clangd says nothing
		unused = `"own.h"`
	}
	src := "#include " + unused + "\nint f(int n) {\n\tint unused = 1\n\treturn n * 2 + 1;\n}\n"
	if _, ok := sem.SemanticTokens(file, src); !ok {
		t.Fatal("no answer")
	}
	var diags []Diagnostic
	eventually(func() bool {
		d, content, ok := CDiagnostics(sem.Root, file)
		diags = d
		return ok && content == src
	})
	fixed := strings.Split(src, "\n")
	for line := len(fixed); line > 0; line-- {
		for _, d := range diags {
			if d.Fix != nil && d.Fix.Line == line {
				fixed, _ = d.Fix.Apply(fixed)
			}
		}
	}
	if got := strings.Join(fixed, "\n"); !strings.Contains(got, "int unused = 1;") || strings.Contains(got, "#include") {
		t.Errorf("after the fixes:\n%s\n%+v", got, diags)
	}

	src = strings.Replace(src, "= 1\n", "= 1;\n", 1)
	sel := Selection{Line: 3, Col: 8, EndLine: 3, EndCol: 13}
	res, err := sem.Refactor("extract-variable", file, src, 3, 8, sel, "twice")
	if want := strings.Replace(src, "\treturn n * 2 + 1", "\tint twice = n * 2;\n\treturn twice + 1", 1); err != nil ||
		strings.Join(strings.Fields(res.Files[file]), " ") != strings.Join(strings.Fields(want), " ") {
		t.Errorf("%v: %q", err, res.Files[file])
	}
	if _, err := sem.Refactor("extract-variable", file, src, 3, 8, sel, "int"); err == nil {
		t.Error("a keyword was taken for a name")
	}

	src = "enum e { A, B };\n#define TWICE(x) ((x) * 2)\nint f(enum e x) {\n\tswitch (x) {\n\t}\n\treturn TWICE(3);\n}\n"
	for title, want := range map[string]string{"Populate switch": "case B:", "Expand macro 'TWICE'": "return ((3) * 2);"} {
		sel := Selection{5, 10, 5, 10}
		if title == "Populate switch" {
			sel = Selection{3, 2, 3, 2}
		}
		acts := sem.CActions(file, src, sel)
		i := slices.IndexFunc(acts, func(a CodeAction) bool { return a.Title == title })
		if i < 0 {
			t.Errorf("%s is not offered: %+v", title, acts)
			continue
		}
		if res, err := acts[i].Do(); err != nil || !strings.Contains(res.Files[file], want) {
			t.Errorf("%s: %v %q", title, err, res.Files[file])
		}
	}

	src = "static int total;\nint f(int n) { total += n; return total; }\n#if 0\nint g;\n#endif\n"
	toks, _ := sem.SemanticTokens(file, src)
	var got []string
	for line := range 5 {
		for _, tok := range toks[line] {
			got = append(got, tok.Kind+" "+tok.Name)
		}
	}
	for _, want := range []string{"global total", "func f", "param n", "inactive int g;"} {
		if !slices.Contains(got, want) {
			t.Errorf("no token %q in %q", want, got)
		}
	}
}

func TestCDiagnosticFixRejectsOtherFileURIs(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "util.h")
	otherDirSameBase := filepath.Join(dir, "other", "util.h")
	suffixCollision := filepath.Join(dir, "my_util.h")
	spacedFile := filepath.Join(dir, "my file.h")

	uriOf := func(p string) string {
		s := filepath.ToSlash(p)
		if !strings.HasPrefix(s, "/") {
			s = "/" + s
		}
		return (&url.URL{Scheme: "file", Path: s}).String()
	}

	const content = "int x = 1\n"
	addSemicolon := []lsp.TextEdit{{
		Range:   lsp.Range{Start: lsp.Position{Line: 0, Col: 9}, End: lsp.Position{Line: 0, Col: 9}},
		NewText: ";",
	}}

	for _, badTarget := range []string{otherDirSameBase, suffixCollision} {
		d := cDiagnosticFromLSP(file, content, lsp.Diagnostic{
			Message: "expected ';'",
			Actions: []lsp.Action{{
				Title: "Add ';'",
				Edit:  &lsp.WorkspaceEdit{Changes: map[string][]lsp.TextEdit{uriOf(badTarget): addSemicolon}},
			}},
		})
		if d.Fix != nil {
			t.Fatalf("must not attach edit for %s onto %s: %+v", badTarget, file, d.Fix)
		}
	}

	// Exact target with percent-encoded spaces in filename must attach cleanly.
	good := cDiagnosticFromLSP(spacedFile, content, lsp.Diagnostic{
		Message: "expected ';'",
		Actions: []lsp.Action{{
			Title: "Add ';'",
			Edit:  &lsp.WorkspaceEdit{Changes: map[string][]lsp.TextEdit{uriOf(spacedFile): addSemicolon}},
		}},
	})
	if good.Fix == nil {
		t.Fatalf("expected quickfix for percent-encoded exact target %s", spacedFile)
	}
	fixed, ok := good.Fix.Apply(strings.Split(content, "\n"))
	if !ok || strings.Join(fixed, "\n") != "int x = 1;\n" {
		t.Fatalf("unexpected fixed text (ok=%v): %q", ok, strings.Join(fixed, "\n"))
	}
}
