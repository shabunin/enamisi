package analysis

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/cbuild"
	"github.com/shabunin/enamisi/internal/platform"
)

// NativeASTSpan describes an enclosing language construct (function, class, if, for, while, try, struct, label).
type NativeASTSpan struct {
	Kind      string `json:"kind"` // "func", "class", "if", "for", "while", "try", "with", "struct", "label"
	Name      string `json:"name"`
	StartLine int    `json:"start_line"` // 1-indexed
	EndLine   int    `json:"end_line"`   // 1-indexed inclusive
	HasElse   bool   `json:"has_else,omitempty"`
}

type pyASTSymbol struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Receiver  string `json:"receiver"`
	Signature string `json:"signature"`
	Doc       string `json:"doc"`
	Line      int    `json:"line"`
	Col       int    `json:"col"`
	EndLine   int    `json:"end_line"`
}

type pyASTDiag struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Line     int    `json:"line"`
	Col      int    `json:"col"`
	FixTitle string `json:"fix_title,omitempty"`
	FixLine  int    `json:"fix_line,omitempty"`
	FixRepl  string `json:"fix_repl,omitempty"`
	FixWas   string `json:"fix_was,omitempty"`
}

type pyASTResult struct {
	Symbols []pyASTSymbol   `json:"symbols"`
	Diags   []pyASTDiag     `json:"diags"`
	Spans   []NativeASTSpan `json:"spans"`
	Imports []string        `json:"imports"`
}

var (
	nativeCacheMu sync.RWMutex
	pyASTCache    = make(map[string]*pyASTResult)
	cDiagCache    = make(map[string][]Diagnostic)
	asmDiagCache  = make(map[string][]Diagnostic)
)

func contentHashKey(tag, filePath, src string) string {
	h := sha256.Sum256([]byte(tag + "\x00" + filePath + "\x00" + src))
	return hex.EncodeToString(h[:16])
}

// ResolveNativeTool locates an installed OS binary (python3, gcc/clang, as, ld, objdump, nm, clang-format, black, ruff).
func ResolveNativeTool(name string) string {
	return platform.ResolveTool(name)
}

// ResetNativeToolCache clears cached tool lookups (e.g. after user installs toolchain).
func ResetNativeToolCache() {
	platform.ResetCaches()
}

// --- Real Python AST Analysis (live `python3` stdlib `ast` module) ---

// pyASTInspectorScript reads a Python file and tells its symbols, problems and blocks.
//
//go:embed scripts/inspect.py
var pyASTInspectorScript string

// LookupCachedPythonAST returns cached Python AST results if available without spawning python3.
func LookupCachedPythonAST(filePath, src string) (res *pyASTResult, ok bool) {
	key := contentHashKey("pyast", filePath, src)
	nativeCacheMu.RLock()
	cached, found := pyASTCache[key]
	nativeCacheMu.RUnlock()
	return cached, found
}

// LookupCachedNativeDiagnostics returns cached C, Python, or ASM diagnostics without spawning an external compiler/process.
// Returns (diags, true) on cache hit, or (nil, false) on cache miss.
func LookupCachedNativeDiagnostics(filePath, src string) ([]Diagnostic, bool) {
	switch DetectLang(filePath) {
	case LangPython:
		res, ok := LookupCachedPythonAST(filePath, src)
		if !ok || res == nil {
			return nil, false
		}
		return pyResToDiags(filePath, res), true
	case LangC:
		key := contentHashKey("gccdiag", filePath, cHeaderKey(filePath, src)+"\x00"+src)
		nativeCacheMu.RLock()
		cached, ok := cDiagCache[key]
		nativeCacheMu.RUnlock()
		return cached, ok
	case LangASM:
		return cachedAsmDiagnostics(filePath, src)
	default:
		return AnalyzeFile(filePath, src), true
	}
}

