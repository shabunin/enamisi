package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
)

// findApp opens a project in which to search.
func findApp(t *testing.T, files map[string]string) (app *App, root string, press func(keys string)) {
	t.Helper()
	root = t.TempDir()
	ownSettings(t, filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("ENAMISI_HISTORY_DIR", t.TempDir())
	for name, content := range files {
		fp := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app = NewApp(fs.NewOSFS(), 120, 40, OutputCallbacks{Write: func(string) {}}, root)
	// press types keys, the last of which may start a search, and waits for the end of it.
	press = func(keys string) {
		t.Helper()
		for _, k := range keys {
			app.HandleKey(string(k))
		}
		if !pumpUntil(app, func() bool { return !app.Find.busy }) {
			t.Fatal("the search does not end")
		}
	}
	return app, root, press
}

// foundLines returns the list of what was found as "file:line text", with a > before the chosen one.
func foundLines(app *App) string {
	var out []string
	for i, m := range app.Find.list {
		mark := " "
		if i == app.Find.idx {
			mark = ">"
		}
		out = append(out, mark+app.relPath(m.Path)+":"+string(rune('0'+m.Line))+" "+m.Text)
	}
	return strings.Join(out, "\n")
}

func TestFindInFiles(t *testing.T) {
	app, root, press := findApp(t, map[string]string{
		"a.txt":     "one apple\ntwo\nApple pie\n",
		"sub/b.txt": "pineapple\nan apple\n",
	})
	app.OpenFile(filepath.Join(root, "a.txt"))

	press(" /apple")
	if got := foundLines(app); got != ">a.txt:1 one apple\n a.txt:3 Apple pie\n sub/b.txt:1 pineapple\n sub/b.txt:2 an apple" {
		t.Fatalf("found:\n%s", got)
	}
	frame := StripANSI(app.RenderFrame())
	for _, want := range []string{"Find in Files", "4 in 2 file(s)", "sub/b.txt:2", "apple"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the screen does not show %q", want)
		}
	}

	// The switches.
	press("\t\tw")
	if got := foundLines(app); got != ">a.txt:1 one apple\n a.txt:3 Apple pie\n sub/b.txt:2 an apple" {
		t.Errorf("whole words:\n%s", got)
	}
	press("c")
	if got := foundLines(app); got != ">a.txt:1 one apple\n sub/b.txt:2 an apple" {
		t.Errorf("case:\n%s", got)
	}

	// Going there, on to the next, and back.
	press("j\r")
	buf := app.ActiveBuffer()
	if app.Overlay != OverlayNone || app.relPath(buf.FilePath) != "sub/b.txt" || buf.Cursor != (editor.Pos{Line: 1, Col: 3}) {
		t.Fatalf("%s %s %+v", app.Overlay, buf.FilePath, buf.Cursor)
	}
	press("g[")
	if buf := app.ActiveBuffer(); app.relPath(buf.FilePath) != "a.txt" || buf.Cursor != (editor.Pos{Line: 0, Col: 4}) {
		t.Errorf("g[: %s %+v: %s", buf.FilePath, buf.Cursor, app.StatusMsg)
	}
	press("g[")
	if !strings.Contains(app.StatusMsg, "no more") {
		t.Errorf("g[ again: %s", app.StatusMsg)
	}
	press("2g]")
	if !strings.Contains(app.StatusMsg, "no more") {
		t.Errorf("2g]: %s", app.StatusMsg)
	}
	// Lines that were added meanwhile do not mislead it.
	app.OpenFile(filepath.Join(root, "sub/b.txt"))
	app.ActiveBuffer().ReplaceAll("new\nnew\npineapple\nan apple\n")
	press("g]")
	if buf := app.ActiveBuffer(); buf.Cursor != (editor.Pos{Line: 3, Col: 3}) {
		t.Errorf("g] after an edit: %+v", buf.Cursor)
	}

	// It finds what is not saved, and remembers what it looked for.
	press(" /")
	if got := foundLines(app); got != ">a.txt:1 one apple\n sub/b.txt:4 an apple" && got != " a.txt:1 one apple\n>sub/b.txt:4 an apple" {
		t.Errorf("again:\n%s", got)
	}
	press("two")
	if got := foundLines(app); got != ">a.txt:2 two" {
		t.Errorf("another:\n%s", got)
	}
	app.HandleKey("\t")
	app.HandlePaste("sub\n")
	press("")
	if got := foundLines(app); got != "" || !strings.Contains(app.Find.summary(), "nothing") {
		t.Errorf("in a directory:\n%s", got)
	}
	press("\x7f\x7f\x7f")

	// A regular expression that is none.
	press("\tx/(")
	if app.Find.err == "" || !strings.Contains(StripANSI(app.RenderFrame()), "missing closing )") {
		t.Errorf("error %q", app.Find.err)
	}
	app.HandleKey("\x1b")

	// The word under the cursor, the selection.
	app.OpenFile(filepath.Join(root, "a.txt"))
	app.ActiveBuffer().Cursor = editor.Pos{Line: 2, Col: 7}
	press(" *")
	if got := foundLines(app); got != ">a.txt:3 Apple pie" {
		t.Errorf("the word:\n%s", got)
	}
	press("/APP")
	if got := foundLines(app); got != "" {
		t.Errorf("capital letters are found only as such:\n%s", got)
	}
	press("\x7f\x7f\x7fpi")
	if got := foundLines(app); got != ">a.txt:3 Apple pie\n sub/b.txt:3 pineapple" || app.Find.query.Word {
		t.Errorf("something else than the word:\n%s", got)
	}
	app.HandleKey("\x1b")
	app.ActiveBuffer().Cursor = editor.Pos{}
	press("vll /")
	if app.Find.fields[findText] != "one" || app.Vim.Mode != editor.VimNormal {
		t.Errorf("the selection: %q, mode %s", app.Find.fields[findText], app.Vim.Mode)
	}
	app.HandleKey("\x1b")
}

func TestReplaceInFiles(t *testing.T) {
	app, root, press := findApp(t, map[string]string{
		"a.txt":    "old one\nkeep old\nold old\n",
		"crlf.txt": "an old\r\nline\r\n",
		"open.txt": "old\n",
	})
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(root, name))
		return string(b)
	}
	app.OpenFile(filepath.Join(root, "open.txt"))
	open := app.ActiveBuffer()
	press(" Rold\r")
	if app.Find.field != findWith {
		t.Fatalf("field %d", app.Find.field)
	}
	press("new$1\r")
	if got := foundLines(app); got != ">a.txt:1 old one\n a.txt:2 keep old\n a.txt:3 old old\n crlf.txt:1 an old\n open.txt:1 old" {
		t.Fatalf("found:\n%s", got)
	}
	if frame := StripANSI(app.RenderFrame()); !strings.Contains(frame, "new$1 new$1") || !strings.Contains(frame, "keep old") {
		t.Errorf("it is not shown what will be:\n%s", frame)
	}

	// One line is left out, and nothing happens before it is confirmed.
	press("j ")
	if frame := StripANSI(app.RenderFrame()); !strings.Contains(frame, "✓ new$1 one") || !strings.Contains(frame, "   keep old") {
		t.Errorf("it is not shown what is left out")
	}
	press("a")
	if frame := StripANSI(app.RenderFrame()); !strings.Contains(frame, "Replace in 4 line(s)?") {
		t.Error("it does not ask")
	}
	press("n")
	if read("a.txt") != "old one\nkeep old\nold old\n" {
		t.Error("it did not wait for a yes")
	}
	press("ay")
	if got := read("a.txt"); got != "new$1 one\nkeep old\nnew$1 new$1\n" {
		t.Errorf("a.txt: %q", got)
	}
	if got := read("crlf.txt"); got != "an new$1\r\nline\r\n" {
		t.Errorf("crlf.txt: %q", got)
	}
	if got := open.Content(); got != "new$1\n" || read("open.txt") != got || open.Dirty {
		t.Errorf("open.txt: %q, on disk %q", got, read("open.txt"))
	}
	if got := foundLines(app); got != ">a.txt:2 keep old" {
		t.Errorf("left:\n%s", got)
	}

	// One at a time.
	press("r")
	if got := read("a.txt"); got != "new$1 one\nkeep new$1\nnew$1 new$1\n" || app.Find.list != nil {
		t.Errorf("a.txt: %q, left %s", got, foundLines(app))
	}
	app.HandleKey("\x1b")
	press("u")
	if got := open.Content(); got != "old\n" {
		t.Errorf("after undo: %q", got)
	}

	// A file that has changed since is not touched; groups stand for what they matched.
	press(" R(li)(ne)\r${2}_$1\rx")
	if err := os.WriteFile(filepath.Join(root, "crlf.txt"), []byte("more\r\nmore\r\nline\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	press("ay")
	if got := read("crlf.txt"); got != "more\r\nmore\r\nline\r\n" || !strings.HasPrefix(app.StatusMsg, "Refused") {
		t.Errorf("crlf.txt: %q %s", got, app.StatusMsg)
	}
	press("ay")
	if got := read("crlf.txt"); got != "more\r\nmore\r\nne_li\r\n" {
		t.Errorf("crlf.txt: %q %s", got, app.StatusMsg)
	}
}

func TestFoundText(t *testing.T) {
	long := strings.Repeat("ї", 50)
	for _, c := range []struct {
		text  string
		spans [][2]int
		want  string
	}{
		{"\t\tab\tcd", [][2]int{{5, 7}}, "ab [cd]"},
		{"  ab", [][2]int{{1, 3}}, "[ a]b"},
		{"aXbXc", [][2]int{{1, 2}, {3, 4}}, "a[X]b[X]c"},
		{long + "foo", [][2]int{{100, 103}}, "…" + strings.Repeat("ї", 10) + "[foo]"},
		{long[:74] + "foo", [][2]int{{74, 77}}, long[:74] + "[foo]"},
		{long, [][2]int{{0, 100}}, "[" + long + "]"},
		{"", [][2]int{{0, 0}}, "[]"},
		{"abc", nil, "abc"},
		{"abc", [][2]int{{2, 9}, {8, 9}}, "abc"},
	} {
		got := strings.NewReplacer("\x1b[7m", "[", "\x1b[0m", "]").Replace(foundText(c.text, c.spans, 40, "\x1b[7m"))
		got = strings.NewReplacer("\x1b[38;5;252m", "", "\x1b[38;5;244m", "").Replace(got)
		got = strings.TrimSuffix(strings.Replace(got, "…]", "…", 1), "]")
		if got != c.want {
			t.Errorf("%.40q: %q", c.text, got)
		}
	}
}

// A :s that finds nothing changes nothing, and what could be redone still can be.
func TestSubstituteThatFindsNothingKeepsRedo(t *testing.T) {
	app, root := terminalApp(t, map[string]string{"a.txt": "one\n"})
	app.OpenFile(filepath.Join(root, "a.txt"))
	buf := app.ActiveBuffer()
	app.executeExCommand("s/one/two/")
	buf.Undo()
	app.executeExCommand("s/nothing/x/")
	if !strings.Contains(app.StatusMsg, "Pattern not found") {
		t.Errorf("status %q", app.StatusMsg)
	}
	if !buf.Redo() || buf.Lines[0] != "two" {
		t.Errorf("redo after a :s that found nothing: %q", buf.Lines[0])
	}
}
