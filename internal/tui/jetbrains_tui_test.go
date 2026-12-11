package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm-ide/internal/debugger"
	"charm-ide/internal/editor"
	"charm-ide/internal/fs"
)

func newJetBrainsTestApp(t *testing.T) (*App, string, func() string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("CHARM_IDE_CONFIG", filepath.Join(root, ".charm-ide-config.json"))
	t.Setenv("CHARM_IDE_HISTORY_DIR", filepath.Join(root, ".local-history"))

	osfs := fs.NewOSFS()
	mainPath := filepath.Join(root, "main.go")
	workerPath := filepath.Join(root, "worker.go")
	_ = osfs.WriteFile(mainPath, `package main

// TODO: benchmark Runner performance
type Runner interface {
	Run() error
}

func helper() error {
	return nil
}

func main() {
	var w Worker
	_ = w.Run()
}
`)
	_ = osfs.WriteFile(workerPath, `package main

type Worker struct{}

func (w *Worker) Run() error {
	return helper()
}
`)
	var lastFrame string
	var app *App
	app = NewApp(osfs, 120, 40, OutputCallbacks{
		Write: func(ansi string) { lastFrame = ansi },
	}, true, mainPath)
	render := func() string {
		app.Render()
		return lastFrame
	}
	return app, mainPath, render
}

func TestSearchEverywhereAndRecentLocations(t *testing.T) {
	app, mainPath, render := newJetBrainsTestApp(t)

	// Open Search Everywhere via :se
	app.executeExCommand("se")
	if app.Overlay != OverlaySearchEverywhere {
		t.Fatalf("expected OverlaySearchEverywhere, got %v", app.Overlay)
	}
	if len(app.PaletteItems) == 0 {
		t.Fatalf("expected Search Everywhere to populate files, symbols, commands, settings, bookmarks, and TODOs")
	}

	// Filter to a command item and execute it
	app.OverlayQuery = "doctor"
	filtered := app.filteredSearchEverywhereItems()
	if len(filtered) == 0 {
		t.Fatalf("expected Search Everywhere filter for 'doctor' to find items")
	}
	app.HandleKey("\r")
	if app.Overlay != OverlayNone {
		t.Fatalf("expected Search Everywhere overlay to close on Enter, got %v", app.Overlay)
	}

	// Navigating between files records Recent Locations
	workerPath := filepath.Join(app.ProjectRoot, "worker.go")
	app.OpenFile(workerPath)
	app.OpenFile(mainPath)
	app.executeExCommand("recent")
	if app.Overlay != OverlayRecentLocations {
		t.Fatalf("expected OverlayRecentLocations, got %v", app.Overlay)
	}
	if len(app.RecentLocations) == 0 {
		t.Fatalf("expected RecentLocations to have entries")
	}
	out := render()
	if !strings.Contains(out, "RECENT LOCATIONS") {
		t.Fatalf("expected rendered frame to show RECENT LOCATIONS modal")
	}
	app.HandleKey("\x1b")
	if app.Overlay != OverlayNone {
		t.Fatalf("expected Esc to dismiss Recent Locations")
	}
}

func TestExtendShrinkASTSelectionAndPostfixCompletion(t *testing.T) {
	app, _, _ := newJetBrainsTestApp(t)
	buf := app.ActiveBuffer()
	if buf == nil {
		t.Fatal("expected active buffer")
	}

	// Position cursor on 'helper' inside main.go and expand selection twice
	buf.Cursor = editor.Pos{Line: 7, Col: 6}
	app.ExtendSelection()
	if app.VimMode != editor.VimVisual {
		t.Fatalf("expected ExtendSelection to enter VimVisual, got %v", app.VimMode)
	}
	firstStart, firstEnd, has1 := buf.SelectionBounds()
	if !has1 {
		t.Fatal("expected selection bounds after first ExtendSelection")
	}
	app.ExtendSelection()
	secondStart, secondEnd, _ := buf.SelectionBounds()
	if firstStart == secondStart && firstEnd == secondEnd {
		t.Fatalf("expected second ExtendSelection to widen AST range")
	}

	// Shrink selection back
	app.ShrinkSelection()
	shrunkStart, shrunkEnd, _ := buf.SelectionBounds()
	if shrunkStart != firstStart || shrunkEnd != firstEnd {
		t.Fatalf("expected ShrinkSelection to restore previous AST range, got %v..%v vs %v..%v", shrunkStart, shrunkEnd, firstStart, firstEnd)
	}

	// Test real Postfix Completion on Tab in INSERT mode
	buf.Lines = []string{
		"package main",
		"func demo(err error) {",
		"\terr.nn",
		"}",
	}
	app.Vim.Mode = editor.VimInsert
	app.VimMode = editor.VimInsert
	buf.Cursor = editor.Pos{Line: 2, Col: len("\terr.nn")}
	if !app.tryPostfixOnTab(buf) {
		t.Fatal("expected tryPostfixOnTab to expand err.nn in Go")
	}
	joined := strings.Join(buf.Lines, "\n")
	if !strings.Contains(joined, "if err != nil {") {
		t.Fatalf("expected postfix expansion 'if err != nil {', got:\n%s", joined)
	}
}

