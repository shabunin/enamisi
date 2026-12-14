package editor

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// fuzzKeys are the keys a fuzzed byte stands for: motions, operators, counts, registers, text
// objects, visual modes, macros, undo, and text of one to four bytes a letter.
var fuzzKeys = []string{
	"\x1b", "\r", "\x7f", " ", "h", "j", "k", "l", "w", "W", "b", "B", "e", "E", "0", "^", "$", "G", "g", "gg", "{", "}",
	"%", "(", ")", "[", "]", "f", "F", "t", "T", ";", ",", "n", "N", "*", "#", "i", "a", "I", "A", "o", "O", "s", "S",
	"c", "C", "d", "D", "y", "Y", "p", "P", "x", "X", "r", "R", "J", "~", "u", "\x12", ".", "v", "V", "\x16", "o", ">",
	"<", "=", "q", "@", "\"", "'", "`", "m", "z", "Z", "1", "2", "3", "9", "\x01", "\x18", "\x04", "\x15", "\x0f",
	"\x09", "U", "K", "\"a", "\"_", "\"+", "iw", "aw", "i\"", "a(", "ip", "it", "ї", "日", "😀", "é", "\t", "-", "+",
	"\x1b[A", "\x1b[B", "\x1b[C", "\x1b[D", "\x1b[H", "\x1b[F", "\x1b[3~",
}

// typeKey gives a key to the editor as the IDE does: NORMAL and VISUAL keys to Vim, and in INSERT
// what is typed into the text, as press does, with a key that is not text taken as Esc. Two keys
// such as iw or "a are pressed one after the other.
func typeKey(b *Buffer, v *VimState, k string) {
	switch {
	case strings.HasPrefix(k, "\x1b[") && v.Mode == VimInsert:
		press(b, v, "\x1b")
	case strings.HasPrefix(k, "\x1b"):
		press(b, v, k)
	default:
		press(b, v, runes(k)...)
	}
}

// Whatever keys are pressed, the buffer stays a buffer: lines without line breaks, in UTF-8 if it
// was, the cursor on one of them at the start of a letter; and taking back every change gives the
// text it began with. A change that cannot be taken back is lost work.
func FuzzVimKeys(f *testing.F) {
	for _, seed := range []string{"dwjp", "qaxjq2@a", "vjd", "\x16jI-\x1b", "ciwX\x1bu", "3J", "ddpu\x12", "yyP.", "gUiw"} {
		f.Add("func main() {\n\tfmt.Println(\"привіт\", x)\n}\n\n// 日本 😀\n", []byte(seed))
	}
	f.Add("", []byte("ixx\x1bu"))
	f.Add("a\nb", []byte{0, 1, 2, 3, 200, 100, 50})
	f.Fuzz(func(t *testing.T, text string, keys []byte) {
		if len(keys) > 300 || len(text) > 2000 {
			return
		}
		valid := utf8.ValidString(text)
		b, v := NewBuffer("a.go", text), NewVimState()
		orig := b.Content()
		var typed []string
		for _, c := range keys {
			k := fuzzKeys[int(c)%len(fuzzKeys)]
			typed = append(typed, k)
			typeKey(b, v, k)
			if len(b.Lines) == 0 {
				t.Fatalf("no lines after %q", typed)
			}
			cur := b.Cursor
			if cur.Line < 0 || cur.Line >= len(b.Lines) || cur.Col < 0 || cur.Col > len(b.Lines[cur.Line]) {
				t.Fatalf("cursor %+v off the text after %q:\n%q", cur, typed, b.Content())
			}
			if ln := b.Lines[cur.Line]; valid && cur.Col < len(ln) && !utf8.RuneStart(ln[cur.Col]) {
				t.Fatalf("cursor %+v inside a letter of %q after %q", cur, ln, typed)
			}
			for i, ln := range b.Lines {
				if strings.Contains(ln, "\n") || valid && !utf8.ValidString(ln) {
					t.Fatalf("line %d is %q after %q", i, ln, typed)
				}
			}
		}
		typeKey(b, v, "\x1b")
		typeKey(b, v, "\x1b")
		for range maxUndo + 1 {
			if !b.Undo() {
				break
			}
		}
		if got := b.Content(); got != orig {
			t.Fatalf("after %q, taking back every change gives\n%q\nnot\n%q", typed, got, orig)
		}
	})
}
