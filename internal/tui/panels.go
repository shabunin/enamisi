package tui

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/testrunner"
	"github.com/shabunin/enamisi/internal/ui"
)

var bottomTabOrder = []string{"problems", "debugger", "profiler", "tests", "terminal", "output"}

// severityRank orders diagnostics by how much they matter: errors, warnings, suggestions.
func severityRank(sev analysis.DiagnosticSeverity) int {
	switch sev {
	case analysis.SevError:
		return 0
	case analysis.SevInfo:
		return 2
	}
	return 1
}

// allDiagnostics returns the diagnostics of the project as Problems lists them: what is wrong
// first, then what may be, then what could be written better; each by file and line.
func (a *App) allDiagnostics() []analysis.Diagnostic {
	var out []analysis.Diagnostic
	for _, list := range a.Diagnostics {
		out = append(out, list...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if rx, ry := severityRank(x.Severity), severityRank(y.Severity); rx != ry {
			return rx < ry
		}
		if x.FilePath != y.FilePath {
			return x.FilePath < y.FilePath
		}
		if x.Line != y.Line {
			return x.Line < y.Line
		}
		return x.Col < y.Col
	})
	return out
}

// problemCount returns how many diagnostics are problems: errors and warnings, not suggestions.
func (a *App) problemCount() int {
	n := 0
	for _, list := range a.Diagnostics {
		for _, d := range list {
			if d.Severity != analysis.SevInfo {
				n++
			}
		}
	}
	return n
}

// sidebarSlotCounts returns the visible row counts for the file tree and symbol outline inside SidebarRect.
func (a *App) sidebarSlotCounts(r Rect) (fileSlots, outlineSlots int) {
	innerH := r.H - 2
	if innerH <= 0 {
		return 0, 0
	}
	fileSlots = innerH * 62 / 100
	if fileSlots < 4 {
		fileSlots = innerH
	}
	outlineSlots = innerH - fileSlots - 1
	if outlineSlots < 0 {
		outlineSlots = 0
	}
	return fileSlots, outlineSlots
}

func (a *App) activeOutlineSymbols() []analysis.Symbol {
	if a.Index == nil {
		return nil
	}
	return a.Index.ByFile[a.ActiveFile]
}

func (a *App) ensureExplorerVisible() {
	rows := len(a.explorerRows())
	if rows == 0 {
		a.ExplorerIdx = 0
		a.ExplorerScroll = 0
		return
	}
	a.ExplorerIdx = clampInt(a.ExplorerIdx, 0, rows-1)
	fileSlots, _ := a.sidebarSlotCounts(a.Layout.SidebarRect)
	if fileSlots < 1 {
		fileSlots = 12
	}
	if a.ExplorerIdx < a.ExplorerScroll {
		a.ExplorerScroll = a.ExplorerIdx
	} else if a.ExplorerIdx >= a.ExplorerScroll+fileSlots {
		a.ExplorerScroll = a.ExplorerIdx - fileSlots + 1
	}
	maxScroll := maxInt(0, rows-fileSlots)
	a.ExplorerScroll = clampInt(a.ExplorerScroll, 0, maxScroll)
}

func (a *App) ensureOutlineVisible() {
	syms := a.activeOutlineSymbols()
	if len(syms) == 0 {
		a.OutlineIdx = 0
		a.OutlineScroll = 0
		return
	}
	a.OutlineIdx = clampInt(a.OutlineIdx, 0, len(syms)-1)
	_, outlineSlots := a.sidebarSlotCounts(a.Layout.SidebarRect)
	if outlineSlots < 1 {
		outlineSlots = 6
	}
	if a.OutlineIdx < a.OutlineScroll {
		a.OutlineScroll = a.OutlineIdx
	} else if a.OutlineIdx >= a.OutlineScroll+outlineSlots {
		a.OutlineScroll = a.OutlineIdx - outlineSlots + 1
	}
	maxScroll := maxInt(0, len(syms)-outlineSlots)
	a.OutlineScroll = clampInt(a.OutlineScroll, 0, maxScroll)
}

func (a *App) ensureProblemsVisible() {
	diags := a.allDiagnostics()
	if len(diags) == 0 {
		a.ProblemsIdx = 0
		a.ProblemsScroll = 0
		return
	}
	a.ProblemsIdx = clampInt(a.ProblemsIdx, 0, len(diags)-1)
	visH := maxInt(1, a.Layout.BottomRect.H-2)
	if a.ProblemsIdx < a.ProblemsScroll {
		a.ProblemsScroll = a.ProblemsIdx
	} else if a.ProblemsIdx >= a.ProblemsScroll+visH {
		a.ProblemsScroll = a.ProblemsIdx - visH + 1
	}
	maxScroll := maxInt(0, len(diags)-visH)
	a.ProblemsScroll = clampInt(a.ProblemsScroll, 0, maxScroll)
}

func (a *App) debugVarRows() []debugger.VarTreeRow {
	if a.Debug == nil {
		return nil
	}
	return a.Debug.FlattenFrameVarTree(a.Debug.ActiveFrame())
}

func (a *App) debugVarVisibleRows() int {
	// BottomRect minus 2 border lines, 1 toolbar row, 1 step banner row
	h := a.Layout.BottomRect.H - 4
	if h < 1 {
		return 6
	}
	return h
}

func (a *App) ensureDebugVarVisible() {
	rows := a.debugVarRows()
	if len(rows) == 0 {
		a.DebugVarIdx = 0
		a.DebugVarScroll = 0
		return
	}
	a.DebugVarIdx = clampInt(a.DebugVarIdx, 0, len(rows)-1)
	visRows := a.debugVarVisibleRows()
	if a.DebugVarIdx < a.DebugVarScroll {
		a.DebugVarScroll = a.DebugVarIdx
	} else if a.DebugVarIdx >= a.DebugVarScroll+visRows {
		a.DebugVarScroll = a.DebugVarIdx - visRows + 1
	}
	maxScroll := maxInt(0, len(rows)-visRows)
	a.DebugVarScroll = clampInt(a.DebugVarScroll, 0, maxScroll)
}

func parentDebugVarIndex(idx int, rows []debugger.VarTreeRow) int {
	if idx <= 0 || idx >= len(rows) {
		return idx
	}
	curDepth := rows[idx].Depth
	if curDepth <= 0 {
		return idx
	}
	for i := idx - 1; i >= 0; i-- {
		if rows[i].Depth < curDepth {
			return i
		}
	}
	return idx
}

func (a *App) bottomScrollOffset(tab string) int {
	if a.BottomScroll == nil {
		return 0
	}
	return a.BottomScroll[tab]
}

func (a *App) setBottomScrollOffset(tab string, off int) {
	if a.BottomScroll == nil {
		a.BottomScroll = make(map[string]int)
	}
	if off < 0 {
		off = 0
	}
	a.BottomScroll[tab] = off
}

