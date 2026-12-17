package editor

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RegisterEntry stores text and whether it was yanked/deleted linewise (yy/dd/V) or charwise.
type RegisterEntry struct {
	Text     string
	Linewise bool
	Block    bool // a block of Visual Block mode: its lines are put back one under the other
}

// VimAction reports side-effects or IDE-level triggers produced by a Vim keystroke.
type VimAction struct {
	Modified   bool
	CopiedText string
	Status     string
	Special    string // "", "leader-space", "leader-g", "vimperator", "ex-cmdline", "search-fwd", "search-bwd", "search-word-fwd", "search-word-bwd", "find-next", "find-prev", "prev-decl", "next-decl", "show-regs"
}

// VimState holds the complete modal Vim state machine: counts, operators, registers, marks, and dot-repeat.
type VimState struct {
	Mode           VimMode
	CountStr       string
	OpCountStr     string
	PendingOp      byte // 'd', 'c', 'y', '>', '<'
	PendingTextObj byte // 'i' or 'a'
	PendingChar    byte // 'r', 't', 'T', 'm', '\''
	PendingReg     bool // waiting for register name after '"'
	SelectedReg    rune // active register chosen via "{reg} (0 = default '"')
	Registers      map[rune]RegisterEntry
	Marks          map[rune]Pos
	LastTillChar   rune
	LastTillFwd    bool
	LastEditSeq    []string
	CurrentSeq     []string
	ReplayingDot   bool

	insertRec     []string // keys typed since entering INSERT, kept for '.' repeat
	recording     bool     // true while insertRec belongs to LastEditSeq
	LastInsertSeq []string // INSERT keys that completed LastEditSeq
	wantCol       int      // rune column j/k try to keep: the screen column, in Visual Block mode
	wantPos       Pos      // cursor position wantCol was computed for
	wantValid     bool
	wantCells     bool // wantCol is a screen column

	blockToEOL   bool         // Visual Block mode after $: every line to its end
	blockIns     *blockInsert // text being typed for every line of a block
	writingBlock bool         // what is written to a register is a block
}

// NewVimState constructs an initialized VimState starting in NORMAL mode.
func NewVimState() *VimState {
	return &VimState{
		Mode:      VimNormal,
		Registers: make(map[rune]RegisterEntry),
		Marks:     make(map[rune]Pos),
	}
}

// PendingSummary formats the live pending count/register/operator indicator for the status bar.
func (v *VimState) PendingSummary() string {
	var b strings.Builder
	if v.PendingReg {
		b.WriteString(`"`)
	} else if v.SelectedReg != 0 {
		b.WriteString(`"` + string(v.SelectedReg))
	}
	b.WriteString(v.CountStr)
	if v.PendingOp != 0 {
		b.WriteByte(v.PendingOp)
	}
	b.WriteString(v.OpCountStr)
	if v.PendingTextObj != 0 {
		b.WriteByte(v.PendingTextObj)
	}
	if v.PendingChar != 0 {
		b.WriteByte(v.PendingChar)
	}
	return b.String()
}

// ClearPending resets count/operator/register prefixes.
func (v *VimState) ClearPending() {
	v.CountStr = ""
	v.OpCountStr = ""
	v.PendingOp = 0
	v.PendingTextObj = 0
	v.PendingChar = 0
	v.PendingReg = false
	v.SelectedReg = 0
	v.CurrentSeq = nil
}

// EffectiveCount returns the combined numeric multiplier (default 1).
func (v *VimState) EffectiveCount() int {
	const most = 5000
	// Each is kept to the most before they are multiplied: 2d and a count of 19 digits came to
	// less than 0, and $ took a line before the first.
	count := func(s string) int {
		if s == "" {
			return 1
		}
		n, err := strconv.Atoi(s)
		if err != nil || n > most {
			return most // too many digits for an int is a great many too
		}
		return max(n, 1)
	}
	return min(count(v.CountStr)*count(v.OpCountStr), most)
}

// HasExplicitCount reports whether the user typed an explicit numeric count prefix.
func (v *VimState) HasExplicitCount() bool {
	return v.CountStr != "" || v.OpCountStr != ""
}

// WriteRegister writes text into Vim's registers following exact Vim register semantics:
// - `_` black-hole discards without updating any register
// - `a-z` replaces named register + unnamed `"`
// - `A-Z` appends to lowercase named register + unnamed `"`
// - `+`/`*` writes system clipboard register + unnamed `"`
// - default writes `"` and updates `0` (on yank) or shifts `1..9` (on linewise delete).
func (v *VimState) WriteRegister(reg rune, text string, linewise bool, isYank bool) (syncClipboard string) {
	if reg == '_' {
		return ""
	}
	entry := RegisterEntry{Text: text, Linewise: linewise, Block: v.writingBlock}

	// Named uppercase register A-Z appends to lowercase a-z
	if reg >= 'A' && reg <= 'Z' {
		lower := reg + ('a' - 'A')
		prev := v.Registers[lower]
		combined := prev.Text + text
		if prev.Linewise && linewise && prev.Text != "" && !strings.HasSuffix(prev.Text, "\n") {
			combined = prev.Text + "\n" + text
		}
		entry = RegisterEntry{Text: combined, Linewise: prev.Linewise || linewise}
		v.Registers[lower] = entry
		v.Registers['"'] = entry
		return ""
	}

	if reg >= 'a' && reg <= 'z' {
		v.Registers[reg] = entry
		v.Registers['"'] = entry
		return ""
	}

	if reg == '+' || reg == '*' {
		v.Registers['+'] = entry
		v.Registers['*'] = entry
		v.Registers['"'] = entry
		return text
	}

	// Default unnamed register `"`
	v.Registers['"'] = entry
	if isYank {
		v.Registers['0'] = entry
		v.Registers['+'] = entry
		return text
	}
	// Linewise deletes shift numbered registers 1..9
	if linewise {
		for r := '9'; r >= '2'; r-- {
			if prev, ok := v.Registers[r-1]; ok {
				v.Registers[r] = prev
			}
		}
		v.Registers['1'] = entry
	}
	return ""
}

// ReadRegister fetches a register entry (`"` default if reg == 0).
func (v *VimState) ReadRegister(reg rune) (RegisterEntry, bool) {
	if reg == 0 {
		reg = '"'
	}
	if reg >= 'A' && reg <= 'Z' {
		reg += ('a' - 'A')
	}
	if reg == '_' {
		return RegisterEntry{}, false
	}
	if e, ok := v.Registers[reg]; ok {
		return e, true
	}
	if reg == '+' || reg == '*' {
		if e, ok := v.Registers['"']; ok {
			return e, true
		}
	}
	return RegisterEntry{}, false
}

// FormatRegisterHints returns live register rows for the `"` register popup and `:reg`.
func (v *VimState) FormatRegisterHints() []LeaderHint {
	preview := func(r rune) string {
		e, ok := v.Registers[r]
		if !ok || e.Text == "" {
			return "(empty)"
		}
		kind := "char"
		if e.Linewise {
			kind = "line"
		}
		flat := strings.ReplaceAll(strings.TrimRight(e.Text, "\n"), "\n", "\\n")
		flat = strings.ReplaceAll(flat, "\t", " ")
		if r := []rune(flat); len(r) > 34 {
			flat = string(r[:33]) + "…"
		}
		return fmt.Sprintf("[%s] %q", kind, flat)
	}

	hints := []LeaderHint{
		{`"`, "Unnamed default  " + preview('"')},
		{"0", "Last yank        " + preview('0')},
		{"+", "System clipboard " + preview('+')},
		{"_", "Black-hole (discard without saving)"},
	}
	// Show populated delete ring 1..3
	for r := '1'; r <= '3'; r++ {
		if e, ok := v.Registers[r]; ok && e.Text != "" {
			hints = append(hints, LeaderHint{string(r), "Delete history   " + preview(r)})
		}
	}
	// Show any populated named registers a..z (or guide for a/b)
	var named []rune
	for r := range v.Registers {
		if r >= 'a' && r <= 'z' && v.Registers[r].Text != "" {
			named = append(named, r)
		}
	}
	sort.Slice(named, func(i, j int) bool { return named[i] < named[j] })
	if len(named) == 0 {
		hints = append(hints,
			LeaderHint{"a-z", `Named reg (e.g. "ayy yank, "ap paste)`},
			LeaderHint{"A-Z", `Append reg (e.g. "Ayy append to "a)`},
		)
	} else {
		for _, r := range named {
			hints = append(hints, LeaderHint{string(r), "Named register   " + preview(r)})
		}
		hints = append(hints, LeaderHint{"A-Z", `Uppercase appends to register a-z`})
	}
	return hints
}

// ProcessVimKey processes one raw keystroke in Vim NORMAL, VISUAL, or V-LINE mode.
func ProcessVimKey(buf *Buffer, v *VimState, raw string) VimAction {
	if buf == nil || v == nil {
		return VimAction{}
	}
	wasMode := v.Mode
	act := processVimKey(buf, v, raw)
	buf.Clamp()
	if v.Mode == VimInsert && wasMode != VimInsert && !v.ReplayingDot {
		// Only Normal-mode commands that enter INSERT are replayed by `.` via LastEditSeq.
		// Visual and Visual-Block inserts do not record a Normal LastEditSeq and must not
		// overwrite LastInsertSeq belonging to an earlier Normal-mode command.
		if wasMode == VimNormal {
			v.insertRec, v.LastInsertSeq = nil, nil
			v.recording = true
		} else {
			v.insertRec = nil
			v.recording = false
		}
	}
	if v.Mode == VimNormal && v.PendingOp == 0 {
		// The NORMAL cursor rests on a character, never past the end of the line.
		if ln := buf.Lines[buf.Cursor.Line]; buf.Cursor.Col >= len(ln) && len(ln) > 0 {
			keep := v.wantValid && v.wantPos == buf.Cursor
			buf.Cursor.Col = StepColLeft(ln, len(ln), 1)
			if keep {
				v.wantPos = buf.Cursor
			}
		}
	}
	return act
}

// RecordInsertKey remembers a key typed in INSERT mode so that '.' can repeat the whole change.
func (v *VimState) RecordInsertKey(raw string) {
	if v.recording && len(v.insertRec) < 4096 {
		v.insertRec = append(v.insertRec, raw)
	}
}

// FinishInsert is called when INSERT mode ends.
func (v *VimState) FinishInsert() {
	if v.recording {
		v.LastInsertSeq = v.insertRec
		v.insertRec = nil
		v.recording = false
	}
}

// replayInsert applies recorded INSERT keys during '.' repeat and returns to NORMAL mode.
func (v *VimState) replayInsert(buf *Buffer) {
	for _, k := range v.LastInsertSeq {
		switch k {
		case "\r", "\n":
			buf.InsertNewline()
		case "\x7f", "\b":
			buf.Backspace()
		case "\x1b[3~":
			buf.DeleteForward()
		case "\t":
			buf.InsertText("\t")
		default:
			if !strings.HasPrefix(k, "\x1b") {
				buf.InsertChar(k)
			}
		}
	}
	v.Mode = VimNormal
	buf.Cursor.Col = StepColLeft(buf.Lines[buf.Cursor.Line], buf.Cursor.Col, 1)
}

