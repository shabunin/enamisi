package analysis

import (
	"bufio"
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm-ide/internal/platform"
)

// NativeDocEntry stores one real symbol extracted from Python stdlib (`inspect`) or C `/usr/include`.
type NativeDocEntry struct {
	Name      string `json:"name"`
	Module    string `json:"module"` // e.g. "builtins", "os", "stdio.h", "asm-generic/unistd.h"
	Kind      string `json:"kind"`   // "func", "class", "const", "macro", "type", "module"
	Signature string `json:"signature"`
	Doc       string `json:"doc"`
	FilePath  string `json:"file_path"`
	Line      int    `json:"line"`
}

// NativeDocIndex is a persistent gob-cached symbol & documentation index for Python stdlib or C system headers.
type NativeDocIndex struct {
	Version    string                      `json:"version"`
	ScannedAt  time.Time                   `json:"scanned_at"`
	Modules    map[string][]NativeDocEntry `json:"modules"`
	ByName     map[string]NativeDocEntry   `json:"by_name"`
	ModuleDocs map[string]string           `json:"module_docs"`
	ModuleFile map[string]string           `json:"module_file"`
	TotalCount int                         `json:"total_count"`
}

var (
	nativeDocsMu   sync.RWMutex
	pyDocsGlobal   *NativeDocIndex
	cHeadersGlobal *NativeDocIndex
)

func nativeCachePath(filename string) string {
	dir := ""
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" {
		dir = filepath.Join(xdg, "charm-ide")
	} else if home, err := os.UserHomeDir(); err == nil && home != "" {
		dir = filepath.Join(home, ".cache", "charm-ide")
	} else {
		dir = filepath.Join(os.TempDir(), "charm-ide-cache")
	}
	return filepath.Join(dir, filename)
}

func loadNativeDocCache(cacheFile, expectedVer string) *NativeDocIndex {
	f, err := os.Open(cacheFile)
	if err != nil {
		return nil
	}
	defer f.Close()
	var idx NativeDocIndex
	if err := gob.NewDecoder(f).Decode(&idx); err != nil {
		return nil
	}
	if expectedVer != "" && idx.Version != expectedVer {
		return nil
	}
	if len(idx.ByName) == 0 {
		return nil
	}
	return &idx
}

func saveNativeDocCache(cacheFile string, idx *NativeDocIndex) {
	if idx == nil || len(idx.ByName) == 0 {
		return
	}
	_ = os.MkdirAll(filepath.Dir(cacheFile), 0755)
	tmp := cacheFile + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return
	}
	if err := gob.NewEncoder(f).Encode(idx); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	_ = f.Close()
	_ = os.Rename(tmp, cacheFile)
}

// --- Real Python Stdlib & Builtins Doc Index (`python3` + `inspect`) ---

const pyStdlibDocScanScript = `
import builtins, importlib, inspect, json, sys

MODULES = [
    "os", "sys", "math", "json", "re", "pathlib", "collections", "itertools",
    "functools", "time", "datetime", "subprocess", "unittest", "typing",
    "dataclasses", "hashlib", "io", "threading", "asyncio", "socket",
    "csv", "sqlite3", "struct", "random", "statistics", "platform",
]

def short_doc(obj):
    raw = inspect.getdoc(obj) or ""
    if not raw:
        return ""
    lines = [l.strip() for l in raw.splitlines() if l.strip()]
    return " ".join(lines[:3])[:260]

def safe_sig(name, obj):
    try:
        return f"{name}{inspect.signature(obj)}"
    except Exception:
        return f"{name}(...)"

def safe_loc(obj):
    try:
        fp = inspect.getsourcefile(obj) or ""
        _, ln = inspect.getsourcelines(obj)
        return fp, ln
    except Exception:
        return "", 0

out = {
    "version": sys.version.split()[0],
    "modules": {},
    "module_docs": {},
    "module_file": {},
}

# 1. Builtins
total_steps = len(MODULES) + 1
sym_count = 0
b_entries = []
for name in sorted(dir(builtins)):
    if name.startswith("_"):
        continue
    obj = getattr(builtins, name, None)
    if obj is None:
        continue
    kind = "class" if inspect.isclass(obj) else ("func" if callable(obj) else "const")
    sig = f"class {name}" if kind == "class" else (safe_sig(name, obj) if kind == "func" else f"{name}: {type(obj).__name__}")
    b_entries.append({
        "name": name, "module": "builtins", "kind": kind,
        "signature": sig, "doc": short_doc(obj), "file_path": "", "line": 0,
    })
out["modules"]["builtins"] = b_entries
out["module_docs"]["builtins"] = "Python built-in functions, exceptions, and constants."
sym_count += len(b_entries)
sys.stderr.write(f"PROGRESS:1:{total_steps}:builtins:{sym_count}\n")
sys.stderr.flush()

# 2. Core stdlib modules
for step_idx, mod_name in enumerate(MODULES, start=2):
    try:
        mod = importlib.import_module(mod_name)
    except Exception:
        sys.stderr.write(f"PROGRESS:{step_idx}:{total_steps}:{mod_name}:{sym_count}\n")
        sys.stderr.flush()
        continue
    out["module_docs"][mod_name] = short_doc(mod) or f"Python standard library module '{mod_name}'."
    try:
        out["module_file"][mod_name] = inspect.getsourcefile(mod) or getattr(mod, "__file__", "") or ""
    except Exception:
        out["module_file"][mod_name] = ""
    entries = []
    exported = getattr(mod, "__all__", None)
    names = list(exported) if isinstance(exported, (list, tuple)) else [n for n in dir(mod) if not n.startswith("_")]
    for name in sorted(set(names))[:90]:
        if name.startswith("_"):
            continue
        obj = getattr(mod, name, None)
        if obj is None:
            continue
        kind = "class" if inspect.isclass(obj) else ("func" if callable(obj) else "const")
        sig = f"class {mod_name}.{name}" if kind == "class" else (safe_sig(f"{mod_name}.{name}", obj) if kind == "func" else f"{mod_name}.{name}: {type(obj).__name__}")
        fp, ln = safe_loc(obj)
        entries.append({
            "name": name, "module": mod_name, "kind": kind,
            "signature": sig, "doc": short_doc(obj), "file_path": fp, "line": ln,
        })
    out["modules"][mod_name] = entries
    sym_count += len(entries)
    sys.stderr.write(f"PROGRESS:{step_idx}:{total_steps}:{mod_name}:{sym_count}\n")
    sys.stderr.flush()

print(json.dumps(out))
`

func pythonVersionString() string {
	pyBin := ResolveNativeTool("python3")
	if pyBin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, pyBin, "-I", "-c", "import sys; print(sys.version.split()[0])").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// GetPythonDocIndex returns the cached live Python stdlib/builtins doc index, scanning once if needed.
