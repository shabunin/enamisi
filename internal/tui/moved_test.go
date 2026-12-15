package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/editor"
)

// After :mv the lines that name the old place are shown, as they are and as they would be.
// Enter rewrites them, Esc leaves them, and :moved shows them again.
func TestMoveShowsWhatNamesTheOldPlace(t *testing.T) {
	app, root := fileProject(t, map[string]string{
		"main.c":          "#include <stdio.h>\n#include \"util.h\"\nint main(void) { return 0; }\n",
		"util.h":          "#define U 1\n",
		"app.py":          "from pkg import helpers\nprint(helpers.go())\n",
		"pkg/__init__.py": "", "pkg/helpers.py": "def go():\n    return 1\n",
		"cli.py":    "import pkg.helpers\npkg.helpers.go()\n",
		"notes.txt": "util.h is told of here\n",
	}, "main.c")
	at := func(name string) string { return filepath.Join(root, name) }
	disk := func(name string) string {
		raw, err := os.ReadFile(at(name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	titles := func() string {
		var out []string
		for _, act := range app.CodeActionCtx.Actions {
			out = append(out, act.Title+" | "+act.Detail)
		}
		return strings.Join(out, "\n")
	}
	buf := app.ActiveBuffer()

	// Nothing names a text file: no preview.
	app.executeExCommand("mv notes.txt note.txt")
	if app.Overlay != OverlayNone || app.StatusMsg != "Moved to note.txt" {
		t.Fatalf("a file that nothing names: overlay %q, %s", app.Overlay, app.StatusMsg)
	}

	app.executeExCommand("mv util.h lib/util.h")
	if app.Overlay != OverlayCodeActions || app.StatusMsg != "1 line in 1 file name the old place" || tipKey(app) != "Enter" || app.CodeActionCtx.Summary != "the move to lib/util.h" {
		t.Fatalf("no preview: overlay %q, %s", app.Overlay, app.StatusMsg)
	}
	if got := titles(); !strings.HasPrefix(got, "Rewrite 1 line in 1 file | ") || !strings.HasSuffix(got, "\nmain.c:2 | #include \"util.h\"  →  #include \"lib/util.h\"") {
		t.Fatalf("the preview:\n%s", got)
	}
	if !strings.Contains(StripANSI(app.RenderFrame()), "main.c:2") {
		t.Fatalf("the preview is not drawn")
	}
	// Esc: nothing is rewritten.
	app.HandleKey("\x1b")
	if app.Overlay != OverlayNone || buf.Content() != disk("main.c") || strings.Contains(buf.Content(), "lib/") {
		t.Fatalf("Esc rewrote: %q", buf.Content())
	}
	// :moved shows the lines again, and a line of the preview is gone to.
	app.OpenFile(at("app.py"))
	app.executeExCommand("moved")
	if app.Overlay != OverlayCodeActions {
		t.Fatalf(":moved opened nothing: %s", app.StatusMsg)
	}
	app.HandleKey("2")
	if app.ActiveFile != at("main.c") || app.ActiveBuffer().Cursor.Line != 1 || app.Overlay != OverlayNone {
		t.Fatalf("the line of the preview: %s line %d, overlay %q", app.ActiveFile, app.ActiveBuffer().Cursor.Line, app.Overlay)
	}
	// Enter rewrites: the open file is changed, saved as it was not edited, and u undoes it.
	app.executeExCommand("moved")
	app.HandleKey("\r")
	want := "#include <stdio.h>\n#include \"lib/util.h\"\nint main(void) { return 0; }\n"
	if buf.Content() != want || disk("main.c") != want || buf.Dirty || app.StatusMsg != "Rewrote 1 line in 1 file" {
		t.Fatalf("rewritten: %q on disk %q, dirty %v: %s", buf.Content(), disk("main.c"), buf.Dirty, app.StatusMsg)
	}
	app.HandleKey("u")
	if strings.Contains(buf.Content(), "lib/") {
		t.Fatalf("u did not undo the rewrite: %q", buf.Content())
	}
	app.HandleKey("\x12") // Ctrl-R
	app.executeExCommand("w")
	app.executeExCommand("moved")
	if app.Overlay != OverlayNone || !strings.Contains(app.StatusMsg, "Nothing names an old place") {
		t.Fatalf(":moved after the rewrite: overlay %q, %s", app.Overlay, app.StatusMsg)
	}

	// A file that is not open is written, and its text kept in the local history. One that
	// has changes that are not saved is rewritten and left unsaved.
	app.HandleKey("G")
	app.HandleKey("o")
	app.HandleKey("x")
	app.HandleKey("\x1b")
	app.executeExCommand("mv lib inc")
	if app.Overlay != OverlayCodeActions || !strings.Contains(app.StatusMsg, "1 line in 1 file name") || app.CodeActionCtx.Summary != "the move to inc/" {
		t.Fatalf("a folder: overlay %q, %s", app.Overlay, app.StatusMsg)
	}
	app.HandleKey("\r")
	if !buf.Dirty || !strings.Contains(buf.Content(), "#include \"inc/util.h\"\n") || !strings.Contains(disk("main.c"), "\"lib/util.h\"") {
		t.Fatalf("a file with changes that are not saved: dirty %v, %q, on disk %q", buf.Dirty, buf.Content(), disk("main.c"))
	}
	app.executeExCommand("mv pkg/helpers.py pkg/tools.py")
	if app.Overlay != OverlayCodeActions || !strings.Contains(titles(), "app.py:1 | from pkg import helpers  →  from pkg import tools as helpers") {
		t.Fatalf("Python: overlay %q, %s\n%s", app.Overlay, app.StatusMsg, titles())
	}
	app.HandleKey("\r")
	if got := disk("cli.py"); got != "import pkg.tools\npkg.tools.go()\n" || app.StatusMsg != "Rewrote 3 lines in 2 files" {
		t.Fatalf("a file that is not open: %q: %s", got, app.StatusMsg)
	}
	if got := disk("app.py"); got != "from pkg import tools as helpers\nprint(helpers.go())\n" {
		t.Fatalf("a file that is open and was not edited: %q", got)
	}

	// A file that was changed after the lines were found is left as it is.
	app.executeExCommand("mv pkg/tools.py pkg/helpers.py")
	app.HandleKey("\x1b")
	if err := os.WriteFile(at("cli.py"), []byte("# changed\nimport pkg.tools\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.executeExCommand("moved")
	app.HandleKey("\r")
	if app.StatusMsg != "Rewrote 1 of 3 lines in 2 files, 1 file changed meanwhile and left" || disk("cli.py") != "# changed\nimport pkg.tools\n" ||
		!strings.HasPrefix(disk("app.py"), "from pkg import helpers\n") {
		t.Fatalf("a file that changed meanwhile: %s, %q, %q", app.StatusMsg, disk("cli.py"), disk("app.py"))
	}
}

// What is found when the search took long is not put over what is being typed.
func TestWhatNamesTheOldPlaceIsNotPutOverTyping(t *testing.T) {
	app, root := fileProject(t, map[string]string{"main.c": "#include \"util.h\"\n", "util.h": "\n"}, "main.c")
	app.executeExCommand("mv util.h u.h")
	found := app.moved
	if found == nil {
		t.Fatalf("nothing found: %s", app.StatusMsg)
	}
	app.HandleKey("\x1b")
	app.HandleKey("i")
	app.showNamesOfMoved("u.h", found.found, false)
	if app.Overlay != OverlayNone || app.Vim.Mode != editor.VimInsert || app.StatusMsg != "1 line in 1 file name the old place" || tipKey(app) != ":moved" {
		t.Fatalf("while typing: overlay %q, %s", app.Overlay, app.StatusMsg)
	}
	app.HandleKey("\x1b")
	app.showNamesOfMoved("u.h", found.found, false)
	if app.Overlay != OverlayCodeActions {
		t.Fatalf("while nothing is typed: overlay %q, %s", app.Overlay, app.StatusMsg)
	}
	_ = root
}
