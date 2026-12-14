package editor

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Pos is a 0-indexed (Line, Col) position inside a Buffer.
type Pos struct {
	Line int
	Col  int
}

// maxUndo is how many changes of a buffer can be taken back.
const maxUndo = 2000

// Snapshot is a state of a buffer that Undo or Redo can go back to. Only the newest of a stack
// holds all its lines; an older one holds what it differs in from the one that follows it, which
// is a line or two for most changes: a long history then costs little, in a large file too.
type Snapshot struct {
	Cursor Pos
	lines  []string // all the lines; nil in one that is kept as a difference
	// As a difference from the lines of the next snapshot: the first prefix and the last suffix
	// of those, with mid between them.
	prefix, suffix int
	mid            []string
	packed         bool
}

// unpack makes s whole again from next, the lines it was packed against. They are written into
// a list of lines that nothing holds any more, if there is one that is long enough.
func (s *Snapshot) unpack(next, into []string) {
	if !s.packed {
		return
	}
	lines := append(into[:0], next[:s.prefix]...)
	lines = append(lines, s.mid...)
	lines = append(lines, next[len(next)-s.suffix:]...)
	if len(into) > len(lines) && &into[0] == &lines[0] {
		clear(into[len(lines):]) // the strings there are let go
	}
	s.lines, s.mid, s.packed = lines, nil, false
}

// pushSnapshot puts the state of the buffer on a stack, as its newest.
//
// The lines of the newest are a copy that only the stack holds. For the next one that copy is
// not made again: the lines that changed are taken out of it for the one it was, which is kept
// as a difference, and what the lines are now is written over them. So a change costs what it
// changed and a look for where, not a copy of the file: an undo point in a text of 100,000
// lines took 0.6 ms and 1.6 MB, at each Enter and each command, and takes 0.06 ms.
//
// The first of a stack has no copy to write over, and takes the list of lines that the buffer
// has to spare, if it has one.
func (b *Buffer) pushSnapshot(stack []Snapshot) []Snapshot {
	top := Snapshot{Cursor: b.Cursor}
	if n := len(stack); n > 0 {
		last := &stack[n-1]
		head, tail := SameEnds(last.lines, b.Lines)
		mid := slices.Clone(last.lines[head : len(last.lines)-tail]) // a copy: the rest is written over
		top.lines = follow(last.lines, b.Lines, head, tail)
		last.prefix, last.suffix, last.mid = head, tail, mid
		last.lines, last.packed = nil, true
	} else {
		spare := b.spare
		b.spare = nil
		top.lines = append(spare[:0], b.Lines...)
		if len(spare) > len(top.lines) && &spare[0] == &top.lines[0] {
			clear(spare[len(top.lines):])
		}
	}
	stack = append(stack, top)
	if over := len(stack) - maxUndo; over > 0 {
		// The oldest go: each is told by the one after it, so none of the others needs them.
		n := copy(stack, stack[over:])
		clear(stack[n:])
		stack = stack[:n]
	}
	return stack
}

// goBack makes the buffer the newest state of one stack, and puts what it was on the other.
func (b *Buffer) goBack(from, to *[]Snapshot) bool {
	b.coalescingInsert = false
	if len(*from) == 0 {
		return false
	}
	*to = b.pushSnapshot(*to)
	stack := *from
	top := stack[len(stack)-1]
	stack[len(stack)-1] = Snapshot{}
	stack = stack[:len(stack)-1]
	// The lines the buffer had are on the other stack now, as a copy: the list they were in is
	// nobody's, and the state before this one is made whole in it, or it is kept to spare.
	old := b.Lines
	b.restore(top)
	if n := len(stack); n > 0 {
		stack[n-1].unpack(top.lines, old)
	} else {
		b.spare = old
	}
	*from = stack
	return true
}

// VimMode represents the active modal state when VimEnabled is true.
type VimMode string

const (
	VimNormal      VimMode = "NORMAL"
	VimInsert      VimMode = "INSERT"
	VimVisual      VimMode = "VISUAL"
	VimVisualLine  VimMode = "V-LINE"
	VimVisualBlock VimMode = "V-BLOCK"
	VimDebug       VimMode = "DEBUG"
	VimWindow      VimMode = "WINDOW"
)

// FindMatch marks an in-file search match.
type FindMatch struct {
	Line   int
	Col    int
	Length int
}

