package tui

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"charm-ide/internal/ui"
)

// A workspace is a layout of windows of its own: which panes there are, how they are tiled,
// which files its editor windows show and where. There may be several, of which one is shown.
// The files that are open, the terminals, the debugger and all else are the same in all of
// them: one workspace may be the code beside its tests, another the terminal alone.
//
// The editor works with one layout, in the fields of the App that it always had. The other
// workspaces are kept aside as they were left, and a jump puts the one away and takes the
// other out. With one workspace nothing is kept aside, and nothing is other than it was.

type workspace struct {
	name string

	// The layout as the editor left it. Of the workspace that is shown these are stale.
	wm         *ui.WMTree
	wmInit     bool
	wins       map[int]*EditorWindow
	activeWin  int
	activeFile string
	focus      string
	sidebar    bool
	bottom     bool
	tasks      bool
	maximized  string
}

// maxWorkspaces is how many workspaces there may be: as many as have a digit to jump with.
const maxWorkspaces = 9

// workspaceCount tells how many workspaces there are.
func (a *App) workspaceCount() int { return maxInt(1, len(a.workspaces)) }

// stashWorkspace puts the layout that the editor works with away as that of the workspace
// that is shown.
func (a *App) stashWorkspace() {
	if len(a.workspaces) == 0 {
		a.workspaces, a.wsIdx = []*workspace{{}}, 0
	}
	a.syncActiveWindowFromBuffer()
	ws := a.workspaces[a.wsIdx]
	ws.wm, ws.wmInit, ws.wins = a.WM, a.WMInitialized, a.EditorWins
	ws.activeWin, ws.activeFile, ws.focus = a.ActiveWinID, a.ActiveFile, a.Focus
	ws.sidebar, ws.bottom, ws.tasks, ws.maximized = a.SidebarVisible, a.BottomVisible, a.TasksOpen, a.MaximizedPanel
}

// takeWorkspace makes a workspace that was put away the one that the editor works with.
func (a *App) takeWorkspace(i int) {
	ws := a.workspaces[i]
	a.wsIdx = i
	a.WM, a.WMInitialized, a.EditorWins = ws.wm, ws.wmInit, ws.wins
	a.ActiveWinID, a.Focus = ws.activeWin, ws.focus
	a.SidebarVisible, a.BottomVisible, a.TasksOpen, a.MaximizedPanel = ws.sidebar, ws.bottom, ws.tasks, ws.maximized
	a.Overlay, a.PanelPendingG, a.HelixLeader = OverlayNone, false, ""
	// A buffer has one cursor, that of the window that was worked in: the window that is
	// worked in now gives it its own.
	if win := a.EditorWins[a.ActiveWinID]; win != nil && win.FilePath != "" {
		a.ActiveFile = win.FilePath
		buf := a.ensureTab(win.FilePath)
		buf.Cursor, buf.ScrollTop, buf.ScrollLeft, buf.Anchor = win.Cursor, win.ScrollTop, win.ScrollLeft, nil
		buf.Clamp()
		a.showInExplorer(win.FilePath)
	} else if ws.activeFile != "" && a.Buffers[ws.activeFile] != nil {
		a.ActiveFile = ws.activeFile
	}
	a.ensureWM()
}

// workspaceLabel is how a workspace is told of: its number, and its name if it has one.
func (a *App) workspaceLabel(i int) string {
	label := strconv.Itoa(i + 1)
	if i < len(a.workspaces) && a.workspaces[i].name != "" {
		label += ":" + a.workspaces[i].name
	}
	return label
}

// SwitchWorkspace shows another workspace, by its place from 0.
func (a *App) SwitchWorkspace(i int) {
	if i < 0 || i >= a.workspaceCount() {
		a.StatusMsg = fmt.Sprintf("No workspace %d: there are %d", i+1, a.workspaceCount())
		a.tip("WORKSPACES", ":ws new", "Make One")
		return
	}
	if i == a.wsIdx {
		a.StatusMsg = "Workspace " + a.workspaceLabel(i)
		return
	}
	a.stashWorkspace()
	a.wsLast = a.wsIdx
	a.takeWorkspace(i)
	a.StatusMsg = fmt.Sprintf("Workspace %s of %d", a.workspaceLabel(i), len(a.workspaces))
}

