package debugger

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/term"
)

// lldb has the tests that follow debug with lldb, which is not the first choice where gdb is, and
// skips them where there is no lldb or no C compiler.
func lldb(t *testing.T) {
	t.Helper()
	if missing("lldb") || missing("cc") {
		t.Skip()
	}
	was := PreferredBackend
	PreferredBackend = "lldb"
	t.Cleanup(func() { PreferredBackend = was })
}

// TestLLDB goes through the life of a session with a real lldb, as TestGDB does with gdb.
func TestLLDB(t *testing.T) {
	if lldb(t); !term.Supported() {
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
	if s.BackendName != "lldb" {
		t.Fatalf("debugged with %s", s.BackendName)
	}
	at(t, s, "start", 7)
	if st := s.CurrentStep(); st.FilePath != s.EntryFile || st.Frames[0].FuncName != "main" {
		t.Errorf("at the start: %s, in %s", st.FilePath, st.Frames[0].FuncName)
	}
	// The frames of the C library have no source: they are named without a file and a line.
	var stack []string
	for _, fr := range s.CurrentStep().Frames {
		stack = append(stack, fr.Where())
	}
	if got := strings.Join(stack, ", "); !strings.HasPrefix(got, "#0 main (a.c:7), #1 ") || strings.Contains(got, "(.:0)") || len(stack) < 2 {
		t.Errorf("the stack at the start: %s", got)
	}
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
	value(t, s, "n", "5")
	if got, typ := s.EvaluateWatch("nonsense + 1"); typ != "error" || !strings.Contains(got, "nonsense") {
		t.Errorf("an expression that makes no sense: %q (%s)", got, typ)
	}
	if msg := s.AddWatchpoint("n"); !strings.Contains(msg, "Will stop") {
		t.Error(msg)
	}
	if msg := s.Continue(); s.Exited || !strings.Contains(msg, "n: 5 -> 10") {
		t.Errorf("watchpoint: %s", msg)
	}
	s.RunConsoleCommand("watchpoint delete")
	bin := s.backend.(*lldbBackend).binFile
	testClose(t, s)
	noneLeft(t, bin)

	s, _ = launch(t, "c.c", "", nil, map[string]string{"c.c": "int main(void) {\n\tint *p = 0;\n\treturn *p;\n}\n"})
	diedOf := "SIGSEGV"
	switch runtime.GOOS {
	case "windows":
		diedOf = "access violation reading location 0x00000000"
	case "darwin":
		diedOf = "EXC_BAD_ACCESS at 0x0"
	}
	if msg := s.Continue(); s.Exited || !strings.Contains(msg, diedOf) || s.CurrentStep().Line != 3 {
		t.Errorf("crash: %s", msg)
	}
}

func TestLLDBAssembly(t *testing.T) {
	lldb(t)
	end := "\tmov $60, %rax\n\txor %rdi, %rdi\n\tsyscall\n"
	switch {
	case runtime.GOARCH == "amd64" && runtime.GOOS == "linux" && !missing("as"):
	case runtime.GOARCH == "amd64" && runtime.GOOS == "windows" && platform.ForMicrosoft(platform.ResolveTool("clang")):
		end = "\tsub $40, %rsp\n\txor %ecx, %ecx\n\tcall ExitProcess\n"
	case runtime.GOARCH == "amd64" && runtime.GOOS == "darwin":
		end = "\tmov $0x2000001, %rax\n\txor %rdi, %rdi\n\tsyscall\n"
	default:
		t.Skip()
	}
	s, _ := launch(t, "a.s", "_start", nil, map[string]string{"a.s": ".globl _start\n.text\n_start:\n\tmov $7, %rbx\n" + end})
	if s.BackendName != "lldb" {
		t.Fatalf("debugged with %s, want lldb", s.BackendName)
	}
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

	// A program that begins with the C library, and calls it.
	call := "\tlea text(%rip), %rdi\n\txor %eax, %eax\n\tcall printf@PLT\n"
	note := ".section .note.GNU-stack,\"\",@progbits\n"
	if runtime.GOOS == "windows" {
		call, note = "\tlea text(%rip), %rcx\n\tcall printf\n", ""
	}
	b := ".globl main\n.text\nmain:\n\tsub $40, %rsp\n\tmov $7, %rbx\n" + call + "\tadd $40, %rsp\n\txor %eax, %eax\n\tret\n.data\ntext:\t.asciz \"hello\n\"\n" + note
	if runtime.GOOS == "darwin" {
		b = strings.NewReplacer("main", "_main", "printf@PLT", "_printf", note, "").Replace(b)
	}
	s, tty := launch(t, "b.s", "", []int{7}, map[string]string{"b.s": b})
	at(t, s, "start", 4)
	at(t, s, s.Continue(), 7)
	if msg := s.Continue(); !s.Exited {
		t.Error(msg)
	}
	if tty != nil {
		shows(t, tty, "hello")
	}
}

// TestLLDBShowsVariables checks what a stop shows with lldb: the variables of each frame with their
// types, where each thread is, and structures in the form the tree of variables reads.
func TestLLDBShowsVariables(t *testing.T) {
	lldb(t)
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
	// The other thread is main's, which waits for this one, or is still starting it.
	other := st.Goroutines[0]
	if other.Current {
		other = st.Goroutines[1]
	}
	if msg := s.SwitchGoroutine(other.ID); !strings.Contains(msg, "Switched") {
		t.Fatal(msg)
	}
	inMain := false
	for _, fr := range s.CurrentStep().Frames {
		inMain = inMain || fr.FuncName == "main" && (fr.Line == 23 || fr.Line == 24) && len(fr.Vars) == 4
	}
	if !inMain {
		t.Errorf("the other thread is not in main: %+v", s.CurrentStep().Frames)
	}

	s, _ = launch(t, "a.c", "", []int{24}, withThreads(src))
	at(t, s, s.Continue(), 24)
	st = s.CurrentStep()
	if got := vars(0); !strings.Contains(got, "local node last = {val = 2, next = NULL}; local node first = {val = 1, next = 0x") {
		t.Errorf("structs: %s", got)
	}
}

// TestLLDBOpensPointersAndFrames checks with lldb what TestGDBOpensPointersAndFrames does with gdb.
func TestLLDBOpensPointersAndFrames(t *testing.T) {
	lldb(t)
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
	has(t, s, map[string]string{"list.*list.next.*next.next.*next.val": "3", "list.*list.next.*next.next.*next.next": "NULL"})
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
	if err := s.SyncBreakpoint(s.EntryFile, 99, true, ""); err == nil || !strings.Contains(err.Error(), "nothing runs at line 99") {
		t.Errorf("a breakpoint after the end of the file: %v", err)
	}

	// A deep stack is listed whole, and a frame far out shows its variables when it is looked at.
	_ = s.SyncBreakpoint(s.EntryFile, 9, true, "")
	at(t, s, s.Continue(), 9)
	st := s.CurrentStep()
	if len(st.Frames) < 22 || st.Frames[21].FuncName != "main" {
		t.Fatalf("%d frames, the outermost %s", len(st.Frames), st.Frames[len(st.Frames)-1].FuncName)
	}
	if !st.Frames[15].Unread || len(st.Frames[15].Vars) != 0 {
		t.Errorf("frame 15 was read at once: %+v", st.Frames[15])
	}
	s.SelectFrame(15)
	has(t, s, map[string]string{"n": "15", "here": "30"})
	value(t, s, "n", "15")
	// Looking at a frame far out does not change what a step out leaves: the innermost one.
	s.SelectFrame(0)
	value(t, s, "n", "0")

	// A watchpoint can be taken back.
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

// TestLLDBConditions checks a breakpoint with a condition, and what one that makes no sense does:
// lldb takes it, works it out where the program comes by, and stops the program there to say so.
func TestLLDBConditions(t *testing.T) {
	lldb(t)
	files := map[string]string{"a.c": "#include <stdio.h>\nint main(void) {\n\tint total = 0;\n\tfor (int i = 0; i < 10; i++)\n\t\ttotal += i;\n\tprintf(\"%d\\n\", total);\n\treturn 0;\n}\n"}
	s := launchWith(t, files, "a.c", nil, nil)
	if err := s.SyncBreakpoint(s.EntryFile, 5, true, "i == 7"); err != nil {
		t.Fatal(err)
	}
	at(t, s, s.Continue(), 5)
	value(t, s, "i", "7")
	value(t, s, "total", "21")
	if err := s.SyncBreakpoint(s.EntryFile, 5, true, "total > 30"); err != nil {
		t.Fatal(err)
	}
	at(t, s, s.Continue(), 5)
	value(t, s, "i", "9")
	if err := s.SyncBreakpoint(s.EntryFile, 5, false, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SyncBreakpoint(s.EntryFile, 6, true, "i =="); err != nil {
		t.Fatal(err)
	}
	msg := s.Continue()
	if at(t, s, msg, 6); !strings.Contains(msg, "condition") {
		t.Errorf("a condition that makes no sense is not told of: %s", msg)
	}
	if msg := s.Continue(); !s.Exited || !strings.Contains(msg, "code 0") {
		t.Errorf("did not run to the end: %s", msg)
	}
}

// TestLLDBDebugsGo checks that a Go program runs to its breakpoints and step by step under lldb,
// which is what debugs it for one who prefers lldb or has neither Delve nor gdb: the signals that
// the Go runtime sends itself do not stop it.
func TestLLDBDebugsGo(t *testing.T) {
	if lldb(t); missing("go") {
		t.Skip()
	}
	files := map[string]string{"go.mod": "module demo\ngo 1.21\n", "main.go": `package main

import (
	"fmt"
	"time"
)

func main() {
	total := 0
	for i := 0; i < 3; i++ {
		time.Sleep(30 * time.Millisecond) // long enough for the runtime to signal itself
		total += i
	}
	fmt.Println(total)
}
`}
	s := launchWith(t, files, "main.go", []int{14}, nil)
	if s.BackendName != "lldb" {
		t.Fatalf("debugged with %s", s.BackendName)
	}
	if st := s.CurrentStep(); len(st.Frames) == 0 || st.Frames[0].FuncName != "main.main" || st.FilePath != s.EntryFile {
		t.Fatalf("at the start: %+v", st)
	}
	at(t, s, s.Continue(), 14)
	// lldb has nothing that reads the types of Go: it tells where the program is, and says that it
	// cannot tell what a variable holds.
	if got, typ := s.EvaluateWatch("total"); typ != "error" || !strings.Contains(got, "language go") {
		t.Errorf("total = %q (%s)", got, typ)
	}
	// The runtime may take the goroutine off its thread while lldb steps it past the breakpoint,
	// and it comes by once more on another thread. With what status lldb sees the program end
	// differs too.
	msg := ""
	for tries := 0; tries < 5 && !s.Exited; tries++ {
		if msg = s.Continue(); !s.Exited && s.CurrentStep().Line != 14 {
			t.Fatalf("stopped elsewhere: %s", msg)
		}
	}
	if !s.Exited {
		t.Errorf("did not run to the end: %s", msg)
	}
}

// An lldb that does not answer is not waited for without end: one without Python takes commands
// and never says that it has done them. The program is debugged with gdb then.
func TestLLDBThatDoesNotAnswer(t *testing.T) {
	if missing("gdb") || missing("cc") || missing("sh") || runtime.GOOS == "windows" {
		t.Skip()
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "lldb"), []byte("#!/bin/sh\nexec cat >/dev/null\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	platform.ResetCaches()
	wasTime, was := lldbAnswerTime, PreferredBackend
	lldbAnswerTime, PreferredBackend = 300*time.Millisecond, "lldb"
	t.Cleanup(func() {
		lldbAnswerTime, PreferredBackend = wasTime, was
		platform.ResetCaches() // lldb is looked for again, by then with the PATH as it was
	})
	start := time.Now()
	s := launchWith(t, map[string]string{"a.c": "int main(void) {\n\treturn 0;\n}\n"}, "a.c", nil, nil)
	if took := time.Since(start); s.BackendName != "gdb" || took > 10*time.Second {
		t.Errorf("debugged with %s after %v", s.BackendName, took)
	}
	at(t, s, "start", 2)
}

// What lldb writes of values is turned into what the tree of variables reads.
func TestLLDBValues(t *testing.T) {
	for _, c := range []struct{ lines, want string }{
		{"1.5", "1.5"},
		{"(x = 1, y = 2)", "{x = 1, y = 2}"},
		{"([0] = 7, [1] = 8, [2] = 9)", "{[0] = 7, [1] = 8, [2] = 9}"},
		{"{\n  at = (x = 5, y = 6)\n  name = 0x0000000000401180 \"in\"\n  sizes = ([0] = 7, [1] = 8)\n  next = NULL\n}",
			`{at = {x = 5, y = 6}, name = 0x401180 "in", sizes = {[0] = 7, [1] = 8}, next = NULL}`},
		{"{\n  in = {\n    a = 1\n    b = 2\n  }\n  c = 3\n}", "{in = {a = 1, b = 2}, c = 3}"},
		{"0x0000000000000000", "0x0"},
		{"0x00007fffffffd390", "0x7fffffffd390"},
		{"0x0000000000400470 (a`twice at a.c:3)", "0x400470 (a`twice at a.c:3)"},
		{`0x0000000000401180 "(a = 1) 0x0001 \" (b = 2)"`, `0x401180 "(a = 1) 0x0001 \" (b = 2)"`},
		{`')'`, `')'`},
		{"(c = ')', d = '(')", "{c = ')', d = '('}"},
		{"100x0001", "100x0001"},
	} {
		if got := lldbValue(strings.Split(c.lines, "\n")...); got != c.want {
			t.Errorf("%q is read as %q, want %q", c.lines, got, c.want)
		}
	}

	listed := strings.Split(`(int) argc = 1
(char **) argv = 0x00007fffffffd528
(int (*)(int)) fn = 0x0000000000400470 (a`+"`"+`twice at a.c:3)
(box) inner = {
  at = (x = 5, y = 6)
  next = NULL
}
error: something that is not a variable
(char[8]) text = "a) b = c"`, "\n")
	var got []string
	for _, v := range lldbVariables(listed, "local") {
		got = append(got, v.Scope+" | "+v.Type+" | "+v.Name+" | "+v.Value)
	}
	want := []string{
		"local | int | argc | 1",
		"local | char ** | argv | 0x7fffffffd528",
		"local | int (*)(int) | fn | 0x400470 (a`twice at a.c:3)",
		"local | box | inner | {at = {x = 5, y = 6}, next = NULL}",
		`local | char[8] | text | "a) b = c"`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("variables:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
