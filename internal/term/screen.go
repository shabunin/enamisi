// Package term runs real programs on a pseudo-terminal and keeps the screen they draw.
package term

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/ui"
)

// Color is a terminal color: zero is the default, otherwise a palette index or an RGB value.
type Color uint32

const (
	paletteColor Color = 1 << 24
	rgbColor     Color = 2 << 24
)

const (
	attrBold uint8 = 1 << iota
	attrDim
	attrItalic
	attrUnderline
	attrReverse
	attrHidden
)

type style struct {
	fg, bg Color
	attr   uint8
}

// cell is one character position. Width is 2 for the left half of a wide character, 0 for the right half.
type cell struct {
	ch    rune // 0 marks the gap left when a wide character did not fit at the end of a line
	width uint8
	style style
}

type line struct {
	cells   []cell
	wrapped bool // continues on the next line
}

type cursor struct {
	x, y     int
	wrapNext bool // the last column was written; the next character wraps
}

type savedState struct {
	cursor  cursor
	pen     style
	origin  bool
	charset [2]byte
	gl      int
}

// buffer is the normal or the alternate screen.
type buffer struct {
	lines []line
	cur   cursor
	saved savedState
}

// MouseMode says which mouse events the program asked for.
type MouseMode int

const (
	MouseOff     MouseMode = 0
	MousePress   MouseMode = 9
	MouseClicks  MouseMode = 1000
	MouseDrag    MouseMode = 1002
	MouseAnyMove MouseMode = 1003
)

// Screen interprets a program's terminal output. It is not safe for concurrent use.
type Screen struct {
	cols, rows    int
	main, alt     buffer
	buf           *buffer
	scrollback    []line
	maxScrollback int
	pushed        uint64 // lines ever moved to the scrollback
	redrawn       bool   // after a change of size the screen is drawn anew by a console of Windows

	top, bottom int // scroll region
	pen         style
	charset     [2]byte
	gl          int
	tabs        []bool
	last        rune

	autowrap, origin, insert, newline bool
	hideCursor, appCursor, bracketed  bool
	focusEvents, mouseSGR             bool
	mouse                             MouseMode

	title     string
	replies   []byte // answers to the program's queries
	clipboard func(payload string)
	notify    func(text string)

	state  parseState
	params []byte
	inter  []byte
	text   []byte // string sequence, or an incomplete UTF-8 character
}

type parseState uint8

const (
	stGround parseState = iota
	stEscape
	stEscapeInter
	stCSI
	stOSC
	stString    // DCS, SOS, PM and APC, which are skipped
	stOSCEsc    // ESC seen inside an OSC
	stStringEsc // ESC seen inside a skipped string
)

const maxSequence = 1 << 20 // longest string sequence kept (OSC 52 carries clipboard contents)

func newScreen(cols, rows, scrollback int) *Screen {
	s := &Screen{cols: max(1, cols), rows: max(1, rows), maxScrollback: max(0, scrollback)}
	s.reset()
	return s
}

func (s *Screen) reset() {
	s.main = s.newBuffer()
	s.alt = s.newBuffer()
	s.buf = &s.main
	s.softReset()
	s.mouse, s.mouseSGR, s.bracketed, s.focusEvents = MouseOff, false, false, false
	s.resetTabs()
}

func (s *Screen) softReset() {
	s.pen = style{}
	s.charset, s.gl = [2]byte{'B', 'B'}, 0
	s.autowrap, s.origin, s.insert, s.newline = true, false, false, false
	s.hideCursor, s.appCursor = false, false
	s.top, s.bottom = 0, s.rows-1
	s.buf.saved = savedState{charset: s.charset}
}

func (s *Screen) resetTabs() {
	s.tabs = make([]bool, s.cols)
	for i := 8; i < s.cols; i += 8 {
		s.tabs[i] = true
	}
}

func (s *Screen) newBuffer() buffer {
	b := buffer{lines: make([]line, s.rows), saved: savedState{charset: [2]byte{'B', 'B'}}}
	for i := range b.lines {
		b.lines[i] = s.blankLine()
	}
	return b
}

func (s *Screen) blank() cell { return cell{ch: ' ', width: 1, style: style{bg: s.pen.bg}} }

func (s *Screen) blankLine() line {
	cells := make([]cell, s.cols)
	b := s.blank()
	for i := range cells {
		cells[i] = b
	}
	return line{cells: cells}
}

func (s *Screen) altActive() bool { return s.buf == &s.alt }

// Write interprets program output.
func (s *Screen) Write(p []byte) {
	for _, c := range p {
		s.feed(c)
	}
}

