package tui

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm-ide/internal/analysis"
)

// The right button of the mouse opens a menu for what it is pressed on: on the text the
// actions for that place, on a file of the sidebar or a tab what is done with a file, on a
// line of the outline, the problems or a list of places the actions for the place it names,
// on a row of the Git panel what is done with a change, a branch, a commit or a stash, and in
// the terminal what is done with its text. The menus are drawn and run as the actions are.

// actionKindMenu is the kind of an item of such a menu: what it does is in menuDo, by its ID.
const actionKindMenu analysis.CodeActionKind = "menu"

type menuItem struct {
	category, title, detail string
	do                      func()
}

// openMenu shows a menu in the window of the actions.
func (a *App) openMenu(summary string, items []menuItem) {
	a.menuDo = make(map[string]func(), len(items))
	ctx := analysis.SelectionContext{Summary: summary, TokenStart: -1, TokenEnd: -1}
	for i, it := range items {
		id := "menu-" + strconv.Itoa(i)
		a.menuDo[id] = it.do
		ctx.Actions = append(ctx.Actions, analysis.CodeAction{
			ID: id, Title: it.title, Category: it.category, Detail: it.detail, Kind: actionKindMenu,
		})
	}
	a.CodeActionCtx = ctx
	a.CodeActionIdx = 0
	a.Overlay = OverlayCodeActions
	a.StatusMsg = fmt.Sprintf("Menu of %s — 1-9 / j/k / Enter · Esc close", summary)
}

// openFileMenu shows what can be done with a file. Renaming and deleting type their command
// into the command line, where it is read, changed and run with Enter, or left with Esc.
func (a *App) openFileMenu(fp string, tab bool) {
	rel := a.relPath(fp)
	word := quoteArg(rel)
	dir := ""
	if d := path.Dir(rel); d != "." && !strings.HasPrefix(rel, "/") {
		dir = d + "/"
	}
	items := []menuItem{
		{"Nav", "Open " + path.Base(fp), "", func() { a.executeHitbox(Hitbox{Kind: "explorer", Payload: fp}) }},
		{"Nav", "Open in a window of its own", "", func() {
			a.OpenEditorWindow(fp)
			a.StatusMsg = "Opened " + rel + " in a new window"
		}},
	}
	if tab {
		items = append(items, menuItem{"Edit", "Close", "", func() {
			a.OpenFile(fp)
			a.closeTab(false)
		}})
	}
	items = append(items,
		menuItem{"Edit", "Rename or move…", "Types :mv — change the new name, then Enter. What names the old one is shown after", func() {
			a.openCommandLine("mv " + word + " " + word)
		}},
		menuItem{"Edit", "Delete…", "Types :rm — Enter deletes the file, Esc leaves it", func() {
			a.openCommandLine("rm " + word)
		}},
		menuItem{"Edit", "New file beside it…", "Types :e " + dir + " — a name with / makes a folder", func() {
			a.openCommandLine("e " + dir)
		}},
		menuItem{"Edit", "Copy its path", rel, func() {
			a.copyText(rel)
			a.StatusMsg = "Copied " + rel
		}},
	)
	if !tab && dir != "" {
		// The list has files and no folders: what is done with a folder is asked on a file of it.
		folder := quoteArg(strings.TrimSuffix(dir, "/"))
		items = append(items,
			menuItem{"Folder", "Rename or move its folder…", "Types :mv " + folder + " — change the new name, then Enter", func() {
				a.openCommandLine("mv " + folder + " " + folder)
			}},
			menuItem{"Folder", "Delete its folder…", "Types :rm " + folder + " — Enter tells how many files it holds", func() {
				a.openCommandLine("rm " + folder)
			}},
		)
	}
	a.showInExplorer(fp)
	a.openMenu("file "+rel, items)
}

