package tui

import (
	"context"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/config"
	"charm-ide/internal/debugger"
	"charm-ide/internal/editor"
	"charm-ide/internal/fuzzy"
	"charm-ide/internal/ui"
	"charm-ide/internal/vcs"
)

// RecentLocation records a recently visited or edited code spot with a 3-line code snippet.
type RecentLocation struct {
	FilePath  string
	Line      int // 1-based
	Action    string
	Timestamp time.Time
	Snippet   []string
}

// initJetBrainsState initializes persistent Bookmarks, Git signs, and Local History state.
func (a *App) initJetBrainsState() {
	if a.GitSigns == nil {
		a.GitSigns = make(map[string]map[int]vcs.GutterSign)
	}
	if a.GitBlame == nil {
		a.GitBlame = make(map[string]map[int]vcs.BlameEntry)
	}
	a.Bookmarks = analysis.LoadBookmarks()
}

func (a *App) liveBufferContentsMap() map[string]string {
	m := make(map[string]string, len(a.Buffers))
	for fp, buf := range a.Buffers {
		if buf != nil {
			m[fp] = buf.Content()
		}
	}
	return m
}

// ============================================================================
// 1. SEARCH EVERYWHERE (Space Space or :se) & RECENT LOCATIONS (:recent / Space E)
// ============================================================================

// OpenSearchEverywhere opens the unified JetBrains "Search Everywhere" modal across Files, AST Symbols,
// Ex Commands/Actions, Settings, Bookmarks, and Workspace TODOs.
func (a *App) OpenSearchEverywhere() {
	a.Overlay = OverlaySearchEverywhere
	a.OverlayQuery = ""
	a.OverlayIdx = 0
	a.PaletteItems = nil

	// 1. Project Files
	for _, f := range a.Files {
		rel := strings.TrimPrefix(f, a.ProjectRoot+"/")
		a.PaletteItems = append(a.PaletteItems, PaletteItem{
			ID:       "file:" + f,
			Label:    path.Base(f),
			Detail:   rel,
			Category: "File",
			FilePath: f,
		})
	}

	// 2. AST Symbols across Go, C, Python, ASM
	if a.Index != nil {
		for _, s := range a.Index.Symbols {
			a.PaletteItems = append(a.PaletteItems, PaletteItem{
				ID:       "sym:" + s.Name,
				Label:    s.Name,
				Detail:   fmt.Sprintf("%s · %s:%d", s.Kind, path.Base(s.FilePath), s.Line),
				Category: "Symbol",
				FilePath: s.FilePath,
				Line:     s.Line,
			})
		}
	}

	// 3. Bookmarks
	if len(a.Bookmarks) == 0 {
		a.Bookmarks = analysis.LoadBookmarks()
	}
	for i, bm := range a.Bookmarks {
		rel := strings.TrimPrefix(bm.FilePath, a.ProjectRoot+"/")
		lbl := fmt.Sprintf("%s:%d", path.Base(bm.FilePath), bm.Line)
		if bm.Mnemonic != "" {
			lbl += " (" + bm.Mnemonic + ")"
		}
		a.PaletteItems = append(a.PaletteItems, PaletteItem{
			ID:       fmt.Sprintf("bm:%d", i),
			Label:    lbl,
			Detail:   rel + " — " + bm.Preview,
			Category: "Bookmark",
			FilePath: bm.FilePath,
			Line:     bm.Line,
		})
	}

	// 4. Workspace TODO / FIXME items
	todos := analysis.ScanWorkspaceTodos(a.FS, a.ProjectRoot, a.liveBufferContentsMap())
	for i, td := range todos {
		a.PaletteItems = append(a.PaletteItems, PaletteItem{
			ID:       fmt.Sprintf("todo:%d", i),
			Label:    fmt.Sprintf("[%s] %s:%d", td.Tag, path.Base(td.FilePath), td.Line),
			Detail:   td.Text,
			Category: "TODO",
			FilePath: td.FilePath,
			Line:     td.Line,
			Col:      td.Col,
		})
	}

	// 5. IDE Commands / Actions
	for _, cmd := range editor.DefaultExCommands() {
		a.PaletteItems = append(a.PaletteItems, PaletteItem{
			ID:       "cmd:" + cmd.InsertText,
			Label:    ":" + cmd.Cmd,
			Detail:   cmd.Description,
			Category: "Action",
		})
	}

	// 6. Persistent Settings
	for _, sp := range config.Specs() {
		curVal, _ := a.Settings.GetString(sp.Key)
		a.PaletteItems = append(a.PaletteItems, PaletteItem{
			ID:       "setting:" + sp.Key,
			Label:    sp.Label + " (" + sp.Key + ")",
			Detail:   fmt.Sprintf("current: %s — %s", curVal, sp.Description),
			Category: "Setting",
		})
	}

	a.StatusMsg = fmt.Sprintf("Search Everywhere (%d items: Files · Symbols · Actions · Settings · Bookmarks · TODOs)", len(a.PaletteItems))
}

func (a *App) filteredSearchEverywhereItems() []PaletteItem {
	q := strings.TrimSpace(a.OverlayQuery)
	if q == "" {
		return a.PaletteItems
	}
	type scoredItem struct {
		item  PaletteItem
		score int
	}
	var matches []scoredItem
	for _, it := range a.PaletteItems {
		res := fuzzy.ScoreFields(q, it.Label, it.Detail, it.Category)
		if res.Matched {
			matches = append(matches, scoredItem{item: it, score: res.Score})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		return matches[i].score > matches[j].score
	})
	out := make([]PaletteItem, len(matches))
	for i, m := range matches {
		out[i] = m.item
	}
	return out
}

func (a *App) executeSearchEverywhereItem(it PaletteItem) {
	switch {
	case strings.HasPrefix(it.ID, "file:"):
		a.OpenFile(it.FilePath)
	case strings.HasPrefix(it.ID, "sym:"), strings.HasPrefix(it.ID, "bm:"), strings.HasPrefix(it.ID, "todo:"):
		if curBuf := a.ActiveBuffer(); curBuf != nil {
			a.rememberPlace(curBuf)
		}
		a.OpenFile(it.FilePath)
		if buf := a.ActiveBuffer(); buf != nil && it.Line > 0 {
			col := 0
			if it.Col > 0 {
				col = it.Col - 1
			}
			buf.Cursor = editor.Pos{Line: maxInt(0, it.Line-1), Col: col}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
			a.syncActiveWindowFromBuffer()
		}
	case strings.HasPrefix(it.ID, "cmd:"):
		cmdText := strings.TrimSpace(strings.TrimPrefix(it.ID, "cmd:"))
		if strings.HasSuffix(it.ID, " ") || strings.HasSuffix(it.ID, "/") {
			a.openCommandLine(strings.TrimPrefix(it.ID, "cmd:"))
			return
		}
		if cmdText != "" {
			a.executeExCommand(cmdText)
		}
	case strings.HasPrefix(it.ID, "setting:"):
		key := strings.TrimPrefix(it.ID, "setting:")
		a.OpenSettings()
		for idx, sp := range a.filteredSettingSpecs() {
			if sp.Key == key {
				a.SettingsIdx = idx
				break
			}
		}
	default:
		a.executePaletteItem(it)
	}
}

// recordRecentLocation records a visited or edited location with a 3-line code snippet.
func (a *App) recordRecentLocation(filePath string, line1Based int, action string) {
	if filePath == "" {
		return
	}
	content := a.readCurrentContent(filePath)
	rawLines := strings.Split(content, "\n")
	if len(rawLines) == 0 {
		return
	}
	line1Based = clampInt(line1Based, 1, len(rawLines))
	startL := maxInt(0, line1Based-2)
	endL := minInt(len(rawLines)-1, line1Based)
	var snippet []string
	for l := startL; l <= endL; l++ {
		prefix := "  "
		if l+1 == line1Based {
			prefix = "▶ "
		}
		txt := strings.ReplaceAll(rawLines[l], "\t", "  ")
		if len(txt) > 64 {
			txt = txt[:61] + "..."
		}
		snippet = append(snippet, fmt.Sprintf("%s%4d │ %s", prefix, l+1, txt))
	}

	loc := RecentLocation{
		FilePath:  filePath,
		Line:      line1Based,
		Action:    action,
		Timestamp: time.Now(),
		Snippet:   snippet,
	}

	// Deduplicate nearby entries in the same file within 3 lines
	var next []RecentLocation
	next = append(next, loc)
	for _, old := range a.RecentLocations {
		if old.FilePath == filePath && absInt(old.Line-line1Based) <= 3 {
			continue
		}
		next = append(next, old)
		if len(next) >= 24 {
			break
		}
	}
	a.RecentLocations = next
}

