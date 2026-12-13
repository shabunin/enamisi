package tui

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"charm-ide/internal/analysis"
	"charm-ide/internal/editor"
	"charm-ide/internal/format"
	"charm-ide/internal/fs"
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
	if hasSel {
		ctx.Actions = append(a.refactoringActions(buf), ctx.Actions...)
	} else {
		ctx.Actions = append(ctx.Actions, a.refactoringActions(buf)...)
	}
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
	case analysis.ActionKindChange:
		var res analysis.RefactorResult
		sel := a.selectionOf(buf)
		a.soon("refactor", act.Title, func() (err error) {
			res, err = act.Do()
			return err
		}, func(err error) {
			a.finishRefactoring(buf, "refactor", sel, res, err)
		})

	case analysis.ActionKindGotoDef:
		a.GotoDefinition()

	case analysis.ActionKindShowDoc:
		a.ShowHoverDocs()

	case analysis.ActionKindFindRefs:
		a.OpenFindReferences()

	case analysis.ActionKindBrowseStdlib:
		a.OpenStdlibBrowser(act.Payload)

	case analysis.ActionKindRenameSymbol:
		a.askRename(act.Payload)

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

	case analysis.ActionKindGenerateTest:
		if act.Edit != nil {
			a.generateTest(buf, act.Payload, act.Edit.NewText)
		}

	case analysis.ActionKindToggleComment:
		selStart, selEnd, hasSel := buf.SelectionBounds()
		if hasSel {
			buf.PushUndo()
			prefix := commentPrefixOf(buf.FilePath)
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
			a.StatusMsg = "Toggled " + a.toggleComment(buf) + " comment"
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

	case analysis.ActionKindExCommand:
		if !strings.HasPrefix(act.Payload, "extract-") || act.Payload == "extract-interface " {
			a.clearVisualSelection(buf)
		}
		if strings.HasSuffix(act.Payload, " ") {
			// It needs an argument: leave the command line open with the command typed.
			a.openCommandLine(act.Payload)
			return
		}
		a.executeExCommand(act.Payload)

	case analysis.ActionKindDiagnosticFix:
		if act.DiagFix != nil {
			a.applyFix(buf, act.DiagFix)
		} else {
			a.ApplyQuickFix()
		}
	}
}

// generateTest adds a test of a function to the test file that goes with a buffer, which is opened
// and left for the user to save.
func (a *App) generateTest(buf *editor.Buffer, function, code string) {
	dir, base := path.Split(buf.FilePath)
	name, ext := strings.TrimSuffix(base, path.Ext(base)), path.Ext(base)
	file, head := dir+name+"_test.go", ""
	if ext == ".py" {
		file, head = dir+"test_"+base, "import unittest\n\nfrom "+name+" import "+function+"\n"
	} else if f, err := parser.ParseFile(token.NewFileSet(), base, buf.Content(), parser.PackageClauseOnly); err == nil {
		head = "package " + f.Name.Name + "\n\nimport (\n\t\"reflect\"\n\t\"testing\"\n)\n"
	}
	first, _, _ := strings.Cut(code, "\n")
	isNew := !a.FS.Exists(file)
	if isNew {
		if err := a.FS.WriteFile(file, ""); err != nil {
			a.StatusMsg = "Cannot create the test file: " + err.Error()
			return
		}
	}
	a.OpenFile(file)
	test := a.ActiveBuffer()
	if test == nil || test.FilePath != file {
		return
	}
	src := test.Content()
	if strings.Contains(src, first) {
		a.StatusMsg = fmt.Sprintf("There is already a test of %s", function)
		return
	}
	switch {
	case isNew || strings.TrimSpace(src) == "":
		src = head + "\n" + code
	case ext == ".py":
		src = strings.TrimRight(head+src, "\n") + "\n\n\n" + code
	default:
		src = strings.TrimRight(src, "\n") + "\n\n" + code
	}
	if res, _ := format.OrganizeFileImports(file, src); res.Err == nil {
		src = res.Code
	}
	test.ReplaceAll(src)
	for i, ln := range test.Lines {
		if ln == first {
			test.Cursor = editor.Pos{Line: i}
		}
	}
	test.EnsureVisible(a.editorViewportHeight())
	a.reanalyzeActive()
	a.syncActiveWindowFromBuffer()
	a.StatusMsg = fmt.Sprintf("Fill in what %s should return", function)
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

// ApplyWorkspaceRename renames oldName at the cursor. Go names are resolved with the type
// checker, Python and C names by their scope, and assembly symbols by their spelling.
func (a *App) ApplyWorkspaceRename(oldName, newName string) (totalOccurrences int, modifiedFiles int) {
	job, ok := a.prepareRename(oldName, newName)
	if !ok {
		return 0, 0
	}
	res, err := job()
	return a.finishRename(oldName, newName, res, err)
}

func (a *App) askRename(name string) {
	a.RenameOld = name
	a.RenameQuery = name
	a.Overlay = OverlayRename
	a.StatusMsg = fmt.Sprintf("Rename `%s` -> type new name, Enter to apply, Esc to cancel", name)
}

// renameCommand implements `:rename [name]` for the name under the cursor.
func (a *App) renameCommand(newName string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	old := analysis.NameAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	switch {
	case old == "":
		a.StatusMsg = "There is no name under the cursor"
	case newName == "":
		a.askRename(old)
	default:
		a.startRename(old, newName)
	}
}

// startRename is ApplyWorkspaceRename for interactive use: a rename that takes long to resolve in a
// big project finishes as a background job.
func (a *App) startRename(oldName, newName string) {
	job, ok := a.prepareRename(oldName, newName)
	if !ok {
		return
	}
	var res analysis.RenameResult
	a.soon("rename", "Rename "+oldName, func() (err error) {
		res, err = job()
		return err
	}, func(err error) {
		a.finishRename(oldName, newName, res, err)
	})
}

// soon runs work, which computes a change to the project, off the UI thread, and done with its
// error on it. If it takes long it goes on as a background job, whose result is of no use if files
// were edited meanwhile.
func (a *App) soon(kind, label string, work func() error, done func(error)) {
	before := a.openBufferOverrides("")
	ch := make(chan error, 1)
	go func() {
		err := errors.New("internal error")
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("internal error: %v", p)
			}
			ch <- err
		}()
		err = work()
	}()
	select {
	case err := <-ch:
		done(err)
	case <-time.After(gitSyncWait):
		a.startBgJob(kind, label, "", func(context.Context) func() {
			err := <-ch
			return func() {
				if err == nil && !maps.Equal(before, a.openBufferOverrides("")) {
					err = errors.New("files were edited meanwhile, please try again")
				}
				done(err)
			}
		})
	}
}

