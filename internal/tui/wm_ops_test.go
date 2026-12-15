package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/ui"
)

// treeShape writes a layout as layout[children], with panes by their IDs.
func treeShape(n *ui.WMNode) string {
	if n.Leaf() {
		return n.Pane.ID
	}
	var parts []string
	for _, c := range n.Nodes {
		parts = append(parts, treeShape(c))
	}
	return n.Layout.String() + "[" + strings.Join(parts, " ") + "]"
}

// threeFiles is an editor with a.txt, b.txt and c.txt open as tabs of one group.
func threeFiles(t *testing.T) (*App, func(string) string) {
	app, root := fileProject(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	app.RenderFrame()
	app.OpenFile(at("b.txt"))
	app.OpenFile(at("c.txt"))
	app.RenderFrame()
	return app, at
}

func (a *App) paneOfFile(fp string) *ui.WMNode {
	for _, w := range a.allWindows() {
		if w.FilePath == fp {
			return a.WM.FindByPaneID(editorPaneID(w.ID))
		}
	}
	return nil
}

func TestATabFloatsAndComesBackToItsPlace(t *testing.T) {
	app, at := threeFiles(t)
	was := treeShape(app.WM.Root)
	app.OpenFile(at("b.txt"))
	app.HandleKey(" ")
	app.HandleKey("w")
	app.HandleKey("f")
	app.HandleKey("\x1b")
	app.RenderFrame()
	if !app.WM.IsFloating(app.paneOfFile(at("b.txt"))) {
		t.Fatal("b.txt does not float")
	}
	app.FocusPanel("terminal") // what is worked in meanwhile does not matter
	app.OpenFile(at("b.txt"))
	app.HandleKey(" ")
	app.HandleKey("w")
	app.HandleKey("f")
	app.HandleKey("\x1b")
	app.RenderFrame()
	if got := treeShape(app.WM.Root); got != was {
		t.Fatalf("b.txt came back elsewhere:\n%s\nwas:\n%s", got, was)
	}
}

func TestMinimizedPanelsComeBackWhereTheyWere(t *testing.T) {
	app, _ := threeFiles(t)
	was := treeShape(app.WM.Root)

	// The ▁ of the box of the tools minimizes the whole group.
	hb, ok := app.hitboxOf("wm-min", app.BottomTab)
	if !ok {
		t.Fatal("the tools have no button to minimize")
	}
	app.HandleMouse("click", hb.ColStart, hb.Row, false)
	app.RenderFrame()
	if len(app.panesOf(bottomTabOrder)) != 0 || app.BottomVisible || len(app.WM.Minimized) != 1 {
		t.Fatalf("the tools are not minimized: %s", treeShape(app.WM.Root))
	}
	if !strings.Contains(StripANSI(app.RenderFrame()), "▁ ") {
		t.Fatal("the header does not show what is minimized")
	}
	// Opening a tool brings the group back, not a new one.
	app.HandleKey(" ")
	app.HandleKey("l")
	app.HandleKey("p")
	app.RenderFrame()
	if got := treeShape(app.WM.Root); got != was {
		t.Fatalf("Space l p:\n%s\nwas:\n%s", got, was)
	}
	if !app.WM.FindByPaneID("problems").Visible || app.Focus != "bottom" {
		t.Fatal("Problems is not shown in front of its group")
	}

	// Minimized again, a click in the header restores it.
	app.WMMinimizeBox("problems")
	app.RenderFrame()
	chip, ok := app.hitboxOf("wm-restore", fmt.Sprint(app.WM.Minimized[0].ID))
	if !ok {
		t.Fatal("no chip of the tools in the header")
	}
	app.HandleMouse("click", chip.ColStart, chip.Row, false)
	app.RenderFrame()
	if got := treeShape(app.WM.Root); got != was || len(app.WM.Minimized) != 0 {
		t.Fatalf("restored from the header:\n%s\nwas:\n%s", got, was)
	}
}

func TestAMinimizedFileComesBackWhenItIsOpened(t *testing.T) {
	app, at := threeFiles(t)
	was := treeShape(app.WM.Root)
	app.OpenFile(at("b.txt"))
	app.HandleKey(" ")
	app.HandleKey("w")
	app.HandleKey("i")
	app.HandleKey("\x1b")
	app.RenderFrame()
	if app.paneOfFile(at("b.txt")) != nil || filepath.Base(app.ActiveFile) == "b.txt" {
		t.Fatalf("b.txt is not minimized: %s, worked in %s", treeShape(app.WM.Root), app.ActiveFile)
	}
	app.OpenFile(at("b.txt"))
	app.RenderFrame()
	if got := treeShape(app.WM.Root); got != was || filepath.Base(app.ActiveFile) != "b.txt" {
		t.Fatalf("b.txt opened again:\n%s\nwas:\n%s", got, was)
	}

	// a chooses the group above the pane: i minimizes all of it.
	app.HandleKey(" ")
	app.HandleKey("w")
	app.HandleKey("a")
	app.HandleKey("i")
	app.HandleKey("\x1b")
	app.RenderFrame()
	if len(app.WM.FindByKind("editor")) != 0 || len(app.minimizedWindows()) != 3 {
		t.Fatalf("the group of editors is not minimized whole: %s", treeShape(app.WM.Root))
	}
	app.HandleKey(" ")
	app.HandleKey("w")
	app.HandleKey("u")
	app.HandleKey("\x1b")
	app.RenderFrame()
	if got := treeShape(app.WM.Root); got != was {
		t.Fatalf("u restored:\n%s\nwas:\n%s", got, was)
	}
}

// drag drags the mouse from one cell to another, with the button held.
func drag(app *App, fromCol, fromRow, toCol, toRow int) {
	app.HandleMouse("click", fromCol, fromRow, false)
	app.HandleMouse("drag", (fromCol+toCol)/2, (fromRow+toRow)/2, false)
	app.HandleMouse("drag", toCol, toRow, false)
	app.RenderFrame()
	app.HandleMouse("release", toCol, toRow, false)
	app.RenderFrame()
}

func TestPanesAreMovedByDraggingTheirTabs(t *testing.T) {
	app, at := threeFiles(t)

	// The tab of Output, dropped in the middle of the editor: a tab of the editors.
	tab, ok := app.hitboxOf("wm-focus", "output")
	if !ok {
		t.Fatal("no tab of Output")
	}
	ed := app.paneOfFile(at("c.txt")).Rect
	app.HandleMouse("click", tab.ColStart, tab.Row, false)
	app.HandleMouse("drag", ed.X+ed.W/2, ed.Y+ed.H/2, false)
	frame := StripANSI(app.RenderFrame())
	if !strings.Contains(frame, "as a tab") {
		t.Errorf("the place where it goes is not shown:\n%s", frame)
	}
	app.HandleMouse("release", ed.X+ed.W/2, ed.Y+ed.H/2, false)
	app.RenderFrame()
	out := app.WM.FindByPaneID("output")
	if out.Parent != app.paneOfFile(at("a.txt")).Parent || app.BottomTab != "output" || app.Focus != "bottom" {
		t.Fatalf("Output is not a tab of the editors: %s", treeShape(app.WM.Root))
	}

	// The tab of a.txt, dropped at the right edge of the tools: beside them.
	app.RenderFrame()
	tab, _ = app.hitboxOf("wm-focus", app.paneOfFile(at("a.txt")).Pane.ID)
	tools := app.WM.FindByPaneID("terminal").Rect
	drag(app, tab.ColStart, tab.Row, tools.X+tools.W-2, tools.Y+tools.H/2)
	a := app.paneOfFile(at("a.txt"))
	if a.Parent.Layout != ui.WMLayoutSplitH || a.Rect.X <= tools.X || a.Rect.Y < tools.Y {
		t.Fatalf("a.txt is not at the right of the tools: %s", treeShape(app.WM.Root))
	}

	// A click without a move moves nothing.
	was := treeShape(app.WM.Root)
	tab, _ = app.hitboxOf("wm-focus", "terminal")
	app.HandleMouse("click", tab.ColStart, tab.Row, false)
	app.HandleMouse("release", tab.ColStart, tab.Row, false)
	if got := treeShape(app.WM.Root); got != was {
		t.Fatalf("a click moved a pane:\n%s\nwas:\n%s", got, was)
	}
}

func TestMarkedWindowsAreUnited(t *testing.T) {
	app, at := threeFiles(t)
	// Alt+click on the title of the tools and on a tab of the editors marks them.
	tab, _ := app.hitboxOf("wm-focus", "terminal")
	app.HandleMouse("click", tab.ColStart, tab.Row, true) // Shift+click is the terminal's own
	app.HandleMouse("release", tab.ColStart, tab.Row, false)
	if len(app.wmMarked) != 0 {
		t.Fatal("Shift+click marked a window")
	}
	app.FocusPanel("editor") // the click focused the Terminal, which takes the keys
	app.RenderFrame()
	app.HandleMouse("alt-click", tab.ColStart, tab.Row, false)
	app.RenderFrame()
	tab, _ = app.hitboxOf("wm-focus", app.paneOfFile(at("b.txt")).Pane.ID)
	app.HandleMouse("alt-click", tab.ColStart, tab.Row, false)
	if len(app.wmMarked) != 2 || !strings.Contains(StripANSI(app.RenderFrame()), "◉") {
		t.Fatalf("%d marked", len(app.wmMarked))
	}
	app.HandleKey(" ")
	app.HandleKey("w")
	app.HandleKey("g")
	app.HandleKey("\x1b")
	app.RenderFrame()
	b, term := app.paneOfFile(at("b.txt")), app.WM.FindByPaneID("terminal")
	if b.Parent != term.Parent || b.Parent.Layout != ui.WMLayoutTabbed || len(b.Parent.Nodes) != 2 || len(app.wmMarked) != 0 {
		t.Fatalf("not united in a new container: %s", treeShape(app.WM.Root))
	}
	// The new container is where b.txt was, the first of them: in the group of editors.
	if b.Parent.Parent != app.paneOfFile(at("a.txt")).Parent {
		t.Fatalf("the new container is not where b.txt was: %s", treeShape(app.WM.Root))
	}
	// Its layout is changed as any other.
	app.executeExCommand("wm layout splith")
	if b.Parent.Layout != ui.WMLayoutSplitH {
		t.Fatalf("the layout of the new container: %v", b.Parent.Layout)
	}
}

// fileShape is treeShape with the files of editor windows in place of their IDs, which are
// given anew when a layout is loaded.
func fileShape(app *App) string {
	var walk func(n *ui.WMNode) string
	walk = func(n *ui.WMNode) string {
		if n.Leaf() {
			if w := app.findWindowByPaneID(n.Pane.ID); w != nil {
				return filepath.Base(w.FilePath)
			}
			return n.Pane.ID
		}
		var parts []string
		for _, c := range n.Nodes {
			parts = append(parts, walk(c))
		}
		return n.Layout.String() + "[" + strings.Join(parts, " ") + "]"
	}
	return walk(app.WM.Root)
}

func TestMinimizedWindowsAreSavedInTheLayout(t *testing.T) {
	app, at := threeFiles(t)
	root := filepath.Dir(at("a.txt"))
	// c.txt floating, then minimized with the tools and b.txt.
	c := app.paneOfFile(at("c.txt"))
	app.WM.SetFloating(c, true)
	rect := c.Parent.FloatRect
	whole := fileShape(app)
	app.WMMinimizeBox("terminal")
	app.WMMinimize(app.paneOfFile(at("b.txt")))
	app.WMMinimize(c)
	app.RenderFrame()
	shown := fileShape(app)

	app.executeExCommand("ws save")
	if got := fileShape(app); got != shown || len(app.WM.Minimized) != 3 {
		t.Fatalf("saving changed the layout:\n%s\nwas:\n%s", got, shown)
	}
	raw, _ := app.FS.ReadFile(filepath.Join(root, layoutFile))
	if strings.Count(raw, `"minimized": true`) != 3 {
		t.Fatalf("the file does not say what is minimized:\n%s", raw)
	}

	fresh := NewApp(app.FS, 120, 40, OutputCallbacks{Write: func(string) {}}, root)
	t.Cleanup(fresh.CloseTerminals)
	fresh.RenderFrame()
	if got := fileShape(fresh); got != shown || len(fresh.WM.Minimized) != 3 {
		t.Fatalf("loaded:\n%s\nwas:\n%s (%d minimized)", got, shown, len(fresh.WM.Minimized))
	}
	if fresh.BottomVisible || len(fresh.panesOf(bottomTabOrder)) != 0 {
		t.Fatal("the minimized tools came back by themselves")
	}
	// Restored, each goes where it was.
	for len(fresh.WM.Minimized) > 0 {
		fresh.WMRestore(0)
	}
	fresh.RenderFrame()
	got := fileShape(fresh)
	if got != whole {
		t.Fatalf("restored after loading:\n%s\nwas:\n%s", got, whole)
	}
	var cw *ui.WMNode
	for _, w := range fresh.EditorWins {
		if filepath.Base(w.FilePath) == "c.txt" {
			cw = fresh.WM.FindByPaneID(editorPaneID(w.ID))
		}
	}
	if cw == nil || !fresh.WM.IsFloating(cw) || cw.Parent.FloatRect != rect {
		t.Fatalf("c.txt does not float where it did: %v", cw)
	}
}
