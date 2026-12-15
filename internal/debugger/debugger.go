package debugger

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/cbuild"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

// DebugVariable represents a live scoped argument, local, register, or nested struct/map/slice child in a stack frame.
type DebugVariable struct {
	Name     string
	Type     string
	Value    string
	Addr     string
	Scope    string // "arg", "local", "reg", "global", "field", "elem"
	Changed  bool
	Children []DebugVariable
	Expr     string // what to ask the debugger for, to have this value
	Lazy     bool   // it has parts, which are read from the debugger when the user opens it
}

// VarTreeRow represents a single flattened row in the interactive Unicode struct/slice/map tree inspector.
type VarTreeRow struct {
	Path        string
	Expr        string // what gives the value, for the debugger to evaluate; empty if that is not known
	Name        string
	Type        string
	Value       string
	Scope       string
	Depth       int
	HasChildren bool
	Expanded    bool
	Changed     bool
	StyledLine  string
	CompactLine string
}

// DebugFrame represents one frame on the live call stack.
type DebugFrame struct {
	Index    int
	FuncName string
	FilePath string
	Line     int
	Vars     []DebugVariable
	Unread   bool // its variables are read when the user looks at it
}

// Where names a frame: its number, its function, and the file and line if the debugger knows
// them. It does not for code that has no source, as that of the C library.
func (f DebugFrame) Where() string {
	if f.FilePath == "" || f.Line <= 0 {
		return fmt.Sprintf("#%d %s", f.Index, f.FuncName)
	}
	return fmt.Sprintf("#%d %s (%s:%d)", f.Index, f.FuncName, filepath.Base(f.FilePath), f.Line)
}

// DebugGoroutine captures a live goroutine or OS thread state.
type DebugGoroutine struct {
	ID       int
	State    string
	FuncName string
	FilePath string
	Line     int
	Current  bool
	WaitNote string
}

// DebugStep represents one real stop snapshot captured from dlv, gdb, or python3 bdb.
type DebugStep struct {
	Line       int
	FilePath   string
	Note       string
	StdoutLine string
	Frames     []DebugFrame
	Goroutines []DebugGoroutine
	Focus      int // the frame to show: the innermost, or the program's own where it died in the runtime
}

// DebugBackend abstracts a live OS debugger process (Delve, GDB MI2, LLDB, or CPython bdb).
type DebugBackend interface {
	Name() string
	StepOver() (DebugStep, []string, bool, error)
	StepInto() (DebugStep, []string, bool, error)
	StepOut() (DebugStep, []string, bool, error)
	Continue() (DebugStep, []string, bool, error)
	Eval(expr string, frameIdx int) (string, string)
	SetBreakpoint(filePath string, line int, cond string) error
	ClearBreakpoint(filePath string, line int) error
	SetVariable(name, expr string, frameIdx int) error
	SwitchGoroutine(id int) (DebugStep, error)
	SetWatchpoint(expr string) error
	ExecConsole(cmd string, frameIdx int) ([]string, *DebugStep, bool, error)
	// Interrupt stops the program while one of the calls above waits for it. It may be called from
	// another goroutine than theirs, as may Close.
	Interrupt() error
	Close()
}

// What some of the backends can do besides.
type (
	// opener reads the parts of a value that the user opens.
	opener interface {
		Open(expr string, frameIdx int) ([]DebugVariable, error)
	}
	// catcher stops where an exception is raised.
	catcher interface{ Catch(on bool) error }
	// unwatcher takes back a watchpoint.
	unwatcher interface{ ClearWatchpoint(expr string) error }
	// frameReader reads the variables of a frame that were not read when the program stopped.
	frameReader interface {
		FrameVars(frameIdx int) []DebugVariable
	}
)

// DebugSession holds a live interactive debugger session backed by real dlv, gdb, lldb, or python3.
type DebugSession struct {
	BackendName    string
	TargetName     string
	EntryFile      string
	Active         bool
	Paused         bool
	Running        bool // an action is waiting for the program to stop
	Exited         bool
	StepIdx        int
	SelectedFrame  int
	ActiveSubView  string // "stack", "vars", "goroutines", "watches", "console"
	Breakpoints    map[string]map[int]bool
	Watches        []string
	Watchpoints    map[string]string
	ExpandedVars   map[string]bool
	ConsoleLog     []string
	ConsoleHistory []string
	Output         []string
	Steps          []DebugStep

	Refused []Spot                    // breakpoints that were dropped at the start: nothing runs there
	Catch   bool                      // stop where the program's own code raises an exception
	Logs    map[string]map[int]string // messages of the breakpoints that tell and do not stop
	// Tell, if set, is called when such a breakpoint has said something, while the program runs:
	// from another goroutine than the one that the session belongs to, which then calls Told.
	Tell   func()
	toldMu sync.Mutex
	told   []string // what they said and ConsoleLog does not have yet

	interrupted atomic.Bool // the user asked the program to stop where it is

	backend DebugBackend
	pending []func()             // what to tell the backend once the program stops
	evals   map[string][2]string // what expressions gave at the stop and in the frame that are shown
}

func resolveTool(name string) (string, error) {
	if p := platform.ResolveTool(name); p != "" {
		return p, nil
	}
	return "", fmt.Errorf("%s not found in PATH", name)
}

// PreferredBackend allows user settings (`prefer_debugger`) to override automatic debugger selection ("auto", "dlv", "gdb", "lldb").
var PreferredBackend = "auto"

// BreakpointConds maps filePath -> 1-based line -> condition expression (e.g. "i == 5" or "x > 10").
var (
	breakpointCondsMu sync.RWMutex
	BreakpointConds   = make(map[string]map[int]string)
)

// SetBreakpointCond sets or clears a conditional expression on a breakpoint at (filePath, line).
func SetBreakpointCond(filePath string, line int, cond string) {
	breakpointCondsMu.Lock()
	defer breakpointCondsMu.Unlock()
	if BreakpointConds == nil {
		BreakpointConds = make(map[string]map[int]string)
	}
	cond = strings.TrimSpace(cond)
	if cond == "" {
		if BreakpointConds[filePath] != nil {
			delete(BreakpointConds[filePath], line)
		}
		return
	}
	if BreakpointConds[filePath] == nil {
		BreakpointConds[filePath] = make(map[int]string)
	}
	BreakpointConds[filePath][line] = cond
}

func lookupBreakpointCond(filePath string, line int) string {
	breakpointCondsMu.RLock()
	defer breakpointCondsMu.RUnlock()
	if BreakpointConds == nil {
		return ""
	}
	if m := BreakpointConds[filePath]; m != nil {
		if c := strings.TrimSpace(m[line]); c != "" {
			return c
		}
	}
	return ""
}

// Options says what to debug.
type Options struct {
	Root        string // project directory
	File        string
	Target      string // function to stop in first
	Breakpoints map[string]map[int]bool
	Program     string                    // target of the C project to debug, if the user chose one
	TTY         Terminal                  // for the program; without one its input is empty and its output captured
	Args        []string                  // what the program is started with
	Env         []string                  // NAME=value, added to the environment of the program
	Watches     []string                  // expressions to show at each stop
	Catch       bool                      // stop where the program's own code raises an exception (Python)
	Logs        map[string]map[int]string // messages of the breakpoints that tell and do not stop
	Attach      int                       // the process to debug, if it runs already
}

// Terminal is where a program runs that is debugged.
type Terminal interface {
	// Path is the name of its device, for a debugger to start the program on it. On Windows there is
	// none: what is started on the terminal has its children there too.
	Path() string
	// Start starts a program on the terminal.
	Start(cmd *exec.Cmd) error
}

