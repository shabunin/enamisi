package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/shabunin/enamisi/internal/ui"
)

// kindsIn are the kinds of the panes of a container, in order.
func kindsIn(n *ui.WMNode) []string {
	var out []string
	for _, c := range n.Nodes {
		if c.Leaf() {
			out = append(out, c.Pane.Kind)
		}
	}
	return out
}

func TestEveryPanelIsAPaneInATabbedGroup(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "text\n"}, "a.txt")
	app.RenderFrame()

	project, problems := app.WM.FindByPaneID("project"), app.WM.FindByPaneID("problems")
	if project == nil || problems == nil {
		t.Fatalf("the panels are not panes: %v", app.WM.Leaves())
	}
	if p := project.Parent; p.Layout != ui.WMLayoutTabbed || !slices.Equal(kindsIn(p), sideKinds) {
		t.Errorf("Project is in a %v group of %v", p.Layout, kindsIn(p))
	}
	if p := problems.Parent; p.Layout != ui.WMLayoutTabbed || !slices.Equal(kindsIn(p), bottomTabOrder) {
		t.Errorf("Problems is in a %v group of %v", p.Layout, kindsIn(p))
	}
	// The tabs are in the border of the pane in front: no row is lost to them.
	if len(app.WM.DecoratedContainers()) != 0 {
		t.Errorf("%d groups have a row of tabs of their own", len(app.WM.DecoratedContainers()))
	}
	term := app.WM.FindByPaneID("terminal")
	if !term.Visible || problems.Visible || term.Rect.Y != term.Parent.Rect.Y {
		t.Errorf("the tool in front is not shown as the whole group: terminal %+v, problems shown %v", term.Rect, problems.Visible)
	}
	for _, kind := range bottomTabOrder {
		if _, ok := app.hitboxOf("wm-focus", kind); !ok {
			t.Errorf("no tab of %s to click", kind)
		}
	}
}

func TestPanelsComeToTheFrontAndClose(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "text\n"}, "a.txt")
	app.RenderFrame()

	app.HandleKey(" ")
	app.HandleKey("l")
	app.HandleKey("p")
	app.RenderFrame()
	if !app.WM.FindByPaneID("problems").Visible || app.WM.FindByPaneID("terminal").Visible || app.Focus != "bottom" {
		t.Fatalf("Space l p does not bring Problems to the front: focus %q", app.Focus)
	}

	// A tool that is closed is closed alone, and stays closed: by its × too, while the editor
	// is worked in.
	app.FocusPanel("editor")
	if !app.WMClosePane("problems") {
		t.Fatal("Problems is not closed")
	}
	app.RenderFrame()
	if app.WM.FindByPaneID("problems") != nil {
		t.Fatal("Problems came back by itself")
	}
	if app.Focus != "editor" {
		t.Errorf("closing Problems took the focus from the editor to %q", app.Focus)
	}
	if !app.BottomVisible || app.WM.FindByPaneID("debugger") == nil {
		t.Fatalf("the other tools went with Problems (bottom shown %v)", app.BottomVisible)
	}
	// Opening it again puts it back into its group.
	app.FocusPanel("problems")
	app.RenderFrame()
	n := app.WM.FindByPaneID("problems")
	if n == nil || n.Parent != app.WM.FindByPaneID("debugger").Parent || !n.Visible {
		t.Fatal("Problems is not opened again in the group of the tools")
	}

	// The last of the sidebar that is closed hides the sidebar.
	app.WMClosePane("project")
	app.WMClosePane("git")
	app.RenderFrame()
	if app.SidebarVisible || len(app.panesOf(sideKinds)) != 0 {
		t.Fatalf("the sidebar is shown with no panel: %v", app.SidebarVisible)
	}
	app.FocusPanel("git")
	app.RenderFrame()
	if g := app.WM.FindByPaneID("git"); g == nil || g.Parent.Layout != ui.WMLayoutTabbed || app.WM.FindByPaneID("project") == nil {
		t.Fatal("Git does not come back with its group")
	}
}

func TestTwoToolsAreShownAtOnce(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "text\n"}, "a.txt")
	app.RenderFrame()
	app.FocusPanel("output")
	app.RenderFrame()
	app.WMMoveDir("L") // out of the group, to the right
	app.FocusPanel("terminal")
	app.RenderFrame()
	out, term := app.WM.FindByPaneID("output"), app.WM.FindByPaneID("terminal")
	if !out.Visible || !term.Visible {
		t.Fatalf("Output shown %v, Terminal shown %v", out.Visible, term.Visible)
	}
	if out.Parent == term.Parent {
		t.Fatal("Output did not leave the group")
	}
	// Each draws itself, not the tool that is worked with.
	frame := StripANSI(app.RenderFrame())
	if _, ok := app.hitboxOf("wm-close", "output"); !ok {
		t.Errorf("Output has no close button:\n%s", frame)
	}
}

