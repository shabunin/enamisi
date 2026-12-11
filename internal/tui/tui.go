package tui

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"charm-ide/internal/analysis"
	"charm-ide/internal/config"
	"charm-ide/internal/debugger"
	"charm-ide/internal/editor"
	"charm-ide/internal/format"
	"charm-ide/internal/fs"
	"charm-ide/internal/fuzzy"
	"charm-ide/internal/platform"
	"charm-ide/internal/shell"
	"charm-ide/internal/testrunner"
	"charm-ide/internal/ui"
	"charm-ide/internal/vcs"
	"charm-ide/internal/vimperator"
)

// OutputCallbacks connects the pure Go TUI/shell engine to either native stdout or browser xterm.js via WASM.
type OutputCallbacks struct {
	Write       func(ansi string)
	CopyClip    func(text string)
	SetFontSize func(action string, size int) int
}

// OverlayMode identifies the active floating popup/modal.
type OverlayMode string

const (
	OverlayNone             OverlayMode = ""
	OverlayGotoFile         OverlayMode = "goto-file"
	OverlayGotoSymbol       OverlayMode = "goto-symbol"
	OverlayGotoLine         OverlayMode = "goto-line"
	OverlayFind             OverlayMode = "find"
	OverlayComplete         OverlayMode = "complete"
	OverlayHover            OverlayMode = "hover"
	OverlayVimperator       OverlayMode = "hints"
	OverlayRefs             OverlayMode = "refs"
	OverlayExCmd            OverlayMode = "ex-cmd"
	OverlayRegs             OverlayMode = "regs"
	OverlayBuffers          OverlayMode = "buffers"
	OverlayCodeActions      OverlayMode = "code-actions"
	OverlayRename           OverlayMode = "rename"
	OverlaySettings         OverlayMode = "settings"
	OverlaySearchEverywhere OverlayMode = "search-everywhere"
	OverlayCallHierarchy    OverlayMode = "call-hierarchy"
	OverlayImplementations  OverlayMode = "implementations"
	OverlayLocalHistory     OverlayMode = "local-history"
	OverlayDebugEval        OverlayMode = "debug-eval"
	OverlayTodosBookmarks   OverlayMode = "todos-bookmarks"
	OverlayRecentLocations  OverlayMode = "recent-locations"
	OverlayDocScanPrompt    OverlayMode = "doc-scan-prompt"
	OverlayDocScanProgress  OverlayMode = "doc-scan-progress"
	OverlayBgTasks          OverlayMode = "bg-tasks"
)

// PaletteItem is one selectable entry in Command Palette / Goto File / Goto Symbol.
type PaletteItem struct {
	ID       string
	Label    string
	Detail   string
	Category string
	FilePath string
	Line     int
	Col      int
}

// App is the complete unified Pure Go Shell + CharmIDE TUI state machine.
type App struct {
	FS fs.FileSystem
	CB OutputCallbacks

	Cols int
	Rows int

	// Shell mode (when InIDE == false)
	InIDE        bool
	Shell        *shell.Session
	ShellLine    string
	ShellHistIdx int

	// IDE Workspace & Buffers
	ProjectRoot         string
	Files               []string
	ExplorerIdx         int
	OpenTabs            []string
	ActiveFile          string
	Buffers             map[string]*editor.Buffer
	ActiveWinID         int
	NextWinID           int
	Index               *analysis.ProjectIndex
	Diagnostics         map[string][]analysis.Diagnostic
	CompilerDiagnostics map[string][]analysis.Diagnostic
	goWarmInFlight      bool
	nativeDiagSeq       uint64
	RunTargets          map[string][]analysis.RunTarget
	JumpBackStack       []struct {
		File string
		Line int
	}

	// Focus & Panels (including per-panel scroll/selection, resize & maximize state)
	Focus           string // "explorer", "outline", "git", "editor", "bottom"
	SidebarVisible  bool
	SidebarTab      string // "project", "git"
	BottomVisible   bool
	BottomTab       string // "problems", "debugger", "profiler", "tests", "terminal", "output"
	ExplorerScroll  int
	OutlineIdx      int
	OutlineScroll   int
	ProblemsIdx     int
	ProblemsScroll  int
	BottomScroll    map[string]int
	SidebarWidth    int    // 0 = auto
	BottomHeight    int    // 0 = auto
	MaximizedPanel  string // "", "explorer", "editor", "bottom"
	PanelPendingG   bool
	ZenMode         bool
	ZenSavedSidebar bool
	ZenSavedBottom  bool

	// Modal Editing State + Leader Hints + Registers
	VimMode       editor.VimMode
	Vim           *editor.VimState
	HelixLeader   string
	Registers     map[rune]string
	Clipboard     string
	SearchForward bool

	// Overlays (Command Menu :, Goto File/Symbol, Find, Complete, Hover, Hints, Refs, Regs)
	Overlay       OverlayMode
	OverlayQuery  string
	OverlayIdx    int
	PaletteItems  []PaletteItem
	Completions   []analysis.CompletionItem
	HoverDoc      *analysis.Symbol
	FindQuery     string
	FindMatches   []editor.FindMatch
	FindIdx       int
	VimpTargets   []vimperator.HintTarget
	VimpPrefix    string
	RefsSymbol    string
	CodeActionCtx analysis.SelectionContext
	CodeActionIdx int
	RenameOld     string
	RenameQuery   string

	// Debugger, Tests, Profiler, Embedded Terminal, Output
	Breakpoints      map[string]map[int]bool
	Debug            *debugger.DebugSession
	TestMode         testrunner.TestMode
	TestReport       *testrunner.SuiteReport
	TestReports      map[testrunner.TestMode]*testrunner.SuiteReport
	ProfileMode      testrunner.ProfileMode
	FlameProfile     *testrunner.FlameProfile
	FlameProfiles    map[testrunner.ProfileMode]*testrunner.FlameProfile
	TermShell        *shell.Session
	TermLine         string
	TermLines        []string
	TermRunning      bool
	TermRunningCmd   string
	TermStartedAt    time.Time
	TermCancel       context.CancelFunc
	TermSpinIdx      int
	TermHistIdx      int
	termStreamMu     sync.Mutex
	termPendingLines []string
	OutputLines      []string

	// Persistent user & project settings + :settings modal state
	Settings            config.Config
	ConfigPath          string
	ProjectConfigLoaded bool
	SettingsIdx         int
	SettingsScroll      int
	SettingsFilter      string
	SettingsFiltering   bool

	// JetBrains Power Features state (AST Selection Ladder, Call Hierarchy, Implementations, Local History, Git Signs/Blame, Bookmarks/TODOs, Recent Locations, Conditional Breakpoints & Live Debug Eval)
	SelectionHistory      []analysis.SpanRange
	CallHierarchy         analysis.CallHierarchyResult
	CallHierarchyOutgoing bool
	CallHierarchyIdx      int
	ImplTarget            string
	ImplMatches           []analysis.ImplementationMatch
	ImplIdx               int
	HistorySnaps          []vcs.HistorySnapshot
	HistoryIdx            int
	HistoryDiff           []vcs.DiffLine
	HistoryScroll         int
	GitSigns              map[string]map[int]vcs.GutterSign
	GitBlame              map[string]map[int]vcs.BlameEntry
	ShowGitBlame          bool
	Bookmarks             []analysis.Bookmark
	TodoItems             []analysis.TodoItem
	TodosShowBookmarks    bool
	RecentLocations       []RecentLocation
	BreakpointConds       map[string]map[int]string
	DebugEvalQuery        string
	DebugEvalResult       string
	DebugEvalType         string
	DebugEvalIsCond       bool
	DebugEvalCondLine     int
	DebugConsoleLine      string
	DebugConsoleHistIdx   int
	DebugVarIdx           int
	DebugVarScroll        int
	DocScan               DocScanState
	Git                   GitPanelState
	Events                chan func()
	docScanSeq            uint64
	BgJobs                []*BgJob
	BgJobHistory          []BgJobRecord
	BgTasksIdx            int
	bgJobSeq              uint64
	bgTickerStop          chan struct{}
	StartedAt             time.Time
	sysStats              platform.SysStats
	sysStatsAt            time.Time
	statusTickerStop      chan struct{}

	// Unified Tiling Window Manager state (Editor splits + Sidebar + Bottom + Tasks)
	WM                 *ui.WMTree
	WMInitialized      bool
	EditorWins         map[int]*EditorWindow
	TasksOpen          bool
	wmFloatHitboxStart int
	mouseDrag          mouseDragState

	// Status toast, terminal font size & latest rendered hitboxes
	FontSize        int
	StatusMsg       string
	Hitboxes        []Hitbox
	Layout          Layout
	canvas          *ui.Canvas
	prevCanvas      *ui.Canvas
	prevCanvasValid bool
	prevHadOverlay  bool
}

type mouseDragState struct {
	Active     bool
	Mode       string // "move-float", "resize-float", "resize-split"
	PaneID     string
	Container  *ui.WMNode
	LeftIdx    int
	Horizontal bool
	LastCol    int
	LastRow    int
}

// PostAsync enqueues a UI-thread callback from a background goroutine (e.g. async indexing/scanning).
func (a *App) PostAsync(fn func()) {
	if fn == nil || a.Events == nil {
		return
	}
	select {
	case a.Events <- fn:
	default:
		// If channel is temporarily saturated by fast progress ticks, drop oldest tick so latest state wins
		select {
		case <-a.Events:
		default:
		}
		select {
		case a.Events <- fn:
		default:
		}
	}
}

// NewApp constructs a Pure Go Alpine+CharmIDE application starting in the shell or directly in IDE.
func NewApp(fsys fs.FileSystem, cols, rows int, cb OutputCallbacks, startInIDE bool, initialPath string) *App {
	if cols < 40 {
		cols = 120
	}
	if rows < 16 {
		rows = 36
	}
	startDir := "/workspace"
	if initialPath != "" {
		if fsys.IsDir(initialPath) {
			startDir = initialPath
		} else if fsys.Exists(initialPath) {
			startDir = path.Dir(initialPath)
		}
	} else if !fsys.Exists(startDir) {
		startDir = "/"
	}

	app := &App{
		FS:                  fsys,
		CB:                  cb,
		Cols:                cols,
		Rows:                rows,
		Shell:               shell.NewSession(fsys, startDir),
		ShellHistIdx:        -1,
		ProjectRoot:         startDir,
		Buffers:             make(map[string]*editor.Buffer),
		Diagnostics:         make(map[string][]analysis.Diagnostic),
		CompilerDiagnostics: make(map[string][]analysis.Diagnostic),
		RunTargets:          make(map[string][]analysis.RunTarget),
		Focus:               "editor",
		SidebarVisible:      true,
		SidebarTab:          "project",
		BottomVisible:       true,
		BottomTab:           "terminal",
		BottomScroll:        make(map[string]int),
		VimMode:             editor.VimNormal,
		Vim:                 editor.NewVimState(),
		Registers:           make(map[rune]string),
		SearchForward:       true,
		Breakpoints:         make(map[string]map[int]bool),
		TestMode:            testrunner.ModeUnit,
		TestReports:         make(map[testrunner.TestMode]*testrunner.SuiteReport),
		ProfileMode:         testrunner.ProfCPU,
		FlameProfiles:       make(map[testrunner.ProfileMode]*testrunner.FlameProfile),
		TermShell:           shell.NewSession(fsys, startDir),
		TermLines:           []string{fmt.Sprintf("\x1b[38;5;81mCharmIDE Shell (%s · %s)\x1b[0m", platform.HostSummary(), platform.ShellName())},
		OutputLines:         []string{fmt.Sprintf("CharmIDE ready (%s) · run :doctor to check toolchains.", platform.HostSummary())},
		Events:              make(chan func(), 256),
		StartedAt:           time.Now(),
		EditorWins:          make(map[int]*EditorWindow),
		FontSize:            14,
	}
	app.initJetBrainsState()
	app.loadAndApplyConfig(true)

	if startInIDE {
		app.EnterIDE(initialPath)
	} else {
		app.WriteBootBanner()
	}
	return app
}

// WriteBootBanner prints the clean terminal boot prompt in shell mode.
func (a *App) WriteBootBanner() {
	a.write(fmt.Sprintf("\x1b[1;36mCharmIDE Shell (%s)\x1b[0m\r\n", platform.HostSummary()))
	a.write("\x1b[90mTry: \x1b[38;5;141mcharm-ide\x1b[90m · \x1b[37mcharm-ide doctor\x1b[90m · \x1b[37mfont 16\x1b[90m · \x1b[37mhelp\x1b[0m\r\n\r\n")
	a.write(a.Shell.Prompt())
}

// EnterIDE opens a project directory or file in full-viewport CharmIDE TUI mode.
func (a *App) EnterIDE(target string) {
	projectRoot := a.Shell.Cwd
	initialFile := ""
	if target != "" {
		resolved := a.FS.ResolvePath(a.Shell.Cwd, target)
		if a.FS.IsDir(resolved) {
			projectRoot = resolved
		} else if a.FS.Exists(resolved) {
			projectRoot = path.Dir(resolved)
			initialFile = resolved
		}
	}
	if !a.FS.Exists(projectRoot) {
		projectRoot = "/workspace"
	}

	a.InIDE = true
	a.ProjectRoot = projectRoot
	a.loadAndApplyConfig(true)
	a.TermShell = shell.NewSession(a.FS, projectRoot)
	a.OpenTabs = nil
	a.Buffers = make(map[string]*editor.Buffer)
	a.ExplorerIdx = 0
	a.ExplorerScroll = 0
	a.OutlineIdx = 0
	a.OutlineScroll = 0
	a.ProblemsIdx = 0
	a.ProblemsScroll = 0
	a.BottomScroll = make(map[string]int)
	a.MaximizedPanel = ""
	a.PanelPendingG = false
	a.Overlay = OverlayNone
	a.HelixLeader = ""
	if a.Vim == nil {
		a.Vim = editor.NewVimState()
	}
	a.Vim.ClearPending()
	a.Vim.Mode = editor.VimNormal
	a.VimMode = editor.VimNormal
	a.RefreshWorkspace()

	// Pick best initial file (main.go, controller.go, or first .go file)
	if initialFile == "" {
		for _, candidate := range a.Files {
			if strings.HasSuffix(candidate, "/main.go") {
				initialFile = candidate
				break
			}
		}
		if initialFile == "" {
			for _, candidate := range a.Files {
				if strings.HasSuffix(candidate, "/controller.go") {
					initialFile = candidate
					break
				}
			}
		}
		if initialFile == "" && len(a.Files) > 0 {
			for _, candidate := range a.Files {
				if strings.HasSuffix(candidate, ".go") && !strings.HasSuffix(candidate, "_test.go") {
					initialFile = candidate
					break
				}
			}
		}
		if initialFile == "" && len(a.Files) > 0 {
			for _, candidate := range a.Files {
				if strings.HasSuffix(candidate, ".go") {
					initialFile = candidate
					break
				}
			}
		}
		if initialFile == "" && len(a.Files) > 0 {
			initialFile = a.Files[0]
		}
	}
	if initialFile != "" {
		a.resetWinTree(initialFile)
		a.OpenFile(initialFile)
		// Open up to 4 initial tabs for quick switching
		for _, f := range a.Files {
			if len(a.OpenTabs) >= 4 {
				break
			}
			if f != initialFile && strings.HasSuffix(f, ".go") {
				a.ensureTab(f)
			}
		}
	} else {
		a.resetWinTree("")
	}

	// Do not block startup running slow native compilers/tests; run real go test & pprof on demand
	a.TestReport = nil
	a.FlameProfile = nil
	a.BottomTab = "terminal"
	a.StatusMsg = fmt.Sprintf("Opened %s (%d files, %d symbols indexed)", a.ProjectRoot, len(a.Files), len(a.Index.Symbols))

	a.prevCanvasValid = false
	a.prevHadOverlay = false
	a.write("\x1b[?1049h\x1b[?25l")
	a.Render()
}

// ExitIDE leaves CharmIDE and returns to the interactive Go shell.
func (a *App) ExitIDE() {
	a.InIDE = false
	a.Overlay = OverlayNone
	a.prevCanvasValid = false
	a.prevHadOverlay = false
	a.write("\x1b[?25h\x1b[?1049l")
	if !a.FS.IsOS() {
		a.write(a.Shell.Prompt())
	}
}

// RefreshWorkspace re-walks files and runs Go's real go/parser AST indexer & static analyzer.
func (a *App) RefreshWorkspace() {
	if a.FS != nil && a.FS.IsOS() && a.ProjectRoot != "" {
		analysis.DiscoverProjectCIncludeDirs(a.ProjectRoot)
	}
	files, _ := a.FS.WalkFiles(a.ProjectRoot)
	a.Files = files
	a.Index = analysis.IndexProject(a.FS, a.ProjectRoot)
	a.Diagnostics = make(map[string][]analysis.Diagnostic)
	a.RunTargets = make(map[string][]analysis.RunTarget)
	overrides := a.openBufferOverrides("")
	var missingAll []string
	for _, fp := range a.Files {
		src := a.readCurrentContent(fp)
		if a.Settings.LiveDiagnostics {
			diags, missing := a.analyzeFileDiagnostics(fp, src, overrides)
			a.Diagnostics[fp] = diags
			missingAll = append(missingAll, missing...)
		}
		a.RunTargets[fp] = analysis.FindRunTargets(fp, src)
	}
	a.scheduleGoTypeWarm(missingAll)
	a.refreshGitSummary()
}

func (a *App) readCurrentContent(fp string) string {
	if buf, ok := a.Buffers[fp]; ok {
		return buf.Content()
	}
	raw, _ := a.FS.ReadFile(fp)
	return raw
}

func (a *App) ensureTab(fp string) *editor.Buffer {
	buf, ok := a.Buffers[fp]
	if !ok {
		raw, _ := a.FS.ReadFile(fp)
		buf = editor.NewBuffer(fp, raw)
		a.Buffers[fp] = buf
	}
	found := false
	for _, t := range a.OpenTabs {
		if t == fp {
			found = true
			break
		}
	}
	if !found {
		a.OpenTabs = append(a.OpenTabs, fp)
	}
	return buf
}

// OpenFile opens fp in the active editor window (reopening one if all editor windows were closed) and focuses the editor.
func (a *App) OpenFile(fp string) {
	a.syncActiveWindowFromBuffer()
	buf := a.ensureTab(fp)
	a.ActiveFile = fp
	win := a.activeWindow()
	if win == nil {
		win = a.OpenEditorWindow(fp)
	}
	if win != nil {
		win.FilePath = fp
		win.Cursor = buf.Cursor
		win.ScrollTop = buf.ScrollTop
	}
	a.Focus = "editor"
	for i, f := range a.Files {
		if f == fp {
			a.ExplorerIdx = i
			break
		}
	}
	a.reanalyzeActive()
	if buf != nil {
		a.recordRecentLocation(fp, buf.Cursor.Line+1, "open")
		if len(vcs.ListSnapshots(fp)) == 0 {
			a.recordLocalHistory(fp, "open", buf.Content())
		}
		a.refreshGitSigns(fp)
	}
}

// ActiveTabIndex returns the 0-based index of the active tab in OpenTabs.
func (a *App) ActiveTabIndex() int {
	for i, t := range a.OpenTabs {
		if t == a.ActiveFile {
			return i
		}
	}
	return 0
}

// NextTab implements gt (next tab) and [N]gt (jump directly to 1-based tab #N).
func (a *App) NextTab(count int, explicitCount bool) {
	if len(a.OpenTabs) == 0 {
		return
	}
	var target int
	if explicitCount {
		target = count - 1
		if target < 0 {
			target = 0
		}
		if target >= len(a.OpenTabs) {
			target = len(a.OpenTabs) - 1
		}
	} else {
		if count < 1 {
			count = 1
		}
		target = (a.ActiveTabIndex() + count) % len(a.OpenTabs)
	}
	a.OpenFile(a.OpenTabs[target])
	a.StatusMsg = fmt.Sprintf("Tab %d/%d · %s", target+1, len(a.OpenTabs), path.Base(a.OpenTabs[target]))
}

// PrevTab implements gT and [N]gT (previous tab).
func (a *App) PrevTab(count int) {
	if len(a.OpenTabs) == 0 {
		return
	}
	if count < 1 {
		count = 1
	}
	n := len(a.OpenTabs)
	target := (a.ActiveTabIndex() - (count % n) + n) % n
	a.OpenFile(a.OpenTabs[target])
	a.StatusMsg = fmt.Sprintf("Tab %d/%d · %s", target+1, n, path.Base(a.OpenTabs[target]))
}

// ResolveProjectFile resolves a path relative to ProjectRoot or matches by suffix/basename in project files.
func (a *App) ResolveProjectFile(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", false
	}
	resolved := a.FS.ResolvePath(a.ProjectRoot, arg)
	if a.FS.Exists(resolved) && !a.FS.IsDir(resolved) {
		return resolved, true
	}
	lower := strings.ToLower(arg)
	for _, f := range a.Files {
		rel := strings.ToLower(strings.TrimPrefix(f, a.ProjectRoot+"/"))
		if rel == lower || strings.ToLower(path.Base(f)) == lower || strings.HasSuffix(rel, "/"+lower) {
			return f, true
		}
	}
	return resolved, false
}

// TabEdit implements :tabedit / :tabe / :tabnew — opens an existing file or creates a new buffer tab.
func (a *App) TabEdit(arg string) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		for n := 1; n <= 99; n++ {
			candidate := path.Join(a.ProjectRoot, fmt.Sprintf("untitled_%d.go", n))
			if _, exists := a.Buffers[candidate]; !exists && !a.FS.Exists(candidate) {
				buf := editor.NewBuffer(candidate, "package main\n\nfunc main() {\n\t\n}\n")
				buf.Dirty = true
				a.Buffers[candidate] = buf
				a.OpenTabs = append(a.OpenTabs, candidate)
				a.ActiveFile = candidate
				a.Focus = "editor"
				a.StatusMsg = fmt.Sprintf("Opened new tab %d · %s", len(a.OpenTabs), path.Base(candidate))
				return
			}
		}
		return
	}

	fp, exists := a.ResolveProjectFile(arg)
	if exists {
		a.OpenFile(fp)
		a.StatusMsg = fmt.Sprintf("Tab %d/%d · %s", a.ActiveTabIndex()+1, len(a.OpenTabs), path.Base(fp))
		return
	}
	initial := ""
	if strings.HasSuffix(fp, ".go") {
		initial = "package main\n\n"
	}
	buf := editor.NewBuffer(fp, initial)
	buf.Dirty = true
	a.Buffers[fp] = buf
	a.OpenTabs = append(a.OpenTabs, fp)
	a.ActiveFile = fp
	a.Focus = "editor"
	a.StatusMsg = fmt.Sprintf("New tab %d/%d · %s (use :w to save)", len(a.OpenTabs), len(a.OpenTabs), path.Base(fp))
}

// CloseCurrentTab implements :tabclose / :tabc / :bd / :bclose.
func (a *App) CloseCurrentTab() {
	if len(a.OpenTabs) <= 1 {
		a.StatusMsg = "Only 1 buffer open (use :q to quit)"
		return
	}
	idx := a.ActiveTabIndex()
	closedPath := a.OpenTabs[idx]
	closed := path.Base(closedPath)
	a.OpenTabs = append(a.OpenTabs[:idx], a.OpenTabs[idx+1:]...)
	if idx >= len(a.OpenTabs) {
		idx = len(a.OpenTabs) - 1
	}
	replacement := a.OpenTabs[idx]
	for _, w := range a.allWindows() {
		if w.FilePath == closedPath {
			w.FilePath = replacement
			w.Cursor = editor.Pos{}
			w.ScrollTop = 0
		}
	}
	a.OpenFile(replacement)
	a.StatusMsg = fmt.Sprintf("Closed buffer %s (%d open)", closed, len(a.OpenTabs))
}

// CloseOtherTabs implements :tabonly / :tabo.
func (a *App) CloseOtherTabs() {
	if a.ActiveFile == "" || len(a.OpenTabs) <= 1 {
		a.StatusMsg = "Already on the only open tab"
		return
	}
	closed := len(a.OpenTabs) - 1
	a.OpenTabs = []string{a.ActiveFile}
	a.StatusMsg = fmt.Sprintf("Closed %d other tab(s) · kept %s", closed, path.Base(a.ActiveFile))
}

func (a *App) ActiveBuffer() *editor.Buffer {
	if a.ActiveFile == "" {
		return nil
	}
	return a.ensureTab(a.ActiveFile)
}

func (a *App) openBufferOverrides(exclude string) map[string]string {
	if len(a.Buffers) == 0 {
		return nil
	}
	if exclude != "" && len(a.Buffers) == 1 && a.Buffers[exclude] != nil {
		return nil
	}
	out := make(map[string]string, len(a.Buffers))
	for fp, b := range a.Buffers {
		if fp == exclude || b == nil {
			continue
		}
		out[fp] = b.Content()
	}
	return out
}

func (a *App) analyzeFileDiagnostics(fp, src string, overrides map[string]string) ([]analysis.Diagnostic, []string) {
	diags := analysis.AnalyzeFile(fp, src)
	var missing []string
	if analysis.DetectLang(fp) == analysis.LangGo {
		typeDiags, miss := analysis.AnalyzeGoPackage(a.FS, a.ProjectRoot, fp, src, overrides, false)
		diags = analysis.MergeDiagnostics(diags, typeDiags)
		missing = miss
	}
	if len(a.CompilerDiagnostics) > 0 {
		if comp := a.CompilerDiagnostics[fp]; len(comp) > 0 {
			diags = analysis.MergeDiagnostics(diags, comp)
		}
	}
	return diags, missing
}

func (a *App) scheduleGoTypeWarm(imports []string) {
	if len(imports) == 0 || a.goWarmInFlight {
		return
	}
	seen := make(map[string]bool, len(imports))
	uniq := make([]string, 0, len(imports))
	for _, imp := range imports {
		if imp != "" && !seen[imp] {
			seen[imp] = true
			uniq = append(uniq, imp)
		}
	}
	if len(uniq) == 0 {
		return
	}
	a.goWarmInFlight = true
	go func() {
		analysis.WarmGoImportPaths(uniq)
		a.PostAsync(func() {
			a.goWarmInFlight = false
			if !a.Settings.LiveDiagnostics {
				return
			}
			overrides := a.openBufferOverrides("")
			for _, fp := range a.Files {
				if analysis.DetectLang(fp) != analysis.LangGo {
					continue
				}
				src := a.readCurrentContent(fp)
				diags, _ := a.analyzeFileDiagnostics(fp, src, overrides)
				a.Diagnostics[fp] = diags
			}
			if a.ActiveFile != "" {
				a.reanalyzeActive()
			}
			a.Render()
		})
	}()
}

