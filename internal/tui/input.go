package tui

import (
	"fmt"
	"strings"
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
	case OverlayGotoFile, OverlayGotoSymbol, OverlayFind, OverlayRefs, OverlayExCmd, OverlayBuffers, OverlayTargets, OverlaySearchEverywhere:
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
	buf.InsertText(normalized)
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

func (a *App) completionsAtCursor() []analysis.CompletionItem {
	buf := a.ActiveBuffer()
	if buf == nil {
		return nil
	}
	var items []analysis.CompletionItem
	switch analysis.DetectLang(buf.FilePath) {
	case analysis.LangASM, analysis.LangC, analysis.LangPython:
		items = analysis.CompleteNative(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col, a.Index)
	default:
		items = analysis.CompleteWithFS(a.FS, buf.Content(), buf.Cursor.Line, buf.Cursor.Col, a.Index)
	}
	// A list holding only what is already typed offers nothing.
	if len(items) == 1 && items[0].InsertText == identPrefix(buf) {
		return nil
	}
	return items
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

// completeOnTab opens completions when Tab is pressed right after an identifier or a dot.
func (a *App) completeOnTab(buf *editor.Buffer) bool {
	before := buf.Lines[buf.Cursor.Line][:buf.Cursor.Col]
	if strings.HasSuffix(before, ".") {
		// "x." completes members; "1." or a sentence in a comment does not.
		r, _ := utf8.DecodeLastRuneInString(strings.TrimSuffix(before, "."))
		if !editor.IsWordRune(r) && r != ')' && r != ']' {
			return false
		}
	} else if identPrefix(buf) == "" {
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
	start := buf.Cursor.Col - len(prefix)
	insert := item.InsertText
	// Do not double the parentheses of an existing call.
	if strings.HasPrefix(cur[buf.Cursor.Col:], "(") {
		insert = strings.TrimSuffix(insert, "()")
	}
	buf.PushUndo()
	buf.Lines[buf.Cursor.Line] = cur[:start] + insert + cur[buf.Cursor.Col:]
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
		row := r.Y + 1 + buf.Cursor.Line - buf.ScrollTop
		y = row + 1
		if y+h > a.Rows-1 && row-h >= 1 {
			y = row - h
		}
	}
	return clampInt(x, 0, maxInt(0, a.Cols-w-2)), clampInt(y, 1, maxInt(1, a.Rows-h-1))
}
