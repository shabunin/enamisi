package ui

import (
	"fmt"
	"slices"
	"strings"
)

// WMNodeType identifies an i3-style tiling tree node kind.
type WMNodeType int

const (
	WMWorkspace   WMNodeType = iota
	WMCon                    // split/tabbed/stacked container or leaf window pane
	WMFloatingCon            // floating wrapper hanging off workspace above tiled panes
)

// WMLayout defines how a container lays out its children (matching i3: splith, splitv, tabbed, stacked).
type WMLayout int

const (
	WMLayoutSplitH  WMLayout = iota // side-by-side columns
	WMLayoutSplitV                  // top-to-bottom rows
	WMLayoutTabbed                  // horizontal tab bar at top, focused child fills body
	WMLayoutStacked                 // vertical stack of title bars at top, focused child fills body
)

func (l WMLayout) String() string {
	switch l {
	case WMLayoutSplitH:
		return "splith"
	case WMLayoutSplitV:
		return "splitv"
	case WMLayoutTabbed:
		return "tabbed"
	case WMLayoutStacked:
		return "stacked"
	default:
		return "splith"
	}
}

func (l WMLayout) horizontal() bool { return l == WMLayoutSplitH || l == WMLayoutTabbed }
func (l WMLayout) split() bool      { return l == WMLayoutSplitH || l == WMLayoutSplitV }

// WMDir is a cardinal direction for i3 focus, move, swap, and resize operations.
type WMDir int

const (
	WMLeft WMDir = iota
	WMRight
	WMUp
	WMDown
)

func (d WMDir) String() string {
	switch d {
	case WMLeft:
		return "left"
	case WMRight:
		return "right"
	case WMUp:
		return "up"
	case WMDown:
		return "down"
	default:
		return "left"
	}
}

func (d WMDir) back() bool       { return d == WMLeft || d == WMUp }
func (d WMDir) horizontal() bool { return d == WMLeft || d == WMRight }

// WMPane describes a leaf window/panel hosted inside the i3 tiling window manager.
type WMPane struct {
	ID       string // unique stable pane identifier (e.g. "sidebar", "editor:1", "bottom", "tasks")
	Kind     string // semantic class ("sidebar", "editor", "bottom", "tasks")
	Title    string // display label for tabbed/stacked headers
	Closable bool
}

// WMNode is a container or leaf pane in the i3-style tiling tree (adapted from shabunin/hellobro/wm).
type WMNode struct {
	ID         int64
	Type       WMNodeType
	Layout     WMLayout
	LastSplit  WMLayout
	Percent    float64
	Pane       *WMPane // non-nil for leaf panes
	Parent     *WMNode
	Nodes      []*WMNode // tiled children
	Floating   []*WMNode // floating containers (workspace only, bottom-to-top z-order)
	Focus      []*WMNode // MRU focus order of children (tiled & floating)
	Fullscreen bool
	FloatRect  Rect // preferred rect when floating

	home        []wmSlot // where it was tiled, while it floats or is minimized
	wasFloating bool     // minimized from floating: it floats again when restored

	// Computed by Layout(area):
	Rect     Rect // full node bounds
	DecoRect Rect // tab or stacked title-bar bounds (non-empty inside Tabbed/Stacked containers)
	WinRect  Rect // pane content bounds
	Visible  bool
}

// Leaf reports whether this node holds an actual window/pane.
func (n *WMNode) Leaf() bool { return n != nil && n.Pane != nil }

// WMTree manages a terminal workspace's tiled containers, tabbed/stacked groups, floating panes,
// fullscreen focus, and i3 tree operations (focus, move, split, layout, resize, swap, float).
type WMTree struct {
	Root   *WMNode // workspace root
	Area   Rect
	TitleH int // height (rows) of a tabbed/stacked container title bar (1 for terminals)
	// CompactTabs gives a tabbed container no row of its own for the tabs: the pane that is
	// shown draws them in its own top border, as the panels of an IDE do.
	CompactTabs bool
	// Minimized are the nodes taken out of the layout, which Restore puts back where they were.
	Minimized []*WMNode
	focused   *WMNode
	lastID    int64
}

// NewWMTree creates an empty i3-style tiling workspace covering area.
func NewWMTree(area Rect) *WMTree {
	t := &WMTree{
		Area:   area,
		TitleH: 1,
	}
	ws := t.newNode(WMWorkspace)
	ws.Layout = WMLayoutSplitV
	ws.LastSplit = WMLayoutSplitV
	ws.Percent = 1
	t.Root = ws
	t.focused = ws
	return t
}

func (t *WMTree) newNode(typ WMNodeType) *WMNode {
	t.lastID++
	return &WMNode{
		ID:        t.lastID,
		Type:      typ,
		Layout:    WMLayoutSplitH,
		LastSplit: WMLayoutSplitH,
		Percent:   1,
	}
}

// Focused returns the currently focused leaf pane (or workspace if empty).
func (t *WMTree) Focused() *WMNode {
	if t.focused == nil {
		return t.Root
	}
	return t.focused
}

// FindByPaneID finds the leaf node with the given WMPane.ID.
func (t *WMTree) FindByPaneID(id string) *WMNode {
	var found *WMNode
	t.walkAll(t.Root, func(n *WMNode) {
		if found == nil && n.Leaf() && n.Pane.ID == id {
			found = n
		}
	})
	return found
}

// FindByKind returns all leaf nodes matching pane.Kind in tree order.
func (t *WMTree) FindByKind(kind string) []*WMNode {
	var out []*WMNode
	t.walkAll(t.Root, func(n *WMNode) {
		if n.Leaf() && n.Pane.Kind == kind {
			out = append(out, n)
		}
	})
	return out
}

// Leaves returns every leaf pane in the workspace (tiled + floating).
func (t *WMTree) Leaves() []*WMNode {
	var out []*WMNode
	t.walkAll(t.Root, func(n *WMNode) {
		if n.Leaf() {
			out = append(out, n)
		}
	})
	return out
}

// HasLeaf tells whether the tree has a pane, without making the list of them.
func (t *WMTree) HasLeaf() bool {
	return hasLeaf(t.Root)
}

