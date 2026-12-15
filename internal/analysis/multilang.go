package analysis

import (
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// Lang identifies a first-class supported language in Enamisi (ASM, C, Go, Python).
type Lang string

const (
	LangGo     Lang = "go"
	LangC      Lang = "c"
	LangPython Lang = "python"
	LangASM    Lang = "asm"
	LangOther  Lang = "other"
)

const (
	SymClass    SymbolKind = "class"
	SymLabel    SymbolKind = "label"
	SymMacro    SymbolKind = "macro"
	SymRegister SymbolKind = "reg"
)

// DetectLang returns the first-class language for a given file path.
func DetectLang(filePath string) Lang {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".go":
		return LangGo
	case ".c", ".h":
		return LangC
	case ".py":
		return LangPython
	case ".s", ".asm", ".inc":
		return LangASM
	default:
		return LangOther
	}
}

// IsSupportedSource reports whether filePath belongs to Enamisi's ASM / C / Go / Python stack.
func IsSupportedSource(filePath string) bool {
	return DetectLang(filePath) != LangOther
}

// LangBadge returns a compact status-bar badge label for the language.
func LangBadge(lang Lang) string {
	switch lang {
	case LangGo:
		return "GO"
	case LangC:
		return "C"
	case LangPython:
		return "PY"
	case LangASM:
		return "ASM"
	default:
		return "TXT"
	}
}

// CommentPrefix returns the idiomatic single-line comment token for filePath.
func CommentPrefix(filePath string) string {
	switch DetectLang(filePath) {
	case LangPython:
		return "#"
	case LangASM:
		return KnownAsmSyntax(filePath).Comment()
	default:
		return "//"
	}
}

var (
	reCDefine      = regexp.MustCompile(`^\s*#\s*define\s+([A-Za-z_][A-Za-z0-9_]*)`)
	reCStruct      = regexp.MustCompile(`^\s*(?:typedef\s+)?(struct|enum|union)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	reCTypedefAnon = regexp.MustCompile(`^\s*typedef\s+(struct|enum|union)\s*\{`)
	reCStructEnd   = regexp.MustCompile(`\}\s*\**\s*([A-Za-z_][A-Za-z0-9_]*)?\s*;\s*$`)
	reCStructField = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_*\s]*?)\s+(\**[A-Za-z_][A-Za-z0-9_]*(?:\s*\[\s*[A-Za-z0-9_]*\s*\])?)\s*;`)
	reCFunc        = regexp.MustCompile(`^\s*(?:static\s+|inline\s+|extern\s+|const\s+|unsigned\s+|signed\s+|long\s+|short\s+)*([A-Za-z_][A-Za-z0-9_*\s]*?)\s+\*?([A-Za-z_][A-Za-z0-9_]*)\s*\(([^;{}]*)\)\s*(?:\{.*)?$`)
	rePyClass      = regexp.MustCompile(`^(\s*)class\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:\(([^)]*)\))?\s*:`)
	rePyDef        = regexp.MustCompile(`^(\s*)(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(([^)]*)\)\s*(?:->\s*([^:]+))?\s*:`)
	rePyConst      = regexp.MustCompile(`^([A-Z][A-Z0-9_]{1,})\s*=\s*(.+)$`)
	reAsmLabel     = regexp.MustCompile(`^\s*([A-Za-z_.][A-Za-z0-9_.$]*)\s*:`)
	reAsmEqu       = regexp.MustCompile(`(?i)^\s*(?:\.equ|\.set)\s+([A-Za-z_][A-Za-z0-9_]*)\s*,\s*(.+)$`)
	reAsmEquInt    = regexp.MustCompile(`(?i)^\s*([A-Za-z_][A-Za-z0-9_]*)\s+equ\s+(.+)$`)
)

var cNonFuncKeywords = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "return": true, "sizeof": true, "else": true,
}

