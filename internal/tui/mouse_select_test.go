package tui

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
)

// rowStart is the escape sequence that puts what follows it at the start of a row.
var rowStart = regexp.MustCompile(`\x1b\[(\d+);1H`)

// cellOf finds a text on the screen, and returns the cell its first character is in.
func cellOf(t *testing.T, app *App, text string) (col, row int) {
	t.Helper()
	frame := app.RenderFrame()
	starts := rowStart.FindAllStringSubmatchIndex(frame, -1)
	for i, m := range starts {
		end := len(frame)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		line := StripANSI(frame[m[1]:end])
		if at := strings.Index(line, text); at >= 0 {
			n, _ := strconv.Atoi(frame[m[2]:m[3]])
			return VisibleWidth(line[:at]), n - 1
		}
	}
	t.Fatalf("%q is not on the screen", text)
	return 0, 0
}

// The mouse selects text as it does in other editors: pressed and moved it takes the text it
// passes, a second click takes the word, Shift and a click the text up to there. In NORMAL mode
// that is a VISUAL selection, which d and y work on. A drag used to move the cursor only.
func TestMouseSelectsText(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "notes.txt")
	var text strings.Builder
	text.WriteString("first line\n    total = alpha + beta\nthird line\n")
	for i := 0; i < 80; i++ {
		text.WriteString("more\n")
	}
	if err := os.WriteFile(fp, []byte(text.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 100, 30, OutputCallbacks{Write: func(string) {}}, root)
	defer app.CloseTerminals()
	app.OpenFile(fp)
	buf := app.ActiveBuffer()
	selected := func() string {
		if buf.Anchor == nil || app.Vim.Mode != editor.VimVisual {
			return ""
		}
		from, to := *buf.Anchor, buf.Cursor
		if from.Line > to.Line || from.Line == to.Line && from.Col > to.Col {
			from, to = to, from
		}
		if from.Line != to.Line {
			return buf.Lines[from.Line][from.Col:] + "\n" + buf.Lines[to.Line][:to.Col+1]
		}
		return buf.Lines[from.Line][from.Col : to.Col+1]
	}

	// Pressed on the t of total and moved to the a at the end of alpha.
	col, row := cellOf(t, app, "total = alpha")
	app.HandleMouse("click", col, row, false)
	if got := selected(); got != "" || buf.Cursor != (editor.Pos{Line: 1, Col: 4}) {
		t.Fatalf("a click selected %q, with the cursor at %+v", got, buf.Cursor)
	}
	for c := col + 1; c <= col+12; c++ {
		app.HandleMouse("drag", c, row, false)
	}
	app.HandleMouse("release", col+12, row, false)
	if got := selected(); got != "total = alpha" {
		t.Fatalf("a drag selected %q", got)
	}
	app.HandleKey("d")
	if buf.Lines[1] != "     + beta" || app.Vim.Mode != editor.VimNormal {
		t.Fatalf("d on what was dragged over left %q in %s mode", buf.Lines[1], app.Vim.Mode)
	}
	app.HandleKey("u")

	// Moved after the release, the mouse takes nothing.
	app.HandleMouse("click", col, row, false)
	app.HandleMouse("release", col, row, false)
	app.HandleMouse("drag", col+5, row, false)
	if got := selected(); got != "" {
		t.Errorf("a move without a button selected %q", got)
	}

	// A drag down over two lines, and back up over the first of them.
	app.lastClick = lastClick{} // long after the click above
	app.HandleMouse("click", col, row, false)
	app.HandleMouse("drag", col, row+1, false)
	if got := selected(); got != "total = alpha + beta\nthird" {
		t.Errorf("a drag down selected %q", got)
	}
	app.HandleMouse("drag", col, row-1, false)
	if got := selected(); got != "t line\n    t" {
		t.Errorf("a drag up selected %q", got)
	}
	// Below the pane the text scrolls, a line for each step of the mouse.
	top := buf.ScrollTop
	for i := 0; i < 5; i++ {
		app.HandleMouse("drag", col, app.Rows-1, false)
	}
	last := buf.ScrollTop + app.editorViewportHeight() - 1
	if buf.ScrollTop != top+5 || buf.Cursor.Line != last || buf.Anchor == nil || *buf.Anchor != (editor.Pos{Line: 1, Col: 4}) {
		t.Errorf("dragged below the pane: scrolled from %d to %d, the cursor on line %d", top, buf.ScrollTop, buf.Cursor.Line+1)
	}
	app.HandleMouse("release", col, app.Rows-1, false)
	app.HandleKey("\x1b")
	buf.ScrollTop = 0

	// A second click on a cell takes the word there; a third, later, is a click again.
	col, row = cellOf(t, app, "alpha + beta")
	app.HandleMouse("click", col+2, row, false)
	app.HandleMouse("release", col+2, row, false)
	app.HandleMouse("click", col+2, row, false)
	app.HandleMouse("release", col+2, row, false)
	if got := selected(); got != "alpha" {
		t.Fatalf("a double click selected %q", got)
	}
	app.lastClick.at = time.Now().Add(-time.Second)
	app.HandleMouse("click", col+2, row, false)
	app.HandleMouse("release", col+2, row, false)
	if got := selected(); got != "" || app.Vim.Mode != editor.VimNormal {
		t.Errorf("a late click selected %q in %s mode", got, app.Vim.Mode)
	}
	// On a blank, a second click takes nothing.
	app.HandleMouse("click", col+5, row, false)
	app.HandleMouse("click", col+5, row, false)
	if got := selected(); got != "" {
		t.Errorf("a double click on a blank selected %q", got)
	}

	// Shift and a click take the text from the cursor up to there.
	app.HandleMouse("click", col, row, false)
	app.HandleMouse("release", col, row, false)
	app.HandleMouse("click", col+11, row, true)
	if got := selected(); got != "alpha + beta" {
		t.Errorf("shift and a click selected %q", got)
	}
	app.HandleKey("\x1b")

	// In INSERT mode the mode stays, and what is typed takes the place of what is selected.
	app.HandleKey("i")
	app.HandleMouse("click", col, row, false)
	app.HandleMouse("drag", col+4, row, false)
	app.HandleMouse("release", col+4, row, false)
	if app.Vim.Mode != editor.VimInsert || buf.Anchor == nil {
		t.Fatalf("a drag in INSERT mode: %s mode, selection %v", app.Vim.Mode, buf.Anchor != nil)
	}
	// There the cursor stands before the cell the mouse is on, which is not taken.
	if app.HandleKey("X"); buf.Lines[1] != "    total = Xa + beta" || buf.Anchor != nil {
		t.Errorf("typed over what was dragged over in INSERT mode: %q", buf.Lines[1])
	}
	if app.panicCount != 0 {
		t.Fatalf("internal error: %s", app.StatusMsg)
	}
}

