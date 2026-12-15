package tui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/format"
)

// maxEditableBytes caps what is loaded into an editor buffer: every key makes the whole of it anew
// for the checks.
const maxEditableBytes = 16 << 20

// diskStamp identifies the on-disk version of an open file.
type diskStamp struct {
	mod  time.Time
	size int64
}

func statStamp(fp string) (diskStamp, bool) {
	fi, err := os.Stat(fp)
	if err != nil || fi.IsDir() {
		return diskStamp{}, false
	}
	return diskStamp{mod: fi.ModTime(), size: fi.Size()}, true
}

// loadBuffer reads fp into a fresh buffer. A file that exists but cannot be edited safely yields a
// buffer whose LoadErr is set; such a buffer is never written back over the original.
func (a *App) loadBuffer(fp string) *editor.Buffer {
	refuse := func(why string) *editor.Buffer {
		b := editor.NewBuffer(fp, "")
		b.LoadErr = why
		b.Lines = []string{"", "  " + filepath.Base(fp) + ": " + why, "", "  This view is read-only."}
		return b
	}
	if st, ok := statStamp(fp); ok && a.FS.IsOS() && st.size > maxEditableBytes {
		return refuse(fmt.Sprintf("file is too large to edit (%d MB)", st.size>>20))
	}
	raw, err := a.FS.ReadFile(fp)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return refuse("cannot read file: " + errText(err))
	}
	head := raw
	if len(head) > 8192 {
		head = head[:8192]
	}
	if strings.IndexByte(head, 0) >= 0 {
		return refuse("binary file")
	}
	a.rememberDisk(fp)
	b := editor.NewBuffer(fp, raw)
	a.noteRecovery(b)
	return b
}