// verticalTarget returns the position `delta` lines away, keeping the remembered column.
func (v *VimState) verticalTarget(buf *Buffer, delta int) Pos {
	// A block is a rectangle of the screen: its cursor goes down the screen, where a tab is
	// wider than a letter.
	cells := v.Mode == VimVisualBlock
	if !v.wantValid || v.wantPos != buf.Cursor || v.wantCells != cells {
		if v.wantCells = cells; cells {
			v.wantCol = cellOf(buf.Lines[buf.Cursor.Line], buf.Cursor.Col)
		} else {
			v.wantCol = utf8.RuneCountInString(buf.Lines[buf.Cursor.Line][:buf.Cursor.Col])
		}
	}
	line := clampInt(buf.Cursor.Line+delta, 0, len(buf.Lines)-1)
	if cells {
		v.wantPos = Pos{Line: line, Col: v.blockCol(buf, line, v.wantCol)}
	} else {
		v.wantPos = Pos{Line: line, Col: StepColRight(buf.Lines[line], 0, v.wantCol)}
	}
	v.wantValid = true
	return v.wantPos
}

func processVimKey(buf *Buffer, v *VimState, raw string) VimAction {
	buf.BreakUndoGroup()
	buf.Clamp()
	buf.clampAnchor()
	v.blockIns = nil // INSERT mode ended some other way than with Esc
	if v.Mode != VimVisualBlock {
		v.blockToEOL = false
	}

	// Escape always cancels pending prefixes and returns to NORMAL mode
	if raw == "\x1b" {
		v.ClearPending()
		v.Mode = VimNormal
		v.blockToEOL = false
		buf.Anchor = nil
		return VimAction{Status: "NORMAL"}
	}

	// Track keystrokes for '.' dot-repeat when not already replaying
	if !v.ReplayingDot && raw != "." {
		v.CurrentSeq = append(v.CurrentSeq, raw)
	}

	// 1. Register selection right after pressing `"`
	if v.PendingReg {
		v.PendingReg = false
		if len(raw) == 1 {
			r := rune(raw[0])
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '"' || r == '+' || r == '*' || r == '_' {
				v.SelectedReg = r
				return VimAction{Status: fmt.Sprintf(`Register "%c selected — now press yy/dd/dw/p/P`, r)}
			}
		}
		return VimAction{Status: "Invalid register name"}
	}

	// 2. Pending single-character argument (`r`, `t`, `T`, `m`, `'`)
	if v.PendingChar != 0 {
		pc := v.PendingChar
		v.PendingChar = 0
		if pc == 'r' {
			r, _ := utf8.DecodeRuneInString(raw)
			if strings.HasPrefix(raw, "\x1b") || r < 32 || r == 127 || r == utf8.RuneError {
				v.ClearPending()
				return VimAction{}
			}
			if b, ok := v.Block(buf); ok {
				return v.blockMap(buf, b, func(rune) rune { return r }, "Replaced the block")
			}
			if v.Mode == VimVisual || v.Mode == VimVisualLine {
				return v.applyVisualMap(buf, func(rune) rune { return r }, "Replaced selection")
			}
			count := v.EffectiveCount()
			line := buf.Lines[buf.Cursor.Line]
			if buf.Cursor.Col < len(line) {
				buf.PushUndo()
				end := StepColRight(line, buf.Cursor.Col, count)
				replacedRunes := 0
				for p := buf.Cursor.Col; p < end; p = StepColRight(line, p, 1) {
					replacedRunes++
				}
				if replacedRunes < 1 {
					replacedRunes = 1
				}
				repl := strings.Repeat(raw, replacedRunes)
				buf.Lines[buf.Cursor.Line] = line[:buf.Cursor.Col] + repl + line[end:]
				buf.Cursor.Col = buf.Cursor.Col + len(repl) - len(raw)
				buf.Dirty = true
				v.commitDot()
				v.ClearPending()
				return VimAction{Modified: true, Status: fmt.Sprintf("Replaced %d char(s) with %q", replacedRunes, raw)}
			}
			v.ClearPending()
			return VimAction{}
		}
		if pc == 't' || pc == 'T' {
			ch, sz := utf8.DecodeRuneInString(raw)
			if sz != len(raw) || ch < 32 || ch == utf8.RuneError {
				v.ClearPending()
				return VimAction{}
			}
			fwd := pc == 't'
			v.LastTillChar = ch
			v.LastTillFwd = fwd
			target, ok := buf.TillChar(ch, fwd, v.EffectiveCount())
			if !ok {
				v.ClearPending()
				return VimAction{Status: fmt.Sprintf("Char %q not found on line", ch)}
			}
			return v.applyMotionTarget(buf, target, fwd)
		}
		if len(raw) != 1 || raw[0] < 32 {
			v.ClearPending()
			return VimAction{}
		}
		ch := raw[0]
		switch pc {

		case 'm':
			if ch == 'm' {
				v.ClearPending()
				return VimAction{Special: "toggle-bookmark"}
			}
			if ch >= 'a' && ch <= 'z' {
				v.Marks[rune(ch)] = buf.Cursor
				v.ClearPending()
				return VimAction{Status: fmt.Sprintf("Set mark '%c at Ln %d, Col %d", ch, buf.Cursor.Line+1, buf.Cursor.Col+1)}
			}
			v.ClearPending()
			return VimAction{}

		case '\'':
			if pos, ok := v.Marks[rune(ch)]; ok {
				v.ClearPending()
				buf.Cursor = pos
				buf.Clamp()
				return VimAction{Status: fmt.Sprintf("Jumped to mark '%c (Ln %d)", ch, buf.Cursor.Line+1)}
			}
			v.ClearPending()
			return VimAction{Status: fmt.Sprintf("Mark '%c not set", ch)}
		}
	}

	// 3. Pending text-object delimiter after `i` or `a` (e.g. `ci"`, `diw`, `yi(`, `va{`)
	if v.PendingTextObj != 0 {
		inner := v.PendingTextObj == 'i'
		v.PendingTextObj = 0
		if len(raw) != 1 {
			v.ClearPending()
			return VimAction{}
		}
		start, end, ok := buf.TextObjectRange(inner, raw[0])
		if !ok {
			v.ClearPending()
			return VimAction{Status: fmt.Sprintf("No text object %c%c around cursor", map[bool]byte{true: 'i', false: 'a'}[inner], raw[0])}
		}
		if v.Mode == VimVisual || v.Mode == VimVisualLine {
			// `end` is exclusive while a visual selection includes the character under the cursor.
			endPos := buf.stepBack(end)
			if start == end || endPos.Line < start.Line || (endPos.Line == start.Line && endPos.Col < start.Col) {
				v.ClearPending()
				return VimAction{Status: fmt.Sprintf("Empty %c%c", map[bool]byte{true: 'i', false: 'a'}[inner], raw[0])}
			}
			v.Mode = VimVisual
			s := start
			buf.Anchor = &s
			buf.Cursor = endPos
			v.ClearPending()
			return VimAction{Status: fmt.Sprintf("Selected %c%c", map[bool]byte{true: 'i', false: 'a'}[inner], raw[0])}
		}
		if v.PendingOp != 0 {
			return v.applyOperatorRange(buf, v.PendingOp, start, end, false)
		}
		v.ClearPending()
		return VimAction{}
	}

	// 4. Register prefix `"`
	if raw == `"` {
		v.PendingReg = true
		return VimAction{Status: `Select register: " 0 1-9 a-z A-Z + _ (Esc cancel)`}
	}

	// 5. Numeric count prefixes (1-9 always, or 0 if a count has already started: e.g. 10k, 20j!)
	if len(raw) == 1 && ((raw[0] >= '1' && raw[0] <= '9') || (raw[0] == '0' && (v.CountStr != "" || v.OpCountStr != ""))) {
		if v.PendingOp != 0 {
			v.OpCountStr += raw
		} else {
			v.CountStr += raw
		}
		return VimAction{Status: v.PendingSummary()}
	}

	// 6. Operator-pending doubled commands (dd, yy, cc, >>, <<) and text object starter (i / a)
	if v.PendingOp != 0 {
		if len(raw) == 1 && raw[0] == v.PendingOp {
			return v.applyLinewiseOperator(buf, v.PendingOp, v.EffectiveCount())
		}
		if raw == "i" || raw == "a" {
			v.PendingTextObj = raw[0]
			return VimAction{Status: v.PendingSummary()}
		}
		if raw == "g" {
			// Support dgg / ygg / cgg via leader-g or direct check
			return VimAction{Special: "leader-g"}
		}
	}

	// 7a. Visual Block mode: its operators work on a rectangle, and the motions move its corner
	if v.Mode == VimVisualBlock {
		if act, done := v.blockKey(buf, raw); done {
			return act
		}
	}

	// 7. Visual mode text objects (`viw`, `ci"`, `va{`) and Visual operators (`d`, `c`, `y`, `x`, `>`, `<`, `~`, `o`)
	if v.Mode == VimVisual || v.Mode == VimVisualLine {
		switch raw {
		case "i", "a":
			v.PendingTextObj = raw[0]
			return VimAction{Status: "VISUAL " + raw}
		case "o":
			if buf.Anchor != nil {
				old := *buf.Anchor
				cur := buf.Cursor
				buf.Anchor = &cur
				buf.Cursor = old
				buf.Clamp()
			}
			return VimAction{}
		case "d", "x":
			return v.applyVisualOp(buf, 'd')
		case "c", "s":
			return v.applyVisualOp(buf, 'c')
		case "y":
			return v.applyVisualOp(buf, 'y')
		case ">":
			return v.applyVisualOp(buf, '>')
		case "<":
			return v.applyVisualOp(buf, '<')
		case "X", "D":
			v.Mode = VimVisualLine
			return v.applyVisualOp(buf, 'd')
		case "S", "R", "C":
			v.Mode = VimVisualLine
			return v.applyVisualOp(buf, 'c')
		case "Y":
			v.Mode = VimVisualLine
			return v.applyVisualOp(buf, 'y')
		case "J":
			start, end := v.visualBounds(buf)
			v.Mode = VimNormal
			buf.Anchor = nil
			buf.Cursor = Pos{Line: start.Line, Col: 0}
			return v.joinLines(buf, maxInt(1, end.Line-start.Line))
		case "p", "P":
			return v.pasteOverSelection(buf)
		case "I":
			start, _ := v.visualBounds(buf)
			v.ClearPending()
			buf.Anchor = nil
			buf.Cursor = start
			v.Mode = VimInsert
			return VimAction{Status: "-- INSERT --"}
		case "A":
			_, end := v.visualBounds(buf)
			v.ClearPending()
			buf.Anchor = nil
			buf.Cursor = end
			v.Mode = VimInsert
			return VimAction{Status: "-- INSERT --"}
		case "O":
			return processVimKey(buf, v, "o")
		case "~":
			return v.applyVisualMap(buf, toggleRune, "Toggled case")
		case "u":
			return v.applyVisualMap(buf, unicode.ToLower, "Lowercased")
		case "U":
			return v.applyVisualMap(buf, unicode.ToUpper, "Uppercased")
		case ".":
			v.ClearPending()
			return VimAction{}
		case "\r", "\n":
			v.ClearPending()
			return VimAction{Special: "code-actions"}
		}
	}

	// 8. Core Motions (all respect [count] and compose with PendingOp and Visual selection!)
	count := v.EffectiveCount()
	switch raw {
	case "h", "\x1b[D":
		line := buf.Lines[buf.Cursor.Line]
		target := Pos{Line: buf.Cursor.Line, Col: StepColLeft(line, buf.Cursor.Col, count)}
		return v.applyMotionTarget(buf, target, false)
	case "l", "\x1b[C":
		line := buf.Lines[buf.Cursor.Line]
		target := Pos{Line: buf.Cursor.Line, Col: StepColRight(line, buf.Cursor.Col, count)}
		return v.applyMotionTarget(buf, target, false)
	case "k", "\x1b[A":
		target := v.verticalTarget(buf, -count)
		if v.PendingOp != 0 {
			return v.applyLineRangeOperator(buf, v.PendingOp, target.Line, buf.Cursor.Line)
		}
		return v.applyMotionTarget(buf, target, false)
	case "j", "\x1b[B":
		target := v.verticalTarget(buf, count)
		if v.PendingOp != 0 {
			return v.applyLineRangeOperator(buf, v.PendingOp, buf.Cursor.Line, target.Line)
		}
		return v.applyMotionTarget(buf, target, false)
	case "w", "W":
		big := raw == "W"
		if v.PendingOp == 'c' && buf.Cursor.Col < len(buf.Lines[buf.Cursor.Line]) && !isSpaceAt(buf.Lines[buf.Cursor.Line], buf.Cursor.Col) {
			// `cw` changes to the end of the word and keeps the following space, like Vim.
			return v.applyMotionTarget(buf, buf.changeWordEnd(count, big), true)
		}
		target := buf.WordForward(count, big)
		if v.PendingOp != 0 && target.Line > buf.Cursor.Line && target.Col <= buf.FirstNonBlank(target.Line) {
			// An operator over the last word of a line stops at the end of that line.
			target = Pos{Line: target.Line - 1, Col: len(buf.Lines[target.Line-1])}
		}
		return v.applyMotionTarget(buf, target, false)
	case "b":
		target := buf.WordBackward(count, false)
		return v.applyMotionTarget(buf, target, false)
	case "B":
		target := buf.WordBackward(count, true)
		return v.applyMotionTarget(buf, target, false)
	case "e":
		target := buf.WordEnd(count, false)
		return v.applyMotionTarget(buf, target, true)
	case "E":
		target := buf.WordEnd(count, true)
		return v.applyMotionTarget(buf, target, true)
	case "0":
		target := Pos{Line: buf.Cursor.Line, Col: 0}
		return v.applyMotionTarget(buf, target, false)
	case "^", "_":
		target := Pos{Line: buf.Cursor.Line, Col: buf.FirstNonBlank(buf.Cursor.Line)}
		return v.applyMotionTarget(buf, target, false)
	case "$":
		targetLine := minInt(len(buf.Lines)-1, buf.Cursor.Line+count-1)
		target := Pos{Line: targetLine, Col: len(buf.Lines[targetLine])}
		act := v.applyMotionTarget(buf, target, false)
		v.wantCol, v.wantPos, v.wantValid = 1<<30, buf.Cursor, true
		return act
	case "G":
		targetLine := len(buf.Lines) - 1
		if v.HasExplicitCount() {
			targetLine = clampInt(count-1, 0, len(buf.Lines)-1)
		}
		if v.PendingOp != 0 {
			return v.applyLineRangeOperator(buf, v.PendingOp, buf.Cursor.Line, targetLine)
		}
		target := Pos{Line: targetLine, Col: buf.FirstNonBlank(targetLine)}
		return v.applyMotionTarget(buf, target, false)
	case "%":
		if target, ok := buf.MatchingBracket(); ok {
			return v.applyMotionTarget(buf, target, true)
		}
		v.ClearPending()
		return VimAction{Status: "No matching bracket on line"}
	case "{":
		target := buf.ParagraphMove(-1, count)
		if v.PendingOp != 0 {
			return v.applyLineRangeOperator(buf, v.PendingOp, target.Line, buf.Cursor.Line)
		}
		return v.applyMotionTarget(buf, target, false)
	case "}":
		target := buf.ParagraphMove(1, count)
		if v.PendingOp != 0 {
			return v.applyLineRangeOperator(buf, v.PendingOp, buf.Cursor.Line, target.Line)
		}
		return v.applyMotionTarget(buf, target, false)
	case ";":
		if v.LastTillChar != 0 {
			if target, ok := buf.repeatTill(v.LastTillChar, v.LastTillFwd, count); ok {
				return v.applyMotionTarget(buf, target, v.LastTillFwd)
			}
		}
		v.ClearPending()
		return VimAction{}
	case ",":
		if v.LastTillChar != 0 {
			if target, ok := buf.repeatTill(v.LastTillChar, !v.LastTillFwd, count); ok {
				return v.applyMotionTarget(buf, target, !v.LastTillFwd)
			}
		}
		v.ClearPending()
		return VimAction{}
	}

	// If an unrecognized key arrived while operator-pending, cancel cleanly
	if v.PendingOp != 0 {
		if raw == "t" || raw == "T" {
			v.PendingChar = raw[0]
			return VimAction{Status: v.PendingSummary()}
		}
		v.ClearPending()
		return VimAction{Status: "Cancelled operator"}
	}

	// 9. Normal-Mode Operators, Edits, Registers, Search, Ex Cmdline & Leaders
	switch raw {
	case " ":
		v.ClearPending()
		return VimAction{Special: "leader-space"}
	case "g":
		// Keep count alive for 10gg!
		return VimAction{Special: "leader-g"}
	case "f", "F":
		v.ClearPending()
		return VimAction{Special: "vimperator"}
	case "[":
		v.ClearPending()
		return VimAction{Special: "prev-decl"}
	case "]":
		v.ClearPending()
		return VimAction{Special: "next-decl"}
	case ":":
		v.ClearPending()
		return VimAction{Special: "ex-cmdline"}
	case "/":
		v.ClearPending()
		return VimAction{Special: "search-fwd"}
	case "?":
		v.ClearPending()
		return VimAction{Special: "search-bwd"}
	case "*":
		v.ClearPending()
		return VimAction{Special: "search-word-fwd"}
	case "#":
		v.ClearPending()
		return VimAction{Special: "search-word-bwd"}
	case "n":
		v.ClearPending()
		return VimAction{Special: "find-next"}
	case "N":
		v.ClearPending()
		return VimAction{Special: "find-prev"}
	case "K":
		v.ClearPending()
		return VimAction{Special: "hover-doc"}
	case "\r", "\n":
		v.ClearPending()
		return VimAction{Special: "code-actions"}

	// Operator starters
	case "d", "c", "y", ">", "<":
		v.PendingOp = raw[0]
		return VimAction{Status: v.PendingSummary()}

	// Single-char argument starters
	case "r", "t", "T", "m", "'":
		v.PendingChar = raw[0]
		return VimAction{Status: v.PendingSummary()}

	// Mode transitions to INSERT
	case "i":
		v.commitDot()
		v.ClearPending()
		v.Mode = VimInsert
		buf.Anchor = nil
		return VimAction{Status: "-- INSERT --"}
	case "I":
		v.commitDot()
		v.ClearPending()
		buf.Cursor.Col = buf.FirstNonBlank(buf.Cursor.Line)
		v.Mode = VimInsert
		buf.Anchor = nil
		return VimAction{Status: "-- INSERT --"}
	case "a":
		v.commitDot()
		v.ClearPending()
		line := buf.Lines[buf.Cursor.Line]
		if buf.Cursor.Col < len(line) {
			buf.Cursor.Col = StepColRight(line, buf.Cursor.Col, 1)
		}
		v.Mode = VimInsert
		buf.Anchor = nil
		return VimAction{Status: "-- INSERT --"}
	case "A":
		v.commitDot()
		v.ClearPending()
		buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
		v.Mode = VimInsert
		buf.Anchor = nil
		return VimAction{Status: "-- INSERT --"}
	case "o":
		v.commitDot()
		v.ClearPending()
		buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
		buf.InsertNewline()
		buf.coalescingInsert = true
		v.Mode = VimInsert
		return VimAction{Modified: true, Status: "-- INSERT --"}
	case "O":
		v.commitDot()
		v.ClearPending()
		buf.PushUndo()
		buf.coalescingInsert = true
		indent := leadingWhitespace(buf.Lines[buf.Cursor.Line])
		buf.replaceLines(buf.Cursor.Line, buf.Cursor.Line, indent)
		buf.Cursor.Col = len(indent)
		buf.Dirty = true
		v.Mode = VimInsert
		return VimAction{Modified: true, Status: "-- INSERT --"}

	// Visual, Visual-Line & Visual-Block modes
	case "\x16": // Ctrl+V: a rectangle, from here or from where the selection began
		v.ClearPending()
		if buf.Anchor == nil || (v.Mode != VimVisual && v.Mode != VimVisualLine) {
			c := buf.Cursor
			buf.Anchor = &c
		}
		if line := buf.Lines[buf.Cursor.Line]; buf.Cursor.Col >= len(line) {
			buf.Cursor.Col = StepColLeft(line, len(line), 1) // in Visual Line mode it is past the end
		}
		v.Mode, v.blockToEOL, v.wantValid = VimVisualBlock, false, false
		return VimAction{Status: "-- VISUAL BLOCK --"}
	case "v":
		v.ClearPending()
		if v.Mode == VimVisual {
			v.Mode = VimNormal
			buf.Anchor = nil
			return VimAction{Status: "NORMAL"}
		}
		v.Mode = VimVisual
		c := buf.Cursor
		buf.Anchor = &c
		return VimAction{Status: "-- VISUAL --"}
	case "V":
		v.ClearPending()
		if v.Mode == VimVisualLine {
			v.Mode = VimNormal
			buf.Anchor = nil
			return VimAction{Status: "NORMAL"}
		}
		v.Mode = VimVisualLine
		start := Pos{Line: buf.Cursor.Line, Col: 0}
		buf.Anchor = &start
		buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
		return VimAction{Status: "-- VISUAL LINE --"}

	// Shorthand edits (D, C, Y, s, S, x, X, J, ~, p, P)
	case "D":
		end := Pos{Line: buf.Cursor.Line, Col: len(buf.Lines[buf.Cursor.Line])}
		return v.applyOperatorRange(buf, 'd', buf.Cursor, end, false)
	case "C":
		end := Pos{Line: buf.Cursor.Line, Col: len(buf.Lines[buf.Cursor.Line])}
		return v.applyOperatorRange(buf, 'c', buf.Cursor, end, false)
	case "Y":
		return v.applyLinewiseOperator(buf, 'y', count)
	case "x":
		line := buf.Lines[buf.Cursor.Line]
		if buf.Cursor.Col < len(line) {
			end := Pos{Line: buf.Cursor.Line, Col: StepColRight(line, buf.Cursor.Col, count)}
			return v.applyOperatorRange(buf, 'd', buf.Cursor, end, false)
		}
		v.ClearPending()
		return VimAction{}
	case "X":
		if buf.Cursor.Col > 0 {
			start := Pos{Line: buf.Cursor.Line, Col: StepColLeft(buf.Lines[buf.Cursor.Line], buf.Cursor.Col, count)}
			return v.applyOperatorRange(buf, 'd', start, buf.Cursor, false)
		}
		v.ClearPending()
		return VimAction{}
	case "s":
		line := buf.Lines[buf.Cursor.Line]
		end := Pos{Line: buf.Cursor.Line, Col: StepColRight(line, buf.Cursor.Col, count)}
		return v.applyOperatorRange(buf, 'c', buf.Cursor, end, false)
	case "S":
		return v.applyLinewiseOperator(buf, 'c', count)
	case "J":
		if buf.Cursor.Line+1 < len(buf.Lines) {
			return v.joinLines(buf, maxInt(1, count-1))
		}
		v.ClearPending()
		return VimAction{}
	case "~":
		line := buf.Lines[buf.Cursor.Line]
		if buf.Cursor.Col < len(line) {
			buf.PushUndo()
			end := StepColRight(line, buf.Cursor.Col, count)
			mapped := strings.Map(toggleRune, line[buf.Cursor.Col:end])
			buf.Lines[buf.Cursor.Line] = line[:buf.Cursor.Col] + mapped + line[end:]
			buf.Cursor.Col += len(mapped)
			buf.Dirty = true
			v.commitDot()
			v.ClearPending()
			return VimAction{Modified: true}
		}
		v.ClearPending()
		return VimAction{}

	case "p", "P":
		return v.pasteFromRegister(buf, raw == "p", count)

	case "u":
		undone := 0
		for i := 0; i < count; i++ {
			if buf.Undo() {
				undone++
			}
		}
		v.ClearPending()
		if undone > 0 {
			return VimAction{Modified: true, Status: fmt.Sprintf("Undo %d change(s) (%d left)", undone, len(buf.UndoStack))}
		}
		return VimAction{Status: "Already at oldest change"}

	case "U", "\x12": // U -> Redo (zero modifier keys); Ctrl+R too, for hands that know Vim
		redone := 0
		for i := 0; i < count; i++ {
			if buf.Redo() {
				redone++
			}
		}
		v.ClearPending()
		if redone > 0 {
			return VimAction{Modified: true, Status: fmt.Sprintf("Redo %d change(s) (%d left)", redone, len(buf.RedoStack))}
		}
		return VimAction{Status: "Already at newest change"}

	case ".":
		if len(v.LastEditSeq) == 0 {
			v.ClearPending()
			return VimAction{Status: "Nothing to repeat (.)"}
		}
		seq := append([]string(nil), v.LastEditSeq...)
		v.ClearPending()
		v.ReplayingDot = true
		var lastAct VimAction
		for _, k := range seq {
			act := processVimKey(buf, v, k)
			if act.Modified {
				lastAct.Modified = true
			}
			if act.CopiedText != "" {
				lastAct.CopiedText = act.CopiedText
			}
		}
		if v.Mode == VimInsert {
			v.replayInsert(buf)
			lastAct.Modified = true
		}
		if v.PendingOp != 0 || v.PendingChar != 0 || v.PendingTextObj != 0 {
			v.ClearPending()
		}
		v.ReplayingDot = false
		v.LastEditSeq = seq
		lastAct.Status = "Repeated last edit (.)"
		return lastAct
	}

	v.ClearPending()
	return VimAction{}
}

