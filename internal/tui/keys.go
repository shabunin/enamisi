package tui

import (
	"charm-ide/internal/analysis"
	"charm-ide/internal/editor"
	"charm-ide/internal/vimperator"
	"fmt"
	"strconv"
	"strings"
)

func (a *App) handleIDEKey(raw string) {
	// 1. Vimperator Jump Hints Overlay intercepts digits (1..N editor lines), letters (code/UI/lenses), Enter/Space, and Esc
	if a.Overlay == OverlayVimperator {
		if raw == "\x1b" {
			a.Overlay = OverlayNone
			a.VimpPrefix = ""
			return
		}
		if raw == "\x7f" || raw == "\b" {
			if len(a.VimpPrefix) > 0 {
				a.VimpPrefix = a.VimpPrefix[:len(a.VimpPrefix)-1]
			}
			return
		}
		if raw == "\r" || raw == "\n" || raw == " " {
			if a.VimpPrefix != "" {
				_, exact := vimperator.FilterByPrefix(a.VimpTargets, a.VimpPrefix)
				if exact != nil {
					a.Overlay = OverlayNone
					a.VimpPrefix = ""
					a.executeVimperatorTarget(*exact)
					return
				}
			}
			return
		}
		// Numeric digits -> 1-based editor line hints (1, 2, 3, ...)
		if len(raw) == 1 && raw[0] >= '0' && raw[0] <= '9' {
			// Do not mix digits into an alphabetic prefix, and line numbers always start at 1
			if a.VimpPrefix == "" && raw[0] == '0' {
				return
			}
			if a.VimpPrefix != "" && (a.VimpPrefix[0] < '0' || a.VimpPrefix[0] > '9') {
				return
			}
			a.VimpPrefix += raw
			matches, exact := vimperator.FilterByPrefix(a.VimpTargets, a.VimpPrefix)
			if exact != nil && len(matches) == 1 {
				a.Overlay = OverlayNone
				a.VimpPrefix = ""
				a.executeVimperatorTarget(*exact)
				return
			}
			if len(matches) == 0 {
				a.Overlay = OverlayNone
				a.VimpPrefix = ""
				a.StatusMsg = "No matching line hint"
				return
			}
			if exact != nil {
				a.StatusMsg = fmt.Sprintf("HINTS [LINE %s] — Enter/Space jump now, or type next digit (%d matches · Esc cancel)", a.VimpPrefix, len(matches))
			}
			return
		}
		// Alphabetic keys -> code tokens, lenses, and visible UI elements
		if len(raw) == 1 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) {
			if a.VimpPrefix != "" && a.VimpPrefix[0] >= '0' && a.VimpPrefix[0] <= '9' {
				return
			}
			a.VimpPrefix += strings.ToLower(raw)
			matches, exact := vimperator.FilterByPrefix(a.VimpTargets, a.VimpPrefix)
			if exact != nil && len(matches) == 1 {
				a.Overlay = OverlayNone
				a.VimpPrefix = ""
				a.executeVimperatorTarget(*exact)
				return
			}
			if len(matches) == 0 {
				a.Overlay = OverlayNone
				a.VimpPrefix = ""
				a.StatusMsg = "No matching jump hint"
			}
		}
		return
	}

	// 2. Programs in the terminal get every key but the one that leaves it
	if a.paneHasKeyboard() {
		a.handlePaneKey(raw)
		return
	}

	// 2.5. Space l: the menu of the panels, the same wherever the focus is
	if a.HelixLeader == "panels" {
		a.HelixLeader = ""
		a.dispatchPanelsLeader(raw)
		return
	}

	// 3. Keys that work everywhere
	switch raw {
	case keyLeaveTerminal:
		if a.Overlay == OverlayNone {
			a.handleLeaveTerminalKey()
		}
		return
	case "\x1b[5~": // PageUp -> Scroll up 1 full page in whichever panel has focus
		if a.Overlay == OverlayFindInFiles {
			a.handleFindInFilesKey(raw)
		}
		if a.Overlay == OverlayNone {
			a.scrollFocusedPanel(-1)
		}
		return
	case "\x1b[6~": // PageDown -> Scroll down 1 full page in whichever panel has focus
		if a.Overlay == OverlayFindInFiles {
			a.handleFindInFilesKey(raw)
		}
		if a.Overlay == OverlayNone {
			a.scrollFocusedPanel(1)
		}
		return
	}

	// 3. Handle Active Overlays (Command Menu :, Goto File/Symbol, Find, Autocomplete, Hover, Regs)
	if a.Overlay != OverlayNone {
		a.handleOverlayKey(raw)
		return
	}

	// 3.5. Persistent WINDOW Mode (focus, move, resize, split, float, close across all panes including Terminal)
	if a.isWindowMode() {
		a.handleWindowModeKey(raw)
		return
	}

	// 5. Sidebar Focus (Docked Git Panel, Explorer File Tree & Symbol Outline)
	if a.Focus == "git" {
		a.handleGitPanelKey(raw)
		return
	}
	if a.Focus == "explorer" || a.Focus == "outline" {
		a.handleSidebarKey(raw)
		return
	}

	// 6. Non-terminal Bottom Panel & Tiled Tasks Pane Focus
	if a.Focus == "tasks" {
		a.handleTasksPanelKey(raw)
		return
	}
	if a.Focus == "bottom" {
		a.handleBottomPanelKey(raw)
		return
	}

	// 6.5. Empty Workspace (when every window has been closed)
	if a.Focus == "empty" || (a.WM != nil && a.WMInitialized && len(a.WM.Leaves()) == 0) {
		a.handleEmptyWorkspaceKey(raw)
		return
	}

	// 7. Pure Modal Editor Key Handling
	a.handleEditorKey(raw)
}