func hasLeaf(n *WMNode) bool {
	if n == nil {
		return false
	}
	if n.Leaf() {
		return true
	}
	for _, c := range n.Nodes {
		if hasLeaf(c) {
			return true
		}
	}
	return false
}

func (t *WMTree) walkAll(n *WMNode, fn func(*WMNode)) {
	if n == nil {
		return
	}
	fn(n)
	for _, c := range n.Nodes {
		t.walkAll(c, fn)
	}
	for _, c := range n.Floating {
		t.walkAll(c, fn)
	}
}

// UpdateTitle refreshes a leaf pane's display title (used in tabbed/stacked headers).
func (t *WMTree) UpdateTitle(paneID, title string) {
	if n := t.FindByPaneID(paneID); n != nil && n.Pane != nil {
		n.Pane.Title = title
	}
}

// NewContainer creates a tiled container node directly under parent with layout and share percent.
func (t *WMTree) NewContainer(parent *WMNode, layout WMLayout, pct float64) *WMNode {
	if parent == nil {
		parent = t.Root
	}
	c := t.newNode(WMCon)
	c.Layout = layout
	if layout.split() {
		c.LastSplit = layout
	}
	c.Parent = parent
	c.Percent = pct
	parent.Nodes = append(parent.Nodes, c)
	parent.Focus = append(parent.Focus, c)
	return c
}

// AddLeafDirect appends a leaf directly into parent with explicit initial share percent (for initial IDE layout).
func (t *WMTree) AddLeafDirect(parent *WMNode, pane WMPane, pct float64) *WMNode {
	if parent == nil {
		parent = t.Root
	}
	p := pane
	n := t.newNode(WMCon)
	n.Pane = &p
	n.Parent = parent
	n.Percent = pct
	parent.Nodes = append(parent.Nodes, n)
	parent.Focus = append(parent.Focus, n)
	return n
}

// Open inserts pane next to the currently focused tiled pane (or at workspace root) and focuses it.
func (t *WMTree) Open(pane WMPane) *WMNode {
	return t.OpenNextTo(t.Focused(), pane)
}

// OpenNextTo inserts pane into target's container immediately after target and focuses it.
func (t *WMTree) OpenNextTo(target *WMNode, pane WMPane) *WMNode {
	if target == nil || !t.within(target, t.Root) {
		target = t.Root
	}
	if wmFloating(target) {
		target = wmDescendTiled(t.Root)
	}
	p := t.Root
	var after *WMNode
	if target != t.Root && target.Parent != nil {
		p = target.Parent
		after = target
	}
	pCopy := pane
	n := t.newNode(WMCon)
	n.Pane = &pCopy
	wmAttach(p, n, wmIndexAfter(p, after))
	t.Focus(n)
	return n
}

// OpenSplit splits target along layout (SplitH or SplitV), places pane beside target with optional share (0 = 50%),
// and focuses the new pane.
func (t *WMTree) OpenSplit(target *WMNode, layout WMLayout, pane WMPane, newShare float64) *WMNode {
	if !layout.split() {
		layout = WMLayoutSplitH
	}
	if target == nil || !t.within(target, t.Root) {
		return t.Open(pane)
	}
	if wmFloating(target) {
		t.SetFloating(target, false)
	}
	if target == t.Root {
		if len(t.Root.Nodes) == 0 {
			t.Root.Layout = layout
			t.Root.LastSplit = layout
			return t.OpenNextTo(t.Root, pane)
		}
		if t.Root.Layout != layout {
			t.encapsulate(t.Root, t.Root.Layout)
			t.Root.Layout = layout
			t.Root.LastSplit = layout
		}
		pCopy := pane
		n := t.newNode(WMCon)
		n.Pane = &pCopy
		wmAttachWithShare(t.Root, n, -1, newShare)
		t.Focus(n)
		return n
	}

	t.Split(target, layout)
	p := target.Parent
	pCopy := pane
	n := t.newNode(WMCon)
	n.Pane = &pCopy
	wmAttachWithShare(p, n, wmIndexAfter(p, target), newShare)
	t.Focus(n)
	return n
}

// Remove deletes n from the tree, tidies empty ancestors, flattens redundant splits,
// and moves focus to the previously focused sibling/ancestor.
func (t *WMTree) Remove(n *WMNode) {
	if n == nil || n.Type != WMCon || n.Parent == nil {
		return
	}
	had := t.within(t.focused, n)
	p := n.Parent
	if p.Type == WMFloatingCon {
		n, p = p, p.Parent
	}
	wmDetach(n)
	left := t.tidy(p)
	wmFlatten(t.Root)
	if had || !t.within(t.focused, t.Root) {
		if left == nil || !t.within(left, t.Root) {
			left = t.Root
		}
		t.Focus(wmDescend(left))
	}
}

// Focus focuses n, updates parent MRU focus stacks, raises floating containers, and exits fullscreen if outside.
func (t *WMTree) Focus(n *WMNode) {
	if n == nil {
		return
	}
	if fs := t.Fullscreen(); fs != nil && !t.within(n, fs) {
		fs.Fullscreen = false
	}
	t.focused = n
	wmFront(n, nil)
	if f := wmFloatOf(n); f != nil && f.Parent != nil {
		if i := slices.Index(f.Parent.Floating, f); i >= 0 {
			f.Parent.Floating = append(slices.Delete(f.Parent.Floating, i, i+1), f)
		}
	}
}

// Raise makes n the pane that its tabbed or stacked groups show, without moving the focus to it:
// a panel is brought to the front of its group, as a tab is clicked, while the work goes on
// where it was. A pane that is in no such group is shown already.
func (t *WMTree) Raise(n *WMNode) {
	var top *WMNode
	for c := n; c != nil && c.Parent != nil; c = c.Parent {
		if l := c.Parent.Layout; c.Parent.Type == WMCon && (l == WMLayoutTabbed || l == WMLayoutStacked) {
			top = c.Parent
		}
	}
	if top != nil {
		wmFront(n, top)
	}
}

