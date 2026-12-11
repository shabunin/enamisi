package analysis

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// ActionKindDisassemble triggers real `objdump -d` disassembly output for C / ASM files.
const ActionKindDisassemble CodeActionKind = "disassemble"

func isIdentByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

// renameTokenAware renames whole identifiers in Python, C, or ASM while strictly skipping
// all string literals, character literals, docstrings, and comments.
func renameTokenAware(lang Lang, src, oldName, newName string) (string, int) {
	if oldName == "" || newName == "" || oldName == newName {
		return src, 0
	}
	var out strings.Builder
	out.Grow(len(src) + 32)
	n := len(src)
	i := 0
	count := 0

	for i < n {
		ch := src[i]

		// --- Comments ---
		if lang == LangPython && ch == '#' {
			start := i
			for i < n && src[i] != '\n' {
				i++
			}
			out.WriteString(src[start:i])
			continue
		}
		if (lang == LangC || lang == LangASM) && ch == '/' && i+1 < n && src[i+1] == '/' {
			start := i
			for i < n && src[i] != '\n' {
				i++
			}
			out.WriteString(src[start:i])
			continue
		}
		if lang == LangC && ch == '/' && i+1 < n && src[i+1] == '*' {
			start := i
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			out.WriteString(src[start:i])
			continue
		}
		if lang == LangASM && (ch == ';' || ch == '#') {
			// In AArch64 ASM, `#imm` inside an instruction is an immediate literal, not a comment!
			// Only treat `#` as a comment if it starts a line (after optional whitespace).
			isLineStart := true
			for k := i - 1; k >= 0 && src[k] != '\n'; k-- {
				if src[k] != ' ' && src[k] != '\t' {
					isLineStart = false
					break
				}
			}
			if ch == ';' || isLineStart {
				start := i
				for i < n && src[i] != '\n' {
					i++
				}
				out.WriteString(src[start:i])
				continue
			}
		}

		// --- Strings / Triple-quoted docstrings / Char literals ---
		if lang == LangPython && (ch == '"' || ch == '\'') && i+2 < n && src[i+1] == ch && src[i+2] == ch {
			quote := ch
			start := i
			i += 3
			for i+2 < n {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == quote && src[i+1] == quote && src[i+2] == quote {
					i += 3
					break
				}
				i++
			}
			if i > n {
				i = n
			}
			out.WriteString(src[start:i])
			continue
		}
		if ch == '"' || ch == '\'' {
			quote := ch
			start := i
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if src[i] == quote || src[i] == '\n' {
					i++
					break
				}
				i++
			}
			out.WriteString(src[start:i])
			continue
		}

		// --- Identifiers ---
		if isIdentByte(ch) && !(ch >= '0' && ch <= '9') {
			start := i
			for i < n && isIdentByte(src[i]) {
				i++
			}
			word := src[start:i]
			if word == oldName {
				out.WriteString(newName)
				count++
			} else {
				out.WriteString(word)
			}
			continue
		}

		out.WriteByte(ch)
		i++
	}
	return out.String(), count
}