func TestCallHierarchyAndImplementationsTUI(t *testing.T) {
	app, _, render := newJetBrainsTestApp(t)
	buf := app.ActiveBuffer()

	// Put cursor on 'helper' (line 7, 0-indexed) and open Call Hierarchy
	buf.Cursor = editor.Pos{Line: 7, Col: 6}
	app.executeExCommand("calls")
	if app.Overlay != OverlayCallHierarchy {
		t.Fatalf("expected OverlayCallHierarchy, got %v", app.Overlay)
	}
	if len(app.CallHierarchy.Callers) == 0 {
		t.Fatalf("expected incoming callers for helper()")
	}
	rendered := render()
	if !strings.Contains(rendered, "CALL HIERARCHY") {
		t.Fatalf("expected CALL HIERARCHY overlay in render")
	}
	// Toggle to outgoing callees with Tab
	app.HandleKey("\t")
	if !app.CallHierarchyOutgoing {
		t.Fatalf("expected Tab to switch CallHierarchyOutgoing to true")
	}
	app.HandleKey("\x1b")

	// Put cursor on 'Runner' interface (line 3, 0-indexed) and open Implementations (:impl)
	buf.Cursor = editor.Pos{Line: 3, Col: 6}
	app.executeExCommand("impl")
	if app.Overlay != OverlayImplementations {
		t.Fatalf("expected OverlayImplementations, got %v", app.Overlay)
	}
	if len(app.ImplMatches) == 0 || !strings.Contains(app.ImplMatches[0].Label, "Worker") {
		t.Fatalf("expected Worker struct to be detected as implementation of Runner, got %+v", app.ImplMatches)
	}
	app.HandleKey("\x1b")
}

func TestLocalHistoryTUI(t *testing.T) {
	app, _, render := newJetBrainsTestApp(t)
	buf := app.ActiveBuffer()
	origLine := buf.Lines[0]

	// Record initial snapshot, mutate buffer, record second snapshot
	app.recordLocalHistory(buf.FilePath, "before-edit", buf.Content())
	buf.Lines[0] = "// modified header line for local history test"
	app.recordLocalHistory(buf.FilePath, "after-edit", buf.Content())

	app.executeExCommand("history")
	if app.Overlay != OverlayLocalHistory {
		t.Fatalf("expected OverlayLocalHistory, got %v", app.Overlay)
	}
	if len(app.HistorySnaps) < 2 {
		t.Fatalf("expected at least 2 local history snapshots, got %d", len(app.HistorySnaps))
	}
	out := render()
	if !strings.Contains(out, "LOCAL HISTORY") {
		t.Fatalf("expected LOCAL HISTORY modal in rendered frame")
	}
	app.HandleKey("\x1b")

	buf.Lines[0] = origLine
}

func TestConditionalBreakpointsAndDebugEvalModal(t *testing.T) {
	app, _, render := newJetBrainsTestApp(t)

	// Set conditional breakpoint on line 8 via :bcond
	buf := app.ActiveBuffer()
	buf.Cursor = editor.Pos{Line: 7, Col: 0}
	app.executeExCommand("bcond ticks > 100")
	cond := debugger.BreakpointConds[buf.FilePath][8]
	if cond != "ticks > 100" {
		t.Fatalf("expected breakpoint condition 'ticks > 100', got %q", cond)
	}

	// Open interactive Debug Evaluate modal
	app.executeExCommand("eval")
	if app.Overlay != OverlayDebugEval {
		t.Fatalf("expected OverlayDebugEval, got %v", app.Overlay)
	}
	out := render()
	if !strings.Contains(out, "Evaluate [") {
		t.Fatalf("expected Evaluate modal in rendered output")
	}
	app.HandleKey("\x1b")
}