// Wrap puts n into a new container of layout l, in its place, and returns the container: a
// pane becomes a group that other panes are opened into.
func (t *WMTree) Wrap(n *WMNode, l WMLayout) *WMNode {
	if n == nil || n.Parent == nil {
		return nil
	}
	c := t.newNode(WMCon)
	c.Layout = l
	if l.split() {
		c.LastSplit = l
	}
	wmReplace(n, c)
	n.Parent, n.Percent = c, 1
	c.Nodes, c.Focus = []*WMNode{n}, []*WMNode{n}
	return c
}

// ActiveChild is the child that a container shows when it is tabbed or stacked.
func ActiveChild(container *WMNode) *WMNode {
	if container == nil || container.Leaf() {
		return nil
	}
	return wmFocusedTiled(container)
}

// DescendLeaf is the pane that is shown of a node: itself, or the one that is in front in it.
func DescendLeaf(n *WMNode) *WMNode { return wmDescendTiled(n) }

// Split changes n's split orientation (i3's tree_split) so future openings or siblings split along o.
func (t *WMTree) Split(n *WMNode, o WMLayout) {
	if n == nil || !o.split() || wmFloating(n) {
		return
	}
	if n.Type == WMWorkspace {
		if len(n.Nodes) < 2 {
			n.Layout = o
			n.LastSplit = o
			return
		}
		n = t.encapsulate(n, n.Layout)
	}
	p := n.Parent
	if p == nil {
		return
	}
	if len(p.Nodes) == 1 && p.Layout.split() {
		p.Layout = o
		p.LastSplit = o
		return
	}
	c := t.newNode(WMCon)
	c.Layout = o
	c.LastSplit = o
	wmReplace(n, c)
	n.Parent = nil
	wmAttach(c, n, -1)
}

// SplitToggle splits across n's parent container direction.
func (t *WMTree) SplitToggle(n *WMNode) {
	if n == nil {
		return
	}
	p := n
	if n.Type != WMWorkspace && n.Parent != nil {
		p = n.Parent
	}
	if p.Layout.horizontal() {
		t.Split(n, WMLayoutSplitV)
	} else {
		t.Split(n, WMLayoutSplitH)
	}
}

// SetLayout sets n's container layout to SplitH, SplitV, Tabbed, or Stacked (i3's con_set_layout).
func (t *WMTree) SetLayout(n *WMNode, l WMLayout) {
	if n == nil || wmFloating(n) {
		return
	}
	if n.Type != WMWorkspace && n.Parent != nil {
		n = n.Parent
	}
	if n.Layout.split() {
		n.LastSplit = n.Layout
	}
	if n.Type == WMWorkspace {
		if l.split() && n.Layout.split() {
			n.Layout = l
			n.LastSplit = l
			return
		}
		if len(n.Nodes) > 0 {
			t.encapsulate(n, l)
		} else {
			n.Layout = l
		}
		return
	}
	n.Layout = l
}

// ToggleLayout implements i3's `layout toggle [split|all]`.
func (t *WMTree) ToggleLayout(n *WMNode, how string) WMLayout {
	if n == nil || wmFloating(n) {
		return WMLayoutSplitH
	}
	p := n
	if n.Type != WMWorkspace && n.Parent != nil {
		p = n.Parent
	}
	cur := p.Layout
	var next WMLayout
	switch how {
	case "split":
		switch cur {
		case WMLayoutSplitH:
			next = WMLayoutSplitV
		case WMLayoutSplitV:
			next = WMLayoutSplitH
		default:
			next = p.LastSplit
		}
	case "all":
		next = [...]WMLayout{
			WMLayoutSplitH:  WMLayoutSplitV,
			WMLayoutSplitV:  WMLayoutTabbed,
			WMLayoutTabbed:  WMLayoutStacked,
			WMLayoutStacked: WMLayoutSplitH,
		}[cur]
	default:
		switch cur {
		case WMLayoutTabbed:
			next = WMLayoutStacked
		case WMLayoutStacked:
			next = p.LastSplit
		default:
			next = WMLayoutTabbed
		}
	}
	t.SetLayout(n, next)
	return next
}

// FocusDir moves focus in cardinal direction d using i3's tree_next algorithm.
func (t *WMTree) FocusDir(d WMDir) *WMNode {
	n := t.Focused()
	if n == nil || n == t.Root {
		return n
	}
	fs := t.Fullscreen()
	var wrap *WMNode
	for n.Type != WMWorkspace && n != fs {
		p := n.Parent
		if p == nil {
			break
		}
		if n.Type == WMFloatingCon {
			if !d.horizontal() || len(p.Floating) <= 1 {
				return t.Focused()
			}
			i := slices.Index(p.Floating, n)
			k := len(p.Floating)
			if d.back() {
				t.Focus(wmDescend(p.Floating[(i-1+k)%k]))
			} else {
				t.Focus(wmDescend(p.Floating[(i+1)%k]))
			}
			return t.Focused()
		}
		if len(p.Nodes) > 1 && p.Layout.horizontal() == d.horizontal() {
			i := slices.Index(p.Nodes, n)
			if j := i + wmStep(d); j >= 0 && j < len(p.Nodes) {
				t.Focus(wmDescendDir(p.Nodes[j], d))
				return t.Focused()
			}
			if wrap == nil {
				if d.back() {
					wrap = p.Nodes[len(p.Nodes)-1]
				} else {
					wrap = p.Nodes[0]
				}
			}
		}
		n = p
	}
	if wrap != nil {
		t.Focus(wmDescendDir(wrap, d))
	}
	return t.Focused()
}

// FocusStep cycles focus forward (+1) or backward (-1) across all leaves in tree order.
func (t *WMTree) FocusStep(delta int) *WMNode {
	leaves := t.Leaves()
	if len(leaves) <= 1 {
		return t.Focused()
	}
	idx := slices.Index(leaves, t.Focused())
	if idx < 0 {
		idx = 0
	}
	next := (idx + delta%len(leaves) + len(leaves)) % len(leaves)
	t.Focus(leaves[next])
	return leaves[next]
}

