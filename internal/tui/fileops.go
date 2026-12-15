package tui

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/vcs"
)

// The files and the folders of the project are moved and deleted from the command line, with
// :mv and :rm. The menu that the right button of the mouse opens on a file types the command
// and leaves it to be changed and run with Enter: nothing is deleted by one click.

// splitArgs splits the argument of a command into words. A word in double quotes may have
// spaces in it.
func splitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	quoted, begun := false, false
	for _, r := range s {
		switch {
		case r == '"':
			quoted, begun = !quoted, true
		case (r == ' ' || r == '\t') && !quoted:
			if begun {
				out = append(out, cur.String())
				cur.Reset()
				begun = false
			}
		default:
			cur.WriteRune(r)
			begun = true
		}
	}
	if begun {
		out = append(out, cur.String())
	}
	return out
}

// quoteArg writes a path as one word of a command.
func quoteArg(p string) string {
	if strings.ContainsAny(p, " \t") {
		return `"` + p + `"`
	}
	return p
}

// moveFile implements `:mv [file] <new name>`: it gives a file another name or place. Without
// a file it is that of the editor. A buffer of the file stays as it is, with what is not saved
// and what can be undone, under the new name. A folder is moved the same way, with all that is
// open of it. A folder that the move leaves empty is removed. What names the old place in
// other files, such as an #include or an import in Python, is then shown with what it would
// be, and rewritten if that is asked for.
func (a *App) moveFile(arg string, force bool) {
	args := splitArgs(arg)
	var src, dst string
	switch len(args) {
	case 1:
		buf := a.ActiveBuffer()
		if buf == nil || buf.FilePath == "" {
			a.StatusMsg = "No file to move"
			return
		}
		src, dst = buf.FilePath, a.FS.ResolvePath(a.ProjectRoot, args[0])
	case 2:
		src, dst = a.FS.ResolvePath(a.ProjectRoot, args[0]), a.FS.ResolvePath(a.ProjectRoot, args[1])
	default:
		a.StatusMsg = "Usage: :mv [file] <new name>"
		return
	}
	if dst == src { // where names differ in small and capital letters only, the disk has the old one
		if name := filepath.Base(args[len(args)-1]); strings.EqualFold(name, filepath.Base(src)) {
			dst = filepath.Join(filepath.Dir(src), name)
		}
	} else if a.FS.IsDir(dst) && !fs.SameFile(src, dst) {
		dst = filepath.Join(dst, filepath.Base(src)) // into a folder that is there
	}
	if a.FS.IsDir(src) {
		a.moveFolder(src, dst)
		return
	}
	if dst == src {
		a.StatusMsg = "The same name: nothing moved"
		return
	}
	onDisk := a.FS.Exists(src)
	if !onDisk && a.Buffers[src] == nil {
		a.StatusMsg = "No such file: " + a.relPath(src)
		return
	}
	if a.FS.Exists(dst) && !force && !fs.SameFile(src, dst) {
		a.StatusMsg = fmt.Sprintf("%s already exists (add ! to overwrite)", a.relPath(dst))
		return
	}
	if other := a.Buffers[dst]; other != nil && other.Dirty && !force {
		a.StatusMsg = fmt.Sprintf("%s is open with unsaved changes (add ! to overwrite)", a.relPath(dst))
		return
	}
	if onDisk {
		if err := a.FS.Rename(src, dst); err != nil {
			a.StatusMsg = "NOT MOVED: " + errText(err)
			return
		}
	}
	a.fileMoved(src, dst, onDisk)
	emptied := a.dropEmptyDirs(filepath.Dir(src))
	a.RefreshWorkspace()
	if a.ActiveFile == dst {
		a.reanalyzeActive()
	}
	a.showInExplorer(dst)
	a.StatusMsg = "Moved to " + a.relPath(dst) + emptied // the line is short: the new name is what is news
	a.namesOfMoved(a.relPath(dst), []analysis.Move{{From: src, To: dst}}, nil)
}

// inProject tells whether a path is below the folder of the project, and not that folder.
func (a *App) inProject(p string) bool {
	_, ok := fs.Inside(a.ProjectRoot, p)
	return ok
}

// dropEmptyDirs removes a folder of the project that has nothing left in it, and those above
// it that it was all of. A folder with no file is not in the list of files: left behind, it
// would be seen nowhere here. It returns what to add to the news of the status line.
func (a *App) dropEmptyDirs(dir string) string {
	top := ""
	for a.inProject(dir) && a.FS.RemoveEmptyDir(dir) == nil {
		top, dir = dir, filepath.Dir(dir)
	}
	if top == "" {
		return ""
	}
	return ", empty " + a.relPath(top) + "/ removed"
}

