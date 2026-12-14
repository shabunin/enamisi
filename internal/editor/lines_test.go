package editor

import (
	"fmt"
	"math/rand"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// sameEndsPlain is SameEnds line by line, as it was looked for before.
func sameEndsPlain(a, b []string) (head, tail int) {
	limit := min(len(a), len(b))
	for head < limit && a[head] == b[head] {
		head++
	}
	for tail < limit-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	return head, tail
}

// fresh is a text with the same lines, none of them the same string in memory.
func fresh(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.Clone(l + "")
	}
	return out
}

// Lines are compared many at once where they are the same strings, and as texts where they are
// not. The answer is that of comparing them one by one, whatever the two texts share: lines
// that were not touched, lines that were written again with the same text, both in turns.
func TestSameEndsIsThatOfComparingLineByLine(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	words := []string{"", "a", "b", "func main() {", "}", "\treturn nil"}
	for round := 0; round < 4000; round++ {
		a := make([]string, rng.Intn(3*sameChunk))
		for i := range a {
			a[i] = words[rng.Intn(len(words))]
		}
		b := slices.Clone(a)
		for edits := rng.Intn(4); edits > 0 && len(b) > 0; edits-- {
			at := rng.Intn(len(b))
			switch rng.Intn(5) {
			case 0:
				b[at] = fmt.Sprint("changed ", round)
			case 1:
				b = slices.Insert(b, at, "new")
			case 2:
				b = slices.Delete(b, at, at+1)
			case 3: // the same text in another string: no change
				b[at] = strings.Clone(b[at] + "")
			case 4: // a run of them, longer than what is compared at once
				end := min(len(b), at+rng.Intn(2*sameChunk))
				copy(b[at:end], fresh(b[at:end]))
			}
		}
		if rng.Intn(8) == 0 {
			b = fresh(b)
		}
		head, tail := SameEnds(a, b)
		if wantHead, wantTail := sameEndsPlain(a, b); head != wantHead || tail != wantTail {
			t.Fatalf("round %d: %d and %d lines are the same at the ends of %d and %d lines, want %d and %d",
				round, head, tail, len(a), len(b), wantHead, wantTail)
		}
		if same := SameLines(a, b); same != slices.Equal(a, b) {
			t.Fatalf("round %d: the same lines: %v", round, same)
		}
		// A copy that follows the text holds what the text holds, and the text is not written to.
		was, now := slices.Clone(a), slices.Clone(b)
		if got := Follow(was, b); !slices.Equal(got, now) || !slices.Equal(b, now) {
			t.Fatalf("round %d: the copy holds %q, want %q", round, got, now)
		}
	}
}

// A copy that follows a text is written where the text changed, and is not made again.
func TestFollowWritesOverItsCopy(t *testing.T) {
	text := strings.Split(strings.Repeat("a line\n", 1000), "\n")
	held := slices.Clone(text)
	text[500] = "changed"
	if got := Follow(held, text); &got[0] != &held[0] || got[500] != "changed" {
		t.Error("the copy was made again for a line that changed")
	}
	shorter := slices.Delete(slices.Clone(text), 10, 20)
	got := Follow(held, shorter)
	if &got[0] != &held[0] || !slices.Equal(got, shorter) {
		t.Error("the copy was made again for lines that were removed")
	}
	if rest := held[len(got):]; slices.ContainsFunc(rest, func(s string) bool { return s != "" }) {
		t.Error("the copy still holds the lines that it has no more")
	}
}

func BenchmarkUndoPoint(b *testing.B) {
	for _, lines := range []int{1000, 10000, 100000} {
		b.Run(fmt.Sprint(lines), func(b *testing.B) {
			buf := NewBuffer("big.txt", strings.Repeat("a line of a large file\n", lines))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				buf.Cursor = Pos{Line: lines / 2}
				buf.InsertNewline()
			}
		})
	}
}

