package analysis

import (
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"

	"github.com/shabunin/enamisi/internal/fs"
)

// LintJob is a file that a compiler or an interpreter has to look at.
type LintJob struct {
	File    string
	stamp   string // identifies its content
	key     string // identifies what else the outcome depends on
	src     string
	unsaved bool // src is the content, which is not on disk
}

// lintedByTool reports whether the diagnostics of a file come from another program.
func lintedByTool(file string) bool {
	switch DetectLang(file) {
	case LangC, LangPython, LangASM:
		return true
	}
	return false
}

// Lint runs the compilers on the files that a Scan found to need it, several at a time, and
// returns their diagnostics. It can take long: call it off the UI thread.
func (w *Workspace) Lint(fsys fs.FileSystem, jobs []LintJob) map[string][]Diagnostic {
	out := make(map[string][]Diagnostic, len(jobs))
	var mu sync.Mutex
	inParallel(len(jobs), func(i int) {
		job := jobs[i]
		diags, ok := w.lintOne(fsys, job)
		if ok {
			mu.Lock()
			out[job.File] = diags
			mu.Unlock()
		}
	})
	return out
}

func (w *Workspace) lintOne(fsys fs.FileSystem, job LintJob) ([]Diagnostic, bool) {
	w.mu.Lock()
	f := w.facts[job.File]
	if f != nil && f.Stamp == job.stamp && f.hasLint && f.lintKey == job.key {
		defer w.mu.Unlock()
		return f.lint, true
	}
	w.mu.Unlock()
	src := job.src
	if !job.unsaved {
		var err error
		if src, err = fsys.ReadFile(job.File); err != nil {
			return nil, false
		}
	}
	diags := AnalyzeFile(job.File, src)
	w.mu.Lock()
	defer w.mu.Unlock()
	if f := w.facts[job.File]; f != nil && f.Stamp == job.stamp {
		f.lint, f.hasLint, f.lintKey = diags, true, job.key
	}
	return diags, true
}

// inParallel calls do with 0 to n-1, a few at a time.
func inParallel(n int, do func(i int)) {
	workers := min(n, max(1, runtime.NumCPU()/2))
	if workers <= 1 {
		for i := range n {
			do(i)
		}
		return
	}
	next := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for i := range next {
				do(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

// --- The headers of a C file ---

var reCInclude = regexp.MustCompile(`^#[ \t]*include[ \t]*(["<])([^">\n]+)[">]`)

type cInclude struct {
	name   string
	system bool // <name>
}

func parseCIncludes(src string) []cInclude {
	var out []cInclude
	for ln := range strings.SplitSeq(src, "\n") {
		if ln = strings.TrimLeft(ln, " \t"); ln == "" || ln[0] != '#' {
			continue
		}
		if m := reCInclude.FindStringSubmatch(ln); m != nil {
			out = append(out, cInclude{name: m[2], system: m[1] == "<"})
		}
	}
	return out
}

var (
	cIncludesMu sync.Mutex
	cIncludes   = map[string]struct {
		stamp string
		list  []cInclude
	}{}
)

// cIncludesOf returns the include directives of the file at path, whose content stamp identifies.
func cIncludesOf(path, stamp string) []cInclude {
	cIncludesMu.Lock()
	have, ok := cIncludes[path]
	cIncludesMu.Unlock()
	if ok && have.stamp == stamp {
		return have.list
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	have.stamp, have.list = stamp, parseCIncludes(string(src))
	cIncludesMu.Lock()
	cIncludes[path] = have
	cIncludesMu.Unlock()
	return have.list
}

// cHeaderKey identifies what the meaning of a C file depends on besides its own content: the
// options it is compiled with, and the headers of the project that it includes, directly or not.
func cHeaderKey(file, src string) string { return cKey(file, parseCIncludes(src)) }

// cHeaderKeyOf is cHeaderKey for a file on disk, whose content stamp identifies.
func cHeaderKeyOf(file, stamp string) string { return cKey(file, cIncludesOf(file, stamp)) }

func cKey(file string, list []cInclude) string {
	flags := CIncludeFlags(file)
	var dirs []string
	for i, f := range flags {
		for _, opt := range []string{"-I", "-iquote", "-isystem"} {
			if f == opt && i+1 < len(flags) {
				dirs = append(dirs, flags[i+1])
			} else if rest, ok := strings.CutPrefix(f, opt); ok && rest != "" {
				dirs = append(dirs, rest)
			}
		}
	}
	h := fnv.New64a()
	fmt.Fprintln(h, flags)
	seen := map[string]bool{}
	var visit func(dir string, list []cInclude)
	visit = func(dir string, list []cInclude) {
		for _, inc := range list {
			where := dirs
			if !inc.system {
				where = append([]string{dir}, dirs...)
			}
			for _, d := range where {
				p := filepath.Join(d, inc.name)
				if filepath.IsAbs(inc.name) {
					p = inc.name
				}
				st, err := os.Stat(p)
				if err != nil || st.IsDir() {
					continue
				}
				if !seen[p] {
					seen[p] = true
					stamp := fmt.Sprintf("%d.%d", st.Size(), st.ModTime().UnixNano())
					fmt.Fprintln(h, p, stamp)
					visit(filepath.Dir(p), cIncludesOf(p, stamp))
				}
				break
			}
		}
	}
	visit(filepath.Dir(file), list)
	return fmt.Sprintf("%x", h.Sum64())
}
