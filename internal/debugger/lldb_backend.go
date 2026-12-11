package debugger

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/platform"
)

const lldbMarkerPrefix = "__CHARM_LLDB_DONE_"

type lldbBackend struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	scanner *bufio.Scanner
	lang    analysis.Lang
	outFile string
	binFile string
	bpNums  map[string]int
	seq     int
}

func (l *lldbBackend) Name() string {
	return "lldb"
}

var reLLDBBreakpointNum = regexp.MustCompile(`Breakpoint\s+(\d+):`)

func startLLDBSession(parentCtx context.Context, lang analysis.Lang, entryFile, targetName string, breakpoints map[string]map[int]bool) (DebugBackend, DebugStep, []string, bool, error) {
	lldbBin := platform.ResolveTool("lldb")
	if lldbBin == "" {
		return nil, DebugStep{}, nil, true, fmt.Errorf("lldb not installed (%s)", platform.InstallHint())
	}

	binFile := filepath.Join(os.TempDir(), fmt.Sprintf("charm_lldb_%d%s", time.Now().UnixNano(), platform.ExeSuffix()))
	outFile := binFile + ".out"
	_ = os.WriteFile(outFile, nil, 0o644)

	timeout := 90 * time.Second
	if lang == analysis.LangGo {
		timeout = 5 * time.Minute
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	isGoTest := lang == analysis.LangGo && isGoTestTarget(entryFile, targetName)
	var buildCmd *exec.Cmd
	switch lang {
	case analysis.LangASM:
		asBin := platform.ResolveTool("as")
		ldBin := platform.ResolveTool("ld")
		ccBin, _ := platform.ResolveCCompiler()
		objFile := binFile + ".o"
		if runtime.GOOS == "darwin" && ccBin != "" {
			buildCmd = exec.CommandContext(ctx, ccBin, "-g", entryFile, "-o", binFile)
		} else if asBin != "" && ldBin != "" {
			if out, aerr := exec.CommandContext(ctx, asBin, "-g", "-o", objFile, entryFile).CombinedOutput(); aerr != nil {
				_ = os.Remove(outFile)
				return nil, DebugStep{}, nil, true, fmt.Errorf("as failed: %s", strings.TrimSpace(string(out)))
			}
			buildCmd = exec.CommandContext(ctx, ldBin, "-o", binFile, objFile)
		} else {
			_ = os.Remove(outFile)
			return nil, DebugStep{}, nil, true, fmt.Errorf("as/ld not installed (%s)", platform.InstallHint())
		}
	case analysis.LangC:
		ccBin, _ := platform.ResolveCCompiler()
		if ccBin == "" {
			_ = os.Remove(outFile)
			return nil, DebugStep{}, nil, true, fmt.Errorf("C compiler (gcc/clang) not installed (%s)", platform.InstallHint())
		}
		buildCmd = exec.CommandContext(ctx, ccBin, "-g", "-O0", entryFile, "-o", binFile)
	default:
		goBin := platform.ResolveTool("go")
		if goBin == "" {
			_ = os.Remove(outFile)
			return nil, DebugStep{}, nil, true, fmt.Errorf("go not installed (%s)", platform.InstallHint())
		}
		if isGoTest {
			buildCmd = exec.CommandContext(ctx, goBin, "test", "-c", "-gcflags=all=-N", "-o", binFile, ".")
		} else {
			buildCmd = exec.CommandContext(ctx, goBin, "build", "-gcflags=all=-N", "-gcflags=.=-N -l", "-o", binFile, ".")
		}
		buildCmd.Dir = filepath.Dir(entryFile)
	}
	buildCmd.Env = os.Environ()
	platform.ConfigureProcessGroup(buildCmd)
	if buildOut, buildErr := buildCmd.CombinedOutput(); buildErr != nil {
		_ = os.Remove(outFile)
		return nil, DebugStep{}, nil, true, fmt.Errorf("build failed: %s", strings.TrimSpace(string(buildOut)))
	}

	cmd := exec.Command(lldbBin, "--no-lldbinit", "--no-use-colors", binFile)
	cmd.Env = os.Environ()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, DebugStep{}, nil, true, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, DebugStep{}, nil, true, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, DebugStep{}, nil, true, err
	}

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	l := &lldbBackend{
		cmd:     cmd,
		stdin:   stdin,
		scanner: sc,
		lang:    lang,
		outFile: outFile,
		binFile: binFile,
		bpNums:  make(map[string]int),
	}

	// Synchronize startup prompt and disable async/prompt clutter
	_, _ = l.runCmd("settings set auto-confirm true")
	_, _ = l.runCmd("settings set target.process.extra-startup-command QSetDisableASLR:1")

	entrySym := targetName
	if entrySym == "" {
		if lang == analysis.LangASM {
			entrySym = "_start"
		} else if lang == analysis.LangGo {
			entrySym = "main.main"
		} else {
			entrySym = "main"
		}
	}
	if isGoTest && targetName != "" {
		if bodyLine := findGoFuncFirstBodyLine(entryFile, targetName); bodyLine > 0 {
			_ = l.SetBreakpoint(entryFile, bodyLine, "")
		} else {
			_, _ = l.runCmd("breakpoint set -n " + entrySym)
		}
	} else {
		_, _ = l.runCmd("breakpoint set -n " + entrySym)
	}
	for fp, lines := range breakpoints {
		for ln, on := range lines {
			if on && ln > 0 {
				_ = l.SetBreakpoint(fp, ln, lookupBreakpointCond(fp, ln))
			}
		}
	}

	launchCmd := fmt.Sprintf("process launch --stdout %q --stderr %q", outFile, outFile)
	if isGoTest && targetName != "" && targetName != "main" {
		launchCmd = fmt.Sprintf("process launch --stdout %q --stderr %q -- -test.run=^%s$", outFile, outFile, targetName)
	}
	runLines, err := l.runCmd(launchCmd)
	if err != nil {
		l.Close()
		return nil, DebugStep{}, nil, true, err
	}
	step, out, exited := l.inspectStop(runLines, "Started "+entrySym)
	return l, step, out, exited, nil
}

