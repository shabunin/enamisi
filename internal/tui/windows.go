package tui

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"charm-ide/internal/analysis"
	"charm-ide/internal/editor"
	"charm-ide/internal/ui"
)

// SplitDir represents vertical (left/right) or horizontal (top/bottom) Helix-style window splits.
type SplitDir int

const (
	SplitVertical SplitDir = iota
	SplitHorizontal
)

// EditorWindow represents one independent viewport/pane viewing an open buffer.
// Multiple windows may view different buffers OR the same buffer at independent cursor/scroll positions.
type EditorWindow struct {
	ID         int
	FilePath   string
	Cursor     editor.Pos
	ScrollTop  int
	ScrollLeft int
	Rect       Rect
}

func (a *App) allocWinID() int {
	a.NextWinID++
	return a.NextWinID
}

// ensureWinTree guarantees at least one EditorWindow exists and ActiveWinID is valid.
func (a *App) ensureWinTree() *EditorWindow {
	if a.EditorWins == nil {
		a.EditorWins = make(map[int]*EditorWindow)
	}
	if len(a.EditorWins) == 0 {
		id := a.allocWinID()
		var cur editor.Pos
		scroll := 0
		scrollLeft := 0
		if buf := a.Buffers[a.ActiveFile]; buf != nil {
			cur = buf.Cursor
			scroll = buf.ScrollTop
			scrollLeft = buf.ScrollLeft
		}
		win := &EditorWindow{
			ID:         id,
			FilePath:   a.ActiveFile,
			Cursor:     cur,
			ScrollTop:  scroll,
			ScrollLeft: scrollLeft,
		}
		a.EditorWins[id] = win
		a.ActiveWinID = id
		return win
	}
	if w := a.EditorWins[a.ActiveWinID]; w != nil {
		return w
	}
	wins := a.allWindows()
	if len(wins) > 0 {
		a.ActiveWinID = wins[0].ID
		return wins[0]
	}
	for id, w := range a.EditorWins {
		a.ActiveWinID = id
		return w
	}
	return nil
}

func (a *App) resetWinTree(fp string) {
	a.resetWMTree(fp)
}

