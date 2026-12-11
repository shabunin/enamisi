package analysis

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ProjectIncludeDiscovery summarizes real C/C++ library include directories discovered from
// CMakeLists.txt, Makefile, compile_commands.json, pkg-config, and project include folders.
type ProjectIncludeDiscovery struct {
	ProjectRoot string
	Dirs        []string
	Sources     []string // e.g. "CMakeLists.txt", "Makefile", "compile_commands.json", "pkg-config"
}

var (
	projectHeadersMu      sync.RWMutex
	projectHeadersByRoot  = make(map[string]*NativeDocIndex)
	projectIncludesByRoot = make(map[string][]string)
	reCMakeIncludeDirs    = regexp.MustCompile(`(?is)\b(?:target_include_directories|include_directories)\s*\(([^)]*)\)`)
	reCMakePkgCheck       = regexp.MustCompile(`(?is)\bpkg_check_modules\s*\(([^)]*)\)`)
	reCMakeFindPackage    = regexp.MustCompile(`(?is)\bfind_package\s*\(\s*([A-Za-z0-9_+-]+)`)
	reMakePkgConfig       = regexp.MustCompile(`pkg-config\s+[^)\x60;\n]*--cflags[^)\x60;\n]*`)
	reCHdrStructOrClass   = regexp.MustCompile(`^\s*(?:struct|enum|union|class)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:\{|:)`)
)

