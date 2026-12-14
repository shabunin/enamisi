package tui

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"charm-ide/internal/editor"
	"charm-ide/internal/ui"
)

func editorPaneID(winID int) string {
	return fmt.Sprintf("editor:%d", winID)
}

func parseEditorPaneID(paneID string) (int, bool) {
	if !strings.HasPrefix(paneID, "editor:") {
		return 0, false
	}
	id, err := strconv.Atoi(strings.TrimPrefix(paneID, "editor:"))
	if err != nil {
		return 0, false
	}
	return id, true
}

// ensureWM initializes the unified tiling window manager tree covering Sidebar,
// Editor split windows, Bottom drawer, and Background Tasks pane.
func (a *App) ensureWM() {
	if a.EditorWins == nil {
		a.EditorWins = make(map[int]*EditorWindow)
	}
	if a.WM != nil && a.WMInitialized {
		return
	}
	win := a.ensureWinTree()
	a.EditorWins[win.ID] = win

	body := a.workspaceArea()
	tree := ui.NewWMTree(body)
	top := tree.NewContainer(tree.Root, ui.WMLayoutSplitH, 0.64)
	if a.SidebarVisible {
		tree.AddLeafDirect(top, ui.WMPane{
			ID:       "sidebar",
			Kind:     "sidebar",
			Title:    "Explorer",
			Closable: true,
		}, 0.22)
	}
	edTitle := "Editor"
	if win.FilePath != "" {
		edTitle = path.Base(win.FilePath)
	}
	edLeaf := tree.AddLeafDirect(top, ui.WMPane{
		ID:       editorPaneID(win.ID),
		Kind:     "editor",
		Title:    edTitle,
		Closable: true,
	}, 0.78)
	if a.BottomVisible {
		tree.AddLeafDirect(tree.Root, ui.WMPane{
			ID:       "bottom",
			Kind:     "bottom",
			Title:    strings.ToUpper(a.BottomTab),
			Closable: true,
		}, 0.36)
	}
	tree.Focus(edLeaf)
	a.WM = tree
	a.WMInitialized = true
}

// resetWMTree rebuilds the default IDE workspace (preserving open buffers).
func (a *App) resetWMTree(fp string) {
	a.EditorWins = make(map[int]*EditorWindow)
	a.WM = nil
	a.WMInitialized = false
	a.ActiveWinID = 0
	a.ActiveFile = fp
	a.SidebarVisible = true
	a.BottomVisible = true
	a.TasksOpen = false
	a.MaximizedPanel = ""
	a.Focus = "editor"
	a.ensureWinTree()
	a.ensureWM()
}

// OpenEditorWindow creates a fresh EditorWindow in the window manager when all editor windows were closed
// (or opens fp in a new editor window) and focuses it.
func (a *App) OpenEditorWindow(fp string) *EditorWindow {
	a.ensureWM()
	if fp == "" {
		fp = a.ActiveFile
	}
	if fp == "" && len(a.OpenTabs) > 0 {
		fp = a.OpenTabs[0]
	}
	if fp == "" && len(a.Files) > 0 {
		fp = a.Files[0]
	}
	var cur editor.Pos
	scroll := 0
	scrollLeft := 0
	if fp != "" {
		buf := a.ensureTab(fp)
		cur = buf.Cursor
		scroll = buf.ScrollTop
		scrollLeft = buf.ScrollLeft
	}
	win := &EditorWindow{
		ID:         a.allocWinID(),
		FilePath:   fp,
		Cursor:     cur,
		ScrollTop:  scroll,
		ScrollLeft: scrollLeft,
	}
	if a.EditorWins == nil {
		a.EditorWins = make(map[int]*EditorWindow)
	}
	a.EditorWins[win.ID] = win
	title := "Editor"
	if fp != "" {
		title = path.Base(fp)
	}
	pane := ui.WMPane{
		ID:       editorPaneID(win.ID),
		Kind:     "editor",
		Title:    title,
		Closable: true,
	}

	var node *ui.WMNode
	if sb := a.WM.FindByPaneID("sidebar"); sb != nil && !a.WM.IsFloating(sb) {
		node = a.WM.OpenSplit(sb, ui.WMLayoutSplitH, pane, 0.78)
	} else if bot := a.WM.FindByPaneID("bottom"); bot != nil && !a.WM.IsFloating(bot) {
		node = a.WM.OpenSplit(bot, ui.WMLayoutSplitV, pane, 0.64)
		// Place editor above bottom window
		if node != nil && node.Parent != nil && len(node.Parent.Nodes) == 2 {
			node.Parent.Nodes[0], node.Parent.Nodes[1] = node.Parent.Nodes[1], node.Parent.Nodes[0]
		}
	} else {
		node = a.WM.Open(pane)
	}
	a.ActiveWinID = win.ID
	a.ActiveFile = fp
	a.Focus = "editor"
	if node != nil {
		a.WM.Focus(node)
	}
	return win
}

