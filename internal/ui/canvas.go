package ui

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type colorMode uint8

const (
	colorNone  colorMode = 0
	colorBasic colorMode = 1 // basic SGR code stored in r (30..37, 90..97, 40..47, 100..107)
	color256   colorMode = 2 // 256-color palette index stored in r
	colorRGB   colorMode = 3 // 24-bit RGB stored in r, g, b
	colorPaper colorMode = 4 // a gray of the theme for electronic ink, stored in r: see InkGray
)

// colorSpec is a pointer-free 4-byte color representation so canvas cells contain zero GC pointers.
type colorSpec struct {
	mode colorMode
	r    uint8
	g    uint8
	b    uint8
}

type sgrStyle struct {
	attrs uint8 // bit 0: bold, 1: dim, 2: italic, 3: underline, 4: reverse, 5: the underline is wavy
	fg    colorSpec
	bg    colorSpec
	ul    colorSpec // of the underline, where it is not that of the text
}

const (
	attrUnderline = 1 << 3
	attrWavy      = 1 << 5
)

// Undercurl says that the terminal draws a wavy underline and one of a colour of its own. Where it
// does not, a wavy underline is written as a straight one, in the colour of the text.
var Undercurl bool

// DrawsUndercurl reports whether the terminal that the environment describes is known to draw a
// wavy underline. One that is not known is not asked to: what it would make of it cannot be told.
func DrawsUndercurl(getenv func(string) string) bool {
	term, program := getenv("TERM"), getenv("TERM_PROGRAM")
	if getenv("TMUX") != "" || strings.HasPrefix(term, "tmux") {
		return true // tmux knows it, and writes a straight one to a terminal that does not
	}
	if v, err := strconv.Atoi(getenv("VTE_VERSION")); err == nil && v >= 5200 {
		return true // GNOME Terminal, Ptyxis, Tilix and the others on VTE
	}
	if v, err := strconv.Atoi(getenv("KONSOLE_VERSION")); err == nil && v >= 220400 {
		return true
	}
	if getenv("KITTY_WINDOW_ID") != "" || getenv("WEZTERM_EXECUTABLE") != "" || getenv("GHOSTTY_RESOURCES_DIR") != "" ||
		getenv("ALACRITTY_WINDOW_ID") != "" || getenv("WT_SESSION") != "" {
		return true
	}
	switch program {
	case "WezTerm", "ghostty", "iTerm.app", "kitty", "contour", "rio":
		return true
	}
	for _, known := range []string{"xterm-kitty", "foot", "alacritty", "wezterm", "xterm-ghostty", "contour", "rio"} {
		if strings.HasPrefix(term, known) {
			return true
		}
	}
	return false
}

// subParams are the numbers of a parameter that has parts of its own, 4:3 or 58:2::255:0:0. A part
// that is left empty is -1.
func subParams(token string) []int {
	var out []int
	for _, part := range strings.Split(token, ":") {
		n, err := strconv.Atoi(part)
		if err != nil {
			n = -1
		}
		out = append(out, n)
	}
	return out
}

// colorOf is the colour that the parts after 38, 48 or 58 name: 5:N, 2:R:G:B or 2::R:G:B.
func colorOf(parts []int) (colorSpec, bool) {
	switch {
	case len(parts) == 2 && parts[0] == 5 && parts[1] >= 0 && parts[1] <= 255:
		return colorSpec{mode: color256, r: uint8(parts[1])}, true
	case len(parts) >= 4 && parts[0] == 2:
		rgb := parts[len(parts)-3:]
		if rgb[0] < 0 || rgb[1] < 0 || rgb[2] < 0 {
			return colorSpec{}, false
		}
		return colorSpec{mode: colorRGB, r: uint8(clampByteUI(rgb[0])), g: uint8(clampByteUI(rgb[1])), b: uint8(clampByteUI(rgb[2]))}, true
	}
	return colorSpec{}, false
}

