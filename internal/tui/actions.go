package tui

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/cbuild"
	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/format"
	"github.com/shabunin/enamisi/internal/testrunner"
)

// ToggleZenMode switches distraction-free Zen Mode on/off while preserving previous panel visibility.
func (a *App) ToggleZenMode() {
	if !a.ZenMode {
		a.ZenSavedSidebar = a.SidebarVisible
		a.ZenSavedBottom = a.BottomVisible
		a.ZenMode = true
		a.SidebarVisible = false
		a.BottomVisible = false
		a.Focus = "editor"
		a.Overlay = OverlayNone
		a.PendingLeader = ""
		a.StatusMsg = "Zen Mode"
		a.tip("ZEN", "Space Z", "Leave Zen Mode", ":zen", "The Same")
	} else {
		a.ZenMode = false
		a.SidebarVisible = a.ZenSavedSidebar
		a.BottomVisible = a.ZenSavedBottom
		a.Focus = "editor"
		a.StatusMsg = "Exited Zen Mode"
	}
}

// --- Core IDE Actions ---

func (a *App) RunGofmt() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	filePath := buf.FilePath
	origContent := buf.Content()
	a.startBgJob("format", "Format "+filepath.Base(filePath), "", func(_ context.Context) func() {
		res, tool := format.FormatFile(filePath, origContent)
		return func() {
			if res.Err != nil {
				a.StatusMsg = tool + " error: " + res.Err.Error()
				return
			}
			curBuf := a.Buffers[filePath]
			if curBuf == nil || curBuf.Content() != origContent {
				a.StatusMsg = "Skipped " + tool + " (buffer edited while formatting)"
				return
			}
			if res.Changed {
				a.recordLocalHistory(curBuf.FilePath, "before-"+tool, origContent)
				curBuf.ReplaceAll(res.Code)
				if _, err := a.writeBuffer(curBuf, false); err != nil {
					a.StatusMsg = "Formatted but NOT SAVED: " + err.Error()
					return
				}
				a.recordLocalHistory(curBuf.FilePath, tool, curBuf.Content())
				if a.ActiveFile == filePath {
					a.reanalyzeActive()
				}
				a.StatusMsg = fmt.Sprintf("Formatted with %s ✓", tool)
			} else {
				a.StatusMsg = fmt.Sprintf("Already %s-clean ✓", tool)
			}
		}
	})
}

func (a *App) RunGoImports() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	res, tool := format.OrganizeFileImports(buf.FilePath, buf.Content())
	if res.Err != nil {
		a.StatusMsg = tool + " error: " + res.Err.Error()
		return
	}
	a.recordLocalHistory(buf.FilePath, tool, res.Code)
	buf.ReplaceAll(res.Code)
	a.reanalyzeActive()
	if _, err := a.writeBuffer(buf, false); err != nil {
		a.StatusMsg = "Imports organized but NOT SAVED: " + err.Error()
		return
	}
	a.StatusMsg = fmt.Sprintf("%s ✓ (+%d added, -%d removed)", tool, len(res.Added), len(res.Removed))
}

func (a *App) DisassembleActiveFile() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	if !a.autoSave() {
		return
	}
	filePath := buf.FilePath
	content := buf.Content()
	a.BottomVisible = true
	a.BottomTab = "output"
	a.OutputLines = []string{fmt.Sprintf("⚙ Disassembly: %s", filepath.Base(filePath)), "  Disassembling in background…"}
	a.startBgJob("disasm", "Disasm "+filepath.Base(filePath), "output", func(_ context.Context) func() {
		lines, summary := analysis.DisassembleNativeFile(filePath, content)
		return func() {
			a.OutputLines = append([]string{fmt.Sprintf("⚙ Disassembly: %s", filepath.Base(filePath))}, lines...)
			a.BottomVisible = true
			a.BottomTab = "output"
			a.StatusMsg = summary
		}
	})
}