// DiscoverProjectCIncludeDirs parses real CMakeLists.txt, Makefile, compile_commands.json,
// pkg-config references, and workspace include directories for projectRoot.
func DiscoverProjectCIncludeDirs(projectRoot string) ProjectIncludeDiscovery {
	res := ProjectIncludeDiscovery{ProjectRoot: projectRoot}
	if projectRoot == "" {
		return res
	}
	absRoot, err := filepath.Abs(projectRoot)
	if err != nil {
		absRoot = projectRoot
	}
	res.ProjectRoot = absRoot

	seenDir := make(map[string]bool)
	seenSrc := make(map[string]bool)
	addSrc := func(src string) {
		if !seenSrc[src] {
			seenSrc[src] = true
			res.Sources = append(res.Sources, src)
		}
	}
	addDir := func(rawDir, baseDir, src string) {
		d := strings.TrimSpace(strings.Trim(rawDir, `"'`))
		if d == "" || strings.Contains(d, "$(") || strings.Contains(d, "${") {
			return
		}
		if !filepath.IsAbs(d) {
			if baseDir == "" {
				baseDir = absRoot
			}
			d = filepath.Join(baseDir, d)
		}
		d = filepath.Clean(d)
		if seenDir[d] {
			return
		}
		info, err := os.Stat(d)
		if err != nil || !info.IsDir() {
			return
		}
		seenDir[d] = true
		res.Dirs = append(res.Dirs, d)
		if src != "" {
			addSrc(src)
		}
	}

	// 1. compile_commands.json (CMake -DCMAKE_EXPORT_COMPILE_COMMANDS=ON / Bear / Ninja)
	ccPaths := []string{
		filepath.Join(absRoot, "compile_commands.json"),
		filepath.Join(absRoot, "build", "compile_commands.json"),
		filepath.Join(absRoot, "cmake-build-debug", "compile_commands.json"),
		filepath.Join(absRoot, "cmake-build-release", "compile_commands.json"),
		filepath.Join(absRoot, "out", "compile_commands.json"),
	}
	for _, ccPath := range ccPaths {
		data, err := os.ReadFile(ccPath)
		if err != nil {
			continue
		}
		var entries []struct {
			Directory string   `json:"directory"`
			Command   string   `json:"command"`
			Arguments []string `json:"arguments"`
		}
		if json.Unmarshal(data, &entries) != nil {
			continue
		}
		for _, e := range entries {
			base := e.Directory
			if base == "" {
				base = absRoot
			}
			args := e.Arguments
			if len(args) == 0 && e.Command != "" {
				args = splitShellArgs(e.Command)
			}
			for _, inc := range extractIncludeFlagsFromArgs(args) {
				addDir(inc, base, "compile_commands.json")
			}
		}
	}

	// 2. CMakeLists.txt (root + 1-level subdirectories)
	cmakeFiles := []string{filepath.Join(absRoot, "CMakeLists.txt")}
	if ents, err := os.ReadDir(absRoot); err == nil {
		for _, ent := range ents {
			if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") || ent.Name() == "build" {
				continue
			}
			cand := filepath.Join(absRoot, ent.Name(), "CMakeLists.txt")
			if _, err := os.Stat(cand); err == nil {
				cmakeFiles = append(cmakeFiles, cand)
			}
		}
	}
	var pkgConfigPkgs []string
	seenPkg := make(map[string]bool)
	addPkg := func(pkg string) {
		pkg = strings.TrimSpace(strings.Trim(pkg, `"'`))
		if pkg == "" || strings.HasPrefix(pkg, "-") || strings.ContainsAny(pkg, "$(){}") {
			return
		}
		// Strip version constraints like "openssl>=1.1"
		if idx := strings.IndexAny(pkg, "<>="); idx > 0 {
			pkg = pkg[:idx]
		}
		if pkg != "" && !seenPkg[pkg] {
			seenPkg[pkg] = true
			pkgConfigPkgs = append(pkgConfigPkgs, pkg)
		}
	}

	cmakeKeywords := map[string]bool{
		"SYSTEM": true, "BEFORE": true, "AFTER": true,
		"PUBLIC": true, "PRIVATE": true, "INTERFACE": true,
		"REQUIRED": true, "QUIET": true, "IMPORTED_TARGET": true,
		"NO_CMAKE_PATH": true, "NO_CMAKE_ENVIRONMENT_PATH": true,
	}
	for _, cmPath := range cmakeFiles {
		data, err := os.ReadFile(cmPath)
		if err != nil {
			continue
		}
		cmDir := filepath.Dir(cmPath)
		text := stripCMakeComments(string(data))
		for _, m := range reCMakeIncludeDirs.FindAllStringSubmatch(text, -1) {
			tokens := strings.Fields(m[1])
			// For target_include_directories(target PUBLIC dir1 dir2), skip first token if followed by PUBLIC/PRIVATE/INTERFACE
			startIdx := 0
			if len(tokens) >= 2 && (strings.EqualFold(tokens[1], "PUBLIC") || strings.EqualFold(tokens[1], "PRIVATE") || strings.EqualFold(tokens[1], "INTERFACE") || strings.EqualFold(tokens[1], "SYSTEM")) {
				startIdx = 1
			}
			for _, tok := range tokens[startIdx:] {
				cleanTok := strings.Trim(tok, `"'`)
				if cmakeKeywords[strings.ToUpper(cleanTok)] {
					continue
				}
				expanded := expandCMakeVars(cleanTok, absRoot, cmDir)
				addDir(expanded, cmDir, "CMakeLists.txt")
			}
		}
		for _, m := range reCMakePkgCheck.FindAllStringSubmatch(text, -1) {
			tokens := strings.Fields(m[1])
			for i, tok := range tokens {
				if i == 0 {
					continue // prefix variable
				}
				if cmakeKeywords[strings.ToUpper(tok)] {
					continue
				}
				addPkg(tok)
			}
		}
		for _, m := range reCMakeFindPackage.FindAllStringSubmatch(text, -1) {
			pkg := strings.ToLower(m[1])
			addPkg(pkg)
			// Also probe standard /usr/include/<pkg> and /usr/local/include/<pkg>
			for _, base := range []string{"/usr/include", "/usr/local/include", "/opt/homebrew/include"} {
				addDir(filepath.Join(base, pkg), absRoot, "CMakeLists.txt")
				addDir(filepath.Join(base, m[1]), absRoot, "CMakeLists.txt")
			}
		}
	}

	// 3. Makefile / GNUmakefile / makefile
	for _, mfName := range []string{"Makefile", "GNUmakefile", "makefile"} {
		mfPath := filepath.Join(absRoot, mfName)
		data, err := os.ReadFile(mfPath)
		if err != nil {
			continue
		}
		joined := strings.ReplaceAll(string(data), "\\\n", " ")
		for _, line := range strings.Split(joined, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			expanded := strings.NewReplacer(
				"$(CURDIR)", absRoot,
				"${CURDIR}", absRoot,
				"$(PWD)", absRoot,
				"${PWD}", absRoot,
			).Replace(trimmed)
			args := splitShellArgs(expanded)
			for _, inc := range extractIncludeFlagsFromArgs(args) {
				addDir(inc, absRoot, mfName)
			}
			for _, pm := range reMakePkgConfig.FindAllString(expanded, -1) {
				for _, tok := range strings.Fields(pm) {
					if tok == "pkg-config" || strings.HasPrefix(tok, "-") {
						continue
					}
					addPkg(tok)
				}
			}
		}
	}

	// 4. Resolve real `pkg-config --cflags-only-I` for discovered packages
	if len(pkgConfigPkgs) > 0 {
		if pcBin := ResolveNativeTool("pkg-config"); pcBin != "" {
			for _, pkg := range pkgConfigPkgs {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				out, err := exec.CommandContext(ctx, pcBin, "--cflags-only-I", pkg).Output()
				cancel()
				if err != nil {
					continue
				}
				for _, inc := range extractIncludeFlagsFromArgs(splitShellArgs(string(out))) {
					addDir(inc, absRoot, "pkg-config("+pkg+")")
				}
			}
		}
	}

	// 5. Standard workspace header directories (`include/`, `inc/`, `headers/`, `third_party/`, `vendor/`, `deps/`)
	for _, rel := range []string{"include", "inc", "headers", "c/include", "third_party", "vendor", "deps"} {
		cand := filepath.Join(absRoot, rel)
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			addDir(cand, absRoot, rel+"/")
		}
	}

	sort.Strings(res.Dirs)
	projectHeadersMu.Lock()
	projectIncludesByRoot[absRoot] = append([]string(nil), res.Dirs...)
	projectHeadersMu.Unlock()
	return res
}