// applySubParams takes a parameter with parts of its own.
func (s *sgrStyle) applySubParams(token string) {
	parts := subParams(token)
	switch parts[0] {
	case 4:
		switch {
		case len(parts) < 2 || parts[1] == 0:
			s.attrs &^= attrUnderline | attrWavy
		case parts[1] == 3:
			s.attrs |= attrUnderline | attrWavy
		default:
			s.attrs = s.attrs&^attrWavy | attrUnderline
		}
	case 38, 48, 58:
		c, ok := colorOf(parts[1:])
		if !ok {
			return
		}
		switch parts[0] {
		case 38:
			s.fg = c
		case 48:
			s.bg = c
		default:
			s.ul = c
		}
	}
}

func parseSGRInt(params string, pos int) (int, bool, int) {
	if pos >= len(params) {
		return 0, false, len(params)
	}
	i := pos
	val := 0
	digits := 0
	valid := true
	for i < len(params) && params[i] != ';' {
		c := params[i]
		if c >= '0' && c <= '9' {
			val = val*10 + int(c-'0')
			digits++
		} else {
			valid = false
		}
		i++
	}
	next := len(params)
	if i < len(params) && params[i] == ';' {
		next = i + 1
	}
	if !valid || digits == 0 {
		return 0, false, next
	}
	return val, true, next
}

func (s *sgrStyle) applyParams(params string) {
	if params == "" {
		*s = sgrStyle{}
		return
	}
	for pos := 0; pos < len(params); {
		n, ok, next := parseSGRInt(params, pos)
		if !ok && strings.IndexByte(params[pos:next], ':') >= 0 {
			s.applySubParams(strings.TrimSuffix(params[pos:next], ";"))
		}
		pos = next
		if !ok {
			continue
		}
		switch {
		case n == 0:
			*s = sgrStyle{}
		case n == 1:
			s.attrs |= 1 << 0
		case n == 2:
			s.attrs |= 1 << 1
		case n == 3:
			s.attrs |= 1 << 2
		case n == 4:
			s.attrs = s.attrs&^attrWavy | attrUnderline
		case n == 7:
			s.attrs |= 1 << 4
		case n == 22:
			s.attrs &^= (1 << 0) | (1 << 1)
		case n == 23:
			s.attrs &^= 1 << 2
		case n == 24:
			s.attrs &^= attrUnderline | attrWavy
		case n == 27:
			s.attrs &^= 1 << 4
		case (n >= 30 && n <= 37) || (n >= 90 && n <= 97):
			s.fg = colorSpec{mode: colorBasic, r: uint8(n)}
		case n == 39:
			s.fg = colorSpec{}
		case (n >= 40 && n <= 47) || (n >= 100 && n <= 107):
			s.bg = colorSpec{mode: colorBasic, r: uint8(n)}
		case n == 49:
			s.bg = colorSpec{}
		case n == 59:
			s.ul = colorSpec{}
		case (n == 38 || n == 48 || n == 58) && pos < len(params):
			modeNum, okMode, nextMode := parseSGRInt(params, pos)
			if !okMode {
				continue
			}
			if modeNum == 5 && nextMode < len(params) {
				idx, okIdx, nextIdx := parseSGRInt(params, nextMode)
				pos = nextIdx
				if okIdx && idx >= 0 && idx <= 255 {
					cs := colorSpec{mode: color256, r: uint8(idx)}
					switch n {
					case 38:
						s.fg = cs
					case 48:
						s.bg = cs
					default:
						s.ul = cs
					}
				}
			} else if modeNum == 9 && nextMode < len(params) && n != 58 {
				v, okV, nextV := parseSGRInt(params, nextMode)
				pos = nextV
				if okV {
					cs := colorSpec{mode: colorPaper, r: uint8(clampByteUI(v))}
					if n == 38 {
						s.fg = cs
					} else {
						s.bg = cs
					}
				}
			} else if modeNum == 2 && nextMode < len(params) {
				rv, okR, p1 := parseSGRInt(params, nextMode)
				gv, okG, p2 := parseSGRInt(params, p1)
				bv, okB, p3 := parseSGRInt(params, p2)
				if okR && okG && okB {
					pos = p3
					cs := colorSpec{
						mode: colorRGB,
						r:    uint8(clampByteUI(rv)),
						g:    uint8(clampByteUI(gv)),
						b:    uint8(clampByteUI(bv)),
					}
					switch n {
					case 38:
						s.fg = cs
					case 48:
						s.bg = cs
					default:
						s.ul = cs
					}
				}
			}
		}
	}
}

