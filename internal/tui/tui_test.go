package tui_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/debugger"
	"charm-ide/internal/editor"
	"charm-ide/internal/format"
	"charm-ide/internal/fs"
	"charm-ide/internal/testrunner"
	"charm-ide/internal/tui"
	"charm-ide/internal/ui"
	"charm-ide/internal/vimperator"
)

func newTestWorkspace(tb testing.TB) (fs.FileSystem, string) {
	tb.Helper()
	root := tb.TempDir()
	osfs := fs.NewOSFS()
	files := map[string]string{
		"README.md": "# CharmIDE Workspace\nReal OS workspace.\n",
		"go/main.go": `package main

import "fmt"

func main() {
	calc := NewCalculator()
	sum := calc.Add(19, 23)
	prod := calc.Multiply(6, 7)
	fib10 := Fib(10)
	fmt.Println(calc.Compute("Add(19, 23)", sum), prod, fib10)
}
`,
		"go/calculator.go": `package main

import "fmt"

// Calculator performs basic arithmetic operations.
type Calculator struct{}

// NewCalculator creates a new Calculator.
func NewCalculator() *Calculator { return &Calculator{} }

// Add returns the sum of a and b.
func (c *Calculator) Add(a, b int) int { return a + b }

// Multiply returns the product of a and b.
func (c *Calculator) Multiply(a, b int) int { return a * b }

// Compute formats a calculation label and value.
func (c *Calculator) Compute(label string, val int) string {
	return fmt.Sprintf("%s = %d", label, val)
}

// Fib returns the nth Fibonacci number.
func Fib(n int) int {
	a, b := 0, 1
	for i := 0; i < n; i++ {
		a, b = b, a+b
	}
	return a
}
`,
		"go/calculator_test.go": `package main

import "testing"

func TestAdd(t *testing.T) {
	c := NewCalculator()
	if got := c.Add(2, 3); got != 5 {
		t.Fatalf("Add(2,3) = %d, want 5", got)
	}
	if got := c.Add(10, 20); got != 30 {
		t.Fatalf("Add(10,20) = %d, want 30", got)
	}
	if got := c.Add(1, 1); got != 2 {
		t.Fatalf("Add(1,1) = %d, want 2", got)
	}
}
`,
		"go/worker_race_test.go": `package main

import "sync"

func RaceDemo() int {
	x := 0
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		x++
	}()
	wg.Wait()
	return x
}
`,
	}
	for rel, content := range files {
		if err := osfs.WriteFile(filepath.Join(root, rel), content); err != nil {
			tb.Fatalf("write fixture %s: %v", rel, err)
		}
	}
	return osfs, root
}

func TestFormatAndGoImports(t *testing.T) {
	unformatted := "package main\nimport \"os\"\nfunc main(){\nfmt.Println(1+2)\n}\n"
	res := format.GoImports(unformatted)
	if res.Err != nil {
		t.Fatalf("GoImports error: %v", res.Err)
	}
	if !strings.Contains(res.Code, `"fmt"`) {
		t.Fatalf("expected fmt to be added, got:\n%s", res.Code)
	}
	if strings.Contains(res.Code, `"os"`) {
		t.Fatalf("expected unused os import to be removed, got:\n%s", res.Code)
	}
}

func TestASTAnalysisAndRaceDetection(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	idx := analysis.IndexProject(osfs, root)
	if idx.FileCount < 4 {
		t.Fatalf("expected >=4 Go files indexed, got %d", idx.FileCount)
	}
	if len(idx.ByName["Calculator"]) == 0 || len(idx.ByName["Fib"]) == 0 {
		t.Fatalf("expected Calculator and Fib in AST index")
	}

	// Hover docs for both workspace symbol & Go stdlib
	if doc := analysis.HoverSymbol("Fib", idx); doc == nil || !strings.Contains(doc.Signature, "func Fib") {
		t.Fatalf("expected hover doc for Fib, got %+v", doc)
	}
	if stdDoc := analysis.HoverSymbol("fmt.Println", idx); stdDoc == nil || !stdDoc.Stdlib {
		t.Fatalf("expected stdlib hover doc for fmt.Println")
	}

	// Race diagnostic in worker_race_test.go
	racePath := filepath.Join(root, "go/worker_race_test.go")
	raceSrc, _ := osfs.ReadFile(racePath)
	diags := analysis.AnalyzeFile(racePath, raceSrc)
	foundRace := false
	for _, d := range diags {
		if d.Code == "GO-RACE01" {
			foundRace = true
		}
	}
	if !foundRace {
		t.Fatalf("expected GO-RACE01 diagnostic in worker_race_test.go, got %+v", diags)
	}
}

func TestEditorUndoRedoSelectionAndClipboard(t *testing.T) {
	buf := editor.NewBuffer("/root/workspace/go/main.go", "package main\nfunc main() {}")
	buf.Cursor = editor.Pos{Line: 1, Col: 0}
	buf.DuplicateLine()
	if len(buf.Lines) != 3 {
		t.Fatalf("expected 3 lines after duplicate, got %d", len(buf.Lines))
	}
	buf.ToggleComment()
	if !strings.HasPrefix(buf.Lines[2], "// ") {
		t.Fatalf("expected commented line, got %q", buf.Lines[2])
	}
	if !buf.Undo() || !buf.Undo() {
		t.Fatalf("expected 2 undo steps")
	}
	if len(buf.Lines) != 2 {
		t.Fatalf("expected 2 lines restored after undo, got %d", len(buf.Lines))
	}
	if !buf.Redo() {
		t.Fatalf("expected redo to succeed")
	}
	if len(buf.Lines) != 3 {
		t.Fatalf("expected 3 lines after redo, got %d", len(buf.Lines))
	}
}

func TestVimperatorPrefixFreeLabels(t *testing.T) {
	labels := vimperator.GenerateLabels(180)
	if len(labels) != 180 {
		t.Fatalf("expected 180 labels, got %d", len(labels))
	}
	for i := range labels {
		for j := range labels {
			if i != j && strings.HasPrefix(labels[j], labels[i]) {
				t.Fatalf("label %q is prefix of %q", labels[i], labels[j])
			}
		}
	}

	// Verify full code token extraction with tab expansion and comment/string skipping
	toks := vimperator.ExtractVisibleCodeTokens("\tfmt.Println(calc.Compute(\"Add(19, 23)\", sum)) // ignore comment")
	gotSyms := make([]string, 0, len(toks))
	for _, tk := range toks {
		gotSyms = append(gotSyms, tk.Symbol)
	}
	want := []string{"fmt", "Println", "calc", "Compute", "sum"}
	if strings.Join(gotSyms, ",") != strings.Join(want, ",") {
		t.Fatalf("expected tokens %v, got %v", want, gotSyms)
	}
	if toks[0].DisplayCol != 4 || toks[0].RawCol != 1 {
		t.Fatalf("expected tab-expanded DisplayCol=4, RawCol=1 for fmt, got %+v", toks[0])
	}
}

func TestVimperatorAllCodeSymbolsAndReferences(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{}, true, root)
	app.BottomTab = "tests"
	_ = app.RenderFrame()
	app.ActivateVimperator()

	found := make(map[string]vimperator.HintTarget)
	for _, tg := range app.VimpTargets {
		if tg.IsCode {
			found[tg.Symbol] = tg
		}
	}
	for _, sym := range []string{"main", "calc", "NewCalculator", "sum", "Add", "prod", "Multiply", "fib10", "Fib", "fmt", "Println", "Compute"} {
		if _, ok := found[sym]; !ok {
			t.Fatalf("expected Vimperator hint on visible code symbol %q, found=%v", sym, found)
		}
	}

	// Verify hints render nearby WITHOUT overwriting any letters of visible symbols, lenses, files, or sub-tabs,
	// AND visually connect badges via matching linked backgrounds and directional ▲/▼ pointers!
	rawHintFrame := app.RenderFrame()
	hintFrame := tui.StripANSI(rawHintFrame)
	for _, intact := range []string{"func ", "main", "NewCalculator", "Multiply", "Compute", "Println", "Run", "Debug", "Zen", "Unit+Ex", "Cover %", "README.md"} {
		if !strings.Contains(hintFrame, intact) {
			t.Fatalf("expected non-overlapping hints to preserve full text %q in rendered frame", intact)
		}
	}
	if !strings.Contains(rawHintFrame, "48;5;58") || !strings.Contains(rawHintFrame, "\x1b[4;") {
		t.Fatalf("expected warm gold linked background+underline connecting code hints to symbols in f mode")
	}
	if !strings.Contains(hintFrame, "▲") || !strings.Contains(hintFrame, "▼") {
		t.Fatalf("expected directional ▲/▼ arrows connecting header/bottom-tab hints to their targets")
	}

	// Verify f Jump mode lands cleanly on NewCalculator in main.go WITHOUT auto-jumping to calculator.go or opening GoDoc!
	var newCalcHint vimperator.HintTarget
	for _, tg := range app.VimpTargets {
		if tg.Symbol == "NewCalculator" {
			newCalcHint = tg
			break
		}
	}
	if newCalcHint.Label == "" {
		t.Fatalf("expected hint label for NewCalculator in f Jump mode")
	}
	for _, ch := range newCalcHint.Label {
		app.HandleKey(string(ch))
	}
	if !strings.HasSuffix(app.ActiveFile, "main.go") {
		t.Fatalf("expected f hint on NewCalculator to stay in main.go (highlight only, no auto goto-def), got %s", app.ActiveFile)
	}
	if app.Overlay != tui.OverlayNone {
		t.Fatalf("expected f hint on NewCalculator not to auto-open overlay, got %q", app.Overlay)
	}
	if w, _, _ := analysis.TokenBoundsAt(app.ActiveBuffer().Content(), app.ActiveBuffer().Cursor.Line, app.ActiveBuffer().Cursor.Col); w != "NewCalculator" {
		t.Fatalf("expected cursor to land cleanly on NewCalculator token, got %q", w)
	}
	// Verify current token under cursor is highlighted in cursor mode!
	cursorFrame := app.RenderFrame()
	if !strings.Contains(cursorFrame, "48;5;23") || !strings.Contains(cursorFrame, "\x1b[4;") {
		t.Fatalf("expected active token under cursor to be highlighted with teal underline tint in cursor mode")
	}

	// Press Enter -> opens Quick Actions menu for NewCalculator, and choosing Go to Definition jumps to calculator.go!
	app.HandleKey("\r")
	if app.Overlay != tui.OverlayCodeActions {
		t.Fatalf("expected Enter in cursor mode to open OverlayCodeActions, got %q", app.Overlay)
	}
	actFrame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(actFrame, "Quick Actions") || !strings.Contains(actFrame, "Go to Definition") || !strings.Contains(actFrame, "Show GoDoc") {
		t.Fatalf("expected Quick Actions menu to enumerate Go to Definition & Show GoDoc for NewCalculator")
	}
	// Execute #1 (Go to Definition) via instant digit key '1'
	app.HandleKey("1")
	if !strings.HasSuffix(app.ActiveFile, "calculator.go") {
		t.Fatalf("expected Quick Action #1 (Go to Definition) on NewCalculator to open calculator.go, got %s", app.ActiveFile)
	}

	// Return to main.go and verify F uses the EXACT same unified method/colors/jump behavior as f (and Enter performs GotoDef)!
	app.OpenFile(filepath.Join(root, "go/main.go"))
	_ = app.RenderFrame()
	app.HandleKey("F")
	fUpperFrame := app.RenderFrame()
	if !strings.Contains(fUpperFrame, "48;5;58") || !strings.Contains(fUpperFrame, "\x1b[4;") {
		t.Fatalf("expected F to render the exact same warm gold linked background as f")
	}
	var newCalcHintF vimperator.HintTarget
	for _, tg := range app.VimpTargets {
		if tg.Symbol == "NewCalculator" {
			newCalcHintF = tg
			break
		}
	}
	if newCalcHintF.Label == "" {
		t.Fatalf("expected hint label for NewCalculator via F")
	}
	for _, ch := range newCalcHintF.Label {
		app.HandleKey(string(ch))
	}
	if !strings.HasSuffix(app.ActiveFile, "main.go") {
		t.Fatalf("expected F hint on NewCalculator to match f jump behavior (stay in main.go ready for Enter), got %s", app.ActiveFile)
	}
	app.HandleKey("\r")
	app.HandleKey("1")
	if !strings.HasSuffix(app.ActiveFile, "calculator.go") {
		t.Fatalf("expected Enter -> 1 after F jump on NewCalculator to open calculator.go, got %s", app.ActiveFile)
	}

	// Verify project-wide FindReferences via go/scanner
	refs := analysis.FindReferences(osfs, root, "Add")
	if len(refs) < 4 {
		t.Fatalf("expected >=4 project references for Add, got %d", len(refs))
	}
}

