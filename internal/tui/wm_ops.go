package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shabunin/enamisi/internal/ui"
)

// What is done to the layout beyond one pane: minimizing panes and groups, choosing a container
// above the focused pane, marking panes to unite them in a new container, and moving a pane by
// dragging its title onto another.

// wmChosen is the node that the window-mode keys i, x, f and a act on: a container that a
// chose above the focused pane, or the focused pane.
func (a *App) wmChosen() *ui.WMNode {
	a.ensureWM()
	cur := a.activeWMNode()
	if a.wmSelected != 0 {
		if n := a.WM.FindByID(a.wmSelected); n != nil && cur != nil && n != cur && isWithin(cur, n) {
			return n
		}
		a.wmSelected = 0
	}
	return cur
}

func isWithin(n, c *ui.WMNode) bool {
	for ; n != nil; n = n.Parent {
		if n == c {
			return true
		}
	}
	return false
}

// WMSelectParent chooses the container above what is chosen (window mode a), so that it is
// minimized, marked or floated as a whole; WMSelectChild goes down again (A).
func (a *App) WMSelectParent() {
	n := a.wmChosen()
	if n == nil || n.Parent == nil || n.Parent.Type != ui.WMCon {
		a.StatusMsg = "Nothing is above it but the workspace"
		return
	}
	a.wmSelected = n.Parent.ID
	a.StatusMsg = fmt.Sprintf("Chosen: %s — i minimizes it, x marks it, A goes down", a.nodeLabel(n.Parent))
}

func (a *App) WMSelectChild() {
	n := a.wmChosen()
	cur := a.activeWMNode()
	if n == nil || n == cur {
		a.wmSelected = 0
		return
	}
	for c := cur; c != nil && c.Parent != nil; c = c.Parent {
		if c.Parent == n {
			if c == cur {
				a.wmSelected = 0
			} else {
				a.wmSelected = c.ID
			}
			break
		}
	}
	a.StatusMsg = "Chosen: " + a.nodeLabel(a.wmChosen())
}

// nodeLabel names a pane, or a container by its panes.
func (a *App) nodeLabel(n *ui.WMNode) string {
	if n == nil {
		return ""
	}
	if n.Leaf() {
		return a.paneLabel(n)
	}
	var names []string
	for _, c := range n.Nodes {
		if leaf := ui.DescendLeaf(c); leaf != nil && leaf.Leaf() {
			names = append(names, a.paneLabel(leaf))
		}
	}
	switch {
	case len(names) == 0:
		return n.Layout.String()
	case len(names) > 3:
		return fmt.Sprintf("%s +%d", strings.Join(names[:2], "|"), len(names)-2)
	}
	return strings.Join(names, "|")
}

// WMMinimize takes a node out of the layout, to the row of minimized ones in the header, until
// it is restored where it was. With no node, it is what is chosen in window mode.
func (a *App) WMMinimize(n *ui.WMNode) bool {
	a.ensureWM()
	if n == nil {
		n = a.wmChosen()
	}
	if n == nil || !a.WM.Minimize(n) {
		a.StatusMsg = "Nothing to minimize"
		return false
	}
	a.wmSelected = 0
	a.MaximizedPanel = ""
	a.settlePanelFlags()
	a.syncFocusFromWM()
	a.StatusMsg = fmt.Sprintf("Minimized %s — click it in the header to bring it back", a.nodeLabel(n))
	a.tip("MINIMIZED", "Space w u", "Bring It Back")
	return true
}

// WMMinimizeBox minimizes the box that a pane is shown in: its tabbed group, or itself.
func (a *App) WMMinimizeBox(paneID string) {
	a.ensureWM()
	if n := a.WM.FindByPaneID(paneID); n != nil {
		a.WMMinimize(groupOf(n))
	}
}

// WMRestore puts a minimized node back where it was; with id 0, the last one minimized.
func (a *App) WMRestore(id int64) bool {
	a.ensureWM()
	var n *ui.WMNode
	if id == 0 && len(a.WM.Minimized) > 0 {
		n = a.WM.Minimized[len(a.WM.Minimized)-1]
	} else if id != 0 {
		n = a.WM.FindByID(id)
	}
	if n == nil || !a.WM.Restore(n) {
		a.StatusMsg = "Nothing is minimized"
		return false
	}
	// Its panels are wanted again, in front of their groups.
	if leaf := ui.DescendLeaf(n); leaf != nil && leaf.Leaf() {
		a.focusWMNode(leaf)
	}
	a.StatusMsg = "Restored " + a.nodeLabel(n)
	return true
}

