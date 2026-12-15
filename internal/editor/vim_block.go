package editor

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/ui"
)

// Block is what Visual Block mode selects: a rectangle of the screen, from the corner where the
// mode began to the cursor. Its columns are those of the screen, so that a tab and a wide letter
// take in it the room they are drawn in.
type Block struct {
	Top, Bottom int  // the lines, both of them in the block
	Left, Right int  // the columns: Right is the first one after the block
	ToEOL       bool // after $: every line to its end
}

// blockInsert is text being typed on the first line of a block, for every other line of it.
type blockInsert struct {
	top   int    // the line it is typed on
	rows  []int  // the other lines it goes to
	cell  int    // the column it goes to: a line that ends before it is made longer
	eol   bool   // it goes to the end of every line
	pad   bool   // the first line too is made longer when it ends before cell
	line  string // the first line before the text
	at    int    // where in it the text goes
	lines int    // how many lines the buffer had
}

func cellWidth(r rune) int {
	if r == '\t' {
		return ui.CurrentTabWidth()
	}
	return ui.RuneWidth(r)
}

// cellOf returns the screen column that byte col of a line begins at.
func cellOf(line string, col int) int {
	cell := 0
	for i, r := range line {
		if i >= col {
			break
		}
		cell += cellWidth(r)
	}
	return cell
}

// byteAtCell returns the first byte of a line that is drawn at column cell or after it, and the
// column it is drawn at: the end and the width of a line that is not that long. A mark drawn
// over the letter before it stays with that letter.
func byteAtCell(line string, cell int) (col, at int) {
	for i, r := range line {
		w := cellWidth(r)
		if at >= cell && w > 0 {
			return i, at
		}
		at += w
	}
	return len(line), at
}

// Block returns the block that is selected, in Visual Block mode.
func (v *VimState) Block(buf *Buffer) (Block, bool) {
	if v == nil || buf == nil || v.Mode != VimVisualBlock || buf.Anchor == nil {
		return Block{}, false
	}
	corner := func(p Pos) (line, left, right int) {
		line = clampInt(p.Line, 0, len(buf.Lines)-1)
		text := buf.Lines[line]
		col := clampInt(p.Col, 0, len(text))
		left = cellOf(text, col)
		r, _ := utf8.DecodeRuneInString(text[col:])
		return line, left, left + maxInt(1, cellWidth(r)) // the end of a line is a column as well
	}
	l1, left1, right1 := corner(*buf.Anchor)
	l2, left2, right2 := corner(buf.Cursor)
	left := minInt(left1, left2)
	if v.blockToEOL {
		left = left1 // after $, short lines do not pull the block's left edge back
	}
	return Block{
		Top: minInt(l1, l2), Bottom: maxInt(l1, l2),
		Left: left, Right: maxInt(right1, right2),
		ToEOL: v.blockToEOL,
	}, true
}

// Span returns the bytes of a line that are in the block: none of a line that ends before it.
func (b Block) Span(line string) (from, to int) {
	from, _ = byteAtCell(line, b.Left)
	if b.ToEOL {
		return from, len(line)
	}
	to, _ = byteAtCell(line, b.Right)
	return from, maxInt(from, to)
}

// leaveBlock ends Visual Block mode with the cursor at the corner of the block that is first.
func (v *VimState) leaveBlock(buf *Buffer, b Block) {
	v.Mode, v.blockToEOL = VimNormal, false
	buf.Anchor = nil
	col, _ := byteAtCell(buf.Lines[b.Top], b.Left)
	buf.Cursor = Pos{Line: b.Top, Col: col}
	v.wantValid = false
	v.ClearPending()
}

