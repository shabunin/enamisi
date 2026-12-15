package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/editor"
)

// After :mv, other files may still name what was moved by the place it had: an #include, an
// import of Python, the import of a Go package whose folder was moved. They are looked for
// in the background and shown, each line as it is and as it would be. Nothing is rewritten
// until that is asked for: Esc leaves every line as it is, and :moved shows them again.

// movedNames is what the last move left to be rewritten.
type movedNames struct {
	what  string // the new place, as the status line names it
	found analysis.MovedNames
}

// mostMovedLines is how many lines the preview lists one by one.
const mostMovedLines = 200

// namesOfMoved looks for what names the old place of what was moved, and shows it. If the
// search is not done at once, the editor is given back and the lines are told when they are
// found.
func (a *App) namesOfMoved(what string, moved, dirs []analysis.Move) {
	a.movedSeq++
	a.moved = nil
	if len(moved) == 0 {
		return
	}
	seq, fsys, root, files := a.movedSeq, a.FS, a.ProjectRoot, slices.Clone(a.Files)
	open := make(map[string]string)
	for fp, buf := range a.Buffers {
		if buf != nil && buf.LoadErr == "" {
			switch strings.ToLower(extOf(fp)) {
			case ".go", ".py", ".c", ".h", ".cc", ".cpp", ".cxx", ".hh", ".hpp", ".hxx", ".inc":
				open[fp] = buf.Content()
			}
		}
	}
	ch := make(chan analysis.MovedNames, 1)
	a.background("the names of what was moved", func() {
		defer close(ch) // if it fails, nothing is found
		ch <- analysis.NamesOfMoved(fsys, root, files, moved, dirs, func(fp string) (string, bool) {
			src, ok := open[fp]
			return src, ok
		})
	})
	select {
	case found := <-ch:
		a.showNamesOfMoved(what, found, true)
	case <-time.After(gitSyncWait):
		a.background("the names of what was moved", func() {
			found := <-ch
			a.PostAsync(func() {
				if seq == a.movedSeq {
					a.showNamesOfMoved(what, found, false)
					a.Render()
				}
			})
		})
	}
}

func extOf(fp string) string {
	if i := strings.LastIndexByte(fp, '.'); i >= 0 && !strings.ContainsRune(fp[i:], '/') {
		return fp[i:]
	}
	return ""
}

// linesIn tells how many lines in how many files, in words.
func linesIn(found analysis.MovedNames) string {
	lines, files := "lines", "files"
	if len(found.Lines) == 1 {
		lines = "line"
	}
	if len(found.Files) == 1 {
		files = "file"
	}
	return fmt.Sprintf("%d %s in %d %s", len(found.Lines), lines, len(found.Files), files)
}

// leftOf tells the lines that name the old place and are not rewritten.
func leftOf(found analysis.MovedNames) string {
	if len(found.Left) == 0 {
		return ""
	}
	at := found.Left
	more := ""
	if len(at) > 3 {
		at, more = at[:3], fmt.Sprintf(" and %d more", len(found.Left)-3)
	}
	return "not rewritten, see " + strings.Join(at, ", ") + more
}

// showNamesOfMoved keeps what was found. The preview is opened if the editor waits for
// nothing else: it is not put over what is being typed.
func (a *App) showNamesOfMoved(what string, found analysis.MovedNames, atOnce bool) {
	if len(found.Lines) == 0 {
		if left := leftOf(found); left != "" {
			a.StatusMsg = "Moved to " + what + " — " + left
		}
		return
	}
	a.moved = &movedNames{what: what, found: found}
	idle := a.Overlay == OverlayNone && (a.Vim == nil || a.Vim.Mode == editor.VimNormal && a.Vim.PendingOp == 0)
	if atOnce || idle {
		a.openMovedPreview()
		return
	}
	a.StatusMsg = linesIn(found) + " name the old place"
	a.tip("MOVED", ":moved", "Show Them")
}

// openMovedPreview shows the lines that name the old place of what was moved last, as they
// are and as they would be.
func (a *App) openMovedPreview() {
	m := a.moved
	if m == nil || len(m.found.Lines) == 0 {
		a.StatusMsg = "Nothing names an old place: no line is left to rewrite after :mv"
		return
	}
	detail := "Undone with u in a file that is open; the others are kept in :history"
	if left := leftOf(m.found); left != "" {
		detail += ". " + strings.ToUpper(left[:1]) + left[1:]
	}
	items := []menuItem{{"Rewrite", "Rewrite " + linesIn(m.found), detail, a.rewriteMoved}}
	for i, ln := range m.found.Lines {
		if i == mostMovedLines {
			break
		}
		items = append(items, menuItem{
			"Line", a.relPath(ln.File) + ":" + strconv.Itoa(ln.Line), ln.Was + "  →  " + ln.Now,
			func() {
				a.executeHitbox(Hitbox{Kind: "goto", Payload: ln.File, Line: ln.Line})
				a.StatusMsg = "Not rewritten yet"
				a.tip("MOVED", ":moved", "Show the Lines Again")
			},
		})
	}
	a.openMenu("the move to "+m.what, items)
	a.StatusMsg = linesIn(m.found) + " name the old place"
	a.tip("MOVED", "Enter", "Rewrite Them")
}

// rewriteMoved rewrites the lines that the preview has shown. A file that was changed since
// they were found is left as it is.
func (a *App) rewriteMoved() {
	m := a.moved
	if m == nil {
		return
	}
	a.moved = nil
	edits := make(map[string]string, len(m.found.Files))
	changed := 0
	for fp, next := range m.found.Files {
		var now string
		if buf := a.Buffers[fp]; buf != nil {
			now = buf.Content()
		} else if src, err := a.FS.ReadFile(fp); err == nil {
			now = src
		} else {
			changed++
			continue
		}
		if now != m.found.Base[fp] {
			changed++
			continue
		}
		edits[fp] = next
	}
	err := a.applyFileEdits(edits, "move")
	a.RefreshWorkspace()
	a.reanalyzeActive()
	lines := 0
	for _, ln := range m.found.Lines {
		if _, ok := edits[ln.File]; ok {
			lines++
		}
	}
	msg := fmt.Sprintf("Rewrote %d of %s", lines, linesIn(m.found))
	if lines == len(m.found.Lines) {
		msg = "Rewrote " + linesIn(m.found)
	}
	if changed > 0 {
		msg += fmt.Sprintf(", %s changed meanwhile and left", filesCount(changed))
	}
	if err != nil {
		msg = "Incomplete: " + err.Error()
	} else if left := leftOf(m.found); left != "" {
		msg += " — " + left
	}
	a.StatusMsg = msg
}