func (s *Screen) feed(c byte) {
	switch s.state {
	case stOSC, stOSCEsc, stString, stStringEsc:
		s.feedString(c)
		return
	}
	if len(s.text) > 0 { // inside a UTF-8 character
		if c&0xc0 == 0x80 {
			s.text = append(s.text, c)
			if utf8.FullRune(s.text) {
				r, _ := utf8.DecodeRune(s.text)
				s.text = s.text[:0]
				s.put(r)
			}
			return
		}
		s.text = s.text[:0]
		s.put(utf8.RuneError)
	}
	// Control characters act even inside escape sequences.
	if c < 0x20 || c == 0x7f {
		if c != 0x1b {
			s.last = 0
		}
		switch c {
		case 0x18, 0x1a:
			s.state = stGround
		case 0x1b:
			s.state, s.inter, s.params = stEscape, s.inter[:0], s.params[:0]
		default:
			s.control(c)
		}
		return
	}
	switch s.state {
	case stGround:
		if c < 0x80 {
			s.put(rune(c))
			return
		}
		s.text = append(s.text[:0], c)
		if utf8.FullRune(s.text) { // a stray byte
			s.text = s.text[:0]
			s.put(utf8.RuneError)
		}
	case stEscape, stEscapeInter:
		if c != '[' {
			s.last = 0
		}
		s.feedEscape(c)
	case stCSI:
		switch {
		case c >= 0x40 && c <= 0x7e:
			s.state = stGround
			s.csi(c)
		case c >= 0x80:
			s.state = stGround
		case c >= 0x30:
			if len(s.params) < 256 {
				s.params = append(s.params, c)
			}
		default:
			if len(s.inter) < 8 {
				s.inter = append(s.inter, c)
			}
		}
	}
}

func (s *Screen) feedEscape(c byte) {
	if c < 0x30 {
		s.inter = append(s.inter[:0], c)
		s.state = stEscapeInter
		return
	}
	if s.state == stEscapeInter {
		s.state = stGround
		switch s.inter[0] {
		case '(':
			s.charset[0] = c
		case ')':
			s.charset[1] = c
		case '#':
			if c == '8' { // alignment test
				for y := range s.buf.lines {
					for x := range s.buf.lines[y].cells {
						s.buf.lines[y].cells[x] = cell{ch: 'E', width: 1}
					}
				}
			}
		}
		return
	}
	s.state = stGround
	switch c {
	case '[':
		s.state = stCSI
	case ']':
		s.state = stOSC
	case 'P', 'X', '^', '_':
		s.state = stString
	case '7':
		s.saveCursor()
	case '8':
		s.restoreCursor()
	case 'D':
		s.lineFeed()
	case 'E':
		s.buf.cur.x = 0
		s.lineFeed()
	case 'M':
		s.reverseLineFeed()
	case 'H':
		if x := s.buf.cur.x; x < len(s.tabs) {
			s.tabs[x] = true
		}
	case 'Z':
		s.deviceAttributes()
	case 'c':
		s.reset()
	}
}

func (s *Screen) feedString(c byte) {
	osc := s.state == stOSC || s.state == stOSCEsc
	finish := func() {
		if osc {
			s.osc(string(s.text))
		}
		s.text = s.text[:0]
		s.state = stGround
	}
	if s.state == stOSCEsc || s.state == stStringEsc {
		finish()
		if c != '\\' { // not a terminator: a new escape sequence interrupted the string
			s.state, s.inter, s.params = stEscape, s.inter[:0], s.params[:0]
			s.feed(c)
		}
		return
	}
	switch {
	case c == 0x1b && osc:
		s.state = stOSCEsc
	case c == 0x1b:
		s.state = stStringEsc
	case c == 0x07 && osc:
		finish()
	case c == 0x18 || c == 0x1a:
		s.text = s.text[:0]
		s.state = stGround
	case osc && len(s.text) < maxSequence:
		s.text = append(s.text, c)
	}
}

func (s *Screen) control(c byte) {
	cur := &s.buf.cur
	switch c {
	case '\b':
		if cur.x > 0 {
			cur.x--
		}
		cur.wrapNext = false
	case '\t':
		s.tab(1)
	case '\n', '\v', '\f':
		if s.newline {
			cur.x = 0
		}
		s.lineFeed()
	case '\r':
		cur.x, cur.wrapNext = 0, false
	case 0x0e:
		s.gl = 1
	case 0x0f:
		s.gl = 0
	}
}

// lineDrawing is the DEC special graphics set, from '`' to '~'.
var lineDrawing = []rune("◆▒␉␌␍␊°±␤␋┘┐┌└┼⎺⎻─⎼⎽├┤┴┬│≤≥π≠£·")

func (s *Screen) put(r rune) {
	if s.charset[s.gl] == '0' && r >= '`' && r <= '~' {
		r = lineDrawing[r-'`']
	}
	w := ui.RuneWidth(r)
	if w == 0 || w > s.cols {
		return
	}
	s.last = r
	b := s.buf
	if b.cur.wrapNext && s.autowrap {
		b.lines[b.cur.y].wrapped = true
		b.cur.x = 0
		s.lineFeed()
	}
	b.cur.wrapNext = false
	if b.cur.x+w > s.cols {
		if s.autowrap {
			s.setCell(b.cur.x, b.cur.y, cell{width: 1, style: s.pen})
			b.lines[b.cur.y].wrapped = true
			b.cur.x = 0
			s.lineFeed()
		} else {
			b.cur.x = s.cols - w
		}
	}
	if s.insert {
		s.insertCells(w)
	}
	x, y := b.cur.x, b.cur.y
	s.setCell(x, y, cell{ch: r, width: uint8(w), style: s.pen})
	if w == 2 {
		s.setCell(x+1, y, cell{width: 0, style: s.pen})
		b.lines[y].cells[x] = cell{ch: r, width: 2, style: s.pen}
	}
	b.cur.x += w
	if b.cur.x >= s.cols {
		b.cur.x = s.cols - 1
		b.cur.wrapNext = true
	}
}