// ApplyLineJump applies a line-target jump (like [count]gg or ge), composing with PendingOp and Visual modes.
func (v *VimState) ApplyLineJump(buf *Buffer, targetLine int) VimAction {
	if buf == nil || len(buf.Lines) == 0 {
		v.ClearPending()
		return VimAction{}
	}
	targetLine = clampInt(targetLine, 0, len(buf.Lines)-1)
	if v.PendingOp != 0 {
		return v.applyLineRangeOperator(buf, v.PendingOp, buf.Cursor.Line, targetLine)
	}
	return v.applyMotionTarget(buf, Pos{Line: targetLine, Col: buf.FirstNonBlank(targetLine)}, false)
}

// ExCommandItem describes one entry in the unified interactive `:` Command Menu.
type ExCommandItem struct {
	Cmd         string
	InsertText  string
	Description string
	Category    string
}

// DefaultExCommands returns the Command Menu items shown on pressing `:`.
func DefaultExCommands() []ExCommandItem {
	return []ExCommandItem{
		// File & Buffer
		{Cmd: "w", InsertText: "w", Description: "Save active file", Category: "File"},
		{Cmd: "q", InsertText: "q", Description: "Close tab or quit", Category: "File"},
		{Cmd: "wq", InsertText: "wq", Description: "Save and close tab", Category: "File"},
		{Cmd: "qa", InsertText: "qa", Description: "Quit to shell", Category: "File"},
		{Cmd: "wqa", InsertText: "wqa", Description: "Save all and quit", Category: "File"},
		{Cmd: "e <file>", InsertText: "e ", Description: "Open file in active tab", Category: "File"},
		{Cmd: "files", InsertText: "files", Description: "Find file (Space f)", Category: "File"},

		// Windows & Pane Layout
		{Cmd: "window", InsertText: "window", Description: "Window mode (Space w)", Category: "Window"},
		{Cmd: "ws [N]", InsertText: "ws ", Description: "Show workspace N: a layout of windows of its own (the next number makes one)", Category: "Window"},
		{Cmd: "ws new [name]", InsertText: "ws new ", Description: "Make a workspace and show it", Category: "Window"},
		{Cmd: "ws next", InsertText: "ws next", Description: "The next workspace (prev, last: the one before, the one shown before)", Category: "Window"},
		{Cmd: "ws move N", InsertText: "ws move ", Description: "Send the window to workspace N (this one stays shown)", Category: "Window"},
		{Cmd: "ws name <name>", InsertText: "ws name ", Description: "Name the workspace that is shown", Category: "Window"},
		{Cmd: "ws save", InsertText: "ws save", Description: "Write the layout of the workspaces into the project: it opens with it (load takes it up again, forget removes it)", Category: "Window"},
		{Cmd: "ws close", InsertText: "ws close", Description: "Close the workspace that is shown (its files stay open)", Category: "Window"},
		{Cmd: "vsplit [file]", InsertText: "vsplit ", Description: "Vertical split (:vs)", Category: "Window"},
		{Cmd: "hsplit [file]", InsertText: "hsplit ", Description: "Horizontal split (:sp)", Category: "Window"},
		{Cmd: "wclose", InsertText: "wclose", Description: "Close active window (:wc)", Category: "Window"},
		{Cmd: "only", InsertText: "only", Description: "Close other splits (:wo)", Category: "Window"},
		{Cmd: "wtranspose", InsertText: "wtranspose", Description: "Swap split direction V/H", Category: "Window"},
		{Cmd: "wm layout tabbed", InsertText: "wm layout tabbed", Description: "Tabbed window group", Category: "Window"},
		{Cmd: "wm layout stacked", InsertText: "wm layout stacked", Description: "Stacked window group", Category: "Window"},
		{Cmd: "wm layout split", InsertText: "wm layout split", Description: "Toggle H/V split layout", Category: "Window"},
		{Cmd: "wm float", InsertText: "wm float", Description: "Toggle floating window", Category: "Window"},
		{Cmd: "wm move <h|j|k|l>", InsertText: "wm move ", Description: "Move window in layout", Category: "Window"},
		{Cmd: "wm focus <h|j|k|l>", InsertText: "wm focus ", Description: "Focus neighbor window", Category: "Window"},
		{Cmd: "wm fullscreen", InsertText: "wm fullscreen", Description: "Maximize or restore window", Category: "Window"},
		{Cmd: "wm reset", InsertText: "wm reset", Description: "Reset window layout", Category: "Window"},
		{Cmd: "buffers", InsertText: "buffers", Description: "Buffer picker (Space b)", Category: "Buffer"},
		{Cmd: "bnext", InsertText: "bnext", Description: "Next buffer (gn)", Category: "Buffer"},
		{Cmd: "bprev", InsertText: "bprev", Description: "Previous buffer (gp)", Category: "Buffer"},
		{Cmd: "bclose", InsertText: "bclose", Description: "Close buffer (:bd)", Category: "Buffer"},

		// Tabs
		{Cmd: "tabedit <file>", InsertText: "tabedit ", Description: "Open file in new tab", Category: "Tab"},
		{Cmd: "tabnew [file]", InsertText: "tabnew", Description: "New empty or file tab", Category: "Tab"},
		{Cmd: "tabnext", InsertText: "tabnext", Description: "Next tab (gt)", Category: "Tab"},
		{Cmd: "tabprev", InsertText: "tabprev", Description: "Previous tab (gT)", Category: "Tab"},
		{Cmd: "tabclose", InsertText: "tabclose", Description: "Close current tab", Category: "Tab"},
		{Cmd: "tabonly", InsertText: "tabonly", Description: "Close other tabs", Category: "Tab"},
		{Cmd: "tabfirst", InsertText: "tabfirst", Description: "First tab", Category: "Tab"},
		{Cmd: "tablast", InsertText: "tablast", Description: "Last tab", Category: "Tab"},
		{Cmd: "tabs", InsertText: "tabs", Description: "List open tabs", Category: "Tab"},

		// Edit, Search & Registers
		{Cmd: "reg", InsertText: "reg", Description: "Inspect registers", Category: "Edit"},
		{Cmd: "%s/old/new/g", InsertText: "%s/", Description: "Replace in file", Category: "Edit"},
		{Cmd: "s/old/new/g", InsertText: "s/", Description: "Replace on line", Category: "Edit"},
		{Cmd: "noh", InsertText: "noh", Description: "Clear search highlights", Category: "Search"},
		{Cmd: "fmt", InsertText: "fmt", Description: "Format file (gf)", Category: "Go"},
		{Cmd: "imports", InsertText: "imports", Description: "Organize imports (gi)", Category: "Go"},
		{Cmd: "comment", InsertText: "comment", Description: "Toggle comment (gc)", Category: "Edit"},
		{Cmd: "dup", InsertText: "dup", Description: "Duplicate line", Category: "Edit"},
		{Cmd: "fix", InsertText: "fix", Description: "Apply quick fix (Space a)", Category: "Go"},

		// Run & Debug
		{Cmd: "run", InsertText: "run", Description: "Run active target (Space r)", Category: "Run"},
		{Cmd: "debug", InsertText: "debug", Description: "Start debugger (Space d)", Category: "Debug"},
		{Cmd: "dbg", InsertText: "dbg", Description: "Enter DEBUG mode", Category: "Debug"},
		{Cmd: "break", InsertText: "break", Description: "Toggle breakpoint (Space x)", Category: "Debug"},
		{Cmd: "breakpoints", InsertText: "breakpoints", Description: "List the breakpoints: turn off, remove, jump", Category: "Debug"},
		{Cmd: "cond <expr>", InsertText: "cond ", Description: "Stop at this line only when the expression holds", Category: "Debug"},
		{Cmd: "logpoint <message>", InsertText: "logpoint ", Description: "Tell a message with {expressions} here, and do not stop", Category: "Debug"},
		{Cmd: "bmute", InsertText: "bmute", Description: "Turn the breakpoint of this line off, or on again", Category: "Debug"},
		{Cmd: "bclear", InsertText: "bclear", Description: "Remove all breakpoints", Category: "Debug"},
		{Cmd: "args <words>", InsertText: "args ", Description: "What the program is started with (- for nothing)", Category: "Debug"},
		{Cmd: "env NAME=value", InsertText: "env ", Description: "Add to the program's environment (- for nothing)", Category: "Debug"},
		{Cmd: "attach <pid>", InsertText: "attach ", Description: "Debug a Go or C program that runs already", Category: "Debug"},
		{Cmd: "catch on|off", InsertText: "catch ", Description: "Stop where Python code raises an exception", Category: "Debug"},
		{Cmd: "watch <expr>", InsertText: "watch ", Description: "Show an expression at each stop", Category: "Debug"},
		{Cmd: "unwatch <expr>", InsertText: "unwatch ", Description: "No longer show it", Category: "Debug"},
		{Cmd: "watchpoint <var>", InsertText: "watchpoint ", Description: "Stop when a variable changes", Category: "Debug"},
		{Cmd: "cont", InsertText: "cont", Description: "Continue execution", Category: "Debug"},
		{Cmd: "next", InsertText: "next", Description: "Step over", Category: "Debug"},
		{Cmd: "step", InsertText: "step", Description: "Step into", Category: "Debug"},
		{Cmd: "out", InsertText: "out", Description: "Step out", Category: "Debug"},
		{Cmd: "back", InsertText: "back", Description: "Reverse step back", Category: "Debug"},
		{Cmd: "up", InsertText: "up", Description: "Caller stack frame", Category: "Debug"},
		{Cmd: "down", InsertText: "down", Description: "Callee stack frame", Category: "Debug"},
		{Cmd: "print <var>", InsertText: "print ", Description: "Inspect variable", Category: "Debug"},
		{Cmd: "stop", InsertText: "stop", Description: "Stop tasks, command, or debugger", Category: "Debug"},

		// Testing & Profiling
		{Cmd: "test", InsertText: "test", Description: "Run unit tests (Space t)", Category: "Test"},
		{Cmd: "bench", InsertText: "bench", Description: "Run benchmarks (Space B)", Category: "Test"},
		{Cmd: "race", InsertText: "race", Description: "Run race detector (Space c)", Category: "Test"},
		{Cmd: "fuzz", InsertText: "fuzz", Description: "Run fuzz tests (Space z)", Category: "Test"},
		{Cmd: "unused", InsertText: "unused", Description: "Look now for the Go functions that nothing reaches", Category: "Test"},
		{Cmd: "vulncheck", InsertText: "vulncheck", Description: "Ask govulncheck now which known vulnerabilities the Go code reaches", Category: "Test"},
		{Cmd: "cover", InsertText: "cover", Description: "Run coverage (Space v)", Category: "Test"},
		{Cmd: "cover off", InsertText: "cover off", Description: "No longer colour the line numbers by coverage", Category: "Test"},
		{Cmd: "flame", InsertText: "flame", Description: "Profile the CPU time (Space p)", Category: "Profile"},
		{Cmd: "flame heap", InsertText: "flame heap", Description: "Profile what allocates memory", Category: "Profile"},
		{Cmd: "flame mutex", InsertText: "flame mutex", Description: "Profile the waits for locks", Category: "Profile"},
		{Cmd: "flame goroutine", InsertText: "flame goroutine", Description: "Profile where goroutines wait", Category: "Profile"},
		{Cmd: "flame run", InsertText: "flame run", Description: "Run the program and profile all it does", Category: "Profile"},
		{Cmd: "flame tests", InsertText: "flame tests", Description: "Profile the tests and benchmarks of the package", Category: "Profile"},
		{Cmd: "flame now", InsertText: "flame now", Description: "The profile so far of the program that runs", Category: "Profile"},
		{Cmd: "flame <address>", InsertText: "flame :6060", Description: "Profile a service that runs already, through net/http/pprof", Category: "Profile"},
		{Cmd: "flame top", InsertText: "flame top", Description: "The profile as a table of functions", Category: "Profile"},
		{Cmd: "flame graph", InsertText: "flame graph", Description: "The profile as a graph of calls; a number: of so many functions", Category: "Profile"},
		{Cmd: "flame tree", InsertText: "flame tree", Description: "The profile as a tree of calls", Category: "Profile"},

		// Navigation & Workspace
		{Cmd: "symbols", InsertText: "symbols", Description: "Go to symbol (Space s)", Category: "Nav"},
		{Cmd: "def", InsertText: "def", Description: "Go to definition (gd)", Category: "Nav"},
		{Cmd: "grep [text]", InsertText: "grep ", Description: "Find text in the files of the project (Space /)", Category: "Search"},
		{Cmd: "replace [text]", InsertText: "replace ", Description: "Replace text in the files of the project (Space R)", Category: "Search"},
		{Cmd: "cnext", InsertText: "cnext", Description: "Next place found (g])", Category: "Search"},
		{Cmd: "cprev", InsertText: "cprev", Description: "Previous place found (g[)", Category: "Search"},
		{Cmd: "refs", InsertText: "refs", Description: "Find references (gr)", Category: "Nav"},
		{Cmd: "typedef", InsertText: "typedef", Description: "Go to the type of the expression (gy)", Category: "Nav"},
		{Cmd: "doc", InsertText: "doc", Description: "Show documentation (K)", Category: "Nav"},
		{Cmd: "hints", InsertText: "hints", Description: "Jump hints (f / F)", Category: "Nav"},
		{Cmd: "explorer", InsertText: "explorer", Description: "Focus Explorer (Space e)", Category: "Panel"},
		{Cmd: "outline", InsertText: "outline", Description: "Focus Outline (Space o)", Category: "Panel"},
		{Cmd: "problems", InsertText: "problems", Description: "Focus Problems (Space P)", Category: "Panel"},
		{Cmd: "terminal", InsertText: "terminal", Description: "Focus Terminal (Space T)", Category: "Panel"},
		{Cmd: "output", InsertText: "output", Description: "Focus Output", Category: "Panel"},
		{Cmd: "bottom", InsertText: "bottom", Description: "Toggle bottom panel (Space q)", Category: "Panel"},
		{Cmd: "max [panel]", InsertText: "max", Description: "Maximize or restore panel (Space m)", Category: "Panel"},
		{Cmd: "restore", InsertText: "restore", Description: "Restore split layout", Category: "Panel"},
		{Cmd: "focus <panel>", InsertText: "focus ", Description: "Focus a panel by name", Category: "Panel"},
		{Cmd: "resize <+N|-N|reset>", InsertText: "resize ", Description: "Resize focused panel", Category: "Panel"},
		{Cmd: "zen", InsertText: "zen", Description: "Toggle Zen mode (Space Z)", Category: "View"},
		{Cmd: "complete", InsertText: "complete", Description: "Autocomplete at cursor", Category: "Edit"},
		{Cmd: "act", InsertText: "act", Description: "Quick actions (Enter / Space a)", Category: "Edit"},
		{Cmd: "rename [name]", InsertText: "rename ", Description: "Rename what is under the cursor, wherever it is used", Category: "Edit"},
		{Cmd: "extract-function <name>", InsertText: "extract-function ", Description: "Make the selected Go code a function", Category: "Edit"},
		{Cmd: "extract-variable <name>", InsertText: "extract-variable ", Description: "Give the selected Go expression a name", Category: "Edit"},
		{Cmd: "signature [params]", InsertText: "signature", Description: "Change the parameters of a Go function and its calls", Category: "Edit"},
		{Cmd: "build", InsertText: "build", Description: "Build active file, or the C project it belongs to", Category: "Build"},
		{Cmd: "make [target]", InsertText: "make", Description: "Build the C project, or a target, with CMake or make", Category: "Build"},
		{Cmd: "target [name]", InsertText: "target", Description: "Choose a target of the C project to build, run and debug", Category: "Build"},
		{Cmd: "cmake [args]", InsertText: "cmake", Description: "Configure the CMake project", Category: "Build"},
		{Cmd: "!<cmd>", InsertText: "!", Description: "Run shell command (e.g. :!go version)", Category: "Shell"},
		{Cmd: "disasm", InsertText: "disasm", Description: "Disassemble C or ASM (objdump -d)", Category: "Build"},
		{Cmd: "stdlib [pkg]", InsertText: "stdlib ", Description: "Browse Go stdlib (GOROOT/src)", Category: "Project"},
		{Cmd: "rescan-docs", InsertText: "rescan-docs", Description: "Rescan project & toolchain docs", Category: "Project"},
		{Cmd: "rescan-bg", InsertText: "rescan-bg", Description: "Rescan docs in background", Category: "Project"},
		{Cmd: "tasks", InsertText: "tasks", Description: "Background tasks window", Category: "Panel"},
		{Cmd: "doctor", InsertText: "doctor", Description: "Check installed toolchains", Category: "Project"},
		{Cmd: "settings", InsertText: "settings", Description: "Open Settings (Space ,)", Category: "Config"},
		{Cmd: "keys [reload]", InsertText: "keys", Description: "Your own shortcuts (keys.json)", Category: "Config"},
		{Cmd: "about", InsertText: "about", Description: "About Enamisi: version and build", Category: "Config"},
		{Cmd: "set <key>=<val>", InsertText: "set ", Description: "Update setting (e.g. :set rnu)", Category: "Config"},
		{Cmd: "theme <name>", InsertText: "theme ", Description: "Switch color theme", Category: "Config"},
		{Cmd: "config [reload|reset]", InsertText: "config", Description: "Edit, reload, or reset config.json", Category: "Config"},
		{Cmd: "se", InsertText: "se", Description: "Search everywhere (Space Space)", Category: "Nav"},
		{Cmd: "recent", InsertText: "recent", Description: "Recent locations (Space E)", Category: "Nav"},
		{Cmd: "expand", InsertText: "expand", Description: "Expand selection (Space =)", Category: "Edit"},
		{Cmd: "shrink", InsertText: "shrink", Description: "Shrink selection (Space _)", Category: "Edit"},
		{Cmd: "calls", InsertText: "calls", Description: "Call hierarchy (gh)", Category: "Nav"},
		{Cmd: "impl", InsertText: "impl", Description: "Implementations (gI)", Category: "Nav"},
		{Cmd: "inspect", InsertText: "inspect", Description: "Run the go vet and modernize analyzers on this package", Category: "Go"},
		{Cmd: "implement <iface>", InsertText: "implement ", Description: "Add the methods the type at the cursor lacks to implement an interface, e.g. :implement io.Reader", Category: "Go"},
		{Cmd: "extract-interface <Name>", InsertText: "extract-interface ", Description: "Declare an interface with the exported methods of the type at the cursor", Category: "Go"},
		{Cmd: "fillstruct", InsertText: "fillstruct", Description: "Add the missing fields of the struct literal at the cursor", Category: "Go"},
		{Cmd: "inline", InsertText: "inline", Description: "Inline the local variable or constant at the cursor into its uses", Category: "Go"},
		{Cmd: "safe-delete", InsertText: "safe-delete", Description: "Delete the declaration at the cursor if nothing uses it", Category: "Go"},
		{Cmd: "move <file>", InsertText: "move ", Description: "Move the declaration at the cursor to another file of the package, e.g. :move store.go", Category: "Go"},
		{Cmd: "git [subcmd]", InsertText: "git", Description: "Open Git panel (Space G)", Category: "VCS"},
		{Cmd: "commit [msg]", InsertText: "commit ", Description: "Commit staged changes", Category: "VCS"},
		{Cmd: "branches [new]", InsertText: "branches", Description: "Git branches", Category: "VCS"},
		{Cmd: "log", InsertText: "log", Description: "Git commit log", Category: "VCS"},
		{Cmd: "stash [msg|pop]", InsertText: "stash", Description: "Git stashes", Category: "VCS"},
		{Cmd: "history", InsertText: "history", Description: "Local file history (Space H)", Category: "VCS"},
		{Cmd: "blame", InsertText: "blame", Description: "Toggle Git blame (Space g)", Category: "VCS"},
		{Cmd: "diff", InsertText: "diff", Description: "Show Git diff for active file", Category: "VCS"},
		{Cmd: "eval [expr]", InsertText: "eval ", Description: "Evaluate expression (Space D)", Category: "Debug"},
		{Cmd: "bcond <expr>", InsertText: "bcond ", Description: "Set conditional breakpoint", Category: "Debug"},
		{Cmd: "scratch [go|c|py|asm|http]", InsertText: "scratch ", Description: "Open scratch file (Space N)", Category: "Project"},
		{Cmd: "http", InsertText: "http", Description: "Run HTTP request at cursor", Category: "Run"},
		{Cmd: "bookmark [note]", InsertText: "bookmark", Description: "Toggle bookmark (mm)", Category: "Nav"},
		{Cmd: "bookmarks", InsertText: "bookmarks", Description: "Bookmarks manager (Space M)", Category: "Nav"},
		{Cmd: "todo", InsertText: "todo", Description: "Workspace TODO / FIXME items", Category: "Nav"},
		{Cmd: "workspace [dir]", InsertText: "workspace ", Description: "Open another project directory", Category: "Project"},
		{Cmd: "recover", InsertText: "recover", Description: "Restore unsaved changes after a crash", Category: "File"},
		{Cmd: "saveas <file>", InsertText: "saveas ", Description: "Save under a new name", Category: "File"},
		{Cmd: "mv [file] <new name>", InsertText: "mv ", Description: "Rename or move a file or a folder", Category: "File"},
		{Cmd: "rm <file>", InsertText: "rm ", Description: "Delete a file or a folder of the project", Category: "File"},
		{Cmd: "sessions", InsertText: "sessions", Description: "Go to another session that runs: this one runs on (Space w S)", Category: "File"},
		{Cmd: "session <name or folder>", InsertText: "session ", Description: "Go to the session of a project, started if it does not run; - is the one this terminal came from", Category: "File"},
		{Cmd: "detach", InsertText: "detach", Description: "Leave the editor running as a session: enamisi attach comes back", Category: "File"},
		{Cmd: "moved", InsertText: "moved", Description: "Show the lines that still name the old place of what :mv moved", Category: "File"},
		{Cmd: "e!", InsertText: "e!", Description: "Discard edits and reload from disk", Category: "File"},
		{Cmd: "qa!", InsertText: "qa!", Description: "Quit without saving", Category: "File"},
		{Cmd: "<line#>", InsertText: "", Description: "Jump to line (e.g. :11, :$)", Category: "Nav"},
	}
}