// OpenRecentLocations opens the JetBrains Recent Locations popup (:recent / Space E) with live code snippets.
func (a *App) OpenRecentLocations() {
	if buf := a.ActiveBuffer(); buf != nil {
		a.recordRecentLocation(buf.FilePath, buf.Cursor.Line+1, "current")
	}
	if len(a.RecentLocations) == 0 {
		a.StatusMsg = "No recent locations recorded yet"
		return
	}
	a.Overlay = OverlayRecentLocations
	a.OverlayIdx = 0
	a.StatusMsg = fmt.Sprintf("Recent Locations (%d) — j/k navigate · Enter jump · Esc close", len(a.RecentLocations))
}

func (a *App) handleRecentLocationsKey(raw string) {
	if len(a.RecentLocations) == 0 {
		a.Overlay = OverlayNone
		return
	}
	switch raw {
	case "q", "\x1b":
		a.Overlay = OverlayNone
	case "j", "\x1b[B":
		if a.OverlayIdx < len(a.RecentLocations)-1 {
			a.OverlayIdx++
		}
	case "k", "\x1b[A":
		if a.OverlayIdx > 0 {
			a.OverlayIdx--
		}
	case "\r", "\n":
		if a.OverlayIdx >= 0 && a.OverlayIdx < len(a.RecentLocations) {
			loc := a.RecentLocations[a.OverlayIdx]
			a.Overlay = OverlayNone
			a.OpenFile(loc.FilePath)
			if buf := a.ActiveBuffer(); buf != nil {
				buf.Cursor = editor.Pos{Line: maxInt(0, loc.Line-1), Col: buf.FirstNonBlank(maxInt(0, loc.Line-1))}
				buf.Clamp()
				buf.EnsureVisible(a.editorViewportHeight())
				a.syncActiveWindowFromBuffer()
			}
			a.StatusMsg = fmt.Sprintf("Jumped to recent location %s:%d", path.Base(loc.FilePath), loc.Line)
		}
	}
}

func (a *App) renderRecentLocationsOverlay() string {
	w := minInt(86, a.Cols-6)
	h := minInt(22, maxInt(10, a.Rows-4))
	x := (a.Cols - w) / 2
	y := maxInt(2, (a.Rows-h)/2)
	var out strings.Builder
	a.renderModal(&out, x, y, w, h, fmt.Sprintf(" RECENT LOCATIONS (%d) · Enter jump · j/k move · Esc close ", len(a.RecentLocations)), func(innerW, innerH int) []string {
		var rows []string
		itemsPerScreen := maxInt(1, (innerH-1)/4)
		startIdx := 0
		if a.OverlayIdx >= itemsPerScreen {
			startIdx = a.OverlayIdx - itemsPerScreen + 1
		}
		for i := startIdx; i < len(a.RecentLocations) && len(rows)+3 <= innerH-1; i++ {
			loc := a.RecentLocations[i]
			rel := strings.TrimPrefix(loc.FilePath, a.ProjectRoot+"/")
			plain := fmt.Sprintf(" %s:%d  [%s]  (%s)", rel, loc.Line, loc.Action, loc.Timestamp.Format("15:04:05"))
			styled := fmt.Sprintf(" \x1b[1;38;5;81m%s:%d\x1b[0m  \x1b[38;5;141m[%s]\x1b[0m  \x1b[38;5;244m%s\x1b[0m", rel, loc.Line, loc.Action, loc.Timestamp.Format("15:04:05"))
			rows = append(rows, ui.ListRow(styled, plain, innerW, i == a.OverlayIdx, true, false, ""))
			for _, sn := range loc.Snippet {
				if len(rows) >= innerH-1 {
					break
				}
				rows = append(rows, "   \x1b[38;5;250m"+sn+"\x1b[0m")
			}
		}
		for len(rows) < innerH-1 {
			rows = append(rows, "")
		}
		rows = append(rows, " \x1b[38;5;245mj/k Move · Enter Jump to code snippet · Esc Close\x1b[0m")
		return rows
	})
	return out.String()
}

// ============================================================================
// 2. AST EXTEND / SHRINK SELECTION (+ / - in Visual mode, :expand / :shrink) & POSTFIX COMPLETION
// ============================================================================

// ExtendSelection expands the current visual selection outward along the AST syntax tree ladder
// (Token -> Expression -> Statement -> Block -> Function -> File).
func (a *App) ExtendSelection() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	cur, hasSel := a.selectedSpan(buf)
	if !hasSel {
		a.SelectionHistory = nil
	}
	nextSpan := cur
	for src := buf.Content(); ; {
		var ok bool
		nextSpan, ok = analysis.NextExtendedSelection(
			buf.FilePath, src,
			buf.Cursor.Line, buf.Cursor.Col,
			nextSpan.StartLine, nextSpan.StartCol,
			nextSpan.EndLine, nextSpan.EndCol,
			hasSel,
		)
		if !ok {
			a.StatusMsg = "Already at outermost AST selection"
			return
		}
		// The file with the end of its last line and without are two pieces of the same
		// characters: the one that selects more than is selected is the next.
		if anchor, last := spanEnds(buf, nextSpan); !hasSel || buf.Anchor == nil || anchor != *buf.Anchor || last != buf.Cursor {
			break
		}
	}
	if hasSel {
		a.SelectionHistory = append(a.SelectionHistory, cur) // what - goes back to
	}
	a.selectSpan(buf, nextSpan)
	a.StatusMsg = fmt.Sprintf("Extended AST selection -> %s (+ extend · - shrink · Enter actions)", nextSpan.Label)
}

// selectSpan selects a piece of syntax in VISUAL mode, where the cursor is on the last character
// of what is selected: d, y and the actions then take that piece, and no character after it.
func (a *App) selectSpan(buf *editor.Buffer, span analysis.SpanRange) {
	anchor, last := spanEnds(buf, span)
	buf.Anchor = &anchor
	buf.Cursor = last
	buf.Clamp()
	if a.Vim != nil {
		a.Vim.Mode = editor.VimVisual
		a.VimMode = editor.VimVisual
	}
	a.spanSelected, a.spanAnchor, a.spanCursor = span, *buf.Anchor, buf.Cursor
	a.ensureBufVisible(buf)
	a.syncActiveWindowFromBuffer()
}

// spanEnds returns the first and the last character of a piece of syntax.
func spanEnds(buf *editor.Buffer, span analysis.SpanRange) (anchor, last editor.Pos) {
	anchor = editor.Pos{Line: span.StartLine, Col: span.StartCol}
	last = editor.Pos{Line: span.EndLine, Col: span.EndCol}
	if last.Line >= len(buf.Lines) {
		last = editor.Pos{Line: len(buf.Lines) - 1, Col: len(buf.Lines[len(buf.Lines)-1])}
	}
	for last.Col == 0 && last.Line > anchor.Line { // it ends with a line: its last character is before
		last.Line--
		last.Col = len(buf.Lines[last.Line])
	}
	last.Col = editor.StepColLeft(buf.Lines[last.Line], min(last.Col, len(buf.Lines[last.Line])), 1)
	return anchor, last
}

// selectedSpan returns what is selected as a piece of syntax: the one selectSpan selected, while
// the selection is still as it left it, and else the text that is selected.
func (a *App) selectedSpan(buf *editor.Buffer) (analysis.SpanRange, bool) {
	if buf.Anchor != nil && *buf.Anchor == a.spanAnchor && buf.Cursor == a.spanCursor && a.Vim != nil && a.Vim.Mode == editor.VimVisual {
		return a.spanSelected, true
	}
	start, end, ok := a.selected(buf)
	return analysis.SpanRange{StartLine: start.Line, StartCol: start.Col, EndLine: end.Line, EndCol: end.Col}, ok
}

// ShrinkSelection restores the previous smaller AST selection from SelectionHistory.
func (a *App) ShrinkSelection() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	if len(a.SelectionHistory) == 0 {
		a.clearVisualSelection(buf)
		a.StatusMsg = "Cleared AST selection"
		return
	}
	prev := a.SelectionHistory[len(a.SelectionHistory)-1]
	a.SelectionHistory = a.SelectionHistory[:len(a.SelectionHistory)-1]
	a.selectSpan(buf, prev)
	a.StatusMsg = fmt.Sprintf("Shrank AST selection (%d level(s) remaining)", len(a.SelectionHistory))
}

