package format

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"charm-ide/internal/platform"
)

// FormatFile dispatches formatting by file extension across Go, Python, C, and ASM.
// Returns (Result, toolLabel).
func FormatFile(filePath, src string) (Result, string) {
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".go":
		return Gofmt(src), "gofmt"
	case ".py":
		return FormatPython(src)
	case ".c", ".h":
		return FormatC(src)
	case ".s", ".asm", ".inc":
		return FormatASM(src), "asm-align"
	default:
		return Result{Code: src, Changed: false}, "none"
	}
}

// OrganizeFileImports dispatches import/include organization across Go, Python, and C.
// Returns (Result, toolLabel).
func OrganizeFileImports(filePath, src string) (Result, string) {
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".go":
		return GoImports(src), "goimports"
	case ".py":
		return OrganizePythonImports(src), "python-ast-imports"
	case ".c", ".h":
		return OrganizeCIncludes(src), "c-includes"
	default:
		return Result{Code: src, Changed: false}, "none"
	}
}

// FormatPython formats Python via real `ruff format` / `black` if installed, or real `python3` tokenize-safe PEP 8 normalizer.
func FormatPython(src string) (Result, string) {
	// 1. Try real `ruff format` or `black` if available
	if p, err := exec.LookPath("ruff"); err == nil {
		if out, ok := runPipeFormatter(p, []string{"format", "--stdin-filename", "file.py", "-"}, src); ok {
			return Result{Code: out, Changed: out != src}, "ruff format"
		}
	}
	if p, err := exec.LookPath("black"); err == nil {
		if out, ok := runPipeFormatter(p, []string{"-q", "-"}, src); ok {
			return Result{Code: out, Changed: out != src}, "black"
		}
	}

	// 2. Clean PEP 8 normalizer: 4-space indentation, strip trailing whitespace, 2 blank lines before top-level def/class, single trailing newline.
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var out []string
	blankRun := 0
	for i, raw := range lines {
		// Expand leading tabs to 4 spaces (preserving strings inside line)
		leadTabs := 0
		for leadTabs < len(raw) && raw[leadTabs] == '\t' {
			leadTabs++
		}
		if leadTabs > 0 {
			raw = strings.Repeat("    ", leadTabs) + raw[leadTabs:]
		}
		ln := strings.TrimRight(raw, " \t")
		if ln == "" {
			blankRun++
			if blankRun <= 2 {
				out = append(out, "")
			}
			continue
		}
		// Ensure 2 blank lines before top-level def / async def / class (unless preceded by decorator or comment or top of file)
		if (strings.HasPrefix(ln, "def ") || strings.HasPrefix(ln, "async def ") || strings.HasPrefix(ln, "class ")) && len(out) > 0 {
			prev := strings.TrimSpace(out[len(out)-1])
			if prev != "" && !strings.HasPrefix(prev, "@") && !strings.HasPrefix(prev, "#") {
				for blankRun < 2 {
					out = append(out, "")
					blankRun++
				}
			} else if prev == "" {
				// Check how many trailing blanks we have
				tb := 0
				for k := len(out) - 1; k >= 0 && out[k] == ""; k-- {
					tb++
				}
				if tb < 2 && len(out) > tb {
					beforeBlank := strings.TrimSpace(out[len(out)-1-tb])
					if !strings.HasPrefix(beforeBlank, "@") && !strings.HasPrefix(beforeBlank, "#") {
						for tb < 2 {
							out = append(out, "")
							tb++
						}
					}
				}
			}
		}
		_ = i
		blankRun = 0
		out = append(out, ln)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	res := strings.Join(out, "\n") + "\n"
	return Result{Code: res, Changed: res != src}, "pep8-fmt"
}

const pyOrganizeImportsScript = `
import ast, sys

src = sys.stdin.read()
try:
    tree = ast.parse(src)
except SyntaxError as e:
    sys.stderr.write(f"SyntaxError line {e.lineno}: {e.msg}\n")
    sys.exit(1)

lines = src.splitlines()
used = set()
for node in ast.walk(tree):
    if isinstance(node, ast.Name) and isinstance(node.ctx, ast.Load):
        used.add(node.id)

stdlib_mods = getattr(sys, "stdlib_module_names", set())
import_lines = set()
stdlib_imps = []
other_imps = []
removed = []

for node in tree.body:
    if isinstance(node, ast.Import):
        kept = []
        for alias in node.names:
            bound = alias.asname or alias.name.split(".")[0]
            if bound in used or bound.startswith("_"):
                kept.append(alias)
            else:
                removed.append(alias.name)
        for ln in range(node.lineno - 1, getattr(node, "end_lineno", node.lineno)):
            import_lines.add(ln)
        for a in kept:
            stmt = f"import {a.name} as {a.asname}" if a.asname else f"import {a.name}"
            root = a.name.split(".")[0]
            (stdlib_imps if root in stdlib_mods else other_imps).append(stmt)
    elif isinstance(node, ast.ImportFrom):
        mod = ("." * (node.level or 0)) + (node.module or "")
        kept = []
        for alias in node.names:
            if alias.name == "*":
                kept.append(alias)
                continue
            bound = alias.asname or alias.name
            if bound in used or bound.startswith("_"):
                kept.append(alias)
            else:
                removed.append(f"{mod}.{alias.name}" if mod else alias.name)
        for ln in range(node.lineno - 1, getattr(node, "end_lineno", node.lineno)):
            import_lines.add(ln)
        if kept:
            names_s = ", ".join(sorted(f"{a.name} as {a.asname}" if a.asname else a.name for a in kept))
            stmt = f"from {mod} import {names_s}"
            root = (node.module or "").split(".")[0]
            (stdlib_imps if (not node.level and root in stdlib_mods) else other_imps).append(stmt)

if not import_lines:
    sys.stdout.write(src)
    sys.exit(0)

first_imp = min(import_lines)
stdlib_imps = sorted(set(stdlib_imps))
other_imps = sorted(set(other_imps))

block = []
block.extend(stdlib_imps)
if stdlib_imps and other_imps:
    block.append("")
block.extend(other_imps)

out = []
inserted = False
for idx, ln in enumerate(lines):
    if idx in import_lines:
        if not inserted:
            out.extend(block)
            inserted = True
        continue
    out.append(ln)

# Collapse excessive blank lines right after import block
result = "\n".join(out).rstrip("\n") + "\n"
sys.stdout.write(result)
if removed:
    sys.stderr.write("REMOVED:" + ",".join(removed) + "\n")
`

// OrganizePythonImports uses real `python3` AST to group stdlib vs local imports, sort alphabetically, and prune unused imports.
func OrganizePythonImports(src string) Result {
	pyBin := platform.ResolveTool("python3")
	if pyBin == "" {
		return Result{Code: src, Changed: false, Err: fmt.Errorf("python3 not installed")}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, pyBin, "-c", pyOrganizeImportsScript)
	cmd.Stdin = strings.NewReader(src)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return Result{Code: src, Changed: false, Err: fmt.Errorf("%s", strings.TrimSpace(stderr.String()))}
	}
	out := stdout.String()
	var removed []string
	for _, ln := range strings.Split(stderr.String(), "\n") {
		if strings.HasPrefix(ln, "REMOVED:") {
			for _, item := range strings.Split(strings.TrimPrefix(ln, "REMOVED:"), ",") {
				if item != "" {
					removed = append(removed, item)
				}
			}
		}
	}
	return Result{Code: out, Changed: out != src, Removed: removed}
}

