package ui

import "slices"

// A pane that leaves the tiling, floated or minimized, keeps where it was: its place in its
// container, and the place of that container in its own, up to the workspace. It goes back to
// that place exactly: beside the same neighbours, with the same share, in the group it was a
// tab of. A container that was emptied when it left, and so taken away, is put back with it.

// wmSlot is the place of a node in its container.
type wmSlot struct {
	parent     *WMNode
	prev, next *WMNode // its neighbours, which say where it goes better than an index
	index      int
	percent    float64
}

// wmHomeOf is the place of n and of each of its containers, from n up to the workspace or to
// the floating container that holds it.
func wmHomeOf(n *WMNode) []wmSlot {
	var home []wmSlot
	for c := n; c.Parent != nil; c = c.Parent {
		p := c.Parent
		i := slices.Index(p.Nodes, c)
		if i < 0 {
			break // floating: its place is its rect
		}
		s := wmSlot{parent: p, index: i, percent: c.Percent}
		if i > 0 {
			s.prev = p.Nodes[i-1]
		}
		if i+1 < len(p.Nodes) {
			s.next = p.Nodes[i+1]
		}
		home = append(home, s)
		if p.Type != WMCon {
			break
		}
	}
	return home
}

// attached tells whether n is in the tree: the workspace, or under it through containers that
// are all still attached.
func (t *WMTree) attached(n *WMNode) bool {
	for c := n; c != nil; c = c.Parent {
		if c == t.Root {
			return true
		}
		p := c.Parent
		if p == nil || (!slices.Contains(p.Nodes, c) && !slices.Contains(p.Floating, c)) {
			return false
		}
	}
	return false
}

// putHome puts a node that is out of the tree back where it was, and tells whether it could.
func (t *WMTree) putHome(n *WMNode) bool {
	home := n.home
	n.home = nil
	if len(home) == 0 {
		return false
	}
	// Its container is gone, but a neighbour is still there, moved up when the container was
	// made one with its own: beside it, on the same side.
	if s := home[0]; s.parent == nil || !t.attached(s.parent) {
		for _, nb := range []*WMNode{s.prev, s.next} {
			if nb != nil && nb.Parent != nil && t.attached(nb) && !t.within(nb, n) {
				at := slices.Index(nb.Parent.Nodes, nb)
				if at < 0 {
					continue // floating now
				}
				if nb == s.prev {
					at++
				}
				wmAttachWithShare(nb.Parent, n, at, s.percent)
				return true
			}
		}
	}
	k := -1
	for i, s := range home {
		if s.parent != nil && !s.parent.Leaf() && t.attached(s.parent) {
			k = i
			break
		}
	}
	if k < 0 {
		return false
	}
	for i := k; i >= 0; i-- {
		c := n
		if i > 0 {
			c = home[i-1].parent
			// A container that was taken away when it was emptied, or whose last pane was
			// moved up out of it: it is put back with nothing but what goes back into it.
			c.Nodes, c.Focus, c.Parent = nil, nil, nil
		}
		s := home[i]
		at := min(s.index, len(s.parent.Nodes))
		switch {
		case s.prev != nil && s.prev.Parent == s.parent:
			at = slices.Index(s.parent.Nodes, s.prev) + 1
		case s.next != nil && s.next.Parent == s.parent:
			at = slices.Index(s.parent.Nodes, s.next)
		}
		wmAttachWithShare(s.parent, c, at, s.percent)
	}
	return true
}

// putBeside puts a node that is out of the tree beside the tiled pane that is focused.
func (t *WMTree) putBeside(n *WMNode) {
	target := wmDescendTiled(t.Root)
	p, at := t.Root, -1
	if target != t.Root && target.Parent != nil {
		p, at = target.Parent, wmIndexAfter(target.Parent, target)
	}
	wmAttach(p, n, at)
}

// takeOut takes n out of the tree, keeping where it was, and tidies what it leaves.
func (t *WMTree) takeOut(n *WMNode) {
	had := t.within(t.focused, n)
	n.Fullscreen = false
	n.wasFloating = false
	old := n.Parent
	if f := wmFloatOf(n); f != nil && f == old {
		n.wasFloating, n.FloatRect = true, f.FloatRect
	} else {
		n.home = wmHomeOf(n)
	}
	wmDetach(n)
	left := t.tidy(old)
	wmFlatten(t.Root)
	if had || !t.within(t.focused, t.Root) {
		if left == nil || !t.within(left, t.Root) {
			left = t.Root
		}
		t.Focus(wmDescend(left))
	}
}

