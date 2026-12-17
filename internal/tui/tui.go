package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/config"
	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/testrunner"
	"github.com/shabunin/enamisi/internal/ui"
	"github.com/shabunin/enamisi/internal/vcs"
	"github.com/shabunin/enamisi/internal/vimperator"
)

// OutputCallbacks connects the IDE to the terminal it runs in.
type OutputCallbacks struct {
	Write    func(ansi string)
	CopyClip func(text string)
	// Detach lets the terminal go and leaves the editor running, if it runs as a session.
	// It tells whether a terminal was let go.
	Detach func() bool
	// Sessions lists the sessions that are running, if this is one of them.
	Sessions func() []SessionEntry
	// SwitchSession gives the terminal to another session: one that runs, by its name, or
	// that of a folder or a file, which is started if it does not run; "-" is the session
	// that the terminal came from. It works in the background, and says what went wrong.
	SwitchSession func(to string, failed func(why string))
}

// SessionEntry is a session as the list of them shows it.
type SessionEntry struct {
	Name, Root string
	Attached   bool // a terminal shows it
	Current    bool // it is this one
	Last       bool // the terminal came from it
}

// OverlayMode identifies the active floating popup/modal.
type OverlayMode string

const (
	OverlayNone             OverlayMode = ""
	OverlayGotoFile         OverlayMode = "goto-file"
	OverlayGotoSymbol       OverlayMode = "goto-symbol"
	OverlayFind             OverlayMode = "find"
	OverlayComplete         OverlayMode = "complete"
	OverlayHover            OverlayMode = "hover"
	OverlayVimperator       OverlayMode = "hints"
	OverlayRefs             OverlayMode = "refs"
	OverlayExCmd            OverlayMode = "ex-cmd"
	OverlayRegs             OverlayMode = "regs"
	OverlayBuffers          OverlayMode = "buffers"
	OverlayTargets          OverlayMode = "targets"
	OverlayCodeActions      OverlayMode = "code-actions"
	OverlayRename           OverlayMode = "rename"
	OverlaySettings         OverlayMode = "settings"
	OverlaySearchEverywhere OverlayMode = "search-everywhere"
	OverlayFindInFiles      OverlayMode = "find-in-files"
	OverlayCallHierarchy    OverlayMode = "call-hierarchy"
	OverlayImplementations  OverlayMode = "implementations"
	OverlayLocalHistory     OverlayMode = "local-history"
	OverlayDebugEval        OverlayMode = "debug-eval"
	OverlayTodosBookmarks   OverlayMode = "todos-bookmarks"
	OverlayBreakpoints      OverlayMode = "breakpoints"
	OverlayRecentLocations  OverlayMode = "recent-locations"
	OverlayDocScanProgress  OverlayMode = "doc-scan-progress"
	OverlayBgTasks          OverlayMode = "bg-tasks"
	OverlayAbout            OverlayMode = "about"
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

// App is the complete unified Pure Go Shell + Enamisi TUI state machine.
type App struct {
	FS fs.FileSystem
	CB OutputCallbacks

	Cols int
	Rows int

	InIDE bool // false once the user has quit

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
	goWarmKey           string    // the files of the last warm-up
	goWarmAt            time.Time // when it ended
	scannedRoot         string    // the project whose facts are in memory
	lastScanTook        time.Duration
	SemDecor            map[string]*semDecor                        // semantic highlighting and type hints, by file
	VetDiagnostics      map[string]vetResult                        // findings of the background analyzers, by file
	unusedFuncs         map[string]map[string][]analysis.UnusedFunc // the functions that nothing reaches, by module and file
	goVulns             map[string][]analysis.GoVuln                // the vulnerabilities that the code reaches, by module
	moduleChecks        map[string]*moduleCheck                     // the checks of whole modules, by kind and module
	moduleRoots         map[string]string                           // the module of a directory
	vetSeq              uint64
	vetChecked          map[string]string // file -> the content the inspections last ran on
	watcher             *platform.Watcher // reports changes made by other programs
	watchedRoot         string
	watching            bool   // the event loop runs, so there is someone to report changes to
	sigKey              string // what the signature tip was computed for
	sigInfo             *analysis.SignatureInfo
	sigCall             editor.Pos // the bracket that opens the call it is of,
	sigFile             string     // and the file that is in
	sigBusy             bool       // a signature is being worked out,
	sigAgain            bool       // and another was wanted meanwhile
	jediStarting        bool
	jediSeq             int
	completeCancel      context.CancelFunc
	nativeDiagSeq       uint64
	RunTargets          map[string][]analysis.RunTarget
	JumpBackStack       []jumpPlace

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
	PendingLeader string
	Registers     map[rune]string
	Clipboard     string
	SearchForward bool

	// Overlays (Command Menu :, Goto File/Symbol, Find, Complete, Hover, Hints, Refs, Regs)
	Overlay       OverlayMode
	OverlayQuery  string
	overlayTail   string // what is after the cursor in the command line; a tail of OverlayQuery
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
	menuDo        map[string]func() // what the items of a menu shown there do, by their ID
	CodeActionIdx int
	RenameOld     string
	RenameQuery   string

	// Debugger, Tests, Profiler, Embedded Terminal, Output
	Breakpoints     map[string]map[int]bool
	Debug           *debugger.DebugSession
	TestMode        testrunner.TestMode
	TestReport      *testrunner.SuiteReport
	TestReports     map[testrunner.TestMode]*testrunner.SuiteReport
	ProfileMode     testrunner.ProfileMode
	ProfileView     ProfileView
	profileGraph    testrunner.GraphOptions
	FlameProfiles   map[testrunner.ProfileMode]*testrunner.FlameProfile
	profileStates   map[testrunner.ProfileMode]*profileState
	profiled        *profiledRun  // the program that runs to be profiled, or nil
	profileFrom     profileSource // what was measured last
	profileAddr     string        // of the service, if it was one
	profileTime     time.Duration // and for how long
	profileBody     Rect          // where the rows of the profile were drawn last
	profileQuery    string        // the name that is looked for in it
	profileTyping   bool          // it is being typed
	shellPane       *termPane     // the Terminal tab
	runPane         *termPane     // what runs in the Output tab
	debugPane       *termPane     // the terminal of the program being debugged, also in the Output tab
	runProgram      string        // the target of the C project that the user runs and debugs
	runKind         string        // the kind of its background job
	leftTerminalAt  time.Time
	leftTerminalTab string        // the tab of the bottom panel that Ctrl+\ left: terminal or output
	drawing         *ui.WMNode    // the pane that is being drawn, whose title may be the tabs of its group
	wmSelected      int64         // a container chosen above the focused pane in window mode (a)
	wmMarked        []int64       // the nodes marked to be united (x, Alt+click on a title)
	Keys            config.Keymap // the user's shortcuts, from keys.json
	keyPending      []string      // keys that may start a longer shortcut, waiting for the rest
	keyPendingGen   int           // which wait for the rest of a shortcut is the last one
	keymapFeeding   int           // keys being done for a shortcut, which no shortcut takes again
	placeKeysFor    string        // the panel whose keys are shown, till the next key (keyhelp.go)
	placeKeysHidden bool          // F1 hid the keys of window and DEBUG mode
	dialogSeen      string        // the dialog drawn last, whose keys were told when it opened
	tipTitle        string        // what the keys of a tip go on from (keyhelp.go)
	tipKeys         hintList      // the keys a message tells, in a popup till the next key
	tipSeq          int           // how many tips were given: a key hides those given before it
	notices         []*notice     // what is done that ran by itself, at the top right (notify.go)
	noticeSeq       int
	noticeRects     []ui.Rect  // where the notices are drawn
	jobOutcome      jobOutcome // how the job that finished last went, as what finished it knows
	AutoStartShell  bool       // start the shell as soon as the Terminal tab shows
	OutputLines     []string

	// Persistent user & project settings + :settings modal state
	Settings            config.Config
	settingsOrigin      *settingsOrigin // where Settings came from, so a save writes only the user's changes
	ConfigPath          string
	ProjectConfigLoaded bool
	SettingsIdx         int
	SettingsScroll      int
	SettingsFilter      string
	SettingsFiltering   bool

	// Code tools state (AST Selection Ladder, Call Hierarchy, Implementations, Local History, Git Signs/Blame, Bookmarks/TODOs, Recent Locations, Conditional Breakpoints & Live Debug Eval)
	SelectionHistory      []analysis.SpanRange
	spanSelected          analysis.SpanRange // the piece of syntax selectSpan selected last,
	spanAnchor            editor.Pos         // and the selection it made of it
	spanCursor            editor.Pos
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
	BreakpointLogs        map[string]map[int]string           // messages of the breakpoints that tell and do not stop
	RunArgs               []string                            // what the program is started with
	RunEnv                []string                            // NAME=value, added to the program's environment
	Watches               []string                            // what the user watches in the debugger
	CatchRaised           bool                                // stop where the program's own code raises an exception
	Coverage              map[string]map[int]testrunner.Cover // which lines ran when the coverage was last measured
	coverLines            map[string][]string                 // the lines of those files as they were then
	foldPending           bool                                // z waits for what to do with a fold
	Macros                map[rune][]string                   // the keys of the recorded macros
	macroRec              rune                                // the macro that is being recorded, if any
	macroKeys             []string                            // what was typed for it so far
	macroPending          byte                                // q or @ that waits for the name of a macro
	lastMacro             rune                                // the macro that @@ plays
	macroDepth            int                                 // how deep macros play each other now
	macroStop             bool                                // a macro went too deep: all that play end
	bpLines               map[string][]string                 // the lines of the files with breakpoints, as last looked at
	savedState            string                              // what is written down of the project
	debugStarted          time.Time                           // when what is debugged was built
	debugStale            bool                                // the user was told that the source is newer than that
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
	// File safety, crash containment & background analysis
	diskStamps      map[string]diskStamp
	recovered       map[string]string // recovery copies written by this session
	recBusy         map[string]bool   // files whose copy is being written in the background
	recSeq          uint64            // counts the copies taken and dropped
	recMu           sync.Mutex        // guards recWritten, recDropped and the files themselves
	recWritten      map[string]uint64 // the count of the copy of each file that is on disk
	recDropped      map[string]uint64 // the count at which the copy of a file was last dropped
	pendingRecovery map[string]recoveryFile
	eventsMu        sync.Mutex
	eventsOverflow  []func()
	eventsDraining  bool
	panicCount      int
	panicBurst      int
	lastPanic       time.Time
	FatalMsg        string // printed after the terminal is restored
	refreshSeq      uint64
	goDiagSeq       uint64
	cSeq            uint64            // counts the questions about C files
	clangNews       map[string]uint64 // counts, for each file, what clangd has said of it
	moved           *movedNames       // the lines that name the old place of what :mv moved last
	workspaces      []*workspace      // the layouts there are, if more than one was made
	wsIdx, wsLast   int               // the workspace that is shown, and the one shown before it
	wsMovePending   bool              // M was pressed in the window mode: a digit is awaited
	tree            fileTree          // the files of the project as the sidebar shows them
	openDirs        map[string]bool   // the folders of that tree that are open
	movedSeq        uint64            // counts the moves: what is found for an earlier one is dropped
	Find            findState
	found           []PaletteItem // places that g] and g[ go to
	foundIdx        int           // where they went last, or -1
	slowGoDirs      map[string]bool
	slowToRefresh   string          // the project that took too long to refresh inline
	heavyFiles      map[string]bool // files whose analysis is too slow to do at each key
	// markLines are the lines of a file as they were when what is known of its lines was
	// worked out or last moved: its problems, its outline, what can be run in it and what Git
	// says of its lines. They are never written to.
	markLines       map[string][]string
	movedFindings   map[string]movedFindings
	analysisPending string // the heavy file that changed and is not analyzed yet
	analysisSeq     uint64
	keyEdited       bool   // the last key changed a heavy file
	gitBusy         string // Git operation in progress

	sysStats         platform.SysStats
	sysStatsAt       time.Time
	statusTickerStop chan struct{}

	// Unified Tiling Window Manager state (Editor splits + Sidebar + Bottom + Tasks)
	WM                 *ui.WMTree
	WMInitialized      bool
	EditorWins         map[int]*EditorWindow
	TasksOpen          bool
	wmFloatHitboxStart int
	mouseDrag          mouseDragState
	lastClick          lastClick

	// Status toast & latest rendered hitboxes
	StatusMsg       string
	Hitboxes        []Hitbox
	Layout          Layout
	canvas          *ui.Canvas
	prevCanvas      *ui.Canvas
	prevCanvasValid bool
	prevInk         bool // prevCanvas was written for electronic ink
	prevHadOverlay  bool
}

// lastClick is the last click on the text of an editor pane, to tell a second one on its cell.
type lastClick struct {
	col, row int
	at       time.Time
}

type mouseDragState struct {
	Active     bool
	Mode       string     // "move-float", "resize-float", "resize-split", "select", "pan-profile"
	Rect       Rect       // "select": the editor pane the mouse was pressed in
	From       editor.Pos // "select": where in the text it was pressed
	PaneID     string
	Container  *ui.WMNode
	LeftIdx    int
	Horizontal bool
	LastCol    int
	LastRow    int

	// "move-pane": a pane dragged by its title, and where it would be dropped.
	StartCol, StartRow int
	Moved              bool
	DropZone           ui.WMZone
	DropRect           Rect
}

// NewApp opens a directory or file in the IDE.
func NewApp(fsys fs.FileSystem, cols, rows int, cb OutputCallbacks, initialPath string) *App {
	app := newApp(fsys, cols, rows, cb, initialPath)
	app.EnterIDE(initialPath)
	return app
}

// NewProjectApp opens a file of a project, which need not exist yet.
func NewProjectApp(fsys fs.FileSystem, cols, rows int, cb OutputCallbacks, root, file string) *App {
	app := newApp(fsys, cols, rows, cb, root)
	app.enterProject(root, file)
	return app
}

// jumpPlace is a place to go back to: a line of a file from 1, and a byte of the line from 0.
type jumpPlace struct {
	File      string
	Line, Col int
}

func newApp(fsys fs.FileSystem, cols, rows int, cb OutputCallbacks, initialPath string) *App {
	if cols <= 0 || rows <= 0 {
		cols, rows = 120, 36 // the size is not known
	}
	cols, rows = maxInt(cols, minCols), maxInt(rows, minRows)
	startDir, err := os.Getwd()
	if err != nil {
		startDir = string(filepath.Separator)
	}
	if initialPath != "" {
		if fsys.IsDir(initialPath) {
			startDir = initialPath
		} else if fsys.Exists(initialPath) {
			startDir = filepath.Dir(initialPath)
		}
	}

	app := &App{
		FS:                  fsys,
		CB:                  cb,
		Cols:                cols,
		Rows:                rows,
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
		ProfileView:         ViewFlame,
		profileGraph:        defaultGraph,
		FlameProfiles:       make(map[testrunner.ProfileMode]*testrunner.FlameProfile),
		OutputLines:         []string{fmt.Sprintf("Enamisi ready (%s)", platform.HostSummary())},
		Events:              make(chan func(), 256),
		StartedAt:           time.Now(),
		EditorWins:          make(map[int]*EditorWindow),
	}
	app.initToolState()
	app.loadAndApplyConfig(true)
	return app
}

// EnterIDE opens a project directory or file in full-viewport Enamisi TUI mode.
func (a *App) EnterIDE(target string) {
	projectRoot := a.ProjectRoot
	initialFile := ""
	if target != "" {
		resolved := a.FS.ResolvePath(a.ProjectRoot, target)
		if a.FS.IsDir(resolved) {
			projectRoot = resolved
		} else if a.FS.Exists(resolved) {
			projectRoot = filepath.Dir(resolved)
			initialFile = resolved
		}
	}
	if !a.FS.Exists(projectRoot) {
		projectRoot, _ = os.Getwd()
	}
	a.enterProject(projectRoot, initialFile)
}

func (a *App) enterProject(projectRoot, initialFile string) {
	a.InIDE = true
	if projectRoot != a.ProjectRoot {
		a.CloseTerminals()
		a.DocScan.Active = false
		a.DocScan.Background = false
		a.DocScan.ScanID++
		if a.ProjectRoot != "" {
			analysis.CloseProject(a.ProjectRoot)
		}
	}
	a.ProjectRoot = projectRoot
	fs.KnownAs(projectRoot)
	a.loadAndApplyConfig(true)
	a.loadProjectState()
	a.forgetWorkspaces()
	a.OpenTabs = nil
	a.Buffers = make(map[string]*editor.Buffer)
	a.Index = nil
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
	a.PendingLeader = ""
	if a.Vim == nil {
		a.Vim = editor.NewVimState()
	}
	a.Vim.ClearPending()
	a.Vim.Mode = editor.VimNormal
	a.VimMode = editor.VimNormal
	a.RefreshWorkspace()

	named := initialFile // the file that the editor was started on, if it was started on one
	if initialFile == "" {
		initialFile = a.firstFile()
	}
	if initialFile != "" {
		a.resetWinTree(initialFile)
		if a.FS.Exists(initialFile) {
			a.OpenFile(initialFile)
		} else {
			a.NewFile(initialFile)
		}
	} else {
		a.resetWinTree("")
	}
	// Do not block startup running slow native compilers/tests; run real go test & pprof on demand
	a.TestReport = nil
	a.BottomTab = "terminal"
	// The symbols are read in the background: their number is told only if it is known already.
	a.StatusMsg = fmt.Sprintf("Opened %s (%d files)", a.ProjectRoot, len(a.Files))
	if n := len(a.Index.Symbols); n > 0 {
		a.StatusMsg = fmt.Sprintf("Opened %s (%d files, %d symbols indexed)", a.ProjectRoot, len(a.Files), n)
	}

	// The layout that is saved in the project is taken up. A file that the editor was
	// started on is shown in it, in the window that is worked in.
	if a.LoadLayout(false) && named != "" {
		if a.FS.Exists(named) {
			a.OpenFile(named)
		} else {
			a.NewFile(named)
		}
	}
	a.announceRecovery()

	a.prevCanvasValid = false
	a.prevHadOverlay = false
	a.write("\x1b[?1049h\x1b[?25l")
	a.Render()
}

// firstFile chooses what to show when a project is opened: the program nearest to its root, or else
// the source file that is.
func (a *App) firstFile() string {
	const maxRead = 300
	files := slices.Clone(a.Files)
	depth := func(fp string) int { return strings.Count(fp, string(filepath.Separator)) }
	slices.SortStableFunc(files, func(x, y string) int { return depth(x) - depth(y) })
	best, read := "", 0
	for _, fp := range files {
		if !analysis.IsSupportedSource(fp) {
			continue
		}
		if best == "" {
			best = fp
		}
		if read++; read > maxRead {
			break
		}
		src, err := a.FS.ReadFile(fp)
		if err != nil {
			continue
		}
		for _, t := range analysis.FindRunTargets(fp, src) {
			if t.Kind == analysis.TargetMain {
				return fp
			}
		}
	}
	if best == "" && len(files) > 0 {
		best = files[0]
	}
	return best
}

// ExitIDE ends the main loop.
func (a *App) ExitIDE() {
	a.InIDE = false
	a.Overlay = OverlayNone
}

func (a *App) readCurrentContent(fp string) string {
	if buf, ok := a.Buffers[fp]; ok {
		return buf.Content()
	}
	raw, _ := a.FS.ReadFile(fp)
	return raw
}

// textIs tells whether src is what the file has now, in its buffer if it is open.
func (a *App) textIs(fp, src string) bool {
	if buf, ok := a.Buffers[fp]; ok {
		return buf.TextIs(src)
	}
	raw, _ := a.FS.ReadFile(fp)
	return raw == src
}

func (a *App) ensureTab(fp string) *editor.Buffer {
	buf, ok := a.Buffers[fp]
	if !ok {
		buf = a.loadBuffer(fp)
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

// OpenFile shows fp and focuses the editor. Every file has a pane of its own: the one that
// shows it already is brought to the front, or else a new one is opened as a tab beside the
// window that is worked in. The first file of a workspace with none opens a window for it.
func (a *App) OpenFile(fp string) {
	a.syncActiveWindowFromBuffer()
	buf := a.ensureTab(fp)
	switch win := a.activeWindow(); {
	case win == nil:
		a.OpenEditorWindow(fp)
	case win.FilePath == fp || win.FilePath == "":
		win.FilePath = fp
		win.Cursor = buf.Cursor
		win.ScrollTop = buf.ScrollTop
	default:
		said := a.StatusMsg
		if other := a.windowShowing(fp, win); other != nil {
			a.showWindow(other)
		} else {
			a.openFilePane(win, fp, buf)
		}
		a.StatusMsg = said
	}
	a.ActiveFile = fp
	a.Focus = "editor"
	a.showInExplorer(fp) // the project panel shows where the open file is
	a.reanalyzeActive()
	if buf != nil {
		a.recordRecentLocation(fp, buf.Cursor.Line+1, "open")
		if len(vcs.ListSnapshots(fp)) == 0 {
			a.recordLocalHistory(fp, "open", buf.Content())
		}
		a.refreshGitSigns(fp)
		a.refreshGitBlame(fp)
	}
	a.inspectOnOpen(fp)
	a.announceRecovery()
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
	if tabs := a.editorTabs(); tabs != nil {
		a.goToEditorTab(tabs, count, explicitCount)
		return
	}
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
	a.StatusMsg = fmt.Sprintf("Tab %d/%d · %s", target+1, len(a.OpenTabs), filepath.Base(a.OpenTabs[target]))
}

// PrevTab implements gT and [N]gT (previous tab).
func (a *App) PrevTab(count int) {
	if tabs := a.editorTabs(); tabs != nil {
		a.goToEditorTab(tabs, -maxInt(1, count), false)
		return
	}
	if len(a.OpenTabs) == 0 {
		return
	}
	if count < 1 {
		count = 1
	}
	n := len(a.OpenTabs)
	target := (a.ActiveTabIndex() - (count % n) + n) % n
	a.OpenFile(a.OpenTabs[target])
	a.StatusMsg = fmt.Sprintf("Tab %d/%d · %s", target+1, n, filepath.Base(a.OpenTabs[target]))
}

// ResolveProjectFile resolves a path relative to ProjectRoot or matches by suffix/basename in project files.
func (a *App) ResolveProjectFile(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", false
	}
	resolved := a.FS.ResolvePath(a.ProjectRoot, arg)
	if a.Buffers[resolved] != nil {
		return resolved, true
	}
	if a.FS.Exists(resolved) && !a.FS.IsDir(resolved) {
		return resolved, true
	}
	lower := strings.ToLower(filepath.ToSlash(arg))
	for _, f := range a.Files {
		rel := strings.ToLower(a.relPath(f))
		if rel == lower || strings.ToLower(filepath.Base(f)) == lower || strings.HasSuffix(rel, "/"+lower) {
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
			candidate := filepath.Join(a.ProjectRoot, fmt.Sprintf("untitled_%d.go", n))
			if _, exists := a.Buffers[candidate]; !exists && !a.FS.Exists(candidate) {
				buf := editor.NewBuffer(candidate, "package main\n\nfunc main() {\n\t\n}\n")
				a.Buffers[candidate] = buf
				a.OpenTabs = append(a.OpenTabs, candidate)
				a.OpenFile(candidate)
				a.StatusMsg = fmt.Sprintf("Opened new tab %d · %s", len(a.OpenTabs), filepath.Base(candidate))
				return
			}
		}
		return
	}

	fp, exists := a.ResolveProjectFile(arg)
	if exists {
		a.OpenFile(fp)
		a.StatusMsg = fmt.Sprintf("Tab %d/%d · %s", a.ActiveTabIndex()+1, len(a.OpenTabs), filepath.Base(fp))
		return
	}
	a.NewFile(fp)
}

// NewFile opens a tab for a file that does not exist yet; saving creates it.
func (a *App) NewFile(fp string) {
	if a.Buffers[fp] != nil {
		a.OpenFile(fp)
		return
	}
	initial := ""
	if strings.HasSuffix(fp, ".go") {
		initial = "package " + a.goPackageName(filepath.Dir(fp)) + "\n\n"
	}
	a.Buffers[fp] = editor.NewBuffer(fp, initial)
	a.OpenTabs = append(a.OpenTabs, fp)
	a.OpenFile(fp)
	a.StatusMsg = fmt.Sprintf("New tab %d/%d · %s", len(a.OpenTabs), len(a.OpenTabs), filepath.Base(fp))
	a.tip("NEW FILE", ":w", "Save It")
}

var rePackageClause = regexp.MustCompile(`(?m)^package (\w+)`)

// goPackageName guesses the package of a new Go file in dir from the files next to it.
func (a *App) goPackageName(dir string) string {
	for _, fp := range a.Files {
		if filepath.Dir(fp) == dir && strings.HasSuffix(fp, ".go") && !strings.HasSuffix(fp, "_test.go") {
			if src, err := a.FS.ReadFile(fp); err == nil {
				if m := rePackageClause.FindStringSubmatch(src); m != nil {
					return m[1]
				}
			}
		}
	}
	return "main"
}

func (a *App) ActiveBuffer() *editor.Buffer {
	if a.ActiveFile == "" {
		return nil
	}
	return a.ensureTab(a.ActiveFile)
}

func (a *App) syncCompilerDiagnosticsFromRun(projectRoot, activeFile string, outLines []string, ok bool) {
	if ok {
		if len(a.CompilerDiagnostics) > 0 {
			a.CompilerDiagnostics = make(map[string][]analysis.Diagnostic)
			if a.Settings.LiveDiagnostics {
				a.reanalyzeActive()
			}
		}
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

func (a *App) scheduleNativeDiagWarm(buf *editor.Buffer) {
	a.nativeDiagSeq++
	seq, fp := a.nativeDiagSeq, buf.FilePath
	// Not for each key of those that are typed quickly.
	time.AfterFunc(45*time.Millisecond, func() {
		a.PostAsync(func() {
			if a.nativeDiagSeq != seq || a.Buffers[fp] != buf {
				return
			}
			// The lines are joined once, and not at each key for a check that the next key
			// calls off: in the background, where no key waits for it.
			later := buf.Later()
			if analysis.DetectLang(fp) == analysis.LangASM {
				analysis.AsmSyntaxOf(fp, later.Text()) // for colors and comments, which are drawn now
			}
			a.background("diagnostics", func() { a.nativeDiagWarm(fp, later, seq) })
		})
	})
}

// textJoined joins a text in the background and gives it to its buffer at once, if the buffer
// still has those lines: before the analysis that the text was taken for is done. The
// signature of a call waits for the text, and came only after the analysis of a large Python
// file, a quarter of a second and more after the key.
func (a *App) textJoined(fp string, later *editor.Later) {
	later.Text()
	a.PostAsync(func() {
		if buf := a.Buffers[fp]; buf != nil {
			buf.Holds(later)
		}
	})
}

func (a *App) nativeDiagWarm(fp string, later *editor.Later, seq uint64) {
	src := later.Text()
	a.textJoined(fp, later)
	diags := analysis.AnalyzeFile(fp, src)
	syms := analysis.ExtractFileSymbols(fp, src)
	targets := analysis.FindRunTargets(fp, src)
	a.PostAsync(func() {
		if analysis.DetectLang(fp) == analysis.LangPython {
			a.warmPython(fp, src) // if Jedi is not there yet: it is started once
		}
		if buf := a.Buffers[fp]; a.nativeDiagSeq != seq || buf == nil || !buf.Holds(later) {
			return
		}
		if a.Settings.LiveDiagnostics {
			if len(a.CompilerDiagnostics) > 0 {
				if comp := a.CompilerDiagnostics[fp]; len(comp) > 0 {
					diags = analysis.MergeDiagnostics(diags, comp)
				}
			}
			a.Diagnostics[fp] = a.withInspections(fp, diags)
		}
		if a.Index != nil {
			a.Index.ByFile[fp] = syms
		}
		a.RunTargets[fp] = targets
		if buf := a.Buffers[fp]; buf != nil {
			a.marksAreOf(fp, buf.LinesRead()) // all of this is of the lines as they are now
		}
		a.Render()
	})
}

// slowAnalysis is how long the analysis of a file may take and still be done at each key that
// changes it, and analysisPause how long typing has to pause before a slower one is done. They
// are variables for the tests, which cannot depend on how fast the machine is.
var (
	slowAnalysis  = 8 * time.Millisecond
	analysisPause = 150 * time.Millisecond
)

// slowFor is how long the analysis of a file may take at a key. What it costs a key grows with
// the file up to this, and is some 0.4 ms above it. A Go file has 3 ms, not 8: a key in one of
// 3,000 to 6,000 lines took 2.2 to 3 ms. What a Go file waits for is worked out in the
// background when typing pauses, so that waiting costs no key anything. That of the others is
// worked out at once then, and a key typed at that moment waits for it: for them a lower limit
// would only move the cost from one key to another.
//
// What is known of the lines moves with them meanwhile (moveFindings), so that waiting shows
// only in what is new: a function just typed is in the outline when typing pauses.
func slowFor(fp string) time.Duration {
	if analysis.DetectLang(fp) == analysis.LangGo {
		return slowAnalysis * 3 / 8
	}
	return slowAnalysis
}

// reanalyzeActive looks again at the file being edited, after a change to it: for its problems,
// its outline, what can be run in it and what Git says of its lines. Where that takes longer
// than a key should, it waits until typing pauses, and until then the old answers stay.
func (a *App) reanalyzeActive() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	fp := buf.FilePath
	if a.heavyFiles[fp] {
		a.moveFindings(fp, buf, false) // what was found stays with its lines until then
		a.putOffAnalysis(fp)
		return
	}
	start := time.Now()
	a.reanalyze(buf)
	if time.Since(start) > slowFor(fp) {
		if a.heavyFiles == nil {
			a.heavyFiles = make(map[string]bool)
		}
		a.heavyFiles[fp] = true
	}
}

// putOffAnalysis has a heavy file analyzed once no key has changed it for a while.
func (a *App) putOffAnalysis(fp string) {
	if a.analysisPending != "" && a.analysisPending != fp {
		a.settleAnalysis()
	}
	a.analysisSeq++
	seq := a.analysisSeq
	a.analysisPending, a.keyEdited = fp, true
	time.AfterFunc(analysisPause, func() {
		a.PostAsync(func() {
			if seq == a.analysisSeq && a.analysisPending == fp {
				a.settleWhenPaused(fp, seq)
			}
		})
	})
}

// movedFindings tells which outline and which run targets of a file moveFindings wrote itself,
// by their first elements: an analysis puts others in their place.
type movedFindings struct {
	syms    *analysis.Symbol
	targets *analysis.RunTarget
	lines   bool // the lines the marks are of are a copy made for them, which can be written to
}

// marksAreOf notes for which lines the marks of a file were worked out. The slice must not be
// written to again. With nil there is nothing to move: no analysis of the file is waited for.
func (a *App) marksAreOf(fp string, lines []string) {
	if own := a.movedFindings[fp]; own.lines {
		own.lines = false
		a.movedFindings[fp] = own
	}
	if lines == nil {
		delete(a.markLines, fp)
		return
	}
	if a.markLines == nil {
		a.markLines = make(map[string][]string)
	}
	a.markLines[fp] = lines
}

// moveFindings moves what is known of the lines of a file to where those lines are now, while the
// analysis that would find it again is waited for: a problem, a function of the outline, a
// changed line was shown one line off for as long as typing went on after a new line above it.
// What was on a line that is gone is gone with it. Only an edit that changes the number of
// lines moves anything: a key that changes a line where it is costs nothing here, and one that
// adds or removes lines costs a look at each line and each mark, not an analysis.
func (a *App) moveFindings(fp string, buf *editor.Buffer, onlyProblems bool) {
	before := a.markLines[fp]
	if before == nil || len(before) == len(buf.Lines) {
		return
	}
	moved := editor.Moved(before, buf.Lines)
	// The marks are then those of the lines as they are now. The copy of them that is kept here
	// is written where they changed, once what moved has been looked up in it as it was.
	defer func() {
		own := a.movedFindings[fp]
		switch now := buf.LinesRead(); {
		case now != nil:
			a.markLines[fp], own.lines = now, false
		case own.lines:
			a.markLines[fp] = editor.Follow(before, buf.Lines)
		default:
			a.markLines[fp], own.lines = slices.Clone(buf.Lines), true
		}
		if a.movedFindings == nil {
			a.movedFindings = make(map[string]movedFindings)
		}
		a.movedFindings[fp] = own
	}()
	at := func(line int) (int, bool) { // lines of marks are counted from 1
		to, there := moved(line - 1)
		return to + 1, there
	}
	// Each is written anew: what is there now may be shared with what remembers the analysis.
	if diags := a.Diagnostics[fp]; len(diags) > 0 {
		kept := make([]analysis.Diagnostic, 0, len(diags))
		for _, d := range diags {
			if to, there := at(d.Line); there {
				d.Line = to
				kept = append(kept, d)
			}
		}
		a.Diagnostics[fp] = kept
	}
	if onlyProblems {
		return
	}
	// The outline and what can be run are long in a long file. Once they are written anew here
	// they are nobody else's, and are moved where they are from then on.
	own := a.movedFindings[fp]
	if targets := a.RunTargets[fp]; len(targets) > 0 {
		kept := targets[:0]
		if &targets[0] != own.targets {
			kept = make([]analysis.RunTarget, 0, len(targets))
		}
		for _, t := range targets {
			if to, there := at(t.Line); there {
				t.Line = to
				kept = append(kept, t)
			}
		}
		if a.RunTargets[fp], own.targets = kept, nil; len(kept) > 0 {
			own.targets = &kept[0]
		}
	}
	if a.Index != nil && len(a.Index.ByFile[fp]) > 0 {
		syms := a.Index.ByFile[fp]
		kept := syms[:0]
		if &syms[0] != own.syms {
			kept = make([]analysis.Symbol, 0, len(syms))
		}
		for _, s := range syms {
			if to, there := at(s.Line); there {
				s.Line = to
				kept = append(kept, s)
			}
		}
		if a.Index.ByFile[fp], own.syms = kept, nil; len(kept) > 0 {
			own.syms = &kept[0]
		}
	}
	if a.movedFindings == nil {
		a.movedFindings = make(map[string]movedFindings)
	}
	a.movedFindings[fp] = own
	if signs := a.GitSigns[fp]; len(signs) > 0 {
		kept := make(map[int]vcs.GutterSign, len(signs))
		for line, sign := range signs {
			if to, there := at(line); there {
				kept[to] = sign
			}
		}
		a.GitSigns[fp] = kept
	}
}

// readOff is what is read off the text of a file alone, and can be worked out on any goroutine:
// its outline, and what can be run in it.
type readOff struct {
	targets []analysis.RunTarget
	syms    []analysis.Symbol
}

func readOffText(fp, src string) *readOff {
	return &readOff{targets: analysis.FindRunTargets(fp, src), syms: analysis.ExtractFileSymbols(fp, src)}
}

// settleWhenPaused does the analysis that was put off, now that typing pauses. The outline of a
// large Go file and what can be run in it take as long to work out as several keys, and a key
// typed just then would wait for them: they are worked out in the background, and taken if
// the text is still the same when they are there. A command that comes first does it all at
// once, as it needs the answers.
func (a *App) settleWhenPaused(fp string, seq uint64) {
	buf := a.Buffers[fp]
	switch lang := analysis.DetectLang(fp); {
	case buf == nil, lang == analysis.LangC, lang == analysis.LangPython, lang == analysis.LangASM:
		a.settleAnalysis() // other programs answer for these, in the background already
		a.Render()
		return
	}
	// The lines are joined in the background as well: a key typed just then waited for that.
	later := buf.Later()
	a.background("outline", func() {
		start := time.Now()
		a.textJoined(fp, later)
		done := readOffText(fp, later.Text())
		took := time.Since(start)
		a.PostAsync(func() {
			cur := a.Buffers[fp]
			if seq != a.analysisSeq || a.analysisPending != fp || cur == nil || !cur.Holds(later) {
				return // typed on, or done already for a command
			}
			a.analysisPending = ""
			start := time.Now()
			a.reanalyzeWith(cur, done)
			if took+time.Since(start) < slowFor(fp)/2 {
				delete(a.heavyFiles, fp)
			}
			a.Render()
		})
	})
}

// settleAnalysis does now the analysis that was put off, if one was. A file that turns out to
// be quick is analyzed at each key again: the first look at a file is slower than the others.
func (a *App) settleAnalysis() {
	fp := a.analysisPending
	a.analysisPending = ""
	buf := a.Buffers[fp]
	if fp == "" || buf == nil {
		return
	}
	start := time.Now()
	a.reanalyze(buf)
	if time.Since(start) < slowFor(fp)/2 {
		delete(a.heavyFiles, fp)
	}
}

func (a *App) reanalyze(buf *editor.Buffer) { a.reanalyzeWith(buf, nil) }

// reanalyzeWith is reanalyze with what was read off the text of a Go file already, if done is
// given: it must be of the buffer as it is.
func (a *App) reanalyzeWith(buf *editor.Buffer, done *readOff) {
	fp := buf.FilePath
	if a.CompilerDiagnostics != nil {
		delete(a.CompilerDiagnostics, fp)
	}
	lang := analysis.DetectLang(fp)
	if lang == analysis.LangOther && !analysis.IsHTTPFile(fp) {
		// A text in no language that is known here has no problems of its own, no outline and
		// nothing to run, and only Git reads it, if it has a version of it. Its lines are not
		// joined into one text for nobody: in a file of 100,000 lines that was three quarters
		// of what a key cost.
		if a.Settings.LiveDiagnostics {
			a.Diagnostics[fp] = a.withInspections(fp, nil) // of its module, if it is a go.mod
		} else {
			delete(a.Diagnostics, fp)
		}
		a.RunTargets[fp] = nil
		if a.Index != nil {
			a.Index.ByFile[fp] = nil
		}
		a.refreshGitSigns(fp)
		a.marksAreOf(fp, nil) // all of them are of the text as it is, at each key
		return
	}
	// What is known of a C, Python or assembly file comes from other programs and from a look
	// through its whole text, and is worked out in the background, a moment after the last key.
	// At a key nothing is: the lines were joined into one text, that text was hashed to look
	// for an answer that a text just typed cannot have, and its outline was read off it, twice
	// in Python. That was 1.1 to 1.2 ms in a file of 1,000 lines and 2.2 ms in a Python file
	// of 100,000. What is known stays with its lines meanwhile: if it is not known yet of which
	// lines it is, it is worked out here once more.
	isNativeSubproc := lang == analysis.LangC || lang == analysis.LangPython || lang == analysis.LangASM
	if _, known := a.RunTargets[fp]; isNativeSubproc && known && a.markLines[fp] != nil {
		if !a.Settings.LiveDiagnostics {
			delete(a.Diagnostics, fp)
		}
		a.moveFindings(fp, buf, false)
		a.scheduleNativeDiagWarm(buf)
		if lang == analysis.LangC {
			a.refreshC(fp)
		}
		a.refreshGitSigns(fp)
		return
	}
	src := buf.Content()
	// The problems of a file are often not worked out again at this key: a Go package that is
	// slow to check, C and Python, are checked in the background. Until the answer is there
	// they stay with their lines. The rest is worked out below, of the lines as they are.
	a.moveFindings(fp, buf, true)
	a.marksAreOf(fp, buf.LinesRead())
	if lang == analysis.LangASM {
		analysis.AsmSyntaxOf(fp, src) // for colors and comments
	}
	if isNativeSubproc {
		needsWarm := false
		if a.Settings.LiveDiagnostics {
			if cachedDiags, ok := analysis.LookupCachedNativeDiagnostics(fp, src); ok {
				a.Diagnostics[fp] = a.withInspections(fp, cachedDiags)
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
			a.scheduleNativeDiagWarm(buf)
		}
		if lang == analysis.LangC {
			a.refreshC(fp)
		}
		if lang == analysis.LangPython {
			a.warmPython(fp, src)
		}
		a.refreshGitSigns(fp)
		return
	}
	switch {
	case !a.Settings.LiveDiagnostics:
		delete(a.Diagnostics, fp)
	case done != nil && lang == analysis.LangGo:
		// Typing paused in a heavy file: its check is as heavy, and there is no key to wait for.
		a.checkGoInBackground(fp, 0)
	default:
		a.refreshGoDiagnostics(fp, src)
	}
	if done == nil {
		done = readOffText(fp, src)
	}
	a.RunTargets[fp] = done.targets
	if a.Index != nil {
		a.Index.ByFile[fp] = done.syms
	}
	a.refreshGitSigns(fp)
}

// Resize updates terminal dimensions and re-renders if in IDE mode.
func (a *App) Resize(cols, rows int) {
	a.Cols, a.Rows = maxInt(cols, minCols), maxInt(rows, minRows)
	a.prevCanvasValid = false
	if a.InIDE {
		a.write("\x1b[2J\x1b[H")
		a.Render()
	}
}

// HandleKey processes one key as the terminal sends it, or a whole bracketed paste.
func (a *App) HandleKey(raw string) {
	if raw == "" || !a.InIDE {
		return
	}
	pasted := a.handleKey(raw)
	if a.InIDE && !pasted { // what is pasted is drawn by what pastes it
		a.Guard("rendering", a.Render)
	}
}

// handleKey handles a key without drawing what came of it, and tells whether it was a paste.
func (a *App) handleKey(raw string) (pasted bool) {
	// What a command reads has to be of the text as it is. Keys that change the text one after
	// another do not wait for that, nor does text being typed.
	edited := a.keyEdited
	a.keyEdited = false
	if a.analysisPending != "" && !edited && !(a.Focus == "editor" && a.Vim != nil && a.Vim.Mode == editor.VimInsert) &&
		!a.onlyMovesCursor(raw) {
		a.Guard("analysis", a.settleAnalysis)
	}
	// The keys of a panel are told when a key gives it the focus, till the next key.
	if a.keymapFeeding == 0 && raw != "\x1bOP" && raw != "\x1b[11~" {
		defer a.keysAfterKey(a.keysPlace(), a.tipSeq)
	}
	// A macro keeps the keys pressed, not those that shortcuts made of them.
	recording := a.macroRec != 0 && a.macroDepth == 0 && a.keymapFeeding == 0
	switch {
	case strings.HasPrefix(raw, "\x1b[200~") && strings.HasSuffix(raw, "\x1b[201~"):
		if len(a.keyPending) > 0 {
			a.flushKeys()
		}
		a.HandlePaste(raw[6 : len(raw)-6])
		pasted = true
	case a.applyKeymap(raw):
		// one of the user's shortcuts took it
	case (raw == "\x1bOP" || raw == "\x1b[11~") && a.keymapFeeding == 0 && !a.paneHasKeyboard():
		a.toggleKeys() // F1: the keys of where the user is
	case len(raw) > 1 && raw[0] == 0x1b && raw[1] != '[' && raw[1] != 'O' && !a.paneHasKeyboard():
		// Alt+key is for programs in the terminal; to the IDE it is Esc and then the key, typed quickly.
		a.handleKey("\x1b")
		a.handleKey(raw[1:])
		return false // each of the two was recorded by itself
	default:
		a.Guard("key handling", func() { a.handleIDEKey(raw) })
	}
	if recording && a.macroRec != 0 { // not the key that ended the recording
		a.macroKeys = append(a.macroKeys, raw)
	}
	return pasted
}

// onlyMovesCursor tells whether a key, as things are, does no more than move the cursor in the
// text, start a count, or begin typing or a command line. Such a key reads nothing that the
// analysis works out, and does not wait for it: after typing in a large file the first key is
// most often one of these, and the analysis is done in the background when typing has paused.
// A key that some other key waits for is not one of them, whatever it is.
func (a *App) onlyMovesCursor(raw string) bool {
	v := a.Vim
	if a.Focus != "editor" || a.Overlay != OverlayNone || v == nil || v.Mode != editor.VimNormal ||
		a.PendingLeader != "" || a.foldPending || a.macroPending != 0 || a.isWindowMode() ||
		v.PendingOp != 0 || v.PendingTextObj != 0 || v.PendingChar != 0 || v.PendingReg {
		return false
	}
	switch raw {
	case "h", "j", "k", "l", "w", "b", "e", "W", "B", "E", "0", "$", "^",
		"\x1b[A", "\x1b[B", "\x1b[C", "\x1b[D", "\x1b[H", "\x1b[F",
		"1", "2", "3", "4", "5", "6", "7", "8", "9",
		"i", "a", "I", "A", "o", "O", ":", "\x1b":
		return true
	}
	return false
}

// splitUnescaped splits s on sep, treating `\sep` as a literal separator.
func splitUnescaped(s string, sep byte) []string {
	var out []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == sep:
			cur.WriteByte(sep)
			i++
		case s[i] == sep:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(s[i])
		}
	}
	return append(out, cur.String())
}
