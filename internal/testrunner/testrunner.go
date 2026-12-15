// Package testrunner runs the tests, benchmarks and profilers of each language's own toolchain.
package testrunner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/cbuild"
	"github.com/shabunin/enamisi/internal/platform"
)

// TestMode selects what the Tests panel runs.
type TestMode string

const (
	ModeUnit  TestMode = "unit"
	ModeBench TestMode = "bench"
	ModeRace  TestMode = "race"
	ModeFuzz  TestMode = "fuzz"
	ModeCover TestMode = "cover"
)

// Request says what to test or profile.
type Request struct {
	Root   string        // project directory
	File   string        // active file; its language decides which tools run
	Filter string        // only the test, benchmark or fuzz target of this name
	Fuzz   time.Duration // how long to fuzz
}

// lang is the language of the active file, or that of the project while another kind of file is open.
func (r Request) lang() analysis.Lang {
	lang := analysis.DetectLang(r.File)
	if lang != analysis.LangOther {
		return lang
	}
	if cbuild.IsBuildFile(r.File) {
		return analysis.LangC
	}
	for _, m := range []struct {
		file string
		lang analysis.Lang
	}{{"go.mod", analysis.LangGo}, {"pyproject.toml", analysis.LangPython}, {"setup.py", analysis.LangPython}, {"requirements.txt", analysis.LangPython}} {
		if _, err := os.Stat(filepath.Join(r.Root, m.file)); err == nil {
			return m.lang
		}
	}
	return lang
}

// UnitResult is the outcome of one test.
type UnitResult struct {
	Name       string
	FilePath   string // where the test is, or where it failed; may be unknown
	Line       int
	Passed     bool
	Skipped    bool
	DurationMs float64
	Details    string
}

// BenchResult is one benchmark measurement.
type BenchResult struct {
	Name     string
	FilePath string
	Line     int
	N        int
	NsPerOp  float64
	HasMem   bool // BytesOp and AllocsOp were measured
	BytesOp  int
	AllocsOp int
}

// FuzzResult summarizes a fuzzing session.
type FuzzResult struct {
	Name        string
	Execs       int
	Interesting int // inputs found that reach new code
	Passed      bool
}

// CoverFunc is the coverage of one function.
type CoverFunc struct {
	FilePath   string
	FuncName   string
	Line       int
	Statements int // zero if only the percentage is known
	Covered    int
	Pct        float64
}

// SuiteReport is the result of a run.
type SuiteReport struct {
	Mode          TestMode
	Command       string
	Passed        bool
	Note          string // why there are no results, if there are none
	DurationMs    float64
	TotalPassed   int
	TotalFailed   int
	TotalSkipped  int
	Units         []UnitResult
	Benchmarks    []BenchResult
	Races         [][]string // the detector's reports
	Fuzzes        []FuzzResult
	Coverage      []CoverFunc
	TotalCoverage float64
	Lines         map[string]map[int]Cover // of each file that the coverage was measured of, which lines ran
	RawOutput     []string
}

func (r *SuiteReport) add(u UnitResult) {
	switch {
	case u.Skipped:
		r.TotalSkipped++
	case u.Passed:
		r.TotalPassed++
	default:
		r.TotalFailed++
	}
	r.Units = append(r.Units, u)
}

// Summary is the one-line outcome.
func (r *SuiteReport) Summary() string {
	if r.Note != "" {
		return r.Note
	}
	var parts []string
	if n := r.TotalFailed; n > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", n))
	}
	if n := r.TotalPassed; n > 0 {
		parts = append(parts, fmt.Sprintf("%d passed", n))
	}
	if n := r.TotalSkipped; n > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", n))
	}
	switch r.Mode {
	case ModeBench:
		if len(r.Benchmarks) > 0 {
			parts = append(parts, fmt.Sprintf("%d measured", len(r.Benchmarks)))
		}
	case ModeRace:
		if n := len(r.Races); n > 0 {
			parts = append(parts, fmt.Sprintf("%d data races", n))
		} else if r.Passed {
			parts = append(parts, "no data races")
		}
	case ModeCover:
		parts = append(parts, fmt.Sprintf("%.1f%% of statements covered", r.TotalCoverage))
	case ModeFuzz:
		if r.Passed {
			parts = append(parts, "no failing input found")
		}
	}
	if !r.Passed && r.TotalFailed == 0 {
		parts = append([]string{"failed"}, parts...)
	}
	if len(parts) == 0 {
		parts = append(parts, "ok")
	}
	return strings.Join(parts, ", ")
}