// LookupCachedFileSymbols returns symbols for filePath without blocking on an uncached python3 subprocess.
// For Python cache misses, it returns fast regex-extracted symbols and ok=false so callers can warm asynchronously.
func LookupCachedFileSymbols(filePath, src string) ([]Symbol, bool) {
	if DetectLang(filePath) != LangPython {
		return ExtractFileSymbols(filePath, src), true
	}
	res, ok := LookupCachedPythonAST(filePath, src)
	if !ok || res == nil {
		return extractPythonSymbols(filePath, src), false
	}
	return pyResToSymbols(filePath, src, res), true
}

// inspectPythonAST invokes the real `python3` stdlib `ast` module and caches the result by content hash.
func inspectPythonAST(filePath, src string) *pyASTResult {
	pyBin := ResolveNativeTool("python3")
	if pyBin == "" {
		return nil
	}
	key := contentHashKey("pyast", filePath, src)
	nativeCacheMu.RLock()
	if cached, ok := pyASTCache[key]; ok {
		nativeCacheMu.RUnlock()
		return cached
	}
	nativeCacheMu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := platform.PythonCommand(ctx, pyBin, pyASTInspectorScript, []byte(src), filepath.Base(filePath))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil
	}
	var res pyASTResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		return nil
	}

	nativeCacheMu.Lock()
	if len(pyASTCache) > 512 {
		pyASTCache = make(map[string]*pyASTResult)
	}
	pyASTCache[key] = &res
	nativeCacheMu.Unlock()
	return &res
}

// ExtractPythonSymbolsNative returns real Python AST symbols when python3 is available, falling back to regex.
func ExtractPythonSymbolsNative(filePath, src string) []Symbol {
	res := inspectPythonAST(filePath, src)
	if res == nil {
		return extractPythonSymbols(filePath, src)
	}
	return pyResToSymbols(filePath, src, res)
}

func pyResToSymbols(filePath, src string, res *pyASTResult) []Symbol {
	if len(res.Symbols) == 0 && len(res.Diags) > 0 && res.Diags[0].Code == "PY-SYNTAX" {
		// On syntax error, fall back to regex so Outline still renders while typing!
		return extractPythonSymbols(filePath, src)
	}
	out := make([]Symbol, 0, len(res.Symbols))
	lines := strings.Split(src, "\n")
	for _, s := range res.Symbols {
		// Python tells where "def" or "class" stands: the name is what a jump is to land on.
		if s.Line >= 1 && s.Line <= len(lines) {
			s.Col = nameColumn(lines[s.Line-1], s.Name, s.Col)
		}
		kind := SymFunc
		switch s.Kind {
		case "class":
			kind = SymClass
		case "method":
			kind = SymMethod
		case "const":
			kind = SymConst
		}
		out = append(out, Symbol{
			Name:      s.Name,
			Kind:      kind,
			Package:   "python",
			Receiver:  s.Receiver,
			Signature: s.Signature,
			Doc:       s.Doc,
			FilePath:  filePath,
			Line:      s.Line,
			Col:       s.Col,
		})
	}
	return out
}

// nameColumn returns the column, from 1, of a name in a line, looked for from a column on. It
// is that column if the name is not there.
func nameColumn(line, name string, from int) int {
	for at := max(from-1, 0); name != "" && at <= len(line)-len(name); at++ {
		i := strings.Index(line[at:], name)
		if i < 0 {
			break
		}
		at += i
		if (at == 0 || !isIdentByte(line[at-1])) && (at+len(name) == len(line) || !isIdentByte(line[at+len(name)])) {
			return at + 1
		}
	}
	return from
}

// AnalyzePythonNative runs real `python3` AST analysis and offers fixes.
func AnalyzePythonNative(filePath, src string) []Diagnostic {
	res := inspectPythonAST(filePath, src)
	if res == nil {
		return nil
	}
	return pyResToDiags(filePath, res)
}

