package testrunner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

// request makes a project of the given files and a request for one of them.
func request(t *testing.T, active string, files map[string]string) Request {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, src := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Request{Root: root, File: filepath.Join(root, active), Fuzz: time.Second}
}

func needs(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if platform.ResolveTool(tool) == "" {
			t.Skip(tool + " is not installed")
		}
	}
}

func suite(t *testing.T, req Request, mode TestMode) *SuiteReport {
	t.Helper()
	rep := Run(context.Background(), req, mode)
	t.Logf("%s: %s (%s)\n%s", mode, rep.Summary(), rep.Command, strings.Join(rep.RawOutput, "\n"))
	return rep
}

func unit(t *testing.T, rep *SuiteReport, name string) UnitResult {
	t.Helper()
	for _, u := range rep.Units {
		if u.Name == name {
			return u
		}
	}
	t.Fatalf("no test %q in %+v", name, rep.Units)
	return UnitResult{}
}

func profile(t *testing.T, req Request, mode ProfileMode) *FlameProfile {
	t.Helper()
	p := Profile(context.Background(), req, mode)
	var tree strings.Builder
	var walk func(n *FlameNode, depth int)
	walk = func(n *FlameNode, depth int) {
		if n != nil && depth < 30 && n.CumVal > 0.02*p.TotalVal {
			fmt.Fprintf(&tree, "%*s%s %s:%d %s of %s\n", depth, "", n.Name, filepath.Base(n.File), n.Line,
				FormatValue(n.SelfVal, p.Unit), FormatValue(n.CumVal, p.Unit))
			for _, c := range n.Children {
				walk(c, depth+1)
			}
		}
	}
	walk(p.Root, 0)
	t.Logf("%s: %s %s\n%s%s", mode, p.Title, p.Note, &tree, strings.Join(p.Output, "\n"))
	return p
}

// path reports whether the tree has calls with these names, one calling the next.
func (n *FlameNode) path(names ...string) bool {
	if n == nil {
		return false
	}
	for _, c := range n.Children {
		if c.Name == names[0] && (len(names) == 1 || c.path(names[1:]...)) || c.path(names...) {
			return true
		}
	}
	return false
}

func top(t *testing.T, p *FlameProfile, fn string) TopRow {
	t.Helper()
	for _, r := range p.TopRows {
		if r.FuncName == fn {
			return r
		}
	}
	t.Fatalf("no %q in %+v", fn, p)
	return TopRow{}
}

