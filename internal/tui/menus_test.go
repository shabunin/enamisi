package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/vcs"
)

// The right button of the mouse on a file of the sidebar or on a tab opens what is done with a
// file. Rename and Delete type their command, and do nothing until Enter. On a line of the
// outline it opens the actions for the name declared there.
func TestRightButtonOnAFileAndOnTheOutline(t *testing.T) {
	app, root := fileProject(t, map[string]string{
		"go.mod":    "module demo\n\ngo 1.21\n",
		"main.go":   "package main\n\nfunc helper() int { return 1 }\n\nfunc main() { println(helper()) }\n",
		"notes.txt": "one\n", "docs/guide.txt": "how\n",
	}, "main.go")
	at := func(name string) string { return filepath.Join(root, name) }
	menu := func(text string, dcol int) {
		t.Helper()
		app.Overlay = OverlayNone
		col, row := cellOf(t, app, text)
		app.HandleMouse("menu", col+dcol, row, false)
		if app.Overlay != OverlayCodeActions {
			t.Fatalf("the right button on %q opened no menu: overlay %q, %s", text, app.Overlay, app.StatusMsg)
		}
	}
	pick := func(title string) {
		t.Helper()
		for i, act := range app.CodeActionCtx.Actions {
			if strings.HasPrefix(act.Title, title) {
				app.HandleKey(string(rune('1' + i)))
				return
			}
		}
		t.Fatalf("no %q in the menu of %s", title, app.CodeActionCtx.Summary)
	}

	menu("notes.txt", 1)
	if app.CodeActionCtx.Summary != "file notes.txt" || app.ActiveFile != at("main.go") {
		t.Fatalf("the menu is of %q, the editor shows %q", app.CodeActionCtx.Summary, app.ActiveFile)
	}
	pick("Delete")
	if app.Overlay != OverlayExCmd || app.OverlayQuery != "rm notes.txt" || !app.FS.Exists(at("notes.txt")) {
		t.Fatalf("Delete: overlay %q with %q, the file is there: %v", app.Overlay, app.OverlayQuery, app.FS.Exists(at("notes.txt")))
	}
	app.HandleKey("\x1b") // left alone
	if !app.FS.Exists(at("notes.txt")) {
		t.Fatal("Esc deleted the file")
	}
	menu("notes.txt", 1)
	pick("Rename")
	if app.Overlay != OverlayExCmd || app.OverlayQuery != "mv notes.txt notes.txt" {
		t.Fatalf("Rename: overlay %q with %q", app.Overlay, app.OverlayQuery)
	}
	for range "notes.txt" {
		app.HandleKey("\x7f")
	}
	for _, r := range "todo.txt" {
		app.HandleKey(string(r))
	}
	app.HandleKey("\r")
	if app.FS.Exists(at("notes.txt")) || !app.FS.Exists(at("todo.txt")) {
		t.Fatalf("the name typed was not given: %s", app.StatusMsg)
	}
	menu("todo.txt", 1)
	pick("Open todo.txt")
	if app.ActiveFile != at("todo.txt") {
		t.Fatalf("Open opened %q", app.ActiveFile)
	}

	// A folder is a row of its own, with what is done with a folder.
	for _, act := range app.CodeActionCtx.Actions {
		if strings.Contains(act.Title, "folder") {
			t.Errorf("a file has %q in its menu", act.Title)
		}
	}
	app.HandleKey("\x1b")
	menu("docs/", 1)
	if app.CodeActionCtx.Summary != "folder docs/" {
		t.Fatalf("the menu of a folder is of %q", app.CodeActionCtx.Summary)
	}
	pick("Delete")
	if app.Overlay != OverlayExCmd || app.OverlayQuery != "rm docs" || !app.FS.Exists(at("docs/guide.txt")) {
		t.Fatalf("Delete of a folder: overlay %q with %q", app.Overlay, app.OverlayQuery)
	}
	app.HandleKey("\r") // a folder with a file in it is not deleted by Enter alone
	if !app.FS.Exists(at("docs/guide.txt")) || !strings.Contains(app.StatusMsg, "Add ! to delete docs/: 1 file") {
		t.Fatalf("Enter on :rm of a folder with files: %s", app.StatusMsg)
	}
	menu("docs/", 1)
	pick("New file in it")
	if app.Overlay != OverlayExCmd || app.OverlayQuery != "e docs/" {
		t.Fatalf("New file in it: overlay %q with %q", app.Overlay, app.OverlayQuery)
	}
	app.HandleKey("\x1b")
	menu("docs/", 1)
	pick("Rename or move")
	if app.Overlay != OverlayExCmd || app.OverlayQuery != "mv docs docs" {
		t.Fatalf("Rename or move of a folder: overlay %q with %q", app.Overlay, app.OverlayQuery)
	}
	app.HandleKey("s")
	app.HandleKey("\r")
	if app.FS.Exists(at("docs")) || !app.FS.Exists(at("docss/guide.txt")) {
		t.Fatalf("the folder was not given the name typed: %s", app.StatusMsg)
	}
	if row, ok := app.explorerRow(); !ok || row.path != at("docss") {
		t.Fatalf("the folder that was moved is not the row chosen: %+v", row)
	}

	// A tab has Close as well.
	menu("main.go", 3)
	if app.CodeActionCtx.Summary != "file main.go" {
		t.Fatalf("the menu of a tab is of %q", app.CodeActionCtx.Summary)
	}
	pick("Close")
	if !slices.Equal(app.OpenTabs, []string{at("todo.txt")}) {
		t.Fatalf("Close left the tabs %v: %s", app.OpenTabs, app.StatusMsg)
	}

	// The outline: the actions are for the name, where the cursor is put.
	app.OpenFile(at("main.go"))
	menu("f helper", 3)
	if buf := app.ActiveBuffer(); buf.Cursor != (editor.Pos{Line: 2, Col: 5}) || !strings.Contains(app.CodeActionCtx.Summary, "helper") {
		t.Fatalf("the outline: the cursor at %+v, the actions for %q", buf.Cursor, app.CodeActionCtx.Summary)
	}
	if app.panicCount != 0 {
		t.Fatalf("internal error: %s", app.StatusMsg)
	}
}