func (a *App) activePanelGroup() string {
	switch a.Focus {
	case "explorer", "outline", "git":
		return "explorer"
	case "bottom":
		return "bottom"
	case "tasks":
		return "tasks"
	default:
		return "editor"
	}
}

// FocusPanel focuses a named panel or bottom sub-tab, making it visible and restoring maximized state if needed.
func (a *App) FocusPanel(target string) {
	a.PanelPendingG = false
	a.PendingLeader = ""
	a.Overlay = OverlayNone

	switch strings.ToLower(strings.TrimSpace(target)) {
	case "explorer", "files", "tree", "sidebar":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "explorer" {
			a.MaximizedPanel = ""
		}
		a.SidebarVisible = true
		a.SidebarTab = "project"
		a.Focus = "explorer"
		a.ensureExplorerVisible()
		a.StatusMsg = "Explorer"
	case "outline", "symbols":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "explorer" {
			a.MaximizedPanel = ""
		}
		a.SidebarVisible = true
		a.SidebarTab = "project"
		a.Focus = "outline"
		a.ensureOutlineVisible()
		a.StatusMsg = "Outline"
	case "git", "vcs", "scm":
		a.OpenGitPanel(a.Git.Tab)
	case "editor", "code":
		if a.MaximizedPanel != "" && a.MaximizedPanel != "editor" {
			a.MaximizedPanel = ""
		}
		if a.WindowCount() == 0 {
			a.OpenEditorWindow(a.ActiveFile)
		}
		a.Focus = "editor"
		a.StatusMsg = "Editor"
	case "bottom", "panel":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "bottom" {
			a.MaximizedPanel = ""
		}
		a.BottomVisible = true
		a.Focus = "bottom"
		a.StatusMsg = a.panelTitle(a.BottomTab)
	case "problems", "diagnostics", "errors":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "bottom" {
			a.MaximizedPanel = ""
		}
		a.BottomVisible = true
		a.BottomTab = "problems"
		a.Focus = "bottom"
		a.ensureProblemsVisible()
		a.StatusMsg = fmt.Sprintf("Problems (%d)", a.problemCount())
	case "tests", "test", "bench", "race":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "bottom" {
			a.MaximizedPanel = ""
		}
		a.BottomVisible = true
		a.BottomTab = "tests"
		a.Focus = "bottom"
		a.StatusMsg = fmt.Sprintf("Tests: %s", testModeLabel(a.TestMode))
	case "debugger", "debug":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "bottom" {
			a.MaximizedPanel = ""
		}
		a.BottomVisible = true
		a.BottomTab = "debugger"
		a.Focus = "bottom"
		a.StatusMsg = "Debugger"
	case "profiler", "flame":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "bottom" {
			a.MaximizedPanel = ""
		}
		a.BottomVisible = true
		a.BottomTab = "profiler"
		a.Focus = "bottom"
		a.StatusMsg = "Profiler: " + profileModeLabel(a.ProfileMode)
	case "terminal", "term":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "bottom" {
			a.MaximizedPanel = ""
		}
		a.BottomVisible = true
		a.BottomTab = "terminal"
		a.Focus = "bottom"
		a.ensureTerminal()
		a.StatusMsg = "Terminal"
	case "output":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "bottom" {
			a.MaximizedPanel = ""
		}
		a.BottomVisible = true
		a.BottomTab = "output"
		a.Focus = "bottom"
		a.StatusMsg = "Output"
	case "tasks", "jobs":
		a.ZenMode = false
		if a.MaximizedPanel != "" && a.MaximizedPanel != "tasks" {
			a.MaximizedPanel = ""
		}
		a.TasksOpen = true
		a.Focus = "tasks"
		a.StatusMsg = "Tasks"
	default:
		a.StatusMsg = "Usage: :focus <explorer|outline|editor|problems|tests|debugger|profiler|terminal|output|tasks>"
	}
}

// CyclePanelFocus cycles focus across Explorer -> Outline -> Editor -> Bottom.
func (a *App) CyclePanelFocus() {
	a.ZenMode = false
	a.MaximizedPanel = ""
	a.PanelPendingG = false
	order := []string{"explorer", "outline", "editor", "bottom"}
	cur := 0
	for i, p := range order {
		if a.Focus == p {
			cur = i
			break
		}
	}
	next := order[(cur+1)%len(order)]
	a.FocusPanel(next)
}

// ToggleMaximizePanel maximizes the target (or currently focused) panel, or restores split layout if already maximized.
func (a *App) ToggleMaximizePanel(target string) {
	a.ZenMode = false
	a.PanelPendingG = false
	t := strings.ToLower(strings.TrimSpace(target))
	group := ""
	switch t {
	case "":
		group = a.activePanelGroup()
	case "restore", "none", "off":
		a.MaximizedPanel = ""
		a.StatusMsg = "Restored split panel layout"
		return
	case "explorer", "sidebar", "files", "tree", "project":
		group = "explorer"
		a.SidebarVisible = true
		if t != "project" && a.SidebarTab == "git" {
			a.Focus = "git"
		} else {
			a.SidebarTab = "project"
			a.Focus = "explorer"
		}
	case "git", "vcs", "scm":
		group = "explorer"
		a.SidebarVisible = true
		a.SidebarTab = "git"
		a.Focus = "git"
		a.refreshGitPanelData()
	case "outline", "symbols":
		group = "explorer"
		a.SidebarVisible = true
		a.SidebarTab = "project"
		a.Focus = "outline"
	case "editor", "code":
		if a.WindowCount() == 0 {
			a.OpenEditorWindow(a.ActiveFile)
		}
		group = "editor"
		a.Focus = "editor"
	case "bottom", "panel":
		group = "bottom"
		a.BottomVisible = true
		a.Focus = "bottom"
	case "problems", "tests", "debugger", "profiler", "terminal", "output":
		group = "bottom"
		a.BottomVisible = true
		a.BottomTab = t
		a.Focus = "bottom"
	case "tasks", "jobs":
		group = "tasks"
		a.TasksOpen = true
		a.Focus = "tasks"
	default:
		if id, ok := parseEditorPaneID(t); ok {
			a.FocusWindow(id)
			group = "editor"
		} else {
			a.StatusMsg = "Usage: :max [project|git|outline|editor|bottom|tasks|problems|debugger|profiler|tests|terminal|output]"
			return
		}
	}

	if a.MaximizedPanel == group && (t == "" || t == group || t == a.BottomTab || t == editorPaneID(a.ActiveWinID) || group == "explorer" && t == sideKindOf(a.SidebarTab)) {
		a.MaximizedPanel = ""
		a.StatusMsg = "Restored split panel layout"
		return
	}
	a.MaximizedPanel = group
	label := strings.ToUpper(group)
	if group == "bottom" {
		label = strings.ToUpper(a.BottomTab)
	}
	a.StatusMsg = fmt.Sprintf("Maximized %s (m to restore)", label)
}