// tty is the name of the device of the program's terminal, if it has one.
func (o Options) tty() string {
	if o.TTY == nil {
		return ""
	}
	return o.TTY.Path()
}

// onTerminal reports whether the program is on the terminal only if it is started there, by the editor
// or by a debugger that is there itself: on Windows a terminal has no name to give to a debugger.
func (o Options) onTerminal() bool { return o.TTY != nil && o.TTY.Path() == "" && o.Attach == 0 }

// startDebugger starts a debugger that takes commands from one pipe and answers to another, with what
// it writes on its standard error too if said is true. It is started on a terminal if one is given:
// not for itself, but for the program, which it starts there.
func startDebugger(cmd *exec.Cmd, said bool, on Terminal) (commands, answers *os.File, err error) {
	theirCommands, commands, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer theirCommands.Close()
	answers, theirAnswers, err := os.Pipe()
	if err != nil {
		commands.Close()
		return nil, nil, err
	}
	defer theirAnswers.Close()
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err == nil {
		defer null.Close()
		cmd.Stdin, cmd.Stdout, cmd.Stderr = theirCommands, theirAnswers, null
		if said {
			cmd.Stderr = theirAnswers
		}
		if on != nil {
			err = on.Start(cmd)
		} else {
			platform.HideConsole(cmd)
			err = cmd.Start()
		}
	}
	if err != nil {
		commands.Close()
		answers.Close()
		return nil, nil, err
	}
	return commands, answers, nil
}

// ownThread is the thread to look at after a pause on Windows: the first of the program's own. Windows
// pauses a program with a thread that it starts there, and which stops at a breakpoint that is not the
// program's. It is 0 if this is not why the program has stopped.
func ownThread(threads []DebugGoroutine) int {
	own, paused := 0, false
	for _, t := range threads {
		switch {
		case strings.Contains(t.FuncName, "DbgBreakPoint") || strings.Contains(t.FuncName, "DbgUiRemoteBreakin"):
			paused = paused || t.Current
		case own == 0 || t.ID < own:
			own = t.ID
		}
	}
	if !paused {
		return 0
	}
	return own
}

// killDebugger ends a debugger, and what it has started to debug with.
func killDebugger(cmd *exec.Cmd) {
	platform.KillTree(cmd.Process.Pid)
	_ = cmd.Wait()
}

// removeBuilt removes a program that was built to be debugged, and what came with it. Windows may keep
// a program for a moment after it has ended; what is then left goes with the editor's other temporary
// files.
func removeBuilt(bin string) {
	base := strings.TrimSuffix(bin, ".exe")
	for _, f := range []string{bin + ".o", base + ".pdb", base + ".ilk"} {
		_ = os.Remove(f)
	}
	_ = os.RemoveAll(bin + ".dSYM") // where the compiler puts the debug information on macOS
	if err := os.Remove(bin); err == nil || errors.Is(err, os.ErrNotExist) || runtime.GOOS != "windows" {
		return
	}
	go func() {
		for range 100 {
			time.Sleep(50 * time.Millisecond)
			if err := os.Remove(bin); err == nil || errors.Is(err, os.ErrNotExist) {
				return
			}
		}
	}()
}

func (o Options) dir() string {
	if o.Root != "" {
		return o.Root
	}
	return filepath.Dir(o.File)
}

// Launch builds a program and starts it in a debugger: Delve for Go, GDB or LLDB for C and assembly,
// Python's own bdb for Python. If that fails the session has exited and its step says why.
func Launch(parentCtx context.Context, o Options) *DebugSession {
	entryFile, targetName, breakpoints := o.File, o.Target, o.Breakpoints
	if breakpoints == nil {
		breakpoints = make(map[string]map[int]bool)
		o.Breakpoints = breakpoints
	}
	lang := analysis.DetectLang(entryFile)
	if cbuild.IsBuildFile(entryFile) {
		lang = analysis.LangC
	}

	var (
		backend   DebugBackend
		firstStep DebugStep
		output    []string
		exited    bool
		err       error
	)

	startNativeCDebug := func() (DebugBackend, DebugStep, []string, bool, error) {
		if parentCtx.Err() != nil {
			return nil, DebugStep{}, nil, true, parentCtx.Err()
		}
		preferLLDB := PreferredBackend == "lldb" || (PreferredBackend == "auto" && runtime.GOOS == "darwin")
		if preferLLDB {
			b, st, out, ex, e := startLLDBSession(parentCtx, lang, o)
			if e == nil || parentCtx.Err() != nil || errors.As(e, new(buildError)) {
				return b, st, out, ex, e
			}
			gb, gst, gout, gex, ge := startGDBSession(parentCtx, lang, o)
			if ge == nil {
				return gb, gst, gout, gex, nil
			}
			return nil, DebugStep{}, nil, true, fmt.Errorf("lldb: %v | gdb: %v", e, ge)
		}
		b, st, out, ex, e := startGDBSession(parentCtx, lang, o)
		if e == nil || parentCtx.Err() != nil || errors.As(e, new(buildError)) {
			return b, st, out, ex, e
		}
		lb, lst, lout, lex, le := startLLDBSession(parentCtx, lang, o)
		if le == nil {
			return lb, lst, lout, lex, nil
		}
		return nil, DebugStep{}, nil, true, fmt.Errorf("gdb: %v | lldb: %v", e, le)
	}

	switch {
	case o.Attach > 0 && lang == analysis.LangPython:
		err = errors.New("a Python program that runs already cannot be debugged; start it with Space d")
	case o.Attach > 0 && (lang == analysis.LangASM || lang == analysis.LangC):
		backend, firstStep, output, exited, err = startGDBSession(parentCtx, lang, o)
	case o.Attach > 0:
		backend, firstStep, output, exited, err = startDelveSession(parentCtx, o)
		if err != nil && parentCtx.Err() == nil {
			if nb, nst, nout, nex, nerr := startGDBSession(parentCtx, lang, o); nerr == nil {
				backend, firstStep, output, exited, err = nb, nst, nout, nex, nil
			} else {
				err = fmt.Errorf("dlv: %w | gdb: %w", err, nerr)
			}
		}
	case lang == analysis.LangASM || lang == analysis.LangC:
		backend, firstStep, output, exited, err = startNativeCDebug()
	case lang == analysis.LangPython:
		backend, firstStep, output, exited, err = startPythonSession(parentCtx, o)
	default: // Go: honor explicit gdb/lldb override, otherwise try Delve first then fallback
		if PreferredBackend == "gdb" || PreferredBackend == "lldb" {
			backend, firstStep, output, exited, err = startNativeCDebug()
		} else {
			backend, firstStep, output, exited, err = startDelveSession(parentCtx, o)
			if err != nil && parentCtx.Err() == nil && !errors.As(err, new(buildError)) {
				nb, nst, nout, nex, nerr := startNativeCDebug()
				if nerr == nil {
					backend, firstStep, output, exited, err = nb, nst, nout, nex, nil
				} else {
					err = fmt.Errorf("dlv: %w | %w", err, nerr)
				}
			}
		}
	}

	if err != nil {
		return &DebugSession{
			BackendName:   "unavailable",
			TargetName:    targetName,
			EntryFile:     entryFile,
			Active:        true,
			Paused:        true,
			Exited:        true,
			StepIdx:       0,
			ActiveSubView: "stack",
			Breakpoints:   breakpoints,
			Watchpoints:   make(map[string]string),
			ExpandedVars:  make(map[string]bool),
			ConsoleLog:    strings.Split("Cannot debug: "+err.Error(), "\n"),
			Steps:         []DebugStep{{Note: "Cannot debug: " + err.Error()}},
		}
	}

	receive(&firstStep)
	sess := &DebugSession{
		BackendName:   backend.Name(),
		TargetName:    targetName,
		EntryFile:     entryFile,
		Active:        true,
		Paused:        !exited,
		Exited:        exited,
		StepIdx:       0,
		SelectedFrame: firstStep.Focus,
		ActiveSubView: "stack",
		Breakpoints:   breakpoints,
		Watches:       append(defaultWatches(lang), o.Watches...),
		Watchpoints:   make(map[string]string),
		ExpandedVars:  make(map[string]bool),
		ConsoleLog: []string{
			initialConsoleBanner(backend.Name(), firstStep.Note),
		},
		Output:  output,
		Steps:   []DebugStep{firstStep},
		Catch:   o.Catch,
		Logs:    o.Logs,
		backend: backend,
	}
	sess.Watches = slices.Compact(sess.Watches[:len(sess.Watches):len(sess.Watches)])
	for i := len(sess.Watches) - 1; i >= 0; i-- { // each once
		if slices.Index(sess.Watches, sess.Watches[i]) != i {
			sess.Watches = slices.Delete(sess.Watches, i, i+1)
		}
	}
	if !exited {
		notes, refused := checkBreakpoints(backend, lang, breakpoints)
		sess.Refused = refused
		sess.ConsoleLog = append(sess.ConsoleLog, notes...)
		for _, at := range refused {
			delete(sess.Breakpoints[at.File], at.Line)
		}
	}
	return sess
}