func (a *App) syncCompilerDiagnosticsFromRun(projectRoot, activeFile string, outLines []string, summary string) {
	lowerSum := strings.ToLower(summary)
	isErr := strings.Contains(lowerSum, "error") || strings.Contains(lowerSum, "failed") || strings.Contains(lowerSum, "exit status")
	if !isErr {
		if len(a.CompilerDiagnostics) > 0 {
			a.CompilerDiagnostics = make(map[string][]analysis.Diagnostic)
			if a.Settings.LiveDiagnostics {
				a.reanalyzeActive()
			}
		}
		return
	}
	parsed := analysis.ParseCompilerOutputDiagnostics(projectRoot, activeFile, outLines)
	if len(parsed) == 0 {
		return
	}
	if a.CompilerDiagnostics == nil {
		a.CompilerDiagnostics = make(map[string][]analysis.Diagnostic)
	}
	for fp, list := range parsed {
		a.CompilerDiagnostics[fp] = list
		if a.Settings.LiveDiagnostics {
			src := a.readCurrentContent(fp)
			diags, _ := a.analyzeFileDiagnostics(fp, src, a.openBufferOverrides(fp))
			a.Diagnostics[fp] = diags
		}
	}
}

func (a *App) scheduleNativeDiagWarm(fp, src string) {
	a.nativeDiagSeq++
	seq := a.nativeDiagSeq
	go func() {
		time.Sleep(45 * time.Millisecond)
		diags := analysis.AnalyzeFile(fp, src)
		syms := analysis.ExtractFileSymbols(fp, src)
		a.PostAsync(func() {
			if a.nativeDiagSeq != seq {
				return
			}
			if a.readCurrentContent(fp) != src {
				return
			}
			if a.Settings.LiveDiagnostics {
				if len(a.CompilerDiagnostics) > 0 {
					if comp := a.CompilerDiagnostics[fp]; len(comp) > 0 {
						diags = analysis.MergeDiagnostics(diags, comp)
					}
				}
				a.Diagnostics[fp] = diags
			}
			if a.Index != nil {
				a.Index.ByFile[fp] = syms
			}
			a.Render()
		})
	}()
}

func (a *App) reanalyzeActive() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	src := buf.Content()
	fp := buf.FilePath
	if a.CompilerDiagnostics != nil {
		delete(a.CompilerDiagnostics, fp)
	}
	lang := analysis.DetectLang(fp)
	isNativeSubproc := lang == analysis.LangC || lang == analysis.LangPython || lang == analysis.LangASM
	if isNativeSubproc {
		needsWarm := false
		if a.Settings.LiveDiagnostics {
			if cachedDiags, ok := analysis.LookupCachedNativeDiagnostics(fp, src); ok {
				a.Diagnostics[fp] = cachedDiags
			} else {
				needsWarm = true
			}
		} else {
			delete(a.Diagnostics, fp)
		}
		a.RunTargets[fp] = analysis.FindRunTargets(fp, src)
		if a.Index != nil {
			syms, ok := analysis.LookupCachedFileSymbols(fp, src)
			a.Index.ByFile[fp] = syms
			if !ok {
				needsWarm = true
			}
		}
		if needsWarm {
			a.scheduleNativeDiagWarm(fp, src)
		}
		a.refreshGitSigns(fp)
		return
	}
	if a.Settings.LiveDiagnostics {
		diags, missing := a.analyzeFileDiagnostics(fp, src, a.openBufferOverrides(fp))
		a.Diagnostics[fp] = diags
		a.scheduleGoTypeWarm(missing)
	} else {
		delete(a.Diagnostics, fp)
	}
	a.RunTargets[fp] = analysis.FindRunTargets(fp, src)
	if a.Index != nil {
		a.Index.ByFile[fp] = analysis.ExtractFileSymbols(fp, src)
	}
	a.refreshGitSigns(fp)
}

// Resize updates terminal dimensions and re-renders if in IDE mode.
func (a *App) Resize(cols, rows int) {
	if cols < 40 {
		cols = 40
	}
	if rows < 16 {
		rows = 16
	}
	a.Cols = cols
	a.Rows = rows
	a.prevCanvasValid = false
	if a.InIDE {
		a.write("\x1b[2J\x1b[H")
		a.Render()
	}
}

// HandlePaste inserts pasted clipboard text into the active overlay, terminal, editor, or shell in a single undo step.
func (a *App) HandlePaste(text string) {
	if text == "" {
		return
	}
	if !a.InIDE {
		clean := strings.ReplaceAll(text, "\r", "")
		clean = strings.ReplaceAll(clean, "\n", " ")
		a.ShellLine += clean
		a.write(clean)
		return
	}
	cleanSingleLine := func(s string) string {
		s = strings.ReplaceAll(s, "\r\n", " ")
		s = strings.ReplaceAll(s, "\r", " ")
		s = strings.ReplaceAll(s, "\n", " ")
		return s
	}
	switch a.Overlay {
	case OverlayGotoFile, OverlayGotoSymbol, OverlayGotoLine, OverlayFind, OverlayRefs, OverlayExCmd, OverlayBuffers, OverlayRename, OverlaySearchEverywhere, OverlayDebugEval, OverlayTodosBookmarks, OverlayRecentLocations:
		a.OverlayQuery += cleanSingleLine(text)
		a.OverlayIdx = 0
		if a.Overlay == OverlayFind {
			a.FindQuery = a.OverlayQuery
		}
		a.Render()
		return
	}
	if a.Focus == "bottom" && a.BottomTab == "terminal" {
		a.TermLine += cleanSingleLine(text)
		a.Render()
		return
	}
	if a.isDebugMode() {
		a.StatusMsg = "DEBUG mode is read-only (press x to stop debugging)"
		a.Render()
		return
	}
	if buf := a.ActiveBuffer(); buf != nil {
		normalized := strings.ReplaceAll(text, "\r\n", "\n")
		normalized = strings.ReplaceAll(normalized, "\r", "\n")
		buf.BreakUndoGroup()
		buf.InsertText(normalized)
		buf.BreakUndoGroup()
		buf.EnsureVisible(maxInt(1, a.Layout.EditorRect.H-2))
		a.syncActiveWindowFromBuffer()
		a.reanalyzeActive()
		a.StatusMsg = fmt.Sprintf("Pasted %d chars", len(normalized))
		a.Render()
	}
}

// HandleKey processes raw keyboard input (ANSI sequences, bracketed paste, or printable UTF-8) for Shell or CharmIDE TUI.
func (a *App) HandleKey(raw string) {
	if raw == "" {
		return
	}
	if strings.HasPrefix(raw, "\x1b[200~") && strings.HasSuffix(raw, "\x1b[201~") {
		a.HandlePaste(raw[6 : len(raw)-6])
		return
	}
	if !a.InIDE {
		a.handleShellKey(raw)
		return
	}
	a.handleIDEKey(raw)
	if a.InIDE {
		a.Render()
	}
}

func (a *App) handleIDEKey(raw string) {
	// 1. Vimperator Jump Hints Overlay intercepts digits (1..N editor lines), letters (code/UI/lenses), Enter/Space, and Esc
	if a.Overlay == OverlayVimperator {
		if raw == "\x1b" {
			a.Overlay = OverlayNone
			a.VimpPrefix = ""
			return
		}
		if raw == "\x7f" || raw == "\b" {
			if len(a.VimpPrefix) > 0 {
				a.VimpPrefix = a.VimpPrefix[:len(a.VimpPrefix)-1]
			}
			return
		}
		if raw == "\r" || raw == "\n" || raw == " " {
			if a.VimpPrefix != "" {
				_, exact := vimperator.FilterByPrefix(a.VimpTargets, a.VimpPrefix)
				if exact != nil {
					a.Overlay = OverlayNone
					a.VimpPrefix = ""
					a.executeVimperatorTarget(*exact)
					return
				}
			}
			return
		}
		// Numeric digits -> 1-based editor line hints (1, 2, 3, ...)
		if len(raw) == 1 && raw[0] >= '0' && raw[0] <= '9' {
			// Do not mix digits into an alphabetic prefix, and line numbers always start at 1
			if a.VimpPrefix == "" && raw[0] == '0' {
				return
			}
			if a.VimpPrefix != "" && (a.VimpPrefix[0] < '0' || a.VimpPrefix[0] > '9') {
				return
			}
			a.VimpPrefix += raw
			matches, exact := vimperator.FilterByPrefix(a.VimpTargets, a.VimpPrefix)
			if exact != nil && len(matches) == 1 {
				a.Overlay = OverlayNone
				a.VimpPrefix = ""
				a.executeVimperatorTarget(*exact)
				return
			}
			if len(matches) == 0 {
				a.Overlay = OverlayNone
				a.VimpPrefix = ""
				a.StatusMsg = "No matching line hint"
				return
			}
			if exact != nil {
				a.StatusMsg = fmt.Sprintf("HINTS [LINE %s] — Enter/Space jump now, or type next digit (%d matches · Esc cancel)", a.VimpPrefix, len(matches))
			}
			return
		}
		// Alphabetic keys -> code tokens, lenses, and visible UI elements
		if len(raw) == 1 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) {
			if a.VimpPrefix != "" && a.VimpPrefix[0] >= '0' && a.VimpPrefix[0] <= '9' {
				return
			}
			a.VimpPrefix += strings.ToLower(raw)
			matches, exact := vimperator.FilterByPrefix(a.VimpTargets, a.VimpPrefix)
			if exact != nil && len(matches) == 1 {
				a.Overlay = OverlayNone
				a.VimpPrefix = ""
				a.executeVimperatorTarget(*exact)
				return
			}
			if len(matches) == 0 {
				a.Overlay = OverlayNone
				a.VimpPrefix = ""
				a.StatusMsg = "No matching jump hint"
			}
		}
		return
	}

	// 2. Plain Non-Modifier Hardware & Long-Press Keys (ZERO F1-F12, Ctrl, Alt, or Meta shortcuts!)
	switch raw {
	case "\x1b[999~": // Long-press 'a' -> Autocomplete (phone-friendly, zero modifiers)
		if !a.isDebugMode() && a.Overlay == OverlayNone && a.Focus == "editor" {
			a.TriggerAutocomplete()
		}
		return
	case "\x1b[5~": // PageUp -> Scroll up 1 full page in whichever panel has focus
		if a.Overlay == OverlayNone {
			a.scrollFocusedPanel(-1)
		}
		return
	case "\x1b[6~": // PageDown -> Scroll down 1 full page in whichever panel has focus
		if a.Overlay == OverlayNone {
			a.scrollFocusedPanel(1)
		}
		return
	}

	// 3. Handle Active Overlays (Command Menu :, Goto File/Symbol, Find, Autocomplete, Hover, Regs)
	if a.Overlay != OverlayNone {
		a.handleOverlayKey(raw)
		return
	}

	// 3.5. Persistent WINDOW Mode (focus, move, resize, split, float, close across all panes including Terminal)
	if a.isWindowMode() {
		a.handleWindowModeKey(raw)
		return
	}

	// 4. Embedded Terminal Focus (Esc returns to Editor Normal mode)
	if a.Focus == "bottom" && a.BottomTab == "terminal" {
		a.handleEmbeddedTermKey(raw)
		return
	}

	// 5. Sidebar Focus (Docked Git Panel, Explorer File Tree & Symbol Outline)
	if a.Focus == "git" {
		a.handleGitPanelKey(raw)
		return
	}
	if a.Focus == "explorer" || a.Focus == "outline" {
		a.handleSidebarKey(raw)
		return
	}

	// 6. Non-terminal Bottom Panel & Tiled Tasks Pane Focus
	if a.Focus == "tasks" {
		a.handleTasksPanelKey(raw)
		return
	}
	if a.Focus == "bottom" {
		a.handleBottomPanelKey(raw)
		return
	}

	// 6.5. Empty Workspace (when every window has been closed)
	if a.Focus == "empty" || (a.WM != nil && a.WMInitialized && len(a.WM.Leaves()) == 0) {
		a.handleEmptyWorkspaceKey(raw)
		return
	}

	// 7. Pure Modal Editor Key Handling
	a.handleEditorKey(raw)
}

func (a *App) handleEmptyWorkspaceKey(raw string) {
	if a.HelixLeader == "space" {
		a.HelixLeader = ""
		a.dispatchSpaceLeader(raw)
		return
	}
	switch raw {
	case " ":
		a.HelixLeader = "space"
	case ":":
		a.OpenCommandMenu()
	case "f", "F":
		a.ActivateVimperator()
	case "1", "e":
		a.OpenEditorWindow(a.ActiveFile)
		a.StatusMsg = "Opened Editor window"
	case "2", "p":
		a.FocusPanel("explorer")
	case "3", "t":
		a.FocusPanel("terminal")
	case "4", "j":
		a.OpenBgTasks()
	case "r", "\r", "\n":
		a.resetWMTree(a.ActiveFile)
		a.StatusMsg = "Reset workspace layout"
	}
}

func (a *App) handleOverlayKey(raw string) {
	if raw == "\x1b" {
		if a.Overlay == OverlaySettings && a.SettingsFiltering {
			a.SettingsFiltering = false
			return
		}
		if a.Overlay == OverlayDocScanProgress && a.DocScan.Active {
			a.SendDocScanToBackground()
			return
		}
		a.Overlay = OverlayNone
		return
	}
	switch a.Overlay {
	case OverlaySettings:
		a.handleSettingsKey(raw)
		return

	case OverlayBgTasks:
		a.handleBgTasksKey(raw)
		return

	case OverlayCodeActions:
		a.handleCodeActionsKey(raw)
		return

	case OverlayRename:
		a.handleRenameKey(raw)
		return

	case OverlayCallHierarchy:
		a.handleCallHierarchyKey(raw)
		return

	case OverlayImplementations:
		a.handleImplementationsKey(raw)
		return

	case OverlayLocalHistory:
		a.handleLocalHistoryKey(raw)
		return

	case OverlayDebugEval:
		a.handleDebugEvalKey(raw)
		return

	case OverlayTodosBookmarks:
		a.handleTodosBookmarksKey(raw)
		return

	case OverlayRecentLocations:
		a.handleRecentLocationsKey(raw)
		return

	case OverlayDocScanPrompt:
		a.handleDocScanPromptKey(raw)
		return

	case OverlayDocScanProgress:
		a.handleDocScanProgressKey(raw)
		return

	case OverlayHover:
		// Any key dismisses hover card
		a.Overlay = OverlayNone
		return

	case OverlayComplete:
		switch raw {
		case "\x1b[A":
			if a.OverlayIdx > 0 {
				a.OverlayIdx--
			}
		case "\x1b[B":
			if a.OverlayIdx < len(a.Completions)-1 {
				a.OverlayIdx++
			}
		case "\r", "\n", "\t":
			if a.OverlayIdx >= 0 && a.OverlayIdx < len(a.Completions) {
				a.acceptCompletion(a.Completions[a.OverlayIdx])
			}
			a.Overlay = OverlayNone
		default:
			a.Overlay = OverlayNone
			a.handleEditorKey(raw)
		}
		return

	case OverlayFind:
		switch raw {
		case "\r", "\n":
			if a.OverlayQuery != "" {
				a.FindQuery = a.OverlayQuery
			}
			a.Overlay = OverlayNone
			if a.FindQuery != "" {
				a.JumpFindMatch(0)
			}
		case "\x7f", "\b":
			if len(a.OverlayQuery) > 0 {
				a.OverlayQuery = a.OverlayQuery[:len(a.OverlayQuery)-1]
			}
		default:
			if len(raw) == 1 && raw[0] >= 32 {
				a.OverlayQuery += raw
			}
		}
		return

	case OverlayGotoLine:
		switch raw {
		case "\r", "\n":
			if ln, err := strconv.Atoi(strings.TrimSpace(a.OverlayQuery)); err == nil && ln > 0 {
				if buf := a.ActiveBuffer(); buf != nil {
					buf.Cursor = editor.Pos{Line: ln - 1, Col: 0}
					buf.Clamp()
					buf.EnsureVisible(a.editorViewportHeight())
				}
			}
			a.Overlay = OverlayNone
		case "\x7f", "\b":
			if len(a.OverlayQuery) > 0 {
				a.OverlayQuery = a.OverlayQuery[:len(a.OverlayQuery)-1]
			}
		default:
			if len(raw) == 1 && raw[0] >= '0' && raw[0] <= '9' {
				a.OverlayQuery += raw
			}
		}
		return

	case OverlayRegs:
		// Esc, Enter, or q dismisses registers viewer
		if raw == "\r" || raw == "\n" || raw == "q" || raw == "\x1b" {
			a.Overlay = OverlayNone
		}
		return

	case OverlayExCmd:
		items := a.filteredExCommands()
		switch raw {
		case "\x1b[A": // Up
			if a.OverlayIdx > 0 {
				a.OverlayIdx--
			}
		case "\x1b[B": // Down
			if a.OverlayIdx < len(items)-1 {
				a.OverlayIdx++
			}
		case "\t": // Tab autocompletes selected command or file path
			if a.OverlayIdx >= 0 && a.OverlayIdx < len(items) && items[a.OverlayIdx].InsertText != "" {
				a.OverlayQuery = items[a.OverlayIdx].InsertText
				a.OverlayIdx = 0
			}
		case "\r", "\n":
			q := strings.TrimSpace(a.OverlayQuery)
			if q == "" && a.OverlayIdx >= 0 && a.OverlayIdx < len(items) {
				sel := items[a.OverlayIdx]
				if strings.HasSuffix(sel.InsertText, "/") || strings.HasSuffix(sel.InsertText, " ") {
					a.OverlayQuery = sel.InsertText
					return
				}
				q = sel.InsertText
			} else if q != "" && a.OverlayIdx >= 0 && a.OverlayIdx < len(items) {
				sel := items[a.OverlayIdx]
				// If user navigated with arrows, is completing a file arg, or typed a prefix of the top-ranked command (e.g. `:ze` -> `zen`), use selected item
				isFileArg := strings.HasPrefix(sel.InsertText, "tabedit ") || strings.HasPrefix(sel.InsertText, "tabe ") || strings.HasPrefix(sel.InsertText, "tabnew ") || strings.HasPrefix(sel.InsertText, "e ")
				isPrefixCmd := a.OverlayIdx == 0 && sel.Category != "Line" && !strings.Contains(q, " ") &&
					sel.InsertText != "" && !strings.HasSuffix(sel.InsertText, " ") && !strings.HasSuffix(sel.InsertText, "/") &&
					strings.HasPrefix(strings.ToLower(sel.InsertText), strings.ToLower(q))
				if a.OverlayIdx > 0 || (isFileArg && sel.Category == "File") || isPrefixCmd {
					if sel.InsertText != "" {
						if strings.HasSuffix(sel.InsertText, "/") || strings.HasSuffix(sel.InsertText, " ") {
							a.OverlayQuery = sel.InsertText
							return
						}
						q = sel.InsertText
					}
				}
			}
			a.Overlay = OverlayNone
			if q != "" {
				a.executeExCommand(q)
			}
		case "\x7f", "\b":
			if len(a.OverlayQuery) > 0 {
				a.OverlayQuery = a.OverlayQuery[:len(a.OverlayQuery)-1]
				a.OverlayIdx = 0
			} else {
				a.Overlay = OverlayNone
			}
		default:
			if len(raw) == 1 && raw[0] >= 32 {
				a.OverlayQuery += raw
				a.OverlayIdx = 0
			}
		}
		return

	case OverlayGotoFile, OverlayGotoSymbol, OverlayRefs, OverlayBuffers, OverlaySearchEverywhere:
		var filtered []PaletteItem
		if a.Overlay == OverlaySearchEverywhere {
			filtered = a.filteredSearchEverywhereItems()
		} else {
			filtered = a.filteredPaletteItems()
		}
		switch raw {
		case "\x1b[A":
			if a.OverlayIdx > 0 {
				a.OverlayIdx--
			}
		case "\x1b[B":
			if a.OverlayIdx < len(filtered)-1 {
				a.OverlayIdx++
			}
		case "\r", "\n":
			wasSearchEverywhere := a.Overlay == OverlaySearchEverywhere
			if a.OverlayIdx >= 0 && a.OverlayIdx < len(filtered) {
				chosen := filtered[a.OverlayIdx]
				a.Overlay = OverlayNone
				if wasSearchEverywhere || strings.HasPrefix(chosen.ID, "cmd:") || strings.HasPrefix(chosen.ID, "setting:") || strings.HasPrefix(chosen.ID, "bm:") || strings.HasPrefix(chosen.ID, "todo:") {
					a.executeSearchEverywhereItem(chosen)
				} else {
					a.executePaletteItem(chosen)
				}
			} else {
				a.Overlay = OverlayNone
			}
		case "\x7f", "\b":
			if len(a.OverlayQuery) > 0 {
				_, sz := utf8.DecodeLastRuneInString(a.OverlayQuery)
				if sz <= 0 {
					sz = 1
				}
				a.OverlayQuery = a.OverlayQuery[:len(a.OverlayQuery)-sz]
				a.OverlayIdx = 0
			}
		default:
			if !strings.HasPrefix(raw, "\x1b") {
				if r, _ := utf8.DecodeRuneInString(raw); r >= 32 && r != 127 && r != utf8.RuneError {
					a.OverlayQuery += raw
					a.OverlayIdx = 0
				}
			}
		}
	}
}

func (a *App) handleEditorKey(raw string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}

	// Pure Modal Engine (NORMAL / INSERT / VISUAL / V-LINE / DEBUG)
	if a.Vim == nil {
		a.Vim = editor.NewVimState()
	}
	if a.Vim.Mode == editor.VimDebug {
		a.handleDebugModeKey(buf, raw)
		return
	}
	if a.Vim.Mode != editor.VimInsert {
		a.handleVimNormalOrVisual(buf, raw)
		a.VimMode = a.Vim.Mode
		a.ensureBufVisible(buf)
		a.syncActiveWindowFromBuffer()
		return
	}

	// Escape leaves INSERT back to NORMAL
	if raw == "\x1b" {
		buf.BreakUndoGroup()
		a.Vim.ClearPending()
		a.Vim.Mode = editor.VimNormal
		a.VimMode = editor.VimNormal
		if buf.Cursor.Col > 0 && buf.Cursor.Line >= 0 && buf.Cursor.Line < len(buf.Lines) {
			buf.Cursor.Col = editor.StepColLeft(buf.Lines[buf.Cursor.Line], buf.Cursor.Col, 1)
			buf.Clamp()
		}
		a.StatusMsg = "NORMAL"
		return
	}

	// INSERT mode typing & arrow movement
	switch raw {
	case "\x1b[A":
		buf.MoveCursor(-1, 0, false)
	case "\x1b[B":
		buf.MoveCursor(1, 0, false)
	case "\x1b[C":
		buf.MoveCursor(0, 1, false)
	case "\x1b[D":
		buf.MoveCursor(0, -1, false)
	case "\x1b[H":
		buf.MoveCursor(0, -buf.Cursor.Col, false)
	case "\x1b[F":
		buf.MoveCursor(0, len(buf.Lines[buf.Cursor.Line])-buf.Cursor.Col, false)
	case "\r", "\n":
		buf.InsertNewline()
		a.reanalyzeActive()
	case "\x7f", "\b":
		buf.Backspace()
		a.reanalyzeActive()
	case "\x1b[3~":
		buf.DeleteForward()
		a.reanalyzeActive()
	case "\t":
		if a.tryPostfixOnTab(buf) {
			return
		}
		if a.Settings.ExpandTabs {
			buf.InsertText(strings.Repeat(" ", a.Settings.TabWidth))
		} else {
			buf.InsertText("\t")
		}
		a.reanalyzeActive()
	default:
		if !strings.HasPrefix(raw, "\x1b") {
			if r, _ := utf8.DecodeRuneInString(raw); r >= 32 && r != 127 && r != utf8.RuneError {
				buf.InsertChar(raw)
				a.reanalyzeActive()
			}
		}
	}
	a.ensureBufVisible(buf)
}

func (a *App) handleVimNormalOrVisual(buf *editor.Buffer, raw string) {
	if a.Vim == nil {
		a.Vim = editor.NewVimState()
	}

	// Leader hint dispatch (`Space` and `g`, including `gt`, `[N]gt`, `gT`, `[N]gT`, `[N]gg`, `dgg`, `ygg`, `cgg`, `gc`, `gf`, `gi`, `gb`)
	if a.HelixLeader != "" {
		leader := a.HelixLeader
		a.HelixLeader = ""
		if raw == "\x1b" {
			a.Vim.ClearPending()
			return
		}
		if leader == "space" {
			a.dispatchSpaceLeader(raw)
			return
		}
		if leader == "g" {
			switch raw {
			case "n": // Helix Next Buffer in active window (`gn`)
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.NextTab(cnt, false)
			case "p": // Helix Previous Buffer in active window (`gp`)
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.PrevTab(cnt)
			case "j": // Page Down (`gj` or `[N]gj`) without Ctrl!
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.PageScroll(cnt, false)
			case "k": // Page Up (`gk` or `[N]gk`) without Ctrl!
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.PageScroll(-cnt, false)
			case "t": // Next tab (`gt`) or jump directly to 1-based tab N (`2gt`, `3gt`)!
				cnt := a.Vim.EffectiveCount()
				explicit := a.Vim.HasExplicitCount()
				a.Vim.ClearPending()
				a.NextTab(cnt, explicit)
			case "T": // Previous tab (`gT` or `[N]gT`)
				cnt := a.Vim.EffectiveCount()
				a.Vim.ClearPending()
				a.PrevTab(cnt)
			case "g":
				target := 0
				if a.Vim.HasExplicitCount() {
					target = a.Vim.EffectiveCount() - 1
				}
				act := a.Vim.ApplyLineJump(buf, target)
				a.applyVimAction(buf, act)
			case "e":
				act := a.Vim.ApplyLineJump(buf, len(buf.Lines)-1)
				a.applyVimAction(buf, act)
			case "d":
				a.Vim.ClearPending()
				a.GotoDefinition()
			case "r":
				a.Vim.ClearPending()
				a.OpenFindReferences()
			case "b":
				a.Vim.ClearPending()
				a.NavigateBack()
			case "c":
				a.Vim.ClearPending()
				buf.ToggleComment()
				a.reanalyzeActive()
				a.StatusMsg = "Toggled // comment"
			case "f":
				a.Vim.ClearPending()
				a.RunGofmt()
			case "i":
				a.Vim.ClearPending()
				a.RunGoImports()
			case "I":
				a.Vim.ClearPending()
				a.OpenImplementations("")
			case "h":
				a.Vim.ClearPending()
				a.OpenCallHierarchy("")
			case "H":
				a.Vim.ClearPending()
				buf.Cursor.Col = 0
				buf.Clamp()
			case "l":
				a.Vim.ClearPending()
				buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
				buf.Clamp()
			default:
				a.Vim.ClearPending()
			}
			return
		}
		return
	}

	// JetBrains Structural AST Extend / Shrink Selection in Visual Mode (+ / = to extend, - to shrink)
	if (a.Vim.Mode == editor.VimVisual || a.Vim.Mode == editor.VimVisualLine) && a.Vim.PendingOp == 0 && a.Vim.PendingTextObj == 0 && a.Vim.PendingChar == 0 {
		if raw == "+" || raw == "=" {
			a.ExtendSelection()
			return
		}
		if raw == "-" {
			a.ShrinkSelection()
			return
		}
	}

	act := editor.ProcessVimKey(buf, a.Vim, raw)
	a.applyVimAction(buf, act)
}