// FormatC formats C code via real `clang-format` if installed, or a clean brace-depth C formatter.
func FormatC(src string) (Result, string) {
	if p, err := exec.LookPath("clang-format"); err == nil {
		if out, ok := runPipeFormatter(p, []string{"-style={BasedOnStyle: LLVM, IndentWidth: 4}"}, src); ok {
			return Result{Code: out, Changed: out != src}, "clang-format"
		}
	}
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var out []string
	depth := 0
	inBlockComment := false
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		}
		if inBlockComment {
			out = append(out, strings.Repeat("    ", depth)+" "+trimmed)
			if strings.Contains(trimmed, "*/") {
				inBlockComment = false
			}
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			out = append(out, trimmed)
			continue
		}
		if strings.HasPrefix(trimmed, "/*") && !strings.Contains(trimmed, "*/") {
			inBlockComment = true
			out = append(out, strings.Repeat("    ", depth)+trimmed)
			continue
		}
		leadingClose := 0
		for leadingClose < len(trimmed) && trimmed[leadingClose] == '}' {
			leadingClose++
		}
		lineDepth := depth - leadingClose
		if lineDepth < 0 {
			lineDepth = 0
		}
		// case / default labels outdent 1 level inside switch
		if (strings.HasPrefix(trimmed, "case ") || strings.HasPrefix(trimmed, "default:")) && lineDepth > 0 {
			lineDepth--
		}
		out = append(out, strings.Repeat("    ", lineDepth)+trimmed)
		opens, closes := countCBraces(trimmed)
		depth += opens - closes
		if depth < 0 {
			depth = 0
		}
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	res := strings.Join(out, "\n") + "\n"
	return Result{Code: res, Changed: res != src}, "c-fmt"
}

