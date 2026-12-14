package debugger

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type stubDebugBackend struct {
	steps      []DebugStep
	idx        int
	bps        map[string]string
	vars       map[string]string
	watchExprs []string
	activeGID  int
}

func newStubBackend(steps []DebugStep) *stubDebugBackend {
	return &stubDebugBackend{
		steps:     steps,
		bps:       make(map[string]string),
		vars:      make(map[string]string),
		activeGID: 1,
	}
}

func (s *stubDebugBackend) Name() string { return "dlv" }

func (s *stubDebugBackend) nextStep() (DebugStep, []string, bool, error) {
	if s.idx+1 < len(s.steps) {
		s.idx++
		return s.steps[s.idx], []string{"ok"}, false, nil
	}
	return DebugStep{Note: "exited"}, []string{"done"}, true, nil
}

func (s *stubDebugBackend) StepOver() (DebugStep, []string, bool, error) { return s.nextStep() }
func (s *stubDebugBackend) StepInto() (DebugStep, []string, bool, error) { return s.nextStep() }
func (s *stubDebugBackend) StepOut() (DebugStep, []string, bool, error)  { return s.nextStep() }
func (s *stubDebugBackend) Continue() (DebugStep, []string, bool, error) { return s.nextStep() }

func (s *stubDebugBackend) Eval(expr string, frameIdx int) (string, string) {
	if v, ok := s.vars[expr]; ok {
		return v, "int"
	}
	st := s.steps[s.idx]
	if frameIdx >= 0 && frameIdx < len(st.Frames) {
		for _, v := range st.Frames[frameIdx].Vars {
			if v.Name == expr {
				return v.Value, v.Type
			}
		}
	}
	return "", ""
}

func (s *stubDebugBackend) SetBreakpoint(filePath string, line int, cond string) error {
	s.bps[fmt.Sprintf("%s:%d", filepath.Base(filePath), line)] = cond
	return nil
}

func (s *stubDebugBackend) ClearBreakpoint(filePath string, line int) error {
	delete(s.bps, fmt.Sprintf("%s:%d", filepath.Base(filePath), line))
	return nil
}

func (s *stubDebugBackend) SetVariable(name, expr string, frameIdx int) error {
	s.vars[name] = expr
	return nil
}

func (s *stubDebugBackend) SwitchGoroutine(id int) (DebugStep, error) {
	s.activeGID = id
	return DebugStep{
		FilePath: "worker.go",
		Line:     24,
		Note:     fmt.Sprintf("switched to goroutine #%d", id),
		Frames: []DebugFrame{
			{Index: 0, FuncName: "main.worker", FilePath: "worker.go", Line: 24, Vars: []DebugVariable{{Name: "jobID", Type: "int", Value: "7", Scope: "local"}}},
		},
		Goroutines: []DebugGoroutine{
			{ID: 1, State: "goroutine", FuncName: "main.main", FilePath: "main.go", Line: 10, Current: id == 1},
			{ID: id, State: "goroutine", FuncName: "main.worker", FilePath: "worker.go", Line: 24, Current: true},
		},
	}, nil
}

func (s *stubDebugBackend) SetWatchpoint(expr string) error {
	s.watchExprs = append(s.watchExprs, expr)
	return nil
}

func (s *stubDebugBackend) ExecConsole(cmd string, frameIdx int) ([]string, *DebugStep, bool, error) {
	if strings.HasPrefix(cmd, "disass") {
		return []string{"=> 0x00401000  f9400be0  ldr x0, [sp, #16]"}, nil, false, nil
	}
	if strings.HasPrefix(cmd, "p ") {
		expr := strings.TrimSpace(strings.TrimPrefix(cmd, "p "))
		v, typ := s.Eval(expr, frameIdx)
		return FormatVarFullTree(DebugVariable{Name: expr, Type: typ, Value: v, Scope: "eval"}), nil, false, nil
	}
	return []string{"console: " + cmd}, nil, false, nil
}

func (s *stubDebugBackend) Close()           {}
func (s *stubDebugBackend) Interrupt() error { return nil }