func extractCSymbols(filePath, src string) []Symbol {
	l := &lastCSymbols
	l.Lock()
	known, syms := l.file == filePath && l.src == src, l.syms
	l.Unlock()
	if !known {
		syms = scanCSymbols(filePath, src)
		l.Lock()
		l.file, l.src, l.syms = filePath, src, syms
		l.Unlock()
	}
	return slices.Clone(syms)
}

// lastCSymbols remembers the symbols of a file, which several ask for after each key.
var lastCSymbols struct {
	sync.Mutex
	file, src string
	syms      []Symbol
}

func scanCSymbols(filePath, src string) []Symbol {
	lines := strings.Split(src, "\n")
	var out []Symbol

	type pendingField struct {
		name      string
		fieldType string
		sig       string
		doc       string
		line      int
		col       int
	}
	inStructBody := false
	structDepth := 0 // the braces open in the body of the struct
	curStructTag := ""
	curStructKind := "struct"
	curStructLine := 0
	curStructDoc := ""
	var curFields []pendingField

	flushStruct := func(typedefAlias string) {
		var receivers []string
		if curStructTag != "" {
			receivers = append(receivers, curStructTag)
		}
		if typedefAlias != "" && typedefAlias != curStructTag {
			receivers = append(receivers, typedefAlias)
			out = append(out, Symbol{
				Name:      typedefAlias,
				Kind:      SymStruct,
				Package:   "c",
				Signature: fmt.Sprintf("typedef %s %s", curStructKind, typedefAlias),
				Doc:       curStructDoc,
				FilePath:  filePath,
				Line:      curStructLine,
				Col:       1,
			})
		}
		for _, recv := range receivers {
			for _, pf := range curFields {
				doc := pf.doc
				if doc == "" {
					doc = fmt.Sprintf("Field %s (%s) of C %s %s.", pf.name, pf.fieldType, curStructKind, recv)
				}
				out = append(out, Symbol{
					Name:      pf.name,
					Kind:      SymField,
					Package:   "c",
					Receiver:  recv,
					Signature: fmt.Sprintf("%s %s", pf.fieldType, pf.sig),
					Doc:       doc,
					FilePath:  filePath,
					Line:      pf.line,
					Col:       pf.col,
				})
			}
		}
		inStructBody = false
		curStructTag = ""
		curFields = nil
	}

	inComment := false
	for i, line := range lines {
		lineNum := i + 1
		var codeLine string
		codeLine, inComment = stripCComments(line, inComment)
		trimmed := strings.TrimSpace(codeLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "*") {
			continue
		}

		if inStructBody {
			// The body ends with the brace that closes it, whatever follows that: a name, a
			// pointer to one, "} *Stat;", or an attribute, "} __attribute__((packed));". Only
			// "} name;" ended it, which is also how a struct inside it ends: without one the
			// functions that followed were read as fields, up to the next such line.
			structDepth += strings.Count(codeLine, "{") - strings.Count(codeLine, "}")
			if structDepth <= 0 && strings.Contains(codeLine, "}") {
				alias := ""
				if m := reCStructEnd.FindStringSubmatch(trimmed); len(m) == 2 {
					alias = m[1]
				}
				flushStruct(alias)
				continue
			}
			if m := reCStructField.FindStringSubmatch(trimmed); len(m) == 3 {
				baseType := strings.Join(strings.Fields(m[1]), " ")
				rawDecl := strings.TrimSpace(m[2])
				stars := ""
				for strings.HasPrefix(rawDecl, "*") {
					stars += "*"
					rawDecl = strings.TrimSpace(rawDecl[1:])
				}
				fieldName := rawDecl
				if brIdx := strings.IndexByte(fieldName, '['); brIdx > 0 {
					fieldName = strings.TrimSpace(fieldName[:brIdx])
				}
				if fieldName != "" && !cNonFuncKeywords[fieldName] {
					fullType := baseType
					if stars != "" {
						fullType += " " + stars
					}
					curFields = append(curFields, pendingField{
						name:      fieldName,
						fieldType: fullType,
						sig:       rawDecl,
						doc:       leadingCommentDoc(lines, i, "//"),
						line:      lineNum,
						col:       max(1, strings.Index(line, fieldName)+1),
					})
				}
			}
			continue
		}

		// The lines a #define goes on over are the text of the macro: what looks like a
		// function there is a pattern for one, named by a parameter, or the use of a macro.
		if i > 0 && strings.HasSuffix(strings.TrimRight(lines[i-1], " \t\r"), "\\") {
			continue
		}
		if m := reCDefine.FindStringSubmatch(line); len(m) == 2 {
			out = append(out, Symbol{
				Name:      m[1],
				Kind:      SymMacro,
				Package:   "c",
				Signature: trimmed,
				Doc:       leadingCommentDoc(lines, i, "//"),
				FilePath:  filePath,
				Line:      lineNum,
				Col:       strings.Index(line, m[1]) + 1,
			})
			continue
		}
		if m := reCStruct.FindStringSubmatch(codeLine); len(m) == 3 {
			// A type is declared where its body follows its name, here or on the next line, or
			// where nothing does: "struct Packet;". Where more follows it is used: for a variable,
			// "struct Packet *pkt = ...;", for the result of a function, "struct Packet *make(void)",
			// or for a parameter on a line of its own, "struct Packet *pkt)". The brace after those
			// was taken for the body of the type, and the functions up to the next "};" were lost.
			rest := strings.TrimSpace(codeLine[len(m[0]):])
			hasBrace := strings.HasPrefix(rest, "{") || rest == "" && i+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "{")
			isForwardOrType := hasBrace || rest == ";"
			if isForwardOrType {
				doc := leadingCommentDoc(lines, i, "//")
				out = append(out, Symbol{
					Name:      m[2],
					Kind:      SymStruct,
					Package:   "c",
					Signature: fmt.Sprintf("%s %s", m[1], m[2]),
					Doc:       doc,
					FilePath:  filePath,
					Line:      lineNum,
					Col:       strings.Index(line, m[2]) + 1,
				})
				if hasBrace && (m[1] == "struct" || m[1] == "union") && !strings.Contains(codeLine, "}") {
					inStructBody = true
					structDepth = strings.Count(codeLine, "{")
					curStructTag = m[2]
					curStructKind = m[1]
					curStructLine = lineNum
					curStructDoc = doc
					curFields = nil
				}
				continue
			}
		}
		if m := reCTypedefAnon.FindStringSubmatch(codeLine); len(m) == 2 {
			if (m[1] == "struct" || m[1] == "union") && !strings.Contains(codeLine, "}") {
				inStructBody = true
				structDepth = strings.Count(codeLine, "{")
				curStructTag = ""
				curStructKind = m[1]
				curStructLine = lineNum
				curStructDoc = leadingCommentDoc(lines, i, "//")
				curFields = nil
				continue
			}
		}
		// The header is matched without a comment after it, and with what follows its brace:
		// "int two(void) { return 2; }" and "void none(void) {}" are functions as well.
		// A header whose parameters go on over the lines that follow is read up to the
		// bracket that closes them.
		header, last := codeLine, i
		if open := strings.Count(header, "(") - strings.Count(header, ")"); open > 0 && !strings.ContainsAny(header, ";{}") {
			for ; open > 0 && last+1 < len(lines) && last-i < 16; last++ {
				next, _ := stripCComments(lines[last+1], false)
				open += strings.Count(next, "(") - strings.Count(next, ")")
				header += " " + strings.TrimSpace(next)
			}
		}
		if m := reCFunc.FindStringSubmatch(header); len(m) == 4 {
			retType := strings.TrimSpace(m[1])
			name := m[2]
			params := strings.Join(strings.Fields(m[3]), " ")
			if cNonFuncKeywords[name] || cNonFuncKeywords[retType] || strings.HasPrefix(trimmed, "#") {
				continue
			}
			// The last line of a header that started above closes a bracket it did not open:
			// "struct task *child __attribute__((unused)))" is a parameter, not a function.
			if strings.Count(header, "(") != strings.Count(header, ")") && !strings.Contains(header, "{") {
				continue
			}
			// Require opening brace on this line or the next line (exclude prototypes unless header file)
			hasBody := strings.Contains(header, "{") || (last+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[last+1]), "{"))
			if !hasBody && !strings.HasSuffix(strings.ToLower(filePath), ".h") {
				continue
			}
			doc := leadingCommentDoc(lines, i, "//")
			if doc == "" {
				doc = fmt.Sprintf("C function %s(%s) returning %s.", name, params, retType)
			}
			out = append(out, Symbol{
				Name:      name,
				Kind:      SymFunc,
				Package:   "c",
				Signature: fmt.Sprintf("%s %s(%s)", retType, name, params),
				Doc:       doc,
				FilePath:  filePath,
				Line:      lineNum,
				Col:       strings.Index(line, name) + 1,
			})
		}
	}
	return out
}

