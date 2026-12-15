package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/ui"
)

// The layout of a project can be written down in the project: its workspaces, how the panes
// of each are tiled, and which file each editor window shows and where. :ws save writes it,
// and it is taken up when the project is opened. It is a file beside the settings of the
// project, with the files named from the project folder, so that it may be kept with the
// project or left out of it.
//
// It is written only when that is asked for: it is the layout that the project is to open
// with, not the last state of the editor. A session keeps that, while it runs.

// layoutFile is the name of the file, in the folder of the project.
const layoutFile = ".enamisi-layout.json"

type savedLayout struct {
	Version    int              `json:"version"`
	Shown      int              `json:"shown"`
	SidebarTab string           `json:"sidebar_tab,omitempty"`
	BottomTab  string           `json:"bottom_tab,omitempty"`
	Workspaces []savedWorkspace `json:"workspaces"`
}

type savedWorkspace struct {
	Name      string      `json:"name,omitempty"`
	Sidebar   bool        `json:"sidebar"`
	Bottom    bool        `json:"bottom"`
	Tasks     bool        `json:"tasks,omitempty"`
	Maximized string      `json:"maximized,omitempty"`
	Tree      savedNode   `json:"tree"`
	Floating  []savedNode `json:"floating,omitempty"`
}

// savedNode is a pane, or a container with those that it holds.
type savedNode struct {
	Layout  string      `json:"layout,omitempty"` // of a container: splith, splitv, tabbed, stacked
	Percent float64     `json:"percent,omitempty"`
	Nodes   []savedNode `json:"nodes,omitempty"`

	Pane    string `json:"pane,omitempty"` // project, git, a tool (problems, terminal...), tasks or editor; sidebar and bottom of before
	File    string `json:"file,omitempty"` // of an editor: from the folder of the project
	Line    int    `json:"line,omitempty"` // from 1
	Col     int    `json:"col,omitempty"`
	Top     int    `json:"top,omitempty"`
	Focused bool   `json:"focused,omitempty"`
	// Minimized: the pane or container is minimized, and comes back here when restored.
	Minimized bool  `json:"minimized,omitempty"`
	Rect      []int `json:"rect,omitempty"` // of a floating pane: x, y, width, height
}

func (a *App) layoutPath() string { return filepath.Join(a.ProjectRoot, layoutFile) }

// layoutNow tells the layout of all workspaces as they are.
func (a *App) layoutNow() savedLayout {
	a.stashWorkspace()
	out := savedLayout{Version: 1, Shown: a.wsIdx, SidebarTab: a.SidebarTab, BottomTab: a.BottomTab}
	for _, ws := range a.workspaces {
		if ws.wm == nil {
			continue
		}
		focused := ws.wm.Focused()
		var minimized map[*ui.WMNode]bool
		var tell func(n *ui.WMNode) savedNode
		tell = func(n *ui.WMNode) savedNode {
			sn := savedNode{Percent: n.Percent, Minimized: minimized[n]}
			if !n.Leaf() {
				sn.Layout = n.Layout.String()
				for _, c := range n.Nodes {
					sn.Nodes = append(sn.Nodes, tell(c))
				}
				return sn
			}
			sn.Pane, sn.Focused = n.Pane.Kind, n == focused
			if id, ok := parseEditorPaneID(n.Pane.ID); ok {
				if win := ws.wins[id]; win != nil {
					if rel, err := filepath.Rel(a.ProjectRoot, win.FilePath); err == nil && filepath.IsLocal(rel) {
						sn.File = filepath.ToSlash(rel)
					} else {
						sn.File = filepath.ToSlash(strings.TrimPrefix(win.FilePath, a.ProjectRoot+"/"))
					}
					sn.Line, sn.Col, sn.Top = win.Cursor.Line+1, win.Cursor.Col, win.ScrollTop
				}
			}
			return sn
		}
		sw := savedWorkspace{Name: ws.name, Sidebar: ws.sidebar, Bottom: ws.bottom, Tasks: ws.tasks, Maximized: ws.maximized}
		// The minimized are saved where they come back to, and said to be minimized.
		ws.wm.WithMinimizedShown(func(m map[*ui.WMNode]bool) {
			minimized = m
			sw.Tree = tell(ws.wm.Root)
			for _, f := range ws.wm.Root.Floating {
				for _, leaf := range leavesOf(f) {
					sn := tell(leaf)
					sn.Rect = []int{f.FloatRect.X, f.FloatRect.Y, f.FloatRect.W, f.FloatRect.H}
					sw.Floating = append(sw.Floating, sn)
				}
			}
		})
		out.Workspaces = append(out.Workspaces, sw)
	}
	return out
}