func (a *App) applyVimAction(buf *editor.Buffer, act editor.VimAction) {
	a.VimMode = a.Vim.Mode
	if act.Modified {
		a.reanalyzeActive()
	}
	if act.CopiedText != "" {
		a.Clipboard = act.CopiedText
		a.Registers['"'] = act.CopiedText
		a.Registers['+'] = act.CopiedText
		if a.CB.CopyClip != nil {
			a.CB.CopyClip(act.CopiedText)
		}
	}
	if act.Status != "" {
		a.StatusMsg = act.Status
	}

	switch act.Special {
	case "helix-space":
		a.HelixLeader = "space"
	case "helix-g":
		a.HelixLeader = "g"
	case "vimperator":
		a.ActivateVimperator()
	case "prev-decl":
		a.JumpRelativeDeclaration(-1)
	case "next-decl":
		a.JumpRelativeDeclaration(1)
	case "hover-doc":
		a.ShowHoverDocs()
	case "code-actions":
		a.OpenCodeActions()
	case "ex-cmdline":
		a.OpenCommandMenu()
	case "show-regs":
		a.Overlay = OverlayRegs
	case "search-fwd":
		a.SearchForward = true
		a.Overlay = OverlayFind
		a.OverlayQuery = ""
	case "search-bwd":
		a.SearchForward = false
		a.Overlay = OverlayFind
		a.OverlayQuery = ""
	case "search-word-fwd", "search-word-bwd":
		word := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		if word != "" {
			a.FindQuery = word
			a.SearchForward = act.Special == "search-word-fwd"
			if a.SearchForward {
				a.JumpFindMatch(1)
			} else {
				a.JumpFindMatch(-1)
			}
		}
	case "find-next":
		if a.SearchForward {
			a.JumpFindMatch(1)
		} else {
			a.JumpFindMatch(-1)
		}
	case "find-prev":
		if a.SearchForward {
			a.JumpFindMatch(-1)
		} else {
			a.JumpFindMatch(1)
		}
	case "toggle-bookmark":
		a.ToggleBookmark("")
	case "extend-selection":
		a.ExtendSelection()
	case "shrink-selection":
		a.ShrinkSelection()
	default:
		if strings.HasPrefix(act.Special, "page-down:") {
			n, _ := strconv.Atoi(strings.TrimPrefix(act.Special, "page-down:"))
			if n < 1 {
				n = 1
			}
			a.PageScroll(n, false)
		} else if strings.HasPrefix(act.Special, "page-up:") {
			n, _ := strconv.Atoi(strings.TrimPrefix(act.Special, "page-up:"))
			if n < 1 {
				n = 1
			}
			a.PageScroll(-n, false)
		} else if strings.HasPrefix(act.Special, "half-page-down:") {
			n, _ := strconv.Atoi(strings.TrimPrefix(act.Special, "half-page-down:"))
			if n < 1 {
				n = 1
			}
			a.PageScroll(n, true)
		} else if strings.HasPrefix(act.Special, "half-page-up:") {
			n, _ := strconv.Atoi(strings.TrimPrefix(act.Special, "half-page-up:"))
			if n < 1 {
				n = 1
			}
			a.PageScroll(-n, true)
		}
	}
}

// PageScroll scrolls the active editor by full or half pages (used by gj, gk, PageUp, PageDown).
func (a *App) PageScroll(pages int, halfPage bool) {
	buf := a.ActiveBuffer()
	if buf == nil || len(buf.Lines) == 0 || pages == 0 {
		return
	}
	visH := a.editorViewportHeight()
	if visH < 4 {
		visH = 4
	}
	step := maxInt(1, visH-2)
	if halfPage {
		step = maxInt(1, visH/2)
	}
	delta := pages * step
	buf.Cursor.Line = clampInt(buf.Cursor.Line+delta, 0, len(buf.Lines)-1)
	buf.Cursor.Col = buf.FirstNonBlank(buf.Cursor.Line)
	maxScroll := maxInt(0, len(buf.Lines)-visH)
	buf.ScrollTop = clampInt(buf.ScrollTop+delta, 0, maxScroll)
	buf.Clamp()
	buf.EnsureVisible(visH)

	// Keep Visual / Visual-Line selection anchor synced when paging
	if a.Vim != nil && (a.Vim.Mode == editor.VimVisual || a.Vim.Mode == editor.VimVisualLine) && buf.Anchor != nil {
		if a.Vim.Mode == editor.VimVisualLine {
			buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
		}
	}
	dir := "Page Down"
	if delta < 0 {
		dir = "Page Up"
	}
	a.StatusMsg = fmt.Sprintf("%s -> Line %d/%d", dir, buf.Cursor.Line+1, len(buf.Lines))
}

// OpenCommandMenu opens the unified `:` Command Menu.
func (a *App) OpenCommandMenu() {
	a.Overlay = OverlayExCmd
	a.OverlayQuery = ""
	a.OverlayIdx = 0
}

func (a *App) filteredExCommands() []editor.ExCommandItem {
	rawQ := a.OverlayQuery
	lowerQ := strings.ToLower(strings.TrimSpace(rawQ))
	buf := a.ActiveBuffer()

	// Live preview for numeric line jumps (:11, :123, :0), EOF (:$), and relative jumps (:+5, :-5)
	if lowerQ == "$" {
		total := 1
		preview := ""
		if buf != nil && len(buf.Lines) > 0 {
			total = len(buf.Lines)
			preview = strings.TrimSpace(buf.Lines[total-1])
			if len(preview) > 30 {
				preview = preview[:27] + "..."
			}
		}
		return []editor.ExCommandItem{{
			Cmd:         "$",
			InsertText:  "$",
			Description: fmt.Sprintf("Go to last line (%d)  %s", total, preview),
			Category:    "Line",
		}}
	}
	if len(lowerQ) >= 2 && (lowerQ[0] == '+' || lowerQ[0] == '-') {
		if delta, err := strconv.Atoi(lowerQ); err == nil {
			target := 1
			total := 1
			preview := ""
			if buf != nil && len(buf.Lines) > 0 {
				total = len(buf.Lines)
				target = clampInt(buf.Cursor.Line+1+delta, 1, total)
				preview = strings.TrimSpace(buf.Lines[target-1])
				if len(preview) > 28 {
					preview = preview[:25] + "..."
				}
			}
			return []editor.ExCommandItem{{
				Cmd:         lowerQ,
				InsertText:  lowerQ,
				Description: fmt.Sprintf("Go to line %d / %d  %s", target, total, preview),
				Category:    "Line",
			}}
		}
	}
	if lowerQ != "" {
		if ln, err := strconv.Atoi(lowerQ); err == nil && ln >= 0 {
			target := ln
			if target < 1 {
				target = 1
			}
			desc := fmt.Sprintf("Go to line %d", target)
			if buf != nil && len(buf.Lines) > 0 {
				total := len(buf.Lines)
				clamped := clampInt(target, 1, total)
				preview := strings.TrimSpace(buf.Lines[clamped-1])
				if len(preview) > 28 {
					preview = preview[:25] + "..."
				}
				if target > total {
					desc = fmt.Sprintf("Go to line %d (EOF %d)  %s", clamped, total, preview)
				} else {
					desc = fmt.Sprintf("Go to line %d / %d  %s", clamped, total, preview)
				}
			}
			return []editor.ExCommandItem{{
				Cmd:         lowerQ,
				InsertText:  lowerQ,
				Description: desc,
				Category:    "Line",
			}}
		}
	}

	// Dynamic file completion when typing `:tabedit `, `:tabe `, `:tabnew `, `:e `, `:vsplit `, `:vs `, `:hsplit `, `:hs `, `:sp `
	for _, pref := range []string{"tabedit ", "tabe ", "tabnew ", "e ", "edit ", "vsplit ", "vs ", "hsplit ", "hs ", "sp "} {
		if strings.HasPrefix(strings.ToLower(rawQ), pref) {
			cmdHead := strings.TrimSpace(rawQ[:len(pref)])
			filePart := strings.TrimSpace(rawQ[len(pref):])
			type scoredFile struct {
				item  editor.ExCommandItem
				score int
			}
			var scored []scoredFile
			for _, fp := range a.Files {
				rel := strings.TrimPrefix(fp, a.ProjectRoot+"/")
				if filePart == "" {
					scored = append(scored, scoredFile{
						item: editor.ExCommandItem{
							Cmd:         cmdHead + " " + rel,
							InsertText:  cmdHead + " " + rel,
							Description: "Open " + path.Base(fp),
							Category:    "File",
						},
					})
					continue
				}
				if res := fuzzy.MatchPath(filePart, rel); res.Matched {
					scored = append(scored, scoredFile{
						item: editor.ExCommandItem{
							Cmd:         cmdHead + " " + rel,
							InsertText:  cmdHead + " " + rel,
							Description: "Open " + path.Base(fp),
							Category:    "File",
						},
						score: res.Score,
					})
				}
			}
			if filePart != "" {
				sort.SliceStable(scored, func(i, j int) bool {
					return scored[i].score > scored[j].score
				})
			}
			fileItems := make([]editor.ExCommandItem, len(scored))
			for i, s := range scored {
				fileItems[i] = s.item
			}
			return fileItems
		}
	}

	all := editor.DefaultExCommands()
	if lowerQ == "" {
		return all
	}
	type scoredCmd struct {
		item  editor.ExCommandItem
		score int
	}
	var scored []scoredCmd
	for _, it := range all {
		if res := fuzzy.ScoreFields(rawQ, it.Cmd, it.Description, it.Category); res.Matched {
			scored = append(scored, scoredCmd{item: it, score: res.Score})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	out := make([]editor.ExCommandItem, len(scored))
	for i, s := range scored {
		out[i] = s.item
	}
	return out
}

func (a *App) executeExCommand(rawCmd string) {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return
	}
	buf := a.ActiveBuffer()

	// Line jump helper (:11, :123, :0, :$, :+5, :-5)
	jumpToLine := func(target1Based int, label string) {
		if buf == nil || len(buf.Lines) == 0 {
			return
		}
		a.JumpBackStack = append(a.JumpBackStack, struct {
			File string
			Line int
		}{buf.FilePath, buf.Cursor.Line + 1})
		target := clampInt(target1Based-1, 0, len(buf.Lines)-1)
		buf.Cursor = editor.Pos{Line: target, Col: buf.FirstNonBlank(target)}
		buf.Clamp()
		buf.EnsureVisible(a.editorViewportHeight())
		a.StatusMsg = fmt.Sprintf(":%s -> Line %d/%d", label, target+1, len(buf.Lines))
	}

	if cmd == "$" {
		if buf != nil {
			jumpToLine(len(buf.Lines), "$")
		}
		return
	}
	if len(cmd) >= 2 && (cmd[0] == '+' || cmd[0] == '-') {
		if delta, err := strconv.Atoi(cmd); err == nil {
			if buf != nil {
				jumpToLine(buf.Cursor.Line+1+delta, cmd)
			}
			return
		}
	}
	if ln, err := strconv.Atoi(cmd); err == nil && ln >= 0 {
		if ln == 0 {
			ln = 1
		}
		jumpToLine(ln, cmd)
		return
	}

	// Substitute commands: :%s/old/new/g or :s/old/new/g
	if strings.HasPrefix(cmd, "%s/") || strings.HasPrefix(cmd, "s/") {
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode before replacing"
			return
		}
		if buf == nil {
			return
		}
		allLines := strings.HasPrefix(cmd, "%s/")
		rest := strings.TrimPrefix(strings.TrimPrefix(cmd, "%s/"), "s/")
		parts := strings.Split(rest, "/")
		if len(parts) < 2 || parts[0] == "" {
			a.StatusMsg = "Usage: :%s/old/new/g or :s/old/new/g"
			return
		}
		oldStr, newStr := parts[0], parts[1]
		globalFlag := len(parts) >= 3 && strings.Contains(parts[2], "g")
		buf.PushUndo()
		replaced := 0
		startL, endL := buf.Cursor.Line, buf.Cursor.Line
		if allLines {
			startL, endL = 0, len(buf.Lines)-1
		}
		for i := startL; i <= endL; i++ {
			if globalFlag {
				c := strings.Count(buf.Lines[i], oldStr)
				if c > 0 {
					buf.Lines[i] = strings.ReplaceAll(buf.Lines[i], oldStr, newStr)
					replaced += c
				}
			} else if strings.Contains(buf.Lines[i], oldStr) {
				buf.Lines[i] = strings.Replace(buf.Lines[i], oldStr, newStr, 1)
				replaced++
			}
		}
		if replaced > 0 {
			buf.Dirty = true
			buf.Clamp()
			a.reanalyzeActive()
			a.StatusMsg = fmt.Sprintf("Replaced %d occurrence(s) of %q -> %q", replaced, oldStr, newStr)
		} else {
			a.StatusMsg = fmt.Sprintf("Pattern not found: %s", oldStr)
		}
		return
	}

	if strings.HasPrefix(cmd, "!") {
		shellCmd := strings.TrimSpace(strings.TrimPrefix(cmd, "!"))
		if shellCmd == "" {
			a.StatusMsg = "Usage: :!<command>"
			return
		}
		a.SaveActiveFile()
		projectRoot := a.ProjectRoot
		a.BottomVisible = true
		a.BottomTab = "output"
		a.OutputLines = []string{"▶ Shell: " + shellCmd, "  Running in background…"}
		a.startBgJob("shell", shellCmd, "output", func(ctx context.Context) func() {
			outLines, summary := debugger.RunShellCommandContext(ctx, projectRoot, shellCmd)
			return func() {
				a.OutputLines = append([]string{"▶ Shell: " + shellCmd}, outLines...)
				a.OutputLines = append(a.OutputLines, summary)
				a.BottomVisible = true
				a.BottomTab = "output"
				a.StatusMsg = summary
			}
		})
		return
	}

	fields := strings.Fields(cmd)
	head := fields[0]
	arg := ""
	if len(fields) > 1 {
		arg = strings.TrimSpace(strings.TrimPrefix(cmd, head))
	}

	switch head {
	// File & Buffer
	case "w", "write":
		a.SaveActiveFile()
	case "q", "q!", "quit":
		if a.WindowCount() > 1 {
			a.CloseActiveWindow()
		} else if len(a.OpenTabs) > 1 {
			a.CloseCurrentTab()
		} else {
			a.ExitIDE()
		}
	case "wq", "wq!", "x":
		a.SaveActiveFile()
		if a.WindowCount() > 1 {
			a.CloseActiveWindow()
		} else if len(a.OpenTabs) > 1 {
			a.CloseCurrentTab()
		} else {
			a.ExitIDE()
		}
	case "qa", "qa!", "qall":
		a.ExitIDE()
	case "wqa", "wqa!", "xa", "wqall":
		for fp, b := range a.Buffers {
			if b != nil && b.Dirty {
				_ = a.FS.WriteFile(fp, b.Content())
				b.Dirty = false
			}
		}
		a.ExitIDE()
	case "e", "edit":
		if arg != "" {
			if fp, ok := a.ResolveProjectFile(arg); ok {
				a.OpenFile(fp)
				a.StatusMsg = "Opened " + path.Base(fp)
			} else {
				a.TabEdit(arg)
			}
		} else {
			a.OpenGotoFile()
		}

	// Helix Windows, Splits & Buffer Picker
	case "vsplit", "vs", "vnew":
		a.SplitWindow(SplitVertical, arg)
	case "hsplit", "hs", "sp", "split", "hnew":
		a.SplitWindow(SplitHorizontal, arg)
	case "wclose", "wc":
		if !a.WMClosePane("") {
			a.StatusMsg = "No open window to close"
		}
	case "only", "wo", "wonly":
		a.CloseOtherWindows()
	case "wtranspose", "wt":
		a.TransposeSplit()
	case "wresize":
		switch strings.TrimSpace(arg) {
		case "+", "inc":
			a.ResizeSplit(0.08)
		case "-", "dec":
			a.ResizeSplit(-0.08)
		default:
			a.ResizeSplit(0)
		}
	case "buffers", "b", "ls":
		a.OpenBufferPicker()
	case "bclose":
		a.CloseCurrentTab()

	// Complete Tab & Buffer Command Suite
	case "tabedit", "tabe", "tabnew":
		a.TabEdit(arg)
	case "tabnext", "tabn", "bn", "bnext":
		if n, err := strconv.Atoi(arg); err == nil && n > 0 {
			a.NextTab(n, true)
		} else {
			a.NextTab(1, false)
		}
	case "tabprev", "tabp", "tabprevious", "bp", "bprev":
		n := 1
		if parsed, err := strconv.Atoi(arg); err == nil && parsed > 0 {
			n = parsed
		}
		a.PrevTab(n)
	case "tabfirst", "tabfir":
		if len(a.OpenTabs) > 0 {
			a.NextTab(1, true)
		}
	case "tablast", "tabl":
		if len(a.OpenTabs) > 0 {
			a.NextTab(len(a.OpenTabs), true)
		}
	case "tabclose", "tabc", "bd", "bdelete":
		a.CloseCurrentTab()
	case "tabonly", "tabo":
		a.CloseOtherTabs()
	case "tabs":
		var parts []string
		for i, t := range a.OpenTabs {
			mark := ""
			if t == a.ActiveFile {
				mark = "*"
			}
			parts = append(parts, fmt.Sprintf("%d:%s%s", i+1, path.Base(t), mark))
		}
		a.StatusMsg = "Buffers: " + strings.Join(parts, "  ")

	// Edit, Registers & Search
	case "reg", "registers":
		a.Overlay = OverlayRegs
	case "noh", "nohlsearch":
		a.FindQuery = ""
		a.FindMatches = nil
		a.StatusMsg = "Cleared search highlights (:noh)"
	case "fmt", "gofmt":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		a.RunGofmt()
	case "imports", "goimports":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		a.RunGoImports()
	case "comment":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		if buf != nil {
			buf.ToggleComment()
			a.reanalyzeActive()
			a.StatusMsg = "Toggled // comment"
		}
	case "dup":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		if buf != nil {
			buf.DuplicateLine()
			a.reanalyzeActive()
			a.StatusMsg = "Duplicated line"
		}
	case "fix":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		a.ApplyQuickFix()

	// Run, Build & GDB/Delve DEBUG Mode
	case "run":
		a.RunActiveTarget(arg)
	case "build":
		a.BuildActiveTarget()
	case "make":
		a.SaveActiveFile()
		makeCmd := "make"
		if arg != "" {
			makeCmd = "make " + arg
		}
		projectRoot := a.ProjectRoot
		a.BottomVisible = true
		a.BottomTab = "output"
		a.OutputLines = []string{"▶ " + makeCmd, "  Running in background…"}
		a.startBgJob("shell", makeCmd, "output", func(ctx context.Context) func() {
			outLines, summary := debugger.RunShellCommandContext(ctx, projectRoot, makeCmd)
			return func() {
				a.OutputLines = append([]string{"▶ " + makeCmd}, outLines...)
				a.OutputLines = append(a.OutputLines, summary)
				a.BottomVisible = true
				a.BottomTab = "output"
				a.StatusMsg = summary
			}
		})
	case "debug", "dlv":
		a.StartDebugger(arg)
	case "dbg", "debug-mode":
		a.EnterDebugMode(arg)
	case "break":
		if buf != nil {
			a.toggleBreakpoint(buf.FilePath, buf.Cursor.Line+1)
		}
	case "cont", "continue":
		a.handleDebugAction("continue")
	case "next":
		a.handleDebugAction("over")
	case "step":
		a.handleDebugAction("into")
	case "out", "finish":
		a.handleDebugAction("out")
	case "back", "reverse":
		a.handleDebugAction("back")
	case "up":
		if a.Debug != nil {
			a.Debug.MoveStackFrame(1)
			a.syncEditorToActiveDebugFrame()
		}
	case "down":
		if a.Debug != nil {
			a.Debug.MoveStackFrame(-1)
			a.syncEditorToActiveDebugFrame()
		}
	case "print", "p":
		a.DebugPrintExpr(arg)
	case "runtocursor", "rtc", "until":
		a.handleDebugAction("runtocursor")
	case "setvar":
		if a.Debug == nil {
			a.StatusMsg = "Start debugger first (:debug or Space d) to mutate variables"
		} else {
			lhs, rhs := "", ""
			if eq := strings.Index(arg, "="); eq > 0 {
				lhs = strings.TrimSpace(arg[:eq])
				rhs = strings.TrimSpace(arg[eq+1:])
			} else if parts := strings.Fields(arg); len(parts) >= 2 {
				lhs = parts[0]
				rhs = strings.TrimSpace(strings.TrimPrefix(arg, lhs))
			}
			a.StatusMsg = a.Debug.SetVariable(lhs, rhs)
		}
	case "watchpoint", "rwatch", "awatch":
		expr := strings.TrimSpace(arg)
		if expr == "" && buf != nil {
			expr = analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		}
		if a.Debug == nil {
			a.StatusMsg = "Start debugger first (:debug or Space d) to arm a watchpoint"
		} else {
			a.StatusMsg = a.Debug.AddWatchpoint(expr)
		}
	case "goroutine", "thread":
		if a.Debug == nil {
			a.StatusMsg = "Start debugger first (:debug or Space d) to switch goroutine/thread"
		} else if id, err := strconv.Atoi(strings.TrimSpace(arg)); err == nil && id > 0 {
			a.StatusMsg = a.Debug.SwitchGoroutine(id)
			a.syncEditorToActiveDebugFrame()
		} else {
			a.StatusMsg = "Usage: :goroutine <id>"
		}
	case "dconsole", "dlv-console", "gdb", "lldb":
		if a.Debug == nil {
			a.StatusMsg = "Start debugger first (:debug or Space d) to use the debugger console"
		} else {
			a.OpenDebugConsole()
			if arg != "" {
				a.setBottomScrollOffset("dbg-console", 0)
				a.StatusMsg = a.Debug.RunConsoleCommand(arg)
				a.syncEditorToActiveDebugFrame()
			}
		}
	case "tasks", "jobs":
		a.OpenBgTasks()
	case "window":
		a.EnterWindowMode()
	case "wm", "tile":
		a.ExecuteWMCommand(arg)
	case "layout":
		a.ExecuteWMCommand("layout " + arg)
	case "stop", "cancel", "dstop":
		cancelled := a.CancelBgJobs()
		if a.TermRunning {
			a.CancelEmbeddedTerm()
			cancelled++
		}
		if a.Debug != nil {
			a.ExitDebugMode(true)
		} else if cancelled == 0 {
			a.StatusMsg = "No running background tasks or debug session"
		}

	// Tests & Profiling
	case "test":
		a.RunTestMode(testrunner.ModeUnit, arg)
	case "bench":
		a.RunTestMode(testrunner.ModeBench, arg)
	case "race":
		a.RunTestMode(testrunner.ModeRace, arg)
	case "fuzz":
		a.RunTestMode(testrunner.ModeFuzz, arg)
	case "cover":
		a.RunTestMode(testrunner.ModeCover, arg)
	case "flame", "pprof":
		switch strings.ToLower(arg) {
		case "heap", "alloc":
			a.ShowFlameProfile(testrunner.ProfHeap)
		case "mutex", "block":
			a.ShowFlameProfile(testrunner.ProfMutex)
		case "goroutine", "goroutines":
			a.ShowFlameProfile(testrunner.ProfGoroutine)
		case "top":
			a.ShowFlameProfile(testrunner.ProfTop)
		default:
			a.ShowFlameProfile(testrunner.ProfCPU)
		}

	// Navigation, Panels & Workspace
	case "hints", "hints-def":
		a.ActivateVimperator()
	case "files":
		a.OpenGotoFile()
	case "symbols":
		a.OpenGotoSymbol()
	case "def":
		a.GotoDefinition()
	case "refs":
		a.OpenFindReferences()
	case "doc", "hover":
		a.ShowHoverDocs()
	case "complete":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
			return
		}
		a.TriggerAutocomplete()
	case "explorer", "sidebar":
		a.FocusPanel("explorer")
	case "outline":
		a.FocusPanel("outline")
	case "problems":
		a.FocusPanel("problems")
	case "terminal", "term":
		a.FocusPanel("terminal")
	case "output":
		a.FocusPanel("output")
	case "focus":
		a.FocusPanel(arg)
	case "max", "maximize":
		a.ToggleMaximizePanel(arg)
	case "restore", "unmax":
		a.ToggleMaximizePanel("restore")
	case "resize":
		trimmedArg := strings.TrimSpace(strings.ToLower(arg))
		if trimmedArg == "" || trimmedArg == "reset" || trimmedArg == "auto" {
			a.ResizePanel("", 0)
		} else if trimmedArg == "+" {
			a.ResizePanel("", 4)
		} else if trimmedArg == "-" {
			a.ResizePanel("", -4)
		} else if n, err := strconv.Atoi(trimmedArg); err == nil {
			if strings.HasPrefix(trimmedArg, "+") || strings.HasPrefix(trimmedArg, "-") {
				a.ResizePanel("", n)
			} else {
				// Explicit size target
				if a.activePanelGroup() == "explorer" {
					a.SidebarWidth = clampInt(n, 18, maxInt(18, a.Cols-24))
					a.StatusMsg = fmt.Sprintf("Sidebar width: %d cols", a.SidebarWidth)
				} else {
					a.BottomHeight = clampInt(n, 6, maxInt(6, maxInt(10, a.Rows-2)-5))
					a.StatusMsg = fmt.Sprintf("Bottom panel height: %d rows", a.BottomHeight)
				}
			}
		} else {
			a.StatusMsg = "Usage: :resize <+N|-N|N|reset>"
		}
	case "bottom":
		if a.ZenMode {
			a.ToggleZenMode()
		} else {
			if a.MaximizedPanel == "bottom" {
				a.MaximizedPanel = ""
			}
			a.BottomVisible = !a.BottomVisible
			if !a.BottomVisible && a.Focus == "bottom" {
				a.Focus = "editor"
			}
		}
	case "zen", "zenmode", "z":
		a.ToggleZenMode()
	case "font", "fontsize":
		if arg == "" {
			a.StatusMsg = fmt.Sprintf("Terminal font size: %dpx (:font <9-32>, :font+, :font-, :font reset)", a.FontSize)
		} else {
			switch strings.ToLower(arg) {
			case "+", "inc", "up", "larger", "bigger":
				a.SetTerminalFontSize("inc", 0)
			case "-", "dec", "down", "smaller":
				a.SetTerminalFontSize("dec", 0)
			case "reset", "default", "0":
				a.SetTerminalFontSize("reset", 14)
			default:
				if n, err := strconv.Atoi(strings.TrimSuffix(strings.ToLower(arg), "px")); err == nil {
					a.SetTerminalFontSize("set", n)
				} else {
					a.StatusMsg = "Usage: :font <9-32> | :font+ | :font- | :font reset"
				}
			}
		}
	case "font+", "zoom+":
		a.SetTerminalFontSize("inc", 0)
	case "font-", "zoom-":
		a.SetTerminalFontSize("dec", 0)
	case "stdlib", "goroot":
		a.OpenStdlibBrowser(arg)
	case "rescan-docs", "rescan", "docscan", "stdlib-rescan", "docs-rescan":
		a.RescanStdlibDocs()
	case "rescan-bg", "scan-bg":
		a.StartAsyncDocScan(true)
	case "doctor", "check", "diag":
		a.RunDoctor()
	case "settings", "prefs", "preferences", "options":
		a.OpenSettings()
	case "set":
		a.executeSetCommand(arg)
	case "theme", "colorscheme", "colors":
		if arg == "" {
			a.StatusMsg = fmt.Sprintf("Theme: %s (available: %s)", a.Settings.Theme, strings.Join(config.ValidThemes, ", "))
		} else {
			a.executeSetCommand("theme=" + strings.TrimSpace(arg))
		}
	case "config", "cfg":
		switch strings.ToLower(strings.TrimSpace(arg)) {
		case "", "edit", "open":
			a.OpenConfigFile()
		case "reload", "load":
			a.reloadConfig()
		case "reset", "defaults":
			a.Settings = config.Default()
			a.applyConfig(true, true)
			_ = a.saveConfig()
			a.StatusMsg = "Reset settings to defaults and saved " + shortenConfigPath(a.ConfigPath)
		case "path":
			a.StatusMsg = "Config file: " + a.ConfigPath
		default:
			a.StatusMsg = "Usage: :config [open|reload|reset|path]"
		}
	case "disasm", "objdump":
		a.DisassembleActiveFile()
	case "act", "actions", "codeactions":
		a.OpenCodeActions()
	case "se", "everywhere", "search":
		a.OpenSearchEverywhere()
	case "recent", "recents":
		a.OpenRecentLocations()
	case "expand", "extend":
		a.ExtendSelection()
	case "shrink":
		a.ShrinkSelection()
	case "calls", "hierarchy", "callhierarchy":
		a.OpenCallHierarchy(arg)
	case "signature", "changesig", "change-signature":
		if a.isDebugMode() {
			a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode before changing signature"
			return
		}
		if buf == nil || strings.TrimSpace(arg) == "" {
			a.StatusMsg = "Usage: :signature <param1 type1, param2 type2 [= default]>"
			return
		}
		updatedFiles, fnName, callsUpdated, filesTouched := analysis.ApplyChangeSignature(
			a.FS, a.ProjectRoot, buf.FilePath, buf.Content(), buf.Cursor.Line, arg,
		)
		if len(updatedFiles) == 0 || fnName == "" {
			a.StatusMsg = "Place cursor inside a Go function declaration to run :signature"
			return
		}
		for fp, newContent := range updatedFiles {
			_ = a.FS.WriteFile(fp, newContent)
			if b := a.Buffers[fp]; b != nil {
				b.PushUndo()
				b.Lines = strings.Split(newContent, "\n")
				b.Dirty = false
				b.Clamp()
			}
		}
		a.reanalyzeActive()
		a.StatusMsg = fmt.Sprintf("Changed signature of %s(%s) and updated %d call site(s) across %d file(s)", fnName, strings.TrimSpace(arg), callsUpdated, filesTouched)
	case "impl", "implementations":
		a.OpenImplementations(arg)
	case "history", "lh", "localhistory":
		a.OpenLocalHistory()
	case "blame", "git-blame":
		a.ToggleGitBlame()
	case "git", "g", "gs":
		a.HandleGitExCommand(arg)
	case "commit":
		a.HandleGitExCommand("commit " + arg)
	case "branches", "branch":
		a.HandleGitExCommand("branch " + arg)
	case "log", "glog":
		a.OpenGitPanel(gitTabLog)
	case "stash":
		a.HandleGitExCommand("stash " + arg)
	case "diff", "git-diff":
		a.ShowGitDiff()
	case "eval", "evaluate":
		a.OpenDebugEval(false, arg)
	case "bcond", "cond":
		if buf != nil {
			if strings.TrimSpace(arg) != "" {
				a.SetConditionalBreakpoint(buf.FilePath, buf.Cursor.Line+1, arg)
			} else {
				a.OpenDebugEval(true, "")
			}
		}
	case "scratch":
		a.OpenScratchFile(arg)
	case "http", "rest":
		a.RunHTTPRequestAtCursor(arg)
	case "bookmark", "bm":
		a.ToggleBookmark(arg)
	case "bookmarks", "bms":
		a.OpenBookmarksOverlay()
	case "todo", "todos", "fixme":
		a.OpenTodosOverlay()
	case "workspace":
		a.EnterIDE("/workspace")
	default:
		a.StatusMsg = fmt.Sprintf("Unknown command :%s (press : to browse menu)", cmd)
	}
}

