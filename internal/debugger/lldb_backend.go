package debugger

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/platform"
)

const lldbMarkerPrefix = "__CHARM_LLDB_DONE_"

// lldbFrames is how many frames of a stack are listed, and lldbFramesRead of how many of them the
// variables are read at each stop; those of the others are read when the user looks at them.
const lldbFrames, lldbFramesRead = 50, 6

// How lldb is asked to write a frame and a thread: one line each, its parts between tabs, with the
// whole path of the file. What it writes by itself has the name of the file only, and changes
// from one version to the next.
const (
	lldbFrameFormat  = `frame #${frame.index}:\t${frame.pc}\t{${function.name}}\t{${line.file.fullpath}}\t{${line.number}}\n`
	lldbThreadFormat = `thread #${thread.index}:\t{${thread.stop-reason}}\t{${function.name}}\t{${line.file.fullpath}}\t{${line.number}}\n`
	// What lldb says by itself when the program has stopped. Only what a function returned, after a
	// step out of it, is read from it: the rest is asked for.
	lldbStopFormat = `stopped{: ${thread.stop-reason}}{\nReturn value: ${thread.return-value}}\n`
)

// lldbAnswerTime is how long lldb has to answer when it is started.
var lldbAnswerTime = 20 * time.Second

type lldbBackend struct {
	closing  atomic.Bool
	launched atomic.Bool
	pid      atomic.Int64 // of the program, while it lives: it is signalled to pause it
	cmd      *exec.Cmd
	program  *exec.Cmd // if it was not lldb that started it
	stdin    io.WriteCloser
	answers  *os.File
	scanner  *bufio.Scanner
	lang     analysis.Lang
	outFile  string
	binFile  string
	bpNums   map[string]int
	seq      int
	selected int    // the frame that lldb has selected
	inFunc   string // the function the program stopped in last
}

func (l *lldbBackend) Name() string {
	return "lldb"
}

var (
	reLLDBBreakpoint   = regexp.MustCompile(`Breakpoint\s+(\d+):(.*)`)
	reLLDBAddress      = regexp.MustCompile(`Address: [^\[]*\[(0x[0-9a-f]+)\]`)
	reLLDBBreakpointAt = regexp.MustCompile(`Breakpoint\s+\d+:.* at [^\s:]+:(\d+)`)
	reLLDBLaunched     = regexp.MustCompile(`Process (\d+) launched`)
	reLLDBExited       = regexp.MustCompile(`Process \d+ exited with status = (-?\d+)`)
	reLLDBReturned     = regexp.MustCompile(`^Return value: \(.*?\) \$\d+ = (.*)$`)
	reLLDBResult       = regexp.MustCompile(`^\((.*)\) \$\d+ = (.*)$`)
	reLLDBReg          = regexp.MustCompile(`^\s*([a-zA-Z0-9]+)\s*=\s*(0x[0-9a-fA-F]+|\d+)`)
	reLLDBPart         = regexp.MustCompile(`^\(\s*(\[\d+\]|[A-Za-z_]\w*) = `)
	// What a program dies of on Windows, with more of it where lldb knows more.
	reLLDBException = regexp.MustCompile(`^Exception (0x[0-9a-fA-F]+) encountered at address 0x[0-9a-fA-F]+(?:: (.+))?$`)
	// And on macOS, where the kernel tells of it before it becomes a signal.
	reLLDBMachException = regexp.MustCompile(`^(EXC_[A-Z_]+)(?: \((.*)\))?$`)
	reLLDBFaultAddress  = regexp.MustCompile(`\baddress=(0x[0-9a-fA-F]+)`)
	// What the program that lldb debugs with on Windows says of itself, in between.
	reLLDBServer = regexp.MustCompile(`^(lldb-server(-local_build| exiting\.\.\.)|Connection established\.|(Launched .* as|Attached to) process \d+\.\.\.)$`)
)