func (v *VimState) commitDot() {
	if !v.ReplayingDot && len(v.CurrentSeq) > 0 {
		v.LastEditSeq = append([]string(nil), v.CurrentSeq...)
	}
}

func (v *VimState) applyMotionTarget(buf *Buffer, target Pos, inclusive bool) VimAction {
	if v.PendingOp != 0 {
		start := buf.Cursor
		end := target
		if end.Line < start.Line || (end.Line == start.Line && end.Col < start.Col) {
			start, end = end, start
		}
		if inclusive && end.Col < len(buf.Lines[end.Line]) {
			end.Col = StepColRight(buf.Lines[end.Line], end.Col, 1)
		}
		return v.applyOperatorRange(buf, v.PendingOp, start, end, false)
	}
	if v.Mode == VimVisual || v.Mode == VimVisualBlock {
		if buf.Anchor == nil {
			c := buf.Cursor
			buf.Anchor = &c
		}
		buf.Cursor = target
		buf.Clamp()
		v.ClearPending()
		return VimAction{}
	}
	if v.Mode == VimVisualLine {
		if buf.Anchor == nil {
			a := Pos{Line: buf.Cursor.Line, Col: 0}
			buf.Anchor = &a
		}
		buf.Cursor.Line = clampInt(target.Line, 0, len(buf.Lines)-1)
		if buf.Cursor.Line >= buf.Anchor.Line {
			buf.Anchor.Col = 0
			buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
		} else {
			buf.Anchor.Col = len(buf.Lines[buf.Anchor.Line])
			buf.Cursor.Col = 0
		}
		buf.Clamp()
		v.ClearPending()
		return VimAction{}
	}
	buf.Anchor = nil
	buf.Cursor = target
	buf.Clamp()
	v.ClearPending()
	return VimAction{}
}