func (a *App) findWindowByPaneID(paneID string) *EditorWindow {
	id, ok := parseEditorPaneID(paneID)
	if !ok {
		return nil
	}
	return a.findWindow(id)
}

func (a *App) activeWMNode() *ui.WMNode {
	a.ensureWM()
	switch a.Focus {
	case "explorer", "outline", "git":
		if n := a.WM.FindByPaneID("sidebar"); n != nil {
			return n
		}
	case "bottom":
		if n := a.WM.FindByPaneID("bottom"); n != nil {
			return n
		}
	case "tasks":
		if n := a.WM.FindByPaneID("tasks"); n != nil {
			return n
		}
	case "editor":
		if n := a.WM.FindByPaneID(editorPaneID(a.ActiveWinID)); n != nil {
			return n
		}
	}
	if f := a.WM.Focused(); f != nil && f.Leaf() {
		return f
	}
	if eds := a.WM.FindByKind("editor"); len(eds) > 0 {
		return eds[0]
	}
	return a.WM.Root
}

// focusWMNode focuses a WMTree leaf node and synchronizes CharmIDE's Focus & active EditorWindow.
func (a *App) focusWMNode(n *ui.WMNode) {
	if n == nil || !n.Leaf() {
		return
	}
	a.ensureWM()
	a.WM.Focus(n)
	a.Overlay = OverlayNone
	a.PanelPendingG = false
	a.HelixLeader = ""
	if fs := a.WM.Fullscreen(); fs == nil {
		a.MaximizedPanel = ""
	}
	switch n.Pane.Kind {
	case "sidebar":
		a.SidebarVisible = true
		if a.SidebarTab == "git" {
			a.Focus = "git"
		} else {
			a.Focus = "explorer"
			a.ensureExplorerVisible()
		}
	case "bottom":
		a.BottomVisible = true
		a.Focus = "bottom"
	case "tasks":
		a.TasksOpen = true
		a.Focus = "tasks"
	case "editor":
		if id, ok := parseEditorPaneID(n.Pane.ID); ok {
			a.FocusWindow(id)
			return
		}
		a.Focus = "editor"
	}
}

