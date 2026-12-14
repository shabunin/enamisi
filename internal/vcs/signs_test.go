package vcs

import (
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The marks of changed lines that are worked out at each key, from the lines as the editor
// holds them, are those of the two texts compared whole.
func TestLineSignsOfLinesAreThoseOfTheText(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	words := []string{"", "a", "b", "c", "a\r", "\r", "x y", "}"}
	text := func(n int) []string {
		lines := make([]string, n)
		for i := range lines {
			lines[i] = words[rng.Intn(len(words))]
		}
		return lines
	}
	same := func(base string, lines []string) {
		t.Helper()
		live := strings.Join(lines, "\n")
		want := ComputeLineSigns(strings.ReplaceAll(base, "\r\n", "\n"), strings.ReplaceAll(live, "\r\n", "\n"))
		got := lineSigns(splitLinesPreserve(strings.ReplaceAll(base, "\r\n", "\n")), lines)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("base %q, text %q:\n got %v\nwant %v", base, live, got, want)
		}
	}
	for _, c := range [][2]string{{"", ""}, {"", "\n"}, {"a\n", "a"}, {"a", "a\n"}, {"a\nb\n", "a\n\nb\n"}, {"a\r\nb\r\n", "a\nb"},
		{"a\nb\nc\n", "a\nc\n"}, {"a\nb\nc\n", ""}, {"", "a\nb"}, {"a\nb", "b\na"}, {"a\n", "\r\n"}, {"a\n\n", "a\n\n\n"}} {
		same(c[0], strings.Split(c[1], "\n"))
	}
	for round := 0; round < 20000; round++ {
		base := text(rng.Intn(12))
		lines := slices.Clone(base)
		for edits := rng.Intn(4); edits > 0; edits-- {
			at := rng.Intn(len(lines) + 1)
			switch rng.Intn(3) {
			case 0:
				lines = slices.Insert(lines, at, text(1+rng.Intn(2))...)
			case 1:
				if at < len(lines) {
					lines = slices.Delete(lines, at, min(len(lines), at+1+rng.Intn(2)))
				}
			default:
				if at < len(lines) {
					lines[at] = words[rng.Intn(len(words))]
				}
			}
		}
		if len(lines) == 0 {
			lines = []string{""} // an editor has one line at least
		}
		baseText := strings.Join(base, "\n")
		if rng.Intn(2) == 0 {
			baseText += "\n"
		}
		same(baseText, lines)
	}
	// Far apart in a long text: only what is between the first and the last changed line is
	// compared, and the marks are on the lines of the whole text.
	long := make([]string, 30000)
	for i := range long {
		long[i] = fmt.Sprintf("line %d", i)
	}
	base := strings.Join(long, "\n") + "\n"
	edited := slices.Clone(long)
	edited[10] = "changed"
	edited = slices.Insert(edited, 20000, "new")
	edited = slices.Delete(edited, 29000, 29001)
	same(base, append(edited, ""))
	if got := lineSigns(splitLinesPreserve(base), append(edited, "")); got[11] != SignModified || got[20001] != SignAdded || len(got) != 3 {
		t.Errorf("in a long text: %v", got)
	}
}