// NoCodeError says that a breakpoint cannot be where it was asked for: nothing runs at that line.
type NoCodeError struct {
	Line int
	Next int // the next line where something does, if the debugger tells
}

func (e *NoCodeError) Error() string {
	if e.Next > 0 {
		return fmt.Sprintf("nothing runs at line %d; the next line that does is %d", e.Line, e.Next)
	}
	return fmt.Sprintf("nothing runs at line %d", e.Line)
}

// Spot is a line of a file.
type Spot struct {
	File string
	Line int
}

// checkBreakpoints sets the breakpoints once more, now that the debugger can say what it makes of
// them, and tells of those that it does not take: a condition it cannot read, which is dropped,
// better to stop there each time than never; a line where nothing runs. Breakpoints in files of
// another language than lang, if one is given, are for another program. Those where nothing runs
// are returned: they are of no use to any program.
func checkBreakpoints(backend DebugBackend, lang analysis.Lang, breakpoints map[string]map[int]bool) (notes []string, refused []Spot) {
	native := func(l analysis.Lang) bool { return l == analysis.LangC || l == analysis.LangASM }
	for file, lines := range breakpoints {
		if l := analysis.DetectLang(file); lang != "" && l != lang && !(native(l) && native(lang)) {
			continue
		}
		for line, on := range lines {
			if !on {
				continue
			}
			cond := lookupBreakpointCond(file, line)
			err := backend.SetBreakpoint(file, line, cond)
			if err != nil && cond != "" {
				if again := backend.SetBreakpoint(file, line, ""); again == nil {
					notes = append(notes, fmt.Sprintf("Condition `%s` of %s:%d is refused (%v): it stops there every time", cond, filepath.Base(file), line, err))
					continue
				}
			}
			if err != nil {
				notes = append(notes, fmt.Sprintf("Breakpoint %s:%d is refused: %s", filepath.Base(file), line, oneLine(err.Error())))
				if none := (*NoCodeError)(nil); errors.As(err, &none) {
					refused = append(refused, Spot{file, line})
				}
			}
		}
	}
	sort.Strings(notes)
	sort.Slice(refused, func(i, j int) bool {
		return refused[i].File < refused[j].File || refused[i].File == refused[j].File && refused[i].Line < refused[j].Line
	})
	return notes, refused
}

func initialConsoleBanner(backendName, stopNote string) string {
	switch backendName {
	case "dlv":
		return "Type 'help' for list of commands.  (" + stopNote + ")"
	case "gdb":
		return "Type \"help\" followed by command name for full documentation.  (" + stopNote + ")"
	default:
		return "Type 'help' for list of commands.  (" + stopNote + ")"
	}
}

// defaultWatches are the registers assembly is debugged with; other languages start with none.
func defaultWatches(lang analysis.Lang) []string {
	switch {
	case lang != analysis.LangASM:
		return nil
	case runtime.GOARCH == "amd64":
		return []string{"$rax", "$rbx", "$rcx", "$rdx", "$rsp", "$rip"}
	default:
		return []string{"$x0", "$x1", "$x2", "$x19", "$sp", "$pc"}
	}
}

// ParseCompoundChildren inspects a variable's value and recursively extracts structured child fields/elements
// when Children is not already populated by the backend (works for Go/Delve, C/GDB, LLDB, and Python literals).
func ParseCompoundChildren(v DebugVariable) []DebugVariable {
	if v.Lazy && len(v.Children) == 0 {
		return nil // the debugger tells what it holds, when it is opened
	}
	if len(v.Children) > 0 {
		out := make([]DebugVariable, len(v.Children))
		for i, ch := range v.Children {
			ch.Children = ParseCompoundChildren(ch)
			out[i] = ch
		}
		return out
	}
	raw := strings.TrimSpace(v.Value)
	if len(raw) < 2 {
		return nil
	}
	// Strip leading pointer/type prefix like "&main.Calculator{...}" or "main.Config{...}" or "(struct Point) {...}"
	body := raw
	if braceIdx := strings.IndexByte(raw, '{'); braceIdx >= 0 && strings.HasSuffix(raw, "}") {
		prefix := strings.TrimSpace(raw[:braceIdx])
		if !strings.ContainsAny(prefix, ":=,\"'") {
			body = strings.TrimSpace(raw[braceIdx:])
		}
	}
	isBrace := strings.HasPrefix(body, "{") && strings.HasSuffix(body, "}")
	isBracket := strings.HasPrefix(body, "[") && strings.HasSuffix(body, "]")
	if !isBrace && !isBracket {
		return nil
	}
	inner := strings.TrimSpace(body[1 : len(body)-1])
	if inner == "" || inner == "..." {
		return nil
	}
	parts := splitTopLevelCompoundItems(inner)
	if len(parts) == 0 {
		return nil
	}
	var children []DebugVariable
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || part == "..." {
			continue
		}
		if isBracket {
			ch := DebugVariable{
				Name:  fmt.Sprintf("[%d]", i),
				Type:  inferChildType(part),
				Value: part,
				Scope: "elem",
			}
			ch.Children = ParseCompoundChildren(ch)
			children = append(children, ch)
			continue
		}
		// Brace compound: look for top-level ':' or '=' separator
		sepIdx, sepChar := findTopLevelKeySep(part)
		if sepIdx > 0 {
			k := strings.TrimSpace(part[:sepIdx])
			val := strings.TrimSpace(part[sepIdx+1:])
			scope := "field"
			if sepChar == ':' && (strings.HasPrefix(k, "\"") || strings.HasPrefix(k, "'")) {
				scope = "key"
			}
			ch := DebugVariable{
				Name:  k,
				Type:  inferChildType(val),
				Value: val,
				Scope: scope,
			}
			ch.Children = ParseCompoundChildren(ch)
			children = append(children, ch)
		} else {
			ch := DebugVariable{
				Name:  fmt.Sprintf("[%d]", i),
				Type:  inferChildType(part),
				Value: part,
				Scope: "elem",
			}
			ch.Children = ParseCompoundChildren(ch)
			children = append(children, ch)
		}
	}
	return children
}

