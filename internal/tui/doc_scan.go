package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/ui"
)

// DocScanStageState tracks live progress for one indexing source
// (Workspace files, CMake/Make library headers, Go stdlib, Python stdlib, C system headers).
type DocScanStageState struct {
	Key     string // "project", "clib", "go", "python", "c"
	Label   string
	Status  string // "pending", "scanning", "done", "skipped"
	Current int
	Total   int
	Item    string
	Symbols int
	Weight  float64
}

// DocScanState stores live async progress bar state, background mode flag,
// and first-start prompt choices for workspace + library + stdlib scanning.
type DocScanState struct {
	Active       bool
	Background   bool // true when user clicked "In Background" (IntelliJ-style status bar progress)
	ScanID       uint64
	StartedAt    time.Time
	LastRenderAt time.Time
	SpinnerIdx   int
	OverallPct   int
	ActiveStage  string // human label of currently scanning stage for status bar
	CurrentItem  string
	TotalSymbols int
	Stages       []DocScanStageState
	PromptItems  []analysis.DocCacheItemStatus
	PromptIdx    int // 0 = Scan Now, 1 = Scan in Background, 2 = Skip for now, 3 = Don't ask again
}

var docSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// CheckFirstStartDocScan inspects persistent doc caches on startup.
// If any installed toolchain's documentation cache has not been built yet (and the user hasn't
// dismissed the prompt permanently), it opens OverlayDocScanPrompt and returns true.
func (a *App) CheckFirstStartDocScan() bool {
	if analysis.IsDocPromptDismissed() {
		return false
	}
	summary := analysis.InspectDocCaches(a.FS)
	missing := summary.MissingAvailable()
	if len(missing) == 0 {
		return false
	}
	a.DocScan.PromptItems = summary.Items
	a.DocScan.PromptIdx = 0
	a.Overlay = OverlayDocScanPrompt
	a.StatusMsg = fmt.Sprintf("Index %d toolchain doc cache(s)? Enter scan · b background · Esc skip", len(missing))
	return true
}

func (a *App) handleDocScanPromptKey(raw string) {
	switch raw {
	case "y", "Y":
		a.Overlay = OverlayNone
		a.StartAsyncDocScan(false)
	case "b", "B":
		a.Overlay = OverlayNone
		a.StartAsyncDocScan(true)
	case "s", "S", "q", "\x1b":
		a.Overlay = OverlayNone
		a.StatusMsg = "Skipped doc scan (:rescan-docs)"
	case "n", "N":
		_ = analysis.SetDocPromptDismissed(true)
		a.Overlay = OverlayNone
		a.StatusMsg = "Doc scan prompt disabled (:rescan-docs)"
	case "j", "\x1b[B", "l", "\x1b[C", "\t":
		a.DocScan.PromptIdx = (a.DocScan.PromptIdx + 1) % 4
	case "k", "\x1b[A", "h", "\x1b[D":
		a.DocScan.PromptIdx = (a.DocScan.PromptIdx + 3) % 4
	case "\r", "\n":
		switch a.DocScan.PromptIdx {
		case 0:
			a.Overlay = OverlayNone
			a.StartAsyncDocScan(false)
		case 1:
			a.Overlay = OverlayNone
			a.StartAsyncDocScan(true)
		case 2:
			a.Overlay = OverlayNone
			a.StatusMsg = "Skipped doc scan (:rescan-docs)"
		case 3:
			_ = analysis.SetDocPromptDismissed(true)
			a.Overlay = OverlayNone
			a.StatusMsg = "Doc scan prompt disabled (:rescan-docs)"
		}
	}
}

// SendDocScanToBackground moves an active scan modal into the status bar so the user
// can keep coding, navigating, and using Git without interruption (just like IntelliJ IDEs).
func (a *App) SendDocScanToBackground() {
	if !a.DocScan.Active {
		a.Overlay = OverlayNone
		return
	}
	a.DocScan.Background = true
	if a.Overlay == OverlayDocScanProgress {
		a.Overlay = OverlayNone
	}
	a.StatusMsg = fmt.Sprintf("Background scan (%d%%) · click bar or :rescan-docs", a.DocScan.OverallPct)
}

// FocusDocScanProgress brings an active background scan back into the modal view.
func (a *App) FocusDocScanProgress() {
	if !a.DocScan.Active {
		return
	}
	a.DocScan.Background = false
	a.Overlay = OverlayDocScanProgress
}