func TestPureModalEngineTabsCountsRegistersAndCommandMenu(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{}, true, root)

	// 1. Pure modal engine is ALWAYS active in NORMAL mode, with zero "Vim" or "Ctrl+P" strings in UI
	if app.Vim == nil || app.Vim.Mode != editor.VimNormal {
		t.Fatalf("expected pure modal NORMAL mode on startup, got %+v", app.Vim)
	}
	frame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(frame, "NORMAL") || !strings.Contains(frame, ": Cmd") || !strings.Contains(frame, "1:main.go") {
		t.Fatalf("expected NORMAL, : Cmd, and numbered tab 1:main.go in initial TUI frame")
	}
	lowerFrame := strings.ToLower(frame)
	if strings.Contains(lowerFrame, "vim") {
		t.Fatalf("expected zero mentions of 'vim' in rendered TUI frame")
	}
	if strings.Contains(lowerFrame, "ctrl+p") {
		t.Fatalf("expected zero mentions of 'ctrl+p' in rendered TUI frame")
	}

	send := func(keys ...string) {
		for _, k := range keys {
			app.HandleKey(k)
		}
	}

	// 2. Complete Tab Navigation & :tabedit / :tabnew / :tabclose / :tabonly / :tabs
	initialTabs := len(app.OpenTabs)
	if initialTabs < 2 {
		t.Fatalf("expected >=2 initial tabs, got %d", initialTabs)
	}
	firstTab := app.ActiveFile
	// gt -> next tab (2:calculator.go)
	send("g", "t")
	if app.ActiveFile == firstTab {
		t.Fatalf("expected gt to switch to next tab, stayed on %s", app.ActiveFile)
	}
	secondTab := app.ActiveFile
	// gT -> previous tab (back to 1:main.go)
	send("g", "T")
	if app.ActiveFile != firstTab {
		t.Fatalf("expected gT to return to %s, got %s", firstTab, app.ActiveFile)
	}
	// 2gt -> jump directly to 1-indexed tab #2
	send("2", "g", "t")
	if app.ActiveFile != secondTab {
		t.Fatalf("expected 2gt to jump to tab #2 (%s), got %s", secondTab, app.ActiveFile)
	}
	// :tabedit with file completion & creation
	send(":")
	for _, ch := range "tabedit " {
		send(string(ch))
	}
	compFrame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(compFrame, "calculator.go") || !strings.Contains(compFrame, "Command Menu (:)") {
		t.Fatalf("expected :tabedit space to show live file completions inside Command Menu (:)")
	}
	for _, ch := range "notes.go" {
		send(string(ch))
	}
	send("\r")
	if !strings.HasSuffix(app.ActiveFile, "notes.go") {
		t.Fatalf("expected :tabedit notes.go to open new tab notes.go, got %s", app.ActiveFile)
	}
	if len(app.OpenTabs) != initialTabs+1 {
		t.Fatalf("expected tab count %d after :tabedit notes.go, got %d", initialTabs+1, len(app.OpenTabs))
	}
	// :tabs lists numbered tabs in status
	send(":")
	for _, ch := range "tabs" {
		send(string(ch))
	}
	send("\r")
	if !strings.Contains(app.StatusMsg, "notes.go") || !strings.Contains(app.StatusMsg, "1:") {
		t.Fatalf("expected :tabs to list numbered tabs, got %q", app.StatusMsg)
	}
	// :tabclose closes notes.go
	send(":")
	for _, ch := range "tabclose" {
		send(string(ch))
	}
	send("\r")
	if len(app.OpenTabs) != initialTabs {
		t.Fatalf("expected :tabclose to reduce tab count back to %d, got %d", initialTabs, len(app.OpenTabs))
	}
	// :tabnew creates scratch tab, :tabonly keeps only current tab
	send(":")
	for _, ch := range "tabnew" {
		send(string(ch))
	}
	send("\r")
	if len(app.OpenTabs) != initialTabs+1 {
		t.Fatalf("expected :tabnew to open scratch tab, got %d tabs", len(app.OpenTabs))
	}
	send(":")
	for _, ch := range "tabonly" {
		send(string(ch))
	}
	send("\r")
	if len(app.OpenTabs) != 1 {
		t.Fatalf("expected :tabonly to keep only 1 tab, got %d", len(app.OpenTabs))
	}

	// 3. Load a clean 25-line Go test buffer
	var lines []string
	lines = append(lines, "package demo")
	lines = append(lines, `var greeting = "hello world"`)
	for i := 3; i <= 25; i++ {
		lines = append(lines, "func step"+string(rune('A'+(i-3)%26))+"(alpha, beta int) int { return alpha + beta }")
	}
	modalPath := filepath.Join(root, "go/modaltest.go")
	_ = osfs.WriteFile(modalPath, strings.Join(lines, "\n"))
	app.OpenFile(modalPath)
	buf := app.ActiveBuffer()

	// 4. Numeric counts: 15j goes down 15 lines, 10k goes UP 10 lines!
	buf.Cursor = editor.Pos{Line: 0, Col: 0}
	send("1", "5", "j")
	if buf.Cursor.Line != 15 {
		t.Fatalf("15j expected line 15, got %d", buf.Cursor.Line)
	}
	send("1", "0", "k")
	if buf.Cursor.Line != 5 {
		t.Fatalf("10k expected line 5 (15 - 10), got %d", buf.Cursor.Line)
	}

	// 5. Word motions w / b / e with counts (`w`, `3w`, `2b`, `b`)
	buf.Cursor = editor.Pos{Line: 2, Col: 0} // "func stepA(alpha, beta int) int { return alpha + beta }"
	send("w")
	if buf.Cursor.Col != 5 { // start of "stepA"
		t.Fatalf("w from col 0 expected col 5 (stepA), got %d", buf.Cursor.Col)
	}
	send("3", "w") // "(" -> "alpha" -> ","
	if buf.Cursor.Col != 16 {
		t.Fatalf("3w expected col 16 (','), got %d (%q)", buf.Cursor.Col, buf.Lines[2][buf.Cursor.Col:])
	}
	send("2", "b") // back to "alpha", then "("
	if buf.Cursor.Col != 10 {
		t.Fatalf("2b expected col 10 ('('), got %d", buf.Cursor.Col)
	}
	send("b")
	if buf.Cursor.Col != 5 {
		t.Fatalf("b expected col 5 (stepA), got %d", buf.Cursor.Col)
	}

	// 6. Registers: `"ayy`, `"Ayy` (append), `"0p` (yank preserved after `dd`), `"1p` (delete ring), `"_dd` (black hole)
	buf.Cursor = editor.Pos{Line: 0, Col: 0}
	send(`"`)
	if !app.Vim.PendingReg {
		t.Fatalf("expected PendingReg=true after pressing quote")
	}
	regHintFrame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(regHintFrame, `Registers (")`) {
		t.Fatalf("expected live Registers (\") hint popup when pressing quote")
	}
	if strings.Contains(strings.ToLower(regHintFrame), "vim") {
		t.Fatalf("expected zero mentions of 'vim' in Register hint popup")
	}
	send("a", "y", "y") // yank line 0 ("package demo") into register "a
	if e, ok := app.Vim.ReadRegister('a'); !ok || !e.Linewise || strings.TrimSpace(e.Text) != "package demo" {
		t.Fatalf("expected register 'a' to contain linewise 'package demo', got %+v", e)
	}
	// Uppercase "A appends line 1 to register "a!
	buf.Cursor = editor.Pos{Line: 1, Col: 0}
	send(`"`, "A", "y", "y")
	if e, ok := app.Vim.ReadRegister('a'); !ok || !strings.Contains(e.Text, "package demo") || !strings.Contains(e.Text, "hello world") {
		t.Fatalf("expected uppercase \"Ayy to append to register 'a', got %+v", e)
	}

	// Default yy writes "0, then dd writes "1 and ", while "0 still keeps the last yank!
	buf.Cursor = editor.Pos{Line: 3, Col: 0}
	yankedLine := buf.Lines[3]
	send("y", "y")
	buf.Cursor = editor.Pos{Line: 4, Col: 0}
	deletedLine := buf.Lines[4]
	send("d", "d")
	if e0, ok := app.Vim.ReadRegister('0'); !ok || strings.TrimSpace(e0.Text) != yankedLine {
		t.Fatalf("expected register \"0 to preserve last yank %q after dd, got %+v", yankedLine, e0)
	}
	if e1, ok := app.Vim.ReadRegister('1'); !ok || strings.TrimSpace(e1.Text) != deletedLine {
		t.Fatalf("expected register \"1 to hold deleted line %q, got %+v", deletedLine, e1)
	}

	// Black-hole register "_dd MUST NOT overwrite unnamed register "
	beforeUnnamed, _ := app.Vim.ReadRegister('"')
	send(`"`, "_", "d", "d")
	afterUnnamed, _ := app.Vim.ReadRegister('"')
	if afterUnnamed.Text != beforeUnnamed.Text {
		t.Fatalf("expected \"_dd black-hole delete not to overwrite unnamed register")
	}

	// Paste from named register `"ap` + Undo `u` + Redo `U` (no Ctrl needed!)
	origLines := len(buf.Lines)
	send(`"`, "a", "p")
	if len(buf.Lines) != origLines+2 {
		t.Fatalf("expected \"ap to paste 2 lines from register a, lines %d -> %d", origLines, len(buf.Lines))
	}
	send("u")
	if len(buf.Lines) != origLines {
		t.Fatalf("expected u to undo paste back to %d lines, got %d", origLines, len(buf.Lines))
	}
	send("U")
	if len(buf.Lines) != origLines+2 {
		t.Fatalf("expected U (no Ctrl) to redo paste back to %d lines, got %d", origLines+2, len(buf.Lines))
	}

	// 7. Operators + Text Objects (`ci"`, `gc` toggle comment, `m` + `'`)
	buf.Cursor = editor.Pos{Line: 1, Col: 18} // inside "hello world"
	send("c", "i", `"`)
	if app.Vim.Mode != editor.VimInsert {
		t.Fatalf("expected INSERT mode after ci\"")
	}
	send("G", "o", "\x1b")
	if buf.Lines[1] != `var greeting = "Go"` {
		t.Fatalf("expected ci\" + Go to produce var greeting = \"Go\", got %q", buf.Lines[1])
	}
	// gc toggles line comment without Ctrl+/
	send("g", "c")
	if !strings.HasPrefix(buf.Lines[1], "// ") {
		t.Fatalf("expected gc to comment line 1, got %q", buf.Lines[1])
	}
	send("g", "c")
	if strings.HasPrefix(buf.Lines[1], "// ") {
		t.Fatalf("expected second gc to uncomment line 1, got %q", buf.Lines[1])
	}

	// Marks (`ma` then `10j` then `'a`)
	buf.Cursor = editor.Pos{Line: 2, Col: 0}
	send("m", "a", "1", "0", "j")
	if buf.Cursor.Line != 12 {
		t.Fatalf("expected line 12 after 10j, got %d", buf.Cursor.Line)
	}
	send("'", "a")
	if buf.Cursor.Line != 2 {
		t.Fatalf("expected 'a to jump back to mark line 2, got %d", buf.Cursor.Line)
	}

	// K shows GoDoc hover without Ctrl/Alt
	app.OpenFile(filepath.Join(root, "go/main.go"))
	mainBuf := app.ActiveBuffer()
	for i, l := range mainBuf.Lines {
		if idx := strings.Index(l, "NewCalculator"); idx >= 0 {
			mainBuf.Cursor = editor.Pos{Line: i, Col: idx + 1}
			break
		}
	}
	send("K")
	if app.Overlay != tui.OverlayHover {
		t.Fatalf("expected K to open GoDoc hover overlay, got %q", app.Overlay)
	}
	send("\x1b")

	// Leader hint popups (`Space` and `g`) must contain zero "vim" mentions
	send(" ")
	spaceFrame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(spaceFrame, "SPACE LEADER") || strings.Contains(strings.ToLower(spaceFrame), "vim") {
		t.Fatalf("expected SPACE LEADER popup with zero 'vim' mentions")
	}
	send("\x1b")
	send("g")
	gFrame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(gFrame, "Next Tab") || !strings.Contains(gFrame, "Prev Tab") || strings.Contains(strings.ToLower(gFrame), "vim") {
		t.Fatalf("expected g leader popup showing gt/gT and zero 'vim' mentions")
	}
	send("\x1b")

	// 8. Unified Command Menu (`:`) + `:reg`, `:12`, `:%s/alpha/val/g`
	app.OpenFile(modalPath)
	buf = app.ActiveBuffer()
	send(":")
	if app.Overlay != tui.OverlayExCmd {
		t.Fatalf("expected OverlayExCmd on pressing ':', got %q", app.Overlay)
	}
	exFrame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(exFrame, "Command Menu (:)") || !strings.Contains(exFrame, ":tabedit") || !strings.Contains(exFrame, ":reg") {
		t.Fatalf("expected unified Command Menu (:) popup to render :tabedit and :reg")
	}
	if strings.Contains(strings.ToLower(exFrame), "vim") || strings.Contains(strings.ToLower(exFrame), "real ") {
		t.Fatalf("expected zero mentions of 'vim' or 'real' in Command Menu (:)")
	}
	// Type `reg` and press Enter -> opens OverlayRegs
	send("r", "e", "g", "\r")
	if app.Overlay != tui.OverlayRegs {
		t.Fatalf("expected :reg to open OverlayRegs, got %q", app.Overlay)
	}
	regModal := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(regModal, "Registers (:reg)") || strings.Contains(strings.ToLower(regModal), "vim") {
		t.Fatalf("expected Registers (:reg) modal with zero 'vim' mentions")
	}
	send("\x1b") // close regs modal

	// Jump to line 11 via `:11<Enter>` and verify live preview in Command Menu
	send(":", "1", "1")
	linePreview := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(linePreview, "Go to line 11") {
		t.Fatalf("expected Command Menu to show live preview 'Go to line 11'")
	}
	send("\r")
	if buf.Cursor.Line != 10 {
		t.Fatalf("expected :11 to jump to 0-indexed line 10, got %d", buf.Cursor.Line)
	}

	// Test :123, :+5, :-5, :$ on a 150-line file
	var bigLines []string
	bigLines = append(bigLines, "package bigfile")
	for i := 2; i <= 150; i++ {
		bigLines = append(bigLines, "var lineVal = 1")
	}
	bigPath := filepath.Join(root, "go/bigfile.go")
	_ = osfs.WriteFile(bigPath, strings.Join(bigLines, "\n"))
	app.OpenFile(bigPath)
	bigBuf := app.ActiveBuffer()
	send(":", "1", "2", "3", "\r")
	if bigBuf.Cursor.Line != 122 {
		t.Fatalf("expected :123 to jump to 0-indexed line 122, got %d", bigBuf.Cursor.Line)
	}
	send(":", "+", "5", "\r")
	if bigBuf.Cursor.Line != 127 {
		t.Fatalf("expected :+5 to jump to 0-indexed line 127, got %d", bigBuf.Cursor.Line)
	}
	send(":", "-", "1", "0", "\r")
	if bigBuf.Cursor.Line != 117 {
		t.Fatalf("expected :-10 to jump to 0-indexed line 117, got %d", bigBuf.Cursor.Line)
	}
	send(":", "$", "\r")
	if bigBuf.Cursor.Line != 149 {
		t.Fatalf("expected :$ to jump to last line (0-indexed 149), got %d", bigBuf.Cursor.Line)
	}

	// Global search & replace via `:%s/alpha/val/g<Enter>`
	app.OpenFile(modalPath)
	buf = app.ActiveBuffer()
	send(":")
	for _, ch := range "%s/alpha/val/g" {
		send(string(ch))
	}
	send("\r")
	if strings.Contains(buf.Content(), "alpha") || !strings.Contains(buf.Content(), "val") {
		t.Fatalf("expected :%%s/alpha/val/g to replace all occurrences of alpha with val")
	}
}

