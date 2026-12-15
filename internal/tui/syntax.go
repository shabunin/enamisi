package tui

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/cbuild"
)

var cSyntaxKeywords = map[string]bool{
	"auto": true, "break": true, "case": true, "const": true, "continue": true,
	"default": true, "do": true, "else": true, "enum": true, "extern": true,
	"for": true, "goto": true, "if": true, "inline": true, "register": true,
	"return": true, "sizeof": true, "static": true, "struct": true, "switch": true,
	"typedef": true, "union": true, "volatile": true, "while": true, "NULL": true,
	"true": true, "false": true,
}

var cSyntaxTypes = map[string]bool{
	"void": true, "char": true, "short": true, "int": true, "long": true,
	"float": true, "double": true, "signed": true, "unsigned": true, "bool": true,
	"size_t": true, "ssize_t": true, "int8_t": true, "int16_t": true, "int32_t": true,
	"int64_t": true, "uint8_t": true, "uint16_t": true, "uint32_t": true, "uint64_t": true,
	"uintptr_t": true, "FILE": true,
}

var pySyntaxKeywords = map[string]bool{
	"False": true, "None": true, "True": true, "and": true, "as": true, "assert": true,
	"async": true, "await": true, "break": true, "class": true, "continue": true,
	"def": true, "del": true, "elif": true, "else": true, "except": true, "finally": true,
	"for": true, "from": true, "global": true, "if": true, "import": true, "in": true,
	"is": true, "lambda": true, "nonlocal": true, "not": true, "or": true, "pass": true,
	"raise": true, "return": true, "try": true, "while": true, "with": true, "yield": true,
	"self": true,
}

var pySyntaxTypes = map[string]bool{
	"int": true, "float": true, "str": true, "bool": true, "list": true, "dict": true,
	"set": true, "tuple": true, "bytes": true, "object": true, "Exception": true,
	"print": true, "len": true, "range": true, "enumerate": true, "zip": true, "sum": true,
}

var asmSyntaxOpcodes = map[string]bool{
	"mov": true, "movq": true, "movl": true, "movb": true, "movzx": true, "movsx": true,
	"lea": true, "leaq": true, "add": true, "addq": true, "sub": true, "subq": true,
	"imul": true, "mul": true, "idiv": true, "div": true, "inc": true, "dec": true,
	"neg": true, "not": true, "and": true, "or": true, "xor": true, "xorq": true,
	"shl": true, "shr": true, "sar": true, "rol": true, "ror": true,
	"cmp": true, "cmpq": true, "test": true, "jmp": true, "je": true, "jne": true,
	"jz": true, "jnz": true, "jg": true, "jge": true, "jl": true, "jle": true,
	"ja": true, "jae": true, "jb": true, "jbe": true, "call": true, "ret": true,
	"push": true, "pushq": true, "pop": true, "popq": true, "syscall": true, "int": true,
	"nop": true, "hlt": true, "leave": true, "enter": true, "cdq": true, "cqo": true,
	"ldr": true, "str": true, "bl": true, "b": true, "beq": true, "bne": true, "svc": true,
}

var asmSyntaxRegs = map[string]bool{
	"rax": true, "eax": true, "ax": true, "al": true, "ah": true,
	"rbx": true, "ebx": true, "bx": true, "bl": true,
	"rcx": true, "ecx": true, "cx": true, "cl": true,
	"rdx": true, "edx": true, "dx": true, "dl": true,
	"rsi": true, "esi": true, "si": true, "rdi": true, "edi": true, "di": true,
	"rsp": true, "esp": true, "sp": true, "rbp": true, "ebp": true, "bp": true,
	"rip": true, "eip": true, "rflags": true,
	"r8": true, "r9": true, "r10": true, "r11": true, "r12": true, "r13": true, "r14": true, "r15": true,
	"r8d": true, "r9d": true, "r10d": true, "r11d": true, "r12d": true, "r13d": true, "r14d": true, "r15d": true,
	"xmm0": true, "xmm1": true, "xmm2": true, "xmm3": true,
	"x0": true, "x1": true, "x2": true, "x3": true, "x4": true, "x8": true, "lr": true, "xzr": true,
}