// ResizePanel adjusts sidebar, bottom, tasks, or active pane dimensions in the layout tree; delta==0 equalizes.
func (a *App) ResizePanel(panel string, delta int) {
	if a.MaximizedPanel != "" {
		a.MaximizedPanel = ""
	}
	a.ZenMode = false
	a.ensureWM()
	bodyH := maxInt(10, a.Rows-2)
	target := strings.ToLower(strings.TrimSpace(panel))
	if target == "" {
		target = a.activePanelGroup()
	}

	switch target {
	case "explorer", "outline", "sidebar", "git":
		a.SidebarVisible = true
		a.syncWMLayout()
		sb := a.WM.FindByPaneID(sideKindOf(a.SidebarTab))
		if delta == 0 {
			a.SidebarWidth = 0
			a.WM.Equalize()
			a.StatusMsg = "Reset sidebar width to auto"
			return
		}
		if sb != nil {
			a.WM.ResizePercent(sb, true, float64(delta)/float64(maxInt(40, a.Cols)))
		}
		cur := a.Layout.SidebarRect.W
		if cur <= 0 {
			cur = a.Cols * 22 / 100
		}
		next := clampInt(cur+delta, 18, maxInt(18, a.Cols-24))
		a.SidebarWidth = next
		a.StatusMsg = "Sidebar resized"
		a.tip("RESIZE", "+/-", "Wider / Narrower, in It", ":resize reset", "Back to Auto")
	case "bottom", "problems", "tests", "debugger", "profiler", "terminal", "output":
		a.BottomVisible = true
		a.syncWMLayout()
		bot := a.WM.FindByPaneID(a.BottomTab)
		if delta == 0 {
			a.BottomHeight = 0
			a.WM.Equalize()
			a.StatusMsg = "Reset bottom panel height to auto"
			return
		}
		if bot != nil {
			a.WM.ResizePercent(bot, false, float64(delta)/float64(maxInt(14, bodyH)))
		}
		cur := a.Layout.BottomRect.H
		if cur <= 0 {
			cur = bodyH * 38 / 100
		}
		next := clampInt(cur+delta, 6, maxInt(6, bodyH-5))
		a.BottomHeight = next
		a.StatusMsg = "Bottom panel resized"
		a.tip("RESIZE", "+/-", "Taller / Lower, in It", ":resize reset", "Back to Auto")
	case "tasks", "jobs":
		a.TasksOpen = true
		a.syncWMLayout()
		tn := a.WM.FindByPaneID("tasks")
		if delta == 0 {
			a.WM.Equalize()
			a.StatusMsg = "Reset Tasks pane size"
			return
		}
		if tn != nil {
			if !a.WM.ResizePercent(tn, true, float64(delta)/float64(maxInt(40, a.Cols))) {
				a.WM.ResizePercent(tn, false, float64(delta)/float64(maxInt(14, bodyH)))
			}
		}
		a.StatusMsg = "Resized Tasks pane"
	default:
		if delta == 0 {
			a.SidebarWidth = 0
			a.BottomHeight = 0
			a.WM.Equalize()
			a.StatusMsg = "Reset panel sizes to auto"
			return
		}
		cur := a.activeWMNode()
		if cur != nil && cur.Leaf() {
			if !a.WM.ResizePercent(cur, false, float64(delta)/float64(maxInt(14, bodyH))) {
				a.WM.ResizePercent(cur, true, float64(delta)/float64(maxInt(40, a.Cols)))
			}
			a.StatusMsg = "Resized active tiled pane"
		}
	}
}

// scrollFocusedPanel scrolls whichever panel currently owns keyboard focus (used by PageUp/PageDown).
func (a *App) scrollFocusedPanel(direction int) {
	switch a.Focus {
	case "explorer":
		fileSlots, _ := a.sidebarSlotCounts(a.Layout.SidebarRect)
		step := maxInt(1, fileSlots-1)
		a.ExplorerIdx += direction * step
		a.ensureExplorerVisible()
	case "outline":
		_, outlineSlots := a.sidebarSlotCounts(a.Layout.SidebarRect)
		step := maxInt(1, outlineSlots-1)
		a.OutlineIdx += direction * step
		a.ensureOutlineVisible()
	case "git":
		if len(a.Git.DiffLines) > 0 {
			a.Git.DiffScroll = clampInt(a.Git.DiffScroll+direction*6, 0, maxInt(0, len(a.Git.DiffLines)-1))
		}
	case "bottom":
		visH := maxInt(1, a.Layout.BottomRect.H-2)
		step := maxInt(1, visH-1)
		if a.BottomTab == "problems" {
			a.ProblemsIdx += direction * step
			a.ensureProblemsVisible()
		} else if p := a.bottomPane(); p != nil {
			a.scrollPane(p, -direction*step)
		} else if a.BottomTab == "debugger" && a.Debug != nil && a.Debug.ActiveSubView == "console" {
			cur := a.bottomScrollOffset("dbg-console")
			maxOff := maxInt(0, len(a.Debug.ConsoleLog)-maxInt(1, visH-3))
			a.setBottomScrollOffset("dbg-console", clampInt(cur-direction*step, 0, maxOff))
		} else if a.BottomTab == "debugger" && a.Debug != nil && (a.Debug.ActiveSubView == "vars" || a.Debug.ActiveSubView == "stack") {
			visRows := a.debugVarVisibleRows()
			a.DebugVarIdx += direction * maxInt(1, visRows-1)
			a.ensureDebugVarVisible()
		} else if s := a.profileState(); a.BottomTab == "profiler" && s != nil {
			a.moveInProfile(s, direction*maxInt(1, s.height-1))
		} else {
			cur := a.bottomScrollOffset(a.BottomTab)
			a.setBottomScrollOffset(a.BottomTab, maxInt(0, cur+direction*step))
		}
	default:
		a.PageScroll(direction, false)
	}
}