func clampByteUI(v int) int {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

func writeColorParam(b *strings.Builder, c colorSpec, isBg bool, scratch *[24]byte) {
	switch c.mode {
	case colorBasic:
		b.Write(strconv.AppendInt(scratch[:0], int64(c.r), 10))
	case color256:
		if isBg {
			b.WriteString("48;5;")
		} else {
			b.WriteString("38;5;")
		}
		b.Write(strconv.AppendInt(scratch[:0], int64(c.r), 10))
	case colorPaper:
		if isBg {
			b.WriteString("48;9;")
		} else {
			b.WriteString("38;9;")
		}
		b.Write(strconv.AppendInt(scratch[:0], int64(c.r), 10))
	case colorRGB:
		if isBg {
			b.WriteString("48;2;")
		} else {
			b.WriteString("38;2;")
		}
		buf := strconv.AppendInt(scratch[:0], int64(c.r), 10)
		buf = append(buf, ';')
		buf = strconv.AppendInt(buf, int64(c.g), 10)
		buf = append(buf, ';')
		buf = strconv.AppendInt(buf, int64(c.b), 10)
		b.Write(buf)
	}
}

func writeStyleANSI(b *strings.Builder, s sgrStyle, scratch *[24]byte) {
	if s.attrs == 0 && s.fg.mode == colorNone && s.bg.mode == colorNone {
		return
	}
	b.WriteString("\x1b[")
	first := true
	sep := func() {
		if !first {
			b.WriteByte(';')
		}
		first = false
	}
	if s.attrs&(1<<0) != 0 {
		sep()
		b.WriteByte('1')
	}
	if s.attrs&(1<<1) != 0 {
		sep()
		b.WriteByte('2')
	}
	if s.attrs&(1<<2) != 0 {
		sep()
		b.WriteByte('3')
	}
	if s.attrs&attrUnderline != 0 {
		sep()
		b.WriteByte('4')
		if Undercurl && s.attrs&attrWavy != 0 {
			b.WriteString(":3")
		}
	}
	if s.attrs&(1<<4) != 0 {
		sep()
		b.WriteByte('7')
	}
	if s.fg.mode != colorNone {
		sep()
		writeColorParam(b, s.fg, false, scratch)
	}
	if s.bg.mode != colorNone {
		sep()
		writeColorParam(b, s.bg, true, scratch)
	}
	if Undercurl && s.attrs&attrUnderline != 0 && s.ul.mode != colorNone {
		// With colons, so that a terminal that does not know it drops the whole of it.
		sep()
		switch s.ul.mode {
		case color256:
			b.WriteString("58:5:")
			b.Write(strconv.AppendInt(scratch[:0], int64(s.ul.r), 10))
		case colorRGB:
			b.WriteString("58:2::")
			buf := strconv.AppendInt(scratch[:0], int64(s.ul.r), 10)
			buf = append(buf, ':')
			buf = strconv.AppendInt(buf, int64(s.ul.g), 10)
			buf = append(buf, ':')
			buf = strconv.AppendInt(buf, int64(s.ul.b), 10)
			b.Write(buf)
		}
	}
	b.WriteByte('m')
}

type canvasCell struct {
	ch    rune
	mark  rune  // a combining mark drawn over ch, such as the accent of an "e" followed by U+0301
	width uint8 // 1 = normal, 2 = wide leader, 0 = wide continuation
	style sgrStyle
}

// Canvas is a cell-accurate terminal framebuffer compositor.
// Every tiled or floating window blits its styled rows into its exact Rect before serialization,
// preventing ANSI escape leakage, wide-glyph border shifts, and mid-frame floating overlap flicker.
type Canvas struct {
	Cols  int
	Rows  int
	cells []canvasCell
}

// NewCanvas allocates a blank terminal canvas of (cols x rows) spaces.
func NewCanvas(cols, rows int) *Canvas {
	c := &Canvas{}
	c.Reset(cols, rows)
	return c
}

// Reset clears and resizes the canvas to (cols x rows) spaces, reusing backing memory when capacity suffices.
func (c *Canvas) Reset(cols, rows int) {
	if cols < 1 {
		cols = 1
	}
	if rows < 1 {
		rows = 1
	}
	n := cols * rows
	if cap(c.cells) >= n {
		c.cells = c.cells[:n]
	} else {
		c.cells = make([]canvasCell, n)
	}
	c.Cols = cols
	c.Rows = rows
	if n > 0 {
		c.cells[0] = canvasCell{ch: ' ', width: 1}
		for filled := 1; filled < n; filled *= 2 {
			copy(c.cells[filled:], c.cells[:filled])
		}
	}
}

func (c *Canvas) setCell(x, y int, cell canvasCell) {
	if x < 0 || x >= c.Cols || y < 0 || y >= c.Rows {
		return
	}
	idx := y*c.Cols + x
	// If overwriting the continuation half of a wide glyph, clear its left leader cleanly.
	if c.cells[idx].width == 0 && x > 0 {
		c.cells[idx-1] = canvasCell{ch: ' ', width: 1, style: c.cells[idx-1].style}
	}
	// If overwriting the left leader of a wide glyph, clear its right continuation cell.
	if c.cells[idx].width == 2 && x+1 < c.Cols {
		c.cells[idx+1] = canvasCell{ch: ' ', width: 1, style: c.cells[idx+1].style}
	}
	c.cells[idx] = cell
}

// FillRect clears r with spaces using an optional ANSI background escape (e.g. "\x1b[48;5;234m").
func (c *Canvas) FillRect(r Rect, bgANSI string) {
	var st sgrStyle
	if bgANSI != "" {
		st = parseLeadingSGR(bgANSI)
	}
	x0 := maxIntUI(0, r.X)
	y0 := maxIntUI(0, r.Y)
	x1 := minIntUI(c.Cols, r.X+r.W)
	y1 := minIntUI(c.Rows, r.Y+r.H)
	blank := canvasCell{ch: ' ', width: 1, style: st}
	for y := y0; y < y1; y++ {
		rowStart := y * c.Cols
		for x := x0; x < x1; x++ {
			idx := rowStart + x
			if c.cells[idx].width == 0 && x > 0 {
				c.cells[idx-1] = canvasCell{ch: ' ', width: 1, style: c.cells[idx-1].style}
			}
			if c.cells[idx].width == 2 && x+1 < c.Cols {
				c.cells[idx+1] = canvasCell{ch: ' ', width: 1, style: c.cells[idx+1].style}
			}
			c.cells[idx] = blank
		}
	}
}

func parseLeadingSGR(s string) sgrStyle {
	var st sgrStyle
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && !((s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= 'a' && s[j] <= 'z')) {
				j++
			}
			if j < len(s) {
				if s[j] == 'm' {
					st.applyParams(s[i+2 : j])
				}
				i = j + 1
				continue
			}
		}
		i++
	}
	return st
}

