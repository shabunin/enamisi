package ui

import (
	"math"
	"strings"
	"testing"
)

// shape writes a tree as layout[children], with panes by their IDs.
func shape(n *WMNode) string {
	if n.Leaf() {
		return n.Pane.ID
	}
	var parts []string
	for _, c := range n.Nodes {
		parts = append(parts, shape(c))
	}
	return n.Layout.String() + "[" + strings.Join(parts, " ") + "]"
}

func leafOf(t *WMTree, id string) *WMNode { return t.FindByPaneID(id) }

func pane(id string) WMPane { return WMPane{ID: id, Kind: id, Closable: true} }

// ideTree is the default layout: a sidebar group and a group of editors over a group of tools.
func ideTree() *WMTree {
	t := NewWMTree(Rect{X: 0, Y: 1, W: 120, H: 40})
	t.CompactTabs = true
	top := t.NewContainer(t.Root, WMLayoutSplitH, 0.64)
	side := t.NewContainer(top, WMLayoutTabbed, 0.22)
	t.AddLeafDirect(side, pane("project"), 1)
	t.AddLeafDirect(side, pane("git"), 1)
	eds := t.NewContainer(top, WMLayoutTabbed, 0.78)
	for _, id := range []string{"a", "b", "c"} {
		t.AddLeafDirect(eds, pane(id), 1)
	}
	tools := t.NewContainer(t.Root, WMLayoutTabbed, 0.36)
	t.AddLeafDirect(tools, pane("terminal"), 1)
	t.AddLeafDirect(tools, pane("output"), 1)
	t.Layout(t.Area)
	return t
}

func TestFloatingGoesBackExactlyWhereItWas(t *testing.T) {
	tree := ideTree()
	was := shape(tree.Root)
	for _, id := range []string{"a", "b", "c", "project", "output"} {
		n := leafOf(tree, id)
		tree.SetFloating(n, true)
		tree.Layout(tree.Area)
		if !tree.IsFloating(n) || strings.Contains(shape(tree.Root), " "+id+" ") {
			t.Fatalf("%s did not float: %s", id, shape(tree.Root))
		}
		tree.SetFloating(n, false)
		if got := shape(tree.Root); got != was {
			t.Fatalf("%s came back elsewhere:\n%s\nwas:\n%s", id, got, was)
		}
	}
	// Another pane focused meanwhile changes nothing of where it goes.
	b := leafOf(tree, "b")
	tree.SetFloating(b, true)
	tree.Focus(leafOf(tree, "output"))
	tree.SetFloating(b, false)
	if got := shape(tree.Root); got != was {
		t.Fatalf("b came back beside the focused pane:\n%s\nwas:\n%s", got, was)
	}
}

func TestFloatingTheLastOfAGroupBringsTheGroupBack(t *testing.T) {
	tree := NewWMTree(Rect{X: 0, Y: 1, W: 100, H: 30})
	g := tree.NewContainer(tree.Root, WMLayoutTabbed, 0.3)
	tree.AddLeafDirect(g, pane("x"), 1)
	tree.AddLeafDirect(tree.Root, pane("y"), 0.7)
	tree.Root.Layout = WMLayoutSplitH
	was := shape(tree.Root)
	x := leafOf(tree, "x")
	tree.SetFloating(x, true)
	if got := shape(tree.Root); got != "splith[y]" {
		t.Fatalf("floating: %s", got)
	}
	tree.SetFloating(x, false)
	if got := shape(tree.Root); got != was {
		t.Fatalf("x came back as %s, was %s", got, was)
	}
	if p := leafOf(tree, "x").Parent; math.Abs(p.Percent-0.3) > 1e-9 {
		t.Errorf("the group came back with a share of %v", p.Percent)
	}
}

func TestFloatingBesideANeighbourMovedUp(t *testing.T) {
	tree := NewWMTree(Rect{X: 0, Y: 1, W: 100, H: 30})
	tree.Root.Layout = WMLayoutSplitH
	tree.AddLeafDirect(tree.Root, pane("A"), 0.5)
	c := tree.NewContainer(tree.Root, WMLayoutSplitH, 0.5)
	tree.AddLeafDirect(c, pane("B"), 0.5)
	tree.AddLeafDirect(c, pane("X"), 0.5)
	x := leafOf(tree, "X")
	tree.SetFloating(x, true) // its split is made one with the workspace
	tree.SetFloating(x, false)
	got := shape(tree.Root)
	if !strings.HasSuffix(got, "B X]]") && !strings.HasSuffix(got, "B X]") {
		t.Fatalf("X is not back after B: %s", got)
	}
}