func (a *App) handleDocScanProgressKey(raw string) {
	switch raw {
	case "b", "B", "\r", "\n", "\x1b", "q":
		a.SendDocScanToBackground()
	}
}

func (a *App) renderDocScanPromptOverlay() string {
	w := minInt(84, a.Cols-4)
	h := 14
	x := maxInt(1, (a.Cols-w)/2)
	y := maxInt(2, (a.Rows-h)/2)

	var out strings.Builder
	ui.RenderModal(&out, x, y, w, h, " First-Start Toolchain Scan ", func(innerW, innerH int) []string {
		rows := []string{
			" \x1b[1;38;5;255mIndex toolchain docs & library headers for Hover (K) and Go-to-Def (gd)?\x1b[0m",
			" \x1b[38;5;245mCaches locally to ~/.cache/charm-ide and runs in the background.\x1b[0m",
			ui.HorizontalRule(innerW, ""),
		}
		for _, it := range a.DocScan.PromptItems {
			var badge, status string
			switch {
			case !it.Available:
				badge = "\x1b[38;5;240m–\x1b[0m"
				status = "\x1b[38;5;240mnot installed\x1b[0m"
			case it.Cached:
				badge = "\x1b[1;38;5;114m✓\x1b[0m"
				status = "\x1b[38;5;114mcached\x1b[0m"
			default:
				badge = "\x1b[1;38;5;214m○\x1b[0m"
				status = "\x1b[38;5;214mready to scan\x1b[0m"
			}
			rows = append(rows, fmt.Sprintf("  %s  \x1b[1;38;5;81m%-18s\x1b[0m  %s", badge, it.Label, status))
		}
		rows = append(rows, ui.HorizontalRule(innerW, ""))

		opts := []string{
			"[y] Scan Now",
			"[b] In Background",
			"[s] Skip",
			"[n] Don't Ask",
		}
		var btnParts []string
		for i, lbl := range opts {
			if i == a.DocScan.PromptIdx {
				btnParts = append(btnParts, ui.Badge(lbl, ui.VariantPrimary))
			} else {
				btnParts = append(btnParts, "\x1b[38;5;250m "+lbl+" \x1b[0m")
			}
		}
		rows = append(rows, " "+strings.Join(btnParts, " "))
		rows = append(rows, "")
		rows = append(rows, " \x1b[38;5;244m←/→ choose · Enter confirm · b run in background\x1b[0m")
		return rows
	})
	return out.String()
}

func (a *App) initDocScanProgress(summary analysis.DocCacheSummary, background bool) uint64 {
	id := atomic.AddUint64(&a.docScanSeq, 1)
	weights := map[string]float64{
		"project": 0.12,
		"clib":    0.13,
		"go":      0.45,
		"python":  0.18,
		"c":       0.12,
	}
	stages := []DocScanStageState{
		{Key: "project", Label: "Workspace files", Status: "pending", Weight: weights["project"]},
		{Key: "clib", Label: "CMake/Make libs", Status: "pending", Weight: weights["clib"]},
	}
	totalW := weights["project"] + weights["clib"]
	for _, it := range summary.Items {
		st := "pending"
		w := weights[it.Key]
		if !it.Available {
			st = "skipped"
			w = 0
		} else {
			totalW += w
		}
		stages = append(stages, DocScanStageState{
			Key:    it.Key,
			Label:  it.Label,
			Status: st,
			Weight: w,
		})
	}
	if totalW > 0 {
		for i := range stages {
			if stages[i].Weight > 0 {
				stages[i].Weight = stages[i].Weight / totalW
			}
		}
	}
	a.DocScan = DocScanState{
		Active:      true,
		Background:  background,
		ScanID:      id,
		StartedAt:   time.Now(),
		OverallPct:  0,
		ActiveStage: "Workspace",
		CurrentItem: "initializing async indexer...",
		Stages:      stages,
		PromptItems: summary.Items,
	}
	return id
}

