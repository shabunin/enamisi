package debugger

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

type dlvBackend struct {
	cmd       *exec.Cmd
	client    *rpc.Client
	dlvBin    string
	addr      string
	binFile   string
	entryFile string
	outMu     sync.Mutex
	outBuf    bytes.Buffer
	bpIDs     map[string]int
	inFunc    string // the function that the program stopped in
	attached  bool   // to a program that ran already
	activeGID int64
	pid       int // of the program
	closing   atomic.Bool

	cliCmd   *exec.Cmd
	cliStdin io.WriteCloser
	cliMu    sync.Mutex
	cliCond  *sync.Cond
	cliBuf   bytes.Buffer
	cliEOF   bool
}

func (d *dlvBackend) Name() string {
	return "dlv"
}

func dlvBPKey(filePath string, line int) string {
	return fmt.Sprintf("%s:%d", filepath.Clean(filePath), line)
}

type dlvSyncWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *dlvSyncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

type dlvEvalScope struct {
	GoroutineID  int64 `json:"GoroutineID"`
	Frame        int   `json:"Frame"`
	DeferredCall int   `json:"DeferredCall"`
}

type dlvLoadConfig struct {
	FollowPointers     bool `json:"FollowPointers"`
	MaxVariableRecurse int  `json:"MaxVariableRecurse"`
	MaxStringLen       int  `json:"MaxStringLen"`
	MaxArrayValues     int  `json:"MaxArrayValues"`
	MaxStructFields    int  `json:"MaxStructFields"`
}

type dlvBreakpoint struct {
	ID            int    `json:"id,omitempty"`
	Name          string `json:"name,omitempty"`
	File          string `json:"file,omitempty"`
	Line          int    `json:"line,omitempty"`
	FunctionName  string `json:"functionName,omitempty"`
	Cond          string `json:"cond,omitempty"`
	TotalHitCount uint64 `json:"totalHitCount,omitempty"`
	Watch         string `json:"WatchExpr,omitempty"` // of a watchpoint: what it watches
}

type dlvCommandIn struct {
	Name        string         `json:"name"`
	GoroutineID int64          `json:"goroutineID,omitempty"`
	Expr        string         `json:"expr,omitempty"`                 // of a call
	Load        *dlvLoadConfig `json:"ReturnInfoLoadConfig,omitempty"` // for what it returns
}

type dlvVariable struct {
	Name     string        `json:"name"`
	Type     string        `json:"type"`
	Value    string        `json:"value"`
	Addr     uint64        `json:"addr"`
	Kind     int           `json:"kind"` // a reflect.Kind
	Len      int64         `json:"len"`  // of all of it, not only of what was read
	OnlyAddr bool          `json:"onlyAddr"`
	Children []dlvVariable `json:"children"`
}

// dlvLoad is how much of a value Delve reads. What it leaves out is told of with the value.
var dlvLoad = dlvLoadConfig{FollowPointers: true, MaxVariableRecurse: 3, MaxStringLen: 256, MaxArrayValues: 64, MaxStructFields: -1}

// dlvStackDepth is how many frames of a stack are read.
const dlvStackDepth = 50

type dlvFunction struct {
	Name string `json:"name"`
}

type dlvLocation struct {
	PC       uint64       `json:"pc"`
	File     string       `json:"file"`
	Line     int          `json:"line"`
	Function *dlvFunction `json:"function"`
}

// name is the function that a place is in.
func (l dlvLocation) name() string {
	if l.Function == nil {
		return ""
	}
	return l.Function.Name
}

type dlvStackframe struct {
	dlvLocation
	Locals    []dlvVariable `json:"Locals"`
	Arguments []dlvVariable `json:"Arguments"`
}

type dlvGoroutine struct {
	ID         int64       `json:"id"`
	CurrentLoc dlvLocation `json:"currentLoc"`
	UserLoc    dlvLocation `json:"userCurrentLoc"`
	Status     int         `json:"status"`
}

type dlvState struct {
	Running           bool            `json:"Running"`
	OutOfScope        []dlvBreakpoint `json:"WatchOutOfScope"` // watchpoints whose variables are gone
	Exited            bool            `json:"exited"`
	ExitStatus        int             `json:"exitStatus"`
	SelectedGoroutine *dlvGoroutine   `json:"selectedGoroutine"`
	CurrentThread     *struct {
		File       string         `json:"file"`
		Line       int            `json:"line"`
		PC         uint64         `json:"pc"`
		Function   *dlvFunction   `json:"function"`
		Breakpoint *dlvBreakpoint `json:"breakPoint"` // the one it stopped at
		Returned   []dlvVariable  `json:"returnValues"`
		Info       *struct {
			Variables []dlvVariable `json:"variables"`
		} `json:"breakPointInfo"`
	} `json:"currentThread"`
}

// The breakpoints that Delve sets by itself, where a program dies.
const (
	dlvPanic = "unrecovered-panic"
	dlvFatal = "runtime-fatal-throw"
)

// state describes what a goroutine is doing, as the runtime's g.status says.
func (g *dlvGoroutine) state() string {
	switch g.Status &^ 0x1000 { // while the garbage collector scans it
	case 1:
		return "runnable"
	case 2:
		return "running"
	case 3:
		return "system call"
	case 4:
		return "waiting"
	case 6:
		return "dead"
	}
	return fmt.Sprintf("status %d", g.Status)
}