func splitTopLevelCompoundItems(s string) []string {
	var out []string
	depth := 0
	inQuote := byte(0)
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		switch c {
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	if start <= len(s) {
		out = append(out, s[start:])
	}
	return out
}

func findTopLevelKeySep(s string) (int, byte) {
	depth := 0
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		switch c {
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			if depth > 0 {
				depth--
			}
		case ':', '=':
			if depth == 0 {
				return i, c
			}
		}
	}
	return -1, 0
}

func inferChildType(val string) string {
	val = strings.TrimSpace(val)
	switch {
	case strings.HasPrefix(val, "{") && strings.HasSuffix(val, "}"):
		return "struct"
	case strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]"):
		return "slice"
	case strings.HasPrefix(val, "\"") || strings.HasPrefix(val, "'"):
		return "string"
	case val == "true" || val == "false" || val == "True" || val == "False":
		return "bool"
	case strings.HasPrefix(val, "0x"):
		return "ptr"
	default:
		if brace := strings.IndexByte(val, '{'); brace > 0 && strings.HasSuffix(val, "}") {
			return strings.TrimSpace(val[:brace])
		}
		return "field"
	}
}

// receive makes a step, as a debugger tells of it, one to show: its files have the names by which the
// editor knows them, and its variables their parts.
func receive(step *DebugStep) {
	if step == nil {
		return
	}
	step.FilePath = fs.Native(step.FilePath)
	for i := range step.Frames {
		step.Frames[i].FilePath = fs.Native(step.Frames[i].FilePath)
	}
	for i := range step.Goroutines {
		step.Goroutines[i].FilePath = fs.Native(step.Goroutines[i].FilePath)
	}
	enrichStepVariableTrees(step)
}

func enrichStepVariableTrees(step *DebugStep) {
	if step == nil {
		return
	}
	for fi := range step.Frames {
		for vi := range step.Frames[fi].Vars {
			v := &step.Frames[fi].Vars[vi]
			v.Children = ParseCompoundChildren(*v)
		}
	}
}

// IsVarExpanded returns whether a tree node path is expanded (top-level depth 0 nodes default to expanded!).
func (s *DebugSession) IsVarExpanded(path string, depth int) bool {
	if s == nil {
		return depth == 0
	}
	if s.ExpandedVars != nil {
		if exp, ok := s.ExpandedVars[path]; ok {
			return exp
		}
	}
	return depth == 0
}

// ToggleVarExpand flips the expanded/collapsed state of a struct/slice/map variable node in the tree inspector.
func (s *DebugSession) ToggleVarExpand(path string) bool {
	if s == nil || path == "" {
		return false
	}
	if s.ExpandedVars == nil {
		s.ExpandedVars = make(map[string]bool)
	}
	depth := strings.Count(path, ".")
	cur := s.IsVarExpanded(path, depth)
	s.ExpandedVars[path] = !cur
	return !cur
}

// FlattenFrameVarTree builds the interactive Unicode box-drawing tree rows for a stack frame's variables.
func (s *DebugSession) FlattenFrameVarTree(fr *DebugFrame) []VarTreeRow {
	if fr == nil || len(fr.Vars) == 0 {
		return nil
	}
	var rows []VarTreeRow
	var walk func(v *DebugVariable, path, expr string, depth int, prefix string, isLast bool)
	walk = func(v *DebugVariable, path, expr string, depth int, prefix string, isLast bool) {
		if v.Expr == "" {
			v.Expr = expr
		}
		lazy := len(v.Children) == 0 && s.lazy(v)
		if len(v.Children) == 0 && !lazy {
			v.Children = ParseCompoundChildren(*v)
		}
		hasChildren := len(v.Children) > 0 || lazy
		expanded, set := s.ExpandedVars[path]
		if !set {
			// Open at first: the variables themselves, unless they have to be read for it, and what
			// a pointer that was opened points to.
			expanded = depth == 0 && !lazy || v.Scope == "deref"
			if hasChildren && s.ExpandedVars != nil {
				s.ExpandedVars[path] = expanded
			}
		}
		expanded = expanded && hasChildren
		if expanded && lazy {
			s.open(v)
		}
		children := v.Children

		star := " "
		if v.Changed {
			star = "\x1b[1;38;5;220m★\x1b[0m"
		}
		branch := ""
		if depth > 0 {
			if isLast {
				branch = prefix + "└─ "
			} else {
				branch = prefix + "├─ "
			}
		}
		icon := "  "
		if hasChildren {
			if expanded {
				icon = "\x1b[1;38;5;81m▾\x1b[0m "
			} else {
				icon = "\x1b[1;38;5;214m▸\x1b[0m "
			}
		}

		var displayVal string
		if hasChildren && expanded {
			if v.Type != "" && v.Type != "field" {
				displayVal = fmt.Sprintf("\x1b[38;5;244m{%s · %d fields}\x1b[0m", v.Type, len(children))
			} else {
				displayVal = fmt.Sprintf("\x1b[38;5;244m{%d fields}\x1b[0m", len(children))
			}
		} else {
			displayVal = "\x1b[38;5;114m" + v.Value + "\x1b[0m"
		}

		var styled, compact string
		if depth == 0 {
			scopeTag := strings.ToUpper(v.Scope)
			if len(scopeTag) > 4 {
				scopeTag = scopeTag[:4]
			}
			styled = fmt.Sprintf(" %s \x1b[38;5;141m[%-4s]\x1b[0m %s\x1b[1;38;5;255m%-14s\x1b[0m \x1b[38;5;81m%-12s\x1b[0m = %s",
				star, scopeTag, icon, v.Name, v.Type, displayVal)
			shortScope := scopeTag
			if len(shortScope) > 3 {
				shortScope = shortScope[:3]
			}
			compact = fmt.Sprintf("%s[%s] %s\x1b[1;38;5;255m%s\x1b[0m = %s \x1b[38;5;244m(%s)\x1b[0m",
				star, shortScope, icon, v.Name, displayVal, v.Type)
		} else {
			styled = fmt.Sprintf(" %s        \x1b[38;5;240m%s\x1b[0m%s\x1b[38;5;252m%s\x1b[0m: \x1b[38;5;81m%s\x1b[0m = %s",
				star, branch, icon, v.Name, v.Type, displayVal)
			compact = fmt.Sprintf("%s  \x1b[38;5;240m%s\x1b[0m%s\x1b[38;5;252m%s\x1b[0m: %s",
				star, branch, icon, v.Name, displayVal)
		}

		rows = append(rows, VarTreeRow{
			Path:        path,
			Expr:        v.Expr,
			Name:        v.Name,
			Type:        v.Type,
			Value:       v.Value,
			Scope:       v.Scope,
			Depth:       depth,
			HasChildren: hasChildren,
			Expanded:    expanded,
			Changed:     v.Changed,
			StyledLine:  styled,
			CompactLine: compact,
		})

		if hasChildren && expanded {
			nextPrefix := prefix
			if depth > 0 {
				if isLast {
					nextPrefix += "   "
				} else {
					nextPrefix += "│  "
				}
			}
			for i := range children {
				ch := &children[i]
				walk(ch, path+"."+ch.Name, partExpr(v.Expr, ch.Name), depth+1, nextPrefix, i == len(children)-1)
			}
		}
	}

	for i := range fr.Vars {
		v := &fr.Vars[i]
		walk(v, v.Name, v.Name, 0, "", i == len(fr.Vars)-1)
	}
	return rows
}