func startLLDBSession(parentCtx context.Context, lang analysis.Lang, o Options) (DebugBackend, DebugStep, []string, bool, error) {
	entryFile, targetName := o.File, o.Target
	lldbBin := platform.ResolveTool("lldb")
	if lldbBin == "" {
		return nil, DebugStep{}, nil, true, fmt.Errorf("lldb not installed (%s)", platform.InstallHint())
	}

	binFile := platform.TempFile("charm_lldb" + platform.ExeSuffix())
	outFile := binFile + ".out"
	_ = os.WriteFile(outFile, nil, 0o600)

	isGoTest := lang == analysis.LangGo && isGoTestTarget(entryFile, targetName)
	program, err := buildForDebugging(parentCtx, lang, o, binFile)
	if err != nil {
		_ = os.Remove(outFile)
		return nil, DebugStep{}, nil, true, err
	}

	cmd := exec.Command(lldbBin, "--no-lldbinit", "--no-use-colors", program)
	cmd.Dir = o.dir()
	cmd.Env = programEnv(o)
	path, changed := platform.AddPython(cmd)
	// What lldb cannot do it says on its standard error, in the place of an answer.
	stdin, answers, err := startDebugger(cmd, true, nil)
	if err != nil {
		return nil, DebugStep{}, nil, true, err
	}

	defer context.AfterFunc(parentCtx, func() { _ = cmd.Process.Kill() })()
	sc := bufio.NewScanner(answers)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	l := &lldbBackend{
		cmd:     cmd,
		stdin:   stdin,
		answers: answers,
		scanner: sc,
		lang:    lang,
		outFile: outFile,
		binFile: binFile,
		bpNums:  make(map[string]int),
	}

	// A command that lets the program run has to come back when the program has stopped, which
	// lldb does for one who types only if it is told so, and it is told so in Python. An lldb
	// without Python would be waited for without end: it has a time to answer in.
	late := time.AfterFunc(lldbAnswerTime, func() { _ = cmd.Process.Kill() })
	_, _ = l.runCmd("settings set auto-confirm true")
	_, _ = l.runCmd("script lldb.debugger.SetAsync(False)")
	mode, err := l.runCmd("script print(lldb.debugger.GetAsync(), flush=True)")
	if late.Stop(); err != nil || strings.TrimSpace(strings.Join(mode, "")) != "False" {
		l.Close()
		return nil, DebugStep{}, nil, true, errors.New("lldb did not do what it was told in Python, which it needs here (the package is python3-lldb, or the like)")
	}
	for _, set := range []string{
		`frame-format "` + lldbFrameFormat + `"`,
		`thread-format "` + lldbThreadFormat + `"`,
		`thread-stop-format "` + lldbStopFormat + `"`,
		"stop-line-count-before 0",
		"stop-line-count-after 0",
		"stop-disassembly-display never",
		"show-inline-diagnostics false", // an error in one line, not drawn under the expression
	} {
		_, _ = l.runCmd("settings set " + set)
	}
	if changed { // the program has the PATH that it has without lldb
		_, _ = l.runCmd(fmt.Sprintf("settings set target.env-vars %q", "PATH="+path))
	}

	entrySym := targetName
	if lang == analysis.LangGo && (entrySym == "" || entrySym == "main") {
		entrySym = "main.main"
	} else if entrySym == "" {
		if lang == analysis.LangASM {
			if src, err := os.ReadFile(entryFile); err == nil && reAsmStart.Match(src) {
				entrySym = "_start"
			} else {
				entrySym = "main"
			}
		} else {
			entrySym = "main"
		}
	}
	atEntry := "breakpoint set --one-shot true -n " + entrySym
	if lang == analysis.LangGo && runtime.GOOS == "darwin" {
		// Apple's lldb looks for what comes after the point only, unless it is told that this is all.
		atEntry = "breakpoint set --one-shot true -F " + entrySym
	}
	if lang == analysis.LangASM {
		// What lldb takes for the start of a function that sets itself up is its first instruction.
		atEntry = "breakpoint set --one-shot true --skip-prologue false -n " + entrySym
	}
	bodyLine := 0
	if isGoTest && targetName != "" {
		bodyLine = findGoFuncFirstBodyLine(entryFile, targetName)
	}
	// On Windows the entry that lldb would stop at is not the program's, but the system's.
	stopAtEntry := lang == analysis.LangASM && entrySym == "_start" && runtime.GOOS == "linux"
	if lang == analysis.LangASM && entrySym == "_start" && runtime.GOOS == "darwin" {
		// Nor is it on macOS, where lldb also takes the first underscore for that of C.
		atEntry = fmt.Sprintf("breakpoint set --one-shot true --skip-prologue false -n start --shlib %q", filepath.Base(program))
	}
	if bodyLine > 0 {
		_ = l.SetBreakpoint(entryFile, bodyLine, "")
	} else if !stopAtEntry {
		said, _ := l.runCmd(atEntry)
		if num, found := lldbBreakpoint(said); !found && lang == analysis.LangASM {
			// A label is the name of a function only where the program says so, which is seldom done
			// in programs for Windows.
			said, _ = l.runCmd("image lookup -s " + entrySym)
			if m := reLLDBAddress.FindStringSubmatch(strings.Join(said, "\n")); m != nil {
				_, _ = l.runCmd(fmt.Sprintf("breakpoint delete %d", num))
				_, _ = l.runCmd(fmt.Sprintf("breakpoint set --one-shot true --shlib %q --address %s", filepath.Base(program), m[1]))
			}
		}
	}
	for fp, lines := range o.Breakpoints {
		for ln, on := range lines {
			if on && ln > 0 {
				_ = l.SetBreakpoint(fp, ln, lookupBreakpointCond(fp, ln))
			}
		}
	}
	// The program is paused with this signal, and must not have it when it goes on.
	_, _ = l.runCmd("process handle SIGINT --pass false --stop true --notify true")
	if lang == analysis.LangGo {
		// The Go runtime sends itself this one all the time, to take turns between goroutines.
		_, _ = l.runCmd("process handle SIGURG --pass true --stop false --notify false")
	}

	var programArgs []string
	if isGoTest && targetName != "" && targetName != "main" {
		programArgs = []string{fmt.Sprintf("-test.run=^%s$", targetName)}
	}
	programArgs = append(programArgs, o.Args...)
	var runLines []string
	if o.onTerminal() {
		runLines, err = l.startOnTerminal(o, program, programArgs)
	} else {
		in, out := os.DevNull, outFile
		if tty := o.tty(); tty != "" {
			in, out = tty, tty
		}
		launchCmd := "process launch"
		if stopAtEntry {
			launchCmd += " --stop-at-entry"
		}
		launchCmd += fmt.Sprintf(" --stdin %q --stdout %q --stderr %q", in, out, out)
		if len(programArgs) > 0 {
			launchCmd += " --"
			for _, arg := range programArgs {
				launchCmd += fmt.Sprintf(" %q", arg)
			}
		}
		runLines, err = l.runCmd(launchCmd)
	}
	if err == nil && !l.launched.Load() {
		err = errors.New("the program was not started")
		if said := lldbError(runLines); said != "" {
			err = errors.New(said)
		}
	}
	if err != nil {
		l.Close()
		return nil, DebugStep{}, nil, true, err
	}
	step, output, exited := l.inspectStop(runLines, "Started "+entrySym)
	return l, step, output, exited, nil
}