func GetPythonDocIndex(forceRescan bool) *NativeDocIndex {
	return GetPythonDocIndexWithProgress(forceRescan, nil)
}

// GetPythonDocIndexWithProgress scans Python stdlib docs while streaming real per-module progress updates.
func GetPythonDocIndexWithProgress(forceRescan bool, onProgress DocProgressFunc) *NativeDocIndex {
	nativeDocsMu.RLock()
	if !forceRescan && pyDocsGlobal != nil {
		nativeDocsMu.RUnlock()
		return pyDocsGlobal
	}
	nativeDocsMu.RUnlock()

	pyBin := ResolveNativeTool("python3")
	if pyBin == "" {
		return nil
	}
	ver := pythonVersionString()
	cacheFile := nativeCachePath("python-docs.gob")
	if !forceRescan {
		if loaded := loadNativeDocCache(cacheFile, ver); loaded != nil {
			nativeDocsMu.Lock()
			pyDocsGlobal = loaded
			nativeDocsMu.Unlock()
			return loaded
		}
	}

	if onProgress != nil {
		onProgress(DocScanProgress{
			Stage: "python", Label: "Python 3 stdlib", Current: 0, Total: 27, Item: "inspecting builtins...",
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, pyBin, "-I", "-c", pyStdlibDocScanScript)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	stderrPipe, pipeErr := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return nil
	}
	if pipeErr == nil && stderrPipe != nil {
		sc := bufio.NewScanner(stderrPipe)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "PROGRESS:") && onProgress != nil {
				parts := strings.Split(line, ":")
				if len(parts) == 5 {
					cur, _ := strconv.Atoi(parts[1])
					tot, _ := strconv.Atoi(parts[2])
					syms, _ := strconv.Atoi(parts[4])
					onProgress(DocScanProgress{
						Stage:        "python",
						Label:        "Python 3 stdlib",
						Current:      cur,
						Total:        tot,
						Item:         parts[3],
						SymbolsSoFar: syms,
						Done:         tot > 0 && cur >= tot,
					})
				}
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		return nil
	}
	var raw struct {
		Version    string                      `json:"version"`
		Modules    map[string][]NativeDocEntry `json:"modules"`
		ModuleDocs map[string]string           `json:"module_docs"`
		ModuleFile map[string]string           `json:"module_file"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		return nil
	}

	idx := &NativeDocIndex{
		Version:    raw.Version,
		ScannedAt:  time.Now(),
		Modules:    raw.Modules,
		ByName:     make(map[string]NativeDocEntry),
		ModuleDocs: raw.ModuleDocs,
		ModuleFile: raw.ModuleFile,
	}
	for mod, list := range raw.Modules {
		for _, e := range list {
			idx.TotalCount++
			if mod == "builtins" {
				idx.ByName[e.Name] = e
			}
			idx.ByName[mod+"."+e.Name] = e
			if _, exists := idx.ByName[e.Name]; !exists {
				idx.ByName[e.Name] = e
			}
		}
	}
	saveNativeDocCache(cacheFile, idx)
	nativeDocsMu.Lock()
	pyDocsGlobal = idx
	nativeDocsMu.Unlock()
	if onProgress != nil {
		onProgress(DocScanProgress{
			Stage: "python", Label: "Python 3 stdlib", Current: len(idx.Modules), Total: len(idx.Modules),
			Item: "cached", SymbolsSoFar: idx.TotalCount, Done: true,
		})
	}
	return idx
}

// --- Real C `/usr/include` Header Scanner (`musl-dev` / Linux headers) ---

var (
	reCHdrProto  = regexp.MustCompile(`^\s*(?:extern\s+)?([A-Za-z_][A-Za-z0-9_*\s]*?)\s+\*?([A-Za-z_][A-Za-z0-9_]*)\s*\(([^;{}]*)\)\s*(?:__attribute__\([^)]*\)\s*)*;`)
	reCHdrDefine = regexp.MustCompile(`^\s*#\s*define\s+([A-Za-z_][A-Za-z0-9_]*)(?:\(([^)]*)\))?(?:\s+(.+))?$`)
	reCHdrType   = regexp.MustCompile(`^\s*typedef\s+.+\s+([A-Za-z_][A-Za-z0-9_]*)\s*;`)
)

var standardCHeaders = []string{
	"stdio.h", "stdlib.h", "string.h", "stdint.h", "stdbool.h",
	"math.h", "unistd.h", "fcntl.h", "errno.h", "time.h",
	"ctype.h", "signal.h", "assert.h", "limits.h", "pthread.h",
	"sys/stat.h", "sys/types.h", "asm-generic/unistd.h",
}

func findSystemCHeader(hdr string) string {
	for _, dir := range platform.SystemCIncludeDirs() {
		full := filepath.Join(dir, hdr)
		if info, err := os.Stat(full); err == nil && !info.IsDir() {
			return full
		}
	}
	return ""
}

func cIncludeFingerprint() string {
	stdioPath := findSystemCHeader("stdio.h")
	if stdioPath == "" {
		return ""
	}
	info, err := os.Stat(stdioPath)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("c-inc:%s:%d:%d", filepath.Dir(stdioPath), info.Size(), info.ModTime().Unix())
}

// GetCHeaderIndex returns the cached real system C header & syscall index across Linux, macOS (Xcode SDK), FreeBSD, and Windows.
func GetCHeaderIndex(forceRescan bool) *NativeDocIndex {
	return GetCHeaderIndexWithProgress(forceRescan, nil)
}

// GetCHeaderIndexWithProgress scans real system C headers while emitting per-header progress updates.
func GetCHeaderIndexWithProgress(forceRescan bool, onProgress DocProgressFunc) *NativeDocIndex {
	nativeDocsMu.RLock()
	if !forceRescan && cHeadersGlobal != nil {
		nativeDocsMu.RUnlock()
		return cHeadersGlobal
	}
	nativeDocsMu.RUnlock()

	fp := cIncludeFingerprint()
	if fp == "" {
		return nil
	}
	cacheFile := nativeCachePath("c-headers.gob")
	if !forceRescan {
		if loaded := loadNativeDocCache(cacheFile, fp); loaded != nil {
			nativeDocsMu.Lock()
			cHeadersGlobal = loaded
			nativeDocsMu.Unlock()
			return loaded
		}
	}

	idx := &NativeDocIndex{
		Version:    fp,
		ScannedAt:  time.Now(),
		Modules:    make(map[string][]NativeDocEntry),
		ByName:     make(map[string]NativeDocEntry),
		ModuleDocs: make(map[string]string),
		ModuleFile: make(map[string]string),
	}

	totalHeaders := len(standardCHeaders)
	if onProgress != nil {
		onProgress(DocScanProgress{
			Stage: "c", Label: "C system headers", Current: 0, Total: totalHeaders, Item: "scanning headers...",
		})
	}
	for hi, hdr := range standardCHeaders {
		full := findSystemCHeader(hdr)
		if full == "" {
			if onProgress != nil {
				onProgress(DocScanProgress{
					Stage: "c", Label: "C system headers", Current: hi + 1, Total: totalHeaders,
					Item: hdr, SymbolsSoFar: idx.TotalCount, Done: hi+1 == totalHeaders,
				})
			}
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		idx.ModuleFile[hdr] = full
		idx.ModuleDocs[hdr] = fmt.Sprintf("System C header <%s> (%s)", hdr, full)
		lines := strings.Split(string(data), "\n")
		seenInHdr := make(map[string]bool)
		var entries []NativeDocEntry
		for i, line := range lines {
			ln := i + 1
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
				continue
			}
			if m := reCHdrDefine.FindStringSubmatch(line); len(m) == 4 {
				name := m[1]
				if strings.HasPrefix(name, "_") && !strings.HasPrefix(name, "__NR_") {
					continue
				}
				if seenInHdr[name] {
					continue
				}
				seenInHdr[name] = true
				val := strings.TrimSpace(m[3])
				if len(val) > 80 {
					val = val[:80] + "..."
				}
				sig := "#define " + name
				if m[2] != "" {
					sig += "(" + m[2] + ")"
				}
				if val != "" {
					sig += " " + val
				}
				doc := fmt.Sprintf("Macro defined in <%s>:%d", hdr, ln)
				if strings.HasPrefix(name, "__NR_") {
					doc = fmt.Sprintf("Linux kernel syscall number %s = %s (from <%s>:%d)", name, val, hdr, ln)
				}
				e := NativeDocEntry{
					Name: name, Module: hdr, Kind: "macro",
					Signature: sig, Doc: doc, FilePath: full, Line: ln,
				}
				entries = append(entries, e)
				idx.TotalCount++
				if _, exists := idx.ByName[name]; !exists {
					idx.ByName[name] = e
				}
				continue
			}
			if m := reCHdrProto.FindStringSubmatch(line); len(m) == 4 {
				name := m[2]
				if strings.HasPrefix(name, "_") || cNonFuncKeywords[name] || seenInHdr[name] {
					continue
				}
				retType := strings.Join(strings.Fields(m[1]), " ")
				if strings.Contains(retType, "#") || strings.Contains(retType, "typedef") || len(retType) > 40 {
					continue
				}
				seenInHdr[name] = true
				params := strings.Join(strings.Fields(m[3]), " ")
				if len(params) > 90 {
					params = params[:90] + "..."
				}
				sig := fmt.Sprintf("%s %s(%s)", retType, name, params)
				doc := fmt.Sprintf("Declared in <%s>:%d (%s).", hdr, ln, full)
				e := NativeDocEntry{
					Name: name, Module: hdr, Kind: "func",
					Signature: sig, Doc: doc, FilePath: full, Line: ln,
				}
				entries = append(entries, e)
				idx.TotalCount++
				idx.ByName[name] = e
				continue
			}
			if m := reCHdrType.FindStringSubmatch(line); len(m) == 2 {
				name := m[1]
				if strings.HasPrefix(name, "_") || seenInHdr[name] {
					continue
				}
				seenInHdr[name] = true
				sig := trimmed
				if len(sig) > 100 {
					sig = sig[:100] + "..."
				}
				e := NativeDocEntry{
					Name: name, Module: hdr, Kind: "type",
					Signature: sig, Doc: fmt.Sprintf("Type defined in <%s>:%d.", hdr, ln),
					FilePath: full, Line: ln,
				}
				entries = append(entries, e)
				idx.TotalCount++
				if _, exists := idx.ByName[name]; !exists {
					idx.ByName[name] = e
				}
			}
		}
		idx.Modules[hdr] = entries
		if onProgress != nil {
			onProgress(DocScanProgress{
				Stage:        "c",
				Label:        "C system headers",
				Current:      hi + 1,
				Total:        totalHeaders,
				Item:         hdr,
				SymbolsSoFar: idx.TotalCount,
				Done:         hi+1 == totalHeaders,
			})
		}
	}

	saveNativeDocCache(cacheFile, idx)
	nativeDocsMu.Lock()
	cHeadersGlobal = idx
	nativeDocsMu.Unlock()
	return idx
}

// RescanAllNativeDocs forces a fresh scan of Python stdlib + C `/usr/include` docs.
func RescanAllNativeDocs() (pyCount, cCount int) {
	return RescanAllNativeDocsWithProgress(nil)
}

// RescanAllNativeDocsWithProgress rescans Python stdlib + C headers while reporting live progress.
func RescanAllNativeDocsWithProgress(onProgress DocProgressFunc) (pyCount, cCount int) {
	ResetNativeToolCache()
	if py := GetPythonDocIndexWithProgress(true, onProgress); py != nil {
		pyCount = py.TotalCount
	}
	if ch := GetCHeaderIndexWithProgress(true, onProgress); ch != nil {
		cCount = ch.TotalCount
	}
	return pyCount, cCount
}

// --- Lookup helpers hooked into ResolveDefinition, ResolveHover, and CompleteWithFS ---

var reCIncludeLine = regexp.MustCompile(`#\s*include\s*[<"]([^>"]+)[>"]`)

// ResolveNativeDefinition resolves C `#include <header>` / `/usr/include` symbols and Python stdlib imports/symbols.
func ResolveNativeDefinition(curFilePath, curSrc string, line, col int) *Symbol {
	lang := DetectLang(curFilePath)
	lines := strings.Split(curSrc, "\n")
	if line < 0 || line >= len(lines) {
		return nil
	}
	ln := lines[line]

	switch lang {
	case LangC:
		// 1. Cursor on `#include <stdio.h>` or `#include "foo.h"` -> jump directly to header file!
		if m := reCIncludeLine.FindStringSubmatch(ln); len(m) == 2 {
			hdr := m[1]
			candidates := []string{filepath.Join(filepath.Dir(curFilePath), hdr)}
			for _, incDir := range ProjectCIncludeDirsForFile(curFilePath) {
				candidates = append(candidates, filepath.Join(incDir, hdr))
			}
			for _, incDir := range platform.SystemCIncludeDirs() {
				candidates = append(candidates, filepath.Join(incDir, hdr))
			}
			for i, cand := range candidates {
				if info, err := os.Stat(cand); err == nil && !info.IsDir() {
					return &Symbol{
						Name:      hdr,
						Kind:      SymPackage,
						Package:   "c-header",
						Signature: fmt.Sprintf("#include <%s>", hdr),
						Doc:       fmt.Sprintf("Header file at %s", cand),
						FilePath:  cand,
						Line:      1,
						Col:       1,
						Stdlib:    i > 0,
					}
				}
			}
		}
		// 2. Look up symbol in CMake/Make project library headers first, then system `/usr/include` headers
		tok, _, _ := identAt(ln, col)
		if tok != "" {
			for _, hdrIdx := range []*NativeDocIndex{GetProjectHeaderIndexForFile(curFilePath), GetCHeaderIndex(false)} {
				if hdrIdx == nil {
					continue
				}
				if e, ok := hdrIdx.ByName[tok]; ok && e.FilePath != "" {
					kind := SymFunc
					if e.Kind == "macro" {
						kind = SymMacro
					} else if e.Kind == "type" {
						kind = SymType
					}
					return &Symbol{
						Name:      e.Name,
						Kind:      kind,
						Package:   e.Module,
						Signature: e.Signature,
						Doc:       e.Doc,
						FilePath:  e.FilePath,
						Line:      max(1, e.Line),
						Col:       1,
						Stdlib:    true,
					}
				}
			}
		}

	case LangPython:
		tok, start, _ := identAt(ln, col)
		if tok == "" {
			return nil
		}
		py := GetPythonDocIndex(false)
		if py == nil {
			return nil
		}
		// Qualified `mod.attr`
		if start > 0 && ln[start-1] == '.' {
			modName, _, _ := identAt(ln, start-2)
			if modName != "" {
				if e, ok := py.ByName[modName+"."+tok]; ok {
					return pyDocEntryToSymbol(e)
				}
			}
		}
		// Module name itself (e.g. `import json` or `json.dumps`)
		if fp, ok := py.ModuleFile[tok]; ok && fp != "" {
			return &Symbol{
				Name:      tok,
				Kind:      SymPackage,
				Package:   tok,
				Signature: fmt.Sprintf("module %s (Python %s stdlib)", tok, py.Version),
				Doc:       py.ModuleDocs[tok],
				FilePath:  fp,
				Line:      1,
				Col:       1,
				Stdlib:    true,
			}
		}
		if e, ok := py.ByName[tok]; ok {
			return pyDocEntryToSymbol(e)
		}
	}
	return nil
}

func pyDocEntryToSymbol(e NativeDocEntry) *Symbol {
	kind := SymFunc
	switch e.Kind {
	case "class":
		kind = SymClass
	case "const":
		kind = SymConst
	}
	return &Symbol{
		Name:      e.Name,
		Kind:      kind,
		Package:   e.Module,
		Signature: e.Signature,
		Doc:       e.Doc,
		FilePath:  e.FilePath,
		Line:      max(1, e.Line),
		Col:       1,
		Stdlib:    true,
	}
}

// ResolveNativeHover returns live Python/C/AArch64-ASM documentation at (line, col).
func ResolveNativeHover(curFilePath, curSrc string, line, col int) *Symbol {
	lang := DetectLang(curFilePath)
	if lang == LangGo || lang == LangOther {
		return nil
	}
	if sym := ResolveNativeDefinition(curFilePath, curSrc, line, col); sym != nil {
		return sym
	}
	lines := strings.Split(curSrc, "\n")
	if line < 0 || line >= len(lines) {
		return nil
	}
	word := WordAt(curSrc, line, col)
	if word == "" {
		return nil
	}
	// Check real AArch64 / x86-64 ISA / directives / syscall docs
	if lang == LangASM {
		preferX86 := IsX86AsmSource(curSrc)
		if sig, doc, ok := LookupAsmDocForArch(word, preferX86); ok {
			pkg := "aarch64/asm"
			if preferX86 || strings.HasPrefix(sig, "x86-64") {
				pkg = "x86-64/asm"
			}
			return &Symbol{
				Name:      word,
				Kind:      SymFunc,
				Package:   pkg,
				Signature: sig,
				Doc:       doc,
				Stdlib:    true,
			}
		}
	}
	return nil
}

// CompleteNative returns real dot-member and stdlib/header/ISA completions for Python, C, and ASM.
func CompleteNative(filePath, src string, line, col int, idx *ProjectIndex) []CompletionItem {
	lang := DetectLang(filePath)
	lines := strings.Split(src, "\n")
	if line < 0 || line >= len(lines) {
		return nil
	}
	curLine := lines[line]
	c := col
	if c > len(curLine) {
		c = len(curLine)
	}
	before := curLine[:c]

	// 1. Python dot-member completion from real live `python3` stdlib cache (e.g. `os.`, `json.`, `math.`)
	if lang == LangPython {
		if dotIdx := strings.LastIndex(before, "."); dotIdx > 0 {
			memberPrefix := before[dotIdx+1:]
			if isIdentPrefix(memberPrefix) {
				modName := extractTrailingIdent(before[:dotIdx])
				if py := GetPythonDocIndex(false); py != nil && modName != "" {
					if entries := py.Modules[modName]; len(entries) > 0 {
						var items []CompletionItem
						for _, e := range entries {
							if memberPrefix == "" || strings.HasPrefix(strings.ToLower(e.Name), strings.ToLower(memberPrefix)) {
								ins := e.Name
								kind := SymFunc
								if e.Kind == "func" {
									ins += "()"
								} else if e.Kind == "class" {
									kind = SymClass
								} else if e.Kind == "const" {
									kind = SymConst
								}
								items = append(items, CompletionItem{
									Label:      e.Name,
									Kind:       kind,
									Detail:     e.Signature,
									Doc:        e.Doc,
									InsertText: ins,
									Score:      scoreMatch(e.Name, memberPrefix) + 40,
								})
							}
						}
						if len(items) > 0 {
							sortCompletions(items)
							if len(items) > 14 {
								items = items[:14]
							}
							return items
						}
					}
				}
			}
		}
	}

	// 2. C struct/union member completion (`ptr->` or `st.`) across current file, workspace index, and included headers
	if lang == LangC {
		if items := completeCStructMembers(filePath, src, before, idx); len(items) > 0 {
			return items
		}
	}

	prefix := extractTrailingIdent(before)
	var items []CompletionItem
	seen := make(map[string]bool)
	add := func(it CompletionItem) {
		if seen[it.Label] {
			return
		}
		if prefix != "" && !strings.HasPrefix(strings.ToLower(it.Label), strings.ToLower(prefix)) {
			return
		}
		seen[it.Label] = true
		items = append(items, it)
	}

	// Workspace symbols for same language
	if idx != nil {
		for _, sym := range idx.Symbols {
			if DetectLang(sym.FilePath) != lang || sym.Kind == SymField {
				continue
			}
			ins := sym.Name
			if sym.Kind == SymFunc || sym.Kind == SymMethod {
				ins += "()"
			}
			add(CompletionItem{
				Label: sym.Name, Kind: sym.Kind, Detail: sym.Signature, Doc: sym.Doc,
				InsertText: ins, Score: scoreMatch(sym.Name, prefix) + 50,
			})
		}
	}

	switch lang {
	case LangPython:
		if py := GetPythonDocIndex(false); py != nil {
			for _, e := range py.Modules["builtins"] {
				ins := e.Name
				if e.Kind == "func" {
					ins += "()"
				}
				add(CompletionItem{
					Label: e.Name, Kind: SymFunc, Detail: e.Signature, Doc: e.Doc,
					InsertText: ins, Score: scoreMatch(e.Name, prefix) + 25,
				})
			}
			for modName, mdoc := range py.ModuleDocs {
				if modName == "builtins" {
					continue
				}
				add(CompletionItem{
					Label: modName, Kind: SymPackage, Detail: "Python stdlib module", Doc: mdoc,
					InsertText: modName, Score: scoreMatch(modName, prefix) + 20,
				})
			}
		}
	case LangC:
		if ph := GetProjectHeaderIndexForFile(filePath); ph != nil {
			for _, e := range ph.ByName {
				ins := e.Name
				kind := SymFunc
				if e.Kind == "func" {
					ins += "()"
				} else if e.Kind == "macro" {
					kind = SymMacro
				} else if e.Kind == "type" {
					kind = SymType
				}
				add(CompletionItem{
					Label: e.Name, Kind: kind, Detail: fmt.Sprintf("[%s] %s", e.Module, e.Signature), Doc: e.Doc,
					InsertText: ins, Score: scoreMatch(e.Name, prefix) + 35,
				})
			}
		}
		if ch := GetCHeaderIndex(false); ch != nil {
			for _, e := range ch.ByName {
				if strings.HasPrefix(e.Name, "__NR_") {
					continue
				}
				ins := e.Name
				kind := SymFunc
				if e.Kind == "func" {
					ins += "()"
				} else if e.Kind == "macro" {
					kind = SymMacro
				} else if e.Kind == "type" {
					kind = SymType
				}
				add(CompletionItem{
					Label: e.Name, Kind: kind, Detail: fmt.Sprintf("<%s> %s", e.Module, e.Signature), Doc: e.Doc,
					InsertText: ins, Score: scoreMatch(e.Name, prefix) + 25,
				})
			}
		}
	case LangASM:
		preferX86 := IsX86AsmSource(src)
		if preferX86 {
			for op, doc := range x8664OpcodeDocs {
				add(CompletionItem{
					Label: op, Kind: SymFunc, Detail: "x86-64 instruction", Doc: doc,
					InsertText: op + " ", Score: scoreMatch(op, prefix) + 25,
				})
			}
			for reg, doc := range x8664RegisterDocs {
				add(CompletionItem{
					Label: reg, Kind: SymRegister, Detail: "x86-64 register", Doc: doc,
					InsertText: reg, Score: scoreMatch(reg, prefix) + 20,
				})
			}
		} else {
			for op, doc := range aarch64OpcodeDocs {
				add(CompletionItem{
					Label: op, Kind: SymFunc, Detail: "AArch64 instruction", Doc: doc,
					InsertText: op + " ", Score: scoreMatch(op, prefix) + 25,
				})
			}
			for reg, doc := range aarch64RegisterDocs {
				add(CompletionItem{
					Label: reg, Kind: SymRegister, Detail: "AArch64 register", Doc: doc,
					InsertText: reg, Score: scoreMatch(reg, prefix) + 20,
				})
			}
		}
		for dir, doc := range asmDirectiveDocs {
			add(CompletionItem{
				Label: dir, Kind: SymMacro, Detail: "GAS directive", Doc: doc,
				InsertText: dir + " ", Score: scoreMatch(dir, prefix) + 22,
			})
		}
	}

	// Language syntax keywords (grammar tokens)
	switch lang {
	case LangC:
		for _, kw := range cKeywordsList {
			add(CompletionItem{Label: kw, Kind: SymType, Detail: "C keyword", InsertText: kw, Score: scoreMatch(kw, prefix) + 5})
		}
	case LangPython:
		for _, kw := range pyKeywordsList {
			add(CompletionItem{Label: kw, Kind: SymType, Detail: "Python keyword", InsertText: kw, Score: scoreMatch(kw, prefix) + 5})
		}
	}
	sortCompletions(items)
	if len(items) > 14 {
		items = items[:14]
	}
	return items
}

func sortCompletions(items []CompletionItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].Label < items[j].Label
	})
}

