package testrunner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"charm-ide/internal/fs"
	"charm-ide/internal/platform"
)

// TestMode selects which testing mode runs in the Tests panel or CLI.
type TestMode string

const (
	ModeUnit  TestMode = "unit"
	ModeBench TestMode = "bench"
	ModeRace  TestMode = "race"
	ModeFuzz  TestMode = "fuzz"
	ModeCover TestMode = "cover"
)

// ProfileMode selects the active Profiler visualization.
type ProfileMode string

const (
	ProfCPU       ProfileMode = "flame-cpu"
	ProfHeap      ProfileMode = "flame-heap"
	ProfMutex     ProfileMode = "flame-mutex"
	ProfGoroutine ProfileMode = "flame-goroutine"
	ProfTop       ProfileMode = "top"
)

// UnitResult represents a single Test* or Example* run result.
type UnitResult struct {
	Name       string
	FilePath   string
	Line       int
	Kind       string // "test" or "example"
	Passed     bool
	DurationMs float64
	Details    string
}

// BenchResult represents a Go benchmark metric row.
type BenchResult struct {
	Name     string
	FilePath string
	Line     int
	N        int
	NsPerOp  float64
	BytesOp  int
	AllocsOp int
	Procs    int
}

// RaceFinding represents a Go Race Detector data race report.
type RaceFinding struct {
	TestName       string
	FilePath       string
	Line           int
	Variable       string
	WriteGoroutine int
	PrevGoroutine  int
	Summary        string
	StackLines     []string
}

// FuzzResult represents a Go fuzzing execution summary.
type FuzzResult struct {
	Name           string
	FilePath       string
	Line           int
	Seeds          int
	Execs          int
	ExecsPerSec    int
	NewInteresting int
	CoveragePct    float64
	Passed         bool
	Detail         string
}

// CoverFunc represents statement coverage for one function.
type CoverFunc struct {
	FilePath   string
	FuncName   string
	Line       int
	Statements int
	Covered    int
	Pct        float64
}

// SuiteReport aggregates all results for a real `go test` run.
type SuiteReport struct {
	Mode          TestMode
	Command       string
	Passed        bool
	DurationMs    float64
	TotalPassed   int
	TotalFailed   int
	Units         []UnitResult
	Benchmarks    []BenchResult
	Races         []RaceFinding
	Fuzzes        []FuzzResult
	Coverage      []CoverFunc
	TotalCoverage float64
	RawOutput     []string
}

// FlameNode represents one frame in a real pprof Flame Diagram.
type FlameNode struct {
	Name     string
	Pkg      string
	FilePath string
	Line     int
	SelfVal  float64
	CumVal   float64
	Unit     string // "ms", "KB", "us", "goroutines"
	Hotness  int    // 0..4 heat palette index
	Children []*FlameNode
}

// TopRow represents a flat/cum row in real `go tool pprof -top` output.
type TopRow struct {
	FuncName string
	FlatVal  float64
	FlatPct  float64
	CumVal   float64
	CumPct   float64
	Unit     string
	FileLine string
}

// FlameProfile holds the real pprof flame tree and top table.
type FlameProfile struct {
	Mode       ProfileMode
	Title      string
	TotalVal   float64
	Unit       string
	SampleRate string
	Root       *FlameNode
	TopRows    []TopRow
}

var (
	rePassFail  = regexp.MustCompile(`^---\s+(PASS|FAIL):\s+(\S+)\s+\(([0-9.]+)s\)`)
	reBenchLine = regexp.MustCompile(`^(Benchmark\S+)\s+(\d+)\s+([0-9.]+)\s+ns/op(?:\s+(\d+)\s+B/op\s+(\d+)\s+allocs/op)?`)
	reCoverPct  = regexp.MustCompile(`coverage:\s+([0-9.]+)%`)
	reCoverFunc = regexp.MustCompile(`^(\S+):(\d+):\s+(\S+)\s+([0-9.]+)%$`)
	rePprofRow  = regexp.MustCompile(`^\s*([0-9.]+)([a-zA-Z%]+)?\s+([0-9.]+)%\s+[0-9.]+%\s+([0-9.]+)([a-zA-Z%]+)?\s+([0-9.]+)%\s+(.+)$`)
)

func resolveRealGoBin() (string, error) {
	if p := platform.ResolveTool("go"); p != "" {
		return p, nil
	}
	return "", fmt.Errorf("go not found in PATH")
}

// RunSuite executes real `go test` against projectRoot with zero simulation fallback.
func RunSuite(fsys fs.FileSystem, projectRoot string, mode TestMode, filterName string) *SuiteReport {
	return RunSuiteContext(context.Background(), fsys, projectRoot, mode, filterName)
}