// pyMatch matches a line against a pattern, if the line may match it at all.
func pyMatch(may bool, re *regexp.Regexp, line string) []string {
	if !may {
		return nil
	}
	return re.FindStringSubmatch(line)
}

func extractPythonSymbols(filePath, src string) []Symbol {
	lines := strings.Split(src, "\n")
	var out []Symbol
	currentClass := ""
	classIndent := -1
	for i, line := range lines {
		lineNum := i + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if currentClass != "" && indent <= classIndent {
			currentClass = ""
			classIndent = -1
		}
		// Most lines are neither a class nor a function, which their first word tells. They were
		// all matched against both patterns, twice for each look at the file: 120 ms of the
		// background in a file of 100,000 lines each time typing paused, and its garbage.
		isClass := strings.HasPrefix(trimmed, "class")
		isDef := strings.HasPrefix(trimmed, "def") || strings.HasPrefix(trimmed, "async")
		if m := pyMatch(isClass, rePyClass, line); len(m) >= 3 {
			currentClass = m[2]
			classIndent = len(m[1])
			doc := pythonDocstringOrComment(lines, i)
			if doc == "" {
				doc = fmt.Sprintf("Python class %s.", m[2])
			}
			out = append(out, Symbol{
				Name:      m[2],
				Kind:      SymClass,
				Package:   "python",
				Signature: strings.TrimSuffix(trimmed, ":"),
				Doc:       doc,
				FilePath:  filePath,
				Line:      lineNum,
				Col:       strings.Index(line, m[2]) + 1,
			})
			continue
		}
		if m := pyMatch(isDef, rePyDef, line); len(m) >= 4 {
			kind := SymFunc
			recv := ""
			if currentClass != "" && len(m[1]) > classIndent {
				kind = SymMethod
				recv = currentClass
			}
			doc := pythonDocstringOrComment(lines, i)
			if doc == "" {
				doc = fmt.Sprintf("Python %s %s(%s).", kind, m[2], strings.TrimSpace(m[3]))
			}
			out = append(out, Symbol{
				Name:      m[2],
				Kind:      kind,
				Package:   "python",
				Receiver:  recv,
				Signature: strings.TrimSuffix(trimmed, ":"),
				Doc:       doc,
				FilePath:  filePath,
				Line:      lineNum,
				Col:       strings.Index(line, m[2]) + 1,
			})
			continue
		}
		if indent == 0 {
			if m := pyMatch(line[0] >= 'A' && line[0] <= 'Z', rePyConst, line); len(m) == 3 {
				out = append(out, Symbol{
					Name:      m[1],
					Kind:      SymConst,
					Package:   "python",
					Signature: fmt.Sprintf("%s = %s", m[1], strings.TrimSpace(m[2])),
					Doc:       leadingCommentDoc(lines, i, "#"),
					FilePath:  filePath,
					Line:      lineNum,
					Col:       1,
				})
			}
		}
	}
	return out
}