// blockKey handles a key of Visual Block mode. Of a motion it says that it did not: the block
// follows the cursor.
func (v *VimState) blockKey(buf *Buffer, raw string) (VimAction, bool) {
	b, ok := v.Block(buf)
	if !ok {
		return VimAction{}, false
	}
	switch raw {
	case "\x16": // again: out of the mode
		v.Mode, v.blockToEOL = VimNormal, false
		buf.Anchor = nil
		v.ClearPending()
		return VimAction{Status: "NORMAL"}, true
	case "v":
		v.Mode, v.blockToEOL = VimVisual, false
		v.ClearPending()
		return VimAction{Status: "-- VISUAL --"}, true
	case "V":
		v.Mode, v.blockToEOL = VimVisualLine, false
		v.ClearPending()
		return v.applyMotionTarget(buf, buf.Cursor, false), true
	case "$":
		v.blockToEOL = true
		targetLine := minInt(len(buf.Lines)-1, buf.Cursor.Line+v.EffectiveCount()-1)
		line := buf.Lines[targetLine]
		buf.Cursor = Pos{Line: targetLine, Col: StepColLeft(line, len(line), 1)}
		v.wantCol, v.wantPos, v.wantValid, v.wantCells = 1<<30, buf.Cursor, true, true
		v.ClearPending()
		return VimAction{}, true
	case "o":
		buf.Cursor, *buf.Anchor = *buf.Anchor, buf.Cursor
		v.ClearPending()
		return VimAction{}, true
	case "O": // to the other corner of the same line
		anchor, cursor := cellOf(buf.Lines[buf.Anchor.Line], buf.Anchor.Col), cellOf(buf.Lines[buf.Cursor.Line], buf.Cursor.Col)
		buf.Anchor.Col = v.blockCol(buf, buf.Anchor.Line, cursor)
		buf.Cursor.Col = v.blockCol(buf, buf.Cursor.Line, anchor)
		v.ClearPending()
		return VimAction{}, true
	case "d", "x":
		return v.blockTake(buf, b, 'd'), true
	case "D", "X":
		b.ToEOL = true
		return v.blockTake(buf, b, 'd'), true
	case "y":
		return v.blockTake(buf, b, 'y'), true
	case "c", "s":
		return v.blockTake(buf, b, 'c'), true
	case "C":
		b.ToEOL = true
		return v.blockTake(buf, b, 'c'), true
	case "I": // a line that ends before the block is passed over
		v.leaveBlock(buf, b)
		lines := b.matchingRows(buf, func(line string, from, to int) bool { return from < len(line) })
		if len(lines) == 0 {
			return VimAction{Status: "Every line of the block ends before it"}, true
		}
		return v.blockInsertAt(buf, lines[0], b.Left, false, false, lines[1:]), true
	case "A": // and for this, made longer
		v.leaveBlock(buf, b)
		return v.blockInsertAt(buf, b.Top, b.Right, b.ToEOL, !b.ToEOL, b.rows(buf, func(string, int, int) bool { return true })), true
	case "r":
		v.PendingChar = 'r'
		return VimAction{Status: v.PendingSummary()}, true
	case "~":
		return v.blockMap(buf, b, toggleRune, "Toggled case"), true
	case "u":
		return v.blockMap(buf, b, unicode.ToLower, "Lowercased"), true
	case "U":
		return v.blockMap(buf, b, unicode.ToUpper, "Uppercased"), true
	case ">", "<":
		v.leaveBlock(buf, b)
		v.CurrentSeq = nil
		return v.applyLineRangeOperator(buf, raw[0], b.Top, b.Bottom), true
	case "J":
		v.leaveBlock(buf, b)
		buf.Cursor = Pos{Line: b.Top}
		return v.joinLines(buf, maxInt(1, b.Bottom-b.Top)), true
	case "p", "P", "i", "a", ".":
		v.ClearPending()
		return VimAction{Status: "Not in a block: d, y, c, I, A, r, ~, u, U, >, <, J, $, o, O"}, true
	case "j", "k", "\x1b[A", "\x1b[B", "G", "g", "{", "}", "\x04", "\x15", "\x06", "\x02", "\x1b[5~", "\x1b[6~":
	default:
		v.blockToEOL = false // a motion along the line: the block ends where the cursor is again
	}
	return VimAction{}, false
}

// blockCol returns the byte of a line at a column, and the last letter of a line that ends
// before it: where the cursor can be.
func (v *VimState) blockCol(buf *Buffer, line, cell int) int {
	text := buf.Lines[line]
	col, _ := byteAtCell(text, cell)
	if col >= len(text) {
		col = StepColLeft(text, len(text), 1)
	}
	return col
}

