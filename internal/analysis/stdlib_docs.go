package analysis

import (
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"charm-ide/internal/fs"
)

// StdlibDocIndex holds exported Go standard library symbols and package documentation
// parsed directly from the installed GOROOT/src tree and persisted in an on-disk gob cache.
type StdlibDocIndex struct {
	SchemaVersion int                 // bump when binary cache format changes
	GoVersion     string              // e.g. "go1.26.11" from GOROOT/VERSION
	GoRootSrc     string              // e.g. "/usr/lib/go/src"
	Fingerprint   string              // hash of VERSION + sentinel source dir stats
	ScannedAt     time.Time           // timestamp of the full source scan
	PackageDocs   map[string]string   // importPath -> package doc comment
	Packages      map[string][]Symbol // importPath -> exported symbols (funcs, types, consts, vars, methods)
	ByShortName   map[string][]string // short package name (e.g. "http") -> sorted import paths (e.g. ["net/http"])
}

// StdlibScanStats reports the outcome of loading or rescanning the real Go stdlib docs.
type StdlibScanStats struct {
	FromCache    bool
	GoVersion    string
	GoRootSrc    string
	CachePath    string
	PackageCount int
	SymbolCount  int
	Elapsed      time.Duration
	Err          error
}

const stdlibCacheSchemaVersion = 1

var (
	stdlibDocMu         sync.RWMutex
	stdlibDocCached     *StdlibDocIndex
	stdlibScanning      bool
	stdlibCacheOverride string // test hook; empty in production
)

// SetStdlibCachePathForTest overrides the on-disk gob cache location during unit tests.
func SetStdlibCachePathForTest(p string) {
	stdlibDocMu.Lock()
	stdlibCacheOverride = p
	stdlibDocCached = nil
	stdlibDocMu.Unlock()
}

// ResetStdlibDocMemory clears the in-memory stdlib doc index without deleting the disk cache.
func ResetStdlibDocMemory() {
	stdlibDocMu.Lock()
	stdlibDocCached = nil
	stdlibDocMu.Unlock()
}

// StdlibCachePath returns the persistent on-disk cache path for parsed Go stdlib docs.
func StdlibCachePath() string {
	stdlibDocMu.RLock()
	override := stdlibCacheOverride
	stdlibDocMu.RUnlock()
	if override != "" {
		return override
	}
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" {
		return filepath.Join(xdg, "charm-ide", "stdlib-docs.gob")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "charm-ide", "stdlib-docs.gob")
	}
	return filepath.Join(os.TempDir(), "charm-ide-stdlib-docs.gob")
}

// ReadGoVersion reads the installed Go toolchain version from <GOROOT>/VERSION.
func ReadGoVersion(fsys fs.FileSystem, goRootSrc string) string {
	if goRootSrc == "" {
		return ""
	}
	goRoot := path.Dir(strings.TrimRight(goRootSrc, "/"))
	verFile := path.Join(goRoot, "VERSION")
	if data, err := os.ReadFile(verFile); err == nil {
		line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
		if line != "" {
			return line
		}
	}
	if fsys != nil {
		if raw, err := fsys.ReadFile(verFile); err == nil {
			line := strings.TrimSpace(strings.SplitN(raw, "\n", 2)[0])
			if line != "" {
				return line
			}
		}
	}
	return ""
}