func (a *App) handleEmptyWorkspaceKey(raw string) {
	if a.HelixLeader == "space" {
		a.HelixLeader = ""
		a.dispatchSpaceLeader(raw)
		return
	}
	switch raw {
	case " ":
		a.HelixLeader = "space"
	case ":":
		a.OpenCommandMenu()
	case "f", "F":
		a.ActivateVimperator()
	case "1", "e":
		a.OpenEditorWindow(a.ActiveFile)
		a.StatusMsg = "Opened Editor window"
	case "2", "p":
		a.FocusPanel("explorer")
	case "3", "t":
		a.FocusPanel("terminal")
	case "4", "j":
		a.OpenBgTasks()
	case "r", "\r", "\n":
		a.resetWMTree(a.ActiveFile)
		a.StatusMsg = "Reset workspace layout"
	}
}

func (a *App) handleOverlayKey(raw string) {
	if raw == "\x1b" {
		if a.Overlay == OverlaySettings && a.SettingsFiltering {
			a.SettingsFiltering = false
			return
		}
		if a.Overlay == OverlayDocScanProgress && a.DocScan.Active {
			a.SendDocScanToBackground()
			return
		}
		if a.Overlay == OverlayFindInFiles && a.Find.confirm {
			a.Find.confirm = false
			return
		}
		a.Overlay = OverlayNone
		return
	}
	switch a.Overlay {
	case OverlaySettings:
		a.handleSettingsKey(raw)
		return

	case OverlayBgTasks:
		a.handleBgTasksKey(raw)
		return

	case OverlayCodeActions:
		a.handleCodeActionsKey(raw)
		return

	case OverlayRename:
		a.handleRenameKey(raw)
		return

	case OverlayCallHierarchy:
		a.handleCallHierarchyKey(raw)
		return

	case OverlayImplementations:
		a.handleImplementationsKey(raw)
		return

	case OverlayLocalHistory:
		a.handleLocalHistoryKey(raw)
		return

	case OverlayDebugEval:
		a.handleDebugEvalKey(raw)
		return

	case OverlayFindInFiles:
		a.handleFindInFilesKey(raw)
		return

	case OverlayBreakpoints:
		a.handleBreakpointsKey(raw)
		return

	case OverlayTodosBookmarks:
		a.handleTodosBookmarksKey(raw)
		return

	case OverlayRecentLocations:
		a.handleRecentLocationsKey(raw)
		return

	case OverlayDocScanProgress:
		a.handleDocScanProgressKey(raw)
		return

	case OverlayAbout:
		a.handleAboutKey(raw)
		return

	case OverlayHover:
		// Any key dismisses hover card
		a.Overlay = OverlayNone
		return

	case OverlayComplete:
		a.handleCompletionKey(raw)
		return

	case OverlayFind:
		switch raw {
		case "\r", "\n":
			if a.OverlayQuery != "" {
				a.FindQuery = a.OverlayQuery
			}
			a.Overlay = OverlayNone
			if a.FindQuery != "" {
				a.JumpFindMatch(0)
			}
		case "\x7f", "\b":
			if len(a.OverlayQuery) > 0 {
				a.OverlayQuery = dropLastRune(a.OverlayQuery)
			}
		default:
			if isTypedText(raw) {
				a.OverlayQuery += raw
			}
		}
		return

	case OverlayGotoLine:
		switch raw {
		case "\r", "\n":
			if ln, err := strconv.Atoi(strings.TrimSpace(a.OverlayQuery)); err == nil && ln > 0 {
				if buf := a.ActiveBuffer(); buf != nil {
					buf.Cursor = editor.Pos{Line: ln - 1, Col: 0}
					buf.Clamp()
					buf.EnsureVisible(a.editorViewportHeight())
				}
			}
			a.Overlay = OverlayNone
		case "\x7f", "\b":
			if len(a.OverlayQuery) > 0 {
				a.OverlayQuery = dropLastRune(a.OverlayQuery)
			}
		default:
			if len(raw) == 1 && raw[0] >= '0' && raw[0] <= '9' {
				a.OverlayQuery += raw
			}
		}
		return

	case OverlayRegs:
		// Esc, Enter, or q dismisses registers viewer
		if raw == "\r" || raw == "\n" || raw == "q" || raw == "\x1b" {
			a.Overlay = OverlayNone
		}
		return

	case OverlayExCmd:
		items := a.filteredExCommands()
		switch raw {
		case "\x1b[A": // Up
			if a.OverlayIdx > 0 {
				a.OverlayIdx--
			}
		case "\x1b[B": // Down
			if a.OverlayIdx < len(items)-1 {
				a.OverlayIdx++
			}
		case "\t": // Tab autocompletes selected command or file path
			if a.OverlayIdx >= 0 && a.OverlayIdx < len(items) && items[a.OverlayIdx].InsertText != "" {
				a.openCommandLine(items[a.OverlayIdx].InsertText)
			}
		case "\r", "\n":
			q := strings.TrimSpace(a.OverlayQuery)
			if q == "" && a.OverlayIdx >= 0 && a.OverlayIdx < len(items) {
				sel := items[a.OverlayIdx]
				if strings.HasSuffix(sel.InsertText, "/") || strings.HasSuffix(sel.InsertText, " ") {
					a.openCommandLine(sel.InsertText)
					return
				}
				q = sel.InsertText
			} else if q != "" && a.OverlayIdx >= 0 && a.OverlayIdx < len(items) {
				sel := items[a.OverlayIdx]
				// If user navigated with arrows, is completing a file arg, or typed a prefix of the top-ranked command (e.g. `:ze` -> `zen`), use selected item
				isFileArg := strings.HasPrefix(sel.InsertText, "tabedit ") || strings.HasPrefix(sel.InsertText, "tabe ") || strings.HasPrefix(sel.InsertText, "tabnew ") || strings.HasPrefix(sel.InsertText, "e ")
				isPrefixCmd := a.OverlayIdx == 0 && sel.Category != "Line" && !strings.Contains(q, " ") &&
					sel.InsertText != "" && !strings.HasSuffix(sel.InsertText, " ") && !strings.HasSuffix(sel.InsertText, "/") &&
					strings.HasPrefix(strings.ToLower(sel.InsertText), strings.ToLower(q))
				if a.OverlayIdx == 0 && isPrefixCmd {
					a.Overlay = OverlayNone
					if a.executeExCommand(q) { // a short name of another command, perhaps
						return
					}
				}
				if a.OverlayIdx == 0 && isFileArg {
					_, name, _ := strings.Cut(q, " ")
					isFileArg = !a.FS.Exists(a.FS.ResolvePath(a.ProjectRoot, strings.TrimSpace(name)))
				}
				if a.OverlayIdx > 0 || (isFileArg && sel.Category == "File") || isPrefixCmd {
					if sel.InsertText != "" {
						if strings.HasSuffix(sel.InsertText, "/") || strings.HasSuffix(sel.InsertText, " ") {
							a.openCommandLine(sel.InsertText)
							return
						}
						q = sel.InsertText
					}
				}
			}
			a.Overlay = OverlayNone
			if q != "" {
				a.executeExCommand(q)
			}
		default:
			a.editCommandLine(raw)
		}
		return

	case OverlayGotoFile, OverlayGotoSymbol, OverlayRefs, OverlayBuffers, OverlayTargets, OverlaySearchEverywhere:
		var filtered []PaletteItem
		if a.Overlay == OverlaySearchEverywhere {
			filtered = a.filteredSearchEverywhereItems()
		} else {
			filtered = a.filteredPaletteItems()
		}
		switch raw {
		case "\x1b[A":
			if a.OverlayIdx > 0 {
				a.OverlayIdx--
			}
		case "\x1b[B":
			if a.OverlayIdx < len(filtered)-1 {
				a.OverlayIdx++
			}
		case "\r", "\n":
			wasSearchEverywhere := a.Overlay == OverlaySearchEverywhere
			if a.OverlayIdx >= 0 && a.OverlayIdx < len(filtered) {
				chosen := filtered[a.OverlayIdx]
				a.Overlay = OverlayNone
				if wasSearchEverywhere || strings.HasPrefix(chosen.ID, "cmd:") || strings.HasPrefix(chosen.ID, "setting:") || strings.HasPrefix(chosen.ID, "bm:") || strings.HasPrefix(chosen.ID, "todo:") {
					a.executeSearchEverywhereItem(chosen)
				} else {
					a.executePaletteItem(chosen)
				}
			} else {
				a.Overlay = OverlayNone
			}
		case "\x7f", "\b":
			if len(a.OverlayQuery) > 0 {
				a.OverlayQuery = dropLastRune(a.OverlayQuery)
				a.OverlayIdx = 0
			}
		default:
			if isTypedText(raw) {
				a.OverlayQuery += raw
				a.OverlayIdx = 0
			}
		}
	}
}

