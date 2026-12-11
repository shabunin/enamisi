package tui

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm-ide/internal/analysis"
	"charm-ide/internal/editor"
	"charm-ide/internal/ui"
)

// OpenCodeActions analyzes the currently highlighted token OR selected code fragment
// using real AST analysis and opens the Quick Actions menu (bound to Enter / Space a / :act).
func (a *App) OpenCodeActions() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	a.Focus = "editor"
	selStart, selEnd, hasSel := buf.SelectionBounds()
	// Treat a single-char Visual selection as a real selection, and Visual-Line as full-line selection
	if a.Vim != nil && a.Vim.Mode == editor.VimVisualLine && hasSel {
		selStart.Col = 0
		if selEnd.Line >= 0 && selEnd.Line < len(buf.Lines) {
			selEnd.Col = len(buf.Lines[selEnd.Line])
		}
	}

	ctx := analysis.AnalyzeCodeActions(
		a.FS,
		buf.FilePath,
		buf.Content(),
		buf.Cursor.Line,
		buf.Cursor.Col,
		selStart.Line, selStart.Col,
		selEnd.Line, selEnd.Col,
		hasSel,
		a.Index,
		a.Diagnostics[buf.FilePath],
		a.RunTargets[buf.FilePath],
	)
	if len(ctx.Actions) == 0 {
		a.StatusMsg = "No quick actions available at cursor"
		return
	}
	a.CodeActionCtx = ctx
	a.CodeActionIdx = 0
	a.Overlay = OverlayCodeActions
	a.StatusMsg = fmt.Sprintf("⚡ Actions for %s — 1-9 / j/k / Enter · Esc close", ctx.Summary)
}

func (a *App) handleCodeActionsKey(raw string) {
	actions := a.CodeActionCtx.Actions
	if len(actions) == 0 {
		a.Overlay = OverlayNone
		return
	}
	switch raw {
	case "\x1b", "q":
		a.Overlay = OverlayNone
		a.StatusMsg = "Closed Quick Actions"
		return
	case "j", "\x1b[B":
		if a.CodeActionIdx < len(actions)-1 {
			a.CodeActionIdx++
		} else {
			a.CodeActionIdx = 0
		}
		return
	case "k", "\x1b[A":
		if a.CodeActionIdx > 0 {
			a.CodeActionIdx--
		} else {
			a.CodeActionIdx = len(actions) - 1
		}
		return
	case "\r", "\n":
		if a.CodeActionIdx >= 0 && a.CodeActionIdx < len(actions) {
			chosen := actions[a.CodeActionIdx]
			a.Overlay = OverlayNone
			a.executeCodeAction(chosen)
		}
		return
	}

	// Instant 1-keystroke execution via 1..9 or a..z shortcut keys!
	if len(raw) == 1 {
		b := raw[0]
		idx := -1
		if b >= '1' && b <= '9' {
			idx = int(b - '1')
		}
		if idx >= 0 && idx < len(actions) {
			chosen := actions[idx]
			a.Overlay = OverlayNone
			a.executeCodeAction(chosen)
		}
	}
}