// RunSuiteContext executes real `go test` with parentCtx cancellation support.
func RunSuiteContext(parentCtx context.Context, _ fs.FileSystem, projectRoot string, mode TestMode, filterName string) *SuiteReport {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	goBin, err := resolveRealGoBin()
	if err != nil {
		return &SuiteReport{
			Mode:    mode,
			Command: "go test ./...",
			Passed:  false,
			RawOutput: []string{
				"go toolchain is not installed yet.",
				platform.InstallHint(),
			},
		}
	}

	args := []string{"test", "-gcflags=all=-N"}
	coverProfile := ""
	switch mode {
	case ModeUnit:
		args = append(args, "-v")
		if filterName != "" {
			args = append(args, "-run", "^"+filterName+"$")
		}
	case ModeBench:
		args = append(args, "-run=^$", "-benchmem", "-benchtime=200ms")
		if filterName != "" {
			args = append(args, "-bench=^"+filterName+"$")
		} else {
			args = append(args, "-bench=.")
		}
	case ModeRace:
		args = append(args, "-race", "-v")
		if filterName != "" {
			args = append(args, "-run", "^"+filterName+"$")
		}
	case ModeFuzz:
		args = append(args, "-v", "-fuzztime=1s")
		if filterName != "" {
			args = append(args, "-fuzz=^"+filterName+"$")
		} else {
			args = append(args, "-fuzz=.")
		}
	case ModeCover:
		coverProfile = filepath.Join(os.TempDir(), "charm_cover.out")
		_ = os.Remove(coverProfile)
		args = append(args, "-cover", "-coverprofile="+coverProfile)
	}
	args = append(args, "./...")

	ctx, cancel := context.WithTimeout(parentCtx, 5*time.Minute)
	defer cancel()

	start := time.Now()
	cmd := exec.CommandContext(ctx, goBin, args...)
	cmd.Dir = projectRoot
	cmd.Env = os.Environ()
	platform.ConfigureProcessGroup(cmd)
	outBytes, runErr := cmd.CombinedOutput()
	elapsedMs := float64(time.Since(start).Microseconds()) / 1000.0
	rawText := strings.TrimRight(string(outBytes), "\n")
	rawLines := []string{}
	if rawText != "" {
		rawLines = strings.Split(rawText, "\n")
	}

	rep := &SuiteReport{
		Mode:       mode,
		Command:    "go " + strings.Join(args, " "),
		Passed:     runErr == nil,
		DurationMs: elapsedMs,
		RawOutput:  rawLines,
	}

	for _, ln := range rawLines {
		trimmed := strings.TrimSpace(ln)
		if m := rePassFail.FindStringSubmatch(trimmed); m != nil {
			passed := m[1] == "PASS"
			durSec, _ := strconv.ParseFloat(m[3], 64)
			if passed {
				rep.TotalPassed++
			} else {
				rep.TotalFailed++
			}
			kind := "test"
			if strings.HasPrefix(m[2], "Example") {
				kind = "example"
			}
			rep.Units = append(rep.Units, UnitResult{
				Name:       m[2],
				Kind:       kind,
				Passed:     passed,
				DurationMs: durSec * 1000.0,
				Details:    trimmed,
			})
			continue
		}
		if m := reBenchLine.FindStringSubmatch(trimmed); m != nil {
			n, _ := strconv.Atoi(m[2])
			ns, _ := strconv.ParseFloat(m[3], 64)
			bop, _ := strconv.Atoi(m[4])
			aop, _ := strconv.Atoi(m[5])
			rep.Benchmarks = append(rep.Benchmarks, BenchResult{
				Name:     m[1],
				N:        n,
				NsPerOp:  ns,
				BytesOp:  bop,
				AllocsOp: aop,
				Procs:    1,
			})
			continue
		}
		if m := reCoverPct.FindStringSubmatch(trimmed); m != nil {
			if pct, err := strconv.ParseFloat(m[1], 64); err == nil {
				rep.TotalCoverage = pct
			}
		}
		if strings.Contains(trimmed, "WARNING: DATA RACE") {
			rep.Races = append(rep.Races, RaceFinding{
				TestName:   "go test -race",
				Summary:    "WARNING: DATA RACE detected by Go runtime race detector",
				StackLines: rawLines,
			})
		}
	}

	// If coverage profile was generated, run real `go tool cover -func` to populate per-function rows
	if coverProfile != "" {
		if _, statErr := os.Stat(coverProfile); statErr == nil {
			covCmd := exec.CommandContext(ctx, goBin, "tool", "cover", "-func="+coverProfile)
			covCmd.Dir = projectRoot
			if covOut, err := covCmd.CombinedOutput(); err == nil {
				for _, ln := range strings.Split(string(covOut), "\n") {
					trimmed := strings.TrimSpace(ln)
					if strings.HasPrefix(trimmed, "total:") {
						fields := strings.Fields(trimmed)
						if len(fields) > 0 {
							pctStr := strings.TrimSuffix(fields[len(fields)-1], "%")
							if pct, err := strconv.ParseFloat(pctStr, 64); err == nil {
								rep.TotalCoverage = pct
							}
						}
						continue
					}
					if m := reCoverFunc.FindStringSubmatch(trimmed); m != nil {
						lineNum, _ := strconv.Atoi(m[2])
						pct, _ := strconv.ParseFloat(m[4], 64)
						rep.Coverage = append(rep.Coverage, CoverFunc{
							FilePath: m[1],
							FuncName: m[3],
							Line:     lineNum,
							Pct:      pct,
						})
					}
				}
			}
			_ = os.Remove(coverProfile)
		}
	}

	return rep
}

