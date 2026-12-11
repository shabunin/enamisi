package vimperator

import (
	"unicode"
)

// HintAction describes what happens when a Vimperator jump hint is selected.
type HintAction string

const (
	ActionFocusPanel   HintAction = "focus-panel"
	ActionClickTab     HintAction = "click-tab"
	ActionClickButton  HintAction = "click-button"
	ActionOpenExplorer HintAction = "open-explorer"
	ActionRunTarget    HintAction = "run-target"
	ActionDebugTarget  HintAction = "debug-target"
	ActionBenchTarget  HintAction = "bench-target"
	ActionRaceTarget   HintAction = "race-target"
	ActionJumpCode     HintAction = "jump-code"
	ActionJumpCodeDef  HintAction = "jump-code-def"
	ActionJumpLine     HintAction = "jump-line"
	ActionBottomTab    HintAction = "bottom-tab"
)

// HintTarget represents a clickable/jumpable target overlaid with a jump badge.
type HintTarget struct {
	Label      string
	Row        int
	Col        int
	Action     HintAction
	Payload    string
	Line       int
	CodeCol    int
	DisplayCol int
	Symbol     string
	IsCode     bool
	IsLine     bool
}

// CodeToken represents an extracted identifier symbol on a visible source line.
type CodeToken struct {
	Symbol     string
	RawCol     int // 0-indexed byte offset in original line
	DisplayCol int // 0-indexed visual column after expanding tabs to 4 spaces
}

// Ergonomic alphabet (home-row first, then comfortable reach keys) supporting up to 400 prefix-free 2-char labels.
var hintAlphabet = []byte{
	'a', 's', 'd', 'f', 'g', 'h', 'j', 'k', 'l',
	'e', 'w', 'r', 'u', 'i', 'o',
	'n', 'm', 'c', 'v', 'q',
}

var skippedGoKeywords = map[string]bool{
	"package": true, "import": true, "func": true, "return": true, "type": true,
	"struct": true, "interface": true, "var": true, "const": true, "if": true,
	"else": true, "for": true, "range": true, "switch": true, "case": true,
	"default": true, "go": true, "defer": true, "select": true, "chan": true,
	"map": true, "break": true, "continue": true, "fallthrough": true, "goto": true,
	"nil": true, "true": true, "false": true, "_": true,
}

// ExtractVisibleCodeTokens scans a source line (skipping comments and string/rune literals)
// and returns every meaningful code identifier with both raw buffer col and tab-expanded display col.
func ExtractVisibleCodeTokens(line string) []CodeToken {
	var tokens []CodeToken
	dispCol := 0
	i := 0
	n := len(line)
	lastBadgeEnd := -100

	for i < n {
		ch := line[i]
		// Tab expands to 4 display columns (matches tui.HighlightGoLine)
		if ch == '\t' {
			dispCol += 4
			i++
			continue
		}
		// Line comment // stops scanning
		if ch == '/' && i+1 < n && line[i+1] == '/' {
			break
		}
		// Skip double-quoted string literal
		if ch == '"' {
			i++
			dispCol++
			for i < n {
				if line[i] == '\\' && i+1 < n {
					i += 2
					dispCol += 2
					continue
				}
				if line[i] == '"' {
					i++
					dispCol++
					break
				}
				if line[i] == '\t' {
					dispCol += 4
				} else {
					dispCol++
				}
				i++
			}
			continue
		}
		// Skip raw backtick string literal
		if ch == '`' {
			i++
			dispCol++
			for i < n && line[i] != '`' {
				if line[i] == '\t' {
					dispCol += 4
				} else {
					dispCol++
				}
				i++
			}
			if i < n {
				i++
				dispCol++
			}
			continue
		}
		// Skip rune literal
		if ch == '\'' {
			i++
			dispCol++
			for i < n {
				if line[i] == '\\' && i+1 < n {
					i += 2
					dispCol += 2
					continue
				}
				if line[i] == '\'' {
					i++
					dispCol++
					break
				}
				i++
				dispCol++
			}
			continue
		}

		// Identifier token
		if isIdentStart(ch) {
			rawStart := i
			dispStart := dispCol
			for i < n && isIdentPart(line[i]) {
				i++
				dispCol++
			}
			word := line[rawStart:i]
			if !skippedGoKeywords[word] && dispStart >= lastBadgeEnd+3 {
				tokens = append(tokens, CodeToken{
					Symbol:     word,
					RawCol:     rawStart,
					DisplayCol: dispStart,
				})
				lastBadgeEnd = dispStart
			}
			continue
		}

		i++
		dispCol++
	}
	return tokens
}

func isIdentStart(b byte) bool {
	return unicode.IsLetter(rune(b)) || b == '_'
}

func isIdentPart(b byte) bool {
	return unicode.IsLetter(rune(b)) || unicode.IsDigit(rune(b)) || b == '_'
}

// GenerateLabels creates prefix-free hint labels so no label is a prefix of another.
// Prioritizes home-row letters and scales smoothly up to 400 visible targets.
func GenerateLabels(count int) []string {
	if count <= 0 {
		return nil
	}
	n := len(hintAlphabet)
	if count <= n {
		out := make([]string, count)
		for i := 0; i < count; i++ {
			out[i] = string(hintAlphabet[i])
		}
		return out
	}

	// Reserve enough prefix letters for 2-char labels so remaining single letters stay prefix-free.
	twoCharGroups := (count - n + (n - 2)) / (n - 1)
	if twoCharGroups > n {
		twoCharGroups = n
	}
	singleCount := n - twoCharGroups

	out := make([]string, 0, count)
	for i := 0; i < singleCount && len(out) < count; i++ {
		out = append(out, string(hintAlphabet[i]))
	}
	for g := singleCount; g < n && len(out) < count; g++ {
		for s := 0; s < n && len(out) < count; s++ {
			out = append(out, string([]byte{hintAlphabet[g], hintAlphabet[s]}))
		}
	}
	return out
}

// AssignLabels assigns prefix-free alphabetic labels to code/UI targets while preserving
// pre-assigned numeric line labels (1, 2, 3, ...) on editor line targets.
func AssignLabels(targets []HintTarget) []HintTarget {
	alphaCount := 0
	for _, t := range targets {
		if !t.IsLine || t.Label == "" {
			alphaCount++
		}
	}
	labels := GenerateLabels(alphaCount)
	out := make([]HintTarget, 0, len(targets))
	li := 0
	for _, t := range targets {
		if t.IsLine && t.Label != "" {
			out = append(out, t)
			continue
		}
		if li >= len(labels) {
			continue
		}
		t.Label = labels[li]
		li++
		out = append(out, t)
	}
	return out
}

// FilterByPrefix returns all targets whose label starts with prefix and any exact match.
func FilterByPrefix(targets []HintTarget, prefix string) (matches []HintTarget, exact *HintTarget) {
	for i := range targets {
		t := targets[i]
		if t.Label == prefix {
			cp := t
			exact = &cp
			matches = append(matches, t)
		} else if len(prefix) < len(t.Label) && t.Label[:len(prefix)] == prefix {
			matches = append(matches, t)
		}
	}
	return matches, exact
}