func TestZenModeToggleLayoutAndRestoration(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 140, 40, tui.OutputCallbacks{}, true, root)

	send := func(keys ...string) {
		for _, k := range keys {
			app.HandleKey(k)
		}
	}

	// Enter Zen Mode via :zen
	send(":", "z", "e", "n", "\r")
	if !app.ZenMode {
		t.Fatalf("expected :zen to activate ZenMode")
	}
	zenFrame := tui.StripANSI(app.RenderFrame())
	if app.Layout.SidebarVisible || app.Layout.BottomVisible {
		t.Fatalf("expected sidebar and bottom drawer hidden in ZenMode")
	}
	if app.Layout.EditorRect.X <= 0 {
		t.Fatalf("expected centered EditorRect with horizontal breathing margins in ZenMode on 140-col screen, got X=%d", app.Layout.EditorRect.X)
	}
	if !strings.Contains(zenFrame, "ZEN · NORMAL") || !strings.Contains(zenFrame, "Exit Zen (:zen)") {
		t.Fatalf("expected Zen header and status strip in ZenMode frame")
	}
	if strings.Contains(zenFrame, "PROJECT:") || strings.Contains(zenFrame, "CHARM-IDE Go") {
		t.Fatalf("expected distracting IDE chrome hidden in ZenMode")
	}

	// Editing & navigation (:11 and f hints) still work inside Zen Mode
	send(":", "1", "1", "\r")
	if app.ActiveBuffer().Cursor.Line != 10 {
		t.Fatalf("expected :11 to jump to line 11 inside ZenMode, got %d", app.ActiveBuffer().Cursor.Line)
	}
	send("f")
	if app.Overlay != tui.OverlayVimperator {
		t.Fatalf("expected f hints to activate inside ZenMode")
	}
	send("\x1b")

	// Exit Zen Mode via Space Z and verify sidebar + bottom drawer are restored!
	send(" ", "Z")
	if app.ZenMode {
		t.Fatalf("expected Space Z to exit ZenMode")
	}
	if !app.SidebarVisible || !app.BottomVisible {
		t.Fatalf("expected previous sidebar and bottom drawer visibility restored after exiting ZenMode")
	}
}

func TestSwappedHintKeysPageScrollAndQuitTabSemantics(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 140, 40, tui.OutputCallbacks{}, true, root)
	_ = app.RenderFrame()

	send := func(keys ...string) {
		for _, k := range keys {
			app.HandleKey(k)
		}
	}

	// 1. Lowercase 'f' and uppercase 'F' invoke the EXACT SAME unified hint call, colors, and targets
	send("f")
	if app.Overlay != tui.OverlayVimperator {
		t.Fatalf("expected lowercase f to activate Jump hints, got overlay=%q", app.Overlay)
	}
	fFrame := app.RenderFrame()
	if !strings.Contains(fFrame, "48;5;58") || !strings.Contains(fFrame, "\x1b[4;") {
		t.Fatalf("expected lowercase f Jump hints to render gold linked background")
	}
	fCount := len(app.VimpTargets)
	send("\x1b")

	send("F")
	if app.Overlay != tui.OverlayVimperator {
		t.Fatalf("expected uppercase F to activate Jump hints, got overlay=%q", app.Overlay)
	}
	FFrame := app.RenderFrame()
	if FFrame != fFrame {
		t.Fatalf("expected uppercase F and lowercase f to render the exact same colored hint frame")
	}
	if len(app.VimpTargets) != fCount {
		t.Fatalf("expected f and F to expose identical unified target counts, got f=%d F=%d", fCount, len(app.VimpTargets))
	}
	send("\x1b")

	// 2. 'g' leader popup advertises gj/gk page scrolling
	send("g")
	gPopup := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(gPopup, "Page Down") || !strings.Contains(gPopup, "Page Up") {
		t.Fatalf("expected g popup to list gj/gk page scroll shortcuts")
	}
	send("\x1b")

	// 3. Page scrolling via gj, 2gj, gk, PageDown (\x1b[6~), PageUp (\x1b[5~) on a 150-line file
	var bigLines []string
	bigLines = append(bigLines, "package scrolltest")
	for i := 2; i <= 150; i++ {
		bigLines = append(bigLines, "var rowItem = 42")
	}
	scrollPath := filepath.Join(root, "go/scrolltest.go")
	_ = osfs.WriteFile(scrollPath, strings.Join(bigLines, "\n"))
	app.OpenFile(scrollPath)
	_ = app.RenderFrame()
	buf := app.ActiveBuffer()
	buf.Cursor = editor.Pos{Line: 0, Col: 0}
	buf.ScrollTop = 0

	send("g", "j")
	afterGJ := buf.Cursor.Line
	if afterGJ < 10 || buf.ScrollTop <= 0 {
		t.Fatalf("expected gj to page down >=10 lines and advance ScrollTop, got line=%d scrollTop=%d", afterGJ, buf.ScrollTop)
	}

	send("2", "g", "j")
	after2GJ := buf.Cursor.Line
	if after2GJ <= afterGJ+15 {
		t.Fatalf("expected 2gj to jump two pages further down, got line %d -> %d", afterGJ, after2GJ)
	}

	send("g", "k")
	if buf.Cursor.Line >= after2GJ-5 {
		t.Fatalf("expected gk to page back up, got line %d -> %d", after2GJ, buf.Cursor.Line)
	}

	beforePgDn := buf.Cursor.Line
	send("\x1b[6~") // physical PageDown
	if buf.Cursor.Line <= beforePgDn+5 {
		t.Fatalf("expected PageDown (\\x1b[6~) to scroll down, got line %d -> %d", beforePgDn, buf.Cursor.Line)
	}
	afterPgDn := buf.Cursor.Line
	send("\x1b[5~") // physical PageUp
	if buf.Cursor.Line >= afterPgDn-5 {
		t.Fatalf("expected PageUp (\\x1b[5~) to scroll up, got line %d -> %d", afterPgDn, buf.Cursor.Line)
	}

	// 4. :q closes only current tab when > 1 tabs are open; :qa closes entire IDE immediately
	if len(app.OpenTabs) < 3 {
		t.Fatalf("expected >=3 open tabs before testing :q/:qa, got %d", len(app.OpenTabs))
	}
	tabsBeforeQ := len(app.OpenTabs)
	send(":", "q", "\r")
	if !app.InIDE {
		t.Fatalf("expected :q with %d tabs open to stay inside IDE, but InIDE became false", tabsBeforeQ)
	}
	if len(app.OpenTabs) != tabsBeforeQ-1 {
		t.Fatalf("expected :q to close only 1 tab (%d -> %d), got %d", tabsBeforeQ, tabsBeforeQ-1, len(app.OpenTabs))
	}

	// :qa exits CharmIDE immediately even with multiple tabs still open
	if len(app.OpenTabs) < 2 {
		t.Fatalf("expected >=2 tabs still open before :qa, got %d", len(app.OpenTabs))
	}
	send(":", "q", "a", "\r")
	if app.InIDE {
		t.Fatalf("expected :qa to close everything and exit IDE (InIDE=false)")
	}

	// :q on the last single tab exits CharmIDE
	app2 := tui.NewApp(osfs, 140, 40, tui.OutputCallbacks{}, true, root)
	for _, ch := range ":tabonly\r" {
		app2.HandleKey(string(ch))
	}
	if len(app2.OpenTabs) != 1 || !app2.InIDE {
		t.Fatalf("expected 1 open tab in IDE after :tabonly, got tabs=%d inIDE=%v", len(app2.OpenTabs), app2.InIDE)
	}
	for _, ch := range ":q\r" {
		app2.HandleKey(string(ch))
	}
	if app2.InIDE {
		t.Fatalf("expected :q on last remaining tab to exit IDE")
	}
}

func TestPanelFocusScrollResizeAndMaximize(t *testing.T) {
	osfs := fs.NewOSFS()
	bigRoot := t.TempDir()
	// Create a synthetic multi-file Go project with 30 files & multiple diagnostics
	for i := 1; i <= 30; i++ {
		name := filepath.Join(bigRoot, "file"+string(rune('a'+(i-1)/26))+string(rune('a'+(i-1)%26))+".go")
		src := "package bigproj\nimport \"sync\"\nfunc F() {\n\tx := 0\n\tvar wg sync.WaitGroup\n\twg.Add(1)\n\tgo func() { defer wg.Done(); x++ }()\n\twg.Wait()\n\t_ = x\n}\n"
		_ = osfs.WriteFile(name, src)
	}
	app := tui.NewApp(osfs, 140, 38, tui.OutputCallbacks{}, true, bigRoot)
	_ = app.RenderFrame()

	send := func(keys ...string) {
		for _, k := range keys {
			app.HandleKey(k)
		}
	}

	// 1. Focus Explorer via Space e, scroll down 25 items; Editor MUST NOT scroll!
	edScrollBefore := app.ActiveBuffer().ScrollTop
	edLineBefore := app.ActiveBuffer().Cursor.Line
	send(" ", "e")
	if app.Focus != "explorer" {
		t.Fatalf("expected Space e to focus explorer, got %q", app.Focus)
	}
	for i := 0; i < 22; i++ {
		send("j")
	}
	if app.ExplorerIdx != 22 || app.ExplorerScroll <= 0 {
		t.Fatalf("expected explorer to scroll down to idx=22 with Scroll>0, got idx=%d scroll=%d", app.ExplorerIdx, app.ExplorerScroll)
	}
	if app.ActiveBuffer().ScrollTop != edScrollBefore || app.ActiveBuffer().Cursor.Line != edLineBefore {
		t.Fatalf("expected editor NOT to scroll while explorer is focused")
	}

	// Widen sidebar using '+' inside explorer, then verify Layout.SidebarRect.W grew
	origSideW := app.Layout.SidebarRect.W
	send("+", "+")
	_ = app.RenderFrame()
	if app.Layout.SidebarRect.W <= origSideW {
		t.Fatalf("expected sidebar width to grow after ++, %d -> %d", origSideW, app.Layout.SidebarRect.W)
	}

	// Maximize sidebar with 'm'
	send("m")
	_ = app.RenderFrame()
	if app.MaximizedPanel != "explorer" || app.Layout.SidebarRect.W != app.Cols || app.Layout.EditorRect.W != 0 {
		t.Fatalf("expected maximized explorer to fill full width, got max=%q sideW=%d edW=%d", app.MaximizedPanel, app.Layout.SidebarRect.W, app.Layout.EditorRect.W)
	}
	// Restore with 'm'
	send("m")
	_ = app.RenderFrame()
	if app.MaximizedPanel != "" || app.Layout.EditorRect.W == 0 {
		t.Fatalf("expected second m to restore split layout")
	}

	// 2. Focus Problems via Space P and scroll through diagnostics without scrolling Editor!
	send(" ", "P")
	if app.Focus != "bottom" || app.BottomTab != "problems" {
		t.Fatalf("expected Space P to focus Problems panel, got focus=%q tab=%q", app.Focus, app.BottomTab)
	}
	for i := 0; i < 15; i++ {
		send("j")
	}
	if app.ProblemsIdx != 15 || app.ProblemsScroll <= 0 {
		t.Fatalf("expected Problems to scroll to idx=15 with ProblemsScroll>0, got idx=%d scroll=%d", app.ProblemsIdx, app.ProblemsScroll)
	}
	if app.ActiveBuffer().Cursor.Line != edLineBefore {
		t.Fatalf("expected editor cursor NOT to move while scrolling Problems")
	}

	// Grow bottom panel height via '+' and verify BottomRect.H grows
	origBotH := app.Layout.BottomRect.H
	send("+", "+")
	_ = app.RenderFrame()
	if app.Layout.BottomRect.H <= origBotH {
		t.Fatalf("expected bottom panel height to grow after ++, %d -> %d", origBotH, app.Layout.BottomRect.H)
	}

	// Maximize Problems via 'm' -> BottomRect takes full body height (Rows - 2)
	send("m")
	_ = app.RenderFrame()
	if app.MaximizedPanel != "bottom" || app.Layout.BottomRect.H != app.Rows-2 {
		t.Fatalf("expected maximized bottom panel height %d, got %d (max=%q)", app.Rows-2, app.Layout.BottomRect.H, app.MaximizedPanel)
	}

	// Press Enter on Problem #15 -> restores split layout, jumps to that file & line, focuses editor!
	send("\r")
	_ = app.RenderFrame()
	if app.Focus != "editor" || app.MaximizedPanel != "" {
		t.Fatalf("expected Enter on Problem to jump into editor & restore layout, got focus=%q max=%q", app.Focus, app.MaximizedPanel)
	}

	// 3. Mouse wheel over Sidebar scrolls Explorer even while Editor has focus!
	prevExpScroll := app.ExplorerScroll
	app.HandleMouse("wheel-up", app.Layout.SidebarRect.X+2, app.Layout.SidebarRect.Y+2, false)
	if app.ExplorerScroll >= prevExpScroll {
		t.Fatalf("expected mouse wheel over sidebar to scroll explorer (%d -> %d)", prevExpScroll, app.ExplorerScroll)
	}
}