func errText(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

func (a *App) rememberDisk(fp string) {
	if a.diskStamps == nil {
		a.diskStamps = make(map[string]diskStamp)
	}
	if st, ok := statStamp(fp); ok {
		a.diskStamps[fp] = st
	} else {
		delete(a.diskStamps, fp)
	}
}

// writeBuffer saves buf to disk, applying the on-save transforms. Unless force is set it refuses to
// overwrite a file that changed on disk since it was loaded.
func (a *App) writeBuffer(buf *editor.Buffer, force bool) (note string, err error) {
	if buf.LoadErr != "" {
		return "", errors.New(buf.LoadErr)
	}
	if !force {
		if err := a.checkDiskConflict(buf); err != nil {
			return "", err
		}
	}
	content, note := a.applySaveTransforms(buf)
	if err := a.FS.WriteFile(buf.FilePath, buf.EncodeEOL(content)); err != nil {
		return "", errors.New(errText(err))
	}
	if content != buf.Content() {
		buf.ReplaceAll(content)
	}
	buf.MarkSaved()
	a.rememberDisk(buf.FilePath)
	a.dropRecovery(buf.FilePath)
	a.recordLocalHistory(buf.FilePath, "save", content)
	a.moduleSaved(buf.FilePath)
	if buf.FilePath == a.keysPath() { // the user's shortcuts, as they are now
		said := a.StatusMsg
		a.loadKeys(true)
		note += " · " + a.StatusMsg
		a.StatusMsg = said
	}
	return note, nil
}

// checkDiskConflict reports an error when the file on disk is no longer what the buffer was loaded from.
func (a *App) checkDiskConflict(buf *editor.Buffer) error {
	raw, err := a.FS.ReadFile(buf.FilePath)
	if err != nil {
		return nil // deleted or unreadable: the write itself will decide
	}
	disk := buf.DecodeEOL(raw)
	if disk == buf.SavedContent() || disk == buf.Content() {
		return nil
	}
	return fmt.Errorf("%s changed on disk — :w! overwrites it, :e! reloads it", filepath.Base(buf.FilePath))
}

// applySaveTransforms returns the text to write: trailing whitespace of the lines that were
// changed, final newline, formatter.
func (a *App) applySaveTransforms(buf *editor.Buffer) (content, note string) {
	content = buf.Content()
	if a.Settings.TrimTrailingWhitespace && !keepsTrailingSpaces(buf.FilePath) {
		content = trimChangedLines(content, buf.SavedContent())
	}
	if a.Settings.EnsureFinalNewline && content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if a.Settings.FormatOnSave && !a.isConfigFilePath(buf.FilePath) {
		if res, tool := format.FormatFile(buf.FilePath, content); res.Err == nil && res.Changed {
			content = res.Code
			note = " (" + tool + ")"
		}
	}
	return content, note
}

// keepsTrailingSpaces tells the files in which spaces at the end of a line mean something: in
// Markdown two of them break the line.
func keepsTrailingSpaces(fp string) bool {
	switch strings.ToLower(filepath.Ext(fp)) {
	case ".md", ".markdown", ".mdx":
		return true
	}
	return false
}

// trimChangedLines takes the spaces and tabs off the end of the lines that were typed or changed
// since the file was read or saved. A line that is as it was on disk is left as it is: a test
// fixture, a patch or a string over several lines may need what it ends with, and a save should
// not change lines that nobody touched.
func trimChangedLines(content, saved string) string {
	if !strings.Contains(content, " \n") && !strings.Contains(content, "\t\n") &&
		!strings.HasSuffix(content, " ") && !strings.HasSuffix(content, "\t") {
		return content
	}
	was := make(map[string]int)
	for ln := range strings.SplitSeq(saved, "\n") {
		if ln != strings.TrimRight(ln, " \t") {
			was[ln]++
		}
	}
	lines := strings.Split(content, "\n")
	for i, ln := range lines {
		trimmed := strings.TrimRight(ln, " \t")
		if trimmed == ln {
			continue
		}
		if was[ln] > 0 {
			was[ln]--
			continue
		}
		lines[i] = trimmed
	}
	return strings.Join(lines, "\n")
}

// SaveActiveFile writes the active buffer to disk and reports whether it is safely stored.
func (a *App) SaveActiveFile() bool { return a.saveActive(false) }

func (a *App) saveActive(force bool) bool {
	buf := a.ActiveBuffer()
	if buf == nil {
		return true
	}
	note, err := a.writeBuffer(buf, force)
	if err != nil {
		a.StatusMsg = "NOT SAVED: " + err.Error()
		return false
	}
	a.recordRecentLocation(buf.FilePath, buf.Cursor.Line+1, "save")
	a.refreshGitSigns(buf.FilePath)
	a.refreshGitBlame(buf.FilePath)

	// Hot-reload settings live if the user just saved config.json or .enamisi.json
	if a.isConfigFilePath(buf.FilePath) {
		a.reloadConfigFromBuffer(buf.FilePath, buf.Content())
		return true
	}
	a.RefreshWorkspace()
	a.scheduleGoVet(buf.FilePath)
	if a.SidebarTab == "git" {
		a.refreshGitPanelData()
	}
	a.StatusMsg = "Saved " + filepath.Base(buf.FilePath) + note
	return true
}

// autoSave stores what is not saved before an action that reads the files from disk (run, build,
// test, debug): the active buffer, and every other one that was changed, since the compiler reads
// them all. It reports whether everything is stored.
func (a *App) autoSave() bool {
	if buf := a.ActiveBuffer(); buf != nil && buf.LoadErr == "" && (buf.Dirty || !a.FS.Exists(buf.FilePath)) {
		if !a.SaveActiveFile() {
			return false
		}
	}
	others := a.dirtyFiles()
	if len(others) == 0 {
		return true
	}
	if err := a.saveAll(false); err != nil {
		a.StatusMsg = "NOT SAVED: " + err.Error()
		return false
	}
	for _, fp := range others {
		a.refreshGitSigns(fp)
	}
	a.RefreshWorkspace()
	return true
}

// saveAll writes every modified buffer. It stops reporting success at the first failure.
func (a *App) saveAll(force bool) error {
	for _, fp := range a.dirtyFiles() {
		if _, err := a.writeBuffer(a.Buffers[fp], force); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(fp), err)
		}
	}
	return nil
}