var asmSyntaxDirectives = map[string]bool{
	"section": true, "global": true, "globl": true, "extern": true, "text": true,
	"data": true, "bss": true, "rodata": true, "db": true, "dw": true, "dd": true, "dq": true,
	"resb": true, "resw": true, "resd": true, "resq": true, "equ": true, "set": true,
	"asciz": true, "ascii": true, "string": true, "quad": true, "long": true, "byte": true,
	"align": true, "intel_syntax": true, "bits": true, "qword": true, "dword": true, "ptr": true,
}

// highlightLine is a line of a file as it is drawn: in the colours of its language and of what
// its names denote, where that is known, with the cursor, the selection, what is searched for,
// and the marks under what its findings are about.
func highlightLine(filePath, raw string, selStart, selEnd, tokStart, tokEnd int, matchWord string, cursorCol int, showCursor bool, findQuery string, inlineHints map[int]InlineHint, sem []analysis.SemToken, marks []lineMark) string {
	lang := analysis.DetectLang(filePath)
	if cbuild.IsBuildFile(filePath) {
		lang = langBuild
	}
	if lang == analysis.LangGo {
		return highlightGoLine(raw, selStart, selEnd, tokStart, tokEnd, matchWord, cursorCol, showCursor, findQuery, inlineHints, sem, marks)
	}
	if lang == analysis.LangOther {
		return highlightGoLine(raw, selStart, selEnd, tokStart, tokEnd, matchWord, cursorCol, showCursor, findQuery, inlineHints, nil, marks)
	}
	return highlightMultiLangLine(lang, filePath, raw, selStart, selEnd, tokStart, tokEnd, matchWord, cursorCol, showCursor, findQuery, inlineHints, sem, marks)
}

// longLine is the length in bytes from which a line is colored only where a pane shows it.
const longLine = 4096

// highlightVisible is highlightLine for a pane that shows width columns of a line, from column
// scrollLeft on. It returns the colored text and how many of its columns come before the first
// one shown. Of a long line only the part that is shown is colored: a minified file is one line
// of megabytes, and to color all of it for every key that is typed takes longer than the key.
func highlightVisible(filePath, raw string, scrollLeft, width, selStart, selEnd, tokStart, tokEnd int, matchWord string, cursorCol int, showCursor bool, findQuery string, inlineHints map[int]InlineHint, sem []analysis.SemToken, marks []lineMark) (styled string, skip int) {
	if len(raw) <= longLine {
		return highlightLine(filePath, raw, selStart, selEnd, tokStart, tokEnd, matchWord, cursorCol, showCursor, findQuery, inlineHints, sem, marks), scrollLeft
	}
	lo, hi, skip := visiblePart(raw, scrollLeft, width, currentTabWidth())
	part := raw[lo:hi]
	// Columns of the line, as columns of the part: -1 for what the part has nothing of.
	span := func(start, end int) (int, int) {
		if start < 0 || end < lo || start > hi {
			return -1, -1
		}
		return max(start, lo) - lo, min(end, hi) - lo
	}
	selStart, selEnd = span(selStart, selEnd)
	tokStart, tokEnd = span(tokStart, tokEnd)
	if cursorCol < lo || cursorCol > hi {
		showCursor = false
	}
	cursorCol = min(max(cursorCol-lo, 0), len(part))
	var hints map[int]InlineHint
	for col, h := range inlineHints {
		if col >= lo && col < hi {
			if hints == nil {
				hints = make(map[int]InlineHint)
			}
			hints[col-lo] = h
		}
	}
	var names []analysis.SemToken
	for _, tok := range sem {
		if tok.Col >= lo && tok.Col+len(tok.Name) <= hi {
			tok.Col -= lo
			names = append(names, tok)
		}
	}
	var under []lineMark
	for _, m := range marks {
		if start, end := span(m.start, m.end); end > start {
			under = append(under, lineMark{start, end, m.sgr})
		}
	}
	return highlightLine(filePath, part, selStart, selEnd, tokStart, tokEnd, matchWord, cursorCol, showCursor, findQuery, hints, names, under), skip
}