// StdlibSourceFingerprint computes a fast, deterministic fingerprint of the installed GOROOT/src.
// Any Go toolchain upgrade or stdlib source modification changes the fingerprint and triggers auto-rescan.
func StdlibSourceFingerprint(fsys fs.FileSystem) (goRootSrc, goVersion, fp string) {
	goRootSrc = GoRootSrcDir(fsys)
	if goRootSrc == "" {
		return "", "", ""
	}
	info, err := os.Stat(goRootSrc)
	if err != nil || !info.IsDir() {
		return goRootSrc, "", ""
	}

	goVersion = ReadGoVersion(fsys, goRootSrc)
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "schema=%d\nroot=%s\nver=%s\n", stdlibCacheSchemaVersion, goRootSrc, goVersion)

	goRoot := path.Dir(strings.TrimRight(goRootSrc, "/"))
	if vi, err := os.Stat(path.Join(goRoot, "VERSION")); err == nil {
		_, _ = fmt.Fprintf(h, "VERSION:%d:%d\n", vi.Size(), vi.ModTime().UnixNano())
	}
	if gi, err := os.Stat(path.Join(goRootSrc, "go.mod")); err == nil {
		_, _ = fmt.Fprintf(h, "go.mod:%d:%d\n", gi.Size(), gi.ModTime().UnixNano())
	}

	// Include directory mtime + top-level entry count of src/ and key stdlib subdirs
	// so even in-place edits or partial package updates invalidate the cache automatically.
	sentinels := []string{
		"", "builtin", "fmt", "os", "io", "strings", "sync", "time", "net/http", "encoding/json", "runtime",
	}
	for _, rel := range sentinels {
		dir := goRootSrc
		if rel != "" {
			dir = path.Join(goRootSrc, rel)
		}
		di, statErr := os.Stat(dir)
		if statErr != nil {
			continue
		}
		entries, _ := os.ReadDir(dir)
		var maxFileMtime int64
		var totalSize int64
		fileCount := 0
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			fileCount++
			if fi, err := e.Info(); err == nil {
				totalSize += fi.Size()
				if mt := fi.ModTime().UnixNano(); mt > maxFileMtime {
					maxFileMtime = mt
				}
			}
		}
		_, _ = fmt.Fprintf(h, "dir:%s:%d:%d:%d:%d\n", rel, di.ModTime().UnixNano(), fileCount, totalSize, maxFileMtime)
	}

	return goRootSrc, goVersion, hex.EncodeToString(h.Sum(nil))[:24]
}

// GetStdlibDocIndex returns the currently loaded in-memory stdlib doc index (may be nil before load/scan).
func GetStdlibDocIndex() *StdlibDocIndex {
	stdlibDocMu.RLock()
	defer stdlibDocMu.RUnlock()
	return stdlibDocCached
}

// WarmStdlibDocs loads the persisted gob cache immediately if valid for the current GOROOT/src.
// If the cache is missing or stale (first run after Go install or Go version upgrade), it launches
// one background scan so the TUI opens instantaneously while on-demand single-package parsing serves hover queries.
func WarmStdlibDocs(fsys fs.FileSystem) *StdlibDocIndex {
	goRootSrc, _, fp := StdlibSourceFingerprint(fsys)
	if fp == "" {
		return nil
	}

	stdlibDocMu.RLock()
	cur := stdlibDocCached
	scanning := stdlibScanning
	stdlibDocMu.RUnlock()

	if cur != nil && cur.Fingerprint == fp {
		return cur
	}

	// Try fast disk cache load (~20-60ms) synchronously so full docs are ready immediately.
	cachePath := StdlibCachePath()
	if loaded, err := readStdlibGobCache(cachePath); err == nil &&
		loaded.SchemaVersion == stdlibCacheSchemaVersion &&
		loaded.Fingerprint == fp &&
		loaded.GoRootSrc == goRootSrc {
		stdlibDocMu.Lock()
		stdlibDocCached = loaded
		stdlibDocMu.Unlock()
		return loaded
	}

	// Cache missing or Go stdlib changed: scan once in background and persist to disk.
	if !scanning {
		stdlibDocMu.Lock()
		if !stdlibScanning {
			stdlibScanning = true
			go func() {
				defer func() {
					stdlibDocMu.Lock()
					stdlibScanning = false
					stdlibDocMu.Unlock()
				}()
				_, _ = LoadStdlibDocs(fsys, true)
			}()
		}
		stdlibDocMu.Unlock()
	}
	return nil
}

