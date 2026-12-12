package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestFolding(t *testing.T) {
	src := "package main\n\nfunc a() {\n\tx := 1\n\tif x > 0 {\n\t\tx++\n\t}\n}\n\nfunc b() {\n\ty := 2\n\t_ = y\n}\n"
	app, root := newProject(t, map[string]string{"go.mod": "module probe\n\ngo 1.22\n", "main.go": src})
	app.OpenFile(filepath.Join(root, "main.go"))
	buf := app.ActiveBuffer()
	at := func(line int) { buf.Cursor.Line, buf.Cursor.Col = line-1, 0 }
	line := func() int { return buf.Cursor.Line + 1 }

	// za closes the block of the cursor and opens it again.
	at(4)
	press(app, "z", "a")
	if fmt.Sprint(buf.Folds) != "[{2 6}]" || line() != 3 || !strings.Contains(app.StatusMsg, "Closed 4 lines") {
		t.Fatalf("folds %v, the cursor on line %d, %q", buf.Folds, line(), app.StatusMsg)
	}
	frame := StripANSI(app.RenderFrame())
	if !strings.Contains(frame, "⋯ 4 lines") || strings.Contains(frame, "x := 1") || !strings.Contains(frame, "func b()") {
		at := strings.Index(frame, "func a()")
		t.Errorf("the closed fold is not drawn as one line: %q", frame[max(at, 0):min(max(at, 0)+400, len(frame))])
	}

	// Down and up take a closed fold as one line, with a count too.
	press(app, "j")
	if line() != 8 {
		t.Errorf("j from the closed fold: line %d", line())
	}
	press(app, "k")
	if line() != 3 {
		t.Errorf("k back to the closed fold: line %d", line())
	}
	at(1)
	press(app, "4", "j")
	if line() != 9 {
		t.Errorf("4j over the closed fold: line %d", line())
	}
	press(app, "3", "k")
	if line() != 2 {
		t.Errorf("3k over the closed fold: line %d", line())
	}

	// A click on a row goes to the line that is shown there.
	at(1)
	app.Render()
	if shown := buf.VisibleLines(buf.ScrollTop, 5); fmt.Sprint(shown) != "[0 1 2 7 8]" {
		t.Errorf("shown: %v", shown)
	}

	// Going into the fold opens it: what is gone to is to be seen.
	press(app, "5", "G")
	app.Render()
	if len(buf.Folds) != 0 || line() != 5 {
		t.Errorf("after 5G: folds %v, line %d", buf.Folds, line())
	}

	// zM closes every block that is in no other, zR opens all; zo and zc one.
	press(app, "z", "M")
	if fmt.Sprint(buf.Folds) != "[{2 6} {9 11}]" || line() != 3 {
		t.Errorf("zM: %v, line %d", buf.Folds, line())
	}
	press(app, "z", "o")
	if fmt.Sprint(buf.Folds) != "[{9 11}]" {
		t.Errorf("zo: %v", buf.Folds)
	}
	at(6)
	press(app, "z", "c")
	if fmt.Sprint(buf.Folds) != "[{4 5} {9 11}]" || line() != 5 {
		t.Errorf("zc on the inner block: %v, line %d", buf.Folds, line())
	}
	// A line added above moves the folds with their lines.
	at(1)
	press(app, "o")
	typeKeys(app, "// added")
	press(app, "\x1b")
	app.Render()
	if fmt.Sprint(buf.Folds) != "[{5 6} {10 12}]" {
		t.Errorf("after a line was added above: %v", buf.Folds)
	}
	press(app, "z", "R")
	if len(buf.Folds) != 0 {
		t.Errorf("zR: %v", buf.Folds)
	}
	at(1)
	press(app, "z", "c")
	if !strings.Contains(app.StatusMsg, "Nothing to close here") {
		t.Error(app.StatusMsg)
	}
}
