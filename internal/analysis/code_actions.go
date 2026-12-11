package analysis

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"path"
	"sort"
	"strings"
	"unicode"

	"charm-ide/internal/fs"
)

// CodeActionKind classifies what a Quick Action executes when selected.
type CodeActionKind string

const (
	ActionKindGotoDef         CodeActionKind = "goto-def"
	ActionKindShowDoc         CodeActionKind = "show-doc"
	ActionKindFindRefs        CodeActionKind = "find-refs"
	ActionKindBrowseStdlib    CodeActionKind = "browse-stdlib"
	ActionKindRenameSymbol    CodeActionKind = "rename-symbol"
	ActionKindSelectRange     CodeActionKind = "select-range"
	ActionKindReplaceRange    CodeActionKind = "replace-range"
	ActionKindInsertLines     CodeActionKind = "insert-lines"
	ActionKindToggleComment   CodeActionKind = "toggle-comment"
	ActionKindToggleBreakpt   CodeActionKind = "toggle-breakpoint"
	ActionKindRunTarget       CodeActionKind = "run-target"
	ActionKindDebugTarget     CodeActionKind = "debug-target"
	ActionKindFormatFile      CodeActionKind = "format-file"
	ActionKindOrganizeImport  CodeActionKind = "organize-imports"
	ActionKindDiagnosticFix   CodeActionKind = "diagnostic-fix"
	ActionKindCallHierarchy   CodeActionKind = "call-hierarchy"
	ActionKindImplementations CodeActionKind = "implementations"
	ActionKindCreateScratch   CodeActionKind = "create-scratch"
)

// TextEdit describes a line/column replacement or full-source rewrite produced by an AST action.
type TextEdit struct {
	StartLine int    // 0-indexed inclusive
	StartCol  int    // 0-indexed byte col
	EndLine   int    // 0-indexed inclusive
	EndCol    int    // 0-indexed byte col
	NewText   string // replacement text
	FullFile  bool   // if true, NewText replaces the entire buffer cleanly
}

// CodeAction is one context-aware action displayed in the Quick Actions menu (Enter / Space a).
type CodeAction struct {
	ID       string
	Title    string
	Category string // "Nav", "Docs", "Refactor", "Select", "Generate", "Fix", "Run", "Edit"
	Detail   string
	Kind     CodeActionKind
	Payload  string // target symbol, stdlib package, runnable func name, etc.
	SelStart [2]int // 0-indexed [line, col] for ActionKindSelectRange
	SelEnd   [2]int // 0-indexed [line, col] for ActionKindSelectRange
	Edit     *TextEdit
	DiagFix  *QuickFix
}

// SelectionContext describes what AST node or token is currently highlighted.
type SelectionContext struct {
	Summary    string // e.g. "fmt.Println (Go stdlib func)", "if-statement (Ln 12-18)", "func Fib (Ln 20-27)"
	Token      string // bare token under cursor (when no multi-char selection)
	TokenStart int    // 0-indexed byte start on cursor line
	TokenEnd   int    // 0-indexed byte end on cursor line
	NodeKind   string // "if", "for", "func", "struct", "expr", "import", "symbol", "selection", "line"
	HasSel     bool
	Actions    []CodeAction
}

// TokenBoundsAt returns the identifier/token (and its 0-indexed byte [start, end) bounds) at (line, col).
func TokenBoundsAt(src string, line, col int) (tok string, start, end int) {
	lines := strings.Split(src, "\n")
	if line < 0 || line >= len(lines) {
		return "", -1, -1
	}
	ln := lines[line]
	if len(ln) == 0 {
		return "", -1, -1
	}
	if col >= len(ln) {
		col = len(ln) - 1
	}
	if col < 0 {
		col = 0
	}
	isIdent := func(b byte) bool {
		return unicode.IsLetter(rune(b)) || unicode.IsDigit(rune(b)) || b == '_'
	}
	if !isIdent(ln[col]) && col > 0 && isIdent(ln[col-1]) {
		col--
	}
	if !isIdent(ln[col]) {
		return "", -1, -1
	}
	start = col
	for start > 0 && isIdent(ln[start-1]) {
		start--
	}
	end = col + 1
	for end < len(ln) && isIdent(ln[end]) {
		end++
	}
	return ln[start:end], start, end
}

// AnalyzeCodeActions inspects the active token OR selected code fragment using real AST analysis
// (go/parser + go/ast for Go, structured block/symbol analysis for C/Python/ASM) and enumerates
// every valid, executable Quick Action for that exact selection.
func AnalyzeCodeActions(
	fsys fs.FileSystem,
	filePath, src string,
	cursorLine, cursorCol int,
	selStartLine, selStartCol, selEndLine, selEndCol int,
	hasSel bool,
	idx *ProjectIndex,
	diags []Diagnostic,
	targets []RunTarget,
) SelectionContext {
	lang := DetectLang(filePath)
	ctx := SelectionContext{
		HasSel: hasSel,
	}

	// Compute token under cursor when not actively selecting a multi-char fragment
	if !hasSel {
		tok, ts, te := TokenBoundsAt(src, cursorLine, cursorCol)
		ctx.Token = tok
		ctx.TokenStart = ts
		ctx.TokenEnd = te
	}

	// 1. Diagnostic QuickFixes on cursor line or intersecting selection always come first.
	for _, d := range diags {
		inRange := d.Line-1 == cursorLine
		if hasSel {
			inRange = d.Line-1 >= selStartLine && d.Line-1 <= selEndLine
		}
		if !inRange {
			continue
		}
		if d.Code == "GO-IMPORT" {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "fix-imports",
				Title:    "Fix unused/missing imports (:imports)",
				Category: "Fix",
				Detail:   d.Message,
				Kind:     ActionKindOrganizeImport,
			})
		} else if d.Fix != nil {
			fixCopy := *d.Fix
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       fmt.Sprintf("diag-fix:%s:%d:%d", d.Code, d.Line, d.Col),
				Title:    "QuickFix: " + d.Fix.Title,
				Category: "Fix",
				Detail:   fmt.Sprintf("[%s] %s", d.Code, d.Message),
				Kind:     ActionKindDiagnosticFix,
				DiagFix:  &fixCopy,
			})
		}
	}

	if lang == LangGo {
		analyzeGoCodeActions(&ctx, fsys, filePath, src, cursorLine, cursorCol, selStartLine, selStartCol, selEndLine, selEndCol, hasSel, idx, targets)
	} else {
		analyzeMultiLangCodeActions(&ctx, lang, fsys, filePath, src, cursorLine, cursorCol, selStartLine, selStartCol, selEndLine, selEndCol, hasSel, idx, targets)
	}

	// Deduplicate actions by ID while keeping order
	seen := make(map[string]bool, len(ctx.Actions))
	deduped := make([]CodeAction, 0, len(ctx.Actions))
	for _, a := range ctx.Actions {
		if seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		deduped = append(deduped, a)
	}
	ctx.Actions = deduped
	return ctx
}