// convertDlvVar makes a value of Delve ours. expr is the expression that gives it, if there is one.
func convertDlvVar(v dlvVariable, scope, expr string) DebugVariable {
	dv := DebugVariable{
		Name:  v.Name,
		Type:  v.Type,
		Value: v.Value,
		Scope: scope,
		Expr:  expr,
	}
	if v.Addr != 0 {
		dv.Addr = fmt.Sprintf("0x%x", v.Addr)
	}
	kind := reflect.Kind(v.Kind)
	whole := -1 // how many elements there are, if it is a list of them
	switch kind {
	case reflect.Pointer, reflect.UnsafePointer:
		if at, err := strconv.ParseUint(v.Value, 10, 64); err == nil && at == 0 {
			dv.Value = "nil"
			return dv // it points to nothing that could be shown
		} else if err == nil {
			dv.Value = fmt.Sprintf("0x%x", at)
		}
		if kind == reflect.Pointer && (len(v.Children) == 0 || v.Children[0].OnlyAddr) {
			dv.Lazy = expr != "" // Delve followed no further; it does when this is opened
			return dv
		}
	case reflect.String:
		if more := v.Len - int64(len(v.Value)); more > 0 {
			dv.Value += fmt.Sprintf("… (%d bytes more)", more)
		}
	case reflect.Slice, reflect.Array, reflect.Map:
		whole = int(v.Len)
	}

	var parts []string
	add := func(child DebugVariable) {
		dv.Children = append(dv.Children, child)
		if len(parts) < 4 {
			if child.Value != "" {
				parts = append(parts, fmt.Sprintf("%s: %s", child.Name, child.Value))
			} else {
				parts = append(parts, child.Name)
			}
		}
	}
	part := func(format string, args ...any) string {
		if expr == "" {
			return ""
		}
		return expr + fmt.Sprintf(format, args...)
	}
	for i := 0; i < len(v.Children); i++ {
		ch := v.Children[i]
		childScope, childExpr := "field", ""
		switch {
		case kind == reflect.Map && i+1 < len(v.Children): // a key, and then its value
			key := convertDlvVar(ch, "key", "")
			switch k := reflect.Kind(ch.Kind); {
			case k == reflect.String:
				key.Value = strconv.Quote(ch.Value)
				childExpr = part("[%s]", key.Value)
			case k >= reflect.Bool && k <= reflect.Float64:
				childExpr = part("[%s]", key.Value)
			}
			i++
			ch = v.Children[i]
			ch.Name, childScope = "["+key.Value+"]", "elem"
		case kind == reflect.Interface: // what it holds
			childExpr = part(".(%s)", ch.Type)
		case ch.Name != "":
			childExpr = part(".%s", ch.Name)
		case kind == reflect.Pointer: // what it points to
			ch.Name, childScope = "*"+v.Name, "deref"
			if expr != "" {
				childExpr = "(*" + expr + ")"
			}
		default:
			childExpr = part("[%d]", len(dv.Children))
			ch.Name, childScope = fmt.Sprintf("[%d]", len(dv.Children)), "elem"
		}
		add(convertDlvVar(ch, childScope, childExpr))
	}

	read := len(dv.Children)
	switch {
	case whole > 0 && read == 0:
		dv.Value, dv.Lazy = fmt.Sprintf("len %d, not read", whole), expr != ""
	case whole >= 0:
		summary := strings.Join(parts, ", ")
		if whole > len(parts) {
			summary += ", ..."
		}
		dv.Value = fmt.Sprintf("len %d {%s}", whole, summary)
		if whole > read {
			dv.Children = append(dv.Children, DebugVariable{Name: "…", Value: fmt.Sprintf("%d more, not read", whole-read), Scope: "elem"})
		}
	case read > 0 && v.Value == "":
		summary := strings.Join(parts, ", ")
		if read > len(parts) {
			summary += ", ..."
		}
		dv.Value = "{" + summary + "}"
	case read == 0 && v.Value == "" && (kind == reflect.Struct || kind == reflect.Interface):
		dv.Value, dv.Lazy = "not read", expr != "" // too deep for Delve to have followed
	}
	return dv
}

func pickFreePort() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr, nil
}

func isGoTestTarget(entryFile, targetName string) bool {
	return strings.HasSuffix(entryFile, "_test.go") ||
		strings.HasPrefix(targetName, "Test") ||
		strings.HasPrefix(targetName, "Benchmark") ||
		strings.HasPrefix(targetName, "Fuzz")
}

func findGoFuncFirstBodyLine(filePath, funcName string) int {
	if filePath == "" || funcName == "" {
		return 0
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return 0
	}
	needle := "func " + funcName + "("
	lines := strings.Split(string(data), "\n")
	for i, ln := range lines {
		if strings.Contains(ln, needle) {
			if i+2 <= len(lines) {
				return i + 2
			}
			return i + 1
		}
	}
	return 0
}

