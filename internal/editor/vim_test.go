package editor

import (
	"fmt"
	"math/rand"
	"slices"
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
			v.FinishBlockInsert(b)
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

// A change and what is typed in its place are one change: one u takes both back, as in Vim.
func TestChangeIsOneUndoStep(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		keys       []string
	}{
		{"cc", "one two\nnext", []string{"c", "c"}},
		{"cw", "one two\nnext", []string{"c", "w"}},
		{"C", "one two\nnext", []string{"C"}},
		{"s", "one two\nnext", []string{"s"}},
		{"S", "one two\nnext", []string{"S"}},
		{`ci"`, `say "one two"`, []string{"f", `"`, "l", "c", "i", `"`}},
	} {
		b, v := NewBuffer("a.txt", tc.text), NewVimState()
		press(b, v, tc.keys...)
		if v.Mode != VimInsert {
			t.Errorf("%s: not inserting after it", tc.name)
			continue
		}
		press(b, v, "n", "e", "w", "\x1b")
		if b.Content() == tc.text {
			t.Errorf("%s changed nothing", tc.name)
		}
		press(b, v, "u")
		if got := b.Content(); got != tc.text {
			t.Errorf("%s: one u left %q, want %q", tc.name, got, tc.text)
		}
		press(b, v, "\x12") // Ctrl+R redoes, like U
		if got := b.Content(); got == tc.text || !strings.Contains(got, "new") {
			t.Errorf("%s: Ctrl+R did not redo: %q", tc.name, got)
		}
	}
}

// Undo keeps the states it can go back to as differences. Whatever is done, each u must give
// the very text that was there, and each U the one that was taken back.
func TestUndoHistoryAgainstFullCopies(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	words := []string{"alpha", "beta", "", "  gamma", "delta\tepsilon", "ζ", "end"}
	for round := 0; round < 60; round++ {
		var lines []string
		for i := 0; i < 1+rng.Intn(12); i++ {
			lines = append(lines, words[rng.Intn(len(words))])
		}
		b := NewBuffer("a.txt", strings.Join(lines, "\n"))
		var undo, redo []string // what a history of whole copies would hold
		change := func() {
			undo, redo = append(undo, b.Content()), nil
			b.PushUndo()
			switch at := rng.Intn(len(b.Lines)); rng.Intn(5) {
			case 0: // a line changes
				b.Lines[at] += words[rng.Intn(len(words))]
			case 1: // lines come in
				more := append([]string{}, b.Lines[:at]...)
				for i := 0; i <= rng.Intn(3); i++ {
					more = append(more, words[rng.Intn(len(words))])
				}
				b.Lines = append(more, b.Lines[at:]...)
			case 2: // a line goes, if it is not the last one
				if len(b.Lines) > 1 {
					b.Lines = append(b.Lines[:at:at], b.Lines[at+1:]...)
				}
			case 3: // the whole text is another one
				b.Lines = []string{words[rng.Intn(len(words))], "x", words[rng.Intn(len(words))]}
			case 4: // nothing changes after all
			}
			b.Dirty = true
			b.Clamp()
		}
		for step := 0; step < 200; step++ {
			switch k := rng.Intn(10); {
			case k < 5:
				change()
			case k < 8:
				if len(undo) == 0 {
					if b.Undo() {
						t.Fatalf("round %d step %d: undid with nothing to undo", round, step)
					}
					continue
				}
				redo = append(redo, b.Content())
				want := undo[len(undo)-1]
				undo = undo[:len(undo)-1]
				if !b.Undo() || b.Content() != want {
					t.Fatalf("round %d step %d: undo gave %q, want %q", round, step, b.Content(), want)
				}
			default:
				if len(redo) == 0 {
					if b.Redo() {
						t.Fatalf("round %d step %d: redid with nothing to redo", round, step)
					}
					continue
				}
				undo = append(undo, b.Content())
				want := redo[len(redo)-1]
				redo = redo[:len(redo)-1]
				if !b.Redo() || b.Content() != want {
					t.Fatalf("round %d step %d: redo gave %q, want %q", round, step, b.Content(), want)
				}
			}
			if len(b.UndoStack) != len(undo) || len(b.RedoStack) != len(redo) {
				t.Fatalf("round %d step %d: %d to undo and %d to redo, want %d and %d", round, step, len(b.UndoStack), len(b.RedoStack), len(undo), len(redo))
			}
		}
	}
}

