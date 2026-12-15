package tui

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/fuzzy"
	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/vimperator"
)

func (a *App) ShowHoverDocs() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	doc := a.sem().Hover(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	if doc == nil {
		word := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		a.StatusMsg = fmt.Sprintf("No GoDoc found for %q", word)
		return
	}
	a.HoverDoc = doc
	a.Overlay = OverlayHover
}

func (a *App) GotoDefinition() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	sym := a.sem().Definition(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	if sym == nil {
		word := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		a.StatusMsg = fmt.Sprintf("Definition not found for %q", word)
		return
	}
	a.jumpToSymbol(buf, sym)
}

// GotoTypeDefinition jumps to the declaration of the type of the expression at the cursor.
func (a *App) GotoTypeDefinition() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	sym := a.sem().TypeDefinition(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	if sym == nil {
		a.StatusMsg = "No type declaration to go to from here"
		return
	}
	a.jumpToSymbol(buf, sym)
}

// jumpToSymbol opens the declaration of sym, remembering where the jump was made from.
func (a *App) jumpToSymbol(from *editor.Buffer, sym *analysis.Symbol) {
	// What is built into a language is known by its documentation only: print in Python,
	// printf where its header is not installed. A jump to it opened a tab without a file.
	if sym.FilePath == "" || !a.FS.Exists(sym.FilePath) {
		a.StatusMsg = fmt.Sprintf("%s is built in: there is no source to go to  [K Docs]", sym.Name)
		return
	}
	a.rememberPlace(from)
	a.OpenFile(sym.FilePath)
	if nextBuf := a.ActiveBuffer(); nextBuf != nil {
		nextBuf.Cursor = editor.Pos{Line: maxInt(0, sym.Line-1), Col: maxInt(0, sym.Col-1)}
		nextBuf.Clamp()
		nextBuf.EnsureVisible(a.editorViewportHeight())
		a.syncActiveWindowFromBuffer()
	}
	loc := filepath.Base(sym.FilePath)
	if name, ok := a.stdlibName(sym.FilePath); ok {
		loc = "stdlib/" + name
	}
	a.StatusMsg = fmt.Sprintf("Jumped to %s (%s:%d)  [gb Back]", sym.Name, loc, sym.Line)
}

// stdlibName returns the name of a file of Go's standard library, from the folder that holds it all.
func (a *App) stdlibName(fp string) (name string, ok bool) {
	rest, ok := fs.Inside(analysis.GoRootSrcDir(a.FS), fp)
	return filepath.ToSlash(rest), ok
}

func (a *App) OpenStdlibBrowser(pkgArg string) {
	pkgArg = strings.TrimSpace(pkgArg)
	stdRoot := analysis.GoRootSrcDir(a.FS)
	if pkgArg != "" {
		if buf := a.ActiveBuffer(); buf != nil {
			a.rememberPlace(buf)
		}
		// Allow direct file path like `:stdlib fmt/print.go`
		direct := filepath.Join(stdRoot, strings.TrimPrefix(pkgArg, "/"))
		if a.FS.Exists(direct) && !a.FS.IsDir(direct) {
			a.OpenFile(direct)
			a.StatusMsg = fmt.Sprintf("Opened Go stdlib %s  [gb Back]", fs.Rel(stdRoot, direct))
			return
		}
		if fp, ok := analysis.PrimaryPackageFile(a.FS, pkgArg); ok {
			a.OpenFile(fp)
			a.StatusMsg = fmt.Sprintf("Opened Go stdlib %s (%s)  [gb Back]", pkgArg, fs.Rel(stdRoot, fp))
			return
		}
		a.StatusMsg = fmt.Sprintf("Go stdlib package not found: %q (try :stdlib fmt, strings, net/http)", pkgArg)
		return
	}
	pkgs := analysis.ListStdlibPackages(a.FS)
	if len(pkgs) == 0 {
		a.StatusMsg = "Go is not installed, or not its sources"
		return
	}
	a.Overlay = OverlayGotoFile
	a.OverlayQuery = ""
	a.OverlayIdx = 0
	a.PaletteItems = nil
	for _, pkg := range pkgs {
		if fp, ok := analysis.PrimaryPackageFile(a.FS, pkg); ok {
			a.PaletteItems = append(a.PaletteItems, PaletteItem{
				ID:       "stdlib:" + pkg,
				Label:    pkg,
				Detail:   "GOROOT/src/" + fs.Rel(stdRoot, fp),
				Category: "Stdlib",
				FilePath: fp,
			})
		}
	}
	a.StatusMsg = fmt.Sprintf("Go stdlib (%d packages in %s)", len(a.PaletteItems), stdRoot)
	a.tip("STDLIB", "Enter", "Open", "Esc", "Close")
}