var (
	reGoAsmText  = regexp.MustCompile(`^\s*TEXT\s+([^\s(,]*)\(SB\)`)
	reGoAsmGlobl = regexp.MustCompile(`^\s*GLOBL\s+([^\s(,]*)\(SB\)`)
	reAsmDefine  = regexp.MustCompile(`^\s*(?:#\s*define|%\s*(?:define|xdefine|assign|macro)|\.macro)\s+([A-Za-z_.$][\w.$]*)`)
	reAsmEquGo   = regexp.MustCompile(`^\s*#\s*define\s+([A-Za-z_]\w*)\s+(.+)$`)
)

// goAsmSymbol splits a symbol of the Go assembler, such as runtime·memmove or ·add<>, into its
// package (empty for the file's own) and its name.
func goAsmSymbol(sym string) (pkg, name string) {
	sym = strings.TrimSuffix(sym, "<>")
	if i := strings.LastIndex(sym, "·"); i >= 0 {
		return sym[:i], sym[i+len("·"):]
	}
	return "", sym
}

func extractAsmSymbols(filePath, src string) []Symbol {
	syn := AsmSyntaxOf(filePath, src)
	docMarks := syn.Comment()
	if syn.Cpp || syn.Dialect == AsmGo || syn.Dialect == AsmGNU {
		docMarks += "//"
	}
	lines := strings.Split(src, "\n")
	var out []Symbol
	// from is where the name is looked for in the line: after a keyword before it.
	add := func(i, from int, name string, kind SymbolKind, sig string) {
		doc := leadingCommentDoc(lines, i, docMarks)
		if doc == "" && kind == SymLabel || doc == "" && kind == SymFunc && syn.Dialect != AsmGo {
			doc = fmt.Sprintf("Assembly label %s: at line %d.", name, i+1)
		}
		col := strings.Index(lines[i][from:], name) + from + 1
		out = append(out, Symbol{
			Name: name, Kind: kind, Package: "asm", Signature: sig, Doc: doc,
			FilePath: filePath, Line: i + 1, Col: col,
		})
	}
	for i, line := range lines {
		code := asmCode(line, syn)
		if strings.TrimSpace(code) == "" {
			continue
		}
		if syn.Dialect == AsmGo {
			if m := reGoAsmText.FindStringSubmatchIndex(code); m != nil {
				_, name := goAsmSymbol(code[m[2]:m[3]])
				add(i, m[2], name, SymFunc, strings.Join(strings.Fields(code), " "))
				continue
			}
			if m := reGoAsmGlobl.FindStringSubmatchIndex(code); m != nil {
				_, name := goAsmSymbol(code[m[2]:m[3]])
				add(i, m[2], name, SymVar, strings.Join(strings.Fields(code), " "))
				continue
			}
		}
		if m := reAsmEquGo.FindStringSubmatchIndex(code); m != nil {
			name := code[m[2]:m[3]]
			add(i, m[2], name, SymMacro, "#define "+name+" "+strings.TrimSpace(code[m[4]:m[5]]))
			continue
		}
		if m := reAsmDefine.FindStringSubmatchIndex(code); m != nil {
			add(i, m[2], code[m[2]:m[3]], SymMacro, strings.TrimSpace(code))
			continue
		}
		if m := reAsmEqu.FindStringSubmatchIndex(code); m != nil {
			name := code[m[2]:m[3]]
			add(i, m[2], name, SymConst, fmt.Sprintf(".equ %s, %s", name, strings.TrimSpace(code[m[4]:m[5]])))
			continue
		}
		if m := reAsmEquInt.FindStringSubmatchIndex(code); m != nil {
			name := code[m[2]:m[3]]
			add(i, m[2], name, SymConst, fmt.Sprintf("%s equ %s", name, strings.TrimSpace(code[m[4]:m[5]])))
			continue
		}
		if m := reAsmLabel.FindStringSubmatchIndex(code); m != nil {
			name := code[m[2]:m[3]]
			kind := SymLabel
			if syn.Dialect != AsmGo && (name == "_start" || name == "main" || (!strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "L"))) {
				kind = SymFunc
			}
			add(i, m[2], name, kind, name+":")
		}
	}
	return out
}