func startDelveSession(parentCtx context.Context, o Options) (DebugBackend, DebugStep, []string, bool, error) {
	entryFile, targetName := o.File, o.Target
	goBin, err := resolveTool("go")
	if err != nil {
		return nil, DebugStep{}, nil, true, fmt.Errorf("go not installed")
	}
	dlvBin, err := resolveTool("dlv")
	if err != nil {
		return nil, DebugStep{}, nil, true, fmt.Errorf("dlv not installed")
	}

	binFile := platform.TempFile("charm_dlv" + platform.ExeSuffix())
	isTest := isGoTestTarget(entryFile, targetName) && o.Attach == 0
	if o.Attach == 0 {
		var buildCmd *exec.Cmd
		if isTest {
			buildCmd = exec.CommandContext(parentCtx, goBin, "test", "-c", "-gcflags=all=-N", "-o", binFile, ".")
		} else {
			buildCmd = exec.CommandContext(parentCtx, goBin, "build", "-buildvcs=false", "-gcflags=all=-N", "-gcflags=.=-N -l", "-o", binFile, ".")
		}
		buildCmd.Dir = filepath.Dir(entryFile)
		buildCmd.Env = platform.EnvIn(buildCmd.Dir)
		platform.ConfigureProcessGroup(buildCmd)
		if buildOut, buildErr := buildCmd.CombinedOutput(); buildErr != nil {
			// The compiler's own words: no other debugger would build what does not compile.
			return nil, DebugStep{}, nil, true, buildError(strings.TrimSpace(string(buildOut)))
		}
	}

	addr, err := pickFreePort()
	if err != nil {
		_ = os.Remove(binFile)
		return nil, DebugStep{}, nil, true, err
	}

	d := &dlvBackend{
		dlvBin:    dlvBin,
		addr:      addr,
		binFile:   binFile,
		entryFile: entryFile,
		bpIDs:     make(map[string]int),
		activeGID: -1,
		attached:  o.Attach > 0,
	}
	w := &dlvSyncWriter{mu: &d.outMu, buf: &d.outBuf}

	dlvArgs := []string{"exec", binFile, "--headless", "--listen=" + addr, "--api-version=2", "--accept-multiclient", "--check-go-version=false", "--log=false"}
	if tty := o.tty(); tty != "" {
		dlvArgs = append(dlvArgs, "--tty", tty)
	}
	if o.onTerminal() {
		dlvArgs = append(dlvArgs, "--log-dest", os.DevNull) // it would tell the terminal where it listens
	}
	var programArgs []string
	if isTest && targetName != "" && targetName != "main" {
		if strings.HasPrefix(targetName, "Benchmark") {
			programArgs = []string{"-test.run=^$", "-test.bench=^" + targetName + "$"}
		} else {
			programArgs = []string{"-test.run=^" + targetName + "$"}
		}
	}
	if programArgs = append(programArgs, o.Args...); len(programArgs) > 0 {
		dlvArgs = append(append(dlvArgs, "--"), programArgs...)
	}
	if d.attached {
		dlvArgs = []string{"attach", strconv.Itoa(o.Attach), "--headless", "--listen=" + addr, "--api-version=2", "--accept-multiclient", "--check-go-version=false", "--log=false"}
	}
	cmd := exec.Command(dlvBin, dlvArgs...)
	cmd.Dir = filepath.Dir(entryFile)
	cmd.Env = programEnv(o)
	if o.onTerminal() {
		err = o.TTY.Start(cmd) // the program gets what Delve has
	} else {
		cmd.Stdout, cmd.Stderr = w, w
		platform.HideConsole(cmd)
		err = cmd.Start()
	}
	if err != nil {
		_ = os.Remove(binFile)
		return nil, DebugStep{}, nil, true, err
	}
	d.cmd = cmd
	defer context.AfterFunc(parentCtx, func() { _ = cmd.Process.Kill() })()

	var client *rpc.Client
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) && parentCtx.Err() == nil {
		c, dialErr := jsonrpc.Dial("tcp", addr)
		if dialErr == nil {
			client = c
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if client == nil {
		d.Close()
		d.outMu.Lock()
		said := strings.TrimSpace(d.outBuf.String())
		d.outMu.Unlock()
		if d.attached {
			return nil, DebugStep{}, nil, true, fmt.Errorf("process %d: %s", o.Attach, said)
		}
		return nil, DebugStep{}, nil, true, fmt.Errorf("dlv headless failed to listen on %s: %s", addr, said)
	}
	d.client = client

	var pid struct{ Pid int }
	if d.client.Call("RPCServer.ProcessPid", struct{}{}, &pid) == nil {
		d.pid = pid.Pid
	}

	fnTarget := "main.main"
	if targetName != "" && targetName != "main" {
		fnTarget = targetName
	}
	var bpOut struct {
		Breakpoint dlvBreakpoint `json:"Breakpoint"`
	}
	if !d.attached {
		bpErr := d.client.Call("RPCServer.CreateBreakpoint", struct {
			Breakpoint dlvBreakpoint `json:"Breakpoint"`
		}{Breakpoint: dlvBreakpoint{FunctionName: fnTarget}}, &bpOut)
		if bpErr != nil && targetName != "" {
			if bodyLine := findGoFuncFirstBodyLine(entryFile, targetName); bodyLine > 0 {
				_ = d.SetBreakpoint(entryFile, bodyLine, "")
			}
		}
	}

	for fp, lines := range o.Breakpoints {
		for ln, on := range lines {
			if on && ln > 0 {
				cond := lookupBreakpointCond(fp, ln)
				_ = d.SetBreakpoint(fp, ln, cond)
			}
		}
	}

	var (
		st     DebugStep
		out    []string
		exited bool
	)
	if d.attached {
		// It is where it was when Delve stopped it: often asleep in the runtime.
		st, out, exited, err = d.where()
		st.Note = fmt.Sprintf("dlv: attached to process %d, which is at %s", o.Attach, strings.TrimPrefix(st.Note, "dlv stopped at "))
	} else {
		st, out, exited, err = d.runCmd("continue")
	}
	if err != nil {
		d.Close()
		return nil, DebugStep{}, nil, true, err
	}
	if !exited {
		_ = d.ensureCLIClient()
	}
	return d, st, out, exited, nil
}

func envWithDumbTerm() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TERM=") || strings.HasPrefix(kv, "NO_COLOR=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "TERM=dumb", "NO_COLOR=1")
}