// LoadStdlibDocs returns a fresh StdlibDocIndex from memory, disk cache, or a full real GOROOT/src scan.
// Pass forceRescan=true to bypass caches and rescan all Go stdlib sources immediately.
func LoadStdlibDocs(fsys fs.FileSystem, forceRescan bool) (*StdlibDocIndex, StdlibScanStats) {
	return LoadStdlibDocsWithProgress(fsys, forceRescan, nil)
}

// LoadStdlibDocsWithProgress is identical to LoadStdlibDocs and invokes onProgress as real GOROOT/src packages are parsed.
func LoadStdlibDocsWithProgress(fsys fs.FileSystem, forceRescan bool, onProgress DocProgressFunc) (*StdlibDocIndex, StdlibScanStats) {
	start := time.Now()
	cachePath := StdlibCachePath()
	goRootSrc, goVersion, fp := StdlibSourceFingerprint(fsys)
	if fp == "" {
		return nil, StdlibScanStats{
			GoRootSrc: goRootSrc,
			CachePath: cachePath,
			Elapsed:   time.Since(start),
			Err:       fmt.Errorf("Go stdlib sources not found at %s (run install-suite)", goRootSrc),
		}
	}

	if !forceRescan {
		stdlibDocMu.RLock()
		cur := stdlibDocCached
		stdlibDocMu.RUnlock()
		if cur != nil && cur.Fingerprint == fp {
			return cur, StdlibScanStats{
				FromCache:    true,
				GoVersion:    cur.GoVersion,
				GoRootSrc:    cur.GoRootSrc,
				CachePath:    cachePath,
				PackageCount: len(cur.Packages),
				SymbolCount:  cur.SymbolCount(),
				Elapsed:      time.Since(start),
			}
		}

		if loaded, err := readStdlibGobCache(cachePath); err == nil &&
			loaded.SchemaVersion == stdlibCacheSchemaVersion &&
			loaded.Fingerprint == fp &&
			loaded.GoRootSrc == goRootSrc {
			stdlibDocMu.Lock()
			stdlibDocCached = loaded
			stdlibDocMu.Unlock()
			return loaded, StdlibScanStats{
				FromCache:    true,
				GoVersion:    loaded.GoVersion,
				GoRootSrc:    loaded.GoRootSrc,
				CachePath:    cachePath,
				PackageCount: len(loaded.Packages),
				SymbolCount:  loaded.SymbolCount(),
				Elapsed:      time.Since(start),
			}
		}
	}

	scanned, err := scanGoRootStdlib(goRootSrc, goVersion, fp, onProgress)
	if err != nil {
		return nil, StdlibScanStats{
			GoVersion: goVersion,
			GoRootSrc: goRootSrc,
			CachePath: cachePath,
			Elapsed:   time.Since(start),
			Err:       err,
		}
	}

	// Persist atomically so next startup loads in milliseconds with zero re-parsing.
	_ = writeStdlibGobCache(cachePath, scanned)

	stdlibDocMu.Lock()
	stdlibDocCached = scanned
	stdlibDocMu.Unlock()

	// Also refresh per-dir package cache so Goto-Def/Hover stay in sync after a Go upgrade.
	ClearPackageCache()

	return scanned, StdlibScanStats{
		FromCache:    false,
		GoVersion:    scanned.GoVersion,
		GoRootSrc:    scanned.GoRootSrc,
		CachePath:    cachePath,
		PackageCount: len(scanned.Packages),
		SymbolCount:  scanned.SymbolCount(),
		Elapsed:      time.Since(start),
	}
}

// RescanStdlibDocs forces a fresh parse of the installed GOROOT/src and overwrites the persistent cache.
func RescanStdlibDocs(fsys fs.FileSystem) (*StdlibDocIndex, StdlibScanStats) {
	return LoadStdlibDocsWithProgress(fsys, true, nil)
}

