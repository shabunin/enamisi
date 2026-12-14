package term

import (
	"fmt"
	"slices"
	"testing"
)

// screenOf writes the bytes to a screen in pieces cut at the given places, and resizes it after.
func screenOf(in []byte, cols, rows int, cuts []int, toCols, toRows int) (*Screen, []string) {
	s := newScreen(cols, rows, 30)
	var clips, notes []string
	s.clipboard = func(p string) { clips = append(clips, p) }
	s.notify = func(t string) { notes = append(notes, t) }
	from := 0
	for _, at := range cuts {
		s.Write(in[from:at])
		from = at
	}
	s.Write(in[from:])
	s.resize(toCols, toRows)
	return s, append(clips, notes...)
}

// state is all of a screen that can be seen or that a program is told.
func state(s *Screen) string {
	return fmt.Sprintf("%q\ncursor %+v alt %v replies %q title %q mouse %v modes %v %v %v %v %v %v",
		s.textLines(true), s.buf.cur, s.altActive(), s.replies, s.title, s.mouse,
		s.autowrap, s.origin, s.insert, s.hideCursor, s.appCursor, s.bracketed)
}

// What a program writes reaches the screen in reads cut anywhere: in an escape sequence, in a
// letter, in a string sent to the clipboard. The screen must come out the same however the
// writes were cut, keep its cursor on it, and keep its lines no wider than it is.
func FuzzScreen(f *testing.F) {
	for _, seed := range []string{
		"hello\r\nworld", "\x1b[31mred\x1b[0m", "\x1b[2J\x1b[H", "\x1b[10;5H*", "\x1b[?1049hfull\x1b[?1049l",
		"日本語テキスト", "\x1b[5;10r\x1b[S\x1b[T", "\x1b]0;title\x07", "\x1b]52;c;aGVsbG8=\x07", "\x1b]9;note\x1b\\",
		"\x1b[6n\x1b[c", "\x1b[4h\x1b[3@ab\x1b[4l", "\x1b7\x1b[20;20Hx\x1b8", "\x1b(0lqk\x1b(B", "a\tb\tc\x1b[3g",
		"\x1b[?1000h\x1b[?1006h", "e\u0301\u200d", "\x1b[38;2;1;2;3m\x1b[48;5;200mX", "\x1bM\x1bD\x1bE", "\x1b#8",
		"\x1b[99999;99999H\x1b[99999X\x1b[99999P\x1b[99999L", "\xff\xfe\xe6\x97", "\x1b[?7l" + "0123456789abcdef",
	} {
		f.Add([]byte(seed), uint8(12), uint8(5), uint8(3), uint8(9), uint8(7), uint8(4))
	}
	f.Fuzz(func(t *testing.T, in []byte, cols, rows, a, b, toCols, toRows uint8) {
		c, r := 1+int(cols%40), 1+int(rows%12)
		tc, tr := 1+int(toCols%40), 1+int(toRows%12)
		whole, wholeSent := screenOf(in, c, r, nil, tc, tr)
		var cuts []int
		if len(in) > 0 {
			cuts = []int{int(a) % (len(in) + 1), int(b) % (len(in) + 1)}
			slices.Sort(cuts)
		}
		cut, cutSent := screenOf(in, c, r, cuts, tc, tr)
		if w, x := state(whole), state(cut); w != x || !slices.Equal(wholeSent, cutSent) {
			t.Fatalf("%q on %dx%d, then %dx%d, written at once:\n%s\n%q\ncut at %v:\n%s\n%q", in, c, r, tc, tr, w, wholeSent, cuts, x, cutSent)
		}
		s := whole
		if cur := s.buf.cur; cur.x < 0 || cur.x >= s.cols || cur.y < 0 || cur.y >= s.rows {
			t.Fatalf("%q: the cursor %+v is off a screen of %dx%d", in, cur, s.cols, s.rows)
		}
		for _, buf := range []*buffer{&s.main, &s.alt} {
			if buf == &s.alt && !s.altActive() {
				continue
			}
			if len(buf.lines) != s.rows {
				t.Fatalf("%q: %d lines on a screen of %d rows", in, len(buf.lines), s.rows)
			}
			for y, l := range buf.lines {
				if len(l.cells) > s.cols {
					t.Fatalf("%q: line %d is %d cells on a screen of %d columns", in, y, len(l.cells), s.cols)
				}
			}
		}
		off := int(a) % 40
		s.rowsAt(off, true, &Selection{X0: int(a) % 50, Y0: -1, X1: int(b) % 50, Y1: int(b) % 15})
		s.selectedText(off, Selection{X0: int(b) % 50, Y0: -3, X1: int(a) % 50, Y1: 20})
	})
}