// The right button gives the actions for what it is pressed on, as Enter does for what the
// cursor is on. It used to do nothing.
func TestRightButtonOpensTheActionsThere(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	src := "package main\n\nfunc helper() int { return 1 }\n\nfunc main() {\n\tprintln(helper())\n}\n"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 100, 30, OutputCallbacks{Write: func(string) {}}, root)
	defer app.CloseTerminals()
	app.OpenFile(fp)
	buf := app.ActiveBuffer()

	col, row := cellOf(t, app, "helper())")
	app.HandleMouse("menu", col+2, row, false)
	if app.Overlay != OverlayCodeActions || buf.Cursor != (editor.Pos{Line: 5, Col: 11}) {
		t.Fatalf("the right button on helper: overlay %v, the cursor at %+v, %q", app.Overlay, buf.Cursor, app.StatusMsg)
	}
	if !strings.Contains(app.CodeActionCtx.Summary, "helper") {
		t.Errorf("the actions are for %q", app.CodeActionCtx.Summary)
	}
	// Pressed again it shuts them.
	app.HandleMouse("menu", col+2, row, false)
	if app.Overlay != OverlayNone {
		t.Fatalf("a second press left overlay %v", app.Overlay)
	}

	// On what is selected the selection stays, and the actions are for it.
	app.HandleMouse("click", col, row, false)
	app.HandleMouse("drag", col+7, row, false)
	app.HandleMouse("release", col+7, row, false)
	app.HandleMouse("menu", col+3, row, false)
	if from, to, ok := buf.SelectionBounds(); !ok || from.Col != 9 || to.Col != 16 || app.Overlay != OverlayCodeActions {
		t.Fatalf("the right button on a selection: %+v to %+v, %v, overlay %v", from, to, ok, app.Overlay)
	}
	if !strings.Contains(app.CodeActionCtx.Summary, `"helper()"`) {
		t.Errorf("the actions on a selection are for %q", app.CodeActionCtx.Summary)
	}
	app.HandleKey("\x1b")

	// Beside it the selection goes, and the cursor is where the button was pressed.
	col, row = cellOf(t, app, "func helper")
	app.HandleMouse("menu", col+6, row, false)
	if buf.Anchor != nil || buf.Cursor != (editor.Pos{Line: 2, Col: 6}) || app.Vim.Mode != editor.VimNormal {
		t.Errorf("the right button beside a selection: selection %v, the cursor at %+v, %s mode", buf.Anchor != nil, buf.Cursor, app.Vim.Mode)
	}
	app.HandleKey("\x1b")

	// On the frame of the pane, in the gutter and outside the text nothing opens.
	at := buf.Cursor
	for _, cell := range [][2]int{{col - 6, row}, {col, 1}, {2, row}, {col, app.Rows - 1}} {
		if app.HandleMouse("menu", cell[0], cell[1], false); app.Overlay != OverlayNone || buf.Cursor != at {
			t.Errorf("the right button at %v: overlay %v, the cursor at %+v", cell, app.Overlay, buf.Cursor)
		}
	}
	if app.panicCount != 0 {
		t.Fatalf("internal error: %s", app.StatusMsg)
	}
}

