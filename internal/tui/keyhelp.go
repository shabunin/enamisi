package tui

import (
	"strings"

	"github.com/shabunin/enamisi/internal/editor"
)

// The keys of where the user is are told in a popup, as the menus of keys (Space, g) are, and
// not in the status bar: those of window mode and of DEBUG mode while they last, and those of
// a panel when it is given the focus, until the next key. F1 shows them, or hides them. The
// user's own shortcuts of the mode are in them, as in the menus.

type hintList = []editor.LeaderHint

var windowKeys = hintList{
	{Key: "h/j/k/l", Label: "Focus"}, {Key: "H/J/K/L", Label: "Move"}, {Key: "w/W", Label: "Next / Previous"},
	{Key: "+/-", Label: "Grow / Shrink"}, {Key: "=", Label: "Equal Sizes"}, {Key: "v/s", Label: "Split Right / Below"},
	{Key: "t", Label: "Turn the Split"}, {Key: "e", Label: "Change Layout"}, {Key: "f", Label: "Float / Tile"},
	{Key: "m", Label: "Maximize"}, {Key: "i", Label: "Minimize"}, {Key: "u", Label: "Restore"},
	{Key: "a/A", Label: "Parent / Child"}, {Key: "x", Label: "Mark"}, {Key: "g", Label: "Unite the Marked"},
	{Key: "q", Label: "Close"}, {Key: "o", Label: "Close the Others"}, {Key: "1-9", Label: "Workspace"},
	{Key: "M", Label: "Move to Workspace"}, {Key: "[/]", Label: "Workspace ← / →"}, {Key: "Tab", Label: "Last Workspace"},
	{Key: "n", Label: "New Workspace"}, {Key: "S", Label: "Sessions"}, {Key: ":", Label: "Command"},
	{Key: "Esc", Label: "Done"},
}

var debugKeys = hintList{
	{Key: "n", Label: "Step Over"}, {Key: "s", Label: "Step Into"}, {Key: "o", Label: "Step Out"},
	{Key: "c", Label: "Continue"}, {Key: "C", Label: "Run to Cursor"}, {Key: "r", Label: "Step Back"},
	{Key: "b", Label: "Breakpoint"}, {Key: "B", Label: "Conditional Breakpoint"}, {Key: "L", Label: "Breakpoints"},
	{Key: "e", Label: "Evaluate"}, {Key: "m", Label: "Set Variable"}, {Key: "W", Label: "Watchpoint"},
	{Key: "p", Label: "Print"}, {Key: "K", Label: "Docs"}, {Key: "u/d", Label: "Stack Up / Down"},
	{Key: "v", Label: "Variables"}, {Key: "w", Label: "Watches"}, {Key: "t", Label: "Threads"},
	{Key: "S", Label: "Stack and Variables"}, {Key: ">", Label: "Console"}, {Key: "x", Label: "Stop"},
	{Key: "Esc", Label: "NORMAL (it goes on)"},
}

var sidebarKeys = hintList{
	{Key: "j/k", Label: "Move"}, {Key: "d/u", Label: "Page Down / Up"}, {Key: "gg/G", Label: "First / Last"},
	{Key: "Enter", Label: "Open"}, {Key: "o", Label: "Open, Stay Here"}, {Key: "h/l", Label: "Fold / Unfold"},
	{Key: "s", Label: "Files / Outline"}, {Key: "m", Label: "Maximize"}, {Key: "+/-", Label: "Wider / Narrower"},
	{Key: "f", Label: "Hints"}, {Key: "Esc", Label: "Editor"},
}