// NewWorkspace makes an empty workspace, as a new workspace of i3 is, and shows it: what it
// holds is opened into it, with the keys that the empty workspace shows.
func (a *App) NewWorkspace(name string) bool {
	if a.workspaceCount() >= maxWorkspaces {
		a.StatusMsg = fmt.Sprintf("There are %d workspaces already", maxWorkspaces)
		a.tip("WORKSPACES", ":ws close", "Close This One")
		return false
	}
	a.stashWorkspace()
	a.wsLast = a.wsIdx
	a.workspaces = append(a.workspaces, &workspace{name: name})
	a.wsIdx = len(a.workspaces) - 1
	a.EditorWins, a.ActiveWinID = make(map[int]*EditorWindow), 0
	a.WM, a.WMInitialized = a.newWMTree(), true
	a.SidebarVisible, a.BottomVisible = false, false
	a.TasksOpen, a.MaximizedPanel, a.Focus = false, "", "empty"
	a.Overlay, a.PanelPendingG, a.HelixLeader = OverlayNone, false, ""
	if a.isWindowMode() {
		a.ExitWindowMode()
	}
	a.StatusMsg = fmt.Sprintf("Workspace %s of %d (new, empty)", a.workspaceLabel(a.wsIdx), len(a.workspaces))
	a.tip("WORKSPACE", "Space l", "Open a Panel", ":e <file>", "Open a File")
	return true
}

// CloseWorkspace closes the workspace that is shown, and shows the one that was shown before
// it. Its windows go with it: the files that they showed stay open.
func (a *App) CloseWorkspace() {
	if a.workspaceCount() < 2 {
		a.StatusMsg = "The only workspace is not closed"
		return
	}
	gone := a.wsIdx
	next := a.wsLast
	if next == gone || next >= len(a.workspaces) {
		next = maxInt(0, gone-1)
		if gone == 0 {
			next = 1
		}
	}
	label := a.workspaceLabel(gone)
	a.syncActiveWindowFromBuffer()
	a.takeWorkspace(next)
	a.workspaces = append(a.workspaces[:gone], a.workspaces[gone+1:]...)
	if a.wsIdx > gone {
		a.wsIdx--
	}
	a.wsLast = a.wsIdx
	a.StatusMsg = fmt.Sprintf("Closed workspace %s — now in %s of %d", label, a.workspaceLabel(a.wsIdx), len(a.workspaces))
}

// MoveWindowToWorkspace takes the editor window that is worked in out of the workspace that
// is shown and puts it into another, by its place from 0, beside the window that was worked
// in there. The next number makes a workspace for it. The workspace that is shown stays
// shown, as in i3: the window is sent away, and the work goes on here.
func (a *App) MoveWindowToWorkspace(i int) {
	count := a.workspaceCount()
	node := a.activeWMNode()
	win := a.activeWindow()
	switch {
	case a.Focus != "editor" || node == nil || !node.Leaf() || node.Pane.Kind != "editor" || win == nil:
		a.StatusMsg = "Only an editor window is moved to another workspace: the panels are in each"
		return
	case i == a.wsIdx:
		a.StatusMsg = "It is in workspace " + a.workspaceLabel(i)
		return
	case i < 0 || i > count || i >= maxWorkspaces:
		a.StatusMsg = fmt.Sprintf("No workspace %d: there are %d, and %d makes one", i+1, count, count+1)
		return
	}
	a.syncActiveWindowFromBuffer()
	moved, from := *win, a.wsIdx
	a.CloseWindowByID(win.ID)
	if i == count {
		// A new one is empty: the window that is moved is its first.
		if !a.NewWorkspace("") {
			return
		}
		a.adoptWindow(moved)
	} else {
		a.stashWorkspace()
		a.takeWorkspace(i)
		a.adoptWindow(moved)
	}
	label := a.workspaceLabel(a.wsIdx)
	a.stashWorkspace()
	a.takeWorkspace(from)
	a.wsLast = i
	a.StatusMsg = fmt.Sprintf("Moved %s to workspace %s", path.Base(moved.FilePath), label)
}

// adoptWindow gives the workspace that is shown a window like one of another: beside the
// editor window that is worked in, or where a first editor window goes.
func (a *App) adoptWindow(like EditorWindow) {
	a.ensureWM()
	target := a.WM.FindByPaneID(editorPaneID(a.ActiveWinID))
	if eds := a.WM.FindByKind("editor"); target == nil && len(eds) > 0 {
		target = eds[0]
	}
	var win *EditorWindow
	if target == nil {
		win = a.OpenEditorWindow(like.FilePath)
	} else {
		a.syncActiveWindowFromBuffer()
		win = &EditorWindow{ID: a.allocWinID()}
		a.EditorWins[win.ID] = win
		a.WM.OpenNextTo(target, ui.WMPane{ID: editorPaneID(win.ID), Kind: "editor", Title: path.Base(like.FilePath), Closable: true})
	}
	win.FilePath, win.Cursor, win.ScrollTop, win.ScrollLeft = like.FilePath, like.Cursor, like.ScrollTop, like.ScrollLeft
	a.showWindow(win)
}

