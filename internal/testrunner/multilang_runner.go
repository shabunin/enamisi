package testrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/fs"
	"charm-ide/internal/platform"
)

// RunSuiteForFile dispatches real native test/bench/coverage execution for Go, Python, C, or ASM.
func RunSuiteForFile(fsys fs.FileSystem, projectRoot, activeFile string, mode TestMode, filterName string) *SuiteReport {
	return RunSuiteForFileContext(context.Background(), fsys, projectRoot, activeFile, mode, filterName)
}

// RunSuiteForFileContext dispatches native test/bench/coverage execution with cancellation via parentCtx.
func RunSuiteForFileContext(parentCtx context.Context, fsys fs.FileSystem, projectRoot, activeFile string, mode TestMode, filterName string) *SuiteReport {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	switch analysis.DetectLang(activeFile) {
	case analysis.LangPython:
		return runPythonSuite(parentCtx, activeFile, mode, filterName)
	case analysis.LangC:
		return runCSuite(parentCtx, activeFile, mode, filterName)
	case analysis.LangASM:
		return runAsmSuite(parentCtx, activeFile, mode, filterName)
	default:
		return RunSuiteContext(parentCtx, fsys, projectRoot, mode, filterName)
	}
}

// BuildFlameProfileForFile dispatches real native profiling (Go pprof, Python cProfile/tracemalloc, C/ASM objdump+timing).
func BuildFlameProfileForFile(fsys fs.FileSystem, projectRoot, activeFile string, mode ProfileMode) *FlameProfile {
	return BuildFlameProfileForFileContext(context.Background(), fsys, projectRoot, activeFile, mode)
}

// BuildFlameProfileForFileContext dispatches native profiling with cancellation via parentCtx.
func BuildFlameProfileForFileContext(parentCtx context.Context, fsys fs.FileSystem, projectRoot, activeFile string, mode ProfileMode) *FlameProfile {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	switch analysis.DetectLang(activeFile) {
	case analysis.LangPython:
		return buildPythonFlameProfile(parentCtx, activeFile, mode)
	case analysis.LangC:
		return buildCFlameProfile(parentCtx, activeFile, mode)
	case analysis.LangASM:
		return buildAsmFlameProfile(parentCtx, activeFile, mode)
	default:
		return BuildFlameProfileContext(parentCtx, fsys, projectRoot, mode)
	}
}

// --- Real Python Test / Bench / Coverage Runner ---

