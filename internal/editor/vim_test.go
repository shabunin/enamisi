package editor

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

// press feeds keys the way the TUI does: NORMAL/VISUAL keys to Vim, INSERT keys to the buffer.
func press(b *Buffer, v *VimState, keys ...string) {
	for _, k := range keys {
		if v.Mode != VimInsert {
			ProcessVimKey(b, v, k)
			continue
		}
		if k == "\x1b" {
			b.BreakUndoGroup()
			v.FinishInsert()
			v.ClearPending()
			v.Mode = VimNormal
			b.Cursor.Col = StepColLeft(b.Lines[b.Cursor.Line], b.Cursor.Col, 1)
			continue
		}
		v.RecordInsertKey(k)
		switch k {
		case "\r":
			b.InsertNewline()
		case "\x7f":
			b.Backspace()
		default:
			b.InsertChar(k)
		}
	}
}

func runes(s string) []string {
	var out []string
	for _, r := range s {
		out = append(out, string(r))
	}
	return out
}

func TestVimEdits(t *testing.T) {
	esc := "\x1b"
	cases := []struct {
		name, text, keys, want string
	}{
		// Multi-byte text must be edited by character, never by byte.
		{"x cyrillic", "привіт світ", "x", "ривіт світ"},
		{"2x cyrillic", "привіт світ", "2x", "ивіт світ"},
		{"s cyrillic", "привіт", "sП" + esc, "Привіт"},
		{"X cyrillic", "привіт", "llX", "пивіт"},
		{"de cyrillic", "привіт світ", "de", " світ"},
		{"dw cyrillic", "привіт світ", "dw", "світ"},
		{"dt cyrillic", "привіт світ", "dtв", "віт світ"},
		{"tilde cyrillic", "привіт", "~", "Привіт"},
		{"vlx cyrillic", "привіт", "vlx", "ивіт"},
		{"veU cyrillic", "привіт світ", "veU", "ПРИВІТ світ"},
		{"xp cyrillic", "привіт", "xp", "рпивіт"},
		{"emoji x", "😀ab", "x", "ab"},
		{"$x cyrillic", "привіт", "$x", "приві"},

		// Vim semantics.
		{"vd deletes char under cursor", "hello", "vd", "ello"},
		{"viwd exact word", "hello world", "viwd", " world"},
		{"cw keeps space", "hello world", "cwX" + esc, "X world"},
		{"cw on single char", "a b", "cwX" + esc, "X b"},
		{"dw stops at eol", "one\ntwo", "dw", "\ntwo"},
		{"C on empty line", "\nx", "CA" + esc, "A\nx"},
		{"dT exclusive", "a(bcd", "$dT(", "a(d"},
		{"daw last word", "one two", "$daw", "one"},
		{"di quote empty line", "", `di"`, ""},
		{"da quote empty line", "", `da"`, ""},
		{"visual J", "a\nb\nc", "VjjJ", "a b c"},
		{"3J", "a\nb\nc\nd", "3J", "a b c\nd"},
		{"visual p", "foo bar", "yiwwvep", "foo foo"},
		{"visual r", "abc", "vlrx", "xxc"},
		{"indent skips blank", "a\n\nb", "Vjj>", "\ta\n\n\tb"},
		{"dd p", "a\nb", "ddp", "b\na"},
		{"v after G J y", "a\nb\nc\nd", "GvkkkJy", "a b c d"},

		// Dot repeat includes inserted text.
		{"dot cw", "a b", "cwX" + esc + "w.", "X X"},
		{"dot A", "a\nb", "A;" + esc + "j.", "a;\nb;"},
		{"dot x", "abcd", "x.", "cd"},
		{"dot o", "a", "ox" + esc + ".", "a\nx\nx"},
		{"dot after visual", "abc", "vd.", "bc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, v := NewBuffer("a.txt", c.text), NewVimState()
			press(b, v, runes(c.keys)...)
			if got := b.Content(); got != c.want {
				t.Errorf("%q on %q: got %q, want %q", c.keys, c.text, got, c.want)
			}
		})
	}
}

func TestVerticalMotionKeepsColumn(t *testing.T) {
	b, v := NewBuffer("a.txt", "abcdef\nx\nabcdef"), NewVimState()
	press(b, v, "4", "l", "j", "j")
	if b.Cursor != (Pos{Line: 2, Col: 4}) {
		t.Errorf("cursor = %+v, want line 2 col 4", b.Cursor)
	}
	press(b, v, "$", "k", "k")
	if b.Cursor != (Pos{Line: 0, Col: 5}) {
		t.Errorf("after $kk cursor = %+v, want line 0 col 5", b.Cursor)
	}
}