func (a *App) insertSidebarIntoWM() {
	if a.WM.FindByPaneID("sidebar") != nil {
		return
	}
	pane := ui.WMPane{ID: "sidebar", Kind: "sidebar", Title: "Explorer", Closable: true}
	// Prefer inserting on the left of the top horizontal split containing the active editor
	if ed := a.WM.FindByPaneID(editorPaneID(a.ActiveWinID)); ed != nil && ed.Parent != nil {
		p := ed.Parent
		if p.Layout == ui.WMLayoutSplitH {
			n := a.WM.AddLeafDirect(p, pane, 0.22)
			// Move to leftmost slot in p.Nodes
			if len(p.Nodes) > 1 {
				copy(p.Nodes[1:], p.Nodes[:len(p.Nodes)-1])
				p.Nodes[0] = n
			}
			// Rebalance shares
			rem := 0.78
			sum := 0.0
			for _, c := range p.Nodes[1:] {
				sum += c.Percent
			}
			for _, c := range p.Nodes[1:] {
				if sum > 0 {
					c.Percent = (c.Percent / sum) * rem
				}
			}
			return
		}
	}
	ed := a.WM.FindByPaneID(editorPaneID(a.ActiveWinID))
	if ed != nil {
		n := a.WM.OpenSplit(ed, ui.WMLayoutSplitH, pane, 0.22)
		// Put sidebar to the left of editor
		if n != nil && n.Parent != nil && len(n.Parent.Nodes) == 2 {
			n.Parent.Nodes[0], n.Parent.Nodes[1] = n.Parent.Nodes[1], n.Parent.Nodes[0]
		}
		return
	}
	a.WM.Open(pane)
}

func (a *App) insertBottomIntoWM() {
	if a.WM.FindByPaneID("bottom") != nil {
		return
	}
	pane := ui.WMPane{ID: "bottom", Kind: "bottom", Title: strings.ToUpper(a.BottomTab), Closable: true}
	a.WM.OpenSplit(a.WM.Root, ui.WMLayoutSplitV, pane, 0.36)
}

func (a *App) insertTasksIntoWM() *ui.WMNode {
	if existing := a.WM.FindByPaneID("tasks"); existing != nil {
		return existing
	}
	pane := ui.WMPane{
		ID:       "tasks",
		Kind:     "tasks",
		Title:    fmt.Sprintf("Tasks(%d)", a.ActiveTaskCount()),
		Closable: true,
	}
	// If bottom drawer is visible and terminal is roomy, tile Tasks beside it (SplitH);
	// otherwise open Tasks in a bottom horizontal strip (SplitV) under the workspace.
	if bot := a.WM.FindByPaneID("bottom"); bot != nil && a.Cols >= 92 && !a.WM.IsFloating(bot) {
		return a.WM.OpenSplit(bot, ui.WMLayoutSplitH, pane, 0.44)
	}
	return a.WM.OpenSplit(a.WM.Root, ui.WMLayoutSplitV, pane, 0.34)
}