func (a *App) RunActiveTarget(targetName string) {
	if a.Settings.AutoSaveOnRun && !a.autoSave() {
		return
	}
	if analysis.IsHTTPFile(a.ActiveFile) || strings.HasPrefix(targetName, "HTTP_") {
		a.RunHTTPRequestAtCursor(targetName)
		return
	}
	lang := analysis.DetectLang(a.ActiveFile)
	if lang == analysis.LangGo && targetName != "" {
		if strings.HasPrefix(targetName, "Benchmark") {
			a.RunTestMode(testrunner.ModeBench, targetName)
			return
		}
		if strings.HasPrefix(targetName, "Fuzz") {
			a.RunTestMode(testrunner.ModeFuzz, targetName)
			return
		}
		if strings.HasPrefix(targetName, "Test") || strings.HasPrefix(targetName, "Example") {
			a.RunTestMode(testrunner.ModeUnit, targetName)
			return
		}
	}
	if lang == analysis.LangPython && strings.HasPrefix(targetName, "test_") {
		a.RunTestMode(testrunner.ModeUnit, targetName)
		return
	}
	args, env := slices.Clone(a.RunArgs), slices.Clone(a.RunEnv)
	a.withCommand("run", "Run "+filepath.Base(a.ActiveFile), func(ctx context.Context, root, file, program string) (debugger.Command, error) {
		cmd, err := debugger.RunCommand(ctx, root, file, program)
		return cmd.With(args, env), err
	}, a.runProgram)
}

func (a *App) BuildActiveTarget() {
	if a.Settings.AutoSaveOnRun && !a.autoSave() {
		return
	}
	a.withCommand("build", "Build "+filepath.Base(a.ActiveFile), func(ctx context.Context, root, file, _ string) (debugger.Command, error) {
		return debugger.BuildCommand(ctx, root, file)
	}, "")
}

// withCommand runs the command that find returns for the active file. Find may have to ask make,
// and so it does that in the background if the file can be part of a C project.
func (a *App) withCommand(kind, label string, find func(ctx context.Context, root, file, program string) (debugger.Command, error), program string) {
	root, file := a.ProjectRoot, a.ActiveFile
	start := func(cmd debugger.Command, err error) {
		if err != nil {
			a.StatusMsg = fmt.Sprintf("Cannot %s: %v", kind, err)
			return
		}
		a.runInOutput(kind, label, cmd)
	}
	if _, ok := cbuild.Find(root, file); !ok {
		start(find(context.Background(), root, file, program))
		return
	}
	a.startBgJob(kind, label, "output", func(ctx context.Context) func() {
		cmd, err := find(ctx, root, file, program)
		return func() { start(cmd, err) }
	})
}

func cloneBreakpointMap(src map[string]map[int]bool) map[string]map[int]bool {
	out := make(map[string]map[int]bool, len(src))
	for fp, lines := range src {
		cp := make(map[int]bool, len(lines))
		for ln, on := range lines {
			cp[ln] = on
		}
		out[fp] = cp
	}
	return out
}

func (a *App) StartDebugger(targetName string) { a.startDebugger(targetName, 0) }