func TestFHintsAndClickPanelFocusAndMaximize(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 140, 38, tui.OutputCallbacks{}, true, root)
	_ = app.RenderFrame()

	findHint := func(payload string) string {
		for _, target := range app.VimpTargets {
			if target.Payload == payload {
				return target.Label
			}
		}
		return ""
	}
	typeStr := func(s string) {
		for _, ch := range s {
			app.HandleKey(string(ch))
		}
	}

	// 1. Press lowercase f -> panel focus, panel maximize, bottom tabs, and problem hints MUST exist
	app.HandleKey("f")
	if app.Overlay != tui.OverlayVimperator {
		t.Fatalf("expected f to activate Jump Hints, got %q", app.Overlay)
	}
	required := []string{
		"panel-focus|explorer",
		"panel-focus|outline",
		"panel-focus|editor",
		"panel-max|explorer",
		"panel-max|editor",
		"panel-max|bottom",
		"bottom-tab|problems",
	}
	for _, p := range required {
		if findHint(p) == "" {
			t.Fatalf("expected f jump hints to include target %q", p)
		}
	}

	// Switch to Problems purely via f hint, then verify f exposes problem|0!
	probTabLbl := findHint("bottom-tab|problems")
	typeStr(probTabLbl)
	if app.Focus != "bottom" || app.BottomTab != "problems" {
		t.Fatalf("expected f hint %q to focus problems tab, got focus=%q tab=%q", probTabLbl, app.Focus, app.BottomTab)
	}
	app.HandleKey("f")
	if findHint("problem|0") == "" {
		t.Fatalf("expected f jump hints to include problem|0 when Problems tab is visible")
	}

	// Focus Explorer purely via f hint (no Space, no Tab)
	expLbl := findHint("panel-focus|explorer")
	typeStr(expLbl)
	if app.Focus != "explorer" {
		t.Fatalf("expected typing f hint %q to focus explorer, got %q", expLbl, app.Focus)
	}

	// From inside Explorer, press f and select panel-focus|outline -> focuses Outline!
	app.HandleKey("f")
	outLbl := findHint("panel-focus|outline")
	if outLbl == "" {
		t.Fatalf("expected panel-focus|outline hint from Explorer")
	}
	typeStr(outLbl)
	if app.Focus != "outline" {
		t.Fatalf("expected f hint %q to focus outline, got %q", outLbl, app.Focus)
	}

	// From inside Outline, press f and maximize Bottom Panel via panel-max|bottom!
	app.HandleKey("f")
	maxBotLbl := findHint("panel-max|bottom")
	if maxBotLbl == "" {
		t.Fatalf("expected panel-max|bottom hint")
	}
	typeStr(maxBotLbl)
	if app.MaximizedPanel != "bottom" || app.Focus != "bottom" {
		t.Fatalf("expected f hint %q to maximize bottom panel, got max=%q focus=%q", maxBotLbl, app.MaximizedPanel, app.Focus)
	}

	// While Bottom Panel is maximized, pressing f or F MUST NOT include invisible code symbols or lines, and MUST still allow unmaximizing!
	app.HandleKey("f")
	for _, target := range app.VimpTargets {
		if target.IsCode || target.IsLine {
			t.Fatalf("expected zero phantom code/line hints while bottom panel is maximized, got %+v", target)
		}
	}
	unmaxLbl := findHint("panel-max|bottom")
	if unmaxLbl == "" {
		t.Fatalf("expected panel-max|bottom hint while maximized so user can restore with f")
	}
	typeStr(unmaxLbl)
	if app.MaximizedPanel != "" {
		t.Fatalf("expected selecting panel-max|bottom again to restore split layout, got %q", app.MaximizedPanel)
	}

	// Verify F on panel-focus|explorer matches f behavior (focuses explorer cleanly)!
	_ = app.RenderFrame()
	app.HandleKey("F")
	expActLbl := findHint("panel-focus|explorer")
	if expActLbl == "" {
		t.Fatalf("expected F hints to include panel-focus|explorer")
	}
	typeStr(expActLbl)
	if app.Focus != "explorer" || app.MaximizedPanel != "" {
		t.Fatalf("expected F on panel-focus|explorer to focus explorer like f, got focus=%q max=%q", app.Focus, app.MaximizedPanel)
	}

	// 2. Mouse click on panel-focus|explorer header & panel-max|explorer button
	_ = app.RenderFrame()
	var expFocusHB, expMaxHB tui.Hitbox
	for _, hb := range app.Hitboxes {
		if hb.Kind == "panel-focus" && hb.Payload == "explorer" {
			expFocusHB = hb
		}
		if hb.Kind == "panel-max" && hb.Payload == "explorer" {
			expMaxHB = hb
		}
	}
	if expFocusHB.Kind == "" || expMaxHB.Kind == "" {
		t.Fatalf("expected clickable panel-focus and panel-max hitboxes for explorer")
	}
	app.FocusPanel("editor")
	app.HandleMouse("click", expFocusHB.ColStart, expFocusHB.Row, false)
	if app.Focus != "explorer" {
		t.Fatalf("expected mouse click on PROJECT header to focus explorer, got %q", app.Focus)
	}
	app.HandleMouse("click", expMaxHB.ColStart, expMaxHB.Row, false)
	if app.MaximizedPanel != "explorer" {
		t.Fatalf("expected mouse click on [⤢] badge to maximize explorer, got %q", app.MaximizedPanel)
	}
}

func TestHelixSplitWindowsAndBuffers(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 160, 44, tui.OutputCallbacks{}, true, root)
	_ = app.RenderFrame()

	send := func(keys ...string) {
		for _, k := range keys {
			app.HandleKey(k)
		}
	}
	typeStr := func(s string) {
		for _, ch := range s {
			app.HandleKey(string(ch))
		}
	}

	if app.WindowCount() != 1 {
		t.Fatalf("expected initial WindowCount=1, got %d", app.WindowCount())
	}

	// 1. Vertical split of the SAME buffer via `Space w` (WINDOW mode) + `v` + `Esc` -> two windows with independent cursors!
	origFile := app.ActiveFile
	origWinID := app.ActiveWinID
	app.ActiveBuffer().Cursor = editor.Pos{Line: 0, Col: 0}
	send(" ", "w", "v")
	if app.VimMode != editor.VimWindow {
		t.Fatalf("expected Space w to enter persistent WINDOW mode, got %q", app.VimMode)
	}
	send("\x1b")
	if app.VimMode != editor.VimNormal {
		t.Fatalf("expected Esc to exit WINDOW mode back to NORMAL, got %q", app.VimMode)
	}
	_ = app.RenderFrame()
	if app.WindowCount() != 2 {
		t.Fatalf("expected Space w -> v to create 2 windows, got %d", app.WindowCount())
	}
	win2ID := app.ActiveWinID
	if win2ID == origWinID {
		t.Fatalf("expected Space w -> v to focus newly created split window")
	}
	// Move cursor down in window 2, then focus back to window 1 via `Space w` -> `h` -> `Esc` -> window 1 cursor MUST still be line 0!
	send("j", "j", "j", "j", "j")
	if app.ActiveBuffer().Cursor.Line != 5 {
		t.Fatalf("expected cursor at line 5 in split 2, got %d", app.ActiveBuffer().Cursor.Line)
	}
	send(" ", "w", "h", "\x1b")
	_ = app.RenderFrame()
	if app.ActiveWinID != origWinID {
		t.Fatalf("expected Space w -> h to move focus back to left window %d, got %d", origWinID, app.ActiveWinID)
	}
	if app.ActiveBuffer().Cursor.Line != 0 {
		t.Fatalf("expected split 1 to preserve independent cursor line 0, got %d", app.ActiveBuffer().Cursor.Line)
	}
	if app.ActiveFile != origFile {
		t.Fatalf("expected split 1 to still show %q, got %q", origFile, app.ActiveFile)
	}

	// 2. Open a different file in split 2 using `Space w` -> `l` -> `Esc` + `:hsplit go/calculator.go`
	send(" ", "w", "l", "\x1b")
	typeStr(":hsplit go/calculator.go\r")
	_ = app.RenderFrame()
	if app.WindowCount() != 3 {
		t.Fatalf("expected :hsplit go/calculator.go to create 3 windows, got %d", app.WindowCount())
	}
	if !strings.HasSuffix(app.ActiveFile, "calculator.go") {
		t.Fatalf("expected newly split window to show calculator.go, got %q", app.ActiveFile)
	}

	// 3. Rendered frame must display split window indicators & WIN 3/3 badge!
	frame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(frame, "WIN ") || !strings.Contains(frame, "[1]") || !strings.Contains(frame, "[2]") || !strings.Contains(frame, "[3]") {
		t.Fatalf("expected split frame to render [1]/[2]/[3] window headers and WIN badge")
	}

	// 4. Uppercase F Jump Hints must expose win-focus / win-close targets AND code hints across multiple split panes!
	send("F")
	if app.Overlay != tui.OverlayVimperator {
		t.Fatalf("expected F to activate Jump Hints across splits")
	}
	winFocusTargets := 0
	codeWinIDs := map[string]bool{}
	for _, tgt := range app.VimpTargets {
		if strings.HasPrefix(tgt.Payload, "win-focus|") {
			winFocusTargets++
		}
		if tgt.IsCode && tgt.Payload != "" {
			codeWinIDs[tgt.Payload] = true
		}
	}
	if winFocusTargets < 3 {
		t.Fatalf("expected >=3 win-focus F hint targets for 3 splits, got %d", winFocusTargets)
	}
	if len(codeWinIDs) < 2 {
		t.Fatalf("expected F hints to target code symbols across multiple split windows, got %d distinct windows", len(codeWinIDs))
	}
	send("\x1b")

	// 5. Helix Buffer Picker (`Space b`) lists open buffers without confusing windows and buffers
	send(" ", "b")
	if app.Overlay != tui.OverlayBuffers || len(app.PaletteItems) < 2 {
		t.Fatalf("expected Space b to open OverlayBuffers with >=2 buffers, got overlay=%q items=%d", app.Overlay, len(app.PaletteItems))
	}
	send("\r")
	if app.Overlay != tui.OverlayNone {
		t.Fatalf("expected Enter in Buffer Picker to select buffer and close modal")
	}

	// 6. Helix `gn` / `gp` cycles buffers inside active window without changing WindowCount
	beforeFile := app.ActiveFile
	send("g", "n")
	if app.WindowCount() != 3 {
		t.Fatalf("expected gn to preserve 3 split windows, got %d", app.WindowCount())
	}
	if app.ActiveFile == beforeFile && len(app.OpenTabs) > 1 {
		t.Fatalf("expected gn to switch active window buffer away from %q", beforeFile)
	}

	// 7. `:q` closes ONLY the active split window (3 -> 2) while keeping ALL buffers open!
	bufsBeforeQ := len(app.OpenTabs)
	typeStr(":q\r")
	_ = app.RenderFrame()
	if app.WindowCount() != 2 {
		t.Fatalf("expected :q to close active split (3 -> 2), got %d", app.WindowCount())
	}
	if len(app.OpenTabs) != bufsBeforeQ {
		t.Fatalf("expected :q closing split window to keep open buffers intact (%d -> %d)", bufsBeforeQ, len(app.OpenTabs))
	}

	// 8. `Space w` -> `t` -> `Esc` swaps split orientation and `:only` collapses back to 1 window
	send(" ", "w", "t", "\x1b")
	typeStr(":only\r")
	_ = app.RenderFrame()
	if app.WindowCount() != 1 {
		t.Fatalf("expected :only to collapse splits to 1 window, got %d", app.WindowCount())
	}
}

func TestZeroModifiersAndZeroFKeysAcrossProject(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 160, 44, tui.OutputCallbacks{}, true, root)
	_ = app.RenderFrame()

	// 1. Ex command catalog must NEVER mention Ctrl+, Alt+, or F1..F12!
	for _, cmd := range editor.DefaultExCommands() {
		for _, banned := range []string{"Ctrl+", "Alt+", "Meta+", "F1", "F2", "F3", "F4", "F5", "F6", "F7", "F8", "F9", "F10", "F11", "F12"} {
			if strings.Contains(cmd.Description, banned) {
				t.Fatalf("Ex command %q still mentions banned modifier/F-key %q: %q", cmd.Cmd, banned, cmd.Description)
			}
		}
	}

	// 2. Ctrl control codes (\x00 Ctrl+Space, \x02 Ctrl+B, \x04 Ctrl+D, \x06 Ctrl+F, \x12 Ctrl+R, \x15 Ctrl+U) and F1..F12 CSI codes MUST do nothing!
	buf := app.ActiveBuffer()
	buf.Cursor = editor.Pos{Line: 0, Col: 0}
	buf.ScrollTop = 0
	for _, seq := range []string{
		"\x00", "\x02", "\x04", "\x06", "\x12", "\x15",
		"\x1bOP", "\x1bOQ", "\x1bOR", "\x1bOS",
		"\x1b[15~", "\x1b[17~", "\x1b[18~", "\x1b[19~", "\x1b[20~", "\x1b[21~", "\x1b[23~", "\x1b[24~",
	} {
		app.HandleKey(seq)
	}
	if buf.Cursor.Line != 0 || buf.ScrollTop != 0 || app.Overlay != tui.OverlayNone {
		t.Fatalf("expected Ctrl/F-key sequences to be ignored, got line=%d scroll=%d overlay=%q", buf.Cursor.Line, buf.ScrollTop, app.Overlay)
	}
}

func TestQuickActionsSelectionAndBlockRefactorInTUI(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	ifSrc := `package main

func checkSign(x int) int {
	if x > 0 {
		return 1
	} else {
		return -1
	}
}
`
	ifPath := filepath.Join(root, "go/check.go")
	if err := osfs.WriteFile(ifPath, ifSrc); err != nil {
		t.Fatal(err)
	}
	app := tui.NewApp(osfs, 140, 38, tui.OutputCallbacks{}, true, root)
	app.OpenFile(ifPath)
	_ = app.RenderFrame()

	// Place cursor inside `if x > 0` (line 3, col 4) and press Enter -> Quick Actions offers "Select enclosing `if` block"
	buf := app.ActiveBuffer()
	buf.Cursor = editor.Pos{Line: 3, Col: 4}
	app.HandleKey("\r")
	if app.Overlay != tui.OverlayCodeActions {
		t.Fatalf("expected Enter to open Quick Actions overlay, got %q", app.Overlay)
	}
	// Find "select-if" action index and press its 1-based digit shortcut
	selIdx := -1
	for i, act := range app.CodeActionCtx.Actions {
		if act.ID == "select-if" {
			selIdx = i
			break
		}
	}
	if selIdx < 0 {
		t.Fatalf("expected select-if action in Quick Actions, got %+v", app.CodeActionCtx.Actions)
	}
	for i := 0; i < selIdx; i++ {
		app.HandleKey("j")
	}
	app.HandleKey("\r")
	if app.Vim.Mode != editor.VimVisual || buf.Anchor == nil {
		t.Fatalf("expected select-if action to enter Visual mode with highlighted if-block selection")
	}

	// Now press Enter on the selected `if` block -> Quick Actions offers `invert-if` -> run it!
	app.HandleKey("\r")
	if app.Overlay != tui.OverlayCodeActions || app.CodeActionCtx.NodeKind != "if" {
		t.Fatalf("expected Quick Actions on selected if-block to recognize NodeKind=if, got overlay=%q kind=%q", app.Overlay, app.CodeActionCtx.NodeKind)
	}
	invIdx := -1
	for i, act := range app.CodeActionCtx.Actions {
		if act.ID == "invert-if" {
			invIdx = i
			break
		}
	}
	if invIdx < 0 {
		t.Fatalf("expected invert-if action for selected if-block")
	}
	for i := 0; i < invIdx; i++ {
		app.HandleKey("j")
	}
	app.HandleKey("\r")
	if !strings.Contains(buf.Content(), "if x <= 0") {
		t.Fatalf("expected invert-if Quick Action to invert `if x > 0` to `if x <= 0`, got:\n%s", buf.Content())
	}
}