// dlvReady is what Delve's own command line prints when it waits for the next command. On Windows it
// prompts nobody who does not type on a console. There each command is followed by dlvAsk, which it
// refuses in words that are known.
var dlvReady, dlvAsk = "(dlv)", ""

func init() {
	if runtime.GOOS == "windows" {
		dlvReady, dlvAsk = `Command failed: "(dlv)" is not a configuration parameter`, "config (dlv)\n"
	}
}

func (d *dlvBackend) ensureCLIClient() error {
	d.cliMu.Lock()
	if d.cliStdin != nil && !d.cliEOF {
		d.cliMu.Unlock()
		return nil
	}
	d.cliMu.Unlock()

	if d.dlvBin == "" || d.addr == "" {
		return fmt.Errorf("dlv CLI endpoint unavailable")
	}
	d.closeCLIClient()

	cliCmd := exec.Command(d.dlvBin, "connect", d.addr)
	cliCmd.Dir = filepath.Dir(d.entryFile)
	cliCmd.Env = envWithDumbTerm()
	platform.HideConsole(cliCmd)
	stdin, err := cliCmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cliCmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	cliCmd.Stderr = cliCmd.Stdout
	if err := cliCmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return err
	}

	d.cliMu.Lock()
	d.cliCmd = cliCmd
	d.cliStdin = stdin
	d.cliBuf.Reset()
	d.cliEOF = false
	if d.cliCond == nil {
		d.cliCond = sync.NewCond(&d.cliMu)
	}
	d.cliMu.Unlock()

	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := stdout.Read(buf)
			if n > 0 {
				d.cliMu.Lock()
				d.cliBuf.Write(buf[:n])
				d.cliCond.Broadcast()
				d.cliMu.Unlock()
			}
			if rerr != nil {
				d.cliMu.Lock()
				d.cliEOF = true
				d.cliCond.Broadcast()
				d.cliMu.Unlock()
				_ = stdout.Close()
				return
			}
		}
	}()

	_, _ = io.WriteString(stdin, dlvAsk)
	if out, err := d.readCLIUntilPrompt(8 * time.Second); err != nil {
		d.closeCLIClient()
		if out != "" {
			return fmt.Errorf("dlv connect failed: %s", out)
		}
		return err
	}
	return nil
}

func (d *dlvBackend) readCLIUntilPrompt(timeout time.Duration) (string, error) {
	d.cliMu.Lock()
	defer d.cliMu.Unlock()

	timedOut := false
	if timeout <= 0 { // the command may run the program for as long as it likes
		timeout = 1<<63 - 1
	}
	timer := time.AfterFunc(timeout, func() {
		d.cliMu.Lock()
		timedOut = true
		if d.cliCond != nil {
			d.cliCond.Broadcast()
		}
		d.cliMu.Unlock()
	})
	defer timer.Stop()

	for {
		raw := d.cliBuf.String()
		trimmed := strings.TrimRight(raw, " \t\r")
		if dlvAsk != "" {
			trimmed = strings.TrimRight(trimmed, " \t\r\n") // it is a line of its own
		}
		if out, ok := strings.CutSuffix(trimmed, dlvReady); ok {
			d.cliBuf.Reset()
			return strings.TrimRight(out, "\r\n"), nil
		}
		if strings.HasSuffix(trimmed, "[Y/n]") || strings.HasSuffix(trimmed, "[y/n]") {
			if d.cliStdin != nil {
				_, _ = io.WriteString(d.cliStdin, "y\n")
			}
			d.cliBuf.Reset()
		}
		if d.cliEOF {
			d.cliBuf.Reset()
			return strings.TrimRight(raw, "\r\n"), io.EOF
		}
		if timedOut {
			d.cliBuf.Reset()
			return strings.TrimRight(raw, "\r\n"), fmt.Errorf("dlv console command timed out")
		}
		d.cliCond.Wait()
	}
}

func (d *dlvBackend) closeCLIClient() {
	d.cliMu.Lock()
	stdin := d.cliStdin
	cmd := d.cliCmd
	d.cliStdin = nil
	d.cliCmd = nil
	d.cliEOF = true
	if d.cliCond != nil {
		d.cliCond.Broadcast()
	}
	d.cliMu.Unlock()

	// Killed before its input ends: at the end of its input it would kill the program, also one
	// that ran before and is to go on.
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	if stdin != nil {
		_ = stdin.Close()
	}
}

func (d *dlvBackend) syncStateAfterConsole() (*DebugStep, bool) {
	if d.closing.Load() {
		return nil, true
	}
	var stateOut struct {
		State *dlvState `json:"State"`
	}
	err := d.client.Call("RPCServer.State", struct {
		NonBlocking bool `json:"NonBlocking"`
	}{NonBlocking: true}, &stateOut)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "exited") {
			exStep := DebugStep{
				Note: "dlv: " + strings.TrimSpace(err.Error()),
			}
			return &exStep, true
		}
		return nil, false
	}
	if stateOut.State == nil {
		return nil, false
	}
	st := stateOut.State
	if st.Exited {
		exStep := DebugStep{
			Note: fmt.Sprintf("dlv: process exited (code %d)", st.ExitStatus),
		}
		return &exStep, true
	}
	gID := d.activeGID
	if st.SelectedGoroutine != nil {
		gID = st.SelectedGoroutine.ID
		d.activeGID = gID
	}
	step := d.inspectGoroutineState(gID, "")
	if len(step.Frames) == 0 && st.CurrentThread != nil {
		fn := ""
		if st.CurrentThread.Function != nil {
			fn = st.CurrentThread.Function.Name
		}
		step.Frames = []DebugFrame{{Index: 0, FuncName: fn, FilePath: st.CurrentThread.File, Line: st.CurrentThread.Line}}
		step.FilePath = st.CurrentThread.File
		step.Line = st.CurrentThread.Line
		step.Note = fmt.Sprintf("dlv stopped at %s (%s:%d)", fn, filepath.Base(st.CurrentThread.File), st.CurrentThread.Line)
	}
	return &step, false
}

