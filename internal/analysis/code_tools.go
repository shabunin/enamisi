package analysis

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/shabunin/enamisi/internal/fs"
)

// SpanRange represents a 0-indexed [StartLine, StartCol] to [EndLine, EndCol] source selection with a semantic label.
type SpanRange struct {
	StartLine int
	StartCol  int
	EndLine   int
	EndCol    int
	Label     string
}

// ComputeSelectionLadder returns an ordered sequence of strictly increasing syntax spans
// around (cursorLine, cursorCol) from innermost token -> expression -> statement -> block -> function -> file.
func ComputeSelectionLadder(filePath, src string, cursorLine, cursorCol int) []SpanRange {
	lines := strings.Split(src, "\n")
	if len(lines) == 0 {
		return nil
	}
	cursorLine = clampLineIdx(cursorLine, len(lines))
	if cursorCol < 0 {
		cursorCol = 0
	}
	if cursorCol > len(lines[cursorLine]) {
		cursorCol = len(lines[cursorLine])
	}

	var ladder []SpanRange
	addSpan := func(sp SpanRange) {
		if sp.StartLine < 0 || sp.EndLine < sp.StartLine || sp.EndLine >= len(lines) {
			return
		}
		if sp.StartLine == sp.EndLine && sp.EndCol <= sp.StartCol {
			return
		}
		for _, existing := range ladder {
			if existing.StartLine == sp.StartLine && existing.StartCol == sp.StartCol &&
				existing.EndLine == sp.EndLine && existing.EndCol == sp.EndCol {
				return
			}
		}
		ladder = append(ladder, sp)
	}

	// 1. Innermost token under cursor
	if tok, ts, te := TokenBoundsAt(src, cursorLine, cursorCol); tok != "" && ts >= 0 && te > ts {
		addSpan(SpanRange{
			StartLine: cursorLine, StartCol: ts,
			EndLine: cursorLine, EndCol: te,
			Label: fmt.Sprintf("token `%s`", tok),
		})
	}

	// 2. For Go files, walk the real go/ast syntax tree and collect all enclosing AST nodes
	if DetectLang(filePath) == LangGo {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filePath, src, parser.ParseComments)
		if file != nil {
			_ = err
			var astSpans []SpanRange
			ast.Inspect(file, func(n ast.Node) bool {
				if n == nil {
					return false
				}
				sPos := fset.Position(n.Pos())
				ePos := fset.Position(n.End())
				if !sPos.IsValid() || !ePos.IsValid() {
					return true
				}
				sLine, sCol := sPos.Line-1, sPos.Column-1
				eLine, eCol := ePos.Line-1, ePos.Column-1
				if !posWithinSpan(cursorLine, cursorCol, sLine, sCol, eLine, eCol) {
					return false
				}
				astSpans = append(astSpans, SpanRange{
					StartLine: sLine, StartCol: sCol,
					EndLine: eLine, EndCol: eCol,
					Label: astNodeLabel(n),
				})
				return true
			})
			// Sort from smallest (innermost) span to largest (outermost) span
			sort.SliceStable(astSpans, func(i, j int) bool {
				return spanSize(lines, astSpans[i]) < spanSize(lines, astSpans[j])
			})
			for _, sp := range astSpans {
				addSpan(sp)
			}
		}
	}

	// 3. Structural fallbacks & multi-language spans (parenthesized expr -> current trimmed line -> full line -> block -> function -> file)
	lineText := lines[cursorLine]
	if pStart, pEnd, ok := enclosingDelimOnLine(lineText, cursorCol); ok {
		if pEnd-pStart > 2 {
			addSpan(SpanRange{
				StartLine: cursorLine, StartCol: pStart + 1,
				EndLine: cursorLine, EndCol: pEnd - 1,
				Label: "inner expression",
			})
		}
		addSpan(SpanRange{
			StartLine: cursorLine, StartCol: pStart,
			EndLine: cursorLine, EndCol: pEnd,
			Label: "delimited expression",
		})
	}

	trimmedStart := len(lineText) - len(strings.TrimLeft(lineText, " \t"))
	trimmedEnd := len(strings.TrimRight(lineText, " \t"))
	if trimmedEnd > trimmedStart {
		addSpan(SpanRange{
			StartLine: cursorLine, StartCol: trimmedStart,
			EndLine: cursorLine, EndCol: trimmedEnd,
			Label: fmt.Sprintf("statement (Ln %d)", cursorLine+1),
		})
	}
	if len(lineText) > 0 {
		addSpan(SpanRange{
			StartLine: cursorLine, StartCol: 0,
			EndLine: cursorLine, EndCol: len(lineText),
			Label: fmt.Sprintf("line %d", cursorLine+1),
		})
	}

	// Enclosing block / function for C, Python, ASM (or Go if syntax error)
	if blkStart, blkEnd, blkKind := detectEnclosingBlock(filePath, lines, cursorLine); blkEnd >= blkStart && (blkEnd > blkStart || blkStart != cursorLine) {
		addSpan(SpanRange{
			StartLine: blkStart, StartCol: 0,
			EndLine: blkEnd, EndCol: len(lines[blkEnd]),
			Label: fmt.Sprintf("%s (Ln %d–%d)", blkKind, blkStart+1, blkEnd+1),
		})
	}

	// Whole file
	lastLine := len(lines) - 1
	addSpan(SpanRange{
		StartLine: 0, StartCol: 0,
		EndLine: lastLine, EndCol: len(lines[lastLine]),
		Label: fmt.Sprintf("entire file (%d lines)", len(lines)),
	})

	sort.SliceStable(ladder, func(i, j int) bool {
		return spanSize(lines, ladder[i]) < spanSize(lines, ladder[j])
	})
	return ladder
}