// syncWMLayout synchronizes App visibility/maximize/title flags with App.WM,
// runs i3 tree layout over the workspace body area, and updates App.Layout + EditorWindow.Rects.
func (a *App) syncWMLayout() {
	a.ensureWM()
	bodyArea := a.workspaceArea()

	// 1. Sync panel presence in WM tree
	wantSidebar := a.SidebarVisible && a.Cols >= 72
	if wantSidebar {
		a.insertSidebarIntoWM()
	} else if sb := a.WM.FindByPaneID("sidebar"); sb != nil {
		a.WM.Remove(sb)
	}

	wantBottom := a.BottomVisible && a.Rows >= 20
	if wantBottom {
		a.insertBottomIntoWM()
	} else if bot := a.WM.FindByPaneID("bottom"); bot != nil {
		a.WM.Remove(bot)
	}

	if a.TasksOpen {
		if a.WM.FindByPaneID("tasks") == nil {
			a.insertTasksIntoWM()
		}
	} else if tn := a.WM.FindByPaneID("tasks"); tn != nil {
		a.WM.Remove(tn)
	}

	// 2. Sync fullscreen / MaximizedPanel single source of truth
	if a.MaximizedPanel != "" {
		var target *ui.WMNode
		switch a.MaximizedPanel {
		case "explorer", "outline", "git", "sidebar":
			target = a.WM.FindByPaneID("sidebar")
		case "bottom":
			target = a.WM.FindByPaneID("bottom")
		case "tasks":
			target = a.WM.FindByPaneID("tasks")
		case "editor":
			target = a.WM.FindByPaneID(editorPaneID(a.ActiveWinID))
		}
		if target != nil {
			if a.WM.Fullscreen() != target {
				a.WM.SetFullscreen(target, true)
			}
		} else {
			a.MaximizedPanel = ""
			if fs := a.WM.Fullscreen(); fs != nil {
				a.WM.SetFullscreen(fs, false)
			}
		}
	} else if fs := a.WM.Fullscreen(); fs != nil {
		a.WM.SetFullscreen(fs, false)
	}

	// 3. Keep WM focus aligned with App.Focus
	if cur := a.activeWMNode(); cur != nil && cur.Leaf() && a.WM.Focused() != cur {
		a.WM.Focus(cur)
	}

	// 4. Refresh live titles on all leaves (shown in Tabbed/Stacked i3 headers)
	if a.SidebarTab == "git" {
		a.WM.UpdateTitle("sidebar", "Git")
	} else {
		a.WM.UpdateTitle("sidebar", "Explorer")
	}
	a.WM.UpdateTitle("bottom", strings.ToUpper(a.BottomTab))
	a.WM.UpdateTitle("tasks", fmt.Sprintf("Tasks(%d)", a.ActiveTaskCount()))
	for _, edNode := range a.WM.FindByKind("editor") {
		if win := a.findWindowByPaneID(edNode.Pane.ID); win != nil && win.FilePath != "" {
			a.WM.UpdateTitle(edNode.Pane.ID, path.Base(win.FilePath))
		}
	}

	// 5. Compute i3 tree geometry
	a.WM.Layout(bodyArea)

	// 6. Populate App.Layout & EditorWindow rects for hit-testing, scrolling, and legacy helpers
	l := Layout{
		Cols:      a.Cols,
		Rows:      a.Rows,
		HeaderRow: 0,
		StatusRow: a.Rows - 1,
	}
	if sb := a.WM.FindByPaneID("sidebar"); sb != nil && sb.Visible {
		l.SidebarVisible = true
		l.SidebarRect = sb.WinRect
	}
	if bot := a.WM.FindByPaneID("bottom"); bot != nil && bot.Visible {
		l.BottomVisible = true
		l.BottomRect = bot.WinRect
	}
	if tn := a.WM.FindByPaneID("tasks"); tn != nil && tn.Visible {
		l.TasksVisible = true
		l.TasksRect = tn.WinRect
	}
	var edUnion Rect
	hasEd := false
	for _, edNode := range a.WM.FindByKind("editor") {
		if win := a.findWindowByPaneID(edNode.Pane.ID); win != nil {
			win.Rect = edNode.WinRect
		}
		if !edNode.Visible {
			continue
		}
		r := edNode.WinRect
		if !hasEd {
			edUnion = r
			hasEd = true
		} else {
			x0 := minInt(edUnion.X, r.X)
			y0 := minInt(edUnion.Y, r.Y)
			x1 := maxInt(edUnion.X+edUnion.W, r.X+r.W)
			y1 := maxInt(edUnion.Y+edUnion.H, r.Y+r.H)
			edUnion = Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
		}
	}
	l.EditorRect = edUnion
	a.Layout = l
}

// WMFocusDir moves keyboard focus across all panes in a cardinal direction.
func (a *App) WMFocusDir(dir string) {
	a.ensureWM()
	d, ok := parseWMDir(dir)
	if !ok {
		return
	}
	a.syncActiveWindowFromBuffer()
	before := a.activeWMNode()
	a.WM.Focus(before)
	next := a.WM.FocusDir(d)
	if next != nil && next.Leaf() {
		a.focusWMNode(next)
		if next != before {
			a.StatusMsg = fmt.Sprintf("Focused %s", next.Pane.Title)
		} else {
			a.StatusMsg = "No pane in that direction"
		}
	}
}