// BlitRow paints one ANSI-styled line at (x, y) clipped strictly to maxWidth cells.
// If defaultBgANSI is non-empty, cells with no explicit background inherit it (opaque floating panels).
func (c *Canvas) BlitRow(x, y, maxWidth int, styled string, defaultBgANSI string) {
	if y < 0 || y >= c.Rows || maxWidth <= 0 {
		return
	}
	var baseStyle sgrStyle
	if defaultBgANSI != "" {
		baseStyle = parseLeadingSGR(defaultBgANSI)
	}
	cur := baseStyle
	col := 0
	rowStart := y * c.Cols
	fastRow := x >= 0 && x+maxWidth <= c.Cols
	last := -1 // the cell of the letter written last, which a combining mark belongs to

	for i := 0; i < len(styled) && col < maxWidth; {
		b := styled[i]
		if b == 0x1b && i+1 < len(styled) && styled[i+1] == '[' {
			j := i + 2
			for j < len(styled) && !((styled[j] >= 'A' && styled[j] <= 'Z') || (styled[j] >= 'a' && styled[j] <= 'z')) {
				j++
			}
			if j < len(styled) {
				if styled[j] == 'm' {
					cur.applyParams(styled[i+2 : j])
					if cur.bg.mode == colorNone && baseStyle.bg.mode != colorNone {
						cur.bg = baseStyle.bg
					}
				}
				i = j + 1
				continue
			}
			break
		}
		var r rune
		var rw int
		if b < 0x80 {
			i++
			if b < 0x20 || b == 0x7f {
				continue
			}
			r = rune(b)
			rw = 1
		} else {
			var size int
			r, size = utf8.DecodeRuneInString(styled[i:])
			i += size
			rw = RuneWidth(r)
			if rw == 0 {
				if last >= 0 && c.cells[last].mark == 0 && (unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r)) {
					c.cells[last].mark = r
				}
				continue
			}
		}
		if col+rw > maxWidth {
			break
		}
		dstX := x + col
		if last = -1; dstX >= 0 && dstX < c.Cols {
			last = rowStart + dstX
		}
		if fastRow {
			idx := rowStart + dstX
			if c.cells[idx].width == 0 && dstX > 0 {
				c.cells[idx-1] = canvasCell{ch: ' ', width: 1, style: c.cells[idx-1].style}
			}
			if c.cells[idx].width == 2 && dstX+1 < c.Cols {
				c.cells[idx+1] = canvasCell{ch: ' ', width: 1, style: c.cells[idx+1].style}
			}
			if rw == 2 {
				c.cells[idx] = canvasCell{ch: r, width: 2, style: cur}
				if dstX+1 < c.Cols {
					if c.cells[idx+1].width == 2 && dstX+2 < c.Cols {
						c.cells[idx+2] = canvasCell{ch: ' ', width: 1, style: c.cells[idx+2].style}
					}
					c.cells[idx+1] = canvasCell{ch: 0, width: 0, style: cur}
				}
			} else {
				c.cells[idx] = canvasCell{ch: r, width: 1, style: cur}
			}
		} else {
			if rw == 2 {
				c.setCell(dstX, y, canvasCell{ch: r, width: 2, style: cur})
				c.setCell(dstX+1, y, canvasCell{ch: 0, width: 0, style: cur})
			} else {
				c.setCell(dstX, y, canvasCell{ch: r, width: 1, style: cur})
			}
		}
		col += rw
	}
	blank := canvasCell{ch: ' ', width: 1, style: baseStyle}
	if fastRow {
		for ; col < maxWidth; col++ {
			dstX := x + col
			idx := rowStart + dstX
			if c.cells[idx].width == 0 && dstX > 0 {
				c.cells[idx-1] = canvasCell{ch: ' ', width: 1, style: c.cells[idx-1].style}
			}
			if c.cells[idx].width == 2 && dstX+1 < c.Cols {
				c.cells[idx+1] = canvasCell{ch: ' ', width: 1, style: c.cells[idx+1].style}
			}
			c.cells[idx] = blank
		}
	} else {
		for ; col < maxWidth; col++ {
			c.setCell(x+col, y, blank)
		}
	}
}