func pyResToDiags(filePath string, res *pyASTResult) []Diagnostic {
	out := make([]Diagnostic, 0, len(res.Diags))
	for _, d := range res.Diags {
		sev := SevWarning
		if d.Severity == "error" {
			sev = SevError
		} else if d.Severity == "info" {
			sev = SevInfo
		}
		diag := Diagnostic{
			Code:     d.Code,
			Severity: sev,
			Message:  d.Message,
			FilePath: filePath,
			Line:     d.Line,
			Col:      d.Col,
		}
		if d.FixTitle != "" && d.FixLine > 0 {
			diag.Fix = &QuickFix{
				Title:       d.FixTitle,
				Line:        d.FixLine,
				Replacement: d.FixRepl,
				Was:         d.FixWas,
			}
		}
		out = append(out, diag)
	}
	return out
}

// PythonASTSpansAt returns all real Python AST enclosing constructs containing 1-indexed lineNum (innermost first).
func PythonASTSpansAt(filePath, src string, lineNum int) []NativeASTSpan {
	res := inspectPythonAST(filePath, src)
	if res == nil {
		return nil
	}
	var hits []NativeASTSpan
	for _, sp := range res.Spans {
		if sp.StartLine <= lineNum && lineNum <= sp.EndLine {
			hits = append(hits, sp)
		}
	}
	// Sort innermost first (smallest span length first)
	for i := 0; i < len(hits); i++ {
		for j := i + 1; j < len(hits); j++ {
			li := hits[i].EndLine - hits[i].StartLine
			lj := hits[j].EndLine - hits[j].StartLine
			if lj < li {
				hits[i], hits[j] = hits[j], hits[i]
			}
		}
	}
	return hits
}

// --- Real GCC Diagnostics (`gcc -fsyntax-only -Wall -Wextra -x c -`) ---

var reGCCDiag = regexp.MustCompile(`^(?:<stdin>|(?:[A-Za-z]:[\\/])?[^:\n]+):(\d+):(\d+):\s*(fatal error|error|warning):\s*(.+)$`)

// What compilers say when a standard header is missing.
var reCMissingHeader = regexp.MustCompile(`note: (?:include (?:the header )?['‘]?|.* is defined in header ['‘])(<[a-z0-9_/.]+\.h>)`)

// clang names the header of only some functions, and of no type or macro, where gcc does.
var reCUnknownName = regexp.MustCompile(`(?:unknown type name|use of undeclared identifier|call to undeclared function) '(\w+)'`)

var cHeaderNames = map[string]string{
	"<assert.h>":  "assert",
	"<errno.h>":   "errno EDOM ERANGE ENOENT EINTR EINVAL ENOMEM",
	"<float.h>":   "FLT_MIN FLT_MAX FLT_EPSILON DBL_MIN DBL_MAX DBL_EPSILON LDBL_MIN LDBL_MAX",
	"<limits.h>":  "CHAR_BIT CHAR_MIN CHAR_MAX SCHAR_MIN SCHAR_MAX UCHAR_MAX SHRT_MIN SHRT_MAX USHRT_MAX INT_MIN INT_MAX UINT_MAX LONG_MIN LONG_MAX ULONG_MAX LLONG_MIN LLONG_MAX ULLONG_MAX",
	"<locale.h>":  "setlocale localeconv LC_ALL LC_CTYPE LC_NUMERIC",
	"<setjmp.h>":  "jmp_buf",
	"<signal.h>":  "signal raise sig_atomic_t SIGINT SIGTERM SIGSEGV SIGABRT",
	"<stdarg.h>":  "va_list",
	"<stdbool.h>": "bool true false",
	"<stddef.h>":  "NULL size_t ptrdiff_t wchar_t max_align_t",
	"<stdint.h>": "int8_t int16_t int32_t int64_t uint8_t uint16_t uint32_t uint64_t intptr_t uintptr_t intmax_t uintmax_t " +
		"INT8_MIN INT16_MIN INT32_MIN INT64_MIN INT8_MAX INT16_MAX INT32_MAX INT64_MAX UINT8_MAX UINT16_MAX UINT32_MAX UINT64_MAX SIZE_MAX INTPTR_MAX UINTPTR_MAX INTMAX_MAX UINTMAX_MAX",
	"<stdio.h>": "FILE EOF BUFSIZ FILENAME_MAX fpos_t stdin stdout stderr SEEK_SET SEEK_CUR SEEK_END " +
		"puts fputs putc fputc putchar getc fgetc getchar ungetc fgets fopen freopen fclose fflush fread fwrite fseek ftell rewind fgetpos fsetpos " +
		"feof ferror clearerr perror remove rename tmpfile tmpnam setbuf setvbuf",
	"<stdlib.h>": "EXIT_SUCCESS EXIT_FAILURE RAND_MAX div_t ldiv_t " +
		"atoi atol atoll atof strtol strtoll strtoul strtoull strtod strtof strtold qsort bsearch rand srand atexit getenv system div ldiv lldiv",
	"<string.h>": "strerror strcoll strxfrm strdup",
	"<time.h>":   "time_t clock_t CLOCKS_PER_SEC time clock difftime mktime gmtime localtime strftime asctime ctime",
}

