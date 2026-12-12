package tui

import (
	"fmt"
	"strconv"
	"strings"

	"charm-ide/internal/editor"
	"charm-ide/internal/testrunner"
	"charm-ide/internal/ui"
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
func (a *App) HandleMouse(kind string, col, row int, shiftKey bool) {
	if !a.InIDE {
		return
	}
	if kind == "release" {
		a.mouseDrag = mouseDragState{}
		return
	}
	if kind == "drag" {
		if !a.mouseDrag.Active || a.WM == nil {
			return
		}
		dx := col - a.mouseDrag.LastCol
		dy := row - a.mouseDrag.LastRow
		if dx == 0 && dy == 0 {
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

	// Check registered interactive hitboxes top-down (overlays & floating panes are appended last so they win)
	for i := len(a.Hitboxes) - 1; i >= 0; i-- {
		if topIsFloating && a.wmFloatHitboxStart >= 0 && i < a.wmFloatHitboxStart {
			break
		}
		hb := a.Hitboxes[i]
		if hb.Row == row && col >= hb.ColStart && col <= hb.ColEnd {
			a.executeHitbox(hb)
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
		case "sidebar":
			a.WM.Focus(topWMNode)
			if a.SidebarTab == "git" {
				a.Focus = "git"
				a.Overlay = OverlayNone
				a.Render()
				return
			}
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
		case "bottom":
			a.WM.Focus(topWMNode)
			a.FocusPanel("bottom")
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
	edLeft := targetRect.X + 1
	if a.ZenMode {
		edTop = targetRect.Y
		edBot = targetRect.Y + targetRect.H
		edLeft = targetRect.X
	}
	a.Focus = "editor"
	if a.Overlay == OverlayDocScanProgress && a.DocScan.Active {
		a.SendDocScanToBackground()
	} else {
		a.Overlay = OverlayNone
	}
	if row >= edTop && row < edBot {
		buf := a.ActiveBuffer()
		if buf != nil {
			targetLine := -1
			if shown := buf.VisibleLines(buf.ScrollTop, row-edTop+1); len(shown) == row-edTop+1 {
				targetLine = shown[row-edTop] // the line on that row: a closed fold takes one
			}
			if targetLine >= 0 && targetLine < len(buf.Lines) {
				relX := col - edLeft
				gutterClickW := 6
				codeOffset := 7
				if a.ZenMode {
					gw := a.zenGutterWidth()
					gutterClickW = gw - 1
					codeOffset = gw
				} else if a.Settings.LineNumbers == "off" {
					gutterClickW = 3
					codeOffset = 4
				}
				if relX < gutterClickW {
					// Gutter click toggles breakpoint!
					a.toggleBreakpoint(buf.FilePath, targetLine+1)
				} else {
					dispCol := relX - codeOffset + buf.ScrollLeft
					if dispCol < 0 {
						dispCol = 0
					}
					codeCol := displayColToByteCol(buf.Lines[targetLine], dispCol, currentTabWidth())
					if shiftKey && !a.isDebugMode() {
						if buf.Anchor == nil {
							cur := buf.Cursor
							buf.Anchor = &cur
						}
					} else {
						buf.Anchor = nil
					}
					buf.Cursor = editor.Pos{Line: targetLine, Col: codeCol}
					buf.Clamp()
					a.syncActiveWindowFromBuffer()
				}
			}
		}
	}
}

func (a *App) executeHitbox(hb Hitbox) {
	// 1. Interactive modal hitboxes run BEFORE clearing Overlay so modal controls keep the modal open.
	switch hb.Kind {
	case "modal-body":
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
		for i, f := range a.Files {
			if f == hb.Payload {
				a.ExplorerIdx = i
				break
			}
		}
		if a.MaximizedPanel == "explorer" {
			a.MaximizedPanel = ""
		}
		a.OpenFile(hb.Payload)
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
			a.CloseWindowByID(id)
		}
	case "wm-focus":
		a.ensureWM()
		if n := a.WM.FindByPaneID(hb.Payload); n != nil {
			a.focusWMNode(n)
		}
	case "wm-float":
		a.WMToggleFloating(hb.Payload)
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
	case "btn-bench":
		a.RunTestMode(testrunner.ModeBench, hb.Payload)
	case "btn-race":
		a.RunTestMode(testrunner.ModeRace, hb.Payload)
	case "btn-fuzz":
		a.RunTestMode(testrunner.ModeFuzz, hb.Payload)
	case "btn-flame":
		a.ShowFlameProfile(a.ProfileMode)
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
			a.StatusMsg = fmt.Sprintf("Profiler: %s", profileModeLabel(a.ProfileMode))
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
	case "prof-run":
		mode := a.ProfileMode
		if hb.Payload != "" {
			mode = testrunner.ProfileMode(hb.Payload)
		}
		a.ShowFlameProfile(mode)
	case "prof-stop":
		a.cancelBgJobKind("flame")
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
					a.StatusMsg = "Variables list — ↑/↓ select · Enter/→ expand · ← parent · m set · w watch · > console · Esc editor"
				} else {
					a.StatusMsg = fmt.Sprintf("Focused Debugger %s — Esc editor", hb.Payload)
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
					a.StatusMsg = fmt.Sprintf("Selected %s (%s) = %s  (↑/↓ move · m set · w watch · Esc editor)", row.Path, row.Type, row.Value)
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