// tryPostfixOnTab checks if the user pressed Tab right after a postfix template (e.g. `err.nn`, `items.for`, `x.print`)
// in INSERT mode and expands it in-place. Returns true if a postfix template was expanded.
func (a *App) tryPostfixOnTab(buf *editor.Buffer) bool {
	if buf == nil {
		return false
	}
	indentUnit := "\t"
	if a.Settings.ExpandTabs {
		indentUnit = strings.Repeat(" ", a.Settings.TabWidth)
	} else if analysis.DetectLang(buf.FilePath) == analysis.LangPython {
		indentUnit = "    "
	}
	res := analysis.TryExpandPostfix(buf.FilePath, buf.Lines, buf.Cursor.Line, buf.Cursor.Col, indentUnit)
	if !res.Applied {
		return false
	}
	buf.PushUndo()
	buf.Lines = res.NewLines
	buf.Cursor = editor.Pos{Line: res.CursorLine, Col: res.CursorCol}
	buf.Dirty = true
	buf.Clamp()
	a.reanalyzeActive()
	a.ensureBufVisible(buf)
	a.syncActiveWindowFromBuffer()
	a.StatusMsg = "✨ " + res.Description
	return true
}

// ============================================================================
// 3. CALL HIERARCHY (gh / Space h / :calls) & GO TO IMPLEMENTATIONS (gI / Space I / :impl)
// ============================================================================

// OpenCallHierarchy computes real incoming callers and outgoing callees for the function at cursor.
func (a *App) OpenCallHierarchy(targetSymbol string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	show := func(res analysis.CallHierarchyResult) {
		if res.TargetName == "" {
			a.StatusMsg = "Move cursor onto a function or call to inspect Call Hierarchy"
			return
		}
		a.CallHierarchy = res
		a.CallHierarchyOutgoing = len(res.Callers) == 0 && len(res.Callees) > 0
		a.CallHierarchyIdx = 0
		a.Overlay = OverlayCallHierarchy
		a.StatusMsg = fmt.Sprintf("Call Hierarchy: %s() — %d callers · %d callees (Tab switch · → drill · Enter jump)", res.TargetName, len(res.Callers), len(res.Callees))
	}
	a.findCalls(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col, func(res analysis.CallHierarchyResult) {
		if targetSymbol != "" && targetSymbol != res.TargetName && a.Index != nil {
			for _, s := range a.Index.Symbols {
				if s.Name == targetSymbol {
					a.findCalls(s.FilePath, a.readCurrentContent(s.FilePath), maxInt(0, s.Line-1), maxInt(0, s.Col-1), show)
					return
				}
			}
		}
		show(res)
	})
}

// findCalls finds what calls a function and what it calls, and passes it on.
func (a *App) findCalls(file, src string, line, col int, done func(analysis.CallHierarchyResult)) {
	sem := a.sem()
	sem.Wait = searchWithin
	var res analysis.CallHierarchyResult
	a.soon("calls", "call search", func() error {
		res = sem.CallHierarchy(file, src, line, col)
		return nil
	}, func(err error) {
		if err != nil {
			a.StatusMsg = "Call Hierarchy: " + err.Error()
			return
		}
		done(res)
	})
}

func (a *App) activeCallHierarchyList() []analysis.CallHierarchyEdge {
	if a.CallHierarchyOutgoing {
		return a.CallHierarchy.Callees
	}
	return a.CallHierarchy.Callers
}

func (a *App) handleCallHierarchyKey(raw string) {
	list := a.activeCallHierarchyList()
	switch raw {
	case "q", "\x1b":
		a.Overlay = OverlayNone
	case "\t", "h", "H":
		a.CallHierarchyOutgoing = !a.CallHierarchyOutgoing
		a.CallHierarchyIdx = 0
	case "j", "\x1b[B":
		if a.CallHierarchyIdx < len(list)-1 {
			a.CallHierarchyIdx++
		}
	case "k", "\x1b[A":
		if a.CallHierarchyIdx > 0 {
			a.CallHierarchyIdx--
		}
	case "l", "\x1b[C": // Drill into selected caller/callee as the new root of the hierarchy!
		if a.CallHierarchyIdx >= 0 && a.CallHierarchyIdx < len(list) {
			it := list[a.CallHierarchyIdx]
			content := a.readCurrentContent(it.FilePath)
			line, col := it.Line, it.Col
			if !a.CallHierarchyOutgoing && it.FuncLine > 0 {
				line, col = it.FuncLine, 1 // the function that has the call, not the one that is called
			}
			a.findCalls(it.FilePath, content, maxInt(0, line-1), maxInt(0, col-1), func(next analysis.CallHierarchyResult) {
				if next.TargetName != "" {
					a.CallHierarchy = next
					a.CallHierarchyIdx = 0
					a.StatusMsg = fmt.Sprintf("Drilled Call Hierarchy -> %s() (%d callers, %d callees)", next.TargetName, len(next.Callers), len(next.Callees))
				}
			})
		}
	case "\r", "\n":
		if a.CallHierarchyIdx >= 0 && a.CallHierarchyIdx < len(list) {
			it := list[a.CallHierarchyIdx]
			a.Overlay = OverlayNone
			if curBuf := a.ActiveBuffer(); curBuf != nil {
				a.rememberPlace(curBuf)
			}
			a.OpenFile(it.FilePath)
			if buf := a.ActiveBuffer(); buf != nil {
				buf.Cursor = editor.Pos{Line: maxInt(0, it.Line-1), Col: maxInt(0, it.Col-1)}
				buf.Clamp()
				buf.EnsureVisible(a.editorViewportHeight())
				a.syncActiveWindowFromBuffer()
			}
			a.StatusMsg = fmt.Sprintf("Jumped to %s (%s:%d)", it.FuncName, path.Base(it.FilePath), it.Line)
		}
	}
}

func (a *App) renderCallHierarchyOverlay() string {
	res := a.CallHierarchy
	list := a.activeCallHierarchyList()
	w := minInt(86, a.Cols-6)
	h := minInt(18, maxInt(9, len(list)+6))
	x := (a.Cols - w) / 2
	y := maxInt(2, (a.Rows-h)/2)

	inLbl := fmt.Sprintf("Incoming Callers (%d)", len(res.Callers))
	outLbl := fmt.Sprintf("Outgoing Callees (%d)", len(res.Callees))
	modeTab := ui.Badge(inLbl, ui.VariantPrimary) + "  \x1b[38;5;245m " + outLbl + " \x1b[0m"
	if a.CallHierarchyOutgoing {
		modeTab = "\x1b[38;5;245m " + inLbl + " \x1b[0m  " + ui.Badge(outLbl, ui.VariantPrimary)
	}

	title := fmt.Sprintf(" CALL HIERARCHY · %s() (%s:%d) ", res.TargetName, path.Base(res.TargetFile), res.TargetLine)
	var out strings.Builder
	a.renderModal(&out, x, y, w, h, title, func(innerW, innerH int) []string {
		rows := []string{
			" " + modeTab,
			ui.HorizontalRule(innerW, ""),
		}
		if len(list) == 0 {
			if a.CallHierarchyOutgoing {
				rows = append(rows, fmt.Sprintf(" \x1b[38;5;244mNo outgoing calls found inside %s().\x1b[0m", res.TargetName))
			} else {
				rows = append(rows, fmt.Sprintf(" \x1b[38;5;244mNo incoming callers found for %s() in workspace.\x1b[0m", res.TargetName))
			}
		} else {
			maxList := maxInt(1, innerH-4)
			start := 0
			if a.CallHierarchyIdx >= maxList {
				start = a.CallHierarchyIdx - maxList + 1
			}
			for i := start; i < len(list) && len(rows) < innerH-2; i++ {
				it := list[i]
				arrow := "← called by"
				if a.CallHierarchyOutgoing {
					arrow = "→ calls    "
				}
				rel := strings.TrimPrefix(it.FilePath, a.ProjectRoot+"/")
				styled := fmt.Sprintf(" \x1b[38;5;81m%s\x1b[0m \x1b[1;38;5;255m%-22s\x1b[0m \x1b[38;5;141m%s:%d\x1b[0m  \x1b[38;5;244m%s\x1b[0m",
					arrow, it.FuncName+"()", rel, it.Line, it.Preview)
				plain := fmt.Sprintf(" %s %-22s %s:%d  %s", arrow, it.FuncName+"()", rel, it.Line, it.Preview)
				rows = append(rows, ui.ListRow(styled, plain, innerW, i == a.CallHierarchyIdx, false, false, ""))
			}
		}
		for len(rows) < innerH-2 {
			rows = append(rows, "")
		}
		rows = append(rows, ui.HorizontalRule(innerW, ""))
		rows = append(rows, " \x1b[38;5;245mj/k Move · Tab Callers/Callees · l/→ Drill into Function · Enter Jump · Esc Close\x1b[0m")
		return rows
	})
	return out.String()
}

