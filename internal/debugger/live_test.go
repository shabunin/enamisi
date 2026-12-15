package debugger

import (
	"bytes"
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

	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/term"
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
		tty, err = term.Open(term.Options{Cols: 80, Rows: 10, Scrollback: 100})
		if err != nil {
			t.Fatal(err)
		}
		o.TTY = tty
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

// withThreads makes a C program that uses <pthread.h> one that Microsoft's C library will do for, which
// has none: it gets as much of it as the tests need.
func withThreads(src string) map[string]string {
	if runtime.GOOS != "windows" {
		return map[string]string{"a.c": src}
	}
	return map[string]string{"a.c": strings.Replace(src, "<pthread.h>", `"threads.h"`, 1), "threads.h": `#ifndef _MSC_VER
#include <pthread.h>
#else
#include <windows.h>
typedef HANDLE pthread_t;
static void *(*to_run)(void *);
static DWORD WINAPI start(void *arg) { to_run(arg); return 0; }
static int pthread_create(pthread_t *t, void *attr, void *(*run)(void *), void *arg) {
	to_run = run;
	return !(*t = CreateThread(0, 0, start, arg, 0, 0));
}
static int pthread_join(pthread_t t, void **result) { return WaitForSingleObject(t, INFINITE) != 0; }
#endif
`}
}

// noneLeft checks that no process of a program is left.
func noneLeft(t *testing.T, bin string) {
	t.Helper()
	left := ""
	for range 100 {
		if left = processesOf(bin); left == "" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("still running: %s", left)
}

// processesOf lists the processes of a program.
func processesOf(bin string) string {
	if runtime.GOOS == "windows" {
		out, _ := exec.Command("tasklist", "/FO", "CSV", "/NH", "/FI", "IMAGENAME eq "+filepath.Base(bin)).Output()
		if !strings.Contains(string(out), filepath.Base(bin)) {
			return ""
		}
		return string(out)
	}
	out, _ := exec.Command("pgrep", "-af", "^"+bin).Output()
	return string(out)
}

// delveWatches tells whether Delve stops a program where a variable changes. On Windows it cannot,
// and the variable is compared at each stop.
const delveWatches = runtime.GOOS != "windows"

// watchWithDelve has a variable watched.
func watchWithDelve(t *testing.T, s *DebugSession, name string) {
	t.Helper()
	want := "compared at each stop"
	if delveWatches {
		want = "Will stop"
	}
	if msg := s.AddWatchpoint(name); !strings.Contains(msg, want) {
		t.Fatal(msg)
	}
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
	noneLeft(t, bin)

	s, _ = launch(t, "c.c", "", nil, map[string]string{"c.c": "int main(void) {\n\tint *p = 0;\n\treturn *p;\n}\n"})
	if msg := s.Continue(); s.Exited || !strings.Contains(msg, "SIGSEGV") || s.CurrentStep().Line != 3 {
		t.Errorf("crash: %s", msg)
	}
}

// gdb refuses to step out of the outermost function. The step that tells so had neither stack
// nor variables, though the program had not moved, and named the command in colour codes.
func TestGDBThatRefusesAStep(t *testing.T) {
	if missing("gdb") || missing("cc") || !term.Supported() {
		t.Skip()
	}
	files := map[string]string{"a.c": "int main(void) {\n\tint n = 4;\n\tn = n * 2;\n\treturn n;\n}\n"}
	s, _ := launch(t, "a.c", "", []int{3}, files)
	at(t, s, s.Continue(), 3)
	msg := s.StepOut()
	at(t, s, msg, 3)
	if note := s.CurrentStep().Note; !strings.Contains(note, `"finish" not meaningful in the outermost frame`) {
		t.Errorf("the note is %q", note)
	}
	has(t, s, map[string]string{"n": "4"})
	at(t, s, s.StepOver(), 4)
	value(t, s, "n", "8")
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
	watchWithDelve(t, s, "n")
	change := s.Continue
	if !delveWatches { // the change is seen where the program stops after it
		at(t, s, s.StepOver(), 14)
		at(t, s, s.StepOver(), 15)
		change = s.StepOver
	}
	if msg := change(); s.Exited || !strings.Contains(msg, "n: 5 -> 10") {
		t.Errorf("watchpoint: %s", msg)
	}
	s.RunConsoleCommand("clearall")
	bin := s.backend.(*dlvBackend).binFile
	testClose(t, s)
	noneLeft(t, bin)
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
	s, _ := launch(t, "a.c", "", []int{10}, withThreads(src))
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
	// Windows may have started more of them, to load the program.
	if got := strings.Join(threads, "; "); len(threads) < 2 || len(threads) > 2 && runtime.GOOS != "windows" || !strings.Contains(got, "true deep a.c:10") {
		t.Errorf("threads: %s", got)
	}

	s, _ = launch(t, "a.c", "", []int{24}, withThreads(src))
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
	if err := s.SyncBreakpoint(s.EntryFile, 18, true, ""); err == nil || err.Error() != "nothing runs at line 18" {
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

// launchWith debugs a file of a new project as the options say.
func launchWith(t *testing.T, files map[string]string, active string, stops []int, set func(*Options)) *DebugSession {
	t.Helper()
	root := project(t, files)
	o := Options{Root: root, File: filepath.Join(root, active), Breakpoints: map[string]map[int]bool{}}
	for _, line := range stops {
		if o.Breakpoints[o.File] == nil {
			o.Breakpoints[o.File] = map[int]bool{}
		}
		o.Breakpoints[o.File][line] = true
	}
	if set != nil {
		set(&o)
	}
	s := Launch(context.Background(), o)
	t.Cleanup(s.Close)
	if s.Exited {
		t.Fatalf("not started: %+v", s.CurrentStep())
	}
	return s
}

// tree lists the variables of the frame that is shown as its tree shows them, a row for each:
// its path, and what it is.
// A result without a name is no variable of the program. Delve lists it with the arguments,
// holding whatever was in memory: "~r0 = 515" was shown in a function that had not returned.
func TestDelveLeavesOutResultsWithoutNames(t *testing.T) {
	if missing("dlv") || missing("go") || !term.Supported() {
		t.Skip()
	}
	files := map[string]string{"go.mod": "module demo\ngo 1.21\n", "main.go": `package main

import "fmt"

func twice(x int) int {
	y := 2 * x
	return y
}

func named(x int) (n int) {
	n = x + 1
	return
}

func main() {
	fmt.Println(twice(4), named(4))
}
`}
	s, _ := launch(t, "main.go", "main", []int{7, 12}, files)
	at(t, s, s.Continue(), 7)
	has(t, s, map[string]string{"x": "4", "y": "8"})
	for path := range tree(s) {
		if strings.HasPrefix(path, "~") {
			t.Errorf("%s is shown as a variable", path)
		}
	}
	at(t, s, s.Continue(), 12)
	has(t, s, map[string]string{"x": "4", "n": "5"})
}

func tree(s *DebugSession) map[string]string {
	shown := map[string]string{}
	for _, r := range s.FlattenFrameVarTree(s.ActiveFrame()) {
		shown[r.Path] = r.Value
	}
	return shown
}

// has checks rows of the tree of variables.
func has(t *testing.T, s *DebugSession, want map[string]string) {
	t.Helper()
	shown := tree(s)
	for path, value := range want {
		if got, ok := shown[path]; !ok || got != value {
			t.Errorf("%s = %q (shown: %v), want %q", path, got, ok, value)
		}
	}
	if t.Failed() {
		t.Logf("the tree: %v", shown)
	}
}

func TestProgramsHaveTheirArguments(t *testing.T) {
	with := func(o *Options) { o.Args, o.Env = []string{"one", "two words"}, []string{"CHARM_SAYS=hello there"} }
	if !missing("dlv") && !missing("go") {
		src := "package main\n\nimport \"os\"\n\nfunc main() {\n\targs, says := os.Args[1:], os.Getenv(\"CHARM_SAYS\")\n\tprintln(len(args), says)\n}\n"
		s := launchWith(t, map[string]string{"main.go": src, "go.mod": "module probe\n\ngo 1.22\n"}, "main.go", []int{7}, with)
		at(t, s, s.Continue(), 7)
		value(t, s, "args[1]", "two words")
		value(t, s, "says", "hello there")
	}
	if !missing("gdb") && !missing("cc") {
		src := "#include <stdlib.h>\nint main(int argc, char **argv) {\n\tconst char *says = getenv(\"CHARM_SAYS\");\n\treturn argc + (says != 0);\n}\n"
		s := launchWith(t, map[string]string{"a.c": src}, "a.c", []int{4}, with)
		at(t, s, s.Continue(), 4)
		value(t, s, "argc", "3")
		if got, _ := s.EvaluateWatch("argv[2]"); !strings.HasSuffix(got, `"two words"`) {
			t.Errorf("argv[2] = %s", got)
		}
		if got, _ := s.EvaluateWatch("says"); !strings.HasSuffix(got, `"hello there"`) {
			t.Errorf("says = %s", got)
		}
	}
	if !missing("python3") {
		src := "import os\nimport sys\nargs, says = sys.argv[1:], os.environ.get('CHARM_SAYS')\nprint(args, says)\n"
		s := launchWith(t, map[string]string{"a.py": src}, "a.py", []int{4}, with)
		at(t, s, s.Continue(), 4)
		value(t, s, "args", "['one', 'two words']")
		value(t, s, "says", "'hello there'")
	}
}

func TestPythonShowsWhatValuesHold(t *testing.T) {
	if missing("python3") {
		t.Skip()
	}
	src := `import threading


class Point:
    def __init__(self, x, y):
        self.x = x
        self.y = y


limit = 7
names = {"ann": Point(1, 2)}


def add(a, b):
    total = a + b + limit
    return total


def work():
    got = add(1, 2)
    print("in a thread", got)


def failing():
    try:
        return {}["missing"]
    except KeyError:
        return None


def main():
    p = Point(3, [4, 5])
    big = list(range(1000))
    # nothing runs on this line
    print(p, len(big), add(2, 3))
    t = threading.Thread(target=work, name="worker")
    t.start()
    t.join()
    failing()
    print("done")


main()
`
	s := launchWith(t, map[string]string{"a.py": src}, "a.py", []int{35}, nil)
	at(t, s, s.Continue(), 35)
	// An object and a long list are closed, and say what they are; opened, they show what they hold.
	has(t, s, map[string]string{"p": tree(s)["p"], "big": "len 1000 " + tree(s)["big"][len("len 1000 "):]})
	if got := tree(s)["p"]; !strings.Contains(got, "Point object") {
		t.Errorf("p = %s", got)
	}
	if _, open := tree(s)["p.x"]; open {
		t.Error("p is open before it is asked for")
	}
	s.ToggleVarExpand("p")
	has(t, s, map[string]string{"p.x": "3", "p.y": "[4, 5]"})
	s.ToggleVarExpand("p.y")
	has(t, s, map[string]string{"p.y.[1]": "5"})
	s.ToggleVarExpand("big")
	has(t, s, map[string]string{"big.[99]": "99", "big.…": "more, not read"})
	for _, r := range s.FlattenFrameVarTree(s.ActiveFrame()) {
		if r.Path == "p.y.[1]" && r.Expr != "((p).y)[1]" {
			t.Errorf("the expression of p.y[1] is %q", r.Expr)
		}
	}
	value(t, s, "((p).y)[1]", "5")

	// Where nothing runs, no breakpoint.
	if err := s.SyncBreakpoint(s.EntryFile, 34, true, ""); err == nil || !strings.Contains(err.Error(), "nothing runs at line 34") {
		t.Errorf("a breakpoint on a comment: %v", err)
	}

	// A function shows the names of the module that it uses, and says what it returned.
	_ = s.SyncBreakpoint(s.EntryFile, 16, true, "")
	at(t, s, s.Continue(), 16)
	has(t, s, map[string]string{"a": "2", "total": "12", "limit": "7"})
	if _, shown := tree(s)["names"]; shown {
		t.Error("a function shows a name of the module that it does not use")
	}
	if msg := s.StepOut(); !strings.Contains(msg, "add returned 12") {
		t.Errorf("after the step out: %s", msg)
	}

	// A breakpoint stops a thread too, which is then the one that steps are taken in.
	at(t, s, s.Continue(), 16)
	st := s.CurrentStep()
	var threads []string
	worker := 0
	for _, g := range st.Goroutines {
		threads = append(threads, fmt.Sprintf("%s %v %s:%d", g.State, g.Current, g.FuncName, g.Line))
		if g.State == "MainThread" {
			worker = -g.ID
		}
	}
	if got := strings.Join(threads, "; "); len(threads) != 2 || !strings.Contains(got, "worker true add:16") || !strings.Contains(got, "MainThread false main:") {
		t.Fatalf("threads: %s", got)
	}
	at(t, s, s.StepOut(), 21)
	if fr := s.ActiveFrame(); fr.FuncName != "work" {
		t.Errorf("after a step out in the thread: in %s", fr.FuncName)
	}
	// The other thread can be looked at.
	if msg := s.SwitchGoroutine(-worker); s.ActiveFrame().FuncName == "work" || !strings.Contains(msg, "MainThread") {
		t.Errorf("the main thread: %s, in %s", msg, s.ActiveFrame().FuncName)
	}
	has(t, s, map[string]string{"p": tree(s)["p"]})

	// With catching on, it stops where its own code raises an exception that is caught later.
	if msg := s.SetCatch(true); !strings.HasPrefix(msg, "Stops where") {
		t.Error(msg)
	}
	_ = s.SyncBreakpoint(s.EntryFile, 16, false, "")
	msg := s.Continue()
	at(t, s, msg, 26)
	if !strings.Contains(msg, "KeyError raised: 'missing'") {
		t.Error(msg)
	}
	_ = s.SetCatch(false)
	if msg := s.Continue(); !s.Exited || !strings.Contains(msg, "ended normally") {
		t.Errorf("the end: %s", msg)
	}
}

func TestGDBOpensPointersAndFrames(t *testing.T) {
	if missing("gdb") || missing("cc") {
		t.Skip()
	}
	src := `struct node {
	int val;
	struct node *next;
};

static int deep(int n, struct node *list) {
	int here = n * 2;
	if (n == 0)
		return here + list->val;
	return deep(n - 1, list) + 1;
}

static int add(int a, int b) {
	int total = a + b;
	return total;
}

int main(void) {
	struct node last = {3, 0}, mid = {2, &last}, first = {1, &mid};
	struct node *list = &first;
	int n = add(2, 3);
	// nothing runs on this line
	n += deep(20, list);
	return n;
}
`
	s := launchWith(t, map[string]string{"a.c": src}, "a.c", []int{15}, nil)
	at(t, s, s.Continue(), 15)
	if msg := s.StepOut(); !strings.Contains(msg, "add returned 5") {
		t.Errorf("after the step out: %s", msg)
	}
	at(t, s, s.StepOver(), 23)

	// What a pointer points to is read when it is opened, and so on down the list.
	if _, open := tree(s)["list.*list"]; open {
		t.Error("the pointer is open before it is asked for")
	}
	s.ToggleVarExpand("list")
	has(t, s, map[string]string{"list.*list.val": "1"})
	s.ToggleVarExpand("list.*list.next")
	has(t, s, map[string]string{"list.*list.next.*next.val": "2"})
	s.ToggleVarExpand("list.*list.next.*next.next")
	has(t, s, map[string]string{"list.*list.next.*next.next.*next.val": "3", "list.*list.next.*next.next.*next.next": "0x0"})
	for _, r := range s.FlattenFrameVarTree(s.ActiveFrame()) {
		if r.Path == "list.*list.next.*next.val" {
			if got, _ := s.EvaluateWatch(r.Expr); got != "2" {
				t.Errorf("%s = %s", r.Expr, got)
			}
		}
	}

	if err := s.SyncBreakpoint(s.EntryFile, 22, true, ""); err == nil || !strings.Contains(err.Error(), "nothing runs at line 22; the next line that does is 23") {
		t.Errorf("a breakpoint on a comment: %v", err)
	}

	// A deep stack is listed whole, and a frame far out shows its variables when it is looked at.
	_ = s.SyncBreakpoint(s.EntryFile, 9, true, "")
	at(t, s, s.Continue(), 9)
	st := s.CurrentStep()
	if len(st.Frames) != 22 || st.Frames[21].FuncName != "main" {
		t.Fatalf("%d frames, the outermost %s", len(st.Frames), st.Frames[len(st.Frames)-1].FuncName)
	}
	if !st.Frames[15].Unread || len(st.Frames[15].Vars) != 0 {
		t.Errorf("frame 15 was read at once: %+v", st.Frames[15])
	}
	s.SelectFrame(15)
	has(t, s, map[string]string{"n": "15", "here": "30"})
	value(t, s, "n", "15")

	// A watchpoint can be taken back.
	s.SelectFrame(0)
	_ = s.SyncBreakpoint(s.EntryFile, 9, false, "")
	_ = s.SyncBreakpoint(s.EntryFile, 24, true, "")
	if msg := s.AddWatchpoint("here"); !strings.Contains(msg, "Will stop") {
		t.Fatal(msg)
	}
	if msg := s.RemoveWatch("here"); !strings.Contains(msg, "no longer stops") || len(s.Watches) != 0 {
		t.Errorf("%s; watches %v", msg, s.Watches)
	}
	at(t, s, s.Continue(), 24)
}

// TestBreakpointsThatTell checks a breakpoint with a message: it says it each time, and the
// program goes on.
func TestBreakpointsThatTell(t *testing.T) {
	if missing("python3") {
		t.Skip()
	}
	src := "total = 0\nfor i in range(4):\n    total += i\nprint(total)\n"
	s := launchWith(t, map[string]string{"a.py": src}, "a.py", []int{3, 4}, func(o *Options) {
		o.Logs = map[string]map[int]string{o.File: {3: "i is {i}, total {total + 100}, {nothing}"}}
	})
	at(t, s, s.Continue(), 4)
	var said []string
	for _, ln := range s.ConsoleLog {
		if strings.HasPrefix(ln, "a.py:3: ") {
			said = append(said, strings.TrimPrefix(ln, "a.py:3: "))
		}
	}
	if got := strings.Join(said, " | "); len(said) != 4 || !strings.HasPrefix(got, "i is 0, total 100, err: name 'nothing' is not defined | i is 1, total 100,") {
		t.Errorf("said: %s", got)
	}

	// Told while the program runs, if someone listens; and a message taken away stops it again.
	s = launchWith(t, map[string]string{"a.py": src}, "a.py", []int{3}, func(o *Options) {
		o.Logs = map[string]map[int]string{o.File: {3: "{i}"}}
	})
	heard := make(chan string, 8)
	s.Tell = func() { heard <- s.Told() } // as the one that the session belongs to would, later
	if msg := s.Continue(); !s.Exited {
		t.Fatal(msg)
	}
	if len(heard) != 4 || <-heard != "a.py:3: 0" {
		t.Errorf("heard %d", len(heard))
	}
	s = launchWith(t, map[string]string{"a.py": src}, "a.py", []int{3}, func(o *Options) {
		o.Logs = map[string]map[int]string{o.File: {3: "{i}"}}
	})
	s.SetLogpoint(s.EntryFile, 3, "")
	at(t, s, s.Continue(), 3)
}

// started starts a program that counts until it is killed, and returns its process.
func started(t *testing.T, argv ...string) int {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	time.Sleep(300 * time.Millisecond)
	return cmd.Process.Pid
}

// alive tells whether a process still runs.
func alive(pid int) bool {
	if runtime.GOOS == "windows" {
		return platform.ProcessAlive(pid)
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z"
}

func TestAttachToAProgramThatRuns(t *testing.T) {
	if scope, err := os.ReadFile("/proc/sys/kernel/yama/ptrace_scope"); runtime.GOOS != "linux" && runtime.GOOS != "windows" || err == nil && strings.TrimSpace(string(scope)) != "0" {
		t.Skip("this system lets a debugger attach only to what it started")
	}
	if !missing("gdb") && !missing("cc") {
		root := project(t, map[string]string{"a.c": "#include <unistd.h>\nvolatile long count;\nint main(void) {\n\tfor (;;) {\n\t\tcount++;\n\t\tusleep(1000);\n\t}\n}\n"})
		bin := filepath.Join(root, "a"+platform.ExeSuffix())
		if out, err := exec.Command(platform.ResolveTool("cc"), "-g", "-O0", "-o", bin, filepath.Join(root, "a.c")).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		pid := started(t, bin)
		file := filepath.Join(root, "a.c")
		s := Launch(context.Background(), Options{Root: root, File: file, Attach: pid, Breakpoints: map[string]map[int]bool{file: {5: true}}})
		t.Cleanup(s.Close)
		if s.Exited || !strings.Contains(s.CurrentStep().Note, fmt.Sprintf("attached to process %d", pid)) {
			t.Fatalf("gdb: %+v", s.CurrentStep())
		}
		at(t, s, s.Continue(), 5)
		first, _ := s.EvaluateWatch("count")
		at(t, s, s.Continue(), 5)
		if second, _ := s.EvaluateWatch("count"); first == second || first == "" {
			t.Errorf("count was %s, and is %s", first, second)
		}
		s.Close()
		time.Sleep(300 * time.Millisecond)
		if !alive(pid) {
			t.Error("the program did not outlive gdb")
		}
		if s := Launch(context.Background(), Options{Root: root, File: file, Attach: 1 << 30}); !s.Exited || !strings.Contains(s.CurrentStep().Note, "Cannot debug") {
			t.Errorf("a process that is not there: %+v", s.CurrentStep())
		}
	}
	if !missing("dlv") && !missing("go") {
		root := project(t, map[string]string{
			"go.mod":  "module probe\n\ngo 1.22\n",
			"main.go": "package main\n\nimport \"time\"\n\nvar count int\n\nfunc main() {\n\tfor {\n\t\tcount++\n\t\ttime.Sleep(time.Millisecond)\n\t}\n}\n",
		})
		bin := filepath.Join(root, "a"+platform.ExeSuffix())
		build := exec.Command("go", "build", "-buildvcs=false", "-gcflags=all=-N -l", "-o", bin, ".")
		build.Dir = root
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		pid := started(t, bin)
		file := filepath.Join(root, "main.go")
		s := Launch(context.Background(), Options{Root: root, File: file, Attach: pid, Breakpoints: map[string]map[int]bool{file: {9: true}}})
		t.Cleanup(s.Close)
		if s.Exited || s.BackendName != "dlv" || !strings.Contains(s.CurrentStep().Note, fmt.Sprintf("attached to process %d", pid)) {
			t.Fatalf("dlv: %s %+v", s.BackendName, s.CurrentStep())
		}
		at(t, s, s.Continue(), 9)
		first, _ := s.EvaluateWatch("count")
		at(t, s, s.Continue(), 9)
		if second, _ := s.EvaluateWatch("count"); first == second || first == "" {
			t.Errorf("count was %s, and is %s", first, second)
		}
		s.Close()
		time.Sleep(300 * time.Millisecond)
		if !alive(pid) {
			t.Error("the program did not outlive Delve")
		}
	}
}

func TestDelveCallsFunctionsAndOpensValues(t *testing.T) {
	if missing("dlv") || missing("go") {
		t.Skip()
	}
	src := `package main

type node struct {
	val  int
	next *node
}

type shape interface{ area() int }

type square struct{ side int }

func (s square) area() int { return s.side * s.side }

func double(n int) int { return n * 2 }

func add(a, b int) (int, bool) {
	total := a + b
	return total, total > 4
}

func main() {
	list := &node{1, &node{2, &node{3, &node{4, nil}}}}
	var sh shape = square{3}
	big := make([]int, 500)
	big[400] = 7
	n, ok := add(2, 3)
	println(list.val, sh.area(), len(big), n, ok, double(n))
}
`
	s := launchWith(t, map[string]string{"main.go": src, "go.mod": "module probe\n\ngo 1.22\n"}, "main.go", []int{17}, nil)
	at(t, s, s.Continue(), 17)
	if msg := s.StepOut(); !strings.Contains(msg, "main.add returned 5, true") {
		t.Errorf("after the step out: %s", msg)
	}
	at(t, s, s.StepOver(), 27)

	// A function of the program can be called in an expression.
	value(t, s, "double(n) + 1", "11")
	value(t, s, "sh.area()", "9")

	// What Delve did not follow is read when it is opened.
	var deep, far string
	for _, r := range s.FlattenFrameVarTree(s.ActiveFrame()) {
		if strings.HasSuffix(r.Path, ".next") && r.HasChildren && !r.Expanded {
			deep = r.Path
		}
		if r.Name == "…" || strings.Contains(r.Value, "not read") {
			far = r.Path
		}
	}
	if deep == "" {
		t.Fatalf("no pointer that is not followed: %v", tree(s))
	}
	s.ToggleVarExpand(deep)
	found := false
	for _, r := range s.FlattenFrameVarTree(s.ActiveFrame()) {
		if strings.HasPrefix(r.Path, deep+".") && r.Name == "val" {
			found = true
			if got, _ := s.EvaluateWatch(r.Expr); got != r.Value {
				t.Errorf("%s = %s, shown as %s", r.Expr, got, r.Value)
			}
		}
	}
	if !found {
		t.Errorf("%s did not open: %v", deep, tree(s))
	}
	_ = far
	value(t, s, "big[400]", "7")

	// A watchpoint can be taken back.
	_ = s.SyncBreakpoint(s.EntryFile, 27, false, "")
	watchWithDelve(t, s, "n")
	if msg := s.RemoveWatch("n"); !strings.Contains(msg, "no longer stops") && (delveWatches || !strings.Contains(msg, "no longer watched")) {
		t.Error(msg)
	}
	if msg := s.Continue(); !s.Exited {
		t.Errorf("it stopped again: %s", msg)
	}
}

// TestDelveTellsOfAFatalError checks that the text of an error that the runtime gives up on is
// told, and that a watched variable that is gone with its function is said to be gone.
func TestDelveTellsOfAFatalError(t *testing.T) {
	if missing("dlv") || missing("go") {
		t.Skip()
	}
	src := `package main

func count() int {
	n := 1
	m := 2
	n += m
	return n
}

func main() {
	count()
	ch := make(chan int)
	<-ch
}
`
	s := launchWith(t, map[string]string{"main.go": src, "go.mod": "module probe\n\ngo 1.22\n"}, "main.go", []int{5}, nil)
	at(t, s, s.Continue(), 5)
	watchWithDelve(t, s, "n")
	_ = s.SyncBreakpoint(s.EntryFile, 5, false, "")
	var notes []string
	for i := 0; i < 4 && !s.Exited; i++ {
		notes = append(notes, s.Continue())
		if strings.Contains(notes[len(notes)-1], "fatal error") {
			break
		}
	}
	told := strings.Join(notes, "\n")
	if delveWatches && !strings.Contains(told, "`n` is gone with its function, and is no longer watched") {
		t.Errorf("nothing said of the watched variable that is gone:\n%s", told)
	}
	if !strings.Contains(told, "fatal error: all goroutines are asleep - deadlock!") {
		t.Errorf("the fatal error is not told:\n%s", told)
	}
}

// A program that does not compile is told so once, in the compiler's words: no other debugger
// is asked to build it again.
func TestAProgramThatDoesNotBuildIsToldOnce(t *testing.T) {
	if missing("dlv") || missing("go") {
		t.Skip()
	}
	root := project(t, map[string]string{"go.mod": "module demo\ngo 1.21\n", "main.go": "package main\n\nfunc main() {\n\tunused := 1\n}\n"})
	s := Launch(context.Background(), Options{Root: root, File: filepath.Join(root, "main.go"), Target: "main", Breakpoints: map[string]map[int]bool{}})
	t.Cleanup(s.Close)
	note := s.CurrentStep().Note
	if !s.Exited || !strings.Contains(note, "declared and not used: unused") {
		t.Fatalf("want the compiler's error, got exited=%v %q", s.Exited, note)
	}
	if n := strings.Count(note, "declared and not used"); n != 1 {
		t.Errorf("the error is told %d times:\n%s", n, note)
	}
}