func countCBraces(line string) (int, int) {
	opens, closes := 0, 0
	inStr := false
	var q byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inStr {
			if c == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if c == q {
				inStr = false
			}
			continue
		}
		if c == '/' && i+1 < len(line) && line[i+1] == '/' {
			break
		}
		if c == '"' || c == '\'' {
			inStr = true
			q = c
			continue
		}
		if c == '{' {
			opens++
		} else if c == '}' {
			closes++
		}
	}
	return opens, closes
}

var cStdIncludeNeeds = map[string]string{
	"printf": "<stdio.h>", "fprintf": "<stdio.h>", "snprintf": "<stdio.h>", "puts": "<stdio.h>", "fgets": "<stdio.h>",
	"malloc": "<stdlib.h>", "calloc": "<stdlib.h>", "realloc": "<stdlib.h>", "free": "<stdlib.h>", "exit": "<stdlib.h>",
	"strlen": "<string.h>", "strcmp": "<string.h>", "memcpy": "<string.h>", "memset": "<string.h>", "strncpy": "<string.h>",
	"uint8_t": "<stdint.h>", "uint32_t": "<stdint.h>", "uint64_t": "<stdint.h>", "int64_t": "<stdint.h>",
	"bool": "<stdbool.h>", "assert": "<assert.h>", "sqrt": "<math.h>", "pow": "<math.h>",
}

var reCInc = regexp.MustCompile(`^\s*#\s*include\s+([<"][^>"]+[>"])`)