func TestDebuggerChangedVarsAndWatchpoints(t *testing.T) {
	steps := []DebugStep{
		{
			FilePath: "main.go",
			Line:     10,
			Note:     "stopped at line 10",
			Frames: []DebugFrame{
				{
					Index:    0,
					FuncName: "main.main",
					FilePath: "main.go",
					Line:     10,
					Vars: []DebugVariable{
						{Name: "count", Type: "int", Value: "1", Scope: "local"},
						{Name: "fixed", Type: "int", Value: "100", Scope: "local"},
					},
				},
			},
		},
		{
			FilePath: "main.go",
			Line:     11,
			Note:     "stopped at line 11",
			Frames: []DebugFrame{
				{
					Index:    0,
					FuncName: "main.main",
					FilePath: "main.go",
					Line:     11,
					Vars: []DebugVariable{
						{Name: "count", Type: "int", Value: "2", Scope: "local"},
						{Name: "fixed", Type: "int", Value: "100", Scope: "local"},
					},
				},
			},
		},
	}
	backend := newStubBackend(steps)
	sess := &DebugSession{
		Active:      true,
		BackendName: "dlv",
		EntryFile:   "main.go",
		TargetName:  "main",
		Steps:       []DebugStep{steps[0]},
		Breakpoints: make(map[string]map[int]bool),
		Watchpoints: make(map[string]string),
		backend:     backend,
	}

	wpMsg := sess.AddWatchpoint("count")
	if !strings.Contains(wpMsg, "changes") || !strings.Contains(wpMsg, "count") {
		t.Fatalf("unexpected watchpoint message: %s", wpMsg)
	}

	stepMsg := sess.StepOver()
	if !strings.Contains(stepMsg, "count: ") || !strings.Contains(stepMsg, "1 -> 2") {
		t.Fatalf("expected watchpoint transition in step note, got: %s", stepMsg)
	}

	cur := sess.CurrentStep()
	if cur == nil || len(cur.Frames) == 0 {
		t.Fatalf("missing current step frame")
	}
	var countChanged, fixedChanged bool
	for _, v := range cur.Frames[0].Vars {
		if v.Name == "count" {
			countChanged = v.Changed
		}
		if v.Name == "fixed" {
			fixedChanged = v.Changed
		}
	}
	if !countChanged {
		t.Errorf("expected count to be marked Changed=true after value changed 1 -> 2")
	}
	if fixedChanged {
		t.Errorf("expected fixed to remain Changed=false when value stayed 100")
	}
}