func TestPanelsAreSavedAsPanes(t *testing.T) {
	app, root := fileProject(t, map[string]string{"a.txt": "text\n"}, "a.txt")
	app.RenderFrame()
	app.WMClosePane("debugger")
	app.executeExCommand("ws save")
	app.forgetWorkspaces()
	app.resetWMTree(filepath.Join(root, "a.txt"))
	if !app.LoadLayout(false) {
		t.Fatalf("the layout is not loaded: %s", app.StatusMsg)
	}
	app.RenderFrame()
	if app.WM.FindByPaneID("debugger") != nil || app.WM.FindByPaneID("profiler") == nil || app.WM.FindByPaneID("git") == nil {
		t.Fatalf("the panels saved are not those loaded: %v", app.WM.Leaves())
	}
	if !app.WM.CompactTabs {
		t.Error("a loaded layout draws its tabs in rows of their own")
	}
}

func TestLayoutOfBeforeLoadsAsGroups(t *testing.T) {
	app, root := fileProject(t, map[string]string{"a.txt": "text\n"}, "a.txt")
	app.RenderFrame()
	old := savedLayout{Version: 1, BottomTab: "output", Workspaces: []savedWorkspace{{
		Sidebar: true, Bottom: true,
		Tree: savedNode{Layout: "splitv", Nodes: []savedNode{
			{Layout: "splith", Percent: 0.64, Nodes: []savedNode{
				{Pane: "sidebar", Percent: 0.22},
				{Pane: "editor", File: "a.txt", Percent: 0.78, Focused: true},
			}},
			{Pane: "bottom", Percent: 0.36},
		}},
	}}}
	data, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(root, layoutFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if !app.LoadLayout(false) {
		t.Fatalf("the layout is not loaded: %s", app.StatusMsg)
	}
	app.RenderFrame()
	if p := app.WM.FindByPaneID("git"); p == nil || !slices.Equal(kindsIn(p.Parent), sideKinds) {
		t.Fatal("the sidebar of before is not the group of Project and Git")
	}
	out := app.WM.FindByPaneID("output")
	if out == nil || !slices.Equal(kindsIn(out.Parent), bottomTabOrder) || !out.Visible {
		t.Fatal("the bottom panel of before is not the group of the tools, with Output in front")
	}
	if app.Focus != "editor" {
		t.Errorf("focus %q", app.Focus)
	}
}

func TestToolsOpenInAnEmptyWorkspace(t *testing.T) {
	app, root := fileProject(t, map[string]string{"a.txt": "text\n"}, "a.txt")
	app.RenderFrame()
	app.executeExCommand("ws new")
	app.FocusPanel("terminal")
	app.RenderFrame()
	if app.WM.FindByPaneID("terminal") == nil || app.WM.FindByPaneID("project") != nil {
		t.Fatal("opening Terminal in an empty workspace does not open the tools alone")
	}
	app.OpenEditorWindow(filepath.Join(root, "a.txt"))
	app.RenderFrame()
	ed := app.WM.FindByPaneID(editorPaneID(app.ActiveWinID))
	if term := app.WM.FindByPaneID("terminal"); ed == nil || groupOf(ed) == groupOf(term) || !ed.Visible || ed.Rect.Y >= term.Rect.Y {
		t.Fatal("the editor is not opened above the tools, out of their group")
	}
}

// hitboxOf is the place that is clicked for kind and payload in the last frame.
func (a *App) hitboxOf(kind, payload string) (Hitbox, bool) {
	for _, hb := range a.Hitboxes {
		if hb.Kind == kind && hb.Payload == payload {
			return hb, true
		}
	}
	return Hitbox{}, false
}

// editorFiles are the files of the editor panes of a group, in the order of their tabs.
func editorFiles(app *App, group *ui.WMNode) []string {
	var out []string
	for _, c := range group.Nodes {
		if w := app.findWindowByPaneID(c.Pane.ID); c.Leaf() && w != nil {
			out = append(out, filepath.Base(w.FilePath))
		}
	}
	return out
}

func TestEveryFileHasAPaneAsATab(t *testing.T) {
	app, root := fileProject(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	app.RenderFrame()
	app.OpenFile(at("b.txt"))
	app.OpenFile(at("c.txt"))
	app.RenderFrame()
	group := app.WM.FindByPaneID(editorPaneID(app.ActiveWinID)).Parent
	if got := editorFiles(app, group); group.Layout != ui.WMLayoutTabbed || !slices.Equal(got, []string{"a.txt", "b.txt", "c.txt"}) {
		t.Fatalf("the files are not tabs of one group: %v %v", group.Layout, got)
	}
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if _, ok := app.hitboxOf("wm-focus", editorPaneID(app.windowShowing(at(name), app.activeWindow()).ID)); !ok {
			t.Errorf("no tab of %s to click", name)
		}
	}

	// A file that has a pane is shown in it: no other is opened.
	app.OpenFile(at("a.txt"))
	if app.WindowCount() != 3 || filepath.Base(app.ActiveFile) != "a.txt" {
		t.Fatalf("opening a.txt again: %d windows, %s", app.WindowCount(), app.ActiveFile)
	}
	app.RenderFrame()
	if !app.WM.FindByPaneID(editorPaneID(app.ActiveWinID)).Visible {
		t.Fatal("the pane of a.txt is not brought to the front")
	}

	// gt and gT go through the tabs; 3gt goes to the third.
	app.NextTab(1, false)
	if filepath.Base(app.ActiveFile) != "b.txt" {
		t.Fatalf("gt went to %s", app.ActiveFile)
	}
	app.PrevTab(1)
	app.PrevTab(1)
	if filepath.Base(app.ActiveFile) != "c.txt" {
		t.Fatalf("gT twice from b.txt went to %s", app.ActiveFile)
	}
	app.NextTab(2, true)
	if filepath.Base(app.ActiveFile) != "b.txt" {
		t.Fatalf("2gt went to %s", app.ActiveFile)
	}

	// A click on a tab shows its file.
	app.RenderFrame()
	hb, _ := app.hitboxOf("wm-focus", editorPaneID(app.windowShowing(at("c.txt"), app.activeWindow()).ID))
	app.HandleMouse("click", hb.ColStart, hb.Row, false)
	if filepath.Base(app.ActiveFile) != "c.txt" || app.Focus != "editor" {
		t.Fatalf("a click on the tab of c.txt shows %s, focus %q", app.ActiveFile, app.Focus)
	}
}

func TestClosingAPaneClosesItsFile(t *testing.T) {
	app, root := fileProject(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	app.RenderFrame()
	app.OpenFile(at("b.txt"))
	app.ActiveBuffer().InsertText("x")

	// Not with changes that are not saved...
	if app.closeEditorPane(app.ActiveWinID, false) || app.WindowCount() != 2 || app.Buffers[at("b.txt")] == nil {
		t.Fatalf("a pane with unsaved changes was closed: %s", app.StatusMsg)
	}
	// ...unless that is what is asked.
	app.executeExCommand("q!")
	app.RenderFrame()
	if app.WindowCount() != 1 || app.Buffers[at("b.txt")] != nil || slices.Contains(app.OpenTabs, at("b.txt")) {
		t.Fatalf(":q! left %d windows, open %v", app.WindowCount(), app.OpenTabs)
	}
	if filepath.Base(app.ActiveFile) != "a.txt" || app.ActiveBuffer() == nil {
		t.Fatalf("the file worked in after is %q", app.ActiveFile)
	}

	// A file that another pane shows stays open.
	app.SplitWindow(SplitVertical, "")
	app.CloseActiveWindow()
	if app.Buffers[at("a.txt")] == nil {
		t.Fatal("closing one of two panes of a file closed the file")
	}

	// :bd closes the panes of the file.
	app.OpenFile(at("b.txt"))
	app.executeExCommand("bd")
	app.RenderFrame()
	if app.WindowCount() != 1 || slices.Contains(app.OpenTabs, at("b.txt")) || filepath.Base(app.ActiveFile) != "a.txt" {
		t.Fatalf(":bd left %d windows, open %v, worked in %s", app.WindowCount(), app.OpenTabs, app.ActiveFile)
	}
}

func TestASplitIsAGroupOfItsOwn(t *testing.T) {
	app, root := fileProject(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n", "c.txt": "c\n"}, "a.txt")
	at := func(name string) string { return filepath.Join(root, name) }
	app.RenderFrame()
	app.OpenFile(at("b.txt"))
	first := app.WM.FindByPaneID(editorPaneID(app.ActiveWinID)).Parent
	app.SplitWindow(SplitVertical, "")
	app.OpenFile(at("c.txt"))
	app.RenderFrame()
	second := app.WM.FindByPaneID(editorPaneID(app.ActiveWinID)).Parent
	if second == first || second.Layout != ui.WMLayoutTabbed {
		t.Fatalf("the split is not a group of its own: %v", second.Layout)
	}
	if got := editorFiles(app, first); !slices.Equal(got, []string{"a.txt", "b.txt"}) {
		t.Errorf("the first group has %v", got)
	}
	if got := editorFiles(app, second); !slices.Equal(got, []string{"b.txt", "c.txt"}) {
		t.Errorf("the split has %v", got)
	}
	// Both groups are shown, side by side.
	if a, b := ui.DescendLeaf(first), ui.DescendLeaf(second); !a.Visible || !b.Visible || a.Rect.X == b.Rect.X {
		t.Error("the groups are not side by side")
	}
}