// OpenImplementations resolves concrete struct/interface implementations, methods, or subclasses for the symbol at cursor.
func (a *App) OpenImplementations(targetSymbol string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	// Who extends a class is looked for in the whole project, which takes a while in a large one.
	sem, file, src, at := a.sem(), buf.FilePath, buf.Content(), buf.Cursor
	sem.Wait = searchWithin
	var target string
	var matches []analysis.ImplementationMatch
	a.soon("implementations", "implementation search", func() error {
		target, matches = sem.Implementations(file, src, at.Line, at.Col)
		return nil
	}, func(err error) {
		if err != nil {
			a.StatusMsg = "Implementations: " + err.Error()
			return
		}
		a.showImplementations(targetSymbol, target, matches)
	})
}

func (a *App) showImplementations(targetSymbol, target string, matches []analysis.ImplementationMatch) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	if targetSymbol != "" && target == "" {
		target = targetSymbol
	}
	if len(matches) == 0 {
		a.StatusMsg = fmt.Sprintf("No implementations found for %q", target)
		return
	}
	if len(matches) == 1 {
		m := matches[0]
		a.rememberPlace(buf)
		a.OpenFile(m.FilePath)
		if nb := a.ActiveBuffer(); nb != nil {
			nb.Cursor = editor.Pos{Line: maxInt(0, m.Line-1), Col: maxInt(0, m.Col-1)}
			nb.Clamp()
			nb.EnsureVisible(a.editorViewportHeight())
			a.syncActiveWindowFromBuffer()
		}
		a.StatusMsg = fmt.Sprintf("Jumped to implementation: %s (%s) at %s:%d", m.Label, m.Relation, path.Base(m.FilePath), m.Line)
		return
	}
	a.ImplTarget = target
	a.ImplMatches = matches
	a.ImplIdx = 0
	a.Overlay = OverlayImplementations
	a.StatusMsg = fmt.Sprintf("Implementations of `%s` (%d found) — Enter to jump", target, len(matches))
}

func (a *App) handleImplementationsKey(raw string) {
	switch raw {
	case "q", "\x1b":
		a.Overlay = OverlayNone
	case "j", "\x1b[B":
		if a.ImplIdx < len(a.ImplMatches)-1 {
			a.ImplIdx++
		}
	case "k", "\x1b[A":
		if a.ImplIdx > 0 {
			a.ImplIdx--
		}
	case "\r", "\n":
		if a.ImplIdx >= 0 && a.ImplIdx < len(a.ImplMatches) {
			m := a.ImplMatches[a.ImplIdx]
			a.Overlay = OverlayNone
			if curBuf := a.ActiveBuffer(); curBuf != nil {
				a.rememberPlace(curBuf)
			}
			a.OpenFile(m.FilePath)
			if buf := a.ActiveBuffer(); buf != nil {
				buf.Cursor = editor.Pos{Line: maxInt(0, m.Line-1), Col: maxInt(0, m.Col-1)}
				buf.Clamp()
				buf.EnsureVisible(a.editorViewportHeight())
				a.syncActiveWindowFromBuffer()
			}
			a.StatusMsg = fmt.Sprintf("Jumped to %s (%s:%d)", m.Label, path.Base(m.FilePath), m.Line)
		}
	}
}

func (a *App) renderImplementationsOverlay() string {
	w := minInt(84, a.Cols-6)
	h := minInt(16, maxInt(8, len(a.ImplMatches)+5))
	x := (a.Cols - w) / 2
	y := maxInt(2, (a.Rows-h)/2)
	title := fmt.Sprintf(" IMPLEMENTATIONS & INTERFACES · `%s` (%d) ", a.ImplTarget, len(a.ImplMatches))
	var out strings.Builder
	a.renderModal(&out, x, y, w, h, title, func(innerW, innerH int) []string {
		var rows []string
		maxList := maxInt(1, innerH-2)
		start := 0
		if a.ImplIdx >= maxList {
			start = a.ImplIdx - maxList + 1
		}
		for i := start; i < len(a.ImplMatches) && len(rows) < innerH-2; i++ {
			m := a.ImplMatches[i]
			rel := strings.TrimPrefix(m.FilePath, a.ProjectRoot+"/")
			styled := fmt.Sprintf(" \x1b[1;38;5;114m[%-14s]\x1b[0m \x1b[1;38;5;255m%-28s\x1b[0m \x1b[38;5;81m%-22s\x1b[0m \x1b[38;5;244m%s:%d\x1b[0m",
				m.Relation, m.Label, m.Detail, rel, m.Line)
			plain := fmt.Sprintf(" [%-14s] %-28s %-22s %s:%d", m.Relation, m.Label, m.Detail, rel, m.Line)
			rows = append(rows, ui.ListRow(styled, plain, innerW, i == a.ImplIdx, false, false, ""))
		}
		for len(rows) < innerH-2 {
			rows = append(rows, "")
		}
		rows = append(rows, ui.HorizontalRule(innerW, ""))
		rows = append(rows, " \x1b[38;5;245mj/k Move · Enter Jump to implementation · Esc Close\x1b[0m")
		return rows
	})
	return out.String()
}

// ============================================================================
// 4. LOCAL HISTORY (:history / :lh / Space H) & REAL GIT GUTTER / BLAME / DIFF
// ============================================================================

func (a *App) recordLocalHistory(filePath, action, content string) {
	if filePath == "" {
		return
	}
	_, _ = vcs.RecordSnapshot(filePath, action, content)
}

func (a *App) refreshGitSigns(filePath string) {
	if filePath == "" {
		return
	}
	if a.GitSigns == nil {
		a.GitSigns = make(map[string]map[int]vcs.GutterSign)
	}
	var signs map[int]vcs.GutterSign
	if buf, open := a.Buffers[filePath]; open {
		// At each key: the lines are compared as the buffer holds them, not joined into one text.
		signs = vcs.GitLineSignsForLines(a.ProjectRoot, filePath, buf.Lines)
	} else if vcs.TrackedAtHead(a.ProjectRoot, filePath) {
		signs = vcs.GitLineSignsForBuffer(a.ProjectRoot, filePath, a.readCurrentContent(filePath))
	}
	if len(signs) > 0 {
		a.GitSigns[filePath] = signs
	} else {
		delete(a.GitSigns, filePath)
	}
}

// refreshGitBlame re-runs `git blame` for a file; unlike gutter signs it needs a subprocess, so it
// only happens when a file is opened or saved.
func (a *App) refreshGitBlame(filePath string) {
	if a.ShowGitBlame {
		if a.GitBlame == nil {
			a.GitBlame = make(map[string]map[int]vcs.BlameEntry)
		}
		if blame := vcs.GitBlameFile(a.ProjectRoot, filePath); len(blame) > 0 {
			a.GitBlame[filePath] = blame
		}
	}
}

// ToggleGitBlame toggles inline `git blame` annotations on the active file (:blame / :git blame).
func (a *App) ToggleGitBlame() {
	a.ShowGitBlame = !a.ShowGitBlame
	if !a.ShowGitBlame {
		a.StatusMsg = "Git Blame inline annotations OFF"
		return
	}
	if a.GitBlame == nil {
		a.GitBlame = make(map[string]map[int]vcs.BlameEntry)
	}
	blame := vcs.GitBlameFile(a.ProjectRoot, a.ActiveFile)
	if len(blame) == 0 {
		a.ShowGitBlame = false
		a.StatusMsg = "Git blame unavailable for this file (not committed in a git repository)"
		return
	}
	a.GitBlame[a.ActiveFile] = blame
	a.StatusMsg = fmt.Sprintf("Git Blame inline annotations ON (%d lines blamed · :blame to hide)", len(blame))
}

// ShowGitDiff runs real `git diff HEAD` on the active file (or workspace) and displays it in the Output drawer.
func (a *App) ShowGitDiff() {
	if !a.autoSave() {
		return
	}
	a.showGitDiffOf(a.ActiveFile)
}

// showGitDiffOf shows in Output how a file differs from what Git has of it.
func (a *App) showGitDiffOf(fp string) {
	diffLines, summary := vcs.GitFileDiff(a.ProjectRoot, fp)
	a.OutputLines = append([]string{fmt.Sprintf("⎇ Git Diff · %s", path.Base(fp))}, diffLines...)
	a.BottomVisible = true
	a.BottomTab = "output"
	a.StatusMsg = summary
}