func (d *dlvBackend) SetBreakpoint(filePath string, line int, cond string) error {
	if d.closing.Load() || line <= 0 {
		return fmt.Errorf("dlv client not active")
	}
	_ = d.ClearBreakpoint(filePath, line)
	var bpOut struct {
		Breakpoint dlvBreakpoint `json:"Breakpoint"`
	}
	err := d.client.Call("RPCServer.CreateBreakpoint", struct {
		Breakpoint dlvBreakpoint `json:"Breakpoint"`
	}{Breakpoint: dlvBreakpoint{File: filePath, Line: line, Cond: cond}}, &bpOut)
	if err != nil {
		// By the file's name alone; if that fails too, the first answer says why.
		if d.client.Call("RPCServer.CreateBreakpoint", struct {
			Breakpoint dlvBreakpoint `json:"Breakpoint"`
		}{Breakpoint: dlvBreakpoint{File: filepath.Base(filePath), Line: line, Cond: cond}}, &bpOut) != nil {
			if strings.Contains(err.Error(), "could not find statement") {
				return &NoCodeError{Line: line}
			}
			return errors.New(strings.ReplaceAll(err.Error(), filePath, filepath.Base(filePath)))
		}
	}
	if bpOut.Breakpoint.ID > 0 {
		d.bpIDs[dlvBPKey(filePath, line)] = bpOut.Breakpoint.ID
	}
	return nil
}

func (d *dlvBackend) ClearBreakpoint(filePath string, line int) error {
	if d.closing.Load() {
		return fmt.Errorf("dlv client not active")
	}
	key := dlvBPKey(filePath, line)
	id, ok := d.bpIDs[key]
	if !ok || id <= 0 {
		return nil
	}
	var bpOut struct {
		Breakpoint dlvBreakpoint `json:"Breakpoint"`
	}
	err := d.client.Call("RPCServer.ClearBreakpoint", struct {
		Id int `json:"Id"`
	}{Id: id}, &bpOut)
	delete(d.bpIDs, key)
	return err
}

func (d *dlvBackend) SetVariable(name, expr string, frameIdx int) error {
	if d.closing.Load() {
		return fmt.Errorf("dlv client not active")
	}
	var out struct{}
	return d.client.Call("RPCServer.Set", struct {
		Scope  dlvEvalScope `json:"Scope"`
		Symbol string       `json:"Symbol"`
		Value  string       `json:"Value"`
	}{
		Scope:  dlvEvalScope{GoroutineID: d.activeGID, Frame: frameIdx},
		Symbol: name,
		Value:  expr,
	}, &out)
}

func (d *dlvBackend) SwitchGoroutine(id int) (DebugStep, error) {
	if d.closing.Load() {
		return DebugStep{}, fmt.Errorf("dlv client not active")
	}
	var cmdOut struct {
		State dlvState `json:"State"`
	}
	_ = d.client.Call("RPCServer.Command", dlvCommandIn{
		Name:        "switchGoroutine",
		GoroutineID: int64(id),
	}, &cmdOut)
	d.activeGID = int64(id)
	step := d.inspectGoroutineState(int64(id), fmt.Sprintf("dlv switched to goroutine #%d", id))
	return step, nil
}

func (d *dlvBackend) SetWatchpoint(expr string) error {
	const onWrite = 2
	var out dlvBreakpoint // the answer is the watchpoint itself, not something that holds it
	err := d.client.Call("RPCServer.CreateWatchpoint", struct {
		Scope dlvEvalScope `json:"Scope"`
		Expr  string       `json:"Expr"`
		Type  uint8        `json:"Type"`
	}{dlvEvalScope{GoroutineID: d.activeGID}, expr, onWrite}, &out)
	if err == nil && out.ID > 0 {
		d.bpIDs["watch "+expr] = out.ID
	}
	return err
}

// ClearWatchpoint takes back a watchpoint.
func (d *dlvBackend) ClearWatchpoint(expr string) error {
	id, ok := d.bpIDs["watch "+expr]
	if !ok {
		return nil // Delve drops one by itself when what it watches goes out of scope
	}
	delete(d.bpIDs, "watch "+expr)
	var out struct{}
	return d.client.Call("RPCServer.ClearBreakpoint", struct {
		Id int `json:"Id"`
	}{id}, &out)
}

func (d *dlvBackend) Interrupt() error {
	var out struct{}
	call := d.client.Go("RPCServer.Command", dlvCommandIn{Name: "halt"}, &out, make(chan *rpc.Call, 1))
	return call.Error
}