// BuildFlameProfile collects a real Go runtime pprof profile using `go test` and `go tool pprof -top`.
func BuildFlameProfile(fsys fs.FileSystem, projectRoot string, mode ProfileMode) *FlameProfile {
	return BuildFlameProfileContext(context.Background(), fsys, projectRoot, mode)
}

// BuildFlameProfileContext collects a real Go runtime pprof profile with parentCtx cancellation support.
func BuildFlameProfileContext(parentCtx context.Context, _ fs.FileSystem, projectRoot string, mode ProfileMode) *FlameProfile {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	unit := "ms"
	flag := "-cpuprofile"
	title := "CPU Profile (pprof)"
	switch mode {
	case ProfHeap:
		unit = "KB"
		flag = "-memprofile"
		title = "Heap Profile (pprof)"
	case ProfMutex:
		unit = "ms"
		flag = "-mutexprofile"
		title = "Mutex Profile (pprof)"
	case ProfGoroutine:
		unit = "ms"
		flag = "-blockprofile"
		title = "Goroutine Profile (pprof)"
	case ProfTop:
		unit = "ms"
		flag = "-cpuprofile"
		title = "Top Table (pprof)"
	}

	goBin, err := resolveRealGoBin()
	if err != nil {
		return &FlameProfile{
			Mode:       mode,
			Title:      title,
			Unit:       unit,
			SampleRate: "go not installed yet — run `install-suite` in Alpine shell",
			Root:       &FlameNode{Name: "go not installed (run install-suite)", Unit: unit, CumVal: 1},
		}
	}

	profFile := filepath.Join(os.TempDir(), fmt.Sprintf("charm_pprof_%s.prof", string(mode)))
	_ = os.Remove(profFile)
	defer func() { _ = os.Remove(profFile) }()

	ctx, cancel := context.WithTimeout(parentCtx, 5*time.Minute)
	defer cancel()

	testCmd := exec.CommandContext(ctx, goBin, "test", "-gcflags=all=-N", flag+"="+profFile, "./...")
	testCmd.Dir = projectRoot
	testCmd.Env = os.Environ()
	platform.ConfigureProcessGroup(testCmd)
	_, _ = testCmd.CombinedOutput()

	if parentCtx.Err() == context.Canceled {
		return &FlameProfile{
			Mode:       mode,
			Title:      title + " (cancelled)",
			Unit:       unit,
			SampleRate: "Profiling cancelled",
			Root:       &FlameNode{Name: "cancelled", Unit: unit, CumVal: 1},
		}
	}

	if _, statErr := os.Stat(profFile); statErr != nil {
		return &FlameProfile{
			Mode:       mode,
			Title:      title,
			Unit:       unit,
			SampleRate: "No pprof samples captured (add a Go *_test.go or benchmark)",
			Root:       &FlameNode{Name: "no profile samples captured", Unit: unit, CumVal: 1},
		}
	}

	pprofCmd := exec.CommandContext(ctx, goBin, "tool", "pprof", "-top", "-nodecount=12", profFile)
	pprofCmd.Dir = projectRoot
	pprofCmd.Env = os.Environ()
	platform.ConfigureProcessGroup(pprofCmd)
	outBytes, pprofErr := pprofCmd.CombinedOutput()
	if pprofErr != nil {
		return &FlameProfile{
			Mode:       mode,
			Title:      title,
			Unit:       unit,
			SampleRate: strings.TrimSpace(string(outBytes)),
			Root:       &FlameNode{Name: "pprof error", Unit: unit, CumVal: 1},
		}
	}

	var rows []TopRow
	totalVal := 0.0
	for _, ln := range strings.Split(string(outBytes), "\n") {
		m := rePprofRow.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		flatVal, _ := strconv.ParseFloat(m[1], 64)
		flatUnit := m[2]
		flatPct, _ := strconv.ParseFloat(m[3], 64)
		cumVal, _ := strconv.ParseFloat(m[4], 64)
		cumPct, _ := strconv.ParseFloat(m[6], 64)
		fnName := strings.TrimSpace(m[7])
		rowUnit := unit
		if flatUnit != "" {
			rowUnit = flatUnit
		}
		if cumVal > totalVal {
			totalVal = cumVal
		}
		rows = append(rows, TopRow{
			FuncName: fnName,
			FlatVal:  flatVal,
			FlatPct:  flatPct,
			CumVal:   cumVal,
			CumPct:   cumPct,
			Unit:     rowUnit,
		})
	}

	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].CumPct > rows[j].CumPct
	})

	root := &FlameNode{
		Name:    "go test ./...",
		CumVal:  totalVal,
		Unit:    unit,
		Hotness: 1,
	}
	if totalVal <= 0 {
		root.CumVal = 1
	}
	for _, r := range rows {
		hot := 1
		if r.CumPct >= 50 {
			hot = 4
		} else if r.CumPct >= 25 {
			hot = 3
		} else if r.CumPct >= 10 {
			hot = 2
		}
		val := r.CumVal
		if val <= 0 {
			val = r.CumPct
		}
		root.Children = append(root.Children, &FlameNode{
			Name:    r.FuncName,
			SelfVal: r.FlatVal,
			CumVal:  val,
			Unit:    r.Unit,
			Hotness: hot,
		})
	}

	sampleNote := fmt.Sprintf("%d symbols", len(rows))
	if len(rows) == 0 {
		sampleNote = "0 samples (finished <10ms)"
		root.Children = append(root.Children, &FlameNode{
			Name:    "test finished <10ms (add a Benchmark for samples)",
			CumVal:  1,
			Unit:    unit,
			Hotness: 0,
		})
	}

	return &FlameProfile{
		Mode:       mode,
		Title:      title,
		TotalVal:   totalVal,
		Unit:       unit,
		SampleRate: sampleNote,
		Root:       root,
		TopRows:    rows,
	}
}

