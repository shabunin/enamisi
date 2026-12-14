package tui

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"charm-ide/internal/ui"
)

// Every panel is a pane of the tiling tree, as an editor window is: Project, Git, and the tools
// Problems, Debugger, Profiler, Tests, Terminal and Output. Each can be moved, split, floated,
// closed and maximized alone. By default they are in two tabbed groups, Project and Git on the
// left and the tools at the bottom, which draw their tabs in the border of the pane that is in
// front, as the sidebar and the bottom panel did.
//
// SidebarVisible and BottomVisible say whether the panels are wanted, and SidebarTab and
// BottomTab which of them is: syncWMLayout makes the tree so, adding a panel that is wanted
// and not there, into the group of its kind, and bringing it to the front of its group.

// sideKinds are the panels of the sidebar group, in the order of their tabs.
var sideKinds = []string{"project", "git"}

func isSideKind(kind string) bool { return slices.Contains(sideKinds, kind) }
func isToolKind(kind string) bool { return slices.Contains(bottomTabOrder, kind) }

// sideKindOf is the panel of a SidebarTab.
func sideKindOf(tab string) string {
	if tab == "git" {
		return "git"
	}
	return "project"
}

// newWMTree is a tree of the layout of a workspace, with its tabs in the borders of the panes.
func (a *App) newWMTree() *ui.WMTree {
	t := ui.NewWMTree(a.workspaceArea())
	t.CompactTabs = true
	return t
}

// panelPane is the pane of a panel.
func (a *App) panelPane(kind string) ui.WMPane {
	return ui.WMPane{ID: kind, Kind: kind, Title: a.panelTitle(kind), Closable: true}
}

// panelTitle is what the tab of a panel says.
func (a *App) panelTitle(kind string) string {
	switch kind {
	case "project":
		return "Project"
	case "git":
		if a.Git.Status.InRepo && len(a.Git.Status.Files) > 0 {
			return fmt.Sprintf("⎇ Git(%d)", len(a.Git.Status.Files))
		}
		return "⎇ Git"
	case "problems":
		return fmt.Sprintf("Problems(%d)", a.problemCount())
	case "debugger":
		return "Debugger"
	case "profiler":
		return "Profiler"
	case "tests":
		return "Tests"
	case "terminal":
		return "Terminal"
	case "output":
		return "Output"
	case "tasks":
		return fmt.Sprintf("Tasks(%d)", a.ActiveTaskCount())
	}
	return kind
}

// addGroup puts a tabbed group of panels into a container, and returns it.
func (a *App) addGroup(tree *ui.WMTree, parent *ui.WMNode, kinds []string, pct float64) *ui.WMNode {
	g := tree.NewContainer(parent, ui.WMLayoutTabbed, pct)
	for _, k := range kinds {
		tree.AddLeafDirect(g, a.panelPane(k), 1)
	}
	return g
}

// panesOf are the panes of the given kinds that are in the tree.
func (a *App) panesOf(kinds []string) []*ui.WMNode {
	var out []*ui.WMNode
	for _, n := range a.WM.Leaves() {
		if slices.Contains(kinds, n.Pane.Kind) {
			out = append(out, n)
		}
	}
	return out
}

// ensurePanel puts the pane of a panel into the tree if it is not there, beside a panel of its
// group, or else as the whole group in its place: the sidebar group at the left of the editors,
// the tools under everything. It returns the pane, brought to the front of its group.
func (a *App) ensurePanel(kind string) *ui.WMNode {
	if n := a.WM.FindByPaneID(kind); n != nil {
		a.WM.Raise(n)
		return n
	}
	group := bottomTabOrder
	if isSideKind(kind) {
		group = sideKinds
	}
	if others := a.panesOf(group); len(others) > 0 {
		// Beside the first of its group, in a tabbed group, made of that one if need be.
		near := others[0]
		if p := near.Parent; p == nil || p.Layout != ui.WMLayoutTabbed || p.Type == ui.WMWorkspace {
			a.WM.Wrap(near, ui.WMLayoutTabbed)
		}
		n := a.WM.OpenNextTo(near, a.panelPane(kind))
		a.WM.Raise(n)
		return n
	}
	focused := a.WM.Focused()
	if isSideKind(kind) {
		a.insertSideGroup()
	} else {
		a.insertToolGroup()
	}
	if focused != nil && focused.Leaf() {
		a.WM.Focus(focused) // what was worked in still is
	}
	n := a.WM.FindByPaneID(kind)
	a.WM.Raise(n)
	return n
}

