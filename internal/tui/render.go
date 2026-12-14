package tui

import (
	"charm-ide/internal/analysis"
	"charm-ide/internal/editor"
	"charm-ide/internal/fuzzy"
	"charm-ide/internal/testrunner"
	"charm-ide/internal/ui"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func (a *App) editorViewportHeight() int {
	if a.ZenMode {
		if a.Layout.EditorRect.H < 1 {
			return 1
		}
		return a.Layout.EditorRect.H
	}
	if win := a.activeWindow(); win != nil && win.Rect.H > 2 {
		return win.Rect.H - 2
	}
	h := a.Layout.EditorRect.H - 2
	if h < 1 {
		return 1
	}
	return h
}

func (a *App) composeTiledCanvas() *ui.Canvas {
	a.syncWMLayout()
	if a.canvas == nil {
		a.canvas = ui.NewCanvas(a.Cols, a.Rows)
	} else {
		a.canvas.Reset(a.Cols, a.Rows)
	}
	canvas := a.canvas

	// 1. Top Header Bar (Row 0)
	canvas.BlitRow(0, 0, a.Cols, a.renderHeaderBar(), "")

	// 2. Tabbed / Stacked container header decorations
	for _, dc := range a.WM.DecoratedContainers() {
		ui.RenderContainerDeco(canvas, dc, a.WM.Focused(), a.addHitbox)
	}

	// 3. Paint all visible tiled panes, then floating panes on top in strict z-order
	a.syncActiveWindowFromBuffer()
	totalWins := a.WindowCount()
	shown := a.WM.Shown()
	if len(shown) == 0 {
		bodyArea := a.workspaceArea()
		a.renderEmptyWorkspace(canvas, bodyArea)
	}
	for _, node := range shown {
		if !node.Leaf() || node.WinRect.W <= 0 || node.WinRect.H <= 0 {
			continue
		}
		isFloat := a.WM.IsFloating(node)
		bg := ""
		if isFloat {
			if a.wmFloatHitboxStart < 0 {
				a.wmFloatHitboxStart = len(a.Hitboxes)
			}
			bg = "\x1b[48;5;234m"
			canvas.FillRect(node.WinRect, bg)
		}
		var lines []string
		switch node.Pane.Kind {
		case "sidebar":
			lines = a.renderSidebar(node.WinRect)
		case "bottom":
			lines = a.renderBottomPanel(node.WinRect)
		case "tasks":
			lines = a.renderTasksPane(node.WinRect)
		case "editor":
			if win := a.findWindowByPaneID(node.Pane.ID); win != nil {
				win.Rect = node.WinRect
				winIdx := a.windowDisplayIndex(win.ID)
				lines = a.renderWindowPane(win, winIdx, totalWins)
			}
		}
		canvas.Blit(node.WinRect, lines, bg)
		if isFloat && node.WinRect.W >= 6 && node.WinRect.H >= 4 {
			// Subtle mouse resize grip in bottom-right corner of floating windows
			canvas.BlitRow(node.WinRect.X+node.WinRect.W-1, node.WinRect.Y+node.WinRect.H-1, 1, "\x1b[38;5;81m◢\x1b[0m", bg)
		}
	}

	// 4. Bottom Status Bar
	canvas.BlitRow(0, a.Rows-1, a.Cols, a.renderStatusBar(), "")

	// 5. The signature of the call being typed, next to the cursor
	if sig := a.signatureTip(); sig != nil {
		if x, y, w, ok := a.signatureTipPlacement(sig); ok {
			canvas.BlitRow(x, y, w, renderSignatureTip(sig, w), "")
		}
	}
	return canvas
}

// RenderFrame renders the full-viewport CharmIDE TUI into an ANSI frame string.
func (a *App) RenderFrame() string {
	a.keepFolds()
	a.keepBreakpoints()
	a.Hitboxes = a.Hitboxes[:0]
	a.hidePanes()
	a.wmFloatHitboxStart = -1

	var out strings.Builder
	if a.ZenMode {
		a.Layout = ComputeZenLayout(a.Cols, a.Rows)
		rows := make([]string, a.Rows)
		for i := range rows {
			rows[i] = strings.Repeat(" ", a.Cols)
		}
		rows[0] = a.renderZenHeader()
		zenRows := a.renderZenEditor(a.Layout.EditorRect)
		leftPad := strings.Repeat(" ", maxInt(0, a.Layout.EditorRect.X))
		for i := 0; i < len(zenRows) && a.Layout.EditorRect.Y+i < a.Rows-1; i++ {
			rows[a.Layout.EditorRect.Y+i] = leftPad + zenRows[i]
		}
		rows[a.Rows-1] = a.renderZenStatusBar()
		zenTip := ""
		if sig := a.signatureTip(); sig != nil {
			if x, y, w, ok := a.signatureTipPlacement(sig); ok {
				zenTip = fmt.Sprintf("\x1b[%d;%dH%s", y+1, x+1, renderSignatureTip(sig, w))
			}
		}

		for i, line := range rows {
			out.WriteString(fmt.Sprintf("\x1b[%d;1H", i+1))
			if i == len(rows)-1 {
				out.WriteString(FitANSI(line, maxInt(1, a.Cols-1)))
			} else {
				out.WriteString(FitANSI(line, a.Cols))
			}
		}
		out.WriteString(zenTip)
	} else {
		out.WriteString(a.composeTiledCanvas().RenderANSI())
	}

	// 5. Transient Overlays (Command Menu, Pickers, Settings, Vimperator Hints) drawn cleanly on top
	if a.Overlay != OverlayNone {
		out.WriteString(a.renderOverlay())
	} else if a.gitPromptWindowed() {
		out.WriteString(a.renderGitPromptWindow())
	} else if a.HelixLeader != "" {
		out.WriteString(a.renderHelixHintWindow())
	} else if a.Vim != nil && a.Vim.PendingReg {
		out.WriteString(a.renderVimRegisterHintWindow())
	}

	return out.String()
}

// Render writes the rendered frame through OutputCallbacks.Write wrapped in DEC Synchronized Output
// so rapid async progress ticks never tear or flicker.
// In standard tiled view without overlays, it emits only changed rows via framebuffer diffing.
func (a *App) Render() {
	a.keepFolds()
	a.keepBreakpoints()
	hasOverlay := a.Overlay != OverlayNone || a.HelixLeader != "" || (a.Vim != nil && a.Vim.PendingReg) || a.gitPromptWindowed()
	if !a.ZenMode && !hasOverlay {
		a.Hitboxes = a.Hitboxes[:0]
		a.hidePanes()
		a.wmFloatHitboxStart = -1
		cur := a.composeTiledCanvas()

		// The Git panel may have been drawn narrower than it was, and have no room for its
		// prompt any more: the frame is then drawn again below, with the prompt in a window.
		if !a.gitPromptWindowed() {
			var payload string
			if !a.prevHadOverlay && a.prevCanvasValid && a.prevCanvas != nil && a.prevCanvas.Cols == a.Cols && a.prevCanvas.Rows == a.Rows {
				payload = cur.RenderDiffANSI(a.prevCanvas)
			} else {
				payload = cur.RenderANSI()
			}
			a.prevHadOverlay = false
			if a.prevCanvas == nil {
				a.prevCanvas = ui.NewCanvas(a.Cols, a.Rows)
			}
			a.canvas, a.prevCanvas = a.prevCanvas, a.canvas
			a.prevCanvasValid = true
			if payload != "" {
				a.write("\x1b[?2026h" + payload + "\x1b[?2026l")
			}
			return
		}
		hasOverlay = true
	}

	a.prevCanvasValid = false
	a.prevHadOverlay = hasOverlay
	a.write("\x1b[?2026h" + a.RenderFrame() + "\x1b[?2026l")
}

func (a *App) renderHeaderBar() string {
	var b strings.Builder
	col := 0
	writeSeg := func(styled string, kind, payload string) {
		w := VisibleWidth(styled)
		if kind != "" {
			a.addHitbox(0, col, col+w-1, kind, payload, 0)
		}
		b.WriteString(styled)
		col += w
	}

	th := currentTheme()
	writeSeg(th.BrandBadge+" ◆ \x1b[0m ", "", "")
	a.workspaceChips(writeSeg)

	// Compute right-aligned quick action buttons FIRST so numbered tabs fit cleanly
	type btn struct {
		label   string
		kind    string
		payload string
	}
	buttons := []btn{
		{ui.Badge("▶ Run", ui.VariantSuccess), "btn-run", ""},
		{ui.Badge("◆ Debug", ui.VariantInfo), "btn-debug", ""},
		{"\x1b[48;5;237;38;5;114m Zen \x1b[0m", "btn-zen", ""},
		{"\x1b[48;5;237;38;5;220m ⚙ Cfg \x1b[0m", "btn-settings", ""},
		{"\x1b[1;48;5;135;38;5;231m : Cmd \x1b[0m", "btn-cmd", ""},
	}
	rightWidth := 0
	for _, bt := range buttons {
		rightWidth += VisibleWidth(bt.label) + 1
	}

	// Numbered open file tabs (1:main.go, 2:calculator.go...) via unified scrollable ui.RenderTabBar
	maxTabsCol := a.Cols - rightWidth - 2
	tabItems := make([]ui.TabItem, 0, len(a.OpenTabs))
	for idx, fp := range a.OpenTabs {
		name := fmt.Sprintf("%d:%s", idx+1, path.Base(fp))
		if buf, ok := a.Buffers[fp]; ok && buf.Dirty {
			name += "●"
		}
		_, hinted := a.uiHintFor("tab", fp)
		tabItems = append(tabItems, ui.TabItem{
			ID:          fp,
			Label:       name,
			Kind:        "tab",
			Active:      fp == a.ActiveFile,
			Focused:     a.Focus == "editor",
			Hinted:      hinted,
			ActiveStyle: th.TabActive,
			IdleStyle:   th.TabInactive,
		})
	}
	if tabStr, nextCol := ui.RenderTabBar(0, col, maxTabsCol, tabItems, " ", a.addHitbox); tabStr != "" {
		b.WriteString(tabStr)
		col = nextCol
	}

	pad := a.Cols - col - rightWidth
	if pad > 0 {
		b.WriteString(strings.Repeat(" ", pad))
		col += pad
	}
	for _, bt := range buttons {
		if col+VisibleWidth(bt.label) <= a.Cols {
			writeSeg(bt.label, bt.kind, bt.payload)
			b.WriteString(" ")
			col++
		}
	}
	return FitANSI(b.String(), a.Cols)
}

func (a *App) renderSidebar(r Rect) []string {
	if a.SidebarTab == "git" {
		return a.renderGitSidebar(r)
	}
	th := currentTheme()
	border := th.BorderInactive
	if a.Focus == "explorer" || a.Focus == "outline" {
		if a.isWindowMode() {
			border = "\x1b[38;5;81m"
		} else {
			border = th.BorderActive
		}
	}
	title := a.renderSidebarHeaderTabs(r, "project")
	rightCtrl := a.windowRightControls("explorer", "explorer", "wm-close", "sidebar", r.Y, r.X, r.W)
	lines := make([]string, r.H)
	lines[0] = ui.BoxTopWithRight(title, rightCtrl, r.W, border)

	fileSlots, outlineSlots := a.sidebarSlotCounts(r)
	rows := a.explorerRows()
	if len(rows) > 0 {
		a.ExplorerIdx = clampInt(a.ExplorerIdx, 0, len(rows)-1)
		maxScroll := maxInt(0, len(rows)-maxInt(1, fileSlots))
		a.ExplorerScroll = clampInt(a.ExplorerScroll, 0, maxScroll)
	} else {
		a.ExplorerScroll = 0
	}

	row := 1
	for slot := 0; slot < fileSlots && row < r.H-1; slot++ {
		i := a.ExplorerScroll + slot
		if i < len(rows) {
			tr := rows[i]
			kind := "explorer"
			icon := "  "
			name := tr.name
			// A row is moved in by its depth, but not so far that no room is left for its name.
			indent := minInt(2*tr.depth, maxInt(0, r.W-5-12))
			room := r.W - 5 - indent
			styled := name
			switch {
			case tr.dir:
				kind = "explorer-dir"
				icon = "\x1b[38;5;81m▸\x1b[0m "
				if tr.open {
					icon = "\x1b[38;5;81m▾\x1b[0m "
				}
				name = tailOfPath(name, room-1) + "/"
				styled = "\x1b[38;5;110m" + name + "\x1b[0m"
				if count := strconv.Itoa(tr.count); !tr.open && VisibleWidth(name)+2+len(count) <= room {
					styled += "  \x1b[38;5;240m" + count + "\x1b[0m" // how many files a closed folder holds
					name += "  " + count
				}
			case strings.HasSuffix(tr.path, "_test.go"):
				icon = "\x1b[38;5;214m★\x1b[0m "
			case strings.HasSuffix(tr.path, "main.go"):
				icon = "\x1b[38;5;114m▶\x1b[0m "
			}
			if !tr.dir {
				name = tailOfPath(name, room)
				styled = name
			}
			pad := strings.Repeat(" ", indent)
			hintLbl, hinted := a.uiHintFor(kind, tr.path)
			hintBadge := ""
			if hinted {
				hintBadge = a.formatHintBadge(hintLbl, false)
			}
			focused := a.Focus == "explorer" && i == a.ExplorerIdx
			selected := focused || tr.path == a.ActiveFile
			plain := pad + name
			if !hinted {
				plain = " " + pad + ui.StripANSI(icon) + name // a chosen row keeps its mark and its place
			}
			label := ui.ListRow(" "+pad+icon+styled, plain, r.W-2, selected, focused, hinted, hintBadge)
			a.addHitbox(r.Y+row, r.X+1, r.X+r.W-2, kind, tr.path, 0)
			lines[row] = ui.BoxRow(label, r.W, border)
		} else {
			lines[row] = ui.BoxRow("", r.W, border)
		}
		row++
	}

	// AST Symbol Outline section via ui.RenderSectionHeader + ui.ListRow
	if outlineSlots > 0 && row < r.H-1 {
		syms := a.activeOutlineSymbols()
		if len(syms) > 0 {
			a.OutlineIdx = clampInt(a.OutlineIdx, 0, len(syms)-1)
			maxOutScroll := maxInt(0, len(syms)-maxInt(1, outlineSlots))
			a.OutlineScroll = clampInt(a.OutlineScroll, 0, maxOutScroll)
		} else {
			a.OutlineScroll = 0
		}
		outHintBadge := ""
		if hintLbl, ok := a.uiHintFor("panel-focus", "outline"); ok {
			outHintBadge = a.formatHintBadge(hintLbl, false)
		}
		lines[row] = ui.RenderSectionHeader(r, row, border, ui.SectionHeaderSpec{
			Title:     "OUTLINE",
			Count:     len(syms),
			ShowCount: true,
			Expanded:  true,
			Focused:   a.Focus == "outline",
			Kind:      "panel-focus",
			Payload:   "outline",
			HintBadge: outHintBadge,
		}, a.addHitbox)
		row++
		for slot := 0; row < r.H-1; slot++ {
			i := a.OutlineScroll + slot
			if i < len(syms) {
				s := syms[i]
				badge := outlineBadge(s.Kind)
				hintLbl, hinted := a.uiHintFor("outline", s.Name)
				hintBadge := ""
				if hinted {
					hintBadge = a.formatHintBadge(hintLbl, false)
				}
				styled := fmt.Sprintf(" %s %s \x1b[38;5;243m:%d\x1b[0m", badge, s.Name, s.Line)
				plain := fmt.Sprintf("%s :%d", s.Name, s.Line)
				if !hinted {
					plain = fmt.Sprintf(" %s %s :%d", badge, s.Name, s.Line)
				}
				entry := ui.ListRow(styled, plain, r.W-2, a.Focus == "outline" && i == a.OutlineIdx, true, hinted, hintBadge)
				a.addHitbox(r.Y+row, r.X+1, r.X+r.W-2, "outline", s.Name, s.Line)
				lines[row] = ui.BoxRow(entry, r.W, border)
			} else {
				lines[row] = ui.BoxRow("", r.W, border)
			}
			row++
		}
	}

	symCount := 0
	if a.Index != nil {
		symCount = len(a.Index.Symbols)
	}
	footer := fmt.Sprintf(" \x1b[38;5;245m%d files · %d syms\x1b[0m ", len(a.Files), symCount)
	if a.Focus == "explorer" && len(rows) > 0 {
		footer = fmt.Sprintf(" \x1b[38;5;141m%d/%d\x1b[38;5;245m · j/k · h/l fold\x1b[0m ", a.ExplorerIdx+1, len(rows))
	}
	lines[r.H-1] = ui.BoxBottom(footer, r.W, border)
	return lines
}

// tailOfPath shortens a path that is wider than width from its head, a directory at a time: the
// name of the file is what tells the rows of a narrow panel apart, and the end of a path is cut
// only if the name alone does not fit.
func tailOfPath(rel string, width int) string {
	if VisibleWidth(rel) <= width {
		return rel
	}
	rest := rel
	for {
		i := strings.IndexByte(rest, '/')
		if i < 0 {
			return rest
		}
		rest = rest[i+1:]
		if short := "…/" + rest; VisibleWidth(short) <= width {
			return short
		}
	}
}

// outlineBadge is the letter that says what a symbol of the outline is.
func outlineBadge(kind analysis.SymbolKind) string {
	letter, color := "f", "117"
	switch kind {
	case analysis.SymMethod:
		letter, color = "M", "141"
	case analysis.SymStruct, analysis.SymClass:
		letter, color = "S", "222"
	case analysis.SymInterface:
		letter, color = "I", "81"
	case analysis.SymType:
		letter, color = "T", "81"
	case analysis.SymConst:
		letter, color = "c", "214"
	case analysis.SymVar:
		letter, color = "v", "250"
	case analysis.SymField:
		letter, color = "·", "245"
	case analysis.SymMacro:
		letter, color = "#", "209"
	case analysis.SymLabel:
		letter, color = "l", "250"
	}
	return "\x1b[38;5;" + color + "m" + letter + "\x1b[0m"
}

// --- Distraction-Free Zen Mode Renderer ---

func (a *App) renderZenHeader() string {
	ed := a.Layout.EditorRect
	leftPad := strings.Repeat(" ", maxInt(0, ed.X))
	rel := "No file"
	dirty := ""
	if buf := a.ActiveBuffer(); buf != nil {
		rel = strings.TrimPrefix(buf.FilePath, a.ProjectRoot+"/")
		if buf.Dirty {
			dirty = " \x1b[38;5;214m●\x1b[0m"
		}
	}
	tabInfo := ""
	if len(a.OpenTabs) > 1 {
		tabInfo = fmt.Sprintf("  \x1b[38;5;240m[%d/%d]\x1b[0m", a.ActiveTabIndex()+1, len(a.OpenTabs))
	}
	left := fmt.Sprintf(" \x1b[38;5;246m%s\x1b[0m%s%s", rel, dirty, tabInfo)
	exitBtn := "\x1b[38;5;242m Exit Zen (:zen) \x1b[0m"
	gap := ed.W - VisibleWidth(left) - VisibleWidth(exitBtn)
	if gap < 1 {
		gap = 1
	}
	exitCol := ed.X + VisibleWidth(left) + gap
	a.addHitbox(0, exitCol, exitCol+VisibleWidth(exitBtn)-1, "btn-zen", "", 0)
	return FitANSI(leftPad+left+strings.Repeat(" ", gap)+exitBtn, a.Cols)
}

// blockSelection returns the bytes of a line that a block of Visual Block mode selects, as the
// selection of the line to draw: -1 and -1 for a line that has nothing in it.
func blockSelection(b editor.Block, line string, lineIdx int) (start, end int) {
	if lineIdx < b.Top || lineIdx > b.Bottom {
		return -1, -1
	}
	if start, end = b.Span(line); end <= start {
		return -1, -1
	}
	return start, end
}

func (a *App) renderZenEditor(r Rect) []string {
	buf := a.ActiveBuffer()
	lines := make([]string, r.H)
	var selStartPos, selEndPos editor.Pos
	hasSel := false
	targetByLine := make(map[int]analysis.RunTarget)
	zenDiags := make(map[int][]analysis.Diagnostic)
	scrollLeft := 0
	var block editor.Block
	hasBlock := false
	if buf != nil {
		selStartPos, selEndPos, hasSel = buf.SelectionBounds()
		if block, hasBlock = a.Vim.Block(buf); hasBlock {
			hasSel = true
		}
		for _, rt := range a.RunTargets[buf.FilePath] {
			targetByLine[rt.Line] = rt
		}
		for _, d := range a.Diagnostics[buf.FilePath] {
			zenDiags[d.Line] = append(zenDiags[d.Line], d)
		}
		codeAreaW := maxInt(1, r.W-a.zenGutterWidth())
		scrollLeft = buf.ScrollLeft
		if buf.Cursor.Line >= 0 && buf.Cursor.Line < len(buf.Lines) {
			curDispCol := byteColToDisplayCol(buf.Lines[buf.Cursor.Line], buf.Cursor.Col, currentTabWidth())
			scrollLeft = scrolledLeft(scrollLeft, curDispCol, codeAreaW)
		}
		if scrollLeft < 0 {
			scrollLeft = 0
		}
		buf.ScrollLeft = scrollLeft
	}
	codeHintsByLine := a.collectInlineCodeHints()
	lensHints := a.collectInlineLensHints()

	var shown []int // the lines that are on the screen: those in a closed fold are not
	if buf != nil {
		shown = buf.VisibleLines(buf.ScrollTop, r.H)
	}
	for i := 0; i < r.H; i++ {
		screenRow := r.Y + i
		if i >= len(shown) {
			lines[i] = strings.Repeat(" ", r.W)
			continue
		}
		lineIdx := shown[i]
		lineNum := lineIdx + 1
		gutter, gutterW := a.formatZenGutter(lineIdx, buf.Cursor.Line)
		if hintLbl, ok := a.lineHintFor(a.ActiveWinID, lineIdx); ok {
			gutter = a.formatLineHintGutter(buf.FilePath, lineNum, " ", hintLbl, true)
		}

		sCol, eCol := -1, -1
		if hasSel && lineIdx >= selStartPos.Line && lineIdx <= selEndPos.Line {
			if lineIdx == selStartPos.Line {
				sCol = selStartPos.Col
			} else {
				sCol = 0
			}
			if lineIdx == selEndPos.Line {
				eCol = selEndPos.Col
			} else {
				eCol = len(buf.Lines[lineIdx])
			}
		}
		if hasBlock {
			sCol, eCol = blockSelection(block, buf.Lines[lineIdx], lineIdx)
		}

		showCur := a.Focus == "editor" && a.Overlay == OverlayNone && lineIdx == buf.Cursor.Line
		showTokHighlight := a.Focus == "editor" && !hasSel && (a.Overlay == OverlayNone || a.Overlay == OverlayCodeActions || a.Overlay == OverlayRename)
		tokStart, tokEnd := -1, -1
		matchWord := ""
		if showTokHighlight && buf.Cursor.Line >= 0 && buf.Cursor.Line < len(buf.Lines) {
			if w, ts, te := analysis.TokenBoundsAt(buf.Lines[buf.Cursor.Line], 0, buf.Cursor.Col); w != "" {
				matchWord = w
				if lineIdx == buf.Cursor.Line {
					tokStart, tokEnd = ts, te
				}
			}
		}
		var lineHints map[int]InlineHint
		if codeHintsByLine != nil {
			lineHints = codeHintsByLine[lineIdx]
		}
		codeStyled, skipCols := highlightVisible(buf.FilePath, buf.Lines[lineIdx], scrollLeft, maxInt(1, r.W-gutterW), sCol, eCol, tokStart, tokEnd, matchWord, buf.Cursor.Col, showCur, a.FindQuery, lineHints, a.semTokensFor(buf.FilePath, lineIdx),
			a.problemMarks(buf.Lines[lineIdx], zenDiags[lineIdx+1], lineIdx == buf.Cursor.Line))
		if skipCols > 0 {
			codeStyled = ui.SliceANSI(codeStyled, skipCols, maxInt(1, r.W-gutterW))
		}
		if f, closed := buf.FoldAt(lineIdx); closed {
			codeStyled += foldMark(f)
		}

		// Inline clickable & Vimperator-hintable code lenses in Zen Mode
		lensStr := ""
		if rt, ok := targetByLine[lineNum]; ok && a.Settings.ShowCodeLenses && r.W >= 40 && scrollLeft == 0 {
			codeW := VisibleWidth(codeStyled)
			lensStartCol := r.X + gutterW + codeW + 2
			lensTag := func(kind, name string, bgCode int) string {
				if lensHints == nil {
					return ""
				}
				if lbl, ok := lensHints[fmt.Sprintf("%d|%s|%s", lineNum, kind, name)]; ok {
					return a.formatColorBadge(lbl, bgCode, "")
				}
				return ""
			}
			switch rt.Kind {
			case analysis.TargetMain:
				runBadge := lensTag("btn-run", rt.Name, 40) + "\x1b[1;48;5;22;38;5;120m ▶ Run \x1b[0m"
				dbgBadge := lensTag("btn-debug", rt.Name, 45) + "\x1b[1;48;5;24;38;5;81m ◆ Debug \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+6, "btn-run", rt.Name, lineNum)
				if analysis.IsHTTPFile(buf.FilePath) {
					lensStr = "  " + runBadge
				} else {
					a.addHitbox(screenRow, lensStartCol+8, lensStartCol+16, "btn-debug", rt.Name, lineNum)
					lensStr = "  " + runBadge + " " + dbgBadge
				}
			case analysis.TargetTest:
				runBadge := lensTag("btn-run", rt.Name, 40) + "\x1b[1;48;5;22;38;5;120m ▶ Run \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+6, "btn-run", rt.Name, lineNum)
				if rt.HasRace {
					raceBadge := lensTag("btn-race", rt.Name, 203) + "\x1b[1;48;5;52;38;5;203m ⚑ Race \x1b[0m"
					a.addHitbox(screenRow, lensStartCol+8, lensStartCol+15, "btn-race", rt.Name, lineNum)
					lensStr = "  " + runBadge + " " + raceBadge
				} else {
					lensStr = "  " + runBadge
				}
			case analysis.TargetBench:
				benchBadge := lensTag("btn-bench", rt.Name, 214) + "\x1b[1;48;5;94;38;5;221m ★ Bench \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+8, "btn-bench", rt.Name, lineNum)
				lensStr = "  " + benchBadge
			case analysis.TargetFuzz:
				fuzzBadge := lensTag("btn-fuzz", rt.Name, 177) + "\x1b[1;48;5;54;38;5;183m ◈ Fuzz \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+7, "btn-fuzz", rt.Name, lineNum)
				lensStr = "  " + fuzzBadge
			case analysis.TargetExample:
				exBadge := lensTag("btn-run", rt.Name, 40) + "\x1b[1;48;5;22;38;5;120m ▶ Example \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+10, "btn-run", rt.Name, lineNum)
				lensStr = "  " + exBadge
			}
		}

		if scrollLeft == 0 {
			lensStr += a.inlayHintFor(buf.FilePath, lineIdx, buf.Lines[lineIdx])
		}
		lines[i] = FitANSI(gutter+codeStyled+lensStr, r.W)
	}
	return lines
}

func (a *App) renderZenStatusBar() string {
	ed := a.Layout.EditorRect
	leftPad := strings.Repeat(" ", maxInt(0, ed.X))
	mode := a.VimMode
	if a.Vim != nil {
		mode = a.Vim.Mode
	}
	modeStr := "\x1b[38;5;114mZEN · NORMAL\x1b[0m"
	switch mode {
	case editor.VimInsert:
		modeStr = "\x1b[38;5;81mZEN · INSERT\x1b[0m"
	case editor.VimVisual:
		modeStr = "\x1b[38;5;214mZEN · VISUAL\x1b[0m"
	case editor.VimVisualLine:
		modeStr = "\x1b[38;5;214mZEN · V-LINE\x1b[0m"
	case editor.VimVisualBlock:
		modeStr = "\x1b[38;5;214mZEN · V-BLOCK\x1b[0m"
	case editor.VimDebug:
		modeStr = "\x1b[1;38;5;203mZEN · DEBUG (RO)\x1b[0m"
	}
	pendStr := ""
	if pend := a.pendingKeys(); pend != "" {
		pendStr = fmt.Sprintf("  \x1b[1;38;5;220m%s\x1b[0m", pend)
	}
	msgStr := ""
	if a.StatusMsg != "" {
		msgStr = "  \x1b[38;5;244m" + a.StatusMsg + "\x1b[0m"
	}
	posInfo := "Ln 1, Col 1"
	if buf := a.ActiveBuffer(); buf != nil {
		posInfo = fmt.Sprintf("Ln %d, Col %d", buf.Cursor.Line+1, buf.Cursor.Col+1)
	}
	left := " " + modeStr + a.gitZenSummary() + a.renderBgJobsZenStatus() + a.renderDocScanZenStatus() + pendStr + msgStr
	right := fmt.Sprintf("\x1b[38;5;242m%s  ·  :zen / Space Z to exit\x1b[0m ", posInfo)
	rightW := VisibleWidth(right)
	maxLeft := ed.W - rightW - 1
	if maxLeft < 8 {
		right = fmt.Sprintf("\x1b[38;5;242m%s\x1b[0m ", posInfo)
		rightW = VisibleWidth(right)
		maxLeft = ed.W - rightW - 1
	}
	if maxLeft > 0 && VisibleWidth(left) > maxLeft {
		left = FitANSI(left, maxLeft)
	}
	gap := ed.W - VisibleWidth(left) - rightW
	if gap < 1 {
		gap = 1
	}
	return FitANSI(leftPad+left+strings.Repeat(" ", gap)+right, a.Cols)
}

func (a *App) renderBottomPanel(r Rect) []string {
	border := "\x1b[38;5;240m"
	if a.Focus == "bottom" {
		if a.isWindowMode() {
			border = "\x1b[38;5;81m"
		} else {
			border = "\x1b[38;5;141m"
		}
	}

	// Build clickable bottom tab header via ui.RenderTabBar
	probCount := a.problemCount()
	rawTabs := []struct {
		id    string
		label string
	}{
		{"problems", fmt.Sprintf("Problems(%d)", probCount)},
		{"debugger", "Debugger"},
		{"profiler", "Profiler/Flame"},
		{"tests", "Tests/Bench/Race"},
		{"terminal", "Terminal"},
		{"output", "Output"},
	}

	var tabItems []ui.TabItem
	for _, tb := range rawTabs {
		hintLbl, hinted := a.uiHintFor("bottom-tab", tb.id)
		hintBadge := ""
		// When maximized (r.Y <= 1), there is no border row above for ▼, so render the badge inline!
		if hinted && r.Y <= 1 {
			hintBadge = a.formatHintBadge(hintLbl, false)
		}
		tabItems = append(tabItems, ui.TabItem{
			ID:          tb.id,
			Label:       tb.label,
			Kind:        "bottom-tab",
			Active:      a.BottomTab == tb.id,
			Focused:     true,
			Hinted:      hinted,
			HintBadge:   hintBadge,
			ActiveStyle: ui.VariantANSI(ui.VariantPrimary),
			IdleStyle:   "\x1b[38;5;248m",
		})
	}
	tabBarStr, _ := ui.RenderTabBar(r.Y, r.X+2, r.X+r.W-10, tabItems, " ", a.addHitbox)

	lines := make([]string, r.H)
	rightCtrl := a.windowRightControls("bottom", "bottom", "wm-close", "bottom", r.Y, r.X, r.W)
	lines[0] = ui.BoxTopWithRight(tabBarStr, rightCtrl, r.W, border)
	if r.H < 2 {
		return lines
	}

	innerW := r.W - 2
	innerH := r.H - 2
	var body []string
	bottomFooter := ""

	switch a.BottomTab {
	case "problems":
		body, bottomFooter = a.renderProblemsBody(r.Y+1, r.X+1, innerW, innerH)
	case "debugger":
		body, bottomFooter = a.renderDebuggerBody(r.Y+1, r.X+1, innerW, innerH)
	case "profiler":
		body = a.renderProfilerBody(r.Y+1, r.X+1, innerW, innerH)
	case "tests":
		body = a.renderTestsBody(r.Y+1, r.X+1, innerW, innerH)
	case "terminal":
		if a.AutoStartShell {
			a.ensureTerminal()
		}
		body, bottomFooter = a.renderPane(a.shellPane, r.Y+1, r.X+1, innerW, innerH)
	default:
		if p := a.bottomPane(); p != nil {
			banner := " \x1b[38;5;245mThe program that is being debugged\x1b[0m"
			if p == a.runPane {
				banner = a.renderBgJobPanelBanner(a.activeBgJob(a.runKind))
			}
			body, bottomFooter = a.renderPane(p, r.Y+2, r.X+1, innerW, innerH-1)
			body = append([]string{banner}, body...)
			break
		}
		allOut := a.OutputLines
		for _, kind := range []string{"disasm", "http"} {
			if j := a.activeBgJob(kind); j != nil {
				allOut = append([]string{a.renderBgJobPanelBanner(j)}, allOut...)
				break
			}
		}
		maxOff := maxInt(0, len(allOut)-innerH)
		off := clampInt(a.bottomScrollOffset("output"), 0, maxOff)
		a.setBottomScrollOffset("output", off)
		if off < len(allOut) {
			end := minInt(len(allOut), off+innerH)
			body = allOut[off:end]
		}
		if len(allOut) > innerH {
			bottomFooter = fmt.Sprintf(" \x1b[38;5;245mOutput %d-%d/%d · j/k scroll · m max\x1b[0m ", off+1, minInt(len(allOut), off+innerH), len(allOut))
		}
	}

	if bottomFooter == "" && a.Focus == "bottom" && a.bottomPane() == nil {
		bottomFooter = " \x1b[38;5;245mj/k scroll · [/] tabs · m max · Esc editor\x1b[0m "
	}

	for i := 0; i < innerH; i++ {
		content := ""
		if i < len(body) {
			content = body[i]
		}
		lines[i+1] = BoxRow(content, r.W, border)
	}
	lines[r.H-1] = BoxBottom(bottomFooter, r.W, border)
	return lines
}

func (a *App) renderProblemsBody(startRow, startCol, width, height int) ([]string, string) {
	diags := a.allDiagnostics()
	if len(diags) == 0 {
		return []string{" \x1b[38;5;114m✓ No problems found.\x1b[0m"}, ""
	}
	a.ProblemsIdx = clampInt(a.ProblemsIdx, 0, len(diags)-1)
	maxScroll := maxInt(0, len(diags)-maxInt(1, height))
	a.ProblemsScroll = clampInt(a.ProblemsScroll, 0, maxScroll)

	var out []string
	end := minInt(len(diags), a.ProblemsScroll+height)
	for i := a.ProblemsScroll; i < end; i++ {
		d := diags[i]
		sev := "\x1b[38;5;214mWARN \x1b[0m"
		if d.Severity == analysis.SevError {
			sev = "\x1b[1;38;5;196mERROR\x1b[0m"
		} else if d.Severity == analysis.SevInfo {
			sev = "\x1b[38;5;81mINFO \x1b[0m"
		}
		idxPayload := strconv.Itoa(i)
		hintLbl, hinted := a.uiHintFor("problem", idxPayload)
		hintBadge := ""
		if hinted {
			hintBadge = a.formatHintBadge(hintLbl, false)
		}
		styled := fmt.Sprintf(" %s \x1b[38;5;141m[%s]\x1b[0m %s:%d  %s", sev, d.Code, path.Base(d.FilePath), d.Line, d.Message)
		plain := fmt.Sprintf("[%s] %s:%d  %s", d.Code, path.Base(d.FilePath), d.Line, d.Message)
		if !hinted {
			plain = fmt.Sprintf(" ▶ [%s] %s:%d  %s", d.Code, path.Base(d.FilePath), d.Line, d.Message)
		}
		rowText := ui.ListRow(styled, plain, width, a.Focus == "bottom" && i == a.ProblemsIdx, true, hinted, hintBadge)
		a.addHitbox(startRow+(i-a.ProblemsScroll), startCol, startCol+width-1, "problem", idxPayload, 0)
		out = append(out, rowText)
	}
	footer := fmt.Sprintf(" \x1b[38;5;141m%d/%d\x1b[38;5;245m · Enter jump · Esc editor\x1b[0m ", a.ProblemsIdx+1, len(diags))
	if hints := len(diags) - a.problemCount(); hints > 0 {
		footer = fmt.Sprintf(" \x1b[38;5;141m%d/%d\x1b[38;5;245m · %d suggestions · Enter jump · Esc editor\x1b[0m ", a.ProblemsIdx+1, len(diags), hints)
	}
	return out, footer
}

func (a *App) renderDebuggerBody(startRow, startCol, width, height int) ([]string, string) {
	var out []string
	// Toolbar Row
	var tb strings.Builder
	col := startCol
	addBtn := func(styled, kind, payload string) {
		if hintLbl, ok := a.uiHintFor(kind, payload); ok {
			styled = a.formatHintBadge(hintLbl, false) + styled
		}
		w := VisibleWidth(styled)
		a.addHitbox(startRow, col, col+w-1, kind, payload, 0)
		tb.WriteString(styled + " ")
		col += w + 1
	}
	// An action is told in full, or by its key alone where the panel is narrow.
	type button struct{ style, full, key, kind, payload string }
	actions := []button{
		{"\x1b[1;48;5;22;38;5;120m", "▶ c:Cont", "c", "dbg-action", "continue"},
		{"\x1b[48;5;237;38;5;81m", "↷ n:Next", "n", "dbg-action", "over"},
		{"\x1b[48;5;237;38;5;81m", "↓ s:Step", "s", "dbg-action", "into"},
		{"\x1b[48;5;237;38;5;81m", "↑ o:Out", "o", "dbg-action", "out"},
		{"\x1b[48;5;237;38;5;117m", "⇥ C:Cursor", "C", "dbg-action", "runtocursor"},
		{"\x1b[48;5;237;38;5;214m", "↶ r:Back", "r", "dbg-action", "back"},
		{"\x1b[48;5;237;38;5;196m", "● b:Brk", "b", "dbg-action", "break"},
		{"\x1b[48;5;52;38;5;203m", "■ x:Stop", "x", "dbg-action", "stop"},
	}
	if a.Debug != nil && a.Debug.Running {
		actions[0] = button{"\x1b[1;48;5;94;38;5;230m", "‖ c:Pause", "c", "dbg-action", "pause"}
	}

	activeView := "stack"
	consoleLabel := "Console"
	if a.Debug != nil {
		activeView = a.Debug.ActiveSubView
		if a.Debug.BackendName != "" && a.Debug.BackendName != "unavailable" {
			consoleLabel = "Console(" + a.Debug.BackendName + ")"
		}
	}
	views := []struct{ id, label string }{
		{"stack", "Stack+Vars"},
		{"vars", "Tree Vars"},
		{"goroutines", "Goroutines"},
		{"watches", "Watches"},
		{"console", consoleLabel},
	}
	// The views must all be in sight: they are reached by a click, and one of them is the
	// active one. The actions have their keys, which the frame of the editor names as well.
	viewsWidth, fullWidth, keysWidth := 0, 0, 0
	for _, v := range views {
		viewsWidth += VisibleWidth(v.label) + 3
	}
	for _, b := range actions {
		fullWidth += VisibleWidth(b.full) + 3
		keysWidth += VisibleWidth(b.key) + 3
	}
	switch {
	case fullWidth+viewsWidth <= width:
		for _, b := range actions {
			addBtn(b.style+" "+b.full+" \x1b[0m", b.kind, b.payload)
		}
	case keysWidth+viewsWidth <= width:
		for _, b := range actions {
			addBtn(b.style+" "+b.key+" \x1b[0m", b.kind, b.payload)
		}
	}
	for _, sv := range views {
		st := "\x1b[48;5;236;38;5;250m " + sv.label + " \x1b[0m"
		if activeView == sv.id {
			st = "\x1b[1;48;5;62;38;5;231m " + sv.label + " \x1b[0m"
		}
		addBtn(st, "dbg-view", sv.id)
	}
	out = append(out, tb.String())

	if dj := a.activeBgJob("debug"); dj != nil {
		out = append(out, a.renderBgJobPanelBanner(dj))
		return out, ""
	}

	if a.Debug == nil {
		out = append(out, " \x1b[38;5;245mClick [◆ Debug] or run :debug (Space d) to start debugging.\x1b[0m")
		return out, ""
	}

	st := a.Debug.CurrentStep()
	fr := a.Debug.ActiveFrame()
	if st == nil {
		return out, ""
	}
	if a.Debug.Running {
		out = append(out, " \x1b[1;38;5;214mRunning…\x1b[0m  \x1b[38;5;245mlast stop: "+oneLine(st.Note)+"\x1b[0m")
	} else {
		out = append(out, fmt.Sprintf(" \x1b[1;38;5;226mStep %d/%d:\x1b[0m %s", a.Debug.StepIdx+1, len(a.Debug.Steps), oneLine(st.Note)))
	}
	if fr == nil && a.Debug.ActiveSubView != "console" {
		for _, ln := range strings.Split(st.Note, "\n")[1:] {
			out = append(out, "   "+ln)
		}
		return out, ""
	}

	switch a.Debug.ActiveSubView {
	case "console":
		maxLogRows := maxInt(1, height-3)
		logs := a.Debug.ConsoleLog
		maxOff := maxInt(0, len(logs)-maxLogRows)
		off := clampInt(a.bottomScrollOffset("dbg-console"), 0, maxOff)
		a.setBottomScrollOffset("dbg-console", off)
		end := len(logs) - off
		startIdx := maxInt(0, end-maxLogRows)
		for i := startIdx; i < end; i++ {
			out = append(out, " "+logs[i])
		}
		promptTag := a.Debug.BackendName
		if promptTag == "" {
			promptTag = "dlv"
		}
		cursorBlock := "\x1b[48;5;240;38;5;255m \x1b[0m"
		if a.Focus == "bottom" {
			cursorBlock = "\x1b[48;5;81;38;5;16m \x1b[0m"
		}
		var promptRow string
		if off > 0 {
			promptRow = fmt.Sprintf(" \x1b[38;5;214m[Scrollback -%d]\x1b[0m \x1b[1;38;5;81m(%s)>\x1b[0m %s%s",
				off, promptTag, a.DebugConsoleLine, cursorBlock)
		} else {
			promptRow = fmt.Sprintf(" \x1b[1;38;5;81m(%s)>\x1b[0m %s%s",
				promptTag, a.DebugConsoleLine, cursorBlock)
		}
		promptScreenRow := startRow + minInt(height-1, len(out))
		a.addHitbox(promptScreenRow, startCol, startCol+width-1, "dbg-console-input", "focus", 0)
		out = append(out, promptRow)
		footer := fmt.Sprintf(" \x1b[38;5;81m(%s)\x1b[0m ", promptTag)
		return out, footer

	case "goroutines":
		for i, ln := range a.Debug.FormatGoroutineDump() {
			row := " " + ln
			if i < len(st.Goroutines) {
				gid := strconv.Itoa(st.Goroutines[i].ID)
				if hintLbl, ok := a.uiHintFor("dbg-goroutine", gid); ok {
					row = " " + a.formatHintBadge(hintLbl, false) + ln
				}
				a.addHitbox(startRow+2+i, startCol, startCol+width-1, "dbg-goroutine", gid, st.Goroutines[i].Line)
			}
			out = append(out, row)
		}
	case "watches":
		if len(a.Debug.Watches) == 0 {
			out = append(out, " \x1b[38;5;245m(nothing is watched — :watch <expression>, or w on a variable)\x1b[0m")
		}
		for i, expr := range a.Debug.Watches {
			val, typ := a.Debug.EvaluateWatch(expr)
			wpBadge := ""
			if _, ok := a.Debug.Watchpoints[expr]; ok {
				wpBadge = " \x1b[1;38;5;214m[WATCHPOINT]\x1b[0m"
			}
			// The cross takes the watch away, as :unwatch does with its number.
			a.addHitbox(startRow+2+i, startCol+1, startCol+2, "dbg-unwatch", expr, 0)
			out = append(out, fmt.Sprintf(" \x1b[38;5;240m✕\x1b[0m \x1b[38;5;244m%d\x1b[0m \x1b[38;5;81m%-20s\x1b[0m = \x1b[38;5;114m%-22s\x1b[0m \x1b[38;5;244m(%s)\x1b[0m%s", i+1, expr, val, typ, wpBadge))
		}
	case "vars":
		treeRows := a.Debug.FlattenFrameVarTree(fr)
		if len(treeRows) == 0 {
			out = append(out, " \x1b[38;5;245m(no variables in current stack frame)\x1b[0m")
			return out, " \x1b[38;5;245mVars 0/0\x1b[0m "
		}
		visRows := maxInt(1, height-2)
		a.DebugVarIdx = clampInt(a.DebugVarIdx, 0, len(treeRows)-1)
		if a.DebugVarIdx < a.DebugVarScroll {
			a.DebugVarScroll = a.DebugVarIdx
		} else if a.DebugVarIdx >= a.DebugVarScroll+visRows {
			a.DebugVarScroll = a.DebugVarIdx - visRows + 1
		}
		maxScroll := maxInt(0, len(treeRows)-visRows)
		a.DebugVarScroll = clampInt(a.DebugVarScroll, 0, maxScroll)

		end := minInt(len(treeRows), a.DebugVarScroll+visRows)
		for i := a.DebugVarScroll; i < end; i++ {
			tr := treeRows[i]
			hintLbl, hinted := a.uiHintFor("dbg-var-toggle", tr.Path)
			hintBadge := ""
			if hinted {
				hintBadge = a.formatHintBadge(hintLbl, false)
			}
			plain := strings.TrimLeft(StripANSI(tr.StyledLine), " ")
			if i == a.DebugVarIdx && !hinted {
				plain = " ▶ " + plain
			} else {
				plain = "   " + plain
			}
			rowText := ui.ListRow(tr.StyledLine, plain, width, i == a.DebugVarIdx, a.Focus == "bottom", hinted, hintBadge)
			screenRow := startRow + 2 + (i - a.DebugVarScroll)
			a.addHitbox(screenRow, startCol, startCol+width-1, "dbg-var-toggle", tr.Path, i)
			out = append(out, rowText)
		}
		footer := fmt.Sprintf(" \x1b[38;5;141mVars %d/%d\x1b[0m ", a.DebugVarIdx+1, len(treeRows))
		return out, footer

	default: // Side-by-side Call Stack + Interactive Struct Tree Variables
		leftW := width / 2
		if leftW < 30 {
			leftW = 30
		}
		rightW := maxInt(10, width-leftW-2)
		treeRows := a.Debug.FlattenFrameVarTree(fr)
		visRows := maxInt(1, height-2)
		if len(treeRows) > 0 {
			a.DebugVarIdx = clampInt(a.DebugVarIdx, 0, len(treeRows)-1)
			if a.DebugVarIdx < a.DebugVarScroll {
				a.DebugVarScroll = a.DebugVarIdx
			} else if a.DebugVarIdx >= a.DebugVarScroll+visRows {
				a.DebugVarScroll = a.DebugVarIdx - visRows + 1
			}
			maxScroll := maxInt(0, len(treeRows)-visRows)
			a.DebugVarScroll = clampInt(a.DebugVarScroll, 0, maxScroll)
		} else {
			a.DebugVarIdx = 0
			a.DebugVarScroll = 0
		}

		totalRows := maxInt(len(st.Frames), len(treeRows))
		scrollOff := a.DebugVarScroll
		if scrollOff > maxInt(0, totalRows-visRows) {
			scrollOff = maxInt(0, totalRows-visRows)
		}
		end := minInt(maxInt(totalRows, visRows), scrollOff+visRows)
		for rowIdx := scrollOff; rowIdx < end; rowIdx++ {
			screenRow := startRow + 2 + (rowIdx - scrollOff)
			left := ""
			if rowIdx < len(st.Frames) {
				f := st.Frames[rowIdx]
				mark := "  "
				if rowIdx == a.Debug.SelectedFrame {
					mark = "\x1b[1;38;5;81m▶ \x1b[0m"
				}
				left = mark + f.Where()
				a.addHitbox(screenRow, startCol, startCol+leftW-1, "dbg-frame", strconv.Itoa(rowIdx), f.Line)
			}
			right := ""
			if rowIdx < len(treeRows) {
				tr := treeRows[rowIdx]
				hintLbl, hinted := a.uiHintFor("dbg-var-toggle", tr.Path)
				hintBadge := ""
				if hinted {
					hintBadge = a.formatHintBadge(hintLbl, false)
				}
				plain := strings.TrimLeft(StripANSI(tr.CompactLine), " ")
				if rowIdx == a.DebugVarIdx && !hinted {
					plain = "▶ " + plain
				}
				right = ui.ListRow(tr.CompactLine, plain, rightW, rowIdx == a.DebugVarIdx, a.Focus == "bottom", hinted, hintBadge)
				a.addHitbox(screenRow, startCol+leftW+2, startCol+width-1, "dbg-var-toggle", tr.Path, rowIdx)
			}
			out = append(out, FitANSI(left, leftW)+"\x1b[38;5;238m│ \x1b[0m"+right)
		}
		footer := ""
		if len(treeRows) > 0 {
			footer = fmt.Sprintf(" \x1b[38;5;141mVars %d/%d\x1b[0m ", a.DebugVarIdx+1, len(treeRows))
		}
		return out, footer
	}
	if len(out) > 1 && height > 1 {
		bodyRows := out[1:]
		visBody := height - 1
		maxOff := maxInt(0, len(bodyRows)-visBody)
		off := clampInt(a.bottomScrollOffset("debugger"), 0, maxOff)
		a.setBottomScrollOffset("debugger", off)
		end := minInt(len(bodyRows), off+visBody)
		return append([]string{out[0]}, bodyRows[off:end]...), ""
	}
	if height <= 0 {
		return nil, ""
	}
	if len(out) > height {
		return out[:height], ""
	}
	return out, ""
}

func (a *App) renderProfilerBody(startRow, startCol, width, height int) []string {
	var out []string
	// Toolbar Row for 5 Flame/Profiler modes
	var tb strings.Builder
	col := startCol
	modes := []struct {
		mode  testrunner.ProfileMode
		label string
	}{
		{testrunner.ProfCPU, "CPU Flame"},
		{testrunner.ProfHeap, "Heap Alloc"},
		{testrunner.ProfMutex, "Mutex"},
		{testrunner.ProfGoroutine, "Blocking"},
		{testrunner.ProfTop, "Top Table"},
	}
	for _, m := range modes {
		st := "\x1b[48;5;236;38;5;250m " + m.label + " \x1b[0m"
		if a.ProfileMode == m.mode {
			st = "\x1b[1;48;5;166;38;5;231m " + m.label + " \x1b[0m"
		}
		if hintLbl, ok := a.uiHintFor("prof-mode", string(m.mode)); ok {
			if a.ProfileMode == m.mode {
				st = a.formatColorBadge(hintLbl, 208, "") + st
			} else {
				st = a.formatHintBadge(hintLbl, false) + "\x1b[48;5;53;38;5;255m " + m.label + " \x1b[0m"
			}
		}
		w := VisibleWidth(st)
		a.addHitbox(startRow, col, col+w-1, "prof-mode", string(m.mode), 0)
		tb.WriteString(st + " ")
		col += w + 1
	}
	// Explicit Run (and Stop if active) buttons — switching mode tabs never auto-starts tasks.
	runLbl := " ▶ Run "
	runSt := "\x1b[1;48;5;28;38;5;231m" + runLbl + "\x1b[0m"
	if hintLbl, ok := a.uiHintFor("prof-run", string(a.ProfileMode)); ok {
		runSt = a.formatColorBadge(hintLbl, 40, "") + runSt
	}
	runW := VisibleWidth(runSt)
	a.addHitbox(startRow, col, col+runW-1, "prof-run", string(a.ProfileMode), 0)
	tb.WriteString(runSt + " ")
	col += runW + 1

	fj := a.activeBgJob("flame")
	if fj != nil {
		stopSt := "\x1b[1;48;5;124;38;5;231m ■ Stop \x1b[0m"
		if hintLbl, ok := a.uiHintFor("prof-stop", ""); ok {
			stopSt = a.formatColorBadge(hintLbl, 196, "") + stopSt
		}
		sw := VisibleWidth(stopSt)
		a.addHitbox(startRow, col, col+sw-1, "prof-stop", "", 0)
		tb.WriteString(stopSt + " ")
	}

	out = append(out, tb.String())
	activeProf := a.FlameProfile
	if activeProf != nil && activeProf.Mode != a.ProfileMode {
		if a.FlameProfiles != nil {
			activeProf = a.FlameProfiles[a.ProfileMode]
		} else {
			activeProf = nil
		}
	}
	if fj != nil {
		out = append(out, a.renderBgJobPanelBanner(fj))
		if activeProf == nil {
			return out
		}
	} else if activeProf == nil {
		out = append(out, fmt.Sprintf(" \x1b[1;38;5;214m%s\x1b[0m \x1b[38;5;245m— %s\x1b[0m", profileModeLabel(a.ProfileMode), profileModeDesc(a.ProfileMode)))
		out = append(out, " \x1b[38;5;244mCommands:\x1b[0m \x1b[38;5;81m:flame\x1b[0m · \x1b[38;5;81m:flame heap\x1b[0m · \x1b[38;5;81m:flame mutex\x1b[0m · \x1b[38;5;81m:flame goroutine\x1b[0m · \x1b[38;5;81m:flame top\x1b[0m")
		if height <= 0 {
			return nil
		}
		if len(out) > height {
			return out[:height]
		}
		return out
	}

	flameLines := testrunner.RenderASCIIFlameDiagram(activeProf, maxInt(24, width-1), 200)
	out = append(out, flameLines...)
	if len(out) > 1 && height > 1 {
		bodyRows := out[1:]
		visBody := height - 1
		maxOff := maxInt(0, len(bodyRows)-visBody)
		off := clampInt(a.bottomScrollOffset("profiler"), 0, maxOff)
		a.setBottomScrollOffset("profiler", off)
		end := minInt(len(bodyRows), off+visBody)
		return append([]string{out[0]}, bodyRows[off:end]...)
	}
	if height <= 0 {
		return nil
	}
	if len(out) > height {
		return out[:height]
	}
	return out
}

func (a *App) renderTestsBody(startRow, startCol, width, height int) []string {
	var out []string
	var tb strings.Builder
	col := startCol
	modes := []struct {
		mode  testrunner.TestMode
		label string
	}{
		{testrunner.ModeUnit, "Unit+Ex"},
		{testrunner.ModeBench, "★ Bench"},
		{testrunner.ModeRace, "⚑ Race"},
		{testrunner.ModeFuzz, "◈ Fuzz"},
		{testrunner.ModeCover, "Cover %"},
	}
	for _, m := range modes {
		st := "\x1b[48;5;236;38;5;250m " + m.label + " \x1b[0m"
		if a.TestMode == m.mode {
			st = "\x1b[1;48;5;62;38;5;231m " + m.label + " \x1b[0m"
		}
		if hintLbl, ok := a.uiHintFor("test-mode", string(m.mode)); ok {
			if a.TestMode == m.mode {
				st = a.formatColorBadge(hintLbl, 40, "") + st
			} else {
				st = a.formatHintBadge(hintLbl, false) + "\x1b[48;5;53;38;5;255m " + m.label + " \x1b[0m"
			}
		}
		w := VisibleWidth(st)
		a.addHitbox(startRow, col, col+w-1, "test-mode", string(m.mode), 0)
		tb.WriteString(st + " ")
		col += w + 1
	}

	// Explicit Run (and Stop if active) buttons — switching mode tabs never auto-starts tasks.
	runSt := "\x1b[1;48;5;28;38;5;231m ▶ Run \x1b[0m"
	if hintLbl, ok := a.uiHintFor("test-run", string(a.TestMode)); ok {
		runSt = a.formatColorBadge(hintLbl, 40, "") + runSt
	}
	runW := VisibleWidth(runSt)
	a.addHitbox(startRow, col, col+runW-1, "test-run", string(a.TestMode), 0)
	tb.WriteString(runSt + " ")
	col += runW + 1

	tj := a.activeBgJob("test")
	if tj != nil {
		stopSt := "\x1b[1;48;5;124;38;5;231m ■ Stop \x1b[0m"
		if hintLbl, ok := a.uiHintFor("test-stop", ""); ok {
			stopSt = a.formatColorBadge(hintLbl, 196, "") + stopSt
		}
		sw := VisibleWidth(stopSt)
		a.addHitbox(startRow, col, col+sw-1, "test-stop", "", 0)
		tb.WriteString(stopSt + " ")
	}

	rep := a.TestReport
	if rep != nil && rep.Mode != a.TestMode {
		if a.TestReports != nil {
			rep = a.TestReports[a.TestMode]
		} else {
			rep = nil
		}
	}

	if tj != nil {
		out = append(out, tb.String())
		out = append(out, a.renderBgJobPanelBanner(tj))
		if rep == nil {
			return out
		}
	} else if rep == nil {
		out = append(out, tb.String())
		cmdStr, desc := testrunner.Describe(a.TestMode, a.ActiveFile)
		out = append(out, fmt.Sprintf(" \x1b[1;38;5;114m%s\x1b[0m \x1b[38;5;245m— %s\x1b[0m", testModeLabel(a.TestMode), desc))
		if cmdStr != "" {
			out = append(out, fmt.Sprintf(" \x1b[38;5;244mCommand:\x1b[0m \x1b[38;5;81m%s\x1b[0m", cmdStr))
		}
		out = append(out, " \x1b[38;5;244mCommands:\x1b[0m \x1b[38;5;81m:test\x1b[0m · \x1b[38;5;81m:bench\x1b[0m · \x1b[38;5;81m:race\x1b[0m · \x1b[38;5;81m:fuzz\x1b[0m · \x1b[38;5;81m:cover\x1b[0m")
		if height <= 0 {
			return nil
		}
		if len(out) > height {
			return out[:height]
		}
		return out
	} else {
		out = append(out, tb.String())
	}
	rows := a.testReportRows(rep)
	first := len(out)
	vis := maxInt(0, height-first)
	off := clampInt(a.bottomScrollOffset("tests"), 0, maxInt(0, len(rows)-vis))
	a.setBottomScrollOffset("tests", off)
	for i, row := range rows[off:minInt(len(rows), off+vis)] {
		if row.file != "" && row.line > 0 {
			a.addHitbox(startRow+first+i, startCol, startCol+width-1, "goto", row.file, row.line)
		}
		out = append(out, row.text)
	}
	return out
}

// testRow is a line of a test report; clicking it opens file.
type testRow struct {
	text string
	file string
	line int
}

func (a *App) testReportRows(rep *testrunner.SuiteReport) []testRow {
	var rows []testRow
	add := func(file string, line int, format string, args ...any) {
		rows = append(rows, testRow{fmt.Sprintf(format, args...), file, line})
	}
	where := func(file string, line int) string {
		if file == "" {
			return ""
		}
		return fmt.Sprintf("%s:%d", path.Base(filepath.ToSlash(file)), line)
	}
	color, mark := "\x1b[1;38;5;114m", "✓"
	switch {
	case rep.Note != "":
		color, mark = "\x1b[1;38;5;221m", "·"
	case !rep.Passed:
		color, mark = "\x1b[1;38;5;203m", "✗"
	}
	summary := fmt.Sprintf(" %s%s %s\x1b[0m", color, mark, rep.Summary())
	if rep.Command != "" {
		summary += fmt.Sprintf("  \x1b[38;5;245m%s · %s\x1b[0m", formatElapsedCompact(time.Duration(rep.DurationMs*float64(time.Millisecond))), rep.Command)
	}
	add("", 0, "%s", summary)

	for _, fz := range rep.Fuzzes {
		add("", 0, " \x1b[1;38;5;183m%s\x1b[0m  %d inputs tried, %d reached new code", fz.Name, fz.Execs, fz.Interesting)
	}
	for _, race := range rep.Races {
		for i, ln := range race {
			style := "  \x1b[38;5;250m"
			if i == 0 {
				style = " \x1b[1;38;5;203m"
			}
			add("", 0, "%s%s\x1b[0m", style, ln)
		}
	}
	units := append([]testrunner.UnitResult(nil), rep.Units...)
	sort.SliceStable(units, func(i, j int) bool { // failures first
		return !units[i].Passed && !units[i].Skipped && (units[j].Passed || units[j].Skipped)
	})
	for _, u := range units {
		badge := "\x1b[1;38;5;114mPASS\x1b[0m"
		if u.Skipped {
			badge = "\x1b[1;38;5;221mSKIP\x1b[0m"
		} else if !u.Passed {
			badge = "\x1b[1;38;5;203mFAIL\x1b[0m"
		}
		add(u.FilePath, u.Line, " %s \x1b[38;5;252m%-32s\x1b[0m \x1b[38;5;81m%9s\x1b[0m  \x1b[38;5;245m%s\x1b[0m  %s",
			badge, u.Name, testrunner.FormatValue(u.DurationMs, "ms"), where(u.FilePath, u.Line), u.Details)
	}
	if len(rep.Benchmarks) > 0 {
		add("", 0, " \x1b[1;38;5;221m%-36s %11s %14s %14s %16s\x1b[0m", "BENCHMARK", "RUNS", "TIME", "MEMORY", "ALLOCATIONS")
	}
	for _, b := range rep.Benchmarks {
		mem, allocs := "", ""
		if b.HasMem {
			mem, allocs = fmt.Sprintf("%d B/op", b.BytesOp), fmt.Sprintf("%d allocs/op", b.AllocsOp)
		}
		add(b.FilePath, b.Line, " %-36s %11d \x1b[1;38;5;81m%14s\x1b[0m %14s %16s  \x1b[38;5;245m%s\x1b[0m",
			b.Name, b.N, formatNsPerOp(b.NsPerOp), mem, allocs, where(b.FilePath, b.Line))
	}
	for _, c := range rep.Coverage {
		of := ""
		if c.Statements > 0 {
			of = fmt.Sprintf(" (%d/%d)", c.Covered, c.Statements)
		}
		file := c.FilePath
		if !filepath.IsAbs(file) {
			file = ""
		}
		add(file, c.Line, " \x1b[38;5;245m%-22s\x1b[0m %-28s %s %5.1f%%%s", where(c.FilePath, c.Line), c.FuncName,
			ui.ProgressBar(int(c.Pct), 16, "\x1b[38;5;114m", "\x1b[38;5;238m"), c.Pct, of)
	}
	// What else the tools said matters when something went wrong.
	if !rep.Passed && len(rep.Races) == 0 {
		for _, ln := range rep.RawOutput {
			add("", 0, "   \x1b[38;5;250m%s\x1b[0m", strings.ReplaceAll(ln, "\t", "    "))
		}
	}
	return rows
}

func formatNsPerOp(ns float64) string {
	switch {
	case ns >= 1e9:
		return fmt.Sprintf("%.2f s/op", ns/1e9)
	case ns >= 1e6:
		return fmt.Sprintf("%.2f ms/op", ns/1e6)
	case ns >= 1e3:
		return fmt.Sprintf("%.2f µs/op", ns/1e3)
	}
	return fmt.Sprintf("%.2f ns/op", ns)
}

func (a *App) renderStatusBar() string {
	mode := a.VimMode
	if a.Vim != nil {
		mode = a.Vim.Mode
	}
	var modeBadge string
	switch mode {
	case editor.VimInsert:
		modeBadge = ui.Badge("INSERT", ui.VariantSuccess)
	case editor.VimVisual:
		modeBadge = "\x1b[1;48;5;166;38;5;231m VISUAL \x1b[0m"
	case editor.VimVisualLine:
		modeBadge = "\x1b[1;48;5;172;38;5;231m V-LINE \x1b[0m"
	case editor.VimVisualBlock:
		modeBadge = "\x1b[1;48;5;172;38;5;231m V-BLOCK \x1b[0m"
	case editor.VimDebug:
		modeBadge = "\x1b[1;48;5;196;38;5;231m DEBUG \x1b[0m"
	case editor.VimWindow:
		modeBadge = "\x1b[1;48;5;31;38;5;231m WINDOW \x1b[0m"
	default:
		modeBadge = "\x1b[1;48;5;135;38;5;231m NORMAL \x1b[0m"
	}
	focusBadge := ""
	switch a.Focus {
	case "explorer":
		focusBadge = " " + ui.Badge("EXPLORER", ui.VariantPrimary)
	case "outline":
		focusBadge = " " + ui.Badge("OUTLINE", ui.VariantPrimary)
	case "git":
		focusBadge = " " + ui.Badge("⎇ GIT", ui.VariantPrimary)
	case "bottom":
		focusBadge = " " + ui.Badge(strings.ToUpper(a.BottomTab), ui.VariantPrimary)
	case "tasks":
		focusBadge = " " + ui.Badge("TASKS", ui.VariantPrimary)
	}
	if a.WindowCount() > 1 && a.Focus == "editor" {
		focusBadge += " " + ui.Badge(fmt.Sprintf("WIN %d/%d", a.windowDisplayIndex(a.ActiveWinID), a.WindowCount()), ui.VariantAccent)
	}
	if a.WM != nil {
		if cur := a.activeWMNode(); cur != nil && a.WM.IsFloating(cur) {
			focusBadge += " \x1b[1;48;5;30;38;5;231m FLOAT \x1b[0m"
		}
	}
	if a.MaximizedPanel != "" {
		focusBadge += " \x1b[1;48;5;208;38;5;16m MAX \x1b[0m"
	}
	pendingBadge := ""
	if pend := a.pendingKeys(); pend != "" {
		pendingBadge = fmt.Sprintf(" \x1b[1;48;5;220;38;5;16m %s \x1b[0m", pend)
	}
	posInfo := "Ln 1, Col 1"
	undoInfo := ""
	if buf := a.ActiveBuffer(); buf != nil {
		posInfo = fmt.Sprintf("Ln %d, Col %d", buf.Cursor.Line+1, buf.Cursor.Col+1)
		undoInfo = fmt.Sprintf("Undo:%d", len(buf.UndoStack))
	}
	langBadge := ""
	if a.ActiveFile != "" {
		lang := analysis.DetectLang(a.ActiveFile)
		lbl := analysis.LangBadge(lang)
		bg := "238"
		switch lang {
		case analysis.LangASM:
			bg = "130"
		case analysis.LangC:
			bg = "25"
		case analysis.LangGo:
			bg = "30"
		case analysis.LangPython:
			bg = "64"
		}
		langBadge = fmt.Sprintf(" \x1b[1;48;5;%s;38;5;231m %s \x1b[0m", bg, lbl)
	}
	gitBadge := a.gitStatusBadge(a.Rows-1, ui.VisibleWidth(modeBadge)+ui.VisibleWidth(langBadge))
	_ = undoInfo
	activeTasks := a.ActiveTaskCount()
	var right string
	if mode == editor.VimWindow {
		if a.Cols >= 150 {
			right = "\x1b[38;5;81mh/j/k/l\x1b[38;5;248m:Focus  \x1b[38;5;81mH/J/K/L\x1b[38;5;248m:Move  \x1b[38;5;81m+/-\x1b[38;5;248m:Resize  \x1b[38;5;81mv/s\x1b[38;5;248m:Split  \x1b[38;5;81mf\x1b[38;5;248m:Float  \x1b[38;5;81mm\x1b[38;5;248m:Max  \x1b[38;5;81mq\x1b[38;5;248m:Close  \x1b[38;5;81m1-9\x1b[38;5;248m:Workspace  \x1b[38;5;81mn\x1b[38;5;248m:New  \x1b[38;5;81mM1-9\x1b[38;5;248m:Send  \x1b[38;5;252mEsc:Done\x1b[0m "
		} else if a.Cols >= 106 {
			right = "\x1b[38;5;81mh/j/k/l\x1b[38;5;248m:Focus  \x1b[38;5;81mH/J/K/L\x1b[38;5;248m:Move  \x1b[38;5;81m+/-\x1b[38;5;248m:Resize  \x1b[38;5;81mv/s\x1b[38;5;248m:Split  \x1b[38;5;81mf\x1b[38;5;248m:Float  \x1b[38;5;81mm\x1b[38;5;248m:Max  \x1b[38;5;81mq\x1b[38;5;248m:Close  \x1b[38;5;252mEsc:Done\x1b[0m "
		} else {
			right = "\x1b[38;5;81mhjkl\x1b[38;5;248m:Focus \x1b[38;5;81mHJKL\x1b[38;5;248m:Move \x1b[38;5;81m+/-\x1b[38;5;248m:Size \x1b[38;5;81mv/s\x1b[38;5;248m:Split \x1b[38;5;81mq\x1b[38;5;248m:Close \x1b[38;5;252mEsc:Done\x1b[0m "
		}
	} else if mode == editor.VimDebug && activeTasks == 0 {
		if a.Cols >= 122 {
			tasksCluster := a.renderBgJobsStatusBadge(a.Rows-1, a.Cols-1)
			sysChip := a.renderSysStatsChip(true)
			right = fmt.Sprintf("\x1b[38;5;214m%s\x1b[0m  %s  \x1b[38;5;250mn:Next s:Step o:Out c:Cont b:Brk p:Print x:Stop\x1b[0m %s ", posInfo, sysChip, tasksCluster)
		} else {
			right = fmt.Sprintf("\x1b[38;5;214m%s\x1b[0m  \x1b[38;5;250mn:Next s:Step o:Out c:Cont r:Back b:Brk u/d:Stack p:Print x:Stop\x1b[0m ", posInfo)
		}
	} else {
		tasksCluster := a.renderBgJobsStatusBadge(a.Rows-1, a.Cols-1)
		sysChip := a.renderSysStatsChip(a.Cols < 112 || activeTasks > 0)
		if activeTasks > 0 {
			if a.Cols >= 112 {
				right = fmt.Sprintf("\x1b[38;5;81m%s\x1b[0m  %s %s ", posInfo, sysChip, tasksCluster)
			} else if a.Cols >= 74 {
				right = fmt.Sprintf("%s %s ", sysChip, tasksCluster)
			} else {
				right = tasksCluster + " "
			}
		} else {
			if tasksCluster != "" {
				if a.Cols >= 88 {
					right = fmt.Sprintf("\x1b[38;5;81m%s\x1b[0m  %s  %s ", posInfo, sysChip, tasksCluster)
				} else {
					right = fmt.Sprintf("%s %s ", sysChip, tasksCluster)
				}
			} else if a.Cols >= 64 {
				right = fmt.Sprintf("\x1b[38;5;81m%s\x1b[0m  %s ", posInfo, sysChip)
			} else {
				right = sysChip + " "
			}
		}
	}

	badges := modeBadge + langBadge + gitBadge + focusBadge + pendingBadge
	th := currentTheme()
	return ui.StatusBar(a.Cols, th.StatusBg, badges, a.StatusMsg, right)
}

func isInlineLensPayload(payload string) bool {
	return strings.HasPrefix(payload, "btn-run|") ||
		strings.HasPrefix(payload, "btn-debug|") ||
		strings.HasPrefix(payload, "btn-bench|") ||
		strings.HasPrefix(payload, "btn-race|") ||
		strings.HasPrefix(payload, "btn-fuzz|")
}

func isInlineUIHintPayload(payload string) bool {
	return strings.HasPrefix(payload, "explorer|") ||
		strings.HasPrefix(payload, "outline|") ||
		strings.HasPrefix(payload, "panel-focus|") ||
		strings.HasPrefix(payload, "panel-max|") ||
		strings.HasPrefix(payload, "win-focus|") ||
		strings.HasPrefix(payload, "win-close|") ||
		strings.HasPrefix(payload, "wm-close|") ||
		strings.HasPrefix(payload, "problem|") ||
		strings.HasPrefix(payload, "test-mode|") ||
		strings.HasPrefix(payload, "test-run|") ||
		strings.HasPrefix(payload, "test-stop|") ||
		strings.HasPrefix(payload, "prof-mode|") ||
		strings.HasPrefix(payload, "prof-run|") ||
		strings.HasPrefix(payload, "prof-stop|") ||
		strings.HasPrefix(payload, "dbg-action|") ||
		strings.HasPrefix(payload, "dbg-view|")
}

func (a *App) uiHintFor(kind, payload string) (string, bool) {
	if a.Overlay != OverlayVimperator {
		return "", false
	}
	want := kind + "|" + payload
	for _, t := range a.VimpTargets {
		if t.IsCode || t.IsLine || (t.Line > 0 && kind != "outline") {
			continue
		}
		if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
			continue
		}
		if t.Payload == want {
			return t.Label, true
		}
	}
	return "", false
}