// RescanStdlibDocsWithProgress forces a fresh parse of GOROOT/src while emitting real per-package progress updates.
func RescanStdlibDocsWithProgress(fsys fs.FileSystem, onProgress DocProgressFunc) (*StdlibDocIndex, StdlibScanStats) {
	return LoadStdlibDocsWithProgress(fsys, true, onProgress)
}

// SymbolCount returns the total number of indexed stdlib symbols.
func (idx *StdlibDocIndex) SymbolCount() int {
	if idx == nil {
		return 0
	}
	n := 0
	for _, list := range idx.Packages {
		n += len(list)
	}
	return n
}

// LookupPackage returns exported symbols for a stdlib import path or short package name.
func (idx *StdlibDocIndex) LookupPackage(pkg string) (importPath string, syms []Symbol, pkgDoc string) {
	if idx == nil || pkg == "" {
		return "", nil, ""
	}
	if list, ok := idx.Packages[pkg]; ok {
		return pkg, list, idx.PackageDocs[pkg]
	}
	if alias, ok := commonStdlibImportAliases[pkg]; ok {
		if list, ok2 := idx.Packages[alias]; ok2 {
			return alias, list, idx.PackageDocs[alias]
		}
	}
	if cands := idx.ByShortName[pkg]; len(cands) > 0 {
		best := cands[0]
		return best, idx.Packages[best], idx.PackageDocs[best]
	}
	return "", nil, ""
}

// LookupSymbol finds a qualified (`pkg.Sym`) or unqualified (`Sym`, including `builtin`) stdlib symbol.
func (idx *StdlibDocIndex) LookupSymbol(word string) *Symbol {
	if idx == nil || word == "" {
		return nil
	}
	if strings.Contains(word, ".") {
		parts := strings.SplitN(word, ".", 2)
		pkgName, symName := parts[0], parts[1]
		if _, list, _ := idx.LookupPackage(pkgName); len(list) > 0 {
			if hit := findSymbolInList(list, symName); hit != nil {
				return hit
			}
		}
		return nil
	}

	// Check Go builtin universe symbols (`len`, `make`, `append`, `any`, `error`, etc.) parsed from GOROOT/src/builtin/builtin.go
	if builtins, ok := idx.Packages["builtin"]; ok {
		if hit := findSymbolInList(builtins, word); hit != nil {
			return hit
		}
	}

	// Check bare package name (`fmt`, `strings`, `http`, etc.)
	if impPath, list, pkgDoc := idx.LookupPackage(word); impPath != "" {
		verLabel := idx.GoVersion
		if verLabel == "" {
			verLabel = "Go"
		}
		doc := pkgDoc
		if doc == "" {
			doc = fmt.Sprintf("Standard library package %q (%d exported symbols).", impPath, len(list))
		}
		fp := ""
		if len(list) > 0 {
			fp = list[0].FilePath
		}
		return &Symbol{
			Name:      impPath,
			Kind:      SymPackage,
			Package:   path.Base(impPath),
			Signature: fmt.Sprintf("package %s (%s stdlib: %s)", path.Base(impPath), verLabel, impPath),
			Doc:       doc,
			FilePath:  fp,
			Line:      1,
			Col:       1,
			Stdlib:    true,
		}
	}

	return nil
}

