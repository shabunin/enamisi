package tui_test

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/config"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/tui"
	"github.com/shabunin/enamisi/internal/vcs"
)

// project creates a throwaway project and opens it.
func project(t *testing.T, files map[string]string) (*tui.App, string) {
	t.Helper()
	root := t.TempDir()
	for name, src := range files {
		fp := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := tui.NewApp(fs.NewOSFS(), 120, 36, tui.OutputCallbacks{Write: func(string) {}}, root)
	return app, root
}

func keys(app *tui.App, ks ...string) {
	for _, k := range ks {
		app.HandleKey(k)
	}
}

func typeText(app *tui.App, s string) {
	for _, r := range s {
		app.HandleKey(string(r))
	}
}

func ex(app *tui.App, cmd string) {
	keys(app, ":")
	typeText(app, cmd)
	keys(app, "\r")
}

func disk(t *testing.T, fp string) string {
	t.Helper()
	b, err := os.ReadFile(fp)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFailedSaveIsReported(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	app, root := project(t, map[string]string{"a.txt": "old\n"})
	fp := filepath.Join(root, "a.txt")
	app.OpenFile(fp)
	if err := os.Chmod(fp, 0o444); err != nil {
		t.Fatal(err)
	}
	keys(app, "x")
	ex(app, "w")
	if !strings.Contains(app.StatusMsg, "NOT SAVED") || !app.ActiveBuffer().Dirty {
		t.Fatalf("status %q, dirty %v", app.StatusMsg, app.ActiveBuffer().Dirty)
	}
	ex(app, "wq")
	if !app.InIDE {
		t.Fatal(":wq must not quit when saving failed")
	}
}

func TestQuitKeepsUnsavedEdits(t *testing.T) {
	for _, cmd := range []string{"q", "qa"} {
		app, root := project(t, map[string]string{"a.txt": "old\n"})
		app.OpenFile(filepath.Join(root, "a.txt"))
		keys(app, "x")
		ex(app, cmd)
		if !app.InIDE || !strings.Contains(app.StatusMsg, "a.txt") {
			t.Fatalf(":%s left the IDE or did not say why (%q)", cmd, app.StatusMsg)
		}
		ex(app, cmd+"!")
		if app.InIDE {
			t.Fatalf(":%s! must quit", cmd)
		}
		if got := disk(t, filepath.Join(root, "a.txt")); got != "old\n" {
			t.Fatalf("disk = %q", got)
		}
	}
}

func TestExternalChangeIsNotOverwritten(t *testing.T) {
	app, root := project(t, map[string]string{"a.txt": "old\n"})
	fp := filepath.Join(root, "a.txt")
	app.OpenFile(fp)
	keys(app, "x")
	if err := os.WriteFile(fp, []byte("theirs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex(app, "w")
	if got := disk(t, fp); got != "theirs\n" {
		t.Fatalf(":w overwrote an external change: %q", got)
	}
	ex(app, "w!")
	if got := disk(t, fp); got != "ld\n" {
		t.Fatalf(":w! wrote %q", got)
	}
}

func TestDiscardedTabIsNotSavedLater(t *testing.T) {
	app, root := project(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	app.OpenFile(filepath.Join(root, "b.txt"))
	app.OpenFile(filepath.Join(root, "a.txt"))
	keys(app, "x")
	ex(app, "bd")
	if app.ActiveFile != filepath.Join(root, "a.txt") {
		t.Fatal(":bd closed a tab with unsaved changes")
	}
	ex(app, "bd!")
	ex(app, "wqa")
	if got := disk(t, filepath.Join(root, "a.txt")); got != "a\n" || app.InIDE {
		t.Fatalf("a.txt = %q, inIDE %v", got, app.InIDE)
	}
}

func TestWriteToAnotherName(t *testing.T) {
	app, root := project(t, map[string]string{"a.txt": "text\n", "taken.txt": "keep\n"})
	app.OpenFile(filepath.Join(root, "a.txt"))
	ex(app, "w copy.txt")
	ex(app, "w taken.txt")
	if got := disk(t, filepath.Join(root, "copy.txt")); got != "text\n" {
		t.Fatalf("copy = %q", got)
	}
	if got := disk(t, filepath.Join(root, "taken.txt")); got != "keep\n" {
		t.Fatalf(":w overwrote an existing file: %q", got)
	}
	if app.ActiveFile != filepath.Join(root, "a.txt") {
		t.Fatalf(":w <name> must keep editing the original, got %s", app.ActiveFile)
	}
}

func TestBinaryFileIsNotEditable(t *testing.T) {
	bin := "\x7fELF\x00\x01\xff\n"
	app, root := project(t, map[string]string{"a.bin": bin})
	fp := filepath.Join(root, "a.bin")
	app.OpenFile(fp)
	keys(app, "x")
	ex(app, "w")
	ex(app, "w!")
	if disk(t, fp) != bin {
		t.Fatal("a binary file was modified")
	}
}

func TestCRLFSurvivesSave(t *testing.T) {
	app, root := project(t, map[string]string{"a.txt": "one\r\ntwo\r\n"})
	fp := filepath.Join(root, "a.txt")
	app.OpenFile(fp)
	keys(app, "A", "!", "\x1b")
	ex(app, "w")
	if got := disk(t, fp); got != "one!\r\ntwo\r\n" {
		t.Fatalf("got %q", got)
	}
}

func TestSaveTrimsOnlyChangedLines(t *testing.T) {
	app, root := project(t, map[string]string{
		"a.txt": "as it was  \nedited\n",
		"b.md":  "break here  \nnext\n",
	})
	fp := filepath.Join(root, "a.txt")
	app.OpenFile(fp)
	keys(app, "j", "A", " ", "!", " ", " ", "\x1b")
	ex(app, "w")
	if got := disk(t, fp); got != "as it was  \nedited !\n" {
		t.Errorf("a line nobody touched must keep its spaces, a typed one must lose them: %q", got)
	}
	md := filepath.Join(root, "b.md")
	app.OpenFile(md)
	keys(app, "j", "A", " ", " ", "\x1b")
	ex(app, "w")
	if got := disk(t, md); got != "break here  \nnext  \n" {
		t.Errorf("two spaces break a line in Markdown: %q", got)
	}
}

func TestBuildSavesEveryChangedFile(t *testing.T) {
	app, root := project(t, map[string]string{"a.txt": "one\n", "b.txt": "two\n"})
	a, b := filepath.Join(root, "a.txt"), filepath.Join(root, "b.txt")
	app.OpenFile(a)
	keys(app, "A", "!", "\x1b")
	app.OpenFile(b)
	ex(app, "make") // there is nothing to build, but what a build would read is stored first
	if got := disk(t, a); got != "one!\n" {
		t.Errorf("the file that is not in front was not saved before the build: %q", got)
	}
	// A file that another program changed meanwhile is not overwritten for a build.
	keys(app, "A", "!", "\x1b")
	app.OpenFile(a)
	if err := os.WriteFile(b, []byte("theirs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex(app, "make")
	if got := disk(t, b); got != "theirs\n" {
		t.Errorf("a build overwrote an external change: %q", got)
	}
	if !strings.Contains(app.StatusMsg, "NOT SAVED") {
		t.Errorf("the build went on without saying that b.txt is not saved: %q", app.StatusMsg)
	}
}

func TestRecoveryAfterCrash(t *testing.T) {
	app, root := project(t, map[string]string{"a.txt": "old\n"})
	fp := filepath.Join(root, "a.txt")
	app.OpenFile(fp)
	keys(app, "i")
	typeText(app, "unsaved ")
	app.WriteRecovery()
	// The session is now abandoned, as after a crash; a new one finds its work.
	again := tui.NewApp(fs.NewOSFS(), 120, 36, tui.OutputCallbacks{Write: func(string) {}}, root)
	again.OpenFile(fp)
	ex(again, "recover")
	if got := again.ActiveBuffer().Content(); got != "unsaved old\n" {
		t.Fatalf("recovered %q (%s)", got, again.StatusMsg)
	}
	if disk(t, fp) != "old\n" {
		t.Fatal("recovery must not touch the file")
	}
}

func TestPanicIsContained(t *testing.T) {
	app, root := project(t, map[string]string{"a.txt": "old\n"})
	app.OpenFile(filepath.Join(root, "a.txt"))
	app.Guard("test", func() { panic("boom") })
	if app.PanicCount() != 1 || !app.InIDE || !strings.Contains(app.StatusMsg, "Internal error") {
		t.Fatalf("count %d, inIDE %v, %q", app.PanicCount(), app.InIDE, app.StatusMsg)
	}
}

func TestPostAsyncKeepsEverythingInOrder(t *testing.T) {
	app, _ := project(t, map[string]string{"a.txt": "\n"})
	for len(app.Events) > 0 {
		<-app.Events
	}
	const n = 5000
	var got []int
	for i := range n {
		app.PostAsync(func() { got = append(got, i) })
	}
	for len(got) < n {
		select {
		case fn := <-app.Events:
			fn()
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d events arrived", len(got), n)
		}
	}
	for i, v := range got {
		if i != v {
			t.Fatalf("event %d ran at position %d", v, i)
		}
	}
}

func TestPasteGoesWhereTypingGoes(t *testing.T) {
	app, root := project(t, map[string]string{"a.go": "package main\n\nvar abc = 1\n"})
	app.OpenFile(filepath.Join(root, "a.go"))
	before := app.ActiveBuffer().Content()
	paste := func(s string) { app.HandleKey("\x1b[200~" + s + "\x1b[201~") }

	app.Focus = "git"
	app.Git.PromptMode = "commit"
	paste("повідомлення\nдруге")
	if app.Git.PromptInput != "повідомлення друге" {
		t.Fatalf("commit prompt = %q", app.Git.PromptInput)
	}
	app.Git.PromptMode = ""
	paste("zzz")
	app.Focus = "explorer"
	paste("zzz")
	app.Focus = "editor"
	app.Overlay = tui.OverlayRename
	app.RenameQuery = ""
	paste("name")
	if app.RenameQuery != "name" {
		t.Fatalf("rename = %q", app.RenameQuery)
	}
	app.Overlay = tui.OverlayNone
	if app.ActiveBuffer().Content() != before {
		t.Fatal("paste leaked into the code")
	}
	keys(app, "i")
	paste("привіт\n")
	if got := app.ActiveBuffer().Content(); got != "привіт\n"+before {
		t.Fatalf("editor = %q", got)
	}
}

func TestAsyncBigRecoveryDoesNotMaskDroppedFile(t *testing.T) {
	big := strings.Repeat("abcdefghij\n", 110_000) // > 1 MiB (bigRecovery)
	app, root := project(t, map[string]string{"big.txt": "initial\n"})
	fp := filepath.Join(root, "big.txt")
	app.OpenFile(fp)
	buf := app.ActiveBuffer()
	buf.ReplaceAll(big)

	// Start async background recovery write (V1 = big).
	app.WriteRecoverySoon()
	var postFn func()
	select {
	case postFn = <-app.Events:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for background recovery write")
	}

	// Before PostAsync runs on the UI loop: user saves (:w drops disk recovery file),
	// then makes V1 dirty again (e.g. reverts disk or edits back to V1).
	ex(app, "w")
	if err := os.WriteFile(fp, []byte("older\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex(app, "e!")
	buf.ReplaceAll(big) // dirty again with exact V1 content!

	// Now the stale PostAsync from before :w runs. It must NOT claim V1 is still on disk.
	postFn()

	// Next recovery pass must re-store V1 on disk so a crash can recover it.
	app.WriteRecovery()
	again := tui.NewApp(fs.NewOSFS(), 120, 36, tui.OutputCallbacks{Write: func(string) {}}, root)
	again.OpenFile(fp)
	ex(again, "recover")
	if got := again.ActiveBuffer().Content(); got != big {
		t.Fatalf("recovered len=%d (%s), want len=%d", len(got), again.StatusMsg, len(big))
	}
}

func TestUnicodeInDialogs(t *testing.T) {
	app, root := project(t, map[string]string{"a.txt": "one\nпривіт світ\n"})
	app.OpenFile(filepath.Join(root, "a.txt"))
	keys(app, "/")
	typeText(app, "світч")
	keys(app, "\x7f", "\r")
	if app.FindQuery != "світ" || app.ActiveBuffer().Cursor.Line != 1 {
		t.Fatalf("query %q, cursor %+v", app.FindQuery, app.ActiveBuffer().Cursor)
	}
}

func TestCompletionKeys(t *testing.T) {
	src := "package main\n\nfunc calculateTotal() int { return 1 }\n\nfunc main() {\n\t_ = calculateTo\n}\n"
	for _, key := range []string{"\x00", "\x0e", "\t"} {
		app, root := project(t, map[string]string{"main.go": src})
		app.OpenFile(filepath.Join(root, "main.go"))
		app.ActiveBuffer().Cursor.Line = 5
		keys(app, "A", key)
		if app.Overlay != tui.OverlayComplete {
			t.Fatalf("%q did not open completions (%s)", key, app.StatusMsg)
		}
		typeText(app, "t")
		if app.Overlay != tui.OverlayComplete {
			t.Fatalf("typing closed the popup after %q", key)
		}
		keys(app, "\r")
		if got := app.ActiveBuffer().Lines[5]; got != "\t_ = calculateTotal()" {
			t.Fatalf("%q completed to %q", key, got)
		}
	}
	app, root := project(t, map[string]string{"a.txt": "x\n"})
	app.OpenFile(filepath.Join(root, "a.txt"))
	keys(app, "i", "\t")
	if got := app.ActiveBuffer().Lines[0]; got != "\tx" {
		t.Fatalf("Tab at the start of a line must indent, got %q", got)
	}
}

func TestRenameFromUI(t *testing.T) {
	app, root := project(t, map[string]string{
		"go.mod": "module m\n\ngo 1.22\n",
		"a.go":   "package m\n\nfunc f() int {\n\tn := 1\n\treturn n\n}\n\nfunc g() int {\n\tn := 2\n\treturn n\n}\n",
	})
	fp := filepath.Join(root, "a.go")
	app.OpenFile(fp)
	buf := app.ActiveBuffer()
	buf.Cursor.Line, buf.Cursor.Col = 3, 1
	app.RenameOld, app.RenameQuery, app.Overlay = "n", "count", tui.OverlayRename
	keys(app, "\r")
	want := "package m\n\nfunc f() int {\n\tcount := 1\n\treturn count\n}\n\nfunc g() int {\n\tn := 2\n\treturn n\n}\n"
	if got := disk(t, fp); got != want {
		t.Fatalf("%s\n%s", app.StatusMsg, got)
	}
	keys(app, "u")
	if strings.Contains(app.ActiveBuffer().Content(), "count") {
		t.Fatal("one undo must revert the rename")
	}
}

func gitRepo(t *testing.T, files map[string]string) (*tui.App, string) {
	t.Helper()
	if !vcs.GitAvailable() {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	app, root := project(t, files)
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"}, {"config", "user.name", "T"}, {"config", "user.email", "t@example.com"},
		{"add", "-A"}, {"commit", "-qm", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return app, root
}

func TestGitCyrillicFileNames(t *testing.T) {
	app, root := gitRepo(t, map[string]string{"a.txt": "a\n"})
	name := "новий файл.txt"
	if err := os.WriteFile(filepath.Join(root, name), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.HandleGitExCommand("")
	if len(app.Git.Status.Files) != 1 || app.Git.Status.Files[0].RelPath != name {
		t.Fatalf("files = %+v", app.Git.Status.Files)
	}
	keys(app, "s")
	if app.Git.Status.StagedCount() != 1 {
		t.Fatalf("not staged: %s", app.Git.LastError)
	}
}

func TestStashDropAsksFirst(t *testing.T) {
	app, root := gitRepo(t, map[string]string{"a.txt": "a\n"})
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.HandleGitExCommand("stash work")
	app.HandleGitExCommand("stash")
	if len(app.Git.Stashes) != 1 {
		t.Fatalf("stashes = %+v (%s)", app.Git.Stashes, app.Git.LastError)
	}
	keys(app, "D", "n")
	if len(app.Git.Stashes) != 1 {
		t.Fatal("the stash was dropped without confirmation")
	}
	keys(app, "D", "y")
	if len(app.Git.Stashes) != 0 {
		t.Fatalf("not dropped: %s", app.Git.LastError)
	}
}

func TestGitWillNotRewriteUnsavedFiles(t *testing.T) {
	app, root := gitRepo(t, map[string]string{"a.txt": "a\n"})
	app.OpenFile(filepath.Join(root, "a.txt"))
	keys(app, "x")
	app.HandleGitExCommand("stash work")
	if !strings.Contains(app.StatusMsg, "unsaved") {
		t.Fatalf("status = %q", app.StatusMsg)
	}
}

// TestSlowGitDoesNotBlock checks that a commit with a slow hook leaves the UI responsive and completes.
func TestSlowGitDoesNotBlock(t *testing.T) {
	app, root := gitRepo(t, map[string]string{"a.txt": "a\n"})
	hook := filepath.Join(root, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nsleep 1.5\n"), 0o755); err != nil {
		t.Skip(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.HandleGitExCommand("add .")
	start := time.Now()
	app.HandleGitExCommand("commit slow")
	if d := time.Since(start); d > time.Second {
		t.Fatalf("commit blocked the UI for %v", d)
	}
	deadline := time.After(20 * time.Second)
	for !strings.Contains(app.Git.LastNotice, "Committed") {
		select {
		case fn := <-app.Events:
			fn()
		case <-deadline:
			t.Fatalf("commit never finished: %q", app.Git.LastError)
		}
	}
}

// TestRandomKeysNeverPanic drives the whole UI with random input.
func TestRandomKeysNeverPanic(t *testing.T) {
	pool := []string{
		"\x1b", "\x1b", "\r", "\t", "\x7f", " ", ":", "/", "?", "\x00", "\x0e", "\x10", "\x1b[A", "\x1b[B", "\x1b[C", "\x1b[D",
		"\x1b[5~", "\x1b[6~", "\x1b[3~", "\x1b[H", "\x1b[F", "h", "j", "k", "l", "w", "b", "e", "i", "a", "o", "O", "A", "I",
		"d", "c", "y", "p", "P", "x", "X", "s", "S", "u", "U", "v", "V", "J", "D", "C", "Y", "g", "G", "f", "F", "t", "T",
		"n", "N", "m", "M", "r", "R", "~", ".", ";", ",", "0", "1", "3", "9", "$", "^", "%", "\"", "'", "`", "(", "{", "[", "]",
		"<", ">", "=", "+", "-", "z", "Z", "E", "H", "L", "K", "ї", "日", "é", "😀", "\x1b[200~вставка\nx\x1b[201~",
	}
	iterations := 120
	if testing.Short() {
		iterations = 30
	}
	files := map[string]string{
		"go.mod":  "module m\n\ngo 1.22\n",
		"main.go": "package main\n\nimport \"fmt\"\n\n// привіт\nfunc main() {\n\tfmt.Println(\"світ\", []int{1, 2})\n}\n",
		"a.py":    "def f(x):\n    return x\n",
		"e.txt":   "",
	}
	app, root := project(t, files)
	for i := range iterations {
		rng := rand.New(rand.NewSource(int64(i)))
		app.InIDE = true
		app.OpenFile(filepath.Join(root, []string{"main.go", "a.py", "e.txt"}[i%3]))
		var seq []string
		for range 60 {
			k := pool[rng.Intn(len(pool))]
			// Never run anything: Enter is only pressed where it cannot start a program.
			if k == "\r" && (app.Overlay != tui.OverlayNone && app.Overlay != tui.OverlayFind && app.Overlay != tui.OverlayComplete || app.Focus != "editor") {
				k = "\x1b"
			}
			if k == " " && app.Vim.Mode != editor.VimInsert && app.Overlay == tui.OverlayNone {
				k = "l"
			}
			seq = append(seq, k)
			if rng.Intn(12) == 0 {
				app.Guard("mouse", func() {
					app.HandleMouse([]string{"wheelup", "wheeldown", "drag", "release"}[rng.Intn(4)], rng.Intn(130), rng.Intn(40), rng.Intn(2) == 0)
				})
			}
			if rng.Intn(40) == 0 {
				app.Resize(40+rng.Intn(150), 16+rng.Intn(40))
			}
			app.HandleKey(k)
			if n := app.PanicCount(); n > 0 {
				t.Fatalf("seed %d panicked after %q: %s", i, seq, app.StatusMsg)
			}
		}
		for len(app.Events) > 0 {
			fn := <-app.Events
			app.Guard("event", fn)
		}
		keys(app, "\x1b", "\x1b")
		app.CancelBgJobs()
		if n := app.PanicCount(); n > 0 {
			t.Fatalf("seed %d panicked in an event: %s", i, app.StatusMsg)
		}
	}
	for name := range files {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Error(fmt.Errorf("the test project was damaged: %w", err))
		}
	}
}

// The tests keep their settings, their history and their index in a folder of their own, also
// when the environment they are run in names the user's: from the editor, with ENAMISI_CONFIG
// set, they read the user's settings and wrote a theme, a history and a scratch file over them.
func TestTheTestsKeepToTheirOwnSettings(t *testing.T) {
	for _, k := range []string{"ENAMISI_CONFIG", "ENAMISI_HISTORY_DIR", "ENAMISI_INDEX_CACHE_DIR"} {
		if v := os.Getenv(k); v != "" {
			t.Errorf("%s is %q in the tests", k, v)
		}
	}
	// The settings are found through XDG_CONFIG_HOME then, and the history and the index
	// through XDG_CACHE_HOME: both are folders made for this run of the tests.
	for what, dir := range map[string]string{"settings": config.GlobalPath(), "history and index": os.Getenv("XDG_CACHE_HOME")} {
		if !strings.Contains(dir, "enamisi-test-") {
			t.Errorf("the %s of the tests are in %q, not in a folder of their own", what, dir)
		}
	}
}

func TestPrintWithoutDebuggerDoesNotPanic(t *testing.T) {
	app, root := project(t, map[string]string{"a.go": "package main\nfunc main() { x := 1; _ = x }\n"})
	app.OpenFile(filepath.Join(root, "a.go"))
	ex(app, "print x")
	if app.PanicCount() != 0 {
		t.Fatalf(":print without debugger panicked: %s", app.StatusMsg)
	}
	ex(app, "p main")
	if app.PanicCount() != 0 {
		t.Fatalf(":p on indexed symbol without debugger panicked: %s", app.StatusMsg)
	}
}

func TestReopeningUnsavedNewBufferPreservesEdits(t *testing.T) {
	app, root := project(t, map[string]string{"a.go": "package main\n"})
	a := filepath.Join(root, "a.go")
	app.OpenFile(a)

	// Create an unsaved new file and edit it.
	ex(app, "e fresh.go")
	keys(app, "G", "o")
	typeText(app, "var keepMe = 42")
	keys(app, "\x1b")
	fresh := filepath.Join(root, "fresh.go")
	want := app.Buffers[fresh].Content()
	if !strings.Contains(want, "keepMe") {
		t.Fatalf("unexpected fresh.go content: %q", want)
	}

	// Switch away, then reopen with :e, :tabe, and :vs — edits must stay intact and tabs not duplicated.
	app.OpenFile(a)
	for _, cmd := range []string{"e fresh.go", "tabe fresh.go", "vs fresh.go"} {
		ex(app, cmd)
		if got := app.Buffers[fresh].Content(); got != want {
			t.Fatalf(":%s wiped unsaved new buffer: got %q, want %q", cmd, got, want)
		}
		count := 0
		for _, tab := range app.OpenTabs {
			if tab == fresh {
				count++
			}
		}
		if count != 1 {
			t.Fatalf(":%s duplicated fresh.go in OpenTabs (%d times): %v", cmd, count, app.OpenTabs)
		}
		app.OpenFile(a)
	}
}

func TestSaveAsKeepsOriginalBufferDirty(t *testing.T) {
	app, root := project(t, map[string]string{"a.txt": "original\n"})
	a := filepath.Join(root, "a.txt")
	b := filepath.Join(root, "b.txt")
	app.OpenFile(a)
	keys(app, "A", " edited", "\x1b")
	if !app.Buffers[a].Dirty {
		t.Fatal("expected a.txt to be dirty before :saveas")
	}
	ex(app, "saveas b.txt")
	if disk(t, b) != "original edited\n" {
		t.Fatalf("b.txt was not written: %q", disk(t, b))
	}
	if disk(t, a) != "original\n" {
		t.Fatalf("a.txt on disk changed unexpectedly: %q", disk(t, a))
	}
	if !app.Buffers[a].Dirty {
		t.Fatal(":saveas cleared Dirty on the original modified buffer a.txt")
	}
}
