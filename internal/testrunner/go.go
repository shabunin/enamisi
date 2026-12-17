package testrunner

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/shabunin/enamisi/internal/platform"
)

var (
	reBenchLine    = regexp.MustCompile(`^(Benchmark\S*)\s+(\d+)\s+([0-9.]+) ns/op`)
	reBenchName    = regexp.MustCompile(`^\w+`)
	reBenchMem     = regexp.MustCompile(`(\d+) B/op\s+(\d+) allocs/op`)
	reCoverFunc    = regexp.MustCompile(`^(\S+):(\d+):\s+(\S+)\s+([0-9.]+)%$`)
	reFuzzProgress = regexp.MustCompile(`execs: (\d+) .*new interesting: (\d+)`)
	reGoTestFunc   = regexp.MustCompile(`^func ((?:Test|Example|Benchmark|Fuzz)\w*)\(`)
	reGoTestLog    = regexp.MustCompile(`^\s+(\S+\.go):(\d+): (.*)`)
	rePprofTop     = regexp.MustCompile(`^\s*([0-9.]+)[a-zA-Z]*   (\S.*)$`)
)

// goEvent is a line of `go test -json`.
type goEvent struct {
	Action     string
	Package    string
	ImportPath string
	Test       string
	Elapsed    float64
	Output     string
}

// goScope returns the directory and package pattern to test: everything, unless a single test is
// wanted, or the go tool accepts only one package.
func goScope(req Request, mode TestMode) (dir, pattern string) {
	if strings.HasSuffix(req.File, ".go") && (req.Filter != "" || mode == ModeFuzz) {
		return filepath.Dir(req.File), "."
	}
	return req.Root, "./..."
}

func runGoSuite(ctx context.Context, req Request, mode TestMode) *SuiteReport {
	goBin := platform.ResolveTool("go")
	if goBin == "" {
		return note("go is not installed — %s", platform.InstallHint())
	}
	dir, pattern := goScope(req, mode)
	filter := req.Filter
	only := func(flag, all string) string {
		if filter != "" {
			return flag + "=^" + regexp.QuoteMeta(filter) + "$"
		}
		return flag + "=" + all
	}
	args := []string{"test"}
	cover := ""
	switch mode {
	case ModeBench:
		args = append(args, "-run=^$", "-benchmem", only("-bench", "."))
	case ModeRace:
		args = append(args, "-race")
	case ModeFuzz:
		if filter == "" {
			filter = firstFuzzTarget(dir)
		}
		if filter == "" {
			return note("No func FuzzXxx(f *testing.F) in %s", filepath.Base(dir))
		}
		args = append(args, "-run=^$", "-fuzztime="+req.Fuzz.String(), only("-fuzz", "."))
	case ModeCover:
		tmp, err := os.MkdirTemp("", "charm-cover-")
		if err != nil {
			return note("%v", err)
		}
		defer os.RemoveAll(tmp)
		cover = filepath.Join(tmp, "cover.out")
		args = append(args, "-coverprofile="+cover)
	}
	if filter != "" && (mode == ModeUnit || mode == ModeRace || mode == ModeCover) {
		args = append(args, only("-run", "."))
	}
	args = append(args, pattern)
	rep := &SuiteReport{Command: "go " + strings.Join(args, " ")}
	lines, err := run(ctx, dir, nil, append([]string{goBin, "test", "-json"}, args[1:]...)...)
	rep.Passed = err == nil
	parseGoTest(rep, lines, dir, mode, filter)

	if mode == ModeFuzz {
		fz := FuzzResult{Name: filter, Passed: rep.Passed}
		for _, ln := range rep.RawOutput {
			if m := reFuzzProgress.FindStringSubmatch(ln); m != nil {
				fz.Execs, _ = strconv.Atoi(m[1])
				fz.Interesting, _ = strconv.Atoi(m[2])
			}
		}
		rep.Fuzzes = []FuzzResult{fz}
	}
	if cover != "" {
		if _, err := os.Stat(cover); err == nil {
			out, _ := run(ctx, dir, nil, goBin, "tool", "cover", "-func="+cover)
			modules := goModules(ctx, dir, goBin)
			goCoverLines(rep, cover, modules)
			for _, ln := range out {
				if m := reCoverFunc.FindStringSubmatch(ln); m != nil {
					line, _ := strconv.Atoi(m[2])
					pct, _ := strconv.ParseFloat(m[4], 64)
					file := m[1]
					if real := goSourceFile(modules, file); real != "" {
						file = real
					}
					rep.Coverage = append(rep.Coverage, CoverFunc{FilePath: file, FuncName: m[3], Line: line, Pct: pct})
				} else if f := strings.Fields(ln); len(f) > 1 && f[0] == "total:" {
					rep.TotalCoverage, _ = strconv.ParseFloat(strings.TrimSuffix(f[len(f)-1], "%"), 64)
				}
			}
		}
	}
	if rep.Passed && ((mode == ModeBench && len(rep.Benchmarks) == 0) || (mode == ModeUnit && len(rep.Units) == 0)) {
		rep.Note = "No tests"
		if mode == ModeBench {
			rep.Note = "No benchmarks"
		}
		if req.Filter != "" {
			rep.Note += " called " + req.Filter
		}
	}
	return rep
}