// SetTerminalFontSize updates the xterm.js terminal font size via bridge callback (or locally in CLI/tests).
func (a *App) SetTerminalFontSize(action string, size int) int {
	if a.FontSize <= 0 {
		a.FontSize = 14
	}
	next := a.FontSize
	switch action {
	case "inc":
		next = clampInt(a.FontSize+1, 9, 32)
	case "dec":
		next = clampInt(a.FontSize-1, 9, 32)
	case "reset":
		next = 14
	case "set":
		next = clampInt(size, 9, 32)
	}
	if a.CB.SetFontSize != nil {
		if applied := a.CB.SetFontSize(action, next); applied >= 9 && applied <= 32 {
			next = applied
		}
	}
	a.FontSize = next
	if a.Settings.FontSize != next {
		a.Settings.FontSize = next
		_ = a.saveConfig()
	}
	a.StatusMsg = fmt.Sprintf("Terminal font size: %dpx (%dx%d)", a.FontSize, a.Cols, a.Rows)
	return a.FontSize
}

// NotifyFontSize syncs FontSize from the JS host and refreshes status.
func (a *App) NotifyFontSize(size int) {
	if size >= 9 && size <= 32 {
		a.FontSize = size
	}
	if a.InIDE {
		a.StatusMsg = fmt.Sprintf("Terminal font size: %dpx (%dx%d)", a.FontSize, a.Cols, a.Rows)
		a.Render()
	}
}

// ToggleZenMode switches distraction-free Zen Mode on/off while preserving previous panel visibility.
func (a *App) ToggleZenMode() {
	if !a.ZenMode {
		a.ZenSavedSidebar = a.SidebarVisible
		a.ZenSavedBottom = a.BottomVisible
		a.ZenMode = true
		a.SidebarVisible = false
		a.BottomVisible = false
		a.Focus = "editor"
		a.Overlay = OverlayNone
		a.HelixLeader = ""
		a.StatusMsg = "Zen Mode — distraction-free focus (:zen or Space Z to exit)"
	} else {
		a.ZenMode = false
		a.SidebarVisible = a.ZenSavedSidebar
		a.BottomVisible = a.ZenSavedBottom
		a.Focus = "editor"
		a.StatusMsg = "Exited Zen Mode"
	}
}

// --- Core IDE Actions ---

func (a *App) SaveActiveFile() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	content := buf.Content()
	changed := false

	// 1. Trim trailing whitespace when enabled
	if a.Settings.TrimTrailingWhitespace {
		lines := strings.Split(content, "\n")
		trimmedAny := false
		for i, ln := range lines {
			tr := strings.TrimRight(ln, " \t")
			if tr != ln {
				lines[i] = tr
				trimmedAny = true
			}
		}
		if trimmedAny {
			content = strings.Join(lines, "\n")
			changed = true
		}
	}

	// 2. Ensure trailing final newline when enabled
	if a.Settings.EnsureFinalNewline && len(content) > 0 && !strings.HasSuffix(content, "\n") {
		content += "\n"
		changed = true
	}

	// 3. Optional native formatter on save (gofmt / clang-format / ruff)
	fmtNote := ""
	if a.Settings.FormatOnSave && !a.isConfigFilePath(buf.FilePath) {
		res, tool := format.FormatFile(buf.FilePath, content)
		if res.Err == nil && res.Changed {
			content = res.Code
			changed = true
			fmtNote = " (" + tool + ")"
		}
	}

	if changed {
		buf.ReplaceAll(content)
	}
	_ = a.FS.WriteFile(buf.FilePath, content)
	buf.Dirty = false
	a.recordLocalHistory(buf.FilePath, "save", content)
	a.recordRecentLocation(buf.FilePath, buf.Cursor.Line+1, "save")
	a.refreshGitSigns(buf.FilePath)

	// Hot-reload settings live if the user just saved config.json or .charm-ide.json
	if a.isConfigFilePath(buf.FilePath) {
		a.reloadConfigFromBuffer(buf.FilePath, content)
		return
	}

	a.RefreshWorkspace()
	if a.SidebarTab == "git" {
		a.refreshGitPanelData()
	}
	a.StatusMsg = "Saved " + path.Base(buf.FilePath) + fmtNote
}

func (a *App) RunGofmt() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	filePath := buf.FilePath
	origContent := buf.Content()
	a.startBgJob("format", "Format "+path.Base(filePath), "", func(_ context.Context) func() {
		res, tool := format.FormatFile(filePath, origContent)
		return func() {
			if res.Err != nil {
				a.StatusMsg = tool + " error: " + res.Err.Error()
				return
			}
			curBuf := a.Buffers[filePath]
			if curBuf == nil || curBuf.Content() != origContent {
				a.StatusMsg = "Skipped " + tool + " (buffer edited while formatting)"
				return
			}
			if res.Changed {
				a.recordLocalHistory(curBuf.FilePath, "before-"+tool, origContent)
				curBuf.ReplaceAll(res.Code)
				_ = a.FS.WriteFile(curBuf.FilePath, curBuf.Content())
				curBuf.Dirty = false
				a.recordLocalHistory(curBuf.FilePath, tool, curBuf.Content())
				if a.ActiveFile == filePath {
					a.reanalyzeActive()
				}
				a.StatusMsg = fmt.Sprintf("Formatted with %s ✓", tool)
			} else {
				a.StatusMsg = fmt.Sprintf("Already %s-clean ✓", tool)
			}
		}
	})
}

func (a *App) RunGoImports() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	res, tool := format.OrganizeFileImports(buf.FilePath, buf.Content())
	if res.Err != nil {
		a.StatusMsg = tool + " error: " + res.Err.Error()
		return
	}
	a.recordLocalHistory(buf.FilePath, tool, res.Code)
	buf.ReplaceAll(res.Code)
	_ = a.FS.WriteFile(buf.FilePath, buf.Content())
	buf.Dirty = false
	a.reanalyzeActive()
	a.StatusMsg = fmt.Sprintf("%s ✓ (+%d added, -%d removed)", tool, len(res.Added), len(res.Removed))
}

func (a *App) DisassembleActiveFile() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	a.SaveActiveFile()
	filePath := buf.FilePath
	content := buf.Content()
	a.BottomVisible = true
	a.BottomTab = "output"
	a.OutputLines = []string{fmt.Sprintf("⚙ Disassembly: %s", path.Base(filePath)), "  Disassembling in background…"}
	a.startBgJob("disasm", "Disasm "+path.Base(filePath), "output", func(_ context.Context) func() {
		lines, summary := analysis.DisassembleNativeFile(filePath, content)
		return func() {
			a.OutputLines = append([]string{fmt.Sprintf("⚙ Disassembly: %s", path.Base(filePath))}, lines...)
			a.BottomVisible = true
			a.BottomTab = "output"
			a.StatusMsg = summary
		}
	})
}

func (a *App) RunActiveTarget(targetName string) {
	if a.Settings.AutoSaveOnRun {
		a.SaveActiveFile()
	}
	if analysis.IsHTTPFile(a.ActiveFile) || strings.HasPrefix(targetName, "HTTP_") {
		a.RunHTTPRequestAtCursor(targetName)
		return
	}
	lang := analysis.DetectLang(a.ActiveFile)
	if lang == analysis.LangGo && targetName != "" {
		if strings.HasPrefix(targetName, "Benchmark") {
			a.RunTestMode(testrunner.ModeBench, targetName)
			return
		}
		if strings.HasPrefix(targetName, "Fuzz") {
			a.RunTestMode(testrunner.ModeFuzz, targetName)
			return
		}
		if strings.HasPrefix(targetName, "Test") || strings.HasPrefix(targetName, "Example") {
			a.RunTestMode(testrunner.ModeUnit, targetName)
			return
		}
	}
	if lang == analysis.LangPython && strings.HasPrefix(targetName, "test_") {
		a.RunTestMode(testrunner.ModeUnit, targetName)
		return
	}
	projectRoot := a.ProjectRoot
	activeFile := a.ActiveFile
	header := fmt.Sprintf("▶ Running %s [%s]", path.Base(activeFile), analysis.LangBadge(lang))
	a.BottomVisible = true
	a.BottomTab = "output"
	a.OutputLines = []string{header, "  Compiling & running in background…"}
	a.startBgJob("run", "Run "+path.Base(activeFile), "output", func(ctx context.Context) func() {
		outLines, summary := debugger.RunNativeFileContext(ctx, projectRoot, activeFile)
		return func() {
			a.OutputLines = append([]string{header}, outLines...)
			a.OutputLines = append(a.OutputLines, summary)
			a.syncCompilerDiagnosticsFromRun(projectRoot, activeFile, outLines, summary)
			a.BottomVisible = true
			a.BottomTab = "output"
			a.StatusMsg = summary
		}
	})
}

func (a *App) BuildActiveTarget() {
	if a.Settings.AutoSaveOnRun {
		a.SaveActiveFile()
	}
	lang := analysis.DetectLang(a.ActiveFile)
	projectRoot := a.ProjectRoot
	activeFile := a.ActiveFile
	header := fmt.Sprintf("⚙ Building %s [%s]", path.Base(activeFile), analysis.LangBadge(lang))
	a.BottomVisible = true
	a.BottomTab = "output"
	a.OutputLines = []string{header, "  Compiling in background…"}
	a.startBgJob("build", "Build "+path.Base(activeFile), "output", func(ctx context.Context) func() {
		outLines, summary := debugger.BuildNativeFileContext(ctx, projectRoot, activeFile)
		return func() {
			a.OutputLines = append([]string{header}, outLines...)
			a.OutputLines = append(a.OutputLines, summary)
			a.syncCompilerDiagnosticsFromRun(projectRoot, activeFile, outLines, summary)
			a.BottomVisible = true
			a.BottomTab = "output"
			a.StatusMsg = summary
		}
	})
}

func cloneBreakpointMap(src map[string]map[int]bool) map[string]map[int]bool {
	out := make(map[string]map[int]bool, len(src))
	for fp, lines := range src {
		cp := make(map[int]bool, len(lines))
		for ln, on := range lines {
			cp[ln] = on
		}
		out[fp] = cp
	}
	return out
}

func (a *App) StartDebugger(targetName string) {
	if a.Settings.AutoSaveOnRun {
		a.SaveActiveFile()
	}
	if a.Debug != nil {
		a.Debug.Close()
		a.Debug = nil
	}
	entryFile := a.ActiveFile
	lang := analysis.DetectLang(entryFile)
	switch lang {
	case analysis.LangASM:
		if targetName == "" {
			if strings.Contains(a.readCurrentContent(entryFile), "_start:") {
				targetName = "_start"
			} else {
				targetName = "main"
			}
		}
	case analysis.LangC, analysis.LangPython:
		if targetName == "" {
			targetName = "main"
		}
	default:
		if strings.HasSuffix(entryFile, "_test.go") {
			if targetName == "" || targetName == "main" {
				for _, rt := range analysis.FindRunTargets(entryFile, a.readCurrentContent(entryFile)) {
					if rt.Kind == analysis.TargetTest || rt.Kind == analysis.TargetBench || rt.Kind == analysis.TargetFuzz {
						targetName = rt.Name
						break
					}
				}
			}
		} else if targetName == "" || targetName == "main" {
			if !strings.Contains(a.readCurrentContent(entryFile), "func main(") {
				for _, f := range a.Files {
					if strings.HasSuffix(f, "/main.go") {
						entryFile = f
						break
					}
				}
			}
			targetName = "main"
		}
	}
	if entryFile != "" {
		a.OpenFile(entryFile)
	}
	src := a.readCurrentContent(entryFile)
	bpCopy := cloneBreakpointMap(a.Breakpoints)
	a.BottomVisible = true
	a.BottomTab = "debugger"
	a.Focus = "editor"

	a.startBgJob("debug", "Debug "+path.Base(entryFile), "debugger", func(ctx context.Context) func() {
		sess := debugger.StartSessionContext(ctx, entryFile, src, targetName, bpCopy)
		if ctx.Err() == context.Canceled {
			if sess != nil {
				sess.Close()
			}
			return nil
		}
		return func() {
			if a.Debug != nil {
				a.Debug.Close()
			}
			a.Debug = sess
			a.BottomVisible = true
			a.BottomTab = "debugger"
			a.Focus = "editor"
			if a.Vim == nil {
				a.Vim = editor.NewVimState()
			}
			a.Vim.ClearPending()
			a.Vim.Mode = editor.VimDebug
			a.VimMode = editor.VimDebug
			if st := a.Debug.CurrentStep(); st != nil {
				if buf := a.ActiveBuffer(); buf != nil {
					buf.Cursor = editor.Pos{Line: maxInt(0, st.Line-1), Col: 0}
					buf.Anchor = nil
					buf.EnsureVisible(a.editorViewportHeight())
					a.syncActiveWindowFromBuffer()
				}
			}
			langTag := analysis.LangBadge(analysis.DetectLang(entryFile))
			a.StatusMsg = fmt.Sprintf("◆ DEBUG [%s via %s] (%s) — n:Next · s:Step · o:Out · c:Cont · C:ToCursor · r:Back · b:Brk · m:SetVar · W:Watch · u/d:Stack · p:Print · x:Stop", langTag, a.Debug.BackendName, targetName)
		}
	})
}

func (a *App) handleDebugAction(action string) {
	if action == "break" {
		if buf := a.ActiveBuffer(); buf != nil {
			a.toggleBreakpoint(buf.FilePath, buf.Cursor.Line+1)
		}
		return
	}
	if action == "stop" {
		a.ExitDebugMode(true)
		return
	}
	if a.Debug == nil {
		a.StartDebugger("")
		return
	}
	var msg string
	switch action {
	case "over":
		msg = a.Debug.StepOver()
	case "into":
		msg = a.Debug.StepInto()
	case "out":
		msg = a.Debug.StepOut()
	case "back":
		msg = a.Debug.ReverseStep()
	case "continue":
		msg = a.Debug.Continue()
	case "runtocursor":
		if buf := a.ActiveBuffer(); buf != nil {
			msg = a.Debug.RunToCursor(buf.FilePath, buf.Cursor.Line+1)
		}
	}
	prevFocus := a.Focus
	if st := a.Debug.CurrentStep(); st != nil && a.FS.Exists(st.FilePath) {
		a.OpenFile(st.FilePath)
		if buf := a.ActiveBuffer(); buf != nil {
			buf.Cursor = editor.Pos{Line: maxInt(0, st.Line-1), Col: 0}
			buf.EnsureVisible(a.editorViewportHeight())
			a.syncActiveWindowFromBuffer()
		}
		if prevFocus == "bottom" {
			a.Focus = prevFocus
		}
	}
	a.ensureDebugVarVisible()
	a.StatusMsg = msg
}

func (a *App) SelectTestMode(mode testrunner.TestMode) {
	a.TestMode = mode
	if a.TestReports != nil {
		a.TestReport = a.TestReports[mode]
	} else {
		a.TestReport = nil
	}
	a.BottomVisible = true
	a.BottomTab = "tests"
	a.Focus = "bottom"
	a.setBottomScrollOffset("tests", 0)
	a.StatusMsg = fmt.Sprintf("Tests: %s", testModeLabel(mode))
}

func (a *App) SelectProfileMode(mode testrunner.ProfileMode) {
	a.ProfileMode = mode
	if a.FlameProfiles != nil {
		a.FlameProfile = a.FlameProfiles[mode]
	} else {
		a.FlameProfile = nil
	}
	a.BottomVisible = true
	a.BottomTab = "profiler"
	a.Focus = "bottom"
	a.setBottomScrollOffset("profiler", 0)
	a.StatusMsg = fmt.Sprintf("Profiler: %s", profileModeLabel(mode))
}

func testModeLabel(mode testrunner.TestMode) string {
	switch mode {
	case testrunner.ModeBench:
		return "Bench"
	case testrunner.ModeRace:
		return "Race"
	case testrunner.ModeFuzz:
		return "Fuzz"
	case testrunner.ModeCover:
		return "Cover %"
	default:
		return "Unit+Ex"
	}
}

func testModeCommandDesc(mode testrunner.TestMode) (string, string) {
	switch mode {
	case testrunner.ModeBench:
		return "go test -run=^$ -bench=. -benchmem -benchtime=200ms ./...", "Runs Benchmark* functions and measures ns/op, B/op, and allocs/op."
	case testrunner.ModeRace:
		return "go test -race -v ./...", "Compiles with the Go race detector and checks for concurrent data races."
	case testrunner.ModeFuzz:
		return "go test -v -fuzz=. -fuzztime=1s ./...", "Runs Fuzz* targets with coverage-guided random inputs."
	case testrunner.ModeCover:
		return "go test -cover -coverprofile=... ./... && go tool cover -func", "Measures per-function statement coverage across packages."
	default:
		return "go test -v ./...", "Runs all Test* and Example* functions in the project."
	}
}

func profileModeLabel(mode testrunner.ProfileMode) string {
	switch mode {
	case testrunner.ProfHeap:
		return "Heap Alloc"
	case testrunner.ProfMutex:
		return "Mutex/Block"
	case testrunner.ProfGoroutine:
		return "Goroutines"
	case testrunner.ProfTop:
		return "Top Table"
	default:
		return "CPU Flame"
	}
}

func profileModeCommandDesc(mode testrunner.ProfileMode) (string, string) {
	switch mode {
	case testrunner.ProfHeap:
		return "go test -memprofile=... ./... && go tool pprof -top", "Captures heap memory allocations during tests and renders top allocators."
	case testrunner.ProfMutex:
		return "go test -mutexprofile=... ./... && go tool pprof -top", "Captures mutex lock contention during tests and renders hot locks."
	case testrunner.ProfGoroutine:
		return "go test -blockprofile=... ./... && go tool pprof -top", "Captures goroutine blocking waits (channels/sync) during tests."
	case testrunner.ProfTop:
		return "go test -cpuprofile=... ./... && go tool pprof -top", "Captures CPU samples during tests and displays a flat/cumulative table."
	default:
		return "go test -cpuprofile=... ./... && go tool pprof -top", "Captures CPU samples during tests and renders an ASCII flame graph."
	}
}

func (a *App) RunTestMode(mode testrunner.TestMode, filterName string) {
	a.SaveActiveFile()
	a.TestMode = mode
	a.BottomVisible = true
	a.BottomTab = "tests"
	fsys := a.FS
	projectRoot := a.ProjectRoot
	activeFile := a.ActiveFile
	label := "Test " + strings.ToUpper(string(mode))
	if filterName != "" {
		label = "Test " + filterName
	}
	a.startBgJob("test", label, "tests", func(ctx context.Context) func() {
		rep := testrunner.RunSuiteForFileContext(ctx, fsys, projectRoot, activeFile, mode, filterName)
		return func() {
			if a.TestReports == nil {
				a.TestReports = make(map[testrunner.TestMode]*testrunner.SuiteReport)
			}
			a.TestReports[mode] = rep
			if a.TestMode == mode {
				a.TestReport = rep
			}
			a.StatusMsg = fmt.Sprintf("Ran %s (%.1fms)", rep.Command, rep.DurationMs)
		}
	})
}

func (a *App) ShowFlameProfile(mode testrunner.ProfileMode) {
	a.SaveActiveFile()
	a.ProfileMode = mode
	a.BottomVisible = true
	a.BottomTab = "profiler"
	fsys := a.FS
	projectRoot := a.ProjectRoot
	activeFile := a.ActiveFile
	label := "Flame " + strings.ToUpper(string(mode))
	a.startBgJob("flame", label, "profiler", func(ctx context.Context) func() {
		prof := testrunner.BuildFlameProfileForFileContext(ctx, fsys, projectRoot, activeFile, mode)
		return func() {
			if a.FlameProfiles == nil {
				a.FlameProfiles = make(map[testrunner.ProfileMode]*testrunner.FlameProfile)
			}
			a.FlameProfiles[mode] = prof
			if a.ProfileMode == mode {
				a.FlameProfile = prof
			}
			a.StatusMsg = prof.Title
		}
	})
}

func (a *App) toggleBreakpoint(fp string, line int) {
	if a.Breakpoints[fp] == nil {
		a.Breakpoints[fp] = make(map[int]bool)
	}
	enabled := false
	if a.Breakpoints[fp][line] {
		delete(a.Breakpoints[fp], line)
		a.StatusMsg = fmt.Sprintf("Removed breakpoint at %s:%d", path.Base(fp), line)
	} else {
		a.Breakpoints[fp][line] = true
		enabled = true
		a.StatusMsg = fmt.Sprintf("Set breakpoint ● at %s:%d", path.Base(fp), line)
	}
	if a.Debug != nil && a.Debug.Active && !a.Debug.Exited {
		cond := ""
		if a.BreakpointConds != nil && a.BreakpointConds[fp] != nil {
			cond = a.BreakpointConds[fp][line]
		}
		_ = a.Debug.SyncBreakpoint(fp, line, enabled, cond)
	}
}

func (a *App) TriggerAutocomplete() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	var items []analysis.CompletionItem
	lang := analysis.DetectLang(buf.FilePath)
	if lang == analysis.LangASM || lang == analysis.LangC || lang == analysis.LangPython {
		items = analysis.CompleteNative(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col, a.Index)
	} else {
		items = analysis.CompleteWithFS(a.FS, buf.Content(), buf.Cursor.Line, buf.Cursor.Col, a.Index)
	}
	if len(items) == 0 {
		a.StatusMsg = "No completions at cursor"
		return
	}
	a.Completions = items
	a.Overlay = OverlayComplete
	a.OverlayIdx = 0
}

func (a *App) acceptCompletion(item analysis.CompletionItem) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	// Replace trailing partial identifier before cursor
	cur := buf.Lines[buf.Cursor.Line]
	start := buf.Cursor.Col
	for start > 0 {
		c := cur[start-1]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			start--
		} else {
			break
		}
	}
	buf.PushUndo()
	buf.Lines[buf.Cursor.Line] = cur[:start] + item.InsertText + cur[buf.Cursor.Col:]
	buf.Cursor.Col = start + len(item.InsertText)
	if strings.HasSuffix(item.InsertText, "()") {
		buf.Cursor.Col-- // place cursor inside parens!
	}
	buf.Dirty = true
	a.reanalyzeActive()
}

func (a *App) ShowHoverDocs() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	doc := analysis.ResolveHover(a.FS, buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col, a.Index)
	if doc == nil {
		word := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		a.StatusMsg = fmt.Sprintf("No GoDoc found for %q", word)
		return
	}
	a.HoverDoc = doc
	a.Overlay = OverlayHover
}