// Undo and redo write the states they keep over lists of lines that are theirs, and take the
// one the buffer had when it goes back. Whatever is typed, taken back, done again and saved,
// each state is the text it was, and the buffer is unsaved when its text is not the saved one.
func TestUndoOfRealEditsAgainstFullCopies(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for round := 0; round < 150; round++ {
		var text []string
		for i := 0; i < 1+rng.Intn(40); i++ {
			text = append(text, fmt.Sprint("line ", rng.Intn(6)))
		}
		b := NewBuffer("a.txt", strings.Join(text, "\n"))
		saved := b.Content()
		var undo, redo []string // what a history of whole copies would hold
		place := func() {
			b.Anchor = nil
			b.Cursor.Line = rng.Intn(len(b.Lines))
			b.Cursor.Col = rng.Intn(len(b.Lines[b.Cursor.Line]) + 1)
		}
		check := func(step int, what string, want string) {
			t.Helper()
			if got := b.Content(); got != want {
				t.Fatalf("round %d step %d: %s gave %q, want %q", round, step, what, got, want)
			}
			if b.Dirty != (want != saved) {
				t.Fatalf("round %d step %d: after %s the buffer is unsaved: %v, want %v", round, step, what, b.Dirty, want != saved)
			}
		}
		for step := 0; step < 120; step++ {
			was, points := strings.Join(b.Lines, "\n"), len(b.UndoStack)
			switch k := rng.Intn(14); {
			case k < 8:
				place()
				switch k {
				case 0:
					b.InsertNewline()
				case 1:
					b.DuplicateLine()
				case 2:
					b.InsertText("one\ntwo\nthree")
				case 3:
					b.Cursor.Col = len(b.Lines[b.Cursor.Line])
					b.DeleteForward()
				case 4:
					b.Cursor.Col = 0
					b.Backspace()
				case 5: // some lines go
					anchor := Pos{Line: rng.Intn(len(b.Lines))}
					b.Anchor = &anchor
					b.PushUndo()
					b.DeleteSelection()
				case 6:
					b.PushUndo()
					b.Lines[b.Cursor.Line] += "!"
					b.Dirty = true
				case 7:
					b.MoveLine(1 - 2*rng.Intn(2))
				}
				b.BreakUndoGroup()
				switch len(b.UndoStack) - points {
				case 0:
				case 1:
					undo = append(undo, was)
				default:
					t.Fatalf("round %d step %d: edit %d made %d undo points", round, step, k, len(b.UndoStack)-points)
				}
				if strings.Join(b.Lines, "\n") != was || len(b.UndoStack) != points {
					redo = nil
				}
			case k == 8:
				b.MarkSaved()
				saved = b.Content()
			case k < 12:
				if len(undo) == 0 {
					continue
				}
				redo = append(redo, was)
				b.Undo()
				check(step, "undo", undo[len(undo)-1])
				undo = undo[:len(undo)-1]
			default:
				if len(redo) == 0 {
					continue
				}
				undo = append(undo, was)
				b.Redo()
				check(step, "redo", redo[len(redo)-1])
				redo = redo[:len(redo)-1]
			}
			if len(b.UndoStack) != len(undo) || len(b.RedoStack) != len(redo) {
				t.Fatalf("round %d step %d: %d to undo and %d to redo, want %d and %d",
					round, step, len(b.UndoStack), len(b.RedoStack), len(undo), len(redo))
			}
		}
		// All the way back, and all the way forth again.
		var forth []string
		for i := len(undo) - 1; i >= 0; i-- {
			forth = append(forth, b.Content())
			b.Undo()
			check(-1, "undo", undo[i])
		}
		for i := len(forth) - 1; i >= 0; i-- {
			b.Redo()
			check(-2, "redo", forth[i])
		}
	}
}

// Taking a change back and making another does not copy the file each time: the list of lines
// that one stack lets go is the one the other writes into.
func TestUndoAndRedoCopyNoFile(t *testing.T) {
	b := NewBuffer("big.txt", strings.Repeat("a line of a large file\n", 20000))
	texts, n := []string{"one text", "another", "a third"}, 0
	edit := func() {
		b.PushUndo()
		b.Lines[100], n = texts[n%len(texts)], n+1
	}
	for i := 0; i < 5; i++ {
		edit()
	}
	for what, keys := range map[string]func(){
		"an edit":                       edit,
		"an undo and an edit":           func() { b.Undo(); edit() },
		"two undos, a redo and an edit": func() { b.Undo(); b.Undo(); b.Redo(); edit() },
		"an undo and a redo":            func() { b.Undo(); b.Redo() },
	} {
		held := testing.Benchmark(func(tb *testing.B) {
			tb.ReportAllocs()
			for i := 0; i < tb.N; i++ {
				keys()
			}
		})
		// The list of the lines of this file is 320,000 bytes.
		if perOp := held.AllocedBytesPerOp(); perOp > 4096 {
			t.Errorf("%s in a file of %d lines allocate %d bytes", what, len(b.Lines), perOp)
		}
	}
}

// After a jump the line jumped to is shown with what follows it, not on the last row.
func TestJumpShowsWhatFollows(t *testing.T) {
	b := NewBuffer("a.txt", strings.Repeat("line\n", 99))
	for _, c := range []struct{ top, cursor, want int }{
		{0, 5, 0},    // in view: the view stays
		{0, 19, 0},   // on its last row
		{0, 20, 14},  // just below it: a third of the way down
		{40, 39, 33}, // just above it
		{0, 70, 64},
		{50, 0, 0},
		{0, 99, 80}, // the end of the file fills the view
		{0, 85, 79},
		{0, 95, 80},
	} {
		b.ScrollTop, b.Cursor = c.top, Pos{Line: c.cursor}
		if b.EnsureVisible(20); b.ScrollTop != c.want {
			t.Errorf("from %d, a jump to line %d shows from %d, want %d", c.top, c.cursor, b.ScrollTop, c.want)
		}
	}
}