// openUnder returns the files below a folder of which something is known by their name here:
// those that are open, shown, or have a breakpoint or a bookmark.
func (a *App) openUnder(dir string) []string {
	seen := map[string]bool{}
	add := func(fp string) {
		if _, ok := fs.Inside(dir, fp); ok {
			seen[fp] = true
		}
	}
	for fp := range a.Buffers {
		add(fp)
	}
	for _, fp := range a.OpenTabs {
		add(fp)
	}
	for _, w := range a.windowsEverywhere() {
		add(w.FilePath)
	}
	for fp := range a.Breakpoints {
		add(fp)
	}
	for _, b := range a.Bookmarks {
		add(b.FilePath)
	}
	out := make([]string, 0, len(seen))
	for fp := range seen {
		out = append(out, fp)
	}
	slices.Sort(out)
	return out
}

// forgetUnder drops what was worked out of the files of a folder that is there no more.
func (a *App) forgetUnder(dir string) {
	var gone []string
	for fp := range a.Diagnostics {
		if _, ok := fs.Inside(dir, fp); ok {
			gone = append(gone, fp)
		}
	}
	for fp := range a.RunTargets {
		if _, ok := fs.Inside(dir, fp); ok {
			gone = append(gone, fp)
		}
	}
	for _, fp := range gone {
		a.forgetFile(fp)
	}
}

// moveFolder gives a folder of the project another name or place. It is never put over
// anything that is there, whatever is added to the command.
func (a *App) moveFolder(src, dst string) {
	_, inItself := fs.Inside(src, dst)
	respelled := fs.SameFile(src, dst)
	switch {
	case !a.inProject(src):
		a.StatusMsg = "Not a folder of the project, not moved: " + src
		return
	case dst == src:
		a.StatusMsg = "The same name: nothing moved"
		return
	case inItself:
		a.StatusMsg = "A folder is not moved into itself"
		return
	case a.FS.Exists(dst) && !respelled:
		a.StatusMsg = a.relPath(dst) + " already exists: a folder is not put over it"
		return
	}
	if open := a.openUnder(dst); len(open) > 0 && !respelled {
		a.StatusMsg = a.relPath(open[0]) + " is open under that name: close it first"
		return
	}
	moved := a.openUnder(src)
	if err := a.FS.Rename(src, dst); err != nil {
		a.StatusMsg = "NOT MOVED: " + errText(err)
		return
	}
	for _, fp := range moved {
		rest, _ := fs.Inside(src, fp)
		to := filepath.Join(dst, rest)
		a.fileMoved(fp, to, a.FS.Exists(to))
	}
	a.forgetUnder(src)
	a.dirsMoved(src, dst)
	emptied := a.dropEmptyDirs(filepath.Dir(src))
	a.RefreshWorkspace()
	a.showInExplorer(dst)
	if _, ok := fs.Inside(dst, a.ActiveFile); ok {
		a.reanalyzeActive()
		a.showInExplorer(a.ActiveFile)
	}
	a.StatusMsg = "Moved to " + a.relPath(dst) + "/" + emptied
	var files []analysis.Move
	for _, fp := range a.Files {
		if rest, ok := fs.Inside(dst, fp); ok {
			files = append(files, analysis.Move{From: filepath.Join(src, rest), To: fp})
		}
	}
	a.namesOfMoved(a.relPath(dst)+"/", files, []analysis.Move{{From: src, To: dst}})
}

