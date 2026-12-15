package tui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"charm-ide/internal/editor"
	"charm-ide/internal/ui"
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

func TestHintsShowTheUsersShortcuts(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "a\n"}, "a.txt")
	withKeys(t, app, `{
		"normal": {"<C-p>": "<Space>f", "<Space>z": ":wm minimize", "<Space>b": ":ls", "<Space>lz": "<Nop>"},
		"window": {"<C-h>": "h"}
	}`)
	screen := func() string { return wholeScreen(app) }
	// Space waits for the rest of <Space>z, and its menu is shown meanwhile, with the user's in it.
	pressKeys(app, " ")
	s := screen()
	for _, want := range []string{"SPACE LEADER", "Find File  <C-p>", "z   :wm minimize", "b   :ls"} {
		if !strings.Contains(s, want) {
			t.Errorf("Space: no %q in\n%s", want, s)
		}
	}
	// The wait over, the editor's own menu is open, and the user's keys are still taken in it.
	app.flushKeys()
	if app.HelixLeader != "space" || !strings.Contains(screen(), "z   :wm minimize") {
		t.Fatalf("after the wait: leader %q", app.HelixLeader)
	}
	pressKeys(app, "z")
	if len(app.WM.Minimized) != 1 {
		t.Fatalf("Space (wait) z did nothing: %s", app.StatusMsg)
	}
	app.WMRestore(0)
	// Space l waits for the rest of <Space>lz, and shows the menu of the panels with it.
	pressKeys(app, " ", "l")
	if s := screen(); !strings.Contains(s, "PANELS") || !strings.Contains(s, "z   Nothing (<Nop>)") {
		t.Fatalf("Space l:\n%s", s)
	}
	pressKeys(app, "p")
	if app.BottomTab != "problems" {
		t.Fatalf("Space l p: %q", app.BottomTab)
	}
	// The popup of window mode has the user's keys of it.
	app.FocusPanel("editor")
	pressKeys(app, " ", "w")
	if s := screen(); !regexp.MustCompile(`<C-h> +h`).MatchString(s) {
		t.Errorf("window mode does not tell <C-h>:\n%s", s)
	}
	pressKeys(app, "\x1b")
}

func TestAboutTellsTheBuild(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "a\n"}, "a.txt")
	var copied string
	app.CB.CopyClip = func(s string) { copied = s }
	app.executeExCommand("about")
	s := wholeScreen(app)
	for _, want := range []string{"About", "CharmIDE", "Version", "Commit", "keys.json"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	pressKeys(app, "c")
	if !strings.HasPrefix(copied, "charm-ide ") || app.Overlay != OverlayAbout {
		t.Errorf("c copied %q", copied)
	}
	pressKeys(app, "\x1b")
	if app.Overlay != OverlayNone {
		t.Fatal("Esc does not close it")
	}
	// The ◆ at the left of the header opens it too.
	hb := hitboxOf(t, app, "btn-about", "")
	app.HandleMouse("click", hb.ColStart, hb.Row, false)
	if app.Overlay != OverlayAbout {
		t.Fatal("a click on ◆ does not open About")
	}
}

// wholeScreen is what is on the screen, the windows over the panes too, without colors.
func wholeScreen(app *App) string {
	var out strings.Builder
	write := app.CB.Write
	app.CB.Write = func(s string) { out.WriteString(s) }
	app.prevCanvasValid = false // all of it, not what changed
	app.Render()
	app.CB.Write = write
	return ui.StripANSI(out.String())
}

