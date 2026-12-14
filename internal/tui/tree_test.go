package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// treeText is the tree as its rows tell it: the depth, the mark of a folder, the name.
func treeText(app *App) string {
	var b strings.Builder
	for _, r := range app.explorerRows() {
		mark := "  "
		if r.dir && r.open {
			mark = "v "
		} else if r.dir {
			mark = fmt.Sprintf("> (%d) ", r.count)
		}
		b.WriteString(strings.Repeat("  ", r.depth) + mark + r.name + "\n")
	}
	return b.String()
}

// The sidebar is a tree: folders are rows that open and close, with the keys and with the
// mouse, and the folders that the file of the editor is in are open.
func TestSidebarIsATree(t *testing.T) {
	app, root := fileProject(t, map[string]string{
		"README.md": "r\n", "a.txt": "a\n",
		"cmd/tool/main.go": "package main\n", "cmd/tool/util.go": "package main\n",
		"src/one.c": "", "src/inc/api.h": "", "src/inc/deep/x.h": "", "zeta/only/chain/f.txt": "",
	}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	want := func(what, text string) {
		t.Helper()
		if got := treeText(app); got != text {
			t.Fatalf("%s:\n%s\nwanted:\n%s", what, got, text)
		}
	}
	// Folders first, with how many files they hold; one that holds one folder only is one
	// row with it. The folder of the file that the editor opened first is open.
	want("at the start", "> (2) cmd/tool\nv src\n  > (2) inc\n    one.c\n> (1) zeta/only/chain\n  README.md\n  a.txt\n")
	if row, _ := app.explorerRow(); row.path != at("a.txt") {
		t.Fatalf("the file of the editor is not the row chosen: %+v", row)
	}
	app.foldAll()
	want("all closed", "> (2) cmd/tool\n> (3) src\n> (1) zeta/only/chain\n  README.md\n  a.txt\n")

	// Opening a file opens the folders that it is in, and chooses its row.
	app.OpenFile(at("src/inc/deep/x.h"))
	want("a file was opened", "> (2) cmd/tool\nv src\n  v inc\n    v deep\n        x.h\n      api.h\n    one.c\n> (1) zeta/only/chain\n  README.md\n  a.txt\n")
	if row, _ := app.explorerRow(); row.path != at("src/inc/deep/x.h") || row.depth != 3 {
		t.Fatalf("the file that was opened is not the row chosen: %+v", row)
	}

	// The keys: h closes the folder of the row or goes up to it, l and Enter open one.
	app.FocusPanel("explorer")
	app.HandleKey("h") // to deep/
	if row, _ := app.explorerRow(); row.path != at("src/inc/deep") {
		t.Fatalf("h on a file went to %+v", row)
	}
	app.HandleKey("h") // closes it
	app.HandleKey("h") // to inc/
	app.HandleKey("h") // closes it
	want("h closed two folders", "> (2) cmd/tool\nv src\n  > (2) inc\n    one.c\n> (1) zeta/only/chain\n  README.md\n  a.txt\n")
	app.HandleKey("l")
	want("l opened a folder", "> (2) cmd/tool\nv src\n  v inc\n    > (1) deep\n      api.h\n    one.c\n> (1) zeta/only/chain\n  README.md\n  a.txt\n")
	if app.Focus != "explorer" {
		t.Fatalf("l on a closed folder left the tree: %q", app.Focus)
	}
	app.HandleKey("g")
	app.HandleKey("g")
	app.HandleKey("\r")
	want("Enter opened a folder", "v cmd/tool\n    main.go\n    util.go\nv src\n  v inc\n    > (1) deep\n      api.h\n    one.c\n> (1) zeta/only/chain\n  README.md\n  a.txt\n")
	app.HandleKey("j")
	app.HandleKey("\r")
	if app.ActiveFile != at("cmd/tool/main.go") || app.Focus != "editor" {
		t.Fatalf("Enter on a file: %q, focus %q", app.ActiveFile, app.Focus)
	}

	// The mouse: a click on a folder opens or closes it, and opens no file.
	col, row := cellOf(t, app, "zeta/only/chain/")
	app.HandleMouse("click", col+2, row, false)
	app.HandleMouse("release", col+2, row, false)
	if !strings.Contains(treeText(app), "v zeta/only/chain\n    f.txt\n") || app.ActiveFile != at("cmd/tool/main.go") {
		t.Fatalf("a click on a folder:\n%s", treeText(app))
	}
	col, row = cellOf(t, app, "f.txt")
	app.HandleMouse("click", col+1, row, false)
	app.HandleMouse("release", col+1, row, false)
	if app.ActiveFile != at("zeta/only/chain/f.txt") {
		t.Fatalf("a click on a file of the tree opened %q", app.ActiveFile)
	}
	col, row = cellOf(t, app, "▾ zeta/only/chain/") // the title of the editor has the name too
	app.HandleMouse("click", col+2, row, false)
	app.HandleMouse("release", col+2, row, false)
	if !strings.Contains(treeText(app), "> (1) zeta/only/chain\n") {
		t.Fatalf("a second click did not close the folder:\n%s", treeText(app))
	}

	// A folder that is moved stays open under its new name, and a new file is a row at once.
	app.executeExCommand("mv src lib")
	app.HandleKey("\x1b")
	if got := treeText(app); !strings.Contains(got, "v lib\n  v inc\n    > (1) deep\n      api.h\n    one.c\n") {
		t.Fatalf("a folder that was moved:\n%s", got)
	}
	if row, _ := app.explorerRow(); row.path != at("lib") {
		t.Fatalf("the folder that was moved is not the row chosen: %+v", row)
	}
	app.executeExCommand("e lib/inc/new.h")
	app.executeExCommand("w")
	if row, _ := app.explorerRow(); row.path != at("lib/inc/new.h") {
		t.Fatalf("a new file is not the row chosen: %+v\n%s", row, treeText(app))
	}

	// All of them at once.
	app.unfoldAll()
	if got := treeText(app); strings.Contains(got, ">") || !strings.Contains(got, "x.h") {
		t.Fatalf("all open:\n%s", got)
	}
	if row, _ := app.explorerRow(); row.path != at("lib/inc/new.h") {
		t.Fatalf("the row chosen after all were opened: %+v", row)
	}
}

// The rows of the tree are not made again for a key: only when the files or the folders
// that are open change.
func TestTreeIsNotRebuiltForAKey(t *testing.T) {
	files := map[string]string{}
	for i := range 3000 {
		files[fmt.Sprintf("pkg%02d/sub%d/f%04d.txt", i%40, i%7, i)] = ""
	}
	files["a.txt"] = "a\n"
	app, _ := fileProject(t, files, "a.txt")
	app.unfoldAll()
	if n := len(app.explorerRows()); n < 3000 {
		t.Fatalf("%d rows", n)
	}
	app.RenderFrame()
	root, rows := app.tree.root, &app.tree.rows[0]
	allocs := testing.AllocsPerRun(20, func() { app.explorerRows() })
	for _, k := range []string{"i", "x", "y", "\x1b", "j", "k"} {
		app.HandleKey(k)
		app.RenderFrame()
	}
	if app.tree.root != root || &app.tree.rows[0] != rows || allocs != 0 {
		t.Fatalf("the tree was made again while typing: allocations %v", allocs)
	}
}