func stripCMakeComments(s string) string {
	var b strings.Builder
	for _, ln := range strings.Split(s, "\n") {
		if idx := strings.IndexByte(ln, '#'); idx >= 0 {
			ln = ln[:idx]
		}
		b.WriteString(ln)
		b.WriteByte('\n')
	}
	return b.String()
}

func expandCMakeVars(tok, rootDir, curDir string) string {
	return strings.NewReplacer(
		"${CMAKE_SOURCE_DIR}", rootDir,
		"${PROJECT_SOURCE_DIR}", rootDir,
		"${CMAKE_CURRENT_SOURCE_DIR}", curDir,
		"${CMAKE_BINARY_DIR}", filepath.Join(rootDir, "build"),
		"${CMAKE_CURRENT_BINARY_DIR}", filepath.Join(curDir, "build"),
	).Replace(tok)
}

func splitShellArgs(s string) []string {
	var args []string
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			if cur.Len() > 0 {
				args = append(args, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args
}

func extractIncludeFlagsFromArgs(args []string) []string {
	var dirs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-I" || a == "-isystem" || a == "-iquote":
			if i+1 < len(args) {
				dirs = append(dirs, args[i+1])
				i++
			}
		case strings.HasPrefix(a, "-I") && len(a) > 2:
			dirs = append(dirs, a[2:])
		case strings.HasPrefix(a, "-isystem") && len(a) > 8:
			dirs = append(dirs, a[8:])
		case strings.HasPrefix(a, "-iquote") && len(a) > 7:
			dirs = append(dirs, a[7:])
		}
	}
	return dirs
}

func isRawSystemIncludeRoot(dir string) bool {
	clean := filepath.Clean(dir)
	return clean == "/usr/include" || clean == "/usr/local/include" || clean == "/include"
}

func isHeaderFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".h" || ext == ".hpp" || ext == ".hh" || ext == ".hxx"
}