// visiblePart tells which bytes of a long line a pane has to color to show width columns of it
// from column scrollLeft on, and how many columns of that part come before the first one shown.
// The part begins a little before what is shown, and outside a string where that is near: text
// colored from the middle of a string has every string after it taken for what is between two.
func visiblePart(raw string, scrollLeft, width, tw int) (lo, hi, skip int) {
	const before, after, farQuote = 256, 256, 64 << 10
	first, firstCol := byteAtDisplayCol(raw, scrollLeft, tw)
	lo = max(first-before, 0)
	for lo > 0 && !utf8.RuneStart(raw[lo]) {
		lo--
	}
	if open := openQuote(raw, lo); open >= 0 && lo-open <= farQuote {
		lo = open
	}
	hi = first + displayColToByteCol(raw[first:], width+after, tw)
	// A wide letter may begin a column before the first one shown.
	skip = byteColToDisplayCol(raw[lo:], first-lo, tw) + scrollLeft - firstCol
	return lo, hi, skip
}

// openQuote returns where the string that holds byte at of a line begins, or -1 if it is in none.
func openQuote(raw string, at int) int {
	s := raw[:at]
	for i := 0; i < len(s); i++ {
		for i < len(s) && !quoteByte[s[i]] {
			i++
		}
		if i == len(s) {
			break
		}
		open, quote := i, s[i]
		for i++; i < len(s) && s[i] != quote; i++ {
			if s[i] == '\\' && quote != '`' {
				i++
			}
		}
		if i >= len(s) {
			return open
		}
	}
	return -1
}

var quoteByte = [256]bool{'"': true, '\'': true, '`': true}

func highlightMultiLangLine(lang analysis.Lang, filePath, raw string, selStart, selEnd, tokStart, tokEnd int, matchWord string, cursorCol int, showCursor bool, findQuery string, inlineHints map[int]InlineHint, sem []analysis.SemToken, marks []lineMark) string {
	th := currentTheme()
	tw := currentTabWidth()
	expanded := strings.ReplaceAll(raw, "\t", currentTabSpaces())
	if expanded == "" {
		if showCursor {
			return th.CursorBgFg + " \x1b[0m"
		}
		if selStart >= 0 && selEnd >= selStart {
			return th.SelBg + " \x1b[0m"
		}
		return ""
	}

	mapCol := func(orig int) int {
		return mapByteColToExpandedRuneIdx(raw, orig, tw)
	}

	expSelStart, expSelEnd := -1, -1
	if selStart >= 0 && selEnd > selStart {
		expSelStart = mapCol(selStart)
		expSelEnd = mapCol(selEnd)
	}
	expTokStart, expTokEnd := -1, -1
	if tokStart >= 0 && tokEnd > tokStart {
		expTokStart = mapCol(tokStart)
		expTokEnd = mapCol(tokEnd)
	}
	expCursor := -1
	if showCursor {
		expCursor = mapCol(cursorCol)
	}

	runes := []rune(expanded)
	fg := make([]string, len(runes))
	for i := range fg {
		fg[i] = th.Ident
	}

	switch lang {
	case analysis.LangC:
		colorizeCLine(runes, fg)
	case analysis.LangPython:
		colorizePythonLine(runes, fg)
	case analysis.LangASM:
		colorizeAsmLine(runes, fg, analysis.KnownAsmSyntax(filePath))
	case langBuild:
		colorizeBuildLine(runes, fg)
	}
	colorizeNames(raw, fg, sem, mapCol)

	return composeHighlightedRunesEx(expanded, runes, fg, expSelStart, expSelEnd, expTokStart, expTokEnd, matchWord, expCursor, showCursor, findQuery, inlineHints, marksOfRunes(marks, len(runes), mapCol))
}

// langBuild is the language of makefiles and CMakeLists.txt, for highlighting.
const langBuild analysis.Lang = "build"

// needsTabs reports whether a file must be indented with tabs, as recipes of make must.
func needsTabs(file string) bool {
	return cbuild.IsBuildFile(file) && filepath.Base(file) != "CMakeLists.txt" && filepath.Ext(file) != ".cmake"
}