var gitKeys = hintList{
	{Key: "1-4", Label: "Changes Branches Log Stash"}, {Key: "Tab", Label: "Next Tab"}, {Key: "j/k", Label: "Move"},
	{Key: "Space", Label: "Stage / Unstage"}, {Key: "S/U", Label: "Stage / Unstage All"}, {Key: "x", Label: "Discard"},
	{Key: "c", Label: "Commit"}, {Key: "A", Label: "Amend"}, {Key: "v", Label: "Staged / Unstaged Diff"},
	{Key: "h", Label: "Hunks"}, {Key: "[/]", Label: "Hunk ← / →"}, {Key: "H", Label: "Apply the Hunk"},
	{Key: "d/u", Label: "Scroll the Diff"}, {Key: "Enter", Label: "Open / Check Out"}, {Key: "n", Label: "New Branch"},
	{Key: "D", Label: "Delete"}, {Key: "z", Label: "Stash"}, {Key: "p/a", Label: "Pop / Apply Stash"},
	{Key: "F/P/>", Label: "Fetch Pull Push"}, {Key: "r", Label: "Refresh"}, {Key: "Esc", Label: "Editor"},
}

var bottomKeys = map[string]hintList{
	"problems": {{Key: "j/k", Label: "Move"}, {Key: "Enter", Label: "Go There"}, {Key: "o", Label: "Show, Stay Here"}},
	"tests":    {{Key: "Enter", Label: "Run"}, {Key: "1-5", Label: "Unit Bench Race Fuzz Cover"}, {Key: "j/k", Label: "Scroll"}},
	"profiler": {{Key: "Enter", Label: "Profile"}, {Key: "R", Label: "Run the Program"}, {Key: "1-4", Label: "CPU Heap Mutex Blocking"}, {Key: "v", Label: "Next View"},
		{Key: ":flame <kind>", Label: "Profile heap, mutex, goroutine"}},
	"output":   {{Key: "j/k", Label: "Scroll"}, {Key: "d/u", Label: "Page Down / Up"}, {Key: ":doctor", Label: "Check the Toolchains"}},
	"terminal": {{Key: "Enter", Label: "Start the Shell"}},
	"debugger": {{Key: "j/k", Label: "Move"}, {Key: "h/l", Label: "Fold / Unfold"}, {Key: "Enter", Label: "Open"},
		{Key: "m", Label: "Set"}, {Key: "w", Label: "Watch"}, {Key: "W", Label: "Watchpoint"}, {Key: "p", Label: "Print"},
		{Key: "n/s/o", Label: "Step Over Into Out"}, {Key: "c", Label: "Continue"}, {Key: "1-5", Label: "Views"}, {Key: ">", Label: "Console"}},
}

// profileKeys are the keys of the Profiler once there is something to look at, for each view.
var profileKeys = map[ProfileView]hintList{
	ViewTop: {{Key: "j/k", Label: "Move"}, {Key: "s", Label: "Sort by SELF / TOTAL"}},
	ViewGraph: {{Key: "j/k", Label: "What It Calls / Its Caller"}, {Key: "h/l", Label: "Beside"},
		{Key: "</>", Label: "Fewer / More Functions"}, {Key: "d/u H/L", Label: "Scroll"}},
	ViewFlame: {{Key: "j/k", Label: "What It Calls / Its Caller"}, {Key: "h/l", Label: "Beside"},
		{Key: "z", Label: "Give It the Whole Width"}, {Key: "Z", Label: "The Whole Profile"}},
	ViewTree: {{Key: "j/k", Label: "Move"}, {Key: "h/l", Label: "Fold / Unfold"}, {Key: "e", Label: "Unfold All Below"},
		{Key: "c", Label: "Fold Everything"}},
}

var profileCommonKeys = hintList{
	{Key: "Enter", Label: "Go to the Source"}, {Key: "o", Label: "Show It, Stay Here"}, {Key: "/", Label: "Find (n/N Next, Previous)"},
	{Key: "v/V", Label: "Next / Previous View"}, {Key: "1-4", Label: "CPU Heap Mutex Blocking"}, {Key: "r", Label: "Profile Again / So Far"},
	{Key: "R", Label: "Run the Program"}, {Key: "x", Label: "Stop"},
}

var bottomCommonKeys = hintList{
	{Key: "[/]", Label: "Tab ← / →"}, {Key: "m", Label: "Maximize"}, {Key: "+/-", Label: "Taller / Lower"}, {Key: "Esc", Label: "Editor"},
}

