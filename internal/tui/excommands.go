package tui

import (
	"charm-ide/internal/analysis"
	"charm-ide/internal/config"
	"charm-ide/internal/debugger"
	"charm-ide/internal/editor"
	"charm-ide/internal/fuzzy"
	"charm-ide/internal/testrunner"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// OpenCommandMenu opens the unified `:` Command Menu.
func (a *App) OpenCommandMenu() { a.openCommandLine("") }

// openCommandLine opens the command line with a command typed already.
func (a *App) openCommandLine(cmd string) {
	a.Overlay = OverlayExCmd
	a.OverlayQuery = cmd
	a.overlayTail = ""
	a.OverlayIdx = 0
}

// commandLineTail returns what is after the cursor of the command line.
func (a *App) commandLineTail() string {
	if !strings.HasSuffix(a.OverlayQuery, a.overlayTail) {
		a.overlayTail = "" // it is another text by now
	}
	return a.overlayTail
}

// commandLineText draws the command line with its cursor.
func (a *App) commandLineText() string {
	tail := a.commandLineTail()
	_, n := utf8.DecodeRuneInString(tail)
	under := " "
	if n > 0 {
		under = tail[:n]
	}
	return strings.TrimSuffix(a.OverlayQuery, tail) + "\x1b[48;5;220;38;5;16m" + under + "\x1b[0m" + tail[n:]
}

// editCommandLine handles the keys that edit the command line, and reports whether raw is one.
func (a *App) editCommandLine(raw string) bool {
	tail := a.commandLineTail()
	head := strings.TrimSuffix(a.OverlayQuery, tail)
	next := head
	switch raw {
	case "\x1b[D", "\x1bOD":
		next = dropLastRune(head)
		a.overlayTail = head[len(next):] + tail
		return true
	case "\x1b[C", "\x1bOC":
		_, n := utf8.DecodeRuneInString(tail)
		a.overlayTail = tail[n:]
		return true
	case "\x1b[H", "\x1bOH", "\x1b[1~", "\x01":
		a.overlayTail = a.OverlayQuery
		return true
	case "\x1b[F", "\x1bOF", "\x1b[4~", "\x05":
		a.overlayTail = ""
		return true
	case "\x1b[3~": // Delete
		_, n := utf8.DecodeRuneInString(tail)
		a.overlayTail = tail[n:]
	case "\x7f", "\b":
		if a.OverlayQuery == "" {
			a.Overlay = OverlayNone
			return true
		}
		next = dropLastRune(head)
	case "\x17": // Ctrl-W
		next = strings.TrimRight(head, " ")
		next = next[:strings.LastIndexAny(next, " ,(")+1]
		if next == strings.TrimRight(head, " ") {
			next = dropLastRune(next)
		}
	case "\x15": // Ctrl-U
		next = ""
	default:
		if !isTypedText(raw) {
			return false
		}
		next = head + raw
	}
	a.OverlayQuery = next + a.overlayTail
	a.OverlayIdx = 0
	return true
}

func (a *App) filteredExCommands() []editor.ExCommandItem {
	rawQ := a.OverlayQuery
	lowerQ := strings.ToLower(strings.TrimSpace(rawQ))
	buf := a.ActiveBuffer()

	// Live preview for numeric line jumps (:11, :123, :0), EOF (:$), and relative jumps (:+5, :-5)
	if lowerQ == "$" {
		total := 1
		preview := ""
		if buf != nil && len(buf.Lines) > 0 {
			total = len(buf.Lines)
			preview = strings.TrimSpace(buf.Lines[total-1])
			if len(preview) > 30 {
				preview = preview[:27] + "..."
			}
		}
		return []editor.ExCommandItem{{
			Cmd:         "$",
			InsertText:  "$",
			Description: fmt.Sprintf("Go to last line (%d)  %s", total, preview),
			Category:    "Line",
		}}
	}
	if len(lowerQ) >= 2 && (lowerQ[0] == '+' || lowerQ[0] == '-') {
		if delta, err := strconv.Atoi(lowerQ); err == nil {
			target := 1
			total := 1
			preview := ""
			if buf != nil && len(buf.Lines) > 0 {
				total = len(buf.Lines)
				target = clampInt(buf.Cursor.Line+1+delta, 1, total)
				preview = strings.TrimSpace(buf.Lines[target-1])
				if len(preview) > 28 {
					preview = preview[:25] + "..."
				}
			}
			return []editor.ExCommandItem{{
				Cmd:         lowerQ,
				InsertText:  lowerQ,
				Description: fmt.Sprintf("Go to line %d / %d  %s", target, total, preview),
				Category:    "Line",
			}}
		}
	}
	if lowerQ != "" {
		if ln, err := strconv.Atoi(lowerQ); err == nil && ln >= 0 {
			target := ln
			if target < 1 {
				target = 1
			}
			desc := fmt.Sprintf("Go to line %d", target)
			if buf != nil && len(buf.Lines) > 0 {
				total := len(buf.Lines)
				clamped := clampInt(target, 1, total)
				preview := strings.TrimSpace(buf.Lines[clamped-1])
				if len(preview) > 28 {
					preview = preview[:25] + "..."
				}
				if target > total {
					desc = fmt.Sprintf("Go to line %d (EOF %d)  %s", clamped, total, preview)
				} else {
					desc = fmt.Sprintf("Go to line %d / %d  %s", clamped, total, preview)
				}
			}
			return []editor.ExCommandItem{{
				Cmd:         lowerQ,
				InsertText:  lowerQ,
				Description: desc,
				Category:    "Line",
			}}
		}
	}

	// Dynamic file completion when typing `:tabedit `, `:tabe `, `:tabnew `, `:e `, `:vsplit `, `:vs `, `:hsplit `, `:hs `, `:sp `
	for _, pref := range []string{"tabedit ", "tabe ", "tabnew ", "e ", "edit ", "vsplit ", "vs ", "hsplit ", "hs ", "sp "} {
		if strings.HasPrefix(strings.ToLower(rawQ), pref) {
			cmdHead := strings.TrimSpace(rawQ[:len(pref)])
			filePart := strings.TrimSpace(rawQ[len(pref):])
			type scoredFile struct {
				item  editor.ExCommandItem
				score int
			}
			var scored []scoredFile
			for _, fp := range a.Files {
				rel := strings.TrimPrefix(fp, a.ProjectRoot+"/")
				if filePart == "" {
					scored = append(scored, scoredFile{
						item: editor.ExCommandItem{
							Cmd:         cmdHead + " " + rel,
							InsertText:  cmdHead + " " + rel,
							Description: "Open " + path.Base(fp),
							Category:    "File",
						},
					})
					continue
				}
				if res := fuzzy.MatchPath(filePart, rel); res.Matched {
					scored = append(scored, scoredFile{
						item: editor.ExCommandItem{
							Cmd:         cmdHead + " " + rel,
							InsertText:  cmdHead + " " + rel,
							Description: "Open " + path.Base(fp),
							Category:    "File",
						},
						score: res.Score,
					})
				}
			}
			if filePart != "" {
				sort.SliceStable(scored, func(i, j int) bool {
					return scored[i].score > scored[j].score
				})
			}
			fileItems := make([]editor.ExCommandItem, len(scored))
			for i, s := range scored {
				fileItems[i] = s.item
			}
			return fileItems
		}
	}

	all := editor.DefaultExCommands()
	if lowerQ == "" {
		return all
	}
	type scoredCmd struct {
		item  editor.ExCommandItem
		score int
	}
	var scored []scoredCmd
	for _, it := range all {
		if res := fuzzy.ScoreFields(rawQ, it.Cmd, it.Description, it.Category); res.Matched {
			scored = append(scored, scoredCmd{item: it, score: res.Score})
		}
	}
	exact := func(it editor.ExCommandItem) bool { return strings.TrimSpace(it.InsertText) == lowerQ }
	sort.SliceStable(scored, func(i, j int) bool {
		if x, y := exact(scored[i].item), exact(scored[j].item); x != y {
			return x
		}
		return scored[i].score > scored[j].score
	})
	out := make([]editor.ExCommandItem, len(scored))
	for i, s := range scored {
		out[i] = s.item
	}
	return out
}

// executeExCommand runs a command, unless there is no such command.
func (a *App) executeExCommand(rawCmd string) (known bool) {
	known = true
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return
	}
	buf := a.ActiveBuffer()

	// Line jump helper (:11, :123, :0, :$, :+5, :-5)
	jumpToLine := func(target1Based int, label string) {
		if buf == nil || len(buf.Lines) == 0 {
			return
		}
		a.rememberPlace(buf)
		target := clampInt(target1Based-1, 0, len(buf.Lines)-1)
		buf.Cursor = editor.Pos{Line: target, Col: buf.FirstNonBlank(target)}
		buf.Clamp()
		buf.EnsureVisible(a.editorViewportHeight())
		a.StatusMsg = fmt.Sprintf(":%s -> Line %d/%d", label, target+1, len(buf.Lines))
	}

	if cmd == "$" {
		if buf != nil {
			jumpToLine(len(buf.Lines), "$")
		}
		return
	}
	if len(cmd) >= 2 && (cmd[0] == '+' || cmd[0] == '-') {
		if delta, err := strconv.Atoi(cmd); err == nil {
			if buf != nil {
				jumpToLine(buf.Cursor.Line+1+delta, cmd)
			}
			return
		}
	}
	if ln, err := strconv.Atoi(cmd); err == nil && ln >= 0 {
		if ln == 0 {
			ln = 1
		}
		jumpToLine(ln, cmd)
		return
	}

	// Substitute commands: :%s/old/new/g or :s/old/new/g
	if strings.HasPrefix(cmd, "%s/") || strings.HasPrefix(cmd, "s/") {
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode before replacing"
			return
		}
		if buf == nil {
			return
		}
		allLines := strings.HasPrefix(cmd, "%s/")
		rest := strings.TrimPrefix(strings.TrimPrefix(cmd, "%s/"), "s/")
		parts := splitUnescaped(rest, '/')
		if len(parts) < 2 || parts[0] == "" {
			a.StatusMsg = "Usage: :%s/old/new/g or :s/old/new/g"
			return
		}
		oldStr, newStr := parts[0], parts[1]
		globalFlag := len(parts) >= 3 && strings.Contains(parts[2], "g")
		replaced := 0
		startL, endL := buf.Cursor.Line, buf.Cursor.Line
		if allLines {
			startL, endL = 0, len(buf.Lines)-1
		}
		// Nothing to replace leaves the undo history as it was: a snapshot pushed and taken back
		// would have forgotten what could be redone.
		if !slices.ContainsFunc(buf.Lines[startL:endL+1], func(ln string) bool { return strings.Contains(ln, oldStr) }) {
			a.StatusMsg = fmt.Sprintf("Pattern not found: %s", oldStr)
			return
		}
		buf.PushUndo()
		for i := startL; i <= endL; i++ {
			if globalFlag {
				c := strings.Count(buf.Lines[i], oldStr)
				if c > 0 {
					buf.Lines[i] = strings.ReplaceAll(buf.Lines[i], oldStr, newStr)
					replaced += c
				}
			} else if strings.Contains(buf.Lines[i], oldStr) {
				buf.Lines[i] = strings.Replace(buf.Lines[i], oldStr, newStr, 1)
				replaced++
			}
		}
		buf.Dirty = true
		buf.Clamp()
		a.reanalyzeActive()
		a.StatusMsg = fmt.Sprintf("Replaced %d occurrence(s) of %q -> %q", replaced, oldStr, newStr)
		return
	}

	if strings.HasPrefix(cmd, "!") {
		shellCmd := strings.TrimSpace(strings.TrimPrefix(cmd, "!"))
		if shellCmd == "" {
			a.StatusMsg = "Usage: :!<command>"
			return
		}
		if !a.autoSave() {
			return
		}
		a.runInOutput("shell", shellCmd, debugger.Command{Dir: a.ProjectRoot, Steps: [][]string{{a.terminalShell(), "-c", shellCmd}}})
		return
	}

	fields := strings.Fields(cmd)
	head := fields[0]
	bang := false
	if h, ok := strings.CutSuffix(head, "!"); ok && h != "" {
		head, bang = h, true
	}
	arg := ""
	if len(fields) > 1 {
		arg = strings.TrimSpace(strings.TrimPrefix(cmd, fields[0]))
	}

	switch head {
	// File & Buffer
	case "w", "write":
		if arg != "" {
			a.saveCopy(arg, bang, false)
		} else {
			a.saveActive(bang)
		}
	case "saveas", "sav":
		if arg == "" {
			a.StatusMsg = "Usage: :saveas <file>"
		} else {
			a.saveCopy(arg, bang, true)
		}
	case "mv":
		a.moveFile(arg, bang)
	case "rm":
		a.removeFile(arg, bang)
	case "moved":
		a.openMovedPreview()
	case "detach":
		a.detach()
	case "sessions":
		a.openSessionsMenu()
	case "session":
		if arg == "" {
			a.openSessionsMenu()
		} else {
			a.switchSession(arg)
		}
	case "wa", "wall":
		if err := a.saveAll(bang); err != nil {
			a.StatusMsg = "NOT SAVED: " + err.Error()
		} else {
			a.RefreshWorkspace()
			a.StatusMsg = "Saved all files"
		}
	case "q", "quit":
		a.quit(bang)
	case "wq", "x":
		if a.saveActive(bang) {
			a.quit(false)
		}
	case "qa", "qall":
		a.tryExit(bang)
	case "wqa", "xa", "wqall":
		if err := a.saveAll(bang); err != nil {
			a.StatusMsg = "NOT SAVED: " + err.Error()
			return
		}
		a.tryExit(false)
	case "recover":
		a.recoverActive()
	case "e", "edit":
		switch {
		case arg != "":
			if fp, ok := a.ResolveProjectFile(arg); ok {
				a.OpenFile(fp)
				a.StatusMsg = "Opened " + path.Base(fp)
				a.announceRecovery()
			} else {
				a.TabEdit(arg)
			}
		case bang:
			a.reloadActive()
		default:
			a.OpenGotoFile()
		}

	// Helix Windows, Splits & Buffer Picker
	case "vsplit", "vs", "vnew":
		a.SplitWindow(SplitVertical, arg)
	case "hsplit", "hs", "sp", "split", "hnew":
		a.SplitWindow(SplitHorizontal, arg)
	case "wclose", "wc":
		if !a.WMClosePane("") {
			a.StatusMsg = "No open window to close"
		}
	case "only", "wo", "wonly":
		a.CloseOtherWindows()
	case "wtranspose", "wt":
		a.TransposeSplit()
	case "wresize":
		switch strings.TrimSpace(arg) {
		case "+", "inc":
			a.ResizeSplit(0.08)
		case "-", "dec":
			a.ResizeSplit(-0.08)
		default:
			a.ResizeSplit(0)
		}
	case "buffers", "b", "ls":
		a.OpenBufferPicker()
	case "bclose":
		a.closeTab(bang)

	// Complete Tab & Buffer Command Suite
	case "tabedit", "tabe", "tabnew":
		a.TabEdit(arg)
	case "tabnext", "tabn", "bn", "bnext":
		if n, err := strconv.Atoi(arg); err == nil && n > 0 {
			a.NextTab(n, true)
		} else {
			a.NextTab(1, false)
		}
	case "tabprev", "tabp", "tabprevious", "bp", "bprev":
		n := 1
		if parsed, err := strconv.Atoi(arg); err == nil && parsed > 0 {
			n = parsed
		}
		a.PrevTab(n)
	case "tabfirst", "tabfir":
		if len(a.OpenTabs) > 0 {
			a.NextTab(1, true)
		}
	case "tablast", "tabl":
		if len(a.OpenTabs) > 0 {
			a.NextTab(len(a.OpenTabs), true)
		}
	case "tabclose", "tabc", "bd", "bdelete":
		a.closeTab(bang)
	case "tabonly", "tabo":
		a.closeOtherTabs(bang)
	case "tabs":
		var parts []string
		for i, t := range a.OpenTabs {
			mark := ""
			if t == a.ActiveFile {
				mark = "*"
			}
			parts = append(parts, fmt.Sprintf("%d:%s%s", i+1, path.Base(t), mark))
		}
		a.StatusMsg = "Buffers: " + strings.Join(parts, "  ")

	// Edit, Registers & Search
	case "reg", "registers":
		a.Overlay = OverlayRegs
	case "noh", "nohlsearch":
		a.FindQuery = ""
		a.FindMatches = nil
		a.StatusMsg = "Cleared search highlights (:noh)"
	case "fmt", "gofmt":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		a.RunGofmt()
	case "imports", "goimports":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		a.RunGoImports()
	case "comment":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		if buf != nil {
			a.StatusMsg = "Toggled " + a.toggleComment(buf) + " comment"
		}
	case "dup":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		if buf != nil {
			buf.DuplicateLine()
			a.reanalyzeActive()
			a.StatusMsg = "Duplicated line"
		}
	case "fix":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		a.ApplyQuickFix()

	// Run, Build & GDB/Delve DEBUG Mode
	case "run":
		a.RunActiveTarget(arg)
	case "build":
		a.BuildActiveTarget()
	case "rename":
		a.renameCommand(arg)
	case "make":
		a.makeProject(arg)
	case "cmake":
		a.runCMake(arg)
	case "target", "targets":
		a.chooseTarget(arg)
	case "debug", "dlv":
		a.StartDebugger(arg)
	case "dbg", "debug-mode":
		a.EnterDebugMode(arg)
	case "break":
		if buf != nil {
			a.toggleBreakpoint(buf.FilePath, buf.Cursor.Line+1)
		}
	case "breakpoints", "breaks", "bl":
		a.OpenBreakpointsOverlay()
	case "bclear", "breakclear":
		a.RemoveAllBreakpoints()
	case "bmute", "bdisable", "boff":
		if buf != nil {
			a.MuteBreakpoint(buf.FilePath, buf.Cursor.Line+1)
		}
	case "logpoint", "blog", "tracepoint":
		if buf != nil {
			a.SetLogpoint(buf.FilePath, buf.Cursor.Line+1, arg)
		}
	case "args":
		a.SetRunArgs(arg)
	case "env":
		a.SetRunEnv(arg)
	case "catch":
		a.SetCatch(arg)
	case "watch":
		a.AddWatch(arg)
	case "unwatch":
		a.RemoveWatch(arg)
	case "attach":
		a.AttachDebugger(arg)
	case "cont", "continue":
		a.handleDebugAction("continue")
	case "next":
		a.handleDebugAction("over")
	case "step":
		a.handleDebugAction("into")
	case "out", "finish":
		a.handleDebugAction("out")
	case "back", "reverse":
		a.handleDebugAction("back")
	case "up":
		if a.Debug != nil {
			a.Debug.MoveStackFrame(1)
			a.syncEditorToActiveDebugFrame()
		}
	case "down":
		if a.Debug != nil {
			a.Debug.MoveStackFrame(-1)
			a.syncEditorToActiveDebugFrame()
		}
	case "print", "p":
		a.DebugPrintExpr(arg)
	case "runtocursor", "rtc", "until":
		a.handleDebugAction("runtocursor")
	case "setvar":
		if a.Debug == nil {
			a.StatusMsg = "Start debugger first (:debug or Space d) to mutate variables"
		} else {
			lhs, rhs := "", ""
			if eq := strings.Index(arg, "="); eq > 0 {
				lhs = strings.TrimSpace(arg[:eq])
				rhs = strings.TrimSpace(arg[eq+1:])
			} else if parts := strings.Fields(arg); len(parts) >= 2 {
				lhs = parts[0]
				rhs = strings.TrimSpace(strings.TrimPrefix(arg, lhs))
			}
			a.StatusMsg = a.Debug.SetVariable(lhs, rhs)
		}
	case "watchpoint", "rwatch", "awatch":
		expr := strings.TrimSpace(arg)
		if expr == "" && buf != nil {
			expr = analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		}
		if a.Debug == nil {
			a.StatusMsg = "Start debugger first (:debug or Space d) to arm a watchpoint"
		} else {
			a.StatusMsg = a.Debug.AddWatchpoint(expr)
		}
	case "pause":
		a.handleDebugAction("pause")
	case "goroutine", "thread":
		if a.Debug == nil {
			a.StatusMsg = "Start debugger first (:debug or Space d) to switch goroutine/thread"
		} else if id, err := strconv.Atoi(strings.TrimSpace(arg)); err == nil && id > 0 {
			a.StatusMsg = a.Debug.SwitchGoroutine(id)
			a.syncEditorToActiveDebugFrame()
		} else {
			a.StatusMsg = "Usage: :goroutine <id>"
		}
	case "dconsole", "dlv-console", "gdb", "lldb":
		if a.Debug == nil {
			a.StatusMsg = "Start debugger first (:debug or Space d) to use the debugger console"
		} else {
			a.OpenDebugConsole()
			if arg != "" {
				a.setBottomScrollOffset("dbg-console", 0)
				a.debugWait(a.Debug.StartConsoleCommand(arg))
			}
		}
	case "tasks", "jobs":
		a.OpenBgTasks()
	case "window":
		a.EnterWindowMode()
	case "wm", "tile":
		a.ExecuteWMCommand(arg)
	case "ws": // :workspace opens a folder as the project
		a.ExecuteWorkspaceCommand(arg)
	case "layout":
		a.ExecuteWMCommand("layout " + arg)
	case "stop", "cancel", "dstop":
		cancelled := a.CancelBgJobs()
		if a.terminalBusy() {
			a.InterruptTerminal()
			cancelled++
		}
		if a.Debug != nil {
			a.ExitDebugMode(true)
		} else if cancelled == 0 {
			a.StatusMsg = "No running background tasks or debug session"
		}

	// Tests & Profiling
	case "test":
		a.RunTestMode(testrunner.ModeUnit, arg)
	case "bench":
		a.RunTestMode(testrunner.ModeBench, arg)
	case "race":
		a.RunTestMode(testrunner.ModeRace, arg)
	case "fuzz":
		a.RunTestMode(testrunner.ModeFuzz, arg)
	case "cover":
		if arg == "off" || arg == "clear" {
			a.Coverage = nil
			a.StatusMsg = "The line numbers no longer say which lines ran"
		} else {
			a.RunTestMode(testrunner.ModeCover, arg)
		}
	case "flame", "pprof":
		switch strings.ToLower(arg) {
		case "heap", "alloc":
			a.ShowFlameProfile(testrunner.ProfHeap)
		case "mutex", "block":
			a.ShowFlameProfile(testrunner.ProfMutex)
		case "goroutine", "goroutines":
			a.ShowFlameProfile(testrunner.ProfGoroutine)
		case "top":
			a.ShowFlameProfile(testrunner.ProfTop)
		default:
			a.ShowFlameProfile(testrunner.ProfCPU)
		}

	// Navigation, Panels & Workspace
	case "hints", "hints-def":
		a.ActivateVimperator()
	case "files":
		a.OpenGotoFile()
	case "symbols":
		a.OpenGotoSymbol()
	case "def":
		a.GotoDefinition()
	case "refs":
		a.OpenFindReferences()
	case "grep":
		a.OpenFindInFiles(arg, false)
	case "replace":
		a.OpenFindInFiles(arg, true)
	case "cnext", "cn":
		a.nextFound(1)
	case "cprev", "cprevious", "cp":
		a.nextFound(-1)
	case "typedef":
		a.GotoTypeDefinition()
	case "implement", "extract-interface", "fillstruct", "inline", "safe-delete", "move":
		a.runRefactoring(head, arg)
	case "extract", "extract-function", "extract-method":
		a.extract("extract-function", arg)
	case "extract-variable", "extract-var", "extract-constant":
		a.extract("extract-variable", arg)
	case "unused", "deadcode":
		a.CheckModuleNow(checkUnused)
	case "vulncheck", "vulns", "govulncheck":
		a.CheckModuleNow(checkVulns)
	case "inspect":
		if buf := a.ActiveBuffer(); buf != nil {
			a.scheduleGoVet(buf.FilePath)
			a.StatusMsg = "Running go vet and modernize analyzers on this package…"
		}
	case "doc", "hover":
		a.ShowHoverDocs()
	case "complete":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		a.TriggerAutocomplete()
	case "explorer", "sidebar":
		a.FocusPanel("explorer")
	case "outline":
		a.FocusPanel("outline")
	case "problems":
		a.FocusPanel("problems")
	case "terminal", "term":
		a.FocusPanel("terminal")
		if arg != "" {
			if a.terminalBusy() {
				a.StatusMsg = "The terminal is busy"
			} else if a.shellPane.live() {
				a.shellPane.sess.Send(arg + "\r")
			}
		}
	case "output":
		a.FocusPanel("output")
	case "focus":
		a.FocusPanel(arg)
	case "max", "maximize":
		a.ToggleMaximizePanel(arg)
	case "restore", "unmax":
		a.ToggleMaximizePanel("restore")
	case "resize":
		trimmedArg := strings.TrimSpace(strings.ToLower(arg))
		if trimmedArg == "" || trimmedArg == "reset" || trimmedArg == "auto" {
			a.ResizePanel("", 0)
		} else if trimmedArg == "+" {
			a.ResizePanel("", 4)
		} else if trimmedArg == "-" {
			a.ResizePanel("", -4)
		} else if n, err := strconv.Atoi(trimmedArg); err == nil {
			if strings.HasPrefix(trimmedArg, "+") || strings.HasPrefix(trimmedArg, "-") {
				a.ResizePanel("", n)
			} else {
				// Explicit size target
				if a.activePanelGroup() == "explorer" {
					a.SidebarWidth = clampInt(n, 18, maxInt(18, a.Cols-24))
					a.StatusMsg = fmt.Sprintf("Sidebar width: %d cols", a.SidebarWidth)
				} else {
					a.BottomHeight = clampInt(n, 6, maxInt(6, maxInt(10, a.Rows-2)-5))
					a.StatusMsg = fmt.Sprintf("Bottom panel height: %d rows", a.BottomHeight)
				}
			}
		} else {
			a.StatusMsg = "Usage: :resize <+N|-N|N|reset>"
		}
	case "bottom":
		if a.ZenMode {
			a.ToggleZenMode()
		} else {
			if a.MaximizedPanel == "bottom" {
				a.MaximizedPanel = ""
			}
			a.BottomVisible = !a.BottomVisible
			if !a.BottomVisible && a.Focus == "bottom" {
				a.Focus = "editor"
			}
		}
	case "zen", "zenmode", "z":
		a.ToggleZenMode()
	case "stdlib", "goroot":
		a.OpenStdlibBrowser(arg)
	case "rescan-docs", "rescan", "docscan", "stdlib-rescan", "docs-rescan":
		a.RescanStdlibDocs()
	case "rescan-bg", "scan-bg":
		a.StartAsyncDocScan(true)
	case "doctor", "check", "diag":
		a.RunDoctor()
	case "about", "version", "ver":
		a.OpenAbout()
	case "keys", "keymap", "shortcuts":
		a.openKeys(arg)
	case "settings", "prefs", "preferences", "options":
		a.OpenSettings()
	case "set":
		a.executeSetCommand(arg)
	case "theme", "colorscheme", "colors":
		if arg == "" {
			a.StatusMsg = fmt.Sprintf("Theme: %s (available: %s)", a.Settings.Theme, strings.Join(config.ValidThemes, ", "))
		} else {
			a.executeSetCommand("theme=" + strings.TrimSpace(arg))
		}
	case "config", "cfg":
		switch strings.ToLower(strings.TrimSpace(arg)) {
		case "", "edit", "open":
			a.OpenConfigFile()
		case "reload", "load":
			a.reloadConfig()
		case "reset", "defaults":
			a.resetSettings()
			a.StatusMsg = "Reset settings to defaults and saved " + shortenConfigPath(a.ConfigPath)
		case "path":
			a.StatusMsg = "Config file: " + a.ConfigPath
		default:
			a.StatusMsg = "Usage: :config [open|reload|reset|path]"
		}
	case "disasm", "objdump":
		a.DisassembleActiveFile()
	case "act", "actions", "codeactions":
		a.OpenCodeActions()
	case "se", "everywhere", "search":
		a.OpenSearchEverywhere()
	case "recent", "recents":
		a.OpenRecentLocations()
	case "expand", "extend":
		a.ExtendSelection()
	case "shrink":
		a.ShrinkSelection()
	case "calls", "hierarchy", "callhierarchy":
		a.OpenCallHierarchy(arg)
	case "signature", "changesig", "change-signature":
		a.changeSignature(arg)
	case "impl", "implementations":
		a.OpenImplementations(arg)
	case "history", "lh", "localhistory":
		a.OpenLocalHistory()
	case "blame", "git-blame":
		a.ToggleGitBlame()
	case "git", "g", "gs":
		a.HandleGitExCommand(arg)
	case "commit":
		a.HandleGitExCommand("commit " + arg)
	case "branches", "branch":
		a.HandleGitExCommand("branch " + arg)
	case "log", "glog":
		a.OpenGitPanel(gitTabLog)
	case "stash":
		a.HandleGitExCommand("stash " + arg)
	case "diff", "git-diff":
		a.ShowGitDiff()
	case "eval", "evaluate":
		a.OpenDebugEval(false, arg)
	case "bcond", "cond":
		if buf != nil {
			if strings.TrimSpace(arg) != "" {
				a.SetConditionalBreakpoint(buf.FilePath, buf.Cursor.Line+1, arg)
			} else {
				a.OpenDebugEval(true, "")
			}
		}
	case "scratch":
		a.OpenScratchFile(arg)
	case "http", "rest":
		a.RunHTTPRequestAtCursor(arg)
	case "bookmark", "bm":
		a.ToggleBookmark(arg)
	case "bookmarks", "bms":
		a.OpenBookmarksOverlay()
	case "todo", "todos", "fixme":
		a.OpenTodosOverlay()
	case "workspace", "cd", "open":
		dir := a.ProjectRoot
		if arg != "" {
			dir = a.FS.ResolvePath(a.ProjectRoot, arg)
		}
		if !a.FS.IsDir(dir) {
			a.StatusMsg = "Not a directory: " + dir
			return
		}
		if dirty := a.dirtyFiles(); len(dirty) > 0 && !bang {
			a.StatusMsg = fmt.Sprintf("%d unsaved file(s) — :wa saves all, :%s! discards", len(dirty), head)
			return
		}
		a.EnterIDE(dir)
	default:
		a.StatusMsg = fmt.Sprintf("Unknown command :%s (press : to browse menu)", cmd)
		return false
	}
	return known
}