func (l *lldbBackend) SetBreakpoint(filePath string, line int, cond string) error {
	if line <= 0 {
		return fmt.Errorf("invalid line")
	}
	_ = l.ClearBreakpoint(filePath, line)
	var cmd string
	if cond != "" {
		cmd = fmt.Sprintf("breakpoint set -f %q -l %d -c %q", filepath.Base(filePath), line, cond)
	} else {
		cmd = fmt.Sprintf("breakpoint set -f %q -l %d", filepath.Base(filePath), line)
	}
	lines, err := l.runCmd(cmd)
	if err != nil {
		return err
	}
	for _, ln := range lines {
		if m := reLLDBBreakpointNum.FindStringSubmatch(ln); len(m) == 2 {
			if num, nerr := strconv.Atoi(m[1]); nerr == nil && num > 0 {
				l.bpNums[dlvBPKey(filePath, line)] = num
			}
		}
	}
	return nil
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

func (l *lldbBackend) SetVariable(name, expr string, frameIdx int) error {
	if frameIdx > 0 {
		_, _ = l.runCmd(fmt.Sprintf("frame select %d", frameIdx))
	}
	lines, err := l.runCmd(fmt.Sprintf("expression -- %s = (%s)", strings.TrimSpace(name), strings.TrimSpace(expr)))
	if err != nil {
		return err
	}
	for _, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "error:") {
			return fmt.Errorf("%s", strings.TrimSpace(ln))
		}
	}
	return nil
}

func (l *lldbBackend) SwitchGoroutine(id int) (DebugStep, error) {
	lines, err := l.runCmd(fmt.Sprintf("thread select %d", id))
	if err != nil {
		return DebugStep{}, err
	}
	step, _, _ := l.inspectStop(lines, fmt.Sprintf("lldb switched to thread #%d", id))
	return step, nil
}

func (l *lldbBackend) SetWatchpoint(expr string) error {
	_, err := l.runCmd("watchpoint set variable " + strings.TrimSpace(expr))
	return err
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
			Note:   "lldb: session closed",
			Frames: []DebugFrame{{Index: 0, FuncName: "<exited>"}},
		}
		return []string{"lldb session closed."}, &exStep, true, nil
	}
	_ = frameIdx
	lines, err := l.runCmd(cmd)
	if err != nil {
		return nil, nil, false, err
	}
	step, _, exited := l.inspectStop(lines, "")
	if len(lines) == 0 && step.Note != "" {
		lines = []string{step.Note}
	}
	return lines, &step, exited, nil
}

func (l *lldbBackend) runCmd(command string) ([]string, error) {
	l.seq++
	marker := fmt.Sprintf("%s%d__", lldbMarkerPrefix, l.seq)
	payload := command + "\nscript print('" + marker + "')\n"
	if _, err := io.WriteString(l.stdin, payload); err != nil {
		return nil, err
	}
	var lines []string
	for l.scanner.Scan() {
		ln := l.scanner.Text()
		if strings.Contains(ln, marker) {
			return lines, nil
		}
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" || strings.HasPrefix(trimmed, "(lldb)") {
			continue
		}
		lines = append(lines, ln)
	}
	if err := l.scanner.Err(); err != nil {
		return lines, err
	}
	return lines, io.EOF
}

var (
	reLLDBFrame = regexp.MustCompile(`frame #(\d+):\s+0x[0-9a-fA-F]+\s+[^` + "`" + `]+` + "`" + `([^\s(]+).*?(?:at\s+([^:\s]+):(\d+))?`)
	reLLDBVar   = regexp.MustCompile(`^\(([^)]+)\)\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.+)$`)
	reLLDBReg   = regexp.MustCompile(`^\s*([a-zA-Z0-9]+)\s*=\s*(0x[0-9a-fA-F]+|\d+)`)
)