// insertSideGroup puts the group of Project and Git at the left of the editors.
func (a *App) insertSideGroup() {
	var target *ui.WMNode
	if ed := a.WM.FindByPaneID(editorPaneID(a.ActiveWinID)); ed != nil && !a.WM.IsFloating(ed) {
		target = ed
	} else if eds := a.WM.FindByKind("editor"); len(eds) > 0 && !a.WM.IsFloating(eds[0]) {
		target = eds[0]
	}
	// The editors of a tabbed group go along with it: the sidebar goes beside the group.
	for target != nil && target.Parent != nil && target.Parent.Type != ui.WMWorkspace && target.Parent.Layout == ui.WMLayoutTabbed {
		target = target.Parent
	}
	var first *ui.WMNode
	if target == nil || target.Parent == nil {
		first = a.WM.Open(a.panelPane(sideKinds[0]))
	} else {
		first = a.WM.OpenSplit(target, ui.WMLayoutSplitH, a.panelPane(sideKinds[0]), 0.22)
		// At the left of the editors.
		if p := first.Parent; p != nil {
			if i, j := slices.Index(p.Nodes, first), slices.Index(p.Nodes, target); i > j && j >= 0 {
				p.Nodes[i], p.Nodes[j] = p.Nodes[j], p.Nodes[i]
			}
		}
	}
	g := a.WM.Wrap(first, ui.WMLayoutTabbed)
	for _, k := range sideKinds[1:] {
		a.WM.AddLeafDirect(g, a.panelPane(k), 1)
	}
}

// insertToolGroup puts the group of the tools under all that there is.
func (a *App) insertToolGroup() {
	first := a.WM.OpenSplit(a.WM.Root, ui.WMLayoutSplitV, a.panelPane(bottomTabOrder[0]), 0.36)
	if first == nil {
		first = a.WM.Open(a.panelPane(bottomTabOrder[0]))
	}
	g := a.WM.Wrap(first, ui.WMLayoutTabbed)
	for _, k := range bottomTabOrder[1:] {
		a.WM.AddLeafDirect(g, a.panelPane(k), 1)
	}
}

// tiledPanel is a panel of the given kinds that is tiled, not floating.
func (a *App) tiledPanel(kinds []string) *ui.WMNode {
	for _, n := range a.panesOf(kinds) {
		if !a.WM.IsFloating(n) {
			return n
		}
	}
	return nil
}

// groupOf is the tabbed group that a pane is in, or the pane when it is in none.
func groupOf(n *ui.WMNode) *ui.WMNode {
	if p := n.Parent; p != nil && p.Type != ui.WMWorkspace && p.Layout == ui.WMLayoutTabbed {
		return p
	}
	return n
}

// removePanels takes the panes of the given kinds out of the tree.
func (a *App) removePanels(kinds []string) {
	for _, n := range a.panesOf(kinds) {
		a.WM.Remove(n)
	}
}

// panelClosed tells the panels that one of them is gone: the one in front of its group is the
// one of its kind that is wanted now, and when none is left none is wanted.
func (a *App) panelClosed(kind string, group *ui.WMNode) {
	next := ""
	if front := ui.DescendLeaf(group); group != nil && group.Parent != nil && front != nil && front.Leaf() && front.Pane.Kind != kind {
		next = front.Pane.Kind
	}
	kinds := bottomTabOrder
	if isSideKind(kind) {
		kinds = sideKinds
	}
	if !slices.Contains(kinds, next) {
		next = ""
		if left := a.panesOf(kinds); len(left) > 0 {
			next = left[0].Pane.Kind
		}
	}
	if isSideKind(kind) {
		if next == "" {
			a.SidebarVisible = false
		} else {
			a.SidebarTab = next
		}
		return
	}
	if next == "" {
		a.BottomVisible = false
	} else {
		a.BottomTab = next
	}
}