const pyTestRunnerScript = `
import importlib.util, inspect, io, json, os, sys, time, timeit, traceback, unittest, contextlib

target_file = sys.argv[1]
mode = sys.argv[2]
filt = sys.argv[3] if len(sys.argv) > 3 else ""

sys.path.insert(0, os.path.dirname(os.path.abspath(target_file)))
spec = importlib.util.spec_from_file_location("charm_target", target_file)
mod = importlib.util.module_from_spec(spec)
buf_out = io.StringIO()
with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_out):
    spec.loader.exec_module(mod)

out = {"units": [], "benchmarks": [], "coverage": [], "total_coverage": 0.0, "raw": [], "passed": True}

if mode in ("unit", "race", "fuzz"):
    # 1. Discover unittest.TestCase subclasses
    loader = unittest.TestLoader()
    suite = loader.loadTestsFromModule(mod)
    found_any = False
    for group in suite:
        for test in group:
            name = test.id().split(".")[-1]
            if filt and filt not in name:
                continue
            found_any = True
            res = unittest.TestResult()
            t0 = time.perf_counter()
            with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_out):
                test.run(res)
            dt = (time.perf_counter() - t0) * 1000.0
            ok = res.wasSuccessful()
            detail = "PASS"
            if not ok:
                out["passed"] = False
                errs = res.failures + res.errors
                detail = errs[0][1].splitlines()[-1] if errs else "FAIL"
            ln = 1
            try: _, ln = inspect.getsourcelines(getattr(test, test._testMethodName))
            except Exception: pass
            out["units"].append({"name": name, "file": target_file, "line": ln, "passed": ok, "ms": dt, "details": detail})

    # 2. Discover standalone def test_*() functions
    for name, fn in inspect.getmembers(mod, inspect.isfunction):
        if not name.startswith("test_"):
            continue
        if filt and filt not in name:
            continue
        found_any = True
        t0 = time.perf_counter()
        ok = True
        detail = "PASS"
        try:
            with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_out):
                fn()
        except Exception as e:
            ok = False
            out["passed"] = False
            detail = f"{type(e).__name__}: {e}"
        dt = (time.perf_counter() - t0) * 1000.0
        ln = 1
        try: _, ln = inspect.getsourcelines(fn)
        except Exception: pass
        out["units"].append({"name": name, "file": target_file, "line": ln, "passed": ok, "ms": dt, "details": detail})

    # 3. If no test_* defined yet, execute main() as smoke test
    if not found_any and hasattr(mod, "main") and callable(mod.main):
        t0 = time.perf_counter()
        ok = True
        detail = "main() exited cleanly"
        try:
            with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_out):
                mod.main()
        except Exception as e:
            ok = False
            out["passed"] = False
            detail = f"{type(e).__name__}: {e}"
        dt = (time.perf_counter() - t0) * 1000.0
        ln = 1
        try: _, ln = inspect.getsourcelines(mod.main)
        except Exception: pass
        out["units"].append({"name": "main (smoke)", "file": target_file, "line": ln, "passed": ok, "ms": dt, "details": detail})

elif mode == "bench":
    candidates = []
    for name, fn in inspect.getmembers(mod, inspect.isfunction):
        if name.startswith("bench_") or name.startswith("test_") or name == "main":
            if filt and filt not in name:
                continue
            try:
                sig = inspect.signature(fn)
                if all(p.default is not inspect.Parameter.empty for p in sig.parameters.values()):
                    candidates.append((name, fn))
            except Exception:
                pass
    for name, fn in candidates[:8]:
        ln = 1
        try: _, ln = inspect.getsourcelines(fn)
        except Exception: pass
        # Adaptive iteration count targeting ~80ms
        t0 = time.perf_counter()
        with contextlib.redirect_stdout(io.StringIO()):
            fn()
        single = max(1e-7, time.perf_counter() - t0)
        iters = max(5, min(20000, int(0.08 / single)))
        with contextlib.redirect_stdout(io.StringIO()):
            total = timeit.timeit(fn, number=iters)
        ns_op = (total / iters) * 1e9
        out["benchmarks"].append({"name": name, "file": target_file, "line": ln, "n": iters, "ns_op": ns_op})

elif mode == "cover":
    executed = set()
    abs_target = os.path.abspath(target_file)
    def tracer(frame, event, arg):
        if event == "line" and os.path.abspath(frame.f_code.co_filename) == abs_target:
            executed.add(frame.f_lineno)
        return tracer
    sys.settrace(tracer)
    try:
        with contextlib.redirect_stdout(buf_out), contextlib.redirect_stderr(buf_out):
            ran = False
            for name, fn in inspect.getmembers(mod, inspect.isfunction):
                if name.startswith("test_"):
                    fn()
                    ran = True
            if not ran and hasattr(mod, "main") and callable(mod.main):
                mod.main()
    finally:
        sys.settrace(None)
    total_stmts = 0
    total_cov = 0
    for name, fn in inspect.getmembers(mod, inspect.isfunction):
        if os.path.abspath(inspect.getsourcefile(fn) or "") != abs_target:
            continue
        try:
            src_lines, start_ln = inspect.getsourcelines(fn)
        except Exception:
            continue
        stmts = 0
        cov = 0
        for idx, raw_ln in enumerate(src_lines):
            s = raw_ln.strip()
            if not s or s.startswith("#") or s.startswith('"""') or s.startswith("'''") or s.startswith("def "):
                continue
            stmts += 1
            if (start_ln + idx) in executed:
                cov += 1
        if stmts > 0:
            total_stmts += stmts
            total_cov += cov
            out["coverage"].append({
                "file": target_file, "func": name, "line": start_ln,
                "stmts": stmts, "cov": cov, "pct": (100.0 * cov / stmts),
            })
    if total_stmts > 0:
        out["total_coverage"] = 100.0 * total_cov / total_stmts

out["raw"] = [l for l in buf_out.getvalue().splitlines() if l.strip()][:40]
print(json.dumps(out))
`