func TestMinimizeAndRestore(t *testing.T) {
	tree := ideTree()
	was := shape(tree.Root)
	tools := leafOf(tree, "terminal").Parent
	if !tree.Minimize(tools) {
		t.Fatal("the group of tools is not minimized")
	}
	tree.Layout(tree.Area)
	if leafOf(tree, "terminal") != nil || tree.MinimizedWith("output") != tools || tree.FindByID(tools.ID) != tools {
		t.Fatalf("minimized, the tools are still in the layout: %s", shape(tree.Root))
	}
	if tree.Root.Nodes[0].Rect.H < 30 {
		t.Errorf("the panes left do not take the room: %+v", tree.Root.Nodes[0].Rect)
	}
	tree.Restore(tools)
	if got := shape(tree.Root); got != was {
		t.Fatalf("restored elsewhere:\n%s\nwas:\n%s", got, was)
	}
	if len(tree.Minimized) != 0 || tree.Focused().Pane.ID != "terminal" {
		t.Fatalf("restored: %d minimized, focus %v", len(tree.Minimized), tree.Focused().Pane)
	}

	// Floating, it floats again where it was.
	b := leafOf(tree, "b")
	tree.SetFloating(b, true)
	rect := wmFloatOf(b).FloatRect
	tree.Minimize(b)
	tree.Restore(b)
	if f := wmFloatOf(b); f == nil || f.FloatRect != rect {
		t.Fatalf("b is not floating where it was: %v", f)
	}
}

func TestMoveToAGroupOrBesideAPane(t *testing.T) {
	tree := ideTree()
	out, a := leafOf(tree, "output"), leafOf(tree, "a")
	if !tree.MoveTo(out, a, WMZoneCenter) || out.Parent != a.Parent {
		t.Fatalf("output did not join the editors: %s", shape(tree.Root))
	}
	if !tree.MoveTo(out, leafOf(tree, "terminal"), WMZoneRight) {
		t.Fatal("output did not move beside the tools")
	}
	if got := shape(tree.Root); !strings.HasSuffix(got, "splith[tabbed[terminal] output]]") {
		t.Fatalf("output is not at the right of the group of tools: %s", got)
	}
	// Out of its own group, to its left.
	b := leafOf(tree, "b")
	if !tree.MoveTo(b, b, WMZoneLeft) || b.Parent == a.Parent {
		t.Fatalf("b did not leave its group: %s", shape(tree.Root))
	}
	if !strings.Contains(shape(tree.Root), "splith[tabbed[project git] b tabbed[a c]]") {
		t.Fatalf("b is not at the left of its group: %s", shape(tree.Root))
	}
	if tree.MoveTo(a, a, WMZoneCenter) || tree.MoveTo(tree.Root.Nodes[0], a, WMZoneLeft) {
		t.Fatal("a node moved into itself")
	}
	// Floating, it is tiled where it is dropped.
	tree.SetFloating(out, true)
	if !tree.MoveTo(out, a, WMZoneCenter) || tree.IsFloating(out) || out.Parent != a.Parent {
		t.Fatalf("a floating pane was not tiled into the group: %s", shape(tree.Root))
	}
}

func TestUniteMakesAContainerAboveThem(t *testing.T) {
	tree := ideTree()
	a, terminal, git := leafOf(tree, "a"), leafOf(tree, "terminal"), leafOf(tree, "git")
	c := tree.Unite([]*WMNode{terminal, a, git}, WMLayoutTabbed)
	if c == nil {
		t.Fatal("nothing was united")
	}
	if got := shape(c); got != "tabbed[git a terminal]" {
		t.Fatalf("the new container: %s", got)
	}
	// It took the place of the first of them: in the group of the sidebar.
	if c.Parent != leafOf(tree, "project").Parent {
		t.Fatalf("it is not where git was: %s", shape(tree.Root))
	}
	// A node and a pane inside it: the pane goes with it.
	tree2 := ideTree()
	tools := leafOf(tree2, "terminal").Parent
	if u := tree2.Unite([]*WMNode{tools, leafOf(tree2, "output"), leafOf(tree2, "b")}, WMLayoutSplitH); u == nil || shape(u) != "splith[b tabbed[terminal output]]" {
		t.Fatalf("united: %v in %s", u, shape(tree2.Root))
	}
	if tree2.Unite([]*WMNode{leafOf(tree2, "a")}, WMLayoutTabbed) != nil {
		t.Fatal("one node was united")
	}
}