// OpenLocalHistory opens the persistent Local History timeline & live diff modal (:history / :lh / Space H).
func (a *App) OpenLocalHistory() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	snaps := vcs.ListSnapshots(buf.FilePath)
	if len(snaps) == 0 {
		a.recordLocalHistory(buf.FilePath, "open", buf.Content())
		snaps = vcs.ListSnapshots(buf.FilePath)
	}
	if len(snaps) == 0 {
		a.StatusMsg = "No Local History snapshots available for this file yet"
		return
	}
	a.HistorySnaps = snaps
	a.HistoryIdx = 0
	a.HistoryScroll = 0
	a.recomputeLocalHistoryDiff()
	a.Overlay = OverlayLocalHistory
	a.StatusMsg = fmt.Sprintf("Local History: %s (%d snapshots) — j/k select · d/u scroll diff · Enter/r restore", path.Base(buf.FilePath), len(snaps))
}

func (a *App) recomputeLocalHistoryDiff() {
	buf := a.ActiveBuffer()
	if buf == nil || a.HistoryIdx < 0 || a.HistoryIdx >= len(a.HistorySnaps) {
		a.HistoryDiff = nil
		return
	}
	snap := a.HistorySnaps[a.HistoryIdx]
	oldContent, err := vcs.LoadSnapshotContent(buf.FilePath, snap.ID)
	if err != nil {
		a.HistoryDiff = nil
		return
	}
	a.HistoryDiff = vcs.ComputeCompactDiffLines(oldContent, buf.Content())
	a.HistoryScroll = 0
}

func (a *App) handleLocalHistoryKey(raw string) {
	switch raw {
	case "q", "\x1b":
		a.Overlay = OverlayNone
	case "j", "\x1b[B":
		if a.HistoryIdx < len(a.HistorySnaps)-1 {
			a.HistoryIdx++
			a.recomputeLocalHistoryDiff()
		}
	case "k", "\x1b[A":
		if a.HistoryIdx > 0 {
			a.HistoryIdx--
			a.recomputeLocalHistoryDiff()
		}
	case "d", "J":
		if a.HistoryScroll < maxInt(0, len(a.HistoryDiff)-4) {
			a.HistoryScroll++
		}
	case "u", "K":
		if a.HistoryScroll > 0 {
			a.HistoryScroll--
		}
	case "\r", "\n", "r":
		buf := a.ActiveBuffer()
		if buf == nil || a.HistoryIdx < 0 || a.HistoryIdx >= len(a.HistorySnaps) {
			return
		}
		snap := a.HistorySnaps[a.HistoryIdx]
		restored, err := vcs.LoadSnapshotContent(buf.FilePath, snap.ID)
		if err != nil {
			a.StatusMsg = "Restore failed: " + err.Error()
			return
		}
		a.recordLocalHistory(buf.FilePath, "before-restore", buf.Content())
		buf.ReplaceAll(restored)
		a.Overlay = OverlayNone
		a.reanalyzeActive()
		a.refreshGitSigns(buf.FilePath)
		a.syncActiveWindowFromBuffer()
		a.StatusMsg = fmt.Sprintf("Restored Local History snapshot #%s (%s · %s) — press u to undo", snap.ID, snap.Action, snap.Timestamp.Format("15:04:05"))
	}
}

func (a *App) renderLocalHistoryOverlay() string {
	w := minInt(92, a.Cols-6)
	h := minInt(24, maxInt(14, a.Rows-4))
	x := (a.Cols - w) / 2
	y := maxInt(2, (a.Rows-h)/2)

	fileName := path.Base(a.ActiveFile)
	title := fmt.Sprintf(" ⟲ LOCAL HISTORY · %s (%d disk snapshots) ", fileName, len(a.HistorySnaps))
	var out strings.Builder
	a.renderModal(&out, x, y, w, h, title, func(innerW, innerH int) []string {
		var rows []string
		snapRows := minInt(5, maxInt(2, innerH/3))
		startSnap := 0
		if a.HistoryIdx >= snapRows {
			startSnap = a.HistoryIdx - snapRows + 1
		}
		for i := startSnap; i < len(a.HistorySnaps) && len(rows) < snapRows; i++ {
			sn := a.HistorySnaps[i]
			ts := sn.Timestamp.Format("2006-01-02 15:04:05")
			styled := fmt.Sprintf(" #%s  \x1b[38;5;81m%s\x1b[0m  \x1b[1;38;5;141m[%-12s]\x1b[0m  \x1b[38;5;245m%d lines (%d B) · sha:%s\x1b[0m",
				sn.ID, ts, sn.Action, sn.Lines, sn.Bytes, sn.SHA256)
			plain := fmt.Sprintf(" ▶ #%s  %s  [%-12s]  %d lines (%d B) · sha:%s", sn.ID, ts, sn.Action, sn.Lines, sn.Bytes, sn.SHA256)
			rows = append(rows, ui.ListRow(styled, plain, innerW, i == a.HistoryIdx, true, false, ""))
		}

		rows = append(rows, " \x1b[38;5;242m─── Diff: Snapshot (-) vs Current Buffer (+) "+strings.Repeat("─", maxInt(1, innerW-48))+"\x1b[0m")

		if len(a.HistoryDiff) == 0 {
			rows = append(rows, " \x1b[38;5;114m✓ Snapshot is identical to current buffer content.\x1b[0m")
		} else {
			startD := clampInt(a.HistoryScroll, 0, maxInt(0, len(a.HistoryDiff)-1))
			for i := startD; i < len(a.HistoryDiff) && len(rows) < innerH-2; i++ {
				dl := a.HistoryDiff[i]
				switch dl.Kind {
				case '+':
					rows = append(rows, fmt.Sprintf(" \x1b[38;5;114m+ %4d │ %s\x1b[0m", dl.NewLine, dl.Text))
				case '-':
					rows = append(rows, fmt.Sprintf(" \x1b[38;5;203m- %4d │ %s\x1b[0m", dl.OldLine, dl.Text))
				default:
					rows = append(rows, fmt.Sprintf(" \x1b[38;5;245m  %4d │ %s\x1b[0m", dl.NewLine, dl.Text))
				}
			}
		}

		for len(rows) < innerH-2 {
			rows = append(rows, "")
		}
		rows = append(rows, ui.HorizontalRule(innerW, ""))
		rows = append(rows, " \x1b[38;5;245mj/k Select Snapshot · d/u Scroll Diff · Enter / r Restore Snapshot · Esc Close\x1b[0m")
		return rows
	})
	return out.String()
}

// ============================================================================
// 5. DEBUGGER POWER UPGRADES (Conditional Breakpoints, Live Eval Modal & Inline Variable Values)
// ============================================================================

// OpenDebugEval opens the interactive Evaluate Expression modal (`e` in DEBUG mode / `:eval`)
// or Conditional Breakpoint editor (`B` in DEBUG mode / `:bcond`).
func (a *App) OpenDebugEval(isCond bool, initialExpr string) {
	buf := a.ActiveBuffer()
	a.DebugEvalIsCond = isCond
	if isCond {
		lineNum := 1
		if buf != nil {
			lineNum = buf.Cursor.Line + 1
		}
		a.DebugEvalCondLine = lineNum
		existing := ""
		if a.BreakpointConds != nil && buf != nil && a.BreakpointConds[buf.FilePath] != nil {
			existing = a.BreakpointConds[buf.FilePath][lineNum]
		}
		if initialExpr != "" {
			existing = initialExpr
		}
		a.DebugEvalQuery = existing
		a.DebugEvalResult = ""
		a.DebugEvalType = ""
		a.Overlay = OverlayDebugEval
		a.StatusMsg = fmt.Sprintf("Conditional Breakpoint at Ln %d — type condition (e.g. i == 5), Enter save, Esc cancel", lineNum)
		return
	}

	expr := strings.TrimSpace(initialExpr)
	if expr == "" && buf != nil {
		expr = strings.TrimSpace(a.selectedLine(buf))
		if expr == "" {
			expr = analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		}
	}
	a.DebugEvalQuery = expr
	a.evaluateDebugModalQuery()
	a.Overlay = OverlayDebugEval
	a.StatusMsg = "Evaluate · Enter eval · Ctrl+W watch · Esc close"
}