// Blit paints a rectangular block of ANSI-styled lines strictly inside r.
func (c *Canvas) Blit(r Rect, lines []string, defaultBgANSI string) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	for row := 0; row < r.H; row++ {
		line := ""
		if row < len(lines) {
			line = lines[row]
		}
		c.BlitRow(r.X, r.Y+row, r.W, line, defaultBgANSI)
	}
}

func (c *Canvas) writeRow(b *strings.Builder, y, maxCols int, scratch *[24]byte) {
	if y < 0 || y >= c.Rows || maxCols <= 0 {
		return
	}
	if maxCols > c.Cols {
		maxCols = c.Cols
	}
	var cur sgrStyle
	base := y * c.Cols
	row := c.cells[base : base+maxCols]
	for x := 0; x < maxCols; x++ {
		cell := row[x]
		if cell.width == 0 {
			continue
		}
		if cell.width == 2 && x+1 >= maxCols {
			if cur != (sgrStyle{}) {
				b.WriteString("\x1b[0m")
				cur = sgrStyle{}
			}
			b.WriteByte(' ')
			break
		}
		if cell.style != cur {
			if cur != (sgrStyle{}) {
				b.WriteString("\x1b[0m")
			}
			writeStyleANSI(b, cell.style, scratch)
			cur = cell.style
		}
		if cell.ch < 0x80 {
			b.WriteByte(byte(cell.ch))
		} else {
			b.WriteRune(cell.ch)
		}
		if cell.mark != 0 {
			b.WriteRune(cell.mark)
		}
	}
	if cur != (sgrStyle{}) {
		b.WriteString("\x1b[0m")
	}
}