// FocusModeToggle switches between floating and tiled panes.
func (t *WMTree) FocusModeToggle() {
	if wmFloating(t.Focused()) {
		t.Focus(wmDescendTiled(t.Root))
		return
	}
	if len(t.Root.Floating) > 0 {
		t.Focus(wmDescend(t.Root.Floating[len(t.Root.Floating)-1]))
	}
}

// Move moves n in direction d using i3's tree_move:
// swaps with adjacent sibling leaf, enters sibling container, breaks out to parent along d,
// or encapsulates the workspace when moving perpendicular to top-level layout.
func (t *WMTree) Move(n *WMNode, d WMDir) bool {
	if n == nil || n.Type != WMCon || n.Parent == nil {
		return false
	}
	if wmFloating(n) {
		stepX, stepY := 4, 2
		switch d {
		case WMLeft:
			t.MoveFloating(n, -stepX, 0)
		case WMRight:
			t.MoveFloating(n, stepX, 0)
		case WMUp:
			t.MoveFloating(n, 0, -stepY)
		case WMDown:
			t.MoveFloating(n, 0, stepY)
		}
		return true
	}
	ws := t.Root
	if n.Fullscreen || (n.Parent == ws && len(ws.Nodes) == 1) {
		return false
	}
	o := d.horizontal()
	same := wmParentAlong(n, o)
	for {
		if same == nil {
			t.encapsulate(ws, ws.Layout)
			if o {
				ws.Layout = WMLayoutSplitH
			} else {
				ws.Layout = WMLayoutSplitV
			}
			ws.LastSplit = ws.Layout
			same = wmParentAlong(n, o)
		}
		if same != n.Parent {
			break
		}
		p := n.Parent
		i := slices.Index(p.Nodes, n)
		if j := i + wmStep(d); j >= 0 && j < len(p.Nodes) {
			swap := p.Nodes[j]
			if !swap.Leaf() {
				t.moveInto(n, swap, d)
				return true
			}
			p.Nodes[i], p.Nodes[j] = swap, n
			return true
		}
		if p == ws {
			return false
		}
		if same = wmParentAlong(p, o); same != nil {
			break
		}
	}
	above := n
	for above.Parent != nil && above.Parent != same {
		above = above.Parent
	}
	var next *WMNode
	if j := slices.Index(same.Nodes, above) + wmStep(d); j >= 0 && j < len(same.Nodes) {
		next = same.Nodes[j]
	}
	switch {
	case next != nil && !next.Leaf():
		t.moveInto(n, next, d)
		return true
	case next == nil && n.Parent.Parent == ws && len(n.Parent.Nodes) == 1:
		return false
	}
	t.insertBeside(n, above, d.back())
	return true
}

func (t *WMTree) moveInto(n, c *WMNode, d WMDir) {
	target := wmDescendDir(c, d)
	before := target.Parent != nil && target.Parent.Layout.horizontal() == d.horizontal() && !d.back()
	t.insertBeside(n, target, before)
}

func (t *WMTree) insertBeside(n, target *WMNode, before bool) {
	if target == nil || target.Parent == nil || t.within(target, n) {
		return
	}
	old := n.Parent
	wmDetach(n)
	p := target.Parent
	i := slices.Index(p.Nodes, target)
	if !before {
		i++
	}
	wmAttach(p, n, i)
	t.tidy(old)
	wmFlatten(t.Root)
	if t.within(t.focused, n) {
		t.Focus(t.focused)
	}
}

// ResizePercent grows (delta > 0) or shrinks (delta < 0) n's share inside its nearest split ancestor.
func (t *WMTree) ResizePercent(n *WMNode, horizontal bool, delta float64) bool {
	if n == nil {
		return false
	}
	if f := wmFloatOf(n); f != nil {
		r := f.FloatRect
		if horizontal {
			dw := int(float64(t.Area.W) * delta)
			if dw == 0 {
				if delta > 0 {
					dw = 4
				} else {
					dw = -4
				}
			}
			r.W = maxIntUI(24, minIntUI(t.Area.W, r.W+dw))
		} else {
			dh := int(float64(t.Area.H) * delta)
			if dh == 0 {
				if delta > 0 {
					dh = 2
				} else {
					dh = -2
				}
			}
			r.H = maxIntUI(6, minIntUI(t.Area.H, r.H+dh))
		}
		f.FloatRect = wmKeepIn(r, t.Area)
		return true
	}

	c := n
	for c != nil && c.Type != WMWorkspace && c.Type != WMFloatingCon {
		p := c.Parent
		if p != nil && p.Layout.split() && p.Layout.horizontal() == horizontal && len(p.Nodes) > 1 {
			const minShare = 0.14
			each := delta / float64(len(p.Nodes)-1)
			if c.Percent+delta < minShare {
				return false
			}
			for _, o := range p.Nodes {
				if o != c && o.Percent-each < minShare {
					return false
				}
			}
			for _, o := range p.Nodes {
				if o == c {
					o.Percent += delta
				} else {
					o.Percent -= each
				}
			}
			return true
		}
		c = p
	}
	return false
}

// Equalize resets all container child percentages evenly.
func (t *WMTree) Equalize() {
	t.walkAll(t.Root, func(n *WMNode) {
		if len(n.Nodes) > 0 {
			share := 1.0 / float64(len(n.Nodes))
			for _, c := range n.Nodes {
				c.Percent = share
			}
		}
	})
}

// SetFloating floats n above the tiled panes or tiles it back into the workspace (i3's floating toggle).
func (t *WMTree) SetFloating(n *WMNode, on bool) {
	if n == nil || n.Type != WMCon || wmFloating(n) == on {
		return
	}
	ws := t.Root
	had := t.within(t.focused, n)
	old := n.Parent
	if on {
		n.Fullscreen = false
		n.home = wmHomeOf(n) // to tile it back exactly there
		wmDetach(n)
		f := t.newNode(WMFloatingCon)
		f.Parent = ws
		f.Percent = 1
		f.Layout = WMLayoutSplitH
		f.FloatRect = n.FloatRect
		if f.FloatRect.W < 20 || f.FloatRect.H < 6 {
			w := maxIntUI(36, minIntUI(ws.Rect.W-4, ws.Rect.W*2/3))
			h := maxIntUI(10, minIntUI(ws.Rect.H-2, ws.Rect.H*2/3))
			f.FloatRect = wmCenterRect(w, h, t.Area)
		}
		ws.Floating = append(ws.Floating, f)
		ws.Focus = append(ws.Focus, f)
		wmAttach(f, n, -1)
		n.Percent = 1
	} else {
		if fl := wmFloatOf(n); fl != nil {
			n.FloatRect = fl.FloatRect
		}
		wmDetach(n)
		// Back where it was tiled, or else beside the tiled pane that is focused.
		if !t.putHome(n) {
			t.putBeside(n)
		}
	}
	t.tidy(old)
	wmFlatten(ws)
	if had {
		t.Focus(n)
	}
}