// fileMoved makes all that was known of a file by its name known by its new one.
func (a *App) fileMoved(src, dst string, onDisk bool) {
	if a.Buffers[dst] != nil || slices.Contains(a.OpenTabs, dst) {
		a.forgetTab(dst) // the file that was written over
	}
	if buf := a.Buffers[src]; buf != nil {
		buf.FilePath = dst
		a.Buffers[dst] = buf
		delete(a.Buffers, src)
	}
	for i, tab := range a.OpenTabs {
		if tab == src {
			a.OpenTabs[i] = dst
		}
	}
	for _, w := range a.windowsEverywhere() {
		if w.FilePath == src {
			w.FilePath = dst
		}
	}
	if a.ActiveFile == src {
		a.ActiveFile = dst
	}
	a.fileRenamedInWorkspaces(src, dst)
	delete(a.diskStamps, src)
	a.dropRecovery(src)
	if onDisk {
		a.rememberDisk(dst)
	}
	if stops := a.Breakpoints[src]; stops != nil {
		a.Breakpoints[dst] = stops
	}
	if conds := a.BreakpointConds[src]; conds != nil {
		if a.BreakpointConds == nil {
			a.BreakpointConds = map[string]map[int]string{}
		}
		a.BreakpointConds[dst] = conds
		for ln, cond := range conds {
			debugger.SetBreakpointCond(src, ln, "")
			debugger.SetBreakpointCond(dst, ln, cond)
		}
		delete(a.BreakpointConds, src)
	}
	if logs := a.BreakpointLogs[src]; logs != nil {
		if a.BreakpointLogs == nil {
			a.BreakpointLogs = map[string]map[int]string{}
		}
		a.BreakpointLogs[dst] = logs
		delete(a.BreakpointLogs, src)
	}
	if lines, ok := a.bpLines[src]; ok {
		a.bpLines[dst] = lines
		delete(a.bpLines, src)
	}
	marked := false
	for i := range a.Bookmarks {
		if a.Bookmarks[i].FilePath == src {
			a.Bookmarks[i].FilePath, marked = dst, true
		}
	}
	if marked {
		_ = analysis.SaveBookmarks(a.Bookmarks)
	}
	a.forgetFile(src)
}

// removeFile implements `:rm <file>`: it deletes a file of the project. The file is named in
// full, so that what is deleted is read before Enter is pressed. Its text is put into the local
// history first, where :history finds it again once :e has opened a file of that name. A
// folder is deleted the same way, with `!` if it has files in it.
func (a *App) removeFile(arg string, force bool) {
	args := splitArgs(arg)
	if len(args) != 1 {
		a.StatusMsg = "Usage: :rm <file>"
		return
	}
	fp := a.FS.ResolvePath(a.ProjectRoot, args[0])
	rel := a.relPath(fp)
	switch buf := a.Buffers[fp]; {
	case !a.inProject(fp):
		a.StatusMsg = "Not in the project, not deleted: " + fp
		return
	case a.FS.IsDir(fp):
		a.removeFolder(fp, force)
		return
	case !a.FS.Exists(fp):
		a.StatusMsg = "No such file: " + rel
		return
	case buf != nil && buf.Dirty && buf.LoadErr == "" && !force:
		a.StatusMsg = fmt.Sprintf("%s has unsaved changes (add ! to delete it anyway)", rel)
		return
	}
	kept := false
	if raw, err := a.FS.ReadFile(fp); err == nil && raw != "" && len(raw) <= maxHistoryBytes && utf8.ValidString(raw) {
		_, err := vcs.RecordSnapshot(fp, "Deleted", raw)
		kept = err == nil
	}
	if err := a.FS.Remove(fp); err != nil {
		a.StatusMsg = "NOT DELETED: " + errText(err)
		return
	}
	a.fileGone(fp)
	emptied := a.dropEmptyDirs(filepath.Dir(fp))
	a.RefreshWorkspace()
	a.StatusMsg = "Deleted " + filepath.Base(fp)
	if kept {
		a.StatusMsg += " (text kept in :history)"
	}
	a.StatusMsg += emptied
}

// maxHistoryBytes is the largest text that is put into the local history before it is deleted.
const maxHistoryBytes = 4 << 20

// maxFolderFiles is how many files a folder may hold and still be deleted from here. The text
// of each is read and put into the local history first, between two keys.
const maxFolderFiles = 500