// findIdentRefsTokenAware finds all identifier occurrences in Python, C, or ASM while strictly
// skipping comments, string literals, character literals, and Python triple-quoted docstrings.
func findIdentRefsTokenAware(lang Lang, fp, src, symbolName string) []Reference {
	lines := strings.Split(src, "\n")
	var refs []Reference
	n := len(src)
	i := 0
	lineNum := 1
	lineStart := 0

	advance := func(to int) {
		for i < to {
			if src[i] == '\n' {
				lineNum++
				lineStart = i + 1
			}
			i++
		}
	}

	for i < n {
		ch := src[i]
		if ch == '\n' {
			lineNum++
			lineStart = i + 1
			i++
			continue
		}
		// Comments
		if lang == LangPython && ch == '#' {
			j := i
			for j < n && src[j] != '\n' {
				j++
			}
			advance(j)
			continue
		}
		if (lang == LangC || lang == LangASM) && ch == '/' && i+1 < n && src[i+1] == '/' {
			j := i
			for j < n && src[j] != '\n' {
				j++
			}
			advance(j)
			continue
		}
		if lang == LangC && ch == '/' && i+1 < n && src[i+1] == '*' {
			j := i + 2
			for j+1 < n && !(src[j] == '*' && src[j+1] == '/') {
				j++
			}
			if j+1 < n {
				j += 2
			} else {
				j = n
			}
			advance(j)
			continue
		}
		if lang == LangASM && ch == ';' {
			j := i
			for j < n && src[j] != '\n' {
				j++
			}
			advance(j)
			continue
		}
		// Triple-quoted strings in Python
		if lang == LangPython && (ch == '"' || ch == '\'') && i+2 < n && src[i+1] == ch && src[i+2] == ch {
			quote := ch
			j := i + 3
			for j+2 < n {
				if src[j] == '\\' {
					j += 2
					continue
				}
				if src[j] == quote && src[j+1] == quote && src[j+2] == quote {
					j += 3
					break
				}
				j++
			}
			if j > n {
				j = n
			}
			advance(j)
			continue
		}
		// Single/double quoted strings
		if ch == '"' || ch == '\'' {
			quote := ch
			j := i + 1
			for j < n {
				if src[j] == '\\' && j+1 < n {
					j += 2
					continue
				}
				if src[j] == quote || src[j] == '\n' {
					j++
					break
				}
				j++
			}
			advance(j)
			continue
		}
		// Identifiers
		if isIdentByte(ch) && !(ch >= '0' && ch <= '9') {
			start := i
			col := (i - lineStart) + 1
			for i < n && isIdentByte(src[i]) {
				i++
			}
			if src[start:i] == symbolName {
				preview := ""
				if lineNum-1 >= 0 && lineNum-1 < len(lines) {
					preview = strings.TrimSpace(lines[lineNum-1])
				}
				refs = append(refs, Reference{
					FilePath: fp,
					Line:     lineNum,
					Col:      col,
					Preview:  preview,
				})
			}
			continue
		}
		i++
	}
	return refs
}

// --- Rich AST / Block Quick Actions for Python, C, and AArch64 ASM ---

func populateRichMultiLangCodeActions(
	ctx *SelectionContext,
	lang Lang,
	fsys interface{},
	filePath, src string,
	cursorLine, cursorCol int,
	selStartLine, selStartCol, selEndLine, selEndCol int,
	hasSel bool,
	idx *ProjectIndex,
	targets []RunTarget,
) {
	lines := strings.Split(src, "\n")
	cmt := CommentPrefix(filePath)

	if hasSel {
		lineSpan := selEndLine - selStartLine + 1
		ctx.NodeKind = "selection"
		ctx.Summary = fmt.Sprintf("%s selection · %d line(s) (Ln %d–%d)", LangBadge(lang), lineSpan, selStartLine+1, selEndLine+1)

		switch lang {
		case LangPython:
			addPythonSelectionActions(ctx, filePath, src, lines, selStartLine, selEndLine, targets)
		case LangC:
			addCSelectionActions(ctx, filePath, src, lines, selStartLine, selEndLine, targets)
		case LangASM:
			addAsmSelectionActions(ctx, filePath, src, lines, selStartLine, selEndLine, targets)
		}

		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "toggle-comment-sel", Title: fmt.Sprintf("Toggle `%s` comments on Ln %d–%d", cmt, selStartLine+1, selEndLine+1),
			Category: "Edit", Detail: "Comment or uncomment selected lines",
			Kind: ActionKindToggleComment,
		})
		if lineSpan >= 2 {
			if edit := buildSortLinesEdit(lines, selStartLine, selEndLine); edit != nil {
				ctx.Actions = append(ctx.Actions, CodeAction{
					ID: "sort-lines", Title: fmt.Sprintf("Sort selected %d lines alphabetically", lineSpan),
					Category: "Edit", Detail: "Ascending lexicographical sort",
					Kind: ActionKindReplaceRange, Edit: edit,
				})
			}
		}
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "format-file", Title: fmt.Sprintf("Format %s file", LangBadge(lang)),
			Category: "Edit", Detail: "Clean indentation & style",
			Kind: ActionKindFormatFile,
		})
		return
	}

	// Cursor-mode language-specific AST / Block expansion & code generation actions
	switch lang {
	case LangPython:
		addPythonCursorActions(ctx, filePath, src, lines, cursorLine)
	case LangC:
		addCCursorActions(ctx, filePath, src, lines, cursorLine)
	case LangASM:
		addAsmCursorActions(ctx, filePath, src, lines, cursorLine)
	}
}

// --- Python AST Quick Actions ---