var (
	reAddress = regexp.MustCompile(`^0x[0-9a-fA-F]+$`)
	reName    = regexp.MustCompile(`^[\pL_][\pL\pN_]*$`)
)

// partExpr is the expression for a part of a value, as far as the part's name tells it.
func partExpr(whole, name string) string {
	switch {
	case whole == "" || name == "":
		return ""
	case name[0] == '*': // what a pointer points to
		return "(*" + whole + ")"
	case name[0] == '[' && name != "[]":
		return whole + name
	case name[0] == '\'' || name[0] == '"': // a key, as Python writes it
		return whole + "[" + name + "]"
	case reName.MatchString(name):
		return whole + "." + name
	}
	return ""
}

// live tells whether the debugger can be asked about the stop that is shown.
func (s *DebugSession) live() bool {
	return s != nil && s.backend != nil && !s.Exited && !s.Running && s.StepIdx == len(s.Steps)-1
}

// lazy tells whether a value has parts that only the debugger can tell: those it said so of, and
// in C what a pointer points to.
func (s *DebugSession) lazy(v *DebugVariable) bool {
	if v.Lazy {
		return true
	}
	if s == nil || s.BackendName != "gdb" && s.BackendName != "lldb" {
		return false
	}
	return reAddress.MatchString(v.Value) && strings.Trim(v.Value, "0x") != "" && !strings.Contains(v.Type, "void")
}

// open reads the parts of a value from the debugger, the first time that the user opens it.
func (s *DebugSession) open(v *DebugVariable) {
	o, ok := s.backend.(opener)
	switch {
	case !s.live() || !ok || v.Expr == "":
		v.Children = []DebugVariable{{Name: "…", Value: "can be read only where the program has stopped now"}}
		if s.live() {
			v.Children[0].Value = "cannot be read"
		}
		return
	}
	parts, err := o.Open(v.Expr, s.SelectedFrame)
	if err != nil {
		parts = []DebugVariable{{Name: "…", Value: "cannot be read: " + oneLine(err.Error())}}
	}
	for i := range parts {
		if parts[i].Name == "*" {
			parts[i].Name = "*" + v.Name
		}
	}
	if v.Lazy = false; len(parts) == 0 {
		parts = []DebugVariable{{Name: "…", Value: "nothing in it"}}
	}
	v.Children = parts
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// FormatVarFullTree renders a variable and all of its nested children as an expanded box-drawing tree for the hacker console.
func FormatVarFullTree(v DebugVariable) []string {
	v.Children = ParseCompoundChildren(v)
	var lines []string
	headerType := v.Type
	if headerType == "" {
		headerType = "var"
	}
	if len(v.Children) == 0 {
		return []string{fmt.Sprintf("  \x1b[1;38;5;255m%s\x1b[0m (\x1b[38;5;81m%s\x1b[0m) = \x1b[38;5;114m%s\x1b[0m", v.Name, headerType, v.Value)}
	}
	lines = append(lines, fmt.Sprintf("  \x1b[1;38;5;81m▾\x1b[0m \x1b[1;38;5;255m%s\x1b[0m (\x1b[38;5;81m%s\x1b[0m)", v.Name, headerType))
	var walk func(children []DebugVariable, prefix string)
	walk = func(children []DebugVariable, prefix string) {
		for i, ch := range children {
			last := i == len(children)-1
			conn := "├─ "
			nextPref := prefix + "│  "
			if last {
				conn = "└─ "
				nextPref = prefix + "   "
			}
			sub := ParseCompoundChildren(ch)
			if len(sub) > 0 {
				lines = append(lines, fmt.Sprintf("    \x1b[38;5;240m%s\x1b[0m\x1b[1;38;5;81m▾\x1b[0m \x1b[38;5;252m%s\x1b[0m (\x1b[38;5;81m%s\x1b[0m)", prefix+conn, ch.Name, ch.Type))
				walk(sub, nextPref)
			} else {
				lines = append(lines, fmt.Sprintf("    \x1b[38;5;240m%s\x1b[0m\x1b[38;5;252m%s\x1b[0m: \x1b[38;5;114m%s\x1b[0m \x1b[38;5;244m(%s)\x1b[0m", prefix+conn, ch.Name, ch.Value, ch.Type))
			}
		}
	}
	walk(v.Children, "")
	return lines
}

// RunConsoleCommand executes a command of the debugger itself.
func (s *DebugSession) RunConsoleCommand(rawCmd string) string {
	return settle(s.StartConsoleCommand(rawCmd))
}

// StartConsoleCommand is RunConsoleCommand in the manner of Start.
func (s *DebugSession) StartConsoleCommand(rawCmd string) (wait Wait, msg string) {
	cmd := strings.TrimSpace(rawCmd)
	if s == nil || cmd == "" {
		return nil, ""
	}
	if s.Running {
		return nil, running
	}
	prompt := fmt.Sprintf("\x1b[1;38;5;81m(%s)>\x1b[0m %s", s.BackendName, cmd)
	s.ConsoleLog = append(s.ConsoleLog, prompt)
	s.ConsoleHistory = append(s.ConsoleHistory, cmd)

	fields := strings.Fields(cmd)
	head := strings.ToLower(fields[0])
	arg := ""
	if len(fields) > 1 {
		arg = strings.TrimSpace(cmd[len(fields[0]):])
	}

	switch head {
	case "cls":
		s.ConsoleLog = nil
		return nil, fmt.Sprintf("(%s) console cleared", s.BackendName)

	case "tree":
		if arg == "" {
			if fr := s.ActiveFrame(); fr != nil {
				for _, v := range fr.Vars {
					s.ConsoleLog = append(s.ConsoleLog, FormatVarFullTree(v)...)
				}
				return nil, fmt.Sprintf("(%s) rendered struct tree for %d frame variables", s.BackendName, len(fr.Vars))
			}
		} else {
			if fr := s.ActiveFrame(); fr != nil {
				for _, v := range fr.Vars {
					if v.Name == arg {
						s.ConsoleLog = append(s.ConsoleLog, FormatVarFullTree(v)...)
						return nil, fmt.Sprintf("(%s) tree %s", s.BackendName, arg)
					}
				}
			}
			val, typ := s.EvaluateWatch(arg)
			v := DebugVariable{Name: arg, Type: typ, Value: val, Scope: "eval"}
			s.ConsoleLog = append(s.ConsoleLog, FormatVarFullTree(v)...)
			return nil, fmt.Sprintf("(%s) tree %s", s.BackendName, arg)
		}
	}

	if s.backend == nil {
		s.ConsoleLog = append(s.ConsoleLog, "Process not running (start debugger with Space d or :debug)")
		return nil, "Process not running"
	}

	backend, frame := s.backend, s.SelectedFrame
	return s.begin(func() func() string {
		outLines, newStep, exited, err := backend.ExecConsole(cmd, frame)
		return func() string { return s.consoleDone(cmd, outLines, newStep, exited, err) }
	})
}

func (s *DebugSession) consoleDone(cmd string, outLines []string, newStep *DebugStep, exited bool, err error) string {
	s.evals = nil
	if err != nil {
		s.ConsoleLog = append(s.ConsoleLog, fmt.Sprintf("Command failed: %v", err))
		return fmt.Sprintf("(%s) error: %v", s.BackendName, err)
	}
	s.ConsoleLog = append(s.ConsoleLog, outLines...)
	if newStep != nil {
		var prevStep *DebugStep
		if len(s.Steps) > 0 {
			prev := s.Steps[s.StepIdx]
			prevStep = &prev
		}
		receive(newStep)
		markChangedVariables(prevStep, newStep)
		s.Exited = exited
		s.Paused = !exited
		moved := prevStep == nil || exited || newStep.FilePath != prevStep.FilePath || newStep.Line != prevStep.Line
		if moved {
			s.Steps = append(s.Steps, *newStep)
			s.StepIdx = len(s.Steps) - 1
			s.SelectedFrame = newStep.Focus
		} else if s.StepIdx >= 0 && s.StepIdx < len(s.Steps) {
			s.Steps[s.StepIdx] = *newStep
		}
		if moved && newStep.Note != "" {
			return fmt.Sprintf("(%s) %s -> %s", s.BackendName, cmd, newStep.Note)
		}
	}
	if len(outLines) > 0 {
		return fmt.Sprintf("(%s) %s", s.BackendName, outLines[0])
	}
	return fmt.Sprintf("(%s) %s", s.BackendName, cmd)
}

// markChangedVariables compares curr against prev and sets v.Changed = true on any variable
// whose value changed since the previous stop in the matching stack frame.
func markChangedVariables(prev, curr *DebugStep) {
	if prev == nil || curr == nil {
		return
	}
	prevByFrame := make(map[string]map[string]string, len(prev.Frames))
	for _, pf := range prev.Frames {
		key := pf.FuncName + "|" + filepath.Base(pf.FilePath)
		vm := make(map[string]string, len(pf.Vars))
		for _, v := range pf.Vars {
			vm[v.Name] = v.Value
		}
		prevByFrame[key] = vm
	}
	for fi := range curr.Frames {
		cf := &curr.Frames[fi]
		key := cf.FuncName + "|" + filepath.Base(cf.FilePath)
		prevVars := prevByFrame[key]
		if prevVars == nil && fi == 0 && len(prev.Frames) > 0 {
			topPrev := prev.Frames[0]
			if topPrev.FuncName == cf.FuncName {
				prevVars = make(map[string]string, len(topPrev.Vars))
				for _, v := range topPrev.Vars {
					prevVars[v.Name] = v.Value
				}
			}
		}
		if prevVars == nil {
			continue
		}
		for vi := range cf.Vars {
			v := &cf.Vars[vi]
			if oldVal, existed := prevVars[v.Name]; existed && oldVal != v.Value {
				v.Changed = true
			}
		}
	}
}

// Close terminates the underlying real debugger subprocess cleanly.
func (s *DebugSession) Close() {
	if s == nil {
		return
	}
	s.Active = false
	if s.backend != nil {
		s.backend.Close()
		s.backend = nil
	}
}

// CurrentStep returns the active captured DebugStep.
func (s *DebugSession) CurrentStep() *DebugStep {
	if s == nil || len(s.Steps) == 0 {
		return nil
	}
	idx := s.StepIdx
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s.Steps) {
		idx = len(s.Steps) - 1
	}
	return &s.Steps[idx]
}