// blockTake yanks the block, and deletes it for d and c. After c what is typed goes to every
// line of it.
func (v *VimState) blockTake(buf *Buffer, b Block, op byte) VimAction {
	reg := v.SelectedReg
	if reg == 0 {
		reg = '"'
	}
	if op != 'y' {
		buf.PushUndo()
	}
	pieces := make([]string, 0, b.Bottom-b.Top+1)
	had := b.matchingRows(buf, func(_ string, from, to int) bool { return to > from }) // the lines c writes on
	for l := b.Top; l <= b.Bottom; l++ {
		line := buf.Lines[l]
		from, to := b.Span(line)
		pieces = append(pieces, line[from:to])
		if op != 'y' {
			buf.Lines[l] = line[:from] + line[to:]
		}
	}
	v.writingBlock = true
	clip := v.WriteRegister(reg, strings.Join(pieces, "\n"), false, op == 'y')
	v.writingBlock = false
	v.leaveBlock(buf, b)
	lines := len(pieces)
	switch op {
	case 'y':
		return VimAction{CopiedText: clip, Status: fmt.Sprintf("Yanked a block of %d line(s)", lines)}
	case 'c':
		buf.Dirty = true
		top := b.Top
		var rest []int
		if len(had) > 0 {
			top, rest = had[0], had[1:]
		}
		act := v.blockInsertAt(buf, top, b.Left, false, false, rest)
		buf.coalescingInsert = true // what is typed next is the same change
		act.Modified, act.CopiedText = true, clip
		return act
	}
	buf.Dirty = true
	buf.Clamp()
	return VimAction{Modified: true, CopiedText: clip, Status: fmt.Sprintf("Deleted a block of %d line(s)", lines)}
}

// blockInsertAt begins INSERT mode on the first line of a block, at a column or at the end of
// the line. What is typed there until Esc is put on the other lines by FinishBlockInsert.
func (v *VimState) blockInsertAt(buf *Buffer, top int, cell int, eol, pad bool, rows []int) VimAction {
	line := buf.Lines[top]
	at := len(line)
	if !eol {
		at, _ = byteAtCell(line, cell)
	}
	buf.Cursor = Pos{Line: top, Col: at}
	v.Mode = VimInsert
	v.blockIns = &blockInsert{top: top, rows: rows, cell: cell, eol: eol, pad: pad, line: line, at: at, lines: len(buf.Lines)}
	return VimAction{Status: fmt.Sprintf("-- INSERT -- (%d lines)", len(rows)+1)}
}

// matchingRows returns every line of the block (including Top) that fn says yes to.
func (b Block) matchingRows(buf *Buffer, fn func(line string, from, to int) bool) (rows []int) {
	for l := b.Top; l <= b.Bottom && l < len(buf.Lines); l++ {
		if from, to := b.Span(buf.Lines[l]); fn(buf.Lines[l], from, to) {
			rows = append(rows, l)
		}
	}
	return rows
}

// rows returns the lines of the block after its first that fn says yes to, given the line and
// the bytes of it that are in the block.
func (b Block) rows(buf *Buffer, fn func(line string, from, to int) bool) (rows []int) {
	for l := b.Top + 1; l <= b.Bottom && l < len(buf.Lines); l++ {
		if from, to := b.Span(buf.Lines[l]); fn(buf.Lines[l], from, to) {
			rows = append(rows, l)
		}
	}
	return rows
}

