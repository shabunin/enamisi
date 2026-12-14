package editor

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

const foldSource = "package main\n\nfunc a() {\n\tx := 1\n\tif x > 0 {\n\t\tx++\n\t}\n}\n\nfunc b() {\n\ty := 2\n\t_ = y\n}"

func TestFolds(t *testing.T) {
	b := &Buffer{Lines: strings.Split(foldSource, "\n")}
	// 0 package · 2 func a · 3 x := 1 · 4 if · 5 x++ · 6 } · 7 } · 9 func b · 10 y := 2 · 11 _ = y · 12 }
	for line, want := range map[int]string{2: "{2 6}", 4: "{4 5}", 5: "{4 5}", 3: "{2 6}", 6: "{2 6}", 10: "{9 11}", 0: "", 7: "", 1: ""} {
		got := ""
		if f, ok := b.FoldRange(line); ok {
			got = fmt.Sprint(f)
		}
		if got != want {
			t.Errorf("the block of line %d is %q, want %q", line, got, want)
		}
	}

	// The inner block closes, then the one around it, which takes it in.
	b.Cursor.Line = 5
	if f, ok := b.CloseFold(5); !ok || f != (Fold{4, 5}) || b.Cursor.Line != 4 {
		t.Fatalf("closed %v (%v), the cursor on line %d", f, ok, b.Cursor.Line)
	}
	if got := fmt.Sprint(b.VisibleLines(0, 20)); got != "[0 1 2 3 4 6 7 8 9 10 11 12]" {
		t.Errorf("shown: %s", got)
	}
	if f, ok := b.CloseFold(4); !ok || f != (Fold{2, 6}) || len(b.Folds) != 1 || b.Cursor.Line != 2 {
		t.Fatalf("closed %v (%v), folds %v, the cursor on line %d", f, ok, b.Folds, b.Cursor.Line)
	}
	b.CloseFold(10)
	if got := fmt.Sprint(b.VisibleLines(0, 20)); got != "[0 1 2 7 8 9 12]" {
		t.Errorf("shown: %s", got)
	}
	if got := fmt.Sprint(b.VisibleLines(5, 3)); got != "[2 7 8]" { // from inside a fold: from its first line
		t.Errorf("shown from a hidden line: %s", got)
	}
	for _, c := range [][3]int{{2, 1, 7}, {2, 3, 9}, {9, 1, 12}, {12, 1, 12}, {7, -1, 2}, {12, -2, 8}, {0, -1, 0}, {4, 0, 2}} {
		if got := b.NextVisible(c[0], c[1]); got != c[2] {
			t.Errorf("%d lines from %d is %d, want %d", c[1], c[0], got, c[2])
		}
	}
	for _, c := range [][3]int{{0, 7, 3}, {0, 12, 6}, {2, 9, 3}, {7, 2, -5}, {0, 5, 2}} {
		if got := b.RowOf(c[0], c[1]); got != c[2] {
			t.Errorf("line %d is on row %d from %d, want %d", c[1], got, c[0], c[2])
		}
	}
	if !b.Hidden(5) || b.Hidden(2) || b.Hidden(7) {
		t.Error("which lines are hidden")
	}

	// A line added above moves the folds down with their lines.
	b.Lines = append([]string{"// a comment"}, b.Lines...)
	b.Cursor.Line = 0
	b.KeepFolds()
	if got := fmt.Sprint(b.Folds); got != "[{3 7} {10 12}]" {
		t.Errorf("after a line was added above: %s", got)
	}
	// An edit inside a fold opens it: its lines are no longer what was closed.
	b.Lines = append(b.Lines[:5:5], b.Lines[6:]...)
	b.KeepFolds()
	if got := fmt.Sprint(b.Folds); got != "[{9 11}]" {
		t.Errorf("after a line was removed inside: %s", got)
	}
	// A fold that hides the cursor opens.
	b.Cursor.Line = 10
	b.KeepFolds()
	if len(b.Folds) != 0 {
		t.Errorf("the cursor is hidden by %v", b.Folds)
	}

	if n := b.CloseAllFolds(); n != 2 || fmt.Sprint(b.Folds) != "[{3 6} {9 11}]" {
		t.Errorf("all closed: %d, %v", n, b.Folds)
	}
	b.OpenAllFolds()
	if len(b.Folds) != 0 || b.OpenFold(3) {
		t.Error("all opened")
	}
}

