package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withKeys gives the editor the user's shortcuts, as keys.json would have them.
func withKeys(t *testing.T, app *App, keys string) {
	t.Helper()
	p := app.keysPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(keys), 0o644); err != nil {
		t.Fatal(err)
	}
	app.loadKeys(false)
}

func pressKeys(app *App, keys ...string) {
	for _, k := range keys {
		app.HandleKey(k)
	}
}

func TestShortcutsAreTheUsersOwn(t *testing.T) {
	app, at := threeFiles(t)
	withKeys(t, app, `{
		"normal": {"H": "gT", "L": "gt", "x": "<Nop>", "<F5>": ":wm minimize"},
		"window": {"<C-h>": "h"}
	}`)
	if app.StatusMsg != "" && strings.Contains(app.StatusMsg, "keys.json") {
		t.Fatalf("the shortcuts are not read: %s", app.StatusMsg)
	}
	app.OpenFile(at("b.txt"))
	pressKeys(app, "H")
	if filepath.Base(app.ActiveFile) != "a.txt" {
		t.Fatalf("H went to %s", app.ActiveFile)
	}
	pressKeys(app, "L", "L")
	if filepath.Base(app.ActiveFile) != "c.txt" {
		t.Fatalf("L L went to %s", app.ActiveFile)
	}
	// Taken away: x deletes nothing.
	before := strings.Join(app.ActiveBuffer().Lines, "\n")
	pressKeys(app, "x")
	if got := strings.Join(app.ActiveBuffer().Lines, "\n"); got != before {
		t.Fatalf("x still deletes: %q", got)
	}
	// The argument of a key is not a shortcut: rH puts an H.
	app.ActiveBuffer().ReplaceAll("abc\n")
	app.ActiveBuffer().Cursor.Col = 0
	pressKeys(app, "r", "H")
	if got := app.ActiveBuffer().Lines[0]; got != "Hbc" || filepath.Base(app.ActiveFile) != "c.txt" {
		t.Fatalf("rH: %q, in %s", got, app.ActiveFile)
	}
	// A command.
	pressKeys(app, "\x1b[15~")
	if len(app.WM.Minimized) != 1 {
		t.Fatalf("F5 did not run :wm minimize: %s", app.StatusMsg)
	}
	app.WMRestore(0)
	// Window mode has its own: Ctrl+h is h there, the tab at the left in a group of tabs.
	app.OpenFile(at("c.txt"))
	pressKeys(app, " ", "w", "\x08", "\x1b")
	if filepath.Base(app.ActiveFile) != "b.txt" || app.isWindowMode() {
		t.Fatalf("Ctrl+h in window mode went to %s", app.ActiveFile)
	}
}

func TestShortcutsOfSeveralKeysWait(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "\n"}, "a.txt")
	withKeys(t, app, `{"insert": {"jk": "<Esc>"}, "global": {"<Space>z": ":wm minimize"}}`)
	buf := app.ActiveBuffer()
	pressKeys(app, "i", "a", "j", "k")
	if app.Vim.Mode != "NORMAL" || buf.Lines[0] != "a" {
		t.Fatalf("jk: mode %s, text %q", app.Vim.Mode, buf.Lines[0])
	}
	// j and then a key that makes no shortcut: both are typed.
	pressKeys(app, "A", "j", "x")
	if buf.Lines[0] != "ajx" {
		t.Fatalf("j then x: %q", buf.Lines[0])
	}
	// j alone, and the wait over: it is typed.
	pressKeys(app, "j")
	if buf.Lines[0] != "ajx" {
		t.Fatalf("j did not wait: %q", buf.Lines[0])
	}
	app.flushKeys()
	if buf.Lines[0] != "ajxj" {
		t.Fatalf("j after the wait: %q", buf.Lines[0])
	}
	pressKeys(app, "\x1b")
	// The keys of the leader can be a shortcut too, which comes before its menu.
	pressKeys(app, " ", "z")
	if len(app.WM.Minimized) != 1 || app.HelixLeader != "" {
		t.Fatalf("Space z: %d minimized, leader %q", len(app.WM.Minimized), app.HelixLeader)
	}
	// Space and another key are the leader's as before.
	app.WMRestore(0)
	pressKeys(app, " ", "l", "p")
	if app.BottomTab != "problems" || app.Focus != "bottom" {
		t.Fatalf("Space l p: %q, %q", app.BottomTab, app.Focus)
	}
}

func TestAMacroKeepsTheKeysPressed(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "one\ntwo\nthree\n"}, "a.txt")
	withKeys(t, app, `{"normal": {"D": "dd"}}`)
	pressKeys(app, "q", "a", "D", "q")
	if got := app.ActiveBuffer().Lines[0]; got != "two" {
		t.Fatalf("D: %q", got)
	}
	pressKeys(app, "@", "a")
	if got := app.ActiveBuffer().Lines[0]; got != "three" {
		t.Fatalf("@a: %q", got)
	}
}

func TestKeysCommandMakesTheFileAndReadsItWhenSaved(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "a\n"}, "a.txt")
	app.executeExCommand("keys")
	p := app.keysPath()
	if app.ActiveFile != p {
		t.Fatalf(":keys opened %s", app.ActiveFile)
	}
	if raw, err := os.ReadFile(p); err != nil || !strings.Contains(string(raw), `"normal": {}`) {
		t.Fatalf("the file made: %q %v", raw, err)
	}
	buf := app.ActiveBuffer()
	buf.ReplaceAll(`{"normal": {"Q": ":wm minimize"}, "nowhere": {}}` + "\n")
	app.executeExCommand("w")
	if len(app.Keys["normal"]) != 1 || !strings.Contains(app.StatusMsg, "nowhere") {
		t.Fatalf("not read again when saved: %v, %s", app.Keys, app.StatusMsg)
	}
}