// ActiveFrame returns the currently selected stack frame (0 = top of stack).
func (s *DebugSession) ActiveFrame() *DebugFrame {
	st := s.CurrentStep()
	if st == nil || len(st.Frames) == 0 {
		return nil
	}
	idx := s.SelectedFrame
	if idx < 0 {
		idx = 0
	}
	if idx >= len(st.Frames) {
		idx = len(st.Frames) - 1
	}
	return &st.Frames[idx]
}

// Action is something that lets the program run until it stops again.
type Action string

const (
	StepOver    Action = "over"
	StepInto    Action = "into"
	StepOut     Action = "out"
	Continue    Action = "continue"
	RunToCursor Action = "runtocursor"
)

// Wait waits for the program to stop. Call it from a goroutine of its own, and what it returns from
// the goroutine that owns the session.
type Wait func() (done func() string)

const running = "The program is running"

// settle waits for an action that was started.
func settle(wait Wait, msg string) string {
	if wait == nil {
		return msg
	}
	return wait()()
}

// SetCatch makes the program stop where its own code raises an exception, or no longer.
func (s *DebugSession) SetCatch(on bool) string {
	if s == nil {
		return ""
	}
	s.Catch = on
	c, ok := s.backend.(catcher)
	switch {
	case !ok && s.backend != nil:
		return fmt.Sprintf("[%s] stops where the program dies by itself; only Python can stop where an exception is raised", s.BackendName)
	case ok && s.Running:
		s.pending = append(s.pending, func() { _ = c.Catch(on) })
	case ok && !s.Exited:
		if err := c.Catch(on); err != nil {
			return fmt.Sprintf("[%s] %v", s.BackendName, err)
		}
	}
	if on {
		return "Stops where the program's own code raises an exception"
	}
	return "Stops only for an exception that nothing catches"
}

// SetLogpoint gives a breakpoint a message, which it tells each time the program comes by, without
// stopping it; {expr} in it is replaced by what expr is then. Without a message it stops again.
func (s *DebugSession) SetLogpoint(filePath string, line int, message string) {
	if s == nil {
		return
	}
	logs := map[string]map[int]string{} // a new map: the program may run, and read the old one
	for file, lines := range s.Logs {
		logs[file] = maps.Clone(lines)
	}
	if logs[filePath] == nil {
		logs[filePath] = map[int]string{}
	}
	if logs[filePath][line] = message; message == "" {
		delete(logs[filePath], line)
	}
	s.Logs = logs
}

var reLogExpr = regexp.MustCompile(`\{([^{}]+)\}`)

// logLine is what the breakpoint with a message says where the program has stopped.
func logLine(backend DebugBackend, step DebugStep, message string) string {
	text := reLogExpr.ReplaceAllStringFunc(message, func(part string) string {
		value, _ := backend.Eval(part[1:len(part)-1], 0)
		if value == "" {
			value = "?"
		}
		return value
	})
	return fmt.Sprintf("%s:%d: %s", filepath.Base(step.FilePath), step.Line, text)
}

// begin marks the session as running until what wait returns is called.
func (s *DebugSession) begin(wait Wait) (Wait, string) {
	s.Running = true
	s.Paused = false
	s.interrupted.Store(false)
	return func() func() string {
		done := wait()
		return func() string {
			s.Running = false
			if s.backend == nil {
				return "The debugger was stopped"
			}
			s.Paused = !s.Exited
			msg := done()
			pending := s.pending
			s.pending = nil
			if !s.Exited {
				for _, f := range pending {
					f()
				}
			}
			return msg
		}
	}, ""
}

