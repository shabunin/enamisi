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
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm-ide/internal/cbuild"
	"charm-ide/internal/platform"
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
		key := contentHashKey("gasdiag", filePath, src)
		nativeCacheMu.RLock()
		cached, ok := asmDiagCache[key]
		nativeCacheMu.RUnlock()
		return cached, ok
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
	cmd := exec.CommandContext(ctx, pyBin, "-I", "-c", pyASTInspectorScript, filepath.Base(filePath))
	cmd.Stdin = strings.NewReader(src)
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
	for _, s := range res.Symbols {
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

var reGCCDiag = regexp.MustCompile(`^(?:<stdin>|[^:\n]+):(\d+):(\d+):\s*(fatal error|error|warning):\s*(.+)$`)

// What compilers say when a standard header is missing.
var reCMissingHeader = regexp.MustCompile(`note: (?:include (?:the header )?['‘]?|.* is defined in header ['‘])(<[a-z0-9_/.]+\.h>)`)

// MissingCHeader returns the standard header that a line of a compiler's output suggests to include.
func MissingCHeader(line string) string {
	if m := reCMissingHeader.FindStringSubmatch(line); m != nil {
		return m[1]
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

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, gccBin, args...)
	cmd.Stdin = strings.NewReader(src)
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run()

	var diags []Diagnostic
	seen := make(map[string]bool)
	lines := strings.Split(src, "\n")
	for _, raw := range strings.Split(stderr.String(), "\n") {
		if hdr := MissingCHeader(raw); hdr != "" && len(diags) > 0 && diags[len(diags)-1].Fix == nil {
			diags[len(diags)-1].Fix = &QuickFix{
				Title:       fmt.Sprintf("Add `#include %s` at top of file", hdr),
				Line:        1,
				Replacement: "#include " + hdr + "\n" + lines[0],
			}
			continue
		}
		m := reGCCDiag.FindStringSubmatch(strings.TrimSpace(raw))
		if len(m) != 5 {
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
		}
		diags = append(diags, d)
	}

	nativeCacheMu.Lock()
	if len(cDiagCache) > 512 {
		cDiagCache = make(map[string][]Diagnostic)
	}
	cDiagCache[key] = diags
	nativeCacheMu.Unlock()
	return diags
}

// --- Real GNU Assembler (`as`) Diagnostics ---

var reGASDiag = regexp.MustCompile(`^(?:\{standard input\}|[^:\n]+):(\d+):\s*(Error|Warning):\s*(.+)$`)

// AnalyzeAsmNative runs real GNU `as -o /dev/null` on the buffer with content-hash caching.
func AnalyzeAsmNative(filePath, src string) []Diagnostic {
	asBin := ResolveNativeTool("as")
	if asBin == "" {
		return nil
	}
	key := contentHashKey("gasdiag", filePath, src)
	nativeCacheMu.RLock()
	if cached, ok := asmDiagCache[key]; ok {
		nativeCacheMu.RUnlock()
		return cached
	}
	nativeCacheMu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, asBin, "-o", os.DevNull, "--")
	cmd.Stdin = strings.NewReader(src)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run()

	var diags []Diagnostic
	for _, raw := range strings.Split(stderr.String(), "\n") {
		m := reGASDiag.FindStringSubmatch(strings.TrimSpace(raw))
		if len(m) != 4 {
			continue
		}
		ln, _ := strconv.Atoi(m[1])
		sev := SevWarning
		code := "AS-WARN"
		if m[2] == "Error" {
			sev = SevError
			code = "AS-ERR"
		}
		diags = append(diags, Diagnostic{
			Code:     code,
			Severity: sev,
			Message:  strings.TrimSpace(m[3]),
			FilePath: filePath,
			Line:     max(1, ln),
			Col:      1,
		})
	}

	nativeCacheMu.Lock()
	if len(asmDiagCache) > 512 {
		asmDiagCache = make(map[string][]Diagnostic)
	}
	asmDiagCache[key] = diags
	nativeCacheMu.Unlock()
	return diags
}

// DisassembleNativeFile compiles C or assembles ASM into a temp object and runs real `objdump -d` / `llvm-objdump -d`.
func DisassembleNativeFile(filePath, src string) ([]string, string) {
	objdumpBin := ResolveNativeTool("objdump")
	if objdumpBin == "" {
		return []string{"objdump/llvm-objdump not installed — " + platform.InstallHint()}, "objdump missing"
	}
	lang := DetectLang(filePath)
	tmpDir, err := os.MkdirTemp("", "charm-disasm-*")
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
		cmd := exec.CommandContext(ctx, ccBin, "-c", "-g", "-O1", "-I", filepath.Dir(filePath), srcPath, "-o", objPath)
		if out, cerr := cmd.CombinedOutput(); cerr != nil {
			return strings.Split(strings.TrimSpace(string(out)), "\n"), ccName + " compile failed"
		}
	case LangASM:
		asBin := ResolveNativeTool("as")
		if asBin == "" {
			return []string{"Assembler (as) not installed — " + platform.InstallHint()}, "as missing"
		}
		srcPath := filepath.Join(tmpDir, filepath.Base(filePath))
		_ = os.WriteFile(srcPath, []byte(src), 0644)
		cmd := exec.CommandContext(ctx, asBin, "-g", srcPath, "-o", objPath)
		if out, aerr := cmd.CombinedOutput(); aerr != nil {
			return strings.Split(strings.TrimSpace(string(out)), "\n"), "as assemble failed"
		}
	default:
		return []string{"Disassembly is supported for C (.c) and Assembly (.s/.asm) files."}, "Unsupported language"
	}

	args := []string{"-d", "-S", objPath}
	if lang == LangASM {
		args = []string{"-d", objPath}
	}
	cmd := exec.CommandContext(ctx, objdumpBin, args...)
	out, oerr := cmd.CombinedOutput()
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if oerr != nil {
		return lines, "objdump failed"
	}
	return lines, fmt.Sprintf("Disassembled %s (%s · %d lines)", filepath.Base(filePath), filepath.Base(objdumpBin), len(lines))
}