func findCRunTargets(filePath, src string) []RunTarget {
	syms := extractCSymbols(filePath, src)
	var out []RunTarget
	for _, s := range syms {
		if s.Kind != SymFunc {
			continue
		}
		switch {
		case s.Name == "main":
			out = append(out, RunTarget{Name: "main", Kind: TargetMain, FilePath: filePath, Line: s.Line})
		case strings.HasPrefix(strings.ToLower(s.Name), "test_"):
			out = append(out, RunTarget{Name: s.Name, Kind: TargetTest, FilePath: filePath, Line: s.Line})
		}
	}
	return out
}

func findPythonRunTargets(filePath, src string) []RunTarget {
	syms := extractPythonSymbols(filePath, src)
	var out []RunTarget
	hasMainFunc := false
	for _, s := range syms {
		if s.Kind != SymFunc {
			continue
		}
		switch {
		case s.Name == "main":
			hasMainFunc = true
			out = append(out, RunTarget{Name: "main", Kind: TargetMain, FilePath: filePath, Line: s.Line})
		case strings.HasPrefix(s.Name, "test_"):
			out = append(out, RunTarget{Name: s.Name, Kind: TargetTest, FilePath: filePath, Line: s.Line})
		}
	}
	if !hasMainFunc {
		lines := strings.Split(src, "\n")
		for i, ln := range lines {
			if strings.Contains(ln, "__name__") && strings.Contains(ln, "__main__") {
				out = append(out, RunTarget{Name: "__main__", Kind: TargetMain, FilePath: filePath, Line: i + 1})
				break
			}
		}
	}
	return out
}

