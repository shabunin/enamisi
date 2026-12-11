package format

import (
	_ "embed"
	"errors"
	"regexp"
	"slices"
	"strings"

	"charm-ide/internal/analysis"
	"charm-ide/internal/platform"
)

// FormatFile formats a file with its language's formatter, and says which one that was.
func FormatFile(filePath, src string) (Result, string) {
	switch analysis.DetectLang(filePath) {
	case analysis.LangGo:
		return Gofmt(src), "gofmt"
	case analysis.LangPython:
		return FormatPython(filePath, src)
	case analysis.LangC:
		return FormatC(filePath, src)
	case analysis.LangASM:
		return FormatASM(src), "asm-align"
	}
	return Result{Code: src}, "formatter"
}

// OrganizeFileImports organizes the imports or includes of a file, and says what did it.
func OrganizeFileImports(filePath, src string) (Result, string) {
	switch analysis.DetectLang(filePath) {
	case analysis.LangGo:
		return GoImports(filePath, src), "goimports"
	case analysis.LangPython:
		return OrganizePythonImports(filePath, src)
	case analysis.LangC:
		return OrganizeCIncludes(filePath, src), "includes"
	}
	return Result{Code: src}, "imports"
}

// FormatPython formats Python with Ruff or Black. Without them only the whitespace is cleaned up,
// where Python itself says that it means nothing.
func FormatPython(filePath, src string) (Result, string) {
	if bin := platform.ResolveTool("ruff"); bin != "" {
		return filter(filePath, src, bin, "format", "--stdin-filename", filePath, "-"), "ruff"
	}
	if bin := platform.ResolveTool("black"); bin != "" {
		return filter(filePath, src, bin, "-q", "--stdin-filename", filePath, "-"), "black"
	}
	py := platform.ResolveTool("python3")
	if py == "" {
		return failed(src, errors.New("python3 is not installed")), "python"
	}
	return filter(filePath, src, py, "-I", "-c", pythonTidy), "python"
}

//go:embed tidy.py
var pythonTidy string

//go:embed imports.py
var pythonImports string

// OrganizePythonImports sorts imports and removes unused ones, with Ruff if that is installed.
func OrganizePythonImports(filePath, src string) (Result, string) {
	if bin := platform.ResolveTool("ruff"); bin != "" {
		return filter(filePath, src, bin, "check", "--select", "I,F401", "--fix", "--exit-zero", "--quiet", "--stdin-filename", filePath, "-"), "ruff"
	}
	py := platform.ResolveTool("python3")
	if py == "" {
		return failed(src, errors.New("python3 is not installed")), "python"
	}
	out, removed, err := pipe(filePath, src, py, "-I", "-c", pythonImports, baseName(filePath))
	if err != nil {
		return failed(src, err), "python"
	}
	res := formatted(src, out)
	res.Removed = strings.Fields(removed)
	return res, "python"
}

// FormatC formats C with clang-format, in the project's style if it has one.
func FormatC(filePath, src string) (Result, string) {
	bin := platform.ResolveTool("clang-format")
	if bin == "" {
		return failed(src, errors.New("it is not installed")), "clang-format"
	}
	return filter(filePath, src, bin, "--style=file", "--fallback-style=LLVM", "--assume-filename="+filePath), "clang-format"
}

var (
	reCInclude = regexp.MustCompile(`^\s*#\s*include\s*(<[^>]+>|"[^"]+")\s*$`)
)

// OrganizeCIncludes sorts each group of includes and adds the standard headers that the compiler
// says are missing.
func OrganizeCIncludes(filePath, src string) Result {
	cc, _ := platform.ResolveCCompiler()
	if cc == "" {
		return failed(src, errors.New("no C compiler is installed"))
	}
	lines := strings.Split(src, "\n")
	var added []string
	for range 8 { // one missing header may hide another
		_, msgs, _ := pipe(filePath, strings.Join(lines, "\n"), cc, append([]string{"-fsyntax-only", "-Wall", "-x", "c"}, append(analysis.CIncludeFlags(filePath), "-")...)...)
		found := false
		for _, ln := range strings.Split(msgs, "\n") {
			if hdr := analysis.MissingCHeader(ln); hdr != "" && !slices.Contains(added, hdr) {
				added = append(added, hdr)
				lines = insertInclude(lines, hdr)
				found = true
			}
		}
		if !found {
			break
		}
	}

	for i := 0; i < len(lines); {
		m := reCInclude.FindStringSubmatch(lines[i])
		if m == nil {
			i++
			continue
		}
		// A group is a run of includes of one kind.
		j := i
		for j < len(lines) {
			n := reCInclude.FindStringSubmatch(lines[j])
			if n == nil || n[1][0] != m[1][0] {
				break
			}
			j++
		}
		group := lines[i:j]
		slices.SortStableFunc(group, func(a, b string) int {
			return strings.Compare(reCInclude.FindStringSubmatch(a)[1], reCInclude.FindStringSubmatch(b)[1])
		})
		kept := slices.CompactFunc(group, func(a, b string) bool {
			return reCInclude.FindStringSubmatch(a)[1] == reCInclude.FindStringSubmatch(b)[1]
		})
		lines = append(lines[:i+len(kept)], lines[j:]...)
		i += len(kept)
	}
	res := formatted(src, strings.Join(lines, "\n"))
	res.Added = added
	return res
}

// insertInclude adds an include of a standard header before the others, or after the comments at
// the top of the file.
func insertInclude(lines []string, header string) []string {
	line := "#include " + header
	for i, ln := range lines {
		if m := reCInclude.FindStringSubmatch(ln); m != nil {
			if m[1][0] == '"' {
				return slices.Insert(lines, i, line, "")
			}
			return slices.Insert(lines, i, line)
		}
	}
	at, inComment := 0, false
	for i, ln := range lines {
		ln = strings.TrimSpace(ln)
		switch {
		case inComment:
			inComment = !strings.Contains(ln, "*/")
		case strings.HasPrefix(ln, "/*"):
			inComment = !strings.Contains(ln, "*/")
		case ln == "" || strings.HasPrefix(ln, "//") || strings.HasPrefix(ln, "#pragma once") || strings.HasPrefix(ln, "#ifndef") || strings.HasPrefix(ln, "#define"):
		default:
			return slices.Insert(lines, at, line, "")
		}
		at = i + 1
	}
	return slices.Insert(lines, at, line)
}

// FormatASM aligns GNU Assembler / AArch64 files cleanly:
// labels & top-level section directives at col 0, instructions at col 4 with 8-char opcode column.
func FormatASM(src string) Result {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var out []string
	inComment := false
	reLabel := regexp.MustCompile(`^([A-Za-z_.][A-Za-z0-9_.$]*:)(.*)$`)
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" && !inComment {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		}
		if inComment || strings.HasPrefix(trimmed, "/*") {
			out = append(out, strings.TrimRight(raw, " \t"))
			inComment = !strings.Contains(trimmed[strings.LastIndex(trimmed, "/*")+1:], "*/")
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
