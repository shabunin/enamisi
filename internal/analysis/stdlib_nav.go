package analysis

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"unicode"

	"charm-ide/internal/fs"
	"charm-ide/internal/platform"
)

// GoRootSrcDir locates the real Go standard library source directory on disk across Linux, macOS, FreeBSD, and Windows.
func GoRootSrcDir(fsys fs.FileSystem) string {
	if gr := os.Getenv("GOROOT"); gr != "" {
		c := path.Join(gr, "src")
		if fsys != nil && fsys.IsDir(c) {
			return c
		}
	}
	if p := platform.GoRootSrcDir(); p != "" {
		if fsys == nil || fsys.IsDir(p) {
			return p
		}
	}
	for _, c := range []string{"/usr/lib/go/src", "/usr/local/go/src"} {
		if fsys != nil && fsys.IsDir(c) {
			return c
		}
	}
	return "/usr/lib/go/src"
}

var (
	pkgCacheMu sync.RWMutex
	pkgCache   = map[string][]Symbol{}
)

// commonStdlibImportAliases maps popular Go stdlib package identifiers whose import path has slashes.
var commonStdlibImportAliases = map[string]string{
	"atomic":   "sync/atomic",
	"http":     "net/http",
	"url":      "net/url",
	"json":     "encoding/json",
	"xml":      "encoding/xml",
	"base64":   "encoding/base64",
	"hex":      "encoding/hex",
	"binary":   "encoding/binary",
	"csv":      "encoding/csv",
	"filepath": "path/filepath",
	"rand":     "math/rand",
	"big":      "math/big",
	"bits":     "math/bits",
	"exec":     "os/exec",
	"signal":   "os/signal",
	"zip":      "archive/zip",
	"tar":      "archive/tar",
	"gzip":     "compress/gzip",
	"sha256":   "crypto/sha256",
	"tls":      "crypto/tls",
	"x509":     "crypto/x509",
	"elf":      "debug/elf",
	"ast":      "go/ast",
	"parser":   "go/parser",
	"token":    "go/token",
	"format":   "go/format",
	"printer":  "go/printer",
	"scanner":  "go/scanner",
	"template": "text/template",
	"sql":      "database/sql",
	"pprof":    "runtime/pprof",
	"debug":    "runtime/debug",
	"slog":     "log/slog",
	"iofs":     "io/fs",
}

// ClearPackageCache resets the cached stdlib/package AST index (useful in tests).
func ClearPackageCache() {
	pkgCacheMu.Lock()
	pkgCache = map[string][]Symbol{}
	pkgCacheMu.Unlock()
}

// IndexPackageDir parses all non-test .go files directly inside dir and caches the extracted symbols.
func IndexPackageDir(fsys fs.FileSystem, dir string) []Symbol {
	if fsys == nil || dir == "" || !fsys.IsDir(dir) {
		return nil
	}
	pkgCacheMu.RLock()
	if cached, ok := pkgCache[dir]; ok {
		pkgCacheMu.RUnlock()
		return cached
	}
	pkgCacheMu.RUnlock()

	entries, err := fsys.ReadDir(dir)
	if err != nil {
		return nil
	}
	stdRoot := GoRootSrcDir(fsys)
	isStdlib := strings.HasPrefix(dir, stdRoot+"/") || dir == stdRoot
	var syms []Symbol
	for _, e := range entries {
		if e.IsDir || !strings.HasSuffix(e.Name, ".go") || strings.HasSuffix(e.Name, "_test.go") {
			continue
		}
		src, readErr := fsys.ReadFile(e.Path)
		if readErr != nil {
			continue
		}
		fileSyms := ExtractFileSymbols(e.Path, src)
		if isStdlib {
			for i := range fileSyms {
				fileSyms[i].Stdlib = true
			}
		}
		syms = append(syms, fileSyms...)
	}

	pkgCacheMu.Lock()
	pkgCache[dir] = syms
	pkgCacheMu.Unlock()
	return syms
}