// ToggleFloating toggles floating mode on n.
func (t *WMTree) ToggleFloating(n *WMNode) bool {
	if n == nil || n.Type != WMCon {
		return false
	}
	want := !wmFloating(n)
	t.SetFloating(n, want)
	return want
}

// IsFloating reports whether n is inside a floating container.
func (t *WMTree) IsFloating(n *WMNode) bool { return wmFloating(n) }

// MoveFloating shifts a floating container by (dx, dy) cells while keeping it on screen.
func (t *WMTree) MoveFloating(n *WMNode, dx, dy int) {
	f := wmFloatOf(n)
	if f == nil {
		return
	}
	r := f.FloatRect
	r.X += dx
	r.Y += dy
	f.FloatRect = wmKeepIn(r, t.Area)
}

// ResizeFloating adjusts a floating container's size by (dw, dh) cells while keeping it within bounds.
func (t *WMTree) ResizeFloating(n *WMNode, dw, dh int) bool {
	f := wmFloatOf(n)
	if f == nil || (dw == 0 && dh == 0) {
		return false
	}
	r := f.FloatRect
	maxW := maxIntUI(20, t.Area.X+t.Area.W-r.X)
	maxH := maxIntUI(6, t.Area.Y+t.Area.H-r.Y)
	newW := maxIntUI(20, minIntUI(maxW, r.W+dw))
	newH := maxIntUI(6, minIntUI(maxH, r.H+dh))
	if newW == r.W && newH == r.H {
		return false
	}
	r.W = newW
	r.H = newH
	f.FloatRect = wmKeepIn(r, t.Area)
	return true
}

// FindSplitDividerAt checks whether terminal cell (col, row) lies on the shared border
// between two adjacent tiled children of a SplitH or SplitV container.
// Returns the deepest matching container, the left/top child index, orientation, and ok.
func (t *WMTree) FindSplitDividerAt(col, row int) (container *WMNode, leftIdx int, horizontal bool, ok bool) {
	if t == nil || t.Root == nil || t.Fullscreen() != nil {
		return nil, -1, false, false
	}
	var best *WMNode
	bestIdx := -1
	bestHoriz := false
	bestDepth := -1

	var walk func(n *WMNode, depth int)
	walk = func(n *WMNode, depth int) {
		if n == nil || !n.Visible || n.Leaf() || n.Type == WMFloatingCon {
			return
		}
		if n.Layout.split() && len(n.Nodes) >= 2 && n.Rect.Contains(col, row) {
			for i := 0; i < len(n.Nodes)-1; i++ {
				a, b := n.Nodes[i], n.Nodes[i+1]
				if !a.Visible || !b.Visible {
					continue
				}
				if n.Layout == WMLayoutSplitH {
					edgeX := b.Rect.X
					if (col == edgeX-1 || col == edgeX) && row >= n.Rect.Y && row < n.Rect.Y+n.Rect.H {
						if depth >= bestDepth {
							best = n
							bestIdx = i
							bestHoriz = true
							bestDepth = depth
						}
					}
				} else {
					edgeY := b.Rect.Y
					if (row == edgeY-1 || row == edgeY) && col >= n.Rect.X && col < n.Rect.X+n.Rect.W {
						if depth >= bestDepth {
							best = n
							bestIdx = i
							bestHoriz = false
							bestDepth = depth
						}
					}
				}
			}
		}
		for _, c := range n.Nodes {
			walk(c, depth+1)
		}
	}
	walk(t.Root, 0)
	if best == nil {
		return nil, -1, false, false
	}
	return best, bestIdx, bestHoriz, true
}

// ResizeSplitDivider shifts the divider between container.Nodes[leftIdx] and container.Nodes[leftIdx+1]
// by deltaCells terminal columns (for SplitH) or rows (for SplitV), preserving their combined share.
func (t *WMTree) ResizeSplitDivider(container *WMNode, leftIdx int, deltaCells int) bool {
	if t == nil || container == nil || deltaCells == 0 || !t.within(container, t.Root) {
		return false
	}
	if !container.Layout.split() || leftIdx < 0 || leftIdx+1 >= len(container.Nodes) {
		return false
	}
	totalCells := container.Rect.W
	if container.Layout == WMLayoutSplitV {
		totalCells = container.Rect.H
	}
	if totalCells <= 0 {
		return false
	}
	sumPct := 0.0
	for _, c := range container.Nodes {
		sumPct += c.Percent
	}
	if sumPct <= 0 {
		sumPct = 1.0
	}
	left := container.Nodes[leftIdx]
	right := container.Nodes[leftIdx+1]
	deltaPct := (float64(deltaCells) / float64(totalCells)) * sumPct
	const minShare = 0.12
	pairSum := left.Percent + right.Percent
	newLeft := left.Percent + deltaPct
	if newLeft < minShare {
		newLeft = minShare
	}
	if pairSum-newLeft < minShare {
		newLeft = pairSum - minShare
	}
	newRight := pairSum - newLeft
	if newLeft == left.Percent {
		return false
	}
	left.Percent = newLeft
	right.Percent = newRight
	return true
}

// Fullscreen returns whichever node is currently fullscreen, or nil.
func (t *WMTree) Fullscreen() *WMNode {
	var fs *WMNode
	t.walkAll(t.Root, func(n *WMNode) {
		if fs == nil && n.Fullscreen {
			fs = n
		}
	})
	return fs
}

