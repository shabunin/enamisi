package tui

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm-ide/internal/editor"
	"charm-ide/internal/fs"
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