func leavesOf(n *ui.WMNode) []*ui.WMNode {
	if n.Leaf() {
		return []*ui.WMNode{n}
	}
	var out []*ui.WMNode
	for _, c := range n.Nodes {
		out = append(out, leavesOf(c)...)
	}
	return out
}

func parseWMLayout(s string) ui.WMLayout {
	for _, l := range []ui.WMLayout{ui.WMLayoutSplitH, ui.WMLayoutSplitV, ui.WMLayoutTabbed, ui.WMLayoutStacked} {
		if l.String() == s {
			return l
		}
	}
	return ui.WMLayoutSplitH
}

// SaveLayout writes the layout into the project.
func (a *App) SaveLayout() {
	if a.ProjectRoot == "" || a.FS == nil || !a.FS.IsOS() {
		a.StatusMsg = "No project to save the layout in"
		return
	}
	layout := a.layoutNow()
	data, _ := json.MarshalIndent(layout, "", "  ")
	if err := a.FS.WriteFile(a.layoutPath(), string(data)+"\n"); err != nil {
		a.StatusMsg = "NOT SAVED: " + errText(err)
		return
	}
	a.StatusMsg = fmt.Sprintf("Layout saved in %s (%s)", layoutFile, workspacesCount(len(layout.Workspaces)))
}

func workspacesCount(n int) string {
	if n == 1 {
		return "1 workspace"
	}
	return fmt.Sprintf("%d workspaces", n)
}

// LoadLayout takes up the layout that is written in the project, and tells whether there is
// one. Without say, nothing is told if there is none: that is how a project is opened.
func (a *App) LoadLayout(say bool) bool {
	if a.ProjectRoot == "" || a.FS == nil || !a.FS.IsOS() || !a.FS.Exists(a.layoutPath()) {
		if say {
			a.StatusMsg = "No layout is saved in this project"
			a.tip("LAYOUT", ":ws save", "Save This One")
		}
		return false
	}
	data, err := a.FS.ReadFile(a.layoutPath())
	var layout savedLayout
	if err == nil {
		err = json.Unmarshal([]byte(data), &layout)
	}
	if err == nil {
		err = a.applyLayout(layout)
	}
	if err != nil {
		a.StatusMsg = "The layout in " + layoutFile + " is not taken up: " + errText(err)
		return false
	}
	a.StatusMsg = fmt.Sprintf("Layout of %s from %s", workspacesCount(a.workspaceCount()), layoutFile)
	return true
}

// ForgetLayout removes the layout that is written in the project.
func (a *App) ForgetLayout() {
	if a.ProjectRoot == "" || a.FS == nil || !a.FS.IsOS() {
		a.StatusMsg = "No project layout to remove"
		return
	}
	if !a.FS.Exists(a.layoutPath()) {
		a.StatusMsg = "No layout is saved in this project"
		return
	}
	if err := a.FS.Remove(a.layoutPath()); err != nil {
		a.StatusMsg = "NOT REMOVED: " + errText(err)
		return
	}
	a.StatusMsg = "Removed " + layoutFile + ": the project opens with the layout of the editor"
}