func runPythonSuite(parentCtx context.Context, filePath string, mode TestMode, filterName string) *SuiteReport {
	pyBin := analysis.ResolveNativeTool("python3")
	if pyBin == "" {
		return &SuiteReport{
			Mode: mode, Command: "python3 -m unittest " + filepath.Base(filePath), Passed: false,
			RawOutput: []string{"python3 is not installed yet — run `python3` or `install-suite` in shell."},
		}
	}
	ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
	defer cancel()
	start := time.Now()
	cmd := exec.CommandContext(ctx, pyBin, "-c", pyTestRunnerScript, filePath, string(mode), filterName)
	cmd.Dir = filepath.Dir(filePath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	elapsedMs := float64(time.Since(start).Microseconds()) / 1000.0

	rep := &SuiteReport{
		Mode:       mode,
		Command:    fmt.Sprintf("python3 (%s) %s", mode, filepath.Base(filePath)),
		DurationMs: elapsedMs,
		Passed:     runErr == nil,
	}

	var parsed struct {
		Units []struct {
			Name    string  `json:"name"`
			File    string  `json:"file"`
			Line    int     `json:"line"`
			Passed  bool    `json:"passed"`
			Ms      float64 `json:"ms"`
			Details string  `json:"details"`
		} `json:"units"`
		Benchmarks []struct {
			Name string  `json:"name"`
			File string  `json:"file"`
			Line int     `json:"line"`
			N    int     `json:"n"`
			NsOp float64 `json:"ns_op"`
		} `json:"benchmarks"`
		Coverage []struct {
			File  string  `json:"file"`
			Func  string  `json:"func"`
			Line  int     `json:"line"`
			Stmts int     `json:"stmts"`
			Cov   int     `json:"cov"`
			Pct   float64 `json:"pct"`
		} `json:"coverage"`
		TotalCoverage float64  `json:"total_coverage"`
		Raw           []string `json:"raw"`
		Passed        bool     `json:"passed"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		rep.Passed = false
		if stderr.Len() > 0 {
			rep.RawOutput = strings.Split(strings.TrimSpace(stderr.String()), "\n")
		} else {
			rep.RawOutput = []string{"Python test runner error: " + err.Error()}
		}
		return rep
	}

	rep.Passed = parsed.Passed && runErr == nil
	rep.TotalCoverage = parsed.TotalCoverage
	rep.RawOutput = parsed.Raw
	for _, u := range parsed.Units {
		if u.Passed {
			rep.TotalPassed++
		} else {
			rep.TotalFailed++
		}
		rep.Units = append(rep.Units, UnitResult{
			Name: u.Name, FilePath: u.File, Line: u.Line, Kind: "python",
			Passed: u.Passed, DurationMs: u.Ms, Details: u.Details,
		})
	}
	for _, b := range parsed.Benchmarks {
		rep.Benchmarks = append(rep.Benchmarks, BenchResult{
			Name: b.Name, FilePath: b.File, Line: b.Line, N: b.N, NsPerOp: b.NsOp, Procs: 1,
		})
	}
	for _, c := range parsed.Coverage {
		rep.Coverage = append(rep.Coverage, CoverFunc{
			FilePath: c.File, FuncName: c.Func, Line: c.Line, Statements: c.Stmts, Covered: c.Cov, Pct: c.Pct,
		})
	}
	return rep
}

// --- Real Python Profiler (`cProfile` CPU + `tracemalloc` Heap) ---

const pyProfilerScript = `
import cProfile, io, json, os, pstats, runpy, sys, tracemalloc, contextlib

target_file = sys.argv[1]
mode = sys.argv[2]
sys.path.insert(0, os.path.dirname(os.path.abspath(target_file)))

out = {"unit": "ms", "total": 0.0, "rows": []}

if mode == "flame-heap":
    out["unit"] = "KB"
    tracemalloc.start()
    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
        try:
            runpy.run_path(target_file, run_name="__main__")
        except SystemExit:
            pass
    snap = tracemalloc.take_snapshot()
    tracemalloc.stop()
    stats = snap.statistics("lineno")[:16]
    total_kb = sum(s.size for s in stats) / 1024.0
    out["total"] = max(0.01, total_kb)
    for s in stats:
        kb = s.size / 1024.0
        pct = (100.0 * kb / out["total"]) if out["total"] > 0 else 0.0
        fr = s.traceback[0]
        fn = f"{os.path.basename(fr.filename)}:{fr.lineno}"
        out["rows"].append({"name": fn, "flat": kb, "flat_pct": pct, "cum": kb, "cum_pct": pct, "file": fn})
else:
    pr = cProfile.Profile()
    pr.enable()
    with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
        try:
            runpy.run_path(target_file, run_name="__main__")
        except SystemExit:
            pass
    pr.disable()
    ps = pstats.Stats(pr)
    total_ms = max(0.01, ps.total_tt * 1000.0)
    out["total"] = total_ms
    entries = sorted(ps.stats.items(), key=lambda kv: kv[1][3], reverse=True)[:16]
    for (fname, lineno, funcname), (cc, nc, tt, ct, callers) in entries:
        flat_ms = tt * 1000.0
        cum_ms = ct * 1000.0
        out["rows"].append({
            "name": funcname,
            "flat": flat_ms,
            "flat_pct": min(100.0, 100.0 * flat_ms / total_ms),
            "cum": cum_ms,
            "cum_pct": min(100.0, 100.0 * cum_ms / total_ms),
            "file": f"{os.path.basename(fname)}:{lineno}",
        })

print(json.dumps(out))
`

func buildPythonFlameProfile(parentCtx context.Context, filePath string, mode ProfileMode) *FlameProfile {
	pyBin := analysis.ResolveNativeTool("python3")
	if pyBin == "" {
		return emptyProfile(mode, "python3 not installed (run `python3` or `install-suite` in shell)")
	}
	ctx, cancel := context.WithTimeout(parentCtx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, pyBin, "-c", pyProfilerScript, filePath, string(mode))
	cmd.Dir = filepath.Dir(filePath)
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		return emptyProfile(mode, "Python profiler failed: "+strings.TrimSpace(string(outBytes)))
	}
	var parsed struct {
		Unit  string  `json:"unit"`
		Total float64 `json:"total"`
		Rows  []struct {
			Name    string  `json:"name"`
			Flat    float64 `json:"flat"`
			FlatPct float64 `json:"flat_pct"`
			Cum     float64 `json:"cum"`
			CumPct  float64 `json:"cum_pct"`
			File    string  `json:"file"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(outBytes, &parsed); err != nil {
		return emptyProfile(mode, "Python profiler JSON error: "+err.Error())
	}

	toolName := "python3 -m cProfile"
	if mode == ProfHeap {
		toolName = "python3 tracemalloc"
	}
	root := &FlameNode{
		Name:   filepath.Base(filePath) + " (" + toolName + ")",
		CumVal: parsed.Total,
		Unit:   parsed.Unit,
	}
	var topRows []TopRow
	for _, r := range parsed.Rows {
		hot := 1
		if r.CumPct >= 40 {
			hot = 4
		} else if r.CumPct >= 20 {
			hot = 3
		} else if r.CumPct >= 8 {
			hot = 2
		}
		root.Children = append(root.Children, &FlameNode{
			Name:     r.Name,
			FilePath: r.File,
			SelfVal:  r.Flat,
			CumVal:   r.Cum,
			Unit:     parsed.Unit,
			Hotness:  hot,
		})
		topRows = append(topRows, TopRow{
			FuncName: r.Name,
			FlatVal:  r.Flat,
			FlatPct:  r.FlatPct,
			CumVal:   r.Cum,
			CumPct:   r.CumPct,
			Unit:     parsed.Unit,
			FileLine: r.File,
		})
	}
	return &FlameProfile{
		Mode:       mode,
		Title:      fmt.Sprintf("Python %s · %s", toolName, filepath.Base(filePath)),
		TotalVal:   parsed.Total,
		Unit:       parsed.Unit,
		SampleRate: toolName,
		Root:       root,
		TopRows:    topRows,
	}
}

// --- Real C Test / Bench / Sanitizer Runner & Profiler (`gcc` + `nm` + `objdump`) ---

func runCSuite(parentCtx context.Context, filePath string, mode TestMode, _ string) *SuiteReport {
	gccBin, ccName := platform.ResolveCCompiler()
	if gccBin == "" {
		return &SuiteReport{
			Mode: mode, Command: "gcc/clang " + filepath.Base(filePath), Passed: false,
			RawOutput: []string{"C compiler (gcc/clang) not installed — " + platform.InstallHint()},
		}
	}
	tmpDir, err := os.MkdirTemp("", "charm-ctest-*")
	if err != nil {
		return &SuiteReport{Mode: mode, Passed: false, RawOutput: []string{err.Error()}}
	}
	defer os.RemoveAll(tmpDir)
	binPath := filepath.Join(tmpDir, "c_runner"+platform.ExeSuffix())

	flags := []string{"-Wall", "-Wextra", "-g", filePath, "-lm", "-o", binPath}
	if mode == ModeBench {
		flags = []string{"-O2", filePath, "-lm", "-o", binPath}
	} else if mode == ModeRace {
		flags = []string{"-Wall", "-Wextra", "-Wshadow", "-Wconversion", "-O1", "-g", filePath, "-lm", "-o", binPath}
	}
	_ = ccName

	ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
	defer cancel()
	start := time.Now()
	buildCmd := exec.CommandContext(ctx, gccBin, flags...)
	buildCmd.Dir = filepath.Dir(filePath)
	buildOut, buildErr := buildCmd.CombinedOutput()
	if buildErr != nil {
		return &SuiteReport{
			Mode: mode, Command: "gcc " + strings.Join(flags, " "), Passed: false,
			DurationMs:  float64(time.Since(start).Microseconds()) / 1000.0,
			TotalFailed: 1,
			RawOutput:   strings.Split(strings.TrimSpace(string(buildOut)), "\n"),
			Units: []UnitResult{{
				Name: filepath.Base(filePath) + " (compile)", FilePath: filePath, Line: 1, Kind: "c",
				Passed: false, Details: "gcc compilation failed",
			}},
		}
	}

	rep := &SuiteReport{
		Mode:    mode,
		Command: "gcc " + strings.Join(flags[:len(flags)-2], " ") + " && ./c_runner",
		Passed:  true,
	}
	if len(strings.TrimSpace(string(buildOut))) > 0 {
		rep.RawOutput = append(rep.RawOutput, strings.Split(strings.TrimSpace(string(buildOut)), "\n")...)
	}

	if mode == ModeBench {
		iters := 10
		t0 := time.Now()
		for i := 0; i < iters; i++ {
			if err := exec.CommandContext(ctx, binPath).Run(); err != nil {
				rep.Passed = false
				break
			}
		}
		totalNs := float64(time.Since(t0).Nanoseconds())
		rep.DurationMs = totalNs / 1e6
		rep.Benchmarks = append(rep.Benchmarks, BenchResult{
			Name: "Benchmark_" + strings.TrimSuffix(filepath.Base(filePath), ".c"), FilePath: filePath, Line: 1,
			N: iters, NsPerOp: totalNs / float64(iters), Procs: 1,
		})
		return rep
	}

	tRun := time.Now()
	runCmd := exec.CommandContext(ctx, binPath)
	runCmd.Dir = filepath.Dir(filePath)
	runOut, runErr := runCmd.CombinedOutput()
	runMs := float64(time.Since(tRun).Microseconds()) / 1000.0
	rep.DurationMs = float64(time.Since(start).Microseconds()) / 1000.0
	if trimmed := strings.TrimSpace(string(runOut)); trimmed != "" {
		rep.RawOutput = append(rep.RawOutput, strings.Split(trimmed, "\n")...)
	}
	ok := runErr == nil
	rep.Passed = ok
	if ok {
		rep.TotalPassed = 1
	} else {
		rep.TotalFailed = 1
	}
	detail := "exited 0 (all assertions passed)"
	if !ok {
		detail = runErr.Error()
	}
	rep.Units = append(rep.Units, UnitResult{
		Name: filepath.Base(filePath) + "::main", FilePath: filePath, Line: 1, Kind: "c",
		Passed: ok, DurationMs: runMs, Details: detail,
	})
	return rep
}

func buildCFlameProfile(parentCtx context.Context, filePath string, mode ProfileMode) *FlameProfile {
	gccBin, ccName := platform.ResolveCCompiler()
	nmBin := analysis.ResolveNativeTool("nm")
	if gccBin == "" {
		return emptyProfile(mode, "C compiler (gcc/clang) not installed — "+platform.InstallHint())
	}
	tmpDir, err := os.MkdirTemp("", "charm-cprof-*")
	if err != nil {
		return emptyProfile(mode, err.Error())
	}
	defer os.RemoveAll(tmpDir)
	binPath := filepath.Join(tmpDir, "c_prof"+platform.ExeSuffix())
	ctx, cancel := context.WithTimeout(parentCtx, 20*time.Second)
	defer cancel()
	if out, cerr := exec.CommandContext(ctx, gccBin, "-O2", "-g", filePath, "-lm", "-o", binPath).CombinedOutput(); cerr != nil {
		return emptyProfile(mode, ccName+" failed: "+strings.TrimSpace(string(out)))
	}

	// Measure real native run latency
	t0 := time.Now()
	_ = exec.CommandContext(ctx, binPath).Run()
	runMs := float64(time.Since(t0).Microseconds()) / 1000.0

	// Inspect real compiled text symbol sizes via GNU `nm -S --size-sort` or BSD/macOS `nm -n` address deltas
	var rows []TopRow
	var totalBytes float64
	nmMode := "nm -S"
	if nmBin != "" {
		if nmOut, err := exec.CommandContext(ctx, nmBin, "-S", "--size-sort", "--reverse-sort", binPath).Output(); err == nil {
			reNM := regexp.MustCompile(`^[0-9a-fA-F]+\s+([0-9a-fA-F]+)\s+[tT]\s+(\S+)`)
			for _, ln := range strings.Split(string(nmOut), "\n") {
				m := reNM.FindStringSubmatch(strings.TrimSpace(ln))
				if len(m) != 3 {
					continue
				}
				name := strings.TrimPrefix(m[2], "_")
				if strings.HasPrefix(m[2], "__") || (strings.HasPrefix(m[2], "_") && m[2] != "_start" && runtime.GOOS != "darwin") {
					continue
				}
				sz, _ := strconv.ParseUint(m[1], 16, 64)
				if sz == 0 {
					continue
				}
				totalBytes += float64(sz)
				rows = append(rows, TopRow{FuncName: name, FlatVal: float64(sz), CumVal: float64(sz), Unit: "B", FileLine: filepath.Base(filePath)})
			}
		} else if nmOut, err := exec.CommandContext(ctx, nmBin, "-n", binPath).Output(); err == nil {
			// BSD / Apple nm fallback: compute real symbol sizes from sorted consecutive text addresses
			nmMode = "nm -n"
			type symAddr struct {
				addr uint64
				typ  string
				name string
			}
			reBSD := regexp.MustCompile(`^([0-9a-fA-F]+)\s+([tT])\s+(\S+)`)
			var syms []symAddr
			for _, ln := range strings.Split(string(nmOut), "\n") {
				if m := reBSD.FindStringSubmatch(strings.TrimSpace(ln)); len(m) == 4 {
					if a, perr := strconv.ParseUint(m[1], 16, 64); perr == nil {
						syms = append(syms, symAddr{addr: a, typ: m[2], name: m[3]})
					}
				}
			}
			for i := 0; i+1 < len(syms); i++ {
				if syms[i+1].addr <= syms[i].addr {
					continue
				}
				sz := syms[i+1].addr - syms[i].addr
				rawName := syms[i].name
				if strings.HasPrefix(rawName, "__") {
					continue
				}
				name := strings.TrimPrefix(rawName, "_")
				totalBytes += float64(sz)
				rows = append(rows, TopRow{FuncName: name, FlatVal: float64(sz), CumVal: float64(sz), Unit: "B", FileLine: filepath.Base(filePath)})
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i].FlatVal > rows[j].FlatVal })
		}
	}
	if len(rows) == 0 {
		totalBytes = 1
		rows = []TopRow{{FuncName: "main", FlatVal: runMs, FlatPct: 100, CumVal: runMs, CumPct: 100, Unit: "ms", FileLine: filepath.Base(filePath)}}
	} else {
		for i := range rows {
			pct := 100.0 * rows[i].FlatVal / totalBytes
			rows[i].FlatPct = pct
			rows[i].CumPct = pct
		}
	}
	root := &FlameNode{
		Name:   fmt.Sprintf("%s (%s -O2 · %.2fms run · %.0fB code)", filepath.Base(filePath), ccName, runMs, totalBytes),
		CumVal: totalBytes,
		Unit:   rows[0].Unit,
	}
	for _, r := range rows {
		hot := 1
		if r.FlatPct >= 35 {
			hot = 4
		} else if r.FlatPct >= 15 {
			hot = 3
		} else if r.FlatPct >= 5 {
			hot = 2
		}
		root.Children = append(root.Children, &FlameNode{
			Name: r.FuncName, FilePath: r.FileLine, SelfVal: r.FlatVal, CumVal: r.CumVal, Unit: r.Unit, Hotness: hot,
		})
	}
	return &FlameProfile{
		Mode: mode, Title: fmt.Sprintf("C Code Profile (%s -O2 + %s) · %.2fms", ccName, nmMode, runMs),
		TotalVal: totalBytes, Unit: rows[0].Unit, SampleRate: ccName + " + " + nmMode, Root: root, TopRows: rows,
	}
}

