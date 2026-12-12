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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm-ide/internal/platform"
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
}

type dlvCommandIn struct {
	Name        string `json:"name"`
	GoroutineID int64  `json:"goroutineID,omitempty"`
}

type dlvVariable struct {
	Name     string        `json:"name"`
	Type     string        `json:"type"`
	Value    string        `json:"value"`
	Addr     uint64        `json:"addr"`
	Kind     int           `json:"kind"` // a reflect.Kind
	Len      int64         `json:"len"`  // of all of it, not only of what was read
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
	Exited            bool          `json:"exited"`
	ExitStatus        int           `json:"exitStatus"`
	SelectedGoroutine *dlvGoroutine `json:"selectedGoroutine"`
	CurrentThread     *struct {
		File       string         `json:"file"`
		Line       int            `json:"line"`
		PC         uint64         `json:"pc"`
		Function   *dlvFunction   `json:"function"`
		Breakpoint *dlvBreakpoint `json:"breakPoint"` // the one it stopped at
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

func convertDlvVar(v dlvVariable, scope string) DebugVariable {
	dv := DebugVariable{
		Name:  v.Name,
		Type:  v.Type,
		Value: v.Value,
		Scope: scope,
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
	for i := 0; i < len(v.Children); i++ {
		ch := v.Children[i]
		childScope := "field"
		switch {
		case kind == reflect.Map && i+1 < len(v.Children): // a key, and then its value
			key := convertDlvVar(ch, "key")
			if reflect.Kind(ch.Kind) == reflect.String {
				key.Value = strconv.Quote(ch.Value)
			}
			i++
			ch = v.Children[i]
			ch.Name, childScope = "["+key.Value+"]", "elem"
		case ch.Name != "":
		case kind == reflect.Pointer: // what it points to
			ch.Name, childScope = "*"+v.Name, "deref"
		default:
			ch.Name, childScope = fmt.Sprintf("[%d]", len(dv.Children)), "elem"
		}
		add(convertDlvVar(ch, childScope))
	}

	read := len(dv.Children)
	switch {
	case whole > 0 && read == 0:
		dv.Value = fmt.Sprintf("len %d, not read", whole)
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
	isTest := isGoTestTarget(entryFile, targetName)
	var buildCmd *exec.Cmd
	if isTest {
		buildCmd = exec.CommandContext(parentCtx, goBin, "test", "-c", "-gcflags=all=-N", "-o", binFile, ".")
	} else {
		buildCmd = exec.CommandContext(parentCtx, goBin, "build", "-buildvcs=false", "-gcflags=all=-N", "-gcflags=.=-N -l", "-o", binFile, ".")
	}
	buildCmd.Dir = filepath.Dir(entryFile)
	buildCmd.Env = os.Environ()
	platform.ConfigureProcessGroup(buildCmd)
	if buildOut, buildErr := buildCmd.CombinedOutput(); buildErr != nil {
		return nil, DebugStep{}, nil, true, fmt.Errorf("go build failed: %s", strings.TrimSpace(string(buildOut)))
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
	}
	w := &dlvSyncWriter{mu: &d.outMu, buf: &d.outBuf}

	dlvArgs := []string{"exec", binFile, "--headless", "--listen=" + addr, "--api-version=2", "--accept-multiclient", "--check-go-version=false", "--log=false"}
	if o.TTY != "" {
		dlvArgs = append(dlvArgs, "--tty", o.TTY)
	}
	if isTest && targetName != "" && targetName != "main" {
		if strings.HasPrefix(targetName, "Benchmark") {
			dlvArgs = append(dlvArgs, "--", "-test.run=^$", "-test.bench=^"+targetName+"$")
		} else {
			dlvArgs = append(dlvArgs, "--", "-test.run=^"+targetName+"$")
		}
	}
	cmd := exec.Command(dlvBin, dlvArgs...)
	cmd.Dir = filepath.Dir(entryFile)
	cmd.Env = programEnv(o)
	cmd.Stdout = w
	cmd.Stderr = w
	if err := cmd.Start(); err != nil {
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
		return nil, DebugStep{}, nil, true, fmt.Errorf("dlv headless failed to listen on %s: %s", addr, strings.TrimSpace(d.outBuf.String()))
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
	bpErr := d.client.Call("RPCServer.CreateBreakpoint", struct {
		Breakpoint dlvBreakpoint `json:"Breakpoint"`
	}{Breakpoint: dlvBreakpoint{FunctionName: fnTarget}}, &bpOut)
	if bpErr != nil && targetName != "" {
		if bodyLine := findGoFuncFirstBodyLine(entryFile, targetName); bodyLine > 0 {
			_ = d.SetBreakpoint(entryFile, bodyLine, "")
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

	st, out, exited, err := d.runCmd("continue")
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
		if strings.HasSuffix(trimmed, "(dlv)") {
			d.cliBuf.Reset()
			out := trimmed[:len(trimmed)-len("(dlv)")]
			out = strings.TrimRight(out, "\r\n")
			return out, nil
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

	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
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
	var out struct{}
	return d.client.Call("RPCServer.CreateWatchpoint", struct {
		Scope dlvEvalScope `json:"Scope"`
		Expr  string       `json:"Expr"`
		Type  uint8        `json:"Type"`
	}{dlvEvalScope{GoroutineID: d.activeGID}, expr, onWrite}, &out)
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
	if _, werr := io.WriteString(stdin, cmd+"\n"); werr != nil {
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
		if _, werr2 := io.WriteString(stdin, cmd+"\n"); werr2 != nil {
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
			vars = append(vars, convertDlvVar(a, "arg"))
		}
		for _, l := range loc.Locals {
			vars = append(vars, convertDlvVar(l, "local"))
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

func (d *dlvBackend) runCmd(name string) (DebugStep, []string, bool, error) {
	var cmdOut struct {
		State dlvState `json:"State"`
	}
	if err := d.client.Call("RPCServer.Command", dlvCommandIn{Name: name}, &cmdOut); err != nil {
		return DebugStep{}, d.readOutputLines(), true, err
	}
	outLines := d.readOutputLines()
	st := cmdOut.State
	if st.Exited {
		return DebugStep{
			Note: fmt.Sprintf("dlv: process exited (code %d)", st.ExitStatus),
		}, outLines, true, nil
	}

	gID := int64(-1)
	if st.SelectedGoroutine != nil {
		gID = st.SelectedGoroutine.ID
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
			died(&step, "fatal error, which the program's output tells")
		}
	}
	return step, outLines, false, nil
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
	if err != nil {
		return "err: " + err.Error(), "error"
	}
	if evalOut.Variable != nil {
		dv := convertDlvVar(*evalOut.Variable, "eval")
		return dv.Value, dv.Type
	}
	return "", ""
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
			select {
			case <-d.client.Go(method, in, &out, make(chan *rpc.Call, 1)).Done:
			case <-time.After(time.Second):
			}
		}
		_ = d.Interrupt()
		call("RPCServer.Detach", struct {
			Kill bool `json:"Kill"`
		}{Kill: true})
		_ = d.client.Close()
	}
	if d.cmd != nil && d.cmd.Process != nil {
		_ = d.cmd.Process.Kill()
		_ = d.cmd.Wait()
	}
	_ = os.Remove(d.binFile)
}
