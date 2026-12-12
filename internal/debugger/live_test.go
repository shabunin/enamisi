package debugger

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm-ide/internal/term"
)

// launch debugs a file of a new project on a terminal of its own.
func launch(t *testing.T, active, target string, stops []int, files map[string]string) (*DebugSession, *term.Session) {
	t.Helper()
	return launchIn(t, project(t, files), active, target, stops)
}

// project writes the files of a new project and returns its root.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// launchIn debugs a file of a project on a terminal of its own.
func launchIn(t *testing.T, root, active, target string, stops []int) (*DebugSession, *term.Session) {
	t.Helper()
	var err error
	o := Options{Root: root, File: filepath.Join(root, active), Target: target, Breakpoints: map[string]map[int]bool{}}
	for _, line := range stops {
		if o.Breakpoints[o.File] == nil {
			o.Breakpoints[o.File] = map[int]bool{}
		}
		o.Breakpoints[o.File][line] = true
	}
	var tty *term.Session
	if term.Supported() {
		tty, o.TTY, err = term.Open(term.Options{Cols: 80, Rows: 10, Scrollback: 100})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tty.Close)
	}
	s := Launch(context.Background(), o)
	t.Cleanup(s.Close)
	if s.Exited {
		t.Fatalf("not started: %+v", s.CurrentStep())
	}
	return s, tty
}

func missing(tool string) bool {
	_, err := resolveTool(tool)
	return err != nil
}

func at(t *testing.T, s *DebugSession, msg string, line int) {
	t.Helper()
	if st := s.CurrentStep(); s.Exited || s.Running || st.Line != line {
		t.Fatalf("%s: at line %d, want %d (exited %v)", msg, st.Line, line, s.Exited)
	}
}

func value(t *testing.T, s *DebugSession, expr, want string) {
	t.Helper()
	if got, _ := s.EvaluateWatch(expr); got != want {
		t.Errorf("%s = %q, want %q", expr, got, want)
	}
}

// shows waits for text in the terminal.
func shows(t *testing.T, tty *term.Session, text string) {
	t.Helper()
	for range 500 {
		if strings.Contains(strings.Join(tty.Text(false), "\n"), text) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %q in the terminal:\n%s", text, strings.Join(tty.Text(false), "\n"))
}

// waiting starts an action that has to wait, and returns how to wait for it.
func waiting(t *testing.T, s *DebugSession, act Action) (finish func() string) {
	t.Helper()
	wait, msg := s.Start(act, "", 0)
	if wait == nil {
		t.Fatal(msg)
	}
	ch := make(chan func() string, 1)
	go func() { ch <- wait() }()
	select {
	case <-ch:
		t.Fatal("the program did not run")
	case <-time.After(700 * time.Millisecond):
	}
	return func() string {
		t.Helper()
		select {
		case done := <-ch:
			return done()
		case <-time.After(20 * time.Second):
			t.Fatal("still waiting")
			return ""
		}
	}
}

// testSession goes through the life of a session. In each language the program asks for a number on
// its terminal, loops until the variable stop is set, and ends with exit status 3.
func testSession(t *testing.T, s *DebugSession, tty *term.Session, readLine int, stopVar, setStop string) {
	t.Helper()
	if st := s.CurrentStep(); st.Line == 0 || len(st.Frames) == 0 {
		t.Fatalf("no place to start: %+v", st)
	}
	at(t, s, s.RunToCursor(s.EntryFile, readLine), readLine)

	// The program waits for input in its terminal, and the IDE does not wait for it.
	finish := waiting(t, s, StepOver)
	if !s.Running || s.StepOver() != running {
		t.Error("the session is not running")
	}
	tty.Send("41\r")
	at(t, s, finish(), readLine+1)

	// Pause a program that loops, change a variable, and let it end.
	finish = waiting(t, s, Continue)
	if msg := s.Interrupt(); msg != "Pausing…" {
		t.Fatal(msg)
	}
	msg := finish()
	if st := s.CurrentStep(); s.Exited {
		t.Fatalf("%s: %+v", msg, st)
	}
	if msg := s.SetVariable(stopVar, setStop); strings.Contains(msg, "failed") {
		t.Fatal(msg)
	}
	msg = s.Continue()
	if !s.Exited || !strings.Contains(msg, "3") {
		t.Errorf("at the end: %s", msg)
	}
	if st := s.CurrentStep(); len(st.Frames) != 0 || st.Line != 0 {
		t.Errorf("a program that has ended is at %+v", st)
	}
	shows(t, tty, "got 41")
}

// testClose closes a session while its program runs.
func testClose(t *testing.T, s *DebugSession) {
	t.Helper()
	finish := waiting(t, s, Continue)
	start := time.Now()
	s.Close()
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("closing took %v", d)
	}
	finish()
}