func (a *App) handleEditorKey(raw string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		// No file is open, as after the only one was deleted: there is nothing to edit, but
		// the command line is there to open one. Every key was dropped here.
		if raw == ":" {
			a.OpenCommandMenu()
		}
		return
	}

	// Pure Modal Engine (NORMAL / INSERT / VISUAL / V-LINE / DEBUG)
	if a.Vim == nil {
		a.Vim = editor.NewVimState()
	}
	if a.Vim.Mode == editor.VimDebug {
		a.handleDebugModeKey(buf, raw)
		return
	}
	if a.Vim.Mode != editor.VimInsert {
		if !a.foldKey(buf, raw) {
			a.handleVimNormalOrVisual(buf, raw)
		}
		a.VimMode = a.Vim.Mode
		a.ensureBufVisible(buf)
		a.syncActiveWindowFromBuffer()
		return
	}

	// Escape leaves INSERT back to NORMAL
	if raw == "\x1b" {
		// What was typed for a block goes to its other lines, as part of the same change.
		if a.Vim.FinishBlockInsert(buf) {
			a.reanalyzeActive()
		}
		buf.BreakUndoGroup()
		a.Vim.FinishInsert()
		a.Vim.ClearPending()
		a.Vim.Mode = editor.VimNormal
		a.VimMode = editor.VimNormal
		if buf.Cursor.Col > 0 && buf.Cursor.Line >= 0 && buf.Cursor.Line < len(buf.Lines) {
			buf.Cursor.Col = editor.StepColLeft(buf.Lines[buf.Cursor.Line], buf.Cursor.Col, 1)
			buf.Clamp()
		}
		a.StatusMsg = "NORMAL"
		return
	}

	switch raw {
	case "\x00", "\x0e", "\x10": // Ctrl+Space, Ctrl+N, Ctrl+P
		a.TriggerAutocomplete()
		return
	}
	a.Vim.RecordInsertKey(raw)

	// INSERT mode typing & arrow movement
	switch raw {
	case "\x1b[A":
		buf.MoveCursor(-1, 0, false)
	case "\x1b[B":
		buf.MoveCursor(1, 0, false)
	case "\x1b[C":
		buf.MoveCursor(0, 1, false)
	case "\x1b[D":
		buf.MoveCursor(0, -1, false)
	case "\x1b[H":
		buf.MoveCursor(0, -buf.Cursor.Col, false)
	case "\x1b[F":
		buf.MoveCursor(0, len(buf.Lines[buf.Cursor.Line])-buf.Cursor.Col, false)
	case "\r", "\n":
		buf.InsertNewline()
		a.reanalyzeActive()
	case "\x7f", "\b":
		buf.Backspace()
		a.reanalyzeActive()
	case "\x1b[3~":
		buf.DeleteForward()
		a.reanalyzeActive()
	case "\t":
		if a.tryPostfixOnTab(buf) || a.completeOnTab(buf) {
			return
		}
		if a.Settings.ExpandTabs && !needsTabs(buf.FilePath) {
			buf.InsertText(strings.Repeat(" ", a.Settings.TabWidth))
		} else {
			if needsTabs(buf.FilePath) {
				buf.InsertText("\t")
			} else {
				buf.InsertText(buf.IndentUnit())
			}
		}
		a.reanalyzeActive()
	default:
		if isTypedText(raw) {
			buf.InsertChar(raw)
			a.reanalyzeActive()
			if raw == "." || raw == ">" {
				a.completeAfterDot(buf)
			}
		}
	}
	a.ensureBufVisible(buf)
}