// Buffer holds a single open file's text, cursor, selection, undo/redo stacks, and scroll offset.
type Buffer struct {
	FilePath         string
	Lines            []string
	Cursor           Pos
	Anchor           *Pos // nil when no selection is active
	ScrollTop        int
	ScrollLeft       int
	Dirty            bool
	EOL              string // line ending used on disk: "\n" or "\r\n" (Lines never contain the "\r")
	UndoStack        []Snapshot
	RedoStack        []Snapshot
	LoadErr          string   // why the file could not be loaded for editing; such buffers are never saved
	Folds            []Fold   // the blocks that are closed, in order and apart from each other
	foldLines        []string // the lines as they were when the folds were last put right
	coalescingInsert bool
	saved            string   // content as of the last load or save, used to recompute Dirty on undo
	savedLines       []string // the lines of saved, once they were asked for; never written to
	spare            []string // a list of lines that nothing holds any more, to be written over
	joined           string   // Content, as it was last asked for
	joinedOf         []string // the lines joined holds
	later            *Later   // a text that was asked for and is joined elsewhere
}

// NewBuffer initializes an editor buffer from source text.
func NewBuffer(filePath, content string) *Buffer {
	eol := DetectEOL(content)
	if eol == "\r\n" {
		content = strings.ReplaceAll(content, "\r\n", "\n")
	}
	return &Buffer{
		FilePath: filePath,
		Lines:    strings.Split(content, "\n"),
		EOL:      eol,
		saved:    content,
	}
}

// DetectEOL returns "\r\n" when every line break in content is CRLF, and "\n" otherwise.
// Files with mixed endings are left byte-for-byte alone.
func DetectEOL(content string) string {
	if n := strings.Count(content, "\n"); n > 0 && strings.Count(content, "\r\n") == n {
		return "\r\n"
	}
	return "\n"
}

// EncodeEOL converts "\n"-separated text to the buffer's on-disk line ending.
func (b *Buffer) EncodeEOL(content string) string {
	if b.EOL == "\r\n" {
		return strings.ReplaceAll(content, "\n", "\r\n")
	}
	return content
}

// DecodeEOL converts raw on-disk text to the "\n"-separated form held in Lines.
func (b *Buffer) DecodeEOL(raw string) string {
	if b.EOL == "\r\n" || DetectEOL(raw) == "\r\n" {
		return strings.ReplaceAll(raw, "\r\n", "\n")
	}
	return raw
}

// MarkSaved records the current content as the on-disk state and clears Dirty.
func (b *Buffer) MarkSaved() {
	b.saved = b.Content()
	b.savedLines = b.joinedOf // the lines Content joined, which are those of now
	b.Dirty = false
}

// asSaved reports whether the buffer holds what was last loaded or saved. The lines are compared,
// not the text: after an undo the whole file was joined to tell, 2 MB of a file of 100,000 lines.
func (b *Buffer) asSaved() bool {
	if b.savedLines == nil {
		b.savedLines = strings.Split(b.saved, "\n")
	}
	return SameLines(b.Lines, b.savedLines)
}

// SavedContent returns the content as of the last load or save.
func (b *Buffer) SavedContent() string { return b.saved }

// Reload replaces the buffer with fresh on-disk text (as one undoable step) and marks it clean.
func (b *Buffer) Reload(raw string) {
	next := b.DecodeEOL(raw)
	b.EOL = DetectEOL(raw)
	b.ReplaceAll(next)
	b.MarkSaved()
}

// Content joins buffer lines into a single string. Asked again of lines that did not change,
// it answers with the same string: a key asks many times, and a large file is slow to join.
// Whether they changed is told by comparing them, which for a line that was not touched is a
// comparison of two addresses.
func (b *Buffer) Content() string {
	if b.ContentJoined() {
		return b.joined
	}
	b.joined = strings.Join(b.Lines, "\n")
	b.joinedOf = slices.Clone(b.Lines) // not the old one written over: a copy of the buffer may hold it
	return b.joined
}

// Later is the text of a buffer as it was at one moment. Its lines are put together and joined
// where they are first asked for, which may be on any goroutine.
type Later struct {
	// The lines are those of an earlier text, but for the ones between its first head and its
	// last tail lines. A text that is not taken after another has only lines between.
	was        []string
	head, tail int
	between    []string

	lines func() []string
	text  func() string
}

// Text returns the text, joined once.
func (l *Later) Text() string { return l.text() }

// Lines returns the lines of the text. They are never written to.
func (l *Later) Lines() []string { return l.lines() }

// has tells whether the text has these lines, without putting its own together.
func (l *Later) has(lines []string) bool {
	n := l.head + len(l.between) + l.tail
	return len(lines) == n && SameLines(lines[:l.head], l.was[:l.head]) &&
		SameLines(lines[l.head:n-l.tail], l.between) && SameLines(lines[n-l.tail:], l.was[len(l.was)-l.tail:])
}