func (a *App) applyDocScanProgress(scanID uint64, p analysis.DocScanProgress) {
	if !a.DocScan.Active || a.DocScan.ScanID != scanID {
		return
	}
	totalSyms := 0
	pctFloat := 0.0
	for i := range a.DocScan.Stages {
		st := &a.DocScan.Stages[i]
		if st.Key == p.Stage {
			st.Current = p.Current
			st.Total = p.Total
			st.Item = p.Item
			st.Symbols = p.SymbolsSoFar
			if p.Done {
				st.Status = "done"
			} else {
				st.Status = "scanning"
			}
		}
		totalSyms += st.Symbols
		switch st.Status {
		case "done":
			pctFloat += st.Weight * 100.0
		case "scanning":
			if st.Total > 0 {
				frac := float64(st.Current) / float64(st.Total)
				if frac > 1 {
					frac = 1
				}
				pctFloat += st.Weight * frac * 100.0
			}
		}
	}

	pct := int(pctFloat + 0.5)
	if pct < 0 {
		pct = 0
	}
	if pct > 99 {
		pct = 99
	}
	a.DocScan.OverallPct = pct
	a.DocScan.TotalSymbols = totalSyms
	if p.Label != "" {
		a.DocScan.ActiveStage = p.Label
	}
	a.DocScan.CurrentItem = fmt.Sprintf("%s · %s", p.Label, p.Item)
	a.DocScan.SpinnerIdx = (a.DocScan.SpinnerIdx + 1) % len(docSpinnerFrames)
	a.DocScan.LastRenderAt = time.Now()
	a.Render()
}

func (a *App) applyDocStageDone(scanID uint64, key string, syms int, skipped bool, item string) {
	if !a.DocScan.Active || a.DocScan.ScanID != scanID {
		return
	}
	for i := range a.DocScan.Stages {
		st := &a.DocScan.Stages[i]
		if st.Key == key {
			if skipped {
				st.Status = "skipped"
			} else {
				st.Status = "done"
				if st.Total > 0 {
					st.Current = st.Total
				}
				st.Symbols = syms
			}
			if item != "" {
				st.Item = item
			}
		}
	}
	totalSyms := 0
	pctFloat := 0.0
	for _, st := range a.DocScan.Stages {
		totalSyms += st.Symbols
		if st.Status == "done" {
			pctFloat += st.Weight * 100.0
		}
	}
	pct := int(pctFloat + 0.5)
	if pct > 99 {
		pct = 99
	}
	a.DocScan.OverallPct = pct
	a.DocScan.TotalSymbols = totalSyms
	a.DocScan.SpinnerIdx = (a.DocScan.SpinnerIdx + 1) % len(docSpinnerFrames)
	a.DocScan.LastRenderAt = time.Now()
	a.Render()
}

type docScanResult struct {
	scanID      uint64
	projIndex   *analysis.ProjectIndex
	projFiles   int
	projSyms    int
	libHdrCount int
	libSymCount int
	libSources  []string
	stdDocs     *analysis.StdlibDocIndex
	stdStats    analysis.StdlibScanStats
	pyCount     int
	cCount      int
	elapsed     time.Duration
}

func (a *App) applyDocScanComplete(res docScanResult) {
	if !a.DocScan.Active || a.DocScan.ScanID != res.scanID {
		return
	}
	if res.projIndex != nil {
		if res.stdDocs != nil {
			res.projIndex.StdlibDocs = res.stdDocs
		} else if a.Index != nil {
			res.projIndex.StdlibDocs = a.Index.StdlibDocs
		}
		a.Index = res.projIndex
	} else if res.stdDocs != nil && a.Index != nil {
		a.Index.StdlibDocs = res.stdDocs
	}

	wasBackground := a.DocScan.Background
	a.DocScan.OverallPct = 100
	a.DocScan.CurrentItem = "Complete — caches persisted to disk"
	a.DocScan.Active = false
	a.DocScan.Background = false
	if a.Overlay == OverlayDocScanProgress {
		a.Overlay = OverlayNone
	}

	goOK := res.stdStats.Err == nil && res.stdDocs != nil
	var outLines []string
	outLines = append(outLines, fmt.Sprintf("✓ Workspace project: %d files, %d symbols indexed", res.projFiles, res.projSyms))
	if res.libHdrCount > 0 {
		srcDesc := strings.Join(res.libSources, ", ")
		outLines = append(outLines, fmt.Sprintf("✓ CMake/Make library headers (%s): %d headers, %d symbols indexed", srcDesc, res.libHdrCount, res.libSymCount))
	} else {
		outLines = append(outLines, "– CMake/Make library headers: none detected in workspace")
	}
	if goOK {
		ver := res.stdStats.GoVersion
		if ver == "" {
			ver = "Go"
		}
		outLines = append(outLines, fmt.Sprintf("✓ Go stdlib (%s): %d packages, %d symbols in %dms (%s)", ver, res.stdStats.PackageCount, res.stdStats.SymbolCount, res.stdStats.Elapsed.Milliseconds(), res.stdStats.GoRootSrc))
	} else if res.stdStats.Err != nil {
		outLines = append(outLines, fmt.Sprintf("– Go stdlib: %v", res.stdStats.Err))
	}
	outLines = append(outLines,
		fmt.Sprintf("✓ Python 3 stdlib (inspect): %d symbols cached", res.pyCount),
		fmt.Sprintf("✓ C system headers: %d symbols cached", res.cCount),
		"✓ Hover (K), Go-to-Definition (gd), and Autocomplete updated cleanly.",
	)
	a.OutputLines = outLines

	// Only open Output drawer if the user kept the modal in foreground; if running in background,
	// stay 100% non-intrusive like IntelliJ and just update the status message!
	if !wasBackground {
		a.BottomVisible = true
		a.BottomTab = "output"
	}

	a.StatusMsg = fmt.Sprintf("✓ Indexed workspace (%d syms) · libs (%d) · Go (%d pkgs) · Py (%d) · C (%d) in %.1fs",
		res.projSyms, res.libSymCount, res.stdStats.PackageCount, res.pyCount, res.cCount, res.elapsed.Seconds())
	a.Render()
}

