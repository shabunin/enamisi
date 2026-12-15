package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/search"
	"github.com/shabunin/enamisi/internal/ui"
)

// Searching, and replacing, text in the files of the project.

const (
	findText  = iota // what to look for
	findWith         // what to replace it with
	findFiles        // where to look
	findList         // what was found
)

// mostFound is how many lines are shown.
const mostFound = 5000

type findState struct {
	query     search.Query // but for what is in the fields
	fields    [findList]string
	field     int  // the one that has the keyboard
	fresh     bool // typing replaces what is in the field
	word      bool // it looks for the word that the cursor was on
	replacing bool
	confirm   bool // asking whether to replace

	list    []search.Match
	changed []string // the lines as they would be, if replacing
	places  int
	files   int
	more    bool // than mostFound
	big     int  // how many files are too big to look in
	busy    bool
	err     string
	idx     int
	top     int
	rows    int          // how many are to be seen
	out     map[int]bool // lines in which nothing is to be replaced

	tree   *search.Tree
	seq    int
	cancel context.CancelFunc

	shown struct { // what the preview shows
		seq   int
		path  string
		lines []string
	}
}

// OpenFindInFiles opens the search in files. Without text it looks for what is selected, or for
// what it was looking for before.
func (a *App) OpenFindInFiles(text string, replacing bool) {
	f := &a.Find
	given := text != ""
	if buf := a.ActiveBuffer(); buf != nil && buf.Anchor != nil {
		if !given {
			text = a.selectedLine(buf)
		}
		a.clearVisualSelection(buf)
	}
	if text != "" && text != f.fields[findText] {
		f.fields[findText] = text
		f.list, f.idx = nil, 0
	}
	if text != "" && !given {
		f.query.Regexp = false // it is code
	}
	f.replacing, f.confirm = replacing, false
	f.tree = search.NewTree(a.ProjectRoot)
	a.Overlay = OverlayFindInFiles
	if given && !replacing {
		a.focusFind(findList)
	} else {
		a.focusFind(findText)
	}
	a.findAgain()
}

// findWord looks for the word at the cursor.
func (a *App) findWord() {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	word := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	if word == "" {
		a.StatusMsg = "There is no word under the cursor"
		return
	}
	a.Find.query, a.Find.word = search.Query{Word: true, Case: true}, true
	a.OpenFindInFiles(word, false)
}

// selectedLine returns the selected text, if it is in one line.
func (a *App) selectedLine(buf *editor.Buffer) string {
	start, end, ok := buf.SelectionBounds()
	if !ok || start.Line != end.Line {
		return ""
	}
	line := buf.Lines[start.Line]
	if a.Vim != nil && a.Vim.Mode == editor.VimVisual {
		end.Col = editor.StepColRight(line, end.Col, 1)
	}
	return line[min(start.Col, len(line)):min(end.Col, len(line))]
}

func (a *App) focusFind(field int) {
	f := &a.Find
	if field == findWith && !f.replacing {
		field = findText
	}
	f.field, f.fresh = field, field != findList
	a.overlayTail = ""
	if field != findList {
		a.OverlayQuery = f.fields[field]
	}
}

// findAgain looks for what is asked for now, in the background.
func (a *App) findAgain() {
	f := &a.Find
	f.seq++
	seq := f.seq
	if f.cancel != nil {
		f.cancel()
		f.cancel = nil
	}
	f.err, f.busy = "", false
	q, with := f.query, ""
	q.Text, q.Files = f.fields[findText], f.fields[findFiles]
	if f.replacing {
		with = f.fields[findWith]
	}
	switch {
	case q.Text == "":
		a.showFound(search.Result{}, nil)
		return
	case a.FS == nil || !a.FS.IsOS():
		f.err = "there are no files to search"
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel, f.busy = cancel, true
	tree, edited, replacing := f.tree, a.openBufferOverrides(""), f.replacing
	a.background("search", func() {
		defer cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond): // until more is typed, perhaps
		}
		found, err := search.Find(ctx, tree, q, edited, mostFound)
		var changed []string
		if err == nil && replacing {
			lines := make([]string, len(found.Lines))
			for i, m := range found.Lines {
				lines[i] = m.Text
			}
			changed, err = search.Replace(q, lines, with)
		}
		a.PostAsync(func() {
			if seq != a.Find.seq {
				return
			}
			f.busy = false
			a.showFound(found, changed)
			if err != nil {
				f.err = err.Error()
			}
			if a.Overlay == OverlayFindInFiles {
				a.Render()
			}
		})
	})
}