var (
	reBuildTarget  = regexp.MustCompile(`^[^\s#=$][^#=$]*?::?(?:\s|$)`)
	reBuildAssign  = regexp.MustCompile(`^(?:export |override )?[\w.-]+\s*(?:[:+?!]|::)?=`)
	reBuildCommand = regexp.MustCompile(`^\s*(?:-?include|ifeq|ifneq|ifdef|ifndef|else|endif|define|endef|export|vpath)\b|^\s*\w+\s*\(`)
	reBuildString  = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	reBuildVar     = regexp.MustCompile(`\$(?:\([^()]*\)|\{[^{}]*\}|<[^<>]*>|[@<^+*?%])`)
	reBuildComment = regexp.MustCompile(`(?:^|\s)#.*$`)
)

func colorizeBuildLine(runes []rune, fg []string) {
	th := currentTheme()
	line := string(runes)
	paint := func(re *regexp.Regexp, color string) bool {
		spans := re.FindAllStringIndex(line, -1)
		for _, m := range spans {
			from := utf8.RuneCountInString(line[:m[0]])
			for i := range utf8.RuneCountInString(line[m[0]:m[1]]) {
				if runes[from+i] != '(' || re != reBuildCommand {
					fg[from+i] = color
				}
			}
		}
		return len(spans) > 0
	}
	if !paint(reBuildAssign, th.Type) {
		paint(reBuildTarget, th.Func)
	}
	paint(reBuildCommand, th.Keyword)
	paint(reBuildString, th.String)
	paint(reBuildVar, th.Upper)
	paint(reBuildComment, th.Comment)
}

func colorizeCLine(runes []rune, fg []string) {
	th := currentTheme()
	trimmed := strings.TrimSpace(string(runes))
	if strings.HasPrefix(trimmed, "#") {
		for i := range fg {
			fg[i] = th.Preproc
		}
		return
	}
	i := 0
	for i < len(runes) {
		if runes[i] == '/' && i+1 < len(runes) && runes[i+1] == '/' {
			for j := i; j < len(runes); j++ {
				fg[j] = th.Comment
			}
			break
		}
		if runes[i] == '/' && i+1 < len(runes) && runes[i+1] == '*' {
			for i < len(runes) {
				fg[i] = th.Comment
				if runes[i] == '*' && i+1 < len(runes) && runes[i+1] == '/' {
					fg[i+1] = th.Comment
					i += 2
					break
				}
				i++
			}
			continue
		}
		if runes[i] == '"' || runes[i] == '\'' {
			q := runes[i]
			fg[i] = th.String
			i++
			for i < len(runes) {
				fg[i] = th.String
				if runes[i] == '\\' && i+1 < len(runes) {
					i++
					fg[i] = th.String
					i++
					continue
				}
				if runes[i] == q {
					i++
					break
				}
				i++
			}
			continue
		}
		if unicode.IsDigit(runes[i]) && (i == 0 || !unicode.IsLetter(runes[i-1])) {
			for i < len(runes) && (unicode.IsDigit(runes[i]) || runes[i] == '.' || runes[i] == 'x' || runes[i] == 'X' || (runes[i] >= 'a' && runes[i] <= 'f') || (runes[i] >= 'A' && runes[i] <= 'F') || runes[i] == 'u' || runes[i] == 'U' || runes[i] == 'l' || runes[i] == 'L') {
				fg[i] = th.Number
				i++
			}
			continue
		}
		if unicode.IsLetter(runes[i]) || runes[i] == '_' {
			start := i
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) || runes[i] == '_') {
				i++
			}
			word := string(runes[start:i])
			color := th.Ident
			if cSyntaxKeywords[word] {
				color = th.Keyword
			} else if cSyntaxTypes[word] {
				color = th.Type
			} else if i < len(runes) && runes[i] == '(' {
				color = th.Func
			} else if len(word) > 1 && word == strings.ToUpper(word) {
				color = th.Upper
			}
			for j := start; j < i; j++ {
				fg[j] = color
			}
			continue
		}
		i++
	}
}