// startOnTerminal starts the program on a terminal that has no name to give to lldb, which would give
// the program a console of its own. The program is held until lldb has taken hold of it, and runs to
// where it is to stop first.
func (l *lldbBackend) startOnTerminal(o Options, program string, args []string) ([]string, error) {
	cmd := exec.Command(program, args...)
	cmd.Dir, cmd.Env = o.dir(), programEnv(o)
	platform.StartHeld(cmd)
	if err := o.TTY.Start(cmd); err != nil {
		return nil, err
	}
	l.program = cmd
	l.pid.Store(int64(cmd.Process.Pid))
	lines, err := l.runCmd(fmt.Sprintf("process attach --pid %d", cmd.Process.Pid))
	if err != nil {
		return nil, err
	}
	if said := lldbError(lines); said != "" {
		return nil, errors.New(said)
	}
	if err := platform.LetGo(cmd.Process.Pid); err != nil {
		return nil, err
	}
	l.launched.Store(true)
	return l.runCmd("process continue")
}

// lldbError is what lldb says it cannot do, if it says so in its answer.
func lldbError(lines []string) string {
	for _, ln := range lines {
		if t := strings.TrimSpace(ln); strings.HasPrefix(t, "error:") {
			return strings.TrimSpace(strings.TrimPrefix(t, "error:"))
		}
	}
	return ""
}

