package format

import (
	_ "embed"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/platform"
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
		return formatAsm(src, analysis.AsmSyntaxOf(filePath, src)), "asm-align"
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

// FormatASM aligns an assembly file as formatAsm does, for the dialect its text suggests.
func FormatASM(src string) Result {
	return formatAsm(src, analysis.GuessAsmSyntax("", src))
}

var reAsmLabelLine = regexp.MustCompile(`^([A-Za-z_.][A-Za-z0-9_.$]*:)(.*)$`)

// formatAsm aligns an assembly file. Labels, sections and the like start the line; instructions
// are indented, their operands and comments aligned in columns. The Go assembler is written as
// Go's own is: instructions indented by a tab, the rest left as it is. Only spaces change.
func formatAsm(src string, syn analysis.AsmSyntax) Result {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	goAsm := syn.Dialect == analysis.AsmGo
	nasm := syn.Dialect == analysis.AsmNASM || syn.Dialect == analysis.AsmMASM
	var out []string
	inComment := false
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
			if idx := strings.LastIndex(trimmed, "/*"); idx >= 0 {
				inComment = !strings.Contains(trimmed[idx+2:], "*/")
			} else {
				inComment = !strings.Contains(trimmed, "*/")
			}
			continue
		}
		// Full-line comments, and lines of the preprocessor
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") || strings.HasPrefix(trimmed, "@") {
			if goAsm && strings.HasPrefix(trimmed, "//") {
				out = append(out, strings.TrimRight(raw, " \t"))
			} else {
				out = append(out, trimmed)
			}
			continue
		}
		if prev := len(out) - 1; prev >= 0 && strings.HasSuffix(out[prev], "\\") {
			out = append(out, strings.TrimRight(raw, " \t")) // a macro of the preprocessor goes on
			continue
		}
		// Section / global directives stay at col 0
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, ".text") || strings.HasPrefix(lower, ".data") || strings.HasPrefix(lower, ".rodata") ||
			strings.HasPrefix(lower, ".bss") || strings.HasPrefix(lower, ".section") || strings.HasPrefix(lower, ".global") ||
			strings.HasPrefix(lower, ".globl") || strings.HasPrefix(lower, ".align") || strings.HasPrefix(lower, ".balign") ||
			strings.HasPrefix(lower, ".equ") || strings.HasPrefix(lower, ".set") ||
			goAsm && (strings.HasPrefix(trimmed, "TEXT") || strings.HasPrefix(trimmed, "DATA") || strings.HasPrefix(trimmed, "GLOBL")) ||
			nasm && (nasmTopLevel[strings.Fields(lower)[0]] || strings.HasPrefix(trimmed, "%")) {
			out = append(out, trimmed)
			continue
		}
		// Labels stay at col 0
		if m := reAsmLabelLine.FindStringSubmatch(trimmed); len(m) == 3 {
			rest := strings.TrimSpace(m[2])
			if rest == "" {
				out = append(out, m[1])
			} else {
				out = append(out, m[1]+" "+rest)
			}
			continue
		}
		code, comment := splitAsmComment(trimmed, syn)
		fields := strings.Fields(code)
		if len(fields) == 0 {
			out = append(out, trimmed)
			continue
		}
		op := fields[0]
		operands := strings.TrimSpace(strings.TrimPrefix(code, op))
		var formatted string
		switch {
		case goAsm:
			sep := " "
			if strings.HasPrefix(code[len(op):], "\t") {
				sep = "\t"
			}
			formatted = "\t" + op
			if operands != "" {
				formatted += sep + operands
			}
			if comment != "" {
				formatted += " " + comment
			}
		default:
			formatted = "    " + op
			if operands != "" {
				formatted += strings.Repeat(" ", max(1, 8-len(op))) + operands
			}
			if comment != "" {
				if len(formatted) < 36 {
					formatted += strings.Repeat(" ", 36-len(formatted)) + comment
				} else {
					formatted += "  " + comment
				}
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

// What starts the line in NASM.
var nasmTopLevel = map[string]bool{"section": true, "segment": true, "global": true, "extern": true, "bits": true,
	"default": true, "cpu": true, "org": true}

// splitAsmComment splits an instruction from the comment after it, if the dialect has one that
// can follow code. Strings and GNU character constants such as ';' are not comments.
func splitAsmComment(s string, syn analysis.AsmSyntax) (string, string) {
	comment := syn.Comment()
	nasm := syn.Dialect == analysis.AsmNASM || syn.Dialect == analysis.AsmMASM
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"' || c == '\'' && nasm:
			for i++; i < len(s) && s[i] != c; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case c == '\'':
			i++ // a GNU character constant: the next character is taken as it is
		case strings.HasPrefix(s[i:], comment), !nasm && strings.HasPrefix(s[i:], "//"):
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i:])
		}
	}
	return strings.TrimSpace(s), ""
}
