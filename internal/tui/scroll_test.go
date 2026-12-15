package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
)

func TestScrolledLeft(t *testing.T) {
	for _, c := range []struct{ was, cur, width, want int }{
		{0, 10, 60, 0},      // in view
		{0, 87, 60, 28},     // past the right edge: as far as the cursor needs
		{28, 40, 60, 28},    // in view of a scrolled window: it stays
		{28, 20, 60, 0},     // left of it, and in view from the start: back to the start
		{28, 0, 60, 0},      //
		{200, 150, 60, 120}, // left of it, far in a long line: the cursor in the middle
		{200, 59, 60, 0},    //
		{200, 60, 60, 30},   //
		{-3, 5, 60, 0},      //
	} {
		if got := scrolledLeft(c.was, c.cur, c.width); got != c.want {
			t.Errorf("was %d, cursor at %d, %d wide: %d, want %d", c.was, c.cur, c.width, got, c.want)
		}
	}
}

// After the end of a long line, the lines below are shown from their start again: their start
// and their indentation were out of sight, though each of them fits the window.
func TestShortLinesAreShownFromTheirStartAfterALongOne(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "notes.txt")
	text := "short\n" + strings.Repeat("long ", 60) + "\n    indented\nshort again\n"
	if err := os.WriteFile(fp, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	var screen string
	app := NewApp(fs.NewOSFS(), 100, 30, OutputCallbacks{Write: func(s string) { screen = s }}, root)
	app.OpenFile(fp)
	buf := app.ActiveBuffer()
	for _, k := range []string{"j", "$"} {
		app.HandleKey(k)
	}
	app.Render()
	if buf.ScrollLeft == 0 {
		t.Fatal("the window did not follow the cursor to the end of the long line")
	}
	app.HandleKey("j")
	app.Render()
	if buf.Cursor.Line != 2 || buf.ScrollLeft != 0 {
		t.Fatalf("on line %d the window is scrolled %d cells", buf.Cursor.Line+1, buf.ScrollLeft)
	}
	if !strings.Contains(StripANSI(screen), "    indented") {
		t.Error("the indented line is not drawn with its indentation")
	}
}
