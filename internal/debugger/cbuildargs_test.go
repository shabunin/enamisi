package debugger

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/shabunin/enamisi/internal/cbuild"
)

// CC of more than one word and flags in quotes are split as make's shell would split them.
func TestCBuildArgsSplitsAsTheShell(t *testing.T) {
	src := filepath.Join(t.TempDir(), "a.c")
	if err := os.WriteFile(src, []byte("int main(void) { return 0; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CC", "ccache gcc")
	t.Setenv("CPPFLAGS", `-DNAME="two words"`)
	t.Setenv("CFLAGS", "-O1")
	t.Setenv("LDFLAGS", "")
	t.Setenv("LDLIBS", "")
	args, err := CBuildArgs(src, "out")
	want := []string{"ccache", "gcc", "-g", `-DNAME=two words`, "-O1", src, "-o", "out"}
	if err != nil || !slices.Equal(args, want) {
		t.Errorf("CBuildArgs = %q, %v; wanted %q", args, err, want)
	}
	// A compiler given takes the place of all of CC, not of its first word.
	args = CBuildArgsWith([]string{"clang"}, src, "out", "-fsanitize=thread")
	want = []string{"clang", "-g", `-DNAME=two words`, "-O1", "-fsanitize=thread", src, "-o", "out"}
	if !slices.Equal(args, want) {
		t.Errorf("CBuildArgsWith = %q; wanted %q", args, want)
	}
}

// A word that is quoted for the shell is read as it was.
func TestShellQuote(t *testing.T) {
	for _, w := range []string{"", "plain", "-I/usr/include", "two words", `C:\Program Files\a b\`, `C:\dir`, `say "hi"`, "it's", `a\\"b`, `\`, `\"`, "$HOME", "a&b|c", "%PATH%", "й 日"} {
		if got := cbuild.SplitWords(ShellQuote(w)); !slices.Equal(got, []string{w}) {
			t.Errorf("%q is quoted %s, and read as %q", w, ShellQuote(w), got)
		}
	}
}