// MissingCHeader returns the standard header that a line of a compiler's output suggests to include.
func MissingCHeader(line string) string {
	if m := reCMissingHeader.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	if m := reCUnknownName.FindStringSubmatch(line); m != nil {
		for header, names := range cHeaderNames {
			if slices.Contains(strings.Fields(names), m[1]) {
				return header
			}
		}
	}
	return ""
}

// CIncludeFlags returns the compiler options that say where a C file's headers are and what else
// its build defines.
func CIncludeFlags(filePath string) []string {
	var args []string
	seen := make(map[string]bool)
	for _, dir := range append([]string{filepath.Dir(filePath)}, ProjectCIncludeDirsForFile(filePath)...) {
		if filepath.IsAbs(dir) && !seen[dir] {
			seen[dir] = true
			args = append(args, "-I", dir)
		}
	}
	return append(cbuild.Flags(filePath), args...)
}

// AnalyzeCNative runs real `gcc`/`clang` `-fsyntax-only -Wall -Wextra` via stdin pipe with content-hash caching.
func AnalyzeCNative(filePath, src string) []Diagnostic {
	gccBin, _ := platform.ResolveCCompiler()
	if gccBin == "" {
		return nil
	}
	flags := CIncludeFlags(filePath)
	key := contentHashKey("gccdiag", filePath, cHeaderKey(filePath, src)+"\x00"+src)
	nativeCacheMu.RLock()
	if cached, ok := cDiagCache[key]; ok {
		nativeCacheMu.RUnlock()
		return cached
	}
	nativeCacheMu.RUnlock()

	args := []string{"-fsyntax-only", "-Wall", "-Wextra", "-fdiagnostics-color=never"}
	args = append(args, flags...)
	if platform.IsGCC(gccBin) {
		args = append(args, "-fdiagnostics-column-unit=byte")
	}
	args = append(args, "-x", "c", "-")

	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	cmd := platform.Background(ctx, gccBin, args...)
	cmd.Stdin = strings.NewReader(src)
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run()

	var diags []Diagnostic
	seen := make(map[string]bool)
	lines := strings.Split(src, "\n")
	for _, raw := range strings.Split(stderr.String(), "\n") {
		var fix *QuickFix
		if hdr := MissingCHeader(raw); hdr != "" {
			fix = &QuickFix{
				Title:       fmt.Sprintf("Add `#include %s` at top of file", hdr),
				Line:        1,
				Replacement: "#include " + hdr + "\n" + lines[0],
			}
		}
		m := reGCCDiag.FindStringSubmatch(strings.TrimSpace(raw))
		if len(m) != 5 {
			if fix != nil && len(diags) > 0 && diags[len(diags)-1].Fix == nil { // a note about the line before
				diags[len(diags)-1].Fix = fix
			}
			continue
		}
		ln, _ := strconv.Atoi(m[1])
		col, _ := strconv.Atoi(m[2])
		kind := m[3]
		msg := strings.TrimSpace(m[4])
		dedup := fmt.Sprintf("%d:%d:%s", ln, col, msg)
		if seen[dedup] {
			continue
		}
		seen[dedup] = true
		sev := SevWarning
		code := "GCC-WARN"
		if strings.Contains(kind, "error") {
			sev = SevError
			code = "GCC-ERR"
		}
		d := Diagnostic{
			Code:     code,
			Severity: sev,
			Message:  msg,
			FilePath: filePath,
			Line:     max(1, ln),
			Col:      max(1, col),
			Fix:      fix,
		}
		diags = append(diags, d)
	}
	// clang tells of a function that is not declared before what is wrong further left.
	sort.SliceStable(diags, func(i, j int) bool {
		a, b := diags[i], diags[j]
		return a.Line < b.Line || a.Line == b.Line && a.Col < b.Col
	})

	nativeCacheMu.Lock()
	if len(cDiagCache) > 512 {
		cDiagCache = make(map[string][]Diagnostic)
	}
	cDiagCache[key] = diags
	nativeCacheMu.Unlock()
	return diags
}