// The keys of where the user is are in a popup, not in the status bar.
func TestKeysOfWhereYouAreAreInAPopup(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "a\n"}, "a.txt")
	statusBar := func() string {
		lines := strings.Split(strings.TrimRight(frame(app), "\n"), "\n")
		return lines[len(lines)-1]
	}
	// Window mode: its keys while it lasts, F1 hides them and shows them again.
	pressKeys(app, " ", "w")
	if s := wholeScreen(app); !strings.Contains(s, "WINDOW · F1 hides") || !strings.Contains(s, "Unite the Marked") {
		t.Fatalf("no popup in window mode:\n%s", s)
	}
	if sb := statusBar(); strings.Contains(sb, "h/j/k/l") || strings.Contains(sb, "Focus") {
		t.Errorf("the status bar still tells keys: %q", sb)
	}
	pressKeys(app, "l", "h") // keys of the mode keep it shown
	if !strings.Contains(wholeScreen(app), "WINDOW · F1 hides") {
		t.Fatal("the popup went away after a key of the mode")
	}
	pressKeys(app, "\x1bOP")
	if strings.Contains(wholeScreen(app), "WINDOW · F1 hides") {
		t.Fatal("F1 does not hide it")
	}
	pressKeys(app, "\x1bOP")
	if !strings.Contains(wholeScreen(app), "WINDOW · F1 hides") {
		t.Fatal("F1 does not show it again")
	}
	pressKeys(app, "\x1b")
	if strings.Contains(wholeScreen(app), "WINDOW · F1 hides") {
		t.Fatal("the popup stays after window mode")
	}
	// A panel tells its keys when it is given the focus, till the next key; F1 tells them again.
	app.FocusPanel("editor")
	pressKeys(app, " ", "l", "p")
	if s := wholeScreen(app); !strings.Contains(s, "F1 hides") || !strings.Contains(s, "Go There") {
		t.Fatalf("no popup when Problems is given the focus:\n%s", s)
	}
	if strings.Contains(app.StatusMsg, "Enter jump") {
		t.Errorf("the status still tells keys: %q", app.StatusMsg)
	}
	pressKeys(app, "j")
	if strings.Contains(wholeScreen(app), "F1 hides") {
		t.Fatal("the popup of the panel stays after a key")
	}
	pressKeys(app, "\x1b[11~")
	if !strings.Contains(wholeScreen(app), "F1 hides") {
		t.Fatal("F1 does not tell the keys of the panel")
	}
	// The editor has none of its own: the leader tells them.
	pressKeys(app, "\x1b")
	if app.Focus != "editor" || strings.Contains(wholeScreen(app), "F1 hides") {
		t.Fatalf("a popup in the editor: focus %q", app.Focus)
	}
	// DEBUG mode tells its keys too, and not in the status bar.
	app.VimMode = editor.VimDebug
	app.Vim.Mode = editor.VimDebug
	if s := wholeScreen(app); !strings.Contains(s, "DEBUG · F1 hides") || !strings.Contains(s, "Step Over") {
		t.Fatalf("no popup in DEBUG mode:\n%s", s)
	}
	if sb := statusBar(); strings.Contains(sb, "n:Next") {
		t.Errorf("the status bar still tells keys: %q", sb)
	}
}

// tipKey is the first key the tip shown tells, "" if none is shown.
func tipKey(app *App) string {
	if _, hints := app.tipShown(); len(hints) > 0 {
		return hints[0].Key
	}
	return ""
}