func (l *lldbBackend) SetBreakpoint(filePath string, line int, cond string) error {
	if line <= 0 {
		return fmt.Errorf("invalid line")
	}
	_ = l.ClearBreakpoint(filePath, line)
	// Only where code of that very line is: lldb would put it at the next line that has code, or
	// keep it for code that may be loaded later, and neither is where the user asked for it.
	cmd := fmt.Sprintf("breakpoint set --move-to-nearest-code false -f %q -l %d", filePath, line)
	if cond != "" {
		cmd += fmt.Sprintf(" -c %q", cond)
	}
	lines, err := l.runCmd(cmd)
	if err != nil {
		return err
	}
	if said := lldbError(lines); said != "" {
		return errors.New(said)
	}
	num, found := lldbBreakpoint(lines)
	switch {
	case num == 0:
		return errors.New("lldb did not say where it stops")
	case found:
		l.bpNums[dlvBPKey(filePath, line)] = num
		return nil
	}
	_, _ = l.runCmd(fmt.Sprintf("breakpoint delete %d", num))
	// Where lldb would have put it, to tell the user.
	none := &NoCodeError{Line: line}
	lines, _ = l.runCmd(fmt.Sprintf("breakpoint set -f %q -l %d", filePath, line))
	if num, _ := lldbBreakpoint(lines); num > 0 {
		for _, ln := range lines {
			if m := reLLDBBreakpointAt.FindStringSubmatch(ln); m != nil {
				none.Next, _ = strconv.Atoi(m[1])
			}
		}
		_, _ = l.runCmd(fmt.Sprintf("breakpoint delete %d", num))
	}
	return none
}

// lldbBreakpoint reads the number of the breakpoint that lldb says it has set, and whether it
// found code for it.
func lldbBreakpoint(lines []string) (num int, found bool) {
	for _, ln := range lines {
		if m := reLLDBBreakpoint.FindStringSubmatch(ln); m != nil {
			num, _ = strconv.Atoi(m[1])
			return num, !strings.Contains(m[2], "no locations")
		}
	}
	return 0, false
}

func (l *lldbBackend) ClearBreakpoint(filePath string, line int) error {
	key := dlvBPKey(filePath, line)
	num, ok := l.bpNums[key]
	if !ok || num <= 0 {
		return nil
	}
	_, err := l.runCmd(fmt.Sprintf("breakpoint delete %d", num))
	delete(l.bpNums, key)
	return err
}

// frame has lldb select a frame of the thread that stopped, if it is not the one it has.
func (l *lldbBackend) frame(idx int) {
	if idx = max(idx, 0); idx != l.selected {
		_, _ = l.runCmd(fmt.Sprintf("frame select %d", idx))
		l.selected = idx
	}
}

func (l *lldbBackend) SetVariable(name, expr string, frameIdx int) error {
	l.frame(frameIdx)
	lines, err := l.runCmd(fmt.Sprintf("expression -- %s = (%s)", strings.TrimSpace(name), strings.TrimSpace(expr)))
	if err != nil {
		return err
	}
	if said := lldbError(lines); said != "" {
		return errors.New(said)
	}
	return nil
}