// WMMoveDir moves the focused pane in the layout tree (or nudges it when floating).
func (a *App) WMMoveDir(dir string) {
	a.ensureWM()
	d, ok := parseWMDir(dir)
	if !ok {
		return
	}
	cur := a.activeWMNode()
	if cur == nil || !cur.Leaf() {
		return
	}
	if a.WM.Move(cur, d) {
		a.StatusMsg = fmt.Sprintf("Moved %s %s", cur.Pane.Title, d.String())
	} else {
		a.StatusMsg = fmt.Sprintf("Cannot move %s further %s", cur.Pane.Title, d.String())
	}
}

// WMToggleFloating toggles floating vs tiled mode on the target pane (or focused pane if paneID == "").
func (a *App) WMToggleFloating(paneID string) {
	a.ensureWM()
	var target *ui.WMNode
	if paneID != "" {
		target = a.WM.FindByPaneID(paneID)
	} else {
		target = a.activeWMNode()
	}
	if target == nil || !target.Leaf() {
		return
	}
	if a.MaximizedPanel != "" {
		a.MaximizedPanel = ""
	}
	nowFloat := a.WM.ToggleFloating(target)
	a.focusWMNode(target)
	if nowFloat {
		a.StatusMsg = fmt.Sprintf("Floated %s (f to tile back · H/J/K/L to move)", target.Pane.Title)
	} else {
		a.StatusMsg = fmt.Sprintf("Tiled %s back into workspace", target.Pane.Title)
	}
}

// WMClosePane closes a pane by ID (or the focused pane if paneID == "").
func (a *App) WMClosePane(paneID string) bool {
	a.ensureWM()
	var target *ui.WMNode
	if paneID != "" {
		target = a.WM.FindByPaneID(paneID)
	} else {
		target = a.activeWMNode()
	}
	if target == nil || !target.Leaf() {
		return false
	}
	switch target.Pane.Kind {
	case "tasks":
		a.TasksOpen = false
		if a.MaximizedPanel == "tasks" {
			a.MaximizedPanel = ""
		}
		a.WM.Remove(target)
		a.syncFocusFromWM()
		a.StatusMsg = "Closed Tasks pane"
		return true
	case "sidebar":
		a.SidebarVisible = false
		if a.MaximizedPanel == "explorer" {
			a.MaximizedPanel = ""
		}
		a.WM.Remove(target)
		a.syncFocusFromWM()
		a.StatusMsg = "Closed Sidebar pane (:sidebar to reopen)"
		return true
	case "bottom":
		a.BottomVisible = false
		if a.MaximizedPanel == "bottom" {
			a.MaximizedPanel = ""
		}
		a.WM.Remove(target)
		a.syncFocusFromWM()
		a.StatusMsg = "Closed Bottom pane (:bottom to reopen)"
		return true
	case "editor":
		if id, ok := parseEditorPaneID(target.Pane.ID); ok {
			return a.CloseWindowByID(id)
		}
	}
	return false
}

func (a *App) syncFocusFromWM() {
	if a.WM != nil {
		if f := a.WM.Focused(); f != nil && f.Leaf() {
			a.focusWMNode(f)
			return
		}
		if leaves := a.WM.Leaves(); len(leaves) > 0 {
			a.focusWMNode(leaves[0])
			return
		}
	}
	a.Focus = "empty"
	if a.isWindowMode() {
		a.ExitWindowMode()
	}
}