func (a *App) executeCodeAction(act analysis.CodeAction) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	switch act.Kind {
	case analysis.ActionKindGotoDef:
		a.GotoDefinition()

	case analysis.ActionKindShowDoc:
		a.ShowHoverDocs()

	case analysis.ActionKindFindRefs:
		if act.Payload != "" {
			refs := analysis.FindReferences(a.FS, a.ProjectRoot, act.Payload)
			if len(refs) == 0 {
				a.StatusMsg = fmt.Sprintf("No references found for %q", act.Payload)
				return
			}
			a.RefsSymbol = act.Payload
			a.Overlay = OverlayRefs
			a.OverlayQuery = ""
			a.OverlayIdx = 0
			a.PaletteItems = nil
			for _, ref := range refs {
				rel := strings.TrimPrefix(ref.FilePath, a.ProjectRoot+"/")
				a.PaletteItems = append(a.PaletteItems, PaletteItem{
					ID:       fmt.Sprintf("%s:%d", ref.FilePath, ref.Line),
					Label:    fmt.Sprintf("%s:%d:%d", rel, ref.Line, ref.Col),
					Detail:   ref.Preview,
					Category: "Ref",
					FilePath: ref.FilePath,
					Line:     ref.Line,
					Col:      ref.Col,
				})
			}
			a.StatusMsg = fmt.Sprintf("%d reference(s) to %q — Enter to jump", len(refs), act.Payload)
		} else {
			a.OpenFindReferences()
		}

	case analysis.ActionKindBrowseStdlib:
		a.OpenStdlibBrowser(act.Payload)

	case analysis.ActionKindRenameSymbol:
		a.RenameOld = act.Payload
		a.RenameQuery = act.Payload
		a.Overlay = OverlayRename
		a.StatusMsg = fmt.Sprintf("Rename `%s` -> type new name, Enter to apply, Esc to cancel", act.Payload)

	case analysis.ActionKindSelectRange:
		// Enter Visual mode with exact AST node range highlighted!
		sPos := editor.Pos{Line: act.SelStart[0], Col: act.SelStart[1]}
		ePos := editor.Pos{Line: act.SelEnd[0], Col: act.SelEnd[1]}
		buf.Anchor = &sPos
		buf.Cursor = ePos
		buf.Clamp()
		if a.Vim != nil {
			a.Vim.Mode = editor.VimVisual
			a.VimMode = editor.VimVisual
		}
		buf.EnsureVisible(a.editorViewportHeight())
		a.syncActiveWindowFromBuffer()
		a.StatusMsg = fmt.Sprintf("Selected Ln %d–%d · Press Enter for block actions (Esc to clear)", sPos.Line+1, ePos.Line+1)

	case analysis.ActionKindReplaceRange:
		if act.Edit == nil {
			return
		}
		if act.Edit.FullFile {
			buf.ReplaceAll(act.Edit.NewText)
		}
		a.clearVisualSelection(buf)
		a.reanalyzeActive()
		a.syncActiveWindowFromBuffer()
		a.StatusMsg = "Applied: " + act.Title

	case analysis.ActionKindInsertLines:
		if act.Edit == nil {
			return
		}
		buf.PushUndo()
		insAt := clampInt(act.Edit.StartLine, 0, len(buf.Lines))
		newLines := strings.Split(strings.TrimSuffix(act.Edit.NewText, "\n"), "\n")
		merged := make([]string, 0, len(buf.Lines)+len(newLines))
		merged = append(merged, buf.Lines[:insAt]...)
		merged = append(merged, newLines...)
		merged = append(merged, buf.Lines[insAt:]...)
		buf.Lines = merged
		buf.Cursor = editor.Pos{Line: clampInt(insAt, 0, len(buf.Lines)-1), Col: 0}
		buf.Dirty = true
		a.clearVisualSelection(buf)
		buf.EnsureVisible(a.editorViewportHeight())
		a.reanalyzeActive()
		a.syncActiveWindowFromBuffer()
		a.StatusMsg = "Generated: " + act.Title

	case analysis.ActionKindToggleComment:
		selStart, selEnd, hasSel := buf.SelectionBounds()
		if hasSel {
			buf.PushUndo()
			prefix := analysis.CommentPrefix(buf.FilePath)
			allCommented := true
			for ln := selStart.Line; ln <= selEnd.Line && ln < len(buf.Lines); ln++ {
				tr := strings.TrimSpace(buf.Lines[ln])
				if tr != "" && !strings.HasPrefix(tr, prefix) {
					allCommented = false
					break
				}
			}
			for ln := selStart.Line; ln <= selEnd.Line && ln < len(buf.Lines); ln++ {
				raw := buf.Lines[ln]
				if strings.TrimSpace(raw) == "" {
					continue
				}
				if allCommented {
					if idx := strings.Index(raw, prefix+" "); idx >= 0 {
						buf.Lines[ln] = raw[:idx] + raw[idx+len(prefix)+1:]
					} else if idx := strings.Index(raw, prefix); idx >= 0 {
						buf.Lines[ln] = raw[:idx] + raw[idx+len(prefix):]
					}
				} else {
					ws := len(raw) - len(strings.TrimLeft(raw, " \t"))
					buf.Lines[ln] = raw[:ws] + prefix + " " + raw[ws:]
				}
			}
			buf.Dirty = true
			a.clearVisualSelection(buf)
			a.reanalyzeActive()
			a.StatusMsg = fmt.Sprintf("Toggled %s comments on Ln %d–%d", prefix, selStart.Line+1, selEnd.Line+1)
		} else {
			buf.ToggleComment()
			a.reanalyzeActive()
			a.StatusMsg = "Toggled line comment"
		}

	case analysis.ActionKindToggleBreakpt:
		a.toggleBreakpoint(buf.FilePath, buf.Cursor.Line+1)

	case analysis.ActionKindRunTarget:
		a.clearVisualSelection(buf)
		a.RunActiveTarget(act.Payload)

	case analysis.ActionKindDebugTarget:
		a.clearVisualSelection(buf)
		a.EnterDebugMode(act.Payload)

	case analysis.ActionKindFormatFile:
		a.clearVisualSelection(buf)
		a.RunGofmt()

	case analysis.ActionKindOrganizeImport:
		a.clearVisualSelection(buf)
		a.RunGoImports()

	case analysis.ActionKindDisassemble:
		a.clearVisualSelection(buf)
		a.DisassembleActiveFile()

	case analysis.ActionKindCallHierarchy:
		a.clearVisualSelection(buf)
		a.OpenCallHierarchy(act.Payload)

	case analysis.ActionKindImplementations:
		a.clearVisualSelection(buf)
		a.OpenImplementations(act.Payload)

	case analysis.ActionKindCreateScratch:
		a.OpenScratchFile(act.Payload)

	case analysis.ActionKindDiagnosticFix:
		if act.DiagFix != nil {
			a.recordLocalHistory(buf.FilePath, "before-quickfix", buf.Content())
			buf.PushUndo()
			ln := act.DiagFix.Line - 1
			if ln >= 0 && ln < len(buf.Lines) {
				buf.Lines[ln] = act.DiagFix.Replacement
				buf.Dirty = true
				a.recordLocalHistory(buf.FilePath, "quickfix", buf.Content())
				a.reanalyzeActive()
				a.StatusMsg = "Applied QuickFix: " + act.DiagFix.Title
			}
		} else {
			a.ApplyQuickFix()
		}
	}
}