// SetConditionalBreakpoint sets or clears a breakpoint condition on the active line and syncs with debugger backends.
func (a *App) SetConditionalBreakpoint(filePath string, line1Based int, cond string) {
	if filePath == "" {
		return
	}
	if a.Breakpoints == nil {
		a.Breakpoints = make(map[string]map[int]bool)
	}
	if a.Breakpoints[filePath] == nil {
		a.Breakpoints[filePath] = make(map[int]bool)
	}
	if a.BreakpointConds == nil {
		a.BreakpointConds = make(map[string]map[int]string)
	}
	if a.BreakpointConds[filePath] == nil {
		a.BreakpointConds[filePath] = make(map[int]string)
	}
	cond = strings.TrimSpace(cond)
	if cond == "" {
		delete(a.BreakpointConds[filePath], line1Based)
		debugger.SetBreakpointCond(filePath, line1Based, "")
		if a.Debug != nil && a.Debug.Active && !a.Debug.Exited {
			_ = a.Debug.SyncBreakpoint(filePath, line1Based, a.Breakpoints[filePath][line1Based], "")
		}
		a.StatusMsg = fmt.Sprintf("Cleared condition on breakpoint at %s:%d", path.Base(filePath), line1Based)
		return
	}
	was, before := a.Breakpoints[filePath][line1Based], a.BreakpointConds[filePath][line1Based]
	a.Breakpoints[filePath][line1Based] = true
	a.BreakpointConds[filePath][line1Based] = cond
	if a.Debug == nil || !a.Debug.Active || a.Debug.Exited {
		debugger.SetBreakpointCond(filePath, line1Based, cond)
	} else {
		// The debugger that runs knows whether the condition makes sense where it is set.
		if err := a.Debug.SyncBreakpoint(filePath, line1Based, true, cond); err != nil {
			if a.BreakpointConds[filePath][line1Based] = before; before == "" {
				delete(a.BreakpointConds[filePath], line1Based)
			}
			if a.Breakpoints[filePath][line1Based] = was; !was {
				delete(a.Breakpoints[filePath], line1Based)
			}
			a.StatusMsg = fmt.Sprintf("Refused: condition `%s` at %s:%d: %v", cond, path.Base(filePath), line1Based, err)
			return
		}
	}
	a.StatusMsg = fmt.Sprintf("Set conditional breakpoint ◉ at %s:%d when `%s`", path.Base(filePath), line1Based, cond)
}

func isDebugAssignmentExpr(q string) (string, string, bool) {
	eq := strings.Index(q, "=")
	if eq <= 0 {
		return "", "", false
	}
	if eq+1 < len(q) && q[eq+1] == '=' {
		return "", "", false
	}
	prev := q[eq-1]
	if prev == '!' || prev == '<' || prev == '>' || prev == ':' {
		return "", "", false
	}
	lhs := strings.TrimSpace(q[:eq])
	rhs := strings.TrimSpace(q[eq+1:])
	if lhs == "" || rhs == "" || strings.ContainsAny(lhs, " \t()") {
		return "", "", false
	}
	return lhs, rhs, true
}

func (a *App) evaluateDebugModalQuery() {
	q := strings.TrimSpace(a.DebugEvalQuery)
	if q == "" {
		a.DebugEvalResult = "<type an expression or var = value>"
		a.DebugEvalType = ""
		return
	}
	if lhs, rhs, ok := isDebugAssignmentExpr(q); ok {
		a.DebugEvalResult = fmt.Sprintf("Press Enter to mutate `%s` := %s", lhs, rhs)
		a.DebugEvalType = "set-var"
		return
	}
	if a.Debug != nil {
		val, typ := a.Debug.EvaluateWatch(q)
		a.DebugEvalResult = val
		a.DebugEvalType = typ
		return
	}
	if doc := analysis.HoverSymbol(q, a.Index); doc != nil {
		a.DebugEvalResult = doc.Signature
		a.DebugEvalType = "static-type"
		return
	}
	a.DebugEvalResult = "<start debugger with Space d / :debug for live evaluation>"
	a.DebugEvalType = ""
}

func (a *App) handleDebugEvalKey(raw string) {
	switch raw {
	case "\x1b":
		a.Overlay = OverlayNone
	case "\r", "\n":
		if a.DebugEvalIsCond {
			a.Overlay = OverlayNone
			if buf := a.ActiveBuffer(); buf != nil {
				a.SetConditionalBreakpoint(buf.FilePath, a.DebugEvalCondLine, a.DebugEvalQuery)
			}
			return
		}
		if lhs, rhs, ok := isDebugAssignmentExpr(strings.TrimSpace(a.DebugEvalQuery)); ok && a.Debug != nil {
			msg := a.Debug.SetVariable(lhs, rhs)
			a.StatusMsg = msg
			val, typ := a.Debug.EvaluateWatch(lhs)
			a.DebugEvalResult = val
			a.DebugEvalType = typ
			return
		}
		a.evaluateDebugModalQuery()
	case "\x17": // Ctrl+W adds current expression to live debugger Watches!
		q := strings.TrimSpace(a.DebugEvalQuery)
		if q != "" && a.Debug != nil {
			a.AddWatch(q)
		}
	case "\x02": // Ctrl+B arms a break-on-change data watchpoint!
		q := strings.TrimSpace(a.DebugEvalQuery)
		if q != "" && a.Debug != nil {
			a.StatusMsg = a.Debug.AddWatchpoint(q)
		}
	case "\x7f", "\b":
		if len(a.DebugEvalQuery) > 0 {
			a.DebugEvalQuery = dropLastRune(a.DebugEvalQuery)
			if !a.DebugEvalIsCond {
				a.evaluateDebugModalQuery()
			}
		}
	default:
		if isTypedText(raw) {
			a.DebugEvalQuery += raw
			if !a.DebugEvalIsCond {
				a.evaluateDebugModalQuery()
			}
		}
	}
}

func (a *App) renderDebugEvalOverlay() string {
	w := minInt(76, a.Cols-6)
	h := 9
	x := (a.Cols - w) / 2
	y := maxInt(3, (a.Rows-h)/2)

	var out strings.Builder
	if a.DebugEvalIsCond {
		title := fmt.Sprintf(" Conditional Breakpoint · %s:%d ", path.Base(a.ActiveFile), a.DebugEvalCondLine)
		a.renderModal(&out, x, y, w, 6, title, func(innerW, innerH int) []string {
			return []string{
				ui.PromptInput("\x1b[38;5;214mCondition:\x1b[0m", a.DebugEvalQuery, "\x1b[48;5;214m"),
				ui.HorizontalRule(innerW, ""),
				" \x1b[38;5;245mExamples: i == 5 · err != nil (empty clears)\x1b[0m",
				" \x1b[38;5;245mEnter Save · Esc Cancel\x1b[0m",
			}
		})
		return out.String()
	}

	backend := "static"
	frameInfo := "no active session"
	if a.Debug != nil {
		backend = a.Debug.BackendName
		if fr := a.Debug.ActiveFrame(); fr != nil {
			frameInfo = "frame " + fr.Where()
		}
	}
	title := fmt.Sprintf(" Evaluate [%s · %s] ", backend, frameInfo)
	a.renderModal(&out, x, y, w, h, title, func(innerW, innerH int) []string {
		typeTag := ""
		if a.DebugEvalType != "" {
			typeTag = fmt.Sprintf(" \x1b[38;5;141m(%s)\x1b[0m", a.DebugEvalType)
		}
		var scopeVars []string
		if a.Debug != nil {
			if fr := a.Debug.ActiveFrame(); fr != nil {
				for _, v := range fr.Vars {
					scopeVars = append(scopeVars, fmt.Sprintf("%s=%s", v.Name, v.Value))
					if len(scopeVars) >= 5 {
						break
					}
				}
			}
		}
		scopeLine := " \x1b[38;5;244mVars: (none)\x1b[0m"
		if len(scopeVars) > 0 {
			scopeLine = " \x1b[38;5;244mVars:\x1b[0m \x1b[38;5;250m" + strings.Join(scopeVars, " · ") + "\x1b[0m"
		}
		return []string{
			ui.PromptInput("\x1b[38;5;81mExpr >\x1b[0m", a.DebugEvalQuery, "\x1b[48;5;81m"),
			ui.HorizontalRule(innerW, ""),
			fmt.Sprintf(" \x1b[38;5;114mResult:\x1b[0m \x1b[1;38;5;226m%s\x1b[0m%s", a.DebugEvalResult, typeTag),
			"",
			scopeLine,
			ui.HorizontalRule(innerW, ""),
			" \x1b[38;5;245mEnter Eval/SetVar (x = 42) · Ctrl+W Watch · Ctrl+B Watchpoint · Esc Close\x1b[0m",
		}
	})
	return out.String()
}