func (a *App) GotoDefinition() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	sym := analysis.ResolveDefinition(a.FS, buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col, a.Index)
	if sym == nil {
		word := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
		a.StatusMsg = fmt.Sprintf("Definition not found for %q", word)
		return
	}
	a.JumpBackStack = append(a.JumpBackStack, struct {
		File string
		Line int
	}{buf.FilePath, buf.Cursor.Line + 1})
	a.OpenFile(sym.FilePath)
	if nextBuf := a.ActiveBuffer(); nextBuf != nil {
		nextBuf.Cursor = editor.Pos{Line: maxInt(0, sym.Line-1), Col: maxInt(0, sym.Col-1)}
		nextBuf.EnsureVisible(a.editorViewportHeight())
		a.syncActiveWindowFromBuffer()
	}
	loc := path.Base(sym.FilePath)
	stdRoot := analysis.GoRootSrcDir(a.FS)
	if strings.HasPrefix(sym.FilePath, stdRoot+"/") {
		loc = "stdlib/" + strings.TrimPrefix(sym.FilePath, stdRoot+"/")
	}
	a.StatusMsg = fmt.Sprintf("Jumped to %s (%s:%d)  [gb Back]", sym.Name, loc, sym.Line)
}

func (a *App) OpenStdlibBrowser(pkgArg string) {
	pkgArg = strings.TrimSpace(pkgArg)
	stdRoot := analysis.GoRootSrcDir(a.FS)
	if pkgArg != "" {
		if buf := a.ActiveBuffer(); buf != nil {
			a.JumpBackStack = append(a.JumpBackStack, struct {
				File string
				Line int
			}{buf.FilePath, buf.Cursor.Line + 1})
		}
		// Allow direct file path like `:stdlib fmt/print.go`
		direct := path.Join(stdRoot, strings.TrimPrefix(pkgArg, "/"))
		if a.FS.Exists(direct) && !a.FS.IsDir(direct) {
			a.OpenFile(direct)
			a.StatusMsg = fmt.Sprintf("Opened Go stdlib %s  [gb Back]", strings.TrimPrefix(direct, stdRoot+"/"))
			return
		}
		if fp, ok := analysis.PrimaryPackageFile(a.FS, pkgArg); ok {
			a.OpenFile(fp)
			a.StatusMsg = fmt.Sprintf("Opened Go stdlib %s (%s)  [gb Back]", pkgArg, strings.TrimPrefix(fp, stdRoot+"/"))
			return
		}
		a.StatusMsg = fmt.Sprintf("Go stdlib package not found: %q (try :stdlib fmt, strings, net/http)", pkgArg)
		return
	}
	pkgs := analysis.ListStdlibPackages(a.FS)
	if len(pkgs) == 0 {
		a.StatusMsg = "Go stdlib sources not installed yet — run `install-suite` in shell"
		return
	}
	a.Overlay = OverlayGotoFile
	a.OverlayQuery = ""
	a.OverlayIdx = 0
	a.PaletteItems = nil
	for _, pkg := range pkgs {
		if fp, ok := analysis.PrimaryPackageFile(a.FS, pkg); ok {
			a.PaletteItems = append(a.PaletteItems, PaletteItem{
				ID:       "stdlib:" + pkg,
				Label:    pkg,
				Detail:   "GOROOT/src/" + strings.TrimPrefix(fp, stdRoot+"/"),
				Category: "Stdlib",
				FilePath: fp,
			})
		}
	}
	a.StatusMsg = fmt.Sprintf("Go stdlib (%d packages in %s) — type to filter, Enter to open", len(a.PaletteItems), stdRoot)
}

// RescanStdlibDocs launches an asynchronous scan of the workspace, CMake/Make library headers,
// installed GOROOT/src Go stdlib, Python 3 inspect, and system C headers while showing a live
// progress modal with an IntelliJ-style "In Background" button.
func (a *App) RescanStdlibDocs() {
	a.StartAsyncDocScan(false)
}

// RunDoctor executes cross-OS native toolchain diagnostics and shows the report in the Output panel.
func (a *App) RunDoctor() {
	rep := platform.RunDoctor()
	a.BottomVisible = true
	a.BottomTab = "output"
	txt := strings.TrimRight(platform.FormatDoctorText(rep, false), "\n")
	a.OutputLines = strings.Split(txt, "\n")
	if len(rep.MissingRequired) == 0 {
		a.StatusMsg = fmt.Sprintf("Doctor (%s): %d/%d checks green — all required toolchains ready ✓", rep.Host, rep.ReadyCount, rep.TotalCount)
	} else {
		a.StatusMsg = fmt.Sprintf("Doctor (%s): %d/%d ready · missing: %s", rep.Host, rep.ReadyCount, rep.TotalCount, strings.Join(rep.MissingRequired, ", "))
	}
}

func (a *App) NavigateBack() {
	if len(a.JumpBackStack) == 0 {
		return
	}
	prev := a.JumpBackStack[len(a.JumpBackStack)-1]
	a.JumpBackStack = a.JumpBackStack[:len(a.JumpBackStack)-1]
	a.OpenFile(prev.File)
	if buf := a.ActiveBuffer(); buf != nil {
		buf.Cursor = editor.Pos{Line: maxInt(0, prev.Line-1), Col: 0}
		buf.EnsureVisible(a.editorViewportHeight())
	}
}

func (a *App) ApplyQuickFix() {
	diags := a.Diagnostics[a.ActiveFile]
	for _, d := range diags {
		if d.Code == "GO-IMPORT" {
			a.RunGoImports()
			return
		}
		if d.Fix != nil {
			if buf := a.ActiveBuffer(); buf != nil && d.Fix.Line-1 >= 0 && d.Fix.Line-1 < len(buf.Lines) {
				buf.PushUndo()
				buf.Lines[d.Fix.Line-1] = d.Fix.Replacement
				buf.Dirty = true
				a.reanalyzeActive()
				a.StatusMsg = "Applied Quick Fix: " + d.Fix.Title
				return
			}
		}
	}
	a.StatusMsg = "No automated quick fix on active file"
}

func (a *App) JumpFindMatch(delta int) {
	buf := a.ActiveBuffer()
	if buf == nil || a.FindQuery == "" {
		return
	}
	a.FindMatches = buf.FindAll(a.FindQuery)
	if len(a.FindMatches) == 0 {
		a.FindIdx = 0
		a.StatusMsg = fmt.Sprintf("Pattern not found: %q", a.FindQuery)
		return
	}

	cur := buf.Cursor
	n := len(a.FindMatches)
	wrapped := ""

	switch {
	case delta == 0:
		// Initial / or ? search from current cursor position.
		if a.SearchForward {
			found := -1
			for i, m := range a.FindMatches {
				if m.Line > cur.Line || (m.Line == cur.Line && m.Col >= cur.Col) {
					found = i
					break
				}
			}
			if found >= 0 {
				a.FindIdx = found
			} else {
				a.FindIdx = 0
				wrapped = " (wrapped to top)"
			}
		} else {
			found := -1
			for i := n - 1; i >= 0; i-- {
				m := a.FindMatches[i]
				if m.Line < cur.Line || (m.Line == cur.Line && m.Col+m.Length <= cur.Col) {
					found = i
					break
				}
			}
			if found >= 0 {
				a.FindIdx = found
			} else {
				a.FindIdx = n - 1
				wrapped = " (wrapped to bottom)"
			}
		}

	case delta > 0:
		// Search forward strictly after current cursor position.
		found := -1
		for i, m := range a.FindMatches {
			if m.Line > cur.Line || (m.Line == cur.Line && m.Col > cur.Col) {
				found = i
				break
			}
		}
		if found >= 0 {
			a.FindIdx = (found + delta - 1) % n
		} else {
			a.FindIdx = (delta - 1) % n
			wrapped = " (wrapped to top)"
		}

	default: // delta < 0
		// Search backward strictly before current cursor position.
		steps := -delta
		found := -1
		for i := n - 1; i >= 0; i-- {
			m := a.FindMatches[i]
			if m.Line < cur.Line || (m.Line == cur.Line && m.Col+m.Length <= cur.Col) {
				found = i
				break
			}
		}
		if found >= 0 {
			a.FindIdx = ((found-(steps-1))%n + n) % n
		} else {
			a.FindIdx = ((n-steps)%n + n) % n
			wrapped = " (wrapped to bottom)"
		}
	}

	m := a.FindMatches[a.FindIdx]
	buf.Cursor = editor.Pos{Line: m.Line, Col: m.Col}
	buf.EnsureVisible(a.editorViewportHeight())
	a.syncActiveWindowFromBuffer()
	a.StatusMsg = fmt.Sprintf("Match %d/%d for %q%s", a.FindIdx+1, n, a.FindQuery, wrapped)
}

// --- Goto File / Goto Symbol / Find References ---

func (a *App) OpenGotoFile() {
	a.Overlay = OverlayGotoFile
	a.OverlayQuery = ""
	a.OverlayIdx = 0
	a.PaletteItems = nil
	for _, f := range a.Files {
		rel := strings.TrimPrefix(f, a.ProjectRoot+"/")
		a.PaletteItems = append(a.PaletteItems, PaletteItem{
			ID:       "file:" + f,
			Label:    path.Base(f),
			Detail:   rel,
			Category: "File",
			FilePath: f,
		})
	}
}

func (a *App) OpenGotoSymbol() {
	a.Overlay = OverlayGotoSymbol
	a.OverlayQuery = ""
	a.OverlayIdx = 0
	a.PaletteItems = nil
	if a.Index != nil {
		for _, s := range a.Index.Symbols {
			a.PaletteItems = append(a.PaletteItems, PaletteItem{
				ID:       "sym:" + s.Name,
				Label:    s.Name,
				Detail:   fmt.Sprintf("%s · %s:%d", s.Kind, path.Base(s.FilePath), s.Line),
				Category: string(s.Kind),
				FilePath: s.FilePath,
				Line:     s.Line,
			})
		}
	}
}