// Start begins an action. If wait is nil, it is already over and msg says what happened. The file
// and line are those of RunToCursor.
func (s *DebugSession) Start(act Action, filePath string, line int) (wait Wait, msg string) {
	switch {
	case s == nil:
		return nil, "No active debugger session"
	case s.Running:
		return nil, running
	case act != RunToCursor && s.StepIdx < len(s.Steps)-1:
		s.StepIdx++
		s.SelectedFrame = s.Steps[s.StepIdx].Focus
		return nil, fmt.Sprintf("[%s] history step %d/%d -> %s", s.BackendName, s.StepIdx+1, len(s.Steps), s.CurrentStep().Note)
	case s.Exited || s.backend == nil:
		return nil, "The program has ended (x to close the debugger, Space d to start again)"
	}
	backend := s.backend
	var (
		run   func() (DebugStep, []string, bool, error)
		after func(exited bool, err error) // what to do when the program has stopped for good
	)
	switch act {
	case StepOver:
		run = backend.StepOver
	case StepInto:
		run = backend.StepInto
	case StepOut:
		run = backend.StepOut
	case Continue:
		run = backend.Continue
	case RunToCursor:
		if filePath == "" || line <= 0 {
			return nil, "Invalid cursor location for Run to Cursor"
		}
		hadBP := s.Breakpoints[filePath][line]
		if !hadBP {
			if err := backend.SetBreakpoint(filePath, line, ""); err != nil {
				return nil, fmt.Sprintf("[%s] Cannot stop at %s:%d: %v", s.BackendName, filepath.Base(filePath), line, err)
			}
			after = func(exited bool, err error) {
				if !exited && err == nil {
					_ = backend.ClearBreakpoint(filePath, line)
				}
			}
		}
		run = backend.Continue
	default:
		return nil, "Unknown debugger action"
	}
	logs, tell := s.Logs, s.Tell
	return s.begin(func() func() string {
		step, out, exited, err := run()
		// A breakpoint with a message tells it and lets the program go on, unless the user came
		// there step by step or has asked the program to stop.
		for (act == Continue || act == RunToCursor) && err == nil && !exited && !s.interrupted.Load() {
			message := logs[step.FilePath][step.Line]
			if message == "" || act == RunToCursor && step.FilePath == filePath && step.Line == line {
				break
			}
			text := logLine(backend, step, message)
			s.toldMu.Lock()
			s.told = append(s.told, text)
			s.toldMu.Unlock()
			if tell != nil {
				tell()
			}
			step, out, exited, err = backend.Continue()
		}
		if after != nil {
			after(exited, err)
		}
		return func() string {
			s.Told() // before what the stop itself says
			return s.stopped(act, step, out, exited, err)
		}
	})
}

// Told adds to ConsoleLog what the breakpoints with a message have said since it was last
// called, and returns the last of it.
func (s *DebugSession) Told() string {
	s.toldMu.Lock()
	lines := s.told
	s.told = nil
	s.toldMu.Unlock()
	if len(lines) == 0 {
		return ""
	}
	s.ConsoleLog = append(s.ConsoleLog, lines...)
	return lines[len(lines)-1]
}

// stopped records where the program stopped.
func (s *DebugSession) stopped(act Action, step DebugStep, out []string, exited bool, err error) string {
	s.evals = nil
	if len(out) > 0 {
		s.Output = out
	}
	if err != nil {
		s.Exited, s.Paused = true, false
		return fmt.Sprintf("[%s] %s failed: %v", s.BackendName, act, err)
	}
	var prev *DebugStep
	if n := len(s.Steps); n > 0 {
		prev = &s.Steps[n-1]
	}
	receive(&step)
	markChangedVariables(prev, &step)
	s.Exited, s.Paused = exited, !exited
	s.SelectedFrame = step.Focus
	s.Steps = append(s.Steps, step)
	s.StepIdx = len(s.Steps) - 1
	var notes []string
	if !exited {
		for expr, oldVal := range s.Watchpoints {
			newVal, typ := s.EvaluateWatch(expr)
			if newVal != "" && newVal != "<unavailable>" && typ != "error" && newVal != oldVal {
				s.Watchpoints[expr] = newVal
				notes = append(notes, fmt.Sprintf("%s: %s -> %s", expr, oldVal, newVal))
			}
		}
	}
	if len(notes) > 0 {
		step.Note += " · [" + strings.Join(notes, "; ") + "]"
		s.Steps[s.StepIdx].Note = step.Note
	}
	return fmt.Sprintf("[%s] %s -> %s", s.BackendName, act, step.Note)
}

// Interrupt stops a running program where it is.
func (s *DebugSession) Interrupt() string {
	if s == nil || !s.Running || s.backend == nil {
		return "The program is not running"
	}
	s.interrupted.Store(true)
	if err := s.backend.Interrupt(); err != nil {
		return fmt.Sprintf("[%s] Cannot pause: %v", s.BackendName, err)
	}
	return "Pausing…"
}

// The following do an action and wait for it.

func (s *DebugSession) StepOver() string { return settle(s.Start(StepOver, "", 0)) }
func (s *DebugSession) StepOut() string  { return settle(s.Start(StepOut, "", 0)) }
func (s *DebugSession) Continue() string { return settle(s.Start(Continue, "", 0)) }

// RunToCursor continues to a line.
func (s *DebugSession) RunToCursor(filePath string, line int) string {
	return settle(s.Start(RunToCursor, filePath, line))
}

// SyncBreakpoint dynamically adds, updates, or removes a breakpoint in the running debugger session.
func (s *DebugSession) SyncBreakpoint(filePath string, line int, enabled bool, cond string) error {
	if s == nil || filePath == "" || line <= 0 {
		return nil
	}
	if s.Breakpoints == nil {
		s.Breakpoints = make(map[string]map[int]bool)
	}
	if s.Breakpoints[filePath] == nil {
		s.Breakpoints[filePath] = make(map[int]bool)
	}
	was, before := s.Breakpoints[filePath][line], lookupBreakpointCond(filePath, line)
	if enabled {
		s.Breakpoints[filePath][line] = true
		SetBreakpointCond(filePath, line, cond)
	} else {
		delete(s.Breakpoints[filePath], line)
		SetBreakpointCond(filePath, line, "")
	}
	if s.backend == nil || s.Exited {
		return nil
	}
	if s.Running {
		s.pending = append(s.pending, func() { _ = s.SyncBreakpoint(filePath, line, enabled, cond) })
		return nil
	}
	if enabled {
		_ = s.backend.ClearBreakpoint(filePath, line)
		err := s.backend.SetBreakpoint(filePath, line, cond)
		if err != nil && cond != "" {
			// A condition that the debugger does not take leaves the breakpoint as it was.
			SetBreakpointCond(filePath, line, before)
			if s.Breakpoints[filePath][line] = was; was {
				_ = s.backend.SetBreakpoint(filePath, line, before)
			} else {
				delete(s.Breakpoints[filePath], line)
			}
		}
		return err
	}
	return s.backend.ClearBreakpoint(filePath, line)
}

// SetVariable mutates the value of a variable in the currently selected stack frame.
func (s *DebugSession) SetVariable(name, expr string) string {
	name = strings.TrimSpace(name)
	expr = strings.TrimSpace(expr)
	if s == nil || s.backend == nil || s.Exited {
		return "No live paused debugger session"
	}
	if s.Running {
		return running
	}
	if !s.live() {
		return "Return to the current stop before changing variables"
	}
	if name == "" || expr == "" {
		return "Usage: :setvar <name>=<value>"
	}
	s.evals = nil
	if err := s.backend.SetVariable(name, expr, s.SelectedFrame); err != nil {
		return fmt.Sprintf("[%s] Set %s = %s failed: %v", s.BackendName, name, expr, err)
	}
	newVal, newTyp := s.backend.Eval(name, s.SelectedFrame)
	if newVal == "" {
		newVal = expr
	}
	if fr := s.ActiveFrame(); fr != nil {
		updated := false
		for i := range fr.Vars {
			if fr.Vars[i].Name == name {
				fr.Vars[i].Value = newVal
				if newTyp != "" {
					fr.Vars[i].Type = newTyp
				}
				fr.Vars[i].Changed = true
				fr.Vars[i].Children = ParseCompoundChildren(fr.Vars[i])
				updated = true
				break
			}
		}
		if !updated {
			nv := DebugVariable{
				Name:    name,
				Type:    newTyp,
				Value:   newVal,
				Scope:   "local",
				Changed: true,
			}
			nv.Children = ParseCompoundChildren(nv)
			fr.Vars = append(fr.Vars, nv)
		}
	}
	return fmt.Sprintf("[%s] Set %s = %s", s.BackendName, name, newVal)
}

