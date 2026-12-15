package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/ui"
)

// Rect aliases ui.Rect from the unified UI component library.
type Rect = ui.Rect

// Hitbox aliases ui.Hitbox from the unified UI component library.
type Hitbox = ui.Hitbox

// Layout holds the computed viewport rects for one render pass.
type Layout struct {
	Cols           int
	Rows           int
	SidebarVisible bool
	BottomVisible  bool
	TasksVisible   bool
	HeaderRow      int
	SidebarRect    Rect
	EditorRect     Rect
	BottomRect     Rect
	TasksRect      Rect
	StatusRow      int
}

// minRows and minCols are the smallest terminal the editor is drawn for: the header, a window
// with two lines in its frame, and the status line. A frame drawn for more rows than the
// terminal has ends up on its last row, one row over the other.
const (
	minRows = 6
	minCols = 40
)

// ComputeZenLayout builds a distraction-free, horizontally centered editor layout with generous breathing margins.
func ComputeZenLayout(cols, rows int) Layout {
	cols, rows = maxInt(cols, minCols), maxInt(rows, minRows)
	zenW := cols
	if cols > 88 {
		zenW = cols - 8
		if zenW > 108 {
			zenW = 108
		}
	}
	zenX := (cols - zenW) / 2
	return Layout{
		Cols:           cols,
		Rows:           rows,
		SidebarVisible: false,
		BottomVisible:  false,
		HeaderRow:      0,
		StatusRow:      rows - 1,
		EditorRect:     Rect{X: zenX, Y: 1, W: zenW, H: rows - 2},
	}
}

// StripANSI delegates to ui.StripANSI.
func StripANSI(s string) string { return ui.StripANSI(s) }

// VisibleWidth delegates to ui.VisibleWidth.
func VisibleWidth(s string) int { return ui.VisibleWidth(s) }

// FitANSI delegates to ui.FitANSI.
func FitANSI(s string, width int) string { return ui.FitANSI(s, width) }

// BoxRow delegates to ui.BoxRow.
func BoxRow(content string, width int, borderColor string) string {
	return ui.BoxRow(content, width, borderColor)
}

// BoxBottom delegates to ui.BoxBottom.
func BoxBottom(footer string, width int, borderColor string) string {
	return ui.BoxBottom(footer, width, borderColor)
}

var goSyntaxKeywords = map[string]bool{
	"package": true, "import": true, "func": true, "return": true, "type": true,
	"struct": true, "interface": true, "var": true, "const": true, "if": true,
	"else": true, "for": true, "range": true, "switch": true, "case": true,
	"default": true, "go": true, "defer": true, "select": true, "chan": true,
	"map": true, "break": true, "continue": true, "nil": true, "true": true, "false": true,
}

var goSyntaxTypes = map[string]bool{
	"int": true, "int64": true, "int32": true, "uint": true, "float64": true,
	"string": true, "bool": true, "byte": true, "rune": true, "error": true, "any": true,
}

// InlineHint pairs a non-overlapping virtual hint badge with a matching background/underline highlight
// across the target symbol's exact character span so hint and symbol read as one connected pill.
type InlineHint struct {
	Badge      string
	SymbolLen  int
	LinkBgANSI string
}

// colorizeNames gives the names of a line the colors of what they denote. mapCol converts the byte
// columns of raw into indexes of fg.
func colorizeNames(raw string, fg []string, sem []analysis.SemToken, mapCol func(int) int) {
	th := currentTheme()
	for _, tok := range sem {
		end := tok.Col + len(tok.Name)
		if tok.Col < 0 || end > len(raw) || raw[tok.Col:end] != tok.Name {
			continue // the line changed since it was classified
		}
		if end < len(raw) && (raw[end] == '_' || raw[end] >= 0x80 || unicode.IsLetter(rune(raw[end])) || unicode.IsDigit(rune(raw[end]))) {
			continue // now part of a longer name
		}
		if tok.Kind == "inactive" {
			for i := range fg {
				fg[i] = th.Comment
			}
			return
		}
		color := semColor(th, tok.Kind)
		at := mapCol(tok.Col)
		if color == "" || at < 0 || at >= len(fg) || fg[at] == th.Comment || fg[at] == th.String {
			continue
		}
		for j, n := at, utf8.RuneCountInString(tok.Name); j < at+n && j < len(fg); j++ {
			fg[j] = color
		}
	}
}