// RescanStdlibDocs launches an asynchronous scan of the workspace, CMake/Make library headers,
// installed GOROOT/src Go stdlib, Python 3 inspect, and system C headers while showing a live
// progress modal with an "In Background" button.
func (a *App) RescanStdlibDocs() {
	a.StartAsyncDocScan(false)
}

// RunDoctor executes cross-OS native toolchain diagnostics and shows the report in the Output panel.
func (a *App) RunDoctor() {
	rep := platform.RunDoctor()
	a.BottomVisible = true
	a.BottomTab = "output"
	txt := strings.TrimRight(platform.FormatDoctorText(rep, false), "\n")
	a.OutputLines = strings.Split(txt, "\n")
	if len(rep.MissingRequired) == 0 {
		a.StatusMsg = fmt.Sprintf("Doctor (%s): %d/%d checks green — all required toolchains ready ✓", rep.Host, rep.ReadyCount, rep.TotalCount)
	} else {
		a.StatusMsg = fmt.Sprintf("Doctor (%s): %d/%d ready · missing: %s", rep.Host, rep.ReadyCount, rep.TotalCount, strings.Join(rep.MissingRequired, ", "))
	}
}

func (a *App) NavigateBack() {
	if len(a.JumpBackStack) == 0 {
		return
	}
	prev := a.JumpBackStack[len(a.JumpBackStack)-1]
	a.JumpBackStack = a.JumpBackStack[:len(a.JumpBackStack)-1]
	a.OpenFile(prev.File)
	if buf := a.ActiveBuffer(); buf != nil {
		buf.Cursor = editor.Pos{Line: maxInt(0, prev.Line-1), Col: prev.Col}
		buf.Clamp() // the file may have changed since
		buf.EnsureVisible(a.editorViewportHeight())
		a.StatusMsg = fmt.Sprintf("Back to %s:%d", filepath.Base(prev.File), buf.Cursor.Line+1)
	}
}

// rememberPlace notes where the cursor is, to come back to after a jump: the line and the place
// in it.
func (a *App) rememberPlace(buf *editor.Buffer) {
	a.JumpBackStack = append(a.JumpBackStack, jumpPlace{File: buf.FilePath, Line: buf.Cursor.Line + 1, Col: buf.Cursor.Col})
}

func (a *App) ApplyQuickFix() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	// The problem on the cursor line comes first, then the others from the top.
	diags := append([]analysis.Diagnostic(nil), a.Diagnostics[a.ActiveFile]...)
	sort.SliceStable(diags, func(i, j int) bool {
		return diags[i].Line == buf.Cursor.Line+1 && diags[j].Line != buf.Cursor.Line+1
	})
	for _, d := range diags {
		if d.Code == "GO-IMPORT" {
			a.RunGoImports()
			return
		}
		if d.Fix != nil {
			a.applyFix(buf, d.Fix)
			return
		}
	}
	a.StatusMsg = "No automated quick fix on active file"
}

// applyFix changes a buffer as a diagnostic suggests.
func (a *App) applyFix(buf *editor.Buffer, fix *analysis.QuickFix) {
	next, ok := fix.Apply(buf.Lines)
	if !ok {
		a.StatusMsg = "The file has changed since: " + fix.Title
		return
	}
	a.recordLocalHistory(buf.FilePath, "before-quickfix", buf.Content())
	buf.PushUndo()
	buf.Lines = next
	buf.Dirty = true
	buf.Clamp()
	a.recordLocalHistory(buf.FilePath, "quickfix", buf.Content())
	a.reanalyzeActive()
	a.StatusMsg = "Applied Quick Fix: " + fix.Title
}

