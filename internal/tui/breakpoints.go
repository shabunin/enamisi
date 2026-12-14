package tui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"charm-ide/internal/analysis"
	"charm-ide/internal/cbuild"
	"charm-ide/internal/debugger"
	"charm-ide/internal/editor"
	"charm-ide/internal/ui"
)

// Breakpoints as a project keeps them: saved between runs of the IDE, moved with the lines that
// they are on, listed, turned off and on again, and made to tell a message instead of stopping.
// With them is kept what else the user says of how the program is run and debugged: what it is
// started with, its environment, what is watched.

// savedBreakpoint is a breakpoint as it is written down.
type savedBreakpoint struct {
	File string `json:"file"` // from the project's root if it is in the project
	Line int    `json:"line"`
	Off  bool   `json:"off,omitempty"`
	Cond string `json:"cond,omitempty"`
	Log  string `json:"log,omitempty"`
}

// projectState is what is kept of a project between runs of the IDE.
type projectState struct {
	Breakpoints []savedBreakpoint `json:"breakpoints,omitempty"`
	Watches     []string          `json:"watches,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         []string          `json:"env,omitempty"`
	Catch       bool              `json:"catch,omitempty"`
}

func projectStatePath(root string) string {
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(cacheDir("projects"), hex.EncodeToString(sum[:12])+".json")
}

// loadProjectState forgets what was kept of the project before, and reads what is kept of this one.
func (a *App) loadProjectState() {
	for file, lines := range a.BreakpointConds {
		for line := range lines {
			debugger.SetBreakpointCond(file, line, "")
		}
	}
	a.Breakpoints = map[string]map[int]bool{}
	a.BreakpointConds = map[string]map[int]string{}
	a.BreakpointLogs = map[string]map[int]string{}
	a.RunArgs, a.RunEnv, a.Watches, a.CatchRaised = nil, nil, nil, false
	a.bpLines = map[string][]string{}

	var st projectState
	if data, err := os.ReadFile(projectStatePath(a.ProjectRoot)); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	for _, bp := range st.Breakpoints {
		file := bp.File
		if !path.IsAbs(file) {
			file = path.Join(a.ProjectRoot, file)
		}
		if bp.Line > 0 && a.FS.Exists(file) {
			a.setMark(file, bp.Line, !bp.Off, bp.Cond, bp.Log)
		}
	}
	a.RunArgs, a.RunEnv, a.Watches, a.CatchRaised = st.Args, st.Env, st.Watches, st.Catch
	a.savedState = string(a.projectStateJSON())
}

func (a *App) projectStateJSON() []byte {
	st := projectState{Watches: a.Watches, Args: a.RunArgs, Env: a.RunEnv, Catch: a.CatchRaised}
	for _, bp := range a.breakpointList() {
		file := strings.TrimPrefix(bp.File, a.ProjectRoot+"/")
		st.Breakpoints = append(st.Breakpoints, savedBreakpoint{File: file, Line: bp.Line, Off: !bp.On, Cond: bp.Cond, Log: bp.Log})
	}
	data, _ := json.MarshalIndent(st, "", "  ")
	return data
}

// saveProjectState writes down what is kept of the project, if that has changed.
func (a *App) saveProjectState() {
	data := string(a.projectStateJSON())
	if data == a.savedState {
		return
	}
	a.savedState = data
	file := projectStatePath(a.ProjectRoot)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err == nil {
		_ = os.WriteFile(file, []byte(data), 0o600)
	}
}

// keepBreakpoints is called before the screen is drawn: whatever the user did, the breakpoints
// are where their lines are now, and what is kept of the project is written down.
func (a *App) keepBreakpoints() {
	if !a.InIDE || a.ProjectRoot == "" || a.Breakpoints == nil {
		return
	}
	a.keepCoverage()
	a.followEdits()
	a.saveProjectState()
}

// breakpoint is one as the list shows it.
type breakpoint struct {
	File      string
	Line      int
	On        bool
	Cond, Log string
}

// breakpointList lists the breakpoints, by file and line.
func (a *App) breakpointList() []breakpoint {
	var list []breakpoint
	for file, lines := range a.Breakpoints {
		for line, on := range lines {
			list = append(list, breakpoint{file, line, on, a.BreakpointConds[file][line], a.BreakpointLogs[file][line]})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].File < list[j].File || list[i].File == list[j].File && list[i].Line < list[j].Line
	})
	return list
}

// setMark puts a breakpoint on a line, as the IDE keeps it; the debugger that runs is not told.
func (a *App) setMark(file string, line int, on bool, cond, log string) {
	set := func(m map[string]map[int]string, text string) {
		if text == "" {
			delete(m[file], line)
			return
		}
		if m[file] == nil {
			m[file] = map[int]string{}
		}
		m[file][line] = text
	}
	if a.Breakpoints[file] == nil {
		a.Breakpoints[file] = map[int]bool{}
	}
	if a.BreakpointConds == nil {
		a.BreakpointConds = map[string]map[int]string{}
	}
	if a.BreakpointLogs == nil {
		a.BreakpointLogs = map[string]map[int]string{}
	}
	a.Breakpoints[file][line] = on
	set(a.BreakpointConds, cond)
	set(a.BreakpointLogs, log)
	debugger.SetBreakpointCond(file, line, cond)
}

// dropMark takes a breakpoint off a line, with what it had; the debugger that runs is not told.
func (a *App) dropMark(file string, line int) {
	delete(a.Breakpoints[file], line)
	delete(a.BreakpointConds[file], line)
	delete(a.BreakpointLogs[file], line)
	debugger.SetBreakpointCond(file, line, "")
	if len(a.Breakpoints[file]) == 0 {
		delete(a.Breakpoints, file)
		delete(a.bpLines, file)
	}
}

// debugging tells whether a debugger runs that can be told of breakpoints.
func (a *App) debugging() bool {
	return a.Debug != nil && a.Debug.Active && !a.Debug.Exited
}

// removeBreakpoint takes a breakpoint away, from the debugger that runs too.
func (a *App) removeBreakpoint(file string, line int) {
	a.dropMark(file, line)
	if a.debugging() {
		_ = a.Debug.SyncBreakpoint(file, line, false, "")
		a.Debug.SetLogpoint(file, line, "")
	}
}

// RemoveAllBreakpoints takes every breakpoint away.
func (a *App) RemoveAllBreakpoints() {
	list := a.breakpointList()
	for _, bp := range list {
		a.removeBreakpoint(bp.File, bp.Line)
	}
	a.StatusMsg = fmt.Sprintf("Removed %d breakpoints", len(list))
}

// MuteBreakpoint turns the breakpoint of a line off without forgetting it, or on again.
func (a *App) MuteBreakpoint(file string, line int) {
	on, there := a.Breakpoints[file][line]
	if !there {
		a.StatusMsg = fmt.Sprintf("No breakpoint at %s:%d", path.Base(file), line)
		return
	}
	a.Breakpoints[file][line] = !on
	if a.debugging() {
		if err := a.Debug.MuteBreakpoint(file, line, on); err != nil && !on {
			a.Breakpoints[file][line] = false
			a.StatusMsg = fmt.Sprintf("Refused: no breakpoint at %s:%d: %v", path.Base(file), line, err)
			return
		}
	}
	if on {
		a.StatusMsg = fmt.Sprintf("Breakpoint ○ at %s:%d is off: the program does not stop there", path.Base(file), line)
	} else {
		a.StatusMsg = fmt.Sprintf("Breakpoint ● at %s:%d is on again", path.Base(file), line)
	}
}

// SetLogpoint makes the breakpoint of a line tell a message each time the program comes by,
// without stopping it; {expr} in the message is replaced by what expr is then. Without a message
// the breakpoint stops the program again.
func (a *App) SetLogpoint(file string, line int, message string) {
	if file == "" {
		return
	}
	message = strings.TrimSpace(message)
	on, there := a.Breakpoints[file][line]
	if message == "" {
		if a.BreakpointLogs[file][line] == "" {
			a.StatusMsg = "Usage: :logpoint <message>, with {expression} for what to show; the program does not stop there"
			return
		}
		a.setMark(file, line, on, a.BreakpointConds[file][line], "")
		if a.debugging() {
			a.Debug.SetLogpoint(file, line, "")
		}
		a.StatusMsg = fmt.Sprintf("Breakpoint ● at %s:%d stops the program again", path.Base(file), line)
		return
	}
	if !there {
		on = true
	}
	if a.debugging() {
		if !there || !on {
			if err := a.Debug.SyncBreakpoint(file, line, true, a.BreakpointConds[file][line]); err != nil {
				_ = a.Debug.SyncBreakpoint(file, line, false, "")
				a.StatusMsg = fmt.Sprintf("Refused: no breakpoint at %s:%d: %v", path.Base(file), line, err)
				return
			}
		}
		a.Debug.SetLogpoint(file, line, message)
	}
	a.setMark(file, line, true, a.BreakpointConds[file][line], message)
	a.StatusMsg = fmt.Sprintf("Breakpoint ◇ at %s:%d tells `%s` and does not stop", path.Base(file), line, message)
}

// followEdits moves the breakpoints of the files whose lines changed since they were last looked at.
func (a *App) followEdits() {
	for file, lines := range a.Breakpoints {
		buf := a.Buffers[file]
		if buf == nil || len(lines) == 0 {
			continue // as it is on disk: where the breakpoints were put
		}
		before, seen := a.bpLines[file]
		if seen && editor.SameLines(before, buf.Lines) {
			continue
		}
		if !seen {
			a.bpLines[file] = slices.Clone(buf.Lines)
			continue
		}
		// The copy is written where the lines changed: it is looked through at each draw, and
		// was made anew at each key in a file that has a breakpoint.
		a.moveMarks(file, before, buf.Lines)
		a.bpLines[file] = editor.Follow(before, buf.Lines)
	}
}

// moveMarks moves the breakpoints of a file from where they were in its lines before to where
// those lines are now. One whose line is gone is gone with it.
func (a *App) moveMarks(file string, before, now []string) {
	type mark struct {
		on        bool
		cond, log string
	}
	moved := map[int]mark{}
	changed := false
	for line, on := range a.Breakpoints[file] {
		m := mark{on, a.BreakpointConds[file][line], a.BreakpointLogs[file][line]}
		at, there := editor.MovedLine(line-1, before, now)
		if !there || at+1 != line {
			changed = true
		}
		if _, taken := moved[at+1]; there && !taken {
			moved[at+1] = m
		}
	}
	if !changed {
		return
	}
	for line := range a.Breakpoints[file] {
		a.dropMark(file, line)
	}
	for line, m := range moved {
		a.setMark(file, line, m.on, m.cond, m.log)
	}
}

// OpenBreakpointsOverlay lists the breakpoints of the project.
func (a *App) OpenBreakpointsOverlay() {
	a.OverlayIdx = 0
	a.Overlay = OverlayBreakpoints
	a.StatusMsg = fmt.Sprintf("Breakpoints (%d) — j/k move · Enter jump · Space off/on · d remove · D remove all", len(a.breakpointList()))
}

func (a *App) handleBreakpointsKey(raw string) {
	list := a.breakpointList()
	a.OverlayIdx = clampInt(a.OverlayIdx, 0, maxInt(0, len(list)-1))
	var bp *breakpoint
	if a.OverlayIdx < len(list) {
		bp = &list[a.OverlayIdx]
	}
	switch raw {
	case "q", "\x1b":
		a.Overlay = OverlayNone
	case "j", "\x1b[B":
		if a.OverlayIdx < len(list)-1 {
			a.OverlayIdx++
		}
	case "k", "\x1b[A":
		if a.OverlayIdx > 0 {
			a.OverlayIdx--
		}
	case "g", "\x1b[H":
		a.OverlayIdx = 0
	case "G", "\x1b[F":
		a.OverlayIdx = maxInt(0, len(list)-1)
	case " ":
		if bp != nil {
			a.MuteBreakpoint(bp.File, bp.Line)
		}
	case "d", "x":
		if bp != nil {
			a.removeBreakpoint(bp.File, bp.Line)
			a.StatusMsg = fmt.Sprintf("Removed breakpoint at %s:%d", path.Base(bp.File), bp.Line)
		}
	case "D":
		a.RemoveAllBreakpoints()
	case "\r", "\n":
		if bp != nil {
			a.Overlay = OverlayNone
			a.OpenFile(bp.File)
			if buf := a.ActiveBuffer(); buf != nil {
				buf.Cursor = editor.Pos{Line: maxInt(0, bp.Line-1), Col: buf.FirstNonBlank(maxInt(0, bp.Line-1))}
				buf.Clamp()
				buf.EnsureVisible(a.editorViewportHeight())
				a.syncActiveWindowFromBuffer()
			}
			a.StatusMsg = fmt.Sprintf("Breakpoint at %s:%d", path.Base(bp.File), bp.Line)
		}
	}
}

// breakpointMark is the sign of a breakpoint, as the gutter and the list show it.
func breakpointMark(on bool, cond, log string) (styled, plain string) {
	switch {
	case !on:
		return "\x1b[38;5;244m○\x1b[0m", "○"
	case log != "":
		return "\x1b[1;38;5;220m◇\x1b[0m", "◇"
	case cond != "":
		return "\x1b[1;38;5;214m◉\x1b[0m", "◉"
	}
	return "\x1b[1;38;5;196m●\x1b[0m", "●"
}

func (a *App) renderBreakpointsOverlay() string {
	w := minInt(96, a.Cols-6)
	h := minInt(20, maxInt(10, a.Rows-6))
	x := (a.Cols - w) / 2
	y := maxInt(2, (a.Rows-h)/2)
	list := a.breakpointList()

	var out strings.Builder
	a.renderModal(&out, x, y, w, h, fmt.Sprintf(" Breakpoints (%d) ", len(list)), func(innerW, innerH int) []string {
		var rows []string
		if len(list) == 0 {
			rows = append(rows, " \x1b[38;5;244mNo breakpoints — `b` in debug mode or `:break` puts one on the line of the cursor.\x1b[0m")
		}
		maxList := maxInt(1, innerH-2)
		start := 0
		if a.OverlayIdx >= maxList {
			start = a.OverlayIdx - maxList + 1
		}
		for i := start; i < len(list) && len(rows) < maxList; i++ {
			bp := list[i]
			styledMark, plainMark := breakpointMark(bp.On, bp.Cond, bp.Log)
			where := fmt.Sprintf("%s:%d", strings.TrimPrefix(bp.File, a.ProjectRoot+"/"), bp.Line)
			what := strings.TrimSpace(a.lineText(bp.File, bp.Line))
			switch {
			case bp.Log != "" && bp.Cond != "":
				what = fmt.Sprintf("tells `%s` when `%s`", bp.Log, bp.Cond)
			case bp.Log != "":
				what = fmt.Sprintf("tells `%s`", bp.Log)
			case bp.Cond != "":
				what = fmt.Sprintf("when `%s`", bp.Cond)
			}
			styled := fmt.Sprintf(" %s \x1b[1;38;5;81m%-28s\x1b[0m \x1b[38;5;245m%s\x1b[0m", styledMark, where, what)
			plain := fmt.Sprintf(" %s %-28s %s", plainMark, where, what)
			rows = append(rows, ui.ListRow(styled, plain, innerW, i == a.OverlayIdx, false, false, ""))
		}
		for len(rows) < innerH-2 {
			rows = append(rows, "")
		}
		rows = append(rows, ui.HorizontalRule(innerW, ""))
		rows = append(rows, " \x1b[38;5;245mj/k Move · Enter Jump · Space Off/On · d Remove · D Remove all · Esc Close\x1b[0m")
		return rows
	})
	return out.String()
}

// lineText is a line of a file, as the editor has it or as it is on disk.
func (a *App) lineText(file string, line int) string {
	if buf := a.Buffers[file]; buf != nil {
		if line >= 1 && line <= len(buf.Lines) {
			return buf.Lines[line-1]
		}
		return ""
	}
	content, err := a.FS.ReadFile(file)
	if err != nil {
		return ""
	}
	lines := strings.Split(content, "\n")
	if line >= 1 && line <= len(lines) {
		return strings.TrimRight(lines[line-1], "\r")
	}
	return ""
}

// SetRunArgs sets what the program is started with when it is run or debugged.
func (a *App) SetRunArgs(line string) {
	switch line = strings.TrimSpace(line); line {
	case "":
		if len(a.RunArgs) == 0 {
			a.StatusMsg = "The program is started with nothing — :args <words> sets what it is started with, :args - nothing again"
		} else {
			a.StatusMsg = "The program is started with: " + quoteWords(a.RunArgs)
		}
	case "-":
		a.RunArgs = nil
		a.StatusMsg = "The program is started with nothing"
	default:
		a.RunArgs = cbuild.SplitWords(line)
		a.StatusMsg = "The program is started with: " + quoteWords(a.RunArgs)
	}
}

// SetRunEnv adds NAME=value to the environment of the program that is run or debugged, takes
// NAME out again if it is given alone, and takes all out if - is.
func (a *App) SetRunEnv(line string) {
	words := cbuild.SplitWords(strings.TrimSpace(line))
	for _, word := range words {
		name, _, set := strings.Cut(word, "=")
		switch {
		case word == "-":
			a.RunEnv = nil
			continue
		case name == "" || strings.ContainsAny(name, " \t"):
			a.StatusMsg = fmt.Sprintf("Refused: `%s` is not NAME=value", word)
			return
		}
		a.RunEnv = slices.DeleteFunc(a.RunEnv, func(kept string) bool { return strings.HasPrefix(kept, name+"=") })
		if set {
			a.RunEnv = append(a.RunEnv, word)
		}
	}
	if len(a.RunEnv) == 0 {
		a.RunEnv = nil
		a.StatusMsg = "The program has the environment of the IDE — :env NAME=value adds to it, :env NAME takes out, :env - all"
		return
	}
	a.StatusMsg = "The program's environment has: " + quoteWords(a.RunEnv)
}

func quoteWords(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = debugger.ShellQuote(w)
	}
	return strings.Join(quoted, " ")
}

// SetCatch makes the debugger stop where the program's own code raises an exception, or only
// where one is caught by nothing.
func (a *App) SetCatch(arg string) {
	switch strings.TrimSpace(arg) {
	case "", "toggle":
		a.CatchRaised = !a.CatchRaised
	case "on", "raise", "raised", "all":
		a.CatchRaised = true
	case "off", "uncaught":
		a.CatchRaised = false
	default:
		a.StatusMsg = "Usage: :catch [on|off]"
		return
	}
	if a.debugging() {
		a.StatusMsg = a.Debug.SetCatch(a.CatchRaised)
		return
	}
	if a.CatchRaised {
		a.StatusMsg = "A Python program will stop where its own code raises an exception"
	} else {
		a.StatusMsg = "A program will stop only for an exception that nothing catches"
	}
}

// AddWatch shows an expression among the watches, in this run of the debugger and in the next.
func (a *App) AddWatch(expr string) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		if buf := a.ActiveBuffer(); buf != nil {
			expr = analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		}
	}
	if expr == "" {
		a.StatusMsg = "Usage: :watch <expression>"
		return
	}
	if !slices.Contains(a.Watches, expr) {
		a.Watches = append(a.Watches, expr)
	}
	if a.Debug != nil && !slices.Contains(a.Debug.Watches, expr) {
		a.Debug.Watches = append(a.Debug.Watches, expr)
	}
	a.StatusMsg = fmt.Sprintf("Added `%s` to Watches", expr)
}

// RemoveWatch takes an expression out of the watches; one that stops the program when it changes
// no longer does. A number is the place of a watch in the list, from 1.
func (a *App) RemoveWatch(expr string) {
	expr = strings.TrimSpace(expr)
	shown := a.Watches
	if a.Debug != nil {
		shown = a.Debug.Watches
	}
	if n, err := strconv.Atoi(expr); err == nil && n >= 1 && n <= len(shown) && !slices.Contains(shown, expr) {
		expr = shown[n-1]
	}
	if expr == "" || !slices.Contains(shown, expr) && !slices.Contains(a.Watches, expr) {
		if len(shown) == 0 {
			a.StatusMsg = "Nothing is watched"
		} else {
			a.StatusMsg = "Usage: :unwatch <expression or its number> — watched: " + strings.Join(shown, ", ")
		}
		return
	}
	a.Watches = slices.DeleteFunc(a.Watches, func(w string) bool { return w == expr })
	if len(a.Watches) == 0 {
		a.Watches = nil
	}
	a.StatusMsg = fmt.Sprintf("`%s` is no longer watched", expr)
	if a.Debug != nil {
		a.StatusMsg = a.Debug.RemoveWatch(expr)
	}
}

// AttachDebugger debugs a program that runs already: the one that the active file belongs to.
func (a *App) AttachDebugger(arg string) {
	pid, err := strconv.Atoi(strings.TrimSpace(arg))
	if err != nil || pid <= 0 {
		a.StatusMsg = "Usage: :attach <process id> — of a Go or C program that runs, built from this project with debug info"
		return
	}
	a.startDebugger("", pid)
}