// PrimaryPackageFile chooses the best entry .go file for a Go stdlib package path (e.g. "fmt", "net/http").
func PrimaryPackageFile(fsys fs.FileSystem, pkgPath string) (string, bool) {
	if fsys == nil || pkgPath == "" {
		return "", false
	}
	pkgPath = strings.Trim(pkgPath, `/ "`)
	dir := path.Join(GoRootSrcDir(fsys), pkgPath)
	if !fsys.IsDir(dir) {
		return "", false
	}
	base := path.Base(pkgPath)
	preferred := []string{
		base + ".go",
		"doc.go",
		"print.go",
		"file.go",
	}
	for _, name := range preferred {
		cand := path.Join(dir, name)
		if fsys.Exists(cand) && !fsys.IsDir(cand) {
			return cand, true
		}
	}
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if !e.IsDir && strings.HasSuffix(e.Name, ".go") && !strings.HasSuffix(e.Name, "_test.go") {
			return e.Path, true
		}
	}
	return "", false
}

// ListStdlibPackages returns sorted Go standard library package import paths from real GOROOT/src.
func ListStdlibPackages(fsys fs.FileSystem) []string {
	stdRoot := GoRootSrcDir(fsys)
	if fsys == nil || !fsys.IsDir(stdRoot) {
		return nil
	}
	files, err := fsys.WalkFiles(stdRoot)
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	prefix := stdRoot + "/"
	for _, fp := range files {
		if !strings.HasSuffix(fp, ".go") || strings.HasSuffix(fp, "_test.go") {
			continue
		}
		if !strings.HasPrefix(fp, prefix) {
			continue
		}
		relDir := path.Dir(strings.TrimPrefix(fp, prefix))
		if relDir == "." || relDir == "" || strings.HasPrefix(relDir, "internal/") || relDir == "internal" {
			continue
		}
		seen[relDir] = true
	}
	out := make([]string, 0, len(seen))
	for pkg := range seen {
		out = append(out, pkg)
	}
	sort.Strings(out)
	return out
}

// parseFileImports uses go/parser (ImportsOnly) to map local package identifiers to full import paths.
func parseFileImports(src string) map[string]string {
	res := make(map[string]string)
	fset := token.NewFileSet()
	file, _ := parser.ParseFile(fset, "imports.go", src, parser.ImportsOnly)
	if file == nil {
		return res
	}
	for _, imp := range file.Imports {
		if imp.Path == nil {
			continue
		}
		impPath := strings.Trim(imp.Path.Value, `"`)
		if impPath == "" {
			continue
		}
		alias := path.Base(impPath)
		if imp.Name != nil && imp.Name.Name != "" && imp.Name.Name != "_" && imp.Name.Name != "." {
			alias = imp.Name.Name
		}
		res[alias] = impPath
	}
	return res
}

// ImportPathAt extracts a quoted Go import path if (line, col) rests on a string literal in an import statement.
func ImportPathAt(src string, line, col int) string {
	lines := strings.Split(src, "\n")
	if line < 0 || line >= len(lines) {
		return ""
	}
	ln := lines[line]
	if len(ln) == 0 {
		return ""
	}
	if col >= len(ln) {
		col = len(ln) - 1
	}
	if col < 0 {
		col = 0
	}
	// Check if cursor is inside "..." or on an import line containing "..."
	q1 := strings.LastIndex(ln[:col+1], `"`)
	q2 := -1
	if q1 >= 0 && q1+1 < len(ln) {
		if rel := strings.Index(ln[q1+1:], `"`); rel >= 0 {
			q2 = q1 + 1 + rel
		}
	}
	if q1 < 0 || q2 <= q1 || col > q2 {
		// Also handle cursor on `import "fmt"` when resting on `import`
		if strings.HasPrefix(strings.TrimSpace(ln), "import ") {
			a := strings.Index(ln, `"`)
			b := strings.LastIndex(ln, `"`)
			if a >= 0 && b > a {
				q1, q2 = a, b
			}
		}
	}
	if q1 < 0 || q2 <= q1 {
		return ""
	}
	cand := ln[q1+1 : q2]
	if cand == "" || strings.ContainsAny(cand, " \t%") {
		return ""
	}
	return cand
}