// scrollPanelAt handles mouse-wheel scrolling over whichever tiled/floating pane the cursor is hovering above.
func (a *App) scrollPanelAt(col, row, delta int) bool {
	if a.Overlay == OverlaySettings {
		a.scrollSettingsBy(delta)
		return true
	}
	if !a.ZenMode && a.WM != nil {
		if node := a.WM.HitTest(col, row); node != nil && node.Leaf() {
			switch node.Pane.Kind {
			case "tasks":
				total := len(a.collectActiveTasks())
				if total > 0 {
					a.BgTasksIdx = clampInt(a.BgTasksIdx+delta, 0, total-1)
				}
				return true
			case "git":
				return a.scrollGitPanelAt(col, row, delta)
			case "project":
				r := node.WinRect
				fileSlots, outlineSlots := a.sidebarSlotCounts(r)
				dividerRow := r.Y + 1 + fileSlots
				if outlineSlots > 0 && row > dividerRow {
					syms := a.activeOutlineSymbols()
					maxScroll := maxInt(0, len(syms)-outlineSlots)
					a.OutlineScroll = clampInt(a.OutlineScroll+delta, 0, maxScroll)
					a.OutlineIdx = clampInt(a.OutlineIdx+delta, 0, maxInt(0, len(syms)-1))
					return true
				}
				rows := len(a.explorerRows())
				maxScroll := maxInt(0, rows-maxInt(1, fileSlots))
				a.ExplorerScroll = clampInt(a.ExplorerScroll+delta, 0, maxScroll)
				a.ExplorerIdx = clampInt(a.ExplorerIdx+delta, 0, maxInt(0, rows-1))
				return true
			case "problems", "debugger", "profiler", "tests", "terminal", "output":
				// The wheel scrolls the tool under it, which becomes the tool that is worked with.
				a.BottomTab = node.Pane.Kind
				visH := maxInt(1, node.WinRect.H-2)
				if a.BottomTab == "problems" {
					diags := a.allDiagnostics()
					maxScroll := maxInt(0, len(diags)-visH)
					a.ProblemsScroll = clampInt(a.ProblemsScroll+delta, 0, maxScroll)
					a.ProblemsIdx = clampInt(a.ProblemsIdx+delta, 0, maxInt(0, len(diags)-1))
					return true
				}
				if p := a.bottomPane(); p != nil {
					a.scrollPane(p, -delta)
					return true
				}
				if a.BottomTab == "debugger" && a.Debug != nil && a.Debug.ActiveSubView == "console" {
					cur := a.bottomScrollOffset("dbg-console")
					maxOff := maxInt(0, len(a.Debug.ConsoleLog)-maxInt(1, visH-3))
					a.setBottomScrollOffset("dbg-console", clampInt(cur-delta, 0, maxOff))
					return true
				}
				if a.BottomTab == "debugger" && a.Debug != nil && (a.Debug.ActiveSubView == "vars" || a.Debug.ActiveSubView == "stack") {
					rows := a.debugVarRows()
					visRows := maxInt(1, visH-2)
					maxScroll := maxInt(0, len(rows)-visRows)
					a.DebugVarScroll = clampInt(a.DebugVarScroll+delta, 0, maxScroll)
					a.DebugVarIdx = clampInt(a.DebugVarIdx+delta, 0, maxInt(0, len(rows)-1))
					return true
				}
				if a.BottomTab == "profiler" && a.profileState() != nil {
					a.scrollProfile(delta)
					return true
				}
				cur := a.bottomScrollOffset(a.BottomTab)
				a.setBottomScrollOffset(a.BottomTab, maxInt(0, cur+delta))
				return true
			case "editor":
				if win := a.findWindowByPaneID(node.Pane.ID); win != nil {
					if buf := a.Buffers[win.FilePath]; buf != nil {
						nextScroll := clampInt(buf.NextVisible(win.ScrollTop, delta), 0, maxInt(0, len(buf.Lines)-1))
						win.ScrollTop = nextScroll
						if win.ID == a.ActiveWinID {
							buf.ScrollTop = nextScroll
						}
						return true
					}
				}
			}
		}
	}

	if a.Layout.EditorRect.Contains(col, row) {
		if buf := a.ActiveBuffer(); buf != nil {
			buf.ScrollTop = clampInt(buf.NextVisible(buf.ScrollTop, delta), 0, maxInt(0, len(buf.Lines)-1))
			a.syncActiveWindowFromBuffer()
			return true
		}
	}
	return false
}

// cycleBottomTab goes to the next tab, or the one before, of the group of the tool that is worked
// with: [ and ] in a tool. A tool alone in its pane stays.
func (a *App) cycleBottomTab(delta int) {
	a.ensureWM()
	cur := a.WM.FindByPaneID(a.BottomTab)
	if cur == nil || cur.Parent == nil || cur.Parent.Layout != ui.WMLayoutTabbed || len(cur.Parent.Nodes) < 2 {
		a.StatusMsg = a.panelTitle(a.BottomTab) + " has no other tab"
		return
	}
	sibs := cur.Parent.Nodes
	i := slices.Index(sibs, cur)
	next := ui.DescendLeaf(sibs[(i+delta+len(sibs))%len(sibs)])
	if next == nil || !next.Leaf() {
		return
	}
	a.focusWMNode(next)
	a.StatusMsg = a.paneLabel(next)
}

func (a *App) openSelectedDiagnostic(keepFocus bool) {
	diags := a.allDiagnostics()
	if a.ProblemsIdx < 0 || a.ProblemsIdx >= len(diags) {
		return
	}
	d := diags[a.ProblemsIdx]
	if a.MaximizedPanel == "bottom" && !keepFocus {
		a.MaximizedPanel = ""
	}
	a.OpenFile(d.FilePath)
	if buf := a.ActiveBuffer(); buf != nil {
		buf.Cursor = editor.Pos{Line: maxInt(0, d.Line-1), Col: maxInt(0, d.Col-1)}
		buf.Clamp()
		buf.EnsureVisible(a.editorViewportHeight())
	}
	if keepFocus {
		a.Focus = "bottom"
	} else {
		a.Focus = "editor"
	}
	a.StatusMsg = fmt.Sprintf("%s:%d [%s] %s", filepath.Base(d.FilePath), d.Line, d.Code, d.Message)
}