func TestSemicolonAdvances(t *testing.T) {
	b, v := NewBuffer("a.txt", "a.b.c.d"), NewVimState()
	press(b, v, "t", ".", ";", ";")
	if b.Cursor.Col != 4 {
		t.Errorf("col = %d, want 4", b.Cursor.Col)
	}
}

func TestAutoPairs(t *testing.T) {
	cases := []struct{ file, keys, want string }{
		{"a.py", `print("x")`, `print("x")`},
		{"a.go", `f(a[0], "s")`, `f(a[0], "s")`},
		{"a.py", `"""doc"""`, `"""doc"""`},
		{"a.py", `f"x"`, `f"x"`},
		{"a.go", "(\x7f", ""},
	}
	for _, c := range cases {
		b, v := NewBuffer(c.file, ""), NewVimState()
		press(b, v, append([]string{"i"}, runes(c.keys)...)...)
		if got := b.Content(); got != c.want {
			t.Errorf("typing %q: got %q, want %q", c.keys, got, c.want)
		}
	}
	b, v := NewBuffer("a.go", "word"), NewVimState()
	press(b, v, "i", "(")
	if got := b.Content(); got != "(word" {
		t.Errorf("bracket before a word must not auto-close: %q", got)
	}
}

func TestNewlineIndent(t *testing.T) {
	cases := []struct{ file, keys, want string }{
		{"a.go", "if x {\ry", "if x {\n\ty\n}"},
		{"a.py", "def f():\rx", "def f():\n    x"},
	}
	for _, c := range cases {
		b, v := NewBuffer(c.file, ""), NewVimState()
		press(b, v, append([]string{"i"}, runes(c.keys)...)...)
		if got := b.Content(); got != c.want {
			t.Errorf("typing %q: got %q, want %q", c.keys, got, c.want)
		}
	}
}

func TestCRLFRoundTrip(t *testing.T) {
	src := "x = 1\r\ny = 2\r\n"
	b, v := NewBuffer("a.py", src), NewVimState()
	press(b, v, append([]string{"A"}, runes(" #")...)...)
	if got, want := b.EncodeEOL(b.Content()), "x = 1 #\r\ny = 2\r\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	mixed := "a\r\nb\n"
	if m := NewBuffer("a", mixed); m.EncodeEOL(m.Content()) != mixed {
		t.Errorf("mixed line endings must survive untouched")
	}
}

func TestUndoBackToSavedIsClean(t *testing.T) {
	b, v := NewBuffer("a.txt", "abc"), NewVimState()
	press(b, v, "x")
	if !b.Dirty {
		t.Fatal("edit must mark the buffer dirty")
	}
	press(b, v, "u")
	if b.Dirty {
		t.Error("undoing back to the saved content must clear Dirty")
	}
	press(b, v, "U")
	b.MarkSaved()
	press(b, v, "u")
	if !b.Dirty {
		t.Error("undoing past a save must mark the buffer dirty")
	}
}

// TestVimRandomKeys checks that no key sequence panics, corrupts UTF-8, or leaves the cursor out of range.
func TestVimRandomKeys(t *testing.T) {
	keys := strings.Split("h j k l w b e W B E 0 $ ^ x X s S D C d c y p P J ~ u U . v V o O i a A I > < { } ( % G t T r m ' \" ; , 2 3 [ z д 日 😀", " ")
	keys = append(keys, "\x1b", "\x1b", "\x1b", "\r", "\x7f")
	n := 20000
	if testing.Short() {
		n = 2000
	}
	for seed := 0; seed < n; seed++ {
		r := rand.New(rand.NewSource(int64(seed)))
		b, v := NewBuffer("a.go", "hello(world) {\n\n\tпривіт \"світ\"\n}\n日本語 😀"), NewVimState()
		var log []string
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("seed %d: panic %v\nkeys: %q", seed, p, log)
				}
			}()
			for i := 0; i < 50; i++ {
				k := keys[r.Intn(len(keys))]
				log = append(log, k)
				press(b, v, k)
				if err := checkInvariants(b); err != nil {
					t.Fatalf("seed %d: %v\nkeys: %q", seed, err, log)
				}
			}
		}()
	}
}

func checkInvariants(b *Buffer) error {
	if !utf8.ValidString(b.Content()) {
		return fmt.Errorf("invalid UTF-8: %q", b.Content())
	}
	if len(b.Lines) == 0 {
		return fmt.Errorf("buffer has no lines")
	}
	c := b.Cursor
	if c.Line < 0 || c.Line >= len(b.Lines) || c.Col < 0 || c.Col > len(b.Lines[c.Line]) {
		return fmt.Errorf("cursor %+v out of range", c)
	}
	if ln := b.Lines[c.Line]; c.Col < len(ln) && !utf8.RuneStart(ln[c.Col]) {
		return fmt.Errorf("cursor %+v inside a rune of %q", c, ln)
	}
	return nil
}