// inlineDebugVarsSuffix returns JetBrains-style inline virtual variable annotations (`  // x = 42, y = 10`)
// for source lines in the active debugger frame.
func (a *App) inlineDebugVarsSuffix(filePath string, lineNum int, lineText string) string {
	if a.Debug == nil || !a.Debug.Active || a.Debug.Exited {
		return ""
	}
	fr := a.Debug.ActiveFrame()
	if fr == nil || len(fr.Vars) == 0 {
		return ""
	}
	if fr.FilePath != filePath && path.Base(fr.FilePath) != path.Base(filePath) {
		return ""
	}
	if lineNum < fr.Line-12 || lineNum > fr.Line+4 {
		return ""
	}
	trimmed := strings.TrimSpace(lineText)
	if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "/*") {
		return ""
	}
	var pairs []string
	for _, v := range fr.Vars {
		if v.Name == "" || len(v.Value) > 36 {
			continue
		}
		if containsIdentifierToken(lineText, v.Name) {
			if v.Changed {
				pairs = append(pairs, fmt.Sprintf("\x1b[1;38;5;220m★ %s = %s\x1b[38;5;243m", v.Name, v.Value))
			} else {
				pairs = append(pairs, fmt.Sprintf("%s = %s", v.Name, v.Value))
			}
			if len(pairs) >= 3 {
				break
			}
		}
	}
	if len(pairs) == 0 {
		return ""
	}
	return "  \x1b[38;5;243m// " + strings.Join(pairs, " · ") + "\x1b[0m"
}

func containsIdentifierToken(line, ident string) bool {
	if ident == "" {
		return false
	}
	idx := 0
	for {
		pos := strings.Index(line[idx:], ident)
		if pos < 0 {
			return false
		}
		abs := idx + pos
		end := abs + len(ident)
		leftOK := abs == 0 || !isIdentCharLocal(line[abs-1])
		rightOK := end == len(line) || !isIdentCharLocal(line[end])
		if leftOK && rightOK {
			return true
		}
		idx = abs + 1
	}
}

