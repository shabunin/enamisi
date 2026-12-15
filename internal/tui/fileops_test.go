package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/vcs"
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
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(t.TempDir(), "hist"))
	t.Setenv("ENAMISI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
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
	for _, refused := range []string{"mv", "mv a b c", "mv nosuch.txt x.txt", "mv sub/renamed.txt sub"} {
		before := slices.Clone(app.Files)
		app.executeExCommand(refused)
		if app.RefreshWorkspace(); !slices.Equal(app.Files, before) {
			t.Errorf(":%s changed the files: %s", refused, app.StatusMsg)
		}
	}
}

// On a disk that does not tell small letters from capital ones, :mv gives a file or a folder the other
// spelling of its name, and does not take it for another file that is in the way.
func TestNamesAreRespelled(t *testing.T) {
	app, root := fileProject(t, map[string]string{"Notes.txt": "one\n", "Src/A.txt": "a\n"}, "Notes.txt")
	if _, err := os.Stat(filepath.Join(root, "notes.txt")); err != nil {
		t.Skip("this disk tells small letters from capital ones")
	}
	on := func(dir string) string {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return strings.Join(names, " ")
	}
	buf := app.ActiveBuffer()
	app.executeExCommand("mv notes.txt")
	if got := on("."); got != "Src notes.txt" && got != "notes.txt Src" {
		t.Errorf("on disk: %s: %s", got, app.StatusMsg)
	}
	if want := filepath.Join(root, "notes.txt"); app.ActiveBuffer() != buf || app.ActiveFile != want || buf.FilePath != want {
		t.Errorf("open: %s, %s", app.ActiveFile, buf.FilePath)
	}
	app.OpenFile(filepath.Join(root, "Src", "A.txt"))
	app.executeExCommand("mv Src src")
	if got := on("."); got != "notes.txt src" {
		t.Errorf("on disk: %s: %s", got, app.StatusMsg)
	}
	if want := filepath.Join(root, "src", "A.txt"); app.ActiveFile != want || !slices.Contains(app.Files, want) {
		t.Errorf("open: %s, files %v: %s", app.ActiveFile, app.Files, app.StatusMsg)
	}
	app.executeExCommand("mv src/a.txt")
	if want := filepath.Join(root, "src", "a.txt"); on("src") != "a.txt" || app.ActiveFile != want || app.ActiveBuffer().Content() != "a\n" {
		t.Errorf("on disk: %s, open: %s: %s", on("src"), app.ActiveFile, app.StatusMsg)
	}
}

// :rm deletes a file of the project, and nothing else: no folder that has files, nothing
// outside, no file with unsaved text unasked. The text goes into the local history first. With the last file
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