// SetFullscreen puts n fullscreen (the workspace's only one) or restores tiling.
func (t *WMTree) SetFullscreen(n *WMNode, on bool) {
	if n == nil || n.Type != WMCon || n.Fullscreen == on {
		return
	}
	if on {
		if cur := t.Fullscreen(); cur != nil {
			cur.Fullscreen = false
		}
		n.Fullscreen = true
		t.Focus(n)
	} else {
		n.Fullscreen = false
	}
}

// ToggleFullscreen toggles fullscreen on n.
func (t *WMTree) ToggleFullscreen(n *WMNode) bool {
	if n == nil || n.Type != WMCon {
		return false
	}
	want := !n.Fullscreen
	t.SetFullscreen(n, want)
	return want
}

// Layout computes exact cell Rects, DecoRects, and WinRects for all visible nodes inside area.
func (t *WMTree) Layout(area Rect) {
	t.Area = area
	t.walkAll(t.Root, func(n *WMNode) {
		n.Rect = Rect{}
		n.DecoRect = Rect{}
		n.WinRect = Rect{}
		n.Visible = false
	})
	t.Root.Rect = area
	t.Root.Visible = true

	if fs := t.Fullscreen(); fs != nil {
		t.place(fs, area)
		return
	}

	t.layoutNode(t.Root, area)
	for _, f := range t.Root.Floating {
		f.FloatRect = wmKeepIn(f.FloatRect, area)
		f.Rect = f.FloatRect
		f.Visible = true
		for _, c := range f.Nodes {
			t.place(c, f.Rect)
		}
	}
}

func (t *WMTree) place(n *WMNode, r Rect) {
	n.Rect = r
	n.Visible = true
	if n.Leaf() {
		n.WinRect = r
		return
	}
	t.layoutNode(n, r)
}

func (t *WMTree) layoutNode(n *WMNode, r Rect) {
	k := len(n.Nodes)
	if k == 0 || r.W <= 0 || r.H <= 0 {
		return
	}
	switch n.Layout {
	case WMLayoutSplitH, WMLayoutSplitV:
		total := r.W
		minCell := 12
		if n.Layout == WMLayoutSplitV {
			total = r.H
			minCell = 4
		}
		sizes := wmComputeSizes(n.Nodes, total, minCell)
		at := 0
		for i, c := range n.Nodes {
			sz := sizes[i]
			var cr Rect
			if n.Layout == WMLayoutSplitH {
				cr = Rect{X: r.X + at, Y: r.Y, W: sz, H: r.H}
			} else {
				cr = Rect{X: r.X, Y: r.Y + at, W: r.W, H: sz}
			}
			at += sz
			t.place(c, cr)
		}
	case WMLayoutTabbed, WMLayoutStacked:
		headerRows := 1
		if n.Layout == WMLayoutStacked {
			headerRows = k
		}
		if n.Layout == WMLayoutTabbed && t.CompactTabs {
			headerRows = 0
		}
		if headerRows >= r.H {
			headerRows = maxIntUI(1, r.H-1)
		}
		body := Rect{X: r.X, Y: r.Y + headerRows, W: r.W, H: maxIntUI(0, r.H-headerRows)}
		even := make([]int, k)
		for i := range even {
			even[i] = r.W / k
			if i < r.W%k {
				even[i]++
			}
		}
		x := r.X
		for i, c := range n.Nodes {
			if n.Layout == WMLayoutTabbed {
				c.DecoRect = Rect{X: x, Y: r.Y, W: even[i], H: headerRows}
				x += even[i]
			} else {
				rowY := r.Y + i
				if rowY < r.Y+headerRows {
					c.DecoRect = Rect{X: r.X, Y: rowY, W: r.W, H: 1}
				}
			}
			c.Rect = body
		}
		active := wmFocusedTiled(n)
		if active == nil {
			active = n.Nodes[0]
		}
		deco := active.DecoRect
		t.place(active, body)
		active.DecoRect = deco
	}
}

// Shown returns all visible leaf panes in paint order (tiled first, then floating bottom-to-top).
func (t *WMTree) Shown() []*WMNode {
	var out []*WMNode
	var walk func(*WMNode)
	walk = func(n *WMNode) {
		if n == nil || !n.Visible {
			return
		}
		if n.Leaf() {
			out = append(out, n)
			return
		}
		for _, c := range n.Nodes {
			walk(c)
		}
	}
	if fs := t.Fullscreen(); fs != nil {
		walk(fs)
		return out
	}
	walk(t.Root)
	for _, f := range t.Root.Floating {
		walk(f)
	}
	return out
}

// DecoratedContainers returns visible Tabbed or Stacked containers whose title/tab bars should be painted.
func (t *WMTree) DecoratedContainers() []*WMNode {
	var out []*WMNode
	var walk func(*WMNode)
	walk = func(n *WMNode) {
		if n == nil || !n.Visible {
			return
		}
		if !n.Leaf() && (n.Layout == WMLayoutTabbed && !t.CompactTabs || n.Layout == WMLayoutStacked) && len(n.Nodes) > 0 {
			out = append(out, n)
		}
		for _, c := range n.Nodes {
			walk(c)
		}
		for _, f := range n.Floating {
			walk(f)
		}
	}
	if fs := t.Fullscreen(); fs != nil {
		walk(fs)
		return out
	}
	walk(t.Root)
	return out
}

// HitTest returns the topmost visible leaf pane containing terminal cell (col, row),
// checking floating containers top-down before tiled leaves.
func (t *WMTree) HitTest(col, row int) *WMNode {
	shown := t.Shown()
	for i := len(shown) - 1; i >= 0; i-- {
		if shown[i].WinRect.Contains(col, row) {
			return shown[i]
		}
	}
	return nil
}