func addPythonCursorActions(ctx *SelectionContext, filePath, src string, lines []string, cursorLine int) {
	spans := PythonASTSpansAt(filePath, src, cursorLine+1)
	seenKind := make(map[string]bool)
	var enclosingFunc *NativeASTSpan
	for i := range spans {
		sp := spans[i]
		if sp.Kind == "func" && enclosingFunc == nil {
			enclosingFunc = &spans[i]
		}
		if seenKind[sp.Kind] {
			continue
		}
		seenKind[sp.Kind] = true
		label := fmt.Sprintf("Select enclosing `%s` block (Ln %d–%d)", sp.Kind, sp.StartLine, sp.EndLine)
		if sp.Kind == "func" {
			label = fmt.Sprintf("Select enclosing `def %s` (Ln %d–%d)", sp.Name, sp.StartLine, sp.EndLine)
		} else if sp.Kind == "class" {
			label = fmt.Sprintf("Select enclosing `class %s` (Ln %d–%d)", sp.Name, sp.StartLine, sp.EndLine)
		}
		endCol := 0
		if sp.EndLine-1 >= 0 && sp.EndLine-1 < len(lines) {
			endCol = len(lines[sp.EndLine-1])
		}
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "select-py-" + sp.Kind,
			Title:    label,
			Category: "Select",
			Detail:   "Exact Python AST span — press Enter again for block refactors",
			Kind:     ActionKindSelectRange,
			SelStart: [2]int{sp.StartLine - 1, 0},
			SelEnd:   [2]int{sp.EndLine - 1, endCol},
		})
	}

	if enclosingFunc != nil && enclosingFunc.Name != "" {
		defIdx := enclosingFunc.StartLine - 1
		if defIdx >= 0 && defIdx < len(lines) {
			// Add docstring stub if missing
			hasDoc := defIdx+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[defIdx+1]), `"""`)
			if !hasDoc {
				indent := leadingWS(lines[defIdx]) + "    "
				ctx.Actions = append(ctx.Actions, CodeAction{
					ID:       "py-add-docstring",
					Title:    fmt.Sprintf("Add docstring stub to `def %s`", enclosingFunc.Name),
					Category: "Generate",
					Detail:   "Insert PEP 257 triple-quoted docstring",
					Kind:     ActionKindInsertLines,
					Edit: &TextEdit{
						StartLine: defIdx + 1,
						NewText:   fmt.Sprintf("%s\"\"\"%s: TODO describe behavior.\"\"\"\n", indent, enclosingFunc.Name),
					},
				})
			}
			// Generate unittest test stub
			if !strings.HasPrefix(enclosingFunc.Name, "test_") && !strings.HasPrefix(enclosingFunc.Name, "_") {
				stub := fmt.Sprintf("\ndef test_%s():\n    \"\"\"Unit test for %s.\"\"\"\n    assert %s is not None\n", enclosingFunc.Name, enclosingFunc.Name, enclosingFunc.Name)
				ctx.Actions = append(ctx.Actions, CodeAction{
					ID:       "py-gen-test",
					Title:    fmt.Sprintf("Generate `def test_%s()` unit test", enclosingFunc.Name),
					Category: "Generate",
					Detail:   "Runnable with Python Tests tab",
					Kind:     ActionKindInsertLines,
					Edit:     &TextEdit{StartLine: len(lines), NewText: stub},
				})
			}
		}
	}

	ctx.Actions = append(ctx.Actions,
		CodeAction{
			ID: "py-org-imports", Title: "Organize Python imports (AST sort & prune)",
			Category: "Edit", Detail: "Group stdlib/local imports & remove unused",
			Kind: ActionKindOrganizeImport,
		},
		CodeAction{
			ID: "format-file", Title: "Format Python file (PEP 8)",
			Category: "Edit", Detail: "Clean 4-space indentation & spacing",
			Kind: ActionKindFormatFile,
		},
	)
}

func addPythonSelectionActions(ctx *SelectionContext, filePath, src string, lines []string, startLine, endLine int, targets []RunTarget) {
	firstTrim := strings.TrimSpace(lines[startLine])
	if strings.HasPrefix(firstTrim, "if ") && strings.HasSuffix(firstTrim, ":") {
		ctx.NodeKind = "if"
		ctx.Summary = fmt.Sprintf("Python `if` block (Ln %d–%d)", startLine+1, endLine+1)
		if edit := buildInvertPythonIfEdit(lines, startLine, endLine); edit != nil {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID: "invert-py-if", Title: "Invert `if` condition & swap `else`",
				Category: "Refactor", Detail: "Negate Python boolean condition cleanly",
				Kind: ActionKindReplaceRange, Edit: edit,
			})
		}
	} else if strings.HasPrefix(firstTrim, "def ") || strings.HasPrefix(firstTrim, "async def ") {
		ctx.NodeKind = "func"
		ctx.Summary = fmt.Sprintf("Python function (Ln %d–%d)", startLine+1, endLine+1)
	}

	if edit := buildExtractPythonFuncEdit(lines, startLine, endLine); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "extract-py-func", Title: "Extract selection to `def helper(...)`",
			Category: "Refactor", Detail: "Move selected statements into reusable function",
			Kind: ActionKindReplaceRange, Edit: edit,
		})
	}
	if edit := buildWrapPythonLinesEdit(lines, startLine, endLine, "if cond:"); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "wrap-if-py", Title: "Wrap selection in `if cond:`",
			Category: "Refactor", Detail: "Python conditional guard",
			Kind: ActionKindReplaceRange, Edit: edit,
		})
	}
	if edit := buildWrapPythonTryEdit(lines, startLine, endLine); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "wrap-try-py", Title: "Wrap selection in `try: ... except Exception as e:`",
			Category: "Refactor", Detail: "Structured Python exception handler",
			Kind: ActionKindReplaceRange, Edit: edit,
		})
	}
}