// A message that told a key to press next tells it in a popup, till the next key.
func TestMessagesTellTheirKeysInAPopup(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "abc\n"}, "a.txt")
	pressKeys(app, "q", "a")
	if app.StatusMsg != "Recording @a" || tipKey(app) != "q" {
		t.Fatalf("recording: %q, tip %q", app.StatusMsg, tipKey(app))
	}
	if s := wholeScreen(app); !strings.Contains(s, "MACRO") || !strings.Contains(s, "Stop Recording") {
		t.Fatalf("the tip is not drawn:\n%s", s)
	}
	if s := wholeScreen(app); !regexp.MustCompile(`Stop Recording *│╰`).MatchString(s) {
		t.Fatalf("a popup of one key has an empty row:\n%s", s)
	}
	pressKeys(app, "l") // the next key: it is not told any more
	if tipKey(app) != "" || strings.Contains(wholeScreen(app), "Stop Recording") {
		t.Fatal("the tip stays after the next key")
	}
	pressKeys(app, "q")
	if app.StatusMsg != "Recorded @a: 1 keys" || tipKey(app) != "@a" {
		t.Fatalf("recorded: %q, tip %q", app.StatusMsg, tipKey(app))
	}
	pressKeys(app, "\x1bOP") // F1 hides it
	if tipKey(app) != "" {
		t.Fatal("F1 does not hide the tip")
	}

	// In window mode, the tip is shown instead of the keys of the mode, which come back after it.
	pressKeys(app, " ", "w", "M")
	if s := wholeScreen(app); app.StatusMsg != "Move the window to a workspace" || !strings.Contains(s, "That Workspace") || strings.Contains(s, "WINDOW · F1 hides") {
		t.Fatalf("M in window mode: %q\n%s", app.StatusMsg, s)
	}
	pressKeys(app, "\x1b")
	if s := wholeScreen(app); strings.Contains(s, "That Workspace") || !strings.Contains(s, "WINDOW · F1 hides") {
		t.Fatalf("after the digit was not given:\n%s", s)
	}
	pressKeys(app, "\x1b")

	// A tip given by a click lasts till the next key, and over a dialog too.
	app.executeExCommand("nosuchcommand")
	if app.StatusMsg != "Unknown command :nosuchcommand" || tipKey(app) != ":" {
		t.Fatalf("unknown command: %q, tip %q", app.StatusMsg, tipKey(app))
	}
	app.Overlay = OverlayBuffers
	if !strings.Contains(wholeScreen(app), "The Menu of Commands") {
		t.Fatal("the tip is not drawn over a dialog")
	}
	app.Overlay = OverlayNone
	if app.tipSeq == 0 {
		t.Fatal("no tip was counted")
	}
}

// The borders of the panes name no keys: the popups tell them, and the editor's on F1 only.
func TestBordersNameNoKeys(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "abc\n"}, "a.txt")
	for _, focus := range []string{"explorer", "problems", "output", "git", "editor"} {
		app.FocusPanel(focus)
		s := wholeScreen(app)
		for _, keys := range []string{"Enter Actions", "f Jump", "j/k scroll", "Esc editor", "h/l fold", "Click · Wheel", "Enter jump"} {
			if strings.Contains(s, keys) {
				t.Fatalf("with %s focused, a border tells %q:\n%s", focus, keys, s)
			}
		}
	}
	if strings.Contains(wholeScreen(app), "EDITOR · F1 hides") {
		t.Fatal("the keys of the editor are told when it is given the focus")
	}
	pressKeys(app, "\x1bOP")
	if s := wholeScreen(app); !strings.Contains(s, "EDITOR · F1 hides") || !strings.Contains(s, "Quick Actions") {
		t.Fatalf("F1 does not tell the keys of the editor:\n%s", s)
	}
	pressKeys(app, "l")
	if strings.Contains(wholeScreen(app), "EDITOR · F1 hides") {
		t.Fatal("the keys of the editor stay after a key")
	}
}

// A dialog tells its keys in a popup when it opens, not on its bottom line; F1 tells them again.
func TestDialogsTellTheirKeysInAPopup(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "abc\n"}, "a.txt")
	pressKeys(app, ":", "a", "b", "o", "u", "t", "\r")
	if app.Overlay != OverlayAbout {
		t.Fatalf("no About: overlay %q", app.Overlay)
	}
	s := wholeScreen(app)
	if !strings.Contains(s, "ABOUT · F1 hides") || !strings.Contains(s, "Copy the Version") {
		t.Fatalf("no keys of About:\n%s", s)
	}
	if strings.Contains(s, "c copy the version") {
		t.Fatalf("About still tells its keys on its bottom line:\n%s", s)
	}
	pressKeys(app, "j") // a key About has not: the popup goes, About stays
	if s := wholeScreen(app); app.Overlay != OverlayAbout || strings.Contains(s, "ABOUT · F1 hides") {
		t.Fatalf("after a key: overlay %q\n%s", app.Overlay, s)
	}
	pressKeys(app, "\x1bOP")
	if !strings.Contains(wholeScreen(app), "ABOUT · F1 hides") {
		t.Fatal("F1 does not tell the keys of About")
	}
	pressKeys(app, "\x1b")

	// Find in files tells the keys of where it is: they change in the list.
	pressKeys(app, " ", "/")
	if app.Overlay != OverlayFindInFiles || !strings.Contains(wholeScreen(app), "FIND · F1 hides") {
		t.Fatalf("no keys of Find: overlay %q", app.Overlay)
	}
	if place := app.keysPlace(); place != "dialog:find:fields" {
		t.Fatalf("Find is at %q", place)
	}
	app.Find.field = findList
	if place := app.keysPlace(); place != "dialog:find:list" {
		t.Fatalf("the list of Find is at %q", place)
	}
}