func analyzeGoCodeActions(
	ctx *SelectionContext,
	fsys fs.FileSystem,
	filePath, src string,
	cursorLine, cursorCol int,
	selStartLine, selStartCol, selEndLine, selEndCol int,
	hasSel bool,
	idx *ProjectIndex,
	targets []RunTarget,
) {
	lines := strings.Split(src, "\n")
	fset := token.NewFileSet()
	file, parseErr := parser.ParseFile(fset, filePath, src, parser.ParseComments)
	_ = parseErr

	// Compute byte offsets for cursor and selection
	cursorOff := lineColToOffset(lines, cursorLine, cursorCol)
	selStartOff := lineColToOffset(lines, selStartLine, selStartCol)
	selEndOff := lineColToOffset(lines, selEndLine, selEndCol)

	var (
		enclosingFunc *ast.FuncDecl
		enclosingIf   *ast.IfStmt
		enclosingFor  ast.Node // *ast.ForStmt or *ast.RangeStmt
		enclosingType *ast.TypeSpec
		enclosingDecl ast.Decl
		selectedNode  ast.Node
	)

	if file != nil {
		// Walk AST to locate enclosing structures around cursor / selection
		lo, hi := cursorOff, cursorOff
		if hasSel && selEndOff > selStartOff {
			lo, hi = selStartOff, selEndOff
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			nStart := fset.Position(n.Pos()).Offset
			nEnd := fset.Position(n.End()).Offset
			if nStart > hi || nEnd < lo {
				return false
			}
			// Enclosing nodes contain [lo, hi]
			if nStart <= lo && nEnd >= hi {
				switch x := n.(type) {
				case *ast.FuncDecl:
					enclosingFunc = x
					enclosingDecl = x
				case *ast.IfStmt:
					enclosingIf = x
				case *ast.ForStmt:
					enclosingFor = x
				case *ast.RangeStmt:
					enclosingFor = x
				case *ast.TypeSpec:
					enclosingType = x
				case *ast.GenDecl:
					enclosingDecl = x
				}
			}
			// For explicit selection, detect if the selection closely matches a specific AST node
			if hasSel && selEndOff > selStartOff {
				if nodeMatchesSelection(src, nStart, nEnd, selStartOff, selEndOff) {
					switch n.(type) {
					case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.FuncDecl, *ast.TypeSpec, *ast.SwitchStmt, *ast.BlockStmt, ast.Expr, ast.Stmt:
						if selectedNode == nil || nodePriority(n) >= nodePriority(selectedNode) {
							selectedNode = n
						}
					}
				}
			}
			return true
		})
	}

	// =========================================================================
	// CASE 1: EXPLICIT CODE FRAGMENT SELECTION (Visual / Visual-Line mode)
	// =========================================================================
	if hasSel && selEndOff > selStartOff {
		lineSpan := selEndLine - selStartLine + 1
		ctx.NodeKind = "selection"
		ctx.Summary = fmt.Sprintf("Selection · %d line(s) (Ln %d–%d)", lineSpan, selStartLine+1, selEndLine+1)

		// Detect exact selected AST node kind for smart, tailored refactorings!
		switch n := selectedNode.(type) {
		case *ast.IfStmt:
			ctx.NodeKind = "if"
			ctx.Summary = fmt.Sprintf("if statement (Ln %d–%d)", fset.Position(n.Pos()).Line, fset.Position(n.End()).Line)
			addGoIfActions(ctx, fset, src, n)
		case *ast.FuncDecl:
			ctx.NodeKind = "func"
			ctx.Summary = fmt.Sprintf("func %s (Ln %d–%d)", n.Name.Name, fset.Position(n.Pos()).Line, fset.Position(n.End()).Line)
			addGoFuncActions(ctx, fset, src, filePath, n, targets)
		case *ast.ForStmt:
			ctx.NodeKind = "for"
			ctx.Summary = fmt.Sprintf("for loop (Ln %d–%d)", fset.Position(n.Pos()).Line, fset.Position(n.End()).Line)
			addGoForActions(ctx, fset, src, n)
		case *ast.RangeStmt:
			ctx.NodeKind = "for"
			ctx.Summary = fmt.Sprintf("for range loop (Ln %d–%d)", fset.Position(n.Pos()).Line, fset.Position(n.End()).Line)
			addGoForActions(ctx, fset, src, n)
		case *ast.TypeSpec:
			ctx.NodeKind = "type"
			ctx.Summary = fmt.Sprintf("type %s (Ln %d–%d)", n.Name.Name, fset.Position(n.Pos()).Line, fset.Position(n.End()).Line)
			addGoTypeActions(ctx, fset, src, n, enclosingDecl)
		default:
			// Even if the user selected slightly loosely across an if-statement or func, check enclosing node overlap
			if enclosingIf != nil && spansSameLines(fset, enclosingIf, selStartLine+1, selEndLine+1) {
				ctx.NodeKind = "if"
				ctx.Summary = fmt.Sprintf("if statement (Ln %d–%d)", fset.Position(enclosingIf.Pos()).Line, fset.Position(enclosingIf.End()).Line)
				addGoIfActions(ctx, fset, src, enclosingIf)
			} else if enclosingFunc != nil && spansSameLines(fset, enclosingFunc, selStartLine+1, selEndLine+1) {
				ctx.NodeKind = "func"
				ctx.Summary = fmt.Sprintf("func %s (Ln %d–%d)", enclosingFunc.Name.Name, fset.Position(enclosingFunc.Pos()).Line, fset.Position(enclosingFunc.End()).Line)
				addGoFuncActions(ctx, fset, src, filePath, enclosingFunc, targets)
			} else if enclosingType != nil && spansSameLines(fset, enclosingType, selStartLine+1, selEndLine+1) {
				ctx.NodeKind = "type"
				ctx.Summary = fmt.Sprintf("type %s (Ln %d–%d)", enclosingType.Name.Name, fset.Position(enclosingType.Pos()).Line, fset.Position(enclosingType.End()).Line)
				addGoTypeActions(ctx, fset, src, enclosingType, enclosingDecl)
			} else if expr, ok := selectedNode.(ast.Expr); ok && selStartLine == selEndLine {
				ctx.NodeKind = "expr"
				exprTxt := strings.TrimSpace(src[selStartOff:selEndOff])
				ctx.Summary = fmt.Sprintf("expression %q", truncatePreview(exprTxt, 28))
				if edit := buildExtractVarEdit(lines, selStartLine, selStartCol, selEndCol, exprTxt); edit != nil {
					ctx.Actions = append(ctx.Actions, CodeAction{
						ID:       "extract-var",
						Title:    "Extract expression to local variable `val := ...`",
						Category: "Refactor",
						Detail:   "Hoist selected expression into a new variable above this line",
						Kind:     ActionKindReplaceRange,
						Edit:     edit,
					})
				}
				_ = expr
			}
		}

		// Extract statements to a new Go function (using real AST free-variable analysis!)
		if enclosingFunc != nil && ctx.NodeKind != "func" && ctx.NodeKind != "type" {
			if edit, sig := buildExtractFuncEdit(fset, file, src, enclosingFunc, selStartLine, selEndLine); edit != nil {
				ctx.Actions = append(ctx.Actions, CodeAction{
					ID:       "extract-func",
					Title:    "Extract selection to function `" + sig + "`",
					Category: "Refactor",
					Detail:   "AST-analyzed free variables become parameters of new helper func",
					Kind:     ActionKindReplaceRange,
					Edit:     edit,
				})
			}
		}

		// Wrap selection helpers (real structured Go block wrappers)
		if ctx.NodeKind != "func" && ctx.NodeKind != "type" {
			if edit := buildWrapLinesEdit(lines, selStartLine, selEndLine, "if cond {", "}"); edit != nil {
				ctx.Actions = append(ctx.Actions, CodeAction{
					ID:       "wrap-if",
					Title:    "Wrap selection in `if cond { ... }`",
					Category: "Refactor",
					Detail:   fmt.Sprintf("Surround Ln %d–%d with conditional block", selStartLine+1, selEndLine+1),
					Kind:     ActionKindReplaceRange,
					Edit:     edit,
				})
			}
			if edit := buildWrapLinesEdit(lines, selStartLine, selEndLine, "go func() {", "}()"); edit != nil {
				ctx.Actions = append(ctx.Actions, CodeAction{
					ID:       "wrap-goroutine",
					Title:    "Wrap selection in goroutine `go func() { ... }()`",
					Category: "Refactor",
					Detail:   fmt.Sprintf("Run Ln %d–%d asynchronously in a goroutine", selStartLine+1, selEndLine+1),
					Kind:     ActionKindReplaceRange,
					Edit:     edit,
				})
			}
			if edit := buildWrapLinesEdit(lines, selStartLine, selEndLine, "defer func() {", "}()"); edit != nil {
				ctx.Actions = append(ctx.Actions, CodeAction{
					ID:       "wrap-defer",
					Title:    "Wrap selection in `defer func() { ... }()`",
					Category: "Refactor",
					Detail:   fmt.Sprintf("Defer Ln %d–%d until enclosing function returns", selStartLine+1, selEndLine+1),
					Kind:     ActionKindReplaceRange,
					Edit:     edit,
				})
			}
		}

		// General selection actions
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "toggle-comment-sel",
			Title:    fmt.Sprintf("Toggle `//` comments on Ln %d–%d", selStartLine+1, selEndLine+1),
			Category: "Edit",
			Detail:   "Comment or uncomment every selected line",
			Kind:     ActionKindToggleComment,
		})
		if lineSpan >= 2 {
			if edit := buildSortLinesEdit(lines, selStartLine, selEndLine); edit != nil {
				ctx.Actions = append(ctx.Actions, CodeAction{
					ID:       "sort-lines",
					Title:    fmt.Sprintf("Sort selected %d lines alphabetically", lineSpan),
					Category: "Edit",
					Detail:   "Ascending lexicographical sort",
					Kind:     ActionKindReplaceRange,
					Edit:     edit,
				})
			}
		}
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "create-scratch-sel",
			Title:    "Create new Scratch File from selection (:scratch)",
			Category: "Generate",
			Detail:   "Open selected code in a runnable sandbox scratch file",
			Kind:     ActionKindCreateScratch,
		})
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "gofmt-file",
			Title:    "Format file (gofmt)",
			Category: "Edit",
			Detail:   "Format active buffer",
			Kind:     ActionKindFormatFile,
		})
		return
	}

	// =========================================================================
	// CASE 2: SINGLE TOKEN UNDER CURSOR (Normal / Cursor Mode)
	// =========================================================================
	tok := ctx.Token
	impPath := ImportPathAt(src, cursorLine, cursorCol)
	def := ResolveDefinition(fsys, filePath, src, cursorLine, cursorCol, idx)
	hover := ResolveHover(fsys, filePath, src, cursorLine, cursorCol, idx)

	switch {
	case impPath != "":
		ctx.NodeKind = "import"
		ctx.Summary = fmt.Sprintf("import %q", impPath)
		if hover != nil {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "show-doc",
				Title:    fmt.Sprintf("Show GoDoc for package %q", impPath),
				Category: "Docs",
				Detail:   truncatePreview(hover.Doc, 52),
				Kind:     ActionKindShowDoc,
				Payload:  impPath,
			})
		}
		if _, ok := PrimaryPackageFile(fsys, impPath); ok {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "browse-stdlib:" + impPath,
				Title:    fmt.Sprintf("Open stdlib source (%s)", impPath),
				Category: "Nav",
				Detail:   "GOROOT/src/" + impPath,
				Kind:     ActionKindBrowseStdlib,
				Payload:  impPath,
			})
		}
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "find-refs",
			Title:    fmt.Sprintf("Find all usages of `%s` in project", path.Base(impPath)),
			Category: "Nav",
			Detail:   "Project-wide go/scanner reference search",
			Kind:     ActionKindFindRefs,
			Payload:  path.Base(impPath),
		})

	case tok != "":
		ctx.NodeKind = "symbol"
		if hover != nil {
			origin := "workspace"
			if hover.Stdlib {
				origin = "Go stdlib"
			}
			ctx.Summary = fmt.Sprintf("%s (%s %s)", tok, origin, hover.Kind)
		} else {
			ctx.Summary = fmt.Sprintf("token `%s` (Ln %d, Col %d)", tok, cursorLine+1, cursorCol+1)
		}

		// Navigation & Documentation actions
		if def != nil && def.FilePath != "" {
			loc := path.Base(def.FilePath)
			stdRoot := GoRootSrcDir(fsys)
			if strings.HasPrefix(def.FilePath, stdRoot+"/") {
				loc = "GOROOT/src/" + strings.TrimPrefix(def.FilePath, stdRoot+"/")
			}
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "goto-def",
				Title:    fmt.Sprintf("Go to Definition of `%s`", def.Name),
				Category: "Nav",
				Detail:   fmt.Sprintf("%s:%d", loc, def.Line),
				Kind:     ActionKindGotoDef,
				Payload:  tok,
			})
		}
		if hover != nil {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "show-doc",
				Title:    fmt.Sprintf("Show GoDoc for `%s` (K)", hover.Name),
				Category: "Docs",
				Detail:   truncatePreview(hover.Signature, 54),
				Kind:     ActionKindShowDoc,
				Payload:  tok,
			})
		}
		if def != nil && def.Kind == SymPackage && def.Stdlib {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "browse-stdlib:" + def.Name,
				Title:    fmt.Sprintf("Browse stdlib `%s`", def.Name),
				Category: "Nav",
				Detail:   "GOROOT/src/" + def.Name,
				Kind:     ActionKindBrowseStdlib,
				Payload:  def.Name,
			})
		}
		if !isGoKeyword(tok) {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "find-refs",
				Title:    fmt.Sprintf("Find all references to `%s` (gr)", tok),
				Category: "Nav",
				Detail:   "Scan workspace via go/scanner",
				Kind:     ActionKindFindRefs,
				Payload:  tok,
			})
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "call-hierarchy",
				Title:    fmt.Sprintf("Call Hierarchy for `%s` (gh / :calls)", tok),
				Category: "Nav",
				Detail:   "Inspect incoming callers & outgoing callees across project",
				Kind:     ActionKindCallHierarchy,
				Payload:  tok,
			})
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "find-impls",
				Title:    fmt.Sprintf("Go to Implementations / Interfaces of `%s` (gI / :impl)", tok),
				Category: "Nav",
				Detail:   "Resolve interface <-> struct method-set implementations",
				Kind:     ActionKindImplementations,
				Payload:  tok,
			})
			// Only offer Rename on workspace identifiers (not Go stdlib symbols or keywords)
			if def == nil || !def.Stdlib {
				ctx.Actions = append(ctx.Actions, CodeAction{
					ID:       "rename-symbol",
					Title:    fmt.Sprintf("Rename symbol `%s` across file", tok),
					Category: "Refactor",
					Detail:   "Token-accurate go/scanner rename (skips strings & comments)",
					Kind:     ActionKindRenameSymbol,
					Payload:  tok,
				})
			}
		}

		// Context-specific AST actions when cursor is on a func/type/if/for header!
		if enclosingFunc != nil && enclosingFunc.Name != nil && enclosingFunc.Name.Name == tok {
			addGoFuncActions(ctx, fset, src, filePath, enclosingFunc, targets)
		}
		if enclosingType != nil && enclosingType.Name != nil && enclosingType.Name.Name == tok {
			addGoTypeActions(ctx, fset, src, enclosingType, enclosingDecl)
		}
		if enclosingIf != nil && fset.Position(enclosingIf.Pos()).Line == cursorLine+1 {
			addGoIfActions(ctx, fset, src, enclosingIf)
		}

	default:
		ctx.NodeKind = "line"
		ctx.Summary = fmt.Sprintf("Line %d", cursorLine+1)
	}

	// Smart AST Expand-Selection actions (lets user select whole `if` block, `for` loop, `struct`, or `func` in 1 keypress!)
	if enclosingIf != nil {
		sPos, ePos := nodeLineColRange(fset, lines, enclosingIf)
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "select-if",
			Title:    fmt.Sprintf("Select enclosing `if` block (Ln %d–%d)", sPos[0]+1, ePos[0]+1),
			Category: "Select",
			Detail:   "Highlight full if/else statement for block refactorings",
			Kind:     ActionKindSelectRange,
			SelStart: sPos,
			SelEnd:   ePos,
		})
	}
	if enclosingFor != nil {
		sPos, ePos := nodeLineColRange(fset, lines, enclosingFor)
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "select-for",
			Title:    fmt.Sprintf("Select enclosing `for` loop (Ln %d–%d)", sPos[0]+1, ePos[0]+1),
			Category: "Select",
			Detail:   "Highlight full loop statement",
			Kind:     ActionKindSelectRange,
			SelStart: sPos,
			SelEnd:   ePos,
		})
	}
	if enclosingType != nil {
		var node ast.Node = enclosingType
		if enclosingDecl != nil {
			node = enclosingDecl
		}
		sPos, ePos := nodeLineColRange(fset, lines, node)
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "select-type",
			Title:    fmt.Sprintf("Select `type %s` declaration (Ln %d–%d)", enclosingType.Name.Name, sPos[0]+1, ePos[0]+1),
			Category: "Select",
			Detail:   "Highlight full type/struct definition",
			Kind:     ActionKindSelectRange,
			SelStart: sPos,
			SelEnd:   ePos,
		})
	}
	if enclosingFunc != nil && enclosingFunc.Name != nil {
		sPos, ePos := nodeLineColRange(fset, lines, enclosingFunc)
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "select-func",
			Title:    fmt.Sprintf("Select enclosing `func %s` (Ln %d–%d)", enclosingFunc.Name.Name, sPos[0]+1, ePos[0]+1),
			Category: "Select",
			Detail:   "Highlight entire function declaration & body",
			Kind:     ActionKindSelectRange,
			SelStart: sPos,
			SelEnd:   ePos,
		})
	}

	// Always-handy line/file actions at bottom
	ctx.Actions = append(ctx.Actions,
		CodeAction{
			ID:       "toggle-bp",
			Title:    fmt.Sprintf("Toggle breakpoint on Ln %d", cursorLine+1),
			Category: "Debug",
			Detail:   "Delve / GDB breakpoint",
			Kind:     ActionKindToggleBreakpt,
		},
		CodeAction{
			ID:       "toggle-comment",
			Title:    "Toggle `//` comment (gc)",
			Category: "Edit",
			Detail:   fmt.Sprintf("Line %d", cursorLine+1),
			Kind:     ActionKindToggleComment,
		},
		CodeAction{
			ID:       "gofmt-file",
			Title:    "Format file (gofmt)",
			Category: "Edit",
			Detail:   "Format active file",
			Kind:     ActionKindFormatFile,
		},
	)
}