// RenderRow serializes row y into a minimal ANSI-styled string of at most maxCols cells.
func (c *Canvas) RenderRow(y, maxCols int) string {
	if y < 0 || y >= c.Rows || maxCols <= 0 {
		return ""
	}
	if maxCols > c.Cols {
		maxCols = c.Cols
	}
	var b strings.Builder
	b.Grow(maxCols * 2)
	var scratch [24]byte
	c.writeRow(&b, y, maxCols, &scratch)
	return b.String()
}

// RenderANSI emits the entire canvas with explicit per-row cursor positioning,
// reserving the bottom-right corner cell so xterm never auto-scrolls the status bar.
func (c *Canvas) RenderANSI() string {
	var out strings.Builder
	out.Grow(c.Cols * c.Rows * 2)
	var scratch [24]byte
	var esc [24]byte
	for y := 0; y < c.Rows; y++ {
		buf := append(esc[:0], "\x1b["...)
		buf = strconv.AppendInt(buf, int64(y+1), 10)
		buf = append(buf, ";1H"...)
		out.Write(buf)
		limit := c.Cols
		if y == c.Rows-1 && limit > 1 {
			limit = c.Cols - 1
		}
		c.writeRow(&out, y, limit, &scratch)
	}
	return out.String()
}

// RenderDiffANSI emits only rows that differ from prev with explicit cursor positioning.
// If prev is nil or dimensions differ, it emits the full frame via RenderANSI.
func (c *Canvas) RenderDiffANSI(prev *Canvas) string {
	if prev == nil || prev.Cols != c.Cols || prev.Rows != c.Rows {
		return c.RenderANSI()
	}
	var out strings.Builder
	var scratch [24]byte
	var esc [24]byte
	for y := 0; y < c.Rows; y++ {
		limit := c.Cols
		if y == c.Rows-1 && limit > 1 {
			limit = c.Cols - 1
		}
		base := y * c.Cols
		curRow := c.cells[base : base+limit]
		prevRow := prev.cells[base : base+limit]
		equal := true
		for i := 0; i < limit; i++ {
			if curRow[i] != prevRow[i] {
				equal = false
				break
			}
		}
		if equal {
			continue
		}
		if out.Cap() == 0 {
			out.Grow(c.Cols * 4)
		}
		buf := append(esc[:0], "\x1b["...)
		buf = strconv.AppendInt(buf, int64(y+1), 10)
		buf = append(buf, ";1H"...)
		out.Write(buf)
		c.writeRow(&out, y, limit, &scratch)
	}
	return out.String()
}

func maxIntUI(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minIntUI(a, b int) int {
	if a < b {
		return a
	}
	return b
}