// noneLeft checks that no process of a program is left.
func noneLeft(t *testing.T, name string) {
	t.Helper()
	for range 100 {
		if out, _ := exec.Command("pgrep", "-f", name).Output(); len(out) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	out, _ := exec.Command("pgrep", "-af", name).Output()
	t.Errorf("still running: %s", out)
}

func TestPython(t *testing.T) {
	if missing("python3") || !term.Supported() {
		t.Skip()
	}
	files := map[string]string{"a.py": `import helper, sys
n = 1
n = helper.ask("number? ")
print("got", n)
stop = False
while not stop:
    n += 1
sys.exit(3)
`, "helper.py": "def ask(q):\n    return int(input(q))\n"}
	s, tty := launch(t, "a.py", "", nil, files)
	at(t, s, "start", 1)
	value(t, s, "1 + 1", "2")
	testSession(t, s, tty, 3, "stop", "True")

	s, tty = launch(t, "a.py", "", []int{4}, files)
	finish := waiting(t, s, Continue)
	tty.Send("7\r")
	at(t, s, finish(), 4)
	value(t, s, "n", "7")
	if msg := s.AddWatchpoint("n"); !strings.Contains(msg, "compared at each stop") {
		t.Error(msg)
	}
	if msg := s.RunConsoleCommand("p n + 1"); !strings.Contains(msg, "8") {
		t.Error(msg)
	}
	if s.RunConsoleCommand("nonsense"); s.Exited {
		t.Error("a wrong command ended the session")
	}
	testClose(t, s)

	// An exception stops where it was raised.
	s, _ = launch(t, "b.py", "", nil, map[string]string{"b.py": "def f(x):\n    y = 2\n    return x / (y - 2)\n\nf(5)\n"})
	msg := s.Continue()
	at(t, s, msg, 3)
	if !strings.Contains(msg, "ZeroDivisionError") {
		t.Error(msg)
	}
	value(t, s, "x", "5")
	if msg = s.Continue(); !s.Exited || !strings.Contains(msg, "ZeroDivisionError") {
		t.Error(msg)
	}

	// Stop in a test function.
	s, _ = launch(t, "test_x.py", "test_b", nil, map[string]string{"test_x.py": "def test_a():\n    assert 0\n\ndef test_b():\n    n = 5\n    assert n == 5\n"})
	at(t, s, "test", 5)
	if msg = s.Continue(); !s.Exited {
		t.Error(msg)
	}
}

func TestGDB(t *testing.T) {
	if missing("gdb") || missing("cc") || !term.Supported() {
		t.Skip()
	}
	files := map[string]string{"a.c": `#include <stdio.h>
#include "b.h"

volatile int stop = 0;

int main(void) {
	int n = 1;
	scanf("%d", &n);
	printf("got %d\n", n);
	fflush(stdout);
	while (!stop)
		n = twice(n);
	return 3;
}
`, "b.h": "int twice(int);\n", "b.c": "#include \"b.h\"\nint twice(int x) { return 2 * x; }\n"}
	s, tty := launch(t, "a.c", "", nil, files)
	at(t, s, "start", 7)
	testSession(t, s, tty, 8, "stop", "1")

	s, tty = launch(t, "a.c", "", []int{9}, files)
	tty.Send("5\r")
	at(t, s, s.Continue(), 9)
	if len(s.CurrentStep().Goroutines) != 1 {
		t.Errorf("threads: %+v", s.CurrentStep().Goroutines)
	}
	if s.RunConsoleCommand("nonsense"); s.Exited {
		t.Error("a wrong command ended the session")
	}
	if msg := s.AddWatchpoint("n"); !strings.Contains(msg, "Will stop") {
		t.Error(msg)
	}
	if msg := s.Continue(); s.Exited || !strings.Contains(msg, "n: 5 -> 10") {
		t.Errorf("watchpoint: %s", msg)
	}
	s.RunConsoleCommand("delete")
	bin := s.backend.(*gdbBackend).binFile
	testClose(t, s)
	noneLeft(t, "^"+bin)

	s, _ = launch(t, "c.c", "", nil, map[string]string{"c.c": "int main(void) {\n\tint *p = 0;\n\treturn *p;\n}\n"})
	if msg := s.Continue(); s.Exited || !strings.Contains(msg, "SIGSEGV") || s.CurrentStep().Line != 3 {
		t.Errorf("crash: %s", msg)
	}
}

func TestGDBAssembly(t *testing.T) {
	if missing("gdb") || missing("as") || runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip()
	}
	s, _ := launch(t, "a.s", "_start", nil, map[string]string{"a.s": ".globl _start\n.text\n_start:\n\tmov $7, %rbx\n\tmov $60, %rax\n\txor %rdi, %rdi\n\tsyscall\n"})
	at(t, s, "start", 4)
	at(t, s, s.StepOver(), 5)
	found := false
	for _, v := range s.ActiveFrame().Vars {
		found = found || v.Name == "rbx" && v.Value == "0x7"
	}
	if !found {
		t.Errorf("registers: %+v", s.ActiveFrame().Vars)
	}
	if msg := s.Continue(); !s.Exited {
		t.Error(msg)
	}
}