func (l *lldbBackend) inspectStop(respLines []string, fallbackNote string) (DebugStep, []string, bool) {
	outLines := l.readOutput()
	for _, ln := range respLines {
		low := strings.ToLower(ln)
		if strings.Contains(low, "exited with status") || strings.Contains(low, "process has exited") {
			return DebugStep{
				Line: 1, Note: "lldb: " + strings.TrimSpace(ln),
				Frames: []DebugFrame{{Index: 0, FuncName: "<exited>", Line: 1}},
			}, outLines, true
		}
	}

	btLines, _ := l.runCmd("bt 16")
	var frames []DebugFrame
	for _, ln := range btLines {
		m := reLLDBFrame.FindStringSubmatch(ln)
		if len(m) < 3 {
			continue
		}
		idx, _ := strconv.Atoi(m[1])
		fn := m[2]
		fp := ""
		lineNo := 1
		if len(m) >= 5 && m[3] != "" {
			fp = m[3]
			if n, err := strconv.Atoi(m[4]); err == nil && n > 0 {
				lineNo = n
			}
		}
		frames = append(frames, DebugFrame{
			Index: idx, FuncName: fn, FilePath: fp, Line: lineNo,
		})
	}

	if len(frames) > 0 {
		if l.lang == analysis.LangASM {
			regLines, _ := l.runCmd("register read")
			for _, rl := range regLines {
				if m := reLLDBReg.FindStringSubmatch(rl); len(m) == 3 {
					frames[0].Vars = append(frames[0].Vars, DebugVariable{
						Name: m[1], Type: "reg", Value: m[2], Scope: "reg",
					})
					if len(frames[0].Vars) >= 20 {
						break
					}
				}
			}
		} else {
			varLines, _ := l.runCmd("frame variable")
			for _, vl := range varLines {
				if m := reLLDBVar.FindStringSubmatch(strings.TrimSpace(vl)); len(m) == 4 {
					frames[0].Vars = append(frames[0].Vars, DebugVariable{
						Name: m[2], Type: m[1], Value: strings.TrimSpace(m[3]), Scope: "local",
					})
				}
			}
		}
	}

	step := DebugStep{Line: 1, Note: fallbackNote, Frames: frames}
	if len(frames) > 0 {
		step.FilePath = frames[0].FilePath
		step.Line = frames[0].Line
		step.Note = fmt.Sprintf("lldb stopped at %s (%s:%d)", frames[0].FuncName, filepath.Base(frames[0].FilePath), frames[0].Line)
		step.Goroutines = []DebugGoroutine{
			{ID: 1, State: "stopped", FuncName: frames[0].FuncName, FilePath: frames[0].FilePath, Line: frames[0].Line, Current: true},
		}
	}
	return step, outLines, false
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

func (l *lldbBackend) StepOver() (DebugStep, []string, bool, error) {
	cmd := "thread step-over"
	if l.lang == analysis.LangASM {
		cmd = "thread step-inst-over"
	}
	lines, err := l.runCmd(cmd)
	if err != nil {
		return DebugStep{}, nil, true, err
	}
	step, out, exited := l.inspectStop(lines, "step-over")
	return step, out, exited, nil
}

func (l *lldbBackend) StepInto() (DebugStep, []string, bool, error) {
	cmd := "thread step-in"
	if l.lang == analysis.LangASM {
		cmd = "thread step-inst"
	}
	lines, err := l.runCmd(cmd)
	if err != nil {
		return DebugStep{}, nil, true, err
	}
	step, out, exited := l.inspectStop(lines, "step-in")
	return step, out, exited, nil
}

func (l *lldbBackend) StepOut() (DebugStep, []string, bool, error) {
	lines, err := l.runCmd("thread step-out")
	if err != nil {
		return DebugStep{}, nil, true, err
	}
	step, out, exited := l.inspectStop(lines, "step-out")
	return step, out, exited, nil
}

func (l *lldbBackend) Continue() (DebugStep, []string, bool, error) {
	lines, err := l.runCmd("process continue")
	if err != nil {
		return DebugStep{}, nil, true, err
	}
	step, out, exited := l.inspectStop(lines, "continue")
	return step, out, exited, nil
}

func (l *lldbBackend) Eval(expr string, frameIdx int) (string, string) {
	if frameIdx > 0 {
		_, _ = l.runCmd(fmt.Sprintf("frame select %d", frameIdx))
	}
	lines, err := l.runCmd("expression -- " + expr)
	if err != nil {
		return "", ""
	}
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "error:") {
			continue
		}
		if eq := strings.Index(t, "="); eq >= 0 {
			return strings.TrimSpace(t[eq+1:]), "lldb"
		}
		return t, "lldb"
	}
	return "", ""
}

func (l *lldbBackend) Close() {
	if l.stdin != nil {
		_, _ = io.WriteString(l.stdin, "quit\n")
		_ = l.stdin.Close()
	}
	if l.cmd != nil && l.cmd.Process != nil {
		_ = l.cmd.Process.Kill()
		_ = l.cmd.Wait()
	}
	_ = os.Remove(l.binFile)
	_ = os.Remove(l.binFile + ".o")
	_ = os.Remove(l.outFile)
}