// applyLayout makes the workspaces of a layout those of the editor. The windows that are
// there go; the files that are open stay open. If the layout is of no use, nothing changes.
func (a *App) applyLayout(layout savedLayout) error {
	if layout.Version != 1 {
		return fmt.Errorf("it is of version %d, and version 1 is known here", layout.Version)
	}
	body := a.workspaceArea()
	fallback := a.ActiveFile
	var built []*workspace
	for _, sw := range layout.Workspaces {
		ws := &workspace{name: sw.Name, sidebar: sw.Sidebar, bottom: sw.Bottom, tasks: sw.Tasks, wins: map[int]*EditorWindow{}, wmInit: true, focus: "editor"}
		tree := a.newWMTree()
		tree.Area = body
		seen := map[string]bool{}
		var focused *ui.WMNode
		var toMinimize []*ui.WMNode // minimized when saved: minimized again once all is built
		// leaf makes the pane of a saved one, or none if it is of no use: one that is
		// there already, or of a kind that is not known.
		leaf := func(sn savedNode, parent *ui.WMNode) *ui.WMNode {
			pane := ui.WMPane{ID: sn.Pane, Kind: sn.Pane, Closable: true}
			switch kind := sn.Pane; {
			case kind == "sidebar" || kind == "bottom":
				// A layout of before the panels were panes: its sidebar is the group of Project
				// and Git, and its bottom panel the group of the tools.
				kinds := sideKinds
				if kind == "bottom" {
					kinds = bottomTabOrder
				}
				var fresh []string
				for _, k := range kinds {
					if !seen[k] {
						seen[k] = true
						fresh = append(fresh, k)
					}
				}
				if len(fresh) == 0 {
					return nil
				}
				g := a.addGroup(tree, parent, fresh, sn.Percent)
				n := g.Nodes[0]
				if sn.Focused {
					focused = n
				}
				if sn.Minimized {
					toMinimize = append(toMinimize, g)
				}
				return n
			case kind == "tasks" || isSideKind(kind) || isToolKind(kind):
				if seen[kind] {
					return nil
				}
				seen[kind] = true
				pane = a.panelPane(kind)
			case kind == "editor":
				fp := fallback
				if sn.File != "" {
					if p := filepath.Join(a.ProjectRoot, filepath.FromSlash(sn.File)); filepath.IsLocal(filepath.FromSlash(sn.File)) && a.FS.Exists(p) && !a.FS.IsDir(p) {
						fp = p
					}
				}
				win := &EditorWindow{ID: a.allocWinID(), FilePath: fp, ScrollTop: maxInt(0, sn.Top)}
				if fp != fallback || sn.File == "" || strings.HasSuffix(fp, "/"+sn.File) {
					win.Cursor = editor.Pos{Line: maxInt(0, sn.Line-1), Col: maxInt(0, sn.Col)}
				}
				ws.wins[win.ID] = win
				pane.ID, pane.Title = editorPaneID(win.ID), path.Base(fp)
			default:
				return nil
			}
			n := tree.AddLeafDirect(parent, pane, sn.Percent)
			if sn.Focused {
				focused = n
			}
			if sn.Minimized && sn.Rect == nil { // a floating one is minimized once it floats
				toMinimize = append(toMinimize, n)
			}
			return n
		}
		var build func(sn savedNode, parent *ui.WMNode, depth int)
		build = func(sn savedNode, parent *ui.WMNode, depth int) {
			if sn.Pane != "" {
				leaf(sn, parent)
				return
			}
			if depth > 32 || len(sn.Nodes) == 0 {
				return
			}
			c := tree.NewContainer(parent, parseWMLayout(sn.Layout), sn.Percent)
			for _, child := range sn.Nodes {
				build(child, c, depth+1)
			}
			if len(c.Nodes) == 0 {
				tree.Remove(c)
			} else if sn.Minimized {
				toMinimize = append(toMinimize, c)
			}
		}
		tree.Root.Layout = parseWMLayout(sw.Tree.Layout)
		if tree.Root.Layout == ui.WMLayoutSplitH || tree.Root.Layout == ui.WMLayoutSplitV {
			tree.Root.LastSplit = tree.Root.Layout
		}
		for _, child := range sw.Tree.Nodes {
			build(child, tree.Root, 1)
		}
		for _, sn := range sw.Floating {
			if len(sn.Rect) != 4 || sn.Pane == "" {
				continue
			}
			if n := leaf(sn, tree.Root); n != nil {
				n.FloatRect = ui.Rect{X: sn.Rect[0], Y: sn.Rect[1], W: sn.Rect[2], H: sn.Rect[3]}
				tree.SetFloating(n, true)
				if sn.Minimized {
					toMinimize = append(toMinimize, n)
				}
			}
		}
		for _, n := range toMinimize {
			if isWithin(n, tree.Root) {
				tree.Minimize(n)
			}
		}
		if focused != nil && !isWithin(focused, tree.Root) {
			focused = nil // it is minimized
		}
		leaves := tree.Leaves()
		if len(leaves) == 0 {
			if len(sw.Tree.Nodes) == 0 && len(sw.Floating) == 0 || len(tree.Minimized) > 0 { // saved empty, as a new one is, or with all minimized
				ws.wm, ws.focus, ws.sidebar, ws.bottom, ws.tasks = tree, "empty", false, false, false
				if built = append(built, ws); len(built) == maxWorkspaces {
					break
				}
			}
			continue
		}
		if focused == nil {
			focused = leaves[0]
			for _, n := range leaves {
				if n.Pane.Kind == "editor" {
					focused = n
					break
				}
			}
		}
		tree.Focus(focused)
		switch focused.Pane.Kind {
		case "editor":
			ws.activeWin, _ = parseEditorPaneID(focused.Pane.ID)
			ws.activeFile = ws.wins[ws.activeWin].FilePath
		case "project":
			ws.focus = "explorer"
		case "git", "tasks":
			ws.focus = focused.Pane.Kind
		default:
			ws.focus = "bottom"
		}
		if ws.activeWin == 0 { // the window to work in when the editor is gone to
			for id, win := range ws.wins {
				if ws.activeWin == 0 || id < ws.activeWin {
					ws.activeWin, ws.activeFile = id, win.FilePath
				}
			}
		}
		// What is there says what is shown: a pane is not said to be shown and not there.
		// Panels that are minimized are not shown: shown, they would be restored.
		there := func(k string) bool { return tree.FindByPaneID(k) != nil }
		if slices.ContainsFunc(sideKinds, func(k string) bool { return seen[k] }) {
			ws.sidebar = slices.ContainsFunc(sideKinds, there)
		}
		if slices.ContainsFunc(bottomTabOrder, func(k string) bool { return seen[k] }) {
			ws.bottom = slices.ContainsFunc(bottomTabOrder, there)
		}
		ws.tasks = there("tasks")
		switch sw.Maximized {
		case "explorer", "bottom", "tasks", "editor":
			ws.maximized = sw.Maximized
		}
		ws.wm = tree
		built = append(built, ws)
		if len(built) == maxWorkspaces {
			break
		}
	}
	if len(built) == 0 {
		return errors.New("it has no workspace with a pane")
	}
	for _, ws := range built {
		for _, win := range ws.wins {
			if win.FilePath != "" {
				a.ensureTab(win.FilePath) // a window is drawn from the buffer of its file
			}
		}
	}
	a.syncActiveWindowFromBuffer()
	a.workspaces, a.wsLast = built, 0
	if layout.SidebarTab == "project" || layout.SidebarTab == "git" {
		a.SidebarTab = layout.SidebarTab
	}
	switch layout.BottomTab {
	case "problems", "debugger", "profiler", "tests", "terminal", "output":
		a.BottomTab = layout.BottomTab
	}
	a.takeWorkspace(clampInt(layout.Shown, 0, len(built)-1))
	return nil
}