// --- Go AST Refactoring Builders ---

func addGoIfActions(ctx *SelectionContext, fset *token.FileSet, src string, ifStmt *ast.IfStmt) {
	if ifStmt == nil || ifStmt.Cond == nil {
		return
	}
	// 1. Invert `if` condition (and swap else if present!)
	if edit := buildInvertIfEdit(fset, src, ifStmt); edit != nil {
		label := "Invert `if` condition"
		detail := "Negate boolean condition via Go AST"
		if ifStmt.Else != nil {
			label = "Invert `if` condition & swap `else` branch"
			detail = "Negate condition and swap if/else bodies cleanly"
		}
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "invert-if",
			Title:    label,
			Category: "Refactor",
			Detail:   detail,
			Kind:     ActionKindReplaceRange,
			Edit:     edit,
		})
	}

	// 2. Flatten redundant `else` when `if` body exits early (`return` / `continue` / `break`)
	if ifStmt.Else != nil && blockEndsWithJump(ifStmt.Body) {
		if edit := buildFlattenElseEdit(fset, src, ifStmt); edit != nil {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "flatten-else",
				Title:    "Remove redundant `else` (early return guard)",
				Category: "Refactor",
				Detail:   "Unindent else body after terminating if-branch",
				Kind:     ActionKindReplaceRange,
				Edit:     edit,
			})
		}
	}
}