func parseGoTest(rep *SuiteReport, lines []string, dir string, mode TestMode, filter string) {
	var packages []string
	output := make(map[string]*strings.Builder) // of each package; they run side by side
	tests := make(map[[2]string]*strings.Builder)
	write := func(m map[string]*strings.Builder, key, text string) {
		if m[key] == nil {
			m[key] = &strings.Builder{}
			packages = append(packages, key)
		}
		m[key].WriteString(text)
	}
	type found struct {
		ev  goEvent
		key [2]string
	}
	var results []found
	for _, ln := range lines {
		var ev goEvent
		if !strings.HasPrefix(ln, "{") || json.Unmarshal([]byte(ln), &ev) != nil {
			write(output, "", ln+"\n")
			continue
		}
		key := [2]string{ev.Package, ev.Test}
		switch ev.Action {
		case "build-output":
			write(output, ev.ImportPath, ev.Output)
		case "output":
			write(output, ev.Package, ev.Output)
			if ev.Test != "" {
				if tests[key] == nil {
					tests[key] = &strings.Builder{}
				}
				tests[key].WriteString(ev.Output)
			}
		case "pass", "fail", "skip":
			if ev.Test != "" && !(mode == ModeBench && strings.HasPrefix(ev.Test, "Benchmark")) {
				results = append(results, found{ev, key})
			}
		}
	}
	for _, pkg := range packages {
		rep.RawOutput = append(rep.RawOutput, outputLines([]byte(output[pkg].String()))...)
	}

	index := indexGoTests(dir)
	for _, r := range results {
		name, _, _ := strings.Cut(r.ev.Test, "/")
		loc := index.find(name, r.ev.Package)
		u := UnitResult{
			Name: r.ev.Test, FilePath: loc.file, Line: loc.line, DurationMs: r.ev.Elapsed * 1000,
			Passed: r.ev.Action == "pass", Skipped: r.ev.Action == "skip",
		}
		if b := tests[r.key]; b != nil && !u.Passed {
			for _, ln := range strings.Split(b.String(), "\n") {
				if m := reGoTestLog.FindStringSubmatch(ln); m != nil {
					u.Details = m[3]
					if loc.file != "" {
						u.FilePath = filepath.Join(filepath.Dir(loc.file), filepath.Base(m[1]))
						u.Line, _ = strconv.Atoi(m[2])
					}
					break
				} else if strings.HasPrefix(ln, "panic:") {
					u.Details = ln
					break
				}
			}
		}
		rep.add(u)
	}

	var race []string
	inRace := false
	for _, ln := range rep.RawOutput {
		switch {
		case strings.Contains(ln, "WARNING: DATA RACE"):
			inRace, race = true, []string{strings.TrimSpace(ln)}
		case inRace && strings.HasPrefix(strings.TrimSpace(ln), "======"):
			rep.Races = append(rep.Races, race)
			inRace = false
		case inRace:
			race = append(race, ln)
		}
		m := reBenchLine.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		b := BenchResult{Name: m[1]}
		loc := index.find(reBenchName.FindString(b.Name), "")
		b.FilePath, b.Line = loc.file, loc.line
		b.N, _ = strconv.Atoi(m[2])
		b.NsPerOp, _ = strconv.ParseFloat(m[3], 64)
		if mm := reBenchMem.FindStringSubmatch(ln); mm != nil {
			b.HasMem = true
			b.BytesOp, _ = strconv.Atoi(mm[1])
			b.AllocsOp, _ = strconv.Atoi(mm[2])
		}
		rep.Benchmarks = append(rep.Benchmarks, b)
	}
}

type goLoc struct {
	file string
	line int
}

type goTestIndex map[string][]goLoc

// indexGoTests finds the test functions below dir.
func indexGoTests(dir string) goTestIndex {
	idx := make(goTestIndex)
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if name := d.Name(); p != dir && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		for i, ln := range strings.Split(string(src), "\n") {
			if m := reGoTestFunc.FindStringSubmatch(ln); m != nil {
				idx[m[1]] = append(idx[m[1]], goLoc{p, i + 1})
			}
		}
		return nil
	})
	return idx
}

// find locates a test of a package, given by import path.
func (idx goTestIndex) find(name, pkg string) goLoc {
	locs := idx[name]
	for _, l := range locs {
		if filepath.Base(filepath.Dir(l.file)) == path.Base(pkg) {
			return l
		}
	}
	if len(locs) == 1 {
		return locs[0]
	}
	return goLoc{}
}