// The text of a buffer can be taken to be joined elsewhere: taking it joins nothing, all who
// take it of the same lines share one text, and the buffer has it for its own once it is told
// that the text is there, unless it was changed meanwhile.
func TestTextJoinedLater(t *testing.T) {
	b := NewBuffer("a.txt", "one\ntwo\nthree")
	b.Lines[1] = "2" // as a key does: nothing has joined these lines
	later := b.Later()
	if b.ContentJoined() {
		t.Fatal("taking the text for later joined it")
	}
	if b.Later() != later {
		t.Error("the same lines were taken twice")
	}
	if got := later.Text(); got != "one\n2\nthree" {
		t.Fatalf("the text is %q", got)
	}
	if !b.Holds(later) || !b.ContentJoined() || b.Content() != "one\n2\nthree" {
		t.Fatalf("the buffer does not have the text that was joined for it: joined %v, %q", b.ContentJoined(), b.Content())
	}
	if again := b.Later(); again.Text() != later.Text() || &again.Lines()[0] != &b.LinesRead()[0] {
		t.Error("lines that are joined were copied again")
	}

	b.Lines[0] = "1"
	old := later
	later = b.Later()
	b.Lines = append(b.Lines, "four")
	if b.Holds(later) || b.Holds(old) || b.ContentJoined() {
		t.Fatal("a text of other lines was taken for that of the buffer")
	}
	if got := later.Text(); got != "1\n2\nthree" {
		t.Errorf("a text taken earlier changed with the buffer: %q", got)
	}
	if got := b.Content(); got != "1\n2\nthree\nfour" {
		t.Errorf("the buffer has %q", got)
	}
}

// A text taken for later after another copies only the lines between what the two share, and
// is the text of the buffer all the same, whatever was edited between them.
func TestTextTakenAfterAnother(t *testing.T) {
	var src []string
	for i := 0; i < 100000; i++ {
		src = append(src, "line "+strconv.Itoa(i))
	}
	b := NewBuffer("a.txt", strings.Join(src, "\n"))
	b.Content()
	edits := []func(){
		func() { b.Lines[50000] += "x" },
		func() { b.Lines = slices.Insert(b.Lines, 50001, "new", "lines") },
		func() { b.Lines = slices.Delete(b.Lines, 10, 13) },
		func() { b.Lines[0], b.Lines[len(b.Lines)-1] = "first", "last" },
		func() { b.Lines = append(b.Lines[:1:1], "only") },
		func() { b.Lines = []string{""} },
	}
	var before *Later
	for i, edit := range edits {
		edit()
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		later := b.Later()
		runtime.ReadMemStats(&m1)
		if got := m1.TotalAlloc - m0.TotalAlloc; i < 3 && got > 64<<10 {
			t.Errorf("edit %d: taking the text of %d lines allocated %d bytes", i, len(b.Lines), got)
		}
		want := slices.Clone(b.Lines)
		b.Lines = append(b.Lines, "typed on") // the buffer goes on, the text taken does not
		b.Lines = b.Lines[:len(b.Lines)-1]
		if i%2 == 1 {
			// As when the answer of the background comes back: the text is the buffer's now.
			if !slices.Equal(later.Lines(), want) || later.Text() != strings.Join(want, "\n") {
				t.Fatalf("edit %d: the text taken is not that of the buffer", i)
			}
			if !b.Holds(later) || b.Content() != strings.Join(want, "\n") {
				t.Fatalf("edit %d: the buffer does not hold its own text", i)
			}
		} else if before != nil && b.Holds(before) {
			t.Fatalf("edit %d: the buffer holds a text taken before the edit", i)
		}
		// A text that was never joined is what the next is taken after, all the same.
		before = later
	}
	if got := before.Text(); got != "" {
		t.Errorf("the last text is %q", got)
	}
}

// Whether a text is that of the buffer is told without joining its lines.
func TestTextIs(t *testing.T) {
	b := NewBuffer("a.txt", "one\ntwo\n")
	b.Lines[1] = "2"
	for text, want := range map[string]bool{
		"one\n2\n": true, "one\n2": false, "one\n2\n\n": false, "one\n2\nx": false, "one2\n": false,
		"one\ntwo\n": false, "": false, "one\n2 \n": false, "\none\n2\n": false,
	} {
		if got := b.TextIs(text); got != want {
			t.Errorf("TextIs(%q) = %v", text, got)
		}
	}
	if b.ContentJoined() {
		t.Fatal("the lines were joined to compare them")
	}
	if text := b.Content(); !b.TextIs(text) || b.TextIs(text+"\n") {
		t.Error("the text that was joined is not known for that of the buffer")
	}
	if e := NewBuffer("e.txt", ""); !e.TextIs("") || e.TextIs("\n") {
		t.Error("an empty buffer")
	}
}