// setCell stores c, blanking the other half of any wide character it overwrites.
func (s *Screen) setCell(x, y int, c cell) {
	cells := s.buf.lines[y].cells
	if cells[x].width == 0 && x > 0 {
		cells[x-1].ch, cells[x-1].width = ' ', 1
	}
	if cells[x].width == 2 && x+1 < len(cells) {
		cells[x+1].ch, cells[x+1].width = ' ', 1
	}
	cells[x] = c
}

func (s *Screen) lineFeed() {
	b := s.buf
	b.cur.wrapNext = false
	if b.cur.y == s.bottom {
		s.scrollUp(s.top, 1)
	} else if b.cur.y < s.rows-1 {
		b.cur.y++
	}
}

func (s *Screen) reverseLineFeed() {
	b := s.buf
	b.cur.wrapNext = false
	if b.cur.y == s.top {
		s.scrollDown(s.top, 1)
	} else if b.cur.y > 0 {
		b.cur.y--
	}
}

// scrollUp removes n lines at row top of the scroll region and adds blank ones at its bottom.
func (s *Screen) scrollUp(top, n int) {
	b := s.buf
	for n = min(n, s.bottom-top+1); n > 0; n-- {
		if top == 0 && !s.altActive() {
			s.pushScrollback(b.lines[0])
		}
		copy(b.lines[top:s.bottom], b.lines[top+1:s.bottom+1])
		b.lines[s.bottom] = s.blankLine()
	}
}

func (s *Screen) scrollDown(top, n int) {
	b := s.buf
	for n = min(n, s.bottom-top+1); n > 0; n-- {
		copy(b.lines[top+1:s.bottom+1], b.lines[top:s.bottom])
		b.lines[top] = s.blankLine()
	}
}

func (s *Screen) pushScrollback(l line) {
	if s.maxScrollback == 0 {
		return
	}
	if !l.wrapped {
		l.cells = append([]cell(nil), trimCells(l.cells)...)
	}
	s.scrollback = append(s.scrollback, l)
	s.pushed++
	if n := len(s.scrollback); n > s.maxScrollback+s.maxScrollback/4 {
		s.scrollback = append([]line(nil), s.scrollback[n-s.maxScrollback:]...)
	}
}

// trimCells drops blank cells from the end of a line.
func trimCells(cells []cell) []cell {
	n := len(cells)
	for n > 0 && (cells[n-1] == cell{ch: ' ', width: 1}) {
		n--
	}
	return cells[:n]
}

func (s *Screen) tab(n int) {
	cur := &s.buf.cur
	cur.wrapNext = false
	for ; n > 0 && cur.x < s.cols-1; n-- {
		for cur.x++; cur.x < s.cols-1 && !s.tabs[cur.x]; cur.x++ {
		}
	}
}

func (s *Screen) backTab(n int) {
	cur := &s.buf.cur
	cur.wrapNext = false
	for ; n > 0 && cur.x > 0; n-- {
		for cur.x--; cur.x > 0 && !s.tabs[cur.x]; cur.x-- {
		}
	}
}

func (s *Screen) saveCursor() {
	s.buf.saved = savedState{cursor: s.buf.cur, pen: s.pen, origin: s.origin, charset: s.charset, gl: s.gl}
}

func (s *Screen) restoreCursor() {
	v := s.buf.saved
	s.buf.cur, s.pen, s.origin, s.charset, s.gl = v.cursor, v.pen, v.origin, v.charset, v.gl
	s.clampCursor(s.buf)
}

func (s *Screen) clampCursor(b *buffer) {
	b.cur.x = min(max(b.cur.x, 0), s.cols-1)
	b.cur.y = min(max(b.cur.y, 0), s.rows-1)
}

// moveTo places the cursor, counting from the scroll region in origin mode.
func (s *Screen) moveTo(x, y int) {
	b := s.buf
	b.cur.wrapNext = false
	b.cur.x = min(max(x, 0), s.cols-1)
	if s.origin {
		b.cur.y = min(max(y+s.top, s.top), s.bottom)
	} else {
		b.cur.y = min(max(y, 0), s.rows-1)
	}
}

// moveVertical moves the cursor by dy, stopping at the scroll region it is in.
func (s *Screen) moveVertical(dy int) {
	b := s.buf
	b.cur.wrapNext = false
	lo, hi := 0, s.rows-1
	if b.cur.y >= s.top {
		lo = s.top
	}
	if b.cur.y <= s.bottom {
		hi = s.bottom
	}
	b.cur.y = min(max(b.cur.y+dy, lo), hi)
}