// startDebugger debugs the program that the active file belongs to: a new run of it, or, if a
// process is given, the one that runs already.
func (a *App) startDebugger(targetName string, attach int) {
	if a.Settings.AutoSaveOnRun && !a.autoSave() {
		return
	}
	a.closeDebugger()
	started := time.Now() // what is saved by now is what is built
	entryFile := a.ActiveFile
	lang := analysis.DetectLang(entryFile)
	if cbuild.IsBuildFile(entryFile) {
		lang = analysis.LangC
	}
	switch lang {
	case analysis.LangASM:
		if targetName == "" {
			if strings.Contains(a.readCurrentContent(entryFile), "_start:") {
				targetName = "_start"
			} else {
				targetName = "main"
			}
		}
	case analysis.LangC, analysis.LangPython:
		if targetName == "" {
			targetName = "main"
		}
	default:
		if strings.HasSuffix(entryFile, "_test.go") {
			if targetName == "" || targetName == "main" {
				for _, rt := range analysis.FindRunTargets(entryFile, a.readCurrentContent(entryFile)) {
					if rt.Kind == analysis.TargetTest || rt.Kind == analysis.TargetBench || rt.Kind == analysis.TargetFuzz {
						targetName = rt.Name
						break
					}
				}
			}
		} else if targetName == "" || targetName == "main" {
			if !strings.Contains(a.readCurrentContent(entryFile), "func main(") {
				main, err := debugger.GoMainFile(a.ProjectRoot, entryFile)
				if err != nil {
					a.StatusMsg = "Cannot debug: " + err.Error()
					return
				}
				entryFile = main
			}
			targetName = "main"
		}
	}
	if entryFile != "" {
		a.OpenFile(entryFile)
	}
	opts := debugger.Options{Root: a.ProjectRoot, File: entryFile, Target: targetName, Breakpoints: cloneBreakpointMap(a.Breakpoints), Program: a.runProgram}
	opts.Args, opts.Env, opts.Watches, opts.Catch, opts.Attach = slices.Clone(a.RunArgs), slices.Clone(a.RunEnv), slices.Clone(a.Watches), a.CatchRaised, attach
	opts.Logs = map[string]map[int]string{}
	for file, lines := range a.BreakpointLogs {
		opts.Logs[file] = maps.Clone(lines)
	}
	if attach == 0 {
		opts.TTY = a.openDebugTerminal()
	}
	a.BottomVisible = true
	a.BottomTab = "debugger"
	a.Focus = "editor"

	a.startBgJob("debug", "Debug "+filepath.Base(entryFile), "debugger", func(ctx context.Context) func() {
		sess := debugger.Launch(ctx, opts)
		if ctx.Err() == context.Canceled {
			if sess != nil {
				sess.Close()
			}
			return nil
		}
		return func() {
			if a.Debug != nil {
				a.Debug.Close()
			}
			a.Debug = sess
			a.debugStarted, a.debugStale = started, false
			// What a breakpoint tells is shown as it is told, while the program runs.
			sess.Tell = func() {
				a.PostAsync(func() {
					if line := sess.Told(); line != "" && a.Debug == sess {
						if sess.Running {
							a.StatusMsg = line
						}
						a.Render()
					}
				})
			}
			defer a.showDebugOutput()
			a.BottomVisible = true
			a.BottomTab = "debugger"
			a.Focus = "editor"
			if a.Vim == nil {
				a.Vim = editor.NewVimState()
			}
			a.Vim.ClearPending()
			a.Vim.Mode = editor.VimDebug
			a.VimMode = editor.VimDebug
			if st := a.Debug.CurrentStep(); st != nil && st.Line > 0 {
				if buf := a.ActiveBuffer(); buf != nil {
					buf.Cursor = editor.Pos{Line: maxInt(0, st.Line-1), Col: 0}
					buf.Anchor = nil
					buf.EnsureVisible(a.editorViewportHeight())
					a.syncActiveWindowFromBuffer()
				}
			}
			defer func() {
				// Where nothing runs there is no breakpoint, in this run or in the next.
				var gone []string
				for _, at := range sess.Refused {
					a.dropMark(at.File, at.Line)
					gone = append(gone, fmt.Sprintf("%s:%d", filepath.Base(at.File), at.Line))
				}
				if len(gone) > 0 {
					a.StatusMsg = "Refused: no breakpoint at " + strings.Join(gone, ", ") + ": nothing runs there"
				}
			}()
			langTag := analysis.LangBadge(analysis.DetectLang(entryFile))
			a.StatusMsg = fmt.Sprintf("◆ DEBUG [%s via %s] (%s)", langTag, a.Debug.BackendName, targetName)
		}
	})
}

func (a *App) handleDebugAction(action string) {
	if action == "break" {
		if buf := a.ActiveBuffer(); buf != nil {
			a.toggleBreakpoint(buf.FilePath, buf.Cursor.Line+1)
		}
		return
	}
	if action == "stop" {
		a.ExitDebugMode(true)
		return
	}
	if a.Debug == nil {
		a.StartDebugger("")
		return
	}
	if action == "pause" || action == "continue" && a.Debug.Running {
		a.StatusMsg = a.Debug.Interrupt()
		return
	}
	if action == "back" {
		a.debugStopped(a.Debug.ReverseStep())
		return
	}
	file, line := "", 0
	if buf := a.ActiveBuffer(); buf != nil {
		file, line = buf.FilePath, buf.Cursor.Line+1
	}
	a.debugWait(a.Debug.Start(debugger.Action(action), file, line))
}