// identAt extracts the single identifier under (line, col) without dots, plus its [start, end) byte bounds.
func identAt(lineStr string, col int) (ident string, start, end int) {
	if len(lineStr) == 0 {
		return "", 0, 0
	}
	if col >= len(lineStr) {
		col = len(lineStr) - 1
	}
	if col < 0 {
		col = 0
	}
	isIdent := func(b byte) bool {
		return unicode.IsLetter(rune(b)) || unicode.IsDigit(rune(b)) || b == '_'
	}
	if !isIdent(lineStr[col]) && col > 0 && isIdent(lineStr[col-1]) {
		col--
	}
	if !isIdent(lineStr[col]) {
		return "", col, col
	}
	start = col
	for start > 0 && isIdent(lineStr[start-1]) {
		start--
	}
	end = col + 1
	for end < len(lineStr) && isIdent(lineStr[end]) {
		end++
	}
	return lineStr[start:end], start, end
}

func resolveImportPath(pkgIdent string, imports map[string]string, fsys fs.FileSystem) string {
	if imp, ok := imports[pkgIdent]; ok {
		return imp
	}
	if imp, ok := commonStdlibImportAliases[pkgIdent]; ok {
		return imp
	}
	if fsys != nil && fsys.IsDir(path.Join(GoRootSrcDir(fsys), pkgIdent)) {
		return pkgIdent
	}
	return ""
}

func findSymbolInList(syms []Symbol, name string) *Symbol {
	var fallback *Symbol
	for i := range syms {
		s := syms[i]
		if s.Name != name {
			continue
		}
		// Prefer top-level func/type/struct/interface/const/var declarations over struct fields/methods
		if s.Receiver == "" && s.Kind != SymField {
			cp := s
			return &cp
		}
		if fallback == nil {
			cp := s
			fallback = &cp
		}
	}
	return fallback
}

