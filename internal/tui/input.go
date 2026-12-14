package tui

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"charm-ide/internal/analysis"
	"charm-ide/internal/editor"
)

// isTypedText reports whether raw is printable text rather than a control key or escape sequence.
func isTypedText(raw string) bool {
	if raw == "" || raw[0] == 0x1b {
		return false
	}
	for _, r := range raw {
		if r < 32 || r == 127 || r == utf8.RuneError {
			return false
		}
	}
	return true
}

// dropLastRune removes the last character of s, for Backspace in one-line inputs.
func dropLastRune(s string) string {
	_, n := utf8.DecodeLastRuneInString(s)
	return s[:len(s)-n]
}

// oneLine flattens pasted text so it fits a one-line input.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(strings.TrimRight(s, "\r\n")))
}

// HandlePaste delivers pasted text to whatever currently takes typed text.
func (a *App) HandlePaste(text string) {
	if text == "" || !a.InIDE {
		return
	}
	a.Guard("paste", func() { a.paste(text) })
	if a.InIDE {
		a.Guard("rendering", a.Render)
	}
}

func (a *App) paste(text string) {
	switch a.Overlay {
	case OverlayNone, OverlayComplete:
		a.Overlay = OverlayNone
	case OverlayRename:
		a.RenameQuery += oneLine(text)
		return
	case OverlayDebugEval:
		a.DebugEvalQuery += oneLine(text)
		return
	case OverlayFindInFiles:
		a.pasteFind(text)
		return
	case OverlayGotoFile, OverlayGotoSymbol, OverlayFind, OverlayRefs, OverlayExCmd, OverlayBuffers, OverlayTargets, OverlaySearchEverywhere:
		if a.Overlay == OverlayExCmd {
			a.editCommandLine(oneLine(text))
			return
		}
		a.OverlayQuery += oneLine(text)
		a.OverlayIdx = 0
		return
	case OverlayGotoLine:
		for _, r := range text {
			if r >= '0' && r <= '9' {
				a.OverlayQuery += string(r)
			}
		}
		return
	case OverlaySettings:
		if a.SettingsFiltering {
			a.SettingsFilter += oneLine(text)
			a.SettingsIdx, a.SettingsScroll = 0, 0
		}
		return
	default:
		return // overlays without a text field
	}

	switch {
	case a.Focus == "git":
		if a.Git.PromptMode != "" && !a.gitPromptIsConfirm() {
			a.Git.PromptInput += oneLine(text)
		} else {
			a.StatusMsg = "Nothing to paste into here — press Esc to return to the editor"
		}
		return
	case a.paneHasKeyboard():
		if a.BottomTab == "terminal" {
			a.ensureTerminal()
		}
		if p := a.bottomPane(); p.live() {
			p.off, p.sel = 0, nil
			p.sess.Paste(text)
		}
		return
	case a.Focus == "bottom" && a.BottomTab == "debugger" && a.Debug != nil && a.Debug.ActiveSubView == "console":
		a.DebugConsoleLine += oneLine(text)
		return
	case a.isDebugMode():
		a.StatusMsg = "DEBUG mode is read-only (press x to stop debugging)"
		return
	case a.Focus != "editor":
		a.StatusMsg = "Nothing to paste into here — press Esc to return to the editor"
		return
	}

	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	normalized := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	if !utf8.ValidString(normalized) {
		normalized = strings.ToValidUTF8(normalized, "�")
	}
	normalized = strings.ReplaceAll(normalized, "\x00", "")
	buf.BreakUndoGroup()
	a.Vim.PasteTerminal(buf, normalized)
	buf.BreakUndoGroup()
	buf.EnsureVisible(maxInt(1, a.Layout.EditorRect.H-2))
	a.syncActiveWindowFromBuffer()
	a.reanalyzeActive()
	a.StatusMsg = fmt.Sprintf("Pasted %d chars", utf8.RuneCountInString(normalized))
}

// --- Autocomplete ---

// identPrefix returns the identifier characters immediately before the cursor.
func identPrefix(buf *editor.Buffer) string {
	buf.Clamp()
	before := buf.Lines[buf.Cursor.Line][:buf.Cursor.Col]
	start := len(before)
	for start > 0 {
		r, n := utf8.DecodeLastRuneInString(before[:start])
		if !editor.IsWordRune(r) {
			break
		}
		start -= n
	}
	return before[start:]
}

// completeWithin is how long clangd or Jedi may take to complete a name before the index has to do.
var completeWithin = 250 * time.Millisecond

