package testrunner

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/shabunin/enamisi/internal/debugger"
)

//go:embed scripts/suite.py
var pySuiteScript string

//go:embed scripts/profile.py
var pyProfileScript string

const (
	noPythonRace = "There is no data race detector for Python."
	noPythonFuzz = "Python has no fuzzer of its own; Hypothesis tests run with the unit tests."
)

// runPythonScript runs one of our scripts with the project's interpreter. The script writes its
// result to the file that is its first argument, so the output is that of the user's code.
func runPythonScript(ctx context.Context, req Request, script string, result any, args ...string) ([]string, error) {
	py, err := debugger.PythonFor(req.Root, req.File)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "charm-py-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	res := filepath.Join(tmp, "result.json")
	out, runErr := run(ctx, req.Root, []string{"PYTHONDONTWRITEBYTECODE=1"}, append([]string{py, "-c", script, res}, args...)...)
	data, err := os.ReadFile(res)
	if err != nil {
		if runErr == nil {
			runErr = err
		}
		return out, runErr
	}
	return out, json.Unmarshal(data, result)
}

func runPythonSuite(ctx context.Context, req Request, mode TestMode) *SuiteReport {
	switch mode {
	case ModeRace:
		return note(noPythonRace)
	case ModeFuzz:
		return note(noPythonFuzz)
	}
	var res struct {
		Runner string
		Units  []struct {
			Name, File, Outcome, Details string
			Line                         int
			Ms                           float64
		}
		Benchmarks []struct {
			Name, File string
			Line, N    int
			NsOp       float64 `json:"ns_op"`
		}
		Coverage []struct {
			File, Func       string
			Line, Stmts, Cov int
			Lines, Hit       []int // the lines of its statements, and those of them that ran
		}
	}
	out, err := runPythonScript(ctx, req, pySuiteScript, &res, string(mode), req.Root, req.File, req.Filter)
	rep := &SuiteReport{Command: res.Runner, RawOutput: out, Passed: err == nil}
	if err != nil {
		rep.Note = "The tests did not run: " + exitText(err)
		return rep
	}
	for _, u := range res.Units {
		rep.add(UnitResult{
			Name: u.Name, FilePath: u.File, Line: u.Line, DurationMs: u.Ms, Details: u.Details,
			Passed: u.Outcome == "passed", Skipped: u.Outcome == "skipped",
		})
	}
	for _, b := range res.Benchmarks {
		rep.Benchmarks = append(rep.Benchmarks, BenchResult{Name: b.Name, FilePath: b.File, Line: b.Line, N: b.N, NsPerOp: b.NsOp})
	}
	covered, statements := 0, 0
	for _, c := range res.Coverage {
		for _, line := range c.Lines {
			rep.mark(c.File, line, slices.Contains(c.Hit, line))
		}
		covered += c.Cov
		statements += c.Stmts
		rep.Coverage = append(rep.Coverage, CoverFunc{
			FilePath: c.File, FuncName: c.Func, Line: c.Line, Statements: c.Stmts, Covered: c.Cov, Pct: 100 * float64(c.Cov) / float64(c.Stmts),
		})
	}
	if statements > 0 {
		rep.TotalCoverage = 100 * float64(covered) / float64(statements)
	}
	rep.Passed = rep.TotalFailed == 0
	called := ""
	if req.Filter != "" {
		called = " called " + req.Filter
	}
	switch {
	case mode == ModeBench && len(rep.Benchmarks) == 0 && len(rep.Units) == 0:
		rep.Note = "No bench_* functions" + called
	case mode != ModeBench && len(rep.Units) == 0:
		rep.Note = "No tests" + called
	}
	return rep
}

func profilePython(ctx context.Context, req Request, mode ProfileMode) *FlameProfile {
	title, unit, scale := "Python time, every call", "ms", 1e-6
	switch mode {
	case ProfHeap:
		title, unit, scale = "Python memory held at exit", "KB", 1.0/1024
	case ProfMutex, ProfGoroutine:
		return noProfile("Python does not report waiting for locks.", nil)
	}
	var res struct {
		Note  string
		Nodes []struct {
			Parent int // index in Nodes; -1 is the root
			Name   string
			File   string
			Line   int
			Value  float64
		}
	}
	what := "time"
	if mode == ProfHeap {
		what = "heap"
	}
	out, err := runPythonScript(ctx, req, pyProfileScript, &res, what, req.File)
	if err != nil {
		return noProfile("Python stopped before it could be measured: "+exitText(err), out)
	}
	root := &FlameNode{Name: filepath.Base(req.File)}
	nodes := make([]*FlameNode, len(res.Nodes))
	for i, n := range res.Nodes {
		where := ""
		if n.File != "" {
			where = filepath.Base(n.File) + ":" + strconv.Itoa(n.Line)
		}
		nodes[i] = &FlameNode{Name: n.Name, FileLine: where, SelfVal: n.Value * scale}
		parent := root
		if n.Parent >= 0 && n.Parent < i {
			parent = nodes[n.Parent]
		}
		parent.Children = append(parent.Children, nodes[i])
	}
	return newProfile(title, unit, res.Note, root)
}