// ResolveDefinition resolves Go-to-Definition at (line, col) across both the active project AND
// the real Go 1.24.2 standard library mounted under /usr/local/go/src.
func ResolveDefinition(fsys fs.FileSystem, curFilePath, curSrc string, line, col int, idx *ProjectIndex) *Symbol {
	// 1. Check if cursor is on a Go import path string literal (e.g. "fmt", "net/http", "charm-ide/internal/tui")
	if DetectLang(curFilePath) == LangGo {
		if impPath := ImportPathAt(curSrc, line, col); impPath != "" {
			if fp, ok := PrimaryPackageFile(fsys, impPath); ok {
				return &Symbol{
					Name:      impPath,
					Kind:      SymPackage,
					Package:   path.Base(impPath),
					Signature: fmt.Sprintf("package %s (Go stdlib: %s)", path.Base(impPath), impPath),
					Doc:       fmt.Sprintf("Go standard library package %q at %s.", impPath, path.Dir(fp)),
					FilePath:  fp,
					Line:      1,
					Col:       1,
					Stdlib:    true,
				}
			}
			// Check internal project package import (e.g. "charm-ide/internal/tui")
			if idx != nil && idx.ProjectRoot != "" && fsys != nil {
				parts := strings.SplitN(impPath, "/", 2)
				if len(parts) == 2 {
					candDir := path.Join(idx.ProjectRoot, parts[1])
					if fsys.IsDir(candDir) {
						if entries, err := fsys.ReadDir(candDir); err == nil {
							for _, e := range entries {
								if !e.IsDir && strings.HasSuffix(e.Name, ".go") && !strings.HasSuffix(e.Name, "_test.go") {
									return &Symbol{
										Name:      impPath,
										Kind:      SymPackage,
										Package:   path.Base(impPath),
										Signature: "package " + path.Base(impPath),
										FilePath:  e.Path,
										Line:      1,
										Col:       1,
									}
								}
							}
						}
					}
				}
			}
		}
	}

	lines := strings.Split(curSrc, "\n")
	if line < 0 || line >= len(lines) {
		return nil
	}
	ln := lines[line]
	tok, start, end := identAt(ln, col)
	if tok == "" {
		word := WordAt(curSrc, line, col)
		return FindDefinition(word, idx)
	}

	isGo := DetectLang(curFilePath) == LangGo
	var imports map[string]string
	if isGo {
		imports = parseFileImports(curSrc)
	}

	// 2. Qualified selector right side: `pkg.Symbol` where cursor is on `Symbol` (preceded by '.')
	if isGo && start > 0 && ln[start-1] == '.' {
		pkgIdent, _, _ := identAt(ln, start-2)
		if pkgIdent != "" {
			if impPath := resolveImportPath(pkgIdent, imports, fsys); impPath != "" {
				stdDir := path.Join(GoRootSrcDir(fsys), impPath)
				if syms := IndexPackageDir(fsys, stdDir); len(syms) > 0 {
					if hit := findSymbolInList(syms, tok); hit != nil {
						return hit
					}
				}
			}
		}
	}

	// 3. Qualified selector left side: `pkg.Symbol` where cursor is on `pkg` (followed by '.')
	if isGo && end < len(ln) && ln[end] == '.' {
		if impPath := resolveImportPath(tok, imports, fsys); impPath != "" {
			if fp, ok := PrimaryPackageFile(fsys, impPath); ok {
				return &Symbol{
					Name:      impPath,
					Kind:      SymPackage,
					Package:   path.Base(impPath),
					Signature: fmt.Sprintf("package %s (Go stdlib: %s)", path.Base(impPath), impPath),
					Doc:       fmt.Sprintf("Go standard library package %q at %s.", impPath, path.Dir(fp)),
					FilePath:  fp,
					Line:      1,
					Col:       1,
					Stdlib:    true,
				}
			}
		}
	}

	// 4. Same-package lookup when navigating inside GOROOT/src/...
	if isGo && fsys != nil && curFilePath != "" {
		curDir := path.Dir(curFilePath)
		if strings.HasPrefix(curDir, GoRootSrcDir(fsys)) {
			if syms := IndexPackageDir(fsys, curDir); len(syms) > 0 {
				if hit := findSymbolInList(syms, tok); hit != nil {
					return hit
				}
			}
		}
	}

	// 5. Project workspace symbol index lookup
	if sym := FindDefinition(tok, idx); sym != nil {
		return sym
	}

	// 6. Same-directory fallback (for files outside ProjectRoot)
	if isGo && fsys != nil && curFilePath != "" {
		if syms := IndexPackageDir(fsys, path.Dir(curFilePath)); len(syms) > 0 {
			if hit := findSymbolInList(syms, tok); hit != nil {
				return hit
			}
		}
	}

	// 7. Standalone stdlib package name fallback (e.g. cursor on `fmt` or `strings`)
	if isGo && fsys != nil {
		if impPath := resolveImportPath(tok, imports, fsys); impPath != "" {
			if fp, ok := PrimaryPackageFile(fsys, impPath); ok {
				return &Symbol{
					Name:      impPath,
					Kind:      SymPackage,
					Package:   path.Base(impPath),
					Signature: fmt.Sprintf("package %s (Go stdlib: %s)", path.Base(impPath), impPath),
					Doc:       fmt.Sprintf("Go standard library package %q at %s.", impPath, path.Dir(fp)),
					FilePath:  fp,
					Line:      1,
					Col:       1,
					Stdlib:    true,
				}
			}
		}
	}

	if !isGo {
		if sym := ResolveNativeDefinition(curFilePath, curSrc, line, col); sym != nil {
			return sym
		}
	}

	return nil
}