// erase blanks columns [x0, x1) of row y.
func (s *Screen) erase(y, x0, x1 int) {
	b := s.blank()
	for x := max(0, x0); x < min(x1, s.cols); x++ {
		s.setCell(x, y, b)
	}
	if x1 >= s.cols {
		s.buf.lines[y].wrapped = false
	}
}

func (s *Screen) insertCells(n int) {
	b := s.buf
	cells := b.lines[b.cur.y].cells
	n = min(n, s.cols-b.cur.x)
	s.splitWide(cells, b.cur.x)
	s.splitWide(cells, s.cols-n)
	copy(cells[b.cur.x+n:], cells[b.cur.x:s.cols-n])
	for i := b.cur.x; i < b.cur.x+n; i++ {
		cells[i] = s.blank()
	}
}

func (s *Screen) deleteCells(n int) {
	b := s.buf
	cells := b.lines[b.cur.y].cells
	n = min(n, s.cols-b.cur.x)
	s.splitWide(cells, b.cur.x)
	s.splitWide(cells, b.cur.x+n)
	copy(cells[b.cur.x:], cells[b.cur.x+n:])
	for i := s.cols - n; i < s.cols; i++ {
		cells[i] = s.blank()
	}
}

// splitWide blanks a wide character that straddles the boundary before column x.
func (s *Screen) splitWide(cells []cell, x int) {
	if x > 0 && x < len(cells) && cells[x].width == 0 {
		cells[x-1].ch, cells[x-1].width = ' ', 1
		cells[x].ch, cells[x].width = ' ', 1
	}
}

// parseParams splits CSI parameters. Sub-parameters (after ':') stay attached to their parameter.
func parseParams(raw string) [][]int {
	var out [][]int
	for _, p := range strings.Split(raw, ";") {
		var subs []int
		for _, q := range strings.Split(p, ":") {
			n := -1 // omitted
			for _, c := range q {
				if c < '0' || c > '9' {
					n = -1
					break
				}
				n = min(max(n, 0)*10+int(c-'0'), 1<<16)
			}
			subs = append(subs, n)
		}
		out = append(out, subs)
	}
	return out
}

func (s *Screen) csi(final byte) {
	last := s.last
	s.last = 0
	raw := string(s.params)
	prefix := byte(0)
	if raw != "" && strings.IndexByte("<=>?", raw[0]) >= 0 {
		prefix, raw = raw[0], raw[1:]
	}
	ps := parseParams(raw)
	arg := func(i, def int) int {
		if i < len(ps) && ps[i][0] >= 0 {
			return ps[i][0]
		}
		return def
	}
	count := func() int { return max(1, arg(0, 1)) }
	inter := string(s.inter)
	b := s.buf

	switch {
	case prefix == '?' && inter == "$" && final == 'p':
		n := arg(0, 0)
		s.reply("\x1b[?%d;%d$y", n, s.modeState(n))
		return
	case inter == "!" && final == 'p':
		s.softReset()
		return
	case inter != "":
		return // cursor shapes and other requests without visible effect here
	case prefix == '?' && (final == 'h' || final == 'l'):
		for i := range ps {
			s.setPrivateMode(arg(i, 0), final == 'h')
		}
		return
	case prefix == '>' && final == 'c':
		s.reply("\x1b[>0;10;0c")
		return
	case prefix == '?' && (final == 'J' || final == 'K'):
		// selective erase: nothing is protected, so it is a plain erase
	case prefix == '?' && final == 'n' && arg(0, 0) == 6:
		s.reply("\x1b[?%d;%dR", b.cur.y+1, b.cur.x+1)
		return
	case prefix != 0:
		return
	}

	switch final {
	case '@':
		b.cur.wrapNext = false
		s.insertCells(count())
	case 'A':
		s.moveVertical(-count())
	case 'B', 'e':
		s.moveVertical(count())
	case 'C', 'a':
		s.moveColumn(b.cur.x + count())
	case 'D':
		s.moveColumn(b.cur.x - count())
	case 'E':
		s.moveVertical(count())
		b.cur.x = 0
	case 'F':
		s.moveVertical(-count())
		b.cur.x = 0
	case 'G', '`':
		s.moveColumn(count() - 1)
	case 'H', 'f':
		s.moveTo(max(1, arg(1, 1))-1, max(1, arg(0, 1))-1)
	case 'I':
		s.tab(count())
	case 'J':
		s.eraseDisplay(arg(0, 0))
	case 'K':
		b.cur.wrapNext = false
		switch arg(0, 0) {
		case 0:
			s.erase(b.cur.y, b.cur.x, s.cols)
		case 1:
			s.erase(b.cur.y, 0, b.cur.x+1)
		case 2:
			s.erase(b.cur.y, 0, s.cols)
		}
	case 'L':
		if b.cur.y >= s.top && b.cur.y <= s.bottom {
			s.scrollDown(b.cur.y, count())
			b.cur.x, b.cur.wrapNext = 0, false
		}
	case 'M':
		if b.cur.y >= s.top && b.cur.y <= s.bottom {
			s.deleteLines(count())
			b.cur.x, b.cur.wrapNext = 0, false
		}
	case 'P':
		b.cur.wrapNext = false
		s.deleteCells(count())
	case 'S':
		s.scrollUp(s.top, count())
	case 'T':
		if len(ps) == 1 {
			s.scrollDown(s.top, count())
		}
	case 'X':
		b.cur.wrapNext = false
		s.erase(b.cur.y, b.cur.x, b.cur.x+count())
	case 'Z':
		s.backTab(count())
	case 'b':
		if last != 0 {
			for n := min(count(), s.cols*s.rows); n > 0; n-- {
				s.put(last)
			}
		}
	case 'c':
		s.deviceAttributes()
	case 'd':
		s.moveTo(b.cur.x, count()-1)
	case 'g':
		switch arg(0, 0) {
		case 0:
			s.tabs[b.cur.x] = false
		case 3:
			clear(s.tabs)
		}
	case 'h', 'l':
		for i := range ps {
			switch arg(i, 0) {
			case 4:
				s.insert = final == 'h'
			case 20:
				s.newline = final == 'h'
			}
		}
	case 'm':
		s.sgr(ps)
	case 'n':
		switch arg(0, 0) {
		case 5:
			s.reply("\x1b[0n")
		case 6:
			y := b.cur.y
			if s.origin {
				y -= s.top
			}
			s.reply("\x1b[%d;%dR", y+1, b.cur.x+1)
		}
	case 'r':
		top, bottom := max(1, arg(0, 1))-1, min(max(1, arg(1, s.rows)), s.rows)-1
		if arg(1, 0) == 0 {
			bottom = s.rows - 1
		}
		if top < bottom {
			s.top, s.bottom = top, bottom
			s.moveTo(0, 0)
		}
	case 's':
		s.saveCursor()
	case 'u':
		s.restoreCursor()
	case 't':
		if arg(0, 0) == 18 {
			s.reply("\x1b[8;%d;%dt", s.rows, s.cols)
		}
	}
}