// A long history of small changes to a large file holds the file once, not once for each change.
func TestUndoHistoryOfALargeFileIsSmall(t *testing.T) {
	b := NewBuffer("big.txt", strings.Repeat("a line of a large file\n", 20000))
	for i := 0; i < maxUndo+50; i++ {
		b.PushUndo()
		b.Lines[i%len(b.Lines)] += "!"
		b.Dirty = true
	}
	if len(b.UndoStack) != maxUndo {
		t.Fatalf("%d changes can be taken back, want %d", len(b.UndoStack), maxUndo)
	}
	held := 0
	for _, s := range b.UndoStack {
		held += len(s.lines) + len(s.mid)
	}
	if held > 2*len(b.Lines) {
		t.Errorf("the history holds %d lines for a file of %d", held, len(b.Lines))
	}
	for i := 0; i < maxUndo; i++ {
		if !b.Undo() {
			t.Fatalf("undo %d failed", i)
		}
	}
	if got := strings.Count(b.Content(), "!"); got != 50 {
		t.Errorf("after every undo %d changes are left, want the 50 oldest", got)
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

// Content is kept between two changes, and is never that of lines as they were: whichever way
// the lines change, in place or as a new slice, and in a copy of the buffer as well.
func TestContentFollowsTheLines(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	b := NewBuffer("a.txt", "one\ntwo\nthree\nfour")
	check := func(what string) {
		t.Helper()
		if got, want := b.Content(), strings.Join(b.Lines, "\n"); got != want {
			t.Fatalf("after %s: content %q, lines %q", what, got, want)
		}
	}
	check("opening")
	for i := 0; i < 2000; i++ {
		at := rng.Intn(len(b.Lines))
		switch rng.Intn(7) {
		case 0:
			b.Lines[at] += "x" // in place
			check("a line changed in place")
		case 1:
			b.Lines = append(b.Lines[:at:at], append([]string{"new"}, b.Lines[at:]...)...)
			check("a line put in")
		case 2:
			if len(b.Lines) > 1 {
				b.Lines = append(b.Lines[:at], b.Lines[at+1:]...) // the same array, shorter
				check("a line taken out")
			}
		case 3:
			b.Cursor = Pos{Line: at, Col: len(b.Lines[at])}
			b.InsertChar("é")
			check("a letter typed")
		case 4:
			b.Cursor = Pos{Line: at}
			b.InsertNewline()
			check("a line broken")
		case 5:
			if rng.Intn(2) == 0 {
				b.Undo()
			} else {
				b.Redo()
			}
			check("undo or redo")
		case 6:
			other := *b // a copy that goes its own way
			other.Lines = slices.Clone(b.Lines)
			other.Lines[at] = "elsewhere"
			if got, want := other.Content(), strings.Join(other.Lines, "\n"); got != want {
				t.Fatalf("a copy: content %q, lines %q", got, want)
			}
			check("a copy changed")
		}
		if a, c := b.Content(), b.Content(); a != c {
			t.Fatal("asked twice, two answers")
		}
	}
}

func TestQuoteTextObjectsDotRepeatAndFindAll(t *testing.T) {
	// Quote text object on closing quote selects that string; between strings selects the next string, not code between them.
	b := NewBuffer("a.go", `"foo" + "bar"`)
	v := NewVimState()
	b.Cursor = Pos{Line: 0, Col: 4} // closing quote of "foo"
	press(b, v, "d", "i", `"`)
	if got := b.Content(); got != `"" + "bar"` {
		t.Fatalf("di\" on closing quote: got %q", got)
	}
	b = NewBuffer("a.go", `"foo" + "bar"`)
	v = NewVimState()
	b.Cursor = Pos{Line: 0, Col: 6} // '+' between the two strings
	press(b, v, "d", "i", `"`)
	if got := b.Content(); got != `"foo" + ""` {
		t.Fatalf("di\" between strings: got %q", got)
	}
	// vi" on empty "" must not select or delete the delimiters.
	b = NewBuffer("a.go", `""`)
	v = NewVimState()
	b.Cursor = Pos{Line: 0, Col: 0}
	press(b, v, "v", "i", `"`, "d")
	if got := b.Content(); got != `""` && got != `"` {
		t.Fatalf("vi\"d on empty quotes: got %q", got)
	}
	b = NewBuffer("a.go", `""`)
	v = NewVimState()
	b.Cursor = Pos{Line: 0, Col: 0}
	press(b, v, "v", "i", `"`)
	if b.Anchor != nil && b.Cursor == (Pos{0, 0}) && *b.Anchor == (Pos{0, 1}) {
		t.Fatal("vi\" on empty quotes selected both quotes")
	}

	// Visual-Block insert must not corrupt a prior Normal-mode dot-repeat edit.
	b = NewBuffer("a.go", "aaa bbb\nccc ddd\neee fff")
	v = NewVimState()
	press(b, v, "c", "w", "Z", "\x1b") // LastEditSeq = cw + "Z"
	press(b, v, "j", "\x16", "j", "I", "X", "\x1b")
	press(b, v, "w", ".") // should replay cw -> "Z", not "X"
	if !strings.Contains(b.Lines[1], "Z") || strings.Contains(b.Lines[1], "Xccc X") {
		t.Fatalf("dot repeat corrupted after Visual-Block insert: %q", b.Content())
	}

	// Nested comment uncommenting removes only one level.
	b = NewBuffer("a.go", "// // inner")
	b.ToggleCommentWith("//")
	if got := b.Content(); got != "// inner" {
		t.Fatalf("ToggleCommentWith nested: got %q, want %q", got, "// inner")
	}

	// FindAll with UTF-8 case-folding length change (İ U+0130 -> i\u0307) must not clobber query across lines.
	b = NewBuffer("a.txt", "a\ni\u0307\n\u0130")
	ms := b.FindAll("\u0130")
	if len(ms) != 1 || ms[0].Line != 2 || ms[0].Col != 0 || ms[0].Length != len("\u0130") {
		t.Fatalf("FindAll(İ) = %+v, want single exact match on line 2", ms)
	}
}

// A count is kept to 5000, also when two are multiplied or one has too many digits for an int.
func TestHugeCountsAreKept(t *testing.T) {
	for _, c := range []struct{ count, opCount string }{
		{"9999999999999999999", "2"}, {"2", "9999999999999999999"}, {"99999999999999999999999", ""}, {"5000", "5000"},
	} {
		v := NewVimState()
		v.CountStr, v.OpCountStr = c.count, c.opCount
		if n := v.EffectiveCount(); n != 5000 {
			t.Errorf("counts %q and %q make %d", c.count, c.opCount, n)
		}
	}
	b := NewBuffer("a.txt", "one\ntwo")
	press(b, NewVimState(), runes("2d9999999999999999999$")...)
	if b.Content() != "" {
		t.Errorf("2d and a huge count of $ left %q", b.Content())
	}
}