var reCIncludeQuoteOrAngle = regexp.MustCompile(`^\s*#\s*include\s*["<]([^">]+)[">]`)

func completeCStructMembers(filePath, src, before string, idx *ProjectIndex) []CompletionItem {
	var recvVar, memberPrefix string
	if arrowIdx := strings.LastIndex(before, "->"); arrowIdx > 0 {
		cand := before[arrowIdx+2:]
		if isIdentPrefix(cand) {
			recvVar = extractTrailingIdent(before[:arrowIdx])
			memberPrefix = cand
		}
	}
	if recvVar == "" {
		if dotIdx := strings.LastIndex(before, "."); dotIdx > 0 {
			// Ensure it is not part of `->` or a float literal
			cand := before[dotIdx+1:]
			if isIdentPrefix(cand) {
				recvVar = extractTrailingIdent(before[:dotIdx])
				memberPrefix = cand
			}
		}
	}
	if recvVar == "" {
		return nil
	}

	structType := inferCLocalStructType(src, recvVar)
	if structType == "" {
		return nil
	}
	fields := collectCStructFields(filePath, src, structType, idx)
	if len(fields) == 0 {
		return nil
	}
	var items []CompletionItem
	seen := make(map[string]bool)
	for _, f := range fields {
		if seen[f.Name] {
			continue
		}
		if memberPrefix == "" || strings.HasPrefix(strings.ToLower(f.Name), strings.ToLower(memberPrefix)) {
			seen[f.Name] = true
			items = append(items, CompletionItem{
				Label:      f.Name,
				Kind:       SymField,
				Detail:     fmt.Sprintf("[%s] %s", structType, f.Signature),
				Doc:        f.Doc,
				InsertText: f.Name,
				Score:      scoreMatch(f.Name, memberPrefix) + 120,
			})
		}
	}
	sortCompletions(items)
	if len(items) > 14 {
		items = items[:14]
	}
	return items
}

