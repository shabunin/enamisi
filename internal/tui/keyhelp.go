package tui

import (
	"strings"

	"charm-ide/internal/editor"
)

// The keys of where the user is are told in a popup, as the menus of keys (Space, g) are, and
// not in the status bar: those of window mode and of DEBUG mode while they last, and those of
// a panel when it is given the focus, until the next key. F1 shows them, or hides them. The
// user's own shortcuts of the mode are in them, as in the menus.

type hintList = []editor.HelixHint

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
	"profiler": {{Key: "Enter", Label: "Profile"}, {Key: "1-5", Label: "What Is Profiled"}, {Key: "j/k", Label: "Scroll"}},
	"output":   {{Key: "j/k", Label: "Scroll"}, {Key: "d/u", Label: "Page Down / Up"}},
	"debugger": {{Key: "j/k", Label: "Move"}, {Key: "h/l", Label: "Fold / Unfold"}, {Key: "Enter", Label: "Open"},
		{Key: "m", Label: "Set"}, {Key: "w", Label: "Watch"}, {Key: "W", Label: "Watchpoint"}, {Key: "p", Label: "Print"},
		{Key: "n/s/o", Label: "Step Over Into Out"}, {Key: "c", Label: "Continue"}, {Key: "1-5", Label: "Views"}, {Key: ">", Label: "Console"}},
}

var bottomCommonKeys = hintList{
	{Key: "[/]", Label: "Tab ← / →"}, {Key: "m", Label: "Maximize"}, {Key: "+/-", Label: "Taller / Lower"}, {Key: "Esc", Label: "Editor"},
}

var tasksKeys = hintList{
	{Key: "j/k", Label: "Move"}, {Key: "Enter", Label: "Show"}, {Key: "x", Label: "Stop"}, {Key: "X", Label: "Stop All"},
	{Key: "c", Label: "Clear Finished"}, {Key: "m", Label: "Maximize"}, {Key: "+/-", Label: "Grow / Shrink"},
	{Key: "q", Label: "Close"}, {Key: "Esc", Label: "Editor"},
}

var terminalKeys = hintList{{Key: `C-\`, Label: "Back to the Editor"}, {Key: "Space w", Label: "Window Mode, after C-\\"}}

// keysPlace is where the user is, for the keys that are told: "" where none are.
func (a *App) keysPlace() string {
	switch {
	case a.Overlay != OverlayNone || a.HelixLeader != "" || len(a.keyPending) > 0:
		return ""
	case a.isWindowMode():
		return "window"
	case a.paneHasKeyboard():
		return "terminal"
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
	case "tasks":
		title, mode, keys = "TASKS", "panel", tasksKeys
	case "terminal":
		title, mode, keys = "TERMINAL", "terminal", terminalKeys
	default:
		tab, ok := strings.CutPrefix(place, "bottom:")
		if !ok {
			return "", nil
		}
		title, mode = strings.ToUpper(a.panelTitle(tab)), "panel"
		keys = append(append(hintList{}, bottomKeys[tab]...), bottomCommonKeys...)
	}
	return a.mergeHints(title+" · F1 hides", keys, nil, mode)
}

// placeKeysShown tells whether the keys of where the user is are shown: those of window and
// DEBUG mode unless F1 hid them, and those of a panel just given the focus.
func (a *App) placeKeysShown() (string, []keyHint) {
	place := a.keysPlace()
	switch {
	case place == "":
		return "", nil
	case place == "window" || place == "debug":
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
	place := a.keysPlace()
	switch place {
	case "":
		a.StatusMsg = "No keys of their own here: Space shows the menu of keys"
	case "window", "debug":
		a.placeKeysHidden = !a.placeKeysHidden
	default:
		if a.placeKeysFor == place {
			a.placeKeysFor = ""
		} else {
			a.placeKeysFor = place
		}
	}
}

// keysAfterKey shows the keys of a panel that a key gave the focus to, and hides those of one
// that the focus was in before: they are told until the next key.
func (a *App) keysAfterKey(before string) {
	switch after := a.keysPlace(); {
	case after != before && after != "window" && after != "debug":
		a.placeKeysFor = after
	case after == before:
		a.placeKeysFor = ""
	}
}

// placeKeysOn tells, at little cost, whether placeKeysShown may show anything.
func (a *App) placeKeysOn() bool {
	if a.placeKeysFor != "" {
		return true
	}
	return !a.placeKeysHidden && (a.isWindowMode() || a.isDebugMode())
}