func (a *App) clearVisualSelection(buf *editor.Buffer) {
	if buf != nil {
		buf.Anchor = nil
		buf.Clamp()
	}
	a.SelectionHistory = nil
	if a.Vim != nil && (a.Vim.Mode == editor.VimVisual || a.Vim.Mode == editor.VimVisualLine) {
		a.Vim.Mode = editor.VimNormal
		a.VimMode = editor.VimNormal
	}
}

// ApplyWorkspaceRename performs a cross-file token-accurate semantic rename of oldName -> newName
// across the active buffer and all workspace files of the same language (scoping unexported Go
// identifiers to the same package directory, and updating both open buffers and on-disk files).
func (a *App) ApplyWorkspaceRename(oldName, newName string) (totalOccurrences int, modifiedFiles int) {
	buf := a.ActiveBuffer()
	if buf == nil || oldName == "" || newName == "" || oldName == newName {
		return 0, 0
	}
	activeLang := analysis.DetectLang(buf.FilePath)
	activeDir := path.Dir(buf.FilePath)
	r0, _ := utf8.DecodeRuneInString(oldName)
	isUnexportedGo := activeLang == analysis.LangGo && r0 != utf8.RuneError && !unicode.IsUpper(r0)

	var candidateFiles []string
	seenFile := make(map[string]bool)
	addCandidate := func(fp string) {
		if fp == "" || seenFile[fp] {
			return
		}
		if analysis.DetectLang(fp) != activeLang {
			return
		}
		if isUnexportedGo && path.Dir(fp) != activeDir {
			return
		}
		seenFile[fp] = true
		candidateFiles = append(candidateFiles, fp)
	}

	addCandidate(buf.FilePath)
	for _, fp := range a.Files {
		addCandidate(fp)
	}
	for fp := range a.Buffers {
		addCandidate(fp)
	}
	if a.FS != nil && a.ProjectRoot != "" && len(a.Files) == 0 {
		if walked, err := a.FS.WalkFiles(a.ProjectRoot); err == nil {
			for _, fp := range walked {
				addCandidate(fp)
			}
		}
	}

	for _, fp := range candidateFiles {
		var src string
		openBuf := a.Buffers[fp]
		if openBuf != nil {
			src = openBuf.Content()
		} else if a.FS != nil {
			readSrc, err := a.FS.ReadFile(fp)
			if err != nil {
				continue
			}
			src = readSrc
		} else {
			continue
		}

		updated, count := analysis.RenameSymbolInSource(fp, src, oldName, newName)
		if count == 0 {
			continue
		}
		totalOccurrences += count
		modifiedFiles++
		a.recordLocalHistory(fp, fmt.Sprintf("rename:%s->%s", oldName, newName), updated)
		if openBuf != nil {
			openBuf.ReplaceAll(updated)
		}
		if a.FS != nil && (openBuf == nil || !openBuf.Dirty || fp != buf.FilePath) {
			_ = a.FS.WriteFile(fp, updated)
		}
	}

	if modifiedFiles > 0 {
		if a.FS != nil && a.ProjectRoot != "" {
			a.Index = analysis.IndexProject(a.FS, a.ProjectRoot)
		}
		a.reanalyzeActive()
		a.syncActiveWindowFromBuffer()
	}
	return totalOccurrences, modifiedFiles
}