// Run runs the tests of the language of req.File.
func Run(ctx context.Context, req Request, mode TestMode) *SuiteReport {
	start := time.Now()
	var rep *SuiteReport
	switch req.lang() {
	case analysis.LangPython:
		rep = runPythonSuite(ctx, req, mode)
	case analysis.LangC:
		rep = runCSuite(ctx, req, mode)
	case analysis.LangASM:
		rep = runAsmSuite(ctx, req, mode)
	case analysis.LangGo:
		rep = runGoSuite(ctx, req, mode)
	default:
		rep = note("Open a source file to test it")
	}
	rep.Mode = mode
	rep.DurationMs = float64(time.Since(start).Microseconds()) / 1000
	if ctx.Err() != nil {
		rep.Passed, rep.Note = false, "cancelled"
	}
	return rep
}

// Profile measures where the program or the tests of req.File spend their time or memory.
func Profile(ctx context.Context, req Request, mode ProfileMode) *FlameProfile {
	var p *FlameProfile
	switch req.lang() {
	case analysis.LangPython:
		p = profilePython(ctx, req, mode)
	case analysis.LangC:
		p = profileC(ctx, req, mode)
	case analysis.LangASM:
		p = profileAsm(ctx, req, mode)
	case analysis.LangGo:
		p = profileGo(ctx, req, mode)
	default:
		p = noProfile("Open a source file to profile it", nil)
	}
	p.Mode = mode
	if ctx.Err() != nil {
		return &FlameProfile{Mode: mode, Title: "Cancelled"}
	}
	return p
}

// Describe returns the command a mode runs for a file and what it does.
func Describe(mode TestMode, file string) (command, what string) {
	base := filepath.Base(file)
	switch analysis.DetectLang(file) {
	case analysis.LangPython:
		switch mode {
		case ModeBench:
			return "timeit " + base, "Times the bench_* functions of this file."
		case ModeRace:
			return "", noPythonRace
		case ModeFuzz:
			return "", noPythonFuzz
		case ModeCover:
			return "unittest or pytest, traced", "Runs the tests and measures which lines they execute."
		}
		return "pytest or unittest", "Runs the tests of this file, or of the project if it has none."
	case analysis.LangC:
		switch mode {
		case ModeBench:
			return "cc -O2 " + base, "Times complete runs of the program."
		case ModeRace:
			return "cc -fsanitize=thread " + base, "Runs the program under ThreadSanitizer."
		case ModeFuzz:
			return "clang -fsanitize=fuzzer,address " + base, "Fuzzes LLVMFuzzerTestOneInput with libFuzzer."
		case ModeCover:
			return "gcc --coverage " + base + " && gcov", "Runs the program and measures which lines it executes."
		}
		return "make test, or cc " + base, "Runs the project's test target, or the program: exit status 0 passes."
	case analysis.LangASM:
		switch mode {
		case ModeBench:
			return "as + ld " + base, "Times complete runs of the program."
		case ModeRace, ModeFuzz, ModeCover:
			return "", noAsm
		}
		return "as + ld " + base, "Runs the program: exit status 0 passes."
	}
	switch mode {
	case ModeBench:
		return "go test -run=^$ -bench=. -benchmem", "Runs Benchmark* functions."
	case ModeRace:
		return "go test -race", "Runs the tests with the race detector."
	case ModeFuzz:
		return "go test -fuzz", "Fuzzes a Fuzz* target of the active package."
	case ModeCover:
		return "go test -coverprofile && go tool cover -func", "Measures the statement coverage of each function."
	}
	return "go test", "Runs all Test* and Example* functions."
}

// note is the report of a run that did not happen.
func note(format string, args ...any) *SuiteReport {
	return &SuiteReport{Note: fmt.Sprintf(format, args...)}
}

// run executes a command and returns its output, with standard error, as lines.
func run(ctx context.Context, dir string, env []string, argv ...string) ([]string, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	platform.ConfigureProcessGroup(cmd)
	out, err := cmd.CombinedOutput()
	return outputLines(out), err
}

func outputLines(out []byte) []string {
	out = bytes.TrimRight(out, "\r\n \t")
	if len(out) == 0 {
		return nil
	}
	return strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
}

// exitText describes how a command ended.
func exitText(err error) string {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return "exit status 0"
	case errors.As(err, &ee) && runtime.GOOS == "windows":
		return platform.ExitText(ee.ExitCode())
	case errors.As(err, &ee):
		return ee.String()
	}
	return err.Error()
}
