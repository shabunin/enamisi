package tui

import (
	"path/filepath"
	"slices"
	"strings"
)

// The sidebar shows the files of the project as a tree: a folder is a row that is opened and
// closed, and a file is a row below its folder. A folder that holds nothing but one folder is
// shown in one row with it, as cmd/charm-ide. Folders start closed, but for those that the
// file of the editor is in.
//
// The tree is made when the list of files changes, and its rows when a folder is opened or
// closed: nothing of it is worked out for a key that is typed.

// treeDir is a folder with what is in it.
type treeDir struct {
	path, name string
	dirs       []*treeDir
	files      []string
	count      int // the files below it, however deep
}

// treeRow is a row of the sidebar: a file, or a folder.
type treeRow struct {
	path, name string
	depth      int
	dir, open  bool
	count      int // of a folder: the files below it
}

type fileTree struct {
	first  *string // tells the list of files that the tree was made of
	n      int
	of     string // the folder of the project
	root   *treeDir
	rows   []treeRow
	fresh  bool   // the rows are of the folders as they are open now
	wanted string // what is to be chosen once it is in the list
}

// explorerRows returns the rows of the tree as they are shown, from the first.
func (a *App) explorerRows() []treeRow {
	t := &a.tree
	var first *string
	if len(a.Files) > 0 {
		first = &a.Files[0]
	}
	if t.root != nil && t.first == first && t.n == len(a.Files) && t.of == a.ProjectRoot {
		if !t.fresh {
			t.rows, t.fresh = a.treeRows(t.root, 0, t.rows[:0]), true
		}
		return t.rows
	}
	chosen := ""
	if t.fresh && a.ExplorerIdx >= 0 && a.ExplorerIdx < len(t.rows) {
		chosen = t.rows[a.ExplorerIdx].path
	}
	t.first, t.n, t.of = first, len(a.Files), a.ProjectRoot
	t.root = treeOf(a.ProjectRoot, a.Files)
	t.rows, t.fresh = a.treeRows(t.root, 0, nil), true
	if t.wanted != "" { // a file that was not in the list when it was to be shown, as one not saved yet
		chosen = t.wanted
	}
	if chosen != "" { // the row that was chosen stays chosen, wherever it is now
		if i := slices.IndexFunc(t.rows, func(r treeRow) bool { return r.path == chosen }); i >= 0 {
			a.ExplorerIdx = i
			if chosen == t.wanted {
				t.wanted = ""
				a.ensureExplorerVisible()
			}
		}
	}
	return t.rows
}

// treeOf makes the tree of a list of files.
func treeOf(root string, files []string) *treeDir {
	top := &treeDir{path: root}
	dirs := map[string]*treeDir{root: top}
	var dirOf func(p string) *treeDir
	dirOf = func(p string) *treeDir {
		if d := dirs[p]; d != nil {
			return d
		}
		up := filepath.Dir(p)
		if up == p || !strings.HasPrefix(p, root+string(filepath.Separator)) {
			return top // not of the project: it is shown at the top, by its whole name
		}
		d := &treeDir{path: p, name: filepath.Base(p)}
		parent := dirOf(up)
		parent.dirs = append(parent.dirs, d)
		dirs[p] = d
		return d
	}
	for _, fp := range files {
		d := dirOf(filepath.Dir(fp))
		d.files = append(d.files, fp)
	}
	var count func(d *treeDir) int
	count = func(d *treeDir) int {
		slices.SortFunc(d.dirs, func(x, y *treeDir) int { return strings.Compare(x.name, y.name) })
		d.count = len(d.files)
		for _, sub := range d.dirs {
			d.count += count(sub)
		}
		return d.count
	}
	count(top)
	return top
}

// treeRows adds the rows of what is in a folder: its folders, with what is in those that are
// open, and then its files.
func (a *App) treeRows(d *treeDir, depth int, rows []treeRow) []treeRow {
	for _, sub := range d.dirs {
		name := sub.name
		for len(sub.dirs) == 1 && len(sub.files) == 0 {
			sub = sub.dirs[0]
			name += "/" + sub.name
		}
		open := a.openDirs[sub.path]
		rows = append(rows, treeRow{path: sub.path, name: name, depth: depth, dir: true, open: open, count: sub.count})
		if open {
			rows = a.treeRows(sub, depth+1, rows)
		}
	}
	for _, fp := range d.files {
		name := filepath.Base(fp)
		if d.path == a.ProjectRoot && filepath.Dir(fp) != d.path {
			name = fp
		}
		rows = append(rows, treeRow{path: fp, name: name, depth: depth})
	}
	return rows
}

// explorerRow returns the row that is chosen in the tree.
func (a *App) explorerRow() (treeRow, bool) {
	rows := a.explorerRows()
	if a.ExplorerIdx < 0 || a.ExplorerIdx >= len(rows) {
		return treeRow{}, false
	}
	return rows[a.ExplorerIdx], true
}