func isIdentCharLocal(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// inlineGitBlameSuffix returns an inline blame annotation when `:blame` is toggled on.
func (a *App) inlineGitBlameSuffix(filePath string, lineNum int) string {
	if !a.ShowGitBlame || a.GitBlame == nil {
		return ""
	}
	m := a.GitBlame[filePath]
	if m == nil {
		return ""
	}
	entry, ok := m[lineNum]
	if !ok || entry.Hash == "" {
		return ""
	}
	sum := entry.Summary
	if len(sum) > 28 {
		sum = sum[:25] + "..."
	}
	return fmt.Sprintf("  \x1b[38;5;240m── %s · %s · %s (%s)\x1b[0m", entry.Author, entry.Date, entry.Hash, sum)
}

// ============================================================================
// 6. SCRATCH FILES (:scratch / Space N), NATIVE .HTTP CLIENT (:http) & TODO / BOOKMARKS
// ============================================================================

// OpenScratchFile creates or opens a persistent runnable scratch file in ~/.config/charm-ide/scratches/
// without polluting the project repository.
func (a *App) OpenScratchFile(kind string) {
	selected := ""
	if buf := a.ActiveBuffer(); buf != nil {
		if start, end, hasSel := a.selected(buf); hasSel {
			selected = textBetween(buf, start, end)
			a.clearVisualSelection(buf)
		}
		if strings.TrimSpace(kind) == "" {
			if analysis.IsHTTPFile(buf.FilePath) {
				kind = "http"
			} else {
				switch analysis.DetectLang(buf.FilePath) {
				case analysis.LangC:
					kind = "c"
				case analysis.LangPython:
					kind = "py"
				case analysis.LangASM:
					kind = "asm"
				default:
					kind = "go"
				}
			}
		}
	}
	fp, err := analysis.CreateOrOpenScratchFile(kind, selected)
	if err != nil {
		a.StatusMsg = "Scratch file error: " + err.Error()
		return
	}
	rawBytes, rerr := os.ReadFile(fp)
	if rerr != nil {
		a.StatusMsg = "Scratch read error: " + rerr.Error()
		return
	}
	content := string(rawBytes)
	if buf := a.Buffers[fp]; buf != nil {
		buf.ReplaceAll(content)
		buf.MarkSaved()
	} else {
		a.Buffers[fp] = editor.NewBuffer(fp, content)
	}
	a.rememberDisk(fp)
	a.OpenFile(fp)
	a.StatusMsg = fmt.Sprintf("Opened Scratch File %s (outside git repo — press Space r or :run to execute!)", path.Base(fp))
}

// RunHTTPRequestAtCursor executes the HTTP request block at or around the cursor in a .http / .rest file
// using Go's native net/http client and prints the response in the Output drawer.
func (a *App) RunHTTPRequestAtCursor(targetName string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	line1Based := buf.Cursor.Line + 1
	if strings.HasPrefix(targetName, "HTTP:") {
		reqs := analysis.ParseHTTPFile(buf.Content())
		for _, r := range reqs {
			if fmt.Sprintf("HTTP:%d", r.StartLine) == targetName {
				line1Based = r.StartLine
				break
			}
		}
	}
	filePath := buf.FilePath
	content := buf.Content()
	a.BottomVisible = true
	a.BottomTab = "output"
	a.OutputLines = []string{fmt.Sprintf("🌐 HTTP Client · %s:%d", path.Base(filePath), line1Based), "  Sending HTTP request in background…"}
	a.startBgJob("http", "HTTP "+path.Base(filePath), "output", func(_ context.Context) func() {
		outLines, summary := analysis.ExecuteHTTPRequestAt(content, line1Based)
		return func() {
			a.OutputLines = append([]string{fmt.Sprintf("🌐 HTTP Client · %s:%d", path.Base(filePath), line1Based)}, outLines...)
			a.BottomVisible = true
			a.BottomTab = "output"
			a.StatusMsg = summary
		}
	})
}

// ToggleBookmark toggles a persistent bookmark on the current cursor line (bound to `mm` or `:bookmark [label]`).
func (a *App) ToggleBookmark(label string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	if len(a.Bookmarks) == 0 {
		a.Bookmarks = analysis.LoadBookmarks()
	}
	lineNum := buf.Cursor.Line + 1
	label = strings.TrimSpace(label)

	for i, bm := range a.Bookmarks {
		if bm.FilePath == buf.FilePath && bm.Line == lineNum {
			if label != "" {
				a.Bookmarks[i].Mnemonic = label
				_ = analysis.SaveBookmarks(a.Bookmarks)
				a.StatusMsg = fmt.Sprintf("Updated bookmark ◆ at %s:%d (%s)", path.Base(buf.FilePath), lineNum, label)
				return
			}
			a.Bookmarks = append(a.Bookmarks[:i], a.Bookmarks[i+1:]...)
			_ = analysis.SaveBookmarks(a.Bookmarks)
			a.StatusMsg = fmt.Sprintf("Removed bookmark at %s:%d", path.Base(buf.FilePath), lineNum)
			return
		}
	}

	preview := ""
	if buf.Cursor.Line >= 0 && buf.Cursor.Line < len(buf.Lines) {
		preview = strings.TrimSpace(buf.Lines[buf.Cursor.Line])
		if len(preview) > 56 {
			preview = preview[:53] + "..."
		}
	}
	a.Bookmarks = append(a.Bookmarks, analysis.Bookmark{
		FilePath: buf.FilePath,
		Line:     lineNum,
		Mnemonic: label,
		Preview:  preview,
	})
	sort.Slice(a.Bookmarks, func(i, j int) bool {
		if a.Bookmarks[i].FilePath != a.Bookmarks[j].FilePath {
			return a.Bookmarks[i].FilePath < a.Bookmarks[j].FilePath
		}
		return a.Bookmarks[i].Line < a.Bookmarks[j].Line
	})
	_ = analysis.SaveBookmarks(a.Bookmarks)
	a.StatusMsg = fmt.Sprintf("Added bookmark ◆ at %s:%d (Space M or :bookmarks to view all)", path.Base(buf.FilePath), lineNum)
}

func (a *App) hasBookmarkAt(filePath string, line1Based int) bool {
	for _, bm := range a.Bookmarks {
		if bm.FilePath == filePath && bm.Line == line1Based {
			return true
		}
	}
	return false
}

// OpenBookmarksOverlay opens the interactive Bookmarks & TODOs modal focused on Bookmarks (:bookmarks / Space M).
func (a *App) OpenBookmarksOverlay() {
	if len(a.Bookmarks) == 0 {
		a.Bookmarks = analysis.LoadBookmarks()
	}
	a.TodoItems = analysis.ScanWorkspaceTodos(a.FS, a.ProjectRoot, a.liveBufferContentsMap())
	a.TodosShowBookmarks = true
	a.OverlayIdx = 0
	a.Overlay = OverlayTodosBookmarks
	a.StatusMsg = fmt.Sprintf("Bookmarks (%d) & TODOs (%d) — Tab switch · j/k move · d delete bookmark · Enter jump", len(a.Bookmarks), len(a.TodoItems))
}

// OpenTodosOverlay opens the interactive Bookmarks & TODOs modal focused on workspace TODO/FIXME items (:todo / :todos).
func (a *App) OpenTodosOverlay() {
	if len(a.Bookmarks) == 0 {
		a.Bookmarks = analysis.LoadBookmarks()
	}
	a.TodoItems = analysis.ScanWorkspaceTodos(a.FS, a.ProjectRoot, a.liveBufferContentsMap())
	a.TodosShowBookmarks = false
	a.OverlayIdx = 0
	a.Overlay = OverlayTodosBookmarks
	a.StatusMsg = fmt.Sprintf("Workspace TODOs (%d) & Bookmarks (%d) — Tab switch · j/k move · Enter jump", len(a.TodoItems), len(a.Bookmarks))
}

func (a *App) handleTodosBookmarksKey(raw string) {
	count := len(a.TodoItems)
	if a.TodosShowBookmarks {
		count = len(a.Bookmarks)
	}
	switch raw {
	case "q", "\x1b":
		a.Overlay = OverlayNone
	case "\t":
		a.TodosShowBookmarks = !a.TodosShowBookmarks
		a.OverlayIdx = 0
	case "j", "\x1b[B":
		if a.OverlayIdx < count-1 {
			a.OverlayIdx++
		}
	case "k", "\x1b[A":
		if a.OverlayIdx > 0 {
			a.OverlayIdx--
		}
	case "d", "x":
		if a.TodosShowBookmarks && a.OverlayIdx >= 0 && a.OverlayIdx < len(a.Bookmarks) {
			removed := a.Bookmarks[a.OverlayIdx]
			a.Bookmarks = append(a.Bookmarks[:a.OverlayIdx], a.Bookmarks[a.OverlayIdx+1:]...)
			_ = analysis.SaveBookmarks(a.Bookmarks)
			if a.OverlayIdx >= len(a.Bookmarks) && a.OverlayIdx > 0 {
				a.OverlayIdx--
			}
			a.StatusMsg = fmt.Sprintf("Deleted bookmark at %s:%d", path.Base(removed.FilePath), removed.Line)
		}
	case "\r", "\n":
		if a.TodosShowBookmarks {
			if a.OverlayIdx >= 0 && a.OverlayIdx < len(a.Bookmarks) {
				bm := a.Bookmarks[a.OverlayIdx]
				a.Overlay = OverlayNone
				a.OpenFile(bm.FilePath)
				if buf := a.ActiveBuffer(); buf != nil {
					buf.Cursor = editor.Pos{Line: maxInt(0, bm.Line-1), Col: buf.FirstNonBlank(maxInt(0, bm.Line-1))}
					buf.Clamp()
					buf.EnsureVisible(a.editorViewportHeight())
					a.syncActiveWindowFromBuffer()
				}
				a.StatusMsg = fmt.Sprintf("Jumped to bookmark ◆ %s:%d", path.Base(bm.FilePath), bm.Line)
			}
		} else {
			if a.OverlayIdx >= 0 && a.OverlayIdx < len(a.TodoItems) {
				td := a.TodoItems[a.OverlayIdx]
				a.Overlay = OverlayNone
				a.OpenFile(td.FilePath)
				if buf := a.ActiveBuffer(); buf != nil {
					buf.Cursor = editor.Pos{Line: maxInt(0, td.Line-1), Col: maxInt(0, td.Col-1)}
					buf.Clamp()
					buf.EnsureVisible(a.editorViewportHeight())
					a.syncActiveWindowFromBuffer()
				}
				a.StatusMsg = fmt.Sprintf("Jumped to [%s] %s:%d", td.Tag, path.Base(td.FilePath), td.Line)
			}
		}
	}
}

func (a *App) renderTodosBookmarksOverlay() string {
	w := minInt(86, a.Cols-6)
	h := minInt(18, maxInt(10, a.Rows-6))
	x := (a.Cols - w) / 2
	y := maxInt(2, (a.Rows-h)/2)

	todoLbl := fmt.Sprintf("Workspace TODOs (%d)", len(a.TodoItems))
	bmLbl := fmt.Sprintf("◆ Bookmarks (%d)", len(a.Bookmarks))
	tabBar := ui.Badge(todoLbl, ui.VariantPrimary) + "  \x1b[38;5;245m " + bmLbl + " \x1b[0m"
	if a.TodosShowBookmarks {
		tabBar = "\x1b[38;5;245m " + todoLbl + " \x1b[0m  " + ui.Badge(bmLbl, ui.VariantPrimary)
	}

	var out strings.Builder
	a.renderModal(&out, x, y, w, h, " TODOs & Bookmarks ", func(innerW, innerH int) []string {
		rows := []string{
			" " + tabBar,
			ui.HorizontalRule(innerW, ""),
		}
		maxList := maxInt(1, innerH-4)
		if a.TodosShowBookmarks {
			if len(a.Bookmarks) == 0 {
				rows = append(rows, " \x1b[38;5;244mNo bookmarks yet — press `mm` or run `:bookmark [note]` on any line.\x1b[0m")
			} else {
				start := 0
				if a.OverlayIdx >= maxList {
					start = a.OverlayIdx - maxList + 1
				}
				for i := start; i < len(a.Bookmarks) && len(rows) < innerH-2; i++ {
					bm := a.Bookmarks[i]
					rel := strings.TrimPrefix(bm.FilePath, a.ProjectRoot+"/")
					note := ""
					if bm.Mnemonic != "" {
						note = "[" + bm.Mnemonic + "] "
					}
					styled := fmt.Sprintf(" \x1b[1;38;5;220m◆\x1b[0m \x1b[1;38;5;81m%-24s\x1b[0m \x1b[38;5;214m%s\x1b[0m\x1b[38;5;245m%s\x1b[0m",
						fmt.Sprintf("%s:%d", rel, bm.Line), note, bm.Preview)
					plain := fmt.Sprintf(" ◆ %-24s %s%s", fmt.Sprintf("%s:%d", rel, bm.Line), note, bm.Preview)
					rows = append(rows, ui.ListRow(styled, plain, innerW, i == a.OverlayIdx, false, false, ""))
				}
			}
		} else {
			if len(a.TodoItems) == 0 {
				rows = append(rows, " \x1b[38;5;114m✓ Zero TODO/FIXME items across workspace files.\x1b[0m")
			} else {
				start := 0
				if a.OverlayIdx >= maxList {
					start = a.OverlayIdx - maxList + 1
				}
				for i := start; i < len(a.TodoItems) && len(rows) < innerH-2; i++ {
					td := a.TodoItems[i]
					rel := strings.TrimPrefix(td.FilePath, a.ProjectRoot+"/")
					tagColor := "\x1b[1;38;5;214m"
					if td.Tag == "FIXME" || td.Tag == "BUG" {
						tagColor = "\x1b[1;38;5;196m"
					}
					styled := fmt.Sprintf(" %s[%-5s]\x1b[0m \x1b[38;5;81m%-22s\x1b[0m \x1b[38;5;252m%s\x1b[0m",
						tagColor, td.Tag, fmt.Sprintf("%s:%d", rel, td.Line), td.Text)
					plain := fmt.Sprintf(" [%-5s] %-22s %s", td.Tag, fmt.Sprintf("%s:%d", rel, td.Line), td.Text)
					rows = append(rows, ui.ListRow(styled, plain, innerW, i == a.OverlayIdx, false, false, ""))
				}
			}
		}
		for len(rows) < innerH-2 {
			rows = append(rows, "")
		}
		rows = append(rows, ui.HorizontalRule(innerW, ""))
		rows = append(rows, " \x1b[38;5;245mj/k Move · Tab Switch · d Delete · Enter Jump · Esc Close\x1b[0m")
		return rows
	})
	return out.String()
}
