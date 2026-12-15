package tui

import (
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/vcs"
)

// slowGoCheck is how long a per-keystroke type check may take before its package moves to the
// background. A variable for the tests, which cannot depend on how fast the machine is.
var slowGoCheck = 5 * time.Millisecond

// slowRefresh is how long a refresh of the workspace may take inline. A workspace is refreshed
// inline for having few files, and few files may still be large: one that took longer is
// refreshed in the background from then on. One file of a hundred thousand lines stopped the
// keys for 220 ms when its packages were loaded while it was typed in. A variable for the
// tests, which cannot depend on how fast the machine is.
var slowRefresh = 40 * time.Millisecond

const (
	// syncAnalysisFiles is the largest workspace analyzed inline; bigger ones are analyzed in the background.
	syncAnalysisFiles = 30
	// slowScan is how long a workspace scan may take and still run inline, and fewChanges how many
	// files it may have to parse.
	slowScan   = 40 * time.Millisecond
	fewChanges = 8
	// fewLints is how many compilers may run inline.
	fewLints = 4
	// goCheckDebounce delays background type checks until typing pauses.
	goCheckDebounce = 150 * time.Millisecond
)

// openBufferOverrides returns the unsaved content of the open buffers, except exclude. A buffer
// that matches its file needs no override: the file is read, and what was derived from it reused.
func (a *App) openBufferOverrides(exclude string) map[string]string {
	out := make(map[string]string)
	for fp, b := range a.Buffers {
		if fp == exclude || b == nil || !b.Dirty || b.LoadErr != "" {
			continue
		}
		out[fp] = b.Content()
	}
	return out
}

// withCompilerDiags merges the diagnostics reported by the last build into diags.
func (a *App) withCompilerDiags(fp string, diags []analysis.Diagnostic) []analysis.Diagnostic {
	if comp := a.CompilerDiagnostics[fp]; len(comp) > 0 {
		return analysis.MergeDiagnostics(diags, comp)
	}
	return diags
}

func (a *App) analyzeFileDiagnostics(fp, src string, overrides map[string]string) ([]analysis.Diagnostic, []string) {
	diags := analysis.AnalyzeFile(fp, src)
	var missing []string
	if analysis.DetectLang(fp) == analysis.LangGo {
		typeDiags, miss := analysis.AnalyzeGoPackage(a.FS, a.ProjectRoot, fp, src, overrides, false)
		diags = analysis.MergeDiagnostics(diags, typeDiags)
		missing = miss
	}
	return a.withCompilerDiags(fp, diags), missing
}

// RefreshWorkspace re-walks the project, re-indexes it, and refreshes diagnostics. Small projects
// are refreshed inline; larger ones keep showing the previous results until a background pass ends.
func (a *App) RefreshWorkspace() {
	files, _ := a.FS.WalkFiles(a.ProjectRoot)
	a.Files = files
	a.refreshSeq++
	analysis.InvalidateGo(a.ProjectRoot) // files may have been saved, added or removed
	analysis.InvalidateC(a.ProjectRoot)
	if analysis.ClangdReady(a.ProjectRoot) {
		fsys, root := a.FS, a.ProjectRoot
		a.background("clangd", func() { analysis.WarmC(fsys, root, files) })
	}
	a.watchProject()

	sources := 0
	for _, fp := range files {
		if analysis.IsSupportedSource(fp) {
			sources++
		}
	}
	job := workspaceScan{
		app: a, root: a.ProjectRoot, files: files,
		overrides: a.openBufferOverrides(""), live: a.Settings.LiveDiagnostics,
	}
	if sources <= syncAnalysisFiles && a.slowToRefresh != a.ProjectRoot {
		start := time.Now()
		defer func() {
			if time.Since(start) > slowRefresh {
				a.slowToRefresh = a.ProjectRoot
			}
		}()
		res := job.scan()
		job.check(&res, false)
		if len(res.stale) <= fewLints {
			res.lint(job)
		}
		a.applyWorkspaceScan(res)
		a.scannedRoot = a.ProjectRoot
		a.saveIndexCache()
		a.scheduleLint(job, res.stale)
		return
	}
	if a.Index == nil {
		a.Index = analysis.EmptyIndex(a.FS, a.ProjectRoot)
		a.Diagnostics = make(map[string][]analysis.Diagnostic)
		a.RunTargets = make(map[string][]analysis.RunTarget)
	}
	seq := a.refreshSeq
	root := a.ProjectRoot
	// A project that was scanned before costs little to scan again, since only what changed is
	// read: its index is brought up to date at once, and only the type check is left for later.
	var res workspaceResult
	scanned := a.scannedRoot == root && a.lastScanTook < slowScan &&
		analysis.WorkspaceFor(root).Changed(a.FS, files, job.overrides) <= fewChanges
	if scanned {
		start := time.Now()
		res = job.scan()
		a.lastScanTook = time.Since(start)
		a.Index, a.RunTargets = res.index, res.targets
	}
	a.background("workspace analysis", func() {
		if !scanned {
			res = job.scan()
		}
		job.check(&res, true)
		_ = analysis.WorkspaceFor(root).Save(job.app.FS)
		a.PostAsync(func() {
			if !scanned && a.ProjectRoot == root {
				a.scannedRoot, a.lastScanTook = root, 0
			}
			if seq != a.refreshSeq {
				return // a newer refresh supersedes this one
			}
			a.applyWorkspaceScan(res)
			a.Render()
			a.scheduleLint(job, res.stale)
		})
	})
}