func addGoFuncActions(ctx *SelectionContext, fset *token.FileSet, src, filePath string, fn *ast.FuncDecl, targets []RunTarget) {
	if fn == nil || fn.Name == nil {
		return
	}
	name := fn.Name.Name
	for _, rt := range targets {
		if rt.Name == name {
			ctx.Actions = append(ctx.Actions,
				CodeAction{
					ID:       "run-target:" + name,
					Title:    fmt.Sprintf("▶ Run `%s`", name),
					Category: "Run",
					Detail:   "go run / go test",
					Kind:     ActionKindRunTarget,
					Payload:  name,
				},
				CodeAction{
					ID:       "debug-target:" + name,
					Title:    fmt.Sprintf("◆ Debug `%s`", name),
					Category: "Run",
					Detail:   "Step debug at " + name,
					Kind:     ActionKindDebugTarget,
					Payload:  name,
				},
			)
			break
		}
	}

	// Add missing GoDoc comment above function
	if fn.Doc == nil || strings.TrimSpace(fn.Doc.Text()) == "" {
		fnLine := fset.Position(fn.Pos()).Line - 1
		lines := strings.Split(src, "\n")
		if fnLine >= 0 && fnLine < len(lines) {
			indent := leadingWS(lines[fnLine])
			docLine := fmt.Sprintf("%s// %s ...", indent, name)
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID:       "add-godoc:" + name,
				Title:    fmt.Sprintf("Add GoDoc comment stub for `%s`", name),
				Category: "Generate",
				Detail:   "Insert idiomatic Go doc comment above function",
				Kind:     ActionKindInsertLines,
				Edit: &TextEdit{
					StartLine: fnLine,
					StartCol:  0,
					EndLine:   fnLine,
					EndCol:    0,
					NewText:   docLine + "\n",
				},
			})
		}
	}

	// Generate a real Go unit test skeleton for non-test, non-main functions
	if name != "main" && name != "init" && !strings.HasPrefix(name, "Test") && !strings.HasPrefix(name, "Benchmark") && !strings.HasSuffix(filePath, "_test.go") {
		fnEndLine := fset.Position(fn.End()).Line - 1
		stub := buildGoTestStub(fset, fn)
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "gen-test:" + name,
			Title:    fmt.Sprintf("Generate `Test%s` unit test skeleton", capitalizeFirst(name)),
			Category: "Generate",
			Detail:   "Insert table-driven test skeleton below function",
			Kind:     ActionKindInsertLines,
			Edit: &TextEdit{
				StartLine: fnEndLine + 1,
				StartCol:  0,
				EndLine:   fnEndLine + 1,
				EndCol:    0,
				NewText:   "\n" + stub + "\n",
			},
		})
	}
}

func addGoForActions(ctx *SelectionContext, fset *token.FileSet, src string, forNode ast.Node) {
	lines := strings.Split(src, "\n")
	sLine := fset.Position(forNode.Pos()).Line - 1
	eLine := fset.Position(forNode.End()).Line - 1
	if edit := buildWrapLinesEdit(lines, sLine, eLine, "func() { // timed block", "}()"); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "wrap-closure-loop",
			Title:    "Isolate loop inside closure `func() { ... }()`",
			Category: "Refactor",
			Detail:   "Create clean local scope for loop variables & defers",
			Kind:     ActionKindReplaceRange,
			Edit:     edit,
		})
	}
}

func addGoTypeActions(ctx *SelectionContext, fset *token.FileSet, src string, ts *ast.TypeSpec, decl ast.Decl) {
	if ts == nil || ts.Name == nil {
		return
	}
	st, isStruct := ts.Type.(*ast.StructType)
	if !isStruct {
		return
	}
	endNode := ast.Node(ts)
	if decl != nil {
		endNode = decl
	}
	endLine := fset.Position(endNode.End()).Line - 1
	typeName := ts.Name.Name

	// 1. Generate real `New<Type>(...) *<Type>` constructor from AST struct fields!
	ctor := buildStructConstructor(fset, typeName, st)
	ctx.Actions = append(ctx.Actions, CodeAction{
		ID:       "gen-ctor:" + typeName,
		Title:    fmt.Sprintf("Generate constructor `New%s(...) *%s`", typeName, typeName),
		Category: "Generate",
		Detail:   "Uses exact AST field names and types of " + typeName,
		Kind:     ActionKindInsertLines,
		Edit: &TextEdit{
			StartLine: endLine + 1,
			StartCol:  0,
			EndLine:   endLine + 1,
			EndCol:    0,
			NewText:   "\n" + ctor + "\n",
		},
	})

	// 2. Generate `String() string` (fmt.Stringer) method
	stringer := buildStructStringer(typeName, st)
	ctx.Actions = append(ctx.Actions, CodeAction{
		ID:       "gen-stringer:" + typeName,
		Title:    fmt.Sprintf("Generate `(%s) String() string` method", typeName),
		Category: "Generate",
		Detail:   "Implement fmt.Stringer using struct fields",
		Kind:     ActionKindInsertLines,
		Edit: &TextEdit{
			StartLine: endLine + 1,
			StartCol:  0,
			EndLine:   endLine + 1,
			EndCol:    0,
			NewText:   "\n" + stringer + "\n",
		},
	})

	// 3. Add `json:"snake_case"` tags to exported fields missing tags!
	if edit := buildJSONTagsEdit(fset, src, st); edit != nil {
		ctx.Actions = append(ctx.Actions, CodeAction{
			ID:       "gen-json-tags:" + typeName,
			Title:    fmt.Sprintf("Add `json:\"...\"` struct tags to `%s`", typeName),
			Category: "Generate",
			Detail:   "Annotate exported fields with snake_case JSON tags",
			Kind:     ActionKindReplaceRange,
			Edit:     edit,
		})
	}
}