func TestScratchFileHTTPClientBookmarksAndTodos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, `{"service":"charm-ide","ok":true}`)
	}))
	defer srv.Close()

	app, _, _ := newJetBrainsTestApp(t)

	// 1. Toggle Bookmark with ToggleBookmark and open Bookmarks overlay
	app.ToggleBookmark("entry")
	if len(app.Bookmarks) == 0 {
		t.Fatal("expected bookmark to be added")
	}
	app.executeExCommand("bookmarks")
	if app.Overlay != OverlayTodosBookmarks {
		t.Fatalf("expected OverlayTodosBookmarks, got %v", app.Overlay)
	}
	app.HandleKey("\x1b")

	// 2. Open Workspace TODOs overlay
	app.executeExCommand("todo")
	if app.Overlay != OverlayTodosBookmarks {
		t.Fatalf("expected OverlayTodosBookmarks, got %v", app.Overlay)
	}
	if len(app.TodoItems) == 0 {
		t.Fatal("expected ScanWorkspaceTodos to find TODO in main.go")
	}
	app.HandleKey("\x1b")

	// 3. Create HTTP scratch file and run real HTTP client against httptest server
	app.executeExCommand("scratch http")
	buf := app.ActiveBuffer()
	if buf == nil || !strings.HasSuffix(buf.FilePath, ".http") {
		t.Fatalf("expected active buffer to be an .http scratch file, got %v", buf)
	}
	buf.Lines = []string{
		"### Health Check",
		"GET " + srv.URL + "/health",
		"Accept: application/json",
	}
	buf.Cursor = editor.Pos{Line: 1, Col: 0}
	app.RunHTTPRequestAtCursor("")
	if !app.WaitForBgJobs(5 * time.Second) {
		t.Fatal("timed out waiting for async HTTP request job")
	}
	joinedOut := strings.Join(app.OutputLines, "\n")
	if !strings.Contains(joinedOut, "200") || !strings.Contains(joinedOut, `"charm-ide"`) {
		t.Fatalf("expected real HTTP response in OutputLines, got:\n%s", joinedOut)
	}
}

func TestZenModeLineNumbers(t *testing.T) {
	app, _, _ := newJetBrainsTestApp(t)
	buf := app.ActiveBuffer()
	buf.Cursor = editor.Pos{Line: 5, Col: 0} // 1-based line 6
	app.ToggleZenMode()
	if !app.ZenMode {
		t.Fatal("expected ZenMode active")
	}

	app.Settings.LineNumbers = "relative"
	gCursor, w := app.formatZenGutter(5, 5)
	gAbove, _ := app.formatZenGutter(3, 5)
	if w != 8 || !strings.Contains(gCursor, "   0") || !strings.Contains(gAbove, "   2") {
		t.Fatalf("expected relative zen gutter (0 on cursor, 2 two lines above), got cursor=%q above=%q", gCursor, gAbove)
	}

	app.Settings.LineNumbers = "hybrid"
	gCursor, _ = app.formatZenGutter(5, 5)
	gBelow, _ := app.formatZenGutter(8, 5)
	if !strings.Contains(gCursor, "   6") || !strings.Contains(gBelow, "   3") {
		t.Fatalf("expected hybrid zen gutter (6 on cursor, 3 three lines below), got cursor=%q below=%q", gCursor, gBelow)
	}

	app.Settings.LineNumbers = "absolute"
	gLine, _ := app.formatZenGutter(8, 5)
	if !strings.Contains(gLine, "   9") {
		t.Fatalf("expected absolute zen gutter (9), got %q", gLine)
	}

	app.Settings.LineNumbers = "off"
	gOff, wOff := app.formatZenGutter(5, 5)
	if wOff != 2 || gOff != "  " {
		t.Fatalf("expected off zen gutter width 2, got %q (%d)", gOff, wOff)
	}
}