// ResolveHover returns real AST documentation for the symbol at (line, col), using the cached
// GOROOT/src doc index or parsing the relevant stdlib source package directly on demand.
func ResolveHover(fsys fs.FileSystem, curFilePath, curSrc string, line, col int, idx *ProjectIndex) *Symbol {
	if def := ResolveDefinition(fsys, curFilePath, curSrc, line, col, idx); def != nil {
		// Enrich Go stdlib package hover with real package doc comment from GOROOT/src
		if def.Kind == SymPackage && def.Stdlib && def.Name != "" {
			if stdDocs := GetStdlibDocIndex(); stdDocs != nil {
				if pdoc := stdDocs.PackageDocs[def.Name]; pdoc != "" {
					cp := *def
					cp.Doc = pdoc
					return &cp
				}
			}
			if fsys != nil {
				dir := path.Join(GoRootSrcDir(fsys), def.Name)
				if _, pdoc := parseStdlibPackageDir(dir, def.Name); pdoc != "" {
					cp := *def
					cp.Doc = pdoc
					return &cp
				}
			}
		}
		return def
	}
	word := WordAt(curSrc, line, col)
	if DetectLang(curFilePath) == LangGo {
		if stdDocs := GetStdlibDocIndex(); stdDocs != nil {
			if sym := stdDocs.LookupSymbol(word); sym != nil {
				return sym
			}
		}
		if sym := lookupStdlibOnDemand(fsys, word); sym != nil {
			return sym
		}
	} else {
		if sym := ResolveNativeHover(curFilePath, curSrc, line, col); sym != nil {
			return sym
		}
	}
	return HoverSymbol(word, idx)
}

// CompleteWithFS extends Complete with live exported symbols from the installed Go stdlib (GOROOT/src)
// using the persistent StdlibDocIndex cache (or parsing the package dir on demand if not yet cached).
func CompleteWithFS(fsys fs.FileSystem, src string, line, col int, idx *ProjectIndex) []CompletionItem {
	lines := strings.Split(src, "\n")
	if fsys != nil && line >= 0 && line < len(lines) {
		curLine := lines[line]
		c := col
		if c > len(curLine) {
			c = len(curLine)
		}
		before := curLine[:c]
		dotIdx := strings.LastIndex(before, ".")
		if dotIdx > 0 {
			memberPrefix := before[dotIdx+1:]
			if isIdentPrefix(memberPrefix) {
				recvName := extractTrailingIdent(before[:dotIdx])
				if recvName != "" {
					imports := parseFileImports(src)
					if impPath := resolveImportPath(recvName, imports, fsys); impPath != "" {
						var stdSyms []Symbol
						if stdDocs := GetStdlibDocIndex(); stdDocs != nil {
							if _, cached, _ := stdDocs.LookupPackage(impPath); len(cached) > 0 {
								stdSyms = cached
							}
						}
						if len(stdSyms) == 0 {
							stdSyms = IndexPackageDir(fsys, path.Join(GoRootSrcDir(fsys), impPath))
						}
						if len(stdSyms) > 0 {
							var items []CompletionItem
							seen := make(map[string]bool)
							for _, sym := range stdSyms {
								if sym.Receiver != "" || sym.Kind == SymField || len(sym.Name) == 0 {
									continue
								}
								// Exported Go symbols only (uppercase first rune)
								if !unicode.IsUpper(rune(sym.Name[0])) || seen[sym.Name] {
									continue
								}
								if memberPrefix == "" || strings.HasPrefix(strings.ToLower(sym.Name), strings.ToLower(memberPrefix)) {
									seen[sym.Name] = true
									insert := sym.Name
									if sym.Kind == SymFunc {
										insert += "()"
									}
									items = append(items, CompletionItem{
										Label:      sym.Name,
										Kind:       sym.Kind,
										Detail:     sym.Signature,
										Doc:        sym.Doc,
										InsertText: insert,
										Score:      scoreMatch(sym.Name, memberPrefix) + 35,
									})
								}
							}
							if len(items) > 0 {
								sort.Slice(items, func(i, j int) bool {
									if items[i].Score != items[j].Score {
										return items[i].Score > items[j].Score
									}
									return items[i].Label < items[j].Label
								})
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
	}
	return Complete(src, line, col, idx)
}
