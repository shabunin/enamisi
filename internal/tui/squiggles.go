package tui

import (
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/ui"
)

// lineMark is a stretch of a line, from one byte of it up to another, that is drawn with an
// attribute of its own.
type lineMark struct {
	start, end int
	sgr        string
}

// The underline of what is wrong, of what may be, and of what could be written better: wavy and
// of its own colour where the terminal draws that, and a straight one in the colour of the text
// elsewhere, since a terminal that does not know the wavy one may make anything of it.
const (
	underlineError    = "\x1b[4:3m\x1b[58:5:203m"
	underlineWarning  = "\x1b[4:3m\x1b[58:5:214m"
	underlineInfo     = "\x1b[4:3m\x1b[58:5:244m"
	underlineStraight = "\x1b[4m"
)

// underlineEnd ends the underline of a finding.
func underlineEnd() string {
	if ui.Undercurl {
		return "\x1b[24m\x1b[59m"
	}
	return "\x1b[24m"
}

// applyTerminal tells the drawing what the terminal draws, as the settings have it: a wavy
// underline, and colours of 24 bits.
func (a *App) applyTerminal() {
	switch a.Settings.TrueColor {
	case "on":
		ui.TrueColor = true
	case "off":
		ui.TrueColor = false
	default:
		ui.TrueColor = ui.DrawsTrueColor(os.Getenv)
	}
	switch a.Settings.ProblemUnderline {
	case "wavy":
		ui.Undercurl = true
	case "straight", "off":
		ui.Undercurl = false
	default:
		ui.Undercurl = ui.DrawsUndercurl(os.Getenv)
	}
}

// problemMarks are the stretches of a line that its findings are about. What is wrong and what may
// be are marked on every line; a suggestion only where it is told, on the line of the cursor.
func (a *App) problemMarks(raw string, found []analysis.Diagnostic, cursorLine bool) []lineMark {
	if len(found) == 0 || a.Settings.ProblemUnderline == "off" {
		return nil
	}
	// The gravest last: it is the one that shows where two are about the same place.
	found = slices.Clone(found)
	slices.SortStableFunc(found, func(x, y analysis.Diagnostic) int {
		return severityRank(y.Severity) - severityRank(x.Severity)
	})
	var marks []lineMark
	for _, d := range found {
		sgr := underlineWarning
		switch d.Severity {
		case analysis.SevError:
			sgr = underlineError
		case analysis.SevInfo:
			if !cursorLine {
				continue
			}
			sgr = underlineInfo
		}
		if !ui.Undercurl {
			sgr = underlineStraight
		}
		if start, end := problemSpan(raw, d.Col-1, d.EndCol-1); end > start {
			marks = append(marks, lineMark{start, end, sgr})
		}
	}
	return marks
}

// problemSpan is the stretch of a line that a finding at a byte of it is about: up to where the
// finding says it ends, or else the name there with what it is chosen from, os.Remove, or else
// the sign there with the name after it, %d or &x. A finding that has no place on the line, or
// one in the blanks, is about the whole of what is written on it.
func problemSpan(raw string, start, end int) (int, int) {
	text := strings.TrimRight(raw, " \t")
	if start < 0 || start >= len(text) || raw[start] == ' ' || raw[start] == '\t' {
		return len(text) - len(strings.TrimLeft(text, " \t")), len(text)
	}
	if end > start {
		return start, min(end, len(text))
	}
	named := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= utf8.RuneSelf
	}
	end = start
	if !named(text[start]) {
		_, size := utf8.DecodeRuneInString(text[start:])
		end = start + size
		if !strings.ContainsRune("%&*!-+~^@$", rune(text[start])) {
			return start, end // a bracket, a quote: the sign alone
		}
	}
	from := end
	for end < len(text) && named(text[end]) {
		end++
		if from == start && end+1 < len(text) && text[end] == '.' && named(text[end+1]) {
			end++
		}
	}
	return start, end
}

// marksOfRunes turns the marks of a line into the attribute of each of its runes as they are
// drawn, by the function that maps a byte of the line to one of them. It is nil without marks.
func marksOfRunes(marks []lineMark, runes int, mapCol func(int) int) []string {
	if len(marks) == 0 {
		return nil
	}
	out := make([]string, runes)
	for _, m := range marks {
		for k := max(mapCol(m.start), 0); k < mapCol(m.end) && k < runes; k++ {
			out[k] = m.sgr
		}
	}
	return out
}