func buildInvertIfEdit(fset *token.FileSet, src string, ifStmt *ast.IfStmt) *TextEdit {
	startOff := fset.Position(ifStmt.Pos()).Offset
	endOff := fset.Position(ifStmt.End()).Offset
	if startOff < 0 || endOff > len(src) || endOff <= startOff {
		return nil
	}

	invertedCond := invertGoExpr(fset, ifStmt.Cond)
	initPart := ""
	if ifStmt.Init != nil {
		initPart = nodeSource(fset, src, ifStmt.Init) + "; "
	}
	bodyTxt := nodeSource(fset, src, ifStmt.Body)

	var replacement string
	if ifStmt.Else != nil {
		elseTxt := nodeSource(fset, src, ifStmt.Else)
		if _, isBlock := ifStmt.Else.(*ast.BlockStmt); isBlock {
			replacement = fmt.Sprintf("if %s%s %s else %s", initPart, invertedCond, elseTxt, bodyTxt)
		} else {
			// else if ...
			replacement = fmt.Sprintf("if %s%s {\n\t%s\n} else %s", initPart, invertedCond, elseTxt, bodyTxt)
		}
	} else {
		replacement = fmt.Sprintf("if %s%s %s", initPart, invertedCond, bodyTxt)
	}

	newSrc := src[:startOff] + replacement + src[endOff:]
	if formatted, err := format.Source([]byte(newSrc)); err == nil {
		newSrc = string(formatted)
	}
	return &TextEdit{NewText: newSrc, FullFile: true}
}

func invertGoExpr(fset *token.FileSet, expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			if p, ok := e.X.(*ast.ParenExpr); ok {
				return exprToString(fset, p.X)
			}
			return exprToString(fset, e.X)
		}
	case *ast.BinaryExpr:
		opp := map[token.Token]string{
			token.EQL: "!=",
			token.NEQ: "==",
			token.LSS: ">=",
			token.LEQ: ">",
			token.GTR: "<=",
			token.GEQ: "<",
		}
		if inv, ok := opp[e.Op]; ok {
			return fmt.Sprintf("%s %s %s", exprToString(fset, e.X), inv, exprToString(fset, e.Y))
		}
	case *ast.ParenExpr:
		return invertGoExpr(fset, e.X)
	case *ast.Ident:
		if e.Name == "true" {
			return "false"
		}
		if e.Name == "false" {
			return "true"
		}
		return "!" + e.Name
	}
	raw := exprToString(fset, expr)
	if strings.ContainsAny(raw, " &|+-*/<>=") {
		return "!(" + raw + ")"
	}
	return "!" + raw
}

func blockEndsWithJump(b *ast.BlockStmt) bool {
	if b == nil || len(b.List) == 0 {
		return false
	}
	switch last := b.List[len(b.List)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return last.Tok == token.BREAK || last.Tok == token.CONTINUE
	}
	return false
}

func buildFlattenElseEdit(fset *token.FileSet, src string, ifStmt *ast.IfStmt) *TextEdit {
	elseBlock, ok := ifStmt.Else.(*ast.BlockStmt)
	if !ok {
		return nil
	}
	startOff := fset.Position(ifStmt.Pos()).Offset
	endOff := fset.Position(ifStmt.End()).Offset
	if startOff < 0 || endOff > len(src) || endOff <= startOff {
		return nil
	}
	elseInnerStart := fset.Position(elseBlock.Lbrace).Offset + 1
	elseInnerEnd := fset.Position(elseBlock.Rbrace).Offset
	if elseInnerStart < 0 || elseInnerEnd <= elseInnerStart || elseInnerEnd > len(src) {
		return nil
	}
	ifOnly := src[startOff:fset.Position(ifStmt.Body.End()).Offset]
	elseBody := strings.TrimSpace(src[elseInnerStart:elseInnerEnd])
	newSrc := src[:startOff] + ifOnly + "\n" + elseBody + src[endOff:]
	if formatted, err := format.Source([]byte(newSrc)); err == nil {
		newSrc = string(formatted)
	}
	return &TextEdit{NewText: newSrc, FullFile: true}
}

func buildExtractFuncEdit(fset *token.FileSet, file *ast.File, src string, enclosingFunc *ast.FuncDecl, selStartLine, selEndLine int) (*TextEdit, string) {
	lines := strings.Split(src, "\n")
	if selStartLine < 0 || selEndLine >= len(lines) || selEndLine < selStartLine {
		return nil, ""
	}
	if file == nil || enclosingFunc == nil || enclosingFunc.Body == nil {
		return nil, ""
	}
	fnBodyStart := fset.Position(enclosingFunc.Body.Lbrace).Line - 1
	fnBodyEnd := fset.Position(enclosingFunc.Body.Rbrace).Line - 1
	if selStartLine <= fnBodyStart || selEndLine >= fnBodyEnd {
		return nil, ""
	}

	selBlock := strings.Join(lines[selStartLine:selEndLine+1], "\n")
	if strings.TrimSpace(selBlock) == "" {
		return nil, ""
	}

	// Collect known local/param variable types inside enclosingFunc
	varTypes := make(map[string]string)
	if enclosingFunc.Type != nil && enclosingFunc.Type.Params != nil {
		for _, fl := range enclosingFunc.Type.Params.List {
			tStr := exprToString(fset, fl.Type)
			for _, nm := range fl.Names {
				varTypes[nm.Name] = tStr
			}
		}
	}
	if enclosingFunc.Recv != nil {
		for _, fl := range enclosingFunc.Recv.List {
			tStr := exprToString(fset, fl.Type)
			for _, nm := range fl.Names {
				varTypes[nm.Name] = tStr
			}
		}
	}
	// Collect variables declared BEFORE selStartLine inside enclosingFunc
	outerDeclared := make(map[string]bool)
	for nm := range varTypes {
		outerDeclared[nm] = true
	}
	ast.Inspect(enclosingFunc.Body, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		ln := fset.Position(n.Pos()).Line - 1
		if ln >= selStartLine {
			return true
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
						outerDeclared[id.Name] = true
						if _, has := varTypes[id.Name]; !has {
							varTypes[id.Name] = "any"
						}
					}
				}
			}
		case *ast.ValueSpec:
			tStr := "any"
			if x.Type != nil {
				tStr = exprToString(fset, x.Type)
			}
			for _, nm := range x.Names {
				if nm.Name != "_" {
					outerDeclared[nm.Name] = true
					varTypes[nm.Name] = tStr
				}
			}
		}
		return true
	})

	// Parse selected snippet inside a dummy func to find free outer variables referenced inside it
	dummy := "package p\nfunc _() {\n" + selBlock + "\n}\n"
	dFset := token.NewFileSet()
	dFile, err := parser.ParseFile(dFset, "snippet.go", dummy, 0)
	if err != nil || dFile == nil {
		return nil, ""
	}
	innerDeclared := make(map[string]bool)
	usedOuter := make(map[string]bool)
	ast.Inspect(dFile, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						innerDeclared[id.Name] = true
					}
				}
			}
		case *ast.SelectorExpr:
			// Only inspect x.X, not x.Sel (field/method names are not outer variables)
			ast.Inspect(x.X, func(sub ast.Node) bool {
				if id, ok := sub.(*ast.Ident); ok && outerDeclared[id.Name] && !innerDeclared[id.Name] {
					usedOuter[id.Name] = true
				}
				return true
			})
			return false
		case *ast.Ident:
			if outerDeclared[x.Name] && !innerDeclared[x.Name] {
				usedOuter[x.Name] = true
			}
		}
		return true
	})

	var paramNames []string
	for nm := range usedOuter {
		paramNames = append(paramNames, nm)
	}
	sort.Strings(paramNames)

	helperName := "extractedHelper"
	if enclosingFunc.Name != nil && enclosingFunc.Name.Name != "" {
		helperName = enclosingFunc.Name.Name + "Helper"
	}

	var paramDecls []string
	for _, nm := range paramNames {
		tStr := varTypes[nm]
		if tStr == "" {
			tStr = "any"
		}
		paramDecls = append(paramDecls, nm+" "+tStr)
	}
	callExpr := fmt.Sprintf("%s(%s)", helperName, strings.Join(paramNames, ", "))
	sig := fmt.Sprintf("%s(%s)", helperName, strings.Join(paramDecls, ", "))
	helperFunc := fmt.Sprintf("\nfunc %s {\n%s\n}\n", sig, selBlock)

	// Build replacement file text: replace lines [selStartLine..selEndLine] with callExpr, append helperFunc after enclosingFunc
	indent := leadingWS(lines[selStartLine])
	fnEndLine := fset.Position(enclosingFunc.End()).Line - 1

	var outLines []string
	for i := 0; i < len(lines); i++ {
		if i == selStartLine {
			outLines = append(outLines, indent+callExpr)
			i = selEndLine
			continue
		}
		outLines = append(outLines, lines[i])
		if i == fnEndLine {
			outLines = append(outLines, helperFunc)
		}
	}
	newSrc := strings.Join(outLines, "\n")
	if formatted, fErr := format.Source([]byte(newSrc)); fErr == nil {
		newSrc = string(formatted)
	}
	return &TextEdit{NewText: newSrc, FullFile: true}, sig
}

