package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
)

// A terminal of few rows is drawn for the rows it has: a frame made for more ends up on the
// last row of the terminal, one row over the other, and a border shows through the status line.
func TestLowTerminalIsDrawnForItsOwnSize(t *testing.T) {
	t.Setenv("ENAMISI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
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

// dialogRows returns the first and the last row, from 0, that a dialog drawn as text writes to,
// and how far to the right it gets.
func dialogRows(t *testing.T, drawn string) (first, last, right int) {
	t.Helper()
	first, last = 1<<30, -1
	at, cur := map[int]int{}, -1 // how far each row is written, and the row being written
	for _, part := range strings.Split(drawn, "\x1b[")[1:] {
		end := strings.IndexByte(part, 'H')
		if end < 0 || strings.Trim(part[:end], "0123456789;") != "" {
			// A color, not a place: the text after it goes on in the same row.
			if m := strings.IndexByte(part, 'm'); m >= 0 && cur >= 0 {
				at[cur] += VisibleWidth(part[m+1:])
			}
			continue
		}
		var row, col int
		if _, err := fmt.Sscanf(part[:end], "%d;%d", &row, &col); err != nil {
			continue
		}
		first, last = min(first, row-1), max(last, row-1)
		at[row-1] = col - 1 + VisibleWidth(part[end+1:])
		cur = row - 1
	}
	for _, w := range at {
		right = max(right, w)
	}
	return first, last, right
}

// A dialog is drawn between the header and the status line, whatever rows it would like: what
// is drawn below the last row of a terminal ends up on that row, over the status line.
func TestDialogsFitALowTerminal(t *testing.T) {
	t.Setenv("ENAMISI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	src := "package main\n\nimport \"fmt\"\n\n// TODO: say more\nfunc main() {\n\tfmt.Println(1)\n" + strings.Repeat("\tprintln(1)\n", 40) + "}\n"
	if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	open := map[string]func(app *App){
		"settings":      func(app *App) { app.executeExCommand("settings") },
		"command line":  func(app *App) { app.HandleKey(":") },
		"go to file":    func(app *App) { app.HandleKey(" "); app.HandleKey("f") },
		"find in files": func(app *App) { app.OpenFindInFiles("println", false) },
		"registers":     func(app *App) { app.executeExCommand("reg") },
		"search":        func(app *App) { app.HandleKey("/") },
		"hover":         func(app *App) { app.HandleKey("K") },
		"actions":       func(app *App) { app.HandleKey("\r") },
		"leader":        func(app *App) { app.HandleKey(" ") },
		"register name": func(app *App) { app.HandleKey("\"") },
		"breakpoints":   func(app *App) { app.executeExCommand("breakpoints") },
		"recent":        func(app *App) { app.OpenRecentLocations() },
		"todos":         func(app *App) { app.executeExCommand("todos") },
	}
	for name, show := range open {
		drawnOnce := false
		for rows := 6; rows <= 18; rows++ {
			for _, cols := range []int{40, 80, 120} {
				app := NewApp(fs.NewOSFS(), cols, rows, OutputCallbacks{Write: func(string) {}}, root)
				app.OpenFile(fp)
				for _, k := range []string{"6", "G", "w", "w"} { // on Println
					app.HandleKey(k)
				}
				show(app)
				var drawn string
				switch {
				case app.Overlay != OverlayNone:
					drawn = app.renderOverlay()
				case app.PendingLeader != "":
					drawn = app.renderLeaderHintWindow()
				case app.Vim != nil && app.Vim.PendingReg:
					drawn = app.renderVimRegisterHintWindow()
				}
				if app.panicCount != 0 {
					t.Fatalf("%s at %dx%d: internal error: %s", name, cols, rows, app.StatusMsg)
				}
				if drawn == "" {
					continue // nothing to show here: no documentation, no action
				}
				drawnOnce = true
				first, last, right := dialogRows(t, drawn)
				if first < 1 || last > rows-2 || right > cols {
					t.Errorf("%s at %dx%d is drawn on rows %d to %d and up to column %d: the header is row 0, the status line row %d",
						name, cols, rows, first, last, right, rows-1)
				}
			}
		}
		if !drawnOnce {
			t.Errorf("%s was never drawn: the test does not open it", name)
		}
	}
}
