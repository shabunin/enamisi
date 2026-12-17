package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/testrunner"
	"github.com/shabunin/enamisi/internal/ui"
)

func (a *App) addHitbox(row, colStart, colEnd int, kind, payload string, line int) {
	a.Hitboxes = append(a.Hitboxes, Hitbox{
		Row:      row,
		ColStart: colStart,
		ColEnd:   colEnd,
		Kind:     kind,
		Payload:  payload,
		Line:     line,
	})
}

// HandleMouse handles click, drag, release, and wheel events at 0-indexed (col, row).
// An "alt-click" is a click with Alt held: on the title of a window it marks the window, to be
// united with others (Space w g); anywhere else it is a click.
func (a *App) HandleMouse(kind string, col, row int, shiftKey bool) {
	if !a.InIDE {
		return
	}
	altKey := kind == "alt-click"
	if altKey {
		kind = "click"
	}
	if kind == "click" { // a click that gives a panel the focus tells its keys
		defer a.keysAfterKey(a.keysPlace(), a.tipSeq)
	}
	if kind == "release" {
		if a.mouseDrag.Active && a.mouseDrag.Mode == "move-pane" && a.WM != nil {
			a.dropPane(col, row)
			a.mouseDrag = mouseDragState{}
			a.Render()
			return
		}
		a.mouseDrag = mouseDragState{}
		return
	}
	if kind == "drag" {
		if a.mouseDrag.Active && a.mouseDrag.Mode == "select" {
			a.dragSelection(col, row)
			return
		}
		if s := a.profileState(); a.mouseDrag.Active && a.mouseDrag.Mode == "pan-profile" && s != nil {
			a.panProfile(s, a.mouseDrag.LastCol-col, a.mouseDrag.LastRow-row)
			a.mouseDrag.LastCol, a.mouseDrag.LastRow = col, row
			a.Render()
			return
		}
		if !a.mouseDrag.Active || a.WM == nil {
			return
		}
		dx := col - a.mouseDrag.LastCol
		dy := row - a.mouseDrag.LastRow
		if dx == 0 && dy == 0 {
			return
		}
		if a.mouseDrag.Mode == "move-pane" {
			a.mouseDrag.LastCol, a.mouseDrag.LastRow = col, row
			a.dragPaneTo(col, row)
			a.Render()
			return
		}
		a.mouseDrag.LastCol = col
		a.mouseDrag.LastRow = row
		changed := false
		switch a.mouseDrag.Mode {
		case "move-float":
			if n := a.WM.FindByPaneID(a.mouseDrag.PaneID); n != nil && a.WM.IsFloating(n) {
				a.WM.MoveFloating(n, dx, dy)
				changed = true
			}
		case "resize-float":
			if n := a.WM.FindByPaneID(a.mouseDrag.PaneID); n != nil && a.WM.IsFloating(n) {
				changed = a.WM.ResizeFloating(n, dx, dy)
			}
		case "resize-split":
			delta := dy
			if a.mouseDrag.Horizontal {
				delta = dx
			}
			changed = a.WM.ResizeSplitDivider(a.mouseDrag.Container, a.mouseDrag.LeftIdx, delta)
		}
		if changed {
			a.Render()
		}
		return
	}
	if kind == "menu" {
		a.menuAt(col, row)
		return
	}
	if strings.HasPrefix(kind, "wheel-") && (shiftKey || kind == "wheel-left" || kind == "wheel-right") {
		if s := a.profileState(); s != nil && a.ProfileView == ViewGraph && a.Overlay == OverlayNone && a.profileBody.Contains(col, row) {
			delta := 6
			if kind == "wheel-up" || kind == "wheel-left" {
				delta = -6
			}
			a.panProfile(s, delta, 0)
			a.Render()
			return
		}
	}
	if kind == "wheel-left" || kind == "wheel-right" {
		return // nothing else goes aside
	}
	if kind == "wheel-up" || kind == "wheel-down" {
		delta := -3
		if kind == "wheel-down" {
			delta = 3
		}
		if a.Overlay == OverlayFindInFiles {
			a.moveFind(delta)
			a.Render()
			return
		}
		if a.scrollPanelAt(col, row, delta) {
			a.Render()
		}
		return
	}

	// Start of a fresh click resets any previous drag state
	a.mouseDrag = mouseDragState{}

	// Determine topmost WM pane at (col, row) so floating panes cleanly occlude tiled hitboxes behind them.
	var topWMNode *ui.WMNode
	topIsFloating := false
	if a.Overlay == OverlayNone && !a.ZenMode && a.WM != nil && row > 0 && row < a.Rows-1 {
		topWMNode = a.WM.HitTest(col, row)
		if topWMNode != nil && a.WM.IsFloating(topWMNode) {
			topIsFloating = true
		}
	}

	// Alt+click on the title of a window marks it, to unite it with others (Space w g).
	if altKey && topWMNode != nil && topWMNode.Leaf() && row == topWMNode.WinRect.Y {
		n := topWMNode
		if hb, ok := a.hitboxAt(col, row, topIsFloating); ok && hb.Kind == "wm-focus" {
			if t := a.WM.FindByPaneID(hb.Payload); t != nil {
				n = t
			}
		}
		a.WMToggleMark(n)
		a.Render()
		return
	}

	// Check registered interactive hitboxes top-down (overlays & floating panes are appended last so they win)
	if hb, ok := a.hitboxAt(col, row, topIsFloating); ok {
		a.executeHitbox(hb)
		// Dragging a tiled window by its title, or by a tab, moves it where it is dropped.
		if !topIsFloating && topWMNode != nil && topWMNode.Leaf() && row == topWMNode.WinRect.Y && a.WM != nil {
			id := ""
			switch hb.Kind {
			case "wm-focus":
				id = hb.Payload
			case "panel-focus", "win-focus":
				id = topWMNode.Pane.ID
			}
			if n := a.WM.FindByPaneID(id); n != nil && !a.WM.IsFloating(n) {
				a.mouseDrag = mouseDragState{Active: true, Mode: "move-pane", PaneID: id, LastCol: col, LastRow: row, StartCol: col, StartRow: row}
			}
		}
		// Dragging a floating window by its title focus badge also moves the floating window
		if topIsFloating && topWMNode != nil && row == topWMNode.WinRect.Y && (hb.Kind == "panel-focus" || hb.Kind == "win-focus") {
			a.mouseDrag = mouseDragState{
				Active:  true,
				Mode:    "move-float",
				PaneID:  topWMNode.Pane.ID,
				LastCol: col,
				LastRow: row,
			}
		}
		if a.InIDE {
			a.Render()
		}
		return
	}

	// Clicking outside an open Settings modal cleanly closes it without mutating the editor behind it.
	if a.Overlay == OverlaySettings {
		a.Overlay = OverlayNone
		a.SettingsFiltering = false
		a.StatusMsg = "Closed Settings"
		a.Render()
		return
	}
	if a.Overlay == OverlayBgTasks {
		a.Overlay = OverlayNone
		a.StatusMsg = "Closed Background Tasks"
		a.Render()
		return
	}
	if a.Overlay == OverlayCodeActions {
		a.Overlay = OverlayNone
		a.StatusMsg = "Closed Quick Actions"
		a.Render()
		return
	}

	// Floating window direct manipulation: drag bottom-right corner to resize, or drag title bar to move
	if a.Overlay == OverlayNone && !a.ZenMode && topIsFloating && topWMNode != nil && topWMNode.Leaf() {
		r := topWMNode.WinRect
		if (row == r.Y+r.H-1 && col >= r.X+r.W-3) || (col == r.X+r.W-1 && row >= r.Y+r.H-2) {
			a.focusWMNode(topWMNode)
			a.mouseDrag = mouseDragState{
				Active:  true,
				Mode:    "resize-float",
				PaneID:  topWMNode.Pane.ID,
				LastCol: col,
				LastRow: row,
			}
			a.Render()
			return
		}
		if row == r.Y {
			a.focusWMNode(topWMNode)
			a.mouseDrag = mouseDragState{
				Active:  true,
				Mode:    "move-float",
				PaneID:  topWMNode.Pane.ID,
				LastCol: col,
				LastRow: row,
			}
			a.Render()
			return
		}
	}

	// Tiled split border drag-to-resize (between any two adjacent tiled windows)
	if a.Overlay == OverlayNone && !a.ZenMode && !topIsFloating && a.WM != nil && row > 0 && row < a.Rows-1 {
		if container, leftIdx, horiz, ok := a.WM.FindSplitDividerAt(col, row); ok {
			a.mouseDrag = mouseDragState{
				Active:     true,
				Mode:       "resize-split",
				Container:  container,
				LeftIdx:    leftIdx,
				Horizontal: horiz,
				LastCol:    col,
				LastRow:    row,
			}
			return
		}
	}

	// Route pane-body clicks through WMTree (floating panes top-down before tiled panes)
	if !a.ZenMode && topWMNode != nil && topWMNode.Leaf() {
		switch topWMNode.Pane.Kind {
		case "tasks":
			a.focusWMNode(topWMNode)
			a.Render()
			return
		case "git":
			a.WM.Focus(topWMNode)
			a.SidebarTab, a.Focus, a.Overlay = "git", "git", OverlayNone
			a.Render()
			return
		case "project":
			a.WM.Focus(topWMNode)
			a.SidebarTab = "project"
			r := topWMNode.WinRect
			fileSlots, outlineSlots := a.sidebarSlotCounts(r)
			dividerRow := r.Y + 1 + fileSlots
			if outlineSlots > 0 && row > dividerRow {
				a.FocusPanel("outline")
			} else {
				a.FocusPanel("explorer")
			}
			a.Render()
			return
		case "problems", "debugger", "profiler", "tests", "terminal", "output":
			a.WM.Focus(topWMNode)
			a.FocusPanel(topWMNode.Pane.Kind)
			if topWMNode.Pane.Kind == "profiler" {
				a.clickProfile(col, row)
				if a.ProfileView == ViewGraph && a.profileBody.Contains(col, row) {
					a.mouseDrag = mouseDragState{Active: true, Mode: "pan-profile", LastCol: col, LastRow: row}
				}
			}
			a.Render()
			return
		case "editor":
			if win := a.findWindowByPaneID(topWMNode.Pane.ID); win != nil {
				if win.ID != a.ActiveWinID {
					a.FocusWindow(win.ID)
				} else {
					a.WM.Focus(topWMNode)
				}
				a.handleEditorBodyClick(win.Rect, col, row, shiftKey)
				a.Render()
				return
			}
		}
	}

	// Fallback for Zen mode editor clicks
	if a.ZenMode && a.Layout.EditorRect.Contains(col, row) {
		a.handleEditorBodyClick(a.Layout.EditorRect, col, row, shiftKey)
		a.Render()
	}
}