func (a *App) lineHintFor(winID int, lineIdx int) (string, bool) {
	if a.Overlay != OverlayVimperator {
		return "", false
	}
	wantWin := strconv.Itoa(winID)
	for _, t := range a.VimpTargets {
		if !t.IsLine || t.Line != lineIdx {
			continue
		}
		if t.Payload != "" && t.Payload != wantWin {
			continue
		}
		if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
			continue
		}
		return t.Label, true
	}
	return "", false
}

func (a *App) formatLineHintGutter(filePath string, lineNum int, gutterMark, label string, zen bool) string {
	const bgCode = 39 // bright sky-blue for 1..N numeric line hints
	var badge string
	if a.VimpPrefix != "" && a.VimpPrefix == label {
		badge = fmt.Sprintf("\x1b[1;48;5;46;38;5;16m%s\x1b[0m", label)
	} else {
		badge = a.formatColorBadge(label, bgCode, "")
	}
	lblW := len(label)
	if zen {
		if a.Settings.LineNumbers == "off" {
			return ui.FitANSI(badge, 2)
		}
		pad := strings.Repeat(" ", maxInt(0, 4-lblW))
		return " " + pad + badge + "   "
	}
	sep := a.gitGutterSeparator(filePath, lineNum)
	if a.Settings.LineNumbers == "off" {
		return ui.FitANSI(badge, 3) + " "
	}
	pad := strings.Repeat(" ", maxInt(0, 4-lblW))
	return fmt.Sprintf("%s%s%s %s ", gutterMark, pad, badge, sep)
}