var tasksKeys = hintList{
	{Key: "j/k", Label: "Move"}, {Key: "Enter", Label: "Show"}, {Key: "x", Label: "Stop"}, {Key: "X", Label: "Stop All"},
	{Key: "c", Label: "Clear Finished"}, {Key: "m", Label: "Maximize"}, {Key: "+/-", Label: "Grow / Shrink"},
	{Key: "q", Label: "Close"}, {Key: "Esc", Label: "Editor"},
}

// The keys of a panel that has nothing in it yet are those that give it something.
var (
	emptyWorkspaceKeys = hintList{
		{Key: "e", Label: "Editor"}, {Key: "p", Label: "Project"}, {Key: "t", Label: "Terminal"}, {Key: "j", Label: "Tasks"},
		{Key: "r", Label: "The Usual Layout"}, {Key: "Space l", Label: "Every Panel"}, {Key: ":e <file>", Label: "Open a File"},
		{Key: "Space w", Label: "Window Mode"}, {Key: "Space", Label: "The Menu of Keys"}, {Key: ":", Label: "Commands"},
		{Key: "f", Label: "Hints"},
	}
	noRepoKeys  = hintList{{Key: "I", Label: "Make a Git Repo Here"}, {Key: "Esc", Label: "Editor"}}
	noDebugKeys = hintList{{Key: "Space d", Label: "Start Debugging"}, {Key: ":debug", Label: "The Same"}}
)