func (s *Screen) moveColumn(x int) {
	s.buf.cur.wrapNext = false
	s.buf.cur.x = min(max(x, 0), s.cols-1)
}

func (s *Screen) deleteLines(n int) {
	b := s.buf
	y := b.cur.y
	for n = min(n, s.bottom-y+1); n > 0; n-- {
		copy(b.lines[y:s.bottom], b.lines[y+1:s.bottom+1])
		b.lines[s.bottom] = s.blankLine()
	}
}

func (s *Screen) eraseDisplay(mode int) {
	b := s.buf
	b.cur.wrapNext = false
	switch mode {
	case 0:
		s.erase(b.cur.y, b.cur.x, s.cols)
		for y := b.cur.y + 1; y < s.rows; y++ {
			s.erase(y, 0, s.cols)
		}
	case 1:
		for y := 0; y < b.cur.y; y++ {
			s.erase(y, 0, s.cols)
		}
		s.erase(b.cur.y, 0, b.cur.x+1)
	case 2:
		for y := 0; y < s.rows; y++ {
			s.erase(y, 0, s.cols)
		}
	case 3:
		s.scrollback = nil
	}
}

func (s *Screen) deviceAttributes() { s.reply("\x1b[?62;22c") }

func (s *Screen) reply(format string, args ...any) {
	s.replies = append(s.replies, fmt.Sprintf(format, args...)...)
}

// modeState answers a mode query: 1 set, 2 reset, 0 unknown.
func (s *Screen) modeState(n int) int {
	var on bool
	switch n {
	case 1:
		on = s.appCursor
	case 6:
		on = s.origin
	case 7:
		on = s.autowrap
	case 25:
		on = !s.hideCursor
	case 9, 1000, 1002, 1003:
		on = int(s.mouse) == n
	case 1004:
		on = s.focusEvents
	case 1006:
		on = s.mouseSGR
	case 47, 1047, 1049:
		on = s.altActive()
	case 2004:
		on = s.bracketed
	default:
		return 0
	}
	if on {
		return 1
	}
	return 2
}

func (s *Screen) setPrivateMode(n int, on bool) {
	switch n {
	case 1:
		s.appCursor = on
	case 6:
		s.origin = on
		s.moveTo(0, 0)
	case 7:
		s.autowrap = on
	case 25:
		s.hideCursor = !on
	case 9, 1000, 1002, 1003:
		if on {
			s.mouse = MouseMode(n)
		} else {
			s.mouse = MouseOff
		}
	case 1004:
		s.focusEvents = on
	case 1006:
		s.mouseSGR = on
	case 2004:
		s.bracketed = on
	case 1048:
		if on {
			s.saveCursor()
		} else {
			s.restoreCursor()
		}
	case 47, 1047, 1049:
		if on == s.altActive() {
			if n == 1049 && !on {
				s.restoreCursor()
			}
			return
		}
		if on {
			if n == 1049 {
				s.saveCursor()
			}
			cur := s.buf.cur
			s.alt = s.newBuffer()
			s.buf = &s.alt
			s.buf.cur = cur
		} else {
			cur := s.buf.cur
			s.buf = &s.main
			if n == 1049 {
				s.restoreCursor()
			} else {
				s.buf.cur = cur
				s.clampCursor(s.buf)
			}
		}
	}
}