func (a *App) collectInlineCodeHints() map[int]map[int]InlineHint {
	if a.Overlay != OverlayVimperator {
		return nil
	}
	out := make(map[int]map[int]InlineHint)
	for _, t := range a.VimpTargets {
		if !t.IsCode {
			continue
		}
		if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
			continue
		}
		if out[t.Line] == nil {
			out[t.Line] = make(map[int]InlineHint)
		}
		linkBg := "\x1b[48;5;58;4m" // warm gold-olive tint + underline matching gold badge cap
		if a.VimpPrefix != "" && len(a.VimpPrefix) < len(t.Label) {
			linkBg = "\x1b[48;5;22;4m" // deep emerald tint + underline matching active green prefix cap
		}
		out[t.Line][t.DisplayCol] = InlineHint{
			Badge:      a.formatHintBadge(t.Label, true),
			SymbolLen:  len([]rune(t.Symbol)),
			LinkBgANSI: linkBg,
		}
	}
	return out
}

func (a *App) collectInlineLensHints() map[string]string {
	if a.Overlay != OverlayVimperator {
		return nil
	}
	out := make(map[string]string)
	for _, t := range a.VimpTargets {
		if t.IsCode || t.IsLine || t.Line <= 0 || !isInlineLensPayload(t.Payload) {
			continue
		}
		if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
			continue
		}
		out[fmt.Sprintf("%d|%s", t.Line, t.Payload)] = t.Label
	}
	return out
}