// saveCopy implements `:w <name>`: it writes the buffer to another path.
func (a *App) saveCopy(arg string, force, switchTo bool) {
	buf := a.ActiveBuffer()
	if buf == nil || buf.LoadErr != "" {
		a.StatusMsg = "Nothing to save"
		return
	}
	dst := a.FS.ResolvePath(a.ProjectRoot, strings.TrimSpace(arg))
	if dst == buf.FilePath {
		a.saveActive(force)
		return
	}
	if a.FS.IsDir(dst) {
		dst = filepath.Join(dst, filepath.Base(buf.FilePath))
	}
	if a.FS.Exists(dst) && !force {
		a.StatusMsg = fmt.Sprintf("%s already exists (add ! to overwrite)", filepath.Base(dst))
		return
	}
	if other := a.Buffers[dst]; other != nil && other.Dirty && !force {
		a.StatusMsg = fmt.Sprintf("%s is open with unsaved changes (add ! to overwrite)", filepath.Base(dst))
		return
	}
	src := buf.FilePath
	isNew := !a.FS.Exists(src)
	if err := a.FS.WriteFile(dst, buf.EncodeEOL(buf.Content())); err != nil {
		a.StatusMsg = "NOT SAVED: " + errText(err)
		return
	}
	delete(a.Buffers, dst)
	if switchTo || isNew {
		if isNew {
			// The unsaved new buffer has been stored under its new name.
			buf.Dirty = false
		}
		a.OpenFile(dst)
		if isNew {
			for _, w := range a.windowsEverywhere() {
				if w.FilePath == src {
					w.FilePath = dst
				}
			}
			a.fileRenamedInWorkspaces(src, dst)
			a.dropRecovery(src)
			a.forgetTab(src)
		}
	}
	a.RefreshWorkspace()
	a.StatusMsg = "Saved " + filepath.Base(dst)
}

// forgetTab removes fp from the open tabs and buffers without touching the active file.
func (a *App) forgetTab(fp string) {
	for i, t := range a.OpenTabs {
		if t == fp {
			a.OpenTabs = append(a.OpenTabs[:i], a.OpenTabs[i+1:]...)
			break
		}
	}
	delete(a.Buffers, fp)
	delete(a.diskStamps, fp)
	a.dropRecovery(fp)
}

// reloadActive implements `:e!`: discard edits and re-read the file.
func (a *App) reloadActive() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	raw, err := a.FS.ReadFile(buf.FilePath)
	if err != nil {
		a.StatusMsg = "Cannot reload: " + errText(err)
		return
	}
	buf.Reload(raw)
	a.rememberDisk(buf.FilePath)
	a.dropRecovery(buf.FilePath)
	a.reanalyzeActive()
	a.StatusMsg = "Reloaded " + filepath.Base(buf.FilePath) + " (u to undo)"
}

// dirtyFiles lists buffers with unsaved changes, sorted.
func (a *App) dirtyFiles() []string {
	var out []string
	for fp, b := range a.Buffers {
		if b != nil && b.Dirty && b.LoadErr == "" {
			out = append(out, fp)
		}
	}
	sort.Strings(out)
	return out
}

// tryExit leaves the IDE unless that would lose unsaved work.
func (a *App) tryExit(force bool) bool {
	if dirty := a.dirtyFiles(); len(dirty) > 0 {
		if !force {
			names := make([]string, 0, 3)
			for _, fp := range dirty {
				if len(names) == 3 {
					names = append(names, "…")
					break
				}
				names = append(names, filepath.Base(fp))
			}
			a.StatusMsg = "Unsaved: " + strings.Join(names, ", ")
			a.tip("UNSAVED", ":wqa", "Save All and Quit", ":qa!", "Quit, Losing the Changes")
			return false
		}
		for _, fp := range dirty {
			a.dropRecovery(fp)
		}
	}
	a.ExitIDE()
	return true
}

// quit implements `:q` / `:wq`: close the window, else the tab, else the IDE.
func (a *App) quit(force bool) {
	switch {
	case a.WindowCount() > 1:
		a.closeEditorPane(a.ActiveWinID, force)
	case len(a.OpenTabs) > 1:
		a.closeTab(force)
	default:
		a.tryExit(force)
	}
}

// CloseCurrentTab implements :tabclose / :bd, refusing to drop unsaved changes.
func (a *App) CloseCurrentTab() { a.closeTab(false) }

func (a *App) closeTab(force bool) {
	if len(a.OpenTabs) <= 1 {
		a.StatusMsg = "Only 1 buffer is open"
		a.tip("QUIT", ":q", "Quit")
		return
	}
	idx := a.ActiveTabIndex()
	closedPath := a.OpenTabs[idx]
	if b := a.Buffers[closedPath]; b != nil && b.Dirty && b.LoadErr == "" && !force {
		a.StatusMsg = filepath.Base(closedPath) + " has unsaved changes"
		a.tip("UNSAVED", ":w", "Save", ":bd!", "Close, Losing Them")
		return
	}
	// The panes of the file close with it, but for the last one, which shows another file.
	a.syncActiveWindowFromBuffer()
	for _, w := range a.allWindows() {
		if w.FilePath == closedPath && a.WindowCount() > 1 {
			a.CloseWindowByID(w.ID)
		}
	}
	a.forgetTab(closedPath)
	if idx >= len(a.OpenTabs) {
		idx = len(a.OpenTabs) - 1
	}
	replacement := a.OpenTabs[idx]
	a.fileRenamedInWorkspaces(closedPath, replacement)
	for _, w := range a.windowsEverywhere() {
		if w.FilePath == closedPath {
			w.FilePath = replacement
			w.Cursor = editor.Pos{}
			w.ScrollTop = 0
		}
	}
	if win := a.activeWindow(); win != nil && win.FilePath != replacement {
		a.showWindow(win) // a pane of another file is worked in now
	} else {
		// OpenFile syncs the active window into ActiveFile's buffer first; point it at a live one.
		a.ActiveFile = replacement
		a.OpenFile(replacement)
	}
	a.StatusMsg = fmt.Sprintf("Closed buffer %s (%d open)", filepath.Base(closedPath), len(a.OpenTabs))
}