// Later returns the text of the buffer as it is now, to be joined later. Lines that Content
// has joined cost nothing. Of others only what changed is copied here: joining a file of
// 100,000 lines took 3 to 4.6 ms between two keys, each time that typing paused. Asked again
// of lines that did not change, it answers with the same text, which is joined once for all
// who asked.
//
// The lines are not copied whole either. A copy of 100,000 of them is 1.6 MB of memory that
// holds pointers: asked for while the garbage collector is at work, which it often is after a
// pause, that memory took 3 to 5 ms and once 12 ms. The text that was joined last has nearly
// all of the lines, the very same strings, so only the lines between what the two share are
// copied, and the rest is put together from both where the text is joined.
func (b *Buffer) Later() *Later {
	if b.ContentJoined() {
		lines, text := b.joinedOf, b.joined
		return &Later{between: lines, lines: func() []string { return lines }, text: func() string { return text }}
	}
	if b.later != nil && b.later.has(b.Lines) {
		return b.later
	}
	l := &Later{was: b.joinedOf} // nil if nothing was joined yet: all lines are copied then
	l.head, l.tail = SameEnds(l.was, b.Lines)
	l.between = slices.Clone(b.Lines[l.head : len(b.Lines)-l.tail])
	l.lines = sync.OnceValue(func() []string {
		if l.head+l.tail == 0 {
			return l.between
		}
		lines := append(make([]string, 0, l.head+len(l.between)+l.tail), l.was[:l.head]...)
		return append(append(lines, l.between...), l.was[len(l.was)-l.tail:]...)
	})
	l.text = sync.OnceValue(func() string { return strings.Join(l.lines(), "\n") })
	b.later = l
	return l
}

// Holds tells whether the buffer still has the lines of a text taken earlier. If it has, and
// that text was joined meanwhile, Content answers with it from now on and joins nothing.
func (b *Buffer) Holds(l *Later) bool {
	if !l.has(b.Lines) {
		return false
	}
	if !b.ContentJoined() {
		b.joined, b.joinedOf = l.Text(), l.lines()
	}
	b.later = nil
	return true
}

// TextIs tells whether text is the text of the buffer, and joins nothing to tell. An answer
// that comes from the background is of the text it was asked about: to see that the buffer
// has another by now, its 100,000 lines were joined between two keys, for up to 4 ms.
func (b *Buffer) TextIs(text string) bool {
	if b.ContentJoined() {
		return b.joined == text
	}
	for i, line := range b.Lines {
		if i > 0 {
			if text == "" || text[0] != '\n' {
				return false
			}
			text = text[1:]
		}
		if !strings.HasPrefix(text, line) {
			return false
		}
		text = text[len(line):]
	}
	return text == ""
}

// TextLater returns what gives the text of the buffer as it is now, to be called on any
// goroutine, any number of times.
func (b *Buffer) TextLater() func() string { return b.Later().Text }

// ContentJoined tells whether Content would answer with a text that it has already: whether
// anything has asked for the text of the lines as they are now.
func (b *Buffer) ContentJoined() bool {
	return b.joinedOf != nil && SameLines(b.Lines, b.joinedOf)
}

// LinesRead returns the lines as they are now in a slice that is never written to again, if
// Content has joined them as they are now, and nil if not. It costs nothing: it is the copy
// that Content keeps to tell whether the lines changed.
func (b *Buffer) LinesRead() []string {
	if b.ContentJoined() {
		return b.joinedOf
	}
	return nil
}

// Clamp keeps cursor inside valid buffer bounds and aligned to a UTF-8 rune boundary.
func (b *Buffer) Clamp() {
	if len(b.Lines) == 0 {
		b.Lines = []string{""}
	}
	if b.Cursor.Line < 0 {
		b.Cursor.Line = 0
	}
	if b.Cursor.Line >= len(b.Lines) {
		b.Cursor.Line = len(b.Lines) - 1
	}
	line := b.Lines[b.Cursor.Line]
	lineLen := len(line)
	if b.Cursor.Col < 0 {
		b.Cursor.Col = 0
	}
	if b.Cursor.Col > lineLen {
		b.Cursor.Col = lineLen
	}
	for b.Cursor.Col > 0 && b.Cursor.Col < lineLen && !utf8.RuneStart(line[b.Cursor.Col]) {
		b.Cursor.Col--
	}
}

// StepColLeft steps col backward by count UTF-8 runes on line.
func StepColLeft(line string, col, count int) int {
	if col > len(line) {
		col = len(line)
	}
	for i := 0; i < count && col > 0; i++ {
		_, sz := utf8.DecodeLastRuneInString(line[:col])
		if sz <= 0 {
			sz = 1
		}
		col -= sz
	}
	if col < 0 {
		return 0
	}
	return col
}

// StepColRight steps col forward by count UTF-8 runes on line.
func StepColRight(line string, col, count int) int {
	if col < 0 {
		col = 0
	}
	for i := 0; i < count && col < len(line); i++ {
		_, sz := utf8.DecodeRuneInString(line[col:])
		if sz <= 0 {
			sz = 1
		}
		col += sz
	}
	if col > len(line) {
		return len(line)
	}
	return col
}