// showFound takes in what was found. The same line as before stays chosen, or the next one.
func (a *App) showFound(found search.Result, changed []string) {
	f := &a.Find
	list := found.Lines
	idx := 0
	if f.idx > 0 && f.idx < len(f.list) {
		was := f.list[f.idx]
		idx = slices.IndexFunc(list, func(m search.Match) bool {
			return m.Path > was.Path || m.Path == was.Path && m.Line >= was.Line
		})
		if idx < 0 {
			idx = max(0, len(list)-1)
		}
	}
	f.list, f.changed, f.more, f.big, f.idx, f.out = list, changed, found.More, found.Big, idx, nil
	f.places, f.files = 0, 0
	for i, m := range list {
		f.places += max(1, len(m.Spans))
		if i == 0 || list[i-1].Path != m.Path {
			f.files++
		}
	}
}

// --- Keys ---

func (a *App) handleFindInFilesKey(raw string) {
	f := &a.Find
	if f.confirm {
		f.confirm = false
		if raw == "y" || raw == "Y" {
			a.replaceFound(-1)
		}
		return
	}
	switch raw {
	case "\x1b[A", "\x1bOA":
		a.moveFind(-1)
		return
	case "\x1b[B", "\x1bOB":
		a.moveFind(1)
		return
	case "\x1b[5~":
		a.moveFind(-max(1, f.rows-1))
		return
	case "\x1b[6~":
		a.moveFind(max(1, f.rows-1))
		return
	case "\t", "\x1b[Z":
		step := 1
		if raw != "\t" {
			step = findList
		}
		next := (f.field + step) % (findList + 1)
		if next == findWith && !f.replacing {
			next = (next + step) % (findList + 1)
		}
		a.focusFind(next)
		return
	case "\r", "\n":
		switch {
		case f.field == findList || !f.replacing:
			a.openFound(f.idx)
		case f.field == findText:
			a.focusFind(findWith)
		default:
			a.focusFind(findList)
		}
		return
	}
	if f.field == findList {
		a.handleFoundKey(raw)
		return
	}
	erases := raw == "\x7f" || raw == "\b"
	if f.fresh && (erases || isTypedText(raw)) {
		a.clearFindField()
	}
	f.fresh = false
	if !erases || a.OverlayQuery != "" {
		a.editCommandLine(raw)
	}
	a.findFieldChanged()
}

// clearFindField makes room for something else to look for.
func (a *App) clearFindField() {
	f := &a.Find
	a.OverlayQuery, a.overlayTail, f.fresh = "", "", false
	if f.word && f.field == findText {
		f.query.Word, f.query.Case, f.word = false, false, false
	}
}

// findFieldChanged takes in what was typed.
func (a *App) findFieldChanged() {
	f := &a.Find
	if f.fields[f.field] == a.OverlayQuery {
		return
	}
	f.fields[f.field] = a.OverlayQuery
	if f.field != findWith {
		f.idx = 0
	}
	a.findAgain()
}

// pasteFind takes in pasted text.
func (a *App) pasteFind(text string) {
	f := &a.Find
	if f.field == findList || f.confirm {
		return
	}
	if f.fresh {
		a.clearFindField()
	}
	a.editCommandLine(oneLine(text))
	a.findFieldChanged()
}

// handleFoundKey handles keys while the list has the keyboard.
func (a *App) handleFoundKey(raw string) {
	f := &a.Find
	switch raw {
	case "j":
		a.moveFind(1)
	case "k":
		a.moveFind(-1)
	case "g":
		a.moveFind(-len(f.list))
	case "G":
		a.moveFind(len(f.list))
	case "c", "w", "x", "R":
		a.toggleFind(raw)
	case "/", "i":
		a.focusFind(findText)
	case "q":
		a.Overlay = OverlayNone
	case " ":
		if f.replacing && f.idx < len(f.list) {
			if f.out == nil {
				f.out = make(map[int]bool)
			}
			f.out[f.idx] = !f.out[f.idx]
			a.moveFind(1)
		}
	case "r":
		if f.replacing && f.idx < len(f.list) {
			a.replaceFound(f.idx)
		}
	case "a":
		f.confirm = f.replacing && len(f.list) > 0
	}
}