func (v *VimState) applyOperatorRange(buf *Buffer, op byte, start, end Pos, linewise bool) VimAction {
	reg := v.SelectedReg
	if reg == 0 {
		reg = '"'
	}
	if start == end {
		if op == 'c' {
			buf.PushUndo()
			buf.coalescingInsert = true // what is typed next is the same change
			buf.Cursor = start
			buf.Anchor = nil
			v.commitDot()
			v.ClearPending()
			v.Mode = VimInsert
			return VimAction{Status: "-- INSERT --"}
		}
		v.ClearPending()
		return VimAction{}
	}
	// Normalize
	if start.Line > end.Line || (start.Line == end.Line && start.Col > end.Col) {
		start, end = end, start
	}
	// Extract text
	buf.Anchor = &start
	buf.Cursor = end
	text := buf.SelectedText(false)

	switch op {
	case 'y':
		clip := v.WriteRegister(reg, text, linewise, true)
		buf.Anchor = nil
		buf.Cursor = start
		buf.Clamp()
		v.ClearPending()
		return VimAction{CopiedText: clip, Status: fmt.Sprintf(`Yanked %d chars -> register "%c`, len(text), reg)}

	case 'd', 'c':
		buf.PushUndo()
		buf.DeleteSelection()
		clip := v.WriteRegister(reg, text, linewise, false)
		v.commitDot()
		v.ClearPending()
		if op == 'c' {
			buf.coalescingInsert = true // what is typed next is the same change: one u takes both back
			v.Mode = VimInsert
			return VimAction{Modified: true, CopiedText: clip, Status: fmt.Sprintf(`Changed (%d chars -> "%c) -- INSERT --`, len(text), reg)}
		}
		return VimAction{Modified: true, CopiedText: clip, Status: fmt.Sprintf(`Deleted %d chars -> register "%c`, len(text), reg)}

	case '>', '<':
		return v.applyLineRangeOperator(buf, op, start.Line, end.Line)
	}
	v.ClearPending()
	return VimAction{}
}