func (s *Screen) sgr(ps [][]int) {
	p := &s.pen
	for i := 0; i < len(ps); i++ {
		n := max(0, ps[i][0])
		switch {
		case n == 0:
			*p = style{}
		case n == 1:
			p.attr |= attrBold
		case n == 2:
			p.attr |= attrDim
		case n == 3:
			p.attr |= attrItalic
		case n == 4:
			if len(ps[i]) > 1 && ps[i][1] == 0 {
				p.attr &^= attrUnderline
			} else {
				p.attr |= attrUnderline
			}
		case n == 7:
			p.attr |= attrReverse
		case n == 8:
			p.attr |= attrHidden
		case n == 21:
			p.attr |= attrUnderline
		case n == 22:
			p.attr &^= attrBold | attrDim
		case n == 23:
			p.attr &^= attrItalic
		case n == 24:
			p.attr &^= attrUnderline
		case n == 27:
			p.attr &^= attrReverse
		case n == 28:
			p.attr &^= attrHidden
		case n >= 30 && n <= 37:
			p.fg = paletteColor | Color(n-30)
		case n >= 40 && n <= 47:
			p.bg = paletteColor | Color(n-40)
		case n >= 90 && n <= 97:
			p.fg = paletteColor | Color(n-90+8)
		case n >= 100 && n <= 107:
			p.bg = paletteColor | Color(n-100+8)
		case n == 39:
			p.fg = 0
		case n == 49:
			p.bg = 0
		case n == 38 || n == 48 || n == 58:
			c, used, ok := extendedColor(ps[i:])
			i += used
			if ok && n == 38 {
				p.fg = c
			} else if ok && n == 48 {
				p.bg = c
			}
		}
	}
}

// extendedColor reads a 256-color or RGB color starting at ps[0], and how many further parameters it took.
func extendedColor(ps [][]int) (c Color, used int, ok bool) {
	byteOK := func(v int) bool { return v >= 0 && v <= 255 }
	rgb := func(v []int) (Color, bool) {
		if len(v) < 3 {
			return 0, false
		}
		for i := range v[:3] {
			if v[i] < 0 {
				v[i] = 0
			}
			if v[i] > 255 {
				return 0, false
			}
		}
		return rgbColor | Color(v[0]<<16|v[1]<<8|v[2]), true
	}
	if sub := ps[0]; len(sub) > 1 { // colon form: 38:5:n, 38:2:r:g:b, or 38:2:space:r:g:b
		switch {
		case sub[1] == 5 && len(sub) > 2 && byteOK(sub[2]):
			return paletteColor | Color(sub[2]), 0, true
		case sub[1] == 2 && len(sub) >= 6:
			c, ok = rgb(append([]int(nil), sub[3:6]...))
			return c, 0, ok
		case sub[1] == 2 && len(sub) == 5:
			c, ok = rgb(append([]int(nil), sub[2:5]...))
			return c, 0, ok
		}
		return 0, 0, false
	}
	if len(ps) < 2 {
		return 0, 0, false
	}
	switch ps[1][0] {
	case 5:
		if len(ps) > 2 && byteOK(ps[2][0]) {
			return paletteColor | Color(ps[2][0]), 2, true
		}
		return 0, min(2, len(ps)-1), false
	case 2:
		if len(ps) > 4 {
			c, ok = rgb([]int{ps[2][0], ps[3][0], ps[4][0]})
			return c, 4, ok
		}
		return 0, len(ps) - 1, false
	}
	return 0, 1, false
}

func (s *Screen) osc(text string) {
	code, rest, _ := strings.Cut(text, ";")
	switch code {
	case "0", "2":
		s.title = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, strings.ToValidUTF8(rest, ""))
	case "52":
		if _, payload, ok := strings.Cut(rest, ";"); ok && payload != "?" && s.clipboard != nil {
			s.clipboard(payload)
		}
	case "9":
		// "9;4;…" is a progress report, not a notification.
		if s.notify != nil && rest != "" && !strings.HasPrefix(rest, "4;") {
			s.notify(strings.ToValidUTF8(rest, ""))
		}
	case "777":
		if msg, ok := strings.CutPrefix(rest, "notify;"); ok && s.notify != nil {
			s.notify(strings.ToValidUTF8(strings.ReplaceAll(msg, ";", ": "), ""))
		}
	}
}

// --- Resizing ---

func (s *Screen) resize(cols, rows int) {
	cols, rows = max(1, cols), max(1, rows)
	if cols == s.cols && rows == s.rows {
		return
	}
	oldRows := s.rows
	alt := s.altActive()
	s.reflowMain(cols, rows, oldRows)
	s.cols, s.rows = cols, rows

	pen := s.pen
	s.pen = style{}
	crop := func(b *buffer) {
		if drop := b.cur.y - (rows - 1); drop > 0 {
			b.lines = b.lines[drop:]
			b.cur.y -= drop
		}
		for i := range b.lines {
			b.lines[i].cells = fitCells(b.lines[i].cells, cols)
		}
		for len(b.lines) < rows {
			b.lines = append(b.lines, s.blankLine())
		}
		b.lines = b.lines[:rows]
	}
	crop(&s.alt)
	crop(&s.main)
	s.pen = pen
	s.top, s.bottom = 0, rows-1
	s.clampCursor(&s.main)
	s.clampCursor(&s.alt)
	if alt {
		s.buf = &s.alt
	} else {
		s.buf = &s.main
	}
	s.resetTabs()
}