// lookupStdlibOnDemand parses a single package from GOROOT/src when the full background scan hasn't finished yet.
func lookupStdlibOnDemand(fsys fs.FileSystem, pkgOrWord string) *Symbol {
	if fsys == nil || pkgOrWord == "" {
		return nil
	}
	stdRoot := GoRootSrcDir(fsys)
	if !fsys.IsDir(stdRoot) {
		return nil
	}

	if strings.Contains(pkgOrWord, ".") {
		parts := strings.SplitN(pkgOrWord, ".", 2)
		impPath := resolveImportPath(parts[0], nil, fsys)
		if impPath == "" {
			return nil
		}
		syms := IndexPackageDir(fsys, path.Join(stdRoot, impPath))
		if hit := findSymbolInList(syms, parts[1]); hit != nil {
			return hit
		}
		return nil
	}

	// Check GOROOT/src/builtin for builtin functions/types (`len`, `make`, `append`, `error`, `any`, ...)
	if bSyms := IndexPackageDir(fsys, path.Join(stdRoot, "builtin")); len(bSyms) > 0 {
		if hit := findSymbolInList(bSyms, pkgOrWord); hit != nil {
			return hit
		}
	}

	// Check bare stdlib package name
	if impPath := resolveImportPath(pkgOrWord, nil, fsys); impPath != "" {
		dir := path.Join(stdRoot, impPath)
		if syms, pkgDoc := parseStdlibPackageDir(dir, impPath); len(syms) > 0 || pkgDoc != "" {
			ver := ReadGoVersion(fsys, stdRoot)
			if ver == "" {
				ver = "Go"
			}
			if pkgDoc == "" {
				pkgDoc = fmt.Sprintf("Standard library package %q (%d exported symbols).", impPath, len(syms))
			}
			fp, _ := PrimaryPackageFile(fsys, impPath)
			return &Symbol{
				Name:      impPath,
				Kind:      SymPackage,
				Package:   path.Base(impPath),
				Signature: fmt.Sprintf("package %s (%s stdlib: %s)", path.Base(impPath), ver, impPath),
				Doc:       pkgDoc,
				FilePath:  fp,
				Line:      1,
				Col:       1,
				Stdlib:    true,
			}
		}
	}
	return nil
}

// skipNonLinuxStdlibFile filters out Go stdlib files exclusively targeting non-Linux OSes
// so scanning is faster and avoids Windows/Darwin/Plan9 duplicate declarations on Linux.
func skipNonLinuxStdlibFile(name string) bool {
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return true
	}
	base := strings.TrimSuffix(name, ".go")
	parts := strings.Split(base, "_")
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts[1:] {
		switch p {
		case "windows", "darwin", "plan9", "js", "wasip1",
			"freebsd", "openbsd", "netbsd", "dragonfly",
			"solaris", "illumos", "aix", "ios", "android", "hurd":
			return true
		}
	}
	return false
}

func scanGoRootStdlib(goRootSrc, goVersion, fp string, onProgress DocProgressFunc) (*StdlibDocIndex, error) {
	idx := &StdlibDocIndex{
		SchemaVersion: stdlibCacheSchemaVersion,
		GoVersion:     goVersion,
		GoRootSrc:     goRootSrc,
		Fingerprint:   fp,
		ScannedAt:     time.Now().UTC(),
		PackageDocs:   make(map[string]string),
		Packages:      make(map[string][]Symbol),
		ByShortName:   make(map[string][]string),
	}

	type pkgDir struct {
		abs string
		rel string
	}
	var dirs []pkgDir
	err := filepath.WalkDir(goRootSrc, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(goRootSrc, p)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		base := d.Name()
		if base == "internal" || base == "vendor" || base == "testdata" || base == "cmd" || strings.HasPrefix(base, ".") {
			return filepath.SkipDir
		}
		dirs = append(dirs, pkgDir{abs: p, rel: rel})
		return nil
	})
	if err != nil {
		return nil, err
	}

	total := len(dirs)
	symCount := 0
	if onProgress != nil {
		onProgress(DocScanProgress{
			Stage: "go", Label: "Go stdlib", Current: 0, Total: total, Item: "scanning packages...",
		})
	}
	for i, pd := range dirs {
		syms, pkgDoc := parseStdlibPackageDir(pd.abs, pd.rel)
		if len(syms) > 0 || pkgDoc != "" {
			idx.Packages[pd.rel] = syms
			symCount += len(syms)
			if pkgDoc != "" {
				idx.PackageDocs[pd.rel] = pkgDoc
			}
			short := path.Base(pd.rel)
			idx.ByShortName[short] = append(idx.ByShortName[short], pd.rel)
		}
		if onProgress != nil {
			onProgress(DocScanProgress{
				Stage:        "go",
				Label:        "Go stdlib",
				Current:      i + 1,
				Total:        total,
				Item:         pd.rel,
				SymbolsSoFar: symCount,
				Done:         i+1 == total,
			})
		}
	}

	// Prefer shortest import path first when resolving short package names (e.g. "fmt" before "x/fmt").
	for short, list := range idx.ByShortName {
		sort.Slice(list, func(i, j int) bool {
			if len(list[i]) != len(list[j]) {
				return len(list[i]) < len(list[j])
			}
			return list[i] < list[j]
		})
		idx.ByShortName[short] = list
	}
	return idx, nil
}

