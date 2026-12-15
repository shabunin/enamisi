package debugger

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/cbuild"
	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/term"
)

type gdbBackend struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	answers  *os.File
	scanner  *bufio.Scanner
	lang     analysis.Lang
	outFile  string
	binFile  string
	regNames []string
	bpNums   map[string]int
	wpNums   map[string]int // watchpoints, by what they watch
	attached bool           // to a program that ran already, which is to go on when this ends
	running  atomic.Bool    // the program runs, and gdb waits for it
	thread   int            // the one that stopped
	inFunc   string         // the function it stopped in
	seq      int
	pid      atomic.Int64 // of the program, while it runs
	closing  atomic.Bool
}

// gdbFrames is how many frames of a stack are listed, and gdbFramesRead of how many of them the
// variables are read at once; those of the others are read when the user looks at them.
const gdbFrames, gdbFramesRead = 50, 6

func (g *gdbBackend) Name() string {
	return "gdb"
}

func startGDBSession(parentCtx context.Context, lang analysis.Lang, o Options) (DebugBackend, DebugStep, []string, bool, error) {
	entryFile, targetName := o.File, o.Target
	gdbBin, err := resolveTool("gdb")
	if err != nil {
		return nil, DebugStep{}, nil, true, fmt.Errorf("gdb not installed (%s)", platform.InstallHint())
	}

	binFile := platform.TempFile("charm_gdb" + platform.ExeSuffix())
	outFile := binFile + ".out"
	_ = os.WriteFile(outFile, nil, 0o600)

	isGoTest := lang == analysis.LangGo && isGoTestTarget(entryFile, targetName)
	var cmd *exec.Cmd
	if o.Attach > 0 {
		cmd = exec.Command(gdbBin, "-q", "-nx", "-i=mi2", "-p", strconv.Itoa(o.Attach))
	} else {
		program, err := buildForDebugging(parentCtx, lang, o, binFile)
		if err != nil {
			_ = os.Remove(outFile)
			return nil, DebugStep{}, nil, true, err
		}
		cmd = exec.Command(gdbBin, "-q", "-nx", "-i=mi2", program)
	}
	cmd.Dir = o.dir()
	cmd.Env = programEnv(o)
	var on Terminal
	if o.onTerminal() { // the program shares the terminal of gdb
		on = o.TTY
	}
	stdin, stdout, err := startDebugger(cmd, false, on)
	if err != nil {
		return nil, DebugStep{}, nil, true, err
	}

	defer context.AfterFunc(parentCtx, func() { _ = cmd.Process.Kill() })()
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	g := &gdbBackend{
		cmd:     cmd,
		stdin:   stdin,
		answers: stdout,
		scanner: sc,
		lang:    lang,
		outFile: outFile,
		binFile: binFile,
		bpNums:  make(map[string]int),
	}

	// Drain initial (gdb) prompt
	greeting := g.readUntilPrompt()

	// Disable pagination & redirect inferior stdout/stderr cleanly to outFile
	_, _ = g.sendCmd(`-gdb-set pagination off`)
	// gdb writes the names of its commands in colour, in what it says of an error too: the note
	// of a refused step read "e[39;49;1;23;24;27mfinishe[m" for "finish".
	_, _ = g.sendCmd(`-gdb-set style enabled off`)
	if lang == analysis.LangASM {
		g.loadRegNames()
	}
	if o.Attach > 0 {
		g.attached = true
		g.pid.Store(int64(o.Attach))
		if list, _ := g.threads(); len(list) == 0 {
			why := "gdb could not attach to it"
			for _, ln := range greeting {
				if strings.HasPrefix(ln, `&"`) && (strings.Contains(ln, "ptrace") || strings.Contains(ln, "No such") || strings.Contains(ln, "not permitted")) {
					why = strings.TrimSpace(unescapeMI(strings.TrimSuffix(strings.TrimPrefix(ln, `&"`), `"`)))
				}
			}
			g.Close()
			return nil, DebugStep{}, nil, true, fmt.Errorf("process %d: %s", o.Attach, strings.TrimSuffix(why, "."))
		}
		for fp, lines := range o.Breakpoints {
			for ln, on := range lines {
				if on && ln > 0 {
					_ = g.SetBreakpoint(fp, ln, lookupBreakpointCond(fp, ln))
				}
			}
		}
		step, out, exited := g.inspectStop(nil, fmt.Sprintf("gdb: attached to process %d", o.Attach))
		step.Note = fmt.Sprintf("gdb: attached to process %d, which is at %s", o.Attach, strings.TrimPrefix(step.Note, "gdb: stopped at "))
		return g, step, out, exited, nil
	}

	// Set entry breakpoint + user breakpoints
	entrySym := targetName
	if entrySym == "" {
		if lang == analysis.LangASM {
			entrySym = "main"
			if src, err := os.ReadFile(entryFile); err == nil && reAsmStart.Match(src) {
				entrySym = "_start"
			}
		} else if lang == analysis.LangGo {
			entrySym = "main.main"
		} else {
			entrySym = "main"
		}
	}
	if lang == analysis.LangGo && entrySym == "main" {
		entrySym = "main.main"
	}
	if isGoTest && targetName != "" {
		if bodyLine := findGoFuncFirstBodyLine(entryFile, targetName); bodyLine > 0 {
			_ = g.SetBreakpoint(entryFile, bodyLine, "")
		} else {
			_, _ = g.sendCmd("-break-insert " + entrySym)
		}
	} else {
		_, _ = g.sendCmd("-break-insert " + entrySym)
	}
	for fp, lines := range o.Breakpoints {
		for ln, on := range lines {
			if on && ln > 0 {
				_ = g.SetBreakpoint(fp, ln, lookupBreakpointCond(fp, ln))
			}
		}
	}

	// Start target with redirected stdout/stderr so MI2 stream remains uncorrupted
	runArgs := ""
	if isGoTest && targetName != "" && targetName != "main" {
		runArgs = fmt.Sprintf("-test.run=^%s$ ", targetName)
	}
	for _, arg := range o.Args { // gdb starts the program with a shell
		runArgs += ShellQuote(arg) + " "
	}
	in, out := os.DevNull, outFile
	if on != nil {
		in, out = "CONIN$", "CONOUT$"
	}
	consoleRun := fmt.Sprintf("run %s< %s > %s 2>&1", runArgs, ShellQuote(in), ShellQuote(out))
	escRun := strings.ReplaceAll(strings.ReplaceAll(consoleRun, `\`, `\\`), `"`, `\"`)
	launch := fmt.Sprintf(`-interpreter-exec console "%s"`, escRun)
	if tty := o.tty(); tty != "" {
		_, _ = g.sendCmd("-inferior-tty-set " + tty)
		if runArgs != "" {
			_, _ = g.sendCmd("-exec-arguments " + runArgs)
		}
		launch = "-exec-run"
	}
	records, err := g.sendExecCmd(launch)
	if err != nil {
		g.Close()
		return nil, DebugStep{}, nil, true, err
	}
	step, output, exited := g.inspectStop(records, "Started "+entrySym)
	return g, step, output, exited, nil
}

func (g *gdbBackend) SetBreakpoint(filePath string, line int, cond string) error {
	if line <= 0 {
		return fmt.Errorf("invalid breakpoint line")
	}
	_ = g.ClearBreakpoint(filePath, line)
	var cmd string
	if cond != "" {
		esc := strings.ReplaceAll(cond, `\`, `\\`)
		esc = strings.ReplaceAll(esc, `"`, `\"`)
		cmd = fmt.Sprintf(`-break-insert -f -c "%s" --source %q --line %d`, esc, filePath, line)
	} else {
		cmd = fmt.Sprintf("-break-insert -f --source %q --line %d", filePath, line)
	}
	recs, err := g.sendCmd(cmd)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if strings.HasPrefix(r, "^error") {
			return errors.New(strings.TrimSuffix(strings.TrimSpace(parseMIFields(r)["msg"]), "."))
		}
		if strings.HasPrefix(r, "^done") && strings.Contains(r, "bkpt={") {
			top, _, _ := strings.Cut(r, ",locations=[")
			f := parseMIFields(top)
			num, nerr := strconv.Atoi(f["number"])
			if at, _ := strconv.Atoi(f["line"]); nerr == nil && at > 0 && at != line {
				// gdb puts it where the next code is, which is not where the user asked for it.
				_, _ = g.sendCmd(fmt.Sprintf("-break-delete %d", num))
				return &NoCodeError{Line: line, Next: at}
			}
			if nerr == nil && num > 0 {
				g.bpNums[dlvBPKey(filePath, line)] = num
			}
		}
	}
	return nil
}

func (g *gdbBackend) ClearBreakpoint(filePath string, line int) error {
	key := dlvBPKey(filePath, line)
	num, ok := g.bpNums[key]
	if !ok || num <= 0 {
		return nil
	}
	_, err := g.sendCmd(fmt.Sprintf("-break-delete %d", num))
	delete(g.bpNums, key)
	return err
}

func (g *gdbBackend) SetVariable(name, expr string, frameIdx int) error {
	_, _ = g.sendCmd(fmt.Sprintf("-stack-select-frame %d", frameIdx))
	assign := fmt.Sprintf("%s=(%s)", strings.TrimSpace(name), strings.TrimSpace(expr))
	esc := strings.ReplaceAll(assign, `\`, `\\`)
	esc = strings.ReplaceAll(esc, `"`, `\"`)
	recs, err := g.sendCmd(fmt.Sprintf(`-data-evaluate-expression "%s"`, esc))
	if err != nil {
		return err
	}
	for _, r := range recs {
		if strings.HasPrefix(r, "^error") {
			f := parseMIFields(r)
			return fmt.Errorf("gdb setvar failed: %s", f["msg"])
		}
	}
	return nil
}

func (g *gdbBackend) SwitchGoroutine(id int) (DebugStep, error) {
	recs, err := g.sendCmd(fmt.Sprintf("-thread-select %d", id))
	if err != nil {
		return DebugStep{}, err
	}
	step, _, _ := g.inspectStop(recs, fmt.Sprintf("gdb switched to thread #%d", id))
	return step, nil
}

func (g *gdbBackend) SetWatchpoint(expr string) error {
	expr = strings.TrimSpace(expr)
	recs, err := g.sendCmd(fmt.Sprintf("-break-watch %q", expr))
	for _, r := range recs {
		if strings.HasPrefix(r, "^error") {
			return errors.New(parseMIFields(r)["msg"])
		}
		if num, nerr := strconv.Atoi(parseMIFields(r)["number"]); nerr == nil && strings.Contains(r, "wpt={") {
			if g.wpNums == nil {
				g.wpNums = map[string]int{}
			}
			g.wpNums[expr] = num
		}
	}
	return err
}

// ClearWatchpoint takes back a watchpoint.
func (g *gdbBackend) ClearWatchpoint(expr string) error {
	num, ok := g.wpNums[strings.TrimSpace(expr)]
	if !ok {
		return nil // gdb drops one by itself when what it watches goes out of scope
	}
	delete(g.wpNums, strings.TrimSpace(expr))
	_, err := g.sendCmd(fmt.Sprintf("-break-delete %d", num))
	return err
}

// Open reads what a pointer points to.
func (g *gdbBackend) Open(expr string, frameIdx int) ([]DebugVariable, error) {
	return openPointer(g.Eval, expr, frameIdx)
}

// openPointer reads what a pointer of C points to, with a debugger's own evaluation.
func openPointer(eval func(expr string, frameIdx int) (string, string), expr string, frameIdx int) ([]DebugVariable, error) {
	inner := "(*" + expr + ")"
	val, typ := eval(inner, frameIdx)
	switch {
	case typ == "error":
		return nil, errors.New(strings.TrimPrefix(val, "err: "))
	case val == "":
		return nil, errors.New("the debugger gave no answer")
	}
	v := DebugVariable{Name: "*", Value: val, Scope: "deref", Expr: inner}
	v.Children = ParseCompoundChildren(v)
	return []DebugVariable{v}, nil
}

// FrameVars reads the variables of a frame of the thread that stopped.
func (g *gdbBackend) FrameVars(frameIdx int) []DebugVariable {
	if g.lang == analysis.LangASM {
		return nil
	}
	return g.readFrameVariables(g.thread, frameIdx)
}

// Interrupt signals the program, which makes gdb stop it.
func (g *gdbBackend) Interrupt() error {
	pid := int(g.pid.Load())
	if pid <= 0 {
		return errors.New("the program's process is not known")
	}
	return platform.Pause(pid)
}

// notice reads what every record may tell.
func (g *gdbBackend) notice(record string) {
	if strings.HasPrefix(record, "=thread-group-started") {
		pid, _ := strconv.ParseInt(parseMIFields(record)["pid"], 10, 64)
		g.pid.Store(pid)
	} else if strings.HasPrefix(record, "=thread-group-exited") {
		g.pid.Store(0)
	}
}

func (g *gdbBackend) ExecConsole(rawCmd string, frameIdx int) ([]string, *DebugStep, bool, error) {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return nil, nil, false, nil
	}
	fields := strings.Fields(cmd)
	head := strings.ToLower(fields[0])
	if head == "q" || head == "quit" || head == "exit" {
		g.Close()
		exStep := DebugStep{
			Note: "gdb: session closed",
		}
		return []string{"gdb session closed."}, &exStep, true, nil
	}
	_ = frameIdx
	esc := strings.ReplaceAll(cmd, `\`, `\\`)
	esc = strings.ReplaceAll(esc, `"`, `\"`)
	recs, err := g.sendConsoleCmd(fmt.Sprintf(`-interpreter-exec console "%s"`, esc))
	if err != nil {
		return nil, nil, false, err
	}
	var streamBuf strings.Builder
	for _, r := range recs {
		if strings.HasPrefix(r, "~\"") {
			body := strings.TrimSuffix(strings.TrimPrefix(r, "~\""), "\"")
			streamBuf.WriteString(unescapeMI(body))
		} else if strings.HasPrefix(r, "^error") {
			f := parseMIFields(r)
			if f["msg"] != "" {
				if streamBuf.Len() > 0 && !strings.HasSuffix(streamBuf.String(), "\n") {
					streamBuf.WriteByte('\n')
				}
				streamBuf.WriteString(f["msg"] + "\n")
			}
		}
	}
	var out []string
	rawText := strings.TrimRight(streamBuf.String(), "\r\n")
	if rawText != "" {
		for _, ln := range strings.Split(rawText, "\n") {
			out = append(out, strings.TrimRight(ln, "\r"))
		}
	}
	for _, r := range recs {
		if strings.HasPrefix(r, "^error") {
			return out, nil, false, nil
		}
	}
	step, _, exited := g.inspectStop(recs, "")
	if len(out) == 0 && step.Note != "" {
		out = []string{step.Note}
	}
	return out, &step, exited, nil
}

func (g *gdbBackend) sendConsoleCmd(mi string) ([]string, error) {
	g.seq++
	defer g.running.Store(false)
	if _, err := io.WriteString(g.stdin, mi+"\n"); err != nil {
		return nil, err
	}
	var all []string
	sawRunning := false
	sawStopped := false
	sawPrompt := false
	for g.scanner.Scan() {
		ln := g.scanner.Text()
		g.notice(ln)
		trimmed := strings.TrimSpace(ln)
		if strings.HasPrefix(trimmed, "^running") || strings.HasPrefix(trimmed, "*running") {
			sawRunning = true
			g.running.Store(true)
		}
		if strings.HasPrefix(trimmed, "*stopped") || strings.HasPrefix(trimmed, "^error") {
			sawStopped = true
			g.running.Store(false)
		}
		if trimmed == "(gdb)" {
			if !sawRunning || sawStopped {
				sawPrompt = true
				break
			}
			continue
		}
		all = append(all, ln)
	}
	if !sawPrompt {
		return all, errors.New("gdb has ended")
	}
	return all, nil
}

func (g *gdbBackend) readUntilPrompt() []string {
	var lines []string
	for g.scanner.Scan() {
		ln := g.scanner.Text()
		g.notice(ln)
		if strings.TrimSpace(ln) == "(gdb)" {
			break
		}
		lines = append(lines, ln)
	}
	return lines
}

func (g *gdbBackend) sendCmd(mi string) ([]string, error) {
	g.seq++
	if _, err := io.WriteString(g.stdin, mi+"\n"); err != nil {
		return nil, err
	}
	return g.readUntilPrompt(), nil
}

func (g *gdbBackend) sendExecCmd(mi string) ([]string, error) {
	g.running.Store(true)
	defer g.running.Store(false)
	if _, err := io.WriteString(g.stdin, mi+"\n"); err != nil {
		return nil, err
	}
	var all []string
	for g.scanner.Scan() {
		ln := g.scanner.Text()
		g.notice(ln)
		all = append(all, ln)
		if strings.HasPrefix(ln, "*stopped") || strings.HasPrefix(ln, "^error") {
			// Drain up to next (gdb) prompt
			for g.scanner.Scan() {
				next := g.scanner.Text()
				if strings.TrimSpace(next) == "(gdb)" {
					break
				}
				all = append(all, next)
			}
			return all, nil
		}
	}
	return all, errors.New("gdb has ended")
}

// miTuple is what a tuple of MI holds: its arguments are tuples too, and a value may have braces.
const miTuple = `(?:"(?:[^"\\]|\\.)*"|\{(?:"(?:[^"\\]|\\.)*"|[^{}"])*\}|[^{}"])*`

var (
	reAsmStart = regexp.MustCompile(`(?m)^\s*_start\s*:`)
	reMIThread = regexp.MustCompile(`id="(\d+)",target-id="((?:[^"\\]|\\.)*)",(?:details="[^"]*",)?(?:name="[^"]*",)?frame=\{(` + miTuple + `)\}`)
	reMIField  = regexp.MustCompile(`([a-zA-Z0-9_-]+)="((?:[^"\\]|\\.)*)"`)
	reMIFrame  = regexp.MustCompile(`frame=\{(` + miTuple + `)\}`)
	reMIVar    = regexp.MustCompile(`\{name="((?:[^"\\]|\\.)*)"(,arg="1")?(?:,type="((?:[^"\\]|\\.)*)")?(?:,value="((?:[^"\\]|\\.)*)")?\}`)
	reMIRegVal = regexp.MustCompile(`\{number="(\d+)",value="((?:[^"\\]|\\.)*)"\}`)
	reQuoted   = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
)

func unescapeMI(s string) string {
	var b bytes.Buffer
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			default:
				b.WriteByte(s[i])
			}
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func parseMIFields(s string) map[string]string {
	out := make(map[string]string)
	for _, m := range reMIField.FindAllStringSubmatch(s, -1) {
		out[m[1]] = unescapeMI(m[2])
	}
	return out
}

func (g *gdbBackend) loadRegNames() {
	recs, err := g.sendCmd("-data-list-register-names")
	if err != nil {
		return
	}
	for _, r := range recs {
		if idx := strings.Index(r, "register-names=["); idx >= 0 {
			body := r[idx+len("register-names=["):]
			for _, m := range reQuoted.FindAllStringSubmatch(body, -1) {
				g.regNames = append(g.regNames, m[1])
			}
			break
		}
	}
}

func (g *gdbBackend) readOutputLines() []string {
	data, err := os.ReadFile(g.outFile)
	if err != nil || len(data) == 0 {
		return nil
	}
	txt := strings.TrimRight(string(data), "\n")
	if txt == "" {
		return nil
	}
	return strings.Split(txt, "\n")
}

var asmRegisters = map[string][]string{
	"amd64": {"rax", "rbx", "rcx", "rdx", "rsi", "rdi", "rbp", "rsp", "r8", "r9", "r10", "r11", "r12", "r13", "r14", "r15", "rip", "eflags"},
	"arm64": {"x0", "x1", "x2", "x3", "x4", "x5", "x6", "x8", "x19", "x29", "x30", "sp", "pc", "cpsr"},
}[runtime.GOARCH]

func (g *gdbBackend) readRegisters() []DebugVariable {
	if len(g.regNames) == 0 {
		g.loadRegNames()
	}
	recs, err := g.sendCmd("-data-list-register-values x")
	if err != nil {
		return nil
	}
	var vars []DebugVariable
	for _, r := range recs {
		if !strings.Contains(r, "register-values=[") {
			continue
		}
		for _, m := range reMIRegVal.FindAllStringSubmatch(r, -1) {
			num, _ := strconv.Atoi(m[1])
			if num < 0 || num >= len(g.regNames) {
				continue
			}
			name := g.regNames[num]
			if !slices.Contains(asmRegisters, name) {
				continue
			}
			vars = append(vars, DebugVariable{
				Name:  name,
				Type:  "register",
				Value: unescapeMI(m[2]),
				Scope: "reg",
			})
		}
	}
	return vars
}

// readFrameVariables lists the arguments and the variables of a frame of a thread.
func (g *gdbBackend) readFrameVariables(thread, frameIdx int) []DebugVariable {
	where := ""
	switch {
	case thread > 0: // gdb takes --frame only with --thread
		where = fmt.Sprintf("--thread %d --frame %d ", thread, frameIdx)
	case frameIdx > 0:
		return nil
	}
	list := func(how string) (found [][]string) {
		recs, _ := g.sendCmd("-stack-list-variables " + where + how)
		for _, r := range recs {
			if strings.Contains(r, "variables=[") {
				found = append(found, reMIVar.FindAllStringSubmatch(r, -1)...)
			}
		}
		return found
	}
	// Types come with the values of simple variables only, so both are asked for.
	types := list("--simple-values")
	var vars []DebugVariable
	for i, vm := range list("--all-values") {
		v := DebugVariable{Name: unescapeMI(vm[1]), Value: unescapeMI(vm[4]), Scope: "local"}
		if vm[2] != "" {
			v.Scope = "arg"
		}
		if i < len(types) && types[i][1] == vm[1] {
			v.Type = unescapeMI(types[i][3])
		}
		if len(v.Value) > 96 {
			v.Value = v.Value[:93] + "..."
		}
		vars = append(vars, v)
	}
	return vars
}

func (g *gdbBackend) inspectStop(records []string, fallbackNote string) (DebugStep, []string, bool) {
	outLines := g.readOutputLines()
	reason, refused := "", ""
	stopFields := map[string]string{}
	for _, r := range records {
		if strings.HasPrefix(r, "*stopped") {
			stopFields = parseMIFields(r)
			reason = stopFields["reason"]
		}
		if strings.HasPrefix(r, "^error") {
			msg := parseMIFields(r)["msg"]
			if strings.Contains(msg, "not being run") {
				return DebugStep{Note: "gdb: " + msg}, outLines, true
			}
			// gdb did not do it, and the program is where it was: stepping out of the outermost
			// function is refused so. The step tells why, and shows the program as it stands;
			// with the note alone, the stack and the variables were gone from the screen.
			refused = "gdb: " + msg
		}
	}
	if strings.HasPrefix(reason, "exited") {
		note := fmt.Sprintf("Process exited (%s)", reason)
		if code, ok := stopFields["exit-code"]; ok {
			note = fmt.Sprintf("Process exited (code %s)", code)
		}
		return DebugStep{
			Note: note,
		}, outLines, true
	}

	signal := ""
	switch {
	case stopFields["signal-name"] != "":
		signal = fmt.Sprintf("%s (%s) ", stopFields["signal-name"], stopFields["signal-meaning"])
	case strings.Contains(reason, "watchpoint"):
		signal = fmt.Sprintf("%s: %s -> %s ", stopFields["exp"], stopFields["old"], stopFields["new"])
	}

	threads, thread := g.threads()
	if own := ownThread(threads); own > 0 {
		_, _ = g.sendCmd(fmt.Sprintf("-thread-select %d", own))
		threads, thread = g.threads()
		signal, reason = "paused, ", "paused"
	}
	g.thread = thread

	// Fetch real stack frames
	var frames []DebugFrame
	frameRecs, _ := g.sendCmd(fmt.Sprintf("-stack-list-frames 0 %d", gdbFrames-1))
	for _, r := range frameRecs {
		if !strings.Contains(r, "stack=[") {
			continue
		}
		for _, fm := range reMIFrame.FindAllStringSubmatch(r, -1) {
			f := parseMIFields(fm[1])
			lvl, _ := strconv.Atoi(f["level"])
			ln, _ := strconv.Atoi(f["line"])
			fp := f["fullname"]
			if fp == "" {
				fp = f["file"]
			}
			fn := f["func"]
			if fn == "" {
				fn = f["addr"]
			}
			frames = append(frames, DebugFrame{
				Index:    lvl,
				FuncName: fn,
				FilePath: fp,
				Line:     ln,
			})
		}
	}

	// Fetch real local variables (or registers for assembly) per frame
	if g.lang == analysis.LangASM {
		regs := g.readRegisters()
		if len(frames) == 0 {
			ln, _ := strconv.Atoi(stopFields["line"])
			fp := stopFields["fullname"]
			if fp == "" {
				fp = stopFields["file"]
			}
			if stopFields["func"] != "" {
				frames = []DebugFrame{{FuncName: stopFields["func"], FilePath: fp, Line: ln, Vars: regs}}
			}
		} else {
			frames[0].Vars = regs
		}
	} else {
		if len(frames) == 0 {
			ln, _ := strconv.Atoi(stopFields["line"])
			fp := stopFields["fullname"]
			if fp == "" {
				fp = stopFields["file"]
			}
			if stopFields["func"] != "" {
				frames = []DebugFrame{{FuncName: stopFields["func"], FilePath: fp, Line: ln, Vars: g.readFrameVariables(thread, 0)}}
			}
		} else {
			for i := range frames {
				if i < gdbFramesRead {
					frames[i].Vars = g.readFrameVariables(thread, frames[i].Index)
				} else {
					frames[i].Unread = true
				}
			}
		}
	}

	if len(frames) == 0 && refused != "" {
		return DebugStep{Note: refused}, outLines, false
	}
	if len(frames) == 0 {
		return DebugStep{Note: fallbackNote}, outLines, false
	}
	top := frames[0]
	note := fallbackNote
	if top.FuncName != "" && top.Line > 0 {
		note = fmt.Sprintf("gdb: %sstopped at %s (%s:%d)", signal, top.FuncName, filepath.Base(top.FilePath), top.Line)
	} else if reason != "" {
		note = "gdb: " + reason
	}
	if value, ok := stopFields["return-value"]; ok && reason == "function-finished" && g.inFunc != "" {
		note += fmt.Sprintf(" · %s returned %s", g.inFunc, value)
	}
	g.inFunc = top.FuncName
	if refused != "" {
		note = refused
	}

	return DebugStep{
		Line:     top.Line,
		FilePath: top.FilePath,
		Note:     note,
		Frames:   frames,

		Goroutines: threads,
	}, outLines, false
}

// threads lists the program's threads, and tells which of them is the current one.
func (g *gdbBackend) threads() (out []DebugGoroutine, selected int) {
	recs, _ := g.sendCmd("-thread-info")
	for _, r := range recs {
		current := parseMIFields(r)["current-thread-id"]
		if id, err := strconv.Atoi(current); err == nil {
			selected = id
		}
		for _, m := range reMIThread.FindAllStringSubmatch(r, -1) {
			id, _ := strconv.Atoi(m[1])
			f := parseMIFields(m[3])
			line, _ := strconv.Atoi(f["line"])
			out = append(out, DebugGoroutine{ID: id, State: unescapeMI(m[2]), FuncName: f["func"], FilePath: f["fullname"], Line: line, Current: m[1] == current})
		}
	}
	return out, selected
}

func (g *gdbBackend) StepOver() (DebugStep, []string, bool, error) {
	cmd := "-exec-next"
	if g.lang == analysis.LangASM {
		cmd = "-exec-next-instruction"
	}
	recs, err := g.sendExecCmd(cmd)
	if err != nil {
		return DebugStep{}, nil, true, err
	}
	st, out, exited := g.inspectStop(recs, "step over")
	return st, out, exited, nil
}

func (g *gdbBackend) StepInto() (DebugStep, []string, bool, error) {
	cmd := "-exec-step"
	if g.lang == analysis.LangASM {
		cmd = "-exec-step-instruction"
	}
	recs, err := g.sendExecCmd(cmd)
	if err != nil {
		return DebugStep{}, nil, true, err
	}
	st, out, exited := g.inspectStop(recs, "step into")
	return st, out, exited, nil
}

func (g *gdbBackend) StepOut() (DebugStep, []string, bool, error) {
	recs, err := g.sendExecCmd("-exec-finish")
	if err != nil {
		return DebugStep{}, nil, true, err
	}
	st, out, exited := g.inspectStop(recs, "step out")
	return st, out, exited, nil
}

func (g *gdbBackend) Continue() (DebugStep, []string, bool, error) {
	recs, err := g.sendExecCmd("-exec-continue")
	if err != nil {
		return DebugStep{}, nil, true, err
	}
	st, out, exited := g.inspectStop(recs, "continue")
	return st, out, exited, nil
}

func (g *gdbBackend) Eval(expr string, frameIdx int) (string, string) {
	_, _ = g.sendCmd(fmt.Sprintf("-stack-select-frame %d", frameIdx))
	escaped := strings.ReplaceAll(expr, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	recs, err := g.sendCmd(fmt.Sprintf(`-data-evaluate-expression "%s"`, escaped))
	if err != nil {
		return "", ""
	}
	for _, r := range recs {
		if strings.HasPrefix(r, "^done") {
			f := parseMIFields(r)
			if val, ok := f["value"]; ok {
				return val, "gdb"
			}
		}
		if strings.HasPrefix(r, "^error") {
			f := parseMIFields(r)
			return "err: " + f["msg"], "error"
		}
	}
	return "", ""
}

func (g *gdbBackend) Close() {
	if !g.closing.CompareAndSwap(false, true) {
		return
	}
	defer g.answers.Close()
	if g.attached {
		// The program goes on by itself: gdb has to take its breakpoints out of it and let go, which
		// it does only while the program is stopped.
		if g.running.Load() {
			_ = g.Interrupt()
			for wait := 0; wait < 200 && g.running.Load(); wait++ {
				time.Sleep(10 * time.Millisecond)
			}
		}
		waited := false
		if !g.running.Load() {
			_, _ = io.WriteString(g.stdin, "-target-detach\n-gdb-exit\n")
			done := make(chan struct{})
			waited = true
			go func() { _ = g.cmd.Wait(); close(done) }()
			select {
			case <-done:
				_ = g.stdin.Close()
				_ = os.Remove(g.outFile)
				return
			case <-time.After(2 * time.Second):
			}
		}
		_ = g.cmd.Process.Kill()
		if !waited {
			_ = g.cmd.Wait()
		}
		_ = g.stdin.Close()
		_ = os.Remove(g.outFile)
		return
	}
	// gdb does not read commands while the program runs, and killing gdb kills what it started.
	if pid := int(g.pid.Load()); pid > 0 {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	}
	_ = g.cmd.Process.Kill()
	_ = g.stdin.Close()
	_ = g.cmd.Wait()
	_ = os.Remove(g.outFile)
	removeBuilt(g.binFile)
}

// buildError is what the compiler had to say.
type buildError string

func (e buildError) Error() string { return "build failed: " + string(e) }

// buildForDebugging compiles a program without optimizations, as bin, or has its project build it.
// It returns the program's path.
func buildForDebugging(ctx context.Context, lang analysis.Lang, o Options, bin string) (string, error) {
	file := o.File
	c := Command{Dir: filepath.Dir(file)}
	switch lang {
	case analysis.LangASM, analysis.LangC:
		project, ok, err := projectCommand(ctx, o.dir(), file, o.Program)
		switch {
		case err != nil:
			return "", err
		case ok:
			c = project
		case lang == analysis.LangASM:
			if c.Steps, err = AsmBuildSteps(file, bin); err != nil {
				return "", err
			}
		default:
			args, err := CBuildArgs(file, bin, "-O0")
			if err != nil {
				return "", err
			}
			c.Steps = [][]string{args}
		}
	default:
		goBin, err := needTool("go")
		if err != nil {
			return "", err
		}
		if isGoTestTarget(file, o.Target) {
			c.Steps = [][]string{{goBin, "test", "-c", "-gcflags=all=-N", "-o", bin, "."}}
		} else {
			c.Steps = [][]string{{goBin, "build", "-buildvcs=false", "-gcflags=all=-N", "-gcflags=.=-N -l", "-o", bin, "."}}
		}
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" { // where the debugging information is compressed as Go alone knows it
			c.Steps[0] = slices.Insert(c.Steps[0], 2, "-ldflags=-compressdwarf=false")
		}
	}
	for _, argv := range c.Steps {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = c.Dir
		platform.ConfigureProcessGroup(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", buildError(strings.TrimSpace(string(out)))
		}
	}
	if c.Program == nil {
		return bin, nil
	}
	program, err := c.Program(ctx)
	if err == nil && !cbuild.HasDebugInfo(program) {
		err = buildError(filepath.Base(program) + " has no debug information: the project must compile it with -g")
	}
	return program, err
}

// programEnv is the environment for a program that runs in the debugger.
func programEnv(o Options) []string {
	if o.TTY == nil {
		return append(os.Environ(), o.Env...)
	}
	return append(term.Environ(), o.Env...)
}