func (a *App) toggleFind(what string) {
	f := &a.Find
	f.word = false
	switch what {
	case "c":
		f.query.Case = !f.query.Case
	case "w":
		f.query.Word = !f.query.Word
	case "x":
		f.query.Regexp = !f.query.Regexp
	case "R":
		f.replacing = !f.replacing
		if f.replacing {
			a.focusFind(findWith)
		}
	}
	a.findAgain()
}

func (a *App) moveFind(by int) {
	f := &a.Find
	f.idx = max(0, min(f.idx+by, len(f.list)-1))
}

// openFound goes to what was found. `g]` and `g[` then go to the next and the previous place.
func (a *App) openFound(idx int) {
	f := &a.Find
	if idx < 0 || idx >= len(f.list) {
		return
	}
	a.found = make([]PaletteItem, len(f.list))
	for i, m := range f.list {
		col := 1
		if len(m.Spans) > 0 && !m.Cut {
			col = m.Spans[0][0] + 1
		}
		a.found[i] = PaletteItem{ID: fmt.Sprintf("ref:%d", i), Label: fmt.Sprintf("%s:%d", filepath.Base(m.Path), m.Line),
			Detail: m.Text, Category: "Found", FilePath: m.Path, Line: m.Line, Col: col}
	}
	a.Overlay = OverlayNone
	if !f.query.Regexp {
		a.FindQuery = f.fields[findText]
	}
	a.executePaletteItem(a.found[idx])
	a.Focus = "editor"
	a.StatusMsg = fmt.Sprintf("%d of %d", idx+1, len(a.found))
	a.tip("FOUND", "g]", "Next", "g[", "Previous")
}

// nextFound goes to a place after, or before, the one that was gone to last.
func (a *App) nextFound(by int) {
	if len(a.found) == 0 {
		a.StatusMsg = "Nothing was searched for yet"
		a.tip("FIND", "Space /", "Find in Files", "gr", "Find References")
		return
	}
	next := a.foundIdx + by
	if next < 0 || next >= len(a.found) {
		a.StatusMsg = fmt.Sprintf("There are no more places than these %d", len(a.found))
		return
	}
	a.executePaletteItem(a.found[next])
	a.StatusMsg = fmt.Sprintf("%d of %d", next+1, len(a.found))
}

// lineNear returns where in a buffer a line is that was line, counted from 1, before the buffer
// was edited.
func lineNear(buf *editor.Buffer, line int, text string) int {
	text = strings.TrimSpace(text)
	for d := range 500 {
		for _, l := range []int{line + d, line - d} {
			if l >= 1 && l <= len(buf.Lines) && strings.TrimSpace(buf.Lines[l-1]) == text {
				return l
			}
		}
	}
	return line
}

// replaceFound replaces what was found in one line, or in all.
func (a *App) replaceFound(only int) {
	f := &a.Find
	switch {
	case a.isDebugMode():
		a.StatusMsg = "Refused: code is read-only while debugging"
		return
	case f.busy || len(f.changed) != len(f.list):
		a.StatusMsg = "Still searching, please try again"
		return
	case only < 0 && f.more:
		a.StatusMsg = fmt.Sprintf("Refused: these are only the first %d lines, please narrow the search down", mostFound)
		return
	}
	files := make(map[string][]string)
	lines, cut := 0, 0
	for i, m := range f.list {
		switch {
		case only >= 0 && i != only, only < 0 && f.out[i], f.changed[i] == m.Text:
			continue
		case m.Cut:
			cut++
			continue
		}
		content, ok := files[m.Path]
		if !ok {
			content = strings.Split(a.readCurrentContent(m.Path), "\n")
			files[m.Path] = content
		}
		if m.Line > len(content) || strings.TrimSuffix(content[m.Line-1], "\r") != m.Text {
			a.StatusMsg = fmt.Sprintf("Refused: %s has changed meanwhile, please try again", filepath.Base(m.Path))
			a.findAgain()
			return
		}
		content[m.Line-1] = f.changed[i] + content[m.Line-1][len(m.Text):]
		lines++
	}
	edits := make(map[string]string, len(files))
	for fp, content := range files {
		edits[fp] = strings.Join(content, "\n")
	}
	if lines > 0 {
		err := a.applyFileEdits(edits, "replace")
		a.RefreshWorkspace()
		a.reanalyzeActive()
		a.syncActiveWindowFromBuffer()
		a.findAgain()
		if err != nil {
			a.StatusMsg = "Incomplete: " + err.Error()
			return
		}
	}
	a.StatusMsg = fmt.Sprintf("Replaced in %d line(s) of %d file(s)", lines, len(edits))
	if cut > 0 {
		a.StatusMsg += fmt.Sprintf(", but not in %d that are very long", cut)
	}
}