func (a *App) JumpFindMatch(delta int) {
	buf := a.ActiveBuffer()
	if buf == nil || a.FindQuery == "" {
		return
	}
	a.FindMatches = buf.FindAll(a.FindQuery)
	if len(a.FindMatches) == 0 {
		a.FindIdx = 0
		a.StatusMsg = fmt.Sprintf("Pattern not found: %q", a.FindQuery)
		return
	}

	cur := buf.Cursor
	n := len(a.FindMatches)
	wrapped := ""

	switch {
	case delta == 0:
		// Initial / or ? search from current cursor position.
		if a.SearchForward {
			found := -1
			for i, m := range a.FindMatches {
				if m.Line > cur.Line || (m.Line == cur.Line && m.Col >= cur.Col) {
					found = i
					break
				}
			}
			if found >= 0 {
				a.FindIdx = found
			} else {
				a.FindIdx = 0
				wrapped = " (wrapped to top)"
			}
		} else {
			found := -1
			for i := n - 1; i >= 0; i-- {
				m := a.FindMatches[i]
				if m.Line < cur.Line || (m.Line == cur.Line && m.Col+m.Length <= cur.Col) {
					found = i
					break
				}
			}
			if found >= 0 {
				a.FindIdx = found
			} else {
				a.FindIdx = n - 1
				wrapped = " (wrapped to bottom)"
			}
		}

	case delta > 0:
		// Search forward strictly after current cursor position.
		found := -1
		for i, m := range a.FindMatches {
			if m.Line > cur.Line || (m.Line == cur.Line && m.Col > cur.Col) {
				found = i
				break
			}
		}
		if found >= 0 {
			a.FindIdx = (found + delta - 1) % n
		} else {
			a.FindIdx = (delta - 1) % n
			wrapped = " (wrapped to top)"
		}

	default: // delta < 0
		// Search backward strictly before current cursor position.
		steps := -delta
		found := -1
		for i := n - 1; i >= 0; i-- {
			m := a.FindMatches[i]
			if m.Line < cur.Line || (m.Line == cur.Line && m.Col+m.Length <= cur.Col) {
				found = i
				break
			}
		}
		if found >= 0 {
			a.FindIdx = ((found-(steps-1))%n + n) % n
		} else {
			a.FindIdx = ((n-steps)%n + n) % n
			wrapped = " (wrapped to bottom)"
		}
	}

	m := a.FindMatches[a.FindIdx]
	buf.Cursor = editor.Pos{Line: m.Line, Col: m.Col}
	buf.EnsureVisible(a.editorViewportHeight())
	a.syncActiveWindowFromBuffer()
	a.StatusMsg = fmt.Sprintf("Match %d/%d for %q%s", a.FindIdx+1, n, a.FindQuery, wrapped)
}

// --- Goto File / Goto Symbol / Find References ---

func (a *App) OpenGotoFile() {
	a.Overlay = OverlayGotoFile
	a.OverlayQuery = ""
	a.OverlayIdx = 0
	a.PaletteItems = nil
	for _, f := range a.Files {
		rel := a.relPath(f)
		a.PaletteItems = append(a.PaletteItems, PaletteItem{
			ID:       "file:" + f,
			Label:    filepath.Base(f),
			Detail:   rel,
			Category: "File",
			FilePath: f,
		})
	}
}

func (a *App) OpenGotoSymbol() {
	a.Overlay = OverlayGotoSymbol
	a.OverlayQuery = ""
	a.OverlayIdx = 0
	a.PaletteItems = nil
	if a.Index != nil {
		for _, s := range a.Index.Symbols {
			a.PaletteItems = append(a.PaletteItems, PaletteItem{
				ID:       "sym:" + s.Name,
				Label:    s.Name,
				Detail:   fmt.Sprintf("%s · %s:%d", s.Kind, filepath.Base(s.FilePath), s.Line),
				Category: string(s.Kind),
				FilePath: s.FilePath,
				Line:     s.Line,
			})
		}
	}
}