func (a *App) completionsAtCursor() []analysis.CompletionItem {
	buf := a.ActiveBuffer()
	if buf == nil {
		return nil
	}
	sem := a.sem()
	sem.Wait = completeWithin
	items, ready := sem.Complete(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	if !ready {
		a.completeLater(buf)
	}
	// A list holding only what is already typed offers nothing.
	if len(items) == 1 && items[0].InsertText == identPrefix(buf) && items[0].AddImport == "" {
		return nil
	}
	return items
}

// completeLater is for when completion did not know in time. For Go the packages are still
// loading, which are loaded for the next time; Jedi is given time, and what it finds is shown if
// the cursor has not moved meanwhile.
func (a *App) completeLater(buf *editor.Buffer) {
	if analysis.DetectLang(buf.FilePath) != analysis.LangPython {
		a.scheduleGoTypeWarm([]string{buf.FilePath})
		return
	}
	sem, fp, src, at := a.sem(), buf.FilePath, buf.Content(), buf.Cursor
	sem.Wait = 5 * time.Second
	if a.completeCancel != nil {
		a.completeCancel() // what was asked before is of no interest any more
	}
	sem.Ctx, a.completeCancel = context.WithCancel(context.Background())
	a.background("completion", func() {
		items, ready := sem.Complete(fp, src, at.Line, at.Col)
		a.PostAsync(func() {
			if !ready || a.ActiveBuffer() != buf || a.Vim == nil || a.Vim.Mode != editor.VimInsert ||
				a.Overlay != OverlayNone && a.Overlay != OverlayComplete {
				return
			}
			if buf.Cursor != at || !buf.TextIs(src) {
				// More was typed meanwhile: what is there now is to be completed.
				if buf.Cursor.Line == at.Line && buf.Cursor.Col > at.Col && identPrefix(buf) != "" && a.Overlay == OverlayNone {
					a.openCompletions()
					a.Render()
				}
				return
			}
			if len(items) > 0 {
				a.Completions, a.Overlay, a.OverlayIdx = items, OverlayComplete, 0
				a.Render()
			}
		})
	})
}

// openCompletions shows the completion popup if there is anything to complete.
func (a *App) openCompletions() bool {
	items := a.completionsAtCursor()
	if len(items) == 0 {
		return false
	}
	a.Completions = items
	a.Overlay = OverlayComplete
	a.OverlayIdx = 0
	return true
}

// TriggerAutocomplete opens the completion popup at the cursor.
func (a *App) TriggerAutocomplete() {
	if !a.openCompletions() {
		a.StatusMsg = "No completions at cursor"
	}
}

// completeAfterDot opens the list of members as soon as a dot is typed after a Go expression, or
// a dot or an arrow after one in C, or a dot in Python. It stays shut while the packages are loading,
// or without clangd and Jedi: then there would be only guesses to show.
func (a *App) completeAfterDot(buf *editor.Buffer) {
	if !a.Settings.AutoComplete || a.Overlay != OverlayNone {
		return
	}
	before, dot := strings.CutSuffix(buf.Lines[buf.Cursor.Line][:buf.Cursor.Col], ".")
	switch analysis.DetectLang(buf.FilePath) {
	case analysis.LangGo:
	case analysis.LangC:
		if !dot {
			before, dot = strings.CutSuffix(before, "->")
		}
		if !analysis.ClangdReady(a.ProjectRoot) {
			return
		}
	case analysis.LangPython:
		if !analysis.JediReady() {
			return
		}
	default:
		return
	}
	if !dot {
		return
	}
	r, _ := utf8.DecodeLastRuneInString(before)
	if !(editor.IsWordRune(r) && !unicode.IsDigit(r)) && r != ')' && r != ']' {
		return
	}
	sem := a.sem()
	sem.Wait = completeWithin
	items, ready := sem.Complete(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	if !ready {
		a.completeLater(buf)
		return
	}
	if len(items) == 0 {
		return
	}
	a.Completions = items
	a.Overlay = OverlayComplete
	a.OverlayIdx = 0
}

// completeOnTab opens completions when Tab is pressed right after an identifier or a dot.
func (a *App) completeOnTab(buf *editor.Buffer) bool {
	before := buf.Lines[buf.Cursor.Line][:buf.Cursor.Col]
	if strings.HasSuffix(before, ".") {
		// "x." completes members; "1." or a sentence in a comment does not.
		r, _ := utf8.DecodeLastRuneInString(strings.TrimSuffix(before, "."))
		if !editor.IsWordRune(r) && r != ')' && r != ']' {
			return false
		}
	} else if identPrefix(buf) == "" && !(strings.HasSuffix(before, "->") && analysis.DetectLang(buf.FilePath) == analysis.LangC) {
		return false
	}
	return a.openCompletions()
}

func (a *App) handleCompletionKey(raw string) {
	n := len(a.Completions)
	switch raw {
	case "\x1b[A", "\x10": // Up, Ctrl+P
		if n > 0 {
			a.OverlayIdx = (a.OverlayIdx + n - 1) % n
		}
		return
	case "\x1b[B", "\x0e": // Down, Ctrl+N
		if n > 0 {
			a.OverlayIdx = (a.OverlayIdx + 1) % n
		}
		return
	case "\r", "\n", "\t":
		a.Overlay = OverlayNone
		if a.OverlayIdx >= 0 && a.OverlayIdx < n {
			a.acceptCompletion(a.Completions[a.OverlayIdx])
		}
		return
	}
	a.Overlay = OverlayNone
	a.handleEditorKey(raw)
	if a.Overlay != OverlayNone || a.Vim == nil || a.Vim.Mode != editor.VimInsert {
		return
	}
	// Keep the list open, narrowed, while an identifier is being typed.
	buf := a.ActiveBuffer()
	r, _ := utf8.DecodeRuneInString(raw)
	typing := isTypedText(raw) && (editor.IsWordRune(r) || raw == ".")
	erasing := (raw == "\x7f" || raw == "\b") && buf != nil && identPrefix(buf) != ""
	if typing || erasing {
		a.openCompletions()
	}
}

func (a *App) acceptCompletion(item analysis.CompletionItem) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	prefix := identPrefix(buf)
	cur := buf.Lines[buf.Cursor.Line]
	if item.ReplaceLen > 0 && item.ReplaceLen <= buf.Cursor.Col {
		prefix = cur[buf.Cursor.Col-item.ReplaceLen : buf.Cursor.Col] // an import path, say
	}
	start := buf.Cursor.Col - len(prefix)
	insert := item.InsertText
	rest := cur[buf.Cursor.Col:]
	// Do not double the parentheses of an existing call, or the quote that closes a string.
	if strings.HasPrefix(rest, "(") {
		insert = strings.TrimSuffix(insert, "()")
	}
	if strings.HasPrefix(rest, `"`) {
		insert = strings.TrimSuffix(insert, `"`)
	}
	buf.PushUndo()
	buf.Lines[buf.Cursor.Line] = cur[:start] + insert + rest
	buf.Cursor.Col = start + len(insert)
	if strings.HasSuffix(insert, "()") {
		buf.Cursor.Col-- // between the parentheses
	}
	buf.Dirty = true
	if a.Vim != nil {
		for range []rune(prefix) {
			a.Vim.RecordInsertKey("\x7f")
		}
		a.Vim.RecordInsertKey(insert)
	}
	if len(item.Edits) > 0 {
		a.replaceAbove(buf, analysis.ApplyTextEdits(buf.Content(), item.Edits))
		a.StatusMsg = "Added " + strings.TrimSpace(item.Edits[0].NewText)
	}
	if item.AddImport != "" && a.addImport(buf, item.AddImport) {
		a.StatusMsg = fmt.Sprintf("Imported %q", item.AddImport)
	}
	a.reanalyzeActive()
	a.ensureBufVisible(buf)
	a.syncActiveWindowFromBuffer()
}

// completionPopupPos places a w×h popup under the identifier being completed, or above it when
// there is no room below.
func (a *App) completionPopupPos(w, h int) (x, y int) {
	r := a.Layout.EditorRect
	if win := a.activeWindow(); win != nil && win.Rect.W > 0 && !a.ZenMode {
		r = win.Rect
	}
	x, y = r.X+10, r.Y+3
	if buf := a.ActiveBuffer(); buf != nil {
		line := buf.Lines[buf.Cursor.Line][:buf.Cursor.Col]
		line = strings.TrimSuffix(line, identPrefix(buf))
		line = strings.ReplaceAll(line, "\t", strings.Repeat(" ", maxInt(1, a.Settings.TabWidth)))
		x = r.X + 8 + VisibleWidth(line) - buf.ScrollLeft
		row := r.Y + 1 + buf.RowOf(buf.ScrollTop, buf.Cursor.Line)
		y = row + 1
		if y+h > a.Rows-1 && row-h >= 1 {
			y = row - h
		}
	}
	return clampInt(x, 0, maxInt(0, a.Cols-w-2)), clampInt(y, 1, maxInt(1, a.Rows-h-1))
}