func (a *App) handleRenameKey(raw string) {
	switch raw {
	case "\x1b":
		a.Overlay = OverlayNone
		a.StatusMsg = "Cancelled rename"
		return
	case "\r", "\n":
		newName := strings.TrimSpace(a.RenameQuery)
		a.Overlay = OverlayNone
		if newName == "" || newName == a.RenameOld {
			a.StatusMsg = "Rename unchanged"
			return
		}
		count, fileCount := a.ApplyWorkspaceRename(a.RenameOld, newName)
		if count == 0 {
			a.StatusMsg = fmt.Sprintf("No occurrences of %q renamed", a.RenameOld)
			return
		}
		if fileCount > 1 {
			a.StatusMsg = fmt.Sprintf("Renamed `%s` -> `%s` (%d occurrences across %d files)", a.RenameOld, newName, count, fileCount)
		} else {
			a.StatusMsg = fmt.Sprintf("Renamed `%s` -> `%s` (%d occurrences)", a.RenameOld, newName, count)
		}
		return
	case "\x7f", "\b":
		if len(a.RenameQuery) > 0 {
			_, sz := utf8.DecodeLastRuneInString(a.RenameQuery)
			if sz <= 0 {
				sz = 1
			}
			a.RenameQuery = a.RenameQuery[:len(a.RenameQuery)-sz]
		}
		return
	default:
		if !strings.HasPrefix(raw, "\x1b") {
			if r, _ := utf8.DecodeRuneInString(raw); r >= 32 && r != 127 && r != ' ' && r != utf8.RuneError {
				a.RenameQuery += raw
			}
		}
	}
}

