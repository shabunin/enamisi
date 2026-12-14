package tui

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"charm-ide/internal/editor"
)

// The right button of the mouse on a file of the sidebar or on a tab opens what is done with a
// file. Rename and Delete type their command, and do nothing until Enter. On a line of the
// outline it opens the actions for the name declared there.
func TestRightButtonOnAFileAndOnTheOutline(t *testing.T) {
	app, root := fileProject(t, map[string]string{
		"go.mod":    "module demo\n\ngo 1.21\n",
		"main.go":   "package main\n\nfunc helper() int { return 1 }\n\nfunc main() { println(helper()) }\n",
		"notes.txt": "one\n",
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

	// A tab has Close as well.
	menu("1:main.go", 3)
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
