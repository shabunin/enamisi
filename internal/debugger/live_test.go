package debugger

import (
	"context"
	"fmt"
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

// TestGDBShowsVariables checks what a stop in C shows: the variables of each frame with their types,
// and where each thread is.
func TestGDBShowsVariables(t *testing.T) {
	if missing("gdb") || missing("cc") {
		t.Skip()
	}
	src := `#include <pthread.h>
struct node {
	int val;
	struct node *next;
};

static int deep(int n, const char *why) {
	int here = n * 2;
	if (n == 0)
		return here;
	return deep(n - 1, why) + 1;
}

static void *work(void *arg) {
	int got = *(int *)arg;
	return (void *)(long)deep(got, "{thread}");
}

int main(void) {
	struct node last = {2, 0}, first = {1, &last};
	int n = 3;
	pthread_t t;
	pthread_create(&t, 0, work, &n);
	pthread_join(t, 0);
	return first.val;
}
`
	s, _ := launch(t, "a.c", "", []int{10}, map[string]string{"a.c": src})
	at(t, s, s.Continue(), 10)
	st := s.CurrentStep()
	vars := func(frame int) string {
		var all []string
		for _, v := range st.Frames[frame].Vars {
			all = append(all, v.Scope+" "+v.Type+" "+v.Name+" = "+v.Value)
		}
		return strings.Join(all, "; ")
	}
	if got, want := vars(0), `arg int n = 0; arg const char * why = `; !strings.HasPrefix(got, want) || !strings.HasSuffix(got, `"{thread}"; local int here = 0`) {
		t.Errorf("the innermost frame: %s", got)
	}
	if got := vars(3); !strings.Contains(got, "arg int n = 3;") || !strings.HasSuffix(got, "local int here = 6") {
		t.Errorf("its caller's caller's caller: %s", got)
	}
	if got := vars(4); !strings.HasPrefix(got, "arg void * arg = 0x") || !strings.HasSuffix(got, "local int got = 3") {
		t.Errorf("the thread's function: %s", got)
	}
	var threads []string
	for _, g := range st.Goroutines {
		threads = append(threads, fmt.Sprintf("%v %s %s:%d", g.Current, g.FuncName, filepath.Base(g.FilePath), g.Line))
	}
	if got := strings.Join(threads, "; "); len(threads) != 2 || !strings.Contains(got, "true deep a.c:10") {
		t.Errorf("threads: %s", got)
	}

	s, _ = launch(t, "a.c", "", []int{24}, map[string]string{"a.c": src})
	at(t, s, s.Continue(), 24)
	st = s.CurrentStep()
	if got := vars(0); !strings.Contains(got, "local struct node last = {val = 2, next = 0x0}; local struct node first = {val = 1, next = 0x") {
		t.Errorf("structs: %s", got)
	}
}

// TestDelveShowsValues checks how values of Go are shown, and what is said of those that are not
// read whole.
func TestDelveShowsValues(t *testing.T) {
	if missing("dlv") || missing("go") {
		t.Skip()
	}
	src := `package main

import "strings"

type node struct {
	val  int
	next *node
}

func main() {
	list := &node{1, &node{2, nil}}
	var none *node
	big := make([]int, 100)
	long := strings.Repeat("x", 300)
	ages := map[string]int{"ann": 30}
	byID := map[int]*node{7: list}
	var empty []string
	// nothing runs on this line
	println(list, none, len(big), len(long), len(ages), len(byID), len(empty))
}
`
	s, _ := launch(t, "main.go", "", []int{19}, map[string]string{"main.go": src, "go.mod": "module probe\n\ngo 1.22\n"})
	at(t, s, s.Continue(), 19)
	shown := map[string]DebugVariable{}
	for _, v := range s.ActiveFrame().Vars {
		shown[v.Name] = v
	}
	for name, want := range map[string]string{
		"none":  "nil",
		"big":   "len 100 {[0]: 0, [1]: 0, [2]: 0, [3]: 0, ...}",
		"long":  strings.Repeat("x", 256) + "… (44 bytes more)",
		"ages":  `len 1 {["ann"]: 30}`,
		"empty": "len 0 {}",
	} {
		if got := shown[name].Value; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if v := shown["list"]; !strings.HasPrefix(v.Value, "0x") || len(v.Children) != 1 || v.Children[0].Name != "*list" || v.Children[0].Value != "{val: 1, next: "+v.Children[0].Children[1].Value+"}" {
		t.Errorf("list: %+v", v)
	}
	if ch := shown["big"].Children; len(ch) != 65 || ch[64].Name != "…" || ch[64].Value != "36 more, not read" {
		t.Errorf("big: %d children, the last %+v", len(ch), ch[len(ch)-1])
	}
	if ch := shown["byID"].Children; len(ch) != 1 || ch[0].Name != "[7]" || len(ch[0].Children) != 1 {
		t.Errorf("byID: %+v", ch)
	}
	value(t, s, "big[99]", "0")
	if got, typ := s.EvaluateWatch("nothing"); typ != "error" || !strings.Contains(got, "could not find symbol") {
		t.Errorf("a name that is not there: %q (%s)", got, typ)
	}
	if err := s.SyncBreakpoint(s.EntryFile, 18, true, ""); err == nil || !strings.Contains(err.Error(), "main.go:18") {
		t.Errorf("a breakpoint where nothing runs: %v", err)
	}
}

// TestDelveShowsWhereAProgramDied checks that a panic stops in the program's own code and tells
// what it said.
func TestDelveShowsWhereAProgramDied(t *testing.T) {
	if missing("dlv") || missing("go") {
		t.Skip()
	}
	src := `package main

type node struct{ val int }

func read(n *node) int {
	return n.val
}

func main() {
	println(read(nil))
}
`
	s, _ := launch(t, "main.go", "", nil, map[string]string{"main.go": src, "go.mod": "module probe\n\ngo 1.22\n"})
	msg := s.Continue()
	at(t, s, msg, 6)
	if want := "dlv: panic: runtime error: invalid memory address or nil pointer dereference, at main.read (main.go:6)"; !strings.HasSuffix(msg, want) {
		t.Errorf("%q, want %q", msg, want)
	}
	if fr := s.ActiveFrame(); fr.FuncName != "main.read" || fr.Vars[0].Name != "n" || fr.Vars[0].Value != "nil" || len(fr.Vars[0].Children) != 0 {
		t.Errorf("the frame shown: %+v", fr)
	}
	value(t, s, "n", "nil")
	if s.MoveStackFrame(1); s.ActiveFrame().FuncName != "main.main" {
		t.Errorf("its caller: %+v", s.ActiveFrame())
	}
	if s.ReverseStep(); s.SelectedFrame != 0 {
		t.Errorf("frame %d of the stop before", s.SelectedFrame)
	}
	if s.Continue(); s.ActiveFrame().FuncName != "main.read" {
		t.Errorf("back at the panic: %+v", s.ActiveFrame())
	}
	if msg := s.Continue(); !s.Exited || !strings.Contains(msg, "exited (code 2)") {
		t.Errorf("after it: %s", msg)
	}
}