// openGitMenu shows what can be done with a row of the Git panel, which it selects, so that
// the panel shows what the row is of. What cannot be taken back asks first, as its button
// does. Git may tell the panel other rows while the menu is open: what is picked is done with
// the row that the menu was opened on, wherever it is by then, or not at all.
func (a *App) openGitMenu(idx int) bool {
	if idx < 0 || idx >= a.gitCurrentListLen() {
		return false
	}
	a.Focus, a.SidebarTab = "git", "git"
	a.Git.Idx, a.Git.HunkIdx = idx, 0
	a.refreshGitPreview()
	tab := a.Git.Tab
	// on runs what is picked for the row that has the name the menu was opened on.
	on := func(name string, nameOf func(i int) string, do func(i int)) func() {
		return func() {
			if a.Git.Tab == tab {
				for i := 0; i < a.gitCurrentListLen(); i++ {
					if nameOf(i) == name {
						a.Git.Idx = i
						do(i)
						return
					}
				}
			}
			a.StatusMsg = name + " is not in the list any more"
		}
	}
	copyIt := func(what, text string) menuItem {
		return menuItem{"Edit", "Copy its " + what, text, func() {
			a.copyText(text)
			a.StatusMsg = "Copied " + text
		}}
	}
	var items []menuItem
	summary := ""
	switch tab {
	case gitTabChanges:
		f := a.Git.Status.Files[idx]
		summary = "change " + f.RelPath
		row := func(do func(i int)) func() {
			return on(f.RelPath, func(i int) string { return a.Git.Status.Files[i].RelPath }, do)
		}
		stage := "Unstage"
		if f.Unstaged || f.Untracked {
			stage = "Stage"
		}
		items = append(items, menuItem{"Git", stage, "", row(a.gitToggleStageAt)})
		if a.FS.Exists(f.AbsPath) {
			items = append(items, menuItem{"Nav", "Open the file", "", row(func(int) { a.gitActionOpenSelectedFile() })})
		}
		if !f.Untracked {
			items = append(items, menuItem{"Nav", "Show its diff in Output", "", row(func(int) { a.showGitDiffOf(f.AbsPath) })})
		}
		if f.Unstaged || f.Untracked {
			discard := "Discard its changes…"
			if f.Untracked {
				discard = "Delete it…" // Git has no version of it to go back to
			}
			items = append(items, menuItem{"Git", discard, "Asks first", row(func(int) {
				a.Git.PromptMode, a.Git.PromptInput, a.Git.LastError = "discard", "", ""
			})})
		}
		items = append(items, copyIt("path", f.RelPath))
	case gitTabBranches:
		b := a.Git.Branches[idx]
		summary = "branch " + b.Name
		row := func(do func(i int)) func() {
			return on(b.Name, func(i int) string { return a.Git.Branches[i].Name }, do)
		}
		if !b.Current {
			items = append(items,
				menuItem{"Git", "Check out", "", row(a.gitActionCheckoutBranchAt)},
				menuItem{"Git", "Delete…", "Asks first", row(func(int) { a.gitActionDeleteSelected() })})
		}
		items = append(items, copyIt("name", b.Name))
	case gitTabLog:
		c := a.Git.Commits[idx]
		summary = "commit " + c.Hash
		items = append(items, copyIt("hash", c.Hash), copyIt("subject", c.Subject))
	case gitTabStash:
		st := a.Git.Stashes[idx]
		summary = "stash " + st.Ref
		row := func(do func(i int)) func() {
			return on(st.Ref, func(i int) string { return a.Git.Stashes[i].Ref }, do)
		}
		items = append(items,
			menuItem{"Git", "Apply", "Keeps the stash", row(func(int) { a.gitActionStash("apply") })},
			menuItem{"Git", "Pop", "Applies the stash and drops it", row(func(int) { a.gitActionStash("pop") })},
			menuItem{"Git", "Drop…", "Asks first", row(func(int) { a.gitActionDeleteSelected() })},
			copyIt("name", st.Ref))
	default:
		return false
	}
	a.openMenu(summary, items)
	return true
}

// openTerminalMenu shows what can be done with the text of the terminal or of the program in
// Output. What is dragged over is copied when the button is let go, and stays chosen here.
func (a *App) openTerminalMenu(p *termPane) {
	var items []menuItem
	if p.sel != nil && (p.sel.X0 != p.sel.X1 || p.sel.Y0 != p.sel.Y1) {
		if text := p.sess.SelectedText(p.off, *p.sel); text != "" {
			items = append(items, menuItem{"Edit", "Copy what is selected", firstLine(text), func() {
				a.copyText(text)
				a.StatusMsg = fmt.Sprintf("Copied %d characters", utf8.RuneCountInString(text))
			}})
		}
	}
	if clip := a.Clipboard; clip != "" && p.live() {
		items = append(items, menuItem{"Edit", "Paste", firstLine(clip), func() {
			p.off, p.sel = 0, nil
			p.sess.Paste(clip)
		}})
	}
	items = append(items, menuItem{"Edit", "Copy all of its text", "", func() {
		text := strings.TrimRight(strings.Join(p.sess.Text(false), "\n"), "\n")
		a.copyText(text)
		a.StatusMsg = fmt.Sprintf("Copied %d lines", strings.Count(text, "\n")+1)
	}})
	what := "the terminal"
	if a.BottomTab == "output" {
		what = "the output"
	}
	a.openMenu(what, items)
}

// firstLine is the start of a text, for the line of a menu that says what the text is.
func firstLine(text string) string {
	line, _, more := strings.Cut(strings.TrimSpace(text), "\n")
	if r := []rune(line); len(r) > 40 {
		line, more = string(r[:40]), true
	}
	if more {
		line += "…"
	}
	return line
}

// copyText puts a text where what is yanked goes: the unnamed register and the clipboard.
func (a *App) copyText(text string) {
	a.Clipboard = text
	a.Registers['"'] = text
	a.Registers['+'] = text
	if a.CB.CopyClip != nil {
		a.CB.CopyClip(text)
	}
}

// menuOf opens the menu of what is clickable at a cell, and tells whether there is one.
func (a *App) menuOf(hb Hitbox) bool {
	switch hb.Kind {
	case "explorer":
		a.openFileMenu(hb.Payload, false)
	case "tab":
		a.openFileMenu(hb.Payload, true)
	case "git-select", "git-toggle-stage", "git-discard", "git-checkout":
		return a.openGitMenu(hb.Line)
	case "outline", "problem", "goto":
		// These name a place in the text: the menu is that of the place, once it is shown.
		a.executeHitbox(hb)
		buf := a.ActiveBuffer()
		if buf == nil {
			return true
		}
		if hb.Kind == "outline" && buf.Cursor.Line < len(buf.Lines) {
			// The outline goes to the line of a declaration. Its actions are for the name.
			if col := nameColumnIn(buf.Lines[buf.Cursor.Line], hb.Payload); col >= 0 {
				buf.Cursor.Col = col
			}
		}
		a.Focus = "editor"
		a.syncActiveWindowFromBuffer()
		a.OpenCodeActions()
	default:
		return false
	}
	return true
}

// nameColumnIn finds a name in a line as a word of its own, and returns -1 if it is not there.
func nameColumnIn(line, name string) int {
	if name == "" {
		return -1
	}
	isWord := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
	}
	for from := 0; from < len(line); {
		i := strings.Index(line[from:], name)
		if i < 0 {
			return -1
		}
		i += from
		end := i + len(name)
		if (i == 0 || !isWord(line[i-1])) && (end == len(line) || !isWord(line[end])) {
			return i
		}
		from = i + 1
	}
	return -1
}
