package tui

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"charm-ide/internal/analysis"
)

// The right button of the mouse opens a menu for what it is pressed on: on the text the
// actions for that place, on a file of the sidebar or a tab what is done with a file, on a
// line of the outline, the problems or a list of places the actions for the place it names.
// The menus are drawn and run as the actions are.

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
		menuItem{"Edit", "Rename or move…", "Types :mv — change the new name, then Enter", func() {
			a.openCommandLine("mv " + word + " " + word)
		}},
		menuItem{"Edit", "Delete…", "Types :rm — Enter deletes the file, Esc leaves it", func() {
			a.openCommandLine("rm " + word)
		}},
		menuItem{"Edit", "New file beside it…", "Types :e " + dir, func() {
			a.openCommandLine("e " + dir)
		}},
		menuItem{"Edit", "Copy its path", rel, func() {
			a.copyText(rel)
			a.StatusMsg = "Copied " + rel
		}},
	)
	a.showInExplorer(fp)
	a.openMenu("file "+rel, items)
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
