package format

import (
	"bytes"
	"context"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
	"time"
)

// StdlibImportMap maps common Go standard library package selectors to their import paths.
var StdlibImportMap = map[string]string{
	"fmt":      "fmt",
	"strings":  "strings",
	"strconv":  "strconv",
	"os":       "os",
	"io":       "io",
	"time":     "time",
	"sync":     "sync",
	"sort":     "sort",
	"slices":   "slices",
	"maps":     "maps",
	"context":  "context",
	"errors":   "errors",
	"math":     "math",
	"bytes":    "bytes",
	"regexp":   "regexp",
	"path":     "path",
	"filepath": "path/filepath",
	"json":     "encoding/json",
	"http":     "net/http",
	"testing":  "testing",
	"runtime":  "runtime",
	"reflect":  "reflect",
	"unicode":  "unicode",
	"bufio":    "bufio",
	"zip":      "archive/zip",
	"embed":    "embed",
	"ast":      "go/ast",
	"parser":   "go/parser",
	"token":    "go/token",
	"format":   "go/format",
	"atomic":   "sync/atomic",
}

// Result holds formatted code and metadata about what changed.
type Result struct {
	Code    string
	Changed bool
	Added   []string
	Removed []string
	Err     error
}

// Gofmt runs the real OS `gofmt` binary (falling back to go/format.Source if gofmt is not installed yet).
func Gofmt(src string) Result {
	gofmtBin := ""
	if _, err := os.Stat("/usr/bin/gofmt"); err == nil {
		gofmtBin = "/usr/bin/gofmt"
	} else if _, err := os.Stat("/usr/local/go/bin/gofmt"); err == nil {
		gofmtBin = "/usr/local/go/bin/gofmt"
	} else if p, err := exec.LookPath("gofmt"); err == nil {
		gofmtBin = p
	}
	if gofmtBin != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, gofmtBin)
		cmd.Stdin = strings.NewReader(src)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			msg := strings.TrimSpace(stderr.String())
			if msg != "" {
				return Result{Code: src, Changed: false, Err: &exec.Error{Name: gofmtBin, Err: err}}
			}
			return Result{Code: src, Changed: false, Err: err}
		}
		out := stdout.String()
		return Result{Code: out, Changed: out != src}
	}
	formatted, err := format.Source([]byte(src))
	if err != nil {
		return Result{Code: src, Changed: false, Err: err}
	}
	out := string(formatted)
	return Result{Code: out, Changed: out != src}
}

// GoImports parses the Go AST, adds missing stdlib imports, drops unused imports,
// sorts imports, and formats the file using go/format.Source.
func GoImports(src string) Result {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "source.go", src, parser.ParseComments)
	if err != nil {
		return Result{Code: src, Changed: false, Err: err}
	}

	// Collect locally declared top-level/local identifiers so we don't confuse them with package names.
	localNames := make(map[string]bool)
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Name != nil {
				localNames[x.Name.Name] = true
			}
			if x.Recv != nil {
				for _, f := range x.Recv.List {
					for _, nm := range f.Names {
						localNames[nm.Name] = true
					}
				}
			}
			if x.Type.Params != nil {
				for _, f := range x.Type.Params.List {
					for _, nm := range f.Names {
						localNames[nm.Name] = true
					}
				}
			}
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						localNames[id.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for _, nm := range x.Names {
				localNames[nm.Name] = true
			}
		case *ast.TypeSpec:
			if x.Name != nil {
				localNames[x.Name.Name] = true
			}
		}
		return true
	})

	// Collect all selector bases (pkg.Symbol) used across the file.
	usedPkgs := make(map[string]bool)
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok {
				if !localNames[id.Name] {
					usedPkgs[id.Name] = true
				}
			}
		}
		return true
	})

	// Inspect existing imports.
	type impInfo struct {
		alias string
		path  string
		used  bool
	}
	existing := make(map[string]*impInfo)
	var kept []impInfo
	var removed []string

	for _, imp := range file.Imports {
		rawPath := strings.Trim(imp.Path.Value, `"`)
		alias := ""
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		key := alias
		if key == "" {
			key = path.Base(rawPath)
		}
		info := &impInfo{alias: alias, path: rawPath}
		if alias == "_" || alias == "." || usedPkgs[key] {
			info.used = true
			kept = append(kept, *info)
		} else {
			removed = append(removed, rawPath)
		}
		existing[key] = info
	}

	// Add missing stdlib imports referenced by selectors.
	var added []string
	for pkgName := range usedPkgs {
		if _, ok := existing[pkgName]; ok {
			continue
		}
		if impPath, ok := StdlibImportMap[pkgName]; ok {
			kept = append(kept, impInfo{path: impPath, used: true})
			added = append(added, impPath)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)

	// Sort kept imports: stdlib first, then module/third-party.
	sort.Slice(kept, func(i, j int) bool {
		iExt := strings.Contains(kept[i].path, ".") || strings.HasPrefix(kept[i].path, "charm-ide/")
		jExt := strings.Contains(kept[j].path, ".") || strings.HasPrefix(kept[j].path, "charm-ide/")
		if iExt != jExt {
			return !iExt
		}
		return kept[i].path < kept[j].path
	})

	if len(added) == 0 && len(removed) == 0 {
		res := Gofmt(src)
		return res
	}

	// Rebuild import block cleanly in the source text, then run go/format.Source.
	lines := strings.Split(src, "\n")
	var outLines []string
	inImportBlock := false
	inserted := false

	writeImports := func() {
		if inserted || len(kept) == 0 {
			inserted = true
			return
		}
		inserted = true
		if len(kept) == 1 {
			if kept[0].alias != "" {
				outLines = append(outLines, `import `+kept[0].alias+` "`+kept[0].path+`"`)
			} else {
				outLines = append(outLines, `import "`+kept[0].path+`"`)
			}
			return
		}
		outLines = append(outLines, "import (")
		for _, k := range kept {
			if k.alias != "" {
				outLines = append(outLines, "\t"+k.alias+` "`+k.path+`"`)
			} else {
				outLines = append(outLines, "\t"+`"`+k.path+`"`)
			}
		}
		outLines = append(outLines, ")")
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if inImportBlock {
			if strings.HasPrefix(trimmed, ")") {
				inImportBlock = false
			}
			continue
		}
		if strings.HasPrefix(trimmed, "import (") {
			inImportBlock = true
			writeImports()
			continue
		}
		if strings.HasPrefix(trimmed, "import ") {
			writeImports()
			continue
		}
		outLines = append(outLines, line)
		if strings.HasPrefix(trimmed, "package ") && len(file.Imports) == 0 && !inserted {
			outLines = append(outLines, "")
			writeImports()
		}
	}

	rebuilt := strings.Join(outLines, "\n")
	var buf bytes.Buffer
	formatted, fmtErr := format.Source([]byte(rebuilt))
	if fmtErr != nil {
		return Result{Code: rebuilt, Changed: rebuilt != src, Added: added, Removed: removed}
	}
	buf.Write(formatted)
	out := buf.String()
	return Result{
		Code:    out,
		Changed: out != src,
		Added:   added,
		Removed: removed,
	}
}