func negatePythonCondition(cond string) string {
	c := strings.TrimSpace(cond)
	if strings.HasPrefix(c, "not ") {
		return strings.TrimSpace(strings.TrimPrefix(c, "not "))
	}
	pairs := [][2]string{
		{" is not ", " is "},
		{" is ", " is not "},
		{" not in ", " in "},
		{" in ", " not in "},
		{" == ", " != "},
		{" != ", " == "},
		{" <= ", " > "},
		{" >= ", " < "},
		{" < ", " >= "},
		{" > ", " <= "},
	}
	for _, p := range pairs {
		if strings.Contains(c, p[0]) {
			return strings.Replace(c, p[0], p[1], 1)
		}
	}
	return "not (" + c + ")"
}

func buildInvertPythonIfEdit(lines []string, startLine, endLine int) *TextEdit {
	if startLine < 0 || endLine >= len(lines) || endLine <= startLine {
		return nil
	}
	header := lines[startLine]
	indent := leadingWS(header)
	trimmed := strings.TrimSpace(header)
	if !strings.HasPrefix(trimmed, "if ") || !strings.HasSuffix(trimmed, ":") {
		return nil
	}
	cond := strings.TrimSuffix(strings.TrimPrefix(trimmed, "if "), ":")
	negCond := negatePythonCondition(cond)

	// Locate matching `else:` at same indentation level (abort if `elif` present)
	elseIdx := -1
	for i := startLine + 1; i <= endLine; i++ {
		if leadingWS(lines[i]) == indent {
			tr := strings.TrimSpace(lines[i])
			if strings.HasPrefix(tr, "elif ") {
				return nil
			}
			if tr == "else:" {
				elseIdx = i
				break
			}
		}
	}

	var replaced []string
	replaced = append(replaced, indent+"if "+negCond+":")
	if elseIdx > startLine {
		// Swap then-body and else-body
		replaced = append(replaced, lines[elseIdx+1:endLine+1]...)
		replaced = append(replaced, indent+"else:")
		replaced = append(replaced, lines[startLine+1:elseIdx]...)
	} else {
		replaced = append(replaced, lines[startLine+1:endLine+1]...)
	}

	out := make([]string, 0, len(lines))
	out = append(out, lines[:startLine]...)
	out = append(out, replaced...)
	out = append(out, lines[endLine+1:]...)
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

func buildWrapPythonTryEdit(lines []string, startLine, endLine int) *TextEdit {
	if startLine < 0 || endLine >= len(lines) || endLine < startLine {
		return nil
	}
	indent := leadingWS(lines[startLine])
	var wrapped []string
	wrapped = append(wrapped, indent+"try:")
	for i := startLine; i <= endLine; i++ {
		if strings.TrimSpace(lines[i]) == "" {
			wrapped = append(wrapped, "")
		} else {
			wrapped = append(wrapped, "    "+lines[i])
		}
	}
	wrapped = append(wrapped, indent+"except Exception as e:")
	wrapped = append(wrapped, indent+"    raise e")
	out := make([]string, 0, len(lines)+4)
	out = append(out, lines[:startLine]...)
	out = append(out, wrapped...)
	out = append(out, lines[endLine+1:]...)
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

func buildExtractPythonFuncEdit(lines []string, startLine, endLine int) *TextEdit {
	if startLine < 0 || endLine >= len(lines) || endLine < startLine {
		return nil
	}
	indent := leadingWS(lines[startLine])
	var body []string
	for i := startLine; i <= endLine; i++ {
		ln := strings.TrimPrefix(lines[i], indent)
		if strings.TrimSpace(ln) == "" {
			body = append(body, "")
		} else {
			body = append(body, "    "+ln)
		}
	}
	// Collect candidate free variables assigned before startLine and used in selection
	reAssign := regexp.MustCompile(`\b([a-z_][a-zA-Z0-9_]*)\s*=`)
	reIdent := regexp.MustCompile(`\b([a-z_][a-zA-Z0-9_]*)\b`)
	pyKW := map[string]bool{
		"if": true, "else": true, "elif": true, "for": true, "in": true, "while": true,
		"def": true, "class": true, "return": true, "import": true, "from": true, "as": true,
		"with": true, "try": true, "except": true, "finally": true, "pass": true, "break": true,
		"continue": true, "and": true, "or": true, "not": true, "is": true, "none": true,
		"print": true, "len": true, "range": true, "str": true, "int": true, "float": true, "list": true, "dict": true,
	}
	outerVars := make(map[string]bool)
	for i := 0; i < startLine; i++ {
		for _, m := range reAssign.FindAllStringSubmatch(lines[i], -1) {
			outerVars[m[1]] = true
		}
	}
	selText := strings.Join(lines[startLine:endLine+1], "\n")
	localAssigned := make(map[string]bool)
	for _, m := range reAssign.FindAllStringSubmatch(selText, -1) {
		localAssigned[m[1]] = true
	}
	paramSet := make(map[string]bool)
	for _, m := range reIdent.FindAllStringSubmatch(selText, -1) {
		v := m[1]
		if !pyKW[v] && outerVars[v] && !localAssigned[v] {
			paramSet[v] = true
		}
	}
	var params []string
	for p := range paramSet {
		params = append(params, p)
	}
	sort.Strings(params)
	paramStr := strings.Join(params, ", ")

	out := make([]string, 0, len(lines)+len(body)+4)
	out = append(out, lines[:startLine]...)
	out = append(out, fmt.Sprintf("%shelper(%s)", indent, paramStr))
	out = append(out, lines[endLine+1:]...)
	out = append(out, "", fmt.Sprintf("def helper(%s):", paramStr))
	out = append(out, body...)
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

// --- C Brace/Block Quick Actions ---

func findEnclosingCBlocks(lines []string, cursorLine int) []NativeASTSpan {
	type openBlock struct {
		kind      string
		name      string
		startLine int
		depth     int
	}
	var stack []openBlock
	var spans []NativeASTSpan
	depth := 0
	reControl := regexp.MustCompile(`^\s*(if|for|while|switch|struct|enum)\b`)

	for i, raw := range lines {
		code := stripLineComment(raw, "//")
		opens := strings.Count(code, "{")
		closes := strings.Count(code, "}")
		if opens > 0 {
			kind := "block"
			name := ""
			if m := reControl.FindStringSubmatch(code); len(m) == 2 {
				kind = m[1]
				name = m[1]
			} else if m := reCFunc.FindStringSubmatch(code); len(m) == 4 && !cNonFuncKeywords[m[2]] {
				kind = "func"
				name = m[2]
			} else if i > 0 {
				prev := stripLineComment(lines[i-1], "//")
				if m := reCFunc.FindStringSubmatch(prev); len(m) == 4 && !cNonFuncKeywords[m[2]] {
					kind = "func"
					name = m[2]
				}
			}
			for k := 0; k < opens; k++ {
				depth++
				stack = append(stack, openBlock{kind: kind, name: name, startLine: i + 1, depth: depth})
			}
		}
		for k := 0; k < closes; k++ {
			if len(stack) > 0 {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if top.kind != "block" && top.startLine <= cursorLine+1 && cursorLine+1 <= i+1 {
					spans = append(spans, NativeASTSpan{
						Kind: top.kind, Name: top.name, StartLine: top.startLine, EndLine: i + 1,
					})
				}
			}
			if depth > 0 {
				depth--
			}
		}
	}
	return spans
}

func addCCursorActions(ctx *SelectionContext, filePath, src string, lines []string, cursorLine int) {
	spans := findEnclosingCBlocks(lines, cursorLine)
	seen := make(map[string]bool)
	var encFunc *NativeASTSpan
	for i := range spans {
		sp := spans[i]
		if sp.Kind == "func" && encFunc == nil {
			encFunc = &spans[i]
		}
		if seen[sp.Kind] {
			continue
		}
		seen[sp.Kind] = true
		title := fmt.Sprintf("Select enclosing `%s` block (Ln %d–%d)", sp.Kind, sp.StartLine, sp.EndLine)
		if sp.Kind == "func" {
			title = fmt.Sprintf("Select enclosing `%s()` (Ln %d–%d)", sp.Name, sp.StartLine, sp.EndLine)
		}
		endCol := 0
		if sp.EndLine-1 >= 0 && sp.EndLine-1 < len(lines) {
			endCol = len(lines[sp.EndLine-1])
		}
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "select-c-" + sp.Kind, Title: title,
			Category: "Select", Detail: "Brace-matched C block — press Enter again for refactors",
			Kind:     ActionKindSelectRange,
			SelStart: [2]int{sp.StartLine - 1, 0},
			SelEnd:   [2]int{sp.EndLine - 1, endCol},
		})
	}

	if encFunc != nil && encFunc.Name != "" && encFunc.Name != "main" {
		fnLine := lines[encFunc.StartLine-1]
		proto := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(fnLine), "{")) + ";"
		if !strings.Contains(src, proto) {
			// Insert forward prototype right after last #include
			insLine := 0
			for i, l := range lines {
				if strings.HasPrefix(strings.TrimSpace(l), "#include") {
					insLine = i + 1
				}
			}
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID: "c-gen-proto", Title: fmt.Sprintf("Generate forward prototype `%s`", truncatePreview(proto, 36)),
				Category: "Generate", Detail: "Insert C declaration after #include block",
				Kind: ActionKindInsertLines,
				Edit: &TextEdit{StartLine: insLine, NewText: proto + "\n"},
			})
		}
		// Generate C docblock
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "c-add-doc", Title: fmt.Sprintf("Add C docblock comment above `%s()`", encFunc.Name),
			Category: "Generate", Detail: "Insert /* ... */ documentation header",
			Kind: ActionKindInsertLines,
			Edit: &TextEdit{
				StartLine: encFunc.StartLine - 1,
				NewText:   fmt.Sprintf("/* %s - TODO describe function. */\n", encFunc.Name),
			},
		})
	}

	ctx.Actions = append(ctx.Actions,
		CodeAction{
			ID: "c-disasm", Title: fmt.Sprintf("Disassemble %s (objdump -d -S)", path.Base(filePath)),
			Category: "Debug", Detail: "Inspect compiled machine instructions",
			Kind: ActionKindDisassemble,
		},
		CodeAction{
			ID: "c-org-includes", Title: "Organize C `#include` headers (auto-add & sort)",
			Category: "Edit", Detail: "Add missing stdlib headers & group <...> before \"...\"",
			Kind: ActionKindOrganizeImport,
		},
		CodeAction{
			ID: "format-file", Title: "Format C file (K&R / clang-format)",
			Category: "Edit", Detail: "Clean brace indentation & spacing",
			Kind: ActionKindFormatFile,
		},
	)
}