// A VISUAL selection has the character under the cursor in it, for every command that works on
// a selection. The actions took it one character short, and a piece of syntax selected with +
// was a character longer for d and y than what was named.
func TestVisualSelectionIsWholeForEveryCommand(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	src := "package main\n\nfunc helper() int { return 1 }\n\nfunc main() {\n\tprintln(helper())\n}\n"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 100, 30, OutputCallbacks{Write: func(string) {}}, root)
	defer app.CloseTerminals()
	app.OpenFile(fp)
	buf := app.ActiveBuffer()
	keys := func(ks ...string) {
		for _, k := range ks {
			app.HandleKey(k)
		}
	}
	selection := func() string {
		start, end, ok := app.selected(buf)
		if !ok {
			return "<none>"
		}
		return textBetween(buf, start, end)
	}

	buf.Cursor = editor.Pos{Line: 5, Col: 10}
	keys("v", "i", "w")
	if got := selection(); got != "helper" {
		t.Fatalf("viw selects %q", got)
	}
	keys("\r")
	if app.Overlay != OverlayCodeActions || !strings.Contains(app.CodeActionCtx.Summary, `"helper"`) {
		t.Errorf("the actions for viw are for %q", app.CodeActionCtx.Summary)
	}
	keys("\x1b", "\x1b")

	// One character is a selection too, and whole lines are in VISUAL LINE mode.
	buf.Cursor = editor.Pos{Line: 5, Col: 9}
	if keys("v"); selection() != "h" {
		t.Errorf("v selects %q", selection())
	}
	keys("\x1b")
	if keys("V", "j"); selection() != "\tprintln(helper())\n}" {
		t.Errorf("Vj selects %q", selection())
	}
	keys("\x1b")
	if selection() != "<none>" {
		t.Errorf("after Esc %q is selected", selection())
	}

	// A piece of syntax is selected as it is named, and widened and narrowed by its own ends.
	buf.Cursor = editor.Pos{Line: 5, Col: 10}
	var seen []string
	for i := 0; i < 12; i++ {
		before := selection()
		if app.ExtendSelection(); selection() == before {
			break
		}
		seen = append(seen, selection())
	}
	if len(seen) < 4 || seen[0] != "helper" || seen[1] != "helper()" || !slices.Contains(seen, "println(helper())") {
		t.Fatalf("the pieces selected one after another: %q", seen)
	}
	for i := 1; i < len(seen); i++ {
		if len(seen[i]) <= len(seen[i-1]) || !strings.Contains(seen[i], seen[i-1]) {
			t.Errorf("after %q, + selects %q", seen[i-1], seen[i])
		}
	}
	if last := seen[len(seen)-1]; strings.TrimRight(last, "\n") != strings.TrimRight(src, "\n") {
		t.Errorf("the widest piece is %q", last)
	}
	for i := len(seen) - 2; i >= 0; i-- {
		if app.ShrinkSelection(); selection() != seen[i] {
			t.Fatalf("narrowed to %q, want %q", selection(), seen[i])
		}
	}
	// d takes that piece and no more.
	if keys("d"); buf.Lines[5] != "\tprintln(())" {
		t.Errorf("d on the piece helper left %q", buf.Lines[5])
	}
	keys("u")
	if app.panicCount != 0 {
		t.Fatalf("internal error: %s", app.StatusMsg)
	}
}

