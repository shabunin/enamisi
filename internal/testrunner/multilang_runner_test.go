package testrunner

import (
	"os"
	"path/filepath"
	"testing"

	"charm-ide/internal/analysis"
)

func TestRealPythonTestBenchCoverAndFlameProfiler(t *testing.T) {
	if analysis.ResolveNativeTool("python3") == "" {
		t.Skip("python3 not installed on host")
	}
	tmpDir := t.TempDir()
	pyFile := filepath.Join(tmpDir, "calc.py")
	pySrc := `def fib(n):
    a, b = 0, 1
    for _ in range(n):
        a, b = b, a + b
    return a

def test_fib_basic():
    assert fib(10) == 55

def bench_fib():
    return fib(25)

def main():
    print(fib(15))

if __name__ == "__main__":
    main()
`
	if err := os.WriteFile(pyFile, []byte(pySrc), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Real Python unit test runner
	unitRep := RunSuiteForFile(nil, tmpDir, pyFile, ModeUnit, "")
	if !unitRep.Passed || unitRep.TotalPassed != 1 || len(unitRep.Units) != 1 || unitRep.Units[0].Name != "test_fib_basic" {
		t.Fatalf("expected 1 passing Python unit test, got %+v", unitRep)
	}

	// 2. Real Python timeit benchmark runner
	benchRep := RunSuiteForFile(nil, tmpDir, pyFile, ModeBench, "")
	if len(benchRep.Benchmarks) == 0 || benchRep.Benchmarks[0].NsPerOp <= 0 {
		t.Fatalf("expected real Python timeit benchmark result, got %+v", benchRep)
	}

	// 3. Real Python trace coverage runner
	covRep := RunSuiteForFile(nil, tmpDir, pyFile, ModeCover, "")
	if covRep.TotalCoverage <= 0 || len(covRep.Coverage) == 0 {
		t.Fatalf("expected positive Python line coverage, got %+v", covRep)
	}

	// 4. Real Python cProfile CPU & tracemalloc Heap FlameProfiles
	cpuProf := BuildFlameProfileForFile(nil, tmpDir, pyFile, ProfCPU)
	if cpuProf == nil || len(cpuProf.TopRows) == 0 {
		t.Fatalf("expected real Python cProfile rows, got %+v", cpuProf)
	}
	heapProf := BuildFlameProfileForFile(nil, tmpDir, pyFile, ProfHeap)
	if heapProf == nil || heapProf.Unit != "KB" {
		t.Fatalf("expected real Python tracemalloc KB profile, got %+v", heapProf)
	}
}
