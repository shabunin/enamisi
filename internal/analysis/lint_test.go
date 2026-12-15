package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

// A C file is compiled again when a header it includes has changed, and not otherwise.
func TestLintNoticesHeaders(t *testing.T) {
	if cc, _ := platform.ResolveCCompiler(); cc == "" {
		t.Skip("no C compiler")
	}
	t.Setenv("ENAMISI_INDEX_CACHE_DIR", "off")
	root := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	inner := write("inner.h", "#define WIDTH 4\n")
	write("outer.h", "#include \"inner.h\"\nint area(int w);\n")
	use := write("use.c", "#include \"outer.h\"\nint f(void) { return area(WIDTH); }\n")
	alone := write("alone.c", "int g(void) { return 1; }\n")
	files := []string{inner, filepath.Join(root, "outer.h"), use, alone}

	fsys := fs.NewOSFS()
	ws := WorkspaceFor(root)
	round := func() (stale []string, diags map[string][]Diagnostic) {
		t.Helper()
		res := ws.Scan(fsys, files, nil, true)
		for _, j := range res.Stale {
			stale = append(stale, filepath.Base(j.File))
		}
		for fp, d := range ws.Lint(fsys, res.Stale) {
			res.Lint[fp] = d
		}
		return stale, res.Lint
	}
	if stale, diags := round(); len(stale) != 4 || len(diags[use]) != 0 {
		t.Fatalf("at first: %v %v", stale, diags[use])
	}
	if stale, _ := round(); len(stale) != 0 {
		t.Fatalf("nothing has changed, but: %v", stale)
	}
	write("inner.h", "#define HEIGHT 4\n")
	if err := os.Chtimes(inner, time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	stale, diags := round()
	if got := strings.Join(stale, " "); got != "inner.h outer.h use.c" {
		t.Errorf("after a header changed: %s", got)
	}
	if len(diags[use]) == 0 || !strings.Contains(diags[use][0].Message, "WIDTH") {
		t.Errorf("the missing macro is not reported: %v", diags[use])
	}
}

// While a scan is going on, nobody waits to learn which words a file has.
func TestHasWordDoesNotWait(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "a.go")
	if err := os.WriteFile(file, []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := WorkspaceFor(root)
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if _, known := ws.HasWord(fs.NewOSFS(), file, "a"); known {
		t.Error("the answer should not be known")
	}
}