func (a *App) renderCodeActionsOverlay() string {
	actions := a.CodeActionCtx.Actions
	if len(actions) == 0 {
		return ""
	}
	w := minInt(84, a.Cols-6)
	if w < 36 {
		w = minInt(36, maxInt(20, a.Cols-2))
	}
	innerW := maxInt(16, w-2)

	// Column layout: " " + "1 " (2) + "[Refactor]" (10) + " " (1) = 14 cells
	const prefixIndent = 14
	contentW := maxInt(14, innerW-prefixIndent-1)
	indentStr := strings.Repeat(" ", prefixIndent)

	type renderedAction struct {
		idx   int
		lines []string
	}
	buildItem := func(idx int) renderedAction {
		act := actions[idx]
		selected := idx == a.CodeActionIdx
		numBadge := "  "
		if idx < 9 {
			numBadge = fmt.Sprintf("%d ", idx+1)
		}
		catTag := fmt.Sprintf("%-10s", "["+act.Category+"]")
		catColor := codeActionCategoryColor(act.Category)
		styledPrefix := fmt.Sprintf(" \x1b[1;38;5;220m%s\x1b[0m%s%s\x1b[0m ", numBadge, catColor, catTag)
		plainPrefix := fmt.Sprintf(" %s%s ", numBadge, catTag)

		title := strings.TrimSpace(act.Title)
		detail := strings.TrimSpace(act.Detail)

		// Fits cleanly on a single row? Keep compact!
		if detail == "" && ui.VisibleWidth(title) <= contentW {
			styled := styledPrefix + "\x1b[38;5;255m" + title + "\x1b[0m"
			plain := plainPrefix + title
			return renderedAction{idx: idx, lines: []string{ui.ListRow(styled, plain, innerW, selected, false, false, "")}}
		}
		if detail != "" && ui.VisibleWidth(title)+2+ui.VisibleWidth(detail) <= contentW {
			styled := styledPrefix + "\x1b[38;5;255m" + title + "\x1b[0m  \x1b[38;5;244m" + detail + "\x1b[0m"
			plain := plainPrefix + title + " — " + detail
			return renderedAction{idx: idx, lines: []string{ui.ListRow(styled, plain, innerW, selected, false, false, "")}}
		}

		// Otherwise word-wrap title and help description cleanly onto continuation lines
		var itemRows []string
		titleLines := ui.WrapText(title, contentW)
		if len(titleLines) == 0 {
			titleLines = []string{""}
		}
		for ti, tl := range titleLines {
			if ti == 0 {
				styled := styledPrefix + "\x1b[38;5;255m" + tl + "\x1b[0m"
				plain := plainPrefix + tl
				itemRows = append(itemRows, ui.ListRow(styled, plain, innerW, selected, false, false, ""))
			} else {
				styled := indentStr + "\x1b[38;5;255m" + tl + "\x1b[0m"
				plain := indentStr + tl
				itemRows = append(itemRows, ui.ListRow(styled, plain, innerW, selected, false, false, ""))
			}
		}
		for _, dl := range ui.WrapText(detail, contentW) {
			if selected {
				// Cohesive highlighted card for wrapped help description
				itemRows = append(itemRows, "\x1b[48;5;24;38;5;153m"+ui.FitANSI(indentStr+dl, innerW)+"\x1b[0m")
			} else {
				itemRows = append(itemRows, ui.FitANSI(indentStr+"\x1b[38;5;244m"+dl+"\x1b[0m", innerW))
			}
		}
		return renderedAction{idx: idx, lines: itemRows}
	}

	built := make([]renderedAction, len(actions))
	for i := range actions {
		built[i] = buildItem(i)
	}

	maxListRows := maxInt(4, minInt(18, a.Rows-6))
	// Choose first visible item index so selected action's full multiline block stays in view
	scroll := 0
	if a.CodeActionIdx > 0 {
		// Measure how many rows from scroll..CodeActionIdx
		for scroll < a.CodeActionIdx {
			used := 0
			for i := scroll; i <= a.CodeActionIdx; i++ {
				used += len(built[i].lines)
			}
			if used <= maxListRows {
				break
			}
			scroll++
		}
	}

	var visibleItems []renderedAction
	usedRows := 0
	for i := scroll; i < len(built); i++ {
		n := len(built[i].lines)
		if usedRows > 0 && usedRows+n > maxListRows {
			break
		}
		visibleItems = append(visibleItems, built[i])
		usedRows += n
		if usedRows >= maxListRows {
			break
		}
	}
	if usedRows > maxListRows {
		usedRows = maxListRows
	}

	h := usedRows + 4
	x := maxInt(0, (a.Cols-w)/2)
	y := maxInt(2, (a.Rows-h)/2)

	title := fmt.Sprintf(" Quick Actions · %s ", a.CodeActionCtx.Summary)
	var out strings.Builder
	sink := func(row, colStart, colEnd int, kind, payload string, line int) {
		a.addHitbox(row, colStart, colEnd, kind, payload, line)
	}
	ui.RenderInteractiveModal(&out, ui.ModalSpec{
		Rect:  ui.Rect{X: x, Y: y, W: w, H: h},
		Title: title,
	}, sink, func(body ui.Rect, sink ui.HitboxSink) []string {
		var rows []string
		for _, it := range visibleItems {
			for _, ln := range it.lines {
				if len(rows) >= usedRows {
					break
				}
				if sink != nil {
					sink(body.Y+len(rows), body.X, body.X+body.W-1, "code-action", strconv.Itoa(it.idx), it.idx)
				}
				rows = append(rows, ln)
			}
		}
		rows = append(rows, ui.HorizontalRule(body.W, "\x1b[38;5;240m"))
		footer := "1-9 Run · j/k Move · Enter Execute · Esc Close"
		if scroll > 0 || scroll+len(visibleItems) < len(built) {
			footer = fmt.Sprintf("1-9 Run · j/k Move (%d/%d) · Enter Execute · Esc Close", a.CodeActionIdx+1, len(built))
		}
		rows = append(rows, " \x1b[38;5;245m"+footer+"\x1b[0m")
		return rows
	})
	return out.String()
}

func (a *App) renderRenameOverlay() string {
	w := minInt(66, a.Cols-6)
	x := (a.Cols - w) / 2
	y := maxInt(3, (a.Rows-5)/2)
	var out strings.Builder
	ui.RenderModal(&out, x, y, w, 5, fmt.Sprintf(" Rename `%s` (Enter apply · Esc cancel) ", a.RenameOld), func(innerW, innerH int) []string {
		return []string{
			ui.PromptInput("\x1b[38;5;81mNew name:\x1b[0m", a.RenameQuery, "\x1b[48;5;81m"),
			"",
			" \x1b[38;5;245mToken-accurate cross-file rename across workspace\x1b[0m",
		}
	})
	return out.String()
}

func codeActionCategoryColor(cat string) string {
	switch cat {
	case "Fix":
		return "\x1b[1;38;5;203m"
	case "Refactor":
		return "\x1b[1;38;5;214m"
	case "Generate":
		return "\x1b[1;38;5;114m"
	case "Nav":
		return "\x1b[1;38;5;81m"
	case "Docs":
		return "\x1b[1;38;5;141m"
	case "Select":
		return "\x1b[1;38;5;117m"
	case "Run", "Debug":
		return "\x1b[1;38;5;120m"
	default:
		return "\x1b[38;5;246m"
	}
}
