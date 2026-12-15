package debugger

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

//go:embed python_driver.py
var pythonDriver string

// pythonBackend runs a program under python_driver.py, which talks to us over a local connection, so
// that the program has its standard streams for itself.
type pythonBackend struct {
	cmd     *exec.Cmd
	conn    net.Conn
	pause   net.Conn // what is written there pauses the program, where there is no signal for that
	scanner *bufio.Scanner
	output  *lockedBuffer // of the program, unless it has a terminal
	exited  chan struct{}
	closing atomic.Bool
}

// lockedBuffer collects the output of a program that runs.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := strings.TrimRight(b.buf.String(), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func (p *pythonBackend) Name() string { return "python bdb" }

type pyVar struct {
	Name, Type, Value, Scope, Expr string
	Lazy                           bool
}

func (v pyVar) variable() DebugVariable {
	return DebugVariable{Name: v.Name, Type: v.Type, Value: v.Value, Scope: v.Scope, Expr: v.Expr, Lazy: v.Lazy}
}

type pyEvent struct {
	Event  string
	Exited bool
	Note   string
	Value  string
	Type   string
	Error  string
	Vars   []pyVar // the parts of a value that was asked for
	Frames []struct {
		Index int
		Func  string
		File  string
		Line  int
		Vars  []pyVar
	}
	Threads []struct {
		ID      int
		Name    string
		Current bool
		Func    string
		File    string
		Line    int
	}
}

func (ev pyEvent) step() DebugStep {
	st := DebugStep{Note: ev.Note}
	for _, f := range ev.Frames {
		fr := DebugFrame{Index: f.Index, FuncName: f.Func, FilePath: f.File, Line: f.Line}
		for _, v := range f.Vars {
			fr.Vars = append(fr.Vars, v.variable())
		}
		st.Frames = append(st.Frames, fr)
	}
	if len(st.Frames) > 0 {
		top := st.Frames[0]
		st.FilePath, st.Line = top.FilePath, top.Line
	}
	for _, t := range ev.Threads {
		st.Goroutines = append(st.Goroutines, DebugGoroutine{ID: t.ID, State: t.Name, FuncName: t.Func, FilePath: t.File, Line: t.Line, Current: t.Current})
	}
	return st
}

// startTimeout is how long Python may take to start.
const startTimeout = 30 * time.Second

func startPythonSession(ctx context.Context, o Options) (DebugBackend, DebugStep, []string, bool, error) {
	fail := func(err error) (DebugBackend, DebugStep, []string, bool, error) {
		return nil, DebugStep{}, nil, true, err
	}
	py, err := PythonFor(o.dir(), o.File)
	if err != nil {
		return fail(err)
	}
	type breakpoint struct {
		Line int    `json:"line"`
		Cond string `json:"cond,omitempty"`
	}
	bps := make(map[string][]breakpoint)
	for file, lines := range o.Breakpoints {
		for line, on := range lines {
			if on && line > 0 {
				bps[file] = append(bps[file], breakpoint{line, lookupBreakpointCond(file, line)})
			}
		}
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail(err)
	}
	defer listener.Close()
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return fail(err)
	}
	secret := fmt.Sprintf("%x", key)
	function := ""
	if strings.HasPrefix(o.Target, "test") {
		function = o.Target
	}

	setup, err := json.Marshal(map[string]any{
		"port": listener.Addr().(*net.TCPAddr).Port, "secret": secret, "target": o.File, "function": function,
		"breakpoints": bps, "args": o.Args, "root": o.dir(), "catch": o.Catch,
	})
	if err != nil {
		return fail(err)
	}
	cmd := exec.Command(py, "-u", "-c", pythonDriver)
	cmd.Dir = o.dir()
	cmd.Env = append(programEnv(o), "ENAMISI_PY_DEBUG_SETUP="+string(setup))
	p := &pythonBackend{cmd: cmd, output: &lockedBuffer{}, exited: make(chan struct{})}
	if o.TTY != nil {
		err = o.TTY.Start(cmd)
	} else {
		cmd.Stdout, cmd.Stderr = p.output, p.output
		platform.HideConsole(cmd)
		err = cmd.Start()
	}
	if err != nil {
		return fail(err)
	}
	go func() {
		_ = cmd.Wait()
		close(p.exited)
		listener.Close()
	}()
	defer context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })()

	_ = listener.(*net.TCPListener).SetDeadline(time.Now().Add(startTimeout))
	for p.conn == nil || p.pause == nil && runtime.GOOS == "windows" {
		conn, err := listener.Accept()
		if err != nil {
			p.Close()
			return fail(fmt.Errorf("python did not start: %s", strings.Join(append(p.output.lines(), err.Error()), "\n")))
		}
		sc := bufio.NewScanner(conn)
		sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
		switch {
		case !sc.Scan() || sc.Text() != secret:
			conn.Close()
		case p.conn == nil:
			p.conn, p.scanner = conn, sc
		default:
			p.pause = conn
		}
	}
	st, out, exited, err := p.waitForStop()
	if err != nil {
		p.Close()
		return fail(err)
	}
	return p, st, out, exited, nil
}

// next reads what the driver says next.
func (p *pythonBackend) next() (pyEvent, error) {
	var ev pyEvent
	if !p.scanner.Scan() {
		return ev, errors.New("python has ended")
	}
	return ev, json.Unmarshal(p.scanner.Bytes(), &ev)
}