func (v *VimState) applyLinewiseOperator(buf *Buffer, op byte, count int) VimAction {
	startLine := buf.Cursor.Line
	endLine := minInt(len(buf.Lines)-1, startLine+count-1)
	return v.applyLineRangeOperator(buf, op, startLine, endLine)
}

func (v *VimState) applyLineRangeOperator(buf *Buffer, op byte, l1, l2 int) VimAction {
	if l1 > l2 {
		l1, l2 = l2, l1
	}
	l1 = clampInt(l1, 0, len(buf.Lines)-1)
	l2 = clampInt(l2, 0, len(buf.Lines)-1)
	reg := v.SelectedReg
	if reg == 0 {
		reg = '"'
	}
	lineCount := l2 - l1 + 1
	joined := strings.Join(buf.Lines[l1:l2+1], "\n") + "\n"

	switch op {
	case 'y':
		clip := v.WriteRegister(reg, joined, true, true)
		buf.Anchor = nil
		buf.Cursor = Pos{Line: l1, Col: buf.FirstNonBlank(l1)}
		v.ClearPending()
		return VimAction{CopiedText: clip, Status: fmt.Sprintf(`Yanked %d line(s) -> register "%c`, lineCount, reg)}

	case 'd':
		buf.PushUndo()
		clip := v.WriteRegister(reg, joined, true, false)
		if buf.replaceLines(l1, l2+1); len(buf.Lines) == 0 {
			buf.Lines = append(buf.Lines, "")
		}
		buf.Cursor = Pos{Line: clampInt(l1, 0, len(buf.Lines)-1), Col: 0}
		buf.Cursor.Col = buf.FirstNonBlank(buf.Cursor.Line)
		buf.Anchor = nil
		buf.Dirty = true
		v.commitDot()
		v.ClearPending()
		return VimAction{Modified: true, CopiedText: clip, Status: fmt.Sprintf(`Deleted %d line(s) -> register "%c`, lineCount, reg)}

	case 'c':
		buf.PushUndo()
		clip := v.WriteRegister(reg, joined, true, false)
		indent := leadingWhitespace(buf.Lines[l1])
		buf.replaceLines(l1, l2+1, indent)
		buf.Cursor = Pos{Line: l1, Col: len(indent)}
		buf.Anchor = nil
		buf.Dirty = true
		buf.coalescingInsert = true
		v.commitDot()
		v.ClearPending()
		v.Mode = VimInsert
		return VimAction{Modified: true, CopiedText: clip, Status: fmt.Sprintf(`Changed %d line(s) -- INSERT --`, lineCount)}

	case '>':
		unit := buf.IndentUnit()
		buf.PushUndo()
		for l := l1; l <= l2; l++ {
			if buf.Lines[l] != "" {
				buf.Lines[l] = unit + buf.Lines[l]
			}
		}
		buf.Dirty = true
		buf.Anchor = nil
		v.commitDot()
		v.ClearPending()
		return VimAction{Modified: true, Status: fmt.Sprintf("Indented %d line(s)", lineCount)}

	case '<':
		width := 4
		if unit := buf.IndentUnit(); unit != "\t" {
			width = len(unit)
		}
		buf.PushUndo()
		for l := l1; l <= l2; l++ {
			if rest, ok := strings.CutPrefix(buf.Lines[l], "\t"); ok {
				buf.Lines[l] = rest
				continue
			}
			n := 0
			for n < len(buf.Lines[l]) && n < width && buf.Lines[l][n] == ' ' {
				n++
			}
			buf.Lines[l] = buf.Lines[l][n:]
		}
		buf.Dirty = true
		buf.Anchor = nil
		buf.Clamp()
		v.commitDot()
		v.ClearPending()
		return VimAction{Modified: true, Status: fmt.Sprintf("Dedent %d line(s)", lineCount)}
	}
	v.ClearPending()
	return VimAction{}
}