func inferCLocalStructType(src, varName string) string {
	if varName == "" {
		return ""
	}
	q := regexp.QuoteMeta(varName)
	// Match `struct TypeName *varName`, `const struct TypeName varName`, etc.
	reStructDecl := regexp.MustCompile(`\b(?:struct|union)\s+([A-Za-z_][A-Za-z0-9_]*)\s*\**\s*(?:const\s*)?\b` + q + `\b`)
	if m := reStructDecl.FindStringSubmatch(src); len(m) == 2 {
		return m[1]
	}
	// Match typedef struct declaration `TypeName *varName` or `const TypeName varName`
	reTypedefDecl := regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*(?:\*+\s*|\s+)\b` + q + `\b\s*(?:[=;,)\[])`)
	cDisallowedTypes := map[string]bool{
		"return": true, "sizeof": true, "case": true, "goto": true, "if": true, "while": true, "for": true,
		"int": true, "char": true, "void": true, "long": true, "short": true, "float": true, "double": true,
		"unsigned": true, "signed": true, "const": true, "static": true, "extern": true, "struct": true, "union": true,
	}
	for _, m := range reTypedefDecl.FindAllStringSubmatch(src, -1) {
		if len(m) == 2 && !cDisallowedTypes[m[1]] {
			return m[1]
		}
	}
	return ""
}

func collectCStructFields(filePath, src, structType string, idx *ProjectIndex) []Symbol {
	var out []Symbol
	seen := make(map[string]bool)
	addSyms := func(syms []Symbol) {
		for _, s := range syms {
			if s.Kind == SymField && s.Receiver == structType && !seen[s.Name] {
				seen[s.Name] = true
				out = append(out, s)
			}
		}
	}

	// 1. Current buffer symbols (live unsaved struct definitions)
	addSyms(extractCSymbols(filePath, src))

	// 2. Project index symbols
	if idx != nil {
		addSyms(idx.ByReceiver[structType])
	}

	// 3. Included headers in the current file (`#include "foo.h"` or `#include <foo.h>`)
	// resolved against current directory and project include dirs (`-I` from Makefile/CMake/compile_commands.json)
	var searchDirs []string
	seenDir := make(map[string]bool)
	pushDir := func(d string) {
		if d != "" && !seenDir[d] {
			seenDir[d] = true
			searchDirs = append(searchDirs, d)
		}
	}
	if dir := filepath.Dir(filePath); dir != "" && dir != "." {
		pushDir(dir)
		pushDir(filepath.Join(dir, "include"))
		pushDir(filepath.Dir(dir))
		pushDir(filepath.Join(filepath.Dir(dir), "include"))
	}
	if idx != nil && idx.ProjectRoot != "" {
		pushDir(idx.ProjectRoot)
		pushDir(filepath.Join(idx.ProjectRoot, "include"))
	}
	for _, inc := range ProjectCIncludeDirsForFile(filePath) {
		pushDir(inc)
	}

	var incNames []string
	for _, ln := range strings.Split(src, "\n") {
		if m := reCIncludeQuoteOrAngle.FindStringSubmatch(ln); len(m) == 2 {
			incNames = append(incNames, m[1])
		}
	}
	for _, incName := range incNames {
		for _, dir := range searchDirs {
			cand := filepath.Join(dir, incName)
			if data, err := os.ReadFile(cand); err == nil {
				addSyms(extractCSymbols(cand, string(data)))
				break
			}
		}
	}
	// If still empty, scan any `.h` files directly inside searchDirs
	if len(out) == 0 {
		for _, dir := range searchDirs {
			if isRawSystemIncludeRoot(dir) {
				continue
			}
			ents, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, ent := range ents {
				if !ent.IsDir() && isHeaderFile(ent.Name()) {
					cand := filepath.Join(dir, ent.Name())
					if data, err := os.ReadFile(cand); err == nil {
						addSyms(extractCSymbols(cand, string(data)))
					}
				}
			}
		}
	}
	return out
}