// debugWaitInline is how long the UI waits for a step. Most end sooner, and so need no redraw in between.
const debugWaitInline = 60 * time.Millisecond

// debugWait waits for the program to stop, if it runs, without holding up the UI.
func (a *App) debugWait(wait debugger.Wait, msg string) {
	if wait == nil {
		a.debugStopped(msg)
		return
	}
	sess := a.Debug
	ch := make(chan func() string, 1)
	a.background("debugger", func() {
		done := wait()
		ch <- done
	})
	finish := func(done func() string) {
		msg := done()
		if a.Debug == sess {
			a.debugStopped(msg)
		}
	}
	select {
	case done := <-ch:
		finish(done)
	case <-time.After(debugWaitInline):
		a.StatusMsg = "The program is running — c pauses it, x stops it"
		a.background("debugger", func() {
			done := <-ch
			a.PostAsync(func() { finish(done); a.Render() })
		})
	}
}

// debugStopped shows where the program is.
func (a *App) debugStopped(msg string) {
	prevFocus := a.Focus
	if st := a.Debug.CurrentStep(); st != nil && a.FS.Exists(st.FilePath) {
		a.OpenFile(st.FilePath)
		if buf := a.ActiveBuffer(); buf != nil {
			buf.Cursor = editor.Pos{Line: maxInt(0, st.Line-1), Col: 0}
			buf.EnsureVisible(a.editorViewportHeight())
			a.syncActiveWindowFromBuffer()
		}
		if prevFocus == "bottom" {
			a.Focus = prevFocus
		}
	}
	a.ensureDebugVarVisible()
	a.StatusMsg = msg
	if st := a.Debug.CurrentStep(); st != nil && !a.debugStale && !a.Debug.Exited && a.newerThanBuilt(st.FilePath) {
		a.debugStale = true // said once
		a.StatusMsg += " — " + filepath.Base(st.FilePath) + " changed since the program was built: lines may not match until it is debugged anew"
	}
	a.showDebugOutput()
}

// newerThanBuilt tells whether a file was changed since what is debugged was built.
func (a *App) newerThanBuilt(file string) bool {
	if buf := a.Buffers[file]; buf != nil && buf.Dirty {
		return true
	}
	info, err := os.Stat(file)
	return err == nil && !a.debugStarted.IsZero() && info.ModTime().After(a.debugStarted)
}

func (a *App) SelectTestMode(mode testrunner.TestMode) {
	a.TestMode = mode
	if a.TestReports != nil {
		a.TestReport = a.TestReports[mode]
	} else {
		a.TestReport = nil
	}
	a.BottomVisible = true
	a.BottomTab = "tests"
	a.Focus = "bottom"
	a.setBottomScrollOffset("tests", 0)
	a.StatusMsg = fmt.Sprintf("Tests: %s", testModeLabel(mode))
}

func (a *App) SelectProfileMode(mode testrunner.ProfileMode) {
	a.ProfileMode = mode
	if a.FlameProfiles != nil {
		a.FlameProfile = a.FlameProfiles[mode]
	} else {
		a.FlameProfile = nil
	}
	a.BottomVisible = true
	a.BottomTab = "profiler"
	a.Focus = "bottom"
	a.setBottomScrollOffset("profiler", 0)
	a.StatusMsg = fmt.Sprintf("Profiler: %s", profileModeLabel(mode))
}

func testModeLabel(mode testrunner.TestMode) string {
	switch mode {
	case testrunner.ModeBench:
		return "Bench"
	case testrunner.ModeRace:
		return "Race"
	case testrunner.ModeFuzz:
		return "Fuzz"
	case testrunner.ModeCover:
		return "Cover %"
	default:
		return "Unit+Ex"
	}
}