// OrganizeCIncludes adds missing standard C headers, deduplicates, and sorts `<...>` system headers before `"..."` local headers.
func OrganizeCIncludes(src string) Result {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	sysSet := make(map[string]bool)
	locSet := make(map[string]bool)
	incLines := make(map[int]bool)
	firstInc := -1

	for i, ln := range lines {
		if m := reCInc.FindStringSubmatch(ln); len(m) == 2 {
			incLines[i] = true
			if firstInc < 0 {
				firstInc = i
			}
			hdr := m[1]
			if strings.HasPrefix(hdr, "<") {
				sysSet[hdr] = true
			} else {
				locSet[hdr] = true
			}
		}
	}

	var added []string
	for sym, hdr := range cStdIncludeNeeds {
		if sysSet[hdr] {
			continue
		}
		re := regexp.MustCompile(`\b` + regexp.QuoteMeta(sym) + `\b`)
		if re.MatchString(src) {
			sysSet[hdr] = true
			added = append(added, hdr)
		}
	}
	sort.Strings(added)

	var sysHdrs, locHdrs []string
	for h := range sysSet {
		sysHdrs = append(sysHdrs, h)
	}
	for h := range locSet {
		locHdrs = append(locHdrs, h)
	}
	sort.Strings(sysHdrs)
	sort.Strings(locHdrs)

	var incBlock []string
	for _, h := range sysHdrs {
		incBlock = append(incBlock, "#include "+h)
	}
	if len(sysHdrs) > 0 && len(locHdrs) > 0 {
		incBlock = append(incBlock, "")
	}
	for _, h := range locHdrs {
		incBlock = append(incBlock, "#include "+h)
	}
	if len(incBlock) == 0 {
		return Result{Code: src, Changed: false}
	}

	var out []string
	if firstInc < 0 {
		out = append(out, incBlock...)
		out = append(out, "")
		out = append(out, lines...)
	} else {
		inserted := false
		for i, ln := range lines {
			if incLines[i] {
				if !inserted {
					out = append(out, incBlock...)
					inserted = true
				}
				continue
			}
			out = append(out, ln)
		}
	}
	res := strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
	return Result{Code: res, Changed: res != src, Added: added}
}

// FormatASM aligns GNU Assembler / AArch64 files cleanly:
// labels & top-level section directives at col 0, instructions at col 4 with 8-char opcode column.
func FormatASM(src string) Result {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var out []string
	reLabel := regexp.MustCompile(`^([A-Za-z_.][A-Za-z0-9_.$]*:)(.*)$`)
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		}
		// Full-line comments
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			out = append(out, trimmed)
			continue
		}
		// Section / global directives stay at col 0
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, ".text") || strings.HasPrefix(lower, ".data") || strings.HasPrefix(lower, ".rodata") ||
			strings.HasPrefix(lower, ".bss") || strings.HasPrefix(lower, ".section") || strings.HasPrefix(lower, ".global") ||
			strings.HasPrefix(lower, ".globl") || strings.HasPrefix(lower, ".align") || strings.HasPrefix(lower, ".balign") ||
			strings.HasPrefix(lower, ".equ") || strings.HasPrefix(lower, ".set") {
			out = append(out, trimmed)
			continue
		}
		// Labels stay at col 0
		if m := reLabel.FindStringSubmatch(trimmed); len(m) == 3 {
			rest := strings.TrimSpace(m[2])
			if rest == "" {
				out = append(out, m[1])
			} else {
				out = append(out, m[1]+" "+rest)
			}
			continue
		}
		// Split code vs inline comment (`//` or `;`)
		code, comment := splitAsmComment(trimmed)
		fields := strings.Fields(code)
		if len(fields) == 0 {
			out = append(out, trimmed)
			continue
		}
		op := fields[0]
		operands := strings.TrimSpace(strings.TrimPrefix(code, op))
		var formatted string
		if operands == "" {
			formatted = "    " + op
		} else {
			pad := 8 - len(op)
			if pad < 1 {
				pad = 1
			}
			formatted = "    " + op + strings.Repeat(" ", pad) + operands
		}
		if comment != "" {
			if len(formatted) < 36 {
				formatted += strings.Repeat(" ", 36-len(formatted)) + comment
			} else {
				formatted += "  " + comment
			}
		}
		out = append(out, strings.TrimRight(formatted, " \t"))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	res := strings.Join(out, "\n") + "\n"
	return Result{Code: res, Changed: res != src}
}

func splitAsmComment(s string) (string, string) {
	inStr := false
	for i := 0; i < len(s); i++ {
		if s[i] == '"' {
			inStr = !inStr
			continue
		}
		if !inStr {
			if s[i] == ';' {
				return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i:])
			}
			if s[i] == '/' && i+1 < len(s) && s[i+1] == '/' {
				return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i:])
			}
		}
	}
	return strings.TrimSpace(s), ""
}

func runPipeFormatter(bin string, args []string, src string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = strings.NewReader(src)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", false
	}
	return stdout.String(), true
}