// NextExtendedSelection picks the smallest span in the ladder that strictly contains the current selection.
func NextExtendedSelection(filePath, src string, cursorLine, cursorCol, curStartLine, curStartCol, curEndLine, curEndCol int, hasSel bool) (SpanRange, bool) {
	lines := strings.Split(src, "\n")
	ladder := ComputeSelectionLadder(filePath, src, cursorLine, cursorCol)
	if len(ladder) == 0 {
		return SpanRange{}, false
	}
	if !hasSel {
		return ladder[0], true
	}
	curSize := spanSize(lines, SpanRange{
		StartLine: curStartLine, StartCol: curStartCol,
		EndLine: curEndLine, EndCol: curEndCol,
	})
	for _, sp := range ladder {
		if spanContains(sp, curStartLine, curStartCol, curEndLine, curEndCol) && spanSize(lines, sp) > curSize {
			return sp, true
		}
	}
	return ladder[len(ladder)-1], false
}

func astNodeLabel(n ast.Node) string {
	switch v := n.(type) {
	case *ast.Ident:
		return fmt.Sprintf("identifier `%s`", v.Name)
	case *ast.BasicLit:
		return "literal"
	case *ast.SelectorExpr:
		return "selector expression"
	case *ast.CallExpr:
		return "function call"
	case *ast.BinaryExpr:
		return fmt.Sprintf("binary expression (%s)", v.Op)
	case *ast.UnaryExpr:
		return "unary expression"
	case *ast.CompositeLit:
		return "composite literal"
	case *ast.KeyValueExpr:
		return "field key:value"
	case *ast.AssignStmt:
		return "assignment statement"
	case *ast.ReturnStmt:
		return "return statement"
	case *ast.IfStmt:
		return "if statement"
	case *ast.ForStmt, *ast.RangeStmt:
		return "for loop"
	case *ast.SwitchStmt, *ast.TypeSwitchStmt:
		return "switch statement"
	case *ast.CaseClause:
		return "case clause"
	case *ast.BlockStmt:
		return "code block { … }"
	case *ast.FuncDecl:
		if v.Name != nil {
			return fmt.Sprintf("func %s", v.Name.Name)
		}
		return "function declaration"
	case *ast.TypeSpec:
		return fmt.Sprintf("type %s", v.Name.Name)
	case *ast.GenDecl:
		return fmt.Sprintf("%s declaration", v.Tok)
	case *ast.File:
		return "entire Go file"
	default:
		return "syntax node"
	}
}

func posWithinSpan(line, col, sLine, sCol, eLine, eCol int) bool {
	if line < sLine || line > eLine {
		return false
	}
	if line == sLine && col < sCol {
		return false
	}
	if line == eLine && col > eCol {
		return false
	}
	return true
}

func spanContains(outer SpanRange, sLine, sCol, eLine, eCol int) bool {
	if outer.StartLine > sLine || (outer.StartLine == sLine && outer.StartCol > sCol) {
		return false
	}
	if outer.EndLine < eLine || (outer.EndLine == eLine && outer.EndCol < eCol) {
		return false
	}
	return true
}

func spanSize(lines []string, sp SpanRange) int {
	if sp.StartLine == sp.EndLine {
		return sp.EndCol - sp.StartCol
	}
	total := 0
	for l := sp.StartLine; l <= sp.EndLine && l < len(lines); l++ {
		if l == sp.StartLine {
			total += len(lines[l]) - sp.StartCol + 1
		} else if l == sp.EndLine {
			total += sp.EndCol
		} else {
			total += len(lines[l]) + 1
		}
	}
	return total
}

func enclosingDelimOnLine(line string, col int) (int, int, bool) {
	type pair struct{ open, close byte }
	pairs := []pair{{'(', ')'}, {'[', ']'}, {'{', '}'}, {'"', '"'}}
	bestStart, bestEnd := -1, len(line)+1
	found := false
	for _, p := range pairs {
		if p.open == '"' {
			// Check quotes around col
			inQuote := false
			qStart := -1
			for i := 0; i < len(line); i++ {
				if line[i] == '"' && (i == 0 || line[i-1] != '\\') {
					if !inQuote {
						inQuote = true
						qStart = i
					} else {
						if col >= qStart && col <= i+1 {
							if (i + 1 - qStart) < (bestEnd - bestStart) {
								bestStart, bestEnd = qStart, i+1
								found = true
							}
						}
						inQuote = false
					}
				}
			}
			continue
		}
		var stack []int
		for i := 0; i < len(line); i++ {
			if line[i] == p.open {
				stack = append(stack, i)
			} else if line[i] == p.close && len(stack) > 0 {
				openIdx := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if col >= openIdx && col <= i+1 {
					if (i + 1 - openIdx) < (bestEnd - bestStart) {
						bestStart, bestEnd = openIdx, i+1
						found = true
					}
				}
			}
		}
	}
	return bestStart, bestEnd, found
}

func clampLineIdx(line, total int) int {
	if line < 0 {
		return 0
	}
	if line >= total {
		return total - 1
	}
	return line
}