// scheduleLint runs the compilers on the files that need it, in the background.
func (a *App) scheduleLint(job workspaceScan, stale []analysis.LintJob) {
	if len(stale) == 0 {
		return
	}
	seq := a.refreshSeq
	a.background("diagnostics", func() {
		found := analysis.WorkspaceFor(job.root).Lint(job.app.FS, stale)
		a.PostAsync(func() {
			if seq != a.refreshSeq || a.ProjectRoot != job.root || !a.Settings.LiveDiagnostics {
				return // what was found is remembered for the refresh that came after
			}
			for fp, diags := range found {
				if b := a.Buffers[fp]; b != nil && b.Dirty && b.Content() != job.overrides[fp] {
					continue
				}
				a.Diagnostics[fp] = a.withInspections(fp, a.withCompilerDiags(fp, diags))
			}
			a.Render()
		})
	})
}

// saveIndexCache stores the project index on disk, off the UI thread.
func (a *App) saveIndexCache() {
	fsys, root := a.FS, a.ProjectRoot
	a.background("index cache", func() { _ = analysis.WorkspaceFor(root).Save(fsys) })
}

// workspaceScan is an immutable snapshot of what a full analysis needs, so it can run off the UI thread.
type workspaceScan struct {
	app       *App // only its FS is used off-thread
	root      string
	files     []string
	overrides map[string]string
	live      bool
}

type workspaceResult struct {
	index   *analysis.ProjectIndex
	targets map[string][]analysis.RunTarget
	diags   map[string][]analysis.Diagnostic
	missing []string // Go files whose packages are not loaded yet
	stale   []analysis.LintJob
	parsed  int // files that had changed and were parsed
	git     *vcs.GitRepoStatus
	live    bool
}

// scan brings the index up to date: symbols, run targets, and those single-file diagnostics for
// which no compiler has to run.
func (w workspaceScan) scan() workspaceResult {
	fsys := w.app.FS
	res := workspaceResult{live: w.live}
	if fsys.IsOS() && w.root != "" {
		analysis.DiscoverProjectCIncludeDirs(w.root)
	}
	scan := analysis.WorkspaceFor(w.root).Scan(fsys, w.files, w.overrides, w.live)
	res.index, res.targets, res.parsed, res.diags, res.stale = scan.Index, scan.Targets, scan.Parsed, scan.Lint, scan.Stale
	if res.diags == nil {
		res.diags = make(map[string][]analysis.Diagnostic)
	}
	return res
}

// lint runs the compilers that scan left out.
func (r *workspaceResult) lint(w workspaceScan) {
	for fp, diags := range analysis.WorkspaceFor(w.root).Lint(w.app.FS, r.stale) {
		r.diags[fp] = diags
	}
	r.stale = nil
}

// check adds what needs the whole project: the type errors of the Go packages, and Git status.
func (w workspaceScan) check(res *workspaceResult, withGit bool) {
	fsys := w.app.FS
	if w.live {
		var goFiles []string
		for _, fp := range w.files {
			if analysis.DetectLang(fp) == analysis.LangGo {
				goFiles = append(goFiles, fp)
			}
		}
		typeDiags, missing := analysis.AnalyzeGoFiles(fsys, w.root, goFiles, w.overrides)
		res.missing = missing
		for fp, list := range typeDiags {
			res.diags[fp] = analysis.MergeDiagnostics(res.diags[fp], list)
		}
	}
	if withGit && fsys.IsOS() && w.root != "" {
		st := vcs.GitStatus(w.root)
		res.git = &st
	}
}

func (a *App) applyWorkspaceScan(res workspaceResult) {
	a.Index = res.index
	a.RunTargets = res.targets
	a.Diagnostics = make(map[string][]analysis.Diagnostic, len(res.diags))
	if res.live {
		for fp, d := range res.diags {
			a.Diagnostics[fp] = a.withInspections(fp, a.withCompilerDiags(fp, d))
		}
	}
	if res.git != nil {
		a.Git.Status = *res.git
		a.clampGitSelection()
	} else {
		a.refreshGitSummary()
	}
	a.scheduleGoTypeWarm(res.missing)
	// The active buffer may have changed while the scan ran.
	if a.ActiveFile != "" && a.Buffers[a.ActiveFile] != nil {
		a.reanalyzeActive()
	}
}