func TestDebuggerLiveBreakpointSyncRunToCursorSetVarAndGoroutines(t *testing.T) {
	steps := []DebugStep{
		{
			FilePath: "main.go",
			Line:     10,
			Note:     "line 10",
			Frames: []DebugFrame{
				{Index: 0, FuncName: "main.main", FilePath: "main.go", Line: 10, Vars: []DebugVariable{{Name: "sum", Type: "int", Value: "42", Scope: "local"}}},
			},
		},
		{
			FilePath: "main.go",
			Line:     18,
			Note:     "line 18",
			Frames: []DebugFrame{
				{Index: 0, FuncName: "main.main", FilePath: "main.go", Line: 18, Vars: []DebugVariable{{Name: "sum", Type: "int", Value: "42", Scope: "local"}}},
			},
		},
	}
	backend := newStubBackend(steps)
	sess := &DebugSession{
		Active:      true,
		BackendName: "dlv",
		EntryFile:   "main.go",
		TargetName:  "main",
		Steps:       []DebugStep{steps[0]},
		Breakpoints: make(map[string]map[int]bool),
		Watchpoints: make(map[string]string),
		backend:     backend,
	}

	// 1. Mid-session breakpoint sync
	if err := sess.SyncBreakpoint("main.go", 14, true, "sum > 10"); err != nil {
		t.Fatalf("SyncBreakpoint enable failed: %v", err)
	}
	if got := backend.bps["main.go:14"]; got != "sum > 10" {
		t.Fatalf("expected live breakpoint condition 'sum > 10', got %q", got)
	}
	if err := sess.SyncBreakpoint("main.go", 14, false, ""); err != nil {
		t.Fatalf("SyncBreakpoint disable failed: %v", err)
	}
	if _, exists := backend.bps["main.go:14"]; exists {
		t.Fatalf("expected live breakpoint main.go:14 to be cleared")
	}

	// 2. RunToCursor sets temporary breakpoint, continues, and clears temporary breakpoint
	rtcMsg := sess.RunToCursor("main.go", 18)
	if !strings.Contains(rtcMsg, "line 18") {
		t.Fatalf("expected RunToCursor to advance to line 18, got: %s", rtcMsg)
	}
	if _, exists := backend.bps["main.go:18"]; exists {
		t.Fatalf("expected RunToCursor temporary breakpoint at main.go:18 to be cleaned up")
	}

	// 3. Live variable value mutation
	mutMsg := sess.SetVariable("sum", "999")
	if !strings.Contains(mutMsg, "999") {
		t.Fatalf("expected SetVariable confirmation with 999, got: %s", mutMsg)
	}
	fr := sess.ActiveFrame()
	if fr == nil || len(fr.Vars) == 0 || fr.Vars[0].Value != "999" || !fr.Vars[0].Changed {
		t.Fatalf("expected active frame variable sum to be updated to 999 with Changed=true, got: %+v", fr)
	}

	// 4. Live goroutine switching
	gMsg := sess.SwitchGoroutine(5)
	if !strings.Contains(gMsg, "goroutine #5") {
		t.Fatalf("expected SwitchGoroutine message for #5, got: %s", gMsg)
	}
	if sess.ActiveFrame().FuncName != "main.worker" {
		t.Fatalf("expected active frame to switch to main.worker, got: %s", sess.ActiveFrame().FuncName)
	}
}

