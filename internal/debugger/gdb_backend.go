package debugger

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/platform"
)

type gdbBackend struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	scanner  *bufio.Scanner
	lang     analysis.Lang
	outFile  string
	binFile  string
	regNames []string
	bpNums   map[string]int
	seq      int
}

func (g *gdbBackend) Name() string {
	return "gdb"
}

func startGDBSession(parentCtx context.Context, lang analysis.Lang, entryFile, targetName string, breakpoints map[string]map[int]bool) (DebugBackend, DebugStep, []string, bool, error) {
	gdbBin, err := resolveTool("gdb")
	if err != nil {
		return nil, DebugStep{}, nil, true, fmt.Errorf("gdb not installed (%s)", platform.InstallHint())
	}

	binFile := filepath.Join(os.TempDir(), fmt.Sprintf("charm_gdb_%d%s", time.Now().UnixNano(), platform.ExeSuffix()))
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
		asBin, err1 := resolveTool("as")
		ldBin, err2 := resolveTool("ld")
		if err1 != nil || err2 != nil {
			return nil, DebugStep{}, nil, true, fmt.Errorf("as/ld not installed (%s)", platform.InstallHint())
		}
		objFile := binFile + ".o"
		if out, aerr := exec.CommandContext(ctx, asBin, "-g", "-o", objFile, entryFile).CombinedOutput(); aerr != nil {
			_ = os.Remove(outFile)
			return nil, DebugStep{}, nil, true, fmt.Errorf("as failed: %s", strings.TrimSpace(string(out)))
		}
		buildCmd = exec.CommandContext(ctx, ldBin, "-o", binFile, objFile)
	case analysis.LangC:
		ccBin, _ := platform.ResolveCCompiler()
		if ccBin == "" {
			return nil, DebugStep{}, nil, true, fmt.Errorf("C compiler (gcc/clang) not installed (%s)", platform.InstallHint())
		}
		buildCmd = exec.CommandContext(ctx, ccBin, "-g", "-O0", entryFile, "-o", binFile)
	default: // Go fallback via gdb
		goBin, err := resolveTool("go")
		if err != nil {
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

	cmd := exec.Command(gdbBin, "-q", "-nx", "-i=mi2", binFile)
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

	g := &gdbBackend{
		cmd:     cmd,
		stdin:   stdin,
		scanner: sc,
		lang:    lang,
		outFile: outFile,
		binFile: binFile,
		bpNums:  make(map[string]int),
	}

	// Drain initial (gdb) prompt
	g.readUntilPrompt()

	// Disable pagination & redirect inferior stdout/stderr cleanly to outFile
	_, _ = g.sendCmd(`-gdb-set pagination off`)
	if lang == analysis.LangASM {
		g.loadRegNames()
	}

	// Set entry breakpoint + user breakpoints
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
	for fp, lines := range breakpoints {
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
	records, err := g.sendExecCmd(fmt.Sprintf(`-interpreter-exec console "run %s> %s 2>&1"`, runArgs, outFile))
	if err != nil {
		g.Close()
		return nil, DebugStep{}, nil, true, err
	}
	step, out, exited := g.inspectStop(records, "Started "+entrySym)
	return g, step, out, exited, nil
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
		cmd = fmt.Sprintf(`-break-insert -c "%s" %s:%d`, esc, filePath, line)
	} else {
		cmd = fmt.Sprintf("-break-insert %s:%d", filePath, line)
	}
	recs, err := g.sendCmd(cmd)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if strings.HasPrefix(r, "^done") && strings.Contains(r, "bkpt={") {
			f := parseMIFields(r)
			if num, nerr := strconv.Atoi(f["number"]); nerr == nil && num > 0 {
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
	_, err := g.sendCmd("-break-watch " + strings.TrimSpace(expr))
	return err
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
			Note:   "gdb: session closed",
			Frames: []DebugFrame{{Index: 0, FuncName: "<exited>"}},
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
	step, _, exited := g.inspectStop(recs, "")
	if len(out) == 0 && step.Note != "" {
		out = []string{step.Note}
	}
	return out, &step, exited, nil
}

func (g *gdbBackend) sendConsoleCmd(mi string) ([]string, error) {
	g.seq++
	if _, err := io.WriteString(g.stdin, mi+"\n"); err != nil {
		return nil, err
	}
	var all []string
	sawRunning := false
	sawStopped := false
	for g.scanner.Scan() {
		ln := g.scanner.Text()
		trimmed := strings.TrimSpace(ln)
		if strings.HasPrefix(trimmed, "^running") || strings.HasPrefix(trimmed, "*running") {
			sawRunning = true
		}
		if strings.HasPrefix(trimmed, "*stopped") || strings.HasPrefix(trimmed, "^error") {
			sawStopped = true
		}
		if trimmed == "(gdb)" {
			if !sawRunning || sawStopped {
				break
			}
			continue
		}
		all = append(all, ln)
	}
	return all, nil
}

func (g *gdbBackend) readUntilPrompt() []string {
	var lines []string
	for g.scanner.Scan() {
		ln := g.scanner.Text()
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
	if _, err := io.WriteString(g.stdin, mi+"\n"); err != nil {
		return nil, err
	}
	var all []string
	for g.scanner.Scan() {
		ln := g.scanner.Text()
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
			break
		}
	}
	return all, nil
}

var (
	reMIField  = regexp.MustCompile(`([a-zA-Z0-9_-]+)="((?:[^"\\]|\\.)*)"`)
	reMIFrame  = regexp.MustCompile(`frame=\{([^}]*)\}`)
	reMIVar    = regexp.MustCompile(`\{name="((?:[^"\\]|\\.)*)"(?:,arg="1")?(?:,type="((?:[^"\\]|\\.)*)")?(?:,value="((?:[^"\\]|\\.)*)")?\}`)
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

var interestingAArch64Regs = map[string]bool{
	"x0": true, "x1": true, "x2": true, "x3": true, "x4": true,
	"x5": true, "x6": true, "x8": true, "x19": true, "x29": true,
	"x30": true, "sp": true, "pc": true, "cpsr": true,
}

func (g *gdbBackend) readAArch64Regs() []DebugVariable {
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
			if !interestingAArch64Regs[name] {
				continue
			}
			vars = append(vars, DebugVariable{
				Name:  name,
				Type:  "aarch64",
				Value: unescapeMI(m[2]),
				Scope: "reg",
			})
		}
	}
	return vars
}

func (g *gdbBackend) readFrameVariables(frameIdx int) []DebugVariable {
	var vars []DebugVariable
	varRecs, _ := g.sendCmd(fmt.Sprintf("-stack-list-variables --frame %d --all-values", frameIdx))
	for _, r := range varRecs {
		if !strings.Contains(r, "variables=[") {
			continue
		}
		for _, vm := range reMIVar.FindAllStringSubmatch(r, -1) {
			val := unescapeMI(vm[3])
			if len(val) > 96 {
				val = val[:93] + "..."
			}
			vars = append(vars, DebugVariable{
				Name:  unescapeMI(vm[1]),
				Type:  unescapeMI(vm[2]),
				Value: val,
				Scope: "local",
			})
		}
	}
	return vars
}

func (g *gdbBackend) inspectStop(records []string, fallbackNote string) (DebugStep, []string, bool) {
	outLines := g.readOutputLines()
	reason := ""
	stopFields := map[string]string{}
	for _, r := range records {
		if strings.HasPrefix(r, "*stopped") {
			stopFields = parseMIFields(r)
			reason = stopFields["reason"]
		}
		if strings.HasPrefix(r, "^error") {
			ef := parseMIFields(r)
			return DebugStep{Note: "gdb error: " + ef["msg"]}, outLines, true
		}
	}
	if strings.HasPrefix(reason, "exited") {
		note := fmt.Sprintf("Process exited (%s)", reason)
		if code, ok := stopFields["exit-code"]; ok {
			note = fmt.Sprintf("Process exited (code %s)", code)
		}
		return DebugStep{
			Note:   note,
			Frames: []DebugFrame{{Index: 0, FuncName: "<exited>"}},
		}, outLines, true
	}

	// Fetch real stack frames
	var frames []DebugFrame
	frameRecs, _ := g.sendCmd("-stack-list-frames 0 15")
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

	// Fetch real local variables (or live AArch64 registers for ASM) per frame
	if g.lang == analysis.LangASM {
		regs := g.readAArch64Regs()
		if len(frames) == 0 {
			ln, _ := strconv.Atoi(stopFields["line"])
			fp := stopFields["fullname"]
			if fp == "" {
				fp = stopFields["file"]
			}
			frames = []DebugFrame{{Index: 0, FuncName: stopFields["func"], FilePath: fp, Line: ln, Vars: regs}}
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
			frames = []DebugFrame{{Index: 0, FuncName: stopFields["func"], FilePath: fp, Line: ln, Vars: g.readFrameVariables(0)}}
		} else {
			maxFrames := len(frames)
			if maxFrames > 6 {
				maxFrames = 6
			}
			for i := 0; i < maxFrames; i++ {
				frames[i].Vars = g.readFrameVariables(frames[i].Index)
			}
		}
	}

	top := frames[0]
	note := fallbackNote
	if top.FuncName != "" && top.Line > 0 {
		note = fmt.Sprintf("gdb stopped at %s (%s:%d)", top.FuncName, filepath.Base(top.FilePath), top.Line)
	} else if reason != "" {
		note = "gdb: " + reason
	}

	return DebugStep{
		Line:     top.Line,
		FilePath: top.FilePath,
		Note:     note,
		Frames:   frames,
		Goroutines: []DebugGoroutine{
			{ID: 1, State: "stopped", FuncName: top.FuncName, FilePath: top.FilePath, Line: top.Line, Current: true},
		},
	}, outLines, false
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
	if g.stdin != nil {
		_, _ = io.WriteString(g.stdin, "-gdb-exit\n")
		_ = g.stdin.Close()
	}
	if g.cmd != nil && g.cmd.Process != nil {
		_ = g.cmd.Process.Kill()
		_ = g.cmd.Wait()
	}
	_ = os.Remove(g.outFile)
	_ = os.Remove(g.binFile)
	_ = os.Remove(g.binFile + ".o")
}