// RenderContainerDeco renders the clickable Tabbed or Stacked i3 container header bar directly onto canvas
// and registers `"wm-focus"` hitboxes for every child tab/stack entry.
func RenderContainerDeco(canvas *Canvas, container *WMNode, focused *WMNode, sink HitboxSink) {
	if canvas == nil || container == nil || len(container.Nodes) == 0 {
		return
	}
	th := CurrentTheme()
	activeChild := wmFocusedTiled(container)
	if activeChild == nil {
		activeChild = container.Nodes[0]
	}
	for i, child := range container.Nodes {
		dr := child.DecoRect
		if dr.W <= 0 || dr.H <= 0 {
			continue
		}
		label := wmNodeTitle(child)
		isActive := child == activeChild
		isFocusedBranch := wmWithin(focused, child)
		var bg, fg, prefix string
		switch {
		case isFocusedBranch:
			bg = "\x1b[48;5;62m"
			fg = "\x1b[1;38;5;231m"
			prefix = "▸ "
		case isActive:
			bg = "\x1b[48;5;24m"
			fg = "\x1b[1;38;5;231m"
			prefix = "● "
		default:
			bg = "\x1b[48;5;236m"
			fg = "\x1b[38;5;248m"
			prefix = "  "
		}
		sep := ""
		if container.Layout == WMLayoutTabbed && i < len(container.Nodes)-1 {
			sep = th.BorderInactive + "│\x1b[0m"
		}
		textW := maxIntUI(1, dr.W-VisibleWidth(sep))
		body := FitANSI(fmt.Sprintf("%s%s%s%d:%s\x1b[0m", bg, fg, prefix, i+1, label), textW)
		canvas.BlitRow(dr.X, dr.Y, dr.W, body+sep, bg)

		if sink != nil {
			targetLeaf := wmDescend(child)
			if targetLeaf != nil && targetLeaf.Leaf() {
				sink(dr.Y, dr.X, dr.X+dr.W-1, "wm-focus", targetLeaf.Pane.ID, 0)
			}
		}
	}
}

func wmNodeTitle(n *WMNode) string {
	if n == nil {
		return ""
	}
	if n.Leaf() {
		if n.Pane.Title != "" {
			return n.Pane.Title
		}
		return n.Pane.ID
	}
	var names []string
	for _, c := range n.Nodes {
		names = append(names, wmNodeTitle(c))
	}
	return fmt.Sprintf("%s[%s]", n.Layout.String(), strings.Join(names, ","))
}

// --- Internal tree helpers (matching i3 / hellobro/wm invariants) ---

func (t *WMTree) within(n, c *WMNode) bool { return wmWithin(n, c) }

func wmWithin(n, c *WMNode) bool {
	for ; n != nil; n = n.Parent {
		if n == c {
			return true
		}
	}
	return false
}

func wmFloating(n *WMNode) bool { return wmFloatOf(n) != nil }

func wmFloatOf(n *WMNode) *WMNode {
	for ; n != nil && n.Type != WMWorkspace; n = n.Parent {
		if n.Type == WMFloatingCon {
			return n
		}
	}
	return nil
}

func wmFront(n, top *WMNode) {
	for c := n; c != top && c.Parent != nil; c = c.Parent {
		p := c.Parent
		if i := slices.Index(p.Focus, c); i > 0 {
			p.Focus = slices.Insert(slices.Delete(p.Focus, i, i+1), 0, c)
		}
	}
}

func wmDescend(n *WMNode) *WMNode {
	for n != nil && len(n.Focus) > 0 {
		n = n.Focus[0]
	}
	return n
}

func wmDescendTiled(n *WMNode) *WMNode {
	for n != nil {
		i := slices.IndexFunc(n.Focus, func(c *WMNode) bool { return c.Type != WMFloatingCon })
		if i < 0 {
			if len(n.Nodes) > 0 {
				n = n.Nodes[0]
				continue
			}
			return n
		}
		n = n.Focus[i]
	}
	return n
}

func wmFocusedTiled(n *WMNode) *WMNode {
	if i := slices.IndexFunc(n.Focus, func(c *WMNode) bool { return c.Type != WMFloatingCon }); i >= 0 {
		return n.Focus[i]
	}
	if len(n.Nodes) > 0 {
		return n.Nodes[0]
	}
	return nil
}

func wmDescendDir(n *WMNode, d WMDir) *WMNode {
	for n != nil && len(n.Nodes) > 0 {
		switch {
		case n.Layout.horizontal() == d.horizontal() && d.back():
			n = n.Nodes[len(n.Nodes)-1]
		case n.Layout.horizontal() == d.horizontal():
			n = n.Nodes[0]
		default:
			n = wmFocusedTiled(n)
		}
	}
	return n
}

func wmStep(d WMDir) int {
	if d.back() {
		return -1
	}
	return 1
}

func wmParentAlong(n *WMNode, horizontal bool) *WMNode {
	p := n.Parent
	for p != nil && p.Type != WMFloatingCon && (p.Type == WMCon || p.Type == WMWorkspace) {
		if p.Layout.horizontal() == horizontal {
			return p
		}
		p = p.Parent
	}
	return nil
}

func wmIndexAfter(p, c *WMNode) int {
	if c == nil || p == nil {
		return -1
	}
	if i := slices.Index(p.Nodes, c); i >= 0 {
		return i + 1
	}
	return -1
}

func wmAttach(p, c *WMNode, i int) {
	wmAttachWithShare(p, c, i, 0)
}

func wmAttachWithShare(p, c *WMNode, i int, share float64) {
	if i < 0 || i > len(p.Nodes) {
		i = len(p.Nodes)
	}
	c.Parent = p
	n := float64(len(p.Nodes) + 1)
	if share <= 0 || share >= 0.85 {
		share = 1.0 / n
	}
	rem := 1.0 - share
	if len(p.Nodes) == 0 {
		share = 1.0
	}
	sum := 0.0
	for _, o := range p.Nodes {
		sum += o.Percent
	}
	for _, o := range p.Nodes {
		if sum > 0 {
			o.Percent = (o.Percent / sum) * rem
		} else {
			o.Percent = rem / float64(len(p.Nodes))
		}
	}
	c.Percent = share
	p.Nodes = slices.Insert(p.Nodes, i, c)
	p.Focus = append(p.Focus, c)
}