// fitCells cuts or pads a line to exactly cols cells.
func fitCells(cells []cell, cols int) []cell {
	if len(cells) > cols {
		cells = cells[:cols]
		if cols > 0 && cells[cols-1].width == 2 {
			cells[cols-1].ch, cells[cols-1].width = ' ', 1
		}
	}
	out := make([]cell, cols)
	n := copy(out, cells)
	for ; n < cols; n++ {
		out[n] = cell{ch: ' ', width: 1}
	}
	return out
}

// reflowMain rewraps the scrollback and the normal screen to a new width, keeping the cursor on its
// text. A console of Windows does that with its screen too, and draws it. It does not know what has
// scrolled off, so nothing of that may come back: the console would draw over it.
func (s *Screen) reflowMain(cols, rows, oldRows int) {
	b := &s.main
	var above []line
	if n := len(s.scrollback); s.redrawn && n > 0 {
		joined := s.scrollback[n-1].wrapped
		above, _, _, _ = rewrap(s.scrollback, cols, -1, cursor{y: -1})
		above[len(above)-1].wrapped = joined
		s.scrollback = nil
	}
	all := append(append([]line(nil), s.scrollback...), b.lines...)
	screenTop := len(s.scrollback)
	curRow := screenTop + b.cur.y
	last := curRow
	for i := len(all) - 1; i > last; i-- {
		if len(trimCells(all[i].cells)) > 0 {
			last = i
			break
		}
	}
	all = all[:last+1]
	full := last-screenTop+1 >= oldRows && !s.redrawn

	at := b.cur
	at.y = curRow
	out, newTop, newX, newY := rewrap(all, cols, screenTop, at)
	end := len(out) - 1
	if grown := rows - oldRows; grown > 0 && full {
		newTop = max(0, newTop-grown)
	}
	if end-newTop+1 > rows {
		newTop = end - rows + 1
	}
	newTop = max(0, min(newTop, newY))
	if newY-newTop >= rows {
		newTop = newY - rows + 1
	}
	pushed := newTop - len(s.scrollback)
	s.scrollback = append(above, out[:newTop:newTop]...)
	if pushed > 0 {
		s.pushed += uint64(pushed)
	}
	if n := len(s.scrollback); n > s.maxScrollback {
		s.scrollback = s.scrollback[n-s.maxScrollback:]
	}
	b.lines = append([]line(nil), out[newTop:]...)
	if len(b.lines) > rows {
		b.lines = b.lines[:rows]
	}
	for i := range b.lines {
		b.lines[i].cells = fitCells(b.lines[i].cells, cols)
	}
	b.cur = cursor{x: min(newX, cols-1), y: newY - newTop, wrapNext: newX >= cols}
}

// rewrap breaks lines at another width. It returns where row top and the cursor have gone.
func rewrap(all []line, cols, top int, cur cursor) (out []line, newTop, newX, newY int) {
	newX = cur.x
	for i := 0; i < len(all); {
		// Join the wrapped rows of one line of text.
		var text []cell
		topAt, curAt := -1, -1
		for {
			if i == top {
				topAt = len(text)
			}
			if i == cur.y {
				curAt = len(text) + cur.x
				if cur.wrapNext {
					curAt++
				}
			}
			more := all[i].wrapped && i+1 < len(all)
			for _, c := range all[i].cells {
				if c.ch != 0 || c.width == 0 {
					text = append(text, c)
				}
			}
			i++
			if !more {
				break
			}
		}
		text = trimCells(text)
		for len(text) < curAt { // the cursor may be past the end of the text
			text = append(text, cell{ch: ' ', width: 1})
		}
		start := 0
		for {
			end := min(start+cols, len(text))
			gap := false
			if end < len(text) && text[end].width == 0 && end-1 > start {
				end--
				gap = true
			}
			row := append(make([]cell, 0, cols), text[start:end]...)
			if gap {
				row = append(row, cell{width: 1})
			}
			more := end < len(text)
			out = append(out, line{cells: row, wrapped: more})
			if topAt >= start && (topAt < end || !more) {
				newTop = len(out) - 1
				topAt = -1
			}
			if curAt >= start && (curAt < end || !more) {
				newY, newX = len(out)-1, curAt-start
				curAt = -1
			}
			start = end
			if !more {
				break
			}
		}
	}
	return out, newTop, newX, newY
}

// --- Reading the screen ---

// rowsAt returns the visible rows as ANSI-styled text, scrolled back by off lines.
func (s *Screen) rowsAt(off int, showCursor bool, sel *Selection) []string {
	off = min(max(off, 0), s.scrollLimit())
	out := make([]string, 0, s.rows)
	for y := 0; y < s.rows; y++ {
		cells := s.visible(y, off).cells
		cursorX, from, to := -1, 0, -1
		if showCursor && off == 0 && !s.hideCursor && y == s.buf.cur.y {
			cursorX = s.buf.cur.x
		}
		if sel != nil {
			from, to = s.selectedColumns(*sel, y)
		}
		out = append(out, styledCells(cells, cursorX, from, to))
	}
	return out
}