// visualBounds returns the selection as [start, end), including the character under the cursor.
func (v *VimState) visualBounds(buf *Buffer) (Pos, Pos) {
	buf.Clamp()
	buf.clampAnchor()
	start, end := buf.Cursor, buf.Cursor
	if buf.Anchor != nil {
		start = *buf.Anchor
	}
	if start.Line > end.Line || (start.Line == end.Line && start.Col > end.Col) {
		start, end = end, start
	}
	if v.Mode == VimVisualLine {
		return Pos{Line: start.Line}, Pos{Line: end.Line, Col: len(buf.Lines[end.Line])}
	}
	end.Col = StepColRight(buf.Lines[end.Line], end.Col, 1)
	return start, end
}

func (v *VimState) applyVisualOp(buf *Buffer, op byte) VimAction {
	start, end := v.visualBounds(buf)
	linewise := v.Mode == VimVisualLine
	v.Mode = VimNormal
	v.CurrentSeq = nil
	if linewise || start == end && op == 'd' {
		return v.applyLineRangeOperator(buf, op, start.Line, end.Line)
	}
	return v.applyOperatorRange(buf, op, start, end, false)
}

// applyVisualMap rewrites every character of the selection with fn.
func (v *VimState) applyVisualMap(buf *Buffer, fn func(rune) rune, status string) VimAction {
	start, end := v.visualBounds(buf)
	buf.PushUndo()
	for l := start.Line; l <= end.Line; l++ {
		ln := buf.Lines[l]
		from, to := 0, len(ln)
		if l == start.Line {
			from = start.Col
		}
		if l == end.Line {
			to = end.Col
		}
		buf.Lines[l] = ln[:from] + strings.Map(fn, ln[from:to]) + ln[to:]
	}
	buf.Dirty = true
	buf.Anchor = nil
	buf.Cursor = start
	v.Mode = VimNormal
	v.ClearPending()
	return VimAction{Modified: true, Status: status}
}

// pasteOverSelection replaces the visual selection with a register (and yanks the replaced text).
func (v *VimState) pasteOverSelection(buf *Buffer) VimAction {
	reg := v.SelectedReg
	entry, ok := v.ReadRegister(reg)
	if !ok || entry.Text == "" {
		v.Mode = VimNormal
		buf.Anchor = nil
		v.ClearPending()
		return VimAction{Status: "Register is empty"}
	}
	start, end := v.visualBounds(buf)
	linewise := v.Mode == VimVisualLine
	buf.PushUndo()
	a := start
	buf.Anchor, buf.Cursor = &a, end
	replaced := buf.SelectedText(false)
	buf.DeleteSelection()
	text := entry.Text
	switch {
	case linewise:
		text = strings.TrimSuffix(text, "\n")
	case entry.Linewise:
		text = "\n" + text
	}
	ln := buf.Lines[buf.Cursor.Line]
	merged := strings.Split(ln[:buf.Cursor.Col]+text+ln[buf.Cursor.Col:], "\n")
	buf.replaceLines(buf.Cursor.Line, buf.Cursor.Line+1, merged...)
	buf.Anchor = nil
	buf.Dirty = true
	if linewise {
		replaced += "\n"
	}
	clip := v.WriteRegister('"', replaced, linewise, false)
	v.Mode = VimNormal
	v.ClearPending()
	buf.Clamp()
	return VimAction{Modified: true, CopiedText: clip, Status: "Replaced selection"}
}

// joinLines joins `joins` following lines onto the current one.
func (v *VimState) joinLines(buf *Buffer, joins int) VimAction {
	if buf.Cursor.Line+1 >= len(buf.Lines) {
		v.ClearPending()
		return VimAction{}
	}
	buf.PushUndo()
	for j := 0; j < joins && buf.Cursor.Line+1 < len(buf.Lines); j++ {
		cur := buf.Lines[buf.Cursor.Line]
		if next := strings.TrimSpace(buf.Lines[buf.Cursor.Line+1]); next != "" {
			if strings.TrimSpace(cur) != "" {
				cur = strings.TrimRight(cur, " \t") + " "
			}
			buf.Lines[buf.Cursor.Line] = cur + next
		}
		buf.Lines = append(buf.Lines[:buf.Cursor.Line+1], buf.Lines[buf.Cursor.Line+2:]...)
	}
	buf.Dirty = true
	buf.Clamp()
	v.commitDot()
	v.ClearPending()
	return VimAction{Modified: true, Status: "Joined line(s)"}
}

func toggleRune(r rune) rune {
	if unicode.IsUpper(r) {
		return unicode.ToLower(r)
	}
	return unicode.ToUpper(r)
}

// clampAnchor keeps a stale selection anchor inside the buffer and on a rune boundary.
func (b *Buffer) clampAnchor() {
	if b.Anchor == nil {
		return
	}
	a := *b.Anchor
	a.Line = clampInt(a.Line, 0, len(b.Lines)-1)
	ln := b.Lines[a.Line]
	a.Col = clampInt(a.Col, 0, len(ln))
	for a.Col > 0 && a.Col < len(ln) && !utf8.RuneStart(ln[a.Col]) {
		a.Col--
	}
	b.Anchor = &a
}

// stepBack returns the position one character before p (crossing line starts).
func (b *Buffer) stepBack(p Pos) Pos {
	if p.Col > 0 {
		return Pos{Line: p.Line, Col: StepColLeft(b.Lines[p.Line], p.Col, 1)}
	}
	if p.Line > 0 {
		ln := b.Lines[p.Line-1]
		return Pos{Line: p.Line - 1, Col: StepColLeft(ln, len(ln), 1)}
	}
	return p
}

func (v *VimState) pasteFromRegister(buf *Buffer, after bool, count int) VimAction {
	reg := v.SelectedReg
	if reg == 0 {
		reg = '"'
	}
	entry, ok := v.ReadRegister(reg)
	if !ok || entry.Text == "" {
		v.ClearPending()
		return VimAction{Status: fmt.Sprintf(`Register "%c is empty`, reg)}
	}

	buf.PushUndo()
	if entry.Block {
		v.pasteBlock(buf, entry.Text, after, count)
	} else if entry.Linewise {
		rawLines := strings.Split(strings.TrimSuffix(entry.Text, "\n"), "\n")
		var insertLines []string
		for c := 0; c < count; c++ {
			insertLines = append(insertLines, rawLines...)
		}
		insertAt := buf.Cursor.Line
		if after {
			insertAt = buf.Cursor.Line + 1
		}
		buf.replaceLines(insertAt, insertAt, insertLines...)
		buf.Cursor = Pos{Line: insertAt, Col: buf.FirstNonBlank(insertAt)}
		buf.Dirty = true
		buf.Clamp()
	} else {
		repeated := strings.Repeat(entry.Text, count)
		if after {
			buf.Cursor.Col = StepColRight(buf.Lines[buf.Cursor.Line], buf.Cursor.Col, 1)
		}
		// Insert without pushing a duplicate undo snapshot
		cur := buf.Lines[buf.Cursor.Line]
		parts := strings.Split(repeated, "\n")
		before := cur[:buf.Cursor.Col]
		afterStr := cur[buf.Cursor.Col:]
		if len(parts) == 1 {
			buf.Lines[buf.Cursor.Line] = before + parts[0] + afterStr
			buf.Cursor.Col = len(before) + maxInt(0, len(parts[0])-1)
		} else {
			last := parts[len(parts)-1]
			parts[0], parts[len(parts)-1] = before+parts[0], last+afterStr
			buf.replaceLines(buf.Cursor.Line, buf.Cursor.Line+1, parts...)
			buf.Cursor.Line += len(parts) - 1
			buf.Cursor.Col = maxInt(0, len(last)-1)
		}
		buf.Dirty = true
		buf.Clamp()
	}
	v.commitDot()
	v.ClearPending()
	return VimAction{Modified: true, Status: fmt.Sprintf(`Pasted from register "%c`, reg)}
}

// --- Authentic Vim Buffer Motions & Text Objects ---

func charClass(r rune, bigWord bool) int {
	if unicode.IsSpace(r) {
		return 0 // whitespace
	}
	if bigWord || IsWordRune(r) || unicode.Is(unicode.Mn, r) {
		return 1 // keyword
	}
	return 2 // punctuation
}

// classAt returns the class of the rune starting at byte col, and its width in bytes.
func classAt(ln string, col int, bigWord bool) (int, int) {
	r, sz := utf8.DecodeRuneInString(ln[col:])
	return charClass(r, bigWord), sz
}

// classBefore returns the class of the rune ending at byte col, and its width in bytes.
func classBefore(ln string, col int, bigWord bool) (int, int) {
	r, sz := utf8.DecodeLastRuneInString(ln[:col])
	return charClass(r, bigWord), sz
}

func isSpaceAt(ln string, col int) bool {
	cls, _ := classAt(ln, col, false)
	return cls == 0
}

// runEnd returns the byte offset just past the run of same-class runes starting at col.
func runEnd(ln string, col int, bigWord bool) int {
	if col >= len(ln) {
		return len(ln)
	}
	cls, _ := classAt(ln, col, bigWord)
	for col < len(ln) {
		c, sz := classAt(ln, col, bigWord)
		if c != cls {
			break
		}
		col += sz
	}
	return col
}

// runStart returns the byte offset of the start of the same-class run containing the rune at col.
func runStart(ln string, col int, bigWord bool) int {
	cls, _ := classAt(ln, col, bigWord)
	for col > 0 {
		c, sz := classBefore(ln, col, bigWord)
		if c != cls {
			break
		}
		col -= sz
	}
	return col
}

// changeWordEnd is the target of `cw`: the last rune of the current word (then `e` for higher counts).
func (b *Buffer) changeWordEnd(count int, bigWord bool) Pos {
	ln := b.Lines[b.Cursor.Line]
	end := runEnd(ln, b.Cursor.Col, bigWord)
	pos := Pos{Line: b.Cursor.Line, Col: StepColLeft(ln, end, 1)}
	if count > 1 {
		saved := b.Cursor
		b.Cursor = pos
		pos = b.WordEnd(count-1, bigWord)
		b.Cursor = saved
	}
	return pos
}