func (a *App) handleVimNormalOrVisual(buf *editor.Buffer, raw string) {
	if a.Vim == nil {
		a.Vim = editor.NewVimState()
	}

	// Leader hint dispatch (`Space` and `g`, including `gt`, `[N]gt`, `gT`, `[N]gT`, `[N]gg`, `dgg`, `ygg`, `cgg`, `gc`, `gf`, `gi`, `gb`)
	if a.HelixLeader != "" {
		leader := a.HelixLeader
		a.HelixLeader = ""
		if raw == "\x1b" {
			a.Vim.ClearPending()
			return
		}
		if leader == "space" {
			a.dispatchSpaceLeader(raw)
			return
		}
		if leader == "g" {
			switch raw {
			case "n": // Helix Next Buffer in active window (`gn`)
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.NextTab(cnt, false)
			case "p": // Helix Previous Buffer in active window (`gp`)
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.PrevTab(cnt)
			case "j": // Page Down (`gj` or `[N]gj`) without Ctrl!
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.PageScroll(cnt, false)
			case "k": // Page Up (`gk` or `[N]gk`) without Ctrl!
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.PageScroll(-cnt, false)
			case "t": // Next tab (`gt`) or jump directly to 1-based tab N (`2gt`, `3gt`)!
				cnt := a.Vim.EffectiveCount()
				explicit := a.Vim.HasExplicitCount()
				a.Vim.ClearPending()
				a.NextTab(cnt, explicit)
			case "T": // Previous tab (`gT` or `[N]gT`)
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.PrevTab(cnt)
			case "g":
				target := 0
				if a.Vim.HasExplicitCount() {
					target = a.Vim.EffectiveCount() - 1
				}
				act := a.Vim.ApplyLineJump(buf, target)
				a.applyVimAction(buf, act)
			case "e":
				act := a.Vim.ApplyLineJump(buf, len(buf.Lines)-1)
				a.applyVimAction(buf, act)
			case "d":
				a.Vim.ClearPending()
				a.GotoDefinition()
			case "r":
				a.Vim.ClearPending()
				a.OpenFindReferences()
			case "y":
				a.Vim.ClearPending()
				a.GotoTypeDefinition()
			case "]", "[":
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				if raw == "[" {
					cnt = -cnt
				}
				a.nextFound(cnt)
			case "b":
				a.Vim.ClearPending()
				a.NavigateBack()
			case "c":
				a.Vim.ClearPending()
				a.StatusMsg = "Toggled " + a.toggleComment(buf) + " comment"
			case "f":
				a.Vim.ClearPending()
				a.RunGofmt()
			case "i":
				a.Vim.ClearPending()
				a.RunGoImports()
			case "I":
				a.Vim.ClearPending()
				a.OpenImplementations("")
			case "h":
				a.Vim.ClearPending()
				a.OpenCallHierarchy("")
			case "H":
				a.Vim.ClearPending()
				buf.Cursor.Col = 0
				buf.Clamp()
			case "l":
				a.Vim.ClearPending()
				buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
				buf.Clamp()
			default:
				a.Vim.ClearPending()
			}
			return
		}
		return
	}

	if a.macroKey(raw) {
		return
	}

	// JetBrains Structural AST Extend / Shrink Selection in Visual Mode (+ / = to extend, - to shrink)
	if (a.Vim.Mode == editor.VimVisual || a.Vim.Mode == editor.VimVisualLine) && a.Vim.PendingOp == 0 && a.Vim.PendingTextObj == 0 && a.Vim.PendingChar == 0 {
		if raw == "+" || raw == "=" {
			a.ExtendSelection()
			return
		}
		if raw == "-" {
			a.ShrinkSelection()
			return
		}
	}

	act := editor.ProcessVimKey(buf, a.Vim, raw)
	a.applyVimAction(buf, act)
}