func TestSearchNextPrevFromCursorPosition(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	src := strings.Join([]string{
		"package main",   // 0
		"",               // 1
		"var a = alpha",  // 2 -> match 0 (line 2, col 8)
		"var b = beta",   // 3
		"var c = alpha",  // 4 -> match 1 (line 4, col 8)
		"var d = delta",  // 5
		"var e = alpha",  // 6 -> match 2 (line 6, col 8)
		"var f = gamma",  // 7
		"var g = alpha",  // 8 -> match 3 (line 8, col 8)
		"// end of file", // 9
	}, "\n")
	p := filepath.Join(root, "go/search_test_doc.go")
	if err := osfs.WriteFile(p, src); err != nil {
		t.Fatal(err)
	}
	app := tui.NewApp(osfs, 140, 38, tui.OutputCallbacks{}, true, root)
	app.OpenFile(p)
	buf := app.ActiveBuffer()

	typeStr := func(s string) {
		for _, ch := range s {
			app.HandleKey(string(ch))
		}
	}

	// 1. Start in the middle of the file (line 3) and search /alpha -> lands on line 4 (match 2/4), NOT line 2!
	buf.Cursor = editor.Pos{Line: 3, Col: 0}
	app.HandleKey("/")
	typeStr("alpha")
	app.HandleKey("\r")
	if buf.Cursor.Line != 4 || buf.Cursor.Col != 8 {
		t.Fatalf("expected /alpha from line 3 to land on (4,8), got (%d,%d)", buf.Cursor.Line, buf.Cursor.Col)
	}

	// 2. Press `n` -> lands on line 6 (match 3/4)
	app.HandleKey("n")
	if buf.Cursor.Line != 6 || buf.Cursor.Col != 8 {
		t.Fatalf("expected n from (4,8) to land on (6,8), got (%d,%d)", buf.Cursor.Line, buf.Cursor.Col)
	}

	// 3. Jump to beginning of document (`gg`) and press `n` -> MUST search from start and land on line 2 (match 1/4), NOT line 8!
	app.HandleKey("g")
	app.HandleKey("g")
	if buf.Cursor.Line != 0 {
		t.Fatalf("expected gg to move cursor to line 0, got %d", buf.Cursor.Line)
	}
	app.HandleKey("n")
	if buf.Cursor.Line != 2 || buf.Cursor.Col != 8 {
		t.Fatalf("expected n after gg to land on first match (2,8), got (%d,%d)", buf.Cursor.Line, buf.Cursor.Col)
	}

	// 4. Jump to end of document (`G`) and press `N` -> MUST search backward from end and land on line 8 (match 4/4)!
	app.HandleKey("G")
	if buf.Cursor.Line != 9 {
		t.Fatalf("expected G to move cursor to last line 9, got %d", buf.Cursor.Line)
	}
	app.HandleKey("N")
	if buf.Cursor.Line != 8 || buf.Cursor.Col != 8 {
		t.Fatalf("expected N after G to land on last match (8,8), got (%d,%d)", buf.Cursor.Line, buf.Cursor.Col)
	}

	// 5. Cursor inside the middle of `alpha` on line 6 (col 10) -> pressing `#` (backward word search) must jump to line 4, NOT stay on line 6!
	buf.Cursor = editor.Pos{Line: 6, Col: 10}
	app.HandleKey("#")
	if buf.Cursor.Line != 4 || buf.Cursor.Col != 8 {
		t.Fatalf("expected # from middle of word at (6,10) to land on previous match (4,8), got (%d,%d)", buf.Cursor.Line, buf.Cursor.Col)
	}

	// 6. From line 2, pressing `N` (backward after `/`) wraps cleanly to last match (8,8); `n` from (8,8) wraps to (2,8).
	buf.Cursor = editor.Pos{Line: 2, Col: 8}
	app.SearchForward = true
	app.HandleKey("N")
	if buf.Cursor.Line != 8 || buf.Cursor.Col != 8 {
		t.Fatalf("expected N from first match (2,8) to wrap to last match (8,8), got (%d,%d)", buf.Cursor.Line, buf.Cursor.Col)
	}
	app.HandleKey("n")
	if buf.Cursor.Line != 2 || buf.Cursor.Col != 8 {
		t.Fatalf("expected n from last match (8,8) to wrap to first match (2,8), got (%d,%d)", buf.Cursor.Line, buf.Cursor.Col)
	}
}

func TestUnifiedFFHintsNumericLinesAndZenScope(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 140, 38, tui.OutputCallbacks{}, true, root)
	_ = app.RenderFrame()

	send := func(keys ...string) {
		for _, k := range keys {
			app.HandleKey(k)
		}
	}

	// 1. Both f and F MUST expose the exact same target list (no editor-only lowercase f mode!)
	send("f")
	fTargets := append([]vimperator.HintTarget(nil), app.VimpTargets...)
	send("\x1b")

	send("F")
	FTargets := append([]vimperator.HintTarget(nil), app.VimpTargets...)
	send("\x1b")

	if len(fTargets) == 0 || len(fTargets) != len(FTargets) {
		t.Fatalf("expected identical non-empty target sets for f (%d) and F (%d)", len(fTargets), len(FTargets))
	}
	hasUI := false
	lineLabels := []string{}
	for i := range fTargets {
		if fTargets[i].Label != FTargets[i].Label || fTargets[i].Payload != FTargets[i].Payload || fTargets[i].Action != FTargets[i].Action {
			t.Fatalf("mismatch at target %d between f (%+v) and F (%+v)", i, fTargets[i], FTargets[i])
		}
		if fTargets[i].IsLine {
			lineLabels = append(lineLabels, fTargets[i].Label)
		} else if !fTargets[i].IsCode {
			hasUI = true
		}
	}
	if !hasUI {
		t.Fatalf("expected lowercase f to include visible UI elements (not editor-only)")
	}
	if len(lineLabels) < 5 || lineLabels[0] != "1" || lineLabels[1] != "2" || lineLabels[2] != "3" {
		t.Fatalf("expected 1-based numeric line hints starting at 1,2,3..., got %v", lineLabels)
	}

	// 2. Numeric line hints ALWAYS start at "1" from the top visible line, even when scrolled down!
	var scrollLines []string
	scrollLines = append(scrollLines, "package scrollnum")
	for i := 2; i <= 60; i++ {
		scrollLines = append(scrollLines, "\tvar item = 1")
	}
	scrollPath := filepath.Join(root, "go/scrollnum.go")
	_ = osfs.WriteFile(scrollPath, strings.Join(scrollLines, "\n"))
	app.OpenFile(scrollPath)
	buf := app.ActiveBuffer()
	buf.ScrollTop = 10
	buf.Cursor = editor.Pos{Line: 10, Col: 0}
	_ = app.RenderFrame()

	// f + "3" jumps immediately (if unambiguous) or confirms on Enter to visible line #3 (0-indexed line 12)!
	send("f")
	var line1Target, line3Target vimperator.HintTarget
	for _, tg := range app.VimpTargets {
		if tg.IsLine && tg.Label == "1" {
			line1Target = tg
		}
		if tg.IsLine && tg.Label == "3" {
			line3Target = tg
		}
	}
	if line1Target.Line != 10 || line3Target.Line != 12 {
		t.Fatalf("expected scrolled numeric line hints 1->line 10 and 3->line 12, got 1->%d 3->%d", line1Target.Line, line3Target.Line)
	}
	send("3")
	if app.Overlay == tui.OverlayVimperator {
		send("\r")
	}
	if app.Overlay != tui.OverlayNone {
		t.Fatalf("expected f + line 3 to close hints overlay")
	}
	if buf.Cursor.Line != 12 || buf.Cursor.Col != 1 {
		t.Fatalf("expected f + 3 to jump to scrolled line 12 col 1 (first non-blank), got (%d,%d)", buf.Cursor.Line, buf.Cursor.Col)
	}
	if app.Vim.Mode != editor.VimNormal || buf.Anchor != nil {
		t.Fatalf("expected f + line jump to stay in NORMAL mode with no selection, got mode=%v anchor=%v", app.Vim.Mode, buf.Anchor)
	}

	// Confirm ambiguous prefix "1" + Enter jumps to the current top visible line (buf.ScrollTop)
	topVisible := buf.ScrollTop
	send("f", "1")
	if app.Overlay == tui.OverlayVimperator {
		send("\r")
	}
	if buf.Cursor.Line != topVisible {
		t.Fatalf("expected f + 1 + Enter to jump to top visible line %d, got %d", topVisible, buf.Cursor.Line)
	}

	// 3. F + numeric line matches f jump behavior (jumps cleanly to visible #5 in NORMAL mode)!
	topForF := buf.ScrollTop
	send("F", "5")
	if app.Overlay == tui.OverlayVimperator {
		send("\r")
	}
	wantTarget := topForF + 4
	if app.Vim.Mode != editor.VimNormal || buf.Anchor != nil || buf.Cursor.Line != wantTarget {
		t.Fatalf("expected F + 5 to jump to line %d in NORMAL mode like f, got mode=%v anchor=%v line=%d", wantTarget, app.Vim.Mode, buf.Anchor, buf.Cursor.Line)
	}

	// 4. Zen Mode: ONLY visible line numbers (1..N), code tokens, and inline code lenses are highlighted (NO btn-zen, tabs, explorer, or bottom UI)!
	app.OpenFile(filepath.Join(root, "go/main.go"))
	app.ToggleZenMode()
	_ = app.RenderFrame()
	if !app.ZenMode {
		t.Fatalf("expected ZenMode to be active")
	}

	for _, key := range []string{"f", "F"} {
		send(key)
		zenLines := 0
		zenCode := 0
		zenLenses := 0
		for _, tg := range app.VimpTargets {
			if tg.IsLine {
				zenLines++
				continue
			}
			if tg.IsCode {
				zenCode++
				continue
			}
			// Any non-line, non-code target in Zen Mode MUST be an inline code lens (btn-run/btn-debug/btn-race/btn-bench/btn-fuzz)!
			if tg.Line <= 0 || (!strings.HasPrefix(tg.Payload, "btn-run|") &&
				!strings.HasPrefix(tg.Payload, "btn-debug|") &&
				!strings.HasPrefix(tg.Payload, "btn-race|") &&
				!strings.HasPrefix(tg.Payload, "btn-bench|") &&
				!strings.HasPrefix(tg.Payload, "btn-fuzz|")) {
				t.Fatalf("Zen Mode (%s) MUST NOT highlight non-lens UI target: %+v", key, tg)
			}
			zenLenses++
		}
		if zenLines == 0 || zenCode == 0 || zenLenses == 0 {
			t.Fatalf("Zen Mode (%s) expected >0 lines, code tokens, and inline lenses, got lines=%d code=%d lenses=%d", key, zenLines, zenCode, zenLenses)
		}
		// Render frame in Zen hint mode and confirm numeric gutter badges & lenses render cleanly
		zenHintFrame := tui.StripANSI(app.RenderFrame())
		if !strings.Contains(zenHintFrame, "▶ Run") {
			t.Fatalf("expected Zen Mode to render clickable inline ▶ Run lens in main.go")
		}
		send("\x1b")
	}
}

func TestRankedFuzzySearchCommandMenuAndPickers(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 140, 38, tui.OutputCallbacks{}, true, root)
	_ = app.RenderFrame()

	send := func(keys ...string) {
		for _, k := range keys {
			app.HandleKey(k)
		}
	}

	// 1. Typing `:ze` in Command Menu MUST rank `:zen` first, NEVER `:imports` ("Organize")!
	send(":", "z", "e")
	cmdFrame := tui.StripANSI(app.RenderFrame())
	zenIdx := strings.Index(cmdFrame, ":zen")
	if zenIdx < 0 {
		t.Fatalf("expected :zen in Command Menu for ':ze'")
	}
	if strings.Contains(cmdFrame, ":imports") {
		t.Fatalf("expected ':ze' NOT to pull in ':imports' via mid-word 'Organize' in description")
	}
	if resizeIdx := strings.Index(cmdFrame, ":resize"); resizeIdx >= 0 && zenIdx > resizeIdx {
		t.Fatalf("expected ':zen' to appear before ':resize' for query ':ze'")
	}
	// Pressing Enter on `:ze` runs the top-ranked `:zen` command directly!
	send("\r")
	if !app.ZenMode {
		t.Fatalf("expected pressing Enter on ':ze' to execute top-ranked ':zen' and activate ZenMode")
	}
	app.ToggleZenMode()

	// 2. Go to Symbol (`Space s`) supports CamelCase fuzzy matching (`NC` -> `NewCalculator` #1)
	send(" ", "s", "N", "C")
	symFrame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(symFrame, "NewCalculator") {
		t.Fatalf("expected Go to Symbol query 'NC' to match NewCalculator")
	}
	send("\r")
	if !strings.HasSuffix(app.ActiveFile, "calculator.go") {
		t.Fatalf("expected Enter on top Go to Symbol 'NC' match to jump to calculator.go, got %s", app.ActiveFile)
	}

	// 3. Go to File (`Space f`) supports fuzzy path matching (`ct` -> `go/calculator_test.go`)
	send(" ", "f", "c", "t")
	fileFrame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(fileFrame, "calculator_test.go") {
		t.Fatalf("expected Go to File query 'ct' to match go/calculator_test.go")
	}
	send("\r")
	if !strings.HasSuffix(app.ActiveFile, "calculator_test.go") {
		t.Fatalf("expected Enter on Go to File 'ct' to open calculator_test.go, got %s", app.ActiveFile)
	}
}

func TestEmbeddedTerminalAsyncStreamAndCancel(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 140, 38, tui.OutputCallbacks{}, true, root)
	_ = app.RenderFrame()

	drainUntil := func(cond func() bool, maxWait time.Duration) bool {
		deadline := time.Now().Add(maxWait)
		for time.Now().Before(deadline) {
			if cond() {
				return true
			}
			select {
			case ev := <-app.Events:
				if ev != nil {
					ev()
				}
			case <-time.After(15 * time.Millisecond):
			}
		}
		return cond()
	}

	// 1. Focus embedded terminal via Space T and run a real command asynchronously
	app.HandleKey(" ")
	app.HandleKey("T")
	if app.Focus != "bottom" || app.BottomTab != "terminal" {
		t.Fatalf("expected Space T to focus terminal, got focus=%q tab=%q", app.Focus, app.BottomTab)
	}
	for _, ch := range "echo hello-async-term" {
		app.HandleKey(string(ch))
	}
	app.HandleKey("\r")
	if !app.TermRunning {
		t.Fatalf("expected embedded terminal external command to start asynchronously (TermRunning=true)")
	}
	if !drainUntil(func() bool { return !app.TermRunning }, 5*time.Second) {
		t.Fatalf("expected echo command to complete asynchronously")
	}
	foundEcho := false
	for _, ln := range app.TermLines {
		if strings.Contains(ln, "hello-async-term") {
			foundEcho = true
			break
		}
	}
	if !foundEcho {
		t.Fatalf("expected streamed output 'hello-async-term' in TermLines, got %v", app.TermLines)
	}

	// 2. Start a long-running sleep command -> verify Esc lets user edit while running, and Ctrl+C cancels immediately!
	for _, ch := range "sleep 30" {
		app.HandleKey(string(ch))
	}
	app.HandleKey("\r")
	if !app.TermRunning {
		t.Fatalf("expected sleep 30 to run asynchronously")
	}
	// Esc returns to editor WITHOUT blocking or killing the command
	app.HandleKey("\x1b")
	if app.Focus != "editor" || !app.TermRunning {
		t.Fatalf("expected Esc to focus editor while terminal command keeps running, got focus=%q running=%v", app.Focus, app.TermRunning)
	}
	// Switch back to terminal and press Ctrl+C (\x03) -> cancels cleanly in < 2s!
	app.FocusPanel("terminal")
	app.HandleKey("\x03")
	if !drainUntil(func() bool { return !app.TermRunning }, 3*time.Second) {
		t.Fatalf("expected Ctrl+C to cancel sleep 30 cleanly")
	}
	if !strings.Contains(app.StatusMsg, "cancelled") {
		t.Fatalf("expected cancelled status after Ctrl+C, got %q", app.StatusMsg)
	}
}