// visible is row y of the view scrolled back by off lines.
func (s *Screen) visible(y, off int) line {
	if y >= off {
		return s.buf.lines[y-off]
	}
	return s.scrollback[len(s.scrollback)+y-off]
}

// selectedColumns returns the first and last selected column of row y; to < from if there is none.
func (s *Screen) selectedColumns(sel Selection, y int) (from, to int) {
	sel = sel.ordered()
	if y < sel.Y0 || y > sel.Y1 {
		return 0, -1
	}
	from, to = 0, s.cols-1
	if y == sel.Y0 {
		from = sel.X0
	}
	if y == sel.Y1 {
		to = sel.X1
	}
	return from, to
}

func (s *Screen) selectedText(off int, sel Selection) string {
	off = min(max(off, 0), s.scrollLimit())
	sel = sel.ordered()
	var sb strings.Builder
	for y := max(0, sel.Y0); y <= min(sel.Y1, s.rows-1); y++ {
		l := s.visible(y, off)
		from, to := s.selectedColumns(sel, y)
		var row strings.Builder
		for x := max(0, from); x <= to && x < len(l.cells); x++ {
			if c := l.cells[x]; c.width > 0 && c.ch != 0 {
				row.WriteRune(c.ch)
			}
		}
		if l.wrapped && y < sel.Y1 {
			sb.WriteString(row.String())
			continue
		}
		sb.WriteString(strings.TrimRight(row.String(), " "))
		if y < sel.Y1 {
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// scrollLimit is how far back the view can scroll.
func (s *Screen) scrollLimit() int {
	if s.altActive() {
		return 0
	}
	return len(s.scrollback)
}

// styledCells draws a line with its cursor (unless negative) and its selected columns reversed.
func styledCells(cells []cell, cursorX, selFrom, selTo int) string {
	shown := trimCells(cells)
	if cursorX >= 0 && cursorX < len(cells) {
		shown = cells[:max(cursorX+1, len(shown))]
		if cells[cursorX].width == 0 && cursorX > 0 {
			cursorX--
		}
	}
	if selFrom <= selTo && selFrom < len(cells) {
		// The blank cells after the text that are selected are shown so.
		shown = cells[:max(min(selTo+1, len(cells)), len(shown))]
	}
	var sb strings.Builder
	var cur style
	for x, c := range shown {
		if c.width == 0 {
			continue
		}
		st := c.style
		if (x == cursorX) != (x >= selFrom && x <= selTo) {
			st.attr ^= attrReverse
		}
		ch, pad := c.ch, false
		if ch == 0 || st.attr&attrHidden != 0 {
			ch, pad = ' ', c.width == 2 // the two columns of a wide character, both blank
		}
		if st != cur {
			writeSGR(&sb, st)
			cur = st
		}
		if pad {
			sb.WriteByte(' ')
		}
		sb.WriteRune(ch)
	}
	if cur != (style{}) {
		sb.WriteString("\x1b[0m")
	}
	return sb.String()
}

func writeSGR(sb *strings.Builder, st style) {
	sb.WriteString("\x1b[0")
	for i, code := range []string{";1", ";2", ";3", ";4", ";7"} {
		if st.attr&(1<<i) != 0 {
			sb.WriteString(code)
		}
	}
	writeColor := func(c Color, base int) {
		switch v := int(c & 0xffffff); {
		case c == 0:
		case c&rgbColor != 0:
			fmt.Fprintf(sb, ";%d;2;%d;%d;%d", base+8, v>>16, v>>8&0xff, v&0xff)
		case v < 8:
			fmt.Fprintf(sb, ";%d", base+v)
		case v < 16:
			fmt.Fprintf(sb, ";%d", base+60+v-8)
		default:
			fmt.Fprintf(sb, ";%d;5;%d", base+8, v)
		}
	}
	writeColor(st.fg, 30)
	writeColor(st.bg, 40)
	sb.WriteByte('m')
}

// textLines returns everything on the normal screen and in the scrollback with wrapped rows joined,
// as plain or ANSI-styled text.
func (s *Screen) textLines(styled bool) []string {
	var out []string
	var text []cell
	flush := func() {
		if styled {
			out = append(out, styledCells(text, -1, 0, -1))
		} else {
			var sb strings.Builder
			for _, c := range trimCells(text) {
				if c.width > 0 && c.ch != 0 {
					sb.WriteRune(c.ch)
				}
			}
			out = append(out, strings.TrimRight(sb.String(), " "))
		}
		text = text[:0]
	}
	for _, lines := range [][]line{s.scrollback, s.main.lines} {
		for _, l := range lines {
			for _, c := range l.cells {
				if c.ch != 0 || c.width == 0 {
					text = append(text, c)
				}
			}
			if !l.wrapped {
				flush()
			}
		}
	}
	if len(text) > 0 {
		flush()
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}