func TestDelve(t *testing.T) {
	if missing("dlv") || missing("go") || !term.Supported() {
		t.Skip()
	}
	files := map[string]string{"go.mod": "module demo\ngo 1.21\n", "main.go": `package main

import (
	"fmt"
	"os"
)

var stop = false

func main() {
	n := 1
	fmt.Scan(&n)
	fmt.Println("got", n)
	for !stop {
		n = twice(n)
	}
	os.Exit(3)
}

func twice(x int) int { return 2 * x }
`}
	s, tty := launch(t, "main.go", "main", nil, files)
	testSession(t, s, tty, 12, "main.stop", "true")

	s, tty = launch(t, "main.go", "main", []int{13}, files)
	tty.Send("5\r")
	at(t, s, s.Continue(), 13)
	value(t, s, "n", strconv.Itoa(5))
	states := make(map[string]bool)
	for _, g := range s.CurrentStep().Goroutines {
		states[g.State] = true
	}
	if !states["waiting"] || states["goroutine"] {
		t.Errorf("goroutine states: %v", states)
	}
	if msg := s.AddWatchpoint("n"); !strings.Contains(msg, "Will stop") {
		t.Error(msg)
	}
	if msg := s.Continue(); s.Exited || !strings.Contains(msg, "n: 5 -> 10") {
		t.Errorf("watchpoint: %s", msg)
	}
	s.RunConsoleCommand("clearall")
	bin := s.backend.(*dlvBackend).binFile
	testClose(t, s)
	noneLeft(t, "^"+bin)
}

// TestConditions stops in a loop only when the condition of the breakpoint holds.
func TestConditions(t *testing.T) {
	if !term.Supported() {
		t.Skip()
	}
	for _, c := range []struct {
		tool, file, target string
		line               int
		files              map[string]string
	}{
		{"python3", "a.py", "", 3, map[string]string{"a.py": "total = 0\nfor i in range(10):\n    total += i\nprint(total)\n"}},
		{"gdb", "a.c", "", 5, map[string]string{"a.c": "#include <stdio.h>\nint main(void) {\n\tint total = 0;\n\tfor (int i = 0; i < 10; i++)\n\t\ttotal += i;\n\tprintf(\"%d\\n\", total);\n\treturn 0;\n}\n"}},
		{"dlv", "main.go", "main", 8, map[string]string{"go.mod": "module demo\ngo 1.21\n", "main.go": "package main\n\nimport \"fmt\"\n\nfunc main() {\n\ttotal := 0\n\tfor i := 0; i < 10; i++ {\n\t\ttotal += i\n\t}\n\tfmt.Println(total)\n}\n"}},
	} {
		t.Run(c.tool, func(t *testing.T) {
			if missing(c.tool) || c.tool == "gdb" && missing("cc") || c.tool == "dlv" && missing("go") {
				t.Skip()
			}
			s, _ := launch(t, c.file, c.target, nil, c.files)
			file := filepath.Join(filepath.Dir(s.EntryFile), c.file)
			if err := s.SyncBreakpoint(file, c.line, true, "i == 7"); err != nil {
				t.Fatal(err)
			}
			at(t, s, s.Continue(), c.line)
			value(t, s, "i", "7")
			value(t, s, "total", "21")
			// The condition can be changed while the program is stopped.
			if err := s.SyncBreakpoint(file, c.line, true, "total > 30"); err != nil {
				t.Fatal(err)
			}
			// One that makes no sense is refused, and the breakpoint stays as it was.
			if err := s.SyncBreakpoint(file, c.line, true, "i =="); err == nil {
				t.Error("a condition that makes no sense was taken")
			}
			if got := lookupBreakpointCond(file, c.line); got != "total > 30" || !s.Breakpoints[file][c.line] {
				t.Errorf("after a refused condition: %q, set %v", got, s.Breakpoints[file][c.line])
			}
			at(t, s, s.Continue(), c.line)
			value(t, s, "i", "9")
			if msg := s.Continue(); !s.Exited {
				t.Errorf("did not run to the end: %s", msg)
			}
			SetBreakpointCond(file, c.line, "")

			// One that was set before the program ran is checked when it starts: the program stops
			// there each time rather than never, and says why.
			root := project(t, c.files)
			file = filepath.Join(root, c.file)
			SetBreakpointCond(file, c.line, "i ==")
			defer SetBreakpointCond(file, c.line, "")
			s, _ = launchIn(t, root, c.file, c.target, []int{c.line})
			if log := strings.Join(s.ConsoleLog, "\n"); !strings.Contains(log, "Condition `i ==` of "+c.file) || !strings.Contains(log, "is refused") {
				t.Errorf("a refused condition is not told of: %s", log)
			}
			at(t, s, s.Continue(), c.line)
			value(t, s, "i", "0")
		})
	}
}