func TestTopTabBarShowsActiveTabAndReopenedTabs(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	// Narrow 130-col width reproduces the exact screenshot where 3 tabs overflow the top bar.
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{}, true, root)
	testPath := filepath.Join(root, "go/calculator_test.go")
	app.OpenFile(testPath)

	frame := tui.StripANSI(app.RenderFrame())
	firstLine := strings.Split(frame, "\n")[0]
	if !strings.Contains(firstLine, "calculator_test.go") {
		t.Fatalf("expected active tab calculator_test.go to be visible in top bar at 130 cols, got %q", firstLine)
	}

	// Closing the tab and reopening the same cached buffer must re-add it to OpenTabs and show it.
	app.CloseCurrentTab()
	for _, tab := range app.OpenTabs {
		if tab == testPath {
			t.Fatalf("expected CloseCurrentTab to remove %s from OpenTabs", testPath)
		}
	}
	app.OpenFile(testPath)
	found := false
	for _, tab := range app.OpenTabs {
		if tab == testPath {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected reopening closed cached file %s to re-add it to OpenTabs, got %v", testPath, app.OpenTabs)
	}
	frameAfter := tui.StripANSI(app.RenderFrame())
	firstLineAfter := strings.Split(frameAfter, "\n")[0]
	if !strings.Contains(firstLineAfter, "calculator_test.go") {
		t.Fatalf("expected reopened tab calculator_test.go to be visible in top bar, got %q", firstLineAfter)
	}
}

func TestAsyncBgJobsStatusBarAndMinimalTopToolbar(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{}, true, root)

	// 1. Top toolbar shows small icon ◆ (no CHARM-IDE text) and only Run, Debug, Zen, Cfg, Cmd.
	plainFrame := []rune(tui.StripANSI(app.RenderFrame()))
	topLine := string(plainFrame[:min(len(plainFrame), app.Cols)])
	if strings.Contains(topLine, "CHARM-IDE") {
		t.Fatalf("expected CHARM-IDE title label removed from top bar, got %q", topLine)
	}
	for _, want := range []string{"◆", "▶ Run", "◆ Debug", "Zen", "Cfg", ": Cmd"} {
		if !strings.Contains(topLine, want) {
			t.Fatalf("expected top bar to contain %q, got %q", want, topLine)
		}
	}
	for _, removed := range []string{"Build", "Bench", "Race", "Flame", "gofmt"} {
		if strings.Contains(topLine, removed) {
			t.Fatalf("expected %q button removed from top bar, got %q", removed, topLine)
		}
	}

	// 2. Starting a long external shell command (:!sleep 20) must return immediately (non-blocking)
	//    and render an animated progress bar + ✕ cancel button in the bottom status bar.
	t0 := time.Now()
	app.HandleKey(":")
	for _, ch := range "!sleep 20" {
		app.HandleKey(string(ch))
	}
	app.HandleKey("\r")
	if dt := time.Since(t0); dt > 500*time.Millisecond {
		t.Fatalf("expected :!sleep 20 to launch asynchronously (<500ms), took %v", dt)
	}
	if len(app.BgJobs) != 1 {
		t.Fatalf("expected 1 active background job, got %d", len(app.BgJobs))
	}

	frameRunes := []rune(tui.StripANSI(app.RenderFrame()))
	statusStart := max(0, len(frameRunes)-app.Cols)
	statusLine := string(frameRunes[statusStart:])
	if !strings.Contains(statusLine, "sleep 20") || !strings.Contains(statusLine, "✕") {
		t.Fatalf("expected status bar to display running job progress and ✕ cancel chip, got %q", statusLine)
	}

	// 3. Clicking the ✕ cancel hitbox (or CancelBgJobs) cancels cleanly without waiting 20s.
	var cancelHB *tui.Hitbox
	for i := range app.Hitboxes {
		if app.Hitboxes[i].Kind == "btn-cancel-jobs" {
			cancelHB = &app.Hitboxes[i]
			break
		}
	}
	if cancelHB == nil {
		t.Fatalf("expected clickable btn-cancel-jobs hitbox on status bar")
	}
	app.HandleMouse("click", cancelHB.ColStart, cancelHB.Row, false)
	if len(app.BgJobs) != 0 {
		t.Fatalf("expected clicking ✕ to cancel all background jobs, still have %d", len(app.BgJobs))
	}
}

func TestNoAutoRunProfilerOrTestsAndCommandHelpShown(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{}, true, root)

	// 1. Focus profiler tab via FocusPanel -> must NOT start any background job
	app.FocusPanel("profiler")
	if len(app.BgJobs) != 0 {
		t.Fatalf("expected switching to profiler tab not to auto-run profiler, got %d jobs", len(app.BgJobs))
	}
	profFrame := tui.StripANSI(app.RenderFrame())
	for _, want := range []string{":flame", ":flame heap", ":flame mutex"} {
		if !strings.Contains(profFrame, want) {
			t.Fatalf("expected profiler tab empty state to show %q command hint", want)
		}
	}

	// 2. Click tests bottom tab hitbox -> must NOT start any background job
	var testsTabHB *tui.Hitbox
	for i := range app.Hitboxes {
		if app.Hitboxes[i].Kind == "bottom-tab" && app.Hitboxes[i].Payload == "tests" {
			testsTabHB = &app.Hitboxes[i]
			break
		}
	}
	if testsTabHB == nil {
		t.Fatalf("expected clickable tests bottom-tab hitbox")
	}
	app.HandleMouse("click", testsTabHB.ColStart, testsTabHB.Row, false)
	if len(app.BgJobs) != 0 {
		t.Fatalf("expected clicking tests tab not to auto-run tests, got %d jobs", len(app.BgJobs))
	}
	testsFrame := tui.StripANSI(app.RenderFrame())
	for _, want := range []string{":test", ":bench", ":race", ":cover"} {
		if !strings.Contains(testsFrame, want) {
			t.Fatalf("expected tests tab empty state to show %q command hint", want)
		}
	}
}

func TestStatusBarSysStatsAndExpandableMultiTasksPopup(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 136, 38, tui.OutputCallbacks{}, true, root)
	defer app.CancelBgJobs()

	// 1. Bottom status bar displays uptime (↑), memory (M/ or G/), and idle ▲ Tasks button
	idleRunes := []rune(tui.StripANSI(app.RenderFrame()))
	idleStatus := string(idleRunes[max(0, len(idleRunes)-app.Cols):])
	if !strings.Contains(idleStatus, "↑") {
		t.Fatalf("expected status bar to display system uptime (↑), got %q", idleStatus)
	}
	if !strings.Contains(idleStatus, "M/") && !strings.Contains(idleStatus, "G/") {
		t.Fatalf("expected status bar to display memory usage (used/total), got %q", idleStatus)
	}
	if !strings.Contains(idleStatus, "▲ Tasks") {
		t.Fatalf("expected status bar to display clickable ▲ Tasks button, got %q", idleStatus)
	}

	// 2. Launch TWO concurrent async operations (shell job + flame job)
	app.HandleKey(":")
	for _, ch := range "!sleep 20" {
		app.HandleKey(string(ch))
	}
	app.HandleKey("\r")
	app.ShowFlameProfile("cpu")

	if app.ActiveTaskCount() < 2 {
		t.Fatalf("expected at least 2 concurrent active tasks, got %d", app.ActiveTaskCount())
	}

	busyRunes := []rune(tui.StripANSI(app.RenderFrame()))
	busyStatus := string(busyRunes[max(0, len(busyRunes)-app.Cols):])
	if !strings.Contains(busyStatus, "▲ Tasks(2)") {
		t.Fatalf("expected status bar expand button to show ▲ Tasks(2), got %q", busyStatus)
	}

	// 3. Click the separate btn-tasks-expand button to open Tasks as a first-class tiled WM pane
	var expandHB *tui.Hitbox
	for i := range app.Hitboxes {
		if app.Hitboxes[i].Kind == "btn-tasks-expand" {
			expandHB = &app.Hitboxes[i]
			break
		}
	}
	if expandHB == nil {
		t.Fatalf("expected clickable btn-tasks-expand hitbox on status bar")
	}
	app.HandleMouse("click", expandHB.ColStart, expandHB.Row, false)
	if !app.TasksOpen || app.Focus != "tasks" {
		t.Fatalf("expected clicking ▲ Tasks button to open tiled Tasks pane (TasksOpen=true, Focus=tasks), got TasksOpen=%v Focus=%q Overlay=%q", app.TasksOpen, app.Focus, app.Overlay)
	}

	tiledFrame := tui.StripANSI(app.RenderFrame())
	if !app.Layout.TasksVisible || app.Layout.TasksRect.W <= 0 || app.Layout.TasksRect.H <= 0 {
		t.Fatalf("expected Tasks pane to receive a valid tiled rect, got %+v", app.Layout.TasksRect)
	}
	// Tiled Tasks pane must not overlap EditorRect
	tr := app.Layout.TasksRect
	er := app.Layout.EditorRect
	if tr.X < er.X+er.W && tr.X+tr.W > er.X && tr.Y < er.Y+er.H && tr.Y+tr.H > er.Y {
		t.Fatalf("expected tiled Tasks rect %+v not to overlap Editor rect %+v", tr, er)
	}
	if !strings.Contains(tiledFrame, "TASKS") || !strings.Contains(tiledFrame, "sleep 20") {
		t.Fatalf("expected tiled Tasks pane to list concurrent tasks")
	}

	// 4. Cancel ONLY ONE task via its individual ✕ hitbox; tiled Tasks pane must stay open with 1 task remaining!
	var cancelOneHB *tui.Hitbox
	for i := range app.Hitboxes {
		if app.Hitboxes[i].Kind == "tasks-cancel-one" {
			cancelOneHB = &app.Hitboxes[i]
			break
		}
	}
	if cancelOneHB == nil {
		t.Fatalf("expected individual tasks-cancel-one hitbox inside Tasks pane")
	}
	beforeCount := len(app.BgJobs)
	app.HandleMouse("click", cancelOneHB.ColStart, cancelOneHB.Row, false)
	if !app.TasksOpen {
		t.Fatalf("expected cancelling one task inside pane to keep Tasks pane open")
	}
	if len(app.BgJobs) != beforeCount-1 {
		t.Fatalf("expected 1 task cancelled (%d -> %d), got %d", beforeCount, beforeCount-1, len(app.BgJobs))
	}

	// 5. Clicking btn-tasks-expand again toggles Tasks pane closed cleanly
	_ = app.RenderFrame()
	var collapseHB *tui.Hitbox
	for i := range app.Hitboxes {
		if app.Hitboxes[i].Kind == "btn-tasks-expand" {
			collapseHB = &app.Hitboxes[i]
			break
		}
	}
	if collapseHB == nil {
		t.Fatalf("expected btn-tasks-expand toggle button on status bar while Tasks is open")
	}
	app.HandleMouse("click", collapseHB.ColStart, collapseHB.Row, false)
	if app.TasksOpen {
		t.Fatalf("expected clicking ▼ Tasks button to close Tasks pane")
	}
	app.CancelBgJobs()
}