func buildExtractVarEdit(lines []string, line, startCol, endCol int, exprTxt string) *TextEdit {
	if line < 0 || line >= len(lines) || startCol < 0 || endCol > len(lines[line]) || endCol <= startCol {
		return nil
	}
	if exprTxt == "" || strings.Contains(exprTxt, "\n") {
		return nil
	}
	ln := lines[line]
	indent := leadingWS(ln)
	declLine := fmt.Sprintf("%sval := %s", indent, exprTxt)
	replacedLine := ln[:startCol] + "val" + ln[endCol:]
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:line]...)
	out = append(out, declLine, replacedLine)
	out = append(out, lines[line+1:]...)
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

func buildWrapLinesEdit(lines []string, startLine, endLine int, openLine, closeLine string) *TextEdit {
	if startLine < 0 || endLine >= len(lines) || endLine < startLine {
		return nil
	}
	indent := leadingWS(lines[startLine])
	var wrapped []string
	wrapped = append(wrapped, indent+openLine)
	for i := startLine; i <= endLine; i++ {
		if strings.TrimSpace(lines[i]) == "" {
			wrapped = append(wrapped, "")
		} else {
			wrapped = append(wrapped, "\t"+lines[i])
		}
	}
	wrapped = append(wrapped, indent+closeLine)
	out := make([]string, 0, len(lines)+2)
	out = append(out, lines[:startLine]...)
	out = append(out, wrapped...)
	out = append(out, lines[endLine+1:]...)
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

func buildSortLinesEdit(lines []string, startLine, endLine int) *TextEdit {
	if startLine < 0 || endLine >= len(lines) || endLine <= startLine {
		return nil
	}
	chunk := append([]string(nil), lines[startLine:endLine+1]...)
	sort.Strings(chunk)
	out := make([]string, 0, len(lines))
	out = append(out, lines[:startLine]...)
	out = append(out, chunk...)
	out = append(out, lines[endLine+1:]...)
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

func buildGoTestStub(fset *token.FileSet, fn *ast.FuncDecl) string {
	name := fn.Name.Name
	testName := "Test" + capitalizeFirst(name)
	var args []string
	if fn.Type != nil && fn.Type.Params != nil {
		for _, fl := range fn.Type.Params.List {
			tStr := exprToString(fset, fl.Type)
			count := len(fl.Names)
			if count == 0 {
				count = 1
			}
			for i := 0; i < count; i++ {
				args = append(args, zeroLiteralForGoType(tStr))
			}
		}
	}
	call := fmt.Sprintf("%s(%s)", name, strings.Join(args, ", "))
	hasReturn := fn.Type != nil && fn.Type.Results != nil && len(fn.Type.Results.List) > 0
	if hasReturn {
		return fmt.Sprintf("func %s(t *testing.T) {\n\tgot := %s\n\t_ = got // TODO: assert expected value\n}", testName, call)
	}
	return fmt.Sprintf("func %s(t *testing.T) {\n\t%s\n}", testName, call)
}

func buildStructConstructor(fset *token.FileSet, typeName string, st *ast.StructType) string {
	var params []string
	var inits []string
	if st != nil && st.Fields != nil {
		for _, fl := range st.Fields.List {
			tStr := exprToString(fset, fl.Type)
			for _, nm := range fl.Names {
				pName := lowerFirst(nm.Name)
				params = append(params, fmt.Sprintf("%s %s", pName, tStr))
				inits = append(inits, fmt.Sprintf("\t\t%s: %s,", nm.Name, pName))
			}
		}
	}
	if len(inits) == 0 {
		return fmt.Sprintf("// New%s creates a new %s.\nfunc New%s() *%s {\n\treturn &%s{}\n}", typeName, typeName, typeName, typeName, typeName)
	}
	return fmt.Sprintf("// New%s creates a new %s.\nfunc New%s(%s) *%s {\n\treturn &%s{\n%s\n\t}\n}",
		typeName, typeName, typeName, strings.Join(params, ", "), typeName, typeName, strings.Join(inits, "\n"))
}

func buildStructStringer(typeName string, st *ast.StructType) string {
	recv := strings.ToLower(typeName[:1])
	var fmts []string
	var vals []string
	if st != nil && st.Fields != nil {
		for _, fl := range st.Fields.List {
			for _, nm := range fl.Names {
				fmts = append(fmts, nm.Name+"=%v")
				vals = append(vals, recv+"."+nm.Name)
			}
		}
	}
	if len(vals) == 0 {
		return fmt.Sprintf("func (%s %s) String() string {\n\treturn %q\n}", recv, typeName, typeName+"{}")
	}
	return fmt.Sprintf("func (%s %s) String() string {\n\treturn fmt.Sprintf(%q, %s)\n}",
		recv, typeName, typeName+"{"+strings.Join(fmts, ", ")+"}", strings.Join(vals, ", "))
}

func buildJSONTagsEdit(fset *token.FileSet, src string, st *ast.StructType) *TextEdit {
	if st == nil || st.Fields == nil {
		return nil
	}
	lines := strings.Split(src, "\n")
	changed := false
	for _, fl := range st.Fields.List {
		if fl.Tag != nil || len(fl.Names) != 1 {
			continue
		}
		name := fl.Names[0].Name
		if !isExportedIdent(name) {
			continue
		}
		ln := fset.Position(fl.Pos()).Line - 1
		if ln < 0 || ln >= len(lines) {
			continue
		}
		if strings.Contains(lines[ln], "`") {
			continue
		}
		lines[ln] = strings.TrimRight(lines[ln], " \t") + fmt.Sprintf(" `json:%q`", toSnakeCase(name))
		changed = true
	}
	if !changed {
		return nil
	}
	newSrc := strings.Join(lines, "\n")
	if formatted, err := format.Source([]byte(newSrc)); err == nil {
		newSrc = string(formatted)
	}
	return &TextEdit{NewText: newSrc, FullFile: true}
}

// RenameSymbolInSource performs a token-accurate rename of oldName -> newName in src,
// using Go's real go/scanner for .go files (never touching string literals or comments)
// and whole-identifier token scanning for C/Python/ASM files.
func RenameSymbolInSource(filePath, src, oldName, newName string) (string, int) {
	if oldName == "" || newName == "" || oldName == newName {
		return src, 0
	}
	if DetectLang(filePath) == LangGo {
		fset := token.NewFileSet()
		f := fset.AddFile(filePath, fset.Base(), len(src))
		var sc scanner.Scanner
		sc.Init(f, []byte(src), nil, 0)
		type span struct{ start, end int }
		var spans []span
		for {
			pos, tok, lit := sc.Scan()
			if tok == token.EOF {
				break
			}
			if tok == token.IDENT && lit == oldName {
				off := fset.Position(pos).Offset
				if off >= 0 && off+len(oldName) <= len(src) {
					spans = append(spans, span{off, off + len(oldName)})
				}
			}
		}
		if len(spans) == 0 {
			return src, 0
		}
		var b strings.Builder
		last := 0
		for _, sp := range spans {
			b.WriteString(src[last:sp.start])
			b.WriteString(newName)
			last = sp.end
		}
		b.WriteString(src[last:])
		return b.String(), len(spans)
	}

	// Comment- and string-safe token-accurate identifier replacement for C / Python / ASM
	return renameTokenAware(DetectLang(filePath), src, oldName, newName)
}

// --- Non-Go (C / Python / AArch64 ASM) Code Actions ---

func analyzeMultiLangCodeActions(
	ctx *SelectionContext,
	lang Lang,
	fsys fs.FileSystem,
	filePath, src string,
	cursorLine, cursorCol int,
	selStartLine, selStartCol, selEndLine, selEndCol int,
	hasSel bool,
	idx *ProjectIndex,
	targets []RunTarget,
) {
	cmt := CommentPrefix(filePath)

	if hasSel {
		populateRichMultiLangCodeActions(ctx, lang, fsys, filePath, src, cursorLine, cursorCol, selStartLine, selStartCol, selEndLine, selEndCol, true, idx, targets)
		return
	}

	tok := ctx.Token
	if tok != "" {
		ctx.NodeKind = "symbol"
		ctx.Summary = fmt.Sprintf("%s token `%s` (Ln %d)", LangBadge(lang), tok, cursorLine+1)
		if def := ResolveDefinition(fsys, filePath, src, cursorLine, cursorCol, idx); def != nil && def.FilePath != "" {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID: "goto-def", Title: fmt.Sprintf("Go to Definition of `%s`", def.Name),
				Category: "Nav", Detail: fmt.Sprintf("%s:%d", path.Base(def.FilePath), def.Line),
				Kind: ActionKindGotoDef, Payload: tok,
			})
		}
		if hover := ResolveHover(fsys, filePath, src, cursorLine, cursorCol, idx); hover != nil {
			ctx.Actions = append(ctx.Actions, CodeAction{
				ID: "show-doc", Title: fmt.Sprintf("Show Docs for `%s` (K)", hover.Name),
				Category: "Docs", Detail: truncatePreview(hover.Signature, 50),
				Kind: ActionKindShowDoc, Payload: tok,
			})
		}
		ctx.Actions = append(ctx.Actions,
			CodeAction{
				ID: "find-refs", Title: fmt.Sprintf("Find all references to `%s` (gr)", tok),
				Category: "Nav", Detail: "Search across workspace",
				Kind: ActionKindFindRefs, Payload: tok,
			},
			CodeAction{
				ID: "rename-symbol", Title: fmt.Sprintf("Rename symbol `%s` across file", tok),
				Category: "Refactor", Detail: "Whole-identifier rename",
				Kind: ActionKindRenameSymbol, Payload: tok,
			},
		)
	} else {
		ctx.NodeKind = "line"
		ctx.Summary = fmt.Sprintf("%s Line %d", LangBadge(lang), cursorLine+1)
	}

	populateRichMultiLangCodeActions(ctx, lang, fsys, filePath, src, cursorLine, cursorCol, selStartLine, selStartCol, selEndLine, selEndCol, false, idx, targets)

	if len(targets) > 0 {
		ctx.Actions = append(ctx.Actions,
			CodeAction{
				ID: "run-file", Title: fmt.Sprintf("▶ Run %s", path.Base(filePath)),
				Category: "Run", Detail: "Compile & run",
				Kind: ActionKindRunTarget,
			},
			CodeAction{
				ID: "debug-file", Title: fmt.Sprintf("◆ Debug %s", path.Base(filePath)),
				Category: "Run", Detail: "gdb / python3 debugger",
				Kind: ActionKindDebugTarget,
			},
		)
	}
	ctx.Actions = append(ctx.Actions,
		CodeAction{
			ID: "toggle-bp", Title: fmt.Sprintf("Toggle breakpoint on Ln %d", cursorLine+1),
			Category: "Debug", Detail: "GDB / Python breakpoint",
			Kind: ActionKindToggleBreakpt,
		},
		CodeAction{
			ID: "toggle-comment", Title: fmt.Sprintf("Toggle `%s` comment (gc)", cmt),
			Category: "Edit", Detail: fmt.Sprintf("Line %d", cursorLine+1),
			Kind: ActionKindToggleComment,
		},
	)
}