func (a *App) handleSidebarKey(raw string) {
	// Support Space Leader from inside sidebar too
	if a.PendingLeader == "space" {
		a.PendingLeader = ""
		a.dispatchSpaceLeader(raw)
		return
	}
	if a.PanelPendingG {
		a.PanelPendingG = false
		switch raw {
		case "g":
			if a.Focus == "outline" {
				a.OutlineIdx = 0
				a.ensureOutlineVisible()
			} else {
				a.ExplorerIdx = 0
				a.ensureExplorerVisible()
			}
		case "j":
			a.scrollFocusedPanel(1)
		case "k":
			a.scrollFocusedPanel(-1)
		}
		return
	}

	switch raw {
	case " ":
		a.PendingLeader = "space"
	case ":":
		a.OpenCommandMenu()
	case "f", "F":
		a.ActivateVimperator()
	case "g":
		a.PanelPendingG = true
	case "G":
		if a.Focus == "outline" {
			syms := a.activeOutlineSymbols()
			a.OutlineIdx = maxInt(0, len(syms)-1)
			a.ensureOutlineVisible()
		} else {
			a.ExplorerIdx = maxInt(0, len(a.explorerRows())-1)
			a.ensureExplorerVisible()
		}
	case "\x1b[A", "k":
		if a.Focus == "outline" {
			a.OutlineIdx--
			a.ensureOutlineVisible()
		} else {
			a.ExplorerIdx--
			a.ensureExplorerVisible()
		}
	case "\x1b[B", "j":
		if a.Focus == "outline" {
			a.OutlineIdx++
			a.ensureOutlineVisible()
		} else {
			a.ExplorerIdx++
			a.ensureExplorerVisible()
		}
	case "d":
		fileSlots, outlineSlots := a.sidebarSlotCounts(a.Layout.SidebarRect)
		if a.Focus == "outline" {
			a.OutlineIdx += maxInt(1, outlineSlots/2)
			a.ensureOutlineVisible()
		} else {
			a.ExplorerIdx += maxInt(1, fileSlots/2)
			a.ensureExplorerVisible()
		}
	case "u":
		fileSlots, outlineSlots := a.sidebarSlotCounts(a.Layout.SidebarRect)
		if a.Focus == "outline" {
			a.OutlineIdx -= maxInt(1, outlineSlots/2)
			a.ensureOutlineVisible()
		} else {
			a.ExplorerIdx -= maxInt(1, fileSlots/2)
			a.ensureExplorerVisible()
		}
	case "\t", "s":
		if a.Focus == "explorer" {
			a.Focus = "outline"
			a.ensureOutlineVisible()
			a.StatusMsg = "Focused Outline"
		} else {
			a.Focus = "explorer"
			a.ensureExplorerVisible()
			a.StatusMsg = "Focused Explorer"
		}
	case "\r", "\n", "t":
		if a.Focus == "outline" {
			syms := a.activeOutlineSymbols()
			if a.OutlineIdx >= 0 && a.OutlineIdx < len(syms) {
				if a.MaximizedPanel == "explorer" {
					a.MaximizedPanel = ""
				}
				if buf := a.ActiveBuffer(); buf != nil {
					buf.Cursor = editor.Pos{Line: maxInt(0, syms[a.OutlineIdx].Line-1), Col: 0}
					buf.Clamp()
					buf.EnsureVisible(a.editorViewportHeight())
				}
				a.Focus = "editor"
			}
		} else if row, ok := a.explorerRow(); ok && row.dir {
			a.toggleDir(row.path)
		} else if ok {
			if a.MaximizedPanel == "explorer" {
				a.MaximizedPanel = ""
			}
			a.OpenFile(row.path)
		}
	case "o": // Open/preview file or symbol while keeping focus in sidebar
		if a.Focus == "outline" {
			syms := a.activeOutlineSymbols()
			if a.OutlineIdx >= 0 && a.OutlineIdx < len(syms) {
				if buf := a.ActiveBuffer(); buf != nil {
					buf.Cursor = editor.Pos{Line: maxInt(0, syms[a.OutlineIdx].Line-1), Col: 0}
					buf.Clamp()
					buf.EnsureVisible(a.editorViewportHeight())
				}
				a.Focus = "outline"
			}
		} else if row, ok := a.explorerRow(); ok && row.dir {
			a.toggleDir(row.path)
		} else if ok {
			a.OpenFile(row.path)
			a.Focus = "explorer"
		}
	case "m":
		a.ToggleMaximizePanel("explorer")
	case "+", ">", "]":
		a.ResizePanel("explorer", 4)
	case "-", "<", "[":
		a.ResizePanel("explorer", -4)
	case "=":
		a.ResizePanel("explorer", 0)
	case "h", "\x1b[D":
		if a.Focus == "explorer" {
			a.explorerLeft()
		}
	case "\x1b", "l", "q", "\x1b[C":
		// On a folder that is closed, l opens it. Elsewhere it goes to the editor, as it did.
		if row, ok := a.explorerRow(); ok && a.Focus == "explorer" && row.dir && !row.open && (raw == "l" || raw == "\x1b[C") {
			a.toggleDir(row.path)
			return
		}
		if raw == "\x1b[C" {
			return
		}
		if a.MaximizedPanel == "explorer" {
			a.MaximizedPanel = ""
		}
		a.Focus = "editor"
		a.StatusMsg = "Focused Editor"
	}
}

func (a *App) OpenDebugConsole() {
	if a.Debug == nil {
		a.noDebugger("")
		return
	}
	a.BottomVisible = true
	a.BottomTab = "debugger"
	a.Debug.ActiveSubView = "console"
	if a.MaximizedPanel == "" && a.Layout.BottomRect.H > 0 && a.Layout.BottomRect.H < 15 {
		a.ResizePanel("bottom", 15-a.Layout.BottomRect.H)
	}
	a.Focus = "bottom"
	a.StatusMsg = fmt.Sprintf("Focused (%s)> console", a.Debug.BackendName)
}

// varExpr is what the debugger evaluates for a row of the variables: the expression that the row
// carries, or, where none is known, its place in the tree, which names a variable itself.
func varExpr(r debugger.VarTreeRow) string {
	if r.Expr != "" {
		return r.Expr
	}
	return r.Path
}