func colorizePythonLine(runes []rune, fg []string) {
	th := currentTheme()
	i := 0
	for i < len(runes) {
		if runes[i] == '#' {
			for j := i; j < len(runes); j++ {
				fg[j] = th.Comment
			}
			break
		}
		if runes[i] == '@' && (i == 0 || unicode.IsSpace(runes[i-1])) {
			for i < len(runes) && !unicode.IsSpace(runes[i]) {
				fg[i] = th.Number
				i++
			}
			continue
		}
		if runes[i] == '"' || runes[i] == '\'' {
			q := runes[i]
			fg[i] = th.String
			i++
			for i < len(runes) {
				fg[i] = th.String
				if runes[i] == '\\' && i+1 < len(runes) {
					i++
					fg[i] = th.String
					i++
					continue
				}
				if runes[i] == q {
					i++
					break
				}
				i++
			}
			continue
		}
		if unicode.IsDigit(runes[i]) && (i == 0 || !unicode.IsLetter(runes[i-1])) {
			for i < len(runes) && (unicode.IsDigit(runes[i]) || runes[i] == '.' || runes[i] == '_') {
				fg[i] = th.Number
				i++
			}
			continue
		}
		if unicode.IsLetter(runes[i]) || runes[i] == '_' {
			start := i
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) || runes[i] == '_') {
				i++
			}
			word := string(runes[start:i])
			color := th.Ident
			if pySyntaxKeywords[word] {
				color = th.Keyword
			} else if pySyntaxTypes[word] {
				color = th.Type
			} else if i < len(runes) && runes[i] == '(' {
				color = th.Func
			} else if len(word) > 0 && unicode.IsUpper(rune(word[0])) {
				color = th.Upper
			}
			for j := start; j < i; j++ {
				fg[j] = color
			}
			continue
		}
		i++
	}
}