func (a *App) applyVimAction(buf *editor.Buffer, act editor.VimAction) {
	a.VimMode = a.Vim.Mode
	if act.Modified {
		a.reanalyzeActive()
	}
	if act.CopiedText != "" {
		a.Clipboard = act.CopiedText
		a.Registers['"'] = act.CopiedText
		a.Registers['+'] = act.CopiedText
		if a.CB.CopyClip != nil {
			a.CB.CopyClip(act.CopiedText)
		}
	}
	if act.Status != "" {
		a.StatusMsg = act.Status
	}

	switch act.Special {
	case "helix-space":
		a.HelixLeader = "space"
	case "helix-g":
		a.HelixLeader = "g"
	case "vimperator":
		a.ActivateVimperator()
	case "prev-decl":
		a.JumpRelativeDeclaration(-1)
	case "next-decl":
		a.JumpRelativeDeclaration(1)
	case "hover-doc":
		a.ShowHoverDocs()
	case "code-actions":
		a.OpenCodeActions()
	case "ex-cmdline":
		a.OpenCommandMenu()
	case "show-regs":
		a.Overlay = OverlayRegs
	case "search-fwd":
		a.SearchForward = true
		a.Overlay = OverlayFind
		a.OverlayQuery = ""
	case "search-bwd":
		a.SearchForward = false
		a.Overlay = OverlayFind
		a.OverlayQuery = ""
	case "search-word-fwd", "search-word-bwd":
		word := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		if word != "" {
			a.FindQuery = word
			a.SearchForward = act.Special == "search-word-fwd"
			if a.SearchForward {
				a.JumpFindMatch(1)
			} else {
				a.JumpFindMatch(-1)
			}
		}
	case "find-next":
		if a.SearchForward {
			a.JumpFindMatch(1)
		} else {
			a.JumpFindMatch(-1)
		}
	case "find-prev":
		if a.SearchForward {
			a.JumpFindMatch(-1)
		} else {
			a.JumpFindMatch(1)
		}
	case "toggle-bookmark":
		a.ToggleBookmark("")
	case "extend-selection":
		a.ExtendSelection()
	case "shrink-selection":
		a.ShrinkSelection()
	default:
		if strings.HasPrefix(act.Special, "page-down:") {
			n, _ := strconv.Atoi(strings.TrimPrefix(act.Special, "page-down:"))
			if n < 1 {
				n = 1
			}
			a.PageScroll(n, false)
		} else if strings.HasPrefix(act.Special, "page-up:") {
			n, _ := strconv.Atoi(strings.TrimPrefix(act.Special, "page-up:"))
			if n < 1 {
				n = 1
			}
			a.PageScroll(-n, false)
		} else if strings.HasPrefix(act.Special, "half-page-down:") {
			n, _ := strconv.Atoi(strings.TrimPrefix(act.Special, "half-page-down:"))
			if n < 1 {
				n = 1
			}
			a.PageScroll(n, true)
		} else if strings.HasPrefix(act.Special, "half-page-up:") {
			n, _ := strconv.Atoi(strings.TrimPrefix(act.Special, "half-page-up:"))
			if n < 1 {
				n = 1
			}
			a.PageScroll(-n, true)
		}
	}
}