// EnsureVisible shows the cursor after a jump: to a declaration, a problem, a match, the line a
// program stopped at. Where the cursor is in view the view stays. Where it is not, its line is
// put a third of the way down, with what follows it below: the view used to move only as far
// as it had to, which left a function jumped to on the last row, and none of it to be seen.
// Moving the cursor with keys scrolls line by line, with EnsureVisibleWithMargin.
func (b *Buffer) EnsureVisible(viewportHeight int) {
	viewportHeight = max(1, viewportHeight)
	if b.ScrollTop >= 0 && slices.Contains(b.VisibleLines(b.ScrollTop, viewportHeight), b.Cursor.Line) {
		return
	}
	b.ScrollTop = b.NextVisible(b.Cursor.Line, -(viewportHeight / 3)) // a closed fold counts as a line
	b.ScrollTop = max(0, min(b.ScrollTop, len(b.Lines)-viewportHeight))
}

// EnsureVisibleWithMargin adjusts ScrollTop keeping up to scrollOff context lines above and below Cursor.Line.
func (b *Buffer) EnsureVisibleWithMargin(viewportHeight, scrollOff int) {
	if viewportHeight < 1 {
		viewportHeight = 1
	}
	if scrollOff < 0 {
		scrollOff = 0
	}
	if maxOff := (viewportHeight - 1) / 2; scrollOff > maxOff {
		scrollOff = maxOff
	}
	if len(b.Folds) > 0 && len(b.Lines) > 0 {
		top := b.shown(max(0, min(b.ScrollTop, len(b.Lines)-1)))
		cur := b.shown(max(0, min(b.Cursor.Line, len(b.Lines)-1)))
		vis := b.VisibleLines(top, viewportHeight)
		pos := slices.Index(vis, cur)
		switch {
		case pos < 0:
			if cur < top {
				top = b.NextVisible(cur, -scrollOff)
			} else {
				top = b.NextVisible(cur, -(viewportHeight - 1 - scrollOff))
			}
		case pos < scrollOff:
			top = b.NextVisible(cur, -scrollOff)
		case pos >= viewportHeight-scrollOff:
			top = b.NextVisible(cur, -(viewportHeight - 1 - scrollOff))
		}
		b.ScrollTop = max(0, top)
		return
	}
	if b.Cursor.Line < b.ScrollTop+scrollOff {
		b.ScrollTop = b.Cursor.Line - scrollOff
	}
	if b.Cursor.Line >= b.ScrollTop+viewportHeight-scrollOff {
		b.ScrollTop = b.Cursor.Line - viewportHeight + 1 + scrollOff
	}
	maxTop := len(b.Lines) - viewportHeight
	if maxTop < 0 {
		maxTop = 0
	}
	if b.ScrollTop > maxTop {
		b.ScrollTop = maxTop
	}
	if b.ScrollTop < 0 {
		b.ScrollTop = 0
	}
}

// BreakUndoGroup ends any active Insert-mode character coalescing group so the next edit records a fresh undo snapshot.
func (b *Buffer) BreakUndoGroup() {
	b.coalescingInsert = false
}

// PushUndo records the current buffer content and cursor before a mutation.
func (b *Buffer) PushUndo() {
	b.coalescingInsert = false
	b.pushUndoSnapshot()
}

func (b *Buffer) pushUndoCoalesced() {
	if b.coalescingInsert && len(b.UndoStack) > 0 {
		b.RedoStack = nil
		return
	}
	b.pushUndoSnapshot()
	b.coalescingInsert = true
}

func (b *Buffer) pushUndoSnapshot() {
	b.UndoStack = b.pushSnapshot(b.UndoStack)
	if n := len(b.RedoStack); n > 0 && b.spare == nil {
		b.spare = b.RedoStack[n-1].lines // what could be done again is forgotten: its copy is to spare
	}
	b.RedoStack = nil
}

// replaceLines puts lines in the place of those from one line up to another, which may be no
// lines at all. The lines after them are moved where they are: a new line in a text of 100,000
// lines made the whole list of them anew, 1.6 MB at each Enter.
func (b *Buffer) replaceLines(from, to int, with ...string) {
	b.Lines = slices.Replace(b.Lines, from, to, with...)
}

// restore makes the buffer what a snapshot says, whose lines the buffer may keep.
func (b *Buffer) restore(to Snapshot) {
	b.Lines = to.lines
	if len(b.Lines) == 0 {
		b.Lines = []string{""}
	}
	b.Cursor = to.Cursor
	b.Anchor = nil
	b.Dirty = !b.asSaved()
	b.Clamp()
}