// FinishBlockInsert is called when INSERT mode ends. After I, A or c on a block it puts what was
// typed on the first line on the other lines as well, and tells whether it changed them. Typing
// that left the line, or that took away what was there, is of the first line alone.
func (v *VimState) FinishBlockInsert(buf *Buffer) bool {
	in := v.blockIns
	v.blockIns = nil
	if in == nil || buf == nil || len(buf.Lines) != in.lines || in.top >= len(buf.Lines) {
		return false
	}
	now := buf.Lines[in.top]
	head, tail := in.line[:in.at], in.line[in.at:]
	if len(now) <= len(in.line) || !strings.HasPrefix(now, head) || !strings.HasSuffix(now[len(head):], tail) {
		return false
	}
	text := now[len(head) : len(now)-len(tail)]
	changed := false
	if in.pad && !in.eol {
		if _, reached := byteAtCell(in.line, in.cell); reached < in.cell {
			pad := strings.Repeat(" ", in.cell-reached)
			buf.Lines[in.top] = head + pad + text + tail
			buf.Cursor.Col += len(pad)
			changed = true
		}
	}
	for _, l := range in.rows {
		line := buf.Lines[l]
		at := len(line)
		if !in.eol {
			var reached int
			if at, reached = byteAtCell(line, in.cell); reached < in.cell {
				line += strings.Repeat(" ", in.cell-reached)
				at = len(line)
			}
		}
		buf.Lines[l] = line[:at] + text + line[at:]
		changed = true
	}
	if changed {
		buf.Dirty = true
	}
	return changed
}

// blockMap rewrites every letter of the block with fn.
func (v *VimState) blockMap(buf *Buffer, b Block, fn func(rune) rune, status string) VimAction {
	buf.PushUndo()
	for l := b.Top; l <= b.Bottom; l++ {
		line := buf.Lines[l]
		from, to := b.Span(line)
		buf.Lines[l] = line[:from] + strings.Map(fn, line[from:to]) + line[to:]
	}
	buf.Dirty = true
	v.leaveBlock(buf, b)
	return VimAction{Modified: true, Status: status}
}

// pasteBlock puts a block that was yanked back as one: its lines one under the other from the
// cursor on, each at the column of the cursor, in lines that are made longer or added for it.
func (v *VimState) pasteBlock(buf *Buffer, text string, after bool, count int) {
	pieces := strings.Split(text, "\n")
	width := 0
	for _, p := range pieces {
		width = maxInt(width, cellOf(p, len(p)))
	}
	top := buf.Cursor.Line
	line := buf.Lines[top]
	cell := cellOf(line, buf.Cursor.Col)
	if after && buf.Cursor.Col < len(line) {
		r, _ := utf8.DecodeRuneInString(line[buf.Cursor.Col:])
		cell += cellWidth(r)
	}
	for i, piece := range pieces {
		l := top + i
		if l >= len(buf.Lines) {
			buf.Lines = append(buf.Lines, "")
		}
		line := buf.Lines[l]
		at, reached := byteAtCell(line, cell)
		if reached < cell {
			line += strings.Repeat(" ", cell-reached)
			at = len(line)
		}
		if at < len(line) { // what follows stays in its column
			piece += strings.Repeat(" ", width-cellOf(piece, len(piece)))
		}
		buf.Lines[l] = line[:at] + strings.Repeat(piece, count) + line[at:]
		if i == 0 {
			buf.Cursor = Pos{Line: l, Col: at}
		}
	}
	buf.Dirty = true
	buf.Clamp()
}

// PasteTerminal inserts bracketed-paste text cleanly across Normal, Insert, and Visual modes
// without wiping full lines when a Visual Block rectangle is active.
func (v *VimState) PasteTerminal(buf *Buffer, text string) {
	if text == "" || buf == nil {
		return
	}
	if v == nil {
		buf.InsertText(text)
		return
	}
	if b, ok := v.Block(buf); ok {
		buf.PushUndo()
		for l := b.Top; l <= b.Bottom; l++ {
			line := buf.Lines[l]
			from, to := b.Span(line)
			buf.Lines[l] = line[:from] + line[to:]
		}
		v.leaveBlock(buf, b)
		buf.insertAtCursor(text)
		return
	}
	if v.Mode == VimVisual || v.Mode == VimVisualLine {
		start, end := v.visualBounds(buf)
		buf.PushUndo()
		buf.Anchor = &start
		buf.Cursor = end
		buf.DeleteSelection()
		v.Mode = VimNormal
		v.ClearPending()
		buf.insertAtCursor(text)
		return
	}
	buf.InsertText(text)
}