// forgetWorkspaces leaves the editor with the one layout that it works with.
func (a *App) forgetWorkspaces() {
	a.workspaces, a.wsIdx, a.wsLast = nil, 0, 0
}

// windowsEverywhere returns the editor windows of all workspaces.
func (a *App) windowsEverywhere() []*EditorWindow {
	out := append(a.allWindows(), a.minimizedWindows()...)
	for i, ws := range a.workspaces {
		if i == a.wsIdx {
			continue
		}
		for _, w := range ws.wins {
			out = append(out, w)
		}
	}
	return out
}

// fileRenamedInWorkspaces tells the workspaces that are put away that a file has another
// name, or with an empty name that it is closed.
func (a *App) fileRenamedInWorkspaces(old, now string) {
	for i, ws := range a.workspaces {
		if i != a.wsIdx && ws.activeFile == old {
			ws.activeFile = now
		}
	}
}

// ExecuteWorkspaceCommand implements :ws.
func (a *App) ExecuteWorkspaceCommand(arg string) {
	fields := strings.Fields(arg)
	if len(fields) == 0 {
		var list []string
		for i := range a.workspaceCount() {
			label := a.workspaceLabel(i)
			if i == a.wsIdx {
				label = "[" + label + "]"
			}
			list = append(list, label)
		}
		a.StatusMsg = "Workspaces: " + strings.Join(list, " ")
		a.tip("WORKSPACES", ":ws N", "Go to One", ":ws new", "Make One")
		return
	}
	switch strings.ToLower(fields[0]) {
	case "new", "n":
		a.NewWorkspace(strings.Join(fields[1:], " "))
	case "next", "]":
		a.SwitchWorkspace((a.wsIdx + 1) % a.workspaceCount())
	case "prev", "previous", "[":
		a.SwitchWorkspace((a.wsIdx + a.workspaceCount() - 1) % a.workspaceCount())
	case "last", "back":
		a.SwitchWorkspace(a.wsLast)
	case "close", "kill":
		a.CloseWorkspace()
	case "save":
		a.SaveLayout()
	case "load", "restore":
		a.LoadLayout(true)
	case "forget":
		a.ForgetLayout()
	case "move", "send":
		n := 0
		if len(fields) > 1 {
			n, _ = strconv.Atoi(fields[1])
		}
		if n < 1 {
			a.StatusMsg = "Usage: :ws move N — the window goes to workspace N, and this one stays shown"
			return
		}
		a.MoveWindowToWorkspace(n - 1)
	case "name", "rename":
		if len(a.workspaces) == 0 {
			a.workspaces, a.wsIdx = []*workspace{{}}, 0
		}
		a.workspaces[a.wsIdx].name = strings.Join(fields[1:], " ")
		a.StatusMsg = "Workspace " + a.workspaceLabel(a.wsIdx)
	default:
		if n, err := strconv.Atoi(fields[0]); err == nil && n >= 1 && n <= maxWorkspaces {
			if n == a.workspaceCount()+1 {
				a.NewWorkspace("") // the next number is one that is made by going to it
				return
			}
			a.SwitchWorkspace(n - 1)
			return
		}
		for i, ws := range a.workspaces { // by its name
			if ws.name != "" && strings.EqualFold(ws.name, arg) {
				a.SwitchWorkspace(i)
				return
			}
		}
		a.StatusMsg = "Usage: :ws [N | new [name] | next | prev | last | move N | name <name> | close | save | load | forget]"
	}
}

// workspaceChips is what the header shows of the workspaces, if there is more than one: a
// number for each, to be clicked, with the one that is shown marked.
func (a *App) workspaceChips(writeSeg func(styled, kind, payload string)) {
	if len(a.workspaces) < 2 {
		return
	}
	for i := range a.workspaces {
		style := "\x1b[48;5;237;38;5;250m"
		if i == a.wsIdx {
			style = "\x1b[1;48;5;31;38;5;231m"
		}
		writeSeg(style+" "+a.workspaceLabel(i)+" \x1b[0m", "workspace", strconv.Itoa(i))
	}
	writeSeg(" ", "", "")
}
