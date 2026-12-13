package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm-ide/internal/fs"
)

// A terminal of few rows is drawn for the rows it has: a frame made for more ends up on the
// last row of the terminal, one row over the other, and a border shows through the status line.
func TestLowTerminalIsDrawnForItsOwnSize(t *testing.T) {
	t.Setenv("CHARM_IDE_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	src := "package main\n\nfunc main() {\n" + strings.Repeat("\tprintln(1)\n", 40) + "}\n"
	if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	check := func(app *App, cols, rows int, when string) {
		t.Helper()
		frame := StripANSI(app.RenderFrame())
		if app.panicCount != 0 {
			t.Fatalf("%dx%d %s: internal error: %s", cols, rows, when, app.StatusMsg)
		}
		// Every cell but the last one, which a terminal scrolls for.
		if n := len([]rune(frame)); n != cols*rows-1 {
			t.Fatalf("%dx%d %s: the frame has %d cells, the terminal %d", cols, rows, when, n, cols*rows-1)
		}
		last := []rune(frame)[cols*(rows-1):]
		if !strings.HasPrefix(string(last), " NORMAL") && !strings.HasPrefix(string(last), " INSERT") {
			t.Fatalf("%dx%d %s: the last row is not the status line: %q", cols, rows, when, string(last))
		}
	}
	const lowest = 6 // the header, a frame with two lines in it, the status line
	for rows := lowest; rows <= 22; rows++ {
		for _, cols := range []int{40, 63, 80, 121} {
			app := NewApp(fs.NewOSFS(), cols, rows, OutputCallbacks{Write: func(string) {}}, root)
			app.OpenFile(fp)
			check(app, cols, rows, "at the start")
			for _, k := range []string{"G", "g", "g", "5", "j", "o", "x", "\x1b", "u"} {
				app.HandleKey(k)
			}
			check(app, cols, rows, "after editing")
			app.executeExCommand("vsplit")
			check(app, cols, rows, "with a split")
			app.Resize(cols+3, rows)
			check(app, cols+3, rows, "after a resize")
		}
	}
	// A terminal lower than the lowest is drawn as the lowest.
	app := NewApp(fs.NewOSFS(), 80, 24, OutputCallbacks{Write: func(string) {}}, root)
	app.Resize(80, 3)
	check(app, 80, lowest, "resized below the lowest")
	app = NewApp(fs.NewOSFS(), 30, 4, OutputCallbacks{Write: func(string) {}}, root)
	check(app, 40, lowest, "started below the smallest")
	// No size at all is a terminal that did not say its size, and not a small one.
	app = NewApp(fs.NewOSFS(), 0, 0, OutputCallbacks{Write: func(string) {}}, root)
	check(app, 120, 36, "started without a size")
}
