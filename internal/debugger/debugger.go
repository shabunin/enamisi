package debugger

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/platform"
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
}

// VarTreeRow represents a single flattened row in the interactive Unicode struct/slice/map tree inspector.
type VarTreeRow struct {
	Path        string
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
	Close()
}

// DebugSession holds a live interactive debugger session backed by real dlv, gdb, lldb, or python3.
type DebugSession struct {
	BackendName    string
	TargetName     string
	EntryFile      string
	Active         bool
	Paused         bool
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

	backend DebugBackend
}

func resolveTool(name string) (string, error) {
	if p := platform.ResolveTool(name); p != "" {
		return p, nil
	}
	return "", fmt.Errorf("%s not found in PATH", name)
}

// RunNativeFile compiles and runs a real ASM, C, Python, or Go file using the native OS toolchains.
func RunNativeFile(projectRoot, filePath string) ([]string, string) {
	return RunNativeFileContext(context.Background(), projectRoot, filePath)
}

// RunNativeFileContext compiles and runs a native file using parentCtx for cancellation.
func RunNativeFileContext(parentCtx context.Context, projectRoot, filePath string) ([]string, string) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	lang := analysis.DetectLang(filePath)
	timeout := 90 * time.Second
	if lang == analysis.LangGo {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	start := time.Now()
	var cmdLine string
	var outBuf bytes.Buffer
	var runErr error

	runExec := func(dir, bin string, args ...string) error {
		c := exec.CommandContext(ctx, bin, args...)
		c.Dir = dir
		c.Env = os.Environ()
		platform.ConfigureProcessGroup(c)
		c.Stdout = &outBuf
		c.Stderr = &outBuf
		return c.Run()
	}

	switch lang {
	case analysis.LangASM:
		asBin, err1 := resolveTool("as")
		ldBin, err2 := resolveTool("ld")
		ccBin, _ := platform.ResolveCCompiler()
		obj := filepath.Join(os.TempDir(), "charm_run_asm.o")
		bin := filepath.Join(os.TempDir(), "charm_run_asm"+platform.ExeSuffix())
		if runtime.GOOS == "darwin" && ccBin != "" {
			cmdLine = fmt.Sprintf("%s -g %q -o %s && %s", ccBin, filePath, bin, bin)
			runErr = runExec(projectRoot, ccBin, "-g", filePath, "-o", bin)
			if runErr == nil {
				runErr = runExec(projectRoot, bin)
			}
		} else {
			if err1 != nil || err2 != nil {
				return []string{"Assembler/linker (as/ld) not installed — " + platform.InstallHint()}, "Missing as/ld"
			}
			cmdLine = fmt.Sprintf("%s -g -o %s %q && %s -o %s %s && %s", asBin, obj, filePath, ldBin, bin, obj, bin)
			runErr = runExec(projectRoot, asBin, "-g", "-o", obj, filePath)
			if runErr == nil {
				runErr = runExec(projectRoot, ldBin, "-o", bin, obj)
			}
			if runErr == nil {
				runErr = runExec(projectRoot, bin)
			}
		}

	case analysis.LangC:
		ccBin, ccName := platform.ResolveCCompiler()
		if ccBin == "" {
			return []string{"C compiler (gcc/clang) not installed — " + platform.InstallHint()}, "Missing gcc/clang"
		}
		bin := filepath.Join(os.TempDir(), "charm_run_c"+platform.ExeSuffix())
		cmdLine = fmt.Sprintf("%s -O2 -Wall -Wextra %q -o %s && %s", ccName, filePath, bin, bin)
		runErr = runExec(projectRoot, ccBin, "-O2", "-Wall", "-Wextra", filePath, "-lm", "-o", bin)
		if runErr == nil {
			runErr = runExec(projectRoot, bin)
		}

	case analysis.LangPython:
		pyBin, err := resolveTool("python3")
		if err != nil {
			return []string{"python3 not installed — " + platform.InstallHint()}, "Missing python3"
		}
		cmdLine = fmt.Sprintf("%s %q", filepath.Base(pyBin), filePath)
		runErr = runExec(projectRoot, pyBin, filePath)

	default: // Go
		goBin, err := resolveTool("go")
		if err != nil {
			return []string{"go not installed — " + platform.InstallHint()}, "Missing go"
		}
		pkgDir := filepath.Dir(filePath)
		if pkgDir == "" || pkgDir == "." {
			pkgDir = projectRoot
		}
		cmdLine = `go run -gcflags=all=-N .`
		runErr = runExec(pkgDir, goBin, "run", "-gcflags=all=-N", ".")
	}

	elapsed := float64(time.Since(start).Microseconds()) / 1000.0
	lines := []string{"$ " + cmdLine}
	raw := strings.TrimRight(outBuf.String(), "\n")
	if raw != "" {
		lines = append(lines, strings.Split(raw, "\n")...)
	}
	if parentCtx.Err() == context.Canceled {
		return append(lines, "[cancelled]"), fmt.Sprintf("Cancelled (%.1fms)", elapsed)
	}
	if ctx.Err() == context.DeadlineExceeded {
		return append(lines, fmt.Sprintf("[timed out after %v]", timeout)), fmt.Sprintf("Timed out (%.1fms)", elapsed)
	}
	if runErr != nil {
		return lines, fmt.Sprintf("Exited with error (%v) in %.1fms", runErr, elapsed)
	}
	return lines, fmt.Sprintf("Executed natively via %s in %.1fms ✓", analysis.LangBadge(lang), elapsed)
}