// StartAsyncDocScan launches a real asynchronous scan of workspace files, CMake/Make library headers,
// Go stdlib, Python 3 stdlib, and C system headers on a background goroutine so the TUI stays 100% responsive.
func (a *App) StartAsyncDocScan(startInBackground bool) {
	if a.DocScan.Active {
		if !startInBackground {
			a.FocusDocScanProgress()
		}
		return
	}
	summary := analysis.InspectDocCaches(a.FS)
	scanID := a.initDocScanProgress(summary, startInBackground)
	if startInBackground {
		a.StatusMsg = "Scanning in background..."
	} else {
		a.Overlay = OverlayDocScanProgress
	}
	a.Render()

	// Capture immutable inputs before launching the background goroutine (race-free!)
	fsys := a.FS
	projectRoot := a.ProjectRoot
	isOS := fsys != nil && fsys.IsOS()

	go func() {
		started := time.Now()
		var lastEmit time.Time
		postProgress := func(p analysis.DocScanProgress) {
			now := time.Now()
			if !p.Done && p.Current > 1 && now.Sub(lastEmit) < 60*time.Millisecond {
				return
			}
			lastEmit = now
			copyP := p
			a.PostAsync(func() {
				a.applyDocScanProgress(scanID, copyP)
			})
		}

		// 1. Workspace project files & AST symbols
		var projIdx *analysis.ProjectIndex
		projFiles := 0
		projSyms := 0
		if fsys != nil && projectRoot != "" {
			files, _ := fsys.WalkFiles(projectRoot)
			projFiles = len(files)
			postProgress(analysis.DocScanProgress{
				Stage: "project", Label: "Workspace files", Current: 0, Total: maxInt(1, projFiles), Item: "indexing AST...",
			})
			projIdx = analysis.IndexProject(fsys, projectRoot)
			if projIdx != nil {
				projSyms = len(projIdx.Symbols)
			}
			for i, fp := range files {
				if i == len(files)-1 || i%4 == 0 {
					postProgress(analysis.DocScanProgress{
						Stage: "project", Label: "Workspace files", Current: i + 1, Total: projFiles,
						Item: filepath.Base(fp), SymbolsSoFar: projSyms, Done: i+1 == projFiles,
					})
				}
			}
		}
		a.PostAsync(func() {
			a.applyDocStageDone(scanID, "project", projSyms, projFiles == 0, fmt.Sprintf("%d files", projFiles))
		})

		// 2. CMake / Makefile / compile_commands.json / pkg-config Project Library Headers
		libHdrCount := 0
		libSymCount := 0
		var libSources []string
		if isOS && projectRoot != "" {
			libIdx, disc := analysis.ScanProjectLibraryHeadersWithProgress(projectRoot, postProgress)
			libSources = disc.Sources
			if libIdx != nil {
				libHdrCount = len(libIdx.Modules)
				libSymCount = libIdx.TotalCount
			}
		}
		a.PostAsync(func() {
			if libHdrCount > 0 {
				a.applyDocStageDone(scanID, "clib", libSymCount, false, fmt.Sprintf("%d headers", libHdrCount))
			} else {
				a.applyDocStageDone(scanID, "clib", 0, true, "no CMake/Make libs")
			}
		})

		// 3. Go stdlib (`GOROOT/src`)
		stdDocs, stats := analysis.RescanStdlibDocsWithProgress(fsys, postProgress)
		goOK := stats.Err == nil && stdDocs != nil
		a.PostAsync(func() {
			if goOK {
				a.applyDocStageDone(scanID, "go", stats.SymbolCount, false, fmt.Sprintf("%d pkgs", stats.PackageCount))
			} else {
				a.applyDocStageDone(scanID, "go", 0, true, "not installed")
			}
		})

		// 4. Python 3 stdlib (`inspect`)
		analysis.ResetNativeToolCache()
		pyCount := 0
		pyMods := 0
		if py := analysis.GetPythonDocIndexWithProgress(true, postProgress); py != nil {
			pyCount = py.TotalCount
			pyMods = len(py.Modules)
		}
		a.PostAsync(func() {
			if pyCount > 0 {
				a.applyDocStageDone(scanID, "python", pyCount, false, fmt.Sprintf("%d mods", pyMods))
			} else {
				a.applyDocStageDone(scanID, "python", 0, true, "not installed")
			}
		})

		// 5. C system headers (`/usr/include`)
		cCount := 0
		cHdrs := 0
		if ch := analysis.GetCHeaderIndexWithProgress(true, postProgress); ch != nil {
			cCount = ch.TotalCount
			cHdrs = len(ch.Modules)
		}
		a.PostAsync(func() {
			if cCount > 0 {
				a.applyDocStageDone(scanID, "c", cCount, false, fmt.Sprintf("%d headers", cHdrs))
			} else {
				a.applyDocStageDone(scanID, "c", 0, true, "not installed")
			}
		})

		res := docScanResult{
			scanID:      scanID,
			projIndex:   projIdx,
			projFiles:   projFiles,
			projSyms:    projSyms,
			libHdrCount: libHdrCount,
			libSymCount: libSymCount,
			libSources:  libSources,
			stdDocs:     stdDocs,
			stdStats:    stats,
			pyCount:     pyCount,
			cCount:      cCount,
			elapsed:     time.Since(started),
		}
		a.PostAsync(func() {
			a.applyDocScanComplete(res)
		})
	}()
}