func (l *lldbBackend) SwitchGoroutine(id int) (DebugStep, error) {
	lines, err := l.runCmd(fmt.Sprintf("thread select %d", id))
	if err != nil {
		return DebugStep{}, err
	}
	if said := lldbError(lines); said != "" {
		return DebugStep{}, errors.New(said)
	}
	l.selected = 0
	step, _, _ := l.inspectStop(nil, fmt.Sprintf("lldb switched to thread #%d", id))
	return step, nil
}

func (l *lldbBackend) SetWatchpoint(expr string) error {
	l.frame(0)
	lines, err := l.runCmd("watchpoint set variable " + strings.TrimSpace(expr))
	if said := lldbError(lines); said != "" {
		return errors.New(said)
	}
	return err
}

// ClearWatchpoint takes back the watchpoints: lldb does not tell which of them watches what.
func (l *lldbBackend) ClearWatchpoint(string) error {
	_, err := l.runCmd("watchpoint delete")
	return err
}

// Open reads what a pointer points to.
func (l *lldbBackend) Open(expr string, frameIdx int) ([]DebugVariable, error) {
	return openPointer(l.Eval, expr, frameIdx)
}

// FrameVars reads the variables of a frame of the thread that stopped.
func (l *lldbBackend) FrameVars(frameIdx int) []DebugVariable {
	if l.lang == analysis.LangASM {
		return nil
	}
	l.frame(frameIdx)
	return l.variables()
}

func (l *lldbBackend) ExecConsole(rawCmd string, frameIdx int) ([]string, *DebugStep, bool, error) {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return nil, nil, false, nil
	}
	fields := strings.Fields(cmd)
	head := strings.ToLower(fields[0])
	if head == "q" || head == "quit" || head == "exit" {
		l.Close()
		exStep := DebugStep{
			Note: "lldb: session closed",
		}
		return []string{"lldb session closed."}, &exStep, true, nil
	}
	l.frame(frameIdx)
	lines, err := l.runCmd(cmd)
	if err != nil {
		return nil, nil, false, err
	}
	l.selected = -1 // the command may have selected another
	l.frame(0)
	step, _, exited := l.inspectStop(lines, "")
	if len(lines) == 0 && step.Note != "" {
		lines = []string{step.Note}
	}
	return lines, &step, exited, nil
}

// Interrupt signals the program, which makes lldb stop it: lldb itself, while it waits for the
// program, takes no notice of a signal.
func (l *lldbBackend) Interrupt() error {
	pid := int(l.pid.Load())
	if pid <= 0 {
		return errors.New("the program's process is not known")
	}
	return platform.Pause(pid)
}

// runCmd gives lldb a command and reads its answer, up to a line that lldb is asked to print
// after it. lldb repeats what it is given, the request for that line too: those are left out. What it
// says may also come after a prompt that it has written already.
func (l *lldbBackend) runCmd(command string) ([]string, error) {
	l.seq++
	marker := fmt.Sprintf("%s%d__", lldbMarkerPrefix, l.seq)
	command = strings.NewReplacer("\r", " ", "\n", " ").Replace(command)
	request := "script print('" + marker + "', flush=True)"
	if _, err := io.WriteString(l.stdin, command+"\n"+request+"\n"); err != nil {
		return nil, err
	}
	var lines []string
	for l.scanner.Scan() {
		ln, prompted := l.scanner.Text(), false
		for strings.HasPrefix(ln, "(lldb) ") {
			ln, prompted = strings.TrimPrefix(ln, "(lldb) "), true
		}
		trimmed := strings.TrimSpace(ln)
		if trimmed == marker {
			return lines, nil
		}
		if trimmed == "" || trimmed == "(lldb)" || prompted && (trimmed == strings.TrimSpace(command) || trimmed == request) || reLLDBServer.MatchString(trimmed) {
			continue
		}
		if m := reLLDBLaunched.FindStringSubmatch(ln); m != nil {
			pid, _ := strconv.ParseInt(m[1], 10, 64)
			l.launched.Store(true)
			l.pid.Store(pid)
		} else if reLLDBExited.MatchString(ln) {
			l.pid.Store(0)
		}
		lines = append(lines, ln)
	}
	if err := l.scanner.Err(); err != nil {
		return lines, err
	}
	return lines, io.EOF
}