// --- Drawing ---

func (a *App) renderFindInFiles() string {
	f := &a.Find
	w := clampInt(a.Cols-4, 20, 150)
	h := maxInt(8, a.Rows-3)
	title := " Find in Files "
	if f.replacing {
		title = " Replace in Files "
	}
	var out strings.Builder
	spec := ui.ModalSpec{ID: "search", Rect: a.fitDialog(ui.Rect{X: (a.Cols - w) / 2, Y: 1, W: w, H: h}), Title: title, Closable: true}
	ui.RenderInteractiveModal(&out, spec, a.addHitbox, func(body ui.Rect, sink ui.HitboxSink) []string {
		rows := a.findFieldRows(body, sink)
		rows = append(rows, ruleWith(body.W, f.summary()))

		// Two thirds for the list, and one for the file that the chosen line is in.
		free := maxInt(1, body.H-len(rows)-1)
		preview := 0
		if free >= 14 && len(f.list) > 0 {
			preview = free / 3
		}
		f.rows = free - preview
		if preview > 0 {
			f.rows--
		}
		f.top = clampInt(f.top, f.idx-f.rows+1, f.idx)
		f.top = maxInt(0, minInt(f.top, len(f.list)-f.rows))
		for i := f.top; i < f.top+f.rows; i++ {
			if i >= len(f.list) {
				rows = append(rows, "")
				continue
			}
			sink(body.Y+len(rows), body.X, body.X+body.W-1, "find-row", "", i)
			rows = append(rows, a.findRow(i, body.W))
		}
		if preview > 0 {
			m := f.list[f.idx]
			rows = append(rows, ruleWith(body.W, "\x1b[38;5;81m"+a.relPath(m.Path)+"\x1b[0m"))
			rows = append(rows, a.findPreview(m, body.W, preview)...)
		}
		return append(rows, f.help())
	})
	return out.String()
}

// ruleWith draws a line with a text in it.
func ruleWith(width int, text string) string {
	if text != "" {
		text = " " + text + " "
	}
	return ui.FitANSI(" \x1b[38;5;242m──\x1b[0m"+text+"\x1b[38;5;242m"+strings.Repeat("─", maxInt(0, width-4-ui.VisibleWidth(text)))+"\x1b[0m", width)
}

func (f *findState) summary() string {
	big := ""
	if f.big > 0 {
		big = fmt.Sprintf("\x1b[38;5;245m · not looked into %d very big file(s)\x1b[0m", f.big)
	}
	switch {
	case f.err != "":
		return "\x1b[38;5;203m" + f.err + "\x1b[0m"
	case f.busy && len(f.list) == 0:
		return "\x1b[38;5;245msearching…\x1b[0m"
	case f.fields[findText] == "":
		return ""
	case f.more:
		return fmt.Sprintf("\x1b[38;5;220mthe first %d lines\x1b[0m", len(f.list)) + big
	case len(f.list) == 0:
		return "\x1b[38;5;245mnothing\x1b[0m" + big
	}
	return fmt.Sprintf("\x1b[38;5;252m%d in %d file(s)\x1b[0m", f.places, f.files) + big
}

func (f *findState) help() string {
	dim := func(s string) string { return " \x1b[38;5;245m" + s + "\x1b[0m" }
	switch {
	case f.confirm:
		n := len(f.list)
		for _, out := range f.out {
			if out {
				n--
			}
		}
		return fmt.Sprintf(" \x1b[1;38;5;220mReplace in %d line(s)?\x1b[0m", n)
	}
	return dim("") // the keys are in a popup (keyhelp.go)
}