func (a *App) filteredPaletteItems() []PaletteItem {
	q := strings.TrimSpace(a.OverlayQuery)
	if q == "" {
		return a.PaletteItems
	}
	type scoredPalette struct {
		item  PaletteItem
		score int
	}
	var scored []scoredPalette
	for _, it := range a.PaletteItems {
		if res := fuzzy.ScoreFields(q, it.Label, it.Detail, it.Category); res.Matched {
			scored = append(scored, scoredPalette{item: it, score: res.Score})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	out := make([]PaletteItem, len(scored))
	for i, s := range scored {
		out[i] = s.item
	}
	return out
}

func (a *App) executePaletteItem(it PaletteItem) {
	switch {
	case it.ID == "open-file" || strings.HasPrefix(it.ID, "file:"):
		a.OpenFile(it.FilePath)
	case strings.HasPrefix(it.ID, "sym:"):
		a.OpenFile(it.FilePath)
		if buf := a.ActiveBuffer(); buf != nil && it.Line > 0 {
			buf.Cursor = editor.Pos{Line: it.Line - 1, Col: 0}
			buf.EnsureVisible(a.editorViewportHeight())
		}
	case strings.HasPrefix(it.ID, "ref:"):
		if curBuf := a.ActiveBuffer(); curBuf != nil {
			a.JumpBackStack = append(a.JumpBackStack, struct {
				File string
				Line int
			}{curBuf.FilePath, curBuf.Cursor.Line + 1})
		}
		a.OpenFile(it.FilePath)
		if buf := a.ActiveBuffer(); buf != nil && it.Line > 0 {
			buf.Cursor = editor.Pos{Line: it.Line - 1, Col: maxInt(0, it.Col-1)}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
		}
	}
}

// OpenFindReferences searches every Go file in the project for exact occurrences of the symbol at cursor.
func (a *App) OpenFindReferences() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	word := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	if word == "" {
		a.StatusMsg = "Place cursor on a Go symbol to find references"
		return
	}
	refs := analysis.FindReferences(a.FS, a.ProjectRoot, word)
	if len(refs) == 0 {
		a.StatusMsg = fmt.Sprintf("No references found for %q", word)
		return
	}
	a.RefsSymbol = word
	a.Overlay = OverlayRefs
	a.OverlayQuery = ""
	a.OverlayIdx = 0
	a.PaletteItems = nil
	for i, r := range refs {
		a.PaletteItems = append(a.PaletteItems, PaletteItem{
			ID:       fmt.Sprintf("ref:%d", i),
			Label:    fmt.Sprintf("%s:%d", path.Base(r.FilePath), r.Line),
			Detail:   r.Preview,
			Category: "Ref",
			FilePath: r.FilePath,
			Line:     r.Line,
			Col:      r.Col,
		})
	}
	a.StatusMsg = fmt.Sprintf("Found %d references to %q", len(refs), word)
}

// JumpRelativeDeclaration hops to the previous (-1) or next (+1) func/method/type declaration in the active file.
func (a *App) JumpRelativeDeclaration(delta int) {
	buf := a.ActiveBuffer()
	if buf == nil || a.Index == nil {
		return
	}
	syms := a.Index.ByFile[buf.FilePath]
	var declLines []analysis.Symbol
	for _, s := range syms {
		if s.Kind == analysis.SymFunc || s.Kind == analysis.SymMethod || s.Kind == analysis.SymStruct || s.Kind == analysis.SymInterface || s.Kind == analysis.SymType {
			declLines = append(declLines, s)
		}
	}
	if len(declLines) == 0 {
		return
	}
	sort.Slice(declLines, func(i, j int) bool { return declLines[i].Line < declLines[j].Line })
	curLine := buf.Cursor.Line + 1
	var target *analysis.Symbol
	if delta > 0 {
		for i := range declLines {
			if declLines[i].Line > curLine {
				target = &declLines[i]
				break
			}
		}
		if target == nil {
			target = &declLines[0]
		}
	} else {
		for i := len(declLines) - 1; i >= 0; i-- {
			if declLines[i].Line < curLine {
				target = &declLines[i]
				break
			}
		}
		if target == nil {
			target = &declLines[len(declLines)-1]
		}
	}
	a.JumpBackStack = append(a.JumpBackStack, struct {
		File string
		Line int
	}{buf.FilePath, curLine})
	buf.Cursor = editor.Pos{Line: maxInt(0, target.Line-1), Col: maxInt(0, target.Col-1)}
	buf.Clamp()
	buf.EnsureVisible(a.editorViewportHeight())
	a.StatusMsg = fmt.Sprintf("Jumped to %s %s (%s:%d)", target.Kind, target.Name, path.Base(buf.FilePath), target.Line)
}

// --- Vimperator Jump Hints (Full Code Symbols + UI Controls) ---

func (a *App) ActivateVimperator() {
	var targets []vimperator.HintTarget
	lineHintNum := 0

	// 1. Collect 1-based numeric line hints (1, 2, 3, ...) and visible code token hints across every visible editor viewport.
	if a.Layout.EditorRect.W > 0 && a.Layout.EditorRect.H > 0 {
		if a.ZenMode {
			if buf := a.ActiveBuffer(); buf != nil {
				ed := a.Layout.EditorRect
				visH := a.editorViewportHeight()
				codeOriginCol := ed.X + a.zenGutterWidth()
				maxCodeScreenCol := ed.X + ed.W - 3
				winIDStr := strconv.Itoa(a.ActiveWinID)
				for i := 0; i < visH && buf.ScrollTop+i < len(buf.Lines); i++ {
					lineIdx := buf.ScrollTop + i
					screenRow := ed.Y + i
					lineHintNum++
					targets = append(targets, vimperator.HintTarget{
						Label:   strconv.Itoa(lineHintNum),
						Row:     screenRow,
						Col:     ed.X,
						Action:  vimperator.ActionJumpLine,
						Payload: winIDStr,
						Line:    lineIdx,
						IsLine:  true,
					})
					tokens := vimperator.ExtractVisibleCodeTokens(buf.Lines[lineIdx])
					for _, tok := range tokens {
						col := codeOriginCol + tok.DisplayCol
						if col < codeOriginCol || col >= maxCodeScreenCol {
							continue
						}
						targets = append(targets, vimperator.HintTarget{
							Row:        screenRow,
							Col:        col,
							Action:     vimperator.ActionJumpCode,
							Payload:    winIDStr,
							Line:       lineIdx,
							CodeCol:    tok.RawCol,
							DisplayCol: tok.DisplayCol,
							Symbol:     tok.Symbol,
							IsCode:     true,
						})
					}
				}
			}
		} else {
			a.syncActiveWindowFromBuffer()
			a.syncWMLayout()
			// Order active window first so line hint "1" always begins at the top visible line of the focused editor!
			allWins := a.allWindows()
			orderedWins := make([]*EditorWindow, 0, len(allWins))
			for _, w := range allWins {
				if w.ID == a.ActiveWinID {
					orderedWins = append(orderedWins, w)
				}
			}
			for _, w := range allWins {
				if w.ID != a.ActiveWinID {
					orderedWins = append(orderedWins, w)
				}
			}
			for _, win := range orderedWins {
				if a.WM != nil {
					if n := a.WM.FindByPaneID(editorPaneID(win.ID)); n == nil || !n.Visible {
						continue
					}
				}
				if win.Rect.W < 14 || win.Rect.H < 3 || win.FilePath == "" {
					continue
				}
				buf := a.Buffers[win.FilePath]
				if buf == nil {
					continue
				}
				visH := maxInt(1, win.Rect.H-2)
				gutterW := 8
				if a.Settings.LineNumbers == "off" {
					gutterW = 4
				}
				codeOriginCol := win.Rect.X + 1 + gutterW
				maxCodeScreenCol := win.Rect.X + win.Rect.W - 3
				winIDStr := strconv.Itoa(win.ID)
				for i := 0; i < visH && win.ScrollTop+i < len(buf.Lines); i++ {
					lineIdx := win.ScrollTop + i
					screenRow := win.Rect.Y + 1 + i
					lineHintNum++
					targets = append(targets, vimperator.HintTarget{
						Label:   strconv.Itoa(lineHintNum),
						Row:     screenRow,
						Col:     win.Rect.X + 1,
						Action:  vimperator.ActionJumpLine,
						Payload: winIDStr,
						Line:    lineIdx,
						IsLine:  true,
					})
					tokens := vimperator.ExtractVisibleCodeTokens(buf.Lines[lineIdx])
					for _, tok := range tokens {
						col := codeOriginCol + tok.DisplayCol
						if col < codeOriginCol || col >= maxCodeScreenCol {
							continue
						}
						targets = append(targets, vimperator.HintTarget{
							Row:        screenRow,
							Col:        col,
							Action:     vimperator.ActionJumpCode,
							Payload:    winIDStr,
							Line:       lineIdx,
							CodeCol:    tok.RawCol,
							DisplayCol: tok.DisplayCol,
							Symbol:     tok.Symbol,
							IsCode:     true,
						})
					}
				}
			}
		}
	}

	// 2. Include ONLY currently visible UI elements (and in Zen Mode, ONLY inline code lenses — no header/chrome!).
	// Both f and F highlight the exact same unified set of visible targets.
	for _, hb := range a.Hitboxes {
		if hb.Row < 0 || hb.Row >= a.Rows || hb.ColStart < 0 || hb.ColStart >= a.Cols {
			continue
		}
		if hb.Kind == "modal-body" {
			continue
		}
		fullPayload := hb.Kind + "|" + hb.Payload
		if a.ZenMode {
			// In Zen Mode, ONLY highlight visible lines, code tokens, and inline code lenses!
			if hb.Line <= 0 || !isInlineLensPayload(fullPayload) {
				continue
			}
		}
		var act vimperator.HintAction
		switch hb.Kind {
		case "tab":
			act = vimperator.ActionClickTab
		case "explorer":
			act = vimperator.ActionOpenExplorer
		case "btn-run":
			act = vimperator.ActionRunTarget
		case "btn-debug":
			act = vimperator.ActionDebugTarget
		case "btn-bench":
			act = vimperator.ActionBenchTarget
		case "btn-race":
			act = vimperator.ActionRaceTarget
		case "bottom-tab":
			act = vimperator.ActionBottomTab
		default:
			act = vimperator.ActionClickButton
		}
		targets = append(targets, vimperator.HintTarget{
			Row:     hb.Row,
			Col:     hb.ColStart,
			Action:  act,
			Payload: fullPayload,
			Line:    hb.Line,
			IsCode:  false,
		})
	}

	a.VimpTargets = vimperator.AssignLabels(targets)
	a.VimpPrefix = ""
	a.Overlay = OverlayVimperator
	if a.ZenMode {
		a.StatusMsg = fmt.Sprintf("HINTS (%d targets · lines 1-%d) — 1..N line · letters tokens & lenses · Enter after jump for Actions (Esc cancel)", len(a.VimpTargets), lineHintNum)
	} else {
		a.StatusMsg = fmt.Sprintf("HINTS (%d targets · lines 1-%d) — 1..N line · letters code/UI/lenses · Enter after jump for Actions (Esc cancel)", len(a.VimpTargets), lineHintNum)
	}
}

func firstNonWhitespaceCol(line string) int {
	for i := 0; i < len(line); i++ {
		if line[i] != ' ' && line[i] != '\t' {
			return i
		}
	}
	return 0
}

func (a *App) executeVimperatorTarget(t vimperator.HintTarget) {
	// 1. Numeric line target (1..N) -> jump cursor cleanly to first non-blank char on target line
	if t.Action == vimperator.ActionJumpLine || t.IsLine {
		if t.Payload != "" {
			if winID, err := strconv.Atoi(t.Payload); err == nil && winID != a.ActiveWinID {
				a.FocusWindow(winID)
			}
		}
		if buf := a.ActiveBuffer(); buf != nil && t.Line >= 0 && t.Line < len(buf.Lines) {
			a.JumpBackStack = append(a.JumpBackStack, struct {
				File string
				Line int
			}{buf.FilePath, buf.Cursor.Line + 1})
			a.Focus = "editor"
			buf.Anchor = nil
			if a.Vim != nil && (a.Vim.Mode == editor.VimVisual || a.Vim.Mode == editor.VimVisualLine) {
				a.Vim.Mode = editor.VimNormal
				a.VimMode = editor.VimNormal
			}
			buf.Cursor = editor.Pos{Line: t.Line, Col: firstNonWhitespaceCol(buf.Lines[t.Line])}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
			a.syncActiveWindowFromBuffer()
			a.StatusMsg = fmt.Sprintf("Jumped to line %d  [Enter: Quick Actions · V: Select Line]", t.Line+1)
		}
		return
	}

	// 2. Code token target -> jump cursor & highlight token cleanly (press Enter for Quick Actions: Def, Docs, Refs, Rename, Select...)
	if t.Action == vimperator.ActionJumpCode || t.Action == vimperator.ActionJumpCodeDef {
		if t.Payload != "" {
			if winID, err := strconv.Atoi(t.Payload); err == nil && winID != a.ActiveWinID {
				a.FocusWindow(winID)
			}
		}
		if buf := a.ActiveBuffer(); buf != nil {
			a.JumpBackStack = append(a.JumpBackStack, struct {
				File string
				Line int
			}{buf.FilePath, buf.Cursor.Line + 1})
			buf.Anchor = nil
			if a.Vim != nil && (a.Vim.Mode == editor.VimVisual || a.Vim.Mode == editor.VimVisualLine) {
				a.Vim.Mode = editor.VimNormal
				a.VimMode = editor.VimNormal
			}
			buf.Cursor = editor.Pos{Line: t.Line, Col: t.CodeCol}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
			a.syncActiveWindowFromBuffer()
			a.Focus = "editor"

			if doc := analysis.ResolveHover(a.FS, buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col, a.Index); doc != nil {
				a.StatusMsg = fmt.Sprintf("Selected `%s` · %s  [Enter / Space a: Actions · gd Def · K Docs]", t.Symbol, doc.Signature)
			} else {
				a.StatusMsg = fmt.Sprintf("Selected `%s` (Ln %d, Col %d)  [Enter / Space a: Actions · gd Def · K Docs]", t.Symbol, t.Line+1, t.CodeCol+1)
			}
		}
		return
	}

	// 3. UI Element / Lens target -> click / focus / execute target
	parts := strings.SplitN(t.Payload, "|", 2)
	if len(parts) == 2 {
		a.executeHitbox(Hitbox{Kind: parts[0], Payload: parts[1], Line: t.Line})
	}
}

// --- Full-Viewport ANSI Frame Renderer ---

func (a *App) editorViewportHeight() int {
	if a.ZenMode {
		if a.Layout.EditorRect.H < 1 {
			return 1
		}
		return a.Layout.EditorRect.H
	}
	if win := a.activeWindow(); win != nil && win.Rect.H > 2 {
		return win.Rect.H - 2
	}
	h := a.Layout.EditorRect.H - 2
	if h < 1 {
		return 1
	}
	return h
}

func (a *App) composeTiledCanvas() *ui.Canvas {
	a.syncWMLayout()
	if a.canvas == nil {
		a.canvas = ui.NewCanvas(a.Cols, a.Rows)
	} else {
		a.canvas.Reset(a.Cols, a.Rows)
	}
	canvas := a.canvas

	// 1. Top Header Bar (Row 0)
	canvas.BlitRow(0, 0, a.Cols, a.renderHeaderBar(), "")

	// 2. Tabbed / Stacked container header decorations
	for _, dc := range a.WM.DecoratedContainers() {
		ui.RenderContainerDeco(canvas, dc, a.WM.Focused(), a.addHitbox)
	}

	// 3. Paint all visible tiled panes, then floating panes on top in strict z-order
	a.syncActiveWindowFromBuffer()
	totalWins := a.WindowCount()
	shown := a.WM.Shown()
	if len(shown) == 0 {
		bodyArea := ui.Rect{X: 0, Y: 1, W: maxInt(40, a.Cols), H: maxInt(14, a.Rows-2)}
		a.renderEmptyWorkspace(canvas, bodyArea)
	}
	for _, node := range shown {
		if !node.Leaf() || node.WinRect.W <= 0 || node.WinRect.H <= 0 {
			continue
		}
		isFloat := a.WM.IsFloating(node)
		bg := ""
		if isFloat {
			if a.wmFloatHitboxStart < 0 {
				a.wmFloatHitboxStart = len(a.Hitboxes)
			}
			bg = "\x1b[48;5;234m"
			canvas.FillRect(node.WinRect, bg)
		}
		var lines []string
		switch node.Pane.Kind {
		case "sidebar":
			lines = a.renderSidebar(node.WinRect)
		case "bottom":
			lines = a.renderBottomPanel(node.WinRect)
		case "tasks":
			lines = a.renderTasksPane(node.WinRect)
		case "editor":
			if win := a.findWindowByPaneID(node.Pane.ID); win != nil {
				win.Rect = node.WinRect
				winIdx := a.windowDisplayIndex(win.ID)
				lines = a.renderWindowPane(win, winIdx, totalWins)
			}
		}
		canvas.Blit(node.WinRect, lines, bg)
		if isFloat && node.WinRect.W >= 6 && node.WinRect.H >= 4 {
			// Subtle mouse resize grip in bottom-right corner of floating windows
			canvas.BlitRow(node.WinRect.X+node.WinRect.W-1, node.WinRect.Y+node.WinRect.H-1, 1, "\x1b[38;5;81m◢\x1b[0m", bg)
		}
	}

	// 4. Bottom Status Bar
	canvas.BlitRow(0, a.Rows-1, a.Cols, a.renderStatusBar(), "")
	return canvas
}

// RenderFrame renders the full-viewport CharmIDE TUI into an ANSI frame string.
func (a *App) RenderFrame() string {
	a.Hitboxes = a.Hitboxes[:0]
	a.wmFloatHitboxStart = -1

	var out strings.Builder
	if a.ZenMode {
		a.Layout = ComputeZenLayout(a.Cols, a.Rows)
		rows := make([]string, a.Rows)
		for i := range rows {
			rows[i] = strings.Repeat(" ", a.Cols)
		}
		rows[0] = a.renderZenHeader()
		zenRows := a.renderZenEditor(a.Layout.EditorRect)
		leftPad := strings.Repeat(" ", maxInt(0, a.Layout.EditorRect.X))
		for i := 0; i < len(zenRows) && a.Layout.EditorRect.Y+i < a.Rows-1; i++ {
			rows[a.Layout.EditorRect.Y+i] = leftPad + zenRows[i]
		}
		rows[a.Rows-1] = a.renderZenStatusBar()

		for i, line := range rows {
			out.WriteString(fmt.Sprintf("\x1b[%d;1H", i+1))
			if i == len(rows)-1 {
				out.WriteString(FitANSI(line, maxInt(1, a.Cols-1)))
			} else {
				out.WriteString(FitANSI(line, a.Cols))
			}
		}
	} else {
		out.WriteString(a.composeTiledCanvas().RenderANSI())
	}

	// 5. Transient Overlays (Command Menu, Pickers, Settings, Vimperator Hints) drawn cleanly on top
	if a.Overlay != OverlayNone {
		out.WriteString(a.renderOverlay())
	} else if a.HelixLeader != "" {
		out.WriteString(a.renderHelixHintWindow())
	} else if a.Vim != nil && a.Vim.PendingReg {
		out.WriteString(a.renderVimRegisterHintWindow())
	}

	return out.String()
}

// Render writes the rendered frame through OutputCallbacks.Write wrapped in DEC Synchronized Output
// so rapid async progress ticks never tear or flicker in xterm.js.
// In standard tiled view without overlays, it emits only changed rows via framebuffer diffing.
func (a *App) Render() {
	hasOverlay := a.Overlay != OverlayNone || a.HelixLeader != "" || (a.Vim != nil && a.Vim.PendingReg)
	if !a.ZenMode && !hasOverlay {
		a.Hitboxes = a.Hitboxes[:0]
		a.wmFloatHitboxStart = -1
		cur := a.composeTiledCanvas()

		var payload string
		if !a.prevHadOverlay && a.prevCanvasValid && a.prevCanvas != nil && a.prevCanvas.Cols == a.Cols && a.prevCanvas.Rows == a.Rows {
			payload = cur.RenderDiffANSI(a.prevCanvas)
		} else {
			payload = cur.RenderANSI()
		}
		a.prevHadOverlay = false
		if a.prevCanvas == nil {
			a.prevCanvas = ui.NewCanvas(a.Cols, a.Rows)
		}
		a.canvas, a.prevCanvas = a.prevCanvas, a.canvas
		a.prevCanvasValid = true
		if payload != "" {
			a.write("\x1b[?2026h" + payload + "\x1b[?2026l")
		}
		return
	}

	a.prevCanvasValid = false
	a.prevHadOverlay = hasOverlay
	a.write("\x1b[?2026h" + a.RenderFrame() + "\x1b[?2026l")
}

func (a *App) renderHeaderBar() string {
	var b strings.Builder
	col := 0
	writeSeg := func(styled string, kind, payload string) {
		w := VisibleWidth(styled)
		if kind != "" {
			a.addHitbox(0, col, col+w-1, kind, payload, 0)
		}
		b.WriteString(styled)
		col += w
	}

	th := currentTheme()
	writeSeg(th.BrandBadge+" ◆ \x1b[0m ", "", "")

	// Compute right-aligned quick action buttons FIRST so numbered tabs fit cleanly
	type btn struct {
		label   string
		kind    string
		payload string
	}
	buttons := []btn{
		{ui.Badge("▶ Run", ui.VariantSuccess), "btn-run", ""},
		{ui.Badge("◆ Debug", ui.VariantInfo), "btn-debug", ""},
		{"\x1b[48;5;237;38;5;114m Zen \x1b[0m", "btn-zen", ""},
		{"\x1b[48;5;237;38;5;220m ⚙ Cfg \x1b[0m", "btn-settings", ""},
		{"\x1b[1;48;5;135;38;5;231m : Cmd \x1b[0m", "btn-cmd", ""},
	}
	rightWidth := 0
	for _, bt := range buttons {
		rightWidth += VisibleWidth(bt.label) + 1
	}

	// Numbered open file tabs (1:main.go, 2:calculator.go...) via unified scrollable ui.RenderTabBar
	maxTabsCol := a.Cols - rightWidth - 2
	tabItems := make([]ui.TabItem, 0, len(a.OpenTabs))
	for idx, fp := range a.OpenTabs {
		name := fmt.Sprintf("%d:%s", idx+1, path.Base(fp))
		if buf, ok := a.Buffers[fp]; ok && buf.Dirty {
			name += "●"
		}
		_, hinted := a.uiHintFor("tab", fp)
		tabItems = append(tabItems, ui.TabItem{
			ID:          fp,
			Label:       name,
			Kind:        "tab",
			Active:      fp == a.ActiveFile,
			Focused:     a.Focus == "editor",
			Hinted:      hinted,
			ActiveStyle: th.TabActive,
			IdleStyle:   th.TabInactive,
		})
	}
	if tabStr, nextCol := ui.RenderTabBar(0, col, maxTabsCol, tabItems, " ", a.addHitbox); tabStr != "" {
		b.WriteString(tabStr)
		col = nextCol
	}

	pad := a.Cols - col - rightWidth
	if pad > 0 {
		b.WriteString(strings.Repeat(" ", pad))
		col += pad
	}
	for _, bt := range buttons {
		if col+VisibleWidth(bt.label) <= a.Cols {
			writeSeg(bt.label, bt.kind, bt.payload)
			b.WriteString(" ")
			col++
		}
	}
	return FitANSI(b.String(), a.Cols)
}

func (a *App) renderSidebar(r Rect) []string {
	if a.SidebarTab == "git" {
		return a.renderGitSidebar(r)
	}
	th := currentTheme()
	border := th.BorderInactive
	if a.Focus == "explorer" || a.Focus == "outline" {
		if a.isWindowMode() {
			border = "\x1b[38;5;81m"
		} else {
			border = th.BorderActive
		}
	}
	title := a.renderSidebarHeaderTabs(r, "project")
	rightCtrl := a.windowRightControls("explorer", "explorer", "wm-close", "sidebar", r.Y, r.X, r.W)
	lines := make([]string, r.H)
	lines[0] = ui.BoxTopWithRight(title, rightCtrl, r.W, border)

	fileSlots, outlineSlots := a.sidebarSlotCounts(r)
	if len(a.Files) > 0 {
		a.ExplorerIdx = clampInt(a.ExplorerIdx, 0, len(a.Files)-1)
		maxScroll := maxInt(0, len(a.Files)-maxInt(1, fileSlots))
		a.ExplorerScroll = clampInt(a.ExplorerScroll, 0, maxScroll)
	} else {
		a.ExplorerScroll = 0
	}

	row := 1
	for slot := 0; slot < fileSlots && row < r.H-1; slot++ {
		i := a.ExplorerScroll + slot
		if i < len(a.Files) {
			fp := a.Files[i]
			rel := strings.TrimPrefix(fp, a.ProjectRoot+"/")
			icon := "\x1b[38;5;81m▸\x1b[0m "
			if strings.HasSuffix(fp, "_test.go") {
				icon = "\x1b[38;5;214m★\x1b[0m "
			} else if strings.HasSuffix(fp, "main.go") {
				icon = "\x1b[38;5;114m▶\x1b[0m "
			}
			hintLbl, hinted := a.uiHintFor("explorer", fp)
			hintBadge := ""
			if hinted {
				hintBadge = a.formatHintBadge(hintLbl, false)
			}
			selected := (a.Focus == "explorer" && i == a.ExplorerIdx) || fp == a.ActiveFile
			focused := a.Focus == "explorer" && i == a.ExplorerIdx
			label := ui.ListRow(" "+icon+rel, rel, r.W-2, selected, focused, hinted, hintBadge)
			a.addHitbox(r.Y+row, r.X+1, r.X+r.W-2, "explorer", fp, 0)
			lines[row] = ui.BoxRow(label, r.W, border)
		} else {
			lines[row] = ui.BoxRow("", r.W, border)
		}
		row++
	}

	// AST Symbol Outline section via ui.RenderSectionHeader + ui.ListRow
	if outlineSlots > 0 && row < r.H-1 {
		syms := a.activeOutlineSymbols()
		if len(syms) > 0 {
			a.OutlineIdx = clampInt(a.OutlineIdx, 0, len(syms)-1)
			maxOutScroll := maxInt(0, len(syms)-maxInt(1, outlineSlots))
			a.OutlineScroll = clampInt(a.OutlineScroll, 0, maxOutScroll)
		} else {
			a.OutlineScroll = 0
		}
		outHintBadge := ""
		if hintLbl, ok := a.uiHintFor("panel-focus", "outline"); ok {
			outHintBadge = a.formatHintBadge(hintLbl, false)
		}
		lines[row] = ui.RenderSectionHeader(r, row, border, ui.SectionHeaderSpec{
			Title:     "OUTLINE",
			Count:     len(syms),
			ShowCount: true,
			Expanded:  true,
			Focused:   a.Focus == "outline",
			Kind:      "panel-focus",
			Payload:   "outline",
			HintBadge: outHintBadge,
		}, a.addHitbox)
		row++
		for slot := 0; row < r.H-1; slot++ {
			i := a.OutlineScroll + slot
			if i < len(syms) {
				s := syms[i]
				badge := "\x1b[38;5;117mf\x1b[0m"
				if s.Kind == analysis.SymStruct {
					badge = "\x1b[38;5;222mS\x1b[0m"
				} else if s.Kind == analysis.SymMethod {
					badge = "\x1b[38;5;141mM\x1b[0m"
				}
				hintLbl, hinted := a.uiHintFor("outline", s.Name)
				hintBadge := ""
				if hinted {
					hintBadge = a.formatHintBadge(hintLbl, false)
				}
				styled := fmt.Sprintf(" %s %s \x1b[38;5;243m:%d\x1b[0m", badge, s.Name, s.Line)
				plain := fmt.Sprintf("%s :%d", s.Name, s.Line)
				if !hinted {
					plain = fmt.Sprintf(" %s %s :%d", badge, s.Name, s.Line)
				}
				entry := ui.ListRow(styled, plain, r.W-2, a.Focus == "outline" && i == a.OutlineIdx, true, hinted, hintBadge)
				a.addHitbox(r.Y+row, r.X+1, r.X+r.W-2, "outline", s.Name, s.Line)
				lines[row] = ui.BoxRow(entry, r.W, border)
			} else {
				lines[row] = ui.BoxRow("", r.W, border)
			}
			row++
		}
	}

	symCount := 0
	if a.Index != nil {
		symCount = len(a.Index.Symbols)
	}
	footer := fmt.Sprintf(" \x1b[38;5;245m%d files · %d syms\x1b[0m ", len(a.Files), symCount)
	if a.Focus == "explorer" && len(a.Files) > 0 {
		footer = fmt.Sprintf(" \x1b[38;5;141m%d/%d\x1b[38;5;245m · j/k · m max\x1b[0m ", a.ExplorerIdx+1, len(a.Files))
	}
	lines[r.H-1] = ui.BoxBottom(footer, r.W, border)
	return lines
}

// --- Distraction-Free Zen Mode Renderer ---

func (a *App) renderZenHeader() string {
	ed := a.Layout.EditorRect
	leftPad := strings.Repeat(" ", maxInt(0, ed.X))
	rel := "No file"
	dirty := ""
	if buf := a.ActiveBuffer(); buf != nil {
		rel = strings.TrimPrefix(buf.FilePath, a.ProjectRoot+"/")
		if buf.Dirty {
			dirty = " \x1b[38;5;214m●\x1b[0m"
		}
	}
	tabInfo := ""
	if len(a.OpenTabs) > 1 {
		tabInfo = fmt.Sprintf("  \x1b[38;5;240m[%d/%d]\x1b[0m", a.ActiveTabIndex()+1, len(a.OpenTabs))
	}
	left := fmt.Sprintf(" \x1b[38;5;246m%s\x1b[0m%s%s", rel, dirty, tabInfo)
	exitBtn := "\x1b[38;5;242m Exit Zen (:zen) \x1b[0m"
	gap := ed.W - VisibleWidth(left) - VisibleWidth(exitBtn)
	if gap < 1 {
		gap = 1
	}
	exitCol := ed.X + VisibleWidth(left) + gap
	a.addHitbox(0, exitCol, exitCol+VisibleWidth(exitBtn)-1, "btn-zen", "", 0)
	return FitANSI(leftPad+left+strings.Repeat(" ", gap)+exitBtn, a.Cols)
}

func (a *App) renderZenEditor(r Rect) []string {
	buf := a.ActiveBuffer()
	lines := make([]string, r.H)
	var selStartPos, selEndPos editor.Pos
	hasSel := false
	targetByLine := make(map[int]analysis.RunTarget)
	scrollLeft := 0
	if buf != nil {
		selStartPos, selEndPos, hasSel = buf.SelectionBounds()
		for _, rt := range a.RunTargets[buf.FilePath] {
			targetByLine[rt.Line] = rt
		}
		codeAreaW := maxInt(1, r.W-a.zenGutterWidth())
		scrollLeft = buf.ScrollLeft
		if buf.Cursor.Line >= 0 && buf.Cursor.Line < len(buf.Lines) {
			curDispCol := byteColToDisplayCol(buf.Lines[buf.Cursor.Line], buf.Cursor.Col, currentTabWidth())
			if curDispCol < scrollLeft {
				scrollLeft = curDispCol
			} else if curDispCol >= scrollLeft+codeAreaW {
				scrollLeft = curDispCol - codeAreaW + 1
			}
		}
		if scrollLeft < 0 {
			scrollLeft = 0
		}
		buf.ScrollLeft = scrollLeft
	}
	codeHintsByLine := a.collectInlineCodeHints()
	lensHints := a.collectInlineLensHints()

	for i := 0; i < r.H; i++ {
		screenRow := r.Y + i
		if buf == nil || buf.ScrollTop+i >= len(buf.Lines) {
			lines[i] = strings.Repeat(" ", r.W)
			continue
		}
		lineIdx := buf.ScrollTop + i
		lineNum := lineIdx + 1
		gutter, gutterW := a.formatZenGutter(lineIdx, buf.Cursor.Line)
		if hintLbl, ok := a.lineHintFor(a.ActiveWinID, lineIdx); ok {
			gutter = a.formatLineHintGutter(buf.FilePath, lineNum, " ", hintLbl, true)
		}

		sCol, eCol := -1, -1
		if hasSel && lineIdx >= selStartPos.Line && lineIdx <= selEndPos.Line {
			if lineIdx == selStartPos.Line {
				sCol = selStartPos.Col
			} else {
				sCol = 0
			}
			if lineIdx == selEndPos.Line {
				eCol = selEndPos.Col
			} else {
				eCol = len(buf.Lines[lineIdx])
			}
		}

		showCur := a.Focus == "editor" && a.Overlay == OverlayNone && lineIdx == buf.Cursor.Line
		showTokHighlight := a.Focus == "editor" && !hasSel && (a.Overlay == OverlayNone || a.Overlay == OverlayCodeActions || a.Overlay == OverlayRename)
		tokStart, tokEnd := -1, -1
		matchWord := ""
		if showTokHighlight && buf.Cursor.Line >= 0 && buf.Cursor.Line < len(buf.Lines) {
			if w, ts, te := analysis.TokenBoundsAt(buf.Lines[buf.Cursor.Line], 0, buf.Cursor.Col); w != "" {
				matchWord = w
				if lineIdx == buf.Cursor.Line {
					tokStart, tokEnd = ts, te
				}
			}
		}
		var lineHints map[int]InlineHint
		if codeHintsByLine != nil {
			lineHints = codeHintsByLine[lineIdx]
		}
		codeStyled := HighlightLineWithContext(buf.FilePath, buf.Lines[lineIdx], sCol, eCol, tokStart, tokEnd, matchWord, buf.Cursor.Col, showCur, a.FindQuery, lineHints)
		if scrollLeft > 0 {
			codeStyled = ui.SliceANSI(codeStyled, scrollLeft, maxInt(1, r.W-gutterW))
		}

		// Inline clickable & Vimperator-hintable code lenses in Zen Mode
		lensStr := ""
		if rt, ok := targetByLine[lineNum]; ok && a.Settings.ShowCodeLenses && r.W >= 40 && scrollLeft == 0 {
			codeW := VisibleWidth(codeStyled)
			lensStartCol := r.X + gutterW + codeW + 2
			lensTag := func(kind, name string, bgCode int) string {
				if lensHints == nil {
					return ""
				}
				if lbl, ok := lensHints[fmt.Sprintf("%d|%s|%s", lineNum, kind, name)]; ok {
					return a.formatColorBadge(lbl, bgCode, "")
				}
				return ""
			}
			switch rt.Kind {
			case analysis.TargetMain:
				runBadge := lensTag("btn-run", rt.Name, 40) + "\x1b[1;48;5;22;38;5;120m ▶ Run \x1b[0m"
				dbgBadge := lensTag("btn-debug", rt.Name, 45) + "\x1b[1;48;5;24;38;5;81m ◆ Debug \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+6, "btn-run", rt.Name, lineNum)
				if analysis.IsHTTPFile(buf.FilePath) {
					lensStr = "  " + runBadge
				} else {
					a.addHitbox(screenRow, lensStartCol+8, lensStartCol+16, "btn-debug", rt.Name, lineNum)
					lensStr = "  " + runBadge + " " + dbgBadge
				}
			case analysis.TargetTest:
				runBadge := lensTag("btn-run", rt.Name, 40) + "\x1b[1;48;5;22;38;5;120m ▶ Run \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+6, "btn-run", rt.Name, lineNum)
				if rt.HasRace {
					raceBadge := lensTag("btn-race", rt.Name, 203) + "\x1b[1;48;5;52;38;5;203m ⚑ Race \x1b[0m"
					a.addHitbox(screenRow, lensStartCol+8, lensStartCol+15, "btn-race", rt.Name, lineNum)
					lensStr = "  " + runBadge + " " + raceBadge
				} else {
					lensStr = "  " + runBadge
				}
			case analysis.TargetBench:
				benchBadge := lensTag("btn-bench", rt.Name, 214) + "\x1b[1;48;5;94;38;5;221m ★ Bench \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+8, "btn-bench", rt.Name, lineNum)
				lensStr = "  " + benchBadge
			case analysis.TargetFuzz:
				fuzzBadge := lensTag("btn-fuzz", rt.Name, 177) + "\x1b[1;48;5;54;38;5;183m ◈ Fuzz \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+7, "btn-fuzz", rt.Name, lineNum)
				lensStr = "  " + fuzzBadge
			case analysis.TargetExample:
				exBadge := lensTag("btn-run", rt.Name, 40) + "\x1b[1;48;5;22;38;5;120m ▶ Example \x1b[0m"
				a.addHitbox(screenRow, lensStartCol, lensStartCol+10, "btn-run", rt.Name, lineNum)
				lensStr = "  " + exBadge
			}
		}

		lines[i] = FitANSI(gutter+codeStyled+lensStr, r.W)
	}
	return lines
}

func (a *App) renderZenStatusBar() string {
	ed := a.Layout.EditorRect
	leftPad := strings.Repeat(" ", maxInt(0, ed.X))
	mode := a.VimMode
	if a.Vim != nil {
		mode = a.Vim.Mode
	}
	modeStr := "\x1b[38;5;114mZEN · NORMAL\x1b[0m"
	switch mode {
	case editor.VimInsert:
		modeStr = "\x1b[38;5;81mZEN · INSERT\x1b[0m"
	case editor.VimVisual:
		modeStr = "\x1b[38;5;214mZEN · VISUAL\x1b[0m"
	case editor.VimVisualLine:
		modeStr = "\x1b[38;5;214mZEN · V-LINE\x1b[0m"
	case editor.VimDebug:
		modeStr = "\x1b[1;38;5;203mZEN · DEBUG (RO)\x1b[0m"
	}
	pendStr := ""
	if a.Vim != nil {
		if pend := a.Vim.PendingSummary(); pend != "" {
			pendStr = fmt.Sprintf("  \x1b[1;38;5;220m%s\x1b[0m", pend)
		}
	}
	msgStr := ""
	if a.StatusMsg != "" {
		msgStr = "  \x1b[38;5;244m" + a.StatusMsg + "\x1b[0m"
	}
	posInfo := "Ln 1, Col 1"
	if buf := a.ActiveBuffer(); buf != nil {
		posInfo = fmt.Sprintf("Ln %d, Col %d", buf.Cursor.Line+1, buf.Cursor.Col+1)
	}
	left := " " + modeStr + a.gitZenSummary() + a.renderBgJobsZenStatus() + a.renderDocScanZenStatus() + pendStr + msgStr
	right := fmt.Sprintf("\x1b[38;5;242m%s  ·  :zen / Space Z to exit\x1b[0m ", posInfo)
	rightW := VisibleWidth(right)
	maxLeft := ed.W - rightW - 1
	if maxLeft < 8 {
		right = fmt.Sprintf("\x1b[38;5;242m%s\x1b[0m ", posInfo)
		rightW = VisibleWidth(right)
		maxLeft = ed.W - rightW - 1
	}
	if maxLeft > 0 && VisibleWidth(left) > maxLeft {
		left = FitANSI(left, maxLeft)
	}
	gap := ed.W - VisibleWidth(left) - rightW
	if gap < 1 {
		gap = 1
	}
	return FitANSI(leftPad+left+strings.Repeat(" ", gap)+right, a.Cols)
}

func (a *App) renderBottomPanel(r Rect) []string {
	border := "\x1b[38;5;240m"
	if a.Focus == "bottom" {
		if a.isWindowMode() {
			border = "\x1b[38;5;81m"
		} else {
			border = "\x1b[38;5;141m"
		}
	}

	// Build clickable bottom tab header via ui.RenderTabBar
	probCount := 0
	for _, list := range a.Diagnostics {
		probCount += len(list)
	}
	rawTabs := []struct {
		id    string
		label string
	}{
		{"problems", fmt.Sprintf("Problems(%d)", probCount)},
		{"debugger", "Debugger"},
		{"profiler", "Profiler/Flame"},
		{"tests", "Tests/Bench/Race"},
		{"terminal", "Terminal"},
		{"output", "Output"},
	}

	var tabItems []ui.TabItem
	for _, tb := range rawTabs {
		hintLbl, hinted := a.uiHintFor("bottom-tab", tb.id)
		hintBadge := ""
		// When maximized (r.Y <= 1), there is no border row above for ▼, so render the badge inline!
		if hinted && r.Y <= 1 {
			hintBadge = a.formatHintBadge(hintLbl, false)
		}
		tabItems = append(tabItems, ui.TabItem{
			ID:          tb.id,
			Label:       tb.label,
			Kind:        "bottom-tab",
			Active:      a.BottomTab == tb.id,
			Focused:     true,
			Hinted:      hinted,
			HintBadge:   hintBadge,
			ActiveStyle: ui.VariantANSI(ui.VariantPrimary),
			IdleStyle:   "\x1b[38;5;248m",
		})
	}
	tabBarStr, _ := ui.RenderTabBar(r.Y, r.X+2, r.X+r.W-10, tabItems, " ", a.addHitbox)

	lines := make([]string, r.H)
	rightCtrl := a.windowRightControls("bottom", "bottom", "wm-close", "bottom", r.Y, r.X, r.W)
	lines[0] = ui.BoxTopWithRight(tabBarStr, rightCtrl, r.W, border)

	innerW := r.W - 2
	innerH := r.H - 2
	var body []string
	bottomFooter := ""

	switch a.BottomTab {
	case "problems":
		body, bottomFooter = a.renderProblemsBody(r.Y+1, r.X+1, innerW, innerH)
	case "debugger":
		body, bottomFooter = a.renderDebuggerBody(r.Y+1, r.X+1, innerW, innerH)
	case "profiler":
		body = a.renderProfilerBody(r.Y+1, r.X+1, innerW, innerH)
	case "tests":
		body = a.renderTestsBody(r.Y+1, r.X+1, innerW, innerH)
	case "terminal":
		body = a.renderEmbeddedTermBody(innerW, innerH)
	default:
		allOut := a.OutputLines
		for _, kind := range []string{"run", "build", "shell", "disasm", "http"} {
			if j := a.activeBgJob(kind); j != nil {
				allOut = append([]string{a.renderBgJobPanelBanner(j)}, allOut...)
				break
			}
		}
		maxOff := maxInt(0, len(allOut)-innerH)
		off := clampInt(a.bottomScrollOffset("output"), 0, maxOff)
		a.setBottomScrollOffset("output", off)
		if off < len(allOut) {
			end := minInt(len(allOut), off+innerH)
			body = allOut[off:end]
		}
		if len(allOut) > innerH {
			bottomFooter = fmt.Sprintf(" \x1b[38;5;245mOutput %d-%d/%d · j/k scroll · m max\x1b[0m ", off+1, minInt(len(allOut), off+innerH), len(allOut))
		}
	}

	if bottomFooter == "" && a.Focus == "bottom" {
		bottomFooter = " \x1b[38;5;245mj/k scroll · [/] tabs · m max · Esc editor\x1b[0m "
	}

	for i := 0; i < innerH; i++ {
		content := ""
		if i < len(body) {
			content = body[i]
		}
		lines[i+1] = BoxRow(content, r.W, border)
	}
	lines[r.H-1] = BoxBottom(bottomFooter, r.W, border)
	return lines
}

func (a *App) renderProblemsBody(startRow, startCol, width, height int) ([]string, string) {
	diags := a.allDiagnostics()
	if len(diags) == 0 {
		return []string{" \x1b[38;5;114m✓ No problems found.\x1b[0m"}, ""
	}
	a.ProblemsIdx = clampInt(a.ProblemsIdx, 0, len(diags)-1)
	maxScroll := maxInt(0, len(diags)-maxInt(1, height))
	a.ProblemsScroll = clampInt(a.ProblemsScroll, 0, maxScroll)

	var out []string
	end := minInt(len(diags), a.ProblemsScroll+height)
	for i := a.ProblemsScroll; i < end; i++ {
		d := diags[i]
		sev := "\x1b[38;5;214mWARN \x1b[0m"
		if d.Severity == analysis.SevError {
			sev = "\x1b[1;38;5;196mERROR\x1b[0m"
		} else if d.Severity == analysis.SevInfo {
			sev = "\x1b[38;5;81mINFO \x1b[0m"
		}
		idxPayload := strconv.Itoa(i)
		hintLbl, hinted := a.uiHintFor("problem", idxPayload)
		hintBadge := ""
		if hinted {
			hintBadge = a.formatHintBadge(hintLbl, false)
		}
		styled := fmt.Sprintf(" %s \x1b[38;5;141m[%s]\x1b[0m %s:%d  %s", sev, d.Code, path.Base(d.FilePath), d.Line, d.Message)
		plain := fmt.Sprintf("[%s] %s:%d  %s", d.Code, path.Base(d.FilePath), d.Line, d.Message)
		if !hinted {
			plain = fmt.Sprintf(" ▶ [%s] %s:%d  %s", d.Code, path.Base(d.FilePath), d.Line, d.Message)
		}
		rowText := ui.ListRow(styled, plain, width, a.Focus == "bottom" && i == a.ProblemsIdx, true, hinted, hintBadge)
		a.addHitbox(startRow+(i-a.ProblemsScroll), startCol, startCol+width-1, "problem", idxPayload, 0)
		out = append(out, rowText)
	}
	footer := fmt.Sprintf(" \x1b[38;5;141m%d/%d\x1b[38;5;245m · Enter jump · Esc editor\x1b[0m ", a.ProblemsIdx+1, len(diags))
	return out, footer
}

func (a *App) renderDebuggerBody(startRow, startCol, width, height int) ([]string, string) {
	var out []string
	// Toolbar Row
	var tb strings.Builder
	col := startCol
	addBtn := func(styled, kind, payload string) {
		if hintLbl, ok := a.uiHintFor(kind, payload); ok {
			styled = a.formatHintBadge(hintLbl, false) + styled
		}
		w := VisibleWidth(styled)
		a.addHitbox(startRow, col, col+w-1, kind, payload, 0)
		tb.WriteString(styled + " ")
		col += w + 1
	}
	addBtn("\x1b[1;48;5;22;38;5;120m ▶ c:Cont \x1b[0m", "dbg-action", "continue")
	addBtn("\x1b[48;5;237;38;5;81m ↷ n:Next \x1b[0m", "dbg-action", "over")
	addBtn("\x1b[48;5;237;38;5;81m ↓ s:Step \x1b[0m", "dbg-action", "into")
	addBtn("\x1b[48;5;237;38;5;81m ↑ o:Out \x1b[0m", "dbg-action", "out")
	addBtn("\x1b[48;5;237;38;5;117m ⇥ C:Cursor \x1b[0m", "dbg-action", "runtocursor")
	addBtn("\x1b[48;5;237;38;5;214m ↶ r:Back \x1b[0m", "dbg-action", "back")
	addBtn("\x1b[48;5;237;38;5;196m ● b:Brk \x1b[0m", "dbg-action", "break")
	addBtn("\x1b[48;5;52;38;5;203m ■ x:Stop \x1b[0m", "dbg-action", "stop")

	activeView := "stack"
	consoleLabel := "Console"
	if a.Debug != nil {
		activeView = a.Debug.ActiveSubView
		if a.Debug.BackendName != "" && a.Debug.BackendName != "unavailable" {
			consoleLabel = "Console(" + a.Debug.BackendName + ")"
		}
	}
	for _, sv := range []struct{ id, label string }{
		{"stack", "Stack+Vars"},
		{"vars", "Tree Vars"},
		{"goroutines", "Goroutines"},
		{"watches", "Watches"},
		{"console", consoleLabel},
	} {
		st := "\x1b[48;5;236;38;5;250m " + sv.label + " \x1b[0m"
		if activeView == sv.id {
			st = "\x1b[1;48;5;62;38;5;231m " + sv.label + " \x1b[0m"
		}
		addBtn(st, "dbg-view", sv.id)
	}
	out = append(out, tb.String())

	if dj := a.activeBgJob("debug"); dj != nil {
		out = append(out, a.renderBgJobPanelBanner(dj))
		return out, ""
	}

	if a.Debug == nil {
		out = append(out, " \x1b[38;5;245mClick [◆ Debug] or run :debug (Space d) to start debugging.\x1b[0m")
		return out, ""
	}

	st := a.Debug.CurrentStep()
	fr := a.Debug.ActiveFrame()
	if st == nil || fr == nil {
		return out, ""
	}
	out = append(out, fmt.Sprintf(" \x1b[1;38;5;226mStep %d/%d:\x1b[0m %s", a.Debug.StepIdx+1, len(a.Debug.Steps), st.Note))

	switch a.Debug.ActiveSubView {
	case "console":
		maxLogRows := maxInt(1, height-3)
		logs := a.Debug.ConsoleLog
		maxOff := maxInt(0, len(logs)-maxLogRows)
		off := clampInt(a.bottomScrollOffset("dbg-console"), 0, maxOff)
		a.setBottomScrollOffset("dbg-console", off)
		end := len(logs) - off
		startIdx := maxInt(0, end-maxLogRows)
		for i := startIdx; i < end; i++ {
			out = append(out, " "+logs[i])
		}
		promptTag := a.Debug.BackendName
		if promptTag == "" {
			promptTag = "dlv"
		}
		cursorBlock := "\x1b[48;5;240;38;5;255m \x1b[0m"
		if a.Focus == "bottom" {
			cursorBlock = "\x1b[48;5;81;38;5;16m \x1b[0m"
		}
		var promptRow string
		if off > 0 {
			promptRow = fmt.Sprintf(" \x1b[38;5;214m[Scrollback -%d]\x1b[0m \x1b[1;38;5;81m(%s)>\x1b[0m %s%s",
				off, promptTag, a.DebugConsoleLine, cursorBlock)
		} else {
			promptRow = fmt.Sprintf(" \x1b[1;38;5;81m(%s)>\x1b[0m %s%s",
				promptTag, a.DebugConsoleLine, cursorBlock)
		}
		promptScreenRow := startRow + minInt(height-1, len(out))
		a.addHitbox(promptScreenRow, startCol, startCol+width-1, "dbg-console-input", "focus", 0)
		out = append(out, promptRow)
		footer := fmt.Sprintf(" \x1b[38;5;81m(%s)\x1b[0m ", promptTag)
		return out, footer

	case "goroutines":
		for i, ln := range a.Debug.FormatGoroutineDump() {
			row := " " + ln
			if i < len(st.Goroutines) {
				gid := strconv.Itoa(st.Goroutines[i].ID)
				if hintLbl, ok := a.uiHintFor("dbg-goroutine", gid); ok {
					row = " " + a.formatHintBadge(hintLbl, false) + ln
				}
				a.addHitbox(startRow+2+i, startCol, startCol+width-1, "dbg-goroutine", gid, st.Goroutines[i].Line)
			}
			out = append(out, row)
		}
	case "watches":
		for _, expr := range a.Debug.Watches {
			val, typ := a.Debug.EvaluateWatch(expr)
			wpBadge := ""
			if _, ok := a.Debug.Watchpoints[expr]; ok {
				wpBadge = " \x1b[1;38;5;214m[WATCHPOINT]\x1b[0m"
			}
			out = append(out, fmt.Sprintf(" \x1b[38;5;81m%-20s\x1b[0m = \x1b[38;5;114m%-22s\x1b[0m \x1b[38;5;244m(%s)\x1b[0m%s", expr, val, typ, wpBadge))
		}
	case "vars":
		treeRows := a.Debug.FlattenFrameVarTree(fr)
		if len(treeRows) == 0 {
			out = append(out, " \x1b[38;5;245m(no variables in current stack frame)\x1b[0m")
			return out, " \x1b[38;5;245mVars 0/0\x1b[0m "
		}
		visRows := maxInt(1, height-2)
		a.DebugVarIdx = clampInt(a.DebugVarIdx, 0, len(treeRows)-1)
		if a.DebugVarIdx < a.DebugVarScroll {
			a.DebugVarScroll = a.DebugVarIdx
		} else if a.DebugVarIdx >= a.DebugVarScroll+visRows {
			a.DebugVarScroll = a.DebugVarIdx - visRows + 1
		}
		maxScroll := maxInt(0, len(treeRows)-visRows)
		a.DebugVarScroll = clampInt(a.DebugVarScroll, 0, maxScroll)

		end := minInt(len(treeRows), a.DebugVarScroll+visRows)
		for i := a.DebugVarScroll; i < end; i++ {
			tr := treeRows[i]
			hintLbl, hinted := a.uiHintFor("dbg-var-toggle", tr.Path)
			hintBadge := ""
			if hinted {
				hintBadge = a.formatHintBadge(hintLbl, false)
			}
			plain := strings.TrimLeft(StripANSI(tr.StyledLine), " ")
			if i == a.DebugVarIdx && !hinted {
				plain = " ▶ " + plain
			} else {
				plain = "   " + plain
			}
			rowText := ui.ListRow(tr.StyledLine, plain, width, i == a.DebugVarIdx, a.Focus == "bottom", hinted, hintBadge)
			screenRow := startRow + 2 + (i - a.DebugVarScroll)
			a.addHitbox(screenRow, startCol, startCol+width-1, "dbg-var-toggle", tr.Path, i)
			out = append(out, rowText)
		}
		footer := fmt.Sprintf(" \x1b[38;5;141mVars %d/%d\x1b[0m ", a.DebugVarIdx+1, len(treeRows))
		return out, footer

	default: // Side-by-side Call Stack + Interactive Struct Tree Variables
		leftW := width / 2
		if leftW < 30 {
			leftW = 30
		}
		rightW := maxInt(10, width-leftW-2)
		treeRows := a.Debug.FlattenFrameVarTree(fr)
		visRows := maxInt(1, height-2)
		if len(treeRows) > 0 {
			a.DebugVarIdx = clampInt(a.DebugVarIdx, 0, len(treeRows)-1)
			if a.DebugVarIdx < a.DebugVarScroll {
				a.DebugVarScroll = a.DebugVarIdx
			} else if a.DebugVarIdx >= a.DebugVarScroll+visRows {
				a.DebugVarScroll = a.DebugVarIdx - visRows + 1
			}
			maxScroll := maxInt(0, len(treeRows)-visRows)
			a.DebugVarScroll = clampInt(a.DebugVarScroll, 0, maxScroll)
		} else {
			a.DebugVarIdx = 0
			a.DebugVarScroll = 0
		}

		totalRows := maxInt(len(st.Frames), len(treeRows))
		scrollOff := a.DebugVarScroll
		if scrollOff > maxInt(0, totalRows-visRows) {
			scrollOff = maxInt(0, totalRows-visRows)
		}
		end := minInt(maxInt(totalRows, visRows), scrollOff+visRows)
		for rowIdx := scrollOff; rowIdx < end; rowIdx++ {
			screenRow := startRow + 2 + (rowIdx - scrollOff)
			left := ""
			if rowIdx < len(st.Frames) {
				f := st.Frames[rowIdx]
				mark := "  "
				if rowIdx == a.Debug.SelectedFrame {
					mark = "\x1b[1;38;5;81m▶ \x1b[0m"
				}
				left = fmt.Sprintf("%s#%d %s (%s:%d)", mark, f.Index, f.FuncName, path.Base(f.FilePath), f.Line)
				a.addHitbox(screenRow, startCol, startCol+leftW-1, "dbg-frame", strconv.Itoa(rowIdx), f.Line)
			}
			right := ""
			if rowIdx < len(treeRows) {
				tr := treeRows[rowIdx]
				hintLbl, hinted := a.uiHintFor("dbg-var-toggle", tr.Path)
				hintBadge := ""
				if hinted {
					hintBadge = a.formatHintBadge(hintLbl, false)
				}
				plain := strings.TrimLeft(StripANSI(tr.CompactLine), " ")
				if rowIdx == a.DebugVarIdx && !hinted {
					plain = "▶ " + plain
				}
				right = ui.ListRow(tr.CompactLine, plain, rightW, rowIdx == a.DebugVarIdx, a.Focus == "bottom", hinted, hintBadge)
				a.addHitbox(screenRow, startCol+leftW+2, startCol+width-1, "dbg-var-toggle", tr.Path, rowIdx)
			}
			out = append(out, FitANSI(left, leftW)+"\x1b[38;5;238m│ \x1b[0m"+right)
		}
		footer := ""
		if len(treeRows) > 0 {
			footer = fmt.Sprintf(" \x1b[38;5;141mVars %d/%d\x1b[0m ", a.DebugVarIdx+1, len(treeRows))
		}
		return out, footer
	}
	if len(out) > 1 && height > 1 {
		bodyRows := out[1:]
		visBody := height - 1
		maxOff := maxInt(0, len(bodyRows)-visBody)
		off := clampInt(a.bottomScrollOffset("debugger"), 0, maxOff)
		a.setBottomScrollOffset("debugger", off)
		end := minInt(len(bodyRows), off+visBody)
		return append([]string{out[0]}, bodyRows[off:end]...), ""
	}
	if len(out) > height {
		return out[:height], ""
	}
	return out, ""
}

func (a *App) renderProfilerBody(startRow, startCol, width, height int) []string {
	var out []string
	// Toolbar Row for 5 Flame/Profiler modes
	var tb strings.Builder
	col := startCol
	modes := []struct {
		mode  testrunner.ProfileMode
		label string
	}{
		{testrunner.ProfCPU, "CPU Flame"},
		{testrunner.ProfHeap, "Heap Alloc"},
		{testrunner.ProfMutex, "Mutex/Block"},
		{testrunner.ProfGoroutine, "Goroutines"},
		{testrunner.ProfTop, "Top Table"},
	}
	for _, m := range modes {
		st := "\x1b[48;5;236;38;5;250m " + m.label + " \x1b[0m"
		if a.ProfileMode == m.mode {
			st = "\x1b[1;48;5;166;38;5;231m " + m.label + " \x1b[0m"
		}
		if hintLbl, ok := a.uiHintFor("prof-mode", string(m.mode)); ok {
			if a.ProfileMode == m.mode {
				st = a.formatColorBadge(hintLbl, 208, "") + st
			} else {
				st = a.formatHintBadge(hintLbl, false) + "\x1b[48;5;53;38;5;255m " + m.label + " \x1b[0m"
			}
		}
		w := VisibleWidth(st)
		a.addHitbox(startRow, col, col+w-1, "prof-mode", string(m.mode), 0)
		tb.WriteString(st + " ")
		col += w + 1
	}
	// Explicit Run (and Stop if active) buttons — switching mode tabs never auto-starts tasks.
	runLbl := " ▶ Run "
	runSt := "\x1b[1;48;5;28;38;5;231m" + runLbl + "\x1b[0m"
	if hintLbl, ok := a.uiHintFor("prof-run", string(a.ProfileMode)); ok {
		runSt = a.formatColorBadge(hintLbl, 40, "") + runSt
	}
	runW := VisibleWidth(runSt)
	a.addHitbox(startRow, col, col+runW-1, "prof-run", string(a.ProfileMode), 0)
	tb.WriteString(runSt + " ")
	col += runW + 1

	fj := a.activeBgJob("flame")
	if fj != nil {
		stopSt := "\x1b[1;48;5;124;38;5;231m ■ Stop \x1b[0m"
		if hintLbl, ok := a.uiHintFor("prof-stop", ""); ok {
			stopSt = a.formatColorBadge(hintLbl, 196, "") + stopSt
		}
		sw := VisibleWidth(stopSt)
		a.addHitbox(startRow, col, col+sw-1, "prof-stop", "", 0)
		tb.WriteString(stopSt + " ")
		col += sw + 1
	}

	out = append(out, tb.String())
	activeProf := a.FlameProfile
	if activeProf != nil && activeProf.Mode != a.ProfileMode {
		if a.FlameProfiles != nil {
			activeProf = a.FlameProfiles[a.ProfileMode]
		} else {
			activeProf = nil
		}
	}
	if fj != nil {
		out = append(out, a.renderBgJobPanelBanner(fj))
		if activeProf == nil {
			return out
		}
	} else if activeProf == nil {
		cmdStr, desc := profileModeCommandDesc(a.ProfileMode)
		out = append(out, fmt.Sprintf(" \x1b[1;38;5;214m%s\x1b[0m \x1b[38;5;245m— %s\x1b[0m", profileModeLabel(a.ProfileMode), desc))
		out = append(out, fmt.Sprintf(" \x1b[38;5;244mCommand:\x1b[0m \x1b[38;5;81m%s\x1b[0m", cmdStr))
		out = append(out, " \x1b[38;5;244mCommands:\x1b[0m \x1b[38;5;81m:flame\x1b[0m · \x1b[38;5;81m:flame heap\x1b[0m · \x1b[38;5;81m:flame mutex\x1b[0m · \x1b[38;5;81m:flame goroutine\x1b[0m · \x1b[38;5;81m:flame top\x1b[0m")
		if len(out) > height {
			return out[:height]
		}
		return out
	}

	flameLines := testrunner.RenderASCIIFlameDiagram(activeProf, maxInt(24, width-1), maxInt(3, height-1))
	out = append(out, flameLines...)
	if len(out) > 1 && height > 1 {
		bodyRows := out[1:]
		visBody := height - 1
		maxOff := maxInt(0, len(bodyRows)-visBody)
		off := clampInt(a.bottomScrollOffset("profiler"), 0, maxOff)
		a.setBottomScrollOffset("profiler", off)
		end := minInt(len(bodyRows), off+visBody)
		return append([]string{out[0]}, bodyRows[off:end]...)
	}
	if len(out) > height {
		return out[:height]
	}
	return out
}

func (a *App) renderTestsBody(startRow, startCol, width, height int) []string {
	var out []string
	var tb strings.Builder
	col := startCol
	modes := []struct {
		mode  testrunner.TestMode
		label string
	}{
		{testrunner.ModeUnit, "Unit+Ex"},
		{testrunner.ModeBench, "★ Bench"},
		{testrunner.ModeRace, "⚑ Race"},
		{testrunner.ModeFuzz, "◈ Fuzz"},
		{testrunner.ModeCover, "Cover %"},
	}
	for _, m := range modes {
		st := "\x1b[48;5;236;38;5;250m " + m.label + " \x1b[0m"
		if a.TestMode == m.mode {
			st = "\x1b[1;48;5;62;38;5;231m " + m.label + " \x1b[0m"
		}
		if hintLbl, ok := a.uiHintFor("test-mode", string(m.mode)); ok {
			if a.TestMode == m.mode {
				st = a.formatColorBadge(hintLbl, 40, "") + st
			} else {
				st = a.formatHintBadge(hintLbl, false) + "\x1b[48;5;53;38;5;255m " + m.label + " \x1b[0m"
			}
		}
		w := VisibleWidth(st)
		a.addHitbox(startRow, col, col+w-1, "test-mode", string(m.mode), 0)
		tb.WriteString(st + " ")
		col += w + 1
	}

	// Explicit Run (and Stop if active) buttons — switching mode tabs never auto-starts tasks.
	runSt := "\x1b[1;48;5;28;38;5;231m ▶ Run \x1b[0m"
	if hintLbl, ok := a.uiHintFor("test-run", string(a.TestMode)); ok {
		runSt = a.formatColorBadge(hintLbl, 40, "") + runSt
	}
	runW := VisibleWidth(runSt)
	a.addHitbox(startRow, col, col+runW-1, "test-run", string(a.TestMode), 0)
	tb.WriteString(runSt + " ")
	col += runW + 1

	tj := a.activeBgJob("test")
	if tj != nil {
		stopSt := "\x1b[1;48;5;124;38;5;231m ■ Stop \x1b[0m"
		if hintLbl, ok := a.uiHintFor("test-stop", ""); ok {
			stopSt = a.formatColorBadge(hintLbl, 196, "") + stopSt
		}
		sw := VisibleWidth(stopSt)
		a.addHitbox(startRow, col, col+sw-1, "test-stop", "", 0)
		tb.WriteString(stopSt + " ")
		col += sw + 1
	}

	rep := a.TestReport
	if rep != nil && rep.Mode != a.TestMode {
		if a.TestReports != nil {
			rep = a.TestReports[a.TestMode]
		} else {
			rep = nil
		}
	}

	if tj != nil {
		out = append(out, tb.String())
		out = append(out, a.renderBgJobPanelBanner(tj))
		if rep == nil {
			return out
		}
	} else if rep == nil {
		out = append(out, tb.String())
		cmdStr, desc := testModeCommandDesc(a.TestMode)
		out = append(out, fmt.Sprintf(" \x1b[1;38;5;114m%s\x1b[0m \x1b[38;5;245m— %s\x1b[0m", testModeLabel(a.TestMode), desc))
		out = append(out, fmt.Sprintf(" \x1b[38;5;244mCommand:\x1b[0m \x1b[38;5;81m%s\x1b[0m", cmdStr))
		out = append(out, " \x1b[38;5;244mCommands:\x1b[0m \x1b[38;5;81m:test\x1b[0m · \x1b[38;5;81m:bench\x1b[0m · \x1b[38;5;81m:race\x1b[0m · \x1b[38;5;81m:fuzz\x1b[0m · \x1b[38;5;81m:cover\x1b[0m")
		if len(out) > height {
			return out[:height]
		}
		return out
	} else {
		tb.WriteString(fmt.Sprintf(" \x1b[38;5;245m%s (%.1fms)\x1b[0m", rep.Command, rep.DurationMs))
		out = append(out, tb.String())
	}
	switch rep.Mode {
	case testrunner.ModeBench:
		out = append(out, fmt.Sprintf(" \x1b[1;38;5;221m%-24s %11s %12s %9s %10s\x1b[0m", "BENCHMARK", "ITERATIONS", "TIME", "MEM", "ALLOCS"))
		for _, b := range rep.Benchmarks {
			out = append(out, fmt.Sprintf(" \x1b[38;5;114mPASS\x1b[0m %-19s %11d \x1b[1;38;5;81m%8.2f ns/op\x1b[0m %6d B/op %4d allocs/op",
				b.Name+"-8", b.N, b.NsPerOp, b.BytesOp, b.AllocsOp))
		}
	case testrunner.ModeRace:
		if len(rep.Races) == 0 {
			out = append(out, " \x1b[1;38;5;114m✓ PASS: go test -race detected 0 data races.\x1b[0m")
		} else {
			for _, rc := range rep.Races {
				out = append(out, " \x1b[1;48;5;160;38;5;231m WARNING: DATA RACE \x1b[0m \x1b[1;38;5;203m"+rc.Summary+"\x1b[0m")
				for _, sl := range rc.StackLines[1:] {
					out = append(out, "   \x1b[38;5;250m"+sl+"\x1b[0m")
				}
			}
		}
	case testrunner.ModeFuzz:
		for _, fz := range rep.Fuzzes {
			out = append(out, fmt.Sprintf(" \x1b[1;38;5;183m◈ %s\x1b[0m  seeds=%d  execs=\x1b[38;5;81m%d (%d/sec)\x1b[0m  interesting=+%d  coverage=\x1b[38;5;114m%.1f%%\x1b[0m",
				fz.Name, fz.Seeds, fz.Execs, fz.ExecsPerSec, fz.NewInteresting, fz.CoveragePct))
			out = append(out, "   \x1b[38;5;245m"+fz.Detail+"\x1b[0m")
		}
	case testrunner.ModeCover:
		out = append(out, fmt.Sprintf(" \x1b[1;38;5;114mTotal Statement Coverage: %.1f%%\x1b[0m", rep.TotalCoverage))
		for _, cf := range rep.Coverage {
			bar := ui.ProgressBar(int(cf.Pct), 16, "\x1b[38;5;114m", "\x1b[38;5;238m")
			out = append(out, fmt.Sprintf(" %-22s %-18s %s %5.1f%% (%d/%d)",
				path.Base(cf.FilePath)+fmt.Sprintf(":%d", cf.Line), cf.FuncName, bar, cf.Pct, cf.Covered, cf.Statements))
		}
	default:
		for _, u := range rep.Units {
			badge := "\x1b[1;38;5;114mPASS\x1b[0m"
			if !u.Passed {
				badge = "\x1b[1;38;5;196mFAIL\x1b[0m"
			}
			out = append(out, fmt.Sprintf(" %s \x1b[38;5;252m%-24s\x1b[0m \x1b[38;5;81m%5.2fms\x1b[0m  \x1b[38;5;245m%s (%s:%d)\x1b[0m",
				badge, u.Name, u.DurationMs, u.Details, path.Base(u.FilePath), u.Line))
		}
	}
	_ = width
	if len(out) > 1 && height > 1 {
		bodyRows := out[1:]
		visBody := height - 1
		maxOff := maxInt(0, len(bodyRows)-visBody)
		off := clampInt(a.bottomScrollOffset("tests"), 0, maxOff)
		a.setBottomScrollOffset("tests", off)
		end := minInt(len(bodyRows), off+visBody)
		return append([]string{out[0]}, bodyRows[off:end]...)
	}
	if len(out) > height {
		return out[:height]
	}
	return out
}

func (a *App) renderStatusBar() string {
	mode := a.VimMode
	if a.Vim != nil {
		mode = a.Vim.Mode
	}
	var modeBadge string
	switch mode {
	case editor.VimInsert:
		modeBadge = ui.Badge("INSERT", ui.VariantSuccess)
	case editor.VimVisual:
		modeBadge = "\x1b[1;48;5;166;38;5;231m VISUAL \x1b[0m"
	case editor.VimVisualLine:
		modeBadge = "\x1b[1;48;5;172;38;5;231m V-LINE \x1b[0m"
	case editor.VimDebug:
		modeBadge = "\x1b[1;48;5;196;38;5;231m DEBUG \x1b[0m"
	case editor.VimWindow:
		modeBadge = "\x1b[1;48;5;31;38;5;231m WINDOW \x1b[0m"
	default:
		modeBadge = "\x1b[1;48;5;135;38;5;231m NORMAL \x1b[0m"
	}
	focusBadge := ""
	switch a.Focus {
	case "explorer":
		focusBadge = " " + ui.Badge("EXPLORER", ui.VariantPrimary)
	case "outline":
		focusBadge = " " + ui.Badge("OUTLINE", ui.VariantPrimary)
	case "git":
		focusBadge = " " + ui.Badge("⎇ GIT", ui.VariantPrimary)
	case "bottom":
		focusBadge = " " + ui.Badge(strings.ToUpper(a.BottomTab), ui.VariantPrimary)
	case "tasks":
		focusBadge = " " + ui.Badge("TASKS", ui.VariantPrimary)
	}
	if a.WindowCount() > 1 && a.Focus == "editor" {
		focusBadge += " " + ui.Badge(fmt.Sprintf("WIN %d/%d", a.windowDisplayIndex(a.ActiveWinID), a.WindowCount()), ui.VariantAccent)
	}
	if a.WM != nil {
		if cur := a.activeWMNode(); cur != nil && a.WM.IsFloating(cur) {
			focusBadge += " \x1b[1;48;5;30;38;5;231m FLOAT \x1b[0m"
		}
	}
	if a.MaximizedPanel != "" {
		focusBadge += " \x1b[1;48;5;208;38;5;16m MAX \x1b[0m"
	}
	pendingBadge := ""
	if a.Vim != nil {
		if pend := a.Vim.PendingSummary(); pend != "" {
			pendingBadge = fmt.Sprintf(" \x1b[1;48;5;220;38;5;16m %s \x1b[0m", pend)
		}
	}
	posInfo := "Ln 1, Col 1"
	undoInfo := ""
	if buf := a.ActiveBuffer(); buf != nil {
		posInfo = fmt.Sprintf("Ln %d, Col %d", buf.Cursor.Line+1, buf.Cursor.Col+1)
		undoInfo = fmt.Sprintf("Undo:%d", len(buf.UndoStack))
	}
	langBadge := ""
	if a.ActiveFile != "" {
		lang := analysis.DetectLang(a.ActiveFile)
		lbl := analysis.LangBadge(lang)
		bg := "238"
		switch lang {
		case analysis.LangASM:
			bg = "130"
		case analysis.LangC:
			bg = "25"
		case analysis.LangGo:
			bg = "30"
		case analysis.LangPython:
			bg = "64"
		}
		langBadge = fmt.Sprintf(" \x1b[1;48;5;%s;38;5;231m %s \x1b[0m", bg, lbl)
	}
	gitBadge := a.gitStatusBadge(a.Rows-1, ui.VisibleWidth(modeBadge)+ui.VisibleWidth(langBadge))
	_ = undoInfo
	activeTasks := a.ActiveTaskCount()
	var right string
	if mode == editor.VimWindow {
		if a.Cols >= 106 {
			right = "\x1b[38;5;81mh/j/k/l\x1b[38;5;248m:Focus  \x1b[38;5;81mH/J/K/L\x1b[38;5;248m:Move  \x1b[38;5;81m+/-\x1b[38;5;248m:Resize  \x1b[38;5;81mv/s\x1b[38;5;248m:Split  \x1b[38;5;81mf\x1b[38;5;248m:Float  \x1b[38;5;81mm\x1b[38;5;248m:Max  \x1b[38;5;81mq\x1b[38;5;248m:Close  \x1b[38;5;252mEsc:Done\x1b[0m "
		} else {
			right = "\x1b[38;5;81mhjkl\x1b[38;5;248m:Focus \x1b[38;5;81mHJKL\x1b[38;5;248m:Move \x1b[38;5;81m+/-\x1b[38;5;248m:Size \x1b[38;5;81mv/s\x1b[38;5;248m:Split \x1b[38;5;81mq\x1b[38;5;248m:Close \x1b[38;5;252mEsc:Done\x1b[0m "
		}
	} else if mode == editor.VimDebug && activeTasks == 0 {
		if a.Cols >= 122 {
			tasksCluster := a.renderBgJobsStatusBadge(a.Rows-1, a.Cols-1)
			sysChip := a.renderSysStatsChip(true)
			right = fmt.Sprintf("\x1b[38;5;214m%s\x1b[0m  %s  \x1b[38;5;250mn:Next s:Step o:Out c:Cont b:Brk p:Print x:Stop\x1b[0m %s ", posInfo, sysChip, tasksCluster)
		} else {
			right = fmt.Sprintf("\x1b[38;5;214m%s\x1b[0m  \x1b[38;5;250mn:Next s:Step o:Out c:Cont r:Back b:Brk u/d:Stack p:Print x:Stop\x1b[0m ", posInfo)
		}
	} else {
		tasksCluster := a.renderBgJobsStatusBadge(a.Rows-1, a.Cols-1)
		sysChip := a.renderSysStatsChip(a.Cols < 112 || activeTasks > 0)
		if activeTasks > 0 {
			if a.Cols >= 112 {
				right = fmt.Sprintf("\x1b[38;5;81m%s\x1b[0m  %s %s ", posInfo, sysChip, tasksCluster)
			} else if a.Cols >= 74 {
				right = fmt.Sprintf("%s %s ", sysChip, tasksCluster)
			} else {
				right = tasksCluster + " "
			}
		} else {
			if tasksCluster != "" {
				if a.Cols >= 88 {
					right = fmt.Sprintf("\x1b[38;5;81m%s\x1b[0m  %s  %s ", posInfo, sysChip, tasksCluster)
				} else {
					right = fmt.Sprintf("%s %s ", sysChip, tasksCluster)
				}
			} else if a.Cols >= 64 {
				right = fmt.Sprintf("\x1b[38;5;81m%s\x1b[0m  %s ", posInfo, sysChip)
			} else {
				right = sysChip + " "
			}
		}
	}

	badges := modeBadge + langBadge + gitBadge + focusBadge + pendingBadge
	th := currentTheme()
	return ui.StatusBar(a.Cols, th.StatusBg, badges, a.StatusMsg, right)
}

func isInlineLensPayload(payload string) bool {
	return strings.HasPrefix(payload, "btn-run|") ||
		strings.HasPrefix(payload, "btn-debug|") ||
		strings.HasPrefix(payload, "btn-bench|") ||
		strings.HasPrefix(payload, "btn-race|") ||
		strings.HasPrefix(payload, "btn-fuzz|")
}

func isInlineUIHintPayload(payload string) bool {
	return strings.HasPrefix(payload, "explorer|") ||
		strings.HasPrefix(payload, "outline|") ||
		strings.HasPrefix(payload, "panel-focus|") ||
		strings.HasPrefix(payload, "panel-max|") ||
		strings.HasPrefix(payload, "win-focus|") ||
		strings.HasPrefix(payload, "win-close|") ||
		strings.HasPrefix(payload, "wm-close|") ||
		strings.HasPrefix(payload, "problem|") ||
		strings.HasPrefix(payload, "test-mode|") ||
		strings.HasPrefix(payload, "test-run|") ||
		strings.HasPrefix(payload, "test-stop|") ||
		strings.HasPrefix(payload, "prof-mode|") ||
		strings.HasPrefix(payload, "prof-run|") ||
		strings.HasPrefix(payload, "prof-stop|") ||
		strings.HasPrefix(payload, "dbg-action|") ||
		strings.HasPrefix(payload, "dbg-view|")
}

func (a *App) uiHintFor(kind, payload string) (string, bool) {
	if a.Overlay != OverlayVimperator {
		return "", false
	}
	want := kind + "|" + payload
	for _, t := range a.VimpTargets {
		if t.IsCode || t.IsLine || (t.Line > 0 && kind != "outline") {
			continue
		}
		if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
			continue
		}
		if t.Payload == want {
			return t.Label, true
		}
	}
	return "", false
}