func (a *App) formatColorBadge(label string, bgCode int, arrow string) string {
	upper := strings.ToUpper(label)
	if a.VimpPrefix != "" && len(a.VimpPrefix) < len(upper) {
		matched := upper[:len(a.VimpPrefix)]
		rest := upper[len(a.VimpPrefix):]
		return fmt.Sprintf("\x1b[48;5;237;38;5;244m%s%s\x1b[1;48;5;46;38;5;16m%s\x1b[0m", arrow, matched, rest)
	}
	return fmt.Sprintf("\x1b[1;48;5;%d;38;5;16m%s%s\x1b[0m", bgCode, arrow, upper)
}

func (a *App) formatHintBadge(label string, isCode bool) string {
	if isCode {
		return a.formatColorBadge(label, 220, "")
	}
	return a.formatColorBadge(label, 141, "")
}

func headerHintBgColor(payload string) int {
	switch {
	case strings.HasPrefix(payload, "btn-run|"):
		return 40
	case strings.HasPrefix(payload, "btn-debug|"):
		return 45
	case strings.HasPrefix(payload, "btn-bench|"):
		return 214
	case strings.HasPrefix(payload, "btn-race|"):
		return 203
	case strings.HasPrefix(payload, "btn-flame|"):
		return 208
	case strings.HasPrefix(payload, "btn-zen|"):
		return 114
	default:
		return 141
	}
}