func TestWindowModeAndTilingLayouts(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 136, 38, tui.OutputCallbacks{}, true, root)
	defer app.CancelBgJobs()

	runEx := func(cmd string) {
		app.HandleKey(":")
		for _, ch := range cmd {
			app.HandleKey(string(ch))
		}
		app.HandleKey("\r")
	}

	// 1. Default layout has sidebar, editor, and bottom tiled cleanly without overlap and zero "i3" mentions
	baseFrame := tui.StripANSI(app.RenderFrame())
	if app.WM == nil {
		t.Fatalf("expected WMTree to be initialized")
	}
	if !app.Layout.SidebarVisible || !app.Layout.BottomVisible || app.Layout.EditorRect.W <= 0 {
		t.Fatalf("expected default tiled layout with sidebar, editor, bottom; got %+v", app.Layout)
	}
	if strings.Contains(strings.ToLower(baseFrame), "i3") {
		t.Fatalf("expected no mention of i3 in rendered UI")
	}

	// 2. Press `Space w` to enter persistent WINDOW mode -> status bar shows WINDOW & allows repeated focus/move/resize/split
	app.HandleKey(" ")
	app.HandleKey("w")
	if app.VimMode != editor.VimWindow {
		t.Fatalf("expected Space w to enter WINDOW mode, got %q", app.VimMode)
	}
	winModeFrame := tui.StripANSI(app.RenderFrame())
	if !strings.Contains(winModeFrame, "WINDOW") {
		t.Fatalf("expected status bar to display WINDOW mode badge")
	}
	if strings.Contains(strings.ToLower(winModeFrame), "i3") {
		t.Fatalf("expected no mention of i3 in WINDOW mode UI")
	}

	// Split vertically, focus left/right, resize, and move inside WINDOW mode without re-pressing `Space w`
	app.HandleKey("v")
	_ = app.RenderFrame()
	if app.WindowCount() != 2 || app.VimMode != editor.VimWindow {
		t.Fatalf("expected v in WINDOW mode to create 2 splits while staying in WINDOW mode, got wins=%d mode=%q", app.WindowCount(), app.VimMode)
	}
	app.HandleKey("j") // focus bottom (even if Terminal tab is active, WINDOW mode stays active!)
	if app.Focus != "bottom" || app.VimMode != editor.VimWindow {
		t.Fatalf("expected j in WINDOW mode to focus bottom pane while staying in WINDOW mode, got Focus=%q mode=%q", app.Focus, app.VimMode)
	}
	app.HandleKey("k") // focus back up to editor
	if app.Focus != "editor" || app.VimMode != editor.VimWindow {
		t.Fatalf("expected k in WINDOW mode to return focus from bottom terminal to editor, got Focus=%q mode=%q", app.Focus, app.VimMode)
	}
	app.HandleKey("+")
	app.HandleKey("=")
	app.HandleKey("\x1b") // exit WINDOW mode
	if app.VimMode != editor.VimNormal {
		t.Fatalf("expected Esc to exit WINDOW mode back to NORMAL, got %q", app.VimMode)
	}

	// 3. Switch container to Tabbed & Stacked layouts -> renders clean clickable wm-focus tabs
	runEx("wm layout tabbed")
	_ = app.RenderFrame()
	wmFocusCount := 0
	for _, hb := range app.Hitboxes {
		if hb.Kind == "wm-focus" {
			wmFocusCount++
		}
	}
	if wmFocusCount < 2 {
		t.Fatalf("expected clickable wm-focus hitboxes on tabbed container bar, got %d", wmFocusCount)
	}

	runEx("wm layout stacked")
	_ = app.RenderFrame()
	wmFocusCount = 0
	for _, hb := range app.Hitboxes {
		if hb.Kind == "wm-focus" {
			wmFocusCount++
		}
	}
	if wmFocusCount < 2 {
		t.Fatalf("expected clickable wm-focus hitboxes on stacked container headers, got %d", wmFocusCount)
	}

	// 4. Switch back to split and test floating Tasks pane via `Space w` -> `f`
	runEx("wm layout split")
	runEx("tasks")
	_ = app.RenderFrame()
	if !app.TasksOpen || app.Focus != "tasks" {
		t.Fatalf("expected :tasks to open & focus Tasks pane")
	}
	app.HandleKey(" ")
	app.HandleKey("w")
	app.HandleKey("f")
	app.HandleKey("\x1b")
	floatFrame := tui.StripANSI(app.RenderFrame())
	tn := app.WM.FindByPaneID("tasks")
	if tn == nil || !app.WM.IsFloating(tn) {
		t.Fatalf("expected Space w -> f to float the Tasks pane")
	}
	if !strings.Contains(floatFrame, "FLOAT") {
		t.Fatalf("expected status bar to show FLOAT badge when focused pane is floating")
	}
	if hit := app.WM.HitTest(tn.WinRect.X+2, tn.WinRect.Y+2); hit != tn {
		t.Fatalf("expected WM.HitTest inside floating Tasks pane to return tasks node, got %v", hit)
	}

	// 5. Toggle Tasks back to tiled and test fullscreen + reset
	app.HandleKey(" ")
	app.HandleKey("w")
	app.HandleKey("f")
	if app.WM.IsFloating(tn) {
		t.Fatalf("expected second f in WINDOW mode to tile Tasks pane back")
	}
	app.HandleKey("m")
	app.HandleKey("\x1b")
	_ = app.RenderFrame()
	if app.MaximizedPanel != "tasks" || app.WM.Fullscreen() != tn {
		t.Fatalf("expected Space w -> m to maximize Tasks pane (MaximizedPanel=%q)", app.MaximizedPanel)
	}
	runEx("wm reset")
	_ = app.RenderFrame()
	if app.TasksOpen || app.WindowCount() != 1 || app.MaximizedPanel != "" {
		t.Fatalf("expected :wm reset to restore default workspace, got TasksOpen=%v wins=%d max=%q", app.TasksOpen, app.WindowCount(), app.MaximizedPanel)
	}
}

func TestEveryWindowClosableAndMouseDragResize(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{}, true, root)

	findHB := func(kind, payload string) (tui.Hitbox, bool) {
		for _, hb := range app.Hitboxes {
			if hb.Kind == kind && hb.Payload == payload {
				return hb, true
			}
		}
		return tui.Hitbox{}, false
	}

	// Open Tasks so all 4 window types (Sidebar, Editor, Bottom, Tasks) are open simultaneously
	app.OpenBgTasks()
	_ = app.RenderFrame()

	// 1. Verify EVERY window has both a clickable close [×] button and maximize [⤢] button
	edWinID := strconv.Itoa(app.ActiveWinID)
	required := [][2]string{
		{"wm-close", "sidebar"},
		{"panel-max", "explorer"},
		{"win-close", edWinID},
		{"panel-max", "editor"},
		{"wm-close", "bottom"},
		{"panel-max", "bottom"},
		{"wm-close", "tasks"},
		{"panel-max", "tasks"},
	}
	for _, req := range required {
		if _, ok := findHB(req[0], req[1]); !ok {
			t.Fatalf("expected clickable hitbox %s|%s on every window", req[0], req[1])
		}
	}

	// 2. Mouse drag on tiled border between Sidebar and Editor resizes both windows
	sbBefore := app.Layout.SidebarRect.W
	edX := app.Layout.EditorRect.X
	dragY := app.Layout.EditorRect.Y + 5
	app.HandleMouse("click", edX, dragY, false)
	app.HandleMouse("drag", edX+8, dragY, false)
	app.HandleMouse("release", edX+8, dragY, false)
	_ = app.RenderFrame()
	if app.Layout.SidebarRect.W <= sbBefore+3 {
		t.Fatalf("expected mouse border drag to widen sidebar (was %d, now %d)", sbBefore, app.Layout.SidebarRect.W)
	}

	// 3. Float Tasks window, drag title bar to move it, and drag bottom-right corner to resize it
	app.WMToggleFloating("tasks")
	_ = app.RenderFrame()
	tn := app.WM.FindByPaneID("tasks")
	if tn == nil || !app.WM.IsFloating(tn) {
		t.Fatalf("expected tasks window to be floating")
	}
	origX, origY, origW, origH := tn.WinRect.X, tn.WinRect.Y, tn.WinRect.W, tn.WinRect.H
	// Drag by top border (middle of title bar)
	titleCol := origX + origW/2
	app.HandleMouse("click", titleCol, origY, false)
	app.HandleMouse("drag", titleCol+4, origY+2, false)
	app.HandleMouse("release", titleCol+4, origY+2, false)
	_ = app.RenderFrame()
	if tn.WinRect.X != origX+4 || tn.WinRect.Y != origY+2 {
		t.Fatalf("expected mouse title-bar drag to move floating window from (%d,%d) to (%d,%d), got (%d,%d)",
			origX, origY, origX+4, origY+2, tn.WinRect.X, tn.WinRect.Y)
	}
	// Drag by bottom-right corner to resize
	cornerX, cornerY := tn.WinRect.X+tn.WinRect.W-1, tn.WinRect.Y+tn.WinRect.H-1
	app.HandleMouse("click", cornerX, cornerY, false)
	app.HandleMouse("drag", cornerX-6, cornerY-2, false)
	app.HandleMouse("release", cornerX-6, cornerY-2, false)
	_ = app.RenderFrame()
	if tn.WinRect.W != origW-6 || tn.WinRect.H != origH-2 {
		t.Fatalf("expected mouse corner drag to resize floating window from (%d,%d) to (%d,%d), got (%d,%d)",
			origW, origH, origW-6, origH-2, tn.WinRect.W, tn.WinRect.H)
	}

	// 4. Close EVERY window via its [×] close button (including the last Editor window!)
	clickClose := func(kind, payload string) {
		_ = app.RenderFrame()
		hb, ok := findHB(kind, payload)
		if !ok {
			t.Fatalf("expected close button %s|%s before closing", kind, payload)
		}
		app.HandleMouse("click", hb.ColStart, hb.Row, false)
	}
	clickClose("wm-close", "tasks")
	clickClose("wm-close", "sidebar")
	clickClose("wm-close", "bottom")
	clickClose("win-close", edWinID)

	emptyFrame := tui.StripANSI(app.RenderFrame())
	if len(app.WM.Shown()) != 0 || app.WindowCount() != 0 {
		t.Fatalf("expected 0 open windows after closing every window, got shown=%d wins=%d", len(app.WM.Shown()), app.WindowCount())
	}
	if !strings.Contains(emptyFrame, "All windows closed") {
		t.Fatalf("expected empty workspace recovery card when all windows are closed, got:\n%s", emptyFrame)
	}

	// 5. Click [Editor] on empty workspace card -> reopens Editor cleanly, then Reset Workspace restores full layout
	edBtn, ok := findHB("wm-open", "editor")
	if !ok {
		t.Fatalf("expected clickable wm-open|editor button on empty workspace card")
	}
	app.HandleMouse("click", edBtn.ColStart, edBtn.Row, false)
	_ = app.RenderFrame()
	if app.WindowCount() != 1 || app.Focus != "editor" {
		t.Fatalf("expected clicking Open Editor to restore 1 editor window, got wins=%d focus=%q", app.WindowCount(), app.Focus)
	}
}

func TestQuickActionsWordWrapMultiline(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	cPath := filepath.Join(root, "main.c")
	cSrc := "#include <stdio.h>\nint main() {\n    printf(\"hi\\n\");\n    return 0;\n}\n"
	if err := osfs.WriteFile(cPath, cSrc); err != nil {
		t.Fatalf("write main.c: %v", err)
	}
	app := tui.NewApp(osfs, 90, 32, tui.OutputCallbacks{}, true, cPath)
	buf := app.ActiveBuffer()
	buf.Cursor = editor.Pos{Line: 3, Col: 11} // on `0` in `return 0;`
	app.HandleKey("\r")
	if app.Overlay != tui.OverlayCodeActions {
		t.Fatalf("expected OverlayCodeActions, got %q", app.Overlay)
	}
	frame := tui.StripANSI(app.RenderFrame())
	// Every long detail word (e.g. "instructions", "group <...> before") must appear untruncated!
	if !strings.Contains(frame, "instructions") {
		t.Fatalf("expected wrapped Quick Actions help detail to include full word 'instructions', got:\n%s", frame)
	}
	if !strings.Contains(frame, "headers") {
		t.Fatalf("expected wrapped Quick Actions help detail to include 'headers', got:\n%s", frame)
	}
	if strings.Contains(frame, "⚡ Quick Actions") {
		t.Fatalf("expected Quick Actions title to avoid wide emoji ⚡ for clean border alignment")
	}
}

func BenchmarkRenderFrame(b *testing.B) {
	osfs, root := newTestWorkspace(b)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{}, true, root)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = app.RenderFrame()
	}
}

func BenchmarkRenderSteadyState(b *testing.B) {
	osfs, root := newTestWorkspace(b)
	var bytesOut int64
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{
		Write: func(s string) { bytesOut += int64(len(s)) },
	}, true, root)
	app.Render()
	bytesOut = 0
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%2 == 0 {
			app.StatusMsg = "Ready"
		} else {
			app.StatusMsg = "Running 42%"
		}
		app.Render()
	}
	b.ReportMetric(float64(bytesOut)/float64(b.N), "pty-B/op")
}

func BenchmarkTypingKeystroke(b *testing.B) {
	osfs, root := newTestWorkspace(b)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{Write: func(string) {}}, true, root)
	app.HandleKey("i")
	app.Render()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%2 == 0 {
			app.HandleKey("x")
		} else {
			app.HandleKey("\x7f")
		}
	}
}

func BenchmarkScrollEditor300Lines(b *testing.B) {
	osfs, root := newTestWorkspace(b)
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	for i := 0; i < 300; i++ {
		sb.WriteString("func fnHelper(a, b int) int { return a + b }\n")
	}
	bigPath := filepath.Join(root, "big.go")
	if err := osfs.WriteFile(bigPath, sb.String()); err != nil {
		b.Fatal(err)
	}
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{Write: func(string) {}}, true, bigPath)
	app.Render()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%200 < 100 {
			app.HandleKey("j")
		} else {
			app.HandleKey("k")
		}
	}
}

func BenchmarkResizeLayout(b *testing.B) {
	osfs, root := newTestWorkspace(b)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{Write: func(string) {}}, true, root)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%2 == 0 {
			app.Resize(120, 34)
		} else {
			app.Resize(140, 40)
		}
	}
}

func BenchmarkIndexProject(b *testing.B) {
	osfs, root := newTestWorkspace(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = analysis.IndexProject(osfs, root)
	}
}

func TestRenderDiffingAndOverlayTransition(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	var writes []string
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{
		Write: func(s string) { writes = append(writes, s) },
	}, true, root)

	// 1. Initial frame from NewApp painted full canvas; steady-state status change emits compact single-row diff
	if len(strings.Join(writes, "")) < 2000 {
		t.Fatalf("expected initial full Render frame during EnterIDE, got %d writes", len(writes))
	}
	fullLen := len(app.RenderFrame())

	writes = nil
	app.StatusMsg = "Steady-state tick"
	app.Render()
	if len(writes) != 1 {
		t.Fatalf("expected 1 write on status change, got %d", len(writes))
	}
	diffLen := len(writes[0])
	if diffLen >= fullLen/4 {
		t.Fatalf("expected steady-state diff (%d bytes) to be <25%% of full frame (%d bytes)", diffLen, fullLen)
	}
	if !strings.Contains(writes[0], "Steady-state tick") {
		t.Fatalf("expected changed status message in diff output, got %q", writes[0])
	}

	// Idempotent Render with no changes emits zero redundant PTY writes
	writes = nil
	app.Render()
	if len(writes) != 0 {
		t.Fatalf("expected 0 writes when frame is unchanged, got %d", len(writes))
	}

	// 2. Opening then closing an overlay must force a full background repaint to erase modal remnants
	app.OpenCommandMenu()
	app.Render()
	app.Overlay = tui.OverlayNone
	writes = nil
	app.Render()
	if len(writes) != 1 || len(writes[0]) < fullLen/2 {
		t.Fatalf("expected full repaint after closing overlay, got writes=%d len=%d", len(writes), len(writes[0]))
	}

	// 3. Resize invalidates previous canvas and emits full frame at new dimensions
	writes = nil
	app.Resize(100, 30)
	joined := strings.Join(writes, "")
	if len(joined) < 1500 {
		t.Fatalf("expected full repaint on Resize, got len=%d", len(joined))
	}
}

func TestRealTimeGoUnusedVariableProblemsTUI(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{Write: func(string) {}}, true, root)
	mainPath := filepath.Join(root, "go", "main.go")
	app.OpenFile(mainPath)

	basePlain := ui.StripANSI(app.RenderFrame())
	if !strings.Contains(basePlain, "Problems(1)") {
		t.Fatalf("expected baseline workspace Problems(1) (from worker_race_test.go), frame:\n%s", basePlain)
	}

	// Move inside func main() and enter Insert mode to type `hello, friend := 1, 2`
	buf := app.ActiveBuffer()
	buf.Cursor = editor.Pos{Line: 7, Col: len(buf.Lines[7])}
	app.HandleKey("o")
	for _, r := range "hello, friend := 1, 2" {
		app.HandleKey(string(r))
	}
	app.HandleKey("\x1b")

	diags := app.Diagnostics[mainPath]
	if len(diags) != 2 {
		t.Fatalf("expected 2 live diagnostics after typing unused vars, got %d: %+v", len(diags), diags)
	}
	if diags[0].Code != "GO-UNUSED" || diags[1].Code != "GO-UNUSED" {
		t.Fatalf("expected GO-UNUSED diagnostics, got %+v", diags)
	}

	// Switch bottom panel to Problems and verify live tab badge `Problems(3)` + messages + inline virtual text render immediately
	app.BottomVisible = true
	app.BottomTab = "problems"
	plain := ui.StripANSI(app.RenderFrame())
	if !strings.Contains(plain, "Problems(3)") {
		t.Fatalf("expected live Problems(3) tab badge, frame:\n%s", plain)
	}
	if !strings.Contains(plain, "declared and not used: hello") || !strings.Contains(plain, "declared and not used: friend") {
		t.Fatalf("expected unused variable diagnostics in rendered Problems panel, frame:\n%s", plain)
	}
}