func findAsmRunTargets(filePath, src string) []RunTarget {
	if AsmSyntaxOf(filePath, src).Dialect == AsmGo {
		return nil // it runs as part of its Go package
	}
	syms := extractAsmSymbols(filePath, src)
	var out []RunTarget
	for _, s := range syms {
		name := s.Name
		if runtime.GOOS == "darwin" && name == "_main" { // what C calls main is written so there
			name = "main"
		}
		if name == "_start" || name == "main" {
			out = append(out, RunTarget{Name: name, Kind: TargetMain, FilePath: filePath, Line: s.Line})
		}
	}
	return out
}

// asmCode returns a line of assembly without its comment, as its dialect reads comments.
func asmCode(line string, syn AsmSyntax) string {
	comment := syn.Comment()
	nasm := syn.Dialect == AsmNASM || syn.Dialect == AsmMASM
	trimmed := strings.TrimLeft(line, " \t")
	if strings.HasPrefix(trimmed, "#") && (syn.Cpp || syn.Dialect == AsmGo) {
		return line // a line of the preprocessor
	}
	inStr := byte(0)
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case inStr != 0:
			if c == '\\' {
				i++
			} else if c == inStr {
				inStr = 0
			}
		case c == '"' || c == '\'' && nasm:
			inStr = c
		case strings.HasPrefix(line[i:], comment):
			return line[:i]
		case !nasm && (strings.HasPrefix(line[i:], "//") || strings.HasPrefix(line[i:], "/*")):
			return line[:i]
		case c == '#' && i == 0 && syn.Dialect == AsmGNU:
			return "" // a comment, if it starts the line
		}
	}
	return line
}