func (a *App) renderOverlay() string {
	var out strings.Builder
	switch a.Overlay {
	case OverlayVimperator:
		// Code symbols, inline lenses, sidebar rows, and bottom sub-tabs render inline with fused
		// matching backgrounds. Remaining header/bottom-tab hints render on the adjacent border with
		// directional ▲ (pointing UP to header) or ▼ (pointing DOWN to bottom drawer) and matching color!
		// Collect row-1 protected badge intervals (panel-focus, panel-max, and maximized bottom-tab inline hints)
		// so row-0 header ▲ badges never overwrite panel focus or maximize hint badges on row 1!
		type colRange struct{ s, e int }
		var row1Protected []colRange
		for _, hb := range a.Hitboxes {
			if hb.Row == 1 && (hb.Kind == "panel-focus" || hb.Kind == "panel-max" || hb.Kind == "win-focus" || hb.Kind == "win-close" || hb.Kind == "wm-close" || hb.Kind == "bottom-tab") {
				row1Protected = append(row1Protected, colRange{hb.ColStart, hb.ColEnd})
			}
		}
		overlapsRow1 := func(s, e int) bool {
			for _, p := range row1Protected {
				if s <= p.e && e >= p.s {
					return true
				}
			}
			return false
		}

		for _, t := range a.VimpTargets {
			if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
				continue
			}
			if t.IsCode || t.IsLine {
				continue
			}
			if t.Line > 0 && isInlineLensPayload(t.Payload) {
				continue
			}
			if isInlineUIHintPayload(t.Payload) && (t.Line == 0 || strings.HasPrefix(t.Payload, "outline|")) {
				continue
			}
			if strings.HasPrefix(t.Payload, "bottom-tab|") && t.Row <= 1 {
				continue
			}
			drawRow := t.Row
			drawCol := t.Col
			var badge string
			if t.Row == 0 && a.Rows > 2 {
				// Header tabs & buttons: place color-matched ▲ badge on row 1 unless it would cover a row-1 panel badge.
				badge = a.formatColorBadge(t.Label, headerHintBgColor(t.Payload), "▲")
				badgeW := VisibleWidth(badge)
				if !overlapsRow1(drawCol, drawCol+badgeW-1) {
					drawRow = 1
				} else {
					drawRow = 0
					badge = a.formatColorBadge(t.Label, headerHintBgColor(t.Payload), "")
				}
			} else if a.Layout.BottomVisible && t.Row == a.Layout.BottomRect.Y && t.Row > 1 {
				// Bottom drawer tabs: place lavender ▼ badge on border directly above pointing DOWN!
				drawRow = t.Row - 1
				badge = a.formatColorBadge(t.Label, 141, "▼")
			} else {
				badge = a.formatHintBadge(t.Label, false)
			}
			if drawRow < 0 || drawRow >= a.Rows || drawCol < 0 || drawCol >= a.Cols-2 {
				continue
			}
			out.WriteString(fmt.Sprintf("\x1b[%d;%dH%s", drawRow+1, drawCol+1, badge))
		}
		return out.String()

	case OverlayGotoFile, OverlayGotoSymbol, OverlayRefs, OverlayBuffers, OverlayTargets, OverlaySearchEverywhere:
		title := " Go to File (Space f) "
		var items []PaletteItem
		if a.Overlay == OverlaySearchEverywhere {
			items = a.filteredSearchEverywhereItems()
			title = fmt.Sprintf(" Search Everywhere (%d) ", len(items))
		} else {
			items = a.filteredPaletteItems()
			if a.Overlay == OverlayGotoSymbol {
				title = " Go to Symbol "
			} else if a.Overlay == OverlayRefs {
				title = fmt.Sprintf(" References: %s (%d) ", a.RefsSymbol, len(a.PaletteItems))
			} else if a.Overlay == OverlayBuffers {
				title = fmt.Sprintf(" Buffers (%d) ", len(a.PaletteItems))
			} else if a.Overlay == OverlayTargets {
				title = fmt.Sprintf(" Targets (%d) ", len(a.PaletteItems))
			}
		}
		w := minInt(84, a.Cols-6)
		h := minInt(16, maxInt(6, len(items)+4))
		x := (a.Cols - w) / 2
		y := 3
		a.renderModal(&out, x, y, w, h, title, func(innerW, innerH int) []string {
			rows := []string{ui.PromptInput("\x1b[38;5;81m>\x1b[0m", a.OverlayQuery, "\x1b[48;5;81m")}
			maxList := maxInt(1, innerH-1)
			start := 0
			if a.OverlayIdx >= maxList {
				start = a.OverlayIdx - maxList + 1
			}
			for i := start; i < len(items) && len(rows) < innerH; i++ {
				it := items[i]
				lblStyled := it.Label
				if qTrim := strings.TrimSpace(a.OverlayQuery); qTrim != "" {
					if res := fuzzy.ScoreFields(qTrim, it.Label, it.Detail, it.Category); len(res.Positions) > 0 {
						lblStyled = fuzzy.HighlightMatches(it.Label, res.Positions, "", "\x1b[1;38;5;51;4m")
					}
				}
				pad := strings.Repeat(" ", maxInt(1, 32-utf8.RuneCountInString(it.Label)))
				styled := fmt.Sprintf(" \x1b[38;5;141m[%-8s]\x1b[0m %s%s\x1b[38;5;244m%s\x1b[0m", it.Category, lblStyled, pad, it.Detail)
				rows = append(rows, ui.ListRow(styled, "", innerW, i == a.OverlayIdx, true, false, ""))
			}
			return rows
		})
		return out.String()

	case OverlayFind:
		w := minInt(56, a.Cols-6)
		x := (a.Cols - w) / 2
		prompt := "/"
		if !a.SearchForward {
			prompt = "?"
		}
		a.renderModal(&out, x, 3, w, 4, " Search (n/N next/prev) ", func(innerW, innerH int) []string {
			return []string{ui.PromptInput("\x1b[1;38;5;221m"+prompt+"\x1b[0m", a.OverlayQuery, "\x1b[48;5;221m")}
		})
		return out.String()

	case OverlayGotoLine:
		w := minInt(42, a.Cols-6)
		x := (a.Cols - w) / 2
		a.renderModal(&out, x, 3, w, 4, " Go to Line ", func(innerW, innerH int) []string {
			return []string{ui.PromptInput("\x1b[38;5;81mLine #:\x1b[0m", a.OverlayQuery, "\x1b[48;5;81m")}
		})
		return out.String()

	case OverlayHover:
		if a.HoverDoc == nil {
			return ""
		}
		w := minInt(78, a.Cols-6)
		innerW := maxInt(20, w-4)
		wrappedDoc := wrapHoverText(a.HoverDoc.Doc, innerW-2, 7)
		signature := hoverSignatureRows(a.HoverDoc.Signature, 10)
		modalH := clampInt(len(signature)+len(wrappedDoc)+4, 7, minInt(22, a.Rows-6))
		x := (a.Cols - w) / 2
		y := 4
		a.renderModal(&out, x, y, w, modalH, " Docs · "+a.HoverDoc.Name+" ", func(inW, inH int) []string {
			src := "Go stdlib"
			stdRoot := analysis.GoRootSrcDir(a.FS)
			if a.HoverDoc.FilePath != "" {
				if strings.HasPrefix(a.HoverDoc.FilePath, stdRoot+"/") {
					ver := analysis.ReadGoVersion(a.FS, stdRoot)
					if ver != "" {
						src = fmt.Sprintf("%s · %s:%d", ver, strings.TrimPrefix(a.HoverDoc.FilePath, stdRoot+"/"), a.HoverDoc.Line)
					} else {
						src = fmt.Sprintf("GOROOT/src/%s:%d", strings.TrimPrefix(a.HoverDoc.FilePath, stdRoot+"/"), a.HoverDoc.Line)
					}
				} else {
					src = fmt.Sprintf("%s:%d", path.Base(a.HoverDoc.FilePath), a.HoverDoc.Line)
				}
			}
			var rows []string
			for _, ln := range signature {
				color := "\x1b[1;38;5;81m"
				if strings.HasPrefix(ln, "// ") {
					color = "\x1b[38;5;244m" // a note on the declaration
				}
				rows = append(rows, " "+color+ln+"\x1b[0m")
			}
			rows = append(rows, " \x1b[38;5;141mPackage:\x1b[0m "+a.HoverDoc.Package+"  \x1b[38;5;244m("+src+")\x1b[0m", "")
			for _, dl := range wrappedDoc {
				rows = append(rows, " "+dl)
			}
			return rows
		})
		return out.String()

	case OverlayComplete:
		w := minInt(64, a.Cols-6)
		h := minInt(11, len(a.Completions)+2)
		x, y := a.completionPopupPos(w, h)
		a.renderModal(&out, x, y, w, h, " Autocomplete ", func(innerW, innerH int) []string {
			var rows []string
			first := maxInt(0, a.OverlayIdx-innerH+1)
			for i := first; i < len(a.Completions); i++ {
				c := a.Completions[i]
				if len(rows) >= innerH {
					break
				}
				detail := strings.Join(strings.Fields(c.Detail), " ")
				if c.AddImport != "" {
					detail = strings.TrimSpace(detail + "  +import " + strconv.Quote(c.AddImport))
				}
				styled := fmt.Sprintf(" %s \x1b[38;5;117m%-18s\x1b[0m \x1b[38;5;245m%s\x1b[0m", completionKindBadge(c.Kind), c.Label, detail)
				rows = append(rows, ui.ListRow(styled, "", innerW, i == a.OverlayIdx, false, false, ""))
			}
			return rows
		})
		return out.String()

	case OverlayExCmd:
		items := a.filteredExCommands()
		w := minInt(82, a.Cols-6)
		visibleRows := minInt(14, maxInt(4, len(items)))
		h := minInt(a.Rows-6, visibleRows+5)
		x := (a.Cols - w) / 2
		y := maxInt(2, (a.Rows-h)/2)
		a.renderModal(&out, x, y, w, h, " Command Menu (:) ", func(innerW, innerH int) []string {
			rows := []string{
				" \x1b[1;38;5;220m:\x1b[0m" + a.commandLineText(),
				ui.HorizontalRule(innerW, ""),
			}
			start := 0
			maxList := innerH - 3
			if maxList < 1 {
				maxList = 1
			}
			if a.OverlayIdx >= maxList {
				start = a.OverlayIdx - maxList + 1
			}
			if len(items) == 0 {
				rows = append(rows, fmt.Sprintf(" \x1b[38;5;81mEnter\x1b[0m to execute \x1b[1;38;5;220m:%s\x1b[0m", a.OverlayQuery))
			} else {
				const descIndent = 28
				descW := maxInt(16, innerW-descIndent-1)
				for i := start; i < len(items) && len(rows) < innerH-1; i++ {
					it := items[i]
					selected := i == a.OverlayIdx
					cmdStyled := "\x1b[1;38;5;220m:" + it.Cmd + "\x1b[0m"
					if qTrim := strings.TrimSpace(a.OverlayQuery); qTrim != "" {
						if res := fuzzy.ScoreFields(qTrim, it.Cmd, it.Description, it.Category); len(res.Positions) > 0 {
							cmdStyled = "\x1b[1;38;5;220m:\x1b[0m" + fuzzy.HighlightMatches(it.Cmd, res.Positions, "\x1b[1;38;5;220m", "\x1b[1;38;5;51;4m")
						}
					}
					pad := strings.Repeat(" ", maxInt(1, 16-utf8.RuneCountInString(it.Cmd)))
					prefixStyled := fmt.Sprintf(" \x1b[38;5;141m[%-7s]\x1b[0m %s%s", it.Category, cmdStyled, pad)
					descLines := ui.WrapText(it.Description, descW)
					if len(descLines) == 0 {
						descLines = []string{""}
					}
					rows = append(rows, ui.ListRow(prefixStyled+"\x1b[38;5;252m"+descLines[0]+"\x1b[0m", "", innerW, selected, true, false, ""))
					for _, dl := range descLines[1:] {
						if len(rows) >= innerH-1 {
							break
						}
						cont := strings.Repeat(" ", descIndent) + dl
						if selected {
							rows = append(rows, ui.VariantANSI(ui.VariantPrimary)+ui.FitANSI(cont, innerW)+"\x1b[0m")
						} else {
							rows = append(rows, ui.FitANSI(strings.Repeat(" ", descIndent)+"\x1b[38;5;248m"+dl+"\x1b[0m", innerW))
						}
					}
				}
			}
			for len(rows) < innerH-1 {
				rows = append(rows, "")
			}
			rows = append(rows, " \x1b[38;5;245m:w · :q · :tabedit · :reg · :test · :flame · :git · :settings\x1b[0m")
			return rows
		})
		return out.String()

	case OverlayRegs:
		if a.Vim == nil {
			return ""
		}
		hints := a.Vim.FormatRegisterHints()
		w := minInt(74, a.Cols-6)
		h := minInt(16, maxInt(7, len(hints)+5))
		x := (a.Cols - w) / 2
		y := 3
		a.renderModal(&out, x, y, w, h, " Registers (:reg) ", func(innerW, innerH int) []string {
			var rows []string
			rows = append(rows, " \x1b[38;5;81mKeys:\x1b[0m \x1b[1;38;5;220m\"ayy\x1b[0m yank  \x1b[1;38;5;220m\"ap\x1b[0m paste  \x1b[1;38;5;220m\"0p\x1b[0m last yank  \x1b[1;38;5;220m\"+p\x1b[0m clip")
			rows = append(rows, ui.HorizontalRule(innerW, ""))
			for _, h := range hints {
				if len(rows) >= innerH {
					break
				}
				rows = append(rows, fmt.Sprintf(" \x1b[1;48;5;220;38;5;16m \"%s \x1b[0m  \x1b[38;5;252m%s\x1b[0m", h.Key, h.Label))
			}
			return rows
		})
		return out.String()
	case OverlayCodeActions:
		return a.renderCodeActionsOverlay()

	case OverlayRename:
		return a.renderRenameOverlay()

	case OverlayFindInFiles:
		return a.renderFindInFiles()

	case OverlaySettings:
		return a.renderSettingsOverlay()

	case OverlayBgTasks:
		return a.renderBgTasksOverlay()

	case OverlayCallHierarchy:
		return a.renderCallHierarchyOverlay()

	case OverlayImplementations:
		return a.renderImplementationsOverlay()

	case OverlayLocalHistory:
		return a.renderLocalHistoryOverlay()

	case OverlayDebugEval:
		return a.renderDebugEvalOverlay()

	case OverlayBreakpoints:
		return a.renderBreakpointsOverlay()

	case OverlayTodosBookmarks:
		return a.renderTodosBookmarksOverlay()

	case OverlayRecentLocations:
		return a.renderRecentLocationsOverlay()

	case OverlayDocScanProgress:
		return a.renderDocScanProgressOverlay()
	}
	return ""
}