// ReplaceAll replaces the entire buffer content as a single undoable step (used by gofmt / goimports).
func (b *Buffer) ReplaceAll(next string) {
	if next == b.Content() {
		return
	}
	b.PushUndo()
	b.Lines = strings.Split(next, "\n")
	if len(b.Lines) == 0 {
		b.Lines = []string{""}
	}
	b.Anchor = nil
	b.Dirty = true
	b.Clamp()
}

// Undo restores the most recent undo snapshot.
func (b *Buffer) Undo() bool {
	return b.goBack(&b.UndoStack, &b.RedoStack)
}

// Redo re-applies the most recent undone snapshot.
func (b *Buffer) Redo() bool {
	return b.goBack(&b.RedoStack, &b.UndoStack)
}

// HasSelection reports whether an active non-empty selection exists.
func (b *Buffer) HasSelection() bool {
	return b.Anchor != nil && (*b.Anchor != b.Cursor)
}

// SelectionBounds returns normalized (start, end) positions.
func (b *Buffer) SelectionBounds() (Pos, Pos, bool) {
	if b.Anchor == nil || *b.Anchor == b.Cursor {
		return Pos{}, Pos{}, false
	}
	a, c := *b.Anchor, b.Cursor
	if a.Line > c.Line || (a.Line == c.Line && a.Col > c.Col) {
		return c, a, true
	}
	return a, c, true
}

// SelectedText returns the currently selected text (or current line when nothing is selected if fallbackLine is true).
func (b *Buffer) SelectedText(fallbackLine bool) string {
	start, end, ok := b.SelectionBounds()
	if !ok {
		if fallbackLine && b.Cursor.Line < len(b.Lines) {
			return b.Lines[b.Cursor.Line] + "\n"
		}
		return ""
	}
	if start.Line == end.Line {
		ln := b.Lines[start.Line]
		s := clampInt(start.Col, 0, len(ln))
		e := clampInt(end.Col, 0, len(ln))
		return ln[s:e]
	}
	var out []string
	out = append(out, b.Lines[start.Line][clampInt(start.Col, 0, len(b.Lines[start.Line])):])
	for l := start.Line + 1; l < end.Line; l++ {
		out = append(out, b.Lines[l])
	}
	out = append(out, b.Lines[end.Line][:clampInt(end.Col, 0, len(b.Lines[end.Line]))])
	return strings.Join(out, "\n")
}

// DeleteSelection removes the selected text if present and returns true.
func (b *Buffer) DeleteSelection() bool {
	start, end, ok := b.SelectionBounds()
	if !ok {
		return false
	}
	prefix := b.Lines[start.Line][:clampInt(start.Col, 0, len(b.Lines[start.Line]))]
	suffix := b.Lines[end.Line][clampInt(end.Col, 0, len(b.Lines[end.Line])):]
	merged := prefix + suffix
	b.replaceLines(start.Line, end.Line+1, merged)
	b.Cursor = start
	b.Anchor = nil
	b.Dirty = true
	b.Clamp()
	return true
}

// SelectAll selects the entire buffer.
func (b *Buffer) SelectAll() {
	b.Clamp()
	start := Pos{Line: 0, Col: 0}
	b.Anchor = &start
	last := len(b.Lines) - 1
	b.Cursor = Pos{Line: last, Col: len(b.Lines[last])}
}

// InsertText inserts arbitrary single or multi-line text at the cursor (replacing selection if any).
func (b *Buffer) InsertText(text string) {
	if text == "" {
		return
	}
	b.PushUndo()
	b.DeleteSelection()
	b.insertAtCursor(text)
}