func (d *dlvBackend) ExecConsole(rawCmd string, _ int) ([]string, *DebugStep, bool, error) {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return nil, nil, false, nil
	}
	if d.closing.Load() {
		return nil, nil, true, fmt.Errorf("dlv client not active")
	}
	fields := strings.Fields(cmd)
	head := strings.ToLower(fields[0])
	if head == "q" || head == "quit" || head == "exit" {
		d.Close()
		exStep := DebugStep{
			Note: "dlv: session closed",
		}
		return []string{"dlv session closed."}, &exStep, true, nil
	}

	// Execute directly inside the real `dlv connect <addr>` CLI process
	if err := d.ensureCLIClient(); err != nil {
		return nil, nil, false, err
	}
	d.cliMu.Lock()
	d.cliBuf.Reset()
	stdin := d.cliStdin
	d.cliMu.Unlock()
	if stdin == nil {
		return nil, nil, false, fmt.Errorf("dlv CLI stdin not available")
	}
	if _, werr := io.WriteString(stdin, cmd+"\n"+dlvAsk); werr != nil {
		d.closeCLIClient()
		if err := d.ensureCLIClient(); err != nil {
			return nil, nil, false, err
		}
		d.cliMu.Lock()
		d.cliBuf.Reset()
		stdin = d.cliStdin
		d.cliMu.Unlock()
		if stdin == nil {
			return nil, nil, false, werr
		}
		if _, werr2 := io.WriteString(stdin, cmd+"\n"+dlvAsk); werr2 != nil {
			return nil, nil, false, werr2
		}
	}

	rawOut, _ := d.readCLIUntilPrompt(0)
	var lines []string
	if rawOut != "" {
		for _, ln := range strings.Split(rawOut, "\n") {
			lines = append(lines, strings.TrimRight(ln, "\r"))
		}
		if len(lines) > 0 && strings.TrimSpace(lines[0]) == cmd {
			lines = lines[1:]
		}
	}
	step, exited := d.syncStateAfterConsole()
	if len(lines) == 0 && step != nil && step.Note != "" {
		lines = []string{step.Note}
	}
	return lines, step, exited, nil
}

func formatHexDump(baseAddr uint64, data []byte) []string {
	var lines []string
	for off := 0; off < len(data); off += 16 {
		end := off + 16
		if end > len(data) {
			end = len(data)
		}
		chunk := data[off:end]
		var hexPart strings.Builder
		var asciiPart strings.Builder
		for i := 0; i < 16; i++ {
			if i < len(chunk) {
				b := chunk[i]
				hexPart.WriteString(fmt.Sprintf("%02x ", b))
				if b >= 32 && b < 127 {
					asciiPart.WriteByte(b)
				} else {
					asciiPart.WriteByte('.')
				}
			} else {
				hexPart.WriteString("   ")
			}
			if i == 7 {
				hexPart.WriteByte(' ')
			}
		}
		lines = append(lines, fmt.Sprintf("\x1b[38;5;244m0x%012x:\x1b[0m  \x1b[38;5;81m%s\x1b[0m \x1b[38;5;114m|%s|\x1b[0m",
			baseAddr+uint64(off), hexPart.String(), asciiPart.String()))
	}
	return lines
}

func (d *dlvBackend) readOutputLines() []string {
	d.outMu.Lock()
	raw := d.outBuf.String()
	d.outMu.Unlock()
	trimmed := strings.TrimRight(raw, "\n")
	if trimmed == "" {
		return nil
	}
	var filtered []string
	for _, ln := range strings.Split(trimmed, "\n") {
		if strings.HasPrefix(ln, "API server listening at:") ||
			strings.HasPrefix(ln, "WARNING: undefined behavior - Go version") {
			continue
		}
		filtered = append(filtered, ln)
	}
	return filtered
}

func (d *dlvBackend) inspectGoroutineState(gID int64, fallbackNote string) DebugStep {
	var stackOut struct {
		Locations []dlvStackframe `json:"Locations"`
	}
	_ = d.client.Call("RPCServer.Stacktrace", struct {
		Id    int64         `json:"Id"`
		Depth int           `json:"Depth"`
		Full  bool          `json:"Full"`
		Cfg   dlvLoadConfig `json:"Cfg"`
	}{Id: gID, Depth: dlvStackDepth, Full: true, Cfg: dlvLoad}, &stackOut)

	var frames []DebugFrame
	for i, loc := range stackOut.Locations {
		fnName := "<unknown>"
		if loc.Function != nil && loc.Function.Name != "" {
			fnName = loc.Function.Name
		}
		var vars []DebugVariable
		for _, a := range loc.Arguments {
			// A result that has no name is listed as ~r0: the program cannot read it, and until
			// the function returns it holds what was in memory before. What a function returned
			// is told when it is stepped out of.
			if strings.HasPrefix(a.Name, "~") {
				continue
			}
			vars = append(vars, convertDlvVar(a, "arg", a.Name))
		}
		for _, l := range loc.Locals {
			vars = append(vars, convertDlvVar(l, "local", l.Name))
		}
		frames = append(frames, DebugFrame{
			Index:    i,
			FuncName: fnName,
			FilePath: loc.File,
			Line:     loc.Line,
			Vars:     vars,
		})
	}

	var gOut struct {
		Goroutines []*dlvGoroutine `json:"Goroutines"`
	}
	_ = d.client.Call("RPCServer.ListGoroutines", struct {
		Start int `json:"Start"`
		Count int `json:"Count"`
	}{Start: 0, Count: 32}, &gOut)

	var goroutines []DebugGoroutine
	for _, g := range gOut.Goroutines {
		loc := g.UserLoc
		if loc.File == "" {
			loc = g.CurrentLoc
		}
		fn := ""
		if loc.Function != nil {
			fn = loc.Function.Name
		}
		goroutines = append(goroutines, DebugGoroutine{
			ID:       int(g.ID),
			State:    g.state(),
			FuncName: fn,
			FilePath: loc.File,
			Line:     loc.Line,
			Current:  g.ID == gID,
		})
	}

	top := DebugFrame{}
	if len(frames) > 0 {
		top = frames[0]
	}
	note := fallbackNote
	if note == "" && top.FuncName != "" {
		note = fmt.Sprintf("dlv stopped at %s (%s:%d)", top.FuncName, filepath.Base(top.FilePath), top.Line)
	}
	return DebugStep{
		Line:       top.Line,
		FilePath:   top.FilePath,
		Note:       note,
		Frames:     frames,
		Goroutines: goroutines,
	}
}