func (a *App) lineHintFor(winID int, lineIdx int) (string, bool) {
	if a.Overlay != OverlayVimperator {
		return "", false
	}
	wantWin := strconv.Itoa(winID)
	for _, t := range a.VimpTargets {
		if !t.IsLine || t.Line != lineIdx {
			continue
		}
		if t.Payload != "" && t.Payload != wantWin {
			continue
		}
		if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
			continue
		}
		return t.Label, true
	}
	return "", false
}

func (a *App) formatLineHintGutter(filePath string, lineNum int, gutterMark, label string, zen bool) string {
	const bgCode = 39 // bright sky-blue for 1..N numeric line hints
	var badge string
	if a.VimpPrefix != "" && a.VimpPrefix == label {
		badge = fmt.Sprintf("\x1b[1;48;5;46;38;5;16m%s\x1b[0m", label)
	} else {
		badge = a.formatColorBadge(label, bgCode, "")
	}
	lblW := len(label)
	if zen {
		if a.Settings.LineNumbers == "off" {
			return ui.FitANSI(badge, 2)
		}
		pad := strings.Repeat(" ", maxInt(0, 4-lblW))
		return " " + pad + badge + "   "
	}
	sep := a.gitGutterSeparator(filePath, lineNum)
	if a.Settings.LineNumbers == "off" {
		return ui.FitANSI(badge, 3) + " "
	}
	pad := strings.Repeat(" ", maxInt(0, 4-lblW))
	return fmt.Sprintf("%s%s%s %s ", gutterMark, pad, badge, sep)
}

