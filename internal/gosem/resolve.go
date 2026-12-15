package gosem

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/build"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// goEnv is what the engine needs to know about the Go installation.
type goEnv struct {
	goBin     string
	goroot    string
	gorootSrc string
	modCache  string
	goWork    string
	ctxt      build.Context
}

func (e *Engine) env() *goEnv {
	e.envOnce.Do(func() {
		baseEnvOnce.Do(func() { baseEnv = loadEnv() })
		env := *baseEnv
		if g := e.envOpt.GOROOT; g != "" {
			env.goroot, env.gorootSrc = g, filepath.Join(g, "src")
			env.ctxt.GOROOT = g
		}
		env.goWork = findGoWork(e.root)
		e.envVal = &env
	})
	return e.envVal
}

var (
	baseEnvOnce sync.Once
	baseEnv     *goEnv
)

// loadEnv asks the go command where things are. It is asked once per process.
func loadEnv() *goEnv {
	env := &goEnv{ctxt: build.Default}
	vals := map[string]string{}
	if goBin, err := exec.LookPath("go"); err == nil {
		env.goBin = goBin
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := platform.Background(ctx, goBin, "env", "-json", "GOROOT", "GOMODCACHE", "GOPATH")
		cmd.Dir = os.TempDir() // the answers must not depend on a go.mod nearby
		if out, err := cmd.Output(); err == nil {
			_ = json.Unmarshal(out, &vals)
		}
	}
	env.goroot = firstNonEmpty(vals["GOROOT"], os.Getenv("GOROOT"), build.Default.GOROOT)
	if env.goroot != "" {
		env.gorootSrc = filepath.Join(env.goroot, "src")
		env.ctxt.GOROOT = env.goroot
	}
	env.modCache = firstNonEmpty(vals["GOMODCACHE"], os.Getenv("GOMODCACHE"))
	if env.modCache == "" {
		gopath := firstNonEmpty(vals["GOPATH"], os.Getenv("GOPATH"))
		if gopath == "" {
			if home, err := os.UserHomeDir(); err == nil {
				gopath = filepath.Join(home, "go")
			}
		}
		if gopath != "" {
			env.modCache = filepath.Join(filepath.SplitList(gopath)[0], "pkg", "mod")
		}
	}
	return env
}

