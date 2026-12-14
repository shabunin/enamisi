package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"charm-ide/internal/editor"
	"charm-ide/internal/ui"
)

// Workspaces are layouts of their own: each has its windows, with their files and cursors,
// and its panes. The files that are open are the same in all of them.
func TestWorkspaces(t *testing.T) {
	text := strings.Repeat("a line of the text\n", 40)
	app, root := fileProject(t, map[string]string{"a.txt": text, "b.txt": text, "c.txt": text}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	app.RenderFrame()
	if strings.Contains(StripANSI(app.renderHeaderBar()), " 1 ") && len(app.workspaces) != 0 {
		t.Fatal("one workspace is shown in the header")
	}

	// The first: a.txt at line 10, and no sidebar.
	app.ActiveBuffer().Cursor = editor.Pos{Line: 9}
	app.executeExCommand("sidebar")
	sidebar := app.SidebarVisible

	// The second is made by going to it: the default layout, on the same file.
	app.executeExCommand("ws 2")
	if app.workspaceCount() != 2 || app.wsIdx != 1 || app.ActiveFile != at("a.txt") || len(app.allWindows()) != 1 {
		t.Fatalf("a new workspace: %d of them, shown %d, file %q, %d windows: %s", app.workspaceCount(), app.wsIdx, app.ActiveFile, len(app.allWindows()), app.StatusMsg)
	}
	app.executeExCommand("e b.txt")
	app.executeExCommand("vsplit c.txt")
	app.ActiveBuffer().Cursor = editor.Pos{Line: 20}
	app.executeExCommand("ws name code")
	if len(app.allWindows()) != 2 || app.ActiveFile != at("c.txt") {
		t.Fatalf("the second workspace: %d windows on %q", len(app.allWindows()), app.ActiveFile)
	}
	app.RenderFrame()
	if head := StripANSI(app.renderHeaderBar()); !strings.Contains(head, " 1  2:code ") {
		t.Fatalf("the header does not show the workspaces: %q", head)
	}

	// Back to the first: its one window, its file, its cursor, its panes.
	app.executeExCommand("ws 1")
	if app.wsIdx != 0 || len(app.allWindows()) != 1 || app.ActiveFile != at("a.txt") || app.ActiveBuffer().Cursor.Line != 9 || app.SidebarVisible != sidebar {
		t.Fatalf("the first workspace: shown %d, %d windows, %q line %d, sidebar %v", app.wsIdx, len(app.allWindows()), app.ActiveFile, app.ActiveBuffer().Cursor.Line, app.SidebarVisible)
	}
	// And to the second, by its name, by the key of the window mode, and by a click.
	app.executeExCommand("ws code")
	if app.wsIdx != 1 || len(app.allWindows()) != 2 || app.ActiveFile != at("c.txt") || app.ActiveBuffer().Cursor.Line != 20 {
		t.Fatalf("the second workspace again: shown %d, %d windows, %q line %d", app.wsIdx, len(app.allWindows()), app.ActiveFile, app.ActiveBuffer().Cursor.Line)
	}
	app.EnterWindowMode()
	app.HandleKey("1")
	if app.wsIdx != 0 {
		t.Fatalf("1 in the window mode shows workspace %d", app.wsIdx+1)
	}
	app.HandleKey("\t") // the one shown before
	if app.wsIdx != 1 {
		t.Fatalf("Tab in the window mode shows workspace %d", app.wsIdx+1)
	}
	app.HandleKey("\x1b")
	col, row := cellOf(t, app, " 1 ")
	app.HandleMouse("click", col+1, row, false)
	app.HandleMouse("release", col+1, row, false)
	if app.wsIdx != 0 {
		t.Fatalf("a click on the 1 of the header shows workspace %d", app.wsIdx+1)
	}

	// A file that is renamed or closed is so in the windows of the workspace that is not shown.
	app.executeExCommand("mv c.txt d.txt")
	app.HandleKey("\x1b")
	app.executeExCommand("ws 2")
	if app.ActiveFile != at("d.txt") || app.ActiveBuffer() == nil || app.ActiveBuffer().Cursor.Line != 20 {
		t.Fatalf("a file renamed while its workspace was not shown: %q", app.ActiveFile)
	}
	for _, w := range app.allWindows() {
		if w.FilePath == at("c.txt") {
			t.Fatal("a window still shows the file by its old name")
		}
	}

	// A third, next and prev, and closing: the files stay open.
	app.executeExCommand("ws new term")
	if app.workspaceCount() != 3 || app.wsIdx != 2 {
		t.Fatalf(":ws new: %d workspaces, shown %d", app.workspaceCount(), app.wsIdx+1)
	}
	app.executeExCommand("ws next")
	if app.wsIdx != 0 {
		t.Fatalf(":ws next from the last shows %d", app.wsIdx+1)
	}
	app.executeExCommand("ws prev")
	if app.wsIdx != 2 {
		t.Fatalf(":ws prev from the first shows %d", app.wsIdx+1)
	}
	tabs := len(app.OpenTabs)
	app.executeExCommand("ws close")
	if app.workspaceCount() != 2 || app.wsIdx != 0 || len(app.OpenTabs) != tabs {
		t.Fatalf(":ws close: %d workspaces, shown %d, %d tabs of %d: %s", app.workspaceCount(), app.wsIdx+1, len(app.OpenTabs), tabs, app.StatusMsg)
	}
	app.executeExCommand("ws 2")
	app.executeExCommand("ws close")
	app.executeExCommand("ws close")
	if app.workspaceCount() != 1 || !strings.Contains(app.StatusMsg, "only workspace") {
		t.Fatalf("the only workspace: %d, %s", app.workspaceCount(), app.StatusMsg)
	}
	if app.ActiveFile != at("a.txt") || app.ActiveBuffer().Cursor.Line != 9 {
		t.Fatalf("what is left: %q line %d", app.ActiveFile, app.ActiveBuffer().Cursor.Line)
	}
	app.RenderFrame()
}

// A window is sent to another workspace, which may be made for it, and the one that is shown
// stays shown.
func TestWindowIsMovedToAnotherWorkspace(t *testing.T) {
	text := strings.Repeat("a line of the text\n", 40)
	app, root := fileProject(t, map[string]string{"a.txt": text, "b.txt": text, "c.txt": text}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	files := func() string {
		var out []string
		for _, w := range app.allWindows() {
			out = append(out, filepath.Base(w.FilePath))
		}
		return strings.Join(out, " ")
	}
	app.executeExCommand("vsplit b.txt")
	app.ActiveBuffer().Cursor = editor.Pos{Line: 30}
	if files() != "a.txt b.txt" {
		t.Fatalf("the windows at the start: %s", files())
	}

	// To a workspace that is made for it.
	app.executeExCommand("ws move 2")
	if app.wsIdx != 0 || app.workspaceCount() != 2 || files() != "a.txt" || app.ActiveFile != at("a.txt") {
		t.Fatalf("after the move: shown %d of %d, windows %q, file %q: %s", app.wsIdx+1, app.workspaceCount(), files(), app.ActiveFile, app.StatusMsg)
	}
	if !strings.Contains(app.StatusMsg, "Moved b.txt to workspace 2") {
		t.Fatalf("the status: %s", app.StatusMsg)
	}
	app.executeExCommand("ws 2")
	if files() != "b.txt" || app.ActiveFile != at("b.txt") || app.ActiveBuffer().Cursor.Line != 30 {
		t.Fatalf("the workspace made for the window: %q, %q line %d", files(), app.ActiveFile, app.ActiveBuffer().Cursor.Line)
	}

	// To one that is there, with the keys of the window mode: beside its window.
	app.executeExCommand("ws 1")
	app.executeExCommand("vsplit c.txt")
	app.ActiveBuffer().Cursor = editor.Pos{Line: 5}
	app.EnterWindowMode()
	app.HandleKey("M")
	app.HandleKey("2")
	app.HandleKey("\x1b")
	if app.wsIdx != 0 || files() != "a.txt" {
		t.Fatalf("after M2: shown %d, windows %q: %s", app.wsIdx+1, files(), app.StatusMsg)
	}
	app.executeExCommand("ws last")
	if app.wsIdx != 1 || files() != "b.txt c.txt" || app.ActiveFile != at("c.txt") || app.ActiveBuffer().Cursor.Line != 5 {
		t.Fatalf("the workspace that the window was sent to: shown %d, %q, %q line %d", app.wsIdx+1, files(), app.ActiveFile, app.ActiveBuffer().Cursor.Line)
	}
	app.RenderFrame()

	// What is not moved: a panel, and a window to where it is.
	app.executeExCommand("ws move 2")
	if !strings.Contains(app.StatusMsg, "It is in workspace 2") {
		t.Fatalf("a move to the same workspace: %s", app.StatusMsg)
	}
	app.FocusPanel("explorer")
	app.executeExCommand("ws move 1")
	if !strings.Contains(app.StatusMsg, "Only an editor window") || files() != "b.txt c.txt" {
		t.Fatalf("a move of a panel: %s", app.StatusMsg)
	}

	// The last window of a workspace may go: the workspace is left with its panels.
	app.executeExCommand("ws 1")
	app.FocusPanel("editor")
	app.executeExCommand("ws move 2")
	if files() != "" || app.wsIdx != 0 {
		t.Fatalf("the last window: %q, shown %d: %s", files(), app.wsIdx+1, app.StatusMsg)
	}
	app.RenderFrame()
	app.executeExCommand("ws 2")
	if len(app.allWindows()) != 3 {
		t.Fatalf("three windows in the second: %q", files())
	}
	app.RenderFrame()
}

// The window that is left when another is closed shows its own file, at its own place.
func TestClosedWindowLeavesTheOtherAsItWas(t *testing.T) {
	text := strings.Repeat("a line of the text\n", 40)
	app, root := fileProject(t, map[string]string{"a.txt": text, "b.txt": text}, "a.txt")
	app.ActiveBuffer().Cursor = editor.Pos{Line: 7}
	app.executeExCommand("vsplit b.txt")
	app.ActiveBuffer().Cursor = editor.Pos{Line: 20}
	app.executeExCommand("wclose")
	wins := app.allWindows()
	if len(wins) != 1 || wins[0].FilePath != filepath.Join(root, "a.txt") || app.ActiveFile != wins[0].FilePath || app.ActiveBuffer().Cursor.Line != 7 {
		t.Fatalf("the window that is left: %d of them, %q, active %q, line %d", len(wins), wins[0].FilePath, app.ActiveFile, app.ActiveBuffer().Cursor.Line)
	}
	// Two windows on one file: the one that is left keeps its own place in it.
	app.executeExCommand("vsplit")
	app.ActiveBuffer().Cursor = editor.Pos{Line: 33}
	app.executeExCommand("wclose")
	if app.ActiveBuffer().Cursor.Line != 7 {
		t.Fatalf("the window that is left of two on one file is at line %d", app.ActiveBuffer().Cursor.Line+1)
	}
}

// The layout is written into the project and taken up again: the workspaces, how their
// panes are tiled, the files of their windows and the places in them.
func TestLayoutIsSavedInTheProject(t *testing.T) {
	text := strings.Repeat("a line of the text\n", 40)
	app, root := fileProject(t, map[string]string{"a.txt": text, "b.txt": text, "sub/c.txt": text}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	shape := func(a *App) string {
		var b strings.Builder
		for i := range a.workspaceCount() {
			a.executeExCommand("ws " + string(rune('1'+i)))
			a.RenderFrame()
			b.WriteString(a.workspaceLabel(i) + ":")
			for _, n := range a.WM.Leaves() {
				b.WriteString(" " + n.Pane.Kind)
				if w := a.findWindowByPaneID(n.Pane.ID); w != nil {
					b.WriteString("=" + strings.TrimPrefix(w.FilePath, a.ProjectRoot+"/") + "@" + string(rune('0'+w.Cursor.Line/10)) + string(rune('0'+w.Cursor.Line%10)))
				}
				if a.WM.IsFloating(n) {
					b.WriteString("(floating)")
				}
			}
			b.WriteString(" | " + n2s(a.WM.Root) + "\n")
		}
		return b.String()
	}
	app.executeExCommand("ws load")
	if !strings.Contains(app.StatusMsg, "No layout is saved") {
		t.Fatalf(":ws load with nothing saved: %s", app.StatusMsg)
	}

	// Workspace 1: a.txt beside b.txt, at lines 10 and 20. Workspace 2 "wide": c.txt alone,
	// with no sidebar, and the bottom panel floating.
	app.ActiveBuffer().Cursor = editor.Pos{Line: 9}
	app.executeExCommand("vsplit b.txt")
	app.ActiveBuffer().Cursor = editor.Pos{Line: 19}
	app.executeExCommand("ws new wide")
	app.executeExCommand("e sub/c.txt")
	app.ActiveBuffer().Cursor = editor.Pos{Line: 30}
	app.executeExCommand("sidebar")
	app.FocusPanel("bottom")
	app.executeExCommand("wm float")
	app.FocusPanel("editor")
	app.executeExCommand("ws 1")
	was := shape(app)
	app.executeExCommand("ws 1")
	app.executeExCommand("ws save")
	if !strings.Contains(app.StatusMsg, "Layout saved in .charm-ide-layout.json (2 workspaces)") || !app.FS.Exists(at(layoutFile)) {
		t.Fatalf(":ws save: %s", app.StatusMsg)
	}
	if raw, _ := app.FS.ReadFile(at(layoutFile)); strings.Contains(raw, root) || !strings.Contains(raw, `"file": "sub/c.txt"`) {
		t.Fatalf("the files are not named from the project:\n%s", raw)
	}

	// Changed, and taken up again by :ws load.
	app.executeExCommand("only")
	app.executeExCommand("ws 2")
	app.executeExCommand("ws close")
	app.executeExCommand("ws load")
	if got := shape(app); got != was {
		t.Fatalf("after :ws load:\n%s\nwas:\n%s", got, was)
	}

	// Another editor on the project opens with it; started on a file, it shows that file
	// in the window that is worked in.
	fresh := NewApp(app.FS, 110, 34, OutputCallbacks{Write: func(string) {}}, root)
	t.Cleanup(fresh.CloseTerminals)
	if got := shape(fresh); got != was {
		t.Fatalf("a fresh editor:\n%s\nwas:\n%s", got, was)
	}
	named := NewProjectApp(app.FS, 110, 34, OutputCallbacks{Write: func(string) {}}, root, at("sub/c.txt"))
	t.Cleanup(named.CloseTerminals)
	if named.workspaceCount() != 2 || named.ActiveFile != at("sub/c.txt") || len(named.allWindows()) != 2 {
		t.Fatalf("an editor started on a file: %d workspaces, %q, %d windows", named.workspaceCount(), named.ActiveFile, len(named.allWindows()))
	}

	// A file of the layout that is gone, and a layout that is of no use.
	if err := app.FS.Remove(at("b.txt")); err != nil {
		t.Fatal(err)
	}
	gone := NewApp(app.FS, 110, 34, OutputCallbacks{Write: func(string) {}}, root)
	t.Cleanup(gone.CloseTerminals)
	gone.RenderFrame()
	if gone.workspaceCount() != 2 || len(gone.allWindows()) != 2 {
		t.Fatalf("with a file gone: %d workspaces, %d windows: %s", gone.workspaceCount(), len(gone.allWindows()), gone.StatusMsg)
	}
	for _, w := range gone.allWindows() {
		if w.FilePath == at("b.txt") {
			t.Fatal("a window shows a file that is gone")
		}
	}
	if err := app.FS.WriteFile(at(layoutFile), `{"version": 1, "workspaces": [{"tree": {"nodes": [{"pane": "nonsense"}]}}]}`); err != nil {
		t.Fatal(err)
	}
	before := shape(app)
	app.executeExCommand("ws load")
	if !strings.Contains(app.StatusMsg, "is not taken up") || shape(app) != before {
		t.Fatalf("a layout of no use: %s", app.StatusMsg)
	}
	app.executeExCommand("ws forget")
	if app.FS.Exists(at(layoutFile)) {
		t.Fatalf(":ws forget: %s", app.StatusMsg)
	}
}

func TestMoveWindowPreservesCursorAndStdlibExecutes(t *testing.T) {
	long := strings.Repeat("line\n", 120)
	app, root := fileProject(t, map[string]string{"a.txt": long, "b.txt": "beta\n"}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	app.OpenFile(at("a.txt"))
	app.SplitWindow(SplitVertical, "")
	// Win 1 stays at line 5; Win 2 (active) moves to line 80.
	app.ActiveBuffer().Cursor.Line = 80
	app.ActiveBuffer().ScrollTop = 60
	app.syncActiveWindowFromBuffer()

	app.MoveWindowToWorkspace(1) // creates workspace 2
	app.SwitchWorkspace(1)
	if got := app.ActiveBuffer().Cursor.Line; got != 80 {
		t.Fatalf("MoveWindowToWorkspace(new) lost cursor: got line %d, want 80", got)
	}

	// :stdlib palette item must open its file.
	app.executePaletteItem(PaletteItem{ID: "stdlib:fmt", FilePath: at("b.txt")})
	if app.ActiveFile != at("b.txt") {
		t.Fatalf("stdlib palette item did not open file: active=%q", app.ActiveFile)
	}

	// ForgetLayout must not panic with nil FS.
	empty := &App{}
	empty.ForgetLayout()
}

// n2s tells how a tree is tiled: the layouts of its containers and the shares of what is in them.
func n2s(n *ui.WMNode) string {
	if n.Leaf() {
		return n.Pane.Kind
	}
	parts := make([]string, 0, len(n.Nodes))
	for _, c := range n.Nodes {
		parts = append(parts, fmt.Sprintf("%.0f%%%s", c.Percent*100, n2s(c)))
	}
	return n.Layout.String() + "[" + strings.Join(parts, " ") + "]"
}