// RenderASCIIFlameDiagram renders a pprof FlameProfile as an ANSI flame graph or top table.
func RenderASCIIFlameDiagram(profile *FlameProfile, width, maxRows int) []string {
	if profile == nil || profile.Root == nil || width < 20 || maxRows < 2 {
		return []string{"\x1b[38;5;245mClick a mode above or run :flame [cpu|heap|mutex|goroutine|top].\x1b[0m"}
	}
	if profile.Mode == ProfTop {
		return renderTopTable(profile, width, maxRows)
	}

	type span struct {
		node     *FlameNode
		startCol int
		spanCols int
	}
	var levels [][]span

	var collect func(n *FlameNode, depth, startCol, avail int)
	collect = func(n *FlameNode, depth, startCol, avail int) {
		if n == nil || avail <= 0 {
			return
		}
		for len(levels) <= depth {
			levels = append(levels, nil)
		}
		levels[depth] = append(levels[depth], span{node: n, startCol: startCol, spanCols: avail})
		if len(n.Children) == 0 {
			return
		}
		sum := 0.0
		for _, ch := range n.Children {
			sum += ch.CumVal
		}
		if sum <= 0 {
			sum = float64(len(n.Children))
		}
		cur := startCol
		for i, ch := range n.Children {
			w := int(float64(avail) * (ch.CumVal / sum))
			if i == len(n.Children)-1 {
				w = (startCol + avail) - cur
			}
			if w < 1 {
				w = 1
			}
			if cur+w > startCol+avail {
				w = (startCol + avail) - cur
			}
			if w > 0 {
				collect(ch, depth+1, cur, w)
				cur += w
			}
		}
	}

	collect(profile.Root, 0, 0, width)
	palette := flamePaletteForMode(profile.Mode)

	var out []string
	hdr := fmt.Sprintf("\x1b[1;38;5;214m%s\x1b[0m  \x1b[38;5;245mtotal=%.1f%s  %s\x1b[0m",
		profile.Title, profile.TotalVal, profile.Unit, profile.SampleRate)
	out = append(out, hdr)

	for d := len(levels) - 1; d >= 0; d-- {
		if len(out) >= maxRows-1 {
			break
		}
		var line strings.Builder
		curCol := 0
		for _, sp := range levels[d] {
			if sp.startCol > curCol {
				line.WriteString(strings.Repeat(" ", sp.startCol-curCol))
				curCol = sp.startCol
			}
			w := sp.spanCols
			if curCol+w > width {
				w = width - curCol
			}
			if w <= 0 {
				continue
			}
			pct := 100.0
			if profile.TotalVal > 0 {
				pct = (sp.node.CumVal / profile.TotalVal) * 100.0
			}
			label := fmt.Sprintf(" %s (%.0f%%)", sp.node.Name, pct)
			if utf8.RuneCountInString(label) > w {
				label = fmt.Sprintf(" %s", sp.node.Name)
			}
			cellText := padOrClipRunes(label, w)
			colorIdx := sp.node.Hotness
			if colorIdx < 0 {
				colorIdx = 0
			}
			if colorIdx >= len(palette) {
				colorIdx = len(palette) - 1
			}
			if w >= 4 {
				runes := []rune(cellText)
				cellText = string(runes[:w-1])
				line.WriteString(palette[colorIdx] + cellText + "\x1b[0m\x1b[38;5;236m│\x1b[0m")
			} else {
				line.WriteString(palette[colorIdx] + cellText + "\x1b[0m")
			}
			curCol += w
		}
		if curCol < width {
			line.WriteString(strings.Repeat(" ", width-curCol))
		}
		out = append(out, line.String())
	}

	if len(out) < maxRows {
		out = append(out, "\x1b[38;5;245mHeat: \x1b[48;5;58;38;5;230m low \x1b[0m \x1b[48;5;130;38;5;230m warm \x1b[0m \x1b[48;5;166;38;5;230m hot \x1b[0m \x1b[48;5;160;38;5;231m peak \x1b[0m\x1b[0m")
	}
	return out
}

