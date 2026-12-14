package editor

import (
	"slices"
	"strings"
)

// Fold is a block of lines that is closed: its first line is shown, the lines after it up to
// End are not. Lines are counted from 0.
type Fold struct{ Start, End int }

// indent is how far a line is indented, and whether it has anything but blanks.
func indent(line string) (int, bool) {
	width := 0
	for _, r := range line {
		switch r {
		case ' ':
			width++
		case '\t':
			width += 4
		default:
			return width, true
		}
	}
	return 0, false
}

// blockFrom tells where the block that a line begins ends: the last line that is indented more
// than it, before one that is not. A line that nothing follows more indented begins no block.
func (b *Buffer) blockFrom(line int) (end int, ok bool) {
	if line < 0 || line >= len(b.Lines) {
		return 0, false
	}
	own, text := indent(b.Lines[line])
	if !text {
		return 0, false
	}
	end = line
	for i := line + 1; i < len(b.Lines); i++ {
		in, text := indent(b.Lines[i])
		if !text {
			continue
		}
		if in <= own {
			break
		}
		end = i
	}
	return end, end > line
}

// FoldRange is the block that a line begins, or else the innermost block that it is in.
func (b *Buffer) FoldRange(line int) (Fold, bool) {
	if end, ok := b.blockFrom(line); ok {
		return Fold{line, end}, true
	}
	if line < 0 || line >= len(b.Lines) {
		return Fold{}, false
	}
	own, text := indent(b.Lines[line])
	for i := line - 1; i >= 0; i-- {
		in, has := indent(b.Lines[i])
		if !has || text && in >= own {
			continue
		}
		if end, ok := b.blockFrom(i); ok && end >= line {
			return Fold{i, end}, true
		}
		if text {
			own = in // further out
		}
	}
	return Fold{}, false
}

// foldOver is the place among the folds of the one that hides a line or begins at it.
func (b *Buffer) foldOver(line int) (int, bool) {
	// The folds are in order and apart: the one that may hide the line is the last that begins
	// at it or before. Asked for each line on the screen at each key, a scan of all the folds
	// of a file closed with zM took 0.3 ms a key in 5000 of them.
	after, _ := slices.BinarySearchFunc(b.Folds, line+1, func(f Fold, at int) int { return f.Start - at })
	if i := after - 1; i >= 0 && line <= b.Folds[i].End {
		return i, true
	}
	return 0, false
}

// FoldRangeOver is the closed fold that hides a line or begins at it.
func (b *Buffer) FoldRangeOver(line int) (Fold, bool) {
	if i, ok := b.foldOver(line); ok {
		return b.Folds[i], true
	}
	return Fold{}, false
}

// Hidden tells whether a line is inside a closed fold, and so not shown.
func (b *Buffer) Hidden(line int) bool {
	i, ok := b.foldOver(line)
	return ok && b.Folds[i].Start != line
}

// FoldAt is the closed fold that begins at a line.
func (b *Buffer) FoldAt(line int) (Fold, bool) {
	if i, ok := b.foldOver(line); ok && b.Folds[i].Start == line {
		return b.Folds[i], true
	}
	return Fold{}, false
}

// CloseFold closes the block that a line begins or is in. The folds inside it are part of it now.
func (b *Buffer) CloseFold(line int) (Fold, bool) {
	if i, ok := b.foldOver(line); ok { // of a closed one, the block around it
		cur := b.Folds[i]
		for at := cur.Start - 1; at >= 0; {
			if out, ok := b.FoldRange(at); ok {
				if out.End >= cur.End && out.Start < cur.Start {
					return b.close(out), true
				}
				if out.Start < at {
					at = out.Start - 1
					continue
				}
			}
			at--
		}
		return cur, false
	}
	f, ok := b.FoldRange(line)
	if !ok {
		return Fold{}, false
	}
	return b.close(f), true
}

func (b *Buffer) close(f Fold) Fold {
	// The folds inside it are part of it now. One that it runs into was made of the blocks of
	// the text before an edit, which are not those of now: it is opened.
	b.Folds = slices.DeleteFunc(b.Folds, func(in Fold) bool { return in.Start <= f.End && in.End >= f.Start })
	b.Folds = append(b.Folds, f)
	slices.SortFunc(b.Folds, func(x, y Fold) int { return x.Start - y.Start })
	b.foldLines = slices.Clone(b.Lines)
	if b.Cursor.Line > f.Start && b.Cursor.Line <= f.End {
		b.Cursor = Pos{Line: f.Start, Col: b.FirstNonBlank(f.Start)}
	}
	return f
}

// OpenFold opens the fold that hides a line or begins at it.
func (b *Buffer) OpenFold(line int) bool {
	i, ok := b.foldOver(line)
	if ok {
		b.Folds = slices.Delete(b.Folds, i, i+1)
	}
	return ok
}

// OpenAllFolds opens every fold.
func (b *Buffer) OpenAllFolds() { b.Folds = nil }

