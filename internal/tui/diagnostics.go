package tui

import (
	"path"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/vcs"
)

const (
	// syncAnalysisFiles is the largest workspace analyzed inline; bigger ones are analyzed in the background.
	syncAnalysisFiles = 30
	// slowGoCheck is how long a per-keystroke type check may take before its package moves to the background.
	slowGoCheck = 25 * time.Millisecond
	// goCheckDebounce delays background type checks until typing pauses.
	goCheckDebounce = 150 * time.Millisecond
)

func (a *App) openBufferOverrides(exclude string) map[string]string {
	if exclude != "" && len(a.Buffers) == 1 && a.Buffers[exclude] != nil {
		return nil
	}
	out := make(map[string]string, len(a.Buffers))
	for fp, b := range a.Buffers {
		if fp == exclude || b == nil || b.LoadErr != "" {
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
	if sources <= syncAnalysisFiles {
		a.applyWorkspaceScan(job.run(false))
		return
	}
	if a.Index == nil {
		a.Index = analysis.EmptyIndex(a.FS, a.ProjectRoot)
		a.Diagnostics = make(map[string][]analysis.Diagnostic)
		a.RunTargets = make(map[string][]analysis.RunTarget)
	}
	seq := a.refreshSeq
	a.background("workspace analysis", func() {
		res := job.run(true)
		a.PostAsync(func() {
			if seq != a.refreshSeq {
				return // a newer refresh supersedes this one
			}
			a.applyWorkspaceScan(res)
			a.Render()
		})
	})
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
	missing []string
	git     *vcs.GitRepoStatus
	live    bool
}

func (w workspaceScan) run(withGit bool) workspaceResult {
	fsys := w.app.FS
	res := workspaceResult{
		targets: make(map[string][]analysis.RunTarget),
		diags:   make(map[string][]analysis.Diagnostic),
		live:    w.live,
	}
	if fsys.IsOS() && w.root != "" {
		analysis.DiscoverProjectCIncludeDirs(w.root)
	}
	res.index = analysis.IndexFiles(fsys, w.root, w.files)
	if w.live {
		var goFiles []string
		for _, fp := range w.files {
			if analysis.DetectLang(fp) == analysis.LangGo {
				goFiles = append(goFiles, fp)
			}
		}
		res.diags, res.missing = analysis.AnalyzeGoFiles(fsys, w.root, goFiles, w.overrides)
	}
	for _, fp := range w.files {
		if !analysis.IsSupportedSource(fp) && !analysis.IsHTTPFile(fp) {
			continue
		}
		src, open := w.overrides[fp]
		if !open {
			src, _ = fsys.ReadFile(fp)
		}
		res.targets[fp] = analysis.FindRunTargets(fp, src)
		if w.live {
			res.diags[fp] = analysis.MergeDiagnostics(analysis.AnalyzeFile(fp, src), res.diags[fp])
		}
	}
	if withGit && fsys.IsOS() && w.root != "" {
		st := vcs.GitStatus(w.root)
		res.git = &st
	}
	return res
}

func (a *App) applyWorkspaceScan(res workspaceResult) {
	a.Index = res.index
	a.RunTargets = res.targets
	a.Diagnostics = make(map[string][]analysis.Diagnostic, len(res.diags))
	if res.live {
		for fp, d := range res.diags {
			a.Diagnostics[fp] = a.withCompilerDiags(fp, d)
		}
	}
	if res.git != nil {
		a.Git.Status = *res.git
	} else {
		a.refreshGitSummary()
	}
	a.scheduleGoTypeWarm(res.missing)
	// The active buffer may have changed while the scan ran.
	if a.ActiveFile != "" && a.Buffers[a.ActiveFile] != nil {
		a.reanalyzeActive()
	}
}

func (a *App) scheduleGoTypeWarm(imports []string) {
	if len(imports) == 0 || a.goWarmInFlight {
		return
	}
	seen := make(map[string]bool, len(imports))
	uniq := make([]string, 0, len(imports))
	for _, imp := range imports {
		if imp != "" && !seen[imp] {
			seen[imp] = true
			uniq = append(uniq, imp)
		}
	}
	if len(uniq) == 0 {
		return
	}
	a.goWarmInFlight = true
	a.background("type cache warm-up", func() {
		analysis.WarmGoImportPaths(uniq)
		a.PostAsync(func() {
			a.goWarmInFlight = false
			if !a.Settings.LiveDiagnostics {
				return
			}
			a.RefreshWorkspace()
			if a.ActiveFile != "" {
				a.reanalyzeActive()
			}
			a.Render()
		})
	})
}

// scheduleGoDiag type-checks fp in the background once typing pauses.
func (a *App) scheduleGoDiag(fp string) {
	a.goDiagSeq++
	seq := a.goDiagSeq
	time.AfterFunc(goCheckDebounce, func() {
		a.PostAsync(func() {
			buf := a.Buffers[fp]
			if seq != a.goDiagSeq || buf == nil || !a.Settings.LiveDiagnostics {
				return
			}
			src := buf.Content()
			overrides := a.openBufferOverrides(fp)
			fsys, root := a.FS, a.ProjectRoot
			a.background("type check", func() {
				diags := analysis.AnalyzeFile(fp, src)
				typeDiags, missing := analysis.AnalyzeGoPackage(fsys, root, fp, src, overrides, false)
				diags = analysis.MergeDiagnostics(diags, typeDiags)
				a.PostAsync(func() {
					if seq != a.goDiagSeq || a.readCurrentContent(fp) != src {
						return
					}
					a.Diagnostics[fp] = a.withCompilerDiags(fp, diags)
					a.scheduleGoTypeWarm(missing)
					a.Render()
				})
			})
		})
	})
}

// refreshGoDiagnostics updates the diagnostics of the Go file being edited, inline while that is
// fast enough to go unnoticed and in the background otherwise.
func (a *App) refreshGoDiagnostics(fp, src string) {
	dir := path.Dir(fp)
	if a.slowGoDirs[dir] {
		a.scheduleGoDiag(fp)
		return
	}
	start := time.Now()
	diags, missing := a.analyzeFileDiagnostics(fp, src, a.openBufferOverrides(fp))
	if time.Since(start) > slowGoCheck {
		if a.slowGoDirs == nil {
			a.slowGoDirs = make(map[string]bool)
		}
		a.slowGoDirs[dir] = true
	}
	a.Diagnostics[fp] = diags
	a.scheduleGoTypeWarm(missing)
}