func wmDetach(c *WMNode) {
	p := c.Parent
	if p == nil {
		return
	}
	if i := slices.Index(p.Nodes, c); i >= 0 {
		p.Nodes = slices.Delete(p.Nodes, i, i+1)
		sum := 0.0
		for _, o := range p.Nodes {
			sum += o.Percent
		}
		for _, o := range p.Nodes {
			if sum > 0 {
				o.Percent /= sum
			} else if len(p.Nodes) > 0 {
				o.Percent = 1.0 / float64(len(p.Nodes))
			}
		}
	}
	if i := slices.Index(p.Floating, c); i >= 0 {
		p.Floating = slices.Delete(p.Floating, i, i+1)
	}
	if i := slices.Index(p.Focus, c); i >= 0 {
		p.Focus = slices.Delete(p.Focus, i, i+1)
	}
	c.Parent = nil
}

func wmReplace(o, n *WMNode) {
	p := o.Parent
	n.Parent = p
	n.Percent = o.Percent
	if i := slices.Index(p.Nodes, o); i >= 0 {
		p.Nodes[i] = n
	}
	if i := slices.Index(p.Floating, o); i >= 0 {
		p.Floating[i] = n
	}
	if i := slices.Index(p.Focus, o); i >= 0 {
		p.Focus[i] = n
	}
	o.Parent = nil
}

func (t *WMTree) encapsulate(ws *WMNode, l WMLayout) *WMNode {
	c := t.newNode(WMCon)
	c.Layout = l
	c.LastSplit = ws.LastSplit
	if l.split() {
		c.LastSplit = l
	}
	var focus []*WMNode
	for _, o := range ws.Focus {
		switch {
		case o.Type == WMFloatingCon:
			focus = append(focus, o)
		case len(c.Focus) == 0:
			focus = append(focus, c)
			fallthrough
		default:
			c.Focus = append(c.Focus, o)
		}
	}
	for _, o := range ws.Nodes {
		o.Parent = c
	}
	c.Nodes = ws.Nodes
	c.Parent = ws
	c.Percent = 1
	ws.Nodes = []*WMNode{c}
	ws.Focus = focus
	return c
}

func (t *WMTree) tidy(n *WMNode) *WMNode {
	for n != nil {
		if (n.Type == WMCon && len(n.Nodes) == 0 && !n.Leaf()) ||
			(n.Type == WMFloatingCon && len(n.Nodes) == 0) {
			p := n.Parent
			wmDetach(n)
			n = p
			continue
		}
		return n
	}
	return nil
}

func wmFlatten(n *WMNode) {
	if n == nil {
		return
	}
	for _, c := range slices.Clone(n.Nodes) {
		wmFlatten(c)
	}
	p := n.Parent
	if n.Type != WMCon || n.Leaf() || p == nil || len(n.Nodes) != 1 {
		return
	}
	c := n.Nodes[0]
	// Collapse single-child redundant container if same orientation or if child is a split container matching parent
	if !n.Layout.split() {
		return
	}
	if c.Leaf() && p.Layout.split() && n.Layout == p.Layout {
		i := slices.Index(p.Nodes, n)
		fi := slices.Index(p.Focus, n)
		if i < 0 {
			return
		}
		c.Parent = p
		c.Percent = n.Percent
		p.Nodes[i] = c
		if fi >= 0 {
			p.Focus[fi] = c
		}
		n.Parent = nil
		return
	}
	if !c.Leaf() && c.Layout.split() && n.Layout != c.Layout && c.Layout.horizontal() == p.Layout.horizontal() && (p.Type == WMCon || p.Type == WMWorkspace) {
		i := slices.Index(p.Nodes, n)
		fi := slices.Index(p.Focus, n)
		if i < 0 {
			return
		}
		p.Nodes = slices.Delete(p.Nodes, i, i+1)
		if fi >= 0 {
			p.Focus = slices.Delete(p.Focus, fi, fi+1)
		}
		n.Parent = nil
		for j, k := range c.Nodes {
			k.Parent = p
			k.Percent *= n.Percent
			p.Nodes = slices.Insert(p.Nodes, i+j, k)
		}
		if fi >= 0 {
			p.Focus = slices.Insert(p.Focus, fi, c.Focus...)
		}
	}
}

func wmComputeSizes(ns []*WMNode, total, minCell int) []int {
	k := len(ns)
	out := make([]int, k)
	if k == 0 || total <= 0 {
		return out
	}
	if total < k*minCell {
		minCell = maxIntUI(1, total/k)
	}
	sum := 0.0
	for _, c := range ns {
		sum += c.Percent
	}
	used := 0
	for i, c := range ns {
		p := 1.0 / float64(k)
		if sum > 0 {
			p = c.Percent / sum
		}
		sz := int(p * float64(total))
		if sz < minCell {
			sz = minCell
		}
		out[i] = sz
		used += sz
	}
	// Balance rounding surplus/deficit cleanly so sum(out) == total
	for used > total {
		shrunk := false
		for i := k - 1; i >= 0 && used > total; i-- {
			if out[i] > minCell {
				out[i]--
				used--
				shrunk = true
			}
		}
		if !shrunk {
			break
		}
	}
	for i := 0; used < total; i = (i + 1) % k {
		out[i]++
		used++
	}
	return out
}

func wmCenterRect(w, h int, in Rect) Rect {
	if w > in.W {
		w = in.W
	}
	if h > in.H {
		h = in.H
	}
	return Rect{
		X: in.X + (in.W-w)/2,
		Y: in.Y + (in.H-h)/2,
		W: w,
		H: h,
	}
}

func wmKeepIn(r, in Rect) Rect {
	if r.W > in.W {
		r.W = in.W
	}
	if r.H > in.H {
		r.H = in.H
	}
	if r.W < 12 {
		r.W = minIntUI(12, in.W)
	}
	if r.H < 4 {
		r.H = minIntUI(4, in.H)
	}
	if r.X < in.X {
		r.X = in.X
	}
	if r.X+r.W > in.X+in.W {
		r.X = in.X + in.W - r.W
	}
	if r.Y < in.Y {
		r.Y = in.Y
	}
	if r.Y+r.H > in.Y+in.H {
		r.Y = in.Y + in.H - r.H
	}
	return r
}