// tabStrip is the title of a pane that is in a tabbed group with others: the tabs of the group,
// each to be clicked, with the one in front marked. Of any other pane it is empty.
func (a *App) tabStrip(n *ui.WMNode, r Rect, endCol int) string {
	if n == nil || n.Parent == nil || n.Parent.Type == ui.WMWorkspace || n.Parent.Layout != ui.WMLayoutTabbed || len(n.Parent.Nodes) < 2 {
		return ""
	}
	front := ui.ActiveChild(n.Parent)
	focused := a.WM.Focused()
	var leaves []*ui.WMNode
	var actives []bool
	for _, c := range n.Parent.Nodes {
		if leaf := ui.DescendLeaf(c); leaf != nil && leaf.Leaf() {
			leaves, actives = append(leaves, leaf), append(actives, c == front)
		}
	}
	// The names of the tabs, short when the long ones do not fit.
	labels := make([]string, len(leaves))
	width := 0
	for i, leaf := range leaves {
		labels[i] = a.paneLabel(leaf)
		width += ui.VisibleWidth(labels[i]) + 3 // a space each side, and one between
	}
	if width > endCol-(r.X+2)+2 {
		for i, leaf := range leaves {
			labels[i] = a.shortPaneLabel(leaf, labels[i])
		}
	}
	var tabs []ui.TabItem
	for i, leaf := range leaves {
		hint, hinted := a.uiHintFor("wm-focus", leaf.Pane.ID)
		if hinted {
			hint = a.formatHintBadge(hint, false)
		}
		tabs = append(tabs, ui.TabItem{
			ID:        leaf.Pane.ID,
			Label:     labels[i],
			Kind:      "wm-focus",
			Active:    actives[i],
			Focused:   focused == leaf,
			Hinted:    hinted,
			HintBadge: hint,
			IdleStyle: "\x1b[38;5;248m",
		})
	}
	bar, _ := ui.RenderTabBar(r.Y, r.X+2, endCol, tabs, " ", a.addHitbox)
	return bar
}

// paneLabel is what the tab of a pane says.
func (a *App) paneLabel(n *ui.WMNode) string {
	if n.Pane.Kind == "editor" {
		if win := a.findWindowByPaneID(n.Pane.ID); win != nil && win.FilePath != "" {
			label := path.Base(win.FilePath)
			if buf := a.Buffers[win.FilePath]; buf != nil && buf.Dirty {
				label += " ●"
			}
			return label
		}
		return "Editor"
	}
	return a.panelTitle(n.Pane.Kind)
}

// shortPaneLabel is the name of a tab where there is little room.
func (a *App) shortPaneLabel(n *ui.WMNode, long string) string {
	switch n.Pane.Kind {
	case "project":
		return "Proj"
	case "git":
		return strings.TrimPrefix(long, "⎇ ")
	case "problems":
		return fmt.Sprintf("Prob(%d)", a.problemCount())
	case "debugger":
		return "Dbg"
	case "profiler":
		return "Prof"
	case "terminal":
		return "Term"
	case "output":
		return "Out"
	}
	return long
}

// paneTitle is the title of the pane that is being drawn: the tabs of its group, or else its
// own, which is made only then, as it registers where it is clicked.
func (a *App) paneTitle(r Rect, endCol int, own func() string) string {
	if strip := a.tabStrip(a.drawing, r, endCol); strip != "" {
		return strip
	}
	return own()
}

// ownTitle is the title of a panel that is alone: its name as a tab, which focuses it when it
// is clicked.
func (a *App) ownTitle(r Rect, kind, focusPayload string, focused bool, endCol int) string {
	hint, hinted := a.uiHintFor("panel-focus", focusPayload)
	if hinted {
		hint = a.formatHintBadge(hint, false)
	}
	bar, _ := ui.RenderTabBar(r.Y, r.X+2, endCol, []ui.TabItem{{
		ID: focusPayload, Label: a.panelTitle(kind), Kind: "panel-focus", Active: true, Focused: focused,
		Hinted: hinted, HintBadge: hint, IdleStyle: "\x1b[38;5;248m",
	}}, " ", a.addHitbox)
	return bar
}