// --- Complete AArch64 ISA, Register, Directive & Linux Syscall Docs ---

// IsX86AsmSource detects whether an assembly source file targets x86-64 (or defaults to host GOARCH).
func IsX86AsmSource(src string) bool {
	low := strings.ToLower(src)
	if strings.Contains(low, "x29") || strings.Contains(low, "x30") || strings.Contains(low, "svc #0") || strings.Contains(low, "stp ") || strings.Contains(low, "adrp ") {
		return false
	}
	if strings.Contains(low, "%rax") || strings.Contains(low, "%rsp") || strings.Contains(low, "%rbp") ||
		strings.Contains(low, "pushq") || strings.Contains(low, "movq") || strings.Contains(low, "syscall") ||
		strings.Contains(low, ".intel_syntax") {
		return true
	}
	return runtime.GOARCH == "amd64" || runtime.GOARCH == "386"
}

// LookupAsmDoc returns real AArch64 or x86-64 instruction, register, GAS directive, or syscall documentation.
func LookupAsmDoc(word string) (string, string, bool) {
	return LookupAsmDocForArch(word, runtime.GOARCH == "amd64" || runtime.GOARCH == "386")
}

// LookupAsmDocForArch resolves ISA docs preferring x86-64 when preferX86 is true, otherwise AArch64.
func LookupAsmDocForArch(word string, preferX86 bool) (string, string, bool) {
	lower := strings.ToLower(strings.TrimPrefix(word, "%"))
	if preferX86 {
		if doc, ok := x8664RegisterDocs[lower]; ok {
			return fmt.Sprintf("x86-64 register %s", lower), doc, true
		}
		if doc, ok := x8664OpcodeDocs[lower]; ok {
			return fmt.Sprintf("x86-64 opcode %s", lower), doc, true
		}
	}
	if doc, ok := aarch64RegisterDocs[lower]; ok {
		return fmt.Sprintf("AArch64 register %s", lower), doc, true
	}
	if doc, ok := aarch64OpcodeDocs[lower]; ok {
		return fmt.Sprintf("AArch64 opcode %s", lower), doc, true
	}
	if !preferX86 {
		if doc, ok := x8664RegisterDocs[lower]; ok {
			return fmt.Sprintf("x86-64 register %s", lower), doc, true
		}
		if doc, ok := x8664OpcodeDocs[lower]; ok {
			return fmt.Sprintf("x86-64 opcode %s", lower), doc, true
		}
	}
	if doc, ok := asmDirectiveDocs[lower]; ok {
		return fmt.Sprintf("GAS directive %s", lower), doc, true
	}
	if doc, ok := asmDirectiveDocs["."+lower]; ok {
		return fmt.Sprintf("GAS directive .%s", lower), doc, true
	}
	if ch := GetCHeaderIndex(false); ch != nil {
		if e, ok := ch.ByName[word]; ok {
			return e.Signature, e.Doc, true
		}
	}
	return "", "", false
}