// parseStdlibPackageDir parses exported declarations and package doc comments from a single real GOROOT/src package directory.
func parseStdlibPackageDir(dir, importPath string) ([]Symbol, string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, ""
	}
	isBuiltin := importPath == "builtin"
	var syms []Symbol
	seen := make(map[string]bool)
	pkgDoc := ""

	for _, e := range entries {
		if e.IsDir() || skipNonLinuxStdlibFile(e.Name()) {
			continue
		}
		fp := filepath.Join(dir, e.Name())
		srcBytes, readErr := os.ReadFile(fp)
		if readErr != nil {
			continue
		}
		fset := token.NewFileSet()
		file, _ := parser.ParseFile(fset, fp, srcBytes, parser.ParseComments|parser.SkipObjectResolution)
		if file == nil || file.Name == nil {
			continue
		}
		if file.Name.Name == "main" || strings.HasSuffix(file.Name.Name, "_test") {
			continue
		}

		// Prefer doc.go package comment, otherwise first non-empty file.Doc comment.
		if file.Doc != nil {
			if txt := cleanGoDocComment(file.Doc.Text(), 420); txt != "" {
				if e.Name() == "doc.go" || pkgDoc == "" {
					pkgDoc = txt
				}
			}
		}

		pkgName := file.Name.Name
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name == nil {
					continue
				}
				name := d.Name.Name
				if !isBuiltin && !isExportedIdent(name) {
					continue
				}
				recvType := ""
				kind := SymFunc
				if d.Recv != nil && len(d.Recv.List) > 0 {
					recvType = exprToString(fset, d.Recv.List[0].Type)
					baseRecv := strings.TrimPrefix(recvType, "*")
					if idx := strings.Index(baseRecv, "["); idx >= 0 {
						baseRecv = baseRecv[:idx]
					}
					if !isBuiltin && !isExportedIdent(baseRecv) {
						continue
					}
					kind = SymMethod
				}
				key := recvType + "." + name
				if seen[key] {
					continue
				}
				seen[key] = true
				pos := fset.Position(d.Pos())
				doc := cleanGoDocComment(d.Doc.Text(), 420)
				if doc == "" {
					doc = fmt.Sprintf("%s %s in package %s.", kind, name, importPath)
				}
				syms = append(syms, Symbol{
					Name:      name,
					Kind:      kind,
					Package:   pkgName,
					Receiver:  recvType,
					Signature: formatFuncSignature(fset, d),
					Doc:       doc,
					FilePath:  filepath.ToSlash(fp),
					Line:      pos.Line,
					Col:       pos.Column,
					Stdlib:    true,
				})

			case *ast.GenDecl:
				groupDoc := cleanGoDocComment(d.Doc.Text(), 420)
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						name := s.Name.Name
						if !isBuiltin && !isExportedIdent(name) {
							continue
						}
						key := "type." + name
						if seen[key] {
							continue
						}
						seen[key] = true
						pos := fset.Position(s.Pos())
						kind := SymType
						sig := "type " + name + " " + exprToString(fset, s.Type)
						if st, ok := s.Type.(*ast.StructType); ok {
							kind = SymStruct
							sig = fmt.Sprintf("type %s struct { %d fields }", name, countFields(st.Fields))
						} else if iface, ok := s.Type.(*ast.InterfaceType); ok {
							kind = SymInterface
							sig = fmt.Sprintf("type %s interface { %d methods }", name, countFields(iface.Methods))
						}
						doc := cleanGoDocComment(s.Doc.Text(), 420)
						if doc == "" {
							doc = groupDoc
						}
						if doc == "" {
							doc = fmt.Sprintf("%s %s in package %s.", kind, name, importPath)
						}
						syms = append(syms, Symbol{
							Name:      name,
							Kind:      kind,
							Package:   pkgName,
							Signature: sig,
							Doc:       doc,
							FilePath:  filepath.ToSlash(fp),
							Line:      pos.Line,
							Col:       pos.Column,
							Stdlib:    true,
						})

					case *ast.ValueSpec:
						kind := SymVar
						if d.Tok == token.CONST {
							kind = SymConst
						}
						typStr := ""
						if s.Type != nil {
							typStr = " " + exprToString(fset, s.Type)
						}
						doc := cleanGoDocComment(s.Doc.Text(), 420)
						if doc == "" {
							doc = groupDoc
						}
						for _, nm := range s.Names {
							name := nm.Name
							if name == "_" || (!isBuiltin && !isExportedIdent(name)) {
								continue
							}
							key := "val." + name
							if seen[key] {
								continue
							}
							seen[key] = true
							pos := fset.Position(nm.Pos())
							dText := doc
							if dText == "" {
								dText = fmt.Sprintf("%s %s in package %s.", kind, name, importPath)
							}
							syms = append(syms, Symbol{
								Name:      name,
								Kind:      kind,
								Package:   pkgName,
								Signature: fmt.Sprintf("%s %s%s", kind, name, typStr),
								Doc:       dText,
								FilePath:  filepath.ToSlash(fp),
								Line:      pos.Line,
								Col:       pos.Column,
								Stdlib:    true,
							})
						}
					}
				}
			}
		}
	}

	sort.Slice(syms, func(i, j int) bool {
		if syms[i].Name != syms[j].Name {
			return syms[i].Name < syms[j].Name
		}
		return syms[i].Receiver < syms[j].Receiver
	})
	return syms, pkgDoc
}