// colorizeAsmLine colors a line of assembly as its dialect reads it: what starts a comment, and
// whether # is a number (ARM), a line of the C preprocessor (.S files, Go) or a comment.
func colorizeAsmLine(runes []rune, fg []string, syn analysis.AsmSyntax) {
	th := currentTheme()
	comment := []rune(syn.Comment())
	at := func(i int, s []rune) bool {
		if i+len(s) > len(runes) {
			return false
		}
		for k, r := range s {
			if runes[i+k] != r {
				return false
			}
		}
		return true
	}
	paint := func(from, to int, color string) {
		for j := from; j < to && j < len(fg); j++ {
			fg[j] = color
		}
	}
	nasm := syn.Dialect == analysis.AsmNASM || syn.Dialect == analysis.AsmMASM
	first := 0
	for first < len(runes) && (runes[first] == ' ' || runes[first] == '\t') {
		first++
	}
	i := 0
	if first < len(runes) && runes[first] == '#' && (syn.Cpp || syn.Dialect == analysis.AsmGo) {
		j := first + 1
		for j < len(runes) && runes[j] == ' ' {
			j++
		}
		k := j
		for k < len(runes) && unicode.IsLetter(runes[k]) {
			k++
		}
		if asmCppDirectives[string(runes[j:k])] {
			paint(first, k, th.Preproc)
			i = k
		}
	}
	for i < len(runes) {
		switch {
		case at(i, comment) && (comment[0] != '#' || !syn.Cpp || i != first || !asmCppLine(runes[i:])),
			!nasm && at(i, []rune("//")),
			runes[i] == '#' && i == 0 && !syn.Cpp && syn.Dialect == analysis.AsmGNU:
			paint(i, len(runes), th.Comment)
			return
		case !nasm && at(i, []rune("/*")):
			end := len(runes)
			for k := i + 2; k+1 < len(runes); k++ {
				if runes[k] == '*' && runes[k+1] == '/' {
					end = k + 2
					break
				}
			}
			paint(i, end, th.Comment)
			i = end
			continue
		case runes[i] == '#':
			// An immediate on ARM: #42, #-1, #:lo12:sym
			start := i
			i++
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) || runes[i] == '_' || runes[i] == '-' || runes[i] == ':') {
				i++
			}
			paint(start, i, th.Number)
			continue
		}
		if runes[i] == '"' || runes[i] == '\'' {
			q := runes[i]
			fg[i] = th.String
			i++
			for i < len(runes) {
				fg[i] = th.String
				if runes[i] == '\\' && i+1 < len(runes) {
					i++
					fg[i] = th.String
				} else if runes[i] == q {
					i++
					break
				}
				i++
			}
			continue
		}
		// AT&T register (%rax), or a directive of NASM's preprocessor (%define)
		if runes[i] == '%' {
			start := i
			i++
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) || runes[i] == '_') {
				i++
			}
			color := "\x1b[1m" + th.Type
			if nasm {
				color = th.Preproc
			}
			paint(start, i, color)
			continue
		}
		if runes[i] == '$' {
			start := i
			i++
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) || runes[i] == '_' || runes[i] == '-') {
				i++
			}
			paint(start, i, th.Number)
			continue
		}
		// Directives (.text, .globl, .equ) or local labels (.loop:)
		if runes[i] == '.' && syn.Dialect != analysis.AsmGo {
			start := i
			i++
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) || runes[i] == '_') {
				i++
			}
			word := strings.ToLower(string(runes[start+1 : i]))
			color := th.Preproc
			if i < len(runes) && runes[i] == ':' {
				color = "\x1b[1m" + th.Upper
				i++
			} else if !asmSyntaxDirectives[word] {
				color = th.Upper
			}
			paint(start, i, color)
			continue
		}
		if unicode.IsDigit(runes[i]) && (i == 0 || !unicode.IsLetter(runes[i-1])) {
			for i < len(runes) && (unicode.IsDigit(runes[i]) || runes[i] == 'x' || runes[i] == 'X' || (runes[i] >= 'a' && runes[i] <= 'f') || (runes[i] >= 'A' && runes[i] <= 'F') || runes[i] == 'h') {
				fg[i] = th.Number
				i++
			}
			continue
		}
		if unicode.IsLetter(runes[i]) || runes[i] == '_' || runes[i] == '·' {
			start := i
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) || runes[i] == '_' || runes[i] == '·' || runes[i] == '<' && i+1 < len(runes) && runes[i+1] == '>') {
				if runes[i] == '<' {
					i++
				}
				i++
			}
			word := string(runes[start:i])
			lower := strings.ToLower(word)
			color := th.Ident
			switch {
			case i < len(runes) && runes[i] == ':':
				color = "\x1b[1m" + th.Upper
				i++
			case syn.Dialect == analysis.AsmGo && goAsmDirectives[word]:
				color = th.Preproc
			case syn.Dialect == analysis.AsmGo && goAsmPseudoRegs[word]:
				color = "\x1b[1m" + th.Type
			case asmSyntaxOpcodes[lower]:
				color = "\x1b[1m" + th.Keyword
			case asmSyntaxRegs[lower]:
				color = "\x1b[1m" + th.Type
			case asmSyntaxDirectives[lower]:
				color = th.Preproc
			}
			paint(start, i, color)
			continue
		}
		i++
	}
}

// The directives of the C preprocessor, which .S files and the Go assembler go through.
var asmCppDirectives = map[string]bool{"include": true, "define": true, "undef": true, "if": true, "ifdef": true,
	"ifndef": true, "elif": true, "else": true, "endif": true, "error": true, "line": true, "pragma": true}

// asmCppLine reports whether line, which starts with #, is one of the preprocessor.
func asmCppLine(line []rune) bool {
	j := 1
	for j < len(line) && line[j] == ' ' {
		j++
	}
	k := j
	for k < len(line) && unicode.IsLetter(line[k]) {
		k++
	}
	return asmCppDirectives[string(line[j:k])]
}

var (
	goAsmDirectives = map[string]bool{"TEXT": true, "DATA": true, "GLOBL": true, "PCDATA": true, "FUNCDATA": true,
		"NOSPLIT": true, "NOFRAME": true, "RODATA": true, "NOPTR": true, "DUPOK": true, "WRAPPER": true, "TOPFRAME": true,
		"ABIInternal": true, "ABI0": true}
	goAsmPseudoRegs = map[string]bool{"FP": true, "SB": true, "SP": true, "PC": true}
)