// keys are the keys of the dialog as it is now, and what it is now, which changes them.
func (f *findState) keys() (string, hintList) {
	switch {
	case f.confirm:
		return "confirm", hintList{{Key: "y", Label: "Replace"}, {Key: "any other", Label: "Do Not"}}
	case f.field == findList && f.replacing:
		return "list-replace", hintList{{Key: "a", Label: "Replace All"}, {Key: "r", Label: "Replace This One"},
			{Key: "Space", Label: "Leave It Out"}, {Key: "Enter", Label: "Open"}, {Key: "j/k", Label: "Move"},
			{Key: "c", Label: "Case"}, {Key: "w", Label: "Word"}, {Key: "x", Label: "Regexp"},
			{Key: "R", Label: "Only Find"}, {Key: "Esc", Label: "Close"}}
	case f.field == findList:
		return "list", hintList{{Key: "Enter", Label: "Open"}, {Key: "j/k", Label: "Move"}, {Key: "c", Label: "Case"},
			{Key: "w", Label: "Word"}, {Key: "x", Label: "Regexp"}, {Key: "R", Label: "Replace"},
			{Key: "/", Label: "Back to the Text"}, {Key: "Esc", Label: "Close"}}
	}
	enter := "Open"
	if f.replacing {
		enter = "Next Field"
	}
	return "fields", hintList{{Key: "Enter", Label: enter}, {Key: "↑↓", Label: "Choose"},
		{Key: "Tab", Label: "Next Field, Then the List"}, {Key: "Esc", Label: "Close"}}
}

// findFieldRows draws the fields.
func (a *App) findFieldRows(body ui.Rect, sink ui.HitboxSink) []string {
	f := &a.Find
	var rows []string
	field := func(which int, name, empty string, width int) string {
		sink(body.Y+len(rows), body.X, body.X+body.W-1, "find-field", "", which)
		text := "\x1b[38;5;252m" + oneLine(f.fields[which]) + "\x1b[0m"
		switch {
		case f.field == which && f.fresh && f.fields[which] != "":
			text = "\x1b[7m" + f.fields[which] + "\x1b[0m\x1b[48;5;220m \x1b[0m"
		case f.field == which:
			text = "\x1b[1;38;5;255m" + a.commandLineText()
		case f.fields[which] == "":
			text = "\x1b[38;5;241m" + empty + "\x1b[0m"
		}
		return ui.FitANSI(fmt.Sprintf(" \x1b[38;5;81m%-8s\x1b[0m %s", name, text), width)
	}

	// The switches are at the right of the first one.
	switches := []struct {
		key, label string
		on         bool
	}{{"c", "Aa", f.query.Case}, {"w", "W", f.query.Word}, {"x", ".*", f.query.Regexp}}
	width := 1
	for _, s := range switches {
		width += len(s.label) + 3
	}
	row := field(findText, "Find", "", maxInt(10, body.W-width))
	col := body.X + maxInt(10, body.W-width)
	for _, s := range switches {
		v := ui.VariantMuted
		if s.on {
			v = ui.VariantPrimary
		}
		badge := ui.Badge(s.label, v)
		sink(body.Y, col, col+ui.VisibleWidth(badge)-1, "find-toggle", s.key, 0)
		col += ui.VisibleWidth(badge) + 1
		row += badge + " "
	}
	rows = append(rows, row)
	if f.replacing {
		rows = append(rows, field(findWith, "Replace", "(with nothing)", body.W))
	}
	return append(rows, field(findFiles, "Files", "all · or, for example: *.go, internal/tui, !*_test.go", body.W))
}