func (a *App) handleEditorBodyClick(targetRect Rect, col, row int, shiftKey bool) {
	edTop := targetRect.Y + 1
	edBot := targetRect.Y + targetRect.H - 1
	if a.ZenMode {
		edTop = targetRect.Y
		edBot = targetRect.Y + targetRect.H
	}
	a.Focus = "editor"
	if a.Overlay == OverlayDocScanProgress && a.DocScan.Active {
		a.SendDocScanToBackground()
	} else {
		a.Overlay = OverlayNone
	}
	buf := a.ActiveBuffer()
	if buf == nil || row < edTop || row >= edBot {
		return
	}
	at, gutter, ok := a.editorCell(buf, targetRect, col, row)
	switch {
	case !ok:
	case gutter:
		// Gutter click toggles breakpoint!
		a.toggleBreakpoint(buf.FilePath, at.Line+1)
	case shiftKey && !a.isDebugMode():
		from := buf.Cursor
		if buf.Anchor != nil {
			from = *buf.Anchor
		}
		a.selectWithMouse(buf, from, at)
	default:
		a.clearVisualSelection(buf)
		buf.Cursor = at
		buf.Clamp()
		a.syncActiveWindowFromBuffer()
		if a.isDebugMode() {
			return
		}
		// A second click on the same cell takes the word there. Any click may become a drag,
		// which takes the text from here to where the mouse goes.
		again := a.lastClick.col == col && a.lastClick.row == row && time.Since(a.lastClick.at) < doubleClick
		a.lastClick.col, a.lastClick.row, a.lastClick.at = col, row, time.Now()
		if again {
			a.lastClick.at = time.Time{}
			if from, to, word := wordAround(buf.Lines[buf.Cursor.Line], buf.Cursor.Col); word {
				a.selectWithMouse(buf, editor.Pos{Line: buf.Cursor.Line, Col: from}, editor.Pos{Line: buf.Cursor.Line, Col: to})
			}
			return
		}
		a.mouseDrag = mouseDragState{Active: true, Mode: "select", Rect: targetRect, From: buf.Cursor, LastCol: col, LastRow: row}
	}
}