func (b *Buffer) insertAtCursor(text string) {
	if text == "" {
		return
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	parts := strings.Split(text, "\n")
	cur := b.Lines[b.Cursor.Line]
	before := cur[:b.Cursor.Col]
	after := cur[b.Cursor.Col:]

	if len(parts) == 1 {
		b.Lines[b.Cursor.Line] = before + parts[0] + after
		b.Cursor.Col += len(parts[0])
	} else {
		lastPart := parts[len(parts)-1]
		parts[0], parts[len(parts)-1] = before+parts[0], lastPart+after
		b.replaceLines(b.Cursor.Line, b.Cursor.Line+1, parts...)
		b.Cursor.Line += len(parts) - 1
		b.Cursor.Col = len(lastPart)
	}
	b.Dirty = true
	b.Clamp()
}

// InsertChar inserts a character, auto-closing (), {}, [], "" and typing over an existing closer.
func (b *Buffer) InsertChar(ch string) {
	if b.HasSelection() {
		b.InsertText(ch)
		return
	}
	if ch == "" || strings.ContainsAny(ch, "\r\n") {
		b.InsertText(ch)
		return
	}
	b.Clamp()
	cur := b.Lines[b.Cursor.Line]
	before, after := cur[:b.Cursor.Col], cur[b.Cursor.Col:]

	// Typing a closer that is already under the cursor steps over it.
	if strings.Contains(`)]}"`, ch) && strings.HasPrefix(after, ch) && !strings.HasSuffix(before, `\`) {
		b.Cursor.Col += len(ch)
		return
	}
	b.pushUndoCoalesced()
	insert := ch
	if closeCh, ok := autoPairs[ch]; ok && shouldAutoPair(ch, before, after) {
		insert += closeCh
	}
	b.Lines[b.Cursor.Line] = before + insert + after
	b.Cursor.Col += len(ch)
	b.Dirty = true
}

var autoPairs = map[string]string{"(": ")", "{": "}", "[": "]", `"`: `"`}

// shouldAutoPair avoids closing a bracket or quote glued to a word, an escape, or an open quote.
func shouldAutoPair(ch, before, after string) bool {
	if next, _ := utf8.DecodeRuneInString(after); after != "" && IsWordRune(next) {
		return false
	}
	if ch != `"` {
		return true
	}
	if prev, _ := utf8.DecodeLastRuneInString(before); before != "" && (IsWordRune(prev) || prev == '"' || prev == '\\') {
		// String prefixes such as Python f"" / r"" / b"" still pair.
		return len(before) > 0 && isStringPrefix(before)
	}
	return strings.Count(strings.ReplaceAll(before, `\"`, ""), `"`)%2 == 0
}

func isStringPrefix(before string) bool {
	last := before[len(before)-1]
	if !strings.ContainsRune("fFrRbBuUL", rune(last)) {
		return false
	}
	prev, _ := utf8.DecodeLastRuneInString(before[:len(before)-1])
	return len(before) == 1 || !IsWordRune(prev) && prev != '"'
}

// IsWordRune reports whether r can be part of an identifier.
func IsWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// IndentUnit returns one indentation level for this file ("\t", or spaces when the file uses them).
func (b *Buffer) IndentUnit() string {
	for i, ln := range b.Lines {
		if i > 400 {
			break
		}
		if strings.HasPrefix(ln, "\t") {
			return "\t"
		}
		if strings.HasPrefix(ln, "  ") && strings.TrimSpace(ln) != "" {
			if n := len(ln) - len(strings.TrimLeft(ln, " ")); n == 2 || n == 4 || n == 8 {
				return strings.Repeat(" ", n)
			}
		}
	}
	switch strings.ToLower(filepath.Ext(b.FilePath)) {
	case ".py":
		return "    "
	case ".yaml", ".yml", ".json", ".js", ".ts", ".html", ".css":
		return "  "
	}
	return "\t"
}

// InsertNewline breaks the current line, keeps its indentation, indents after an opening bracket
// (or a Python ':'), and splits an empty bracket pair onto three lines.
func (b *Buffer) InsertNewline() {
	b.PushUndo()
	b.DeleteSelection()
	b.Clamp()
	cur := b.Lines[b.Cursor.Line]
	before := cur[:b.Cursor.Col]
	after := cur[b.Cursor.Col:]

	base := leadingWhitespace(before)
	trimmed := strings.TrimRight(before, " \t")
	indent := base
	opener := ""
	if trimmed != "" {
		opener = trimmed[len(trimmed)-1:]
	}
	closer := map[string]string{"{": "}", "(": ")", "[": "]"}[opener]
	isPyBlock := opener == ":" && strings.HasSuffix(strings.ToLower(b.FilePath), ".py")
	if opener == "{" || isPyBlock || (closer != "" && strings.HasPrefix(after, closer)) {
		indent += b.IndentUnit()
	}

	inserted := []string{before, indent + after}
	if closer != "" && strings.HasPrefix(after, closer) {
		inserted = []string{before, indent, base + after}
	}
	b.replaceLines(b.Cursor.Line, b.Cursor.Line+1, inserted...)
	b.Cursor.Line++
	b.Cursor.Col = len(indent)
	b.Dirty = true
}

// Backspace deletes selection or the UTF-8 character/line-break before the cursor.
func (b *Buffer) Backspace() {
	if b.HasSelection() {
		b.PushUndo()
		b.DeleteSelection()
		return
	}
	if b.Cursor.Line == 0 && b.Cursor.Col == 0 {
		return
	}
	if b.Cursor.Col > 0 {
		b.pushUndoCoalesced()
		cur := b.Lines[b.Cursor.Line]
		prevCol := StepColLeft(cur, b.Cursor.Col, 1)
		rest := cur[b.Cursor.Col:]
		// Deleting the opener of an empty auto-pair removes its closer too.
		if closeCh, ok := autoPairs[cur[prevCol:b.Cursor.Col]]; ok && strings.HasPrefix(rest, closeCh) {
			rest = rest[len(closeCh):]
		}
		b.Lines[b.Cursor.Line] = cur[:prevCol] + rest
		b.Cursor.Col = prevCol
	} else {
		b.PushUndo()
		prevLen := len(b.Lines[b.Cursor.Line-1])
		b.Lines[b.Cursor.Line-1] += b.Lines[b.Cursor.Line]
		b.Lines = append(b.Lines[:b.Cursor.Line], b.Lines[b.Cursor.Line+1:]...)
		b.Cursor.Line--
		b.Cursor.Col = prevLen
	}
	b.Dirty = true
	b.Clamp()
}

// DeleteForward deletes selection or the UTF-8 character under the cursor.
func (b *Buffer) DeleteForward() {
	if b.HasSelection() {
		b.PushUndo()
		b.DeleteSelection()
		return
	}
	cur := b.Lines[b.Cursor.Line]
	if b.Cursor.Col < len(cur) {
		b.pushUndoCoalesced()
		nextCol := StepColRight(cur, b.Cursor.Col, 1)
		b.Lines[b.Cursor.Line] = cur[:b.Cursor.Col] + cur[nextCol:]
		b.Dirty = true
	} else if b.Cursor.Line+1 < len(b.Lines) {
		b.PushUndo()
		b.Lines[b.Cursor.Line] += b.Lines[b.Cursor.Line+1]
		b.Lines = append(b.Lines[:b.Cursor.Line+1], b.Lines[b.Cursor.Line+2:]...)
		b.Dirty = true
	}
}

// Cut removes selection (or whole current line if no selection) and returns the cut text.
func (b *Buffer) Cut() string {
	b.PushUndo()
	if b.HasSelection() {
		txt := b.SelectedText(false)
		b.DeleteSelection()
		return txt
	}
	txt := b.Lines[b.Cursor.Line] + "\n"
	if len(b.Lines) == 1 {
		b.Lines[0] = ""
		b.Cursor.Col = 0
	} else {
		b.Lines = append(b.Lines[:b.Cursor.Line], b.Lines[b.Cursor.Line+1:]...)
	}
	b.Dirty = true
	b.Clamp()
	return txt
}

// DuplicateLine duplicates the current line directly below.
func (b *Buffer) DuplicateLine() {
	b.PushUndo()
	line := b.Lines[b.Cursor.Line]
	b.replaceLines(b.Cursor.Line+1, b.Cursor.Line+1, line)
	b.Cursor.Line++
	b.Dirty = true
	b.Clamp()
}

// ToggleComment toggles the language-idiomatic line comment prefix (// for Go/C, # for Python/GAS, ; for NASM .asm).
func (b *Buffer) ToggleComment() {
	b.ToggleCommentWith("")
}

// ToggleCommentWith comments or uncomments the current line, or the selected lines, with prefix,
// or with what the file's kind uses if prefix is "". It returns the prefix.
func (b *Buffer) ToggleCommentWith(prefix string) string {
	b.PushUndo()
	if prefix == "" {
		prefix = LineCommentPrefix(b.FilePath)
	}
	startLine, endLine := b.Cursor.Line, b.Cursor.Line
	if s, e, ok := b.SelectionBounds(); ok {
		startLine, endLine = s.Line, e.Line
	}
	allCommented := true
	for l := startLine; l <= endLine; l++ {
		if !strings.HasPrefix(strings.TrimSpace(b.Lines[l]), prefix) {
			allCommented = false
			break
		}
	}
	for l := startLine; l <= endLine; l++ {
		ln := b.Lines[l]
		indent := leadingWhitespace(ln)
		rest := ln[len(indent):]
		if allCommented {
			if strings.HasPrefix(rest, prefix+" ") {
				rest = strings.TrimPrefix(rest, prefix+" ")
			} else {
				rest = strings.TrimPrefix(rest, prefix)
			}
			b.Lines[l] = indent + rest
		} else {
			b.Lines[l] = indent + prefix + " " + rest
		}
	}
	b.Dirty = true
	b.Clamp()
	return prefix
}

// LineCommentPrefix returns what starts a comment to the end of the line, by the kind of file.
func LineCommentPrefix(filePath string) string {
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".py", ".s", ".sh", ".bash", ".zsh", ".rb", ".pl", ".yaml", ".yml", ".toml", ".conf", ".mk", ".cmake", ".http":
		return "#"
	case ".asm", ".inc", ".ini":
		return ";"
	case ".sql", ".lua":
		return "--"
	}
	switch strings.ToLower(filepath.Base(filePath)) {
	case "makefile", "dockerfile", ".gitignore", ".env", "cmakelists.txt":
		return "#"
	}
	return "//"
}