// runs tells whether the program runs now.
func (d *dlvBackend) runs() bool {
	var out struct {
		State dlvState `json:"State"`
	}
	call := d.client.Go("RPCServer.State", struct {
		NonBlocking bool `json:"NonBlocking"`
	}{NonBlocking: true}, &out, make(chan *rpc.Call, 1))
	select {
	case <-call.Done:
		return call.Error == nil && out.State.Running
	case <-time.After(time.Second):
		return false
	}
}

// where tells where the program is, without letting it run.
func (d *dlvBackend) where() (DebugStep, []string, bool, error) {
	var out struct {
		State dlvState `json:"State"`
	}
	if err := d.client.Call("RPCServer.State", struct {
		NonBlocking bool `json:"NonBlocking"`
	}{}, &out); err != nil {
		return DebugStep{}, d.readOutputLines(), true, err
	}
	return d.stoppedIn(out.State, "")
}

func (d *dlvBackend) runCmd(name string) (DebugStep, []string, bool, error) {
	var cmdOut struct {
		State dlvState `json:"State"`
	}
	in := dlvCommandIn{Name: name}
	if name == "stepOut" {
		in.Load = &dlvLoad // for what the function returns
	}
	if err := d.client.Call("RPCServer.Command", in, &cmdOut); err != nil {
		return DebugStep{}, d.readOutputLines(), true, err
	}
	return d.stoppedIn(cmdOut.State, name)
}

// stoppedIn tells of the state that the program stopped in, after the command name.
func (d *dlvBackend) stoppedIn(st dlvState, name string) (DebugStep, []string, bool, error) {
	outLines := d.readOutputLines()
	if st.Exited {
		return DebugStep{
			Note: fmt.Sprintf("dlv: process exited (code %d)", st.ExitStatus),
		}, outLines, true, nil
	}

	gID := int64(-1)
	if st.SelectedGoroutine != nil {
		gID = st.SelectedGoroutine.ID
	} else if th := st.CurrentThread; runtime.GOOS == "windows" && (th == nil || th.Breakpoint == nil) {
		gID = d.pausedGoroutine()
	}
	d.activeGID = gID

	step := d.inspectGoroutineState(gID, "")
	if len(step.Frames) == 0 && st.CurrentThread != nil {
		fn := ""
		if st.CurrentThread.Function != nil {
			fn = st.CurrentThread.Function.Name
		}
		step.Frames = []DebugFrame{{Index: 0, FuncName: fn, FilePath: st.CurrentThread.File, Line: st.CurrentThread.Line}}
		step.FilePath = st.CurrentThread.File
		step.Line = st.CurrentThread.Line
		step.Note = fmt.Sprintf("dlv stopped at %s (%s:%d)", fn, filepath.Base(st.CurrentThread.File), st.CurrentThread.Line)
	}
	if th := st.CurrentThread; th != nil && name == "stepOut" && len(th.Returned) > 0 && d.inFunc != "" {
		step.Note += fmt.Sprintf(" · %s returned %s", d.inFunc, dlvValues(th.Returned))
	}
	if len(step.Frames) > 0 {
		d.inFunc = step.Frames[0].FuncName
	}
	if th := st.CurrentThread; th != nil && th.Breakpoint != nil {
		switch th.Breakpoint.Name {
		case dlvPanic:
			what := "panic"
			if th.Info != nil && len(th.Info.Variables) > 0 {
				if text := dlvText(th.Info.Variables[0]); text != "" {
					what += ": " + text
				}
			}
			died(&step, what)
		case dlvFatal:
			what := "fatal error, which the program's output tells"
			// It stops where the runtime begins to tell of it, with the text in hand.
			if text, typ := d.Eval("s", 0); typ == "string" && text != "" {
				if plain, err := strconv.Unquote(text); err == nil {
					text = plain
				}
				what = "fatal error: " + text
			}
			died(&step, what)
		}
	}
	for _, gone := range st.OutOfScope {
		if gone.Watch != "" {
			delete(d.bpIDs, "watch "+gone.Watch)
			step.Note += fmt.Sprintf(" · `%s` is gone with its function, and is no longer watched", gone.Watch)
		}
	}
	return step, outLines, false, nil
}

// pausedGoroutine has Delve select the goroutine that the user wants to see after a pause: one that
// was running, else the first one, of main. Windows pauses a program with a thread of its own, which
// is the one that stops, and which no goroutine runs on.
func (d *dlvBackend) pausedGoroutine() int64 {
	var all struct {
		Goroutines []*dlvGoroutine `json:"Goroutines"`
	}
	if d.client.Call("RPCServer.ListGoroutines", struct {
		Start int `json:"Start"`
		Count int `json:"Count"`
	}{}, &all) != nil {
		return -1
	}
	chosen := int64(-1)
	for _, g := range all.Goroutines {
		if g.ID == 1 && chosen < 0 || g.state() == "running" && !strings.HasPrefix(g.UserLoc.name(), "runtime.") {
			chosen = g.ID
		}
	}
	var out struct{}
	if chosen < 0 || d.client.Call("RPCServer.Command", dlvCommandIn{Name: "switchGoroutine", GoroutineID: chosen}, &out) != nil {
		return -1
	}
	return chosen
}