// prepareRename snapshots what a rename needs and returns a function that computes it, which may run off the UI thread.
func (a *App) prepareRename(oldName, newName string) (func() (analysis.RenameResult, error), bool) {
	buf := a.ActiveBuffer()
	if buf == nil || a.FS == nil || oldName == "" || newName == "" || oldName == newName {
		return nil, false
	}
	overrides := a.openBufferOverrides("")
	overrides[buf.FilePath] = buf.Content()
	active, cursor, root, fsys := buf.FilePath, buf.Cursor, a.ProjectRoot, a.FS

	seen := map[string]bool{active: true}
	files := []string{active}
	lang := analysis.DetectLang(active)
	add := func(fp string) {
		if l := analysis.DetectLang(fp); !seen[fp] && (l == lang || l == analysis.LangASM && lang == analysis.LangC) {
			seen[fp] = true
			files = append(files, fp)
		}
	}
	for _, fp := range a.Files {
		add(fp)
	}
	for fp := range a.Buffers {
		add(fp)
	}
	rename := map[analysis.Lang]func(fs.FileSystem, string, []string, map[string]string, string, int, int, string, string) (analysis.RenameResult, error){
		analysis.LangGo: analysis.RenameGo, analysis.LangPython: analysis.RenamePython,
		analysis.LangC: analysis.RenameC, analysis.LangASM: analysis.RenameAssembly,
	}[lang]
	if rename == nil {
		a.StatusMsg = "Names can be renamed in Go, Python, C and assembly"
		return nil, false
	}
	return func() (analysis.RenameResult, error) {
		return rename(fsys, root, files, overrides, active, cursor.Line, cursor.Col, oldName, newName)
	}, true
}

func (a *App) finishRename(oldName, newName string, res analysis.RenameResult, err error) (int, int) {
	if err != nil {
		a.StatusMsg = "Rename refused: " + err.Error()
		return 0, 0
	}
	if res.Count == 0 {
		a.StatusMsg = fmt.Sprintf("No occurrences of %q renamed", oldName)
		return 0, 0
	}
	failed := a.applyFileEdits(res.Files, "rename")
	a.RefreshWorkspace()
	a.syncActiveWindowFromBuffer()
	switch {
	case failed != nil:
		a.StatusMsg = "Rename incomplete: " + failed.Error()
	case len(res.Files) > 1:
		a.StatusMsg = fmt.Sprintf("Renamed `%s` -> `%s` (%d occurrences across %d files)", oldName, newName, res.Count, len(res.Files))
	default:
		a.StatusMsg = fmt.Sprintf("Renamed `%s` -> `%s` (%d occurrences)", oldName, newName, res.Count)
	}
	if len(res.Left) > 0 && failed == nil {
		a.StatusMsg += " — have a look at " + strings.Join(res.Left, ", ")
	}
	return res.Count, len(res.Files)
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
		a.startRename(a.RenameOld, newName)
		return
	case "\x7f", "\b":
		if len(a.RenameQuery) > 0 {
			a.RenameQuery = dropLastRune(a.RenameQuery)
		}
		return
	case "\x15", "\x17": // Ctrl+U, Ctrl+W: the field starts with the old name, which is one word
		a.RenameQuery = ""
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

	maxListRows := maxInt(1, minInt(18, a.Rows-6)) // the dialog has four rows more, between the header and the status line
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
		Rect:  a.fitDialog(ui.Rect{X: x, Y: y, W: w, H: h}),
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
	a.renderModal(&out, x, y, w, 5, fmt.Sprintf(" Rename `%s` (Enter apply · Esc cancel) ", a.RenameOld), func(innerW, innerH int) []string {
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

// commentPrefixOf returns what starts a line comment in a file: for assembly, as its dialect
// says.
func commentPrefixOf(file string) string {
	if analysis.DetectLang(file) == analysis.LangASM {
		return analysis.KnownAsmSyntax(file).Comment()
	}
	return editor.LineCommentPrefix(file)
}

// toggleComment comments or uncomments the current line, or the selected lines, of buf, and
// returns what a comment starts with.
func (a *App) toggleComment(buf *editor.Buffer) string {
	prefix := buf.ToggleCommentWith(commentPrefixOf(buf.FilePath))
	a.reanalyzeActive()
	return prefix
}