// restoreHolding restores the minimized node that holds a pane, if one does, without moving the
// focus, and returns the pane.
func (a *App) restoreHolding(paneID string) *ui.WMNode {
	m := a.WM.MinimizedWith(paneID)
	if m == nil {
		return nil
	}
	focused := a.WM.Focused()
	a.WM.Restore(m)
	if focused != nil && focused.Leaf() && isWithin(focused, a.WM.Root) {
		a.WM.Focus(focused)
	}
	return a.WM.FindByPaneID(paneID)
}

// minimizedWindows are the editor windows of this workspace that are minimized: not in the
// layout, so not among allWindows, but still showing their files.
func (a *App) minimizedWindows() []*EditorWindow {
	if a.WM == nil || len(a.WM.Minimized) == 0 {
		return nil
	}
	var out []*EditorWindow
	for _, m := range a.WM.Minimized {
		for _, leaf := range leavesOf(m) {
			if w := a.findWindowByPaneID(leaf.Pane.ID); w != nil {
				out = append(out, w)
			}
		}
	}
	return out
}

// settlePanelFlags makes the flags of the panels say what is in the layout after panels left
// it: the panel in front is one that is there, and with none there none is shown.
func (a *App) settlePanelFlags() {
	if a.SidebarVisible && a.WM.FindByPaneID(sideKindOf(a.SidebarTab)) == nil {
		if left := a.panesOf(sideKinds); len(left) > 0 {
			a.SidebarTab = left[0].Pane.Kind
		} else {
			a.SidebarVisible = false
		}
	}
	if a.BottomVisible && a.WM.FindByPaneID(a.BottomTab) == nil {
		if left := a.panesOf(bottomTabOrder); len(left) > 0 {
			a.BottomTab = left[0].Pane.Kind
		} else {
			a.BottomVisible = false
		}
	}
	if a.TasksOpen && a.WM.FindByPaneID("tasks") == nil {
		a.TasksOpen = false
	}
}

// minimizedChips draws the minimized nodes in the header, each to be clicked to restore it.
func (a *App) minimizedChips(writeSeg func(styled, kind, payload string)) {
	if a.WM == nil || len(a.WM.Minimized) == 0 {
		return
	}
	for _, n := range a.WM.Minimized {
		label := a.nodeLabel(n)
		if len([]rune(label)) > 22 {
			label = string([]rune(label)[:21]) + "…"
		}
		writeSeg("\x1b[48;5;238;38;5;250m ▁ "+label+" \x1b[0m", "wm-restore", fmt.Sprint(n.ID))
		writeSeg(" ", "", "")
	}
}

// WMToggleMark marks a node to be united with others, or unmarks it; with none, what is chosen.
func (a *App) WMToggleMark(n *ui.WMNode) {
	a.ensureWM()
	if n == nil {
		n = a.wmChosen()
	}
	if n == nil {
		return
	}
	a.pruneMarks()
	if i := slices.Index(a.wmMarked, n.ID); i >= 0 {
		a.wmMarked = slices.Delete(a.wmMarked, i, i+1)
	} else {
		a.wmMarked = append(a.wmMarked, n.ID)
	}
	a.wmSelected = 0
	a.StatusMsg = fmt.Sprintf("%d marked", len(a.wmMarked))
	a.tip("MARKED", a.windowKey("g"), "Unite Them in Tabs", a.windowKey("x"), "Mark / Unmark")
}

// pruneMarks forgets the marks of nodes that are gone.
func (a *App) pruneMarks() {
	a.wmMarked = slices.DeleteFunc(a.wmMarked, func(id int64) bool {
		n := a.WM.FindByID(id)
		return n == nil || !isWithin(n, a.WM.Root)
	})
}

// isMarked tells whether a pane is marked, or is in a container that is.
func (a *App) isMarked(n *ui.WMNode) bool {
	if len(a.wmMarked) == 0 || n == nil {
		return false
	}
	for c := n; c != nil; c = c.Parent {
		if slices.Contains(a.wmMarked, c.ID) {
			return true
		}
	}
	return false
}