var aarch64RegisterDocs = map[string]string{
	"x0":   "AArch64 64-bit arg 0 & primary return value register (caller-saved).",
	"x1":   "AArch64 64-bit arg 1 / secondary return value register (caller-saved).",
	"x2":   "AArch64 64-bit arg 2 register (caller-saved).",
	"x3":   "AArch64 64-bit arg 3 register (caller-saved).",
	"x4":   "AArch64 64-bit arg 4 register (caller-saved).",
	"x5":   "AArch64 64-bit arg 5 register (caller-saved).",
	"x6":   "AArch64 64-bit arg 6 register (caller-saved).",
	"x7":   "AArch64 64-bit arg 7 register (caller-saved).",
	"x8":   "AArch64 Linux syscall number register (e.g. 64=write, 93=exit) & indirect result ptr.",
	"x9":   "AArch64 caller-saved temporary register.",
	"x10":  "AArch64 caller-saved temporary register.",
	"x11":  "AArch64 caller-saved temporary register.",
	"x12":  "AArch64 caller-saved temporary register.",
	"x13":  "AArch64 caller-saved temporary register.",
	"x14":  "AArch64 caller-saved temporary register.",
	"x15":  "AArch64 caller-saved temporary register.",
	"x16":  "AArch64 IP0 — intra-procedure-call scratch register.",
	"x17":  "AArch64 IP1 — intra-procedure-call scratch register.",
	"x18":  "AArch64 platform register.",
	"x19":  "AArch64 callee-saved general register (preserve across calls).",
	"x20":  "AArch64 callee-saved general register (preserve across calls).",
	"x21":  "AArch64 callee-saved general register (preserve across calls).",
	"x22":  "AArch64 callee-saved general register (preserve across calls).",
	"x23":  "AArch64 callee-saved general register (preserve across calls).",
	"x24":  "AArch64 callee-saved general register (preserve across calls).",
	"x25":  "AArch64 callee-saved general register (preserve across calls).",
	"x26":  "AArch64 callee-saved general register (preserve across calls).",
	"x27":  "AArch64 callee-saved general register (preserve across calls).",
	"x28":  "AArch64 callee-saved general register (preserve across calls).",
	"x29":  "AArch64 Frame Pointer (FP) — callee-saved.",
	"fp":   "AArch64 Frame Pointer (alias for x29).",
	"x30":  "AArch64 Link Register (LR) — stores return address set by `bl`.",
	"lr":   "AArch64 Link Register (alias for x30).",
	"sp":   "AArch64 64-bit Stack Pointer (must stay 16-byte aligned for memory accesses).",
	"xzr":  "AArch64 64-bit Zero Register — reads as 0, discards writes.",
	"wzr":  "AArch64 32-bit Zero Register — reads as 0, discards writes.",
	"w0":   "AArch64 32-bit lower half of x0 (writes zero-extend into x0).",
	"w1":   "AArch64 32-bit lower half of x1 (writes zero-extend into x1).",
	"w2":   "AArch64 32-bit lower half of x2 (writes zero-extend into x2).",
	"w3":   "AArch64 32-bit lower half of x3 (writes zero-extend into x3).",
	"w8":   "AArch64 32-bit lower half of x8 (syscall number).",
	"nzcv": "AArch64 condition flags: N(egative), Z(ero), C(arry), V(overflow).",
}