// stripCComments returns a line of C without its comments. in tells that the line starts
// inside a comment that an earlier line opened, and is returned for the line that follows.
// What is in a string is no comment: "/usr/include/*.h" opens none.
func stripCComments(line string, in bool) (code string, stillIn bool) {
	if !in && !strings.Contains(line, "/*") && !strings.Contains(line, "//") {
		return line, false
	}
	var out strings.Builder
	for i := 0; i < len(line); {
		if in {
			end := strings.Index(line[i:], "*/")
			if end < 0 {
				return out.String(), true
			}
			i, in = i+end+2, false
			out.WriteByte(' ')
			continue
		}
		switch c := line[i]; {
		case c == '"' || c == '\'':
			j := i + 1
			for j < len(line) && line[j] != c {
				if line[j] == '\\' {
					j++
				}
				j++
			}
			j = min(j+1, len(line))
			out.WriteString(line[i:j])
			i = j
		case c == '/' && i+1 < len(line) && line[i+1] == '*':
			i, in = i+2, true
		case c == '/' && i+1 < len(line) && line[i+1] == '/':
			return out.String(), false
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String(), in
}

func stripLineComment(line, marker string) string {
	inStr := false
	var q byte
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inStr {
			if ch == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if ch == q {
				inStr = false
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inStr = true
			q = ch
			continue
		}
		if strings.HasPrefix(line[i:], marker) {
			return line[:i]
		}
	}
	return line
}

func leadingCommentDoc(lines []string, lineIdx int, prefixes string) string {
	var parts []string
	for j := lineIdx - 1; j >= 0 && j >= lineIdx-5; j-- {
		tr := strings.TrimSpace(lines[j])
		if tr == "" {
			break
		}
		matched := false
		if strings.Contains(prefixes, "//") && strings.HasPrefix(tr, "//") {
			parts = append([]string{strings.TrimSpace(strings.TrimPrefix(tr, "//"))}, parts...)
			matched = true
		} else if strings.Contains(prefixes, "#") && strings.HasPrefix(tr, "#") && !strings.HasPrefix(tr, "#include") && !strings.HasPrefix(tr, "#define") {
			parts = append([]string{strings.TrimSpace(strings.TrimPrefix(tr, "#"))}, parts...)
			matched = true
		} else if strings.Contains(prefixes, ";") && strings.HasPrefix(tr, ";") {
			parts = append([]string{strings.TrimSpace(strings.TrimLeft(tr, ";"))}, parts...)
			matched = true
		}
		if !matched {
			break
		}
	}
	return strings.Join(parts, " ")
}

func pythonDocstringOrComment(lines []string, defIdx int) string {
	if defIdx+1 < len(lines) {
		nxt := strings.TrimSpace(lines[defIdx+1])
		if strings.HasPrefix(nxt, `"""`) {
			inner := strings.TrimPrefix(nxt, `"""`)
			if idx := strings.Index(inner, `"""`); idx >= 0 {
				return strings.TrimSpace(inner[:idx])
			}
			return strings.TrimSpace(inner)
		}
	}
	return leadingCommentDoc(lines, defIdx, "#")
}

var cKeywordsList = []string{
	"auto", "break", "case", "char", "const", "continue", "default", "do", "double", "else",
	"enum", "extern", "float", "for", "goto", "if", "inline", "int", "long", "register",
	"return", "short", "signed", "sizeof", "static", "struct", "switch", "typedef", "union",
	"unsigned", "void", "volatile", "while", "size_t", "uint8_t", "uint32_t", "uint64_t", "int64_t", "bool",
}

// isLangKeyword reports whether word is a keyword of lang: nothing to rename or look for.
// Python's soft keywords match and case may also name things.
func isLangKeyword(lang Lang, word string) bool {
	switch lang {
	case LangPython:
		return word != "match" && word != "case" && slices.Contains(pyKeywordsList, word)
	case LangC:
		types := slices.Index(cKeywordsList, "size_t") // what follows it are names of types
		return slices.Contains(cKeywordsList[:types], word)
	}
	return false
}

var pyKeywordsList = []string{
	"False", "None", "True", "and", "as", "assert", "async", "await", "break", "class",
	"continue", "def", "del", "elif", "else", "except", "finally", "for", "from", "global",
	"if", "import", "in", "is", "lambda", "nonlocal", "not", "or", "pass", "raise",
	"return", "try", "while", "with", "yield", "match", "case",
}