func addCSelectionActions(ctx *SelectionContext, filePath, src string, lines []string, startLine, endLine int, targets []RunTarget) {
	firstTrim := strings.TrimSpace(lines[startLine])
	if strings.HasPrefix(firstTrim, "if (") || strings.HasPrefix(firstTrim, "if(") {
		ctx.NodeKind = "if"
		ctx.Summary = fmt.Sprintf("C `if` block (Ln %d–%d)", startLine+1, endLine+1)
		if edit := buildInvertCIfEdit(lines, startLine, endLine); edit != nil {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID: "invert-c-if", Title: "Invert C `if (...)` condition",
				Category: "Refactor", Detail: "Negate comparison operator cleanly",
				Kind: ActionKindReplaceRange, Edit: edit,
			})
		}
	}
	if edit := buildExtractCFuncEdit(lines, startLine, endLine); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "extract-c-func", Title: "Extract selection to `static void helper(void)`",
			Category: "Refactor", Detail: "Move statements into static helper function",
			Kind: ActionKindReplaceRange, Edit: edit,
		})
	}
	if edit := buildWrapLinesEdit(lines, startLine, endLine, "if (cond) {", "}"); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "wrap-if-c", Title: "Wrap selection in `if (cond) { ... }`",
			Category: "Refactor", Detail: "C conditional block wrapper",
			Kind: ActionKindReplaceRange, Edit: edit,
		})
	}
	if edit := buildWrapLinesEdit(lines, startLine, endLine, "for (int i = 0; i < n; i++) {", "}"); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "wrap-for-c", Title: "Wrap selection in `for (int i = 0; i < n; i++) { ... }`",
			Category: "Refactor", Detail: "C counted loop wrapper",
			Kind: ActionKindReplaceRange, Edit: edit,
		})
	}
	if edit := buildWrapRawLinesEdit(lines, startLine, endLine, "#ifdef DEBUG", "#endif"); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "wrap-ifdef-c", Title: "Wrap selection in `#ifdef DEBUG ... #endif`",
			Category: "Refactor", Detail: "Conditional compilation guard",
			Kind: ActionKindReplaceRange, Edit: edit,
		})
	}
}