// findRow draws a line that was found.
func (a *App) findRow(i, width int) string {
	f := &a.Find
	m := f.list[i]
	where := fmt.Sprintf("%s:%d", a.relPath(m.Path), m.Line)
	if over := utf8.RuneCountInString(where) - width*2/5; over > 0 {
		where = "…" + string([]rune(where)[over+1:])
	}
	left := width - ui.VisibleWidth(where) - 2
	mark, text, spans, color := " ", m.Text, m.Spans, "\x1b[1;38;5;220m"
	if f.replacing && i < len(f.changed) {
		mark = " \x1b[38;5;114m✓\x1b[0m "
		if f.out[i] {
			mark = "   "
		} else if next := f.changed[i]; next != text && len(spans) > 0 {
			// What is before the first place and after the last one is as it was.
			end := maxInt(spans[0][0], len(next)-(len(text)-spans[len(spans)-1][1]))
			text, spans, color = next, [][2]int{{spans[0][0], end}}, "\x1b[1;38;5;114m"
		}
	}
	styled := ui.FitANSI(mark+foundText(text, spans, left-ui.VisibleWidth(mark), color), left) + " \x1b[38;5;244m" + where + "\x1b[0m"
	return ui.ListRow(styled, "", width, i == f.idx, f.field == findList, false, "")
}

// foundText returns a line in which the places found have a color, the first of which is to be seen.
func foundText(text string, spans [][2]int, width int, color string) string {
	from := len(text) - len(strings.TrimLeft(text, " \t"))
	var b strings.Builder
	if len(spans) > 0 {
		first := minInt(spans[0][0], len(text))
		from = minInt(from, first)
		before := []rune(text[from:first])
		if len(before) > width/4 && len(before)+utf8.RuneCountInString(text[first:maxInt(first, minInt(spans[0][1], len(text)))]) > width {
			from = first - len(string(before[len(before)-width/4:]))
			b.WriteString("\x1b[38;5;244m…\x1b[0m")
		}
	}
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, s)
	}
	for _, s := range spans {
		if s[0] < from || s[1] < s[0] || s[1] > len(text) {
			continue
		}
		b.WriteString("\x1b[38;5;252m" + clean(text[from:s[0]]) + color + clean(text[s[0]:s[1]]) + "\x1b[0m")
		from = s[1]
	}
	b.WriteString("\x1b[38;5;252m" + clean(text[from:]) + "\x1b[0m")
	return b.String()
}

// findPreview draws the part of a file that a line is in.
func (a *App) findPreview(m search.Match, width, height int) []string {
	f := &a.Find
	if f.shown.path != m.Path || f.shown.seq != f.seq {
		f.shown.path, f.shown.seq, f.shown.lines = m.Path, f.seq, nil
		if st, err := os.Stat(m.Path); a.Buffers[m.Path] != nil || err == nil && st.Size() < 4<<20 {
			f.shown.lines = strings.Split(a.readCurrentContent(m.Path), "\n")
		}
	}
	out := make([]string, height)
	first := maxInt(0, minInt(m.Line-1-height/2, len(f.shown.lines)-height))
	for i := range out {
		at := first + i
		if at >= len(f.shown.lines) {
			break
		}
		line := strings.TrimSuffix(f.shown.lines[at], "\r")
		if len(line) > 1000 {
			line = strings.ToValidUTF8(line[:1000], "")
		}
		start, end, color := -1, -1, "\x1b[38;5;240m"
		if at == m.Line-1 {
			color = "\x1b[1;38;5;220m"
			if len(m.Spans) > 0 && !m.Cut && m.Spans[0][1] <= len(line) {
				start, end = m.Spans[0][0], m.Spans[0][1]
			}
		}
		out[i] = ui.FitANSI(fmt.Sprintf("%s%6d\x1b[0m  %s", color, at+1,
			highlightLine(m.Path, line, start, end, -1, -1, "", 0, false, "", nil, nil, nil)), width)
	}
	return out
}

// relPath returns the name that a file is shown and found by: from the root of the project, with
// slashes. One that is not in the project has its full name.
func (a *App) relPath(fp string) string {
	return fs.Rel(a.ProjectRoot, fp)
}

func (a *App) handleFindHitbox(hb Hitbox) bool {
	f := &a.Find
	switch hb.Kind {
	case "find-field":
		a.focusFind(hb.Line)
		f.fresh = false
	case "find-toggle":
		a.toggleFind(hb.Payload)
	case "find-row":
		again := f.idx == hb.Line
		f.idx = hb.Line
		a.focusFind(findList)
		if again {
			a.openFound(hb.Line)
		}
	default:
		return false
	}
	return true
}