// BuildNativeFile compiles the active target using the real native OS compiler (as+ld, gcc, go build, or python3 -m py_compile).
func BuildNativeFile(projectRoot, filePath string) ([]string, string) {
	return BuildNativeFileContext(context.Background(), projectRoot, filePath)
}

// BuildNativeFileContext compiles the active target using parentCtx for cancellation.
func BuildNativeFileContext(parentCtx context.Context, projectRoot, filePath string) ([]string, string) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	lang := analysis.DetectLang(filePath)
	timeout := 90 * time.Second
	if lang == analysis.LangGo {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	start := time.Now()
	var cmdLine string
	var outBuf bytes.Buffer
	var runErr error

	runExec := func(dir, bin string, args ...string) error {
		c := exec.CommandContext(ctx, bin, args...)
		c.Dir = dir
		c.Env = os.Environ()
		platform.ConfigureProcessGroup(c)
		c.Stdout = &outBuf
		c.Stderr = &outBuf
		return c.Run()
	}

	var builtArtifact string
	switch lang {
	case analysis.LangASM:
		asBin, err1 := resolveTool("as")
		ldBin, err2 := resolveTool("ld")
		ccBin, _ := platform.ResolveCCompiler()
		obj := filepath.Join(os.TempDir(), "charm_build_asm.o")
		bin := filepath.Join(os.TempDir(), "charm_build_asm"+platform.ExeSuffix())
		builtArtifact = bin
		if runtime.GOOS == "darwin" && ccBin != "" {
			cmdLine = fmt.Sprintf("%s -g %q -o %s", ccBin, filePath, bin)
			runErr = runExec(projectRoot, ccBin, "-g", filePath, "-o", bin)
		} else {
			if err1 != nil || err2 != nil {
				return []string{"Assembler/linker (as/ld) not installed — " + platform.InstallHint()}, "Missing as/ld"
			}
			cmdLine = fmt.Sprintf("%s -g -o %s %q && %s -o %s %s", asBin, obj, filePath, ldBin, bin, obj)
			runErr = runExec(projectRoot, asBin, "-g", "-o", obj, filePath)
			if runErr == nil {
				runErr = runExec(projectRoot, ldBin, "-o", bin, obj)
			}
		}
	case analysis.LangC:
		ccBin, ccName := platform.ResolveCCompiler()
		if ccBin == "" {
			return []string{"C compiler (gcc/clang) not installed — " + platform.InstallHint()}, "Missing gcc/clang"
		}
		bin := filepath.Join(os.TempDir(), "charm_build_c"+platform.ExeSuffix())
		builtArtifact = bin
		cmdLine = fmt.Sprintf("%s -O2 -Wall -Wextra -g %q -o %s", ccName, filePath, bin)
		runErr = runExec(projectRoot, ccBin, "-O2", "-Wall", "-Wextra", "-g", filePath, "-lm", "-o", bin)
	case analysis.LangPython:
		pyBin, err := resolveTool("python3")
		if err != nil {
			return []string{"python3 not installed — " + platform.InstallHint()}, "Missing python3"
		}
		cmdLine = fmt.Sprintf("%s -m py_compile %q", filepath.Base(pyBin), filePath)
		runErr = runExec(projectRoot, pyBin, "-m", "py_compile", filePath)
	default:
		goBin, err := resolveTool("go")
		if err != nil {
			return []string{"go not installed — " + platform.InstallHint()}, "Missing go"
		}
		pkgDir := filepath.Dir(filePath)
		if pkgDir == "" || pkgDir == "." {
			pkgDir = projectRoot
		}
		bin := filepath.Join(os.TempDir(), "charm_build_go"+platform.ExeSuffix())
		builtArtifact = bin
		cmdLine = fmt.Sprintf(`go build -gcflags=all=-N -o %s .`, bin)
		runErr = runExec(pkgDir, goBin, "build", "-gcflags=all=-N", "-o", bin, ".")
	}

	elapsed := float64(time.Since(start).Microseconds()) / 1000.0
	lines := []string{"$ " + cmdLine}
	raw := strings.TrimRight(outBuf.String(), "\n")
	if raw != "" {
		lines = append(lines, strings.Split(raw, "\n")...)
	}
	if runErr == nil && builtArtifact != "" {
		if st, serr := os.Stat(builtArtifact); serr == nil {
			lines = append(lines, fmt.Sprintf("artifact: %s (%d bytes)", builtArtifact, st.Size()))
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		return append(lines, fmt.Sprintf("[timed out after %v]", timeout)), fmt.Sprintf("Build timed out (%.1fms)", elapsed)
	}
	if runErr != nil {
		return lines, fmt.Sprintf("Build failed (%v) in %.1fms", runErr, elapsed)
	}
	return lines, fmt.Sprintf("Built natively via %s in %.1fms ✓", analysis.LangBadge(lang), elapsed)
}

// RunShellCommand executes an arbitrary real OS command via the native host shell in dir.
func RunShellCommand(dir, script string) ([]string, string) {
	return RunShellCommandContext(context.Background(), dir, script)
}

// RunShellCommandContext executes a shell command with cancellation via parentCtx.
func RunShellCommandContext(parentCtx context.Context, dir, script string) ([]string, string) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 5*time.Minute)
	defer cancel()
	start := time.Now()
	c := platform.ShellCommand(ctx, script)
	c.Dir = dir
	c.Env = os.Environ()
	platform.ConfigureProcessGroup(c)
	var outBuf bytes.Buffer
	c.Stdout = &outBuf
	c.Stderr = &outBuf
	err := c.Run()
	elapsed := float64(time.Since(start).Microseconds()) / 1000.0
	lines := []string{"$ " + script}
	if raw := strings.TrimRight(outBuf.String(), "\n"); raw != "" {
		lines = append(lines, strings.Split(raw, "\n")...)
	}
	if parentCtx.Err() == context.Canceled {
		return append(lines, "[cancelled]"), fmt.Sprintf("Shell cancelled (%.1fms)", elapsed)
	}
	if err != nil {
		return lines, fmt.Sprintf("Shell exited (%v) in %.1fms", err, elapsed)
	}
	return lines, fmt.Sprintf("Shell command completed in %.1fms ✓", elapsed)
}