// scheduleGoTypeWarm loads, in the background, the packages that files depend on, and then
// refreshes what waited for them: diagnostics, highlighting, hints.
func (a *App) scheduleGoTypeWarm(files []string) {
	if len(files) == 0 || a.goWarmInFlight {
		return
	}
	seen := make(map[string]bool, len(files))
	uniq := make([]string, 0, len(files))
	for _, fp := range files {
		if fp != "" && !seen[fp] {
			seen[fp] = true
			uniq = append(uniq, fp)
		}
	}
	sort.Strings(uniq)
	// Packages that could not be loaded a moment ago will not load now either.
	key := strings.Join(uniq, "\x00")
	if len(uniq) == 0 || (key == a.goWarmKey && time.Since(a.goWarmAt) < 3*time.Second) {
		return
	}
	a.goWarmKey = key
	a.goWarmInFlight = true
	fsys, root, unsaved := a.FS, a.ProjectRoot, a.unsavedBuffers()
	a.background("type cache warm-up", func() {
		analysis.WarmGo(fsys, root, uniq, unsaved)
		a.PostAsync(func() {
			a.goWarmInFlight = false
			a.goWarmAt = time.Now()
			if a.ProjectRoot != root {
				return
			}
			if a.Settings.LiveDiagnostics {
				a.RefreshWorkspace()
			}
			if fp := a.ActiveFile; a.heavyFiles[fp] || a.slowGoDirs[filepath.Dir(fp)] {
				a.checkGoInBackground(fp, 0) // what takes long does not stop the keys for this either
			} else if fp != "" {
				a.reanalyzeActive()
			}
			a.Render()
		})
	})
}

// scheduleGoDiag type-checks fp in the background once typing pauses.
func (a *App) scheduleGoDiag(fp string) { a.checkGoInBackground(fp, goCheckDebounce) }

// checkGoInBackground type-checks fp in the background, after a delay in which a later request
// takes the place of this one. The colors and the hints of the file are worked out there as
// well: in a large file they take as long as several keys. How long it all took says whether
// the package is checked at each key from now on.
func (a *App) checkGoInBackground(fp string, delay time.Duration) {
	a.goDiagSeq++
	seq := a.goDiagSeq
	check := func() {
		buf := a.Buffers[fp]
		if seq != a.goDiagSeq || buf == nil || !a.Settings.LiveDiagnostics {
			return
		}
		src := buf.Content()
		overrides := a.openBufferOverrides(fp)
		fsys, root, sem := a.FS, a.ProjectRoot, a.sem()
		decorate := a.Settings.SemanticHighlight || a.Settings.InlayHints
		a.background("type check", func() {
			start := time.Now()
			diags := analysis.AnalyzeFile(fp, src)
			// Here there is time to wait for another check of the package to end, and to load
			// what the file imports. Asked not to wait, this check was told "not ready" whenever
			// the inspections or the signature of a call were at work on the package, which was
			// taken for packages that are not loaded: they were loaded again and the whole
			// workspace refreshed, every three seconds of typing in a large file.
			typeDiags, missing := analysis.AnalyzeGoPackage(fsys, root, fp, src, overrides, true)
			diags = analysis.MergeDiagnostics(diags, typeDiags)
			var decor *semDecor
			if decorate {
				decor, _ = computeSemDecor(sem, fp, src)
			}
			took := time.Since(start)
			a.PostAsync(func() {
				a.goCheckTook(filepath.Dir(fp), took)
				if seq != a.goDiagSeq || !a.textIs(fp, src) {
					return
				}
				a.Diagnostics[fp] = a.withInspections(fp, a.withCompilerDiags(fp, diags))
				if decor != nil {
					a.setSemDecor(fp, decor)
				} else {
					a.refreshSemDecor(fp, src) // switched off, or its packages are not loaded
				}
				a.scheduleGoTypeWarm(missing)
				a.Render()
			})
		})
	}
	if delay <= 0 {
		check()
		return
	}
	time.AfterFunc(delay, func() { a.PostAsync(check) })
}

// goCheckTook notes how long a check of the Go package in dir took. One that takes long moves
// to the background, where it waits for a pause in typing; one that is quick again comes back,
// to be checked at each key. The first check of a package is slower than the others, and one
// slow check must not cost it its instant answers for the rest of the session.
func (a *App) goCheckTook(dir string, took time.Duration) {
	switch {
	case took > slowGoCheck:
		if a.slowGoDirs == nil {
			a.slowGoDirs = make(map[string]bool)
		}
		a.slowGoDirs[dir] = true
	case took < slowGoCheck/2:
		delete(a.slowGoDirs, dir)
	}
}

// refreshGoDiagnostics updates the diagnostics of the Go file being edited, inline while that is
// fast enough to go unnoticed and in the background otherwise.
func (a *App) refreshGoDiagnostics(fp, src string) {
	dir := filepath.Dir(fp)
	if a.slowGoDirs[dir] {
		a.scheduleGoDiag(fp)
		return
	}
	start := time.Now()
	diags, missing := a.analyzeFileDiagnostics(fp, src, a.openBufferOverrides(fp))
	a.Diagnostics[fp] = a.withInspections(fp, diags)
	a.refreshSemDecor(fp, src)
	if took := time.Since(start); took > slowGoCheck && analysis.DetectLang(fp) == analysis.LangGo {
		a.goCheckTook(dir, took)
	}
	a.scheduleGoTypeWarm(missing)
}