// semColor returns the color of an identifier the type checker classified, or "" to keep the
// color its spelling gave it.
func semColor(th ui.ThemePalette, kind string) string {
	switch kind {
	case "type", "interface", "typeparam":
		return th.Type
	case "func", "method":
		return th.Func
	case "const":
		return th.Number
	case "field", "global":
		return th.Upper
	case "package", "macro":
		return th.Preproc
	case "param":
		return th.Ident
	}
	return ""
}

// highlightGoLine colors a line of Go by its spelling and then, where sem classifies an
// identifier that is still in its place, by what the identifier denotes.
// highlightGoLine renders a Go line with cursor, visual selection, active cursor-token highlight,
// matching identifier occurrence highlight, find highlight, jump hints and the marks of findings.
func highlightGoLine(raw string, selStart, selEnd, tokStart, tokEnd int, matchWord string, cursorCol int, showCursor bool, findQuery string, inlineHints map[int]InlineHint, sem []analysis.SemToken, marks []lineMark) string {
	th := currentTheme()
	tw := currentTabWidth()
	expanded := strings.ReplaceAll(raw, "\t", currentTabSpaces())
	if expanded == "" {
		if showCursor {
			return th.CursorBgFg + " \x1b[0m"
		}
		if selStart >= 0 && selEnd >= selStart {
			return th.SelBg + " \x1b[0m"
		}
		return ""
	}

	// Map original byte col -> expanded rune col for cursor, token & selection
	mapCol := func(orig int) int {
		return mapByteColToExpandedRuneIdx(raw, orig, tw)
	}

	expSelStart := -1
	expSelEnd := -1
	if selStart >= 0 && selEnd > selStart {
		expSelStart = mapCol(selStart)
		expSelEnd = mapCol(selEnd)
	}
	expTokStart := -1
	expTokEnd := -1
	if tokStart >= 0 && tokEnd > tokStart {
		expTokStart = mapCol(tokStart)
		expTokEnd = mapCol(tokEnd)
	}
	expCursor := -1
	if showCursor {
		expCursor = mapCol(cursorCol)
	}

	// Build per-rune ANSI foreground color map
	runes := []rune(expanded)
	fg := make([]string, len(runes))
	for i := range fg {
		fg[i] = th.Ident
	}

	i := 0
	for i < len(runes) {
		// Line comment //
		if runes[i] == '/' && i+1 < len(runes) && runes[i+1] == '/' {
			for j := i; j < len(runes); j++ {
				fg[j] = th.Comment
			}
			break
		}
		// Double-quoted or backtick string
		if runes[i] == '"' || runes[i] == '`' {
			quote := runes[i]
			fg[i] = th.String
			i++
			for i < len(runes) {
				fg[i] = th.String
				if runes[i] == '\\' && quote == '"' && i+1 < len(runes) {
					i++
					fg[i] = th.String
					i++
					continue
				}
				if runes[i] == quote {
					i++
					break
				}
				i++
			}
			continue
		}
		// Number
		if unicode.IsDigit(runes[i]) && (i == 0 || !unicode.IsLetter(runes[i-1])) {
			for i < len(runes) && (unicode.IsDigit(runes[i]) || runes[i] == '.') {
				fg[i] = th.Number
				i++
			}
			continue
		}
		// Identifier / keyword / type / function call
		if unicode.IsLetter(runes[i]) || runes[i] == '_' {
			start := i
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) || runes[i] == '_') {
				i++
			}
			word := string(runes[start:i])
			color := th.Ident
			if goSyntaxKeywords[word] {
				color = th.Keyword
			} else if goSyntaxTypes[word] {
				color = th.Type
			} else if i < len(runes) && runes[i] == '(' {
				color = th.Func
			} else if len(word) > 0 && unicode.IsUpper(rune(word[0])) {
				color = th.Upper
			}
			for j := start; j < i; j++ {
				fg[j] = color
			}
			continue
		}
		i++
	}

	colorizeNames(raw, fg, sem, mapCol)
	return composeHighlightedRunesEx(expanded, runes, fg, expSelStart, expSelEnd, expTokStart, expTokEnd, matchWord, expCursor, showCursor, findQuery, inlineHints, marksOfRunes(marks, len(runes), mapCol))
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func mapByteColToExpandedRuneIdx(raw string, orig, tw int) int {
	if orig < 0 {
		return -1
	}
	if orig > len(raw) {
		orig = len(raw)
	}
	c := 0
	for i := 0; i < orig; {
		if raw[i] == '\t' {
			c += tw
			i++
		} else {
			_, sz := utf8.DecodeRuneInString(raw[i:])
			if sz <= 0 {
				sz = 1
			}
			c++
			i += sz
		}
	}
	return c
}