// ScanProjectLibraryHeadersWithProgress discovers and parses real C/C++ project & library headers
// referenced by CMakeLists.txt, Makefile, compile_commands.json, pkg-config, and include/ dirs.
func ScanProjectLibraryHeadersWithProgress(projectRoot string, onProgress DocProgressFunc) (*NativeDocIndex, ProjectIncludeDiscovery) {
	disc := DiscoverProjectCIncludeDirs(projectRoot)
	idx := &NativeDocIndex{
		Version:    "project-headers:" + disc.ProjectRoot,
		ScannedAt:  time.Now(),
		Modules:    make(map[string][]NativeDocEntry),
		ByName:     make(map[string]NativeDocEntry),
		ModuleDocs: make(map[string]string),
		ModuleFile: make(map[string]string),
	}

	type hdrItem struct {
		rel  string
		full string
	}
	var headers []hdrItem
	seenFull := make(map[string]bool)
	const maxProjectHeaders = 500

	for _, dir := range disc.Dirs {
		if isRawSystemIncludeRoot(dir) {
			continue // System root `/usr/include` is already scanned by GetCHeaderIndexWithProgress
		}
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				base := d.Name()
				if strings.HasPrefix(base, ".") || base == "node_modules" || base == "build" {
					return filepath.SkipDir
				}
				return nil
			}
			if !isHeaderFile(d.Name()) || seenFull[p] {
				return nil
			}
			seenFull[p] = true
			rel, relErr := filepath.Rel(dir, p)
			if relErr != nil {
				rel = d.Name()
			}
			headers = append(headers, hdrItem{rel: filepath.ToSlash(rel), full: p})
			if len(headers) >= maxProjectHeaders {
				return fs.SkipAll
			}
			return nil
		})
		if len(headers) >= maxProjectHeaders {
			break
		}
	}

	total := len(headers)
	if total == 0 {
		if onProgress != nil {
			onProgress(DocScanProgress{
				Stage: "clib", Label: "CMake/Make lib headers", Current: 0, Total: 0,
				Item: "no extra CMake/Make library headers", Done: true,
			})
		}
		projectHeadersMu.Lock()
		projectHeadersByRoot[disc.ProjectRoot] = idx
		projectHeadersMu.Unlock()
		return idx, disc
	}

	if onProgress != nil {
		onProgress(DocScanProgress{
			Stage: "clib", Label: "CMake/Make lib headers", Current: 0, Total: total,
			Item: fmt.Sprintf("scanning %d dirs...", len(disc.Dirs)),
		})
	}

	for i, h := range headers {
		data, err := os.ReadFile(h.full)
		if err == nil {
			parseCHeaderIntoIndex(idx, h.rel, h.full, string(data))
		}
		if onProgress != nil {
			onProgress(DocScanProgress{
				Stage:        "clib",
				Label:        "CMake/Make lib headers",
				Current:      i + 1,
				Total:        total,
				Item:         h.rel,
				SymbolsSoFar: idx.TotalCount,
				Done:         i+1 == total,
			})
		}
	}

	projectHeadersMu.Lock()
	projectHeadersByRoot[disc.ProjectRoot] = idx
	projectHeadersMu.Unlock()
	return idx, disc
}

func parseCHeaderIntoIndex(idx *NativeDocIndex, hdr, full, content string) {
	idx.ModuleFile[hdr] = full
	idx.ModuleDocs[hdr] = fmt.Sprintf("Library header <%s> (%s)", hdr, full)
	lines := strings.Split(content, "\n")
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
			e := NativeDocEntry{
				Name: name, Module: hdr, Kind: "macro",
				Signature: sig, Doc: fmt.Sprintf("Macro defined in <%s>:%d (%s).", hdr, ln, full),
				FilePath: full, Line: ln,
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
			e := NativeDocEntry{
				Name: name, Module: hdr, Kind: "func",
				Signature: fmt.Sprintf("%s %s(%s)", retType, name, params),
				Doc:       fmt.Sprintf("Declared in <%s>:%d (%s).", hdr, ln, full),
				FilePath:  full, Line: ln,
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
				Signature: sig, Doc: fmt.Sprintf("Type defined in <%s>:%d (%s).", hdr, ln, full),
				FilePath: full, Line: ln,
			}
			entries = append(entries, e)
			idx.TotalCount++
			if _, exists := idx.ByName[name]; !exists {
				idx.ByName[name] = e
			}
			continue
		}
		if m := reCHdrStructOrClass.FindStringSubmatch(line); len(m) == 2 {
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
				Signature: sig, Doc: fmt.Sprintf("Record defined in <%s>:%d (%s).", hdr, ln, full),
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
}

// ProjectCIncludeDirsForFile returns any discovered CMake/Make/compile_commands include dirs
// associated with the project containing filePath.
func ProjectCIncludeDirsForFile(filePath string) []string {
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		absPath = filePath
	}
	projectHeadersMu.RLock()
	defer projectHeadersMu.RUnlock()
	bestRoot := ""
	var bestDirs []string
	for root, dirs := range projectIncludesByRoot {
		if strings.HasPrefix(absPath, root) && len(root) > len(bestRoot) {
			bestRoot = root
			bestDirs = dirs
		}
	}
	return bestDirs
}

// GetProjectHeaderIndexForFile returns the scanned CMake/Make library header index
// matching the project root enclosing filePath (or nil if none scanned for that root).
func GetProjectHeaderIndexForFile(filePath string) *NativeDocIndex {
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		absPath = filePath
	}
	projectHeadersMu.RLock()
	defer projectHeadersMu.RUnlock()
	bestRoot := ""
	var bestIdx *NativeDocIndex
	for root, idx := range projectHeadersByRoot {
		if strings.HasPrefix(absPath, root) && len(root) > len(bestRoot) {
			bestRoot = root
			bestIdx = idx
		}
	}
	return bestIdx
}