// --- Real ASM Test / Bench Runner & Instruction Profiler (`as` + `ld` + `objdump`) ---

func runAsmSuite(parentCtx context.Context, filePath string, mode TestMode, _ string) *SuiteReport {
	asBin := analysis.ResolveNativeTool("as")
	ldBin := analysis.ResolveNativeTool("ld")
	if asBin == "" || ldBin == "" {
		return &SuiteReport{
			Mode: mode, Command: "as + ld " + filepath.Base(filePath), Passed: false,
			RawOutput: []string{"GNU binutils (as/ld) not installed yet — run `install-suite` in shell."},
		}
	}
	tmpDir, err := os.MkdirTemp("", "charm-asmtest-*")
	if err != nil {
		return &SuiteReport{Mode: mode, Passed: false, RawOutput: []string{err.Error()}}
	}
	defer os.RemoveAll(tmpDir)
	objPath := filepath.Join(tmpDir, "a.o")
	binPath := filepath.Join(tmpDir, "a.out"+platform.ExeSuffix())

	ctx, cancel := context.WithTimeout(parentCtx, 20*time.Second)
	defer cancel()
	start := time.Now()
	if runtime.GOOS == "darwin" {
		if ccBin, _ := platform.ResolveCCompiler(); ccBin != "" {
			if out, cerr := exec.CommandContext(ctx, ccBin, "-g", filePath, "-o", binPath).CombinedOutput(); cerr != nil {
				return &SuiteReport{
					Mode: mode, Command: "cc -g " + filepath.Base(filePath), Passed: false, TotalFailed: 1,
					RawOutput: strings.Split(strings.TrimSpace(string(out)), "\n"),
					Units:     []UnitResult{{Name: filepath.Base(filePath) + " (assemble/link)", FilePath: filePath, Line: 1, Kind: "asm", Passed: false, Details: "cc failed"}},
				}
			}
			goto asmRun
		}
	}
	if out, aerr := exec.CommandContext(ctx, asBin, "-g", filePath, "-o", objPath).CombinedOutput(); aerr != nil {
		return &SuiteReport{
			Mode: mode, Command: "as -g " + filepath.Base(filePath), Passed: false, TotalFailed: 1,
			RawOutput: strings.Split(strings.TrimSpace(string(out)), "\n"),
			Units:     []UnitResult{{Name: filepath.Base(filePath) + " (assemble)", FilePath: filePath, Line: 1, Kind: "asm", Passed: false, Details: "as failed"}},
		}
	}
	if out, lerr := exec.CommandContext(ctx, ldBin, objPath, "-o", binPath).CombinedOutput(); lerr != nil {
		return &SuiteReport{
			Mode: mode, Command: "ld " + filepath.Base(filePath), Passed: false, TotalFailed: 1,
			RawOutput: strings.Split(strings.TrimSpace(string(out)), "\n"),
			Units:     []UnitResult{{Name: filepath.Base(filePath) + " (link)", FilePath: filePath, Line: 1, Kind: "asm", Passed: false, Details: "ld failed"}},
		}
	}

asmRun:
	rep := &SuiteReport{Mode: mode, Command: "as -g && ld && ./a.out", Passed: true}
	if mode == ModeBench {
		iters := 10
		t0 := time.Now()
		for i := 0; i < iters; i++ {
			_ = exec.CommandContext(ctx, binPath).Run()
		}
		totalNs := float64(time.Since(t0).Nanoseconds())
		rep.DurationMs = totalNs / 1e6
		rep.Benchmarks = append(rep.Benchmarks, BenchResult{
			Name: "Benchmark_" + strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath)), FilePath: filePath, Line: 1,
			N: iters, NsPerOp: totalNs / float64(iters), Procs: 1,
		})
		return rep
	}

	tRun := time.Now()
	runOut, runErr := exec.CommandContext(ctx, binPath).CombinedOutput()
	runMs := float64(time.Since(tRun).Microseconds()) / 1000.0
	rep.DurationMs = float64(time.Since(start).Microseconds()) / 1000.0
	if trimmed := strings.TrimSpace(string(runOut)); trimmed != "" {
		rep.RawOutput = strings.Split(trimmed, "\n")
	}
	ok := runErr == nil
	rep.Passed = ok
	if ok {
		rep.TotalPassed = 1
	} else {
		rep.TotalFailed = 1
	}
	detail := fmt.Sprintf("native %s binary exited 0", runtime.GOARCH)
	if !ok {
		detail = runErr.Error()
	}
	rep.Units = append(rep.Units, UnitResult{
		Name: filepath.Base(filePath) + "::_start", FilePath: filePath, Line: 1, Kind: "asm",
		Passed: ok, DurationMs: runMs, Details: detail,
	})
	return rep
}