func TestFirstStartDocScanPromptAndLiveProgressBar(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheDir)
	t.Setenv("CHARM_IDE_DOC_PROMPT_MARKER", filepath.Join(cacheDir, "doc-prompt-dismissed"))

	root := t.TempDir()
	t.Setenv("CHARM_IDE_CONFIG", filepath.Join(root, ".charm-ide-config.json"))
	osfs := fs.NewOSFS()
	mainPath := filepath.Join(root, "main.go")
	_ = osfs.WriteFile(mainPath, "package main\nfunc main() {}\n")

	var frames []string
	app := NewApp(osfs, 120, 40, OutputCallbacks{
		Write: func(ansi string) { frames = append(frames, ansi) },
	}, true, mainPath)

	// 1. On fresh cache dir, CheckFirstStartDocScan opens the first-start prompt modal
	if !app.CheckFirstStartDocScan() {
		t.Fatal("expected CheckFirstStartDocScan to prompt when doc caches have not been scanned yet")
	}
	if app.Overlay != OverlayDocScanPrompt {
		t.Fatalf("expected OverlayDocScanPrompt, got %v", app.Overlay)
	}
	app.Render()
	last := frames[len(frames)-1]
	if !strings.Contains(last, "First-Start") || !strings.Contains(last, "In Background") {
		t.Fatalf("expected first-start doc scan prompt modal with In Background option in rendered frame")
	}

	// 2. Pressing 's' skips for now without permanently dismissing
	app.HandleKey("s")
	if app.Overlay != OverlayNone {
		t.Fatalf("expected 's' to dismiss prompt overlay, got %v", app.Overlay)
	}
	if !app.CheckFirstStartDocScan() {
		t.Fatal("expected Skip for Now to still prompt on next start while caches are missing")
	}

	// 3. Pressing 'y' launches async scan with live progress modal + "In Background" button
	frames = nil
	app.HandleKey("y")
	if !app.DocScan.Active {
		t.Fatalf("expected async DocScan.Active == true immediately after pressing y")
	}
	if app.Overlay != OverlayDocScanProgress {
		t.Fatalf("expected OverlayDocScanProgress while foreground scanning, got %v", app.Overlay)
	}
	app.Render()
	modalFrame := frames[len(frames)-1]
	if !strings.Contains(modalFrame, "In Background") || !strings.Contains(modalFrame, "INDEXING") {
		t.Fatalf("expected In Background button and live indexing header in progress modal")
	}

	// 4. Press 'b' ("In Background") -> modal closes immediately, status bar shows live progress, IDE stays 100% interactive!
	app.HandleKey("b")
	if app.Overlay != OverlayNone {
		t.Fatalf("expected OverlayNone after pressing b (In Background), got %v", app.Overlay)
	}
	if !app.DocScan.Background {
		t.Fatalf("expected DocScan.Background == true after pressing b")
	}
	app.Render()
	bgFrame := frames[len(frames)-1]
	if !strings.Contains(bgFrame, "%") || (!strings.Contains(bgFrame, "░") && !strings.Contains(bgFrame, "█")) {
		t.Fatalf("expected status bar to show IntelliJ-style background scan progress bar and percentage")
	}
	// Verify progress bar stays visible even on a narrow 68-col terminal with a long status message!
	app.Resize(68, 24)
	app.StatusMsg = "Very long status message that must truncate before pushing the background progress bar off screen"
	app.Render()
	narrowFrame := frames[len(frames)-1]
	if !strings.Contains(narrowFrame, "%") || (!strings.Contains(narrowFrame, "░") && !strings.Contains(narrowFrame, "█")) {
		t.Fatalf("expected background progress bar to remain visible on narrow 68-col terminal")
	}
	app.Resize(120, 40)
	// Verify user can move cursor / use IDE while scanning runs asynchronously
	app.HandleKey("j")
	if buf := app.ActiveBuffer(); buf != nil && buf.Cursor.Line != 1 {
		t.Fatalf("expected editor cursor to remain responsive during background scan, got line %d", buf.Cursor.Line)
	}

	// Wait for background goroutine to complete cleanly via event loop
	if !app.WaitForDocScan(30 * time.Second) {
		t.Fatalf("timed out waiting for async doc scan to finish")
	}
	if app.DocScan.Active {
		t.Fatalf("expected DocScan.Active == false after completion")
	}
	if app.DocScan.OverallPct != 100 {
		t.Fatalf("expected DocScan.OverallPct == 100 after completion, got %d", app.DocScan.OverallPct)
	}

	// 5. After scanning, caches exist on disk so CheckFirstStartDocScan no longer prompts!
	if app.CheckFirstStartDocScan() {
		t.Fatal("expected CheckFirstStartDocScan to return false once doc caches are built")
	}

	// 6. Verify 'n' (Don't Ask Again) persists dismissal even on a brand new empty cache dir
	emptyCache2 := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", emptyCache2)
	t.Setenv("CHARM_IDE_DOC_PROMPT_MARKER", filepath.Join(emptyCache2, "doc-prompt-dismissed"))
	if !app.CheckFirstStartDocScan() {
		t.Fatal("expected prompt on second empty cache dir")
	}
	app.HandleKey("n")
	if app.CheckFirstStartDocScan() {
		t.Fatal("expected 'n' (Don't Ask Again) to permanently suppress future first-start prompts")
	}
}