// firstFuzzTarget returns a fuzz target of the package in dir; go test fuzzes one at a time.
func firstFuzzTarget(dir string) string {
	var names []string
	for name, locs := range indexGoTests(dir) {
		for _, l := range locs {
			if strings.HasPrefix(name, "Fuzz") && filepath.Dir(l.file) == dir {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// goProfileKind says how Go measures something, and how pprof is asked for it.
type goProfileKind struct {
	flag, title, unit, pprofUnit string
	extra                        []string
}

func goKind(mode ProfileMode) goProfileKind {
	switch mode {
	case ProfHeap:
		return goProfileKind{"-memprofile", "Memory allocated", "KB", "kb", []string{"-sample_index=alloc_space"}}
	case ProfMutex:
		return goProfileKind{"-mutexprofile", "Waiting for locks", "ms", "ms", nil}
	case ProfGoroutine:
		return goProfileKind{"-blockprofile", "Goroutines blocked", "ms", "ms", nil}
	}
	return goProfileKind{"-cpuprofile", "CPU time", "ms", "ms", nil}
}

func profileGo(ctx context.Context, req Request, mode ProfileMode) *FlameProfile {
	kind := goKind(mode)
	goBin := platform.ResolveTool("go")
	if goBin == "" {
		return noProfile("go is not installed — "+platform.InstallHint(), nil)
	}
	tmp, err := os.MkdirTemp("", "charm-prof-")
	if err != nil {
		return noProfile(err.Error(), nil)
	}
	defer os.RemoveAll(tmp)
	bin, prof := filepath.Join(tmp, "prof.test"+platform.ExeSuffix()), filepath.Join(tmp, "prof.out")

	dir := req.Root
	if strings.HasSuffix(req.File, ".go") {
		dir = filepath.Dir(req.File)
	}
	what := "go test -bench=. " + filepath.Base(dir)
	out, testErr := run(ctx, dir, nil, goBin, "test", "-bench=.", "-o", bin, kind.flag+"="+prof, ".")
	if st, err := os.Stat(prof); err != nil || st.Size() == 0 {
		if testErr == nil {
			return noProfile("Nothing to profile: "+filepath.Base(dir)+" has no tests or benchmarks", nil)
		}
		return noProfile(what+" failed", out)
	}
	return readGoProfile(ctx, dir, mode, what, "The tests ended before a sample was taken; a Benchmark runs long enough", bin, prof)
}

// ProfileFromTraces makes a profile of what `go tool pprof -traces -lines` printed for what.
func ProfileFromTraces(title, unit, what string, traces []string) *FlameProfile {
	root, samples := parsePprofTraces(traces, what)
	if samples == 0 {
		return noProfile("Nothing was measured", nil)
	}
	return newProfile(title, unit, fmt.Sprintf("%d stacks · %s", samples, what), root)
}

// parsePprofTraces builds a call tree from `go tool pprof -traces -lines`: blocks with a stack each,
// the value next to its innermost function.
func parsePprofTraces(lines []string, rootName string) (root *FlameNode, samples int) {
	root = &FlameNode{Name: rootName}
	var stack []string
	var value float64
	flush := func() {
		if len(stack) > 0 && value > 0 {
			n := root
			for i := len(stack) - 1; i >= 0; i-- {
				name, file, line, inline := parsePprofFrame(stack[i])
				known := len(n.Children)
				c := n.child(name)
				c.Inline = inline && (c.Inline || len(n.Children) > known)
				if line > 0 {
					if c.lines == nil {
						c.lines = make(map[int]float64)
					}
					c.File = file
					c.lines[line] += value
				}
				n = c
			}
			n.SelfVal += value
			samples++
		}
		stack, value = nil, 0
	}
	started := false
	for _, ln := range lines {
		if strings.HasPrefix(ln, "-----------+") {
			flush()
			started = true
			continue
		}
		if !started {
			continue
		}
		name := ""
		if m := rePprofTop.FindStringSubmatch(ln); m != nil && len(stack) == 0 {
			value, _ = strconv.ParseFloat(m[1], 64)
			name = m[2]
		} else if len(stack) > 0 {
			name = strings.TrimSpace(ln)
		}
		if name != "" { // the rest are labels
			stack = append(stack, name)
		}
	}
	flush()
	return root, samples
}

// parsePprofFrame reads a line of a stack: "pkg.fn /path/file.go:12 (inline)". The file may be missing.
func parsePprofFrame(s string) (name, file string, line int, inline bool) {
	s, inline = strings.CutSuffix(s, " (inline)")
	name = s
	depth := 0 // of brackets: a type parameter may have spaces, as in F[go.shape.interface { M() }]
	for i, c := range s {
		switch c {
		case '[', '{', '(':
			depth++
		case ']', '}', ')':
			depth--
		}
		if c == ' ' && depth <= 0 {
			name, file = s[:i], s[i+1:]
			break
		}
	}
	if i := strings.LastIndexByte(file, ':'); i > 0 {
		if n, err := strconv.Atoi(file[i+1:]); err == nil {
			file, line = file[:i], n
		}
	}
	return name, file, line, inline
}