func (a *App) filteredPaletteItems() []PaletteItem {
	q := strings.TrimSpace(a.OverlayQuery)
	if q == "" {
		return a.PaletteItems
	}
	type scoredPalette struct {
		item  PaletteItem
		score int
	}
	var scored []scoredPalette
	for _, it := range a.PaletteItems {
		if res := fuzzy.ScoreFields(q, it.Label, it.Detail, it.Category); res.Matched {
			scored = append(scored, scoredPalette{item: it, score: res.Score})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	out := make([]PaletteItem, len(scored))
	for i, s := range scored {
		out[i] = s.item
	}
	return out
}

func (a *App) executePaletteItem(it PaletteItem) {
	switch {
	case it.ID == "open-file" || strings.HasPrefix(it.ID, "file:") || strings.HasPrefix(it.ID, "stdlib:"):
		a.OpenFile(it.FilePath)
	case strings.HasPrefix(it.ID, "target:"):
		kind, name, _ := strings.Cut(strings.TrimPrefix(it.ID, "target:"), ":")
		a.buildTarget(kind, name)
	case strings.HasPrefix(it.ID, "sym:"):
		a.OpenFile(it.FilePath)
		if buf := a.ActiveBuffer(); buf != nil && it.Line > 0 {
			buf.Cursor = editor.Pos{Line: it.Line - 1, Col: 0}
			buf.EnsureVisible(a.editorViewportHeight())
		}
	case strings.HasPrefix(it.ID, "ref:"):
		if curBuf := a.ActiveBuffer(); curBuf != nil {
			a.rememberPlace(curBuf)
		}
		a.OpenFile(it.FilePath)
		a.foundIdx = slices.Index(a.found, it)
		if buf := a.ActiveBuffer(); buf != nil && it.Line > 0 {
			buf.Cursor = editor.Pos{Line: lineNear(buf, it.Line, it.Detail) - 1, Col: maxInt(0, it.Col-1)}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
		}
	}
}

// searchWithin is how long finding all uses of something may take.
const searchWithin = 30 * time.Second

// OpenFindReferences lists the uses of the symbol at the cursor: of that very declaration, if what
// understands the language is there, and not of everything with the same name.
func (a *App) OpenFindReferences() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	sem, fp, src, at := a.sem(), buf.FilePath, buf.Content(), buf.Cursor
	sem.Wait = searchWithin
	var name string
	var refs []analysis.SemReference
	a.soon("references", "reference search", func() error {
		name, refs = sem.References(fp, src, at.Line, at.Col)
		return nil
	}, func(err error) {
		switch {
		case err != nil:
			a.StatusMsg = "References: " + err.Error()
		case name == "":
			a.StatusMsg = "Place cursor on a symbol to find references"
		default:
			a.showReferences(name, refs)
		}
	})
}

func (a *App) showReferences(name string, refs []analysis.SemReference) {
	if len(refs) == 0 {
		a.StatusMsg = fmt.Sprintf("No references found for %q", name)
		return
	}
	a.RefsSymbol = name
	a.Overlay = OverlayRefs
	a.OverlayQuery = ""
	a.OverlayIdx = 0
	a.PaletteItems = nil
	files := map[string]bool{}
	for i, r := range refs {
		files[r.FilePath] = true
		label := fmt.Sprintf("%s:%d", filepath.Base(r.FilePath), r.Line)
		switch {
		case r.Decl:
			label += " · declaration"
		case r.Func != "":
			label += " · " + r.Func
		}
		a.PaletteItems = append(a.PaletteItems, PaletteItem{
			ID:       fmt.Sprintf("ref:%d", i),
			Label:    label,
			Detail:   r.Preview,
			Category: "Ref",
			FilePath: r.FilePath,
			Line:     r.Line,
			Col:      r.Col,
		})
	}
	a.found, a.foundIdx = slices.Clone(a.PaletteItems), -1
	a.StatusMsg = fmt.Sprintf("Found %d references to %q in %d file(s)", len(refs), name, len(files))
}

// JumpRelativeDeclaration hops to the previous (-1) or next (+1) func/method/type declaration in the active file.
func (a *App) JumpRelativeDeclaration(delta int) {
	buf := a.ActiveBuffer()
	if buf == nil || a.Index == nil {
		return
	}
	syms := a.Index.ByFile[buf.FilePath]
	var declLines []analysis.Symbol
	for _, s := range syms {
		if s.Kind == analysis.SymFunc || s.Kind == analysis.SymMethod || s.Kind == analysis.SymStruct || s.Kind == analysis.SymInterface || s.Kind == analysis.SymType {
			declLines = append(declLines, s)
		}
	}
	if len(declLines) == 0 {
		return
	}
	sort.Slice(declLines, func(i, j int) bool { return declLines[i].Line < declLines[j].Line })
	curLine := buf.Cursor.Line + 1
	var target *analysis.Symbol
	if delta > 0 {
		for i := range declLines {
			if declLines[i].Line > curLine {
				target = &declLines[i]
				break
			}
		}
		if target == nil {
			target = &declLines[0]
		}
	} else {
		for i := len(declLines) - 1; i >= 0; i-- {
			if declLines[i].Line < curLine {
				target = &declLines[i]
				break
			}
		}
		if target == nil {
			target = &declLines[len(declLines)-1]
		}
	}
	a.rememberPlace(buf)
	buf.Cursor = editor.Pos{Line: maxInt(0, target.Line-1), Col: maxInt(0, target.Col-1)}
	buf.Clamp()
	buf.EnsureVisible(a.editorViewportHeight())
	a.StatusMsg = fmt.Sprintf("Jumped to %s %s (%s:%d)", target.Kind, target.Name, filepath.Base(buf.FilePath), target.Line)
}

// --- Vimperator Jump Hints (Full Code Symbols + UI Controls) ---

func (a *App) ActivateVimperator() {
	var targets []vimperator.HintTarget
	lineHintNum := 0

	// 1. Collect 1-based numeric line hints (1, 2, 3, ...) and visible code token hints across every visible editor viewport.
	if a.Layout.EditorRect.W > 0 && a.Layout.EditorRect.H > 0 {
		if a.ZenMode {
			if buf := a.ActiveBuffer(); buf != nil {
				ed := a.Layout.EditorRect
				visH := a.editorViewportHeight()
				codeOriginCol := ed.X + a.zenGutterWidth()
				maxCodeScreenCol := ed.X + ed.W - 3
				winIDStr := strconv.Itoa(a.ActiveWinID)
				for i, lineIdx := range buf.VisibleLines(buf.ScrollTop, visH) {
					screenRow := ed.Y + i
					lineHintNum++
					targets = append(targets, vimperator.HintTarget{
						Label:   strconv.Itoa(lineHintNum),
						Row:     screenRow,
						Col:     ed.X,
						Action:  vimperator.ActionJumpLine,
						Payload: winIDStr,
						Line:    lineIdx,
						IsLine:  true,
					})
					tokens := vimperator.ExtractVisibleCodeTokens(buf.Lines[lineIdx])
					for _, tok := range tokens {
						col := codeOriginCol + tok.DisplayCol
						if col < codeOriginCol || col >= maxCodeScreenCol {
							continue
						}
						targets = append(targets, vimperator.HintTarget{
							Row:        screenRow,
							Col:        col,
							Action:     vimperator.ActionJumpCode,
							Payload:    winIDStr,
							Line:       lineIdx,
							CodeCol:    tok.RawCol,
							DisplayCol: tok.DisplayCol,
							Symbol:     tok.Symbol,
							IsCode:     true,
						})
					}
				}
			}
		} else {
			a.syncActiveWindowFromBuffer()
			a.syncWMLayout()
			// Order active window first so line hint "1" always begins at the top visible line of the focused editor!
			allWins := a.allWindows()
			orderedWins := make([]*EditorWindow, 0, len(allWins))
			for _, w := range allWins {
				if w.ID == a.ActiveWinID {
					orderedWins = append(orderedWins, w)
				}
			}
			for _, w := range allWins {
				if w.ID != a.ActiveWinID {
					orderedWins = append(orderedWins, w)
				}
			}
			for _, win := range orderedWins {
				if a.WM != nil {
					if n := a.WM.FindByPaneID(editorPaneID(win.ID)); n == nil || !n.Visible {
						continue
					}
				}
				if win.Rect.W < 14 || win.Rect.H < 3 || win.FilePath == "" {
					continue
				}
				buf := a.Buffers[win.FilePath]
				if buf == nil {
					continue
				}
				visH := maxInt(1, win.Rect.H-2)
				gutterW := 8
				if a.Settings.LineNumbers == "off" {
					gutterW = 4
				}
				codeOriginCol := win.Rect.X + 1 + gutterW
				maxCodeScreenCol := win.Rect.X + win.Rect.W - 3
				winIDStr := strconv.Itoa(win.ID)
				for i, lineIdx := range buf.VisibleLines(win.ScrollTop, visH) {
					screenRow := win.Rect.Y + 1 + i
					lineHintNum++
					targets = append(targets, vimperator.HintTarget{
						Label:   strconv.Itoa(lineHintNum),
						Row:     screenRow,
						Col:     win.Rect.X + 1,
						Action:  vimperator.ActionJumpLine,
						Payload: winIDStr,
						Line:    lineIdx,
						IsLine:  true,
					})
					tokens := vimperator.ExtractVisibleCodeTokens(buf.Lines[lineIdx])
					for _, tok := range tokens {
						col := codeOriginCol + tok.DisplayCol
						if col < codeOriginCol || col >= maxCodeScreenCol {
							continue
						}
						targets = append(targets, vimperator.HintTarget{
							Row:        screenRow,
							Col:        col,
							Action:     vimperator.ActionJumpCode,
							Payload:    winIDStr,
							Line:       lineIdx,
							CodeCol:    tok.RawCol,
							DisplayCol: tok.DisplayCol,
							Symbol:     tok.Symbol,
							IsCode:     true,
						})
					}
				}
			}
		}
	}

	// 2. Include ONLY currently visible UI elements (and in Zen Mode, ONLY inline code lenses — no header/chrome!).
	// Both f and F highlight the exact same unified set of visible targets.
	for _, hb := range a.Hitboxes {
		if hb.Row < 0 || hb.Row >= a.Rows || hb.ColStart < 0 || hb.ColStart >= a.Cols {
			continue
		}
		if hb.Kind == "modal-body" || hb.Kind == "notice-body" {
			continue
		}
		fullPayload := hb.Kind + "|" + hb.Payload
		if a.ZenMode {
			// In Zen Mode, ONLY highlight visible lines, code tokens, and inline code lenses!
			if hb.Line <= 0 || !isInlineLensPayload(fullPayload) {
				continue
			}
		}
		var act vimperator.HintAction
		switch hb.Kind {
		case "tab":
			act = vimperator.ActionClickTab
		case "explorer":
			act = vimperator.ActionOpenExplorer
		case "btn-run":
			act = vimperator.ActionRunTarget
		case "btn-debug":
			act = vimperator.ActionDebugTarget
		case "btn-bench":
			act = vimperator.ActionBenchTarget
		case "btn-race":
			act = vimperator.ActionRaceTarget
		case "bottom-tab":
			act = vimperator.ActionBottomTab
		default:
			act = vimperator.ActionClickButton
		}
		targets = append(targets, vimperator.HintTarget{
			Row:     hb.Row,
			Col:     hb.ColStart,
			Action:  act,
			Payload: fullPayload,
			Line:    hb.Line,
			IsCode:  false,
		})
	}

	if len(a.noticeRects) > 0 { // what a notice hides has no hint
		kept := targets[:0]
		for _, tg := range targets {
			if strings.HasPrefix(tg.Payload, "notice") || !a.underNotice(tg.Col, tg.Row) {
				kept = append(kept, tg)
			}
		}
		targets = kept
	}
	a.VimpTargets = vimperator.AssignLabels(targets)
	a.VimpPrefix = ""
	a.Overlay = OverlayVimperator
	if a.ZenMode {
		a.StatusMsg = fmt.Sprintf("HINTS (%d targets · lines 1-%d) — 1..N line · letters tokens & lenses · Enter after jump for Actions (Esc cancel)", len(a.VimpTargets), lineHintNum)
	} else {
		a.StatusMsg = fmt.Sprintf("HINTS (%d targets · lines 1-%d) — 1..N line · letters code/UI/lenses · Enter after jump for Actions (Esc cancel)", len(a.VimpTargets), lineHintNum)
	}
}

func firstNonWhitespaceCol(line string) int {
	for i := 0; i < len(line); i++ {
		if line[i] != ' ' && line[i] != '\t' {
			return i
		}
	}
	return 0
}

func (a *App) executeVimperatorTarget(t vimperator.HintTarget) {
	// 1. Numeric line target (1..N) -> jump cursor cleanly to first non-blank char on target line
	if t.Action == vimperator.ActionJumpLine || t.IsLine {
		if t.Payload != "" {
			if winID, err := strconv.Atoi(t.Payload); err == nil && winID != a.ActiveWinID {
				a.FocusWindow(winID)
			}
		}
		if buf := a.ActiveBuffer(); buf != nil && t.Line >= 0 && t.Line < len(buf.Lines) {
			a.rememberPlace(buf)
			a.Focus = "editor"
			buf.Anchor = nil
			if a.Vim != nil && (a.Vim.Mode == editor.VimVisual || a.Vim.Mode == editor.VimVisualLine) {
				a.Vim.Mode = editor.VimNormal
				a.VimMode = editor.VimNormal
			}
			buf.Cursor = editor.Pos{Line: t.Line, Col: firstNonWhitespaceCol(buf.Lines[t.Line])}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
			a.syncActiveWindowFromBuffer()
			a.StatusMsg = fmt.Sprintf("Jumped to line %d", t.Line+1)
			a.tip("LINE", "Enter", "Quick Actions", "V", "Select the Line")
		}
		return
	}

	// 2. Code token target -> jump cursor & highlight token cleanly (press Enter for Quick Actions: Def, Docs, Refs, Rename, Select...)
	if t.Action == vimperator.ActionJumpCode || t.Action == vimperator.ActionJumpCodeDef {
		if t.Payload != "" {
			if winID, err := strconv.Atoi(t.Payload); err == nil && winID != a.ActiveWinID {
				a.FocusWindow(winID)
			}
		}
		if buf := a.ActiveBuffer(); buf != nil {
			a.rememberPlace(buf)
			buf.Anchor = nil
			if a.Vim != nil && (a.Vim.Mode == editor.VimVisual || a.Vim.Mode == editor.VimVisualLine) {
				a.Vim.Mode = editor.VimNormal
				a.VimMode = editor.VimNormal
			}
			buf.Cursor = editor.Pos{Line: t.Line, Col: t.CodeCol}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
			a.syncActiveWindowFromBuffer()
			a.Focus = "editor"

			if doc := a.sem().Hover(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col); doc != nil {
				a.StatusMsg = fmt.Sprintf("Selected `%s` · %s", t.Symbol, doc.Signature)
			} else {
				a.StatusMsg = fmt.Sprintf("Selected `%s` (Ln %d, Col %d)", t.Symbol, t.Line+1, t.CodeCol+1)
			}
			a.tip("SYMBOL", "Enter", "Actions", "Space a", "The Same", "gd", "Definition", "K", "Docs")
		}
		return
	}

	// 3. UI Element / Lens target -> click / focus / execute target
	parts := strings.SplitN(t.Payload, "|", 2)
	if len(parts) == 2 {
		a.executeHitbox(Hitbox{Kind: parts[0], Payload: parts[1], Line: t.Line})
	}
}

// --- Full-Viewport ANSI Frame Renderer ---