// SwitchGoroutine switches the active goroutine or thread and refreshes its stack frames and locals.
func (s *DebugSession) SwitchGoroutine(id int) string {
	if s == nil || s.backend == nil || s.Exited {
		return "No live paused debugger session"
	}
	if s.Running {
		return running
	}
	if !s.live() {
		return "Return to the current stop before switching goroutine/thread"
	}
	s.evals = nil
	step, err := s.backend.SwitchGoroutine(id)
	if err != nil {
		return fmt.Sprintf("[%s] Switch goroutine #%d failed: %v", s.BackendName, id, err)
	}
	receive(&step)
	if len(s.Steps) > 0 {
		s.Steps[s.StepIdx] = step
	} else {
		s.Steps = []DebugStep{step}
		s.StepIdx = 0
	}
	s.SelectedFrame = 0
	return fmt.Sprintf("[%s] Switched to goroutine/thread #%d -> %s", s.BackendName, id, step.Note)
}

// AddWatchpoint arms a data watchpoint (break/notify on value change) on expr.
func (s *DebugSession) AddWatchpoint(expr string) string {
	expr = strings.TrimSpace(expr)
	if s == nil || expr == "" {
		return "Usage: :watchpoint <var>"
	}
	if s.Watchpoints == nil {
		s.Watchpoints = make(map[string]string)
	}
	initVal, _ := s.EvaluateWatch(expr)
	s.Watchpoints[expr] = initVal
	hasWatch := false
	for _, w := range s.Watches {
		if w == expr {
			hasWatch = true
			break
		}
	}
	if !hasWatch {
		s.Watches = append(s.Watches, expr)
	}
	if s.backend != nil && !s.Exited && !s.Running {
		err := s.backend.SetWatchpoint(expr)
		if err == nil {
			return fmt.Sprintf("[%s] Will stop when `%s` changes (now %s)", s.BackendName, expr, initVal)
		}
		return fmt.Sprintf("[%s] Cannot stop when `%s` changes (%v); it is compared at each stop (now %s)", s.BackendName, expr, err, initVal)
	}
	return fmt.Sprintf("[%s] `%s` is compared at each stop (now %s)", s.BackendName, expr, initVal)
}

// ReverseStep replays previously recorded real debugger snapshots backward.
func (s *DebugSession) ReverseStep() string {
	if s == nil || len(s.Steps) == 0 {
		return "No active debugger session"
	}
	if s.StepIdx > 0 {
		s.StepIdx--
		s.SelectedFrame = s.Steps[s.StepIdx].Focus
		return fmt.Sprintf("[%s] history step %d/%d -> %s", s.BackendName, s.StepIdx+1, len(s.Steps), s.CurrentStep().Note)
	}
	return fmt.Sprintf("[%s] Already at initial stop", s.BackendName)
}

func (s *DebugSession) MoveStackFrame(delta int) {
	s.SelectFrame(s.SelectedFrame + delta)
}

// SelectFrame shows a frame of the stack, the innermost being 0.
func (s *DebugSession) SelectFrame(next int) {
	st := s.CurrentStep()
	if st == nil || len(st.Frames) == 0 {
		return
	}
	if next < 0 {
		next = 0
	}
	if next >= len(st.Frames) {
		next = len(st.Frames) - 1
	}
	s.SelectedFrame = next
	if fr := &st.Frames[next]; fr.Unread && s.live() {
		if r, ok := s.backend.(frameReader); ok {
			fr.Vars, fr.Unread = r.FrameVars(fr.Index), false
			for i := range fr.Vars {
				fr.Vars[i].Children = ParseCompoundChildren(fr.Vars[i])
			}
		}
	}
}

// MuteBreakpoint turns a breakpoint off without forgetting it, or on again.
func (s *DebugSession) MuteBreakpoint(filePath string, line int, off bool) error {
	if s == nil || filePath == "" || line <= 0 {
		return nil
	}
	if s.Breakpoints[filePath] == nil {
		s.Breakpoints[filePath] = make(map[int]bool)
	}
	s.Breakpoints[filePath][line] = !off
	switch {
	case s.backend == nil || s.Exited:
		return nil
	case s.Running:
		s.pending = append(s.pending, func() { _ = s.MuteBreakpoint(filePath, line, off) })
		return nil
	case off:
		return s.backend.ClearBreakpoint(filePath, line)
	}
	return s.backend.SetBreakpoint(filePath, line, lookupBreakpointCond(filePath, line))
}

// RemoveWatch forgets an expression that was shown at each stop, and no longer stops when it changes.
func (s *DebugSession) RemoveWatch(expr string) string {
	if s == nil {
		return ""
	}
	s.Watches = slices.DeleteFunc(s.Watches, func(w string) bool { return w == expr })
	if _, armed := s.Watchpoints[expr]; !armed {
		return fmt.Sprintf("`%s` is no longer watched", expr)
	}
	delete(s.Watchpoints, expr)
	if u, ok := s.backend.(unwatcher); ok && !s.Exited {
		if s.Running {
			s.pending = append(s.pending, func() { _ = u.ClearWatchpoint(expr) })
		} else if err := u.ClearWatchpoint(expr); err != nil {
			return fmt.Sprintf("[%s] `%s` is no longer shown, but the program still stops when it changes: %v", s.BackendName, expr, err)
		}
	}
	return fmt.Sprintf("`%s` is no longer watched, and the program no longer stops when it changes", expr)
}

// EvaluateWatch evaluates an expression live in the attached debugger (or against captured frame vars).
func (s *DebugSession) EvaluateWatch(expr string) (string, string) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return "<empty>", ""
	}
	if s.live() {
		// Asked once for a stop and a frame: what is shown is drawn often, and an expression may
		// call functions of the program.
		key := fmt.Sprintf("%d %d %s", s.StepIdx, s.SelectedFrame, expr)
		got, ok := s.evals[key]
		if !ok {
			got[0], got[1] = s.backend.Eval(expr, s.SelectedFrame)
			if s.evals == nil {
				s.evals = map[string][2]string{}
			}
			s.evals[key] = got
		}
		if got[0] != "" {
			return got[0], got[1]
		}
	}
	if fr := s.ActiveFrame(); fr != nil {
		clean := strings.TrimPrefix(expr, "$")
		for _, v := range fr.Vars {
			if v.Name == expr || v.Name == clean || "$"+v.Name == expr {
				return v.Value, v.Type
			}
		}
	}
	return "<unavailable>", ""
}

// FormatGoroutineDump returns formatted lines for live goroutines or OS threads.
func (s *DebugSession) FormatGoroutineDump() []string {
	st := s.CurrentStep()
	if st == nil || len(st.Goroutines) == 0 {
		return []string{"  (single active OS thread)"}
	}
	var lines []string
	for _, g := range st.Goroutines {
		mark := " "
		if g.Current {
			mark = "▶"
		}
		lines = append(lines, fmt.Sprintf("%s #%d [%s] %s (%s:%d)", mark, g.ID, g.State, g.FuncName, filepath.Base(g.FilePath), g.Line))
	}
	return lines
}