func buildInvertCIfEdit(lines []string, startLine, endLine int) *TextEdit {
	ln := lines[startLine]
	openIdx := strings.Index(ln, "(")
	closeIdx := strings.LastIndex(ln, ")")
	if openIdx < 0 || closeIdx <= openIdx {
		return nil
	}
	cond := strings.TrimSpace(ln[openIdx+1 : closeIdx])
	neg := negateCCondition(cond)
	out := append([]string(nil), lines...)
	out[startLine] = ln[:openIdx+1] + neg + ln[closeIdx:]
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

func negateCCondition(cond string) string {
	c := strings.TrimSpace(cond)
	if strings.HasPrefix(c, "!") {
		return strings.TrimSpace(strings.TrimPrefix(c, "!"))
	}
	pairs := [][2]string{
		{"==", "!="}, {"!=", "=="},
		{"<=", ">"}, {">=", "<"},
		{"<", ">="}, {">", "<="},
	}
	for _, p := range pairs {
		if strings.Contains(c, p[0]) {
			return strings.Replace(c, p[0], p[1], 1)
		}
	}
	return "!(" + c + ")"
}

func buildExtractCFuncEdit(lines []string, startLine, endLine int) *TextEdit {
	if startLine < 0 || endLine >= len(lines) || endLine < startLine {
		return nil
	}
	indent := leadingWS(lines[startLine])
	var body []string
	for i := startLine; i <= endLine; i++ {
		ln := strings.TrimPrefix(lines[i], indent)
		body = append(body, "    "+ln)
	}
	out := make([]string, 0, len(lines)+len(body)+5)
	out = append(out, lines[:startLine]...)
	out = append(out, indent+"helper();")
	out = append(out, lines[endLine+1:]...)
	out = append(out, "", "static void helper(void) {")
	out = append(out, body...)
	out = append(out, "}")
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

func buildWrapRawLinesEdit(lines []string, startLine, endLine int, top, bottom string) *TextEdit {
	if startLine < 0 || endLine >= len(lines) || endLine < startLine {
		return nil
	}
	out := make([]string, 0, len(lines)+2)
	out = append(out, lines[:startLine]...)
	out = append(out, top)
	out = append(out, lines[startLine:endLine+1]...)
	out = append(out, bottom)
	out = append(out, lines[endLine+1:]...)
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

// --- AArch64 ASM Label/Procedure Quick Actions ---

func findEnclosingAsmLabel(lines []string, cursorLine int) *NativeASTSpan {
	start := -1
	name := ""
	for i := cursorLine; i >= 0; i-- {
		if m := reAsmLabel.FindStringSubmatch(lines[i]); len(m) == 2 && !strings.HasPrefix(m[1], ".") {
			start = i
			name = m[1]
			break
		}
	}
	if start < 0 {
		return nil
	}
	end := len(lines) - 1
	for i := start + 1; i < len(lines); i++ {
		if m := reAsmLabel.FindStringSubmatch(lines[i]); len(m) == 2 && !strings.HasPrefix(m[1], ".") {
			end = i - 1
			for end > start && strings.TrimSpace(lines[end]) == "" {
				end--
			}
			break
		}
	}
	return &NativeASTSpan{Kind: "label", Name: name, StartLine: start + 1, EndLine: end + 1}
}

func addAsmCursorActions(ctx *SelectionContext, filePath, src string, lines []string, cursorLine int) {
	if sp := findEnclosingAsmLabel(lines, cursorLine); sp != nil {
		endCol := len(lines[sp.EndLine-1])
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "select-asm-label",
			Title:    fmt.Sprintf("Select enclosing `%s:` block (Ln %d–%d)", sp.Name, sp.StartLine, sp.EndLine),
			Category: "Select",
			Detail:   "Highlight ASM subroutine/label — press Enter for refactors",
			Kind:     ActionKindSelectRange,
			SelStart: [2]int{sp.StartLine - 1, 0},
			SelEnd:   [2]int{sp.EndLine - 1, endCol},
		})
		if !strings.Contains(src, ".global "+sp.Name) && !strings.Contains(src, ".globl "+sp.Name) {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "asm-export-global",
				Title:    fmt.Sprintf("Export `.global %s` linker symbol", sp.Name),
				Category: "Generate",
				Detail:   "Insert .global directive above label",
				Kind:     ActionKindInsertLines,
				Edit:     &TextEdit{StartLine: sp.StartLine - 1, NewText: fmt.Sprintf(".global %s\n", sp.Name)},
			})
		}
		if IsX86AsmSource(src) {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "asm-insert-frame",
				Title:    fmt.Sprintf("Insert x86-64 frame prologue (`pushq %%rbp`) in `%s`", sp.Name),
				Category: "Generate",
				Detail:   "System V AMD64 stack frame setup",
				Kind:     ActionKindInsertLines,
				Edit: &TextEdit{
					StartLine: sp.StartLine,
					NewText:   "    pushq   %rbp\n    movq    %rsp, %rbp\n",
				},
			})
		} else {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "asm-insert-frame",
				Title:    fmt.Sprintf("Insert AArch64 frame prologue (`stp x29, x30`) in `%s`", sp.Name),
				Category: "Generate",
				Detail:   "16-byte aligned AAPCS64 stack frame setup",
				Kind:     ActionKindInsertLines,
				Edit: &TextEdit{
					StartLine: sp.StartLine,
					NewText:   "    stp     x29, x30, [sp, #-16]!\n    mov     x29, sp\n",
				},
			})
		}
	}

	ctx.Actions = append(ctx.Actions,
		CodeAction{
			ID: "asm-disasm", Title: "Disassemble machine code (objdump -d)",
			Category: "Debug", Detail: "Run as + objdump -d for opcodes",
			Kind: ActionKindDisassemble,
		},
		CodeAction{
			ID: "format-file", Title: "Format & align ASM instruction columns",
			Category: "Edit", Detail: "Align labels, mnemonics, operands & comments",
			Kind: ActionKindFormatFile,
		},
	)
}