// hitboxOf finds what is clickable of a kind and a payload on the screen as it is drawn now.
func hitboxOf(t *testing.T, app *App, kind, payload string) Hitbox {
	t.Helper()
	app.RenderFrame()
	for _, hb := range app.Hitboxes {
		if hb.Kind == kind && hb.Payload == payload {
			return hb
		}
	}
	t.Fatalf("nothing of the kind %q for %q is on the screen", kind, payload)
	return Hitbox{}
}

// The right button on a row of the Git panel opens what is done with it. What throws work
// away asks first, as its button does.
func TestRightButtonInTheGitPanel(t *testing.T) {
	if !vcs.GitAvailable() {
		t.Skip("git not installed")
	}
	app, root := fileProject(t, map[string]string{"a.txt": "one\n", "b.txt": "b\n"}, "b.txt")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "t")
	git("config", "user.email", "t@example.com")
	git("add", ".")
	git("commit", "-q", "-m", "first")
	git("branch", "other")
	for name, text := range map[string]string{"a.txt": "one\ntwo\n", "new.txt": "new\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app.OpenGitPanel(gitTabChanges)
	menu := func(kind, payload string) {
		t.Helper()
		app.Overlay = OverlayNone
		hb := hitboxOf(t, app, kind, payload)
		app.HandleMouse("menu", hb.ColStart, hb.Row, false)
		if app.Overlay != OverlayCodeActions {
			t.Fatalf("the right button on %s opened no menu: %s", payload, app.StatusMsg)
		}
	}
	titles := func() string {
		var out []string
		for _, act := range app.CodeActionCtx.Actions {
			out = append(out, act.Title)
		}
		return strings.Join(out, " | ")
	}
	pick := func(title string) {
		t.Helper()
		for i, act := range app.CodeActionCtx.Actions {
			if strings.HasPrefix(act.Title, title) {
				app.HandleKey(string(rune('1' + i)))
				return
			}
		}
		t.Fatalf("no %q in the menu of %s: %s", title, app.CodeActionCtx.Summary, titles())
	}

	menu("git-select", "a.txt")
	if app.CodeActionCtx.Summary != "change a.txt" || app.Git.Status.Files[app.Git.Idx].RelPath != "a.txt" {
		t.Fatalf("the menu is of %q, the row chosen is %d", app.CodeActionCtx.Summary, app.Git.Idx)
	}
	pick("Stage")
	if got := git("diff", "--cached", "--name-only"); got != "a.txt" {
		t.Fatalf("Stage staged %q: %s", got, app.StatusMsg)
	}
	menu("git-select", "a.txt")
	if strings.Contains(titles(), "Discard") {
		t.Errorf("a file with nothing left to discard has: %s", titles())
	}
	pick("Unstage")
	if got := git("diff", "--cached", "--name-only"); got != "" {
		t.Fatalf("Unstage left %q staged", got)
	}
	menu("git-discard", "a.txt") // on the mark at the end of the row as on its name
	pick("Discard its changes")
	if raw, _ := os.ReadFile(filepath.Join(root, "a.txt")); app.Git.PromptMode != "discard" || string(raw) != "one\ntwo\n" {
		t.Fatalf("Discard: the prompt is %q, the file %q", app.Git.PromptMode, raw)
	}
	app.Git.PromptMode = ""
	menu("git-select", "new.txt")
	if got := titles(); !strings.Contains(got, "Delete it…") || strings.Contains(got, "diff") {
		t.Errorf("a file that Git does not track has: %s", got)
	}
	pick("Copy its path")
	if app.Clipboard != "new.txt" {
		t.Errorf("copied %q", app.Clipboard)
	}
	menu("git-select", "a.txt")
	pick("Show its diff")
	if out := strings.Join(app.OutputLines, "\n"); app.BottomTab != "output" || !strings.Contains(out, "+two") {
		t.Errorf("the diff is not in Output:\n%s", out)
	}

	// The row is told by its name when the menu is used, not by where it was.
	menu("git-select", "new.txt")
	if err := os.WriteFile(filepath.Join(root, "0.txt"), []byte("first now\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.refreshGitPanelData()
	pick("Stage")
	if got := git("diff", "--cached", "--name-only"); got != "new.txt" {
		t.Fatalf("Stage after the list changed staged %q", got)
	}

	app.switchGitTab(gitTabBranches)
	menu("git-select", "main")
	if got := titles(); strings.Contains(got, "Check out") || strings.Contains(got, "Delete") {
		t.Errorf("the branch that is checked out has: %s", got)
	}
	menu("git-select", "other")
	pick("Delete")
	if app.Git.PromptMode != "delete-branch" || app.Git.PromptTarget != "other" || !strings.Contains(git("branch"), "other") {
		t.Fatalf("Delete of a branch: prompt %q for %q", app.Git.PromptMode, app.Git.PromptTarget)
	}
	app.Git.PromptMode = ""
	for _, fp := range []string{"0.txt", "new.txt"} {
		os.Remove(filepath.Join(root, fp))
	}
	git("checkout", "-q", "--", "a.txt")
	git("reset", "-q")
	menu("git-select", "other")
	pick("Check out")
	if !pumpUntil(app, func() bool { return git("rev-parse", "--abbrev-ref", "HEAD") == "other" }) {
		t.Fatalf("Check out: on %s: %s %s", git("rev-parse", "--abbrev-ref", "HEAD"), app.Git.LastError, app.StatusMsg)
	}
	if app.panicCount != 0 {
		t.Fatalf("internal error: %s", app.StatusMsg)
	}
}

// The right button in the terminal opens what is done with its text, and leaves what is
// selected as it is. Paste gives the program what was copied last.
func TestRightButtonInTheTerminal(t *testing.T) {
	app, _ := terminalApp(t, map[string]string{"a.txt": "\n"})
	openTerminal(t, app)
	typeKeys(app, "clear; echo selectable")
	press(app, "\r")
	until(t, app, "output", terminalShows(app, "selectable\nready>"))
	app.Render()
	p := app.shellPane
	r := p.rect
	row := -1
	for y, ln := range p.sess.View(0, false, nil) {
		if strings.HasPrefix(ln, "selectable") {
			row = r.Y + y
		}
	}
	app.HandleTerminalMouse(0, r.X, row, true)
	app.HandleTerminalMouse(32, r.X+5, row, true)
	app.HandleTerminalMouse(0, r.X+5, row, false)
	if app.Clipboard != "select" {
		t.Fatalf("what was dragged over is not where Paste takes it from: %q", app.Clipboard)
	}
	pick := func(title string) {
		t.Helper()
		if !app.HandleTerminalMouse(2, r.X+8, row, true) || app.Overlay != OverlayCodeActions {
			t.Fatalf("the right button opened no menu: overlay %q", app.Overlay)
		}
		app.HandleTerminalMouse(2, r.X+8, row, false)
		for i, act := range app.CodeActionCtx.Actions {
			if strings.HasPrefix(act.Title, title) {
				app.HandleKey(string(rune('1' + i)))
				return
			}
		}
		t.Fatalf("no %q in the menu of %s", title, app.CodeActionCtx.Summary)
	}
	app.Clipboard = "other"
	pick("Copy what is selected")
	if app.Clipboard != "select" || p.sel == nil {
		t.Fatalf("Copy: %q, selected %v", app.Clipboard, p.sel != nil)
	}
	typeKeys(app, "echo got-")
	pick("Paste")
	press(app, "\r")
	until(t, app, "what was pasted", terminalShows(app, "\ngot-select"))
	pick("Copy all")
	if !strings.Contains(app.Clipboard, "selectable\n") || !strings.Contains(app.Clipboard, "got-select") {
		t.Errorf("all of the text is not copied: %q", app.Clipboard)
	}
	if app.Focus != "bottom" || app.panicCount != 0 {
		t.Errorf("after the menu the focus is on %q: %s", app.Focus, app.StatusMsg)
	}
}