func TestGoTestTargetDetection(t *testing.T) {
	if !isGoTestTarget("calculator_test.go", "main") {
		t.Errorf("expected calculator_test.go to be detected as Go test target")
	}
	if !isGoTestTarget("calculator.go", "TestAdd") {
		t.Errorf("expected TestAdd to be detected as Go test target")
	}
	if isGoTestTarget("main.go", "main") {
		t.Errorf("expected main.go/main not to be detected as Go test target")
	}

	tmp := filepath.Join(t.TempDir(), "sample_test.go")
	src := "package sample\n\nimport \"testing\"\n\nfunc TestCompute(t *testing.T) {\n\tx := 1 + 2\n\t_ = x\n}\n"
	if err := os.WriteFile(tmp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if line := findGoFuncFirstBodyLine(tmp, "TestCompute"); line != 6 {
		t.Errorf("expected first body line of TestCompute to be 6, got %d", line)
	}
}

func TestStructTreeInspectorAndHackerConsole(t *testing.T) {
	step := DebugStep{
		FilePath: "main.go",
		Line:     12,
		Note:     "line 12",
		Frames: []DebugFrame{
			{
				Index:    0,
				FuncName: "main.main",
				FilePath: "main.go",
				Line:     12,
				Vars: []DebugVariable{
					{
						Name:  "calc",
						Type:  "*main.Calculator",
						Value: "&main.Calculator{scale: 2, history: [19, 23], meta: {owner: \"charm\", ok: true}}",
						Scope: "local",
					},
				},
			},
		},
	}
	enrichStepVariableTrees(&step)
	backend := newStubBackend([]DebugStep{step})
	sess := &DebugSession{
		Active:       true,
		BackendName:  "dlv",
		EntryFile:    "main.go",
		TargetName:   "main",
		Steps:        []DebugStep{step},
		ExpandedVars: make(map[string]bool),
		backend:      backend,
	}

	// Top-level struct node defaults to expanded, revealing scale, history, and meta children
	rows := sess.FlattenFrameVarTree(sess.ActiveFrame())
	if len(rows) < 4 {
		t.Fatalf("expected expanded tree rows for calc struct fields, got %d rows", len(rows))
	}
	if !rows[0].HasChildren || !rows[0].Expanded {
		t.Fatalf("expected top-level calc row to have children and be expanded")
	}

	// Collapsing calc hides its children
	if sess.ToggleVarExpand("calc") {
		t.Fatalf("expected ToggleVarExpand('calc') to collapse calc")
	}
	collapsedRows := sess.FlattenFrameVarTree(sess.ActiveFrame())
	if len(collapsedRows) != 1 {
		t.Fatalf("expected 1 row when calc is collapsed, got %d", len(collapsedRows))
	}

	// Console commands (`help`, `clear 1`, `tree calc`, `disass`) forward directly to the backend
	sess.RunConsoleCommand("help")
	sess.RunConsoleCommand("clear 1")
	sess.RunConsoleCommand("tree calc")
	sess.RunConsoleCommand("disass")
	logJoined := strings.Join(sess.ConsoleLog, "\n")
	if !strings.Contains(logJoined, "console: help") || !strings.Contains(logJoined, "console: clear 1") {
		t.Fatalf("expected `help` and `clear 1` to forward directly to backend.ExecConsole, got:\n%s", logJoined)
	}
	if !strings.Contains(logJoined, "scale") || !strings.Contains(logJoined, "ldr x0, [sp, #16]") {
		t.Fatalf("expected tree and disassembly output in ConsoleLog, got:\n%s", logJoined)
	}

	hexLines := formatHexDump(0x401000, []byte("CharmIDE!"))
	if len(hexLines) != 1 || !strings.Contains(hexLines[0], "43 68 61 72") || !strings.Contains(hexLines[0], "|CharmIDE!|") {
		t.Fatalf("unexpected hex dump output: %v", hexLines)
	}
}

func TestRealDelveConsoleIntegration(t *testing.T) {
	if _, err := resolveTool("go"); err != nil {
		t.Skip("go not installed")
	}
	if _, err := resolveTool("dlv"); err != nil {
		t.Skip("dlv not installed")
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module sample\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tx := 19\n\ty := 23\n\tsum := x + y\n\tfmt.Println(sum)\n}\n"
	mainFile := filepath.Join(dir, "main.go")
	if err := os.WriteFile(mainFile, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	b, st, _, exited, err := startDelveSession(context.Background(), Options{File: mainFile, Target: "main"})
	if err != nil {
		t.Fatalf("startDelveSession failed: %v", err)
	}
	defer b.Close()
	if exited {
		t.Fatalf("expected live dlv session to pause at main.main, got exited=true (%s)", st.Note)
	}

	// 1. Real `help` in Delve CLI
	helpLines, _, helpEx, helpErr := b.ExecConsole("help", 0)
	if helpErr != nil || helpEx {
		t.Fatalf("ExecConsole(help) failed: err=%v exited=%v", helpErr, helpEx)
	}
	helpJoined := strings.Join(helpLines, "\n")
	if !strings.Contains(helpJoined, "Running the program:") || !strings.Contains(helpJoined, "Manipulating breakpoints:") {
		t.Fatalf("expected genuine Delve help output, got:\n%s", helpJoined)
	}

	// 2. Step over func header, x := 19, y := 23, and step over sum := x + y via CLI `next`
	for i := 0; i < 3; i++ {
		if _, _, ex, serr := b.StepOver(); serr != nil || ex {
			t.Fatalf("StepOver #%d failed: err=%v exited=%v", i+1, serr, ex)
		}
	}
	if _, nextStep, nextEx, nextErr := b.ExecConsole("next", 0); nextErr != nil || nextEx || nextStep == nil {
		t.Fatalf("ExecConsole(next) failed: err=%v exited=%v step=%v", nextErr, nextEx, nextStep)
	}

	// 3. Real `locals` and `p sum` in Delve CLI
	locLines, _, _, locErr := b.ExecConsole("locals", 0)
	if locErr != nil {
		t.Fatalf("ExecConsole(locals) failed: %v", locErr)
	}
	locJoined := strings.Join(locLines, "\n")
	if !strings.Contains(locJoined, "sum = 42") {
		t.Fatalf("expected `sum = 42` in real Delve `locals` output, got:\n%s", locJoined)
	}

	pLines, _, _, pErr := b.ExecConsole("p sum", 0)
	if pErr != nil || !strings.Contains(strings.Join(pLines, "\n"), "42") {
		t.Fatalf("expected `42` from real Delve `p sum`, got lines=%v err=%v", pLines, pErr)
	}

	// 4. Real `bp` (breakpoints) in Delve CLI
	bpLines, _, _, bpErr := b.ExecConsole("bp", 0)
	if bpErr != nil || !strings.Contains(strings.Join(bpLines, "\n"), "main.main") {
		t.Fatalf("expected breakpoint list containing main.main from `bp`, got lines=%v err=%v", bpLines, bpErr)
	}

	// 5. Real `continue` in Delve CLI runs target to completion and updates exited state
	contLines, contStep, contEx, contErr := b.ExecConsole("continue", 0)
	if contErr != nil {
		t.Fatalf("ExecConsole(continue) failed: %v", contErr)
	}
	if !contEx || contStep == nil {
		t.Fatalf("expected ExecConsole(continue) to mark session exited=true, got exited=%v step=%v lines=%v", contEx, contStep, contLines)
	}
}

func TestBreakpointCondsConcurrentAccess(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "race.go")
	defer SetBreakpointCond(fp, 10, "")
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 200 {
			if i%2 == 0 {
				SetBreakpointCond(fp, 10, "i == 5")
			} else {
				SetBreakpointCond(fp, 10, "")
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			_ = lookupBreakpointCond(fp, 10)
		}
	}()
	wg.Wait()
}

type stubUnwatchBackend struct {
	*stubDebugBackend
	cleared []string
}

func (s *stubUnwatchBackend) ClearWatchpoint(expr string) error {
	s.cleared = append(s.cleared, expr)
	return nil
}

func TestGDBMultiLocAndRemoveWatchPending(t *testing.T) {
	// Multi-location GDB MI2 bkpt must preserve outer number="2", not inner "2.2".
	rec := `^done,bkpt={number="2",type="breakpoint",disp="keep",enabled="y",addr="<MULTIPLE>",locations=[{number="2.1",line="10"},{number="2.2",line="20"}]}`
	top, _, _ := strings.Cut(rec, ",locations=[")
	if got := parseMIFields(top)["number"]; got != "2" {
		t.Fatalf("expected outer bp number 2, got %q", got)
	}

	// reMIFrame must not truncate frames containing '}' in func name.
	line := `*stopped,frame={addr="0x1",func="struct {}.Run",fullname="/tmp/a.go",line="7"}`
	m := reMIFrame.FindStringSubmatch(line)
	if m == nil || parseMIFields(m[1])["line"] != "7" {
		t.Fatalf("reMIFrame truncated frame with brace: %v", m)
	}

	// RemoveWatch while running must queue ClearWatchpoint in s.pending.
	ub := &stubUnwatchBackend{stubDebugBackend: newStubBackend([]DebugStep{{Line: 1}, {Line: 2}})}
	sess := &DebugSession{
		Active:      true,
		Running:     true,
		Steps:       []DebugStep{{Line: 1}, {Line: 2}},
		StepIdx:     1,
		Watches:     []string{"x"},
		Watchpoints: map[string]string{"x": "1"},
		backend:     ub,
	}
	sess.RemoveWatch("x")
	if len(sess.pending) != 1 {
		t.Fatalf("expected 1 pending ClearWatchpoint while running, got %d", len(sess.pending))
	}
	sess.pending[0]()
	if len(ub.cleared) != 1 || ub.cleared[0] != "x" {
		t.Fatalf("expected ClearWatchpoint(x), got %v", ub.cleared)
	}

	// RemoveWatch while viewing history (!s.Running, StepIdx < len-1) must clear immediately.
	sess.Running = false
	sess.StepIdx = 0
	sess.Watchpoints["y"] = "2"
	sess.RemoveWatch("y")
	if len(ub.cleared) != 2 || ub.cleared[1] != "y" {
		t.Fatalf("expected immediate ClearWatchpoint(y) while viewing history, got %v", ub.cleared)
	}
}