// Minimize takes n, a pane or a container of panes, out of the layout until Restore puts it
// back where it was. It tells whether it did.
func (t *WMTree) Minimize(n *WMNode) bool {
	if n == nil || n.Type != WMCon || n.Parent == nil || !t.attached(n) {
		return false
	}
	t.takeOut(n)
	var hide func(*WMNode)
	hide = func(c *WMNode) {
		c.Visible = false
		for _, k := range c.Nodes {
			hide(k)
		}
	}
	hide(n)
	t.Minimized = append(t.Minimized, n)
	return true
}

// Restore puts a minimized node back where it was, floating if it was, and focuses it.
func (t *WMTree) Restore(n *WMNode) bool {
	i := slices.Index(t.Minimized, n)
	if i < 0 {
		return false
	}
	t.Minimized = slices.Delete(t.Minimized, i, i+1)
	switch {
	case n.wasFloating:
		n.wasFloating = false
		t.SetFloating(n, true)
	case !t.putHome(n):
		t.putBeside(n)
	}
	wmFlatten(t.Root)
	t.Focus(wmDescend(n))
	return true
}

// MinimizedWith is the minimized node that holds the pane of an ID, if one does.
func (t *WMTree) MinimizedWith(paneID string) *WMNode {
	for _, m := range t.Minimized {
		found := false
		t.walkAll(m, func(c *WMNode) {
			if c.Leaf() && c.Pane.ID == paneID {
				found = true
			}
		})
		if found {
			return m
		}
	}
	return nil
}

// FindByID is the node of an ID, in the layout or minimized.
func (t *WMTree) FindByID(id int64) *WMNode {
	var found *WMNode
	look := func(c *WMNode) {
		if c.ID == id {
			found = c
		}
	}
	t.walkAll(t.Root, look)
	for _, m := range t.Minimized {
		t.walkAll(m, look)
	}
	return found
}

// WMZone is where a node is dropped on a pane: into its group, as a tab, or beside it.
type WMZone int

const (
	WMZoneNone WMZone = iota
	WMZoneCenter
	WMZoneLeft
	WMZoneRight
	WMZoneUp
	WMZoneDown
)

// DropZone tells where a node dropped at (col, row) on the pane target goes, and the rect that
// it would take there, to be shown while it is dragged. The middle of a pane, and its title
// row, put it into the group of the pane; its edges beside it, or beside its group.
func (t *WMTree) DropZone(target *WMNode, col, row int) (WMZone, Rect) {
	if target == nil || !target.Leaf() {
		return WMZoneNone, Rect{}
	}
	r := target.Rect
	if r.W <= 0 || r.H <= 0 {
		return WMZoneNone, Rect{}
	}
	if row == r.Y {
		return WMZoneCenter, r
	}
	fx := float64(col-r.X) / float64(r.W)
	fy := float64(row-r.Y) / float64(r.H)
	if fx > 0.25 && fx < 0.75 && fy > 0.25 && fy < 0.75 {
		return WMZoneCenter, r
	}
	a := target
	if g := target.Parent; g != nil && g.Type == WMCon && (g.Layout == WMLayoutTabbed || g.Layout == WMLayoutStacked) {
		a = g
	}
	ar := a.Rect
	zone, best := WMZoneLeft, fx
	for _, z := range []struct {
		zone WMZone
		d    float64
	}{{WMZoneRight, 1 - fx}, {WMZoneUp, fy}, {WMZoneDown, 1 - fy}} {
		if z.d < best {
			zone, best = z.zone, z.d
		}
	}
	switch zone {
	case WMZoneLeft:
		ar.W /= 2
	case WMZoneRight:
		ar.X, ar.W = ar.X+ar.W/2, ar.W-ar.W/2
	case WMZoneUp:
		ar.H /= 2
	case WMZoneDown:
		ar.Y, ar.H = ar.Y+ar.H/2, ar.H-ar.H/2
	}
	return zone, ar
}