// WMUnite puts the marked nodes into a new container of layout l above them, where the first
// of them was. With one marked, the pane worked in goes with it.
func (a *App) WMUnite(l ui.WMLayout) bool {
	a.ensureWM()
	a.pruneMarks()
	var ns []*ui.WMNode
	for _, id := range a.wmMarked {
		ns = append(ns, a.WM.FindByID(id))
	}
	if cur := a.activeWMNode(); len(ns) == 1 && cur != nil && !a.isMarked(cur) {
		ns = append(ns, cur)
	}
	c := a.WM.Unite(ns, l)
	if c == nil {
		a.StatusMsg = "Mark two windows or more to unite them"
		a.tip("UNITE", a.windowKey("x"), "Mark", "Alt+click", "Mark by Its Title")
		return false
	}
	a.wmMarked = nil
	if leaf := ui.DescendLeaf(c); leaf != nil && leaf.Leaf() {
		a.focusWMNode(leaf)
	}
	a.StatusMsg = fmt.Sprintf("United %d in a %s container — e changes its layout", len(c.Nodes), c.Layout)
	return true
}

// dragPaneTo shows where the pane that is dragged would go if it were dropped at (col, row).
func (a *App) dragPaneTo(col, row int) {
	d := &a.mouseDrag
	d.Moved = d.Moved || col != d.StartCol || row != d.StartRow
	d.DropZone, d.DropRect = ui.WMZoneNone, Rect{}
	if !d.Moved {
		return
	}
	if target := a.WM.HitTest(col, row); target != nil && !a.WM.IsFloating(target) {
		d.DropZone, d.DropRect = a.WM.DropZone(target, col, row)
	}
}

// dropPane moves the pane that is dragged to where it is dropped.
func (a *App) dropPane(col, row int) {
	d := a.mouseDrag
	n := a.WM.FindByPaneID(d.PaneID)
	if !d.Moved || n == nil {
		return
	}
	target := a.WM.HitTest(col, row)
	if target == nil || a.WM.IsFloating(target) {
		a.StatusMsg = "Not moved: drop a window on another, in the middle to make it a tab, at an edge to put it beside"
		return
	}
	zone, _ := a.WM.DropZone(target, col, row)
	if !a.WM.MoveTo(n, target, zone) {
		return
	}
	a.MaximizedPanel = ""
	a.focusWMNode(n)
	where := map[ui.WMZone]string{ui.WMZoneCenter: "as a tab of", ui.WMZoneLeft: "at the left of", ui.WMZoneRight: "at the right of", ui.WMZoneUp: "above", ui.WMZoneDown: "below"}[zone]
	a.StatusMsg = fmt.Sprintf("Moved %s %s %s", a.paneLabel(n), where, a.paneLabel(target))
}

// drawDropZone outlines where the pane that is dragged would go.
func (a *App) drawDropZone(canvas *ui.Canvas) {
	d := a.mouseDrag
	r := d.DropRect
	if !d.Active || d.Mode != "move-pane" || r.W < 2 || r.H < 2 {
		return
	}
	style := "\x1b[1;38;5;220m"
	label := map[ui.WMZone]string{ui.WMZoneCenter: " as a tab ", ui.WMZoneLeft: " left ", ui.WMZoneRight: " right ", ui.WMZoneUp: " above ", ui.WMZoneDown: " below "}[d.DropZone]
	top := "┏" + label + strings.Repeat("━", max(0, r.W-2-len(label))) + "┓"
	if len(label)+2 > r.W {
		top = "┏" + strings.Repeat("━", r.W-2) + "┓"
	}
	canvas.BlitRow(r.X, r.Y, r.W, style+top+"\x1b[0m", "")
	for y := r.Y + 1; y < r.Y+r.H-1; y++ {
		canvas.BlitRow(r.X, y, 1, style+"┃\x1b[0m", "")
		canvas.BlitRow(r.X+r.W-1, y, 1, style+"┃\x1b[0m", "")
	}
	canvas.BlitRow(r.X, r.Y+r.H-1, r.W, style+"┗"+strings.Repeat("━", r.W-2)+"┛\x1b[0m", "")
}