func buildWrapPythonLinesEdit(lines []string, startLine, endLine int, header string) *TextEdit {
	if startLine < 0 || endLine >= len(lines) || endLine < startLine {
		return nil
	}
	indent := leadingWS(lines[startLine])
	var wrapped []string
	wrapped = append(wrapped, indent+header)
	for i := startLine; i <= endLine; i++ {
		if strings.TrimSpace(lines[i]) == "" {
			wrapped = append(wrapped, "")
		} else {
			wrapped = append(wrapped, "    "+lines[i])
		}
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:startLine]...)
	out = append(out, wrapped...)
	out = append(out, lines[endLine+1:]...)
	return &TextEdit{NewText: strings.Join(out, "\n"), FullFile: true}
}

// --- AST & String Helpers ---

func lineColToOffset(lines []string, line, col int) int {
	if line < 0 {
		return 0
	}
	if line >= len(lines) {
		line = len(lines) - 1
	}
	off := 0
	for i := 0; i < line; i++ {
		off += len(lines[i]) + 1
	}
	if col < 0 {
		col = 0
	}
	if col > len(lines[line]) {
		col = len(lines[line])
	}
	return off + col
}

func nodeSource(fset *token.FileSet, src string, n ast.Node) string {
	if n == nil {
		return ""
	}
	s := fset.Position(n.Pos()).Offset
	e := fset.Position(n.End()).Offset
	if s >= 0 && e >= s && e <= len(src) {
		return src[s:e]
	}
	var b bytes.Buffer
	_ = printer.Fprint(&b, fset, n)
	return b.String()
}

func nodeLineColRange(fset *token.FileSet, lines []string, n ast.Node) ([2]int, [2]int) {
	sp := fset.Position(n.Pos())
	ep := fset.Position(n.End())
	sl := maxIntLocal(0, sp.Line-1)
	el := maxIntLocal(sl, ep.Line-1)
	if el >= len(lines) {
		el = len(lines) - 1
	}
	sc := maxIntLocal(0, sp.Column-1)
	ec := len(lines[el])
	if ep.Column-1 >= 0 && ep.Column-1 <= len(lines[el]) {
		ec = ep.Column - 1
	}
	return [2]int{sl, sc}, [2]int{el, ec}
}

func nodeMatchesSelection(src string, nStart, nEnd, selStart, selEnd int) bool {
	if selStart < 0 || selEnd > len(src) || selEnd <= selStart {
		return false
	}
	// Trim surrounding whitespace on selection bounds for ergonomic Visual-Line matching!
	ts, te := selStart, selEnd
	for ts < te && (src[ts] == ' ' || src[ts] == '\t' || src[ts] == '\n' || src[ts] == '\r') {
		ts++
	}
	for te > ts && (src[te-1] == ' ' || src[te-1] == '\t' || src[te-1] == '\n' || src[te-1] == '\r') {
		te--
	}
	return nStart >= ts-1 && nStart <= ts+1 && nEnd >= te-1 && nEnd <= te+1
}

func nodePriority(n ast.Node) int {
	switch n.(type) {
	case *ast.FuncDecl:
		return 100
	case *ast.TypeSpec:
		return 95
	case *ast.IfStmt:
		return 90
	case *ast.ForStmt, *ast.RangeStmt:
		return 85
	case *ast.SwitchStmt:
		return 80
	case ast.Stmt:
		return 50
	case ast.Expr:
		return 30
	default:
		return 10
	}
}

func spansSameLines(fset *token.FileSet, n ast.Node, selStart1, selEnd1 int) bool {
	if n == nil {
		return false
	}
	ns := fset.Position(n.Pos()).Line
	ne := fset.Position(n.End()).Line
	return ns == selStart1 && ne == selEnd1
}

