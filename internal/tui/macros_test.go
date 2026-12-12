package tui

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestMacros(t *testing.T) {
	app, root := newProject(t, map[string]string{"a.txt": "one\ntwo\nthree\nfour\nfive\nsix\n"})
	app.OpenFile(filepath.Join(root, "a.txt"))
	text := func() string { return strings.Join(app.ActiveBuffer().Lines, " ") }

	// Recorded: an exclamation mark at the end of the line, and a line down.
	press(app, "q", "a")
	if frame := app.RenderFrame(); !strings.Contains(frame, "rec @a") {
		t.Error("the status bar does not say that a macro is recorded")
	}
	press(app, "A")
	typeKeys(app, "!")
	press(app, "\x1b", "j", "q")
	if got := text(); !strings.HasPrefix(got, "one! two ") || !strings.Contains(app.StatusMsg, "Recorded @a: 4 keys") {
		t.Fatalf("after the recording: %q, %q", got, app.StatusMsg)
	}
	if frame := app.RenderFrame(); strings.Contains(frame, "rec @a") {
		t.Error("the status bar still says that a macro is recorded")
	}

	press(app, "@", "a")
	press(app, "2", "@", "@")
	if got := text(); !strings.HasPrefix(got, "one! two! three! four! five ") {
		t.Fatalf("after it was played three times: %q", got)
	}

	// A capital letter adds to the macro: now it also goes to the start of the line.
	press(app, "q", "A", "0", "q")
	press(app, "@", "a")
	if got, at := text(), app.ActiveBuffer().Cursor; !strings.HasPrefix(got, "one! two! three! four! five! six ") || at.Line != 5 || at.Col != 0 {
		t.Fatalf("after more was added to it: %q, at %+v", got, at)
	}

	// One macro plays another; an undo takes back what a macro did key by key.
	press(app, "q", "b", "@", "a", "q")
	press(app, "g", "g")
	press(app, "@", "b")
	if got := text(); !strings.HasPrefix(got, "one!! two! ") {
		t.Fatalf("a macro that plays another: %q", got)
	}

	press(app, "@", "z")
	if app.StatusMsg != "Nothing is recorded in @z" {
		t.Error(app.StatusMsg)
	}
	// One that plays itself ends.
	press(app, "q", "c", "x", "@", "c", "q")
	before := len(text())
	press(app, "@", "c")
	if !strings.Contains(app.StatusMsg, "plays itself without end") || len(text()) >= before {
		t.Errorf("a macro that plays itself: %q, %d characters of %d", app.StatusMsg, len(text()), before)
	}
	// An operator that waits for more keeps q and @ for itself.
	press(app, "g", "g", "f", "@")
	if app.macroPending != 0 {
		t.Error("f@ began a macro")
	}
}
