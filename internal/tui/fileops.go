package tui

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"charm-ide/internal/analysis"
	"charm-ide/internal/editor"
	"charm-ide/internal/vcs"
)

// The files of the project are moved and deleted from the command line, with :mv and :rm. The
// menu that the right button of the mouse opens on a file types the command and leaves it to be
// changed and run with Enter: nothing is deleted by one click.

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
// and what can be undone, under the new name. Nothing else is changed: what names the file,
// such as an #include or an import in Python, is not rewritten.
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
	if a.FS.IsDir(src) {
		a.StatusMsg = a.relPath(src) + " is a directory: only files are moved"
		return
	}
	if a.FS.IsDir(dst) {
		dst = filepath.Join(dst, path.Base(src))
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
	if a.FS.Exists(dst) && !force {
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
	a.RefreshWorkspace()
	if a.ActiveFile == dst {
		a.reanalyzeActive()
	}
	a.showInExplorer(dst)
	a.StatusMsg = "Moved to " + a.relPath(dst) // the line is short: the new name is what is news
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
	for _, w := range a.allWindows() {
		if w.FilePath == src {
			w.FilePath = dst
		}
	}
	if a.ActiveFile == src {
		a.ActiveFile = dst
	}
	delete(a.diskStamps, src)
	a.dropRecovery(src)
	if onDisk {
		a.rememberDisk(dst)
	}
	if stops := a.Breakpoints[src]; stops != nil {
		a.Breakpoints[dst] = stops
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
// history first, where :history finds it again once :e has opened a file of that name.
func (a *App) removeFile(arg string, force bool) {
	args := splitArgs(arg)
	if len(args) != 1 {
		a.StatusMsg = "Usage: :rm <file>"
		return
	}
	fp := a.FS.ResolvePath(a.ProjectRoot, args[0])
	rel := a.relPath(fp)
	switch buf := a.Buffers[fp]; {
	case !strings.HasPrefix(fp, a.ProjectRoot+"/"):
		a.StatusMsg = "Not in the project, not deleted: " + fp
		return
	case a.FS.IsDir(fp):
		a.StatusMsg = rel + " is a directory: only files are deleted"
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
	a.RefreshWorkspace()
	a.StatusMsg = "Deleted " + path.Base(fp)
	if kept {
		a.StatusMsg += " (text kept in :history)"
	}
}

// maxHistoryBytes is the largest text that is put into the local history before it is deleted.
const maxHistoryBytes = 4 << 20

// fileGone closes what shows a file that is there no more, and forgets what was known of it.
func (a *App) fileGone(fp string) {
	at := slices.Index(a.OpenTabs, fp)
	a.forgetTab(fp)
	if at >= 0 {
		next := ""
		if len(a.OpenTabs) > 0 {
			next = a.OpenTabs[minInt(at, len(a.OpenTabs)-1)]
		}
		for _, w := range a.allWindows() {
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
	delete(a.heavyFiles, fp)
	delete(a.markLines, fp)
	delete(a.movedFindings, fp)
	if a.Index != nil {
		delete(a.Index.ByFile, fp)
	}
}

// showInExplorer puts the selection of the file list on a file.
func (a *App) showInExplorer(fp string) {
	if i := slices.Index(a.Files, fp); i >= 0 {
		a.ExplorerIdx = i
		a.ensureExplorerVisible()
	}
}