func detectEnclosingBlock(filePath string, lines []string, cursorLine int) (int, int, string) {
	if cursorLine < 0 || cursorLine >= len(lines) {
		return 0, 0, ""
	}
	lang := DetectLang(filePath)
	if lang == LangPython {
		// Find nearest preceding line ending with ':' with smaller or equal indentation (if cursor is on header)
		curIndent := len(leadingWS(lines[cursorLine]))
		headerLine := -1
		headerIndent := 0
		for l := cursorLine; l >= 0; l-- {
			trimmed := strings.TrimSpace(lines[l])
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			ind := len(leadingWS(lines[l]))
			if strings.HasSuffix(trimmed, ":") && (l == cursorLine || ind < curIndent) {
				headerLine = l
				headerIndent = ind
				break
			}
		}
		if headerLine >= 0 {
			endLine := headerLine
			for l := headerLine + 1; l < len(lines); l++ {
				trimmed := strings.TrimSpace(lines[l])
				if trimmed == "" {
					continue
				}
				ind := len(leadingWS(lines[l]))
				if ind <= headerIndent {
					break
				}
				endLine = l
			}
			if endLine > headerLine {
				hdr := strings.Fields(strings.TrimSpace(lines[headerLine]))
				kind := "Python block"
				if len(hdr) > 0 {
					kind = "Python " + strings.TrimSuffix(hdr[0], ":") + " block"
				}
				return headerLine, endLine, kind
			}
		}
		return cursorLine, cursorLine, ""
	}
	if lang == LangASM {
		// Find enclosing label block
		startLine := 0
		labelName := "section"
		for l := cursorLine; l >= 0; l-- {
			tr := strings.TrimSpace(lines[l])
			if strings.HasSuffix(tr, ":") && !strings.HasPrefix(tr, ".") {
				startLine = l
				labelName = strings.TrimSuffix(tr, ":")
				break
			}
		}
		endLine := len(lines) - 1
		for l := cursorLine + 1; l < len(lines); l++ {
			tr := strings.TrimSpace(lines[l])
			if strings.HasSuffix(tr, ":") && !strings.HasPrefix(tr, ".") {
				endLine = l - 1
				break
			}
		}
		for endLine > startLine && strings.TrimSpace(lines[endLine]) == "" {
			endLine--
		}
		return startLine, endLine, "ASM label " + labelName
	}

	// Brace-delimited block for C / Go fallback
	openLine := -1
	depth := 0
	for l := cursorLine; l >= 0; l-- {
		ln := lines[l]
		if l == cursorLine {
			if strings.Contains(ln, "{") {
				openLine = l
				break
			}
			continue
		}
		depth += strings.Count(ln, "}") - strings.Count(ln, "{")
		if depth < 0 {
			openLine = l
			break
		}
	}
	if openLine < 0 {
		return cursorLine, cursorLine, ""
	}
	bDepth := 0
	closeLine := openLine
	for l := openLine; l < len(lines); l++ {
		bDepth += strings.Count(lines[l], "{") - strings.Count(lines[l], "}")
		if l > openLine && bDepth <= 0 {
			closeLine = l
			break
		}
	}
	return openLine, closeLine, "code block"
}

// --- 2. Real Postfix Completion Engine (.if, .nn, .nil, .for, .fori, .print, .var, .ret, .len, .not) ---

// PostfixResult describes a completed postfix transformation on the active editor buffer.
type PostfixResult struct {
	Applied     bool
	Description string
	NewLines    []string
	CursorLine  int
	CursorCol   int
}

var rePostfixToken = regexp.MustCompile(`^(\s*)(.+?)\.([A-Za-z!]+)\s*$`)