func composeHighlightedRunesEx(
	expanded string,
	runes []rune,
	fg []string,
	expSelStart, expSelEnd int,
	expTokStart, expTokEnd int,
	matchWord string,
	expCursor int,
	showCursor bool,
	findQuery string,
	inlineHints map[int]InlineHint,
	under []string, // the underline of each rune that has one, or nil
) string {
	th := currentTheme()
	findBg := make([]bool, len(runes))
	if findQuery != "" {
		lowerLine := strings.ToLower(expanded)
		lowerQ := strings.ToLower(findQuery)
		off := 0
		for {
			idx := strings.Index(lowerLine[off:], lowerQ)
			if idx < 0 {
				break
			}
			rStart := utf8.RuneCountInString(lowerLine[:off+idx])
			rLen := utf8.RuneCountInString(lowerQ)
			for k := rStart; k < rStart+rLen && k < len(findBg); k++ {
				findBg[k] = true
			}
			off += idx + len(lowerQ)
			if off >= len(lowerLine) {
				break
			}
		}
	}

	// Highlight whole-word occurrences of the active cursor token softly across the pane
	var occBg []bool
	if len(matchWord) >= 2 && len(inlineHints) == 0 {
		occBg = make([]bool, len(runes))
		isID := func(r rune) bool {
			return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
		}
		for i := 0; i < len(runes); {
			if isID(runes[i]) {
				st := i
				for i < len(runes) && isID(runes[i]) {
					i++
				}
				if string(runes[st:i]) == matchWord {
					for k := st; k < i; k++ {
						occBg[k] = true
					}
				}
				continue
			}
			i++
		}
	}

	var linkBg []string
	if len(inlineHints) > 0 {
		linkBg = make([]string, len(runes))
		for startCol, h := range inlineHints {
			if h.LinkBgANSI == "" || h.SymbolLen <= 0 {
				continue
			}
			for k := startCol; k < startCol+h.SymbolLen && k < len(linkBg); k++ {
				if k >= 0 {
					linkBg[k] = h.LinkBgANSI
				}
			}
		}
	}

	var out strings.Builder
	for idx, r := range runes {
		mark := ""
		if under != nil {
			mark = under[idx]
		}
		if len(inlineHints) > 0 {
			if h, ok := inlineHints[idx]; ok {
				out.WriteString(h.Badge)
			}
		}
		if idx == expCursor {
			out.WriteString(th.CursorBgFg)
			out.WriteRune(r)
			out.WriteString("\x1b[0m")
		} else if expSelStart >= 0 && idx >= expSelStart && idx < expSelEnd {
			out.WriteString(th.SelBg + "\x1b[38;5;255m")
			out.WriteRune(r)
			out.WriteString("\x1b[0m")
		} else if findBg[idx] {
			out.WriteString("\x1b[48;5;136;38;5;16m")
			out.WriteRune(r)
			out.WriteString("\x1b[0m")
		} else if len(linkBg) > 0 && linkBg[idx] != "" {
			out.WriteString(linkBg[idx])
			out.WriteString(mark)
			out.WriteString(fg[idx])
			out.WriteRune(r)
			out.WriteString("\x1b[0m")
		} else if expTokStart >= 0 && idx >= expTokStart && idx < expTokEnd {
			// Active token under cursor: crisp teal tint + underline so current token stands out clearly!
			out.WriteString("\x1b[48;5;23;4m")
			out.WriteString(mark)
			out.WriteString(fg[idx])
			out.WriteRune(r)
			out.WriteString("\x1b[0m")
		} else if len(occBg) > 0 && occBg[idx] {
			// Subtle occurrence glow for other instances of the same identifier
			out.WriteString("\x1b[48;5;238m")
			out.WriteString(mark)
			out.WriteString(fg[idx])
			out.WriteRune(r)
			out.WriteString("\x1b[0m")
		} else if mark != "" {
			out.WriteString(mark)
			out.WriteString(fg[idx])
			out.WriteRune(r)
			out.WriteString(underlineEnd())
		} else {
			out.WriteString(fg[idx])
			out.WriteRune(r)
		}
	}
	if showCursor && expCursor >= len(runes) {
		out.WriteString(th.CursorBgFg + " \x1b[0m")
	}
	out.WriteString("\x1b[0m")
	return out.String()
}