// ExecuteWMCommand runs window layout commands (`:wm <subcommand>`), or enters Window mode if empty.
func (a *App) ExecuteWMCommand(rawArg string) {
	a.ensureWM()
	a.ZenMode = false
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(rawArg)))
	if len(fields) == 0 {
		a.EnterWindowMode()
		return
	}
	cur := a.activeWMNode()
	switch fields[0] {
	case "splith", "vsplit":
		a.WM.Split(cur, ui.WMLayoutSplitH)
		a.StatusMsg = "Split layout -> Side-by-side"
	case "splitv", "hsplit":
		a.WM.Split(cur, ui.WMLayoutSplitV)
		a.StatusMsg = "Split layout -> Top / bottom"
	case "split":
		if len(fields) > 1 {
			switch fields[1] {
			case "h", "horizontal", "splith":
				a.WM.Split(cur, ui.WMLayoutSplitH)
				a.StatusMsg = "Split layout -> Side-by-side"
			case "v", "vertical", "splitv":
				a.WM.Split(cur, ui.WMLayoutSplitV)
				a.StatusMsg = "Split layout -> Top / bottom"
			default:
				a.WM.SplitToggle(cur)
				a.StatusMsg = "Swapped split orientation"
			}
		} else {
			a.WM.SplitToggle(cur)
			a.StatusMsg = "Swapped split orientation"
		}
	case "layout":
		mode := "toggle"
		if len(fields) > 1 {
			mode = fields[1]
		}
		switch mode {
		case "tabbed", "tab":
			a.WM.SetLayout(cur, ui.WMLayoutTabbed)
			a.StatusMsg = "Layout -> Tabbed"
		case "stacked", "stack":
			a.WM.SetLayout(cur, ui.WMLayoutStacked)
			a.StatusMsg = "Layout -> Stacked"
		case "splith":
			a.WM.SetLayout(cur, ui.WMLayoutSplitH)
			a.StatusMsg = "Layout -> Side-by-side"
		case "splitv":
			a.WM.SetLayout(cur, ui.WMLayoutSplitV)
			a.StatusMsg = "Layout -> Top / bottom"
		case "split":
			next := a.WM.ToggleLayout(cur, "split")
			a.StatusMsg = "Layout -> " + strings.ToUpper(next.String())
		default:
			next := a.WM.ToggleLayout(cur, "all")
			a.StatusMsg = "Layout -> " + strings.ToUpper(next.String())
		}
	case "tabbed":
		a.WM.SetLayout(cur, ui.WMLayoutTabbed)
		a.StatusMsg = "Container layout -> TABBED"
	case "stacked":
		a.WM.SetLayout(cur, ui.WMLayoutStacked)
		a.StatusMsg = "Container layout -> STACKED"
	case "focus":
		if len(fields) < 2 {
			a.StatusMsg = "Usage: :wm focus <left|right|up|down|next|prev|mode>"
			return
		}
		switch fields[1] {
		case "next":
			if n := a.WM.FocusStep(1); n != nil && n.Leaf() {
				a.focusWMNode(n)
			}
		case "prev":
			if n := a.WM.FocusStep(-1); n != nil && n.Leaf() {
				a.focusWMNode(n)
			}
		case "mode", "mode_toggle", "float":
			a.WM.FocusModeToggle()
			a.syncFocusFromWM()
		default:
			a.WMFocusDir(fields[1])
		}
	case "move":
		if len(fields) < 2 {
			a.StatusMsg = "Usage: :wm move <left|right|up|down>"
			return
		}
		a.WMMoveDir(fields[1])
	case "float", "floating":
		a.WMToggleFloating("")
	case "fullscreen", "max":
		if cur != nil && cur.Leaf() {
			a.ToggleMaximizePanel(cur.Pane.Kind)
		}
	case "resize":
		if len(fields) < 2 || fields[1] == "reset" || fields[1] == "=" {
			a.WM.Equalize()
			a.StatusMsg = "Equalized all tiled container shares"
			return
		}
		delta := 0.08
		if strings.HasPrefix(fields[1], "-") {
			delta = -0.08
		}
		if v, err := strconv.Atoi(fields[1]); err == nil && v != 0 {
			delta = float64(v) / 100.0
		}
		if !a.WM.ResizePercent(cur, true, delta) {
			a.WM.ResizePercent(cur, false, delta)
		}
		a.StatusMsg = fmt.Sprintf("Resized %s", cur.Pane.Title)
	case "close", "kill":
		a.WMClosePane("")
	case "reset":
		curFile := a.ActiveFile
		a.resetWMTree(curFile)
		a.StatusMsg = "Reset workspace tiling layout to default"
	default:
		a.StatusMsg = "Unknown :wm command '" + fields[0] + "' (try layout, move, focus, float, fullscreen, resize, reset)"
	}
}