// DisassembleNativeFile compiles C or assembles ASM into a temp object and runs real `objdump -d` / `llvm-objdump -d`.
func DisassembleNativeFile(filePath, src string) ([]string, string) {
	objdumpBin := ResolveNativeTool("objdump")
	lang := DetectLang(filePath)
	var objdumpArgs []string
	if lang == LangASM {
		objdumpBin, objdumpArgs = "", nil
	} else if objdumpBin == "" {
		return []string{"objdump/llvm-objdump not installed — " + platform.InstallHint()}, "objdump missing"
	}
	tmpDir, err := os.MkdirTemp("", "enamisi-disasm-*")
	if err != nil {
		return []string{"temp dir error: " + err.Error()}, "Disassembly failed"
	}
	defer os.RemoveAll(tmpDir)

	objPath := filepath.Join(tmpDir, "out.o")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	switch lang {
	case LangC:
		ccBin, ccName := platform.ResolveCCompiler()
		if ccBin == "" {
			return []string{"C compiler (gcc/clang) not installed — " + platform.InstallHint()}, "C compiler missing"
		}
		srcPath := filepath.Join(tmpDir, filepath.Base(filePath))
		_ = os.WriteFile(srcPath, []byte(src), 0644)
		cmd := platform.Background(ctx, ccBin, "-c", "-g", "-O1", "-I", filepath.Dir(filePath), srcPath, "-o", objPath)
		if out, cerr := cmd.CombinedOutput(); cerr != nil {
			return strings.Split(strings.TrimSpace(string(out)), "\n"), ccName + " compile failed"
		}
	case LangASM:
		syn, failure, ok := AssembleAsm(filePath, src, objPath)
		if !ok {
			return strings.Split(failure, "\n"), "Refused: the file does not assemble"
		}
		if objdumpBin, objdumpArgs = AsmDisassembler(syn); objdumpBin == "" {
			return []string{"objdump/llvm-objdump not installed — " + platform.InstallHint()}, "objdump missing"
		}
	default:
		return []string{"Disassembly is supported for C (.c) and Assembly (.s/.asm) files."}, "Unsupported language"
	}

	args := []string{"-d", "-S", objPath}
	if lang == LangASM {
		args = append(objdumpArgs, objPath)
	}
	cmd := platform.Background(ctx, objdumpBin, args...)
	out, oerr := cmd.CombinedOutput()
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if oerr != nil {
		return lines, "objdump failed"
	}
	return lines, fmt.Sprintf("Disassembled %s (%s · %d lines)", filepath.Base(filePath), filepath.Base(objdumpBin), len(lines))
}