// WaitForDocScan pumps pending async UI events until any running background scan finishes
// (used by tests and synchronous callers). Returns true if scan finished before timeout.
func (a *App) WaitForDocScan(timeout time.Duration) bool {
	if !a.DocScan.Active {
		return true
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for a.DocScan.Active {
		select {
		case ev := <-a.Events:
			if ev != nil {
				ev()
			}
		case <-deadline.C:
			return !a.DocScan.Active
		}
	}
	return true
}

// renderDocScanStatusBadge returns an IntelliJ-style animated background progress bar chip
// for the bottom status bar (clickable via "btn-scan-progress" to reopen the full modal).
// Automatically adapts its bar & stage label width so it ALWAYS stays visible on narrow terminals.
func (a *App) renderDocScanStatusBadge(row, rightEndCol int) string {
	if !a.DocScan.Active || !a.DocScan.Background {
		return ""
	}
	spin := docSpinnerFrames[a.DocScan.SpinnerIdx%len(docSpinnerFrames)]
	miniW := 8
	maxStage := 14
	if a.Cols < 95 {
		miniW = 6
		maxStage = 9
	}
	if a.Cols < 72 {
		miniW = 4
		maxStage = 0
	}
	bar := ui.ProgressBar(a.DocScan.OverallPct, miniW, "\x1b[38;5;81m", "\x1b[38;5;239m")
	stage := strings.TrimSpace(a.DocScan.ActiveStage)
	if maxStage > 0 && len(stage) > maxStage {
		stage = stage[:maxStage]
	}
	var badge string
	if maxStage > 0 && stage != "" {
		badge = fmt.Sprintf("\x1b[1;48;5;237;38;5;81m %s %s %d%% \x1b[48;5;237m%s\x1b[48;5;237m \x1b[0m", spin, stage, a.DocScan.OverallPct, bar)
	} else {
		badge = fmt.Sprintf("\x1b[1;48;5;237;38;5;81m %s %d%% \x1b[48;5;237m%s\x1b[48;5;237m \x1b[0m", spin, a.DocScan.OverallPct, bar)
	}
	if row >= 0 && rightEndCol > 0 {
		w := ui.VisibleWidth(badge)
		startCol := rightEndCol - w
		if startCol >= 0 {
			a.addHitbox(row, startCol, rightEndCol, "btn-scan-progress", "", 0)
		}
	}
	return badge
}

// renderDocScanZenStatus returns a minimal animated background scan indicator for Zen Mode.
func (a *App) renderDocScanZenStatus() string {
	if !a.DocScan.Active || !a.DocScan.Background {
		return ""
	}
	spin := docSpinnerFrames[a.DocScan.SpinnerIdx%len(docSpinnerFrames)]
	return fmt.Sprintf("  \x1b[38;5;81m%s Indexing %s %d%%\x1b[0m", spin, a.DocScan.ActiveStage, a.DocScan.OverallPct)
}

func (a *App) renderDocScanProgressOverlay() string {
	w := minInt(82, a.Cols-4)
	h := 16
	x := maxInt(1, (a.Cols-w)/2)
	y := maxInt(2, (a.Rows-h)/2)

	spin := docSpinnerFrames[a.DocScan.SpinnerIdx%len(docSpinnerFrames)]
	elapsed := time.Since(a.DocScan.StartedAt).Seconds()
	title := fmt.Sprintf(" %s INDEXING PROJECT, LIBRARIES & DOCS · %d%% ", spin, a.DocScan.OverallPct)
	if a.DocScan.OverallPct >= 100 {
		title = " ✓ INDEXING COMPLETE · 100% "
	}

	var out strings.Builder
	ui.RenderModal(&out, x, y, w, h, title, func(innerW, innerH int) []string {
		barW := clampInt(innerW-22, 16, 50)
		barColor := "\x1b[38;5;81m"
		if a.DocScan.OverallPct >= 100 {
			barColor = "\x1b[38;5;114m"
		}
		bar := ui.ProgressBar(a.DocScan.OverallPct, barW, barColor, "\x1b[38;5;239m")
		barLine := fmt.Sprintf(" [%s] \x1b[1;38;5;255m%3d%%\x1b[0m  \x1b[38;5;244m%.1fs\x1b[0m", bar, a.DocScan.OverallPct, elapsed)

		curItem := a.DocScan.CurrentItem
		if len(curItem) > innerW-12 {
			curItem = curItem[:maxInt(0, innerW-15)] + "..."
		}
		rows := []string{
			barLine,
			fmt.Sprintf(" \x1b[38;5;245mActive:\x1b[0m \x1b[38;5;221m%s\x1b[0m  \x1b[38;5;244m(%d symbols indexed)\x1b[0m", curItem, a.DocScan.TotalSymbols),
			ui.HorizontalRule(innerW, ""),
		}

		for _, st := range a.DocScan.Stages {
			var icon, detail string
			switch st.Status {
			case "done":
				icon = "\x1b[1;38;5;114m✓\x1b[0m"
				detail = fmt.Sprintf("\x1b[38;5;114m%d symbols cached\x1b[0m", st.Symbols)
				if st.Total > 0 {
					detail = fmt.Sprintf("\x1b[38;5;114m%d/%d · %d symbols\x1b[0m", st.Current, st.Total, st.Symbols)
				}
			case "scanning":
				icon = "\x1b[1;38;5;81m" + spin + "\x1b[0m"
				it := st.Item
				if len(it) > 22 {
					it = it[:19] + "..."
				}
				detail = fmt.Sprintf("\x1b[38;5;81m%d/%d\x1b[0m  \x1b[38;5;252m%-22s\x1b[0m  \x1b[38;5;244m(%d syms)\x1b[0m", st.Current, st.Total, it, st.Symbols)
			case "skipped":
				icon = "\x1b[38;5;240m–\x1b[0m"
				detail = "\x1b[38;5;240m" + st.Item + "\x1b[0m"
				if st.Item == "" {
					detail = "\x1b[38;5;240mskipped\x1b[0m"
				}
			default:
				icon = "\x1b[38;5;244m○\x1b[0m"
				detail = "\x1b[38;5;244mpending...\x1b[0m"
			}
			rows = append(rows, fmt.Sprintf("  %s  \x1b[1;38;5;255m%-18s\x1b[0m  %s", icon, st.Label, detail))
		}

		for len(rows) < innerH-2 {
			rows = append(rows, "")
		}
		rows = append(rows, ui.HorizontalRule(innerW, ""))

		// IntelliJ-style clickable "In Background" button via ui.Badge
		bgBtn := ui.Badge(" In Background (b / Enter) ", ui.VariantPrimary)
		btnRow := y + 1 + len(rows)
		btnStartCol := x + 2
		btnW := ui.VisibleWidth(bgBtn)
		a.addHitbox(btnRow, btnStartCol, btnStartCol+btnW-1, "btn-scan-bg", "", 0)

		rows = append(rows, " "+bgBtn)
		return rows
	})
	return out.String()
}