func (a *App) closeOtherTabs(force bool) {
	if a.ActiveFile == "" || len(a.OpenTabs) <= 1 {
		a.StatusMsg = "Already on the only open tab"
		return
	}
	shown := make(map[string]bool)
	for _, w := range a.windowsEverywhere() {
		shown[w.FilePath] = true
	}
	closed, kept := 0, 0
	for _, fp := range append([]string(nil), a.OpenTabs...) {
		if fp == a.ActiveFile {
			continue
		}
		if b := a.Buffers[fp]; b != nil && b.Dirty && !force {
			kept++
			continue
		}
		if shown[fp] {
			// Still visible in a split: only the tab goes away.
			for i, t := range a.OpenTabs {
				if t == fp {
					a.OpenTabs = append(a.OpenTabs[:i], a.OpenTabs[i+1:]...)
					break
				}
			}
		} else {
			a.forgetTab(fp)
		}
		closed++
	}
	a.StatusMsg = fmt.Sprintf("Closed %d other tab(s) · kept %s", closed, filepath.Base(a.ActiveFile))
	if kept > 0 {
		a.StatusMsg += fmt.Sprintf(" and %d unsaved", kept)
	}
}

// pollDiskChanges reloads clean buffers edited by another program and warns about dirty ones.
// It returns true when something visible changed.
func (a *App) pollDiskChanges() bool {
	if a.FS == nil || !a.FS.IsOS() {
		return false
	}
	changed := false
	for fp, buf := range a.Buffers {
		prev, known := a.diskStamps[fp]
		st, ok := statStamp(fp)
		if !known || !ok || buf.LoadErr != "" || st == prev {
			continue
		}
		a.diskStamps[fp] = st
		raw, err := a.FS.ReadFile(fp)
		if err != nil || buf.DecodeEOL(raw) == buf.SavedContent() {
			continue
		}
		changed = true
		if buf.Dirty {
			a.StatusMsg = fmt.Sprintf("WARNING: %s changed on disk while you have unsaved edits", filepath.Base(fp))
			a.tip("CHANGED ON DISK", ":w!", "Keep Yours", ":e!", "Take Theirs")
			continue
		}
		buf.Reload(raw)
		if fp == a.ActiveFile {
			a.reanalyzeActive()
		}
		a.StatusMsg = fmt.Sprintf("Reloaded %s (changed on disk)", filepath.Base(fp))
	}
	return changed
}

// applyFileEdits installs multi-file refactoring results. Open buffers get one undoable edit; they
// are also saved unless they already held unrelated unsaved work.
func (a *App) applyFileEdits(edits map[string]string, label string) error {
	var firstErr error
	fail := func(fp string, err error) {
		if firstErr == nil {
			firstErr = fmt.Errorf("%s: %s", filepath.Base(fp), errText(err))
		}
	}
	for fp, next := range edits {
		if buf := a.Buffers[fp]; buf != nil {
			a.recordLocalHistory(fp, "before-"+label, buf.Content())
			wasDirty := buf.Dirty
			buf.ReplaceAll(next)
			if !wasDirty {
				if _, err := a.writeBuffer(buf, false); err != nil {
					fail(fp, err)
				}
			}
			continue
		}
		old, err := a.FS.ReadFile(fp)
		if err != nil {
			fail(fp, err)
			continue
		}
		a.recordLocalHistory(fp, "before-"+label, old)
		if editor.DetectEOL(old) == "\r\n" && !strings.Contains(next, "\r\n") {
			next = strings.ReplaceAll(next, "\n", "\r\n")
		}
		if err := a.FS.WriteFile(fp, next); err != nil {
			fail(fp, err)
		}
	}
	return firstErr
}