// ask sends a request and returns the answer.
func (p *pythonBackend) ask(req map[string]any) (pyEvent, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return pyEvent{}, err
	}
	if _, err := p.conn.Write(append(b, '\n')); err != nil {
		return pyEvent{}, errors.New("python has ended")
	}
	ev, err := p.next()
	if err == nil && ev.Error != "" {
		err = errors.New(ev.Error)
	}
	return ev, err
}

func (p *pythonBackend) waitForStop() (DebugStep, []string, bool, error) {
	ev, err := p.next()
	return p.stopped(ev, err)
}

func (p *pythonBackend) stopped(ev pyEvent, err error) (DebugStep, []string, bool, error) {
	if err != nil {
		<-p.exited // killed, or it called os._exit
		return DebugStep{Note: "python: " + p.cmd.ProcessState.String()}, p.output.lines(), true, nil
	}
	if ev.Exited {
		<-p.exited
	}
	return ev.step(), p.output.lines(), ev.Exited, nil
}

func (p *pythonBackend) resume(cmd string) (DebugStep, []string, bool, error) {
	return p.stopped(p.ask(map[string]any{"cmd": cmd}))
}

func (p *pythonBackend) StepOver() (DebugStep, []string, bool, error) { return p.resume("next") }
func (p *pythonBackend) StepInto() (DebugStep, []string, bool, error) { return p.resume("step") }
func (p *pythonBackend) StepOut() (DebugStep, []string, bool, error)  { return p.resume("out") }
func (p *pythonBackend) Continue() (DebugStep, []string, bool, error) { return p.resume("continue") }

func (p *pythonBackend) SetBreakpoint(filePath string, line int, cond string) error {
	_, err := p.ask(map[string]any{"cmd": "set_break", "file": filePath, "line": line, "cond": cond})
	if err != nil && strings.Contains(err.Error(), "nothing runs at line") {
		return &NoCodeError{Line: line}
	}
	return err
}

func (p *pythonBackend) ClearBreakpoint(filePath string, line int) error {
	_, err := p.ask(map[string]any{"cmd": "clear_break", "file": filePath, "line": line})
	return err
}

func (p *pythonBackend) SetVariable(name, expr string, frameIdx int) error {
	_, err := p.ask(map[string]any{"cmd": "set_var", "name": name, "expr": expr, "frame": frameIdx})
	return err
}

// SwitchGoroutine shows another thread: where it is, and what it holds. Steps go on in the thread
// that stopped.
func (p *pythonBackend) SwitchGoroutine(id int) (DebugStep, error) {
	ev, err := p.ask(map[string]any{"cmd": "thread", "id": id})
	if err != nil {
		return DebugStep{}, err
	}
	return ev.step(), nil
}

// Open reads the parts of a value.
func (p *pythonBackend) Open(expr string, frameIdx int) ([]DebugVariable, error) {
	ev, err := p.ask(map[string]any{"cmd": "children", "expr": expr, "frame": frameIdx})
	if err != nil {
		return nil, err
	}
	var parts []DebugVariable
	for _, v := range ev.Vars {
		parts = append(parts, v.variable())
	}
	return parts, nil
}

// Catch makes the program stop where its own code raises an exception, or no longer.
func (p *pythonBackend) Catch(on bool) error {
	_, err := p.ask(map[string]any{"cmd": "catch", "on": on})
	return err
}

func (p *pythonBackend) SetWatchpoint(string) error {
	return errors.New("bdb has no watchpoints")
}

func (p *pythonBackend) Eval(expr string, frameIdx int) (string, string) {
	ev, err := p.ask(map[string]any{"cmd": "eval", "expr": expr, "frame": frameIdx})
	if err != nil {
		return "", ""
	}
	return ev.Value, ev.Type
}

func (p *pythonBackend) ExecConsole(rawCmd string, frameIdx int) ([]string, *DebugStep, bool, error) {
	cmd := strings.TrimSpace(rawCmd)
	run := map[string]func() (DebugStep, []string, bool, error){
		"n": p.StepOver, "next": p.StepOver,
		"s": p.StepInto, "step": p.StepInto,
		"r": p.StepOut, "return": p.StepOut, "finish": p.StepOut,
		"c": p.Continue, "cont": p.Continue, "continue": p.Continue,
	}[cmd]
	switch {
	case cmd == "":
		return nil, nil, false, nil
	case cmd == "q" || cmd == "quit" || cmd == "exit":
		p.Close()
		return []string{"The debugger was stopped."}, &DebugStep{Note: "python: stopped"}, true, nil
	case run != nil:
		st, _, exited, err := run()
		return []string{st.Note}, &st, exited, err
	}
	ev, err := p.ask(map[string]any{"cmd": "console", "line": cmd, "frame": frameIdx})
	if err != nil {
		return nil, nil, false, err
	}
	var lines []string
	if ev.Value != "" {
		lines = strings.Split(ev.Value, "\n")
	}
	st := ev.step()
	return lines, &st, false, nil
}

func (p *pythonBackend) Interrupt() error {
	if p.pause != nil {
		_, err := p.pause.Write([]byte{0})
		return err
	}
	return p.cmd.Process.Signal(os.Interrupt)
}

func (p *pythonBackend) Close() {
	if !p.closing.CompareAndSwap(false, true) {
		return
	}
	if p.conn != nil {
		_, _ = io.WriteString(p.conn, `{"cmd":"quit"}`+"\n")
	}
	_ = p.cmd.Process.Kill()
	<-p.exited
	for _, conn := range []net.Conn{p.conn, p.pause} {
		if conn != nil {
			conn.Close()
		}
	}
}
