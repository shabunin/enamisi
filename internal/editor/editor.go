package editor

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Pos is a 0-indexed (Line, Col) position inside a Buffer.
type Pos struct {
	Line int
	Col  int
}

// Snapshot stores a reversible buffer state for Undo/Redo.
type Snapshot struct {
	Content string
	Cursor  Pos
}

// VimMode represents the active modal state when VimEnabled is true.
type VimMode string

const (
	VimNormal     VimMode = "NORMAL"
	VimInsert     VimMode = "INSERT"
	VimVisual     VimMode = "VISUAL"
	VimVisualLine VimMode = "V-LINE"
	VimDebug      VimMode = "DEBUG"
	VimWindow     VimMode = "WINDOW"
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
	saved            string // content as of the last load or save, used to recompute Dirty on undo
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
	b.Dirty = false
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

// Content joins buffer lines into a single string.
func (b *Buffer) Content() string {
	return strings.Join(b.Lines, "\n")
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

// EnsureVisible adjusts ScrollTop so Cursor.Line is visible inside viewportHeight.
func (b *Buffer) EnsureVisible(viewportHeight int) {
	b.EnsureVisibleWithMargin(viewportHeight, 0)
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
	b.UndoStack = append(b.UndoStack, Snapshot{
		Content: b.Content(),
		Cursor:  b.Cursor,
	})
	if len(b.UndoStack) > 120 {
		b.UndoStack = b.UndoStack[len(b.UndoStack)-120:]
	}
	b.RedoStack = nil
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
	b.coalescingInsert = false
	if len(b.UndoStack) == 0 {
		return false
	}
	b.RedoStack = append(b.RedoStack, Snapshot{Content: b.Content(), Cursor: b.Cursor})
	prev := b.UndoStack[len(b.UndoStack)-1]
	b.UndoStack = b.UndoStack[:len(b.UndoStack)-1]
	b.Lines = strings.Split(prev.Content, "\n")
	b.Cursor = prev.Cursor
	b.Anchor = nil
	b.Dirty = prev.Content != b.saved
	b.Clamp()
	return true
}

// Redo re-applies the most recent undone snapshot.
func (b *Buffer) Redo() bool {
	b.coalescingInsert = false
	if len(b.RedoStack) == 0 {
		return false
	}
	b.UndoStack = append(b.UndoStack, Snapshot{Content: b.Content(), Cursor: b.Cursor})
	next := b.RedoStack[len(b.RedoStack)-1]
	b.RedoStack = b.RedoStack[:len(b.RedoStack)-1]
	b.Lines = strings.Split(next.Content, "\n")
	b.Cursor = next.Cursor
	b.Anchor = nil
	b.Dirty = next.Content != b.saved
	b.Clamp()
	return true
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
	nextLines := make([]string, 0, len(b.Lines)-(end.Line-start.Line))
	nextLines = append(nextLines, b.Lines[:start.Line]...)
	nextLines = append(nextLines, merged)
	if end.Line+1 < len(b.Lines) {
		nextLines = append(nextLines, b.Lines[end.Line+1:]...)
	}
	b.Lines = nextLines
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
		nextLines := make([]string, 0, len(b.Lines)+len(parts)-1)
		nextLines = append(nextLines, b.Lines[:b.Cursor.Line]...)
		nextLines = append(nextLines, before+parts[0])
		for i := 1; i < len(parts)-1; i++ {
			nextLines = append(nextLines, parts[i])
		}
		lastPart := parts[len(parts)-1]
		nextLines = append(nextLines, lastPart+after)
		if b.Cursor.Line+1 < len(b.Lines) {
			nextLines = append(nextLines, b.Lines[b.Cursor.Line+1:]...)
		}
		b.Lines = nextLines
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
	nextLines := make([]string, 0, len(b.Lines)+2)
	nextLines = append(nextLines, b.Lines[:b.Cursor.Line]...)
	nextLines = append(nextLines, inserted...)
	nextLines = append(nextLines, b.Lines[b.Cursor.Line+1:]...)
	b.Lines = nextLines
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
	nextLines := make([]string, 0, len(b.Lines)+1)
	nextLines = append(nextLines, b.Lines[:b.Cursor.Line+1]...)
	nextLines = append(nextLines, line)
	if b.Cursor.Line+1 < len(b.Lines) {
		nextLines = append(nextLines, b.Lines[b.Cursor.Line+1:]...)
	}
	b.Lines = nextLines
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
			rest = strings.TrimPrefix(rest, prefix+" ")
			rest = strings.TrimPrefix(rest, prefix)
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
	lq := strings.ToLower(query)
	var matches []FindMatch
	for li, line := range b.Lines {
		ll := strings.ToLower(line)
		if len(ll) != len(line) || len(lq) != len(query) {
			// Case folding changed byte offsets: match exactly instead of reporting wrong columns.
			ll, lq = line, query
		} else {
			lq = strings.ToLower(query)
		}
		offset := 0
		for {
			idx := strings.Index(ll[offset:], lq)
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