func (a *App) handleDebugVarListKey(raw string) bool {
	if a.Debug == nil {
		return false
	}
	if a.PanelPendingG {
		a.PanelPendingG = false
		switch raw {
		case "g":
			a.DebugVarIdx = 0
			a.ensureDebugVarVisible()
			return true
		case "j":
			a.scrollFocusedPanel(1)
			return true
		case "k":
			a.scrollFocusedPanel(-1)
			return true
		}
		return true
	}

	rows := a.debugVarRows()
	if len(rows) > 0 {
		a.DebugVarIdx = clampInt(a.DebugVarIdx, 0, len(rows)-1)
	} else {
		a.DebugVarIdx = 0
	}
	hasSel := len(rows) > 0 && a.DebugVarIdx >= 0 && a.DebugVarIdx < len(rows)

	switch raw {
	case "\x1b[A", "k": // Up
		if hasSel {
			a.DebugVarIdx--
			a.ensureDebugVarVisible()
			r := rows[a.DebugVarIdx]
			a.StatusMsg = fmt.Sprintf("%s (%s) = %s", r.Path, r.Type, r.Value)
		}
		return true
	case "\x1b[B", "j": // Down
		if hasSel {
			a.DebugVarIdx++
			a.ensureDebugVarVisible()
			r := rows[a.DebugVarIdx]
			a.StatusMsg = fmt.Sprintf("%s (%s) = %s", r.Path, r.Type, r.Value)
		}
		return true
	case "\x1b[H", "\x1b[1~", "\x1bOH": // Home
		a.DebugVarIdx = 0
		a.ensureDebugVarVisible()
		return true
	case "\x1b[F", "\x1b[4~", "\x1bOF", "G": // End
		if len(rows) > 0 {
			a.DebugVarIdx = len(rows) - 1
			a.ensureDebugVarVisible()
		}
		return true
	case "g":
		a.PanelPendingG = true
		return true
	case "\x1b[5~", "u": // PageUp
		a.DebugVarIdx -= maxInt(1, a.debugVarVisibleRows()/2)
		a.ensureDebugVarVisible()
		return true
	case "\x1b[6~", "d": // PageDown
		a.DebugVarIdx += maxInt(1, a.debugVarVisibleRows()/2)
		a.ensureDebugVarVisible()
		return true
	case "\r", "\n", " ": // Toggle expand/collapse or inspect leaf
		if hasSel {
			r := rows[a.DebugVarIdx]
			if r.HasChildren {
				exp := a.Debug.ToggleVarExpand(r.Path)
				a.ensureDebugVarVisible()
				if exp {
					a.StatusMsg = fmt.Sprintf("Expanded `%s` ▾", r.Path)
				} else {
					a.StatusMsg = fmt.Sprintf("Collapsed `%s` ▸", r.Path)
				}
			} else {
				a.StatusMsg = fmt.Sprintf("%s (%s) = %s", r.Path, r.Type, r.Value)
			}
		}
		return true
	case "\x1b[C", "l": // Right -> expand or descend into first child
		if hasSel {
			r := rows[a.DebugVarIdx]
			if r.HasChildren {
				if !r.Expanded {
					a.Debug.ToggleVarExpand(r.Path)
					a.ensureDebugVarVisible()
					a.StatusMsg = fmt.Sprintf("Expanded `%s` ▾", r.Path)
				} else if a.DebugVarIdx+1 < len(rows) && rows[a.DebugVarIdx+1].Depth > r.Depth {
					a.DebugVarIdx++
					a.ensureDebugVarVisible()
				}
			}
		}
		return true
	case "\x1b[D", "h": // Left -> collapse or jump to parent
		if hasSel {
			r := rows[a.DebugVarIdx]
			if r.HasChildren && r.Expanded {
				a.Debug.ToggleVarExpand(r.Path)
				a.ensureDebugVarVisible()
				a.StatusMsg = fmt.Sprintf("Collapsed `%s` ▸", r.Path)
			} else {
				parentIdx := parentDebugVarIndex(a.DebugVarIdx, rows)
				if parentIdx != a.DebugVarIdx {
					a.DebugVarIdx = parentIdx
					a.ensureDebugVarVisible()
				}
			}
		}
		return true
	case "m", "e": // Modify / Set selected variable value
		if hasSel {
			a.OpenDebugEval(false, varExpr(rows[a.DebugVarIdx])+" = ")
		} else {
			a.OpenDebugEval(false, "")
		}
		return true
	case "W": // Arm watchpoint on selected variable
		if hasSel {
			a.StatusMsg = a.Debug.AddWatchpoint(varExpr(rows[a.DebugVarIdx]))
		}
		return true
	case "w": // Add selected variable to Watches
		if hasSel {
			a.AddWatch(varExpr(rows[a.DebugVarIdx]))
		}
		return true
	case "p": // Inspect selected variable
		if hasSel {
			r := rows[a.DebugVarIdx]
			a.StatusMsg = fmt.Sprintf("(%s) %s (%s) = %s", a.Debug.BackendName, r.Path, r.Type, r.Value)
		}
		return true
	case ">", "`": // Jump straight into real debugger console
		a.OpenDebugConsole()
		return true
	case "n": // Step over while keeping focus in Variables list
		a.handleDebugAction("over")
		return true
	case "s": // Step into while keeping focus in Variables list
		a.handleDebugAction("into")
		return true
	case "o": // Step out while keeping focus in Variables list
		a.handleDebugAction("out")
		return true
	case "c": // Continue while keeping focus in Variables list
		a.handleDebugAction("continue")
		return true
	case "r": // Reverse step while keeping focus in Variables list
		a.handleDebugAction("back")
		return true
	case "1":
		a.Debug.ActiveSubView = "stack"
		a.ensureDebugVarVisible()
		return true
	case "2":
		a.Debug.ActiveSubView = "vars"
		a.ensureDebugVarVisible()
		return true
	case "3":
		a.Debug.ActiveSubView = "goroutines"
		return true
	case "4":
		a.Debug.ActiveSubView = "watches"
		return true
	case "5":
		a.OpenDebugConsole()
		return true
	case "\x1a": // Ctrl+Z toggle maximize panel
		a.ToggleMaximizePanel("bottom")
		return true
	case "]", "\t":
		a.cycleBottomTab(1)
		return true
	case "[":
		a.cycleBottomTab(-1)
		return true
	case "+":
		a.ResizePanel("bottom", 3)
		return true
	case "-":
		a.ResizePanel("bottom", -3)
		return true
	case "=":
		a.ResizePanel("bottom", 0)
		return true
	case ":":
		a.OpenCommandMenu()
		return true
	case "f", "F":
		a.ActivateVimperator()
		return true
	case "\x1b", "q":
		if a.MaximizedPanel == "bottom" {
			a.MaximizedPanel = ""
		}
		a.Focus = "editor"
		a.StatusMsg = "Focused Editor"
		return true
	}
	return false
}