func TestWordAround(t *testing.T) {
	for _, c := range []struct {
		line       string
		col        int
		from, last int
		ok         bool
	}{
		{"alpha + beta", 0, 0, 4, true},
		{"alpha + beta", 4, 0, 4, true},
		{"alpha + beta", 5, 0, 0, false},
		{"alpha + beta", 11, 8, 11, true},
		{"alpha + beta", 12, 0, 0, false},
		{"a_b1.c", 2, 0, 3, true},
		{"x = длина", 6, 4, 12, true}, // inside a letter of two bytes
		{"", 0, 0, 0, false},
	} {
		if from, last, ok := wordAround(c.line, c.col); from != c.from || last != c.last || ok != c.ok {
			t.Errorf("%q at %d: %d to %d, %v; want %d to %d, %v", c.line, c.col, from, last, ok, c.from, c.last, c.ok)
		}
	}
}

// A jump from the name of something built into Python has nowhere to go: it says so. It used
// to open a tab without a file. A jump from a name of the file goes to that name.
func TestJumpFromABuiltinOpensNothing(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "shapes.py")
	src := "def total(shapes):\n    return len(shapes)\n\n\nprint(total([]))\n"
	if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "other.py"), []byte("def total():\n    return 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 100, 30, OutputCallbacks{Write: func(string) {}}, root)
	defer app.CloseTerminals()
	app.OpenFile(fp)
	tabs := len(app.OpenTabs)

	app.ActiveBuffer().Cursor = editor.Pos{Line: 4, Col: 2} // print
	app.GotoDefinition()
	if len(app.OpenTabs) != tabs || app.ActiveFile != fp || app.ActiveBuffer().Cursor.Line != 4 {
		t.Fatalf("a jump from print: %d tabs, in %q at %+v: %s", len(app.OpenTabs), app.ActiveFile, app.ActiveBuffer().Cursor, app.StatusMsg)
	}
	if !strings.Contains(app.StatusMsg, "built in") && !strings.Contains(app.StatusMsg, "not found") {
		t.Errorf("a jump from print says %q", app.StatusMsg)
	}

	app.ActiveBuffer().Cursor = editor.Pos{Line: 4, Col: 8} // total
	app.GotoDefinition()
	if app.ActiveFile != fp || app.ActiveBuffer().Cursor != (editor.Pos{Line: 0, Col: 4}) {
		t.Errorf("a jump from total lands in %q at %+v: %s", app.ActiveFile, app.ActiveBuffer().Cursor, app.StatusMsg)
	}
}