// A comparison tells both texts, removes and adds as few lines as can be, and has the removed
// lines of a run before the added ones.
func TestLineDiffIsTheShortest(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	words := []string{"a", "b", "c", "d", "e"}
	text := func(n int) []string {
		lines := make([]string, n)
		for i := range lines {
			lines[i] = words[rng.Intn(len(words))]
		}
		return lines
	}
	// The longest run of lines that two texts share in order, the slow way.
	shared := func(a, b []string) int {
		dp := make([][]int, len(a)+1)
		for i := range dp {
			dp[i] = make([]int, len(b)+1)
		}
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				if a[i] == b[j] {
					dp[i][j] = 1 + dp[i+1][j+1]
				} else {
					dp[i][j] = max(dp[i+1][j], dp[i][j+1])
				}
			}
		}
		return dp[0][0]
	}
	for round := 0; round < 5000; round++ {
		a, b := text(rng.Intn(30)), text(rng.Intn(30))
		if round%2 == 0 { // or one made of the other, as an edited file is
			b = slices.Clone(a)
			for edits := rng.Intn(5); edits > 0 && len(b) > 0; edits-- {
				at := rng.Intn(len(b))
				if rng.Intn(2) == 0 {
					b = slices.Delete(b, at, at+1)
				} else {
					b = slices.Insert(b, at, words[rng.Intn(len(words))])
				}
			}
		}
		diff := ComputeLineDiff(strings.Join(a, "\n"), strings.Join(b, "\n"))
		var old, new []string
		same, last := 0, byte(' ')
		for _, d := range diff {
			switch d.Kind {
			case ' ':
				same++
				old, new = append(old, d.Text), append(new, d.Text)
				if d.OldLine != len(old) || d.NewLine != len(new) {
					t.Fatalf("%v -> %v: a line that stayed is numbered %d and %d, not %d and %d", a, b, d.OldLine, d.NewLine, len(old), len(new))
				}
			case '-':
				if old = append(old, d.Text); last == '+' || d.OldLine != len(old) {
					t.Fatalf("%v -> %v: a removed line after an added one, or with a wrong number: %v", a, b, diff)
				}
			case '+':
				if new = append(new, d.Text); d.NewLine != len(new) {
					t.Fatalf("%v -> %v: an added line with a wrong number: %v", a, b, diff)
				}
			}
			last = d.Kind
		}
		if !slices.Equal(old, a) || !slices.Equal(new, b) {
			t.Fatalf("%v -> %v: the comparison is of %v and %v", a, b, old, new)
		}
		if want := shared(a, b); same != want {
			t.Fatalf("%v -> %v: %d lines stay, and %d could", a, b, same, want)
		}
	}
}

// A line in the place of another is a changed line, not a new one, and a line that was only
// removed is marked on the line before.
func TestLineSignsTellChangedFromNew(t *testing.T) {
	for _, c := range []struct {
		base, text string
		want       map[int]GutterSign
	}{
		{"a\nb\nc\n", "a\nX\nc\n", map[int]GutterSign{2: SignModified}},
		{"a\nb\nc\nd\n", "a\nX\nY\nd\n", map[int]GutterSign{2: SignModified, 3: SignModified}},
		{"a\nb\nc\n", "a\nX\nY\nc\n", map[int]GutterSign{2: SignModified, 3: SignAdded}},
		{"a\nb\nc\nd\n", "a\nX\nd\n", map[int]GutterSign{2: SignModified}},
		{"a\nb\nc\n", "a\nc\n", map[int]GutterSign{1: SignDeleted}},
		{"a\nb\n", "a\nb\nc\n", map[int]GutterSign{3: SignAdded}},
		{"a\nb\n", "b\n", map[int]GutterSign{1: SignDeleted}},
		{"a\nb\n", "a\nb\n", map[int]GutterSign{}},
	} {
		if got := ComputeLineSigns(c.base, c.text); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q -> %q: %v, want %v", c.base, c.text, got, c.want)
		}
	}
	// More lines differ than are compared one by one: all between the first and the last count
	// as changed, as before.
	var a, b []string
	for i := 0; i < diffEdits; i++ {
		a, b = append(a, fmt.Sprintf("old %d", i)), append(b, fmt.Sprintf("new %d", i))
	}
	got := ComputeLineSigns("first\n"+strings.Join(a, "\n")+"\nlast\n", "first\n"+strings.Join(b, "\n")+"\nlast\n")
	if len(got) != diffEdits || got[2] != SignModified || got[diffEdits+1] != SignModified {
		t.Errorf("%d lines that all differ: %d marked, the first %v, the last %v", diffEdits, len(got), got[2], got[diffEdits+1])
	}
}