func (a *App) handleBottomPanelKey(raw string) {
	if a.BottomTab == "debugger" && a.Debug != nil && a.Debug.ActiveSubView == "console" {
		switch raw {
		case "\x1b":
			if a.MaximizedPanel == "bottom" {
				a.MaximizedPanel = ""
			}
			a.Focus = "editor"
			a.StatusMsg = "Returned to editor from debugger console"
		case "\x1a": // Ctrl+Z toggle maximize console panel
			a.ToggleMaximizePanel("bottom")
		case "\x1b[5~", "\x02": // PageUp / Ctrl+B scroll up
			a.scrollFocusedPanel(-1)
		case "\x1b[6~", "\x06": // PageDown / Ctrl+F scroll down
			a.scrollFocusedPanel(1)
		case "\r", "\n":
			a.setBottomScrollOffset("dbg-console", 0)
			cmd := strings.TrimSpace(a.DebugConsoleLine)
			a.DebugConsoleLine = ""
			if cmd != "" {
				a.debugWait(a.Debug.StartConsoleCommand(cmd))
				if a.Debug != nil {
					a.DebugConsoleHistIdx = len(a.Debug.ConsoleHistory)
				}
			}
			a.Focus = "bottom"
		case "\x1b[A": // Up arrow -> previous console history
			if len(a.Debug.ConsoleHistory) > 0 {
				if a.DebugConsoleHistIdx <= 0 || a.DebugConsoleHistIdx > len(a.Debug.ConsoleHistory) {
					a.DebugConsoleHistIdx = len(a.Debug.ConsoleHistory)
				}
				a.DebugConsoleHistIdx--
				a.DebugConsoleLine = a.Debug.ConsoleHistory[a.DebugConsoleHistIdx]
			}
		case "\x1b[B": // Down arrow -> next console history
			if len(a.Debug.ConsoleHistory) > 0 {
				if a.DebugConsoleHistIdx < len(a.Debug.ConsoleHistory)-1 {
					a.DebugConsoleHistIdx++
					a.DebugConsoleLine = a.Debug.ConsoleHistory[a.DebugConsoleHistIdx]
				} else {
					a.DebugConsoleHistIdx = len(a.Debug.ConsoleHistory)
					a.DebugConsoleLine = ""
				}
			}
		case "\x15", "\x03": // Ctrl+U / Ctrl+C clear line
			a.DebugConsoleLine = ""
		case "\x7f", "\b":
			a.setBottomScrollOffset("dbg-console", 0)
			if len(a.DebugConsoleLine) > 0 {
				a.DebugConsoleLine = dropLastRune(a.DebugConsoleLine)
			}
		default:
			if isTypedText(raw) {
				a.setBottomScrollOffset("dbg-console", 0)
				a.DebugConsoleLine += raw
			}
		}
		return
	}
	if a.BottomTab == "debugger" && a.Debug != nil && (a.Debug.ActiveSubView == "vars" || a.Debug.ActiveSubView == "stack") {
		if a.handleDebugVarListKey(raw) {
			return
		}
	}
	if a.BottomTab == "profiler" && a.PendingLeader == "" && a.handleProfilerKey(raw) {
		return
	}
	if a.PendingLeader == "space" {
		a.PendingLeader = ""
		a.dispatchSpaceLeader(raw)
		return
	}
	if a.PanelPendingG {
		a.PanelPendingG = false
		switch raw {
		case "g":
			if a.BottomTab == "problems" {
				a.ProblemsIdx = 0
				a.ensureProblemsVisible()
			} else {
				a.setBottomScrollOffset(a.BottomTab, 0)
			}
		case "j":
			a.scrollFocusedPanel(1)
		case "k":
			a.scrollFocusedPanel(-1)
		}
		return
	}

	visH := maxInt(1, a.Layout.BottomRect.H-2)
	switch raw {
	case " ":
		a.PendingLeader = "space"
	case ":":
		a.OpenCommandMenu()
	case "f", "F":
		a.ActivateVimperator()
	case "g":
		a.PanelPendingG = true
	case "G":
		if a.BottomTab == "problems" {
			diags := a.allDiagnostics()
			a.ProblemsIdx = maxInt(0, len(diags)-1)
			a.ensureProblemsVisible()
		} else {
			a.setBottomScrollOffset(a.BottomTab, 100000)
		}
	case "\x1b[A", "k":
		if a.BottomTab == "problems" {
			a.ProblemsIdx--
			a.ensureProblemsVisible()
		} else {
			a.setBottomScrollOffset(a.BottomTab, maxInt(0, a.bottomScrollOffset(a.BottomTab)-1))
		}
	case "\x1b[B", "j":
		if a.BottomTab == "problems" {
			a.ProblemsIdx++
			a.ensureProblemsVisible()
		} else {
			a.setBottomScrollOffset(a.BottomTab, a.bottomScrollOffset(a.BottomTab)+1)
		}
	case "d":
		step := maxInt(1, visH/2)
		if a.BottomTab == "problems" {
			a.ProblemsIdx += step
			a.ensureProblemsVisible()
		} else {
			a.setBottomScrollOffset(a.BottomTab, a.bottomScrollOffset(a.BottomTab)+step)
		}
	case "u":
		step := maxInt(1, visH/2)
		if a.BottomTab == "problems" {
			a.ProblemsIdx -= step
			a.ensureProblemsVisible()
		} else {
			a.setBottomScrollOffset(a.BottomTab, maxInt(0, a.bottomScrollOffset(a.BottomTab)-step))
		}
	case "\r", "\n":
		switch a.BottomTab {
		case "problems":
			a.openSelectedDiagnostic(false)
		case "tests":
			a.RunTestMode(a.TestMode, "")
		case "profiler":
			a.ShowFlameProfile(a.ProfileMode)
		}
	case "r":
		switch a.BottomTab {
		case "tests":
			a.RunTestMode(a.TestMode, "")
		case "profiler":
			a.ShowFlameProfile(a.ProfileMode)
		}
	case "1", "2", "3", "4", "5":
		idx := int(raw[0] - '1')
		switch a.BottomTab {
		case "tests":
			modes := []testrunner.TestMode{
				testrunner.ModeUnit, testrunner.ModeBench, testrunner.ModeRace, testrunner.ModeFuzz, testrunner.ModeCover,
			}
			if idx >= 0 && idx < len(modes) {
				a.SelectTestMode(modes[idx])
			}
		case "profiler":
			if idx >= 0 && idx < len(profileModes) {
				a.SelectProfileMode(profileModes[idx])
			}
		}
	case "o":
		if a.BottomTab == "problems" {
			a.openSelectedDiagnostic(true)
		}
	case "]", "\t", "l":
		a.cycleBottomTab(1)
	case "[", "h":
		a.cycleBottomTab(-1)
	case "m":
		a.ToggleMaximizePanel("bottom")
	case "+", ">":
		a.ResizePanel("bottom", 3)
	case "-", "<":
		a.ResizePanel("bottom", -3)
	case "=":
		a.ResizePanel("bottom", 0)
	case "\x1b", "q":
		if a.MaximizedPanel == "bottom" {
			a.MaximizedPanel = ""
		}
		a.Focus = "editor"
		a.StatusMsg = "Focused Editor"
	}
}