// menuAt is the right button on the text: the actions for what is under the mouse, as Enter
// gives them for what is under the cursor. On what is selected they are the actions for the
// selection, which stays; anywhere else the cursor goes there first.
// hitboxAt finds what is clickable at a cell: the last drawn wins, and under a floating pane
// nothing of the panes behind it is.
func (a *App) hitboxAt(col, row int, floating bool) (Hitbox, bool) {
	for i := len(a.Hitboxes) - 1; i >= 0; i-- {
		if floating && a.wmFloatHitboxStart >= 0 && i < a.wmFloatHitboxStart {
			break
		}
		if hb := a.Hitboxes[i]; hb.Row == row && col >= hb.ColStart && col <= hb.ColEnd {
			return hb, true
		}
	}
	return Hitbox{}, false
}

func (a *App) menuAt(col, row int) {
	if a.Overlay == OverlayCodeActions {
		a.Overlay = OverlayNone
		a.StatusMsg = "Closed Quick Actions"
		a.Render()
		return
	}
	if a.Overlay != OverlayNone || a.isDebugMode() {
		return // DEBUG mode changes no text
	}
	floating := false
	if !a.ZenMode && a.WM != nil && row > 0 && row < a.Rows-1 {
		top := a.WM.HitTest(col, row)
		floating = top != nil && a.WM.IsFloating(top)
	}
	if hb, ok := a.hitboxAt(col, row, floating); ok && a.menuOf(hb) {
		a.Render()
		return
	}
	pane, ok := a.editorPaneAt(col, row)
	if !ok {
		return
	}
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	at, gutter, ok := a.editorCell(buf, pane, col, row)
	if !ok || gutter {
		a.Render() // the pane may have been given the focus
		return
	}
	before := func(p, q editor.Pos) bool { return p.Line < q.Line || p.Line == q.Line && p.Col < q.Col }
	if from, to, selected := buf.SelectionBounds(); !selected || before(at, from) || before(to, at) {
		a.clearVisualSelection(buf)
		buf.Cursor = at
		buf.Clamp()
	}
	a.syncActiveWindowFromBuffer()
	a.OpenCodeActions()
	a.Render()
}