// A dialog that opens by itself, after a search that took a while, tells its keys too.
func TestADialogThatOpensLateTellsItsKeys(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "abc\n"}, "a.txt")
	wholeScreen(app)
	app.Overlay = OverlayCallHierarchy // as the answer of the search opens it
	if s := wholeScreen(app); !strings.Contains(s, "CALL HIERARCHY · F1 hides") {
		t.Fatalf("no keys of a dialog that opened late:\n%s", s)
	}
	pressKeys(app, "j")
	if strings.Contains(wholeScreen(app), "CALL HIERARCHY · F1 hides") {
		t.Fatal("the keys stay after a key")
	}
	if strings.Contains(wholeScreen(app), "CALL HIERARCHY · F1 hides") {
		t.Fatal("drawn again, the keys come back")
	}
	app.Overlay = OverlayNone
	wholeScreen(app)
	app.Overlay = OverlayImplementations
	if !strings.Contains(wholeScreen(app), "IMPLEMENTATIONS · F1 hides") {
		t.Fatal("no keys of the next dialog that opened late")
	}
}

// The pickers and the command line tell their keys when they open, till the next key.
func TestPickersAndTheCommandLineTellTheirKeys(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "abc\n"}, "a.txt")
	pressKeys(app, ":")
	if s := wholeScreen(app); app.Overlay != OverlayExCmd || !strings.Contains(s, "COMMAND LINE · F1 hides") || !strings.Contains(s, "Complete") {
		t.Fatalf("no keys of the command line: overlay %q\n%s", app.Overlay, s)
	}
	pressKeys(app, "w")
	if strings.Contains(wholeScreen(app), "COMMAND LINE · F1 hides") {
		t.Fatal("the keys of the command line stay while typing")
	}
	pressKeys(app, "\x1b", " ", "f")
	if s := wholeScreen(app); app.Overlay != OverlayGotoFile || !strings.Contains(s, "GO TO FILE · F1 hides") || strings.Contains(s, "(Space f)") {
		t.Fatalf("Go to File: overlay %q\n%s", app.Overlay, s)
	}
}

// The prompt of / tells its keys in a popup, and its title names none.
func TestTheSearchPromptTellsItsKeys(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "abc\n"}, "a.txt")
	pressKeys(app, "/")
	s := wholeScreen(app)
	if app.Overlay != OverlayFind || !strings.Contains(s, "SEARCH · F1 hides") || !strings.Contains(s, "Next / Previous, After") {
		t.Fatalf("no keys of /: overlay %q\n%s", app.Overlay, s)
	}
	if strings.Contains(s, "n/N next/prev") {
		t.Fatal("the title of / names keys")
	}
	pressKeys(app, "b")
	if strings.Contains(wholeScreen(app), "SEARCH · F1 hides") {
		t.Fatal("the keys stay while the text is typed")
	}
	pressKeys(app, "\x1b")
	app.Overlay = OverlayGotoLine
	if !strings.Contains(wholeScreen(app), "GO TO LINE · F1 hides") {
		t.Fatal("no keys of Go to Line")
	}
}