var aarch64OpcodeDocs = map[string]string{
	"mov":  "mov Xd, Xm/#imm — Move register or immediate into Xd.",
	"movz": "movz Xd, #imm16{, lsl #shift} — Move 16-bit immediate with zeroing of other bits.",
	"movk": "movk Xd, #imm16{, lsl #shift} — Move 16-bit immediate keeping other bits intact.",
	"ldr":  "ldr Xt, [Xn{, #simm}] — Load 64-bit register from memory address.",
	"ldrb": "ldrb Wt, [Xn{, #imm}] — Load unsigned byte from memory (zero-extended).",
	"ldp":  "ldp Xt1, Xt2, [Xn, #imm]! — Load pair of 64-bit registers (commonly epilogue stack pop).",
	"str":  "str Xt, [Xn{, #simm}] — Store 64-bit register to memory address.",
	"strb": "strb Wt, [Xn{, #imm}] — Store low byte of Wt to memory.",
	"stp":  "stp Xt1, Xt2, [Xn, #imm]! — Store pair of 64-bit registers (commonly prologue stack push).",
	"adr":  "adr Xd, label — Compute PC-relative address of label within ±1 MiB.",
	"adrp": "adrp Xd, label — Compute 4 KiB page-aligned PC-relative address within ±4 GiB.",
	"add":  "add Xd, Xn, Xm/#imm — Integer addition: Xd = Xn + operand.",
	"adds": "adds Xd, Xn, Xm/#imm — Integer addition updating NZCV flags.",
	"sub":  "sub Xd, Xn, Xm/#imm — Integer subtraction: Xd = Xn - operand.",
	"subs": "subs Xd, Xn, Xm/#imm — Integer subtraction updating NZCV flags.",
	"mul":  "mul Xd, Xn, Xm — Integer multiplication: Xd = Xn * Xm.",
	"madd": "madd Xd, Xn, Xm, Xa — Multiply-add: Xd = Xa + (Xn * Xm).",
	"udiv": "udiv Xd, Xn, Xm — Unsigned integer division: Xd = Xn / Xm.",
	"sdiv": "sdiv Xd, Xn, Xm — Signed integer division: Xd = Xn / Xm.",
	"and":  "and Xd, Xn, Xm/#imm — Bitwise AND.",
	"orr":  "orr Xd, Xn, Xm/#imm — Bitwise OR.",
	"eor":  "eor Xd, Xn, Xm/#imm — Bitwise Exclusive-OR (XOR).",
	"lsl":  "lsl Xd, Xn, #shift/Xm — Logical Shift Left.",
	"lsr":  "lsr Xd, Xn, #shift/Xm — Logical Shift Right (zero-fill).",
	"asr":  "asr Xd, Xn, #shift/Xm — Arithmetic Shift Right (sign-extending).",
	"cmp":  "cmp Xn, Xm/#imm — Compare (alias for `subs xzr, Xn, op`), updates NZCV flags.",
	"tst":  "tst Xn, Xm/#imm — Bitwise test (alias for `ands xzr, Xn, op`), updates NZCV flags.",
	"b":    "b label — Unconditional PC-relative branch.",
	"bl":   "bl label — Branch with Link (call subroutine; saves return PC into x30/lr).",
	"br":   "br Xn — Indirect branch to address in register Xn.",
	"blr":  "blr Xn — Indirect call to address in register Xn (saves return PC in x30/lr).",
	"ret":  "ret {Xn} — Return from subroutine (branches to x30/lr by default).",
	"cbz":  "cbz Xt, label — Compare and Branch if Zero (no flag update).",
	"cbnz": "cbnz Xt, label — Compare and Branch if Non-Zero (no flag update).",
	"b.eq": "b.eq label — Branch if Equal (Z == 1).",
	"b.ne": "b.ne label — Branch if Not Equal (Z == 0).",
	"b.lt": "b.lt label — Branch if Signed Less Than (N != V).",
	"b.le": "b.le label — Branch if Signed Less or Equal (Z == 1 || N != V).",
	"b.gt": "b.gt label — Branch if Signed Greater Than (Z == 0 && N == V).",
	"b.ge": "b.ge label — Branch if Signed Greater or Equal (N == V).",
	"svc":  "svc #0 — Supervisor Call: invoke Linux AArch64 kernel syscall (nr in x8, args x0..x5, result in x0).",
	"nop":  "nop — No operation (4-byte AArch64 instruction).",
}

