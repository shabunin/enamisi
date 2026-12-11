package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"charm-ide/internal/analysis"
	"charm-ide/internal/ui"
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

// ComputeLayout divides (cols, rows) cleanly across header, sidebar, editor, bottom drawer, and status bar.
func ComputeLayout(cols, rows int, sidebarVisible, bottomVisible bool) Layout {
	return ComputeLayoutEx(cols, rows, sidebarVisible, bottomVisible, 0, 0, "")
}

// ComputeLayoutEx computes layout with optional custom sidebar width, bottom height, and panel maximize mode.
func ComputeLayoutEx(cols, rows int, sidebarVisible, bottomVisible bool, customSidebarW, customBottomH int, maximizedPanel string) Layout {
	if cols < 40 {
		cols = 40
	}
	if rows < 16 {
		rows = 16
	}
	bodyTop := 1
	bodyHeight := rows - 2 // minus header & status

	switch maximizedPanel {
	case "explorer", "outline", "git":
		return Layout{
			Cols:           cols,
			Rows:           rows,
			SidebarVisible: true,
			BottomVisible:  false,
			HeaderRow:      0,
			StatusRow:      rows - 1,
			SidebarRect:    Rect{X: 0, Y: bodyTop, W: cols, H: bodyHeight},
		}
	case "editor":
		return Layout{
			Cols:           cols,
			Rows:           rows,
			SidebarVisible: false,
			BottomVisible:  false,
			HeaderRow:      0,
			StatusRow:      rows - 1,
			EditorRect:     Rect{X: 0, Y: bodyTop, W: cols, H: bodyHeight},
		}
	case "bottom":
		return Layout{
			Cols:           cols,
			Rows:           rows,
			SidebarVisible: false,
			BottomVisible:  true,
			HeaderRow:      0,
			StatusRow:      rows - 1,
			BottomRect:     Rect{X: 0, Y: bodyTop, W: cols, H: bodyHeight},
		}
	}

	l := Layout{
		Cols:           cols,
		Rows:           rows,
		SidebarVisible: sidebarVisible && cols >= 72,
		BottomVisible:  bottomVisible && rows >= 20,
		HeaderRow:      0,
		StatusRow:      rows - 1,
	}

	bottomH := 0
	if l.BottomVisible {
		if customBottomH > 0 {
			bottomH = customBottomH
		} else {
			bottomH = bodyHeight * 38 / 100
			if bottomH < 8 {
				bottomH = 8
			}
			if bottomH > 15 {
				bottomH = 15
			}
		}
		if bottomH < 6 {
			bottomH = 6
		}
		if bottomH > bodyHeight-5 {
			bottomH = bodyHeight - 5
		}
	}
	topH := bodyHeight - bottomH

	sidebarW := 0
	if l.SidebarVisible {
		if customSidebarW > 0 {
			sidebarW = customSidebarW
		} else {
			sidebarW = cols * 22 / 100
			if sidebarW < 22 {
				sidebarW = 22
			}
			if sidebarW > 30 {
				sidebarW = 30
			}
		}
		if sidebarW < 18 {
			sidebarW = 18
		}
		if sidebarW > cols-24 {
			sidebarW = cols - 24
		}
	}

	if l.SidebarVisible {
		l.SidebarRect = Rect{X: 0, Y: bodyTop, W: sidebarW, H: topH}
	}
	l.EditorRect = Rect{X: sidebarW, Y: bodyTop, W: cols - sidebarW, H: topH}
	if l.BottomVisible {
		l.BottomRect = Rect{X: 0, Y: bodyTop + topH, W: cols, H: bottomH}
	}
	return l
}

// ComputeZenLayout builds a distraction-free, horizontally centered editor layout with generous breathing margins.
func ComputeZenLayout(cols, rows int) Layout {
	if cols < 40 {
		cols = 40
	}
	if rows < 16 {
		rows = 16
	}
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

// TruncateANSI delegates to ui.TruncateANSI.
func TruncateANSI(s string, maxCols int) string { return ui.TruncateANSI(s, maxCols) }

// FitANSI delegates to ui.FitANSI.
func FitANSI(s string, width int) string { return ui.FitANSI(s, width) }

// BoxTop delegates to ui.BoxTop.
func BoxTop(title string, width int, borderColor string) string {
	return ui.BoxTop(title, width, borderColor)
}

// BoxTopWithRight delegates to ui.BoxTopWithRight.
func BoxTopWithRight(title, right string, width int, borderColor string) string {
	return ui.BoxTopWithRight(title, right, width, borderColor)
}

// BoxRow delegates to ui.BoxRow.
func BoxRow(content string, width int, borderColor string) string {
	return ui.BoxRow(content, width, borderColor)
}

// BoxBottom delegates to ui.BoxBottom.
func BoxBottom(footer string, width int, borderColor string) string {
	return ui.BoxBottom(footer, width, borderColor)
}

// BoxDivider delegates to ui.BoxDivider.
func BoxDivider(title, right string, width int, borderColor string) string {
	return ui.BoxDivider(title, right, width, borderColor)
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

// HighlightGoLine applies lightweight Go syntax highlighting + optional selection/find highlight.
// Tab characters are expanded to 4 spaces for consistent terminal cell columns.
func HighlightGoLine(raw string, selStart, selEnd int, cursorCol int, showCursor bool, findQuery string) string {
	return HighlightGoLineWithHints(raw, selStart, selEnd, cursorCol, showCursor, findQuery, nil)
}

// HighlightGoLineWithHints renders a syntax-highlighted Go line and optionally injects
// non-overlapping virtual-text jump hint badges right before each symbol (indexed by expanded rune column),
// visually linking each badge to its full symbol span with matching tinted background and underline.
func HighlightGoLineWithHints(raw string, selStart, selEnd int, cursorCol int, showCursor bool, findQuery string, inlineHints map[int]InlineHint) string {
	return HighlightGoLineWithContext(raw, selStart, selEnd, -1, -1, "", cursorCol, showCursor, findQuery, inlineHints)
}

// HighlightGoLineWithContext renders a Go line with cursor, visual selection, active cursor-token highlight,
// matching identifier occurrence highlight, find highlight, and jump hints.
func HighlightGoLineWithContext(raw string, selStart, selEnd, tokStart, tokEnd int, matchWord string, cursorCol int, showCursor bool, findQuery string, inlineHints map[int]InlineHint) string {
	return highlightGoLine(raw, selStart, selEnd, tokStart, tokEnd, matchWord, cursorCol, showCursor, findQuery, inlineHints, nil)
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
func highlightGoLine(raw string, selStart, selEnd, tokStart, tokEnd int, matchWord string, cursorCol int, showCursor bool, findQuery string, inlineHints map[int]InlineHint, sem []analysis.SemToken) string {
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
	return composeHighlightedRunesEx(expanded, runes, fg, expSelStart, expSelEnd, expTokStart, expTokEnd, matchWord, expCursor, showCursor, findQuery, inlineHints)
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
		if raw[i] == '\t' {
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

func displayColToByteCol(raw string, dispCol, tw int) int {
	if dispCol <= 0 {
		return 0
	}
	c := 0
	for i := 0; i < len(raw); {
		var w int
		var sz int
		if raw[i] == '\t' {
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
			return i
		}
		c += w
		i += sz
	}
	return len(raw)
}