var terminalKeys = hintList{
	{Key: `C-\`, Label: "Back to the Editor"}, {Key: "Esc", Label: "The Same, Unless the Program Takes It"},
	{Key: "PgUp/PgDn", Label: "Scroll Back / Forward"}, {Key: "Space w", Label: "Window Mode, after C-\\"},
}

// The editor tells its keys only when F1 is pressed: it is given the focus too often.
var editorKeys = hintList{
	{Key: "Enter", Label: "Quick Actions"}, {Key: "f", Label: "Jump Hints"}, {Key: "Space", Label: "The Menu of Keys"},
	{Key: "g", Label: "Go To…"}, {Key: "gd", Label: "Definition"}, {Key: "gr", Label: "References"},
	{Key: "K", Label: "Docs"}, {Key: "Space w", Label: "Window Mode"}, {Key: ":", Label: "Commands"},
}

// The keys of the dialogs, which they used to tell on their bottom line.
type dialogKeyList struct {
	title string
	keys  hintList
}

var dialogKeys = map[OverlayMode]dialogKeyList{
	OverlayBreakpoints: {"BREAKPOINTS", hintList{{Key: "j/k", Label: "Move"}, {Key: "Enter", Label: "Go There"},
		{Key: "Space", Label: "Off / On"}, {Key: "d", Label: "Remove"}, {Key: "D", Label: "Remove All"}, {Key: "Esc", Label: "Close"}}},
	OverlayRecentLocations: {"RECENT LOCATIONS", hintList{{Key: "j/k", Label: "Move"}, {Key: "Enter", Label: "Go There"}, {Key: "Esc", Label: "Close"}}},
	OverlayCallHierarchy: {"CALL HIERARCHY", hintList{{Key: "j/k", Label: "Move"}, {Key: "Tab", Label: "Callers / Callees"},
		{Key: "l/→", Label: "Into the Function"}, {Key: "Enter", Label: "Go There"}, {Key: "Esc", Label: "Close"}}},
	OverlayImplementations: {"IMPLEMENTATIONS", hintList{{Key: "j/k", Label: "Move"}, {Key: "Enter", Label: "Go There"}, {Key: "Esc", Label: "Close"}}},
	OverlayLocalHistory: {"LOCAL HISTORY", hintList{{Key: "j/k", Label: "Choose a Snapshot"}, {Key: "d/u", Label: "Scroll the Diff"},
		{Key: "Enter/r", Label: "Restore It"}, {Key: "Esc", Label: "Close"}}},
	OverlayTodosBookmarks: {"TODOS & BOOKMARKS", hintList{{Key: "j/k", Label: "Move"}, {Key: "Tab", Label: "TODOs / Bookmarks"},
		{Key: "d", Label: "Delete"}, {Key: "Enter", Label: "Go There"}, {Key: "Esc", Label: "Close"},
		{Key: "mm", Label: "Bookmark a Line, in the Editor"}}},
	OverlayCodeActions: {"ACTIONS", hintList{{Key: "1-9", Label: "Run That One"}, {Key: "j/k", Label: "Move"},
		{Key: "Enter", Label: "Run"}, {Key: "Esc", Label: "Close"}}},
	OverlayRename: {"RENAME", hintList{{Key: "Enter", Label: "Rename"}, {Key: "Esc", Label: "Cancel"}}},
	OverlayDebugEval: {"EVALUATE", hintList{{Key: "Enter", Label: "Evaluate, or Set (x = 42)"}, {Key: "C-w", Label: "Watch"},
		{Key: "C-b", Label: "Watchpoint"}, {Key: "Esc", Label: "Close"}}},
	OverlayAbout:           {"ABOUT", hintList{{Key: "c", Label: "Copy the Version"}, {Key: "k", Label: "Your Shortcuts"}, {Key: "Esc", Label: "Close"}}},
	OverlayDocScanProgress: {"SCAN", hintList{{Key: "b/Enter", Label: "Go On in the Background"}}},
	OverlayExCmd: {"COMMAND LINE", hintList{{Key: "Enter", Label: "Run"}, {Key: "Tab", Label: "Complete"},
		{Key: "↑↓", Label: "Choose"}, {Key: "←/→", Label: "Move"}, {Key: "C-a/C-e", Label: "Start / End"},
		{Key: "C-w", Label: "Delete a Word"}, {Key: "C-u", Label: "Clear"}, {Key: "Esc", Label: "Close"}}},
	OverlayFind: {"SEARCH", hintList{{Key: "Enter", Label: "Search"}, {Key: "⌫", Label: "Delete"},
		{Key: "Esc", Label: "Cancel"}, {Key: "n/N", Label: "Next / Previous, After"}}},
	OverlayGotoFile:         {"GO TO FILE", pickerKeys("Open")},
	OverlayGotoSymbol:       {"GO TO SYMBOL", pickerKeys("Go There")},
	OverlayRefs:             {"REFERENCES", pickerKeys("Go There")},
	OverlayBuffers:          {"BUFFERS", pickerKeys("Go to It")},
	OverlayTargets:          {"TARGETS", pickerKeys("Build It")},
	OverlaySearchEverywhere: {"SEARCH EVERYWHERE", pickerKeys("Open or Run")},
}

// pickerKeys are the keys of a list that what is typed filters; enter is what Enter does.
func pickerKeys(enter string) hintList {
	return hintList{{Key: "Enter", Label: enter}, {Key: "↑↓", Label: "Choose"}, {Key: "text", Label: "Filter"},
		{Key: "⌫", Label: "Filter Less"}, {Key: "Esc", Label: "Close"}}
}

var (
	conditionKeys = hintList{{Key: "Enter", Label: "Save"}, {Key: "Esc", Label: "Cancel"}}
	gitPromptKeys = hintList{{Key: "Enter", Label: "Do It"}, {Key: "Esc", Label: "Cancel"}, {Key: "C-u", Label: "Clear"}}
	gitAskKeys    = hintList{{Key: "y", Label: "Yes"}, {Key: "n", Label: "No"}}
)

// dialogPlace is the dialog that is open, as a place whose keys are told: "" for those that
// tell none, as the hints of f, whose labels a popup would cover.
func (a *App) dialogPlace() string {
	switch {
	case a.Overlay == OverlayFindInFiles:
		state, _ := a.Find.keys()
		return "dialog:find:" + state
	case a.Overlay == OverlayDebugEval && a.DebugEvalIsCond:
		return "dialog:condition"
	}
	if _, ok := dialogKeys[a.Overlay]; ok {
		return "dialog:" + string(a.Overlay)
	}
	return ""
}

// dialogKeysOf are the keys of a dialog that dialogPlace named.
func (a *App) dialogKeysOf(place string) (string, hintList) {
	name := strings.TrimPrefix(place, "dialog:")
	switch {
	case strings.HasPrefix(name, "find:"):
		_, keys := a.Find.keys()
		return "FIND", keys
	case name == "condition":
		return "CONDITION", conditionKeys
	case name == "git-prompt":
		return "GIT", gitPromptKeys
	case name == "git-ask":
		return "GIT", gitAskKeys
	}
	d := dialogKeys[OverlayMode(name)]
	return d.title, d.keys
}

// keysPlace is where the user is, for the keys that are told: "" where none are.
func (a *App) keysPlace() string {
	switch {
	case a.PendingLeader != "" || len(a.keyPending) > 0:
		return ""
	case a.Overlay != OverlayNone:
		return a.dialogPlace()
	case a.Focus == "git" && a.Git.PromptMode != "":
		if a.gitPromptIsConfirm() {
			return "dialog:git-ask"
		}
		return "dialog:git-prompt"
	case a.isWindowMode():
		return "window"
	case a.paneHasKeyboard():
		return "terminal"
	case a.Focus == "empty" || (a.WM != nil && a.WMInitialized && !a.WM.HasLeaf()):
		return "empty"
	case a.Focus == "git":
		return "git"
	case a.Focus == "explorer" || a.Focus == "outline":
		return a.Focus
	case a.Focus == "tasks":
		return "tasks"
	case a.Focus == "bottom":
		if _, ok := bottomKeys[a.BottomTab]; ok {
			return "bottom:" + a.BottomTab
		}
		return ""
	case a.isDebugMode():
		return "debug"
	case a.Focus == "editor":
		return "editor"
	}
	return ""
}

// placeKeys are the keys of a place, the user's own of its mode with them.
func (a *App) placeKeys(place string) (string, []keyHint) {
	var title, mode string
	var keys hintList
	switch place {
	case "window":
		title, mode, keys = "WINDOW", "window", windowKeys
	case "debug":
		title, mode, keys = "DEBUG", "debug", debugKeys
	case "explorer":
		title, mode, keys = "PROJECT", "panel", sidebarKeys
	case "outline":
		title, mode, keys = "OUTLINE", "panel", sidebarKeys
	case "git":
		title, mode, keys = "GIT", "panel", gitKeys
		if !a.Git.Status.InRepo {
			keys = noRepoKeys
		}
	case "empty":
		title, mode, keys = "NOTHING OPEN", a.keyModeOf(false), emptyWorkspaceKeys
	case "tasks":
		title, mode, keys = "TASKS", "panel", tasksKeys
	case "editor":
		title, mode, keys = "EDITOR", "normal", editorKeys
	case "terminal":
		title, mode, keys = "TERMINAL", "terminal", terminalKeys
	default:
		if strings.HasPrefix(place, "dialog:") {
			title, keys := a.dialogKeysOf(place)
			hints := make([]keyHint, len(keys))
			for i, h := range keys {
				hints[i] = keyHint{Key: h.Key, Label: h.Label}
			}
			return title + " · F1 hides", hints
		}
		tab, ok := strings.CutPrefix(place, "bottom:")
		if !ok {
			return "", nil
		}
		title, mode = strings.ToUpper(a.panelTitle(tab)), "panel"
		keys = bottomKeys[tab]
		if tab == "debugger" && a.Debug == nil {
			keys = noDebugKeys
		}
		if tab == "profiler" && a.profileState() != nil {
			keys = append(append(hintList{}, profileKeys[a.ProfileView]...), profileCommonKeys...)
		}
		keys = append(append(hintList{}, keys...), bottomCommonKeys...)
	}
	return a.mergeHints(title+" · F1 hides", keys, nil, mode)
}

// tip tells the keys that go on from what was just done, which messages in the status bar used
// to tell: in a popup, till the next key. keys are pairs of a key and what it does.
func (a *App) tip(title string, keys ...string) {
	a.tipTitle, a.tipKeys = title, nil
	for i := 0; i+1 < len(keys); i += 2 {
		a.tipKeys = append(a.tipKeys, editor.LeaderHint{Key: keys[i], Label: keys[i+1]})
	}
	a.tipSeq++
}

// tipShown is the tip, if one is shown.
func (a *App) tipShown() (string, []keyHint) {
	if len(a.tipKeys) == 0 || a.PendingLeader != "" || len(a.keyPending) > 0 {
		return "", nil
	}
	hints := make([]keyHint, len(a.tipKeys))
	for i, h := range a.tipKeys {
		hints[i] = keyHint{Key: h.Key, Label: h.Label}
	}
	return a.tipTitle, hints
}

// windowKey is a key of window mode as it is pressed from where the user is.
func (a *App) windowKey(k string) string {
	if a.isWindowMode() {
		return k
	}
	return "Space w " + k
}

// readOnlyInDebug tells that DEBUG mode does not change the code, and how to leave it.
func (a *App) readOnlyInDebug() {
	a.StatusMsg = "DEBUG mode is read-only"
	a.tip("DEBUG", "Esc", "NORMAL, to edit (it goes on)", "x", "Stop Debugging")
}

// noDebugger tells that no debugger runs, for what to do needs one, and how to start one.
func (a *App) noDebugger(toDo string) {
	a.StatusMsg = "No debugger is running"
	if toDo != "" {
		a.StatusMsg += " to " + toDo
	}
	a.tip("DEBUG", "Space d", "Start Debugging", ":debug", "The Same")
}

// placeKeysShown tells whether the keys of where the user is are shown: those of window and
// DEBUG mode unless F1 hid them, and those of a panel just given the focus. A tip is shown
// instead of them while it lasts.
func (a *App) placeKeysShown() (string, []keyHint) {
	place := a.keysPlace()
	switch {
	case place == "" || len(a.tipKeys) > 0:
		return "", nil
	case lastingKeys(place):
		if a.placeKeysHidden {
			return "", nil
		}
	case place != a.placeKeysFor:
		return "", nil
	}
	return a.placeKeys(place)
}

// toggleKeys is F1: the keys of where the user is, shown or hidden.
func (a *App) toggleKeys() {
	if len(a.tipKeys) > 0 {
		a.tipKeys = nil
		return
	}
	place := a.keysPlace()
	switch place {
	case "":
		a.StatusMsg = "No keys of their own here"
		a.tip("KEYS", "Space", "The Menu of Keys")
	case "window", "debug", "empty":
		a.placeKeysHidden = !a.placeKeysHidden
	default:
		if a.placeKeysFor == place {
			a.placeKeysFor = ""
		} else {
			a.placeKeysFor = place
		}
	}
}

// keysOfOpenedDialog tells the keys of a dialog that opened by itself, as one does whose
// search took a while: one that a key or a click opened is told by keysAfterKey.
func (a *App) keysOfOpenedDialog() {
	if a.Overlay == OverlayNone && a.dialogSeen == "" {
		return
	}
	place := a.dialogPlace()
	if place != "" && place != a.dialogSeen {
		a.placeKeysFor = place
	}
	a.dialogSeen = place
}

// keysAfterKey shows the keys of a panel that a key gave the focus to, and hides those of one
// that the focus was in before: they are told until the next key. So is a tip: tips is how
// many were given before the key.
func (a *App) keysAfterKey(before string, tips int) {
	if a.tipSeq == tips {
		a.tipKeys = nil
	}
	switch after := a.keysPlace(); {
	case after == "editor": // told on F1 only
		a.placeKeysFor = ""
	case after != before && !lastingKeys(after):
		a.placeKeysFor = after
	case after == before:
		a.placeKeysFor = ""
	}
}

// placeKeysOn tells, at little cost, whether placeKeysShown may show anything.
func (a *App) placeKeysOn() bool {
	if a.placeKeysFor != "" || len(a.tipKeys) > 0 {
		return true
	}
	return !a.placeKeysHidden && (a.isWindowMode() || a.isDebugMode() || a.keysPlace() == "empty")
}

// lastingKeys tells whether the keys of a place are told for as long as the user is there:
// in window and DEBUG mode, and where nothing is open, which has nothing else to look at.
func lastingKeys(place string) bool {
	return place == "window" || place == "debug" || place == "empty"
}