// dlvValues shows the values that a function returned.
func dlvValues(list []dlvVariable) string {
	var shown []string
	for _, v := range list {
		shown = append(shown, convertDlvVar(v, "eval", "").Value)
	}
	return strings.Join(shown, ", ")
}

// dlvText is the first text that a value holds: of a panic, what it was called with.
func dlvText(v dlvVariable) string {
	if v.Value != "" {
		return v.Value
	}
	for _, ch := range v.Children {
		if text := dlvText(ch); text != "" {
			return text
		}
	}
	return ""
}

// died makes a stop inside the runtime, where a program dies, show the program's own code that
// brought it there, and say what happened.
func died(step *DebugStep, what string) {
	step.Note = "dlv: " + what
	for i, f := range step.Frames {
		if f.FilePath != "" && !strings.HasPrefix(f.FuncName, "runtime.") {
			step.Focus, step.FilePath, step.Line = i, f.FilePath, f.Line
			step.Note = fmt.Sprintf("dlv: %s, at %s (%s:%d)", what, f.FuncName, filepath.Base(f.FilePath), f.Line)
			return
		}
	}
}

func (d *dlvBackend) StepOver() (DebugStep, []string, bool, error) { return d.runCmd("next") }
func (d *dlvBackend) StepInto() (DebugStep, []string, bool, error) { return d.runCmd("step") }
func (d *dlvBackend) StepOut() (DebugStep, []string, bool, error)  { return d.runCmd("stepOut") }
func (d *dlvBackend) Continue() (DebugStep, []string, bool, error) { return d.runCmd("continue") }

func (d *dlvBackend) Eval(expr string, frameIdx int) (string, string) {
	var evalOut struct {
		Variable *dlvVariable `json:"Variable"`
	}
	err := d.client.Call("RPCServer.Eval", struct {
		Scope dlvEvalScope  `json:"Scope"`
		Expr  string        `json:"Expr"`
		Cfg   dlvLoadConfig `json:"Cfg"`
	}{
		Scope: dlvEvalScope{GoroutineID: d.activeGID, Frame: frameIdx},
		Expr:  expr,
		Cfg:   dlvLoad,
	}, &evalOut)
	if err != nil && strings.Contains(err.Error(), "function calls not allowed") {
		return d.call(expr)
	}
	if err != nil {
		return "err: " + err.Error(), "error"
	}
	if evalOut.Variable != nil {
		dv := convertDlvVar(*evalOut.Variable, "eval", "")
		return dv.Value, dv.Type
	}
	return "", ""
}

// call evaluates an expression that calls functions of the program, which lets the program run
// for as long as they take.
func (d *dlvBackend) call(expr string) (string, string) {
	var out struct {
		State dlvState `json:"State"`
	}
	in := dlvCommandIn{Name: "call", GoroutineID: d.activeGID, Expr: expr, Load: &dlvLoad}
	if err := d.client.Call("RPCServer.Command", in, &out); err != nil {
		return "err: " + err.Error(), "error"
	}
	th := out.State.CurrentThread
	switch {
	case th == nil || out.State.Exited:
		return "err: the program ended in the call", "error"
	case len(th.Returned) == 0:
		return "nothing returned", ""
	case len(th.Returned) == 1:
		v := convertDlvVar(th.Returned[0], "eval", "")
		return v.Value, v.Type
	}
	return dlvValues(th.Returned), ""
}

// Open reads the parts of a value that Delve did not follow when the program stopped.
func (d *dlvBackend) Open(expr string, frameIdx int) ([]DebugVariable, error) {
	var evalOut struct {
		Variable *dlvVariable `json:"Variable"`
	}
	err := d.client.Call("RPCServer.Eval", struct {
		Scope dlvEvalScope  `json:"Scope"`
		Expr  string        `json:"Expr"`
		Cfg   dlvLoadConfig `json:"Cfg"`
	}{dlvEvalScope{GoroutineID: d.activeGID, Frame: frameIdx}, expr, dlvLoad}, &evalOut)
	if err != nil || evalOut.Variable == nil {
		return nil, err
	}
	evalOut.Variable.Name = "" // what it points to is named after the one that was opened
	return convertDlvVar(*evalOut.Variable, "eval", expr).Children, nil
}

func (d *dlvBackend) Close() {
	if !d.closing.CompareAndSwap(false, true) {
		return
	}
	d.closeCLIClient()
	if d.client != nil {
		// Delve leaves the program running if it is killed itself, and cannot detach from one that runs.
		call := func(method string, in any) {
			var out struct{}
			limit := time.Second
			if d.attached {
				limit = 5 * time.Second // killed before it has let go, Delve leaves its breakpoints in the program
			}
			select {
			case <-d.client.Go(method, in, &out, make(chan *rpc.Call, 1)).Done:
			case <-time.After(limit):
			}
		}
		if d.attached {
			// One that ran before goes on. It is asked to stop only if it runs: Delve stops it with
			// a signal, which a program that is stopped already would get once Delve lets go of it,
			// and die of.
			for wait := 0; d.runs() && wait < 200; wait++ {
				if wait == 0 {
					_ = d.Interrupt()
				}
				time.Sleep(10 * time.Millisecond)
			}
		} else {
			_ = d.Interrupt()
		}
		call("RPCServer.Detach", struct {
			Kill bool `json:"Kill"`
		}{Kill: !d.attached})
		_ = d.client.Close()
	}
	if d.cmd != nil && d.cmd.Process != nil {
		_ = d.cmd.Process.Kill()
		_ = d.cmd.Wait()
	}
	removeBuilt(d.binFile)
}