// setDirOpen opens or closes a folder of the tree.
func (a *App) setDirOpen(dir string, open bool) {
	if a.openDirs[dir] == open {
		return
	}
	if a.openDirs == nil {
		a.openDirs = make(map[string]bool)
	}
	if open {
		a.openDirs[dir] = true
	} else {
		delete(a.openDirs, dir)
	}
	a.tree.fresh = false
}

// toggleDir opens a folder of the tree that is closed, and closes one that is open. The row
// of the folder is chosen.
func (a *App) toggleDir(dir string) {
	a.setDirOpen(dir, !a.openDirs[dir])
	a.chooseRow(dir)
}

// chooseRow puts the selection on the row of a file or a folder, if it is shown, and tells
// whether it is. A folder that is shown in one row with the one it holds is that row.
func (a *App) chooseRow(p string) bool {
	rows := a.explorerRows()
	i := slices.IndexFunc(rows, func(r treeRow) bool {
		return r.path == p || r.dir && strings.HasPrefix(r.path, p+string(filepath.Separator))
	})
	if i < 0 {
		return false
	}
	a.tree.wanted = ""
	a.ExplorerIdx = i
	a.ensureExplorerVisible()
	return true
}

// showInExplorer opens the folders that a file or a folder is in, and puts the selection of
// the tree on it.
func (a *App) showInExplorer(p string) {
	if a.ProjectRoot == "" || !strings.HasPrefix(p, a.ProjectRoot+string(filepath.Separator)) {
		a.chooseRow(p)
		return
	}
	for up := filepath.Dir(p); up != a.ProjectRoot && len(up) > len(a.ProjectRoot); up = filepath.Dir(up) {
		a.setDirOpen(up, true)
	}
	if !a.chooseRow(p) {
		a.tree.wanted = p
	}
}

// foldAll closes every folder of the tree, and unfoldAll opens every one.
func (a *App) foldAll() {
	clear(a.openDirs)
	a.tree.fresh = false
	a.ExplorerIdx, a.ExplorerScroll = 0, 0
	a.StatusMsg = "Closed all folders"
}

func (a *App) unfoldAll() {
	a.explorerRows()
	var open func(d *treeDir)
	open = func(d *treeDir) {
		for _, sub := range d.dirs {
			a.setDirOpen(sub.path, true)
			open(sub)
		}
	}
	chosen, had := a.explorerRow()
	open(a.tree.root)
	if had {
		a.chooseRow(chosen.path)
	}
	a.StatusMsg = "Opened all folders"
}

// dirsMoved keeps the folders of the tree open that were open under the name a folder had.
func (a *App) dirsMoved(src, dst string) {
	for dir := range a.openDirs {
		if dir == src || strings.HasPrefix(dir, src+string(filepath.Separator)) {
			delete(a.openDirs, dir)
			a.openDirs[dst+strings.TrimPrefix(dir, src)] = true
		}
	}
	a.tree.fresh = false
}

// explorerLeft closes the folder that is chosen, or goes to the folder that the row is in.
func (a *App) explorerLeft() {
	row, ok := a.explorerRow()
	if !ok {
		return
	}
	if row.dir && row.open {
		a.toggleDir(row.path)
		return
	}
	rows := a.explorerRows()
	for i := a.ExplorerIdx - 1; i >= 0; i-- {
		if rows[i].depth < row.depth {
			a.ExplorerIdx = i
			a.ensureExplorerVisible()
			return
		}
	}
}

// openDirMenu shows what can be done with a folder of the tree. Renaming and deleting type
// their command into the command line, as they do for a file.
func (a *App) openDirMenu(dir string) {
	rel := a.relPath(dir)
	word := quoteArg(rel)
	fold := menuItem{"Nav", "Open it", "", func() { a.toggleDir(dir) }}
	if a.openDirs[dir] {
		fold.title = "Close it"
	}
	a.chooseRow(dir)
	a.Focus = "explorer"
	a.openMenu("folder "+rel+"/", []menuItem{
		fold,
		{"Edit", "New file in it…", "Types :e " + rel + "/ — a name with / makes a folder", func() {
			a.openCommandLine("e " + rel + "/")
		}},
		{"Edit", "Rename or move…", "Types :mv — change the new name, then Enter. What names the old one is shown after", func() {
			a.openCommandLine("mv " + word + " " + word)
		}},
		{"Edit", "Delete…", "Types :rm — Enter tells how many files it holds", func() {
			a.openCommandLine("rm " + word)
		}},
		{"Edit", "Copy its path", rel, func() {
			a.copyText(rel)
			a.StatusMsg = "Copied " + rel
		}},
		{"Nav", "Open all folders", "", a.unfoldAll},
		{"Nav", "Close all folders", "", a.foldAll},
	})
}