func TestGo(t *testing.T) {
	needs(t, "go")
	req := request(t, "sub/a.go", map[string]string{
		"go.mod":   "module demo\ngo 1.21\n",
		"sub/a.go": "package sub\n\nvar N int\n\nfunc Add(a, b int) int {\n\tif a < 0 {\n\t\treturn 0\n\t}\n\treturn a + b\n}\n",
		"sub/a_test.go": `package sub

import (
	"strings"
	"testing"
)

var sink string

func TestGood(t *testing.T) { Add(1, 2) }
func TestBad(t *testing.T) {
	t.Run("part", func(t *testing.T) { t.Errorf("no %s", "way") })
}
func TestSkip(t *testing.T) { t.Skip("later") }
func TestRace(t *testing.T) {
	done := make(chan bool)
	go func() { N++; done <- true }()
	N++
	<-done
}
func BenchmarkRepeat(b *testing.B) {
	for i := 0; i < b.N; i++ {
		sink = repeat(i % 500)
	}
}
func repeat(n int) string { return strings.Repeat("x", n) }
func FuzzAdd(f *testing.F) {
	f.Add(1)
	f.Fuzz(func(t *testing.T, n int) { Add(n, n) })
}
`})
	rep := suite(t, req, ModeUnit)
	if rep.Passed || rep.TotalFailed != 2 || rep.TotalSkipped != 1 || !unit(t, rep, "TestGood").Passed {
		t.Errorf("unit: %+v", rep.Units)
	}
	if u := unit(t, rep, "TestBad/part"); u.Line != 12 || u.Details != "no way" || filepath.Base(u.FilePath) != "a_test.go" {
		t.Errorf("failure: %+v", u)
	}
	rep = suite(t, req, ModeRace)
	if strings.Contains(strings.Join(rep.RawOutput, "\n"), "-race requires cgo") {
		t.Log("no C compiler that Go takes")
	} else if rep.Passed || len(rep.Races) == 0 {
		t.Errorf("race: %+v", rep.Races)
	}
	fuzz := req
	rep = suite(t, fuzz, ModeFuzz)
	for rep.Passed && len(rep.Fuzzes) == 1 && rep.Fuzzes[0].Execs == 0 && fuzz.Fuzz < 30*time.Second {
		fuzz.Fuzz *= 4 // a busy machine does not come to it in a second
		rep = suite(t, fuzz, ModeFuzz)
	}
	if !rep.Passed || len(rep.Fuzzes) != 1 || rep.Fuzzes[0].Name != "FuzzAdd" || rep.Fuzzes[0].Execs == 0 {
		t.Errorf("fuzz: %+v", rep.Fuzzes)
	}
	rep = suite(t, req, ModeBench)
	if len(rep.Benchmarks) != 1 || rep.Benchmarks[0].BytesOp == 0 || rep.Benchmarks[0].Line != 21 || rep.Benchmarks[0].NsPerOp <= 0 {
		t.Errorf("bench: %+v", rep.Benchmarks)
	}
	one := req
	one.Filter = "TestGood"
	if rep = suite(t, one, ModeUnit); !rep.Passed || len(rep.Units) != 1 {
		t.Errorf("filter: %+v", rep.Units)
	}
	if rep = suite(t, one, ModeCover); rep.TotalCoverage < 66 || rep.TotalCoverage > 67 {
		t.Errorf("coverage %v: %+v", rep.TotalCoverage, rep.Coverage)
	}
	// Which lines ran: the test of a sum does not come by the lines for a negative number. Go 1.27
	// leaves out the line of a closing brace.
	if got := ran(rep, "a.go"); got != "6 -7 -8 9" && got != "6 -7 9" || len(rep.Coverage) != 1 || !filepath.IsAbs(rep.Coverage[0].FilePath) {
		t.Errorf("lines that ran: %s; %+v", got, rep.Coverage)
	}
	if err := os.Remove(filepath.Join(req.Root, "sub/a_test.go")); err != nil {
		t.Fatal(err)
	}
	if p := profile(t, req, ProfCPU); p.Root != nil {
		t.Error("a profile without tests")
	}
	if rep = suite(t, req, ModeUnit); rep.Note != "No tests" {
		t.Errorf("without tests: %+v", rep)
	}
	if err := os.WriteFile(req.File, []byte("package sub\nfunc x() { y() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep = suite(t, req, ModeUnit); rep.Passed || !strings.Contains(strings.Join(rep.RawOutput, "\n"), "undefined: y") {
		t.Errorf("compile error: %+v", rep)
	}
}

func TestGoProfile(t *testing.T) {
	needs(t, "go")
	req := request(t, "a.go", map[string]string{
		"go.mod": "module demo\ngo 1.21\n",
		"a.go":   "package demo\n",
		"a_test.go": `package demo

import "testing"

var out []byte

func BenchmarkOuter(b *testing.B) {
	for i := 0; i < b.N; i++ {
		outer()
	}
}

//go:noinline
func outer() { inner() }

//go:noinline
func inner() {
	out = make([]byte, 100000)
	for i := range out {
		out[i] = byte(i * i)
	}
}
`})
	if p := profile(t, req, ProfCPU); !p.Root.path("demo.outer", "demo.inner") || top(t, p, "demo.outer").CumPct < 20 {
		t.Error("the calls are missing from the CPU profile")
	} else if n := top(t, p, "demo.inner").Node; n.File != filepath.Join(req.Root, "a_test.go") || n.Line < 19 || n.Line > 22 || n.Inline {
		t.Errorf("demo.inner is at %s:%d, inline: %v", n.File, n.Line, n.Inline)
	}
	if p := profile(t, req, ProfHeap); top(t, p, "demo.inner").FlatPct < 90 {
		t.Error("the allocations are missing from the heap profile")
	}
}

const pyCalc = `import asyncio, threading, time

def fib(n):
    if n < 2:
        return n
    return fib(n - 1) + fib(n - 2)

def unused():
    return 1

def main():
    keep = ["x" * 1000 + str(i) for i in range(1000)]
    globals()["keep"] = keep
    t = threading.Thread(target=worker)
    t.start(); t.join()
    print(fib(12))

def worker():
    sum(range(100000))

if __name__ == "__main__":
    main()
`

func TestPython(t *testing.T) {
	needs(t, "python3")
	req := request(t, "calc.py", map[string]string{
		"calc.py": pyCalc,
		"tests/test_calc.py": `import sys, os, unittest
sys.path.insert(0, os.path.dirname(os.path.dirname(__file__)))
import calc

def test_fib():
    print("shown")
    assert calc.fib(10) == 55

async def test_async():
    assert calc.fib(1) == 1

def test_wrong():
    x = 1
    assert calc.fib(3) == 7, "bad fib"

class TestMore(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.n = 5
    def test_class(self):
        self.assertEqual(calc.fib(self.n), 5)
    @unittest.skip("later")
    def test_skipped(self): pass
    def test_parts(self):
        for i in range(3):
            with self.subTest(i=i):
                self.assertNotEqual(i, 1)

def bench_fib():
    calc.fib(8)
`})
	rep := suite(t, req, ModeUnit) // calc.py has no tests of its own
	if rep.Passed || rep.TotalSkipped != 1 || !unit(t, rep, "test_fib").Passed || !unit(t, rep, "test_async").Passed || !unit(t, rep, "TestMore.test_class").Passed {
		t.Errorf("unit: %+v", rep.Units)
	}
	if u := unit(t, rep, "test_wrong"); u.Line != 14 || !strings.Contains(u.Details, "bad fib") {
		t.Errorf("failure: %+v", u)
	}
	one := req
	one.Filter = "test_fib"
	if rep = suite(t, one, ModeUnit); !rep.Passed || len(rep.Units) != 1 {
		t.Errorf("filter: %+v", rep.Units)
	}
	rep = suite(t, req, ModeCover)
	pct := make(map[string]float64)
	for _, c := range rep.Coverage {
		pct[c.FuncName] = c.Pct
		if filepath.Base(c.FilePath) != "calc.py" {
			t.Errorf("coverage of %s", c.FilePath)
		}
	}
	if pct["fib"] != 100 || pct["unused"] != 0 || pct["<module>"] < 80 || pct["<module>"] == 100 {
		t.Errorf("coverage: %v", pct)
	}
	if got := ran(rep, "calc.py"); got != "1 3 4 5 6 8 -9 11 -12 -13 -14 -15 -16 18 -19 21 -22" {
		t.Errorf("lines that ran: %s", got)
	}
	if rep = suite(t, req, ModeRace); rep.Note == "" || rep.Passed {
		t.Errorf("race: %+v", rep)
	}
	inTests := req
	inTests.File = filepath.Join(req.Root, "tests/test_calc.py")
	if rep = suite(t, inTests, ModeBench); len(rep.Benchmarks) != 1 || rep.Benchmarks[0].NsPerOp <= 0 {
		t.Errorf("bench: %+v", rep.Benchmarks)
	}

	p := profile(t, req, ProfCPU)
	if !p.Root.path("<module>", "main", "fib", "fib", "fib") || !p.Root.path("worker", "sum") {
		t.Error("calls are missing from the profile")
	}
	if r := top(t, p, "fib"); r.CumPct > 100 || r.FlatVal <= 0 {
		t.Errorf("recursion is counted twice: %+v", r)
	}
	if p = profile(t, req, ProfHeap); p.TotalVal < 900 || p.Unit != "KB" {
		t.Errorf("heap: %+v", p)
	}

	broken := request(t, "test_x.py", map[string]string{"test_x.py": "def test_a(:\n"})
	if rep = suite(t, broken, ModeUnit); rep.Passed {
		t.Errorf("syntax error: %+v", rep)
	}
	empty := request(t, "x.py", map[string]string{"x.py": "print(1)\n"})
	if rep = suite(t, empty, ModeUnit); rep.Note != "No tests" {
		t.Errorf("no tests: %+v", rep)
	}
}

const cMain = `#include <math.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>
#include "util.h"

static pthread_mutex_t m = PTHREAD_MUTEX_INITIALIZER;
static int counter;

static void *worker(void *p) {
	counter++;
	pthread_mutex_lock(&m);
	usleep(20000);
	pthread_mutex_unlock(&m);
	return p;
}

static int fib(int n) { return n < 2 ? n : fib(n - 1) + fib(n - 2); }

int main(int argc, char **argv) {
	pthread_t t[2];
	char *p = malloc(100000);
	for (int i = 0; i < 2; i++) pthread_create(&t[i], NULL, worker, NULL);
	for (int i = 0; i < 2; i++) pthread_join(t[i], NULL);
	p[0] = 0;
	printf("%d %d %f %s %s\n", fib(20), twice(4), sqrt(argc), argv[0], p);
	free(p);
	if (argc > 1) return unused();
	return 0;
}
`

// cPosix is as much of POSIX as cMain needs, for Microsoft's C library, which has none of it.
const cPosix = `#include <windows.h>
typedef HANDLE pthread_t;
typedef SRWLOCK pthread_mutex_t;
#define PTHREAD_MUTEX_INITIALIZER SRWLOCK_INIT
#define pthread_mutex_lock AcquireSRWLockExclusive
#define pthread_mutex_unlock ReleaseSRWLockExclusive
#define pthread_create(t, attr, run, arg) (*(t) = CreateThread(0, 0, (LPTHREAD_START_ROUTINE)(void *)run, arg, 0, 0))
#define pthread_join(t, result) WaitForSingleObject(t, INFINITE)
#define usleep(us) Sleep((us) / 1000)
`

func microsoft() bool {
	cc, _ := platform.ResolveCCompiler()
	return platform.ForMicrosoft(cc)
}

func cProject(t *testing.T) Request {
	files := map[string]string{
		"main.c": cMain,
		"util.h": "int twice(int n);\nint unused(void);\n",
		"util.c": "#include \"util.h\"\nint twice(int n) { return 2 * n; }\nint unused(void)\n{\n\treturn 1;\n}\n",
	}
	if microsoft() {
		files["posix.h"] = cPosix
		files["main.c"] = strings.NewReplacer("<pthread.h>", `"posix.h"`, "#include <unistd.h>\n", "").Replace(cMain)
	}
	return request(t, "main.c", files)
}

func TestC(t *testing.T) {
	needs(t, "cc")
	req := cProject(t)
	if rep := suite(t, req, ModeUnit); !rep.Passed || rep.TotalPassed != 1 {
		t.Errorf("unit: %+v", rep)
	}
	if rep := suite(t, req, ModeBench); !rep.Passed || len(rep.Benchmarks) != 1 {
		t.Errorf("bench: %+v", rep)
	}
	if compilerWith(context.Background(), "-fsanitize=thread") != "" {
		if rep := suite(t, req, ModeRace); rep.Passed || len(rep.Races) == 0 || !strings.Contains(strings.Join(rep.Races[0], "\n"), "worker") {
			t.Errorf("race: %+v", rep.Races)
		}
	}
	if platform.ResolveTool("gcov") != "" {
		rep := suite(t, req, ModeCover)
		pct := make(map[string]float64)
		for _, c := range rep.Coverage {
			pct[c.FuncName] = c.Pct
		}
		if pct["fib"] != 100 || pct["twice"] != 100 || pct["unused"] != 0 || len(pct) < 5 {
			t.Errorf("coverage: %v", pct)
		}
		if got := ran(rep, "util.c"); got != "2 -3 -5" || len(rep.Lines[filepath.Join(req.Root, "main.c")]) < 10 {
			t.Errorf("lines that ran: %s; %d files", got, len(rep.Lines))
		}
	}
	bad := request(t, "x.c", map[string]string{"x.c": "int main(void) { return y; }\n"})
	if rep := suite(t, bad, ModeUnit); rep.Passed || len(rep.RawOutput) == 0 {
		t.Errorf("compile error: %+v", rep)
	}
	needs(t, "make")
	if err := os.WriteFile(filepath.Join(req.Root, "Makefile"), []byte("test:\n\t@echo made; false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := suite(t, req, ModeUnit); rep.Passed || len(rep.RawOutput) == 0 || rep.RawOutput[0] != "made" {
		t.Errorf("make test: %+v", rep)
	}
}

func TestCFuzz(t *testing.T) {
	if compilerWith(context.Background(), "-fsanitize=fuzzer,address") == "" {
		t.Skip("no libFuzzer")
	}
	src := "#include <stddef.h>\n#include <stdint.h>\nint LLVMFuzzerTestOneInput(const uint8_t *p, size_t n) {\n\tif (n > 1 && p[0] == 'O' && p[1] == 'K') __builtin_trap();\n\treturn 0;\n}\n"
	req := request(t, "f.c", map[string]string{"f.c": src})
	if rep := suite(t, req, ModeFuzz); rep.Passed || len(rep.Fuzzes) != 1 || rep.Fuzzes[0].Passed {
		t.Errorf("the fuzzer missed the trap: %+v", rep.Fuzzes)
	}
	if found, _ := filepath.Glob(filepath.Join(req.Root, "crash-*")); len(found) != 1 {
		t.Error("the failing input is not saved")
	}
}

func TestCProfile(t *testing.T) {
	needs(t, "cc")
	req := cProject(t)
	if p := profile(t, req, ProfCPU); !p.Root.path("main", "fib", "fib") || !p.Root.path("worker") {
		t.Error("calls are missing from the profile")
	}
	if p := profile(t, req, ProfHeap); top(t, p, "main").FlatVal < 97 {
		t.Error("the allocation is missing")
	}
	if p := profile(t, req, ProfMutex); top(t, p, "worker").FlatVal < 5 {
		t.Error("the wait is missing")
	}
}

func TestAssembly(t *testing.T) {
	end := "\tmov $60, %rax\n\txor %rdi, %rdi\n\tsyscall\n"
	switch {
	case runtime.GOARCH != "amd64" || runtime.GOOS != "linux" && runtime.GOOS != "windows":
		t.Skip("x86-64 assembly for Linux and Windows")
	case runtime.GOOS == "windows":
		end = "\tsub $40, %rsp\n\txor %ecx, %ecx\n\tcall ExitProcess\n"
	}
	if !microsoft() {
		needs(t, "as", "ld")
	}
	req := request(t, "a.s", map[string]string{"a.s": `.globl _start
.text
_start:
	mov $1000, %rcx
loop:
	dec %rcx
	jnz loop
done:
` + end})
	if rep := suite(t, req, ModeUnit); !rep.Passed {
		t.Errorf("unit: %+v", rep)
	}
	if rep := suite(t, req, ModeCover); rep.Passed || rep.Note == "" {
		t.Errorf("cover: %+v", rep)
	}
	p := profile(t, req, ProfCPU)
	if top(t, p, "loop").FlatVal != 2000 || top(t, p, "_start").FlatVal != 1 || top(t, p, "done").FlatVal != 3 {
		t.Errorf("counts: %+v", p.TopRows)
	}

	needs(t, "cc")
	program := ".globl main\n.text\nmain:\n\tmov $500, %rcx\nagain:\n\tdec %rcx\n\tjnz again\n\txor %eax, %eax\n\tret\n"
	if runtime.GOOS == "linux" {
		program += ".section .note.GNU-stack,\"\",@progbits\n"
	}
	req = request(t, "b.s", map[string]string{"b.s": program})
	if p := profile(t, req, ProfCPU); top(t, p, "again").FlatVal != 1002 && top(t, p, "again").FlatVal != 1000 {
		t.Errorf("counts in a program with a C library: %+v", p.TopRows)
	}
}

func TestCancel(t *testing.T) {
	needs(t, "python3")
	req := request(t, "test_x.py", map[string]string{"test_x.py": "import time\ndef test_a():\n    time.sleep(60)\n"})
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	rep := Run(ctx, req, ModeUnit)
	if time.Since(start) > 10*time.Second || rep.Passed || rep.Note != "cancelled" {
		t.Errorf("after %v: %+v", time.Since(start), rep)
	}
}

func TestCTest(t *testing.T) {
	needs(t, "cmake", "ctest", "cc")
	req := request(t, "t.c", map[string]string{
		"CMakeLists.txt": "cmake_minimum_required(VERSION 3.20)\nproject(x C)\nenable_testing()\nadd_executable(t t.c)\nadd_test(NAME good COMMAND t)\nadd_test(NAME bad COMMAND t 1)\n",
		"t.c":            "#include <stdio.h>\nint main(int argc, char **argv) { (void)argv; puts(\"says hi\"); return argc - 1; }\n",
	})
	rep := suite(t, req, ModeUnit)
	if rep.Passed || rep.TotalPassed != 1 || rep.TotalFailed != 1 {
		t.Errorf("%+v", rep)
	}
	if u := unit(t, rep, "bad"); u.Passed || !strings.Contains(u.Details, "says hi") {
		t.Errorf("%+v", u)
	}
	req.Filter = "good"
	if rep := suite(t, req, ModeUnit); !rep.Passed || len(rep.Units) != 1 {
		t.Errorf("%+v", rep)
	}
}

func TestPythonMultithreadedProfile(t *testing.T) {
	needs(t, "python3")
	src := `import threading
def work(k):
    total = 0
    for i in range(400):
        total += (i + k) * (i - k)
    return total
threads = [threading.Thread(target=work, args=(n,)) for n in range(6)]
for th in threads: th.start()
for th in threads: th.join()
`
	req := request(t, "mt.py", map[string]string{"mt.py": src})
	p := profile(t, req, ProfCPU)
	if !p.Root.path("work") {
		t.Errorf("expected work in multithreaded Python profile, got %+v", p.TopRows)
	}
}

// ran lists the lines of a file that the coverage says ran, in part ("~"), or did not ("-").
func ran(rep *SuiteReport, base string) string {
	var told []string
	for file, lines := range rep.Lines {
		if filepath.Base(file) != base {
			continue
		}
		var nums []int
		for n := range lines {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		for _, n := range nums {
			told = append(told, map[Cover]string{Ran: "", Missed: "-", Ran | Missed: "~"}[lines[n]]+strconv.Itoa(n))
		}
	}
	return strings.Join(told, " ")
}

func TestPprofTraces(t *testing.T) {
	p := ProfileFromTraces("CPU time", "ms", "go test", strings.Split(`File: x.test
Type: cpu
-----------+-------------------------------------------------------
      30ms   demo/a.inner /src/my files/a.go:12 (inline)
             demo/a.(*T).outer /src/my files/a.go:30
             main.main /src/main.go:5
-----------+-------------------------------------------------------
                 key:  value
      50ms   demo/a.inner /src/my files/a.go:14 (inline)
             demo/a.(*T).outer /src/my files/a.go:31
             main.main /src/main.go:5
-----------+-------------------------------------------------------
      20ms   demo/a.inner /src/my files/a.go:12
             main.main /src/main.go:6
-----------+-------------------------------------------------------
      10ms   runtime.futex
`, "\n"))
	main := p.Root.Children[0]
	outer, direct := main.Children[0], main.Children[1]
	inlined := outer.Children[0]
	if main.CumVal != 100 || main.Line != 5 || outer.Name != "demo/a.(*T).outer" || outer.CumVal != 80 || outer.Line != 31 {
		t.Errorf("main %+v, outer %+v", main, outer)
	}
	if !inlined.Inline || inlined.SelfVal != 80 || inlined.Line != 14 || inlined.File != "/src/my files/a.go" || inlined.Parent != outer {
		t.Errorf("inlined: %+v", inlined)
	}
	if direct.Inline || direct.SelfVal != 20 || direct.Func() != inlined.Func() {
		t.Errorf("called: %+v", direct)
	}
	if r := top(t, p, "demo/a.inner"); r.FlatVal != 100 || r.Node != inlined {
		t.Errorf("the table: %+v", r)
	}
	if f := p.Root.Children[1]; f.Name != "runtime.futex" || f.File != "" || p.TotalVal != 110 {
		t.Errorf("a function without a file: %+v", f)
	}
	name, file, line, inline := parsePprofFrame("go/ast.walkList[go.shape.interface { Pos() go/token.Pos }] /go/ast/walk.go:33 (inline)")
	if name != "go/ast.walkList[go.shape.interface { Pos() go/token.Pos }]" || file != "/go/ast/walk.go" || line != 33 || !inline {
		t.Errorf("a name with spaces: %q, %q, %d, %v", name, file, line, inline)
	}
	for name, want := range map[string]string{
		"github.com/a/b.(*T[github.com/c/d.E]).M": "b.(*T[github.com/c/d.E]).M", "runtime.main": "runtime.main",
		"a/b.F[...]": "b.F[...]", "fib": "fib",
	} {
		if got := ShortName(name); got != want {
			t.Errorf("ShortName(%q) = %q, want %q", name, got, want)
		}
	}
}