func (a *App) collectInlineCodeHints() map[int]map[int]InlineHint {
	if a.Overlay != OverlayVimperator {
		return nil
	}
	out := make(map[int]map[int]InlineHint)
	for _, t := range a.VimpTargets {
		if !t.IsCode {
			continue
		}
		if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
			continue
		}
		if out[t.Line] == nil {
			out[t.Line] = make(map[int]InlineHint)
		}
		linkBg := "\x1b[48;5;58;4m" // warm gold-olive tint + underline matching gold badge cap
		if a.VimpPrefix != "" && len(a.VimpPrefix) < len(t.Label) {
			linkBg = "\x1b[48;5;22;4m" // deep emerald tint + underline matching active green prefix cap
		}
		out[t.Line][t.DisplayCol] = InlineHint{
			Badge:      a.formatHintBadge(t.Label, true),
			SymbolLen:  len([]rune(t.Symbol)),
			LinkBgANSI: linkBg,
		}
	}
	return out
}

func (a *App) collectInlineLensHints() map[string]string {
	if a.Overlay != OverlayVimperator {
		return nil
	}
	out := make(map[string]string)
	for _, t := range a.VimpTargets {
		if t.IsCode || t.IsLine || t.Line <= 0 || !isInlineLensPayload(t.Payload) {
			continue
		}
		if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
			continue
		}
		out[fmt.Sprintf("%d|%s", t.Line, t.Payload)] = t.Label
	}
	return out
}

func (a *App) formatColorBadge(label string, bgCode int, arrow string) string {
	upper := strings.ToUpper(label)
	if a.VimpPrefix != "" && len(a.VimpPrefix) < len(upper) {
		matched := upper[:len(a.VimpPrefix)]
		rest := upper[len(a.VimpPrefix):]
		return fmt.Sprintf("\x1b[48;5;237;38;5;244m%s%s\x1b[1;48;5;46;38;5;16m%s\x1b[0m", arrow, matched, rest)
	}
	return fmt.Sprintf("\x1b[1;48;5;%d;38;5;16m%s%s\x1b[0m", bgCode, arrow, upper)
}

func (a *App) formatHintBadge(label string, isCode bool) string {
	if isCode {
		return a.formatColorBadge(label, 220, "")
	}
	return a.formatColorBadge(label, 141, "")
}

func headerHintBgColor(payload string) int {
	switch {
	case strings.HasPrefix(payload, "btn-run|"):
		return 40
	case strings.HasPrefix(payload, "btn-debug|"):
		return 45
	case strings.HasPrefix(payload, "btn-bench|"):
		return 214
	case strings.HasPrefix(payload, "btn-race|"):
		return 203
	case strings.HasPrefix(payload, "btn-flame|"):
		return 208
	case strings.HasPrefix(payload, "btn-zen|"):
		return 114
	default:
		return 141
	}
}

func (a *App) renderOverlay() string {
	var out strings.Builder
	switch a.Overlay {
	case OverlayVimperator:
		// Code symbols, inline lenses, sidebar rows, and bottom sub-tabs render inline with fused
		// matching backgrounds. Remaining header/bottom-tab hints render on the adjacent border with
		// directional ▲ (pointing UP to header) or ▼ (pointing DOWN to bottom drawer) and matching color!
		// Collect row-1 protected badge intervals (panel-focus, panel-max, and maximized bottom-tab inline hints)
		// so row-0 header ▲ badges never overwrite panel focus or maximize hint badges on row 1!
		type colRange struct{ s, e int }
		var row1Protected []colRange
		for _, hb := range a.Hitboxes {
			if hb.Row == 1 && (hb.Kind == "panel-focus" || hb.Kind == "panel-max" || hb.Kind == "win-focus" || hb.Kind == "win-close" || hb.Kind == "wm-close" || hb.Kind == "bottom-tab") {
				row1Protected = append(row1Protected, colRange{hb.ColStart, hb.ColEnd})
			}
		}
		overlapsRow1 := func(s, e int) bool {
			for _, p := range row1Protected {
				if s <= p.e && e >= p.s {
					return true
				}
			}
			return false
		}

		for _, t := range a.VimpTargets {
			if a.VimpPrefix != "" && !strings.HasPrefix(t.Label, a.VimpPrefix) {
				continue
			}
			if t.IsCode || t.IsLine {
				continue
			}
			if t.Line > 0 && isInlineLensPayload(t.Payload) {
				continue
			}
			if isInlineUIHintPayload(t.Payload) && (t.Line == 0 || strings.HasPrefix(t.Payload, "outline|")) {
				continue
			}
			if strings.HasPrefix(t.Payload, "bottom-tab|") && t.Row <= 1 {
				continue
			}
			drawRow := t.Row
			drawCol := t.Col
			var badge string
			if t.Row == 0 && a.Rows > 2 {
				// Header tabs & buttons: place color-matched ▲ badge on row 1 unless it would cover a row-1 panel badge.
				badge = a.formatColorBadge(t.Label, headerHintBgColor(t.Payload), "▲")
				badgeW := VisibleWidth(badge)
				if !overlapsRow1(drawCol, drawCol+badgeW-1) {
					drawRow = 1
				} else {
					drawRow = 0
					badge = a.formatColorBadge(t.Label, headerHintBgColor(t.Payload), "")
				}
			} else if a.Layout.BottomVisible && t.Row == a.Layout.BottomRect.Y && t.Row > 1 {
				// Bottom drawer tabs: place lavender ▼ badge on border directly above pointing DOWN!
				drawRow = t.Row - 1
				badge = a.formatColorBadge(t.Label, 141, "▼")
			} else {
				badge = a.formatHintBadge(t.Label, false)
			}
			if drawRow < 0 || drawRow >= a.Rows || drawCol < 0 || drawCol >= a.Cols-2 {
				continue
			}
			out.WriteString(fmt.Sprintf("\x1b[%d;%dH%s", drawRow+1, drawCol+1, badge))
		}
		return out.String()

	case OverlayGotoFile, OverlayGotoSymbol, OverlayRefs, OverlayBuffers, OverlaySearchEverywhere:
		title := " Go to File (Space f) "
		var items []PaletteItem
		if a.Overlay == OverlaySearchEverywhere {
			items = a.filteredSearchEverywhereItems()
			title = fmt.Sprintf(" Search Everywhere (%d) ", len(items))
		} else {
			items = a.filteredPaletteItems()
			if a.Overlay == OverlayGotoSymbol {
				title = " Go to Symbol "
			} else if a.Overlay == OverlayRefs {
				title = fmt.Sprintf(" References: %s (%d) ", a.RefsSymbol, len(a.PaletteItems))
			} else if a.Overlay == OverlayBuffers {
				title = fmt.Sprintf(" Buffers (%d) ", len(a.PaletteItems))
			}
		}
		w := minInt(84, a.Cols-6)
		h := minInt(16, maxInt(6, len(items)+4))
		x := (a.Cols - w) / 2
		y := 3
		ui.RenderModal(&out, x, y, w, h, title, func(innerW, innerH int) []string {
			rows := []string{ui.PromptInput("\x1b[38;5;81m>\x1b[0m", a.OverlayQuery, "\x1b[48;5;81m")}
			maxList := maxInt(1, innerH-1)
			start := 0
			if a.OverlayIdx >= maxList {
				start = a.OverlayIdx - maxList + 1
			}
			for i := start; i < len(items) && len(rows) < innerH; i++ {
				it := items[i]
				lblStyled := it.Label
				if qTrim := strings.TrimSpace(a.OverlayQuery); qTrim != "" {
					if res := fuzzy.ScoreFields(qTrim, it.Label, it.Detail, it.Category); len(res.Positions) > 0 {
						lblStyled = fuzzy.HighlightMatches(it.Label, res.Positions, "", "\x1b[1;38;5;51;4m")
					}
				}
				pad := strings.Repeat(" ", maxInt(1, 32-utf8.RuneCountInString(it.Label)))
				styled := fmt.Sprintf(" \x1b[38;5;141m[%-8s]\x1b[0m %s%s\x1b[38;5;244m%s\x1b[0m", it.Category, lblStyled, pad, it.Detail)
				rows = append(rows, ui.ListRow(styled, "", innerW, i == a.OverlayIdx, true, false, ""))
			}
			return rows
		})
		return out.String()

	case OverlayFind:
		w := minInt(56, a.Cols-6)
		x := (a.Cols - w) / 2
		prompt := "/"
		if !a.SearchForward {
			prompt = "?"
		}
		ui.RenderModal(&out, x, 3, w, 4, " Search (n/N next/prev) ", func(innerW, innerH int) []string {
			return []string{ui.PromptInput("\x1b[1;38;5;221m"+prompt+"\x1b[0m", a.OverlayQuery, "\x1b[48;5;221m")}
		})
		return out.String()

	case OverlayGotoLine:
		w := minInt(42, a.Cols-6)
		x := (a.Cols - w) / 2
		ui.RenderModal(&out, x, 3, w, 4, " Go to Line ", func(innerW, innerH int) []string {
			return []string{ui.PromptInput("\x1b[38;5;81mLine #:\x1b[0m", a.OverlayQuery, "\x1b[48;5;81m")}
		})
		return out.String()

	case OverlayHover:
		if a.HoverDoc == nil {
			return ""
		}
		w := minInt(78, a.Cols-6)
		innerW := maxInt(20, w-4)
		wrappedDoc := wrapHoverText(a.HoverDoc.Doc, innerW-2, 7)
		modalH := clampInt(len(wrappedDoc)+5, 7, minInt(14, a.Rows-6))
		x := (a.Cols - w) / 2
		y := 4
		ui.RenderModal(&out, x, y, w, modalH, " Docs · "+a.HoverDoc.Name+" ", func(inW, inH int) []string {
			src := "Go stdlib"
			stdRoot := analysis.GoRootSrcDir(a.FS)
			if a.HoverDoc.FilePath != "" {
				if strings.HasPrefix(a.HoverDoc.FilePath, stdRoot+"/") {
					ver := analysis.ReadGoVersion(a.FS, stdRoot)
					if ver != "" {
						src = fmt.Sprintf("%s · %s:%d", ver, strings.TrimPrefix(a.HoverDoc.FilePath, stdRoot+"/"), a.HoverDoc.Line)
					} else {
						src = fmt.Sprintf("GOROOT/src/%s:%d", strings.TrimPrefix(a.HoverDoc.FilePath, stdRoot+"/"), a.HoverDoc.Line)
					}
				} else {
					src = fmt.Sprintf("%s:%d", path.Base(a.HoverDoc.FilePath), a.HoverDoc.Line)
				}
			}
			rows := []string{
				" \x1b[1;38;5;81m" + a.HoverDoc.Signature + "\x1b[0m",
				" \x1b[38;5;141mPackage:\x1b[0m " + a.HoverDoc.Package + "  \x1b[38;5;244m(" + src + ")\x1b[0m",
				"",
			}
			for _, dl := range wrappedDoc {
				rows = append(rows, " "+dl)
			}
			return rows
		})
		return out.String()

	case OverlayComplete:
		w := minInt(64, a.Cols-6)
		h := minInt(11, len(a.Completions)+2)
		x := minInt(a.Layout.EditorRect.X+10, a.Cols-w-2)
		y := 4
		ui.RenderModal(&out, x, y, w, h, " Autocomplete ", func(innerW, innerH int) []string {
			var rows []string
			for i, c := range a.Completions {
				if len(rows) >= innerH {
					break
				}
				styled := fmt.Sprintf(" \x1b[38;5;117m%-18s\x1b[0m \x1b[38;5;245m%s\x1b[0m", c.Label, c.Detail)
				rows = append(rows, ui.ListRow(styled, "", innerW, i == a.OverlayIdx, false, false, ""))
			}
			return rows
		})
		return out.String()

	case OverlayExCmd:
		items := a.filteredExCommands()
		w := minInt(82, a.Cols-6)
		visibleRows := minInt(14, maxInt(4, len(items)))
		h := minInt(a.Rows-6, visibleRows+5)
		x := (a.Cols - w) / 2
		y := maxInt(2, (a.Rows-h)/2)
		ui.RenderModal(&out, x, y, w, h, " Command Menu (:) ", func(innerW, innerH int) []string {
			rows := []string{
				" \x1b[1;38;5;220m:\x1b[0m" + a.OverlayQuery + "\x1b[48;5;220;38;5;16m \x1b[0m",
				ui.HorizontalRule(innerW, ""),
			}
			start := 0
			maxList := innerH - 3
			if maxList < 1 {
				maxList = 1
			}
			if a.OverlayIdx >= maxList {
				start = a.OverlayIdx - maxList + 1
			}
			if len(items) == 0 {
				rows = append(rows, fmt.Sprintf(" \x1b[38;5;81mEnter\x1b[0m to execute \x1b[1;38;5;220m:%s\x1b[0m", a.OverlayQuery))
			} else {
				const descIndent = 28
				descW := maxInt(16, innerW-descIndent-1)
				for i := start; i < len(items) && len(rows) < innerH-1; i++ {
					it := items[i]
					selected := i == a.OverlayIdx
					cmdStyled := "\x1b[1;38;5;220m:" + it.Cmd + "\x1b[0m"
					if qTrim := strings.TrimSpace(a.OverlayQuery); qTrim != "" {
						if res := fuzzy.ScoreFields(qTrim, it.Cmd, it.Description, it.Category); len(res.Positions) > 0 {
							cmdStyled = "\x1b[1;38;5;220m:\x1b[0m" + fuzzy.HighlightMatches(it.Cmd, res.Positions, "\x1b[1;38;5;220m", "\x1b[1;38;5;51;4m")
						}
					}
					pad := strings.Repeat(" ", maxInt(1, 16-utf8.RuneCountInString(it.Cmd)))
					prefixStyled := fmt.Sprintf(" \x1b[38;5;141m[%-7s]\x1b[0m %s%s", it.Category, cmdStyled, pad)
					descLines := ui.WrapText(it.Description, descW)
					if len(descLines) == 0 {
						descLines = []string{""}
					}
					rows = append(rows, ui.ListRow(prefixStyled+"\x1b[38;5;252m"+descLines[0]+"\x1b[0m", "", innerW, selected, true, false, ""))
					for _, dl := range descLines[1:] {
						if len(rows) >= innerH-1 {
							break
						}
						cont := strings.Repeat(" ", descIndent) + dl
						if selected {
							rows = append(rows, ui.VariantANSI(ui.VariantPrimary)+ui.FitANSI(cont, innerW)+"\x1b[0m")
						} else {
							rows = append(rows, ui.FitANSI(strings.Repeat(" ", descIndent)+"\x1b[38;5;248m"+dl+"\x1b[0m", innerW))
						}
					}
				}
			}
			for len(rows) < innerH-1 {
				rows = append(rows, "")
			}
			rows = append(rows, " \x1b[38;5;245m:w · :q · :tabedit · :reg · :test · :flame · :git · :settings\x1b[0m")
			return rows
		})
		return out.String()

	case OverlayRegs:
		if a.Vim == nil {
			return ""
		}
		hints := a.Vim.FormatRegisterHints()
		w := minInt(74, a.Cols-6)
		h := minInt(16, maxInt(7, len(hints)+5))
		x := (a.Cols - w) / 2
		y := 3
		ui.RenderModal(&out, x, y, w, h, " Registers (:reg) ", func(innerW, innerH int) []string {
			var rows []string
			rows = append(rows, " \x1b[38;5;81mKeys:\x1b[0m \x1b[1;38;5;220m\"ayy\x1b[0m yank  \x1b[1;38;5;220m\"ap\x1b[0m paste  \x1b[1;38;5;220m\"0p\x1b[0m last yank  \x1b[1;38;5;220m\"+p\x1b[0m clip")
			rows = append(rows, ui.HorizontalRule(innerW, ""))
			for _, h := range hints {
				if len(rows) >= innerH {
					break
				}
				rows = append(rows, fmt.Sprintf(" \x1b[1;48;5;220;38;5;16m \"%s \x1b[0m  \x1b[38;5;252m%s\x1b[0m", h.Key, h.Label))
			}
			return rows
		})
		return out.String()
	case OverlayCodeActions:
		return a.renderCodeActionsOverlay()

	case OverlayRename:
		return a.renderRenameOverlay()

	case OverlaySettings:
		return a.renderSettingsOverlay()

	case OverlayBgTasks:
		return a.renderBgTasksOverlay()

	case OverlayCallHierarchy:
		return a.renderCallHierarchyOverlay()

	case OverlayImplementations:
		return a.renderImplementationsOverlay()

	case OverlayLocalHistory:
		return a.renderLocalHistoryOverlay()

	case OverlayDebugEval:
		return a.renderDebugEvalOverlay()

	case OverlayTodosBookmarks:
		return a.renderTodosBookmarksOverlay()

	case OverlayRecentLocations:
		return a.renderRecentLocationsOverlay()

	case OverlayDocScanPrompt:
		return a.renderDocScanPromptOverlay()

	case OverlayDocScanProgress:
		return a.renderDocScanProgressOverlay()
	}
	return ""
}

func (a *App) renderHelixHintWindow() string {
	title, hints := editor.HelixHintMenu(a.HelixLeader)
	w := minInt(56, a.Cols-6)
	h := minInt(a.Rows-5, len(hints)+2)
	x := maxInt(2, a.Cols-w-3)
	y := maxInt(2, a.Rows-h-3)
	var out strings.Builder
	ui.RenderModal(&out, x, y, w, h, " "+title+" ", func(innerW, innerH int) []string {
		var rows []string
		for _, h := range hints {
			if len(rows) >= innerH {
				break
			}
			rows = append(rows, fmt.Sprintf(" \x1b[1;38;5;220m%-3s\x1b[0m \x1b[38;5;252m%s\x1b[0m", h.Key, h.Label))
		}
		return rows
	})
	return out.String()
}

func (a *App) renderVimRegisterHintWindow() string {
	if a.Vim == nil {
		return ""
	}
	hints := a.Vim.FormatRegisterHints()
	w := minInt(66, a.Cols-6)
	h := minInt(13, len(hints)+3)
	x := maxInt(2, a.Cols-w-3)
	y := maxInt(2, a.Rows-h-3)
	var out strings.Builder
	ui.RenderModal(&out, x, y, w, h, ` Registers (") `, func(innerW, innerH int) []string {
		var rows []string
		for _, h := range hints {
			if len(rows) >= innerH-1 {
				break
			}
			rows = append(rows, fmt.Sprintf(" \x1b[1;38;5;220m\"%-3s\x1b[0m \x1b[38;5;252m%s\x1b[0m", h.Key, h.Label))
		}
		rows = append(rows, " \x1b[38;5;245m\"ayy yank · \"ap paste · \"0p last yank · Esc cancel\x1b[0m")
		return rows
	})
	return out.String()
}

func drawModal(out *strings.Builder, x, y, w, h int, title string, contentFn func(innerW, innerH int) []string) {
	ui.RenderModal(out, x, y, w, h, title, contentFn)
}

func (a *App) write(s string) {
	if a.CB.Write != nil {
		a.CB.Write(s)
	}
}

func wrapHoverText(text string, maxW, maxLines int) []string {
	if maxW < 12 {
		maxW = 12
	}
	if maxLines < 1 {
		maxLines = 1
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return []string{"(no documentation comment)"}
	}
	var out []string
	for _, para := range strings.Split(text, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			continue
		}
		cur := words[0]
		for _, w := range words[1:] {
			if len(cur)+1+len(w) <= maxW {
				cur += " " + w
			} else {
				out = append(out, cur)
				if len(out) >= maxLines {
					out[len(out)-1] = strings.TrimRight(out[len(out)-1], ".,; ") + "…"
					return out
				}
				cur = w
			}
		}
		out = append(out, cur)
		if len(out) >= maxLines {
			return out
		}
	}
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