func TestRealTimeGoTypeErrorsProblemsTUI(t *testing.T) {
	analysis.WarmGoImportPaths([]string{"fmt"})
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 130, 38, tui.OutputCallbacks{Write: func(string) {}}, true, root)
	mainPath := filepath.Join(root, "go", "main.go")
	app.OpenFile(mainPath)

	buf := app.ActiveBuffer()
	buf.Cursor = editor.Pos{Line: 7, Col: len(buf.Lines[7])}
	app.HandleKey("o")
	for _, r := range `var n int = 3.14` {
		app.HandleKey(string(r))
	}
	app.HandleKey("\r")
	for _, r := range "_ = unknownVar + n" {
		app.HandleKey(string(r))
	}
	app.HandleKey("\x1b")

	var hasType, hasUndef bool
	for _, d := range app.Diagnostics[mainPath] {
		if d.Code == "GO-TYPE" && strings.Contains(d.Message, "cannot use") {
			hasType = true
		}
		if d.Code == "GO-UNDEF" && strings.Contains(d.Message, "unknownVar") {
			hasUndef = true
		}
	}
	if !hasType || !hasUndef {
		t.Fatalf("expected live GO-TYPE and GO-UNDEF diagnostics in TUI; got %+v", app.Diagnostics[mainPath])
	}

	app.BottomVisible = true
	app.BottomTab = "problems"
	plain := ui.StripANSI(app.RenderFrame())
	if !strings.Contains(plain, "unknownVar") || !strings.Contains(plain, "cannot use") {
		t.Fatalf("expected type & undefined diagnostics rendered in Problems panel, frame:\n%s", plain)
	}
}

func TestCoalescedUndoUTF8HorizontalScrollAndBracketedPaste(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	fp := filepath.Join(root, "utf8_scroll.go")
	if err := osfs.WriteFile(fp, "package main\n"); err != nil {
		t.Fatal(err)
	}
	app := tui.NewApp(osfs, 80, 24, tui.OutputCallbacks{Write: func(string) {}}, true, fp)
	buf := app.ActiveBuffer()

	// 1. Coalesced Insert-mode undo + UTF-8 rune safety
	app.HandleKey("o")
	for _, r := range "// αβγ" {
		app.HandleKey(string(r))
	}
	app.HandleKey("\x1b")
	if buf.Lines[1] != "// αβγ" {
		t.Fatalf("expected UTF-8 line '// αβγ', got %q", buf.Lines[1])
	}
	// Move left 1 rune (from γ to β) and replace with δ
	app.HandleKey("h")
	app.HandleKey("r")
	app.HandleKey("δ")
	if buf.Lines[1] != "// αδγ" {
		t.Fatalf("expected rune-safe rδ replacement '// αδγ', got %q", buf.Lines[1])
	}
	// Undo once undoes 'rδ', undo a second time undoes the entire coalesced Insert session ("o// αβγ")
	app.HandleKey("u")
	if buf.Lines[1] != "// αβγ" {
		t.Fatalf("expected undo of rδ to restore '// αβγ', got %q", buf.Lines[1])
	}
	app.HandleKey("u")
	if buf.Content() != "package main\n" {
		t.Fatalf("expected coalesced Insert undo to restore 'package main\\n', got %q", buf.Content())
	}

	// 2. Bracketed paste (\x1b[200~...\x1b[201~) inserts multi-line text in 1 undo step without double-indent or auto-pair corruption
	pasted := "func greet() string {\n\treturn \"hello\"\n}"
	app.HandleKey("\x1b[200~" + pasted + "\x1b[201~")
	if !strings.Contains(buf.Content(), `return "hello"`) {
		t.Fatalf("expected bracketed paste to insert exact string literal without auto-pair duplication, got:\n%s", buf.Content())
	}
	app.HandleKey("u")
	if buf.Content() != "package main\n" {
		t.Fatalf("expected single undo to revert entire bracketed paste, got %q", buf.Content())
	}

	// 3. Horizontal scrolling on a 180-column line
	longTail := "MARKER_END_OF_LONG_LINE"
	longLine := "// " + strings.Repeat("x", 140) + longTail
	app.HandleKey("o")
	app.HandleKey("\x1b[200~" + longLine + "\x1b[201~")
	app.HandleKey("\x1b")
	frame := ui.StripANSI(app.RenderFrame())
	if buf.ScrollLeft <= 0 {
		t.Fatalf("expected horizontal ScrollLeft > 0 at column %d, got ScrollLeft=%d", buf.Cursor.Col, buf.ScrollLeft)
	}
	if !strings.Contains(frame, longTail) {
		t.Fatalf("expected horizontally scrolled viewport to show %q, got:\n%s", longTail, frame)
	}
}

func TestCrossFileSemanticRename(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	calcFile := filepath.Join(root, "go", "calculator.go")
	mainFile := filepath.Join(root, "go", "main.go")

	app := tui.NewApp(osfs, 120, 34, tui.OutputCallbacks{Write: func(string) {}}, true, root)
	app.OpenFile(calcFile)

	occ, files := app.ApplyWorkspaceRename("NewCalculator", "CreateCalcEngine")
	if files < 2 || occ < 2 {
		t.Fatalf("expected cross-file rename of NewCalculator across >=2 files, got occ=%d files=%d", occ, files)
	}

	// Verify both calculator.go and main.go were updated on disk / in buffers
	mainSrc, err := osfs.ReadFile(mainFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mainSrc, "CreateCalcEngine(") {
		t.Fatalf("expected main.go to be updated with CreateCalcEngine, got:\n%s", mainSrc)
	}
	if !strings.Contains(app.ActiveBuffer().Content(), "func CreateCalcEngine(") {
		t.Fatalf("expected active buffer calculator.go to contain func CreateCalcEngine, got:\n%s", app.ActiveBuffer().Content())
	}
}

func TestDebugConsolePreservesFocusAndVarListKeyboardNav(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	mainFile := filepath.Join(root, "go", "main.go")
	app := tui.NewApp(osfs, 120, 34, tui.OutputCallbacks{Write: func(string) {}}, true, root)
	app.OpenFile(mainFile)

	app.Debug = &debugger.DebugSession{
		Active:        true,
		Paused:        true,
		BackendName:   "dlv",
		EntryFile:     mainFile,
		TargetName:    "main",
		ActiveSubView: "console",
		ExpandedVars:  make(map[string]bool),
		Steps: []debugger.DebugStep{
			{
				FilePath: mainFile,
				Line:     8,
				Note:     "dlv stopped at main.main (main.go:8)",
				Frames: []debugger.DebugFrame{
					{
						Index:    0,
						FuncName: "main.main",
						FilePath: mainFile,
						Line:     8,
						Vars: []debugger.DebugVariable{
							{
								Name:  "calc",
								Type:  "*main.Calculator",
								Value: "{scale: 2, label: \"hi\"}",
								Scope: "local",
								Children: []debugger.DebugVariable{
									{Name: "scale", Type: "int", Value: "2", Scope: "field"},
									{Name: "label", Type: "string", Value: "\"hi\"", Scope: "field"},
								},
							},
							{Name: "sum", Type: "int", Value: "42", Scope: "local"},
							{Name: "fib10", Type: "int", Value: "55", Scope: "local"},
						},
					},
				},
			},
		},
	}

	// 1. Open Debug Console, type a command, press Enter -> focus MUST remain in "bottom" (console)!
	app.OpenDebugConsole()
	if app.Focus != "bottom" || app.Debug.ActiveSubView != "console" {
		t.Fatalf("expected OpenDebugConsole to focus bottom console, got focus=%q subview=%q", app.Focus, app.Debug.ActiveSubView)
	}
	for _, r := range "tree sum" {
		app.HandleKey(string(r))
	}
	app.HandleKey("\r")
	if app.Focus != "bottom" {
		t.Fatalf("expected Focus to remain 'bottom' after executing console command, got %q", app.Focus)
	}
	if app.Debug.ActiveSubView != "console" {
		t.Fatalf("expected ActiveSubView to remain 'console', got %q", app.Debug.ActiveSubView)
	}
	// Verify we can immediately keep typing another command without losing focus
	for _, r := range "cls" {
		app.HandleKey(string(r))
	}
	if app.DebugConsoleLine != "cls" {
		t.Fatalf("expected subsequent typing to go straight to DebugConsoleLine, got %q", app.DebugConsoleLine)
	}
	app.HandleKey("\r")
	if app.Focus != "bottom" {
		t.Fatalf("expected Focus to remain 'bottom' after second console command, got %q", app.Focus)
	}

	// 2. Switch to Tree Vars -> keyboard Up/Down selects rows, Left/Right/Enter collapse & expand structs
	app.Debug.ActiveSubView = "vars"
	app.Focus = "bottom"
	app.DebugVarIdx = 0
	plain := ui.StripANSI(app.RenderFrame())
	if !strings.Contains(plain, "Vars 1/5") {
		t.Fatalf("expected Tree Vars footer to show 'Vars 1/5' (calc + 2 children + sum + fib10), frame:\n%s", plain)
	}

	// Down arrow moves selection from calc (0) -> scale (1) -> label (2)
	app.HandleKey("\x1b[B")
	if app.DebugVarIdx != 1 {
		t.Fatalf("expected Down arrow to move DebugVarIdx to 1 (scale), got %d", app.DebugVarIdx)
	}
	app.HandleKey("\x1b[B")
	if app.DebugVarIdx != 2 {
		t.Fatalf("expected second Down arrow to move DebugVarIdx to 2 (label), got %d", app.DebugVarIdx)
	}
	// Up arrow moves back to scale (1)
	app.HandleKey("\x1b[A")
	if app.DebugVarIdx != 1 {
		t.Fatalf("expected Up arrow to move DebugVarIdx back to 1 (scale), got %d", app.DebugVarIdx)
	}
	// Left arrow on child field 'scale' jumps to parent struct 'calc' (0)
	app.HandleKey("\x1b[D")
	if app.DebugVarIdx != 0 {
		t.Fatalf("expected Left arrow on child field to jump to parent calc (0), got %d", app.DebugVarIdx)
	}
	// Left arrow on expanded struct 'calc' collapses it (total rows 5 -> 3)
	app.HandleKey("\x1b[D")
	plainCollapsed := ui.StripANSI(app.RenderFrame())
	if !strings.Contains(plainCollapsed, "Vars 1/3") {
		t.Fatalf("expected collapsing calc to shrink list to 'Vars 1/3', frame:\n%s", plainCollapsed)
	}
	// Down arrow now selects 'sum' (idx 1), Enter/Right expands calc again when back on 0
	app.HandleKey("\x1b[B")
	if app.DebugVarIdx != 1 || !strings.Contains(app.StatusMsg, "sum") {
		t.Fatalf("expected Down arrow after collapsing calc to select sum (idx 1), got idx=%d status=%q", app.DebugVarIdx, app.StatusMsg)
	}
	app.HandleKey("\x1b[A")
	app.HandleKey("\x1b[C") // Right arrow expands calc again
	plainExpanded := ui.StripANSI(app.RenderFrame())
	if !strings.Contains(plainExpanded, "Vars 1/5") {
		t.Fatalf("expected Right arrow to expand calc back to 'Vars 1/5', frame:\n%s", plainExpanded)
	}
}

func TestProfilerAndTestsTabsSwitchWithoutAutoStartingTasks(t *testing.T) {
	osfs, root := newTestWorkspace(t)
	app := tui.NewApp(osfs, 140, 42, tui.OutputCallbacks{Write: func(string) {}}, true, root)
	defer app.CancelBgJobs()

	clickHitbox := func(kind, payload string) {
		app.RenderFrame()
		for _, hb := range app.Hitboxes {
			if hb.Kind == kind && hb.Payload == payload {
				app.HandleMouse("click", hb.ColStart, hb.Row, false)
				return
			}
		}
		t.Fatalf("hitbox %s|%s not found", kind, payload)
	}

	// Switch to Profiler tab and click through all 5 sub-tabs — ZERO tasks may auto-start.
	app.BottomVisible = true
	app.BottomTab = "profiler"
	app.Focus = "bottom"
	for _, m := range []testrunner.ProfileMode{
		testrunner.ProfHeap, testrunner.ProfMutex, testrunner.ProfGoroutine, testrunner.ProfTop, testrunner.ProfCPU,
	} {
		clickHitbox("prof-mode", string(m))
		if app.ProfileMode != m {
			t.Fatalf("expected ProfileMode=%q, got %q", m, app.ProfileMode)
		}
		if len(app.BgJobs) != 0 {
			t.Fatalf("clicking Profiler sub-tab %q must NOT auto-start a task, got %d job(s)", m, len(app.BgJobs))
		}
	}
	// Verify explicit ▶ Run button is present in Profiler toolbar.
	profFrame := ui.StripANSI(app.RenderFrame())
	if !strings.Contains(profFrame, "▶ Run") {
		t.Fatalf("expected explicit ▶ Run button in Profiler toolbar")
	}

	// Switch to Tests tab and click through all 5 sub-tabs — ZERO tasks may auto-start.
	app.BottomTab = "tests"
	for _, m := range []testrunner.TestMode{
		testrunner.ModeBench, testrunner.ModeRace, testrunner.ModeFuzz, testrunner.ModeCover, testrunner.ModeUnit,
	} {
		clickHitbox("test-mode", string(m))
		if app.TestMode != m {
			t.Fatalf("expected TestMode=%q, got %q", m, app.TestMode)
		}
		if len(app.BgJobs) != 0 {
			t.Fatalf("clicking Tests sub-tab %q must NOT auto-start a task, got %d job(s)", m, len(app.BgJobs))
		}
	}
	// Verify explicit ▶ Run button is present in Tests toolbar.
	testFrame := ui.StripANSI(app.RenderFrame())
	if !strings.Contains(testFrame, "▶ Run") {
		t.Fatalf("expected explicit ▶ Run button in Tests toolbar")
	}
}