func buildAsmFlameProfile(parentCtx context.Context, filePath string, mode ProfileMode) *FlameProfile {
	asBin := analysis.ResolveNativeTool("as")
	objdumpBin := analysis.ResolveNativeTool("objdump")
	if asBin == "" || objdumpBin == "" {
		return emptyProfile(mode, "Assembler/disassembler (as/objdump) not installed — "+platform.InstallHint())
	}
	tmpDir, err := os.MkdirTemp("", "charm-asmprof-*")
	if err != nil {
		return emptyProfile(mode, err.Error())
	}
	defer os.RemoveAll(tmpDir)
	objPath := filepath.Join(tmpDir, "a.o")
	ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
	defer cancel()
	if out, aerr := exec.CommandContext(ctx, asBin, "-g", filePath, "-o", objPath).CombinedOutput(); aerr != nil {
		return emptyProfile(mode, "as failed: "+strings.TrimSpace(string(out)))
	}
	dumpOut, derr := exec.CommandContext(ctx, objdumpBin, "-d", objPath).Output()
	if derr != nil {
		return emptyProfile(mode, "objdump failed: "+derr.Error())
	}

	reLabelHdr := regexp.MustCompile(`^[0-9a-fA-F]+\s+<([^>]+)>:`)
	reInsn := regexp.MustCompile(`^\s*[0-9a-fA-F]+:\s+[0-9a-fA-F]+`)
	counts := make(map[string]int)
	curLabel := ""
	totalInsns := 0
	for _, ln := range strings.Split(string(dumpOut), "\n") {
		if m := reLabelHdr.FindStringSubmatch(ln); len(m) == 2 {
			curLabel = m[1]
			continue
		}
		if curLabel != "" && reInsn.MatchString(ln) {
			counts[curLabel]++
			totalInsns++
		}
	}
	if totalInsns == 0 {
		return emptyProfile(mode, "No instructions found in .text section")
	}

	var rows []TopRow
	for name, cnt := range counts {
		pct := 100.0 * float64(cnt) / float64(totalInsns)
		rows = append(rows, TopRow{
			FuncName: name, FlatVal: float64(cnt), FlatPct: pct,
			CumVal: float64(cnt), CumPct: pct, Unit: "insns", FileLine: filepath.Base(filePath),
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].FlatVal > rows[j].FlatVal })

	archLabel := runtime.GOARCH
	root := &FlameNode{
		Name:   fmt.Sprintf("%s (as + objdump · %d %s insns)", filepath.Base(filePath), totalInsns, archLabel),
		CumVal: float64(totalInsns),
		Unit:   "insns",
	}
	for _, r := range rows {
		hot := 1
		if r.FlatPct >= 40 {
			hot = 4
		} else if r.FlatPct >= 20 {
			hot = 3
		} else if r.FlatPct >= 8 {
			hot = 2
		}
		root.Children = append(root.Children, &FlameNode{
			Name: r.FuncName, FilePath: r.FileLine, SelfVal: r.FlatVal, CumVal: r.CumVal, Unit: "insns", Hotness: hot,
		})
	}
	return &FlameProfile{
		Mode: mode, Title: fmt.Sprintf("ASM Instruction Profile (%s · as + objdump) · %s", archLabel, filepath.Base(filePath)),
		TotalVal: float64(totalInsns), Unit: "insns", SampleRate: "objdump -d", Root: root, TopRows: rows,
	}
}

func emptyProfile(mode ProfileMode, msg string) *FlameProfile {
	return &FlameProfile{
		Mode: mode, Title: msg, TotalVal: 0, Unit: "ms",
		Root: &FlameNode{Name: msg, CumVal: 0, Unit: "ms"},
	}
}