func (a *App) allWindows() []*EditorWindow {
	if a.WM != nil {
		edNodes := a.WM.FindByKind("editor")
		if len(edNodes) > 0 {
			out := make([]*EditorWindow, 0, len(edNodes))
			for _, n := range edNodes {
				if id, ok := parseEditorPaneID(n.Pane.ID); ok {
					if w := a.EditorWins[id]; w != nil {
						out = append(out, w)
					}
				}
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	if a.EditorWins != nil {
		if w := a.EditorWins[a.ActiveWinID]; w != nil {
			return []*EditorWindow{w}
		}
		for _, w := range a.EditorWins {
			return []*EditorWindow{w}
		}
	}
	return nil
}

func (a *App) WindowCount() int {
	return len(a.allWindows())
}

func (a *App) findWindow(id int) *EditorWindow {
	if a.EditorWins != nil {
		return a.EditorWins[id]
	}
	return nil
}

func (a *App) activeWindow() *EditorWindow {
	if !a.WMInitialized {
		return a.ensureWinTree()
	}
	if a.EditorWins != nil {
		if w := a.EditorWins[a.ActiveWinID]; w != nil {
			return w
		}
	}
	if wins := a.allWindows(); len(wins) > 0 {
		a.ActiveWinID = wins[0].ID
		return wins[0]
	}
	return nil
}

// syncActiveWindowFromBuffer saves the active buffer's cursor & scroll offset into the active EditorWindow.
func (a *App) syncActiveWindowFromBuffer() {
	win := a.activeWindow()
	if win == nil {
		return
	}
	if a.ActiveFile != "" {
		win.FilePath = a.ActiveFile
	}
	if buf := a.Buffers[win.FilePath]; buf != nil {
		win.Cursor = buf.Cursor
		win.ScrollTop = buf.ScrollTop
		win.ScrollLeft = buf.ScrollLeft
	}
}

// FocusWindow switches keyboard focus to the window with the given ID, preserving independent cursor/scroll per pane.
func (a *App) FocusWindow(id int) bool {
	target := a.findWindow(id)
	if target == nil {
		return false
	}
	a.syncActiveWindowFromBuffer()
	a.showWindow(target)
	return true
}

// showWindow makes a window the one that is worked in, and gives its buffer the cursor that
// the window has. The window that was worked in is to have taken its own from the buffer
// before, if it is still there.
func (a *App) showWindow(target *EditorWindow) {
	a.ActiveWinID = target.ID
	a.ActiveFile = target.FilePath
	a.Focus = "editor"
	a.Overlay = OverlayNone
	if a.MaximizedPanel != "" && a.MaximizedPanel != "editor" {
		a.MaximizedPanel = ""
	}
	if a.WM != nil {
		n := a.WM.FindByPaneID(editorPaneID(target.ID))
		if n == nil {
			n = a.restoreHolding(editorPaneID(target.ID)) // minimized: back where it was
		}
		if n != nil {
			a.WM.Focus(n)
		}
	}
	if target.FilePath != "" {
		buf := a.ensureTab(target.FilePath)
		buf.Cursor = target.Cursor
		buf.ScrollTop = target.ScrollTop
		buf.ScrollLeft = target.ScrollLeft
		buf.Anchor = nil
		buf.Clamp()
	}
	a.StatusMsg = fmt.Sprintf("Window [%d] · %s", a.windowDisplayIndex(target.ID), path.Base(target.FilePath))
}

func (a *App) windowDisplayIndex(id int) int {
	for i, w := range a.allWindows() {
		if w.ID == id {
			return i + 1
		}
	}
	return 1
}

// SplitWindow splits the active window vertically or horizontally inside the unified i3 WMTree.
func (a *App) SplitWindow(dir SplitDir, targetArg string) {
	a.ZenMode = false
	if a.MaximizedPanel != "" && a.MaximizedPanel != "editor" {
		a.MaximizedPanel = ""
	}
	a.syncActiveWindowFromBuffer()
	a.ensureWM()
	curWin := a.activeWindow()
	if curWin == nil {
		newFile := a.ActiveFile
		if arg := strings.TrimSpace(targetArg); arg != "" {
			if fp, exists := a.ResolveProjectFile(arg); exists {
				newFile = fp
			}
		}
		w := a.OpenEditorWindow(newFile)
		if w != nil {
			a.StatusMsg = fmt.Sprintf("Opened Editor window · %s", path.Base(w.FilePath))
		}
		return
	}

	// Determine buffer for new pane (same buffer by default like Helix, or specified file)
	newFile := curWin.FilePath
	newCursor := curWin.Cursor
	newScroll := curWin.ScrollTop
	newScrollLeft := curWin.ScrollLeft
	if arg := strings.TrimSpace(targetArg); arg != "" {
		fp, exists := a.ResolveProjectFile(arg)
		if exists {
			a.ensureTab(fp)
			newFile = fp
			newCursor = editor.Pos{}
			newScroll = 0
			newScrollLeft = 0
		} else {
			initial := ""
			if strings.HasSuffix(fp, ".go") {
				initial = "package main\n\n"
			}
			buf := editor.NewBuffer(fp, initial)
			a.Buffers[fp] = buf
			a.OpenTabs = append(a.OpenTabs, fp)
			newFile = fp
			newCursor = editor.Pos{}
			newScroll = 0
			newScrollLeft = 0
		}
	}

	newWin := &EditorWindow{
		ID:         a.allocWinID(),
		FilePath:   newFile,
		Cursor:     newCursor,
		ScrollTop:  newScroll,
		ScrollLeft: newScrollLeft,
	}
	a.EditorWins[newWin.ID] = newWin

	wmDir := ui.WMLayoutSplitH // Vim/Helix vertical split = side-by-side columns = splith
	if dir == SplitHorizontal {
		wmDir = ui.WMLayoutSplitV // Vim/Helix horizontal split = top/bottom rows = splitv
	}
	// The split is of the group of tabs, and the new window is a group of its own beside it.
	var curNode *ui.WMNode
	if n := a.WM.FindByPaneID(editorPaneID(curWin.ID)); n != nil {
		curNode = groupOf(n)
	}
	if n := a.WM.OpenSplit(curNode, wmDir, ui.WMPane{
		ID:       editorPaneID(newWin.ID),
		Kind:     "editor",
		Title:    path.Base(newFile),
		Closable: true,
	}, 0.5); n != nil && !a.WM.IsFloating(n) {
		a.WM.Wrap(n, ui.WMLayoutTabbed)
	}

	a.ActiveWinID = newWin.ID
	a.ActiveFile = newWin.FilePath
	a.Focus = "editor"
	if buf := a.ActiveBuffer(); buf != nil {
		buf.Cursor = newWin.Cursor
		buf.ScrollTop = newWin.ScrollTop
		buf.ScrollLeft = newWin.ScrollLeft
		buf.Clamp()
	}
	dirName := "Vertical"
	if dir == SplitHorizontal {
		dirName = "Horizontal"
	}
	a.StatusMsg = fmt.Sprintf("%s split -> Window [%d] %s (%d panes)", dirName, a.windowDisplayIndex(newWin.ID), path.Base(newWin.FilePath), a.WindowCount())
}

// CloseActiveWindow closes the currently focused split window (keeping its buffer open in memory like Helix).
// Returns true if a split window was closed, or false if only 1 window remained.
func (a *App) CloseActiveWindow() bool {
	return a.CloseWindowByID(a.ActiveWinID)
}

// CloseWindowByID removes any editor window (including the last one) and syncs focus cleanly.
func (a *App) CloseWindowByID(id int) bool {
	a.syncActiveWindowFromBuffer()
	a.ensureWM()
	node := a.WM.FindByPaneID(editorPaneID(id))
	if node == nil {
		return false
	}
	a.WM.Remove(node)
	delete(a.EditorWins, id)

	rem := a.allWindows()
	if len(rem) == 0 {
		a.ActiveWinID = 0
		if a.MaximizedPanel == "editor" {
			a.MaximizedPanel = ""
		}
		a.syncFocusFromWM()
		a.StatusMsg = "Closed Editor window (click a file or Open Editor to reopen)"
		return true
	}

	if a.ActiveWinID == id || a.findWindow(a.ActiveWinID) == nil {
		// The window that was worked in is gone, and has its cursor: the one that is worked
		// in now is not given the file and the cursor of that one.
		next := rem[0]
		if f := a.WM.Focused(); f != nil && f.Leaf() && f.Pane.Kind == "editor" {
			if w := a.findWindowByPaneID(f.Pane.ID); w != nil {
				next = w
			}
		}
		a.showWindow(next)
	}
	a.StatusMsg = fmt.Sprintf("Closed editor window (%d remaining)", len(rem))
	return true
}

// CloseOtherWindows implements :only / :wo / Space w o.
func (a *App) CloseOtherWindows() {
	a.syncActiveWindowFromBuffer()
	win := a.activeWindow()
	if win == nil {
		return
	}
	wins := a.allWindows()
	if len(wins) <= 1 {
		a.StatusMsg = "Already on a single window"
		return
	}
	closed := 0
	for _, w := range wins {
		if w.ID == win.ID {
			continue
		}
		if n := a.WM.FindByPaneID(editorPaneID(w.ID)); n != nil {
			a.WM.Remove(n)
		}
		delete(a.EditorWins, w.ID)
		closed++
	}
	a.FocusWindow(win.ID)
	a.StatusMsg = fmt.Sprintf("Closed %d other split window(s)", closed)
}

// CycleWindow cycles active window focus forward or backward (Space w w / Space w W).
func (a *App) CycleWindow(delta int) {
	a.ensureWM()
	if n := a.WM.FocusStep(delta); n != nil && n.Leaf() {
		a.focusWMNode(n)
	}
}

// TransposeSplit flips the parent split of the active pane between Horizontal and Vertical.
func (a *App) TransposeSplit() {
	a.ensureWM()
	cur := a.activeWMNode()
	next := a.WM.ToggleLayout(cur, "split")
	a.StatusMsg = "Split -> " + strings.ToUpper(next.String())
}

// ResizeSplit adjusts the active pane's share in the layout tree (delta == 0 equalizes all splits).
func (a *App) ResizeSplit(delta float64) {
	a.ensureWM()
	if delta == 0 {
		a.WM.Equalize()
		a.StatusMsg = "Equalized pane sizes"
		return
	}
	cur := a.activeWMNode()
	if !a.WM.ResizePercent(cur, true, delta) {
		a.WM.ResizePercent(cur, false, delta)
	}
	a.StatusMsg = "Resized pane (= to equalize)"
}

func (a *App) isWindowMode() bool {
	if a.Vim != nil && a.Vim.Mode == editor.VimWindow {
		return true
	}
	return a.VimMode == editor.VimWindow
}

// EnterWindowMode activates persistent WINDOW mode for focusing, moving, rearranging, splitting, and resizing panes.
func (a *App) EnterWindowMode() {
	a.ensureWM()
	a.ZenMode = false
	a.Overlay = OverlayNone
	a.HelixLeader = ""
	a.PanelPendingG = false
	if a.Vim == nil {
		a.Vim = editor.NewVimState()
	}
	a.Vim.ClearPending()
	a.Vim.Mode = editor.VimWindow
	a.VimMode = editor.VimWindow
	a.StatusMsg = ""
}

// ExitWindowMode returns from WINDOW mode to NORMAL mode on whichever pane is currently focused.
func (a *App) ExitWindowMode() {
	if a.Vim != nil && a.Vim.Mode == editor.VimWindow {
		a.Vim.Mode = editor.VimNormal
	}
	if a.VimMode == editor.VimWindow {
		a.VimMode = editor.VimNormal
	}
	a.StatusMsg = "NORMAL"
}

// handleWindowModeKey handles keys while in persistent WINDOW mode (entered via `Space w`).
func (a *App) handleWindowModeKey(raw string) {
	a.ensureWM()
	if a.wsMovePending { // M was pressed: the digit says where the window goes
		a.wsMovePending = false
		if len(raw) == 1 && raw[0] >= '1' && raw[0] <= '9' {
			a.MoveWindowToWorkspace(int(raw[0] - '1'))
		} else if raw == "\x1b" {
			a.StatusMsg = "Not moved"
		} else {
			a.StatusMsg = "Not moved"
			a.tip("MOVE TO", "M 1-9", "Move the Window to That Workspace")
		}
		return
	}
	cur := a.activeWMNode()
	// A container chosen with a is for the next key only, unless that key chooses again.
	if raw != "a" && raw != "A" {
		defer func() { a.wmSelected = 0 }()
	}
	switch raw {
	case "a":
		a.WMSelectParent()
	case "A":
		a.WMSelectChild()
	case "i":
		a.WMMinimize(nil)
	case "u":
		a.WMRestore(0)
	case "x":
		a.WMToggleMark(nil)
	case "g":
		a.WMUnite(ui.WMLayoutTabbed)
	case "\x1b", "\r", "\n":
		a.ExitWindowMode()
	case ":":
		a.ExitWindowMode()
		a.OpenCommandMenu()
	case "h", "\x1b[D":
		a.WMFocusDir("h")
	case "j", "\x1b[B":
		a.WMFocusDir("j")
	case "k", "\x1b[A":
		a.WMFocusDir("k")
	case "l", "\x1b[C":
		a.WMFocusDir("l")
	case "H", "J", "K", "L":
		a.WMMoveDir(raw)
	case "+", ">":
		a.ResizeSplit(0.08)
	case "-", "<":
		a.ResizeSplit(-0.08)
	case "=":
		a.ResizeSplit(0)
	case "v":
		a.SplitWindow(SplitVertical, "")
	case "s":
		a.SplitWindow(SplitHorizontal, "")
	case "t":
		a.TransposeSplit()
	case "e":
		next := a.WM.ToggleLayout(cur, "all")
		a.StatusMsg = "Layout -> " + strings.ToUpper(next.String())
	case "f":
		a.WMToggleFloating("")
	case "m", "z":
		if cur != nil && cur.Leaf() {
			a.ToggleMaximizePanel(cur.Pane.Kind)
		}
	case "w":
		a.CycleWindow(1)
	case "W":
		a.CycleWindow(-1)
	case "q", "c":
		if !a.WMClosePane("") {
			a.StatusMsg = "No open windows to close"
		} else if len(a.WM.Leaves()) == 0 {
			a.ExitWindowMode()
			a.StatusMsg = "All windows closed — click a button to open one"
			a.tip("NO WINDOWS", "e", "Editor", "p", "Project", "t", "Terminal", "j", "Tasks", "r", "The Layout Again")
		}
	case "o":
		a.CloseOtherWindows()
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		a.ExecuteWorkspaceCommand(raw)
	case "n":
		a.NewWorkspace("")
	case "S":
		a.ExitWindowMode()
		a.openSessionsMenu()
	case "M":
		a.wsMovePending = true
		a.StatusMsg = "Move the window to a workspace"
		a.tip("MOVE TO", "1-9", "That Workspace", "Esc", "Do Not Move It")
	case "]":
		a.ExecuteWorkspaceCommand("next")
	case "[":
		a.ExecuteWorkspaceCommand("prev")
	case "\t":
		a.ExecuteWorkspaceCommand("last")
	}
}

// OpenBufferPicker opens the Helix-style Buffer Picker (`Space b` / `:buffers` / `:b` / `:ls`).
func (a *App) OpenBufferPicker() {
	var items []PaletteItem
	for i, fp := range a.OpenTabs {
		rel := strings.TrimPrefix(fp, a.ProjectRoot+"/")
		flags := " "
		if fp == a.ActiveFile {
			flags = "*"
		}
		linesCount := 0
		if buf, ok := a.Buffers[fp]; ok && buf != nil {
			if buf.Dirty {
				flags += "+"
			}
			linesCount = len(buf.Lines)
		}
		items = append(items, PaletteItem{
			ID:       "open-file",
			Label:    fmt.Sprintf("%s %s", flags, rel),
			Detail:   fmt.Sprintf("buf #%d · %d lines", i+1, linesCount),
			Category: "Buffer",
			FilePath: fp,
		})
	}
	a.PaletteItems = items
	a.Overlay = OverlayBuffers
	a.OverlayQuery = ""
	a.OverlayIdx = 0
}

// renderWindowPane renders a single EditorWindow pane (used for both single-window and split views).
func (a *App) renderWindowPane(win *EditorWindow, winIdx, totalWins int) []string {
	r := win.Rect
	isActiveWin := win.ID == a.ActiveWinID && a.Focus == "editor"
	isDebugMode := a.isDebugMode()

	th := currentTheme()
	border := th.BorderInactive
	if isActiveWin {
		if a.isWindowMode() {
			border = "\x1b[38;5;81m"
		} else if isDebugMode {
			border = "\x1b[38;5;214m"
		} else {
			border = th.Accent
		}
	} else if win.ID == a.ActiveWinID {
		border = "\x1b[38;5;245m"
	}

	var buf *editor.Buffer
	if win.FilePath != "" {
		buf = a.ensureTab(win.FilePath)
	}
	lines := make([]string, r.H)

	// Per-window cursor & scroll (active window reflects live buffer; inactive windows use their own independent snapshot)
	winCursor := win.Cursor
	winScroll := win.ScrollTop
	winScrollLeft := win.ScrollLeft
	if win.ID == a.ActiveWinID && buf != nil {
		winCursor = buf.Cursor
		winScroll = buf.ScrollTop
		winScrollLeft = buf.ScrollLeft
		win.Cursor = winCursor
		win.ScrollTop = winScroll
	}
	if buf != nil {
		if winScroll < 0 {
			winScroll = 0
		}
		if len(buf.Lines) > 0 && winScroll >= len(buf.Lines) {
			winScroll = len(buf.Lines) - 1
		}
	}

	// Title bar with [idx] when split, [DEBUG·RO] when in Debug mode, clickable focus & F Jump Hint
	fileTitle := "No file open"
	plainTitle := "Editor"
	if buf != nil {
		rel := strings.TrimPrefix(buf.FilePath, a.ProjectRoot+"/")
		if totalWins > 1 {
			plainTitle = fmt.Sprintf("[%d] %s", winIdx, rel)
		} else {
			plainTitle = rel
		}
		dirty := ""
		if buf.Dirty {
			dirty = " \x1b[38;5;214m●\x1b[0m"
		}
		dbgTag := ""
		if isActiveWin && isDebugMode {
			dbgTag = " " + ui.Badge("DEBUG·RO", ui.VariantDanger)
		}
		if isActiveWin {
			fileTitle = fmt.Sprintf(" \x1b[1;38;5;255m%s\x1b[0m%s%s ", plainTitle, dirty, dbgTag)
		} else {
			fileTitle = fmt.Sprintf(" \x1b[38;5;248m%s\x1b[0m%s ", plainTitle, dirty)
		}
	}

	focusKind := "panel-focus"
	focusPayload := "editor"
	if totalWins > 1 {
		focusKind = "win-focus"
		focusPayload = strconv.Itoa(win.ID)
	}
	if hintLbl, ok := a.uiHintFor(focusKind, focusPayload); ok {
		fileTitle = a.formatHintBadge(hintLbl, false) + fmt.Sprintf("\x1b[1;48;5;53;38;5;231m %s \x1b[0m", plainTitle)
	}

	// Unified window title-bar controls on every editor window: [⤢] [×]
	maxPayload := "editor"
	if totalWins > 1 && win.ID != a.ActiveWinID {
		maxPayload = editorPaneID(win.ID)
	}
	rightBadge := a.windowRightControls("editor", maxPayload, "win-close", strconv.Itoa(win.ID), r.Y, r.X, r.W)

	title := a.paneTitle(r, r.X+r.W-3-ui.VisibleWidth(rightBadge), func() string {
		maxEdTitleW := maxInt(1, r.W-5-ui.VisibleWidth(rightBadge))
		edTitleEnd := r.X + 2 + minInt(ui.VisibleWidth(fileTitle), maxEdTitleW) - 1
		if edTitleEnd >= r.X+2 {
			a.addHitbox(r.Y, r.X+2, edTitleEnd, focusKind, focusPayload, 0)
		}
		return fileTitle
	})
	lines[0] = ui.BoxTopWithRight(title, rightBadge, r.W, border)

	innerW := r.W - 2
	visH := r.H - 2

	// Horizontal scroll auto-tracking for cursor column inside the editor pane
	gutterWEstimate := 7
	if a.Settings.LineNumbers == "off" {
		gutterWEstimate = 4
	}
	codeAreaW := maxInt(1, innerW-gutterWEstimate-1)
	if buf != nil && winCursor.Line >= 0 && winCursor.Line < len(buf.Lines) {
		curDispCol := byteColToDisplayCol(buf.Lines[winCursor.Line], winCursor.Col, currentTabWidth())
		winScrollLeft = scrolledLeft(winScrollLeft, curDispCol, codeAreaW)
	}
	if winScrollLeft < 0 {
		winScrollLeft = 0
	}
	win.ScrollLeft = winScrollLeft
	if win.ID == a.ActiveWinID && buf != nil {
		buf.ScrollLeft = winScrollLeft
	}

	targetByLine := make(map[int]analysis.RunTarget)
	for _, t := range a.RunTargets[win.FilePath] {
		targetByLine[t.Line] = t
	}
	diagByLine := make(map[int]analysis.Diagnostic) // the gravest of each line
	diagsByLine := make(map[int][]analysis.Diagnostic)
	for _, d := range a.Diagnostics[win.FilePath] {
		diagsByLine[d.Line] = append(diagsByLine[d.Line], d)
		if had, exists := diagByLine[d.Line]; !exists || severityRank(d.Severity) < severityRank(had.Severity) {
			diagByLine[d.Line] = d
		}
	}

	debugActiveLine := -1
	if a.Debug != nil && a.Debug.Active {
		if fr := a.Debug.ActiveFrame(); fr != nil && fr.FilePath == win.FilePath {
			debugActiveLine = fr.Line
		}
	}

	var selStartPos, selEndPos editor.Pos
	hasSel := false
	var block editor.Block
	hasBlock := false
	if isActiveWin && buf != nil {
		selStartPos, selEndPos, hasSel = buf.SelectionBounds()
		if block, hasBlock = a.Vim.Block(buf); hasBlock {
			hasSel = true
		}
	}

	codeHintsByLine := a.collectInlineCodeHintsForWindow(win.ID)
	var lensHints map[string]string
	if win.ID == a.ActiveWinID {
		lensHints = a.collectInlineLensHints()
	}

	var shown []int // the lines that are on the screen: those in a closed fold are not
	if buf != nil {
		shown = buf.VisibleLines(winScroll, visH)
	}
	for i := 0; i < visH; i++ {
		screenRow := r.Y + 1 + i
		if i >= len(shown) {
			lines[i+1] = BoxRow("\x1b[38;5;237m  ~\x1b[0m", r.W, border)
			continue
		}
		lineIdx := shown[i]
		lineNum := lineIdx + 1

		gutterMark := a.composeGutterMark(buf.FilePath, lineNum, debugActiveLine, diagByLine)

		gutter, gutterW := a.formatGutterCover(buf.FilePath, lineIdx, winCursor.Line, gutterMark, isActiveWin, isDebugMode, a.coverOf(buf, lineNum))
		if hintLbl, ok := a.lineHintFor(win.ID, lineIdx); ok {
			gutter = a.formatLineHintGutter(buf.FilePath, lineNum, gutterMark, hintLbl, false)
		}

		sCol, eCol := -1, -1
		if hasSel && lineIdx >= selStartPos.Line && lineIdx <= selEndPos.Line {
			if lineIdx == selStartPos.Line {
				sCol = selStartPos.Col
			} else {
				sCol = 0
			}
			if lineIdx == selEndPos.Line {
				eCol = selEndPos.Col
			} else {
				eCol = len(buf.Lines[lineIdx])
			}
		}
		if hasBlock {
			sCol, eCol = blockSelection(block, buf.Lines[lineIdx], lineIdx)
		}

		// Highlight current token under cursor (and keep it highlighted while Quick Actions / Rename popup is open!)
		showCur := isActiveWin && a.Overlay == OverlayNone && lineIdx == winCursor.Line
		showTokHighlight := a.Settings.HighlightOccurrences && isActiveWin && !hasSel && (a.Overlay == OverlayNone || a.Overlay == OverlayCodeActions || a.Overlay == OverlayRename)
		tokStart, tokEnd := -1, -1
		matchWord := ""
		if showTokHighlight && winCursor.Line >= 0 && winCursor.Line < len(buf.Lines) {
			if w, ts, te := analysis.TokenBoundsAt(buf.Lines[winCursor.Line], 0, winCursor.Col); w != "" {
				matchWord = w
				if lineIdx == winCursor.Line {
					tokStart, tokEnd = ts, te
				}
			}
		}
		var lineHints map[int]InlineHint
		if codeHintsByLine != nil {
			lineHints = codeHintsByLine[lineIdx]
		}
		codeStyled, skipCols := highlightVisible(buf.FilePath, buf.Lines[lineIdx], winScrollLeft, maxInt(1, innerW-gutterW), sCol, eCol, tokStart, tokEnd, matchWord, winCursor.Col, showCur, a.FindQuery, lineHints, a.semTokensFor(buf.FilePath, lineIdx),
			a.problemMarks(buf.Lines[lineIdx], diagsByLine[lineIdx+1], isActiveWin && lineIdx == winCursor.Line))
		if skipCols > 0 {
			codeStyled = ui.SliceANSI(codeStyled, skipCols, maxInt(1, innerW-gutterW))
		}
		if f, closed := buf.FoldAt(lineIdx); closed {
			codeStyled += foldMark(f)
		}

		// Highlight the active debugger execution line across the pane!
		if lineNum == debugActiveLine && !showCur && lineHints == nil {
			codeStyled = "\x1b[48;5;52m" + codeStyled + "\x1b[0m"
		}

		// Inline clickable code lenses on active window (or wide enough split pane)
		lensStr := ""
		if rt, ok := targetByLine[lineNum]; ok && a.Settings.ShowCodeLenses && win.ID == a.ActiveWinID && innerW >= 46 && winScrollLeft == 0 {
			codeW := VisibleWidth(codeStyled)
			lensStartCol := r.X + 1 + gutterW + codeW + 2
			lensTag := func(kind, name string, bgCode int) string {
				if lensHints == nil {
					return ""
				}
				if lbl, ok := lensHints[fmt.Sprintf("%d|%s|%s", lineNum, kind, name)]; ok {
					return a.formatColorBadge(lbl, bgCode, "")
				}
				return ""
			}
			switch rt.Kind {
			case analysis.TargetMain:
				runBadge := lensTag("btn-run", rt.Name, 40) + "\x1b[1;48;5;22;38;5;120m ▶ Run \x1b[0m"
				dbgBadge := lensTag("btn-debug", rt.Name, 45) + "\x1b[1;48;5;24;38;5;81m ◆ Debug \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+6, "btn-run", rt.Name, lineNum)
				if analysis.IsHTTPFile(buf.FilePath) {
					lensStr = "  " + runBadge
				} else {
					a.addHitbox(screenRow, lensStartCol+8, lensStartCol+16, "btn-debug", rt.Name, lineNum)
					lensStr = "  " + runBadge + " " + dbgBadge
				}
			case analysis.TargetTest:
				runBadge := lensTag("btn-run", rt.Name, 40) + "\x1b[1;48;5;22;38;5;120m ▶ Run \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+6, "btn-run", rt.Name, lineNum)
				if rt.HasRace {
					raceBadge := lensTag("btn-race", rt.Name, 203) + "\x1b[1;48;5;52;38;5;203m ⚑ Race \x1b[0m"
					a.addHitbox(screenRow, lensStartCol+8, lensStartCol+15, "btn-race", rt.Name, lineNum)
					lensStr = "  " + runBadge + " " + raceBadge
				} else {
					lensStr = "  " + runBadge
				}
			case analysis.TargetBench:
				benchBadge := lensTag("btn-bench", rt.Name, 214) + "\x1b[1;48;5;94;38;5;221m ★ Bench \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+8, "btn-bench", rt.Name, lineNum)
				lensStr = "  " + benchBadge
			case analysis.TargetFuzz:
				fuzzBadge := lensTag("btn-fuzz", rt.Name, 177) + "\x1b[1;48;5;54;38;5;183m ◈ Fuzz \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+7, "btn-fuzz", rt.Name, lineNum)
				lensStr = "  " + fuzzBadge
			case analysis.TargetExample:
				exBadge := lensTag("btn-run", rt.Name, 40) + "\x1b[1;48;5;22;38;5;120m ▶ Example \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+10, "btn-run", rt.Name, lineNum)
				lensStr = "  " + exBadge
			}
		}

		rowContent := gutter + codeStyled + lensStr
		if hint := a.inlayHintFor(buf.FilePath, lineIdx, buf.Lines[lineIdx]); hint != "" && winScrollLeft == 0 && !isDebugMode && VisibleWidth(rowContent)+VisibleWidth(hint) < innerW {
			rowContent += hint
		}
		if dbgInline := a.inlineDebugVarsSuffix(buf.FilePath, lineNum, buf.Lines[lineIdx]); dbgInline != "" && VisibleWidth(rowContent)+VisibleWidth(dbgInline) < innerW {
			rowContent += dbgInline
		} else if d, ok := diagByLine[lineNum]; ok && VisibleWidth(rowContent)+len(d.Message)+6 < innerW &&
			(d.Severity != analysis.SevInfo || isActiveWin && lineIdx == winCursor.Line) {
			// A suggestion is told on the line the cursor is on; what is wrong, everywhere.
			color := "\x1b[38;5;214m"
			switch d.Severity {
			case analysis.SevError:
				color = "\x1b[38;5;203m"
			case analysis.SevInfo:
				color = "\x1b[38;5;244m"
			}
			rowContent += "   " + color + "← " + d.Message + "\x1b[0m"
		} else if blameInline := a.inlineGitBlameSuffix(buf.FilePath, lineNum); blameInline != "" && VisibleWidth(rowContent)+VisibleWidth(blameInline) < innerW {
			rowContent += blameInline
		}
		if a.Settings.HighlightCurrentLine && isActiveWin && lineIdx == winCursor.Line && lineNum != debugActiveLine {
			rowContent = th.CurLineBg + ui.FitANSI(rowContent, innerW) + "\x1b[0m"
		}
		lines[i+1] = ui.BoxRow(rowContent, r.W, border)
	}

	footer := " \x1b[38;5;244mEnter Actions · f Jump · Space w Window · : Cmd\x1b[0m "
	if isActiveWin && isDebugMode {
		footer = " \x1b[1;38;5;214mDEBUG:\x1b[38;5;252m n Next · s Step · o Out · c Cont · r Back · b Brk · p Print · x Stop\x1b[0m "
	} else if totalWins > 1 {
		footer = fmt.Sprintf(" \x1b[38;5;244mWin %d/%d · Ln %d, Col %d · Space w Window\x1b[0m ", winIdx, totalWins, winCursor.Line+1, winCursor.Col+1)
	}
	lines[r.H-1] = ui.BoxBottom(footer, r.W, border)
	return lines
}

// collectInlineCodeHintsForWindow returns inline code hints scoped to a specific split window ID.
func (a *App) collectInlineCodeHintsForWindow(winID int) map[int]map[int]InlineHint {
	if a.Overlay != OverlayVimperator {
		return nil
	}
	wantWin := strconv.Itoa(winID)
	out := make(map[int]map[int]InlineHint)
	for _, t := range a.VimpTargets {
		if !t.IsCode {
			continue
		}
		if t.Payload != "" && t.Payload != wantWin {
			continue
		}
		if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
			continue
		}
		if out[t.Line] == nil {
			out[t.Line] = make(map[int]InlineHint)
		}
		linkBg := "\x1b[48;5;58;4m"
		if a.VimpPrefix != "" && len(a.VimpPrefix) < len(t.Label) {
			linkBg = "\x1b[48;5;22;4m"
		}
		out[t.Line][t.DisplayCol] = InlineHint{
			Badge:      a.formatHintBadge(t.Label, true),
			SymbolLen:  len([]rune(t.Symbol)),
			LinkBgANSI: linkBg,
		}
	}
	return out
}