// lldbFields are the parts of a line that lldb wrote in one of the formats above, after the
// number of the frame or the thread; ok tells whether it is such a line, and current whether lldb
// marks it as the selected one. The last parts may be empty: the tabs at the end of a line count.
func lldbFields(line, what string) (num int, fields []string, current, ok bool) {
	t := strings.TrimLeft(line, " ")
	if current = strings.HasPrefix(t, "*"); current {
		t = strings.TrimLeft(t[1:], " ")
	}
	rest, found := strings.CutPrefix(t, what+" #")
	if !found {
		return 0, nil, false, false
	}
	head, tail, found := strings.Cut(rest, ":\t")
	if num, err := strconv.Atoi(head); err == nil && found {
		return num, strings.Split(tail, "\t"), current, true
	}
	return 0, nil, false, false
}

func (l *lldbBackend) inspectStop(respLines []string, fallbackNote string) (DebugStep, []string, bool) {
	outLines := l.readOutput()
	l.selected = 0
	returned := ""
	for _, ln := range respLines {
		if m := reLLDBExited.FindStringSubmatch(ln); m != nil {
			return DebugStep{Note: fmt.Sprintf("Process exited (code %s)", m[1])}, outLines, true
		}
		if strings.Contains(strings.ToLower(ln), "process has exited") {
			return DebugStep{Note: "lldb: " + strings.TrimSpace(ln)}, outLines, true
		}
		if m := reLLDBReturned.FindStringSubmatch(strings.TrimSpace(ln)); m != nil && m[1] != "{" {
			returned = lldbValue(m[1]) // a structure goes on over more lines, and is not told
		}
	}

	// Where each thread is, and why the one that stopped did.
	threads, reason := l.threads()
	if own := ownThread(threads); own > 0 {
		_, _ = l.runCmd(fmt.Sprintf("thread select %d", own))
		threads, _ = l.threads()
		reason = "paused"
	}

	var frames []DebugFrame
	btLines, _ := l.runCmd(fmt.Sprintf("bt %d", lldbFrames))
	for _, ln := range btLines {
		idx, f, _, ok := lldbFields(ln, "frame")
		if !ok || len(f) < 4 {
			continue
		}
		fr := DebugFrame{Index: idx, FuncName: f[1], FilePath: f[2]}
		if fr.Line, _ = strconv.Atoi(f[3]); fr.FuncName == "" {
			fr.FuncName = f[0] // the address
		}
		frames = append(frames, fr)
	}
	if len(frames) == 0 {
		note := fallbackNote
		if said := lldbError(respLines); said != "" {
			note = "lldb: " + said
		}
		return DebugStep{Note: note}, outLines, false
	}

	if l.lang == analysis.LangASM {
		regLines, _ := l.runCmd("register read")
		for _, rl := range regLines {
			if m := reLLDBReg.FindStringSubmatch(rl); len(m) == 3 {
				frames[0].Vars = append(frames[0].Vars, DebugVariable{
					Name: m[1], Type: "reg", Value: lldbValue(m[2]), Scope: "reg",
				})
				if len(frames[0].Vars) >= 20 {
					break
				}
			}
		}
	} else {
		for i := range frames {
			switch {
			case frames[i].Line == 0: // code without its source: lldb knows no variables of it
			case i < lldbFramesRead:
				l.frame(frames[i].Index)
				frames[i].Vars = l.variables()
			default:
				frames[i].Unread = true
			}
		}
		l.frame(0)
	}

	top := frames[0]
	note := fallbackNote
	signal := ""
	if sig, ok := strings.CutPrefix(reason, "signal "); ok {
		signal = sig + ", "
	} else if m := reLLDBException.FindStringSubmatch(reason); m != nil {
		code, _ := strconv.ParseUint(m[1], 0, 32)
		if reason = platform.ExitText(int(code)); m[2] != "" {
			reason = strings.ToLower(m[2][:1]) + m[2][1:]
		}
		signal = reason + ", "
	} else if m := reLLDBMachException.FindStringSubmatch(reason); m != nil {
		if at := reLLDBFaultAddress.FindStringSubmatch(m[2]); at != nil {
			reason = m[1] + " at " + at[1]
		}
		signal = reason + ", "
	}
	if top.Line > 0 {
		note = fmt.Sprintf("lldb: %sstopped at %s (%s:%d)", signal, top.FuncName, filepath.Base(top.FilePath), top.Line)
	} else if reason != "" {
		note = fmt.Sprintf("lldb: %s, in %s", reason, top.FuncName)
	}
	if said := lldbError(respLines); said != "" && strings.Contains(said, "condition") {
		note += " · " + said // a condition that lldb cannot work out stops the program there
	}
	if returned != "" && l.inFunc != "" {
		note += fmt.Sprintf(" · %s returned %s", l.inFunc, returned)
	}
	l.inFunc = top.FuncName
	return DebugStep{Line: top.Line, FilePath: top.FilePath, Note: note, Frames: frames, Goroutines: threads}, outLines, false
}

