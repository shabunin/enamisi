package editor

import (
	"strings"
	"testing"
)

const ctrlV = "\x16"

func blockBuf(text string) (*Buffer, *VimState) {
	return NewBuffer("a.txt", text), NewVimState()
}

func wantLines(t *testing.T, b *Buffer, what, want string) {
	t.Helper()
	if got := b.Content(); got != want {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestBlockDeleteYankAndPaste(t *testing.T) {
	text := "abcdef\nghijkl\nmnopqr\nstuvwx"
	b, v := blockBuf(text)
	press(b, v, "l", ctrlV, "j", "j", "l") // b..c of three lines
	if v.Mode != VimVisualBlock {
		t.Fatalf("mode %s after Ctrl+V", v.Mode)
	}
	if blk, ok := v.Block(b); !ok || blk != (Block{Top: 0, Bottom: 2, Left: 1, Right: 3}) {
		t.Fatalf("block %+v %v", blk, ok)
	}
	press(b, v, "d")
	wantLines(t, b, "d", "adef\ngjkl\nmpqr\nstuvwx")
	if v.Mode != VimNormal || b.Anchor != nil || b.Cursor != (Pos{Line: 0, Col: 1}) {
		t.Errorf("after d: mode %s, anchor %v, cursor %+v", v.Mode, b.Anchor, b.Cursor)
	}
	if e := v.Registers['"']; e.Text != "bc\nhi\nno" || !e.Block || e.Linewise {
		t.Errorf("register %+v", e)
	}
	// Put back as a block: after the letter under the cursor, and before it.
	press(b, v, "$", "p")
	wantLines(t, b, "p at the end", "adefbc\ngjklhi\nmpqrno\nstuvwx")
	press(b, v, "u")
	wantLines(t, b, "undo of p", "adef\ngjkl\nmpqr\nstuvwx")
	press(b, v, "0", "P")
	wantLines(t, b, "P at the head", "bcadef\nhigjkl\nnompqr\nstuvwx")
	press(b, v, "u", "u")
	wantLines(t, b, "undo of d", text)

	// y leaves the text alone; pasted past the last line, lines are added and made longer.
	b, v = blockBuf("abc\ndef\nx")
	press(b, v, ctrlV, "j", "l", "y", "G", "$", "p")
	wantLines(t, b, "y and p past the end", "abc\ndef\nxab\n de")
	press(b, v, "u")
	wantLines(t, b, "undo", "abc\ndef\nx")

	// What follows a block that was pasted stays in its column.
	b, v = blockBuf("abcd\nef\n12\n34")
	press(b, v, ctrlV, "j", "$", "y", "j", "j", "P")
	wantLines(t, b, "a ragged block", "abcd\nef\nabcd12\nef  34")
}

func TestBlockInsertAppendAndChange(t *testing.T) {
	text := "one = 1\ntwo = 2\nthree = 3\nlast"
	b, v := blockBuf(text)
	press(b, v, ctrlV, "j", "j", "I", "/", "/", " ", "\x1b")
	wantLines(t, b, "I", "// one = 1\n// two = 2\n// three = 3\nlast")
	press(b, v, "u")
	wantLines(t, b, "I is one change", text)

	// A puts the text after the block; a line that ends before it is made longer.
	b, v = blockBuf("abcdef\nab\nabcdef")
	press(b, v, "l", "l", ctrlV, "j", "j", "l", "A", "X", "Y", "\x1b")
	wantLines(t, b, "A", "abcdXYef\nab  XY\nabcdXYef")
	press(b, v, "u")
	wantLines(t, b, "A is one change", "abcdef\nab\nabcdef")
	// I passes such a line over.
	b, v = blockBuf("abcdef\nab\nabcdef")
	press(b, v, "l", "l", ctrlV, "j", "j", "I", "-", "\x1b")
	wantLines(t, b, "I and a short line", "ab-cdef\nab\nab-cdef")

	// $A: at the end of every line.
	b, v = blockBuf("a\nbbb\ncc")
	press(b, v, ctrlV, "j", "j", "$", "A", ";", "\x1b")
	wantLines(t, b, "$A", "a;\nbbb;\ncc;")

	// c takes the block away and puts what is typed in its place, as one change.
	b, v = blockBuf(text)
	press(b, v, "w", "w", ctrlV, "j", "j", "c", "0", "\x1b")
	wantLines(t, b, "c", "one = 0\ntwo = 0\nthree 0 3\nlast")
	if e := v.Registers['"']; e.Text != "1\n2\n=" || !e.Block {
		t.Errorf("register after c: %+v", e)
	}
	press(b, v, "u")
	wantLines(t, b, "c is one change", text)

	// Typing that leaves the line is of the first line alone, and nothing is lost.
	b, v = blockBuf("ab\ncd")
	press(b, v, ctrlV, "j", "I", "x", "\r", "y", "\x1b")
	wantLines(t, b, "an insert with a new line", "x\nyab\ncd")
	// Nothing typed: nothing changes.
	b, v = blockBuf("ab\ncd")
	press(b, v, ctrlV, "j", "I", "\x1b")
	wantLines(t, b, "an empty insert", "ab\ncd")
	if b.Dirty {
		t.Error("an empty insert made the buffer dirty")
	}
}

func TestBlockIsARectangleOfTheScreen(t *testing.T) {
	// A tab is four columns wide here, and 日 two.
	b, v := blockBuf("\tfoo()\n    bar()\n日本baz()")
	press(b, v, "l", ctrlV, "j", "j", "l", "l") // from f: columns 4..6
	blk, _ := v.Block(b)
	if blk.Left != 4 || blk.Right != 7 {
		t.Fatalf("block %+v", blk)
	}
	for i, want := range []string{"foo", "bar", "baz"} {
		if from, to := blk.Span(b.Lines[i]); b.Lines[i][from:to] != want {
			t.Errorf("line %d: %q, want %q", i, b.Lines[i][from:to], want)
		}
	}
	press(b, v, "U")
	wantLines(t, b, "U", "\tFOO()\n    BAR()\n日本BAZ()")

	// A line that ends before the block has nothing in it, and keeps what it has.
	b, v = blockBuf("abcdef\nab\n\nabcdef")
	press(b, v, "l", "l", "l", ctrlV, "j", "j", "j") // d of the first line to d of the last
	if b.Cursor != (Pos{3, 3}) {
		t.Fatalf("the cursor did not keep its column over short lines: %+v", b.Cursor)
	}
	if from, to := mustBlock(t, v, b).Span(b.Lines[1]); from != to {
		t.Errorf("a short line has %q in the block", b.Lines[1][from:to])
	}
	press(b, v, "r", "#")
	wantLines(t, b, "r", "abc#ef\nab\n\nabc#ef")
}

func mustBlock(t *testing.T, v *VimState, b *Buffer) Block {
	t.Helper()
	blk, ok := v.Block(b)
	if !ok {
		t.Fatal("no block")
	}
	return blk
}

func TestBlockCornersAndLeaving(t *testing.T) {
	b, v := blockBuf("abcd\nefgh\nijkl")
	press(b, v, "l", ctrlV, "j", "l") // b..c, two lines; the cursor on g
	press(b, v, "o")
	if b.Cursor != (Pos{0, 1}) || *b.Anchor != (Pos{1, 2}) {
		t.Errorf("o: cursor %+v anchor %+v", b.Cursor, *b.Anchor)
	}
	press(b, v, "O")
	if b.Cursor != (Pos{0, 2}) || *b.Anchor != (Pos{1, 1}) {
		t.Errorf("O: cursor %+v anchor %+v", b.Cursor, *b.Anchor)
	}
	if blk := mustBlock(t, v, b); blk != (Block{Top: 0, Bottom: 1, Left: 1, Right: 3}) {
		t.Errorf("the block changed with its corners: %+v", blk)
	}
	// $ takes every line to its end, until the cursor moves along the line.
	press(b, v, "$")
	if blk := mustBlock(t, v, b); !blk.ToEOL {
		t.Error("$ did not take the lines to their ends")
	}
	press(b, v, "h")
	if blk := mustBlock(t, v, b); blk.ToEOL {
		t.Error("the block still goes to the ends of the lines after h")
	}
	// To the other visual modes and back the selection stays where it began.
	press(b, v, "v")
	if v.Mode != VimVisual || b.Anchor == nil || *b.Anchor != (Pos{1, 1}) {
		t.Errorf("v: mode %s anchor %v", v.Mode, b.Anchor)
	}
	press(b, v, ctrlV)
	if v.Mode != VimVisualBlock || *b.Anchor != (Pos{1, 1}) {
		t.Errorf("Ctrl+V from VISUAL: mode %s anchor %+v", v.Mode, *b.Anchor)
	}
	press(b, v, ctrlV)
	if v.Mode != VimNormal || b.Anchor != nil {
		t.Errorf("Ctrl+V again: mode %s anchor %v", v.Mode, b.Anchor)
	}
	press(b, v, ctrlV, "j", "\x1b")
	if v.Mode != VimNormal || b.Anchor != nil {
		t.Errorf("Esc: mode %s anchor %v", v.Mode, b.Anchor)
	}
	wantLines(t, b, "nothing was changed", "abcd\nefgh\nijkl")
	// One cell is a block as well.
	b, v = blockBuf("abcd\nefgh\nijkl")
	press(b, v, "l", "l", ctrlV, "x")
	wantLines(t, b, "x of one cell", "abd\nefgh\nijkl")
	// D: to the ends of the lines; > moves the lines.
	b, v = blockBuf("abcd\nefgh\nijkl")
	press(b, v, "l", "l", ctrlV, "j", "D")
	wantLines(t, b, "D", "ab\nef\nijkl")
	press(b, v, ctrlV, "j", ">")
	if strings.TrimLeft(b.Lines[0], " \t") != "ab" || b.Lines[0] == "ab" || b.Lines[1] == "ef" || b.Lines[2] != "ijkl" {
		t.Errorf("> : %q", b.Content())
	}
}

func TestBlockAppendWithShortTopLineAndDollarMotions(t *testing.T) {
	// A when the first line of the block is shorter than its right edge pads the first line too
	// and places the text after the block on the longer lines below.
	orig := "x\nabcdef\n123456"
	b, v := blockBuf(orig)
	press(b, v, ctrlV, "j", "j", "l", "l", "l", "l", "A", "!", "\x1b")
	wantLines(t, b, "A with short top line", "x    !\nabcde!f\n12345!6")
	press(b, v, "u")
	wantLines(t, b, "undo A with short top line", orig)
	if b.Dirty {
		t.Error("undo back to initial state must be clean")
	}

	// Empty A + Esc on a short top line must leave the buffer untouched and clean.
	b, v = blockBuf(orig)
	press(b, v, ctrlV, "j", "l", "l", "l", "A", "\x1b")
	wantLines(t, b, "empty A with short top line", orig)
	if b.Dirty {
		t.Error("empty A made buffer dirty")
	}

	// $ followed by counted vertical motions (2j) over a short line keeps ToEOL and anchor's Left.
	b, v = blockBuf("  hello world\nx\n  goodbye")
	press(b, v, "l", "l", "l", "l", ctrlV, "$", "2", "j")
	blk := mustBlock(t, v, b)
	if !blk.ToEOL || blk.Left != 4 {
		t.Fatalf("after $2j over short line: got %+v, want Left=4 ToEOL=true", blk)
	}
	press(b, v, "d")
	wantLines(t, b, "$2j delete", "  he\nx\n  go")

	// Terminal bracketed paste while in V-BLOCK replaces only the block rectangle, not whole lines.
	b, v = blockBuf("abcdef\nghijkl\nmnopqr")
	press(b, v, "l", ctrlV, "j", "l")
	v.PasteTerminal(b, "XY")
	if v.Mode != VimNormal || b.Anchor != nil {
		t.Fatalf("PasteTerminal left mode=%s anchor=%v", v.Mode, b.Anchor)
	}
	wantLines(t, b, "PasteTerminal in V-BLOCK", "aXYdef\ngjkl\nmnopqr")
	press(b, v, "u")
	wantLines(t, b, "undo PasteTerminal in V-BLOCK", "abcdef\nghijkl\nmnopqr")
}

func TestBlockInsertAndChangeWithShortTopLine(t *testing.T) {
	// Visual-Block c when the top line is shorter than b.Left must insert at b.Left on longer rows.
	orig := "a\nabcdef\n123456"
	b, v := blockBuf(orig)
	press(b, v, "j", "j", "l", "l", "l", "l", ctrlV, "$", "k", "k", "c", "X", "Y", "\x1b")
	wantLines(t, b, "c with short top line", "a\nabcdXY\n1234XY")
	press(b, v, "u")
	wantLines(t, b, "undo c with short top line", orig)

	// Visual-Block I skips short top lines and inserts at b.Left on qualifying rows.
	b, v = blockBuf(orig)
	press(b, v, "j", "j", "l", "l", "l", "l", ctrlV, "$", "k", "k", "I", "-", "\x1b")
	wantLines(t, b, "I with short top line", "a\nabcd-ef\n1234-56")
}