func parseWMDir(s string) (ui.WMDir, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "h", "left":
		return ui.WMLeft, true
	case "l", "right":
		return ui.WMRight, true
	case "k", "up":
		return ui.WMUp, true
	case "j", "down":
		return ui.WMDown, true
	default:
		return ui.WMLeft, false
	}
}

// renderEmptyWorkspace draws a clean centered card with clickable buttons when every window has been closed.
func (a *App) renderEmptyWorkspace(canvas *ui.Canvas, area ui.Rect) {
	if canvas == nil || area.W < 24 || area.H < 7 {
		return
	}
	th := currentTheme()
	w := minInt(64, area.W-4)
	h := minInt(9, area.H-2)
	x := area.X + (area.W-w)/2
	y := area.Y + (area.H-h)/2
	rect := ui.Rect{X: x, Y: y, W: w, H: h}

	bg := "\x1b[48;5;235m"
	canvas.FillRect(rect, bg)

	lines := make([]string, h)
	lines[0] = ui.BoxTop(" \x1b[1;38;5;255mWorkspace\x1b[0m ", w, th.Accent)

	type openBtn struct {
		label   string
		payload string
		variant ui.Variant
	}
	btns := []openBtn{
		{"Editor", "editor", ui.VariantPrimary},
		{"Explorer", "sidebar", ui.VariantInfo},
		{"Terminal", "bottom", ui.VariantSuccess},
		{"Tasks", "tasks", ui.VariantWarning},
	}

	btnRowY := y + 3
	var btnLine strings.Builder
	btnLine.WriteString("  ")
	curCol := x + 3 // border (1) + 2 leading spaces
	for i, bt := range btns {
		badge := ui.Badge(bt.label, bt.variant)
		bw := ui.VisibleWidth(badge)
		if curCol+bw <= x+w-2 {
			a.addHitbox(btnRowY, curCol, curCol+bw-1, "wm-open", bt.payload, 0)
			if i > 0 {
				btnLine.WriteString(" ")
				curCol++
			}
			// Adjust hitbox col if space was inserted before non-first button
			if i > 0 && len(a.Hitboxes) > 0 {
				a.Hitboxes[len(a.Hitboxes)-1].ColStart = curCol
				a.Hitboxes[len(a.Hitboxes)-1].ColEnd = curCol + bw - 1
			}
			btnLine.WriteString(badge)
			curCol += bw
		}
	}

	resetRowY := y + 5
	resetBadge := ui.Badge("Reset Workspace", ui.VariantSurface)
	resetW := ui.VisibleWidth(resetBadge)
	if resetRowY < y+h-1 {
		a.addHitbox(resetRowY, x+3, x+3+resetW-1, "wm-open", "reset", 0)
	}
	resetLine := "  " + resetBadge + "  \x1b[38;5;244me:Edit · p:Files · t:Term · r:Reset\x1b[0m"

	body := []string{
		"",
		"  \x1b[38;5;250mNothing is open here. Open a window:\x1b[0m",
		btnLine.String(),
		"",
		resetLine,
		"  \x1b[38;5;244mSpace l: every panel · :e file · Space w: window mode\x1b[0m",
	}
	for i := 1; i < h-1; i++ {
		content := ""
		if i-1 < len(body) {
			content = body[i-1]
		}
		lines[i] = ui.BoxRow(content, w, th.Accent)
	}
	lines[h-1] = ui.BoxBottom(" \x1b[38;5;244mClick a button or press : Cmd\x1b[0m ", w, th.Accent)
	canvas.Blit(rect, lines, bg)
}

// workspaceArea is where the panes of a workspace are tiled: all but the header and the status line.
func (a *App) workspaceArea() ui.Rect {
	return ui.Rect{X: 0, Y: 1, W: maxInt(40, a.Cols), H: maxInt(minRows-2, a.Rows-2)}
}