func TestCloseFoldEnclosingSiblingAndEnsureVisibleWithMargin(t *testing.T) {
	// CloseFold on a closed sibling block must walk past an earlier sibling to close outer.
	src := "def outer():\n    if a:\n        x()\n    if b:\n        y()\n"
	b := NewBuffer("a.py", src)
	if f, ok := b.CloseFold(3); !ok || f != (Fold{3, 4}) {
		t.Fatalf("first CloseFold(3) = %v %v, want {3 4}", f, ok)
	}
	if f, ok := b.CloseFold(3); !ok || f != (Fold{0, 4}) {
		t.Fatalf("second CloseFold(3) = %v %v, want enclosing {0 4}", f, ok)
	}

	// EnsureVisibleWithMargin must use visible rows across closed folds instead of jumping.
	var sb strings.Builder
	for i := range 200 {
		if i >= 6 && i <= 100 {
			sb.WriteString("    body\n")
		} else {
			sb.WriteString("top\n")
		}
	}
	b = NewBuffer("a.py", sb.String())
	if _, ok := b.CloseFold(5); !ok {
		t.Fatal("failed to close fold at line 5")
	}
	b.ScrollTop = 0
	b.Cursor = Pos{Line: 101, Col: 0} // screen row 6 (below fold 5..100)
	b.EnsureVisibleWithMargin(20, 3)
	if b.ScrollTop != 0 {
		t.Fatalf("EnsureVisibleWithMargin jumped across closed fold: ScrollTop=%d, want 0", b.ScrollTop)
	}
}

// Through closes, opens and edits the folds stay in order and apart, so that the fold over a
// line, looked for by halves, is the one a look through all of them finds.
func TestFoldsStayInOrderThroughEdits(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	var sb strings.Builder
	for i := range 60 {
		fmt.Fprintf(&sb, "def f%d():\n    if a:\n        x()\n    y()\n", i%7)
	}
	b := NewBuffer("a.py", sb.String())
	for step := range 3000 {
		line := r.Intn(len(b.Lines))
		op := r.Intn(6)
		before := slices.Clone(b.Folds)
		switch op {
		case 0, 1:
			b.CloseFold(line)
		case 2:
			b.OpenFold(line)
		case 3:
			b.CloseAllFolds()
		case 4: // lines of the same text, cut out or put in elsewhere
			if r.Intn(2) == 0 && len(b.Lines) > 20 {
				b.Lines = slices.Delete(b.Lines, line, line+1)
			} else {
				b.Lines = slices.Insert(b.Lines, line, b.Lines[r.Intn(len(b.Lines))])
			}
			b.Cursor = Pos{Line: min(b.Cursor.Line, len(b.Lines)-1)}
			b.KeepFolds()
		case 5:
			b.KeepFolds()
		}
		for i := 1; i < len(b.Folds); i++ {
			if b.Folds[i].Start <= b.Folds[i-1].End {
				t.Fatalf("step %d op %d line %d: folds %v and %v are out of order or overlap (before %v)", step, op, line, b.Folds[i-1], b.Folds[i], before)
			}
		}
		for l := range b.Lines {
			want, wantOK := -1, false
			for i, f := range b.Folds {
				if l >= f.Start && l <= f.End {
					want, wantOK = i, true
					break
				}
			}
			if got, ok := b.foldOver(l); ok != wantOK || ok && got != want {
				t.Fatalf("step %d: foldOver(%d) = %d %v, want %d %v (folds %v)", step, l, got, ok, want, wantOK, b.Folds)
			}
		}
	}
}