// TryExpandPostfix inspects the text before the cursor on cursorLine for a postfix `<expr>.<key>`
// postfix template and expands it into idiomatic Go, C, or Python code.
func TryExpandPostfix(filePath string, lines []string, cursorLine, cursorCol int, indentUnit string) PostfixResult {
	if cursorLine < 0 || cursorLine >= len(lines) {
		return PostfixResult{}
	}
	if indentUnit == "" {
		indentUnit = "\t"
	}
	rawLine := lines[cursorLine]
	if cursorCol < 0 || cursorCol > len(rawLine) {
		cursorCol = len(rawLine)
	}
	before := rawLine[:cursorCol]
	after := rawLine[cursorCol:]
	if strings.TrimSpace(after) != "" {
		return PostfixResult{}
	}

	m := rePostfixToken.FindStringSubmatch(before)
	if len(m) != 4 {
		return PostfixResult{}
	}
	indent := m[1]
	expr := strings.TrimSpace(m[2])
	key := strings.ToLower(m[3])
	if expr == "" {
		return PostfixResult{}
	}

	lang := DetectLang(filePath)
	var replacement []string
	var relCursorLine, relCursorCol int
	var desc string

	switch key {
	case "nn", "notnull", "nonnil":
		desc = fmt.Sprintf("Postfix .%s -> non-nil check", key)
		switch lang {
		case LangC:
			replacement = []string{
				fmt.Sprintf("%sif (%s != NULL) {", indent, expr),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		case LangPython:
			replacement = []string{
				fmt.Sprintf("%sif %s is not None:", indent, expr),
				indent + "    ",
			}
			relCursorLine, relCursorCol = 1, len(indent+"    ")
		default: // Go
			replacement = []string{
				fmt.Sprintf("%sif %s != nil {", indent, expr),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		}

	case "nil", "null", "none":
		desc = fmt.Sprintf("Postfix .%s -> nil/null check", key)
		switch lang {
		case LangC:
			replacement = []string{
				fmt.Sprintf("%sif (%s == NULL) {", indent, expr),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		case LangPython:
			replacement = []string{
				fmt.Sprintf("%sif %s is None:", indent, expr),
				indent + "    ",
			}
			relCursorLine, relCursorCol = 1, len(indent+"    ")
		default:
			replacement = []string{
				fmt.Sprintf("%sif %s == nil {", indent, expr),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		}

	case "if":
		desc = "Postfix .if -> conditional block"
		switch lang {
		case LangC:
			replacement = []string{
				fmt.Sprintf("%sif (%s) {", indent, expr),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		case LangPython:
			replacement = []string{
				fmt.Sprintf("%sif %s:", indent, expr),
				indent + "    ",
			}
			relCursorLine, relCursorCol = 1, len(indent+"    ")
		default:
			cond := expr
			if expr == "err" {
				cond = "err != nil"
			}
			replacement = []string{
				fmt.Sprintf("%sif %s {", indent, cond),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		}

	case "for", "forr", "each":
		desc = "Postfix .for -> range/iteration loop"
		itemVar := inferSingularVar(expr)
		switch lang {
		case LangC:
			replacement = []string{
				fmt.Sprintf("%sfor (int i = 0; i < %s; i++) {", indent, expr),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		case LangPython:
			replacement = []string{
				fmt.Sprintf("%sfor %s in %s:", indent, itemVar, expr),
				indent + "    ",
			}
			relCursorLine, relCursorCol = 1, len(indent+"    ")
		default:
			replacement = []string{
				fmt.Sprintf("%sfor _, %s := range %s {", indent, itemVar, expr),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		}

	case "fori":
		desc = "Postfix .fori -> indexed loop"
		switch lang {
		case LangC:
			replacement = []string{
				fmt.Sprintf("%sfor (int i = 0; i < %s; i++) {", indent, expr),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		case LangPython:
			replacement = []string{
				fmt.Sprintf("%sfor i in range(%s):", indent, expr),
				indent + "    ",
			}
			relCursorLine, relCursorCol = 1, len(indent+"    ")
		default:
			bound := expr
			if !isNumericLiteral(expr) && !strings.HasPrefix(expr, "len(") && expr != "n" && expr != "count" && expr != "size" {
				bound = "len(" + expr + ")"
			}
			replacement = []string{
				fmt.Sprintf("%sfor i := 0; i < %s; i++ {", indent, bound),
				indent + indentUnit,
				indent + "}",
			}
			relCursorLine, relCursorCol = 1, len(indent+indentUnit)
		}

	case "print", "sout", "fmt", "log":
		desc = fmt.Sprintf("Postfix .%s -> print statement", key)
		switch lang {
		case LangC:
			line := fmt.Sprintf(`%sprintf("%%d\n", %s);`, indent, expr)
			replacement = []string{line}
			relCursorLine, relCursorCol = 0, len(line)
		case LangPython:
			line := fmt.Sprintf("%sprint(%s)", indent, expr)
			replacement = []string{line}
			relCursorLine, relCursorCol = 0, len(line)
		default:
			line := fmt.Sprintf("%sfmt.Println(%s)", indent, expr)
			replacement = []string{line}
			relCursorLine, relCursorCol = 0, len(line)
		}

	case "var", "val", "let":
		desc = fmt.Sprintf("Postfix .%s -> local variable assignment", key)
		varName := inferVarNameFromExpr(expr)
		switch lang {
		case LangC:
			line := fmt.Sprintf("%sint %s = %s;", indent, varName, expr)
			replacement = []string{line}
			relCursorLine, relCursorCol = 0, len(line)
		case LangPython:
			line := fmt.Sprintf("%s%s = %s", indent, varName, expr)
			replacement = []string{line}
			relCursorLine, relCursorCol = 0, len(line)
		default:
			line := fmt.Sprintf("%s%s := %s", indent, varName, expr)
			replacement = []string{line}
			relCursorLine, relCursorCol = 0, len(line)
		}

	case "ret", "return":
		desc = "Postfix .ret -> return statement"
		switch lang {
		case LangC:
			line := fmt.Sprintf("%sreturn %s;", indent, expr)
			replacement = []string{line}
			relCursorLine, relCursorCol = 0, len(line)
		default:
			line := fmt.Sprintf("%sreturn %s", indent, expr)
			replacement = []string{line}
			relCursorLine, relCursorCol = 0, len(line)
		}

	case "len":
		desc = "Postfix .len -> length expression"
		var line string
		if lang == LangC {
			line = fmt.Sprintf("%ssizeof(%s) / sizeof((%s)[0])", indent, expr, expr)
		} else {
			line = fmt.Sprintf("%slen(%s)", indent, expr)
		}
		replacement = []string{line}
		relCursorLine, relCursorCol = 0, len(line)

	case "not", "!":
		desc = "Postfix .not -> boolean negation"
		var line string
		if lang == LangPython {
			line = fmt.Sprintf("%snot %s", indent, expr)
		} else {
			line = fmt.Sprintf("%s!%s", indent, expr)
		}
		replacement = []string{line}
		relCursorLine, relCursorCol = 0, len(line)

	default:
		return PostfixResult{}
	}

	out := make([]string, 0, len(lines)+len(replacement)-1)
	out = append(out, lines[:cursorLine]...)
	out = append(out, replacement...)
	out = append(out, lines[cursorLine+1:]...)

	return PostfixResult{
		Applied:     true,
		Description: desc,
		NewLines:    out,
		CursorLine:  cursorLine + relCursorLine,
		CursorCol:   relCursorCol,
	}
}

func inferSingularVar(expr string) string {
	base := expr
	if dot := strings.LastIndex(base, "."); dot >= 0 {
		base = base[dot+1:]
	}
	base = strings.Trim(base, "()[]{}")
	if strings.HasSuffix(base, "ies") && len(base) > 3 {
		return strings.ToLower(base[:len(base)-3] + "y")
	}
	if strings.HasSuffix(base, "s") && len(base) > 2 {
		return strings.ToLower(base[:len(base)-1])
	}
	return "item"
}

func inferVarNameFromExpr(expr string) string {
	clean := expr
	if idx := strings.Index(clean, "("); idx > 0 {
		clean = clean[:idx]
	}
	if dot := strings.LastIndex(clean, "."); dot >= 0 {
		clean = clean[dot+1:]
	}
	clean = strings.TrimPrefix(clean, "New")
	clean = strings.TrimPrefix(clean, "Get")
	clean = strings.TrimPrefix(clean, "Compute")
	clean = strings.TrimPrefix(clean, "Build")
	if clean == "" {
		return "val"
	}
	r := []rune(clean)
	r[0] = unicode.ToLower(r[0])
	name := string(r)
	for _, ch := range name {
		if !unicode.IsLetter(ch) && !unicode.IsDigit(ch) && ch != '_' {
			return "val"
		}
	}
	return name
}

func isNumericLiteral(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// --- 3. Real Call Hierarchy (Incoming Callers & Outgoing Callees across Go/C/Python/ASM) ---

// CallHierarchyEdge represents one caller or callee entry in a Call Hierarchy tree.
type CallHierarchyEdge struct {
	FuncName string
	Receiver string
	FilePath string
	Line     int // 1-indexed
	Col      int // 1-indexed
	FuncLine int // where the calling function begins, 0 if unknown
	Preview  string
}

// CallHierarchyResult holds both incoming callers and outgoing callees for a target function.
type CallHierarchyResult struct {
	TargetName string
	TargetFile string
	TargetLine int
	Callers    []CallHierarchyEdge // Who calls TargetName
	Callees    []CallHierarchyEdge // What TargetName calls
}

// BuildCallHierarchy computes the real incoming callers and outgoing callees for targetName across projectRoot.
func BuildCallHierarchy(fsys fs.FileSystem, projectRoot string, idx *ProjectIndex, activeFile, activeSrc string, cursorLine, cursorCol int) CallHierarchyResult {
	targetName := WordAt(activeSrc, cursorLine, cursorCol)
	// If cursor isn't directly on a function identifier, fall back to the enclosing function
	if targetName == "" || isKeywordNotFunc(targetName) {
		if fn := enclosingFuncNameAt(activeFile, activeSrc, cursorLine); fn != "" {
			targetName = fn
		}
	}
	res := CallHierarchyResult{TargetName: targetName}
	if targetName == "" {
		return res
	}

	if idx != nil {
		if syms := idx.ByName[targetName]; len(syms) > 0 {
			res.TargetFile = syms[0].FilePath
			res.TargetLine = syms[0].Line
		}
	}

	files, _ := fsys.WalkFiles(projectRoot)
	seenCaller := make(map[string]bool)
	seenCallee := make(map[string]bool)

	for _, fp := range files {
		if !IsSupportedSource(fp) {
			continue
		}
		src := activeSrc
		if fp != activeFile {
			var err error
			src, err = fsys.ReadFile(fp)
			if err != nil {
				continue
			}
		}

		switch DetectLang(fp) {
		case LangGo:
			collectGoCallHierarchy(fp, src, targetName, idx, &res, seenCaller, seenCallee)
		default:
			collectMultiLangCallHierarchy(fp, src, targetName, idx, &res, seenCaller, seenCallee)
		}
	}

	return res
}

func collectGoCallHierarchy(fp, src, targetName string, idx *ProjectIndex, res *CallHierarchyResult, seenCaller, seenCallee map[string]bool) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, fp, src, 0)
	if file == nil {
		_ = err
		return
	}
	lines := strings.Split(src, "\n")

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name == nil || fn.Body == nil {
			continue
		}
		fnName := fn.Name.Name
		recv := ""
		if fn.Recv != nil && len(fn.Recv.List) > 0 {
			recv = exprToString(fset, fn.Recv.List[0].Type)
		}
		fnPos := fset.Position(fn.Pos())
		if fnName == targetName && res.TargetFile == "" {
			res.TargetFile = fp
			res.TargetLine = fnPos.Line
		}

		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			calledName := ""
			calledPkgOrRecv := ""
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				calledName = fun.Name
			case *ast.SelectorExpr:
				calledName = fun.Sel.Name
				calledPkgOrRecv = exprToString(fset, fun.X)
			}
			if calledName == "" {
				return true
			}
			cpos := fset.Position(call.Pos())
			preview := ""
			if cpos.Line-1 >= 0 && cpos.Line-1 < len(lines) {
				preview = strings.TrimSpace(lines[cpos.Line-1])
			}

			// 1. If this call invokes targetName -> record fnName as an Incoming Caller!
			if calledName == targetName {
				key := fmt.Sprintf("%s:%d:%s", fp, cpos.Line, fnName)
				if !seenCaller[key] {
					seenCaller[key] = true
					res.Callers = append(res.Callers, CallHierarchyEdge{
						FuncName: fnName,
						Receiver: recv,
						FilePath: fp,
						Line:     cpos.Line,
						Col:      cpos.Column,
						Preview:  preview,
					})
				}
			}

			// 2. If we are inside targetName's body -> record calledName as an Outgoing Callee!
			if fnName == targetName {
				defFile := fp
				defLine := cpos.Line
				defCol := cpos.Column
				if idx != nil {
					if syms := idx.ByName[calledName]; len(syms) > 0 {
						defFile = syms[0].FilePath
						defLine = syms[0].Line
						defCol = syms[0].Col
					}
				}
				label := calledName
				if calledPkgOrRecv != "" {
					label = calledPkgOrRecv + "." + calledName
				}
				key := fmt.Sprintf("%s->%s:%d", fnName, label, cpos.Line)
				if !seenCallee[key] {
					seenCallee[key] = true
					res.Callees = append(res.Callees, CallHierarchyEdge{
						FuncName: label,
						FilePath: defFile,
						Line:     defLine,
						Col:      defCol,
						Preview:  preview,
					})
				}
			}
			return true
		})
	}
}

var (
	reCallSiteIdent = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	reAsmCallTarget = regexp.MustCompile(`(?i)^\s*(?:call|callq|bl|jal)\s+([A-Za-z_.][A-Za-z0-9_.$]*)`)
)

func collectMultiLangCallHierarchy(fp, src, targetName string, idx *ProjectIndex, res *CallHierarchyResult, seenCaller, seenCallee map[string]bool) {
	lang := DetectLang(fp)
	syms := ExtractFileSymbols(fp, src)
	var funcSyms []Symbol
	for _, s := range syms {
		if s.Kind == SymFunc || s.Kind == SymMethod || s.Kind == SymLabel {
			funcSyms = append(funcSyms, s)
		}
	}
	sort.Slice(funcSyms, func(i, j int) bool { return funcSyms[i].Line < funcSyms[j].Line })

	lines := strings.Split(src, "\n")
	ownerAtLine := func(line1 int) string {
		owner := "<top-level>"
		for _, s := range funcSyms {
			if s.Line <= line1 {
				owner = s.Name
			} else {
				break
			}
		}
		return owner
	}

	for i, line := range lines {
		line1 := i + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		owner := ownerAtLine(line1)
		// Skip the declaration line of owner itself
		isDeclLine := false
		for _, s := range funcSyms {
			if s.Line == line1 && s.Name == owner {
				isDeclLine = true
				break
			}
		}

		var calledNames []string
		if lang == LangASM {
			if m := reAsmCallTarget.FindStringSubmatch(line); len(m) == 2 {
				calledNames = append(calledNames, m[1])
			}
		} else if !isDeclLine {
			for _, m := range reCallSiteIdent.FindAllStringSubmatch(line, -1) {
				if !cNonFuncKeywords[m[1]] && m[1] != "def" && m[1] != "class" {
					calledNames = append(calledNames, m[1])
				}
			}
		}

		for _, called := range calledNames {
			if called == targetName {
				key := fmt.Sprintf("%s:%d:%s", fp, line1, owner)
				if !seenCaller[key] {
					seenCaller[key] = true
					res.Callers = append(res.Callers, CallHierarchyEdge{
						FuncName: owner,
						FilePath: fp,
						Line:     line1,
						Col:      1,
						Preview:  trimmed,
					})
				}
			}
			if owner == targetName {
				defFile, defLine := fp, line1
				if idx != nil {
					if defs := idx.ByName[called]; len(defs) > 0 {
						defFile, defLine = defs[0].FilePath, defs[0].Line
					}
				}
				key := fmt.Sprintf("%s->%s:%d", owner, called, line1)
				if !seenCallee[key] {
					seenCallee[key] = true
					res.Callees = append(res.Callees, CallHierarchyEdge{
						FuncName: called,
						FilePath: defFile,
						Line:     defLine,
						Col:      1,
						Preview:  trimmed,
					})
				}
			}
		}
	}
}

func enclosingFuncNameAt(filePath, src string, cursorLine int) string {
	syms := ExtractFileSymbols(filePath, src)
	best := ""
	bestLine := -1
	for _, s := range syms {
		if (s.Kind == SymFunc || s.Kind == SymMethod || s.Kind == SymLabel) && s.Line <= cursorLine+1 && s.Line > bestLine {
			best = s.Name
			bestLine = s.Line
		}
	}
	return best
}

func isKeywordNotFunc(w string) bool {
	switch w {
	case "func", "type", "struct", "interface", "return", "if", "for", "range", "var", "const", "package", "import", "def", "class":
		return true
	}
	return false
}

// --- 4. Real Go-to-Implementations (Interface <-> Struct satisfaction & Method Implementations) ---

// ImplementationMatch describes a concrete implementation or satisfied interface discovered by AST analysis.
type ImplementationMatch struct {
	Label    string
	Detail   string
	Relation string // "implements", "implemented-by", "method-impl", "subclass", "definition"
	FilePath string
	Line     int
	Col      int
}

type goMethodSig struct {
	Name       string
	ParamTypes []string
	ResTypes   []string
	FilePath   string
	Line       int
	Col        int
	Signature  string
}

type goInterfaceDef struct {
	Name     string
	FilePath string
	Line     int
	Col      int
	Methods  []goMethodSig
}

type goStructDef struct {
	Name     string
	FilePath string
	Line     int
	Col      int
	Methods  map[string]goMethodSig
}

// FindImplementations resolves real interface <-> struct implementations, method implementations,
// Python class hierarchies, and C prototype definitions across the project.
func FindImplementations(fsys fs.FileSystem, projectRoot string, idx *ProjectIndex, activeFile, activeSrc string, cursorLine, cursorCol int) (string, []ImplementationMatch) {
	target := WordAt(activeSrc, cursorLine, cursorCol)
	if target == "" {
		return "", nil
	}

	files, _ := fsys.WalkFiles(projectRoot)
	var ifaces []goInterfaceDef
	structsByName := make(map[string]*goStructDef)
	var allMethods []struct {
		Recv string
		Sig  goMethodSig
	}

	for _, fp := range files {
		if !strings.HasSuffix(fp, ".go") {
			continue
		}
		src := activeSrc
		if fp != activeFile {
			var err error
			src, err = fsys.ReadFile(fp)
			if err != nil {
				continue
			}
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, fp, src, 0)
		if file == nil {
			_ = err
			continue
		}

		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok || ts.Name == nil {
						continue
					}
					pos := fset.Position(ts.Pos())
					switch t := ts.Type.(type) {
					case *ast.InterfaceType:
						idef := goInterfaceDef{
							Name:     ts.Name.Name,
							FilePath: fp,
							Line:     pos.Line,
							Col:      pos.Column,
						}
						if t.Methods != nil {
							for _, m := range t.Methods.List {
								ft, ok := m.Type.(*ast.FuncType)
								if !ok || len(m.Names) == 0 {
									continue
								}
								mpos := fset.Position(m.Pos())
								pTypes, rTypes := extractFuncTypeStrings(fset, ft)
								idef.Methods = append(idef.Methods, goMethodSig{
									Name:       m.Names[0].Name,
									ParamTypes: pTypes,
									ResTypes:   rTypes,
									FilePath:   fp,
									Line:       mpos.Line,
									Col:        mpos.Column,
									Signature:  m.Names[0].Name + exprToString(fset, ft)[4:],
								})
							}
						}
						ifaces = append(ifaces, idef)

					default:
						st := structsByName[ts.Name.Name]
						if st == nil {
							st = &goStructDef{
								Name:    ts.Name.Name,
								Methods: make(map[string]goMethodSig),
							}
							structsByName[ts.Name.Name] = st
						}
						st.FilePath = fp
						st.Line = pos.Line
						st.Col = pos.Column
					}
				}

			case *ast.FuncDecl:
				if d.Recv == nil || len(d.Recv.List) == 0 || d.Name == nil {
					continue
				}
				recvName := strings.TrimPrefix(exprToString(fset, d.Recv.List[0].Type), "*")
				pos := fset.Position(d.Pos())
				pTypes, rTypes := extractFuncTypeStrings(fset, d.Type)
				sig := goMethodSig{
					Name:       d.Name.Name,
					ParamTypes: pTypes,
					ResTypes:   rTypes,
					FilePath:   fp,
					Line:       pos.Line,
					Col:        pos.Column,
					Signature:  formatFuncSignature(d),
				}
				st := structsByName[recvName]
				if st == nil {
					st = &goStructDef{
						Name:     recvName,
						FilePath: fp,
						Line:     pos.Line,
						Col:      pos.Column,
						Methods:  make(map[string]goMethodSig),
					}
					structsByName[recvName] = st
				}
				st.Methods[d.Name.Name] = sig
				allMethods = append(allMethods, struct {
					Recv string
					Sig  goMethodSig
				}{Recv: recvName, Sig: sig})
			}
		}
	}

	var matches []ImplementationMatch

	// Case A: target is a Go Interface -> find all structs/types that satisfy its method set
	for _, iface := range ifaces {
		if iface.Name == target && len(iface.Methods) > 0 {
			for _, st := range structsByName {
				if st.Name == iface.Name {
					continue
				}
				if structSatisfiesInterface(st, iface) {
					matches = append(matches, ImplementationMatch{
						Label:    fmt.Sprintf("type %s (implements %s)", st.Name, iface.Name),
						Detail:   fmt.Sprintf("%s:%d", filepath.Base(st.FilePath), st.Line),
						Relation: "implemented-by",
						FilePath: st.FilePath,
						Line:     st.Line,
						Col:      st.Col,
					})
					for _, im := range iface.Methods {
						if ms, ok := st.Methods[im.Name]; ok {
							matches = append(matches, ImplementationMatch{
								Label:    fmt.Sprintf("  func (%s) %s", st.Name, ms.Name),
								Detail:   ms.Signature,
								Relation: "method-impl",
								FilePath: ms.FilePath,
								Line:     ms.Line,
								Col:      ms.Col,
							})
						}
					}
				}
			}
		}
	}

	// Case B: target is a Go Struct / Receiver type -> find all interfaces it implements + its receiver methods
	if st, ok := structsByName[target]; ok {
		for _, iface := range ifaces {
			if len(iface.Methods) > 0 && structSatisfiesInterface(st, iface) {
				matches = append(matches, ImplementationMatch{
					Label:    fmt.Sprintf("interface %s (satisfied by %s)", iface.Name, st.Name),
					Detail:   fmt.Sprintf("%s:%d (%d methods)", filepath.Base(iface.FilePath), iface.Line, len(iface.Methods)),
					Relation: "implements",
					FilePath: iface.FilePath,
					Line:     iface.Line,
					Col:      iface.Col,
				})
			}
		}
		for _, m := range allMethods {
			if m.Recv == target {
				matches = append(matches, ImplementationMatch{
					Label:    fmt.Sprintf("func (%s) %s", m.Recv, m.Sig.Name),
					Detail:   m.Sig.Signature,
					Relation: "method-impl",
					FilePath: m.Sig.FilePath,
					Line:     m.Sig.Line,
					Col:      m.Sig.Col,
				})
			}
		}
	}

	// Case C: target is a method name -> find all concrete receiver implementations + interface specifications
	for _, m := range allMethods {
		if m.Sig.Name == target {
			matches = append(matches, ImplementationMatch{
				Label:    fmt.Sprintf("func (%s) %s", m.Recv, m.Sig.Name),
				Detail:   m.Sig.Signature,
				Relation: "method-impl",
				FilePath: m.Sig.FilePath,
				Line:     m.Sig.Line,
				Col:      m.Sig.Col,
			})
		}
	}
	for _, iface := range ifaces {
		for _, im := range iface.Methods {
			if im.Name == target {
				matches = append(matches, ImplementationMatch{
					Label:    fmt.Sprintf("interface %s.%s", iface.Name, im.Name),
					Detail:   im.Signature,
					Relation: "interface-spec",
					FilePath: im.FilePath,
					Line:     im.Line,
					Col:      im.Col,
				})
			}
		}
	}

	// Case D: Python subclasses (`class Sub(Target):`) and C header/source definitions
	for _, fp := range files {
		lang := DetectLang(fp)
		if lang != LangPython && lang != LangC {
			continue
		}
		src, err := fsys.ReadFile(fp)
		if err != nil {
			continue
		}
		for i, ln := range strings.Split(src, "\n") {
			if lang == LangPython {
				if m := rePyClass.FindStringSubmatch(ln); len(m) == 4 && strings.Contains(m[3], target) {
					matches = append(matches, ImplementationMatch{
						Label:    fmt.Sprintf("class %s(%s)", m[2], m[3]),
						Detail:   fmt.Sprintf("subclass in %s:%d", filepath.Base(fp), i+1),
						Relation: "subclass",
						FilePath: fp,
						Line:     i + 1,
						Col:      1,
					})
				}
			} else if lang == LangC {
				if m := reCFunc.FindStringSubmatch(ln); len(m) == 4 && m[2] == target {
					matches = append(matches, ImplementationMatch{
						Label:    fmt.Sprintf("%s %s(%s)", strings.TrimSpace(m[1]), m[2], strings.TrimSpace(m[3])),
						Detail:   fmt.Sprintf("C implementation in %s:%d", filepath.Base(fp), i+1),
						Relation: "definition",
						FilePath: fp,
						Line:     i + 1,
						Col:      1,
					})
				}
			}
		}
	}

	// Fallback to indexed symbol definitions if none of the above matched
	if len(matches) == 0 && idx != nil {
		for _, sym := range idx.ByName[target] {
			matches = append(matches, ImplementationMatch{
				Label:    fmt.Sprintf("%s %s", sym.Kind, sym.Name),
				Detail:   sym.Signature,
				Relation: "definition",
				FilePath: sym.FilePath,
				Line:     sym.Line,
				Col:      sym.Col,
			})
		}
	}

	return target, matches
}

func extractFuncTypeStrings(fset *token.FileSet, ft *ast.FuncType) (params, results []string) {
	if ft == nil {
		return nil, nil
	}
	if ft.Params != nil {
		for _, fl := range ft.Params.List {
			t := exprToString(fset, fl.Type)
			count := len(fl.Names)
			if count == 0 {
				count = 1
			}
			for i := 0; i < count; i++ {
				params = append(params, t)
			}
		}
	}
	if ft.Results != nil {
		for _, fl := range ft.Results.List {
			t := exprToString(fset, fl.Type)
			count := len(fl.Names)
			if count == 0 {
				count = 1
			}
			for i := 0; i < count; i++ {
				results = append(results, t)
			}
		}
	}
	return params, results
}

func structSatisfiesInterface(st *goStructDef, iface goInterfaceDef) bool {
	if st == nil || len(iface.Methods) == 0 {
		return false
	}
	for _, req := range iface.Methods {
		got, ok := st.Methods[req.Name]
		if !ok {
			return false
		}
		if len(got.ParamTypes) != len(req.ParamTypes) || len(got.ResTypes) != len(req.ResTypes) {
			return false
		}
		for i := range req.ParamTypes {
			if got.ParamTypes[i] != req.ParamTypes[i] {
				return false
			}
		}
		for i := range req.ResTypes {
			if got.ResTypes[i] != req.ResTypes[i] {
				return false
			}
		}
	}
	return true
}