func profileModeLabel(mode testrunner.ProfileMode) string {
	switch mode {
	case testrunner.ProfHeap:
		return "Heap Alloc"
	case testrunner.ProfMutex:
		return "Mutex"
	case testrunner.ProfGoroutine:
		return "Blocking"
	case testrunner.ProfTop:
		return "Top Table"
	default:
		return "CPU Flame"
	}
}

func profileModeDesc(mode testrunner.ProfileMode) string {
	switch mode {
	case testrunner.ProfHeap:
		return "Who allocates memory."
	case testrunner.ProfMutex:
		return "Where time is lost waiting for locks."
	case testrunner.ProfGoroutine:
		return "Where goroutines wait for channels and each other."
	case testrunner.ProfTop:
		return "The functions that take the most time."
	default:
		return "Where time goes: each function below its caller, as wide as its share."
	}
}

func (a *App) RunTestMode(mode testrunner.TestMode, filterName string) {
	if !a.autoSave() {
		return
	}
	a.TestMode = mode
	a.BottomVisible = true
	a.BottomTab = "tests"
	req := a.testRequest(filterName)
	label := "Test " + strings.ToUpper(string(mode))
	if filterName != "" {
		label = "Test " + filterName
	}
	a.startBgJob("test", label, "tests", func(ctx context.Context) func() {
		rep := testrunner.Run(ctx, req, mode)
		return func() {
			if a.TestReports == nil {
				a.TestReports = make(map[testrunner.TestMode]*testrunner.SuiteReport)
			}
			a.TestReports[mode] = rep
			if a.TestMode == mode {
				a.TestReport = rep
			}
			a.setBottomScrollOffset("tests", 0)
			a.StatusMsg = label + ": " + rep.Summary()
			a.jobOutcome = jobOutcome{label: label, failed: !rep.Passed}
			if mode == testrunner.ModeCover && len(rep.Lines) > 0 {
				// The line numbers of what was measured say which lines ran, until the file changes.
				a.Coverage, a.coverLines = rep.Lines, map[string][]string{}
				a.StatusMsg += " — line numbers: green ran, red did not, yellow in part"
				a.tip("COVERAGE", ":cover off", "Clear the Colors")
			}
		}
	})
}

func (a *App) testRequest(filter string) testrunner.Request {
	return testrunner.Request{
		Root: a.ProjectRoot, File: a.ActiveFile, Filter: filter,
		Fuzz: time.Duration(a.Settings.FuzzSeconds) * time.Second,
	}
}

func (a *App) ShowFlameProfile(mode testrunner.ProfileMode) {
	if !a.autoSave() {
		return
	}
	a.ProfileMode = mode
	a.BottomVisible = true
	a.BottomTab = "profiler"
	req := a.testRequest("")
	label := "Flame " + strings.ToUpper(string(mode))
	a.startBgJob("flame", label, "profiler", func(ctx context.Context) func() {
		prof := testrunner.Profile(ctx, req, mode)
		return func() {
			if a.FlameProfiles == nil {
				a.FlameProfiles = make(map[testrunner.ProfileMode]*testrunner.FlameProfile)
			}
			a.FlameProfiles[mode] = prof
			if a.ProfileMode == mode {
				a.FlameProfile = prof
			}
			a.StatusMsg = prof.Title
		}
	})
}

func (a *App) toggleBreakpoint(fp string, line int) {
	if a.Breakpoints[fp] == nil {
		a.Breakpoints[fp] = make(map[int]bool)
	}
	if _, there := a.Breakpoints[fp][line]; there { // on or off: with what it had
		a.removeBreakpoint(fp, line)
		a.StatusMsg = fmt.Sprintf("Removed breakpoint at %s:%d", filepath.Base(fp), line)
		return
	}
	a.Breakpoints[fp][line] = true
	a.StatusMsg = fmt.Sprintf("Set breakpoint ● at %s:%d", filepath.Base(fp), line)
	if a.debugging() {
		if err := a.Debug.SyncBreakpoint(fp, line, true, ""); err != nil {
			// The debugger that runs cannot stop there, so the line is not marked as if it would.
			a.removeBreakpoint(fp, line)
			a.StatusMsg = fmt.Sprintf("Refused: no breakpoint at %s:%d: %v", filepath.Base(fp), line, err)
		}
	}
}
