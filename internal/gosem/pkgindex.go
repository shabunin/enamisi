package gosem

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// pkgRef is a package that can be imported.
type pkgRef struct {
	name string
	path string
	dir  string
}

var (
	stdOnce sync.Once
	stdPkgs []pkgRef
)

var majorSuffix = regexp.MustCompile(`^v[0-9]+$`)

// guessPkgName derives the package name from an import path without reading the package.
func guessPkgName(importPath string) string {
	parts := strings.Split(importPath, "/")
	name := parts[len(parts)-1]
	if majorSuffix.MatchString(name) && len(parts) > 1 {
		name = parts[len(parts)-2]
	}
	name = strings.TrimPrefix(name, "go-")
	if i := strings.IndexAny(name, ".-"); i > 0 {
		name = name[:i]
	}
	return name
}

// walkPackages lists the directories under root that hold Go files, as packages of prefix.
func walkPackages(root, prefix string, skip func(rel string, name string) bool) []pkgRef {
	var out []pkgRef
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if p != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor" || name == "node_modules" || (skip != nil && skip(rel, name))) {
			return filepath.SkipDir
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil
		}
		for _, ent := range entries {
			if n := ent.Name(); !ent.IsDir() && strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
				ip := prefix
				if rel != "." {
					if ip != "" {
						ip += "/"
					}
					ip += rel
				}
				if ip != "" {
					out = append(out, pkgRef{name: guessPkgName(ip), path: ip, dir: p})
				}
				break
			}
		}
		return nil
	})
	return out
}

// stdPackages lists the importable packages of the standard library.
func (e *Engine) stdPackages() []pkgRef {
	stdOnce.Do(func() {
		src := e.env().gorootSrc
		if src == "" {
			return
		}
		stdPkgs = walkPackages(src, "", func(rel, name string) bool {
			return name == "internal" || rel == "cmd" || rel == "builtin"
		})
		sort.Slice(stdPkgs, func(i, j int) bool { return stdPkgs[i].path < stdPkgs[j].path })
	})
	return stdPkgs
}

// workspaceDirs lists the project directories that hold Go files.
func (e *Engine) workspaceDirs() []string {
	e.mu.Lock()
	if e.wsValid && e.wsGen == e.diskGen {
		dirs := e.wsDirs
		e.mu.Unlock()
		return dirs
	}
	gen := e.diskGen
	e.mu.Unlock()

	dirs := walkPackagesAll(e.root)
	e.mu.Lock()
	e.wsDirs, e.wsGen, e.wsValid = dirs, gen, true
	e.mu.Unlock()
	return dirs
}

// walkPackagesAll lists every directory under root with Go files, test-only ones included.
func walkPackagesAll(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		name := d.Name()
		if p != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor" || name == "node_modules") {
			return filepath.SkipDir
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil
		}
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".go") {
				out = append(out, p)
				break
			}
		}
		return nil
	})
	return out
}

// importable returns the packages a file in dir could import: the standard library, the
// project's own packages, and those of the modules go.mod requires directly.
func (e *Engine) importable(dir string) []pkgRef {
	out := append([]pkgRef(nil), e.stdPackages()...)
	self := e.importPathOf(dir)
	for _, d := range e.workspaceDirs() {
		ip := e.importPathOf(d)
		if ip == self || strings.HasPrefix(ip, "_") {
			continue
		}
		if i := strings.Index(ip, "/internal/"); i >= 0 && !strings.HasPrefix(self+"/", ip[:i]+"/") {
			continue // an internal package of another tree
		}
		out = append(out, pkgRef{name: guessPkgName(ip), path: ip, dir: d})
	}
	out = append(out, e.modulePackages(e.ctxFor(dir))...)
	return out
}

var (
	modPkgMu    sync.Mutex
	modPkgCache = map[string][]pkgRef{} // module directory -> its packages
)

// modulePackages lists the packages of the directly required modules.
func (e *Engine) modulePackages(ctx *resCtx) []pkgRef {
	var out []pkgRef
	for _, m := range ctx.mods {
		for mod := range m.direct {
			root := e.resolveStatic(mod, false, ctx)
			if root == "" || under(root, e.root) {
				continue
			}
			modPkgMu.Lock()
			refs, ok := modPkgCache[root]
			modPkgMu.Unlock()
			if !ok {
				refs = walkPackages(root, mod, func(rel, name string) bool { return name == "internal" })
				modPkgMu.Lock()
				modPkgCache[root] = refs
				modPkgMu.Unlock()
			}
			out = append(out, refs...)
		}
	}
	return out
}