// MoveTo moves n to the pane target: into its group as a tab (WMZoneCenter, made a tabbed group
// if it is in none), or beside it, or beside its group, on the side of zone. A floating node
// is tiled so. It tells whether n moved.
func (t *WMTree) MoveTo(n, target *WMNode, zone WMZone) bool {
	if n == nil || target == nil || n.Type != WMCon || n.Parent == nil || zone == WMZoneNone ||
		!t.attached(n) || !t.attached(target) {
		return false
	}
	// Into itself it cannot go; beside its own group it can, which takes it out of the group.
	if t.within(target, n) && (target != n || zone == WMZoneCenter) {
		return false
	}
	old := n.Parent
	if zone == WMZoneCenter {
		g := target.Parent
		if g == nil || g.Type != WMCon || (g.Layout != WMLayoutTabbed && g.Layout != WMLayoutStacked) {
			g = t.Wrap(target, WMLayoutTabbed)
		}
		wmDetach(n)
		n.Fullscreen = false
		wmAttach(g, n, wmIndexAfter(g, target))
	} else {
		anchor := target
		if g := target.Parent; g != nil && g.Type == WMCon && (g.Layout == WMLayoutTabbed || g.Layout == WMLayoutStacked) {
			anchor = g
		}
		if anchor == n {
			return false
		}
		split := WMLayoutSplitH
		if zone == WMZoneUp || zone == WMZoneDown {
			split = WMLayoutSplitV
		}
		wmDetach(n)
		n.Fullscreen = false
		p := anchor.Parent
		if p == nil || p.Layout != split || (p.Type != WMCon && p.Type != WMWorkspace) {
			p = t.Wrap(anchor, split)
		}
		at := slices.Index(p.Nodes, anchor)
		if zone == WMZoneRight || zone == WMZoneDown {
			at++
		}
		wmAttach(p, n, at)
	}
	t.tidy(old)
	wmFlatten(t.Root)
	t.Focus(wmDescend(n))
	return true
}

// Unite puts the nodes given into one new container of layout l, in the place of the first of
// them in the order of the tree: a new node of the tree above them. A node inside another of
// those given goes with that one. It returns the container, or nil when fewer than two are left.
func (t *WMTree) Unite(ns []*WMNode, l WMLayout) *WMNode {
	var keep []*WMNode
	for _, n := range ns {
		if n == nil || n.Type != WMCon || n.Parent == nil || !t.attached(n) || slices.Contains(keep, n) {
			continue
		}
		inside := false
		for _, o := range ns {
			if o != nil && o != n && t.within(n, o) {
				inside = true
			}
		}
		if !inside {
			keep = append(keep, n)
		}
	}
	if len(keep) < 2 {
		return nil
	}
	order := map[*WMNode]int{}
	i := 0
	t.walkAll(t.Root, func(c *WMNode) { order[c] = i; i++ })
	slices.SortStableFunc(keep, func(a, b *WMNode) int { return order[a] - order[b] })

	anchor := keep[0]
	c := t.Wrap(anchor, l)
	for _, o := range keep[1:] {
		old := o.Parent
		wmDetach(o)
		o.Fullscreen = false
		wmAttach(c, o, -1)
		t.tidy(old)
	}
	for _, o := range c.Nodes {
		o.Percent = 1 / float64(len(c.Nodes))
	}
	wmFlatten(t.Root)
	t.Focus(wmDescend(c))
	return c
}

// WithMinimizedShown calls fn with the minimized nodes put back where they were, then minimizes
// them again, with the focus where it was: to see the whole layout, as to save it. fn is told
// which nodes are minimized.
func (t *WMTree) WithMinimizedShown(fn func(minimized map[*WMNode]bool)) {
	ms := slices.Clone(t.Minimized)
	if len(ms) == 0 {
		fn(nil)
		return
	}
	focused := t.focused
	shown := map[*WMNode]bool{}
	// The last minimized first: each goes back into the layout as it was when it left it.
	for i := len(ms) - 1; i >= 0; i-- {
		if t.Restore(ms[i]) {
			shown[ms[i]] = true
		}
	}
	fn(shown)
	for _, m := range ms {
		if shown[m] {
			t.Minimize(m)
		}
	}
	if focused != nil && t.attached(focused) {
		t.Focus(focused)
	}
}