// editorPaneAt finds the editor pane whose text a cell is in, and gives it the focus.
func (a *App) editorPaneAt(col, row int) (pane Rect, ok bool) {
	if a.ZenMode {
		pane = a.Layout.EditorRect
		return pane, pane.Contains(col, row)
	}
	if a.WM == nil || row <= 0 || row >= a.Rows-1 {
		return pane, false
	}
	node := a.WM.HitTest(col, row)
	if node == nil || !node.Leaf() || node.Pane.Kind != "editor" {
		return pane, false
	}
	win := a.findWindowByPaneID(node.Pane.ID)
	if win == nil || row <= win.Rect.Y || row >= win.Rect.Y+win.Rect.H-1 {
		return pane, false // its frame
	}
	if win.ID != a.ActiveWinID {
		a.FocusWindow(win.ID)
	} else {
		a.WM.Focus(node)
	}
	return win.Rect, true
}

// doubleClick is how soon a second click on a cell has to come to take the word there.
const doubleClick = 400 * time.Millisecond

// editorCell tells which place of the text a cell of an editor pane shows, or that it is in
// the gutter of that line. There is none below the last line.
func (a *App) editorCell(buf *editor.Buffer, pane Rect, col, row int) (at editor.Pos, gutter, ok bool) {
	edTop, edLeft := pane.Y+1, pane.X+1
	if a.ZenMode {
		edTop, edLeft = pane.Y, pane.X
	}
	shown := buf.VisibleLines(buf.ScrollTop, row-edTop+1)
	if row < edTop || len(shown) != row-edTop+1 {
		return at, false, false
	}
	line := shown[row-edTop] // the line on that row: a closed fold takes one
	if line < 0 || line >= len(buf.Lines) {
		return at, false, false
	}
	relX := col - edLeft
	gutterClickW := 6
	codeOffset := 8 // the mark, four cells of number, a blank, the Git bar and a blank
	if a.ZenMode {
		gw := a.zenGutterWidth()
		gutterClickW = gw - 1
		codeOffset = gw
	} else if a.Settings.LineNumbers == "off" {
		gutterClickW = 3
		codeOffset = 4
	}
	if relX < gutterClickW {
		return editor.Pos{Line: line}, true, true
	}
	dispCol := max(0, relX-codeOffset+buf.ScrollLeft)
	return editor.Pos{Line: line, Col: displayColToByteCol(buf.Lines[line], dispCol, currentTabWidth())}, false, true
}