func isExportedIdent(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		return unicode.IsUpper(r)
	}
	return false
}

func cleanGoDocComment(raw string, maxChars int) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Collapse paragraphs cleanly to keep hover concise & readable while preserving full sentences.
	lines := strings.Split(raw, "\n")
	var paras []string
	var cur []string
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			if len(cur) > 0 {
				paras = append(paras, strings.Join(cur, " "))
				cur = nil
			}
			continue
		}
		cur = append(cur, t)
	}
	if len(cur) > 0 {
		paras = append(paras, strings.Join(cur, " "))
	}
	joined := strings.Join(paras, "\n")
	if maxChars > 0 && len(joined) > maxChars {
		cut := joined[:maxChars]
		if sp := strings.LastIndexAny(cut, " \n"); sp > maxChars/2 {
			cut = cut[:sp]
		}
		joined = strings.TrimSpace(cut) + "…"
	}
	return joined
}

func readStdlibGobCache(cachePath string) (*StdlibDocIndex, error) {
	f, err := os.Open(cachePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var idx StdlibDocIndex
	if err := gob.NewDecoder(f).Decode(&idx); err != nil {
		return nil, err
	}
	return &idx, nil
}

func writeStdlibGobCache(cachePath string, idx *StdlibDocIndex) error {
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		return err
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d", cachePath, time.Now().UnixNano())
	f, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	encErr := gob.NewEncoder(f).Encode(idx)
	closeErr := f.Close()
	if encErr != nil {
		_ = os.Remove(tmpPath)
		return encErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return closeErr
	}
	return os.Rename(tmpPath, cachePath)
}