// filesCount says how many files there are.
func filesCount(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// removeFolder deletes a folder of the project, which was asked for by its full name. With
// files in it that takes `!`, after the line has told how many they are. The texts go into the
// local history as that of one file does. What Git keeps of a repository is not deleted here.
func (a *App) removeFolder(dir string, force bool) {
	rel := a.relPath(dir)
	files, err := a.FS.ListAll(dir, maxFolderFiles)
	switch {
	case errors.Is(err, fs.ErrTooMany):
		a.StatusMsg = fmt.Sprintf("%s/ holds more than %d files: not deleted from here", rel, maxFolderFiles)
		return
	case err != nil:
		a.StatusMsg = "NOT DELETED: " + errText(err)
		return
	case a.FS.Exists(filepath.Join(dir, ".git")):
		a.StatusMsg = rel + "/ is a Git repository: not deleted from here"
		return
	}
	for _, fp := range files {
		if strings.Contains(filepath.ToSlash(fp[len(dir):]), "/.git/") || filepath.Base(fp) == ".git" {
			a.StatusMsg = rel + "/ holds a Git repository: not deleted from here"
			return
		}
	}
	open := a.openUnder(dir)
	if !force {
		unsaved := 0
		for _, fp := range open {
			if buf := a.Buffers[fp]; buf != nil && buf.Dirty && buf.LoadErr == "" {
				unsaved++
			}
		}
		// What to do comes first: the end of a long line is cut off in the status line.
		switch {
		case unsaved > 0:
			a.StatusMsg = fmt.Sprintf("Add ! to delete %s/: %s, %d unsaved", rel, filesCount(len(files)), unsaved)
			return
		case len(files) > 0:
			a.StatusMsg = fmt.Sprintf("Add ! to delete %s/: %s", rel, filesCount(len(files)))
			return
		}
	}
	kept := 0
	for _, fp := range files {
		if raw, err := a.FS.ReadFile(fp); err == nil && raw != "" && len(raw) <= maxHistoryBytes && utf8.ValidString(raw) {
			if _, err := vcs.RecordSnapshot(fp, "Deleted", raw); err == nil {
				kept++
			}
		}
	}
	if err := a.FS.Remove(dir); err != nil {
		a.StatusMsg = "NOT DELETED: " + errText(err)
		return
	}
	for _, fp := range open {
		a.fileGone(fp)
	}
	a.forgetUnder(dir)
	emptied := a.dropEmptyDirs(filepath.Dir(dir))
	a.RefreshWorkspace()
	a.StatusMsg = fmt.Sprintf("Deleted %s/", rel)
	if len(files) > 0 {
		a.StatusMsg = fmt.Sprintf("Deleted %s/: %s, %d kept in :history", rel, filesCount(len(files)), kept)
	}
	a.StatusMsg += emptied
}

// fileGone closes what shows a file that is there no more, and forgets what was known of it.
func (a *App) fileGone(fp string) {
	at := slices.Index(a.OpenTabs, fp)
	a.forgetTab(fp)
	if at >= 0 {
		next := ""
		if len(a.OpenTabs) > 0 {
			next = a.OpenTabs[minInt(at, len(a.OpenTabs)-1)]
		}
		for _, w := range a.windowsEverywhere() {
			if w.FilePath == fp {
				w.FilePath, w.Cursor, w.ScrollTop = next, editor.Pos{}, 0
			}
		}
		if a.ActiveFile == fp {
			// OpenFile syncs the active window into the buffer of ActiveFile first: it is to
			// be one that is still there.
			if a.ActiveFile = next; next != "" {
				a.OpenFile(next)
			} else {
				a.FocusPanel("explorer") // no file is open: the list of them is where to go on
			}
		}
	}
	delete(a.Breakpoints, fp)
	if conds := a.BreakpointConds[fp]; conds != nil {
		for ln := range conds {
			debugger.SetBreakpointCond(fp, ln, "")
		}
		delete(a.BreakpointConds, fp)
	}
	delete(a.BreakpointLogs, fp)
	delete(a.bpLines, fp)
	if n := len(a.Bookmarks); n > 0 {
		a.Bookmarks = slices.DeleteFunc(a.Bookmarks, func(b analysis.Bookmark) bool { return b.FilePath == fp })
		if len(a.Bookmarks) != n {
			_ = analysis.SaveBookmarks(a.Bookmarks)
		}
	}
	a.forgetFile(fp)
}

// forgetFile drops what was worked out of a file under a name that it has no more.
func (a *App) forgetFile(fp string) {
	delete(a.Diagnostics, fp)
	delete(a.CompilerDiagnostics, fp)
	delete(a.VetDiagnostics, fp)
	delete(a.RunTargets, fp)
	delete(a.SemDecor, fp)
	delete(a.GitSigns, fp)
	delete(a.GitBlame, fp)
	delete(a.Breakpoints, fp)
	if conds := a.BreakpointConds[fp]; conds != nil {
		for ln := range conds {
			debugger.SetBreakpointCond(fp, ln, "")
		}
		delete(a.BreakpointConds, fp)
	}
	delete(a.BreakpointLogs, fp)
	delete(a.bpLines, fp)
	delete(a.heavyFiles, fp)
	delete(a.markLines, fp)
	delete(a.movedFindings, fp)
	if a.Index != nil {
		delete(a.Index.ByFile, fp)
	}
}