// selectWithMouse selects the text between two places, both included. In NORMAL mode that is a
// VISUAL selection, which the commands of that mode work on.
func (a *App) selectWithMouse(buf *editor.Buffer, from, to editor.Pos) {
	buf.Anchor = &from
	buf.Cursor = to
	buf.Clamp()
	if a.Vim != nil && a.Vim.Mode != editor.VimInsert {
		a.Vim.Mode = editor.VimVisual
		a.VimMode = editor.VimVisual
	}
	a.syncActiveWindowFromBuffer()
}

// dragSelection takes the text from where the mouse was pressed to where it is now. Above and
// below the pane the text is scrolled, a line for each step of the mouse.
func (a *App) dragSelection(col, row int) {
	buf, pane := a.ActiveBuffer(), a.mouseDrag.Rect
	if buf == nil {
		return
	}
	edTop, edBot := pane.Y+1, pane.Y+pane.H-1
	if a.ZenMode {
		edTop, edBot = pane.Y, pane.Y+pane.H
	}
	switch {
	case row < edTop:
		buf.ScrollTop = max(0, buf.ScrollTop-1)
		row = edTop
	case row >= edBot:
		if buf.ScrollTop+edBot-edTop < len(buf.Lines) {
			buf.ScrollTop++
		}
		row = edBot - 1
	}
	at, gutter, ok := a.editorCell(buf, pane, col, row)
	if !ok { // below the last line: up to its end
		at = editor.Pos{Line: len(buf.Lines) - 1, Col: len(buf.Lines[len(buf.Lines)-1])}
	} else if gutter {
		at.Col = 0
	}
	if at == a.mouseDrag.From && buf.Anchor == nil {
		return // the mouse has not left the cell it was pressed on
	}
	a.lastClick.at = time.Time{} // a click after a drag is a first click
	a.selectWithMouse(buf, a.mouseDrag.From, at)
	a.Render()
}

// wordAround tells where the word at a column of a line starts and where its last character
// is, if there is a word there.
func wordAround(line string, col int) (from, last int, ok bool) {
	if col < 0 || col >= len(line) {
		return 0, 0, false
	}
	isWord := func(i int) bool {
		r, _ := utf8.DecodeRuneInString(line[i:])
		return editor.IsWordRune(r)
	}
	for col > 0 && !utf8.RuneStart(line[col]) {
		col--
	}
	if !isWord(col) {
		return 0, 0, false
	}
	from, last = col, col
	for from > 0 {
		_, n := utf8.DecodeLastRuneInString(line[:from])
		if !isWord(from - n) {
			break
		}
		from -= n
	}
	for {
		_, n := utf8.DecodeRuneInString(line[last:])
		if last+n >= len(line) || !isWord(last+n) {
			break
		}
		last += n
	}
	return from, last, true
}