func (a *App) dispatchSpaceLeader(raw string) {
	if raw == "\x1b" {
		if a.Vim != nil {
			a.Vim.ClearPending()
		}
		return
	}
	if a.Vim != nil {
		a.Vim.ClearPending()
	}
	buf := a.ActiveBuffer()
	switch raw {
	case ":":
		a.OpenCommandMenu()
	case "f":
		a.OpenGotoFile()
	case "s":
		a.OpenGotoSymbol()
	case "e":
		if a.SidebarVisible && a.Focus == "explorer" {
			a.FocusPanel("editor")
		} else {
			a.FocusPanel("explorer")
		}
	case "o":
		if a.SidebarVisible && a.Focus == "outline" {
			a.FocusPanel("editor")
		} else {
			a.FocusPanel("outline")
		}
	case "P":
		a.FocusPanel("problems")
	case "m":
		a.ToggleMaximizePanel("")
	case "\t":
		a.CyclePanelFocus()
	case "[":
		a.ResizePanel("explorer", -4)
	case "]":
		a.ResizePanel("explorer", 4)
	case "{":
		a.ResizePanel("bottom", -3)
	case "}":
		a.ResizePanel("bottom", 3)
	case "b":
		a.OpenBufferPicker()
	case "w":
		a.EnterWindowMode()
	case "S":
		a.SaveActiveFile()
	case "r":
		a.RunActiveTarget("")
	case "d":
		a.EnterDebugMode("")
	case "x":
		if buf != nil {
			a.toggleBreakpoint(buf.FilePath, buf.Cursor.Line+1)
		}
	case "t":
		a.RunTestMode(testrunner.ModeUnit, "")
	case "B":
		a.RunTestMode(testrunner.ModeBench, "")
	case "c":
		a.RunTestMode(testrunner.ModeRace, "")
	case "z":
		a.RunTestMode(testrunner.ModeFuzz, "")
	case "v":
		a.RunTestMode(testrunner.ModeCover, "")
	case "p":
		a.ShowFlameProfile(testrunner.ProfCPU)
	case "F":
		a.RunGofmt()
	case "i":
		a.RunGoImports()
	case "a":
		a.OpenCodeActions()
	case "k":
		a.ShowHoverDocs()
	case "j":
		a.ActivateVimperator()
	case "u":
		a.OpenFindReferences()
	case "T":
		a.FocusPanel("terminal")
	case "q":
		if a.ZenMode {
			a.ToggleZenMode()
		} else {
			if a.MaximizedPanel == "bottom" {
				a.MaximizedPanel = ""
			}
			a.BottomVisible = !a.BottomVisible
			if !a.BottomVisible && a.Focus == "bottom" {
				a.Focus = "editor"
			}
		}
	case "Z":
		a.ToggleZenMode()
	case "=":
		a.ExtendSelection()
	case "_":
		a.ShrinkSelection()
	case ",":
		a.OpenSettings()
	case " ":
		a.OpenSearchEverywhere()
	case "/":
		a.OpenFindInFiles("", false)
	case "R":
		a.OpenFindInFiles("", true)
	case "*":
		a.findWord()
	case "E":
		a.OpenRecentLocations()
	case "h":
		a.OpenCallHierarchy("")
	case "I":
		a.OpenImplementations("")
	case "H":
		a.OpenLocalHistory()
	case "M":
		a.OpenBookmarksOverlay()
	case "N":
		a.OpenScratchFile("")
	case "D":
		a.OpenDebugEval(false, "")
	case "g":
		a.ToggleGitBlame()
	case "l":
		a.PendingLeader = "panels"
	case "G":
		if a.SidebarVisible && a.SidebarTab == "git" && a.Focus == "git" {
			a.FocusPanel("editor")
		} else {
			a.OpenGitPanel(gitTabChanges)
		}
	}
}

// windowRightControls renders the unified [⤢] maximize + [×] close title-bar buttons
// for every window (Sidebar, Editor, Bottom, Tasks) and registers exact mouse & F-hint hitboxes.
func (a *App) windowRightControls(maxGroup, maxPayload, closeKind, closePayload string, row, boxStartCol, boxW int) string {
	if boxW < 10 {
		return ""
	}
	boxEndCol := boxStartCol + boxW - 1
	cursor := boxEndCol - 1 // BoxTopWithRight appends "─╮" (2 cells) right after the right controls

	closeBadge := "\x1b[48;5;237;38;5;203m × \x1b[0m"
	if hintLbl, ok := a.uiHintFor(closeKind, closePayload); ok {
		closeBadge = a.formatColorBadge(hintLbl, 203, "") + closeBadge
	}
	closeW := ui.VisibleWidth(closeBadge)
	closeStart := cursor - closeW
	if closeStart < boxStartCol+2 {
		return ""
	}
	a.addHitbox(row, closeStart, cursor-1, closeKind, closePayload, 0)

	if maxGroup == "" {
		return closeBadge
	}
	if maxPayload == "" {
		maxPayload = maxGroup
	}
	isMax := a.MaximizedPanel == maxGroup && (maxPayload == maxGroup || maxPayload == editorPaneID(a.ActiveWinID))
	if a.drawing != nil && a.WM != nil {
		isMax = a.MaximizedPanel != "" && a.WM.Fullscreen() == a.drawing
	}
	maxBadge := ui.Badge("⤢", ui.VariantSurface)
	if isMax {
		maxBadge = ui.Badge("⤡ MAX", ui.VariantPrimary)
	}
	if hintLbl, ok := a.uiHintFor("panel-max", maxPayload); ok {
		maxBadge = a.formatColorBadge(hintLbl, 208, "") + maxBadge
	}
	maxW := ui.VisibleWidth(maxBadge)
	maxStart := closeStart - 1 - maxW
	if boxW >= 18 && maxStart >= boxStartCol+4 {
		a.addHitbox(row, maxStart, maxStart+maxW-1, "panel-max", maxPayload, 0)
		// Minimize, of the box that the pane is in, where there is room for it.
		if d := a.drawing; d != nil && d.Leaf() && boxW >= 26 && !a.WM.IsFloating(d) {
			minBadge := ui.Badge("▁", ui.VariantSurface)
			if hintLbl, ok := a.uiHintFor("wm-min", d.Pane.ID); ok {
				minBadge = a.formatColorBadge(hintLbl, 250, "") + minBadge
			}
			minW := ui.VisibleWidth(minBadge)
			if minStart := maxStart - 1 - minW; minStart >= boxStartCol+12 {
				a.addHitbox(row, minStart, minStart+minW-1, "wm-min", d.Pane.ID, 0)
				return minBadge + " " + maxBadge + " " + closeBadge
			}
		}
		return maxBadge + " " + closeBadge
	}
	return closeBadge
}

// panelKeys are the keys of Space l, the menu of the panels: each opens its panel, or goes to
// it where it is, in the layout of the workspace that is shown.
var panelKeys = []struct{ key, panel, label string }{
	{"e", "explorer", "Project (files)"},
	{"o", "outline", "Outline"},
	{"g", "git", "Git"},
	{"p", "problems", "Problems"},
	{"d", "debugger", "Debugger"},
	{"f", "profiler", "Profiler / Flame"},
	{"t", "tests", "Tests"},
	{"T", "terminal", "Terminal"},
	{"O", "output", "Output"},
	{"j", "tasks", "Tasks (jobs)"},
	{"E", "editor", "Editor"},
}

// dispatchPanelsLeader runs the key pressed after Space l.
func (a *App) dispatchPanelsLeader(raw string) {
	for _, k := range panelKeys {
		if raw == k.key {
			if k.panel == "editor" && len(a.allWindows()) == 0 {
				a.OpenEditorWindow(a.ActiveFile)
				return
			}
			a.FocusPanel(k.panel)
			return
		}
	}
	switch raw {
	case "q":
		if !a.WMClosePane("") {
			a.StatusMsg = "No pane to close"
		}
	case "w":
		a.EnterWindowMode()
	case "r":
		a.resetWMTree(a.ActiveFile)
		a.StatusMsg = "Reset the layout of this workspace"
	case "\x1b":
	default:
		a.StatusMsg = fmt.Sprintf("Space l %s opens no panel", raw)
	}
}