var asmDirectiveDocs = map[string]string{
	".text":    "Switch assembler output to the executable `.text` code section.",
	".data":    "Switch assembler output to the initialized writable `.data` section.",
	".rodata":  "Switch assembler output to the read-only `.rodata` constant section.",
	".bss":     "Switch assembler output to the zero-initialized `.bss` data section.",
	".global":  "Export symbol so the linker (`ld`) can resolve it externally (e.g. `_start`, `main`).",
	".globl":   "Alias for `.global`: export symbol for external linkage.",
	".align":   "Align location counter to 2^N byte boundary (on AArch64, `.align 2` = 4-byte instruction align).",
	".balign":  "Align location counter to exact N-byte boundary.",
	".asciz":   "Emit NUL-terminated ASCII/UTF-8 string literal.",
	".ascii":   "Emit ASCII/UTF-8 string bytes without trailing NUL.",
	".quad":    "Emit one or more 64-bit (8-byte) integer values.",
	".word":    "Emit one or more 32-bit (4-byte) integer values.",
	".byte":    "Emit one or more 8-bit byte values.",
	".space":   "Reserve N bytes of zero-filled storage.",
	".equ":     "Define assemble-time symbolic constant: `.equ NAME, expr`.",
	".set":     "Define/redefine assemble-time symbolic constant: `.set NAME, expr`.",
	".section": "Select or define a custom ELF section (e.g. `.section .rodata`).",
	".type":    "Set ELF symbol type metadata (e.g. `.type foo, %function`).",
	".size":    "Set ELF symbol byte size metadata (e.g. `.size foo, .-foo`).",
}

var x8664RegisterDocs = map[string]string{
	"rax":    "x86-64 64-bit accumulator, primary return value, and Linux/SysV syscall number register.",
	"rbx":    "x86-64 64-bit base register (callee-saved in SysV & Windows x64 ABIs).",
	"rcx":    "x86-64 64-bit counter & 4th integer arg (SysV) / 1st arg (Win64).",
	"rdx":    "x86-64 64-bit data register & 3rd integer arg (SysV) / 2nd arg (Win64).",
	"rsi":    "x86-64 64-bit source index & 2nd integer arg (SysV ABI).",
	"rdi":    "x86-64 64-bit destination index & 1st integer arg (SysV ABI).",
	"rbp":    "x86-64 64-bit Frame / Base Pointer (callee-saved).",
	"rsp":    "x86-64 64-bit Stack Pointer (16-byte aligned before `call`).",
	"r8":     "x86-64 64-bit 5th integer arg (SysV) / 3rd arg (Win64).",
	"r9":     "x86-64 64-bit 6th integer arg (SysV) / 4th arg (Win64).",
	"r10":    "x86-64 64-bit caller-saved scratch (also 4th Linux syscall arg).",
	"r11":    "x86-64 64-bit caller-saved scratch (clobbered by `syscall`).",
	"r12":    "x86-64 64-bit callee-saved general register.",
	"r13":    "x86-64 64-bit callee-saved general register.",
	"r14":    "x86-64 64-bit callee-saved general register.",
	"r15":    "x86-64 64-bit callee-saved general register.",
	"rip":    "x86-64 64-bit Instruction Pointer (used for RIP-relative addressing).",
	"rflags": "x86-64 processor status flags (CF, PF, ZF, SF, OF).",
	"eax":    "x86-64 32-bit lower half of rax (writes zero-extend upper 32 bits).",
	"ebx":    "x86-64 32-bit lower half of rbx.",
	"ecx":    "x86-64 32-bit lower half of rcx.",
	"edx":    "x86-64 32-bit lower half of rdx.",
	"esi":    "x86-64 32-bit lower half of rsi.",
	"edi":    "x86-64 32-bit lower half of rdi.",
	"ebp":    "x86-64 32-bit lower half of rbp.",
	"esp":    "x86-64 32-bit lower half of rsp.",
	"xmm0":   "x86-64 128-bit SSE/AVX register (float/double arg 0 & return value).",
	"xmm1":   "x86-64 128-bit SSE/AVX register (float/double arg 1).",
}

var x8664OpcodeDocs = map[string]string{
	"movq":    "movq src, dst — Move 64-bit quadword between register/memory/immediate.",
	"movl":    "movl src, dst — Move 32-bit doubleword (zero-extends to 64-bit register).",
	"leaq":    "leaq addr, reg — Load Effective Address (computes address/arithmetic without memory read).",
	"pushq":   "pushq src — Decrement %rsp by 8 and store 64-bit value on stack.",
	"popq":    "popq dst — Load 64-bit value from (%rsp) and increment %rsp by 8.",
	"addq":    "addq src, dst — 64-bit integer addition (dst += src), updates RFLAGS.",
	"subq":    "subq src, dst — 64-bit integer subtraction (dst -= src), updates RFLAGS.",
	"imulq":   "imulq src, dst — Signed 64-bit integer multiplication.",
	"xorq":    "xorq src, dst — 64-bit bitwise XOR (`xorl %eax, %eax` zeroes %rax).",
	"andq":    "andq src, dst — 64-bit bitwise AND.",
	"orq":     "orq src, dst — 64-bit bitwise OR.",
	"shlq":    "shlq count, dst — Shift Left logical.",
	"shrq":    "shrq count, dst — Shift Right logical (zero-fill).",
	"sarq":    "sarq count, dst — Shift Right arithmetic (sign-preserving).",
	"cmpq":    "cmpq a, b — Compare 64-bit operands (computes b - a and updates RFLAGS).",
	"testq":   "testq a, b — Bitwise AND test without storing result; updates ZF/SF.",
	"jmp":     "jmp label — Unconditional jump.",
	"je":      "je label — Jump if Equal (ZF == 1).",
	"jne":     "jne label — Jump if Not Equal (ZF == 0).",
	"jl":      "jl label — Jump if Signed Less (SF != OF).",
	"jle":     "jle label — Jump if Signed Less or Equal (ZF == 1 || SF != OF).",
	"jg":      "jg label — Jump if Signed Greater (ZF == 0 && SF == OF).",
	"jge":     "jge label — Jump if Signed Greater or Equal (SF == OF).",
	"call":    "call target — Push return %rip onto stack and jump to subroutine.",
	"callq":   "callq target — 64-bit call: push return %rip and jump to target.",
	"retq":    "retq — Pop 64-bit return address from stack into %rip.",
	"leave":   "leave — Function epilogue: `movq %rbp, %rsp; popq %rbp`.",
	"syscall": "syscall — Invoke OS kernel system call (Linux x86-64: nr in %rax, args rdi/rsi/rdx/r10/r8/r9).",
}
