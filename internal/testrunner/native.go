package testrunner

import (
	"context"
	_ "embed"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/cbuild"
	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

//go:embed scripts/profile.c
var cProfileSource string

const noAsm = "Not available for assembly."

// nativeBuild compiles a C or assembly file in a new temporary directory, which the caller removes.
func nativeBuild(ctx context.Context, req Request, steps func(tmp, bin string) ([][]string, error)) (tmp, bin, command string, out []string, err error) {
	tmp, err = os.MkdirTemp("", "charm-test-")
	if err != nil {
		return "", "", "", nil, err
	}
	bin = filepath.Join(tmp, "program"+platform.ExeSuffix())
	todo, err := steps(tmp, bin)
	if err != nil {
		return tmp, bin, "", nil, err
	}
	for _, argv := range todo {
		command = debugger.Command{Steps: [][]string{argv}}.String()
		var o []string
		o, err = run(ctx, tmp, nil, argv...)
		out = append(out, o...)
		if err != nil {
			break
		}
	}
	return tmp, bin, command, out, err
}

func cSteps(req Request, extra ...string) func(tmp, bin string) ([][]string, error) {
	return func(_, bin string) ([][]string, error) {
		args, err := debugger.CBuildArgs(req.File, bin, extra...)
		return [][]string{args}, err
	}
}

func buildFailed(command string, out []string, err error) *SuiteReport {
	rep := &SuiteReport{Command: command, RawOutput: out}
	if len(out) == 0 {
		rep.Note = err.Error()
	}
	return rep
}

func runCSuite(ctx context.Context, req Request, mode TestMode) *SuiteReport {
	switch mode {
	case ModeBench:
		return benchProgram(ctx, req, cSteps(req, "-O2"))
	case ModeRace:
		return cRace(ctx, req)
	case ModeFuzz:
		return cFuzz(ctx, req)
	case ModeCover:
		return cCover(ctx, req)
	}
	if rep := projectTests(ctx, req); rep != nil {
		return rep
	}
	if cbuild.IsBuildFile(req.File) {
		return note("The project has no tests")
	}
	return testProgram(ctx, req, cSteps(req))
}

// projectTests runs the tests of the CMake or make project that a file belongs to, if it has any.
func projectTests(ctx context.Context, req Request) *SuiteReport {
	p, ok := cbuild.Find(req.Root, req.File)
	if !ok || p.System == cbuild.CMake && !p.Builds(ctx, req.File) {
		return nil
	}
	if p.System == cbuild.Make {
		targets, err := p.Targets(ctx)
		if err != nil {
			return note("%v", err)
		}
		for _, name := range []string{"check", "test"} {
			if !slices.ContainsFunc(targets, func(t cbuild.Target) bool { return t.Name == name }) {
				continue
			}
			steps, err := p.BuildSteps(name)
			if err != nil {
				return note("%v", err)
			}
			start := time.Now()
			out, err := run(ctx, p.Dir, nil, steps[0]...)
			rep := &SuiteReport{Command: "make " + name, RawOutput: out, Passed: err == nil}
			rep.add(UnitResult{Name: "make " + name, Passed: err == nil, DurationMs: msSince(start), Details: exitText(err)})
			return rep
		}
		return nil
	}

	ctest := platform.ResolveTool("ctest")
	if ctest == "" {
		return note("ctest is not installed")
	}
	steps, err := p.BuildSteps()
	if err != nil {
		return note("%v", err)
	}
	for _, argv := range steps {
		if out, err := run(ctx, p.Dir, nil, argv...); err != nil {
			return buildFailed(debugger.Command{Steps: steps}.String(), out, err)
		}
	}
	tmp, err := os.MkdirTemp("", "charm-ctest-")
	if err != nil {
		return note("%v", err)
	}
	defer os.RemoveAll(tmp)
	results := filepath.Join(tmp, "results.xml")
	args := []string{ctest, "--test-dir", p.BuildDir, "--output-on-failure"}
	if req.Filter != "" {
		args = append(args, "-R", "^"+regexp.QuoteMeta(req.Filter)+"$")
	}
	out, err := run(ctx, p.Dir, nil, append(args, "--output-junit", results)...)
	rep := &SuiteReport{Command: debugger.Command{Steps: [][]string{args}}.String(), RawOutput: out, Passed: err == nil}
	var doc struct {
		Cases []struct {
			Name    string  `xml:"name,attr"`
			Time    float64 `xml:"time,attr"`
			Status  string  `xml:"status,attr"`
			Failure struct {
				Message string `xml:"message,attr"`
			} `xml:"failure"`
			Output string `xml:"system-out"`
		} `xml:"testcase"`
	}
	b, readErr := os.ReadFile(results)
	if readErr != nil || xml.Unmarshal(b, &doc) != nil || len(doc.Cases) == 0 {
		if err == nil && req.Filter != "" {
			// The project has tests, none of this name: not a reason to build the file alone.
			return note("No test of the project is named %s", req.Filter)
		}
		if err == nil {
			return nil // it has no tests
		}
		return rep
	}
	for _, c := range doc.Cases {
		u := UnitResult{Name: c.Name, Passed: c.Status == "run", Skipped: c.Status == "notrun" || c.Status == "disabled", DurationMs: 1000 * c.Time}
		if c.Status == "fail" {
			u.Details = strings.TrimSpace(c.Failure.Message + "\n" + c.Output)
		}
		rep.add(u)
	}
	return rep
}

func runAsmSuite(ctx context.Context, req Request, mode TestMode) *SuiteReport {
	steps := func(_, bin string) ([][]string, error) { return debugger.AsmBuildSteps(req.File, bin) }
	switch mode {
	case ModeUnit:
		if rep := projectTests(ctx, req); rep != nil {
			return rep
		}
		return testProgram(ctx, req, steps)
	case ModeBench:
		return benchProgram(ctx, req, steps)
	}
	return note(noAsm)
}

func msSince(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }

// testProgram runs a program, which passes if its exit status is 0.
func testProgram(ctx context.Context, req Request, steps func(tmp, bin string) ([][]string, error)) *SuiteReport {
	tmp, bin, command, out, err := nativeBuild(ctx, req, steps)
	defer os.RemoveAll(tmp)
	if err != nil {
		return buildFailed(command, out, err)
	}
	start := time.Now()
	o, err := run(ctx, req.Root, nil, bin)
	rep := &SuiteReport{Command: command, RawOutput: append(out, o...), Passed: err == nil}
	rep.add(UnitResult{Name: filepath.Base(req.File), FilePath: req.File, Line: 1, Passed: err == nil, DurationMs: msSince(start), Details: exitText(err)})
	return rep
}

// benchProgram times complete runs of a program for about a second.
func benchProgram(ctx context.Context, req Request, steps func(tmp, bin string) ([][]string, error)) *SuiteReport {
	tmp, bin, command, out, err := nativeBuild(ctx, req, steps)
	defer os.RemoveAll(tmp)
	if err != nil {
		return buildFailed(command, out, err)
	}
	n, start := 0, time.Now()
	for (time.Since(start) < time.Second || n < 2) && ctx.Err() == nil {
		o, err := run(ctx, req.Root, nil, bin)
		n++
		if err != nil {
			out = append(append(out, o...), exitText(err))
			return &SuiteReport{Command: command, RawOutput: out}
		}
	}
	return &SuiteReport{Command: command, RawOutput: out, Passed: true, Benchmarks: []BenchResult{{
		Name: filepath.Base(req.File) + ", whole runs", FilePath: req.File, Line: 1,
		N: n, NsPerOp: float64(time.Since(start).Nanoseconds()) / float64(n),
	}}}
}

// compilerWith returns a C compiler whose sanitizer libraries are installed.
func compilerWith(ctx context.Context, flag string) string {
	tmp, err := os.MkdirTemp("", "charm-cc-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(tmp, "x.c")
	body := "int main(void) { return 0; }\n"
	if strings.Contains(flag, "fuzzer") {
		body = "#include <stddef.h>\nint LLVMFuzzerTestOneInput(const unsigned char *p, size_t n) { (void)p; (void)n; return 0; }\n"
	}
	if os.WriteFile(src, []byte(body), 0o600) != nil {
		return ""
	}
	first, _ := platform.ResolveCCompiler()
	for _, cc := range []string{first, platform.ResolveTool("clang"), platform.ResolveTool("gcc")} {
		if cc == "" {
			continue
		}
		if _, err := run(ctx, tmp, nil, cc, flag, src, "-o", filepath.Join(tmp, "x")); err == nil {
			return cc
		}
	}
	return ""
}

func cWith(req Request, cc string, extra ...string) func(tmp, bin string) ([][]string, error) {
	return func(_, bin string) ([][]string, error) {
		// The compiler found to have the sanitizer, alone: CC may be more words (ccache gcc).
		return [][]string{debugger.CBuildArgsWith([]string{cc}, req.File, bin, extra...)}, nil
	}
}

// sanitizerEnv is what a program that clang has built with a sanitizer needs besides: on Windows the
// sanitizer is a DLL, which is kept with clang.
func sanitizerEnv(ctx context.Context, cc string) []string {
	if !platform.ForMicrosoft(cc) {
		return nil
	}
	var dirs []string
	if out, err := run(ctx, "", nil, cc, "-print-resource-dir"); err == nil && len(out) > 0 {
		dirs = append(dirs, filepath.Join(out[0], "lib", "windows"))
	}
	if out, err := run(ctx, "", nil, cc, "-print-runtime-dir"); err == nil && len(out) > 0 {
		dirs = append(dirs, out[0]) // where it is if clang was built for more than one system
	}
	return []string{"PATH=" + strings.Join(append(dirs, os.Getenv("PATH")), string(os.PathListSeparator))}
}

func cRace(ctx context.Context, req Request) *SuiteReport {
	if runtime.GOOS == "windows" {
		return note("ThreadSanitizer, which finds data races, does not work on Windows.")
	}
	const flag = "-fsanitize=thread"
	cc := compilerWith(ctx, flag)
	if cc == "" {
		return note("No compiler with ThreadSanitizer is installed (clang with compiler-rt, or gcc with libtsan).")
	}
	tmp, bin, command, out, err := nativeBuild(ctx, req, cWith(req, cc, flag, "-O1"))
	defer os.RemoveAll(tmp)
	if err != nil {
		return buildFailed(command, out, err)
	}
	o, err := run(ctx, req.Root, nil, bin)
	rep := &SuiteReport{Command: command, RawOutput: append(out, o...), Passed: err == nil}
	var race []string
	for _, ln := range o {
		switch {
		case strings.Contains(ln, "WARNING: ThreadSanitizer:"):
			race = []string{strings.TrimSpace(ln)}
		case race == nil:
		case strings.HasPrefix(ln, "======"):
			rep.Races, race = append(rep.Races, race), nil
		case strings.TrimSpace(ln) != "":
			race = append(race, strings.ReplaceAll(ln, req.Root+string(filepath.Separator), ""))
		}
	}
	return rep
}

var (
	reLibFuzzerDone = regexp.MustCompile(`^Done (\d+) runs`)
	reLibFuzzerRun  = regexp.MustCompile(`^#(\d+)\s+(NEW|REDUCE|pulse|DONE)\b`)
)

func cFuzz(ctx context.Context, req Request) *SuiteReport {
	found := false
	for _, src := range debugger.CSources(req.File) {
		if b, err := os.ReadFile(src); err == nil && strings.Contains(string(b), "LLVMFuzzerTestOneInput") {
			found = true
		}
	}
	if !found {
		return note("Nothing to fuzz: define int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size)")
	}
	const flag = "-fsanitize=fuzzer,address"
	cc := compilerWith(ctx, flag)
	if cc == "" {
		return note("No compiler with libFuzzer is installed (clang with compiler-rt).")
	}
	tmp, bin, command, out, err := nativeBuild(ctx, req, cWith(req, cc, flag, "-O1"))
	defer os.RemoveAll(tmp)
	if err != nil {
		return buildFailed(command, out, err)
	}
	// An input that fails is saved next to the source, as go test does.
	dir := filepath.Dir(req.File) + string(filepath.Separator)
	o, err := run(ctx, req.Root, sanitizerEnv(ctx, cc), bin, fmt.Sprintf("-max_total_time=%d", max(1, int(req.Fuzz.Seconds()))), "-artifact_prefix="+dir)
	if err != nil && len(o) == 0 {
		return buildFailed(command, out, fmt.Errorf("the fuzzer did not run: %s", exitText(err)))
	}
	fz := FuzzResult{Name: "LLVMFuzzerTestOneInput", Passed: err == nil}
	for _, ln := range o {
		if m := reLibFuzzerDone.FindStringSubmatch(ln); m != nil {
			fz.Execs, _ = strconv.Atoi(m[1])
		} else if m := reLibFuzzerRun.FindStringSubmatch(ln); m != nil {
			fz.Execs, _ = strconv.Atoi(m[1])
			if m[2] == "NEW" {
				fz.Interesting++
			}
		}
	}
	return &SuiteReport{Command: command, RawOutput: append(out, o...), Passed: err == nil, Fuzzes: []FuzzResult{fz}}
}

func cCover(ctx context.Context, req Request) *SuiteReport {
	gcc, gcov := platform.ResolveTool("gcc"), platform.ResolveTool("gcov")
	if gcc == "" || gcov == "" {
		return note("Coverage needs gcc and gcov — %s", platform.InstallHint())
	}
	tmp, bin, command, out, err := nativeBuild(ctx, req, cWith(req, gcc, "--coverage", "-O0"))
	defer os.RemoveAll(tmp)
	if err != nil {
		return buildFailed(command, out, err)
	}
	o, runErr := run(ctx, req.Root, nil, bin)
	rep := &SuiteReport{Command: command, RawOutput: append(out, o...), Passed: runErr == nil}
	data, _ := filepath.Glob(filepath.Join(tmp, "*.gcda"))
	if len(data) == 0 {
		rep.Note = "The program left no coverage data: it must end normally (" + exitText(runErr) + ")"
		return rep
	}
	covered, statements := 0, 0
	sort.Strings(data)
	for _, d := range data {
		files, out, err := readGcov(ctx, tmp, gcov, d)
		if err != nil {
			rep.RawOutput = append(rep.RawOutput, out...)
			continue
		}
		for _, f := range files {
			file := f.File
			if !filepath.IsAbs(file) {
				file = filepath.Join(filepath.Dir(req.File), file)
			}
			file = fs.Native(file)
			for _, l := range f.Lines {
				rep.mark(file, l.Number, l.Count > 0)
			}
			for _, fn := range f.Functions {
				c := CoverFunc{FilePath: file, FuncName: fn.Name, Line: fn.StartLine}
				for _, l := range f.Lines {
					if l.Function == fn.Name {
						c.Statements++
						if l.Count > 0 {
							c.Covered++
						}
					}
				}
				if c.Statements > 0 {
					c.Pct = 100 * float64(c.Covered) / float64(c.Statements)
					rep.Coverage = append(rep.Coverage, c)
					covered += c.Covered
					statements += c.Statements
				}
			}
		}
	}
	if statements > 0 {
		rep.TotalCoverage = 100 * float64(covered) / float64(statements)
	}
	return rep
}

// gcovFile is what gcov tells of a source file, as GCC's writes it in JSON.
type gcovFile struct {
	File      string
	Functions []gcovFunc
	Lines     []gcovLine
}

type gcovFunc struct {
	Name      string
	StartLine int `json:"start_line"`
}

type gcovLine struct {
	Number   int    `json:"line_number"`
	Count    int64  `json:"count"`
	Function string `json:"function_name"`
}

// readGcov has gcov read the data that a program has left. If it fails, out is what it says.
func readGcov(ctx context.Context, dir, gcov, data string) (files []gcovFile, out []string, err error) {
	if out, err = run(ctx, dir, nil, gcov, "--json-format", "--stdout", data); err != nil {
		// The one of LLVM, which is the one of macOS too, knows no JSON. With -b it names the functions.
		text, textErr := run(ctx, dir, nil, gcov, "-b", "--stdout", data)
		if textErr != nil {
			return nil, out, err
		}
		return parseGcovText(text), nil, nil
	}
	for _, ln := range out {
		var doc struct{ Files []gcovFile }
		if strings.HasPrefix(ln, "{") && json.Unmarshal([]byte(ln), &doc) == nil {
			files = append(files, doc.Files...)
		}
	}
	return files, nil, nil
}

var (
	reGcovLine = regexp.MustCompile(`^\s*(-|#####|=====|\d+)\*?:\s*(\d+):(.*)$`)
	reGcovFunc = regexp.MustCompile(`^function (\S+) called \d+ returned `)
)

// parseGcovText reads the listing of a source file, which gcov writes for people: each line after
// how often it ran, and before the first line of a function what it is called.
func parseGcovText(text []string) []gcovFile {
	var files []gcovFile
	fn, starts := "", false
	for _, ln := range text {
		if m := reGcovFunc.FindStringSubmatch(ln); m != nil {
			fn, starts = m[1], true
			continue
		}
		m := reGcovLine.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		number, _ := strconv.Atoi(m[2])
		if number == 0 { // about the file
			if name, ok := strings.CutPrefix(m[3], "Source:"); ok {
				files, fn, starts = append(files, gcovFile{File: name}), "", false
			}
			continue
		}
		if len(files) == 0 {
			continue
		}
		f := &files[len(files)-1]
		if starts {
			f.Functions = append(f.Functions, gcovFunc{Name: fn, StartLine: number})
			starts = false
		}
		if m[1] != "-" {
			count, _ := strconv.ParseInt(m[1], 10, 64) // the marks stand for never
			f.Lines = append(f.Lines, gcovLine{Number: number, Count: count, Function: fn})
		}
	}
	return files
}

// profileC compiles the program so that it records every call, and runs it.
func profileC(ctx context.Context, req Request, mode ProfileMode) *FlameProfile {
	cc, _ := platform.ResolveCCompiler()
	if cc == "" {
		return noProfile("No C compiler is installed — "+platform.InstallHint(), nil)
	}
	microsoft := platform.ForMicrosoft(cc)
	title, unit, scale := "Time in every call", "ms", 1e-6
	define, wrap := []string{"-DCHARM_TIME"}, []string(nil) // the functions that others are put in the place of
	switch mode {
	case ProfHeap:
		title, unit, scale = "Memory allocated", "KB", 1.0/1024
		define, wrap = []string{"-DCHARM_HEAP"}, []string{"malloc", "calloc", "realloc"}
	case ProfMutex:
		title = "Waiting for mutexes"
		define, wrap = []string{"-DCHARM_MUTEX"}, []string{"pthread_mutex_lock"}
		if microsoft {
			wrap = []string{"EnterCriticalSection", "AcquireSRWLockExclusive", "AcquireSRWLockShared"}
			if slices.ContainsFunc(debugger.CSources(req.File), func(src string) bool {
				b, _ := os.ReadFile(src)
				return strings.Contains(string(b), "mtx_lock")
			}) {
				define, wrap = append(define, "-DCHARM_MTX"), append(wrap, "mtx_lock")
			}
		}
	case ProfGoroutine:
		return noProfile("C has no goroutines; the mutex profile shows what threads wait for.", nil)
	}
	if wrap != nil && runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return noProfile(title+" can only be measured on Linux, macOS and Windows.", nil)
	}
	link := []string{"-pthread"}
	if microsoft {
		link = []string{"-fuse-ld=lld", "-Wl,-debug:symtab"} // Microsoft's linker can do neither
	}
	for _, name := range wrap {
		if runtime.GOOS == "darwin" {
			// The linker cannot do it there: the program is compiled to call the others by their names.
			link = append(link, "-D"+name+"=__wrap_"+name)
			define = append(define, "-D__real_"+name+"="+name)
		} else if microsoft {
			link = append(link, "-Wl,-wrap:"+name)
		} else {
			link = append(link, "-Wl,--wrap="+name)
		}
	}
	tmp, bin, _, out, err := nativeBuild(ctx, req, func(tmp, bin string) ([][]string, error) {
		src, obj := filepath.Join(tmp, "profile.c"), filepath.Join(tmp, "profile.o")
		if err := os.WriteFile(src, []byte(cProfileSource), 0o600); err != nil {
			return nil, err
		}
		args, err := debugger.CBuildArgs(req.File, bin, append([]string{"-O2", "-finstrument-functions", obj}, link...)...)
		if err != nil {
			return nil, err
		}
		compile := append([]string{cc, "-O2", "-c", src, "-o", obj}, define...)
		if !microsoft {
			compile = append(compile, "-pthread")
		}
		return [][]string{compile, args}, nil
	})
	defer os.RemoveAll(tmp)
	if err != nil {
		if len(out) == 0 {
			out = []string{err.Error()}
		}
		return noProfile("The program does not compile", out)
	}
	prof := filepath.Join(tmp, "profile.out")
	out, runErr := run(ctx, req.Root, []string{"CHARM_PROFILE=" + prof}, bin)
	data, err := os.ReadFile(prof)
	if err != nil {
		return noProfile("The program must end normally to be measured: "+exitText(runErr), out)
	}
	symbols, err := readSymbols(bin)
	if err != nil {
		return noProfile("Cannot read the program's symbols: "+err.Error(), nil)
	}
	root, err := parseCProfile(string(data), symbols, filepath.Base(req.File), scale)
	if err != nil {
		return noProfile("Cannot read the measurement: "+err.Error(), nil)
	}
	noteText := ""
	if runErr != nil {
		noteText = exitText(runErr)
	}
	return newProfile(title, unit, noteText, root)
}

// parseCProfile reads what profile.c wrote: an address, then a node per line.
func parseCProfile(data string, symbols *symbolTable, name string, scale float64) (*FlameNode, error) {
	lines := strings.Split(strings.TrimSpace(data), "\n")
	marker, err := strconv.ParseUint(lines[0], 16, 64)
	if err != nil {
		return nil, err
	}
	base, ok := symbols.address("charm_profile_end")
	if !ok {
		return nil, fmt.Errorf("the program has no symbols")
	}
	slide := marker - base
	root := &FlameNode{Name: name}
	var nodes []*FlameNode
	for _, ln := range lines[1:] {
		var parent int
		var addr, value, calls uint64
		if _, err := fmt.Sscanf(ln, "%d %x %d %d", &parent, &addr, &value, &calls); err != nil {
			return nil, err
		}
		if parent < 0 { // a thread
			root.SelfVal += float64(value) * scale
			nodes = append(nodes, root)
			continue
		}
		if parent >= len(nodes) {
			return nil, fmt.Errorf("bad line %q", ln)
		}
		fn := symbols.name(addr - slide)
		if fn == "" {
			fn = fmt.Sprintf("%#x", addr)
		}
		c := nodes[parent].child(fn, "")
		c.SelfVal += float64(value) * scale
		nodes = append(nodes, c)
	}
	return root, nil
}

// profileAsm runs the program one instruction at a time and counts them by label.
func profileAsm(ctx context.Context, req Request, mode ProfileMode) *FlameProfile {
	if mode != ProfCPU && mode != ProfTop {
		return noProfile(noAsm, nil)
	}
	tmp, bin, _, out, err := nativeBuild(ctx, req, func(_, bin string) ([][]string, error) { return debugger.AsmBuildSteps(req.File, bin) })
	defer os.RemoveAll(tmp)
	if err != nil {
		if len(out) == 0 {
			out = []string{err.Error()}
		}
		return noProfile("The program does not assemble", out)
	}
	symbols, err := readSymbols(bin)
	if err != nil {
		return noProfile("Cannot read the program's symbols: "+err.Error(), nil)
	}
	counts, exit, err := countInstructions(ctx, bin, req.Root)
	if err != nil {
		return noProfile("Cannot trace the program: "+err.Error(), nil)
	}
	root := &FlameNode{Name: filepath.Base(req.File)}
	for addr, n := range counts.at {
		name := symbols.name(addr - counts.slide(symbols))
		if name == "" {
			name = "(libraries)"
		}
		root.child(name, "").SelfVal += float64(n)
	}
	return newProfile("Instructions executed", "instructions", exit, root)
}