func isGoKeyword(w string) bool {
	switch w {
	case "break", "case", "chan", "const", "continue", "default", "defer", "else",
		"fallthrough", "for", "func", "go", "goto", "if", "import", "interface",
		"map", "package", "range", "return", "select", "struct", "switch", "type", "var":
		return true
	}
	return false
}

func leadingWS(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return s[:i]
}

func truncatePreview(s string, maxLen int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-1] + "…"
}

func capitalizeFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func lowerFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

func toSnakeCase(s string) string {
	var out []rune
	runes := []rune(s)
	for i, r := range runes {
		if unicode.IsUpper(r) && i > 0 && (unicode.IsLower(runes[i-1]) || (i+1 < len(runes) && unicode.IsLower(runes[i+1]))) {
			out = append(out, '_')
		}
		out = append(out, unicode.ToLower(r))
	}
	return string(out)
}

func zeroLiteralForGoType(t string) string {
	t = strings.TrimSpace(t)
	switch {
	case t == "int" || t == "int64" || t == "int32" || t == "uint" || t == "uint64" || t == "float64" || t == "float32" || t == "byte":
		return "0"
	case t == "string":
		return `""`
	case t == "bool":
		return "false"
	case strings.HasPrefix(t, "*") || strings.HasPrefix(t, "[]") || strings.HasPrefix(t, "map[") || t == "error" || t == "any":
		return "nil"
	default:
		return t + "{}"
	}
}

func maxIntLocal(a, b int) int {
	if a > b {
		return a
	}
	return b
}

type sigParamSpec struct {
	Name       string
	Type       string
	DefaultVal string
	RawDecl    string
}

// ApplyChangeSignature updates a function's parameter list at (activeFile, cursorLine) and rewrites
// all call sites across the workspace (reordering arguments, removing dropped arguments, and inserting
// default/zero-value arguments for newly added parameters).
func ApplyChangeSignature(
	fsys fs.FileSystem,
	projectRoot, activeFile, activeSrc string,
	cursorLine int,
	newParamsSpec string,
) (map[string]string, string, int, int) {
	newParamsSpec = strings.TrimSpace(newParamsSpec)
	newParamsSpec = strings.TrimSuffix(strings.TrimPrefix(newParamsSpec, "("), ")")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, activeFile, activeSrc, parser.ParseComments)
	if err != nil || file == nil {
		return nil, "", 0, 0
	}

	targetLine1 := cursorLine + 1
	var targetDecl *ast.FuncDecl
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Name == nil {
			continue
		}
		sLine := fset.Position(fd.Pos()).Line
		eLine := fset.Position(fd.End()).Line
		if targetLine1 >= sLine && targetLine1 <= eLine {
			targetDecl = fd
			break
		}
	}
	if targetDecl == nil {
		for _, decl := range file.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Name != nil {
				targetDecl = fd
				break
			}
		}
	}
	if targetDecl == nil || targetDecl.Type == nil || targetDecl.Type.Params == nil {
		return nil, "", 0, 0
	}

	funcName := targetDecl.Name.Name
	var oldParams []sigParamSpec
	for _, field := range targetDecl.Type.Params.List {
		typStr := strings.TrimSpace(nodeSource(fset, activeSrc, field.Type))
		if len(field.Names) == 0 {
			oldParams = append(oldParams, sigParamSpec{Name: "", Type: typStr})
		} else {
			for _, ident := range field.Names {
				oldParams = append(oldParams, sigParamSpec{Name: ident.Name, Type: typStr})
			}
		}
	}

	newParams := parseNewSigParams(newParamsSpec)
	var cleanDecls []string
	for _, np := range newParams {
		cleanDecls = append(cleanDecls, np.RawDecl)
	}
	newParamHeader := "(" + strings.Join(cleanDecls, ", ") + ")"

	openOff := fset.Position(targetDecl.Type.Params.Opening).Offset
	closeOff := fset.Position(targetDecl.Type.Params.Closing).Offset + 1
	if openOff < 0 || closeOff > len(activeSrc) || closeOff <= openOff {
		return nil, "", 0, 0
	}
	updatedActiveSrc := activeSrc[:openOff] + newParamHeader + activeSrc[closeOff:]

	oldIndexByName := make(map[string]int, len(oldParams))
	for i, op := range oldParams {
		if op.Name != "" {
			oldIndexByName[op.Name] = i
		}
	}

	var files []string
	if fsys != nil {
		files, _ = fsys.WalkFiles(projectRoot)
	}
	seenActive := false
	for _, fp := range files {
		if fp == activeFile {
			seenActive = true
			break
		}
	}
	if !seenActive && activeFile != "" {
		files = append(files, activeFile)
	}

	updatedFiles := make(map[string]string)
	updatedFiles[activeFile] = updatedActiveSrc
	totalCalls := 0

	for _, fp := range files {
		if DetectLang(fp) != LangGo {
			continue
		}
		var content string
		if fp == activeFile {
			content = updatedActiveSrc
		} else if fsys != nil {
			raw, rerr := fsys.ReadFile(fp)
			if rerr != nil {
				continue
			}
			content = raw
		}
		if !strings.Contains(content, funcName) {
			continue
		}
		cfset := token.NewFileSet()
		cfile, cerr := parser.ParseFile(cfset, fp, content, parser.ParseComments)
		if cerr != nil || cfile == nil {
			continue
		}
		type callEdit struct {
			lparen int
			rparen int
			repl   string
		}
		var edits []callEdit
		ast.Inspect(cfile, func(n ast.Node) bool {
			ce, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			callee := ""
			switch fn := ce.Fun.(type) {
			case *ast.Ident:
				callee = fn.Name
			case *ast.SelectorExpr:
				if fn.Sel != nil {
					callee = fn.Sel.Name
				}
			}
			if callee != funcName {
				return true
			}
			lp := cfset.Position(ce.Lparen).Offset
			rp := cfset.Position(ce.Rparen).Offset + 1
			if lp < 0 || rp > len(content) || rp <= lp {
				return true
			}
			var oldArgs []string
			for _, a := range ce.Args {
				oldArgs = append(oldArgs, strings.TrimSpace(nodeSource(cfset, content, a)))
			}
			var newArgs []string
			for idx, np := range newParams {
				if oldIdx, exists := oldIndexByName[np.Name]; exists && oldIdx < len(oldArgs) {
					newArgs = append(newArgs, oldArgs[oldIdx])
				} else if np.DefaultVal != "" {
					newArgs = append(newArgs, np.DefaultVal)
				} else if idx < len(oldArgs) && len(newParams) == len(oldParams) {
					newArgs = append(newArgs, oldArgs[idx])
				} else {
					newArgs = append(newArgs, zeroLiteralForGoType(np.Type))
				}
			}
			edits = append(edits, callEdit{
				lparen: lp,
				rparen: rp,
				repl:   "(" + strings.Join(newArgs, ", ") + ")",
			})
			return true
		})
		if len(edits) == 0 {
			continue
		}
		sort.Slice(edits, func(i, j int) bool { return edits[i].lparen > edits[j].lparen })
		rewritten := content
		for _, ed := range edits {
			if ed.lparen >= 0 && ed.rparen <= len(rewritten) && ed.lparen < ed.rparen {
				rewritten = rewritten[:ed.lparen] + ed.repl + rewritten[ed.rparen:]
				totalCalls++
			}
		}
		updatedFiles[fp] = rewritten
	}

	return updatedFiles, funcName, totalCalls, len(updatedFiles)
}

func parseNewSigParams(spec string) []sigParamSpec {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil
	}
	parts := strings.Split(spec, ",")
	var out []sigParamSpec
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		defVal := ""
		if eq := strings.IndexByte(p, '='); eq > 0 {
			defVal = strings.TrimSpace(p[eq+1:])
			p = strings.TrimSpace(p[:eq])
		}
		fields := strings.Fields(p)
		if len(fields) == 1 {
			out = append(out, sigParamSpec{
				Name:       fields[0],
				Type:       "any",
				DefaultVal: defVal,
				RawDecl:    fields[0] + " any",
			})
		} else {
			name := fields[0]
			typ := strings.Join(fields[1:], " ")
			out = append(out, sigParamSpec{
				Name:       name,
				Type:       typ,
				DefaultVal: defVal,
				RawDecl:    name + " " + typ,
			})
		}
	}
	return out
}
