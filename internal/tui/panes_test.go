package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"charm-ide/internal/ui"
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
	if ed == nil || ed.Parent.Layout == ui.WMLayoutTabbed || !ed.Visible || ed.Rect.Y >= app.WM.FindByPaneID("terminal").Rect.Y {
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