func addAsmSelectionActions(ctx *SelectionContext, filePath, src string, lines []string, startLine, endLine int, targets []RunTarget) {
	isX86 := IsX86AsmSource(src)
	if edit := buildExtractAsmSubroutineEdit(lines, startLine, endLine, isX86); edit != nil {
		title := "Extract selection to AArch64 subroutine + `bl helper`"
		detail := "Wrap in stp/ldp x29, x30 frame + ret"
		if isX86 {
			title = "Extract selection to x86-64 subroutine + `call helper`"
			detail = "Wrap in pushq/popq %rbp frame + retq"
		}
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "extract-asm-sub", Title: title,
			Category: "Refactor", Detail: detail,
			Kind: ActionKindReplaceRange, Edit: edit,
		})
	}
	top, bottom := "    stp     x29, x30, [sp, #-16]!\n    mov     x29, sp", "    ldp     x29, x30, [sp], #16"
	wrapTitle := "Wrap selection in AArch64 `stp`/`ldp` frame save/restore"
	if isX86 {
		top, bottom = "    pushq   %rbp\n    movq    %rsp, %rbp", "    popq    %rbp"
		wrapTitle = "Wrap selection in x86-64 `pushq`/`popq %rbp` frame"
	}
	if edit := buildWrapRawLinesEdit(lines, startLine, endLine, top, bottom); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID: "wrap-asm-frame", Title: wrapTitle,
			Category: "Refactor", Detail: "Preserve frame pointer across block",
			Kind: ActionKindReplaceRange, Edit: edit,
		})
	}
}

func buildExtractAsmSubroutineEdit(lines []string, startLine, endLine int, isX86 bool) *TextEdit {
	if startLine < 0 || endLine >= len(lines) || endLine < startLine {
		return nil
	}
	out := make([]string, 0, len(lines)+8)
	out = append(out, lines[:startLine]...)
	if isX86 {
		out = append(out, "    call    helper")
		out = append(out, lines[endLine+1:]...)
		out = append(out,
			"",
			"helper:",
			"    pushq   %rbp",
			"    movq    %rsp, %rbp",
		)
		out = append(out, lines[startLine:endLine+1]...)
		out = append(out,
			"    popq    %rbp",
			"    retq",
		)
	} else {
		out = append(out, "    bl      helper")
		out = append(out, lines[endLine+1:]...)
		out = append(out,
			"",
			"helper:",
			"    stp     x29, x30, [sp, #-16]!",
			"    mov     x29, sp",
		)
		out = append(out, lines[startLine:endLine+1]...)
		out = append(out,
			"    ldp     x29, x30, [sp], #16",
			"    ret",
		)
	}
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}