func (a *App) renderHelixHintWindow() string {
	title, hints := editor.HelixHintMenu(a.HelixLeader)
	if a.HelixLeader == "panels" {
		title, hints = "PANELS (Space l)", nil
		for _, k := range panelKeys {
			hints = append(hints, editor.HelixHint{Key: k.key, Label: k.label})
		}
		hints = append(hints, editor.HelixHint{Key: "q", Label: "Close This Pane"}, editor.HelixHint{Key: "w", Label: "Window Mode"},
			editor.HelixHint{Key: "r", Label: "Reset Layout"})
	}
	// As many columns as it takes to show every key: a list that is cut at the bottom hides
	// the keys below, and the menu is there to tell them.
	maxRows := maxInt(2, a.Rows-7) // no dialog is lower than two rows within its frame
	cols := (len(hints) + maxRows - 1) / maxRows
	w := minInt(56, a.Cols-6)
	cellW := w - 2
	if cols > 1 {
		cellW = 0
		for _, h := range hints {
			cellW = maxInt(cellW, VisibleWidth(h.Label)+6)
		}
		room := maxInt(1, a.Cols-6-2)
		if cols*cellW > room {
			cellW = maxInt(14, room/cols) // labels are cut before keys are left out
			cols = maxInt(1, minInt(cols, room/cellW))
		}
		w = cols*cellW + 2
	}
	perCol := minInt(maxRows, (len(hints)+cols-1)/cols)
	if hidden := len(hints) - perCol*cols; hidden > 0 {
		title = fmt.Sprintf("%s (+%d)", title, hidden)
	}
	h := perCol + 2
	x := maxInt(2, a.Cols-w-3)
	y := maxInt(2, a.Rows-h-3)
	var out strings.Builder
	a.renderModal(&out, x, y, w, h, " "+title+" ", func(innerW, innerH int) []string {
		var rows []string
		for r := 0; r < perCol && r < innerH; r++ {
			var row strings.Builder
			for c := 0; c < cols; c++ {
				i := c*perCol + r
				if i >= len(hints) {
					break
				}
				key := hints[i].Key
				if key == " " {
					key = "␣"
				}
				cell := fmt.Sprintf(" \x1b[1;38;5;220m%-3s\x1b[0m \x1b[38;5;252m%s\x1b[0m", key, hints[i].Label)
				if cols > 1 {
					cell = FitANSI(cell, cellW-1) + " " // a label that is cut does not run into the next key
				}
				row.WriteString(cell)
			}
			rows = append(rows, row.String())
		}
		return rows
	})
	return out.String()
}