// PreferredBackend allows user settings (`prefer_debugger`) to override automatic debugger selection ("auto", "dlv", "gdb", "lldb").
var PreferredBackend = "auto"

// BreakpointConds maps filePath -> 1-based line -> condition expression (e.g. "i == 5" or "x > 10").
var BreakpointConds = make(map[string]map[int]string)

// SetBreakpointCond sets or clears a conditional expression on a breakpoint at (filePath, line).
func SetBreakpointCond(filePath string, line int, cond string) {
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
	if BreakpointConds == nil {
		return ""
	}
	if m := BreakpointConds[filePath]; m != nil {
		if c := strings.TrimSpace(m[line]); c != "" {
			return c
		}
	}
	base := filepath.Base(filePath)
	for fp, m := range BreakpointConds {
		if filepath.Base(fp) == base {
			if c := strings.TrimSpace(m[line]); c != "" {
				return c
			}
		}
	}
	return ""
}

// StartSession launches a real live OS debugger (Delve for Go, GDB MI2 / LLDB for C/ASM/Go-fallback, CPython bdb for Python).
func StartSession(entryFile, src string, targetName string, breakpoints map[string]map[int]bool) *DebugSession {
	return StartSessionContext(context.Background(), entryFile, src, targetName, breakpoints)
}