// CloseAllFolds closes every block that is not inside another, and tells how many.
func (b *Buffer) CloseAllFolds() int {
	b.Folds = nil
	for line := 0; line < len(b.Lines); line++ {
		if end, ok := b.blockFrom(line); ok {
			b.Folds = append(b.Folds, Fold{line, end})
			line = end
		}
	}
	b.foldLines = slices.Clone(b.Lines)
	if i, ok := b.foldOver(b.Cursor.Line); ok && b.Folds[i].Start != b.Cursor.Line {
		b.Cursor = Pos{Line: b.Folds[i].Start, Col: b.FirstNonBlank(b.Folds[i].Start)}
	}
	return len(b.Folds)
}

// shown is the line that is shown for a line: itself, or the first line of the fold that hides it.
func (b *Buffer) shown(line int) int {
	if i, ok := b.foldOver(line); ok {
		return b.Folds[i].Start
	}
	return line
}

// NextVisible is the line that is shown delta lines below a line, or above it if delta is less
// than 0: a closed fold counts as the one line that is shown of it.
func (b *Buffer) NextVisible(line, delta int) int {
	line = b.shown(min(max(line, 0), max(len(b.Lines)-1, 0)))
	for ; delta > 0; delta-- {
		next := line + 1
		if f, ok := b.FoldAt(line); ok {
			next = f.End + 1
		}
		if next >= len(b.Lines) {
			break
		}
		line = next
	}
	for ; delta < 0 && line > 0; delta++ {
		line = b.shown(line - 1)
	}
	return line
}

// VisibleLines lists up to n lines that are shown, from a line on.
func (b *Buffer) VisibleLines(from, n int) []int {
	if len(b.Lines) == 0 || n <= 0 {
		return nil
	}
	lines := make([]int, 0, n)
	for line := b.NextVisible(from, 0); len(lines) < n; {
		lines = append(lines, line)
		next := b.NextVisible(line, 1)
		if next == line {
			break
		}
		line = next
	}
	return lines
}

// RowOf tells how many shown lines a line is below another: the row of the screen that it is on
// if that other is the first, and less than 0 if it is above it.
func (b *Buffer) RowOf(from, line int) int {
	if len(b.Folds) == 0 {
		return line - from
	}
	from, line = b.NextVisible(from, 0), b.shown(line)
	if line < from {
		return line - from
	}
	row := 0
	for at := from; at < line; row++ {
		next := b.NextVisible(at, 1)
		if next == at {
			break
		}
		at = next
	}
	return row
}

// KeepFolds moves the folds with their lines after an edit, opens those whose first or last line
// is gone, and opens the one that hides the cursor: what is edited or gone to is to be seen.
func (b *Buffer) KeepFolds() {
	if len(b.Folds) == 0 {
		b.foldLines = nil
		return
	}
	if b.foldLines != nil && !SameLines(b.foldLines, b.Lines) {
		kept := b.Folds[:0]
		moved := Moved(b.foldLines, b.Lines) // once: each fold looked through the whole file twice
		for _, f := range b.Folds {
			start, there := moved(f.Start)
			end, still := moved(f.End)
			if there && still && end > start && end < len(b.Lines) && end-start == f.End-f.Start {
				kept = append(kept, Fold{start, end})
			}
		}
		// Lines are followed by their text, which may put folds out of order or on each other:
		// in order again, a fold that runs into the one before it is opened.
		slices.SortFunc(kept, func(x, y Fold) int { return x.Start - y.Start })
		apart := kept[:0]
		for _, f := range kept {
			if n := len(apart); n == 0 || f.Start > apart[n-1].End {
				apart = append(apart, f)
			}
		}
		b.Folds = apart
		b.foldLines = Follow(b.foldLines, b.Lines)
	}
	if b.Hidden(b.Cursor.Line) {
		b.OpenFold(b.Cursor.Line)
	}
}

// MovedLine tells where a line is after an edit, and whether it is still there. Lines are counted
// from 0. What is the same at the start and at the end of the file did not change; of what is
// between, a line is where its text is now, if that is in one place, or else as far in as it was.
func MovedLine(i int, before, now []string) (int, bool) {
	return Moved(before, now)(i)
}

// Moved is MovedLine for many lines of one edit: what is the same at the start and at the end
// of the file is looked for once.
func Moved(before, now []string) func(i int) (int, bool) {
	head, tail := SameEnds(before, now)
	removed, added := len(before)-head-tail, len(now)-head-tail
	return func(i int) (int, bool) {
		switch {
		case i < head || i >= len(before):
			return i, i < len(now)
		case i >= head+removed:
			return i + added - removed, true
		case added == 0:
			return 0, false
		}
		text, at, places := strings.TrimSpace(before[i]), 0, 0
		for j := head; j < head+added && text != ""; j++ {
			if strings.TrimSpace(now[j]) == text {
				at, places = j, places+1
			}
		}
		if places == 1 {
			return at, true
		}
		return head + min(i-head, added-1), true
	}
}