func (a *App) executeHitbox(hb Hitbox) {
	// 1. Interactive modal hitboxes run BEFORE clearing Overlay so modal controls keep the modal open.
	switch hb.Kind {
	case "modal-body":
		return
	case "notice", "notice-body":
		if id, err := strconv.Atoi(hb.Payload); err == nil {
			a.followNotice(id)
		}
		return
	case "notice-close":
		if id, err := strconv.Atoi(hb.Payload); err == nil {
			a.dropNotice(id)
		}
		return
	case "modal-close":
		a.Overlay = OverlayNone
		a.SettingsFiltering = false
		a.StatusMsg = "Closed " + hb.Payload
		return
	case "code-action":
		if hb.Line >= 0 && hb.Line < len(a.CodeActionCtx.Actions) {
			chosen := a.CodeActionCtx.Actions[hb.Line]
			a.CodeActionIdx = hb.Line
			a.Overlay = OverlayNone
			a.executeCodeAction(chosen)
		}
		return
	}
	if a.handleSettingsHitbox(hb) || a.handleFindHitbox(hb) {
		return
	}
	if a.handleBgTasksHitbox(hb) {
		return
	}

	a.Overlay = OverlayNone
	if a.handleGitHitbox(hb) {
		return
	}
	switch hb.Kind {
	case "tab":
		a.OpenFile(hb.Payload)
	case "explorer":
		if a.MaximizedPanel == "explorer" {
			a.MaximizedPanel = ""
		}
		a.OpenFile(hb.Payload) // which chooses its row
	case "explorer-dir":
		a.toggleDir(hb.Payload)
	case "workspace":
		if i, err := strconv.Atoi(hb.Payload); err == nil {
			a.SwitchWorkspace(i)
		}
	case "outline":
		if a.MaximizedPanel == "explorer" {
			a.MaximizedPanel = ""
		}
		if buf := a.ActiveBuffer(); buf != nil && hb.Line > 0 {
			buf.Cursor = editor.Pos{Line: hb.Line - 1, Col: 0}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
			a.Focus = "editor"
		}
	case "goto":
		a.OpenFile(hb.Payload)
		if buf := a.ActiveBuffer(); buf != nil {
			buf.Cursor = editor.Pos{Line: hb.Line - 1}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
		}
	case "problem":
		idx := hb.Line
		if parsed, err := strconv.Atoi(hb.Payload); err == nil {
			idx = parsed
		}
		a.ProblemsIdx = idx
		a.ensureProblemsVisible()
		a.openSelectedDiagnostic(false)
	case "panel-focus":
		a.FocusPanel(hb.Payload)
	case "win-focus":
		if id, err := strconv.Atoi(hb.Payload); err == nil {
			a.FocusWindow(id)
		}
	case "win-close":
		if id, err := strconv.Atoi(hb.Payload); err == nil {
			a.closeEditorPane(id, false)
		}
	case "wm-focus":
		a.ensureWM()
		if n := a.WM.FindByPaneID(hb.Payload); n != nil {
			a.focusWMNode(n)
		}
	case "wm-float":
		a.WMToggleFloating(hb.Payload)
	case "wm-min":
		a.WMMinimizeBox(hb.Payload)
	case "wm-restore":
		if id, err := strconv.ParseInt(hb.Payload, 10, 64); err == nil {
			a.WMRestore(id)
		}
	case "wm-close":
		a.WMClosePane(hb.Payload)
	case "wm-open":
		switch hb.Payload {
		case "editor":
			a.OpenEditorWindow(a.ActiveFile)
			a.StatusMsg = "Opened Editor window"
		case "sidebar", "explorer":
			a.FocusPanel("explorer")
		case "bottom", "terminal":
			a.FocusPanel("terminal")
		case "tasks":
			a.OpenBgTasks()
		case "reset":
			a.resetWMTree(a.ActiveFile)
			a.StatusMsg = "Reset workspace layout"
		}
	case "panel-max":
		a.ToggleMaximizePanel(hb.Payload)
	case "btn-run":
		a.RunActiveTarget(hb.Payload)
	case "btn-debug":
		a.StartDebugger(hb.Payload)
	case "btn-about":
		a.OpenAbout()
	case "btn-bench":
		a.RunTestMode(testrunner.ModeBench, hb.Payload)
	case "btn-race":
		a.RunTestMode(testrunner.ModeRace, hb.Payload)
	case "btn-fuzz":
		a.RunTestMode(testrunner.ModeFuzz, hb.Payload)
	case "btn-flame":
		a.profileWhatThereIs(a.ProfileMode)
	case "btn-gofmt":
		a.RunGofmt()
	case "btn-cmd":
		a.OpenCommandMenu()
	case "btn-zen":
		a.ToggleZenMode()
	case "btn-settings":
		a.OpenSettings()
	case "btn-git":
		if a.SidebarVisible && a.SidebarTab == "git" && a.Focus == "git" {
			a.FocusPanel("editor")
		} else {
			a.OpenGitPanel(a.Git.Tab)
		}
	case "btn-scan-bg":
		a.SendDocScanToBackground()
	case "btn-scan-progress":
		a.FocusDocScanProgress()
	case "btn-cancel-jobs":
		a.CancelBgJobs()
		if a.terminalBusy() {
			a.InterruptTerminal()
		}
	case "btn-tasks-expand":
		a.OpenBgTasks()
	case "btn-job-focus":
		if hb.Payload != "" {
			a.BottomVisible = true
			a.BottomTab = hb.Payload
			a.Focus = "bottom"
		}
	case "btn-build":
		a.BuildActiveTarget()
	case "bottom-tab":
		a.BottomVisible = true
		a.BottomTab = hb.Payload
		a.Focus = "bottom"
		a.PanelPendingG = false
		if hb.Payload == "problems" {
			a.ensureProblemsVisible()
		}
		if hb.Payload == "terminal" {
			a.ensureTerminal()
		}
		switch hb.Payload {
		case "profiler":
			a.StatusMsg = "Profiler: " + profileModeLabel(a.ProfileMode)
		case "tests":
			a.StatusMsg = fmt.Sprintf("Tests: %s", testModeLabel(a.TestMode))
		default:
			a.StatusMsg = fmt.Sprintf("Focused %s", strings.ToUpper(hb.Payload))
		}
	case "test-mode":
		a.SelectTestMode(testrunner.TestMode(hb.Payload))
	case "test-run":
		mode := a.TestMode
		if hb.Payload != "" {
			mode = testrunner.TestMode(hb.Payload)
		}
		a.RunTestMode(mode, "")
	case "test-stop":
		a.cancelBgJobKind("test")
	case "prof-mode":
		a.SelectProfileMode(testrunner.ProfileMode(hb.Payload))
	case "prof-view":
		a.SelectProfileView(ProfileView(hb.Payload))
	case "prof-size":
		if hb.Payload == "+" {
			a.resizeGraph(1)
		} else {
			a.resizeGraph(-1)
		}
	case "prof-run":
		mode := a.ProfileMode
		if hb.Payload != "" {
			mode = testrunner.ProfileMode(hb.Payload)
		}
		a.ShowFlameProfile(mode)
	case "prof-program":
		a.ProfileProgram()
	case "prof-now":
		a.profileSoFar()
	case "prof-stop":
		a.stopProfiling()
	case "dbg-action":
		a.handleDebugAction(hb.Payload)
	case "dbg-view":
		if a.Debug != nil {
			if hb.Payload == "console" {
				a.OpenDebugConsole()
			} else {
				a.BottomVisible = true
				a.BottomTab = "debugger"
				a.Debug.ActiveSubView = hb.Payload
				a.Focus = "bottom"
				if hb.Payload == "vars" || hb.Payload == "stack" {
					a.ensureDebugVarVisible()
					a.StatusMsg = "Variables"
				} else {
					a.StatusMsg = fmt.Sprintf("Focused Debugger %s", hb.Payload)
				}
			}
		}
	case "dbg-var-toggle":
		if a.Debug != nil {
			a.BottomVisible = true
			a.BottomTab = "debugger"
			a.Focus = "bottom"
			if hb.Line >= 0 {
				a.DebugVarIdx = hb.Line
			}
			rows := a.debugVarRows()
			if a.DebugVarIdx >= 0 && a.DebugVarIdx < len(rows) {
				row := rows[a.DebugVarIdx]
				if row.HasChildren && row.Path != "" {
					exp := a.Debug.ToggleVarExpand(row.Path)
					if exp {
						a.StatusMsg = fmt.Sprintf("Expanded `%s` ▾", row.Path)
					} else {
						a.StatusMsg = fmt.Sprintf("Collapsed `%s` ▸", row.Path)
					}
				} else {
					a.StatusMsg = fmt.Sprintf("Selected %s (%s) = %s", row.Path, row.Type, row.Value)
				}
			}
			a.ensureDebugVarVisible()
		}
	case "dbg-console-input":
		a.OpenDebugConsole()
	case "dbg-frame":
		if a.Debug != nil {
			if idx, err := strconv.Atoi(hb.Payload); err == nil {
				a.Debug.SelectFrame(idx)
				a.DebugVarIdx = 0
				a.DebugVarScroll = 0
				a.syncEditorToActiveDebugFrame()
				a.ensureDebugVarVisible()
			}
		}
	case "dbg-unwatch":
		a.RemoveWatch(hb.Payload)
	case "dbg-goroutine":
		if a.Debug != nil {
			if gid, err := strconv.Atoi(hb.Payload); err == nil && gid > 0 {
				a.StatusMsg = a.Debug.SwitchGoroutine(gid)
				a.DebugVarIdx = 0
				a.DebugVarScroll = 0
				a.syncEditorToActiveDebugFrame()
				a.ensureDebugVarVisible()
			}
		}
	}
}