func renderTopTable(profile *FlameProfile, width, maxRows int) []string {
	var out []string
	out = append(out, fmt.Sprintf("\x1b[1;38;5;81m%-28s %9s %7s %9s %7s  %s\x1b[0m",
		"FUNCTION", "FLAT", "FLAT%", "CUM", "CUM%", "NOTE"))
	if len(profile.TopRows) == 0 {
		out = append(out, "\x1b[38;5;245m"+profile.SampleRate+"\x1b[0m")
		return out
	}
	for i, r := range profile.TopRows {
		if i >= maxRows-1 {
			break
		}
		row := fmt.Sprintf("\x1b[38;5;252m%-28s\x1b[0m \x1b[38;5;214m%7.1f%-2s\x1b[0m \x1b[38;5;221m%6.1f%%\x1b[0m \x1b[38;5;81m%7.1f%-2s\x1b[0m \x1b[38;5;114m%6.1f%%\x1b[0m  \x1b[38;5;245m%s\x1b[0m",
			padOrClipRunes(r.FuncName, 28), r.FlatVal, r.Unit, r.FlatPct, r.CumVal, r.Unit, r.CumPct, r.FileLine)
		out = append(out, row)
	}
	_ = width
	return out
}

func flamePaletteForMode(mode ProfileMode) []string {
	switch mode {
	case ProfHeap:
		return []string{
			"\x1b[48;5;54;38;5;255m",
			"\x1b[48;5;91;38;5;255m",
			"\x1b[48;5;127;38;5;255m",
			"\x1b[48;5;163;38;5;255m",
			"\x1b[48;5;199;38;5;255m",
		}
	case ProfMutex:
		return []string{
			"\x1b[48;5;52;38;5;255m",
			"\x1b[48;5;88;38;5;255m",
			"\x1b[48;5;124;38;5;255m",
			"\x1b[48;5;160;38;5;255m",
			"\x1b[48;5;196;38;5;255m",
		}
	case ProfGoroutine:
		return []string{
			"\x1b[48;5;23;38;5;255m",
			"\x1b[48;5;29;38;5;255m",
			"\x1b[48;5;36;38;5;232m",
			"\x1b[48;5;43;38;5;232m",
			"\x1b[48;5;50;38;5;232m",
		}
	default:
		return []string{
			"\x1b[48;5;58;38;5;230m",
			"\x1b[48;5;130;38;5;230m",
			"\x1b[48;5;166;38;5;231m",
			"\x1b[48;5;202;38;5;231m",
			"\x1b[48;5;160;38;5;231m",
		}
	}
}

func padOrClipRunes(s string, width int) string {
	r := []rune(s)
	if len(r) > width {
		if width <= 1 {
			return string(r[:width])
		}
		return string(r[:width-1]) + "…"
	}
	if len(r) < width {
		return s + strings.Repeat(" ", width-len(r))
	}
	return s
}