// threads lists the program's threads, and tells why the current one has stopped.
func (l *lldbBackend) threads() (out []DebugGoroutine, reason string) {
	lines, _ := l.runCmd("thread list")
	for _, ln := range lines {
		id, f, current, ok := lldbFields(ln, "thread")
		if !ok || len(f) < 4 {
			continue
		}
		g := DebugGoroutine{ID: id, State: "stopped", FuncName: f[1], FilePath: f[2], Current: current, WaitNote: f[0]}
		g.Line, _ = strconv.Atoi(f[3])
		if current {
			reason = f[0]
		}
		out = append(out, g)
	}
	return out, reason
}

// variables reads the arguments and the local variables of the frame that lldb has selected.
func (l *lldbBackend) variables() []DebugVariable {
	args, _ := l.runCmd("frame variable --no-locals")
	locals, _ := l.runCmd("frame variable --no-args")
	return append(lldbVariables(args, "arg"), lldbVariables(locals, "local")...)
}

// lldbVariables reads what lldb lists of variables: "(type) name = value" each, where a value
// with parts goes on over the lines that follow, which are further in.
func lldbVariables(lines []string, scope string) []DebugVariable {
	var vars []DebugVariable
	var whole []string
	add := func() {
		if len(whole) == 0 {
			return
		}
		typ, rest, ok := lldbType(whole[0])
		name, first, found := strings.Cut(rest, " = ")
		if whole = append([]string{first}, whole[1:]...); ok && found {
			vars = append(vars, DebugVariable{Name: strings.TrimSpace(name), Type: typ, Value: lldbValue(whole...), Scope: scope})
		}
		whole = nil
	}
	for _, ln := range lines {
		switch {
		case strings.HasPrefix(ln, "("):
			add()
			whole = []string{ln}
		case len(whole) > 0 && (strings.HasPrefix(ln, " ") || strings.HasPrefix(ln, "}")):
			whole = append(whole, ln)
		default: // something else that lldb had to say
			add()
		}
	}
	add()
	return vars
}

// lldbType takes the type off the start of "(type) the rest". A type may have brackets of its own.
func lldbType(line string) (typ, rest string, ok bool) {
	depth := 0
	for i, c := range line {
		switch c {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return line[1:i], strings.TrimPrefix(line[i+1:], " "), true
			}
		}
	}
	return "", line, false
}

