package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"charm-ide/internal/fs"
)

func TestSplitArgs(t *testing.T) {
	for in, want := range map[string][]string{
		"":                       nil,
		"a.go":                   {"a.go"},
		"  a.go   b/c.go ":       {"a.go", "b/c.go"},
		`"my notes.txt" b.txt`:   {"my notes.txt", "b.txt"},
		`a.txt "dir with/x y.c"`: {"a.txt", "dir with/x y.c"},
		`""`:                     {""},
	} {
		if got := splitArgs(in); !slices.Equal(got, want) {
			t.Errorf("splitArgs(%q) = %q, want %q", in, got, want)
		}
	}
	if got := quoteArg("my notes.txt") + " " + quoteArg("a.go"); got != `"my notes.txt" a.go` {
		t.Errorf("quoted: %s", got)
	}
}

// fileProject makes a project of a few files and opens the first of them.
func fileProject(t *testing.T, files map[string]string, open string) (*App, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("CHARM_IDE_HISTORY_DIR", filepath.Join(t.TempDir(), "hist"))
	t.Setenv("CHARM_IDE_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	for name, text := range files {
		fp := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := NewApp(fs.NewOSFS(), 110, 34, OutputCallbacks{Write: func(string) {}}, root)
	t.Cleanup(app.CloseTerminals)
	app.OpenFile(filepath.Join(root, open))
	return app, root
}

// :mv gives a file another name. Its buffer goes with it as it is, with what is not saved, and
// so do its tab and its breakpoints. A file that is there is not written over unasked.
func TestMoveFile(t *testing.T) {
	app, root := fileProject(t, map[string]string{"notes.txt": "one\ntwo\n", "other.txt": "other\n", "my file.txt": "spaced\n"}, "notes.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	buf := app.ActiveBuffer()
	app.HandleKey("o")
	app.HandleKey("x")
	app.HandleKey("\x1b")
	app.Breakpoints[at("notes.txt")] = map[int]bool{1: true}

	app.executeExCommand("mv other.txt")
	if !app.FS.Exists(at("notes.txt")) || !strings.Contains(app.StatusMsg, "already exists") {
		t.Fatalf("a file was written over unasked: %s", app.StatusMsg)
	}
	app.executeExCommand("mv sub/renamed.txt")
	if app.FS.Exists(at("notes.txt")) || !app.FS.Exists(at("sub/renamed.txt")) {
		t.Fatalf("the file is not where it was moved to: %s", app.StatusMsg)
	}
	if app.ActiveFile != at("sub/renamed.txt") || app.ActiveBuffer() != buf || buf.FilePath != at("sub/renamed.txt") ||
		!buf.Dirty || buf.Content() != "one\nx\ntwo\n" {
		t.Fatalf("the buffer did not go with its file: active %q, the same buffer %v, at %q, dirty %v, %q",
			app.ActiveFile, app.ActiveBuffer() == buf, buf.FilePath, buf.Dirty, buf.Content())
	}
	if !slices.Contains(app.OpenTabs, at("sub/renamed.txt")) || slices.Contains(app.OpenTabs, at("notes.txt")) || app.Buffers[at("notes.txt")] != nil {
		t.Errorf("tabs %v", app.OpenTabs)
	}
	if !slices.Contains(app.Files, at("sub/renamed.txt")) || slices.Contains(app.Files, at("notes.txt")) {
		t.Errorf("the list of files was not brought up to date")
	}
	if !app.Breakpoints[at("sub/renamed.txt")][1] || app.Breakpoints[at("notes.txt")] != nil {
		t.Errorf("the breakpoints stayed behind: %v", app.Breakpoints)
	}
	if raw, _ := os.ReadFile(at("sub/renamed.txt")); string(raw) != "one\ntwo\n" {
		t.Errorf("moving saved or lost something: %q on disk", raw)
	}
	app.HandleKey("u")
	if buf.Content() != "one\ntwo\n" {
		t.Errorf("what was done before the move cannot be undone: %q", buf.Content())
	}

	// A file that is not open, named with a space, over one that is there.
	app.executeExCommand(`mv! "my file.txt" other.txt`)
	if raw, _ := os.ReadFile(at("other.txt")); string(raw) != "spaced\n" || app.FS.Exists(at("my file.txt")) {
		t.Errorf("mv! of two files: other.txt has %q: %s", raw, app.StatusMsg)
	}
	for _, refused := range []string{"mv", "mv a b c", "mv sub elsewhere", "mv nosuch.txt x.txt", "mv sub/renamed.txt sub"} {
		before := slices.Clone(app.Files)
		app.executeExCommand(refused)
		if app.RefreshWorkspace(); !slices.Equal(app.Files, before) {
			t.Errorf(":%s changed the files: %s", refused, app.StatusMsg)
		}
	}
}

// :rm deletes a file of the project, and nothing else: no directory, nothing outside, no file
// with unsaved text unasked. The text goes into the local history first. With the last file
// gone the keyboard still opens another.
func TestRemoveFile(t *testing.T) {
	app, root := fileProject(t, map[string]string{"a.txt": "alpha\n", "b.txt": "beta\n", "dir/c.txt": "gamma\n"}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.OpenFile(at("b.txt"))
	app.HandleKey("o")
	app.HandleKey("x")
	app.HandleKey("\x1b")
	for _, refused := range []string{"rm", "rm dir", "rm " + outside, "rm ../" + filepath.Base(filepath.Dir(outside)) + "/outside.txt", "rm nosuch.txt", "rm b.txt", "rm a.txt b.txt"} {
		app.executeExCommand(refused)
		for _, fp := range []string{at("a.txt"), at("b.txt"), at("dir/c.txt"), outside} {
			if !app.FS.Exists(fp) {
				t.Fatalf(":%s deleted %s: %s", refused, fp, app.StatusMsg)
			}
		}
	}

	app.executeExCommand("rm! b.txt")
	if app.FS.Exists(at("b.txt")) || app.ActiveFile != at("a.txt") || !slices.Equal(app.OpenTabs, []string{at("a.txt")}) {
		t.Fatalf("rm! of the file in the editor: active %q, tabs %v: %s", app.ActiveFile, app.OpenTabs, app.StatusMsg)
	}
	if slices.Contains(app.Files, at("b.txt")) || app.Buffers[at("b.txt")] != nil {
		t.Error("the file that was deleted is still known")
	}
	app.executeExCommand("rm a.txt")
	if app.FS.Exists(at("a.txt")) || app.ActiveFile != "" || len(app.OpenTabs) != 0 || app.ActiveBuffer() != nil {
		t.Fatalf("rm of the last file open: active %q, tabs %v: %s", app.ActiveFile, app.OpenTabs, app.StatusMsg)
	}
	if !strings.Contains(app.StatusMsg, ":history") {
		t.Errorf("the text of a deleted file was not kept: %s", app.StatusMsg)
	}
	app.RenderFrame() // with no file open
	if app.Focus != "explorer" {
		t.Errorf("with no file open the focus is on %q", app.Focus)
	}
	app.Focus = "editor"
	app.HandleKey("x")
	app.HandleKey(":")
	if app.Overlay != OverlayExCmd {
		t.Fatal("with no file open the command line does not open")
	}
	app.Overlay = OverlayNone
	app.executeExCommand("e dir/c.txt")
	if buf := app.ActiveBuffer(); buf == nil || buf.Content() != "gamma\n" {
		t.Fatal("no file can be opened after the last was deleted")
	}
	if app.panicCount != 0 {
		t.Fatalf("internal error: %s", app.StatusMsg)
	}
}