// MoveLine moves the current line up (-1) or down (+1).
func (b *Buffer) MoveLine(delta int) bool {
	target := b.Cursor.Line + delta
	if target < 0 || target >= len(b.Lines) {
		return false
	}
	b.PushUndo()
	b.Lines[b.Cursor.Line], b.Lines[target] = b.Lines[target], b.Lines[b.Cursor.Line]
	b.Cursor.Line = target
	b.Anchor = nil
	b.Dirty = true
	b.Clamp()
	return true
}

// MoveCursor moves the cursor and optionally extends selection when extendSelection is true.
func (b *Buffer) MoveCursor(dLine, dCol int, extendSelection bool) {
	b.BreakUndoGroup()
	if extendSelection {
		if b.Anchor == nil {
			a := b.Cursor
			b.Anchor = &a
		}
	} else {
		b.Anchor = nil
	}
	b.Cursor.Line += dLine
	if b.Cursor.Line < 0 {
		b.Cursor.Line = 0
	}
	if b.Cursor.Line >= len(b.Lines) {
		b.Cursor.Line = len(b.Lines) - 1
	}
	line := b.Lines[b.Cursor.Line]
	if dCol < 0 {
		b.Cursor.Col = StepColLeft(line, b.Cursor.Col, -dCol)
	} else if dCol > 0 {
		b.Cursor.Col = StepColRight(line, b.Cursor.Col, dCol)
	}
	b.Clamp()
}