// findGoWork locates the go.work file that applies to root, as the go command does.
func findGoWork(root string) string {
	switch w := os.Getenv("GOWORK"); {
	case w == "off":
		return ""
	case w != "":
		return w
	}
	for d := root; ; {
		if st, err := os.Stat(filepath.Join(d, "go.work")); err == nil && !st.IsDir() {
			return filepath.Join(d, "go.work")
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// isStd reports whether dir belongs to the standard library.
func (e *Engine) isStd(dir string) bool {
	return under(dir, e.env().gorootSrc) && !under(dir, e.root)
}

// isExternal reports whether dir is outside the project and never changes: the standard library
// or the module cache.
func (e *Engine) isExternal(dir string) bool {
	if under(dir, e.root) {
		return false
	}
	env := e.env()
	return under(dir, env.gorootSrc) || under(dir, env.modCache)
}

// goModule is a parsed go.mod.
type goModule struct {
	root      string
	path      string
	goVersion string
	req       map[string]string
	direct    map[string]bool // required modules that are not marked "// indirect"
	repl      []replacement
	vendor    bool
}

// replacement is one replace directive; newVer is empty when newPath is a directory.
type replacement struct {
	oldPath, oldVer string
	newPath, newVer string
}

// workspace is a parsed go.work.
type workspace struct {
	file string
	uses map[string]bool // module roots
	repl []replacement
}

// resCtx is the build list imports are resolved against: that of one main module, or of go.work.
type resCtx struct {
	key    string
	dir    string // where the go command is run
	legacy bool   // go.mod may not list every module that is needed (before Go 1.17)
	mods   []*goModule
	req    map[string]string
	repl   []replacement
	vendor string
}

// refreshModulesLocked drops what was learned about modules and import paths when the disk may
// have changed; it is cheap to learn again. e.mu must be held.
func (e *Engine) refreshModulesLocked() {
	if e.modGen == e.diskGen {
		return
	}
	e.modGen = e.diskGen
	e.mods = make(map[string]*goModule)
	e.modOf = make(map[string]string)
	e.resolved = make(map[string]string)
	e.notFound = make(map[string]bool)
	e.work = nil
	e.workGen = 0
}

// moduleRootOf finds the nearest directory at or above dir that has a go.mod.
func (e *Engine) moduleRootOf(dir string) string {
	e.mu.Lock()
	e.refreshModulesLocked()
	if root, ok := e.modOf[dir]; ok {
		e.mu.Unlock()
		return root
	}
	e.mu.Unlock()

	root := ""
	for d := dir; ; {
		if st, err := os.Stat(filepath.Join(d, "go.mod")); err == nil && !st.IsDir() {
			root = d
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	e.mu.Lock()
	e.modOf[dir] = root
	e.mu.Unlock()
	return root
}

// moduleAt parses the go.mod of root.
func (e *Engine) moduleAt(root string) *goModule {
	if root == "" {
		return nil
	}
	e.mu.Lock()
	e.refreshModulesLocked()
	if m, ok := e.mods[root]; ok {
		e.mu.Unlock()
		return m
	}
	e.mu.Unlock()

	m := parseModule(root)
	e.mu.Lock()
	e.mods[root] = m
	e.mu.Unlock()
	return m
}

func parseModule(root string) *goModule {
	file := filepath.Join(root, "go.mod")
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	mf, err := modfile.ParseLax(file, data, nil)
	if err != nil || mf.Module == nil {
		return nil
	}
	m := &goModule{root: root, path: mf.Module.Mod.Path, req: make(map[string]string), direct: make(map[string]bool)}
	if mf.Go != nil {
		m.goVersion = mf.Go.Version
	}
	for _, r := range mf.Require {
		m.req[r.Mod.Path] = r.Mod.Version
		if !r.Indirect {
			m.direct[r.Mod.Path] = true
		}
	}
	m.repl = replacements(mf.Replace, root)
	if st, err := os.Stat(filepath.Join(root, "vendor", "modules.txt")); err == nil && !st.IsDir() {
		m.vendor = true
	}
	return m
}

func replacements(list []*modfile.Replace, base string) []replacement {
	var out []replacement
	for _, r := range list {
		rp := replacement{oldPath: r.Old.Path, oldVer: r.Old.Version, newPath: r.New.Path, newVer: r.New.Version}
		if rp.newVer == "" && !filepath.IsAbs(rp.newPath) {
			rp.newPath = filepath.Join(base, filepath.FromSlash(rp.newPath))
		}
		out = append(out, rp)
	}
	return out
}

// workspaceFile returns the parsed go.work the project is in, if any.
func (e *Engine) workspaceFile() *workspace {
	file := e.env().goWork
	if file == "" {
		return nil
	}
	e.mu.Lock()
	e.refreshModulesLocked()
	if e.workGen == e.diskGen {
		w := e.work
		e.mu.Unlock()
		return w
	}
	e.mu.Unlock()

	var w *workspace
	if data, err := os.ReadFile(file); err == nil {
		if wf, err := modfile.ParseWork(file, data, nil); err == nil {
			base := filepath.Dir(file)
			w = &workspace{file: file, uses: make(map[string]bool), repl: replacements(wf.Replace, base)}
			for _, u := range wf.Use {
				p := filepath.FromSlash(u.Path)
				if !filepath.IsAbs(p) {
					p = filepath.Join(base, p)
				}
				w.uses[filepath.Clean(p)] = true
			}
		}
	}
	e.mu.Lock()
	e.work, e.workGen = w, e.diskGen
	e.mu.Unlock()
	return w
}

// ctxFor returns the build list that packages in dir are compiled with.
func (e *Engine) ctxFor(dir string) *resCtx {
	root := e.moduleRootOf(dir)
	m := e.moduleAt(root)
	if m == nil {
		return &resCtx{dir: dir}
	}
	if w := e.workspaceFile(); w != nil && w.uses[root] {
		ctx := &resCtx{key: w.file, dir: root, req: make(map[string]string), repl: w.repl}
		roots := make([]string, 0, len(w.uses))
		for r := range w.uses {
			roots = append(roots, r)
		}
		sort.Strings(roots)
		for _, r := range roots {
			wm := e.moduleAt(r)
			if wm == nil {
				continue
			}
			ctx.mods = append(ctx.mods, wm)
			ctx.repl = append(ctx.repl, wm.repl...)
			for p, v := range wm.req {
				if old, ok := ctx.req[p]; !ok || semver.Compare(v, old) > 0 {
					ctx.req[p] = v
				}
			}
		}
		return ctx
	}
	ctx := &resCtx{key: root, dir: root, mods: []*goModule{m}, req: m.req, repl: m.repl}
	ctx.legacy = m.goVersion == "" || semver.Compare("v"+m.goVersion, "v1.17") < 0
	if m.vendor {
		ctx.vendor = filepath.Join(root, "vendor")
	}
	return ctx
}

// importPathOf returns the import path of a project directory.
func (e *Engine) importPathOf(dir string) string {
	if src := e.env().gorootSrc; under(dir, src) {
		rel, _ := filepath.Rel(src, dir)
		return strings.TrimPrefix(filepath.ToSlash(rel), "vendor/")
	}
	if m := e.moduleAt(e.moduleRootOf(dir)); m != nil {
		rel, err := filepath.Rel(m.root, dir)
		if err == nil && rel != "." {
			return m.path + "/" + filepath.ToSlash(rel)
		}
		return m.path
	}
	if p, ok := e.modCacheImportPath(dir); ok {
		return p
	}
	return "_" + filepath.ToSlash(dir)
}

// modCacheImportPath recovers the import path of a directory in the module cache.
func (e *Engine) modCacheImportPath(dir string) (string, bool) {
	mc := e.env().modCache
	if !under(dir, mc) || dir == mc {
		return "", false
	}
	rel, _ := filepath.Rel(mc, dir)
	rel = filepath.ToSlash(rel)
	at := strings.Index(rel, "@")
	if at < 0 {
		return "", false
	}
	modPath, err := module.UnescapePath(rel[:at])
	if err != nil {
		return "", false
	}
	rest := rel[at:]
	if i := strings.Index(rest, "/"); i >= 0 {
		return modPath + rest[i:], true
	}
	return modPath, true
}

var errNotFound = errors.New("package not found")

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// resolveImport finds the directory of importPath as imported from fromDir. With block unset it
// never runs the go command, and returns ErrNotReady where it would have to.
func (e *Engine) resolveImport(importPath, fromDir string, ctx *resCtx, block bool) (string, error) {
	env := e.env()
	fromStd := under(fromDir, env.gorootSrc)
	key := ctx.key + "\x00" + importPath
	if fromStd {
		key = "std\x00" + importPath
	}
	e.mu.Lock()
	e.refreshModulesLocked()
	dir, ok := e.resolved[key]
	gaveUp := e.notFound[key]
	e.mu.Unlock()
	if ok && dir != "" {
		return dir, nil
	}
	if gaveUp {
		return "", errNotFound
	}

	dir = e.resolveStatic(importPath, fromStd, ctx)
	if dir == "" && !fromStd && ctx.legacy && env.goBin != "" && module.CheckImportPath(importPath) == nil {
		// An old go.mod does not list its indirect requirements; only the go command knows them.
		if !block {
			return "", ErrNotReady
		}
		dir = goListDir(env.goBin, ctx.dir, importPath)
	}
	e.mu.Lock()
	if dir != "" {
		e.resolved[key] = dir
	} else {
		e.notFound[key] = true
	}
	e.mu.Unlock()
	if dir == "" {
		return "", errNotFound
	}
	return dir, nil
}

func (e *Engine) resolveStatic(importPath string, fromStd bool, ctx *resCtx) string {
	env := e.env()
	rel := filepath.FromSlash(importPath)
	if env.gorootSrc != "" {
		if fromStd {
			if d := filepath.Join(env.gorootSrc, "vendor", rel); isDir(d) {
				return d
			}
		}
		if first, _, _ := strings.Cut(importPath, "/"); fromStd || !strings.Contains(first, ".") {
			if d := filepath.Join(env.gorootSrc, rel); isDir(d) {
				return d
			}
		}
		if fromStd { // the commands of the toolchain have what they need beside them
			if d := filepath.Join(env.gorootSrc, "cmd", "vendor", rel); isDir(d) {
				return d
			}
		}
	}
	if fromStd {
		return ""
	}
	// Packages of the project's own modules.
	for _, m := range ctx.mods {
		if sub, ok := subPath(importPath, m.path); ok {
			if d := filepath.Join(m.root, filepath.FromSlash(sub)); isDir(d) {
				return d
			}
		}
	}
	if ctx.vendor != "" {
		if d := filepath.Join(ctx.vendor, rel); isDir(d) {
			return d
		}
	}
	// Required modules, longest module path first.
	type cand struct{ mod, ver, sub string }
	var cands []cand
	seen := map[string]bool{}
	add := func(mod, ver string) {
		if sub, ok := subPath(importPath, mod); ok && !seen[mod] {
			seen[mod] = true
			cands = append(cands, cand{mod, ver, sub})
		}
	}
	for mod, ver := range ctx.req {
		add(mod, ver)
	}
	for _, r := range ctx.repl {
		add(r.oldPath, r.oldVer)
	}
	sort.Slice(cands, func(i, j int) bool { return len(cands[i].mod) > len(cands[j].mod) })
	for _, c := range cands {
		mod, ver := c.mod, c.ver
		if v, ok := ctx.req[mod]; ok {
			ver = v
		}
		local := ""
		for _, r := range ctx.repl {
			if r.oldPath == mod && (r.oldVer == "" || r.oldVer == ver) {
				if r.newVer == "" {
					local = r.newPath
				} else {
					mod, ver = r.newPath, r.newVer
				}
				break
			}
		}
		root := local
		if root == "" {
			if env.modCache == "" || ver == "" {
				continue
			}
			escMod, err1 := module.EscapePath(mod)
			escVer, err2 := module.EscapeVersion(ver)
			if err1 != nil || err2 != nil {
				continue
			}
			root = filepath.Join(env.modCache, filepath.FromSlash(escMod)+"@"+escVer)
		}
		if d := filepath.Join(root, filepath.FromSlash(c.sub)); isDir(d) {
			return d
		}
	}
	return ""
}

// subPath returns what follows the module path in an import path of that module.
func subPath(importPath, modPath string) (string, bool) {
	if modPath == "" {
		return "", false
	}
	if importPath == modPath {
		return "", true
	}
	if strings.HasPrefix(importPath, modPath+"/") {
		return importPath[len(modPath)+1:], true
	}
	return "", false
}

func goListDir(goBin, dir, importPath string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := platform.Background(ctx, goBin, "list", "-find", "-f", "{{.Dir}}", "--", importPath)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	d := string(bytes.TrimSpace(out))
	if d == "" || !isDir(d) {
		return ""
	}
	return d
}