func (a *App) renderVimRegisterHintWindow() string {
	if a.Vim == nil {
		return ""
	}
	hints := a.Vim.FormatRegisterHints()
	w := minInt(66, a.Cols-6)
	h := minInt(13, len(hints)+3)
	x := maxInt(2, a.Cols-w-3)
	y := maxInt(2, a.Rows-h-3)
	var out strings.Builder
	a.renderModal(&out, x, y, w, h, ` Registers (") `, func(innerW, innerH int) []string {
		var rows []string
		for _, h := range hints {
			if len(rows) >= innerH-1 {
				break
			}
			rows = append(rows, fmt.Sprintf(" \x1b[1;38;5;220m\"%-3s\x1b[0m \x1b[38;5;252m%s\x1b[0m", h.Key, h.Label))
		}
		rows = append(rows, " \x1b[38;5;245m\"ayy yank · \"ap paste · \"0p last yank · Esc cancel\x1b[0m")
		return rows
	})
	return out.String()
}

func (a *App) write(s string) {
	if a.CB.Write != nil {
		a.CB.Write(s)
	}
}

// hoverSignatureRows are the lines of a declaration as the Docs popup shows them, a row each: no
// more than most of them, of which the notes at its end are kept.
func hoverSignatureRows(signature string, most int) []string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(signature), "\t", "    "), "\n")
	notes := 0
	for notes < len(lines)-1 && strings.HasPrefix(lines[len(lines)-1-notes], "// ") {
		notes++
	}
	if len(lines) > most {
		cut := append([]string{}, lines[:maxInt(1, most-notes-1)]...)
		lines = append(append(cut, "    …"), lines[len(lines)-notes:]...)
	}
	return lines
}

func wrapHoverText(text string, maxW, maxLines int) []string {
	if maxW < 12 {
		maxW = 12
	}
	if maxLines < 1 {
		maxLines = 1
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return []string{"(no documentation comment)"}
	}
	var out []string
	for _, para := range strings.Split(text, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			continue
		}
		cur := words[0]
		for _, w := range words[1:] {
			if len(cur)+1+len(w) <= maxW {
				cur += " " + w
			} else {
				out = append(out, cur)
				if len(out) >= maxLines {
					out[len(out)-1] = strings.TrimRight(out[len(out)-1], ".,; ") + "…"
					return out
				}
				cur = w
			}
		}
		out = append(out, cur)
		if len(out) >= maxLines {
			return out
		}
	}
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