func byteColToDisplayCol(raw string, byteCol, tw int) int {
	if byteCol < 0 {
		return 0
	}
	if byteCol > len(raw) {
		byteCol = len(raw)
	}
	c := 0
	for i := 0; i < byteCol; {
		if n := plainRun(raw[i:byteCol]); n > 0 { // most of what there is
			c += n
			i += n
		} else if raw[i] == '\t' {
			c += tw
			i++
		} else {
			r, sz := utf8.DecodeRuneInString(raw[i:])
			if sz <= 0 {
				sz = 1
			}
			c += ui.RuneWidth(r)
			i += sz
		}
	}
	return c
}

// plainRun returns how many bytes at the head of s are letters of one byte that take one column.
func plainRun(s string) int {
	i := 0
	for i < len(s) && s[i]-0x20 < 0x5f {
		i++
	}
	return i
}

func displayColToByteCol(raw string, dispCol, tw int) int {
	i, _ := byteAtDisplayCol(raw, dispCol, tw)
	return i
}

// byteAtDisplayCol returns the byte of raw that column dispCol shows, and the column that byte
// begins at: one before dispCol for the second half of a wide letter, and the width of the line
// for a column past its end.
func byteAtDisplayCol(raw string, dispCol, tw int) (byteCol, col int) {
	c := 0
	for i := 0; i < len(raw) && dispCol > 0; {
		var w int
		var sz int
		if n := plainRun(raw[i:min(len(raw), i+dispCol-c)]); n > 0 { // most of what there is
			c += n
			i += n
			continue
		} else if raw[i] == '\t' {
			w = tw
			sz = 1
		} else {
			r, s := utf8.DecodeRuneInString(raw[i:])
			if s <= 0 {
				s = 1
			}
			w = ui.RuneWidth(r)
			sz = s
		}
		if c+w > dispCol {
			return i, c
		}
		c += w
		i += sz
	}
	if dispCol <= 0 {
		return 0, 0
	}
	return len(raw), c
}

// fitDialog moves and cuts a dialog so that all of it is on the screen, between the header and
// the status line. A dialog asks for the rows it would like, and a low terminal does not have
// them: what is drawn below the last row of a terminal ends up on that row.
func (a *App) fitDialog(r ui.Rect) ui.Rect {
	r.H = maxInt(4, minInt(r.H, a.Rows-2)) // no dialog is drawn lower than four rows, or narrower than six cells
	r.Y = maxInt(1, minInt(r.Y, a.Rows-1-r.H))
	r.W = maxInt(6, minInt(r.W, a.Cols))
	r.X = maxInt(0, minInt(r.X, a.Cols-r.W))
	return r
}

// renderModal draws a dialog where fitDialog puts it. What is in it is told how much room it has.
func (a *App) renderModal(out *strings.Builder, x, y, w, h int, title string, contentFn func(innerW, innerH int) []string) {
	r := a.fitDialog(ui.Rect{X: x, Y: y, W: w, H: h})
	ui.RenderModal(out, r.X, r.Y, r.W, r.H, title, contentFn)
}

// scrolledLeft is how far a window is scrolled sideways for the cursor to be in it: was is how
// far it was, cur the cell of the cursor in its line, and width how many cells of a line the
// window shows.
//
// It stays as it was while the cursor is in view, and goes as far as the cursor needs when the
// cursor leaves to the right. When the cursor leaves to the left, which it does most often by
// going from the end of a long line to a shorter line below, the window goes back to the start
// of the lines if the cursor is in view from there, and else puts the cursor in its middle. It
// used to stop with the cursor at its left edge: after the end of one long line, the start of
// every line and its indentation stayed out of sight until the cursor was in the first column.
func scrolledLeft(was, cur, width int) int {
	switch {
	case cur >= was+width:
		return cur - width + 1
	case cur >= was:
		return maxInt(0, was)
	case cur < width:
		return 0
	}
	return maxInt(0, cur-width/2)
}