// PageScroll scrolls the active editor by full or half pages (used by gj, gk, PageUp, PageDown).
func (a *App) PageScroll(pages int, halfPage bool) {
	buf := a.ActiveBuffer()
	if buf == nil || len(buf.Lines) == 0 || pages == 0 {
		return
	}
	visH := a.editorViewportHeight()
	if visH < 4 {
		visH = 4
	}
	step := maxInt(1, visH-2)
	if halfPage {
		step = maxInt(1, visH/2)
	}
	delta := pages * step
	buf.Cursor.Line = buf.NextVisible(buf.Cursor.Line, delta) // a closed fold counts as a line
	buf.Cursor.Col = buf.FirstNonBlank(buf.Cursor.Line)
	maxScroll := maxInt(0, len(buf.Lines)-visH)
	buf.ScrollTop = clampInt(buf.NextVisible(buf.ScrollTop, delta), 0, maxScroll)
	buf.Clamp()
	buf.EnsureVisible(visH)

	// Keep Visual / Visual-Line selection anchor synced when paging
	if a.Vim != nil && (a.Vim.Mode == editor.VimVisual || a.Vim.Mode == editor.VimVisualLine) && buf.Anchor != nil {
		if a.Vim.Mode == editor.VimVisualLine {
			buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
		}
	}
	dir := "Page Down"
	if delta < 0 {
		dir = "Page Up"
	}
	a.StatusMsg = fmt.Sprintf("%s -> Line %d/%d", dir, buf.Cursor.Line+1, len(buf.Lines))
}