// A folder is moved with what is open of it, and deleted only when asked for with `!` if it
// has files. A folder that a move or a delete leaves empty goes with it.
func TestFoldersAreMovedAndDeleted(t *testing.T) {
	app, root := fileProject(t, map[string]string{
		"a.txt": "alpha\n", "src/one.txt": "one\n", "src/sub/two.txt": "two\n", "src/sub/three.txt": "three\n",
		"lone/only.txt": "only\n", "deep/er/x.txt": "x\n", "repo/.git/HEAD": "ref\n", "repo/f.txt": "f\n",
	}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	exists := func(name string) bool { _, err := os.Stat(at(name)); return err == nil }

	app.executeExCommand("mv lone/only.txt a2.txt")
	if !exists("a2.txt") || exists("lone") || !strings.Contains(app.StatusMsg, "empty lone/ removed") {
		t.Fatalf("the folder that a move left empty: there %v: %s", exists("lone"), app.StatusMsg)
	}
	app.executeExCommand("rm deep/er/x.txt")
	if exists("deep") || !strings.Contains(app.StatusMsg, "empty deep/ removed") {
		t.Fatalf("the folders that a delete left empty: there %v: %s", exists("deep"), app.StatusMsg)
	}

	app.OpenFile(at("src/one.txt"))
	app.OpenFile(at("src/sub/two.txt"))
	app.HandleKey("o")
	app.HandleKey("x")
	app.HandleKey("\x1b")
	buf := app.ActiveBuffer()
	app.executeExCommand("mv src lib")
	if exists("src") || !exists("lib/one.txt") || !exists("lib/sub/three.txt") {
		t.Fatalf("the folder was not moved: %s", app.StatusMsg)
	}
	if app.ActiveFile != at("lib/sub/two.txt") || app.ActiveBuffer() != buf || !buf.Dirty || buf.Content() != "two\nx\n" {
		t.Fatalf("the buffer of a file of the folder: active %q, dirty %v, %q", app.ActiveFile, buf.Dirty, buf.Content())
	}
	if !slices.Contains(app.OpenTabs, at("lib/one.txt")) || slices.Contains(app.OpenTabs, at("src/one.txt")) ||
		app.Buffers[at("src/sub/two.txt")] != nil {
		t.Errorf("the tabs after the move: %v", app.OpenTabs)
	}
	if !slices.Contains(app.Files, at("lib/sub/three.txt")) || slices.Contains(app.Files, at("src/sub/three.txt")) {
		t.Error("the list of files does not have the folder under its new name")
	}
	app.HandleKey("u")
	if buf.Content() != "two\n" {
		t.Errorf("what was typed before the move is not undone: %q", buf.Content())
	}
	app.HandleKey("o")
	app.HandleKey("y")
	app.HandleKey("\x1b")

	if err := os.MkdirAll(at("big"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= maxFolderFiles; i++ {
		if err := os.WriteFile(filepath.Join(at("big"), fmt.Sprintf("f%d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, refused := range []string{
		"mv lib lib/inner", "mv lib a.txt", "mv lib lib", "mv . elsewhere", "mv! lib repo/f.txt",
		"rm lib", "rm repo", "rm! repo", "rm! .", "rm! ..", "rm! big", "rm! " + root,
	} {
		app.executeExCommand(refused)
		for _, name := range []string{"a.txt", "lib/one.txt", "lib/sub/two.txt", "repo/.git/HEAD", "repo/f.txt", "big/f0"} {
			if !exists(name) {
				t.Fatalf(":%s took %s away: %s", refused, name, app.StatusMsg)
			}
		}
		if exists("elsewhere") || exists("lib/inner") {
			t.Fatalf(":%s moved a folder: %s", refused, app.StatusMsg)
		}
	}
	app.executeExCommand("rm lib")
	if !strings.Contains(app.StatusMsg, "Add ! to delete lib/: 3 files, 1 unsaved") {
		t.Errorf("what a folder holds is not told before it is deleted: %s", app.StatusMsg)
	}

	app.executeExCommand("rm! lib")
	if exists("lib") || !strings.Contains(app.StatusMsg, "3 files, 3 kept in :history") {
		t.Fatalf("the folder was not deleted: %s", app.StatusMsg)
	}
	if len(vcs.ListSnapshots(at("lib/sub/three.txt"))) == 0 {
		t.Error("the text of a file of a deleted folder is not in the local history")
	}
	for fp := range app.Buffers {
		if strings.HasPrefix(fp, at("lib")+"/") {
			t.Errorf("%s is still open", fp)
		}
	}
	if app.ActiveFile != at("a.txt") || slices.Contains(app.Files, at("lib/one.txt")) {
		t.Errorf("after the folder is gone: active %q", app.ActiveFile)
	}
	if err := os.MkdirAll(at("hollow/in"), 0o755); err != nil {
		t.Fatal(err)
	}
	app.executeExCommand("rm hollow")
	if exists("hollow") {
		t.Errorf("a folder with no files in it takes no !: %s", app.StatusMsg)
	}
	if app.panicCount != 0 {
		t.Fatalf("internal error: %s", app.StatusMsg)
	}
}

func TestMoveAndDeletePreserveAndCleanBreakpointConds(t *testing.T) {
	app, root := fileProject(t, map[string]string{"a.go": "package main\nfunc main() {}\n"}, "a.go")
	src := filepath.Join(root, "a.go")
	dst := filepath.Join(root, "b.go")
	app.setMark(src, 2, true, "i == 5", "hit {i}")

	app.executeExCommand("mv a.go b.go")
	if got := app.BreakpointConds[dst][2]; got != "i == 5" {
		t.Fatalf("cond after :mv = %q, want %q", got, "i == 5")
	}
	if got := app.BreakpointLogs[dst][2]; got != "hit {i}" {
		t.Fatalf("log after :mv = %q, want %q", got, "hit {i}")
	}
	if len(app.BreakpointConds[src]) != 0 || len(app.BreakpointLogs[src]) != 0 {
		t.Fatalf("stale cond/log left under old path: %v %v", app.BreakpointConds[src], app.BreakpointLogs[src])
	}

	app.executeExCommand("rm b.go")
	if len(app.BreakpointConds[dst]) != 0 || len(app.BreakpointLogs[dst]) != 0 {
		t.Fatalf("cond/log leaked after :rm: %v %v", app.BreakpointConds[dst], app.BreakpointLogs[dst])
	}
}