// lldbValue writes a value as the other debuggers do, which is what the tree of variables reads:
// in one line, the parts of a structure or an array in braces, and an address without the zeros
// before it. lldb writes "(x = 1, y = 2)" for a small one and
//
//	{
//	  at = (x = 5, y = 6)
//	  next = 0x00007fffffffd390
//	}
//
// for a larger one. What is in quotes is left as it is.
func lldbValue(lines ...string) string {
	var joined strings.Builder
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if s := joined.String(); s != "" && !strings.HasSuffix(s, "{") && !strings.HasPrefix(ln, "}") {
			joined.WriteString(", ")
		}
		joined.WriteString(ln)
	}
	s := joined.String()
	var out strings.Builder
	var closers []byte
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' && i+1 < len(s) {
				out.WriteByte(c)
				i++
				c = s[i]
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(':
			before := strings.TrimRight(s[:i], " ")
			if (before == "" || strings.HasSuffix(before, "=")) && reLLDBPart.MatchString(s[i:]) {
				closers, c = append(closers, '}'), '{'
			} else {
				closers = append(closers, ')')
			}
		case c == ')' && len(closers) > 0:
			c, closers = closers[len(closers)-1], closers[:len(closers)-1]
		case c == '0' && strings.HasPrefix(s[i:], "0x") && (i == 0 || !isWordByte(s[i-1])):
			j := i + 2
			for j < len(s)-1 && s[j] == '0' && isHexByte(s[j+1]) {
				j++
			}
			out.WriteString("0x")
			i = j - 1
			continue
		}
		out.WriteByte(c)
	}
	return out.String()
}

func isHexByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func (l *lldbBackend) readOutput() []string {
	data, err := os.ReadFile(l.outFile)
	if err != nil || len(data) == 0 {
		return nil
	}
	raw := strings.TrimRight(string(data), "\n")
	if raw == "" {
		return nil
	}
	return strings.Split(raw, "\n")
}

// resume lets the program run with a command of lldb, and tells where it stopped.
func (l *lldbBackend) resume(cmd, note string) (DebugStep, []string, bool, error) {
	l.frame(0)
	lines, err := l.runCmd(cmd)
	if err != nil {
		return DebugStep{}, nil, true, err
	}
	step, out, exited := l.inspectStop(lines, note)
	return step, out, exited, nil
}

func (l *lldbBackend) StepOver() (DebugStep, []string, bool, error) {
	if l.lang == analysis.LangASM {
		return l.resume("thread step-inst-over", "step-over")
	}
	return l.resume("thread step-over", "step-over")
}

func (l *lldbBackend) StepInto() (DebugStep, []string, bool, error) {
	if l.lang == analysis.LangASM {
		return l.resume("thread step-inst", "step-in")
	}
	return l.resume("thread step-in", "step-in")
}

func (l *lldbBackend) StepOut() (DebugStep, []string, bool, error) {
	return l.resume("thread step-out", "step-out")
}

func (l *lldbBackend) Continue() (DebugStep, []string, bool, error) {
	return l.resume("process continue", "continue")
}

func (l *lldbBackend) Eval(expr string, frameIdx int) (string, string) {
	l.frame(frameIdx)
	lines, err := l.runCmd("expression -- " + expr)
	if err != nil {
		return "", ""
	}
	if said := lldbError(lines); said != "" {
		return "err: " + said, "error"
	}
	for i, ln := range lines {
		m := reLLDBResult.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		whole := []string{m[2]}
		for _, more := range lines[i+1:] {
			if !strings.HasPrefix(more, " ") && !strings.HasPrefix(more, "}") {
				break
			}
			whole = append(whole, more)
		}
		return lldbValue(whole...), "lldb"
	}
	return "", ""
}

func (l *lldbBackend) Close() {
	if !l.closing.CompareAndSwap(false, true) {
		return
	}
	// lldb does not read commands while the program runs, and the program outlives an lldb that
	// is killed.
	if pid := int(l.pid.Load()); pid > 0 {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	}
	_, _ = io.WriteString(l.stdin, "quit\n")
	_ = l.stdin.Close()
	killDebugger(l.cmd)
	_ = l.answers.Close()
	if l.program != nil {
		_ = l.program.Wait()
	}
	_ = os.Remove(l.outFile)
	removeBuilt(l.binFile)
}