// FindAll locates case-insensitive matches for query in the buffer.
func (b *Buffer) FindAll(query string) []FindMatch {
	if query == "" {
		return nil
	}
	lowerQ := strings.ToLower(query)
	var matches []FindMatch
	for li, line := range b.Lines {
		ll, q := strings.ToLower(line), lowerQ
		if len(ll) != len(line) || len(q) != len(query) {
			// Case folding changed byte offsets: match exactly instead of reporting wrong columns.
			ll, q = line, query
		}
		offset := 0
		for {
			idx := strings.Index(ll[offset:], q)
			if idx < 0 {
				break
			}
			matches = append(matches, FindMatch{Line: li, Col: offset + idx, Length: len(query)})
			offset += idx + len(query)
			if offset >= len(ll) {
				break
			}
		}
	}
	return matches
}

// HelixHint describes a single entry in the Helix/Kakoune leader hint popup.
type HelixHint struct {
	Key   string
	Label string
}

// HelixHintMenu returns the action table for Space or g leader menus.
func HelixHintMenu(leader string) (string, []HelixHint) {
	switch leader {
	case "space":
		return "SPACE LEADER", []HelixHint{
			{":", "Command Menu"},
			{"f", "Find File"},
			{"/", "Find in Files"},
			{"R", "Replace in Files"},
			{"*", "Find This Word in Files"},
			{" ", "Search Everywhere"},
			{"b", "Buffers"},
			{"w", "Window Mode"},
			{"s", "Go to Symbol"},
			{"e", "Explorer"},
			{"o", "Outline"},
			{"P", "Problems"},
			{"m", "Maximize / Restore"},
			{"d", "Debug Mode"},
			{"r", "Run ▶"},
			{"x", "Breakpoint"},
			{"t", "Unit Tests"},
			{"B", "Benchmarks"},
			{"c", "Race Detector"},
			{"z", "Fuzz Tests"},
			{"v", "Coverage"},
			{"p", "CPU Flame"},
			{"S", "Save (:w)"},
			{"F", "Format"},
			{"i", "Organize Imports"},
			{"a", "Quick Actions"},
			{"k", "Docs Hover (K)"},
			{"u", "References (gr)"},
			{"T", "Terminal"},
			{"l", "Panels…"},
			{"q", "Toggle Bottom"},
			{"Z", "Zen Mode"},
			{",", "Settings"},
			{"G", "Git Panel"},
			{"g", "Git Blame"},
		}
	case "g":
		return "GOTO (g)", []HelixHint{
			{"n", "Next Buffer"},
			{"p", "Prev Buffer"},
			{"j", "Page Down"},
			{"k", "Page Up"},
			{"t", "Next Tab"},
			{"T", "Prev Tab"},
			{"g", "Top of File"},
			{"e", "End of File"},
			{"d", "Go to Definition"},
			{"r", "Find References"},
			{"]", "Next Place Found"},
			{"[", "Previous Place Found"},
			{"b", "Jump Back"},
			{"c", "Toggle Comment"},
			{"f", "Format File"},
			{"i", "Organize Imports"},
			{"h", "Call Hierarchy"},
			{"H", "Line Start"},
			{"I", "Implementations"},
			{"l", "Line End"},
		}
	default:
		return fmt.Sprintf("REGISTER (%s)", leader), []HelixHint{
			{`"`, "Default Register"},
			{"+", "Clipboard"},
			{"a", "Register a"},
			{"b", "Register b"},
		}
	}
}

func leadingWhitespace(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return s[:i]
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