// FirstNonBlank returns the column index of the first non-whitespace character on line.
func (b *Buffer) FirstNonBlank(lineIdx int) int {
	if lineIdx < 0 || lineIdx >= len(b.Lines) {
		return 0
	}
	ln := b.Lines[lineIdx]
	i := 0
	for i < len(ln) && (ln[i] == ' ' || ln[i] == '\t') {
		i++
	}
	return i
}

// WordForward implements Vim `w` and `W` motions crossing line boundaries.
func (b *Buffer) WordForward(count int, bigWord bool) Pos {
	line, col := b.Cursor.Line, b.Cursor.Col
	for step := 0; step < count; step++ {
		ln := b.Lines[line]
		if col < len(ln) {
			if !isSpaceAt(ln, col) {
				col = runEnd(ln, col, bigWord)
			}
			if col < len(ln) && isSpaceAt(ln, col) {
				col = runEnd(ln, col, bigWord)
			}
		}
		if col >= len(ln) {
			if line+1 >= len(b.Lines) {
				return Pos{Line: line, Col: len(ln)}
			}
			line++
			col = b.FirstNonBlank(line)
		}
	}
	return Pos{Line: line, Col: col}
}

// WordBackward implements Vim `b` and `B` motions crossing line boundaries.
func (b *Buffer) WordBackward(count int, bigWord bool) Pos {
	line, col := b.Cursor.Line, minInt(b.Cursor.Col, len(b.Lines[b.Cursor.Line]))
	for step := 0; step < count; step++ {
		for {
			ln := b.Lines[line]
			for col > 0 {
				cls, sz := classBefore(ln, col, bigWord)
				if cls != 0 {
					break
				}
				col -= sz
			}
			if col > 0 {
				_, sz := classBefore(ln, col, bigWord)
				col = runStart(ln, col-sz, bigWord)
				break
			}
			if line == 0 {
				return Pos{}
			}
			line--
			col = len(b.Lines[line])
			if col == 0 {
				break // an empty line is a word
			}
		}
	}
	return Pos{Line: line, Col: col}
}

// WordEnd implements Vim `e` and `E` motions.
func (b *Buffer) WordEnd(count int, bigWord bool) Pos {
	line, col := b.Cursor.Line, b.Cursor.Col
	for step := 0; step < count; step++ {
		col = StepColRight(b.Lines[line], col, 1)
		for {
			ln := b.Lines[line]
			if col < len(ln) && isSpaceAt(ln, col) {
				col = runEnd(ln, col, bigWord)
			}
			if col < len(ln) {
				break
			}
			if line+1 >= len(b.Lines) {
				return Pos{Line: line, Col: StepColLeft(ln, len(ln), 1)}
			}
			line++
			col = 0
		}
		ln := b.Lines[line]
		col = StepColLeft(ln, runEnd(ln, col, bigWord), 1)
	}
	return Pos{Line: line, Col: col}
}

// MatchingBracket implements Vim `%` jumping between matching (), {}, [].
func (b *Buffer) MatchingBracket() (Pos, bool) {
	line := b.Cursor.Line
	ln := b.Lines[line]
	col := b.Cursor.Col
	if col >= len(ln) {
		col = maxInt(0, len(ln)-1)
	}
	pairs := map[byte]byte{'(': ')', '{': '}', '[': ']', ')': '(', '}': '{', ']': '['}
	isOpen := func(ch byte) bool { return ch == '(' || ch == '{' || ch == '[' }

	// If cursor is not on a bracket, scan forward on current line like real Vim
	foundCol := -1
	for c := col; c < len(ln); c++ {
		if _, ok := pairs[ln[c]]; ok {
			foundCol = c
			break
		}
	}
	if foundCol < 0 {
		return Pos{}, false
	}
	openCh := ln[foundCol]
	matchCh := pairs[openCh]
	dir := 1
	if !isOpen(openCh) {
		dir = -1
	}
	depth := 0
	r, c := line, foundCol
	for r >= 0 && r < len(b.Lines) {
		cur := b.Lines[r]
		for c >= 0 && c < len(cur) {
			if cur[c] == openCh {
				depth++
			} else if cur[c] == matchCh {
				depth--
				if depth == 0 {
					return Pos{Line: r, Col: c}, true
				}
			}
			c += dir
		}
		r += dir
		if r >= 0 && r < len(b.Lines) {
			if dir > 0 {
				c = 0
			} else {
				c = len(b.Lines[r]) - 1
			}
		}
	}
	return Pos{}, false
}

// ParagraphMove implements Vim `{` (-1) and `}` (+1) motions.
func (b *Buffer) ParagraphMove(dir, count int) Pos {
	line := b.Cursor.Line
	for step := 0; step < count; step++ {
		line += dir
		for line > 0 && line < len(b.Lines)-1 && strings.TrimSpace(b.Lines[line]) == "" {
			line += dir
		}
		for line > 0 && line < len(b.Lines)-1 && strings.TrimSpace(b.Lines[line]) != "" {
			line += dir
		}
	}
	line = clampInt(line, 0, len(b.Lines)-1)
	return Pos{Line: line, Col: 0}
}

// TillChar implements Vim `t{ch}` and `T{ch}` motions on the current line.
func (b *Buffer) TillChar(ch rune, forward bool, count int) (Pos, bool) {
	return b.tillCharFrom(ch, forward, count, b.Cursor.Col)
}

// repeatTill implements `;` and `,`: it skips a match directly next to the cursor so it can advance.
func (b *Buffer) repeatTill(ch rune, forward bool, count int) (Pos, bool) {
	ln := b.Lines[b.Cursor.Line]
	from := b.Cursor.Col
	if forward {
		from = StepColRight(ln, from, 1)
	} else {
		from = StepColLeft(ln, from, 1)
	}
	if pos, ok := b.tillCharFrom(ch, forward, count, from); ok {
		return pos, true
	}
	return Pos{}, false
}

func (b *Buffer) tillCharFrom(ch rune, forward bool, count, col int) (Pos, bool) {
	line := b.Cursor.Line
	ln := b.Lines[line]
	found := 0
	if forward {
		for i := StepColRight(ln, col, 1); i < len(ln); i = StepColRight(ln, i, 1) {
			if r, _ := utf8.DecodeRuneInString(ln[i:]); r == ch {
				if found++; found == count {
					return Pos{Line: line, Col: StepColLeft(ln, i, 1)}, true
				}
			}
		}
		return Pos{}, false
	}
	for i := col; i > 0; {
		i = StepColLeft(ln, i, 1)
		if r, _ := utf8.DecodeRuneInString(ln[i:]); r == ch {
			if found++; found == count {
				return Pos{Line: line, Col: StepColRight(ln, i, 1)}, true
			}
		}
	}
	return Pos{}, false
}

// TextObjectRange computes (start, end) exclusive bounds for Vim text objects: iw/aw, i"/a", i'/a', i`/a`, i(/a(, i{/a{, i[/a[.
func (b *Buffer) TextObjectRange(inner bool, obj byte) (Pos, Pos, bool) {
	line := b.Cursor.Line
	ln := b.Lines[line]
	col := clampInt(b.Cursor.Col, 0, maxInt(0, len(ln)-1))

	if obj == 'w' || obj == 'W' {
		if len(ln) == 0 {
			return Pos{}, Pos{}, false
		}
		big := obj == 'W'
		if b.Cursor.Col >= len(ln) {
			col = StepColLeft(ln, len(ln), 1)
		}
		s, e := runStart(ln, col, big), runEnd(ln, col, big)
		if !inner {
			switch {
			case e < len(ln) && isSpaceAt(ln, e):
				e = runEnd(ln, e, big)
			case s > 0:
				// No trailing space: take the leading one, like Vim.
				for s > 0 {
					cls, sz := classBefore(ln, s, big)
					if cls != 0 {
						break
					}
					s -= sz
				}
			}
		}
		return Pos{Line: line, Col: s}, Pos{Line: line, Col: e}, true
	}

	// Quote text objects (", ', `)
	if obj == '"' || obj == '\'' || obj == '`' {
		if len(ln) == 0 {
			return Pos{}, Pos{}, false
		}
		var pairs [][2]int
		open := -1
		for i := 0; i < len(ln); i++ {
			if ln[i] == '\\' && obj != '`' && i+1 < len(ln) {
				i++
				continue
			}
			if ln[i] == obj {
				if open < 0 {
					open = i
				} else {
					pairs = append(pairs, [2]int{open, i})
					open = -1
				}
			}
		}
		left, right := -1, -1
		for _, p := range pairs {
			if col >= p[0] && col <= p[1] {
				left, right = p[0], p[1]
				break
			}
		}
		// If cursor is not inside a pair, find next pair on line like real Vim.
		if left < 0 {
			for _, p := range pairs {
				if p[0] > col {
					left, right = p[0], p[1]
					break
				}
			}
		}
		if left >= 0 && right > left {
			if inner {
				return Pos{Line: line, Col: left + 1}, Pos{Line: line, Col: right}, true
			}
			return Pos{Line: line, Col: left}, Pos{Line: line, Col: right + 1}, true
		}
		return Pos{}, Pos{}, false
	}

	// Bracket pairs: (), {}, []
	var openCh, closeCh byte
	switch obj {
	case '(', ')', 'b':
		openCh, closeCh = '(', ')'
	case '{', '}', 'B':
		openCh, closeCh = '{', '}'
	case '[', ']':
		openCh, closeCh = '[', ']'
	default:
		return Pos{}, Pos{}, false
	}

	// Scan backward for enclosing openCh, then forward for matching closeCh
	depth := 0
	var openPos Pos
	foundOpen := false
	for r := line; r >= 0 && !foundOpen; r-- {
		cur := b.Lines[r]
		c := len(cur) - 1
		if r == line {
			c = minInt(col, len(cur)-1)
		}
		for ; c >= 0; c-- {
			if cur[c] == closeCh && !(r == line && c == col) {
				depth++
			} else if cur[c] == openCh {
				if depth == 0 {
					openPos = Pos{Line: r, Col: c}
					foundOpen = true
					break
				}
				depth--
			}
		}
	}
	if !foundOpen {
		return Pos{}, Pos{}, false
	}

	depth = 0
	for r := openPos.Line; r < len(b.Lines); r++ {
		cur := b.Lines[r]
		c := 0
		if r == openPos.Line {
			c = openPos.Col
		}
		for ; c < len(cur); c++ {
			if cur[c] == openCh {
				depth++
			} else if cur[c] == closeCh {
				depth--
				if depth == 0 {
					if inner {
						return Pos{Line: openPos.Line, Col: openPos.Col + 1}, Pos{Line: r, Col: c}, true
					}
					return openPos, Pos{Line: r, Col: c + 1}, true
				}
			}
		}
	}
	return Pos{}, Pos{}, false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