// StartSessionContext launches a real live OS debugger using parentCtx to allow cancelling compilation/launch.
func StartSessionContext(parentCtx context.Context, entryFile, _ string, targetName string, breakpoints map[string]map[int]bool) *DebugSession {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if breakpoints == nil {
		breakpoints = make(map[string]map[int]bool)
	}
	lang := analysis.DetectLang(entryFile)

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
			b, st, out, ex, e := startLLDBSession(parentCtx, lang, entryFile, targetName, breakpoints)
			if e == nil || parentCtx.Err() != nil {
				return b, st, out, ex, e
			}
			gb, gst, gout, gex, ge := startGDBSession(parentCtx, lang, entryFile, targetName, breakpoints)
			if ge == nil {
				return gb, gst, gout, gex, nil
			}
			return nil, DebugStep{}, nil, true, fmt.Errorf("lldb: %v | gdb: %v", e, ge)
		}
		b, st, out, ex, e := startGDBSession(parentCtx, lang, entryFile, targetName, breakpoints)
		if e == nil || parentCtx.Err() != nil {
			return b, st, out, ex, e
		}
		lb, lst, lout, lex, le := startLLDBSession(parentCtx, lang, entryFile, targetName, breakpoints)
		if le == nil {
			return lb, lst, lout, lex, nil
		}
		return nil, DebugStep{}, nil, true, fmt.Errorf("gdb: %v | lldb: %v", e, le)
	}

	switch lang {
	case analysis.LangASM, analysis.LangC:
		backend, firstStep, output, exited, err = startNativeCDebug()
	case analysis.LangPython:
		backend, firstStep, output, exited, err = startPythonSession(entryFile, breakpoints)
	default: // Go: honor explicit gdb/lldb override, otherwise try Delve first then fallback
		if PreferredBackend == "gdb" || PreferredBackend == "lldb" {
			backend, firstStep, output, exited, err = startNativeCDebug()
		} else {
			backend, firstStep, output, exited, err = startDelveSession(parentCtx, entryFile, targetName, breakpoints)
			if err != nil && parentCtx.Err() == nil {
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
		errStep := DebugStep{
			Line:     1,
			FilePath: entryFile,
			Note:     "Debugger error: " + err.Error(),
			Frames: []DebugFrame{
				{Index: 0, FuncName: targetName, FilePath: entryFile, Line: 1},
			},
		}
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
			ConsoleLog:    []string{"Debugger launch error: " + err.Error()},
			Output:        []string{"Debugger launch error: " + err.Error(), platform.InstallHint()},
			Steps:         []DebugStep{errStep},
		}
	}

	enrichStepVariableTrees(&firstStep)
	watches := defaultWatches(lang)
	sess := &DebugSession{
		BackendName:   backend.Name(),
		TargetName:    targetName,
		EntryFile:     entryFile,
		Active:        true,
		Paused:        !exited,
		Exited:        exited,
		StepIdx:       0,
		SelectedFrame: 0,
		ActiveSubView: "stack",
		Breakpoints:   breakpoints,
		Watches:       watches,
		Watchpoints:   make(map[string]string),
		ExpandedVars:  make(map[string]bool),
		ConsoleLog: []string{
			initialConsoleBanner(backend.Name(), firstStep.Note),
		},
		Output:  output,
		Steps:   []DebugStep{firstStep},
		backend: backend,
	}
	return sess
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

func defaultWatches(lang analysis.Lang) []string {
	switch lang {
	case analysis.LangASM:
		if runtime.GOARCH == "amd64" {
			return []string{"$rax", "$rbx", "$rcx", "$rdx", "$rsp", "$rip"}
		}
		return []string{"$x0", "$x1", "$x2", "$x19", "$sp", "$pc"}
	case analysis.LangC:
		return []string{"fib(10)", "add(19, 23)"}
	case analysis.LangPython:
		return []string{"fib(10)", "add(19, 23)"}
	default:
		return []string{"sum", "fib10"}
	}
}

// ParseCompoundChildren inspects a variable's value and recursively extracts structured child fields/elements
// when Children is not already populated by the backend (works for Go/Delve, C/GDB, LLDB, and Python literals).
func ParseCompoundChildren(v DebugVariable) []DebugVariable {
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
	var walk func(v DebugVariable, path string, depth int, prefix string, isLast bool)
	walk = func(v DebugVariable, path string, depth int, prefix string, isLast bool) {
		children := v.Children
		if len(children) == 0 {
			children = ParseCompoundChildren(v)
		}
		hasChildren := len(children) > 0
		expanded := hasChildren && s.IsVarExpanded(path, depth)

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

		displayVal := v.Value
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
			for i, ch := range children {
				chPath := path + "." + ch.Name
				walk(ch, chPath, depth+1, nextPrefix, i == len(children)-1)
			}
		}
	}

	for i, v := range fr.Vars {
		walk(v, v.Name, 0, "", i == len(fr.Vars)-1)
	}
	return rows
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

// RunConsoleCommand executes a raw command inside the active debugger's hacker REPL (`(dlv)>`, `(gdb)>`, `(lldb)>`, `(bdb)>`).
func (s *DebugSession) RunConsoleCommand(rawCmd string) string {
	cmd := strings.TrimSpace(rawCmd)
	if s == nil || cmd == "" {
		return ""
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
		return fmt.Sprintf("(%s) console cleared", s.BackendName)

	case "tree":
		if arg == "" {
			if fr := s.ActiveFrame(); fr != nil {
				for _, v := range fr.Vars {
					s.ConsoleLog = append(s.ConsoleLog, FormatVarFullTree(v)...)
				}
				return fmt.Sprintf("(%s) rendered struct tree for %d frame variables", s.BackendName, len(fr.Vars))
			}
		} else {
			if fr := s.ActiveFrame(); fr != nil {
				for _, v := range fr.Vars {
					if v.Name == arg {
						s.ConsoleLog = append(s.ConsoleLog, FormatVarFullTree(v)...)
						return fmt.Sprintf("(%s) tree %s", s.BackendName, arg)
					}
				}
			}
			val, typ := s.EvaluateWatch(arg)
			v := DebugVariable{Name: arg, Type: typ, Value: val, Scope: "eval"}
			s.ConsoleLog = append(s.ConsoleLog, FormatVarFullTree(v)...)
			return fmt.Sprintf("(%s) tree %s", s.BackendName, arg)
		}
	}

	if s.backend == nil {
		s.ConsoleLog = append(s.ConsoleLog, "Process not running (start debugger with Space d or :debug)")
		return "Process not running"
	}

	outLines, newStep, exited, err := s.backend.ExecConsole(cmd, s.SelectedFrame)
	if err != nil {
		s.ConsoleLog = append(s.ConsoleLog, fmt.Sprintf("Command failed: %v", err))
		return fmt.Sprintf("(%s) error: %v", s.BackendName, err)
	}
	for _, ln := range outLines {
		s.ConsoleLog = append(s.ConsoleLog, ln)
	}
	if newStep != nil {
		var prevStep *DebugStep
		if len(s.Steps) > 0 {
			prev := s.Steps[s.StepIdx]
			prevStep = &prev
		}
		enrichStepVariableTrees(newStep)
		markChangedVariables(prevStep, newStep)
		s.Exited = exited
		s.Paused = !exited
		moved := prevStep == nil || exited || newStep.FilePath != prevStep.FilePath || newStep.Line != prevStep.Line
		if moved {
			s.Steps = append(s.Steps, *newStep)
			s.StepIdx = len(s.Steps) - 1
			s.SelectedFrame = 0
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

func (s *DebugSession) advanceLive(action string, fn func() (DebugStep, []string, bool, error)) string {
	if s == nil {
		return "No active debugger session"
	}
	if s.StepIdx < len(s.Steps)-1 {
		s.StepIdx++
		s.SelectedFrame = 0
		return fmt.Sprintf("[%s] %s -> %s", s.BackendName, action, s.CurrentStep().Note)
	}
	if s.Exited || s.backend == nil {
		return fmt.Sprintf("[%s] Process already exited (press x to stop or Space d to restart)", s.BackendName)
	}
	var prevStep *DebugStep
	if len(s.Steps) > 0 {
		prev := s.Steps[len(s.Steps)-1]
		prevStep = &prev
	}
	step, out, exited, err := fn()
	if err != nil {
		s.Exited = true
		s.Paused = false
		return fmt.Sprintf("[%s] %s error: %v", s.BackendName, action, err)
	}
	if len(out) > 0 {
		s.Output = out
	}
	enrichStepVariableTrees(&step)
	markChangedVariables(prevStep, &step)
	s.Exited = exited
	s.Paused = !exited
	s.Steps = append(s.Steps, step)
	s.StepIdx = len(s.Steps) - 1
	s.SelectedFrame = 0

	var wpNotes []string
	if !exited && len(s.Watchpoints) > 0 {
		for expr, oldVal := range s.Watchpoints {
			newVal, _ := s.EvaluateWatch(expr)
			if newVal != "" && newVal != "<unavailable>" && newVal != oldVal {
				s.Watchpoints[expr] = newVal
				wpNotes = append(wpNotes, fmt.Sprintf("watchpoint %s: %s -> %s", expr, oldVal, newVal))
			}
		}
	}
	if len(wpNotes) > 0 {
		step.Note += " · [" + strings.Join(wpNotes, "; ") + "]"
		s.Steps[s.StepIdx] = step
	}
	return fmt.Sprintf("[%s] %s -> %s", s.BackendName, action, step.Note)
}

func (s *DebugSession) StepOver() string {
	if s == nil || s.backend == nil {
		return "No live debugger attached"
	}
	return s.advanceLive("next", s.backend.StepOver)
}

func (s *DebugSession) StepInto() string {
	if s == nil || s.backend == nil {
		return "No live debugger attached"
	}
	return s.advanceLive("step", s.backend.StepInto)
}

func (s *DebugSession) StepOut() string {
	if s == nil || s.backend == nil {
		return "No live debugger attached"
	}
	return s.advanceLive("finish", s.backend.StepOut)
}

func (s *DebugSession) Continue() string {
	if s == nil || s.backend == nil {
		return "No live debugger attached"
	}
	return s.advanceLive("continue", s.backend.Continue)
}

// RunToCursor sets a temporary one-shot breakpoint at (filePath, line), continues execution,
// and removes the temporary breakpoint once the target stops.
func (s *DebugSession) RunToCursor(filePath string, line int) string {
	if s == nil || s.backend == nil || s.Exited {
		return "No active debugger session"
	}
	if filePath == "" || line <= 0 {
		return "Invalid cursor location for Run to Cursor"
	}
	hadBP := s.Breakpoints != nil && s.Breakpoints[filePath] != nil && s.Breakpoints[filePath][line]
	if !hadBP {
		if err := s.backend.SetBreakpoint(filePath, line, ""); err != nil {
			return fmt.Sprintf("[%s] Run to cursor failed to set temp breakpoint at %s:%d: %v", s.BackendName, filepath.Base(filePath), line, err)
		}
	}
	msg := s.advanceLive(fmt.Sprintf("run-to-cursor (%s:%d)", filepath.Base(filePath), line), s.backend.Continue)
	if !hadBP && !s.Exited && s.backend != nil {
		_ = s.backend.ClearBreakpoint(filePath, line)
	}
	return msg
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
	if enabled {
		_ = s.backend.ClearBreakpoint(filePath, line)
		return s.backend.SetBreakpoint(filePath, line, cond)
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
	if name == "" || expr == "" {
		return "Usage: :setvar <name>=<value>"
	}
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
	step, err := s.backend.SwitchGoroutine(id)
	if err != nil {
		return fmt.Sprintf("[%s] Switch goroutine #%d failed: %v", s.BackendName, id, err)
	}
	enrichStepVariableTrees(&step)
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
	if s.backend != nil && !s.Exited {
		if err := s.backend.SetWatchpoint(expr); err == nil {
			return fmt.Sprintf("[%s] Armed hardware/native watchpoint on `%s` (current=%s)", s.BackendName, expr, initVal)
		}
	}
	return fmt.Sprintf("[%s] Armed watchpoint on `%s` (current=%s)", s.BackendName, expr, initVal)
}

// ReverseStep replays previously recorded real debugger snapshots backward.
func (s *DebugSession) ReverseStep() string {
	if s == nil || len(s.Steps) == 0 {
		return "No active debugger session"
	}
	if s.StepIdx > 0 {
		s.StepIdx--
		s.SelectedFrame = 0
		return fmt.Sprintf("[%s] history step %d/%d -> %s", s.BackendName, s.StepIdx+1, len(s.Steps), s.CurrentStep().Note)
	}
	return fmt.Sprintf("[%s] Already at initial stop", s.BackendName)
}

func (s *DebugSession) MoveStackFrame(delta int) {
	st := s.CurrentStep()
	if st == nil || len(st.Frames) == 0 {
		return
	}
	next := s.SelectedFrame + delta
	if next < 0 {
		next = 0
	}
	if next >= len(st.Frames) {
		next = len(st.Frames) - 1
	}
	s.SelectedFrame = next
}

// EvaluateWatch evaluates an expression live in the attached debugger (or against captured frame vars).
func (s *DebugSession) EvaluateWatch(expr string) (string, string) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return "<empty>", ""
	}
	if s != nil && s.backend != nil && !s.Exited && s.StepIdx == len(s.Steps)-1 {
		if val, typ := s.backend.Eval(expr, s.SelectedFrame); val != "" {
			return val, typ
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
