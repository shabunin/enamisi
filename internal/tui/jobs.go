package tui

import (
	"context"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/ui"
)

// BgJob tracks an asynchronous external IDE operation (compile, run, test, flame, debug, shell, format, http)
// so the TUI remains 100% responsive with live status-bar progress and instant cancellation.
type BgJob struct {
	ID         uint64
	Kind       string // "run", "build", "test", "flame", "debug", "shell", "disasm", "format", "http"
	Label      string
	BottomTab  string
	StartedAt  time.Time
	SpinnerIdx int
	Cancel     context.CancelFunc
}

// BgJobRecord preserves recently finished or cancelled background tasks for the expandable Tasks viewer.
type BgJobRecord struct {
	ID         uint64
	Kind       string
	Label      string
	BottomTab  string
	Duration   time.Duration
	FinishedAt time.Time
	Status     string // "done" or "cancelled"
}

// bgTaskViewItem normalizes all concurrent async IDE operations (BgJobs, embedded terminal command, doc scan)
// into a single list for the expandable Background Tasks modal.
type bgTaskViewItem struct {
	Key         string // "job:<id>", "term", "docscan"
	Kind        string
	Label       string
	Detail      string
	BottomTab   string
	StartedAt   time.Time
	SpinnerIdx  int
	Pct         int // -1 for indeterminate, 0..100 for determinate
	Cancellable bool
}

var bgJobSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const maxBgJobHistory = 10

func (a *App) recordBgJobHistory(job *BgJob, status string) {
	if job == nil {
		return
	}
	rec := BgJobRecord{
		ID:         job.ID,
		Kind:       job.Kind,
		Label:      job.Label,
		BottomTab:  job.BottomTab,
		Duration:   time.Since(job.StartedAt),
		FinishedAt: time.Now(),
		Status:     status,
	}
	a.BgJobHistory = append([]BgJobRecord{rec}, a.BgJobHistory...)
	if len(a.BgJobHistory) > maxBgJobHistory {
		a.BgJobHistory = a.BgJobHistory[:maxBgJobHistory]
	}
}

// startBgJob runs work(ctx) in a background goroutine, animating a live progress bar in the status bar,
// and applies the returned UI callback on the UI thread via PostAsync when complete.
// Any already-running job with the same kind is cancelled and replaced cleanly.
func (a *App) startBgJob(kind, label, bottomTab string, work func(ctx context.Context) func()) uint64 {
	// Cancel and remove any prior running job of the same kind so switching modes (e.g. CPU -> Heap) never piles up.
	kept := a.BgJobs[:0]
	for _, j := range a.BgJobs {
		if j.Kind == kind {
			if j.Cancel != nil {
				j.Cancel()
			}
			a.recordBgJobHistory(j, "cancelled")
			continue
		}
		kept = append(kept, j)
	}
	a.BgJobs = kept

	a.bgJobSeq++
	id := a.bgJobSeq
	ctx, cancel := context.WithCancel(context.Background())
	job := &BgJob{
		ID:        id,
		Kind:      kind,
		Label:     label,
		BottomTab: bottomTab,
		StartedAt: time.Now(),
		Cancel:    cancel,
	}
	a.BgJobs = append(a.BgJobs, job)
	a.StatusMsg = fmt.Sprintf("Running %s…", label)
	a.ensureBgJobTicker()

	go func() {
		defer cancel()
		apply := a.runJob(label, ctx, work)
		wasCancelled := ctx.Err() == context.Canceled
		a.PostAsync(func() {
			removed := a.removeBgJob(id)
			if removed == nil {
				// Job was already cancelled or superseded.
				return
			}
			if wasCancelled {
				a.recordBgJobHistory(removed, "cancelled")
			} else {
				a.recordBgJobHistory(removed, "done")
				if apply != nil {
					apply()
				}
				a.noticeOfJob(removed)
			}
			a.Render()
		})
	}()

	return id
}

// runJob runs a job's worker, converting a panic into an error message so the job still finishes.
func (a *App) runJob(label string, ctx context.Context, work func(context.Context) func()) (apply func()) {
	defer func() {
		if r := recover(); r != nil {
			logPath := writeCrashLog(label, r, debug.Stack())
			apply = func() {
				a.panicCount++
				a.StatusMsg = fmt.Sprintf("Internal error in %s (log: %s)", label, logPath)
			}
		}
	}()
	return work(ctx)
}

func (a *App) removeBgJob(id uint64) *BgJob {
	for i, j := range a.BgJobs {
		if j.ID == id {
			a.BgJobs = append(a.BgJobs[:i], a.BgJobs[i+1:]...)
			if len(a.BgJobs) == 0 {
				a.stopBgJobTicker()
			}
			return j
		}
	}
	return nil
}

func (a *App) ensureBgJobTicker() {
	if a.bgTickerStop != nil {
		return
	}
	stopCh := make(chan struct{})
	a.bgTickerStop = stopCh
	every := 150 * time.Millisecond
	if ui.Ink() {
		every = time.Second // such a screen takes a third of that for each step
	}
	go func() {
		tk := time.NewTicker(every)
		defer tk.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-tk.C:
				a.PostAsync(func() {
					if len(a.BgJobs) == 0 {
						a.stopBgJobTicker()
						return
					}
					for _, j := range a.BgJobs {
						j.SpinnerIdx++
					}
					a.Render()
				})
			}
		}
	}()
}

func (a *App) stopBgJobTicker() {
	if a.bgTickerStop != nil {
		close(a.bgTickerStop)
		a.bgTickerStop = nil
	}
}

// StartStatusTicker periodically refreshes system uptime & memory usage in the bottom status bar
// when no faster async spinner ticker is already redrawing the screen.
func (a *App) StartStatusTicker() {
	if a.statusTickerStop != nil {
		return
	}
	// The program is running for real, with an event loop to report to: watch the project.
	a.watching = true
	a.watchProject()
	stopCh := make(chan struct{})
	a.statusTickerStop = stopCh
	go func() {
		tk := time.NewTicker(2 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-tk.C:
				a.PostAsync(func() {
					if !a.InIDE {
						return
					}
					a.currentSysStats()
					a.WriteRecoverySoon()
					if a.pollDiskChanges() {
						a.Render()
						return
					}
					// Avoid redundant full-frame redraws if a faster async ticker is already active.
					if len(a.BgJobs) == 0 && !a.DocScan.Active {
						a.Render()
					}
				})
			}
		}
	}()
}

// StopStatusTicker terminates the background status telemetry refresh loop cleanly.
func (a *App) StopStatusTicker() {
	if a.statusTickerStop != nil {
		close(a.statusTickerStop)
		a.statusTickerStop = nil
	}
	a.watching = false
	a.watcher.Close()
	a.watcher, a.watchedRoot = nil, ""
}

// currentSysStats are the uptime and the memory in use, at most a moment old. On electronic ink they
// are told less often, as each change draws the status bar again.
func (a *App) currentSysStats() platform.SysStats {
	fresh := 1500 * time.Millisecond
	if ui.Ink() {
		fresh = 30 * time.Second
	}
	if a.sysStatsAt.IsZero() || time.Since(a.sysStatsAt) >= fresh {
		if a.StartedAt.IsZero() {
			a.StartedAt = time.Now()
		}
		a.sysStats = platform.ReadSysStats(a.StartedAt)
		a.sysStatsAt = time.Now()
	}
	return a.sysStats
}

// renderSysStatsChip renders live system uptime and memory usage for the bottom status bar.
func (a *App) renderSysStatsChip(compact bool) string {
	st := a.currentSysStats()
	up := platform.FormatUptime(st.Uptime)
	mem := platform.FormatMemUsage(st.MemUsedBytes, st.MemTotalBytes)
	memColor := "\x1b[38;5;114m" // calm green under normal memory pressure
	if st.MemTotalBytes > 0 {
		pct := (st.MemUsedBytes * 100) / st.MemTotalBytes
		if pct >= 85 {
			memColor = "\x1b[1;38;5;203m" // red warning
		} else if pct >= 70 {
			memColor = "\x1b[38;5;214m" // amber caution
		}
	}
	if compact {
		return fmt.Sprintf("\x1b[38;5;81m↑%s\x1b[0m %s%s\x1b[0m", up, memColor, mem)
	}
	return fmt.Sprintf("\x1b[38;5;81m↑ %s\x1b[0m \x1b[38;5;242m·\x1b[0m %s%s\x1b[0m", up, memColor, mem)
}

// activeBgJob returns the running background job matching kind (or nil if none).
func (a *App) activeBgJob(kind string) *BgJob {
	for _, j := range a.BgJobs {
		if j.Kind == kind {
			return j
		}
	}
	return nil
}

// cancelBgJobKind cancels any active background job matching kind.
func (a *App) cancelBgJobKind(kind string) bool {
	for i, j := range a.BgJobs {
		if j.Kind == kind {
			if j.Cancel != nil {
				j.Cancel()
			}
			a.BgJobs = append(a.BgJobs[:i], a.BgJobs[i+1:]...)
			a.recordBgJobHistory(j, "cancelled")
			if len(a.BgJobs) == 0 {
				a.stopBgJobTicker()
			}
			a.StatusMsg = fmt.Sprintf("Cancelled %s", j.Label)
			return true
		}
	}
	return false
}

// ActiveTaskCount returns the total number of running asynchronous IDE operations
// (background jobs + embedded terminal command + background doc scan).
func (a *App) ActiveTaskCount() int {
	n := len(a.BgJobs)
	if a.terminalBusy() {
		n++
	}
	if a.DocScan.Active {
		n++
	}
	return n
}

func (a *App) collectActiveTasks() []bgTaskViewItem {
	var items []bgTaskViewItem
	for _, j := range a.BgJobs {
		items = append(items, bgTaskViewItem{
			Key:         fmt.Sprintf("job:%d", j.ID),
			Kind:        j.Kind,
			Label:       j.Label,
			Detail:      "async job",
			BottomTab:   j.BottomTab,
			StartedAt:   j.StartedAt,
			SpinnerIdx:  j.SpinnerIdx,
			Pct:         -1,
			Cancellable: true,
		})
	}
	if name, since, ok := a.terminalTask(); ok {
		items = append(items, bgTaskViewItem{
			Key:         "term",
			Kind:        "terminal",
			Label:       name,
			Detail:      "in the terminal",
			BottomTab:   "terminal",
			StartedAt:   since,
			Pct:         -1,
			Cancellable: true,
		})
	}
	if a.DocScan.Active {
		stage := a.DocScan.ActiveStage
		if stage == "" {
			stage = "Indexing docs"
		}
		items = append(items, bgTaskViewItem{
			Key:         "docscan",
			Kind:        "scan",
			Label:       stage,
			Detail:      a.DocScan.CurrentItem,
			BottomTab:   "",
			StartedAt:   a.DocScan.StartedAt,
			SpinnerIdx:  a.DocScan.SpinnerIdx,
			Pct:         a.DocScan.OverallPct,
			Cancellable: false,
		})
	}
	return items
}

// CancelBgJobByID cancels and removes a single running background job by ID.
func (a *App) CancelBgJobByID(id uint64) bool {
	removed := a.removeBgJob(id)
	if removed == nil {
		return false
	}
	if removed.Cancel != nil {
		removed.Cancel()
	}
	a.recordBgJobHistory(removed, "cancelled")
	a.StatusMsg = fmt.Sprintf("Cancelled %s", removed.Label)
	return true
}

func (a *App) cancelTaskByKey(key string) bool {
	if strings.HasPrefix(key, "job:") {
		if id, err := strconv.ParseUint(strings.TrimPrefix(key, "job:"), 10, 64); err == nil {
			return a.CancelBgJobByID(id)
		}
		return false
	}
	if key == "term" && a.terminalBusy() {
		a.InterruptTerminal()
		return true
	}
	return false
}

func (a *App) focusTaskByKey(key string) {
	if key == "docscan" {
		if a.DocScan.Active {
			a.FocusDocScanProgress()
		} else {
			a.Overlay = OverlayNone
		}
		return
	}
	if key == "term" {
		a.Overlay = OverlayNone
		a.BottomVisible = true
		a.BottomTab = "terminal"
		a.Focus = "bottom"
		return
	}
	if strings.HasPrefix(key, "job:") {
		if id, err := strconv.ParseUint(strings.TrimPrefix(key, "job:"), 10, 64); err == nil {
			for _, j := range a.BgJobs {
				if j.ID == id {
					a.Overlay = OverlayNone
					if j.BottomTab != "" {
						a.BottomVisible = true
						a.BottomTab = j.BottomTab
						a.Focus = "bottom"
					}
					return
				}
			}
		}
	}
}

// CancelBgJobs cancels every active background job and stops the animation ticker.
func (a *App) CancelBgJobs() int {
	n := len(a.BgJobs)
	if n == 0 {
		return 0
	}
	for _, j := range a.BgJobs {
		if j.Cancel != nil {
			j.Cancel()
		}
		a.recordBgJobHistory(j, "cancelled")
	}
	a.BgJobs = nil
	a.stopBgJobTicker()
	a.StatusMsg = fmt.Sprintf("Cancelled %d background task(s)", n)
	return n
}

// OpenBgTasks toggles the Background Tasks tiled pane in the i3 WMTree (:tasks or status-bar ▲ Tasks button).
func (a *App) OpenBgTasks() {
	a.ZenMode = false
	a.Overlay = OverlayNone
	a.PendingLeader = ""
	a.ensureWM()
	if a.TasksOpen {
		a.WMClosePane("tasks")
		return
	}
	a.TasksOpen = true
	a.BgTasksIdx = 0
	node := a.insertTasksIntoWM()
	if node != nil {
		a.focusWMNode(node)
	} else {
		a.Focus = "tasks"
	}
	a.StatusMsg = "Tasks"
}

// WaitForBgJobs drains app.Events until all running background jobs complete or timeout expires.
func (a *App) WaitForBgJobs(timeout time.Duration) bool {
	if len(a.BgJobs) == 0 {
		return true
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for len(a.BgJobs) > 0 {
		select {
		case ev := <-a.Events:
			if ev != nil {
				ev()
			}
		case <-deadline.C:
			return len(a.BgJobs) == 0
		}
	}
	return true
}

func formatElapsedCompact(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int(d.Seconds())
	if secs < 1 {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	return fmt.Sprintf("%dm%02ds", secs/60, secs%60)
}

// renderBgJobsStatusBadge renders the active async task progress indicator, the separate clickable
// expand-tasks button (▲ Tasks(N) / ▼ Tasks(N)), and the ✕ cancel button flush-aligned to rightEndCol.
func (a *App) renderBgJobsStatusBadge(row, rightEndCol int) string {
	activeCount := a.ActiveTaskCount()
	arrow := "▲"
	if a.TasksOpen {
		arrow = "▼"
	}
	if activeCount == 0 {
		// When idle, show a compact clickable ▲ Tasks button on roomy terminals (or whenever open/history exists)
		if !a.TasksOpen && a.Cols < 84 && len(a.BgJobHistory) == 0 {
			return ""
		}
		lbl := arrow + " Tasks"
		if a.Cols < 96 {
			lbl = arrow
		}
		var expandChip string
		if a.TasksOpen {
			expandChip = ui.Badge(lbl, ui.VariantAccent)
		} else {
			expandChip = fmt.Sprintf("\x1b[48;5;237;38;5;250m %s \x1b[0m", lbl)
		}
		if row >= 0 && rightEndCol > 0 {
			w := ui.VisibleWidth(expandChip)
			start := rightEndCol - w
			if start >= 0 {
				a.addHitbox(row, start, rightEndCol-1, "btn-tasks-expand", "", 0)
			}
		}
		return expandChip
	}

	barW := 7
	maxLbl := 14
	if a.Cols < 115 {
		barW = 5
		maxLbl = 10
	}
	if a.Cols < 88 {
		barW = 4
		maxLbl = 0
	}

	var mainChip string
	mainKind := ""
	mainPayload := ""
	termName, termSince, termBusy := a.terminalTask()
	canCancel := len(a.BgJobs) > 0 || termBusy

	switch {
	case len(a.BgJobs) > 0:
		job := a.BgJobs[len(a.BgJobs)-1]
		spin := bgJobSpinnerFrames[job.SpinnerIdx%len(bgJobSpinnerFrames)]
		elapsed := formatElapsedCompact(time.Since(job.StartedAt))
		bar := ui.IndeterminateProgressBar(job.SpinnerIdx, barW, "\x1b[38;5;214m", "\x1b[38;5;239m")
		lbl := strings.TrimSpace(job.Label)
		if maxLbl > 0 && len(lbl) > maxLbl {
			lbl = lbl[:maxLbl-1] + "…"
		}
		if maxLbl > 0 && lbl != "" {
			mainChip = fmt.Sprintf("\x1b[1;48;5;237;38;5;214m %s %s %s \x1b[48;5;237m%s\x1b[48;5;237m \x1b[0m", spin, lbl, elapsed, bar)
		} else {
			mainChip = fmt.Sprintf("\x1b[1;48;5;237;38;5;214m %s %s \x1b[48;5;237m%s\x1b[48;5;237m \x1b[0m", spin, elapsed, bar)
		}
		if job.BottomTab != "" {
			mainKind = "btn-job-focus"
			mainPayload = job.BottomTab
		} else {
			mainKind = "btn-tasks-expand"
		}
	case a.DocScan.Active:
		spin := docSpinnerFrames[a.DocScan.SpinnerIdx%len(docSpinnerFrames)]
		bar := ui.ProgressBar(a.DocScan.OverallPct, barW, "\x1b[38;5;81m", "\x1b[38;5;239m")
		stage := strings.TrimSpace(a.DocScan.ActiveStage)
		if maxLbl > 0 && len(stage) > maxLbl {
			stage = stage[:maxLbl-1] + "…"
		}
		if maxLbl > 0 && stage != "" {
			mainChip = fmt.Sprintf("\x1b[1;48;5;237;38;5;81m %s %s %d%% \x1b[48;5;237m%s\x1b[48;5;237m \x1b[0m", spin, stage, a.DocScan.OverallPct, bar)
		} else {
			mainChip = fmt.Sprintf("\x1b[1;48;5;237;38;5;81m %s %d%% \x1b[48;5;237m%s\x1b[48;5;237m \x1b[0m", spin, a.DocScan.OverallPct, bar)
		}
		mainKind = "btn-scan-progress"
	case termBusy:
		elapsed := formatElapsedCompact(time.Since(termSince))
		lbl := termName
		if maxLbl > 0 && len(lbl) > maxLbl {
			lbl = lbl[:maxLbl-1] + "…"
		}
		if maxLbl > 0 && lbl != "" {
			mainChip = fmt.Sprintf("\x1b[1;48;5;237;38;5;81m ▸ %s %s \x1b[0m", lbl, elapsed)
		} else {
			mainChip = fmt.Sprintf("\x1b[1;48;5;237;38;5;81m ▸ %s \x1b[0m", elapsed)
		}
		mainKind = "btn-job-focus"
		mainPayload = "terminal"
	}

	// Separate clickable button to expand/collapse the tiled Background Tasks pane
	expandLabel := fmt.Sprintf("%s Tasks(%d)", arrow, activeCount)
	if a.Cols < 104 {
		expandLabel = fmt.Sprintf("%s %d", arrow, activeCount)
	}
	expandChip := ui.Badge(expandLabel, ui.VariantPrimary)

	cancelChip := ""
	if canCancel {
		cancelChip = "\x1b[1;48;5;52;38;5;210m ✕ \x1b[0m"
	}

	badge := mainChip + expandChip + cancelChip

	if row >= 0 && rightEndCol > 0 {
		cursor := rightEndCol
		if cancelChip != "" {
			cw := ui.VisibleWidth(cancelChip)
			if cursor-cw >= 0 {
				a.addHitbox(row, cursor-cw, cursor-1, "btn-cancel-jobs", "", 0)
			}
			cursor -= cw
		}
		ew := ui.VisibleWidth(expandChip)
		if cursor-ew >= 0 {
			a.addHitbox(row, cursor-ew, cursor-1, "btn-tasks-expand", "", 0)
		}
		cursor -= ew
		mw := ui.VisibleWidth(mainChip)
		if cursor-mw >= 0 && mainKind != "" {
			a.addHitbox(row, cursor-mw, cursor-1, mainKind, mainPayload, 0)
		}
	}
	return badge
}

// renderBgJobsZenStatus renders a compact live progress indicator for Zen Mode.
func (a *App) renderBgJobsZenStatus() string {
	if len(a.BgJobs) == 0 {
		return ""
	}
	job := a.BgJobs[len(a.BgJobs)-1]
	spin := bgJobSpinnerFrames[job.SpinnerIdx%len(bgJobSpinnerFrames)]
	bar := ui.IndeterminateProgressBar(job.SpinnerIdx, 6, "\x1b[38;5;214m", "\x1b[38;5;239m")
	extra := ""
	if n := a.ActiveTaskCount(); n > 1 {
		extra = fmt.Sprintf(" (+%d)", n-1)
	}
	return fmt.Sprintf("  \x1b[38;5;214m%s %s%s %s\x1b[0m %s", spin, job.Label, extra, formatElapsedCompact(time.Since(job.StartedAt)), bar)
}

// renderBgJobPanelBanner renders a crisp live-progress row inside a bottom panel while its async job is running.
func (a *App) renderBgJobPanelBanner(job *BgJob) string {
	if job == nil {
		return ""
	}
	spin := bgJobSpinnerFrames[job.SpinnerIdx%len(bgJobSpinnerFrames)]
	bar := ui.IndeterminateProgressBar(job.SpinnerIdx, 12, "\x1b[38;5;214m", "\x1b[38;5;239m")
	return fmt.Sprintf(" \x1b[1;38;5;214m%s %s\x1b[0m %s \x1b[38;5;245m%s\x1b[0m",
		spin, job.Label, bar, formatElapsedCompact(time.Since(job.StartedAt)))
}

// handleTasksPanelKey handles keyboard input when the tiled/floating Background Tasks pane has focus.
func (a *App) handleTasksPanelKey(raw string) {
	if a.PendingLeader == "space" {
		a.PendingLeader = ""
		a.dispatchSpaceLeader(raw)
		return
	}
	tasks := a.collectActiveTasks()
	switch raw {
	case " ":
		a.PendingLeader = "space"
	case ":":
		a.OpenCommandMenu()
	case "F":
		a.ActivateVimperator()
	case "\x1b":
		a.Focus = "editor"
		if a.WM != nil {
			if n := a.WM.FindByPaneID(editorPaneID(a.ActiveWinID)); n != nil {
				a.WM.Focus(n)
			}
		}
		a.StatusMsg = "Focused Editor"
	case "q":
		a.WMClosePane("tasks")
	case "f":
		a.WMToggleFloating("tasks")
	case "m":
		a.ToggleMaximizePanel("tasks")
	case "j", "\x1b[B":
		if len(tasks) > 0 {
			a.BgTasksIdx = (a.BgTasksIdx + 1) % len(tasks)
		}
	case "k", "\x1b[A":
		if len(tasks) > 0 {
			a.BgTasksIdx = (a.BgTasksIdx - 1 + len(tasks)) % len(tasks)
		}
	case "\r", "\n":
		if len(tasks) > 0 {
			idx := clampInt(a.BgTasksIdx, 0, len(tasks)-1)
			a.focusTaskByKey(tasks[idx].Key)
		}
	case "x", "d":
		if len(tasks) > 0 {
			idx := clampInt(a.BgTasksIdx, 0, len(tasks)-1)
			if !a.cancelTaskByKey(tasks[idx].Key) {
				a.StatusMsg = "Selected task cannot be cancelled individually"
			}
		}
	case "X":
		n := a.CancelBgJobs()
		if a.terminalBusy() {
			a.InterruptTerminal()
			n++
		}
		if n == 0 {
			a.StatusMsg = "No cancellable tasks running"
		}
	case "c":
		a.BgJobHistory = nil
		a.StatusMsg = "Cleared completed task history"
	case "+", ">":
		a.ResizeSplit(0.08)
	case "-", "<":
		a.ResizeSplit(-0.08)
	case "=":
		a.ResizeSplit(0)
	}
}

func (a *App) handleBgTasksKey(raw string) {
	a.handleTasksPanelKey(raw)
}

func (a *App) handleBgTasksHitbox(hb Hitbox) bool {
	switch hb.Kind {
	case "tasks-select":
		a.Focus = "tasks"
		a.BgTasksIdx = hb.Line
		return true
	case "tasks-view":
		a.focusTaskByKey(hb.Payload)
		return true
	case "tasks-cancel-one":
		a.Focus = "tasks"
		a.cancelTaskByKey(hb.Payload)
		return true
	case "tasks-act":
		switch hb.Payload {
		case "focus":
			tasks := a.collectActiveTasks()
			if len(tasks) > 0 {
				idx := clampInt(a.BgTasksIdx, 0, len(tasks)-1)
				a.focusTaskByKey(tasks[idx].Key)
			}
		case "cancel-selected":
			tasks := a.collectActiveTasks()
			if len(tasks) > 0 {
				idx := clampInt(a.BgTasksIdx, 0, len(tasks)-1)
				a.cancelTaskByKey(tasks[idx].Key)
			}
		case "cancel-all":
			a.CancelBgJobs()
			if a.terminalBusy() {
				a.InterruptTerminal()
			}
		case "clear-history":
			a.BgJobHistory = nil
			a.StatusMsg = "Cleared completed task history"
		case "float":
			a.WMToggleFloating("tasks")
		case "close":
			a.WMClosePane("tasks")
		}
		return true
	default:
		return false
	}
}

// renderTasksPane renders Background Tasks as a first-class tiled (or floating) pane inside the i3 WMTree.
// Because it renders strictly inside r via ui.Canvas, 150ms async updates are completely glitch-free.
func (a *App) renderTasksPane(r Rect) []string {
	if r.W < 8 || r.H < 4 {
		return make([]string, maxInt(0, r.H))
	}
	th := currentTheme()
	focused := a.Focus == "tasks"
	isFloat := a.WM != nil && a.WM.IsFloating(a.WM.FindByPaneID("tasks"))
	border := th.BorderInactive
	if focused {
		if a.isWindowMode() {
			border = "\x1b[38;5;81m"
		} else {
			border = th.BorderActive
		}
	} else if isFloat {
		border = th.Accent
	}

	tasks := a.collectActiveTasks()
	if len(tasks) > 0 {
		a.BgTasksIdx = clampInt(a.BgTasksIdx, 0, len(tasks)-1)
	} else {
		a.BgTasksIdx = 0
	}

	// Title bar (uses crisp 1-cell ◆ icon so border width is always exact)
	titlePlain := fmt.Sprintf("◆ TASKS (%d)", len(tasks))
	var titleStyled string
	if focused {
		titleStyled = ui.Badge(titlePlain, ui.VariantPrimary)
	} else {
		titleStyled = fmt.Sprintf(" \x1b[1;38;5;214m%s\x1b[0m ", titlePlain)
	}
	if hintLbl, ok := a.uiHintFor("panel-focus", "tasks"); ok {
		titleStyled = a.formatHintBadge(hintLbl, false) + fmt.Sprintf("\x1b[1;48;5;53;38;5;231m %s \x1b[0m", titlePlain)
	}

	// Unified window title-bar controls: [⤢] [×]
	rightBadge := a.windowRightControls("tasks", "tasks", "wm-close", "tasks", r.Y, r.X, r.W)
	titleW := minInt(ui.VisibleWidth(titleStyled), maxInt(1, r.W-5-ui.VisibleWidth(rightBadge)))
	a.addHitbox(r.Y, r.X+2, r.X+2+titleW-1, "panel-focus", "tasks", 0)

	lines := make([]string, 0, r.H)
	lines = append(lines, ui.BoxTopWithRight(titleStyled, rightBadge, r.W, border))

	innerW := r.W - 2
	innerH := r.H - 2
	body := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: innerW, H: innerH}
	var bodyRows []string

	// Row 0: System telemetry summary
	st := a.currentSysStats()
	bodyRows = append(bodyRows, fmt.Sprintf(" \x1b[38;5;81m↑ %s\x1b[0m \x1b[38;5;242m·\x1b[0m \x1b[38;5;114m%s\x1b[0m \x1b[38;5;242m·\x1b[0m \x1b[38;5;245mActive:\x1b[0m \x1b[1;38;5;214m%d\x1b[0m \x1b[38;5;245mDone:\x1b[0m \x1b[38;5;252m%d\x1b[0m",
		platform.FormatUptime(st.Uptime),
		platform.FormatMemUsage(st.MemUsedBytes, st.MemTotalBytes),
		len(tasks),
		len(a.BgJobHistory),
	))

	// Reserve 1 bottom row for interactive toolbar when height allows
	hasToolbar := innerH >= 5
	contentLimit := innerH
	if hasToolbar {
		contentLimit = innerH - 1
	}

	// Active tasks section
	if len(tasks) == 0 {
		if len(bodyRows) < contentLimit {
			bodyRows = append(bodyRows, " \x1b[38;5;245mNo background operations running.\x1b[0m")
		}
		if len(bodyRows) < contentLimit {
			bodyRows = append(bodyRows, " \x1b[38;5;244mRun :run, :test, :bench, :race, :flame, or :make.\x1b[0m")
		}
	} else {
		barW := 8
		if innerW < 52 {
			barW = 5
		}
		if innerW < 38 {
			barW = 3
		}
		for i, t := range tasks {
			if len(bodyRows) >= contentLimit {
				break
			}
			rowScreenY := body.Y + len(bodyRows)
			sel := i == a.BgTasksIdx
			spin := bgJobSpinnerFrames[t.SpinnerIdx%len(bgJobSpinnerFrames)]
			elapsed := formatElapsedCompact(time.Since(t.StartedAt))
			var bar string
			if t.Pct >= 0 {
				bar = ui.ProgressBar(t.Pct, barW, "\x1b[38;5;81m", "\x1b[38;5;239m") + fmt.Sprintf(" %d%%", t.Pct)
			} else {
				bar = ui.IndeterminateProgressBar(t.SpinnerIdx, barW, "\x1b[38;5;214m", "\x1b[38;5;239m")
			}

			viewBtn := ui.Badge("View", ui.VariantAccent)
			cancelBtn := ""
			if t.Cancellable {
				cancelBtn = "\x1b[1;48;5;52;38;5;210m ✕ \x1b[0m"
			}
			rightBtns := viewBtn
			if cancelBtn != "" {
				rightBtns += " " + cancelBtn
			}
			if innerW < 42 {
				// Compact buttons on narrow panes
				viewBtn = "\x1b[1;48;5;24;38;5;231m ↵ \x1b[0m"
				rightBtns = viewBtn
				if cancelBtn != "" {
					rightBtns += " " + cancelBtn
				}
			}
			rightW := ui.VisibleWidth(rightBtns) + 1
			leftRoom := maxInt(8, innerW-rightW-1)

			prefix := " "
			if sel && focused {
				prefix = "\x1b[1;38;5;220m▸\x1b[0m"
			} else if sel {
				prefix = "\x1b[38;5;81m▸\x1b[0m"
			}
			lbl := t.Label
			if lbl == "" {
				lbl = t.Kind
			}
			leftPart := fmt.Sprintf("%s\x1b[1;38;5;214m%s\x1b[0m \x1b[1;38;5;255m%s\x1b[0m %s \x1b[38;5;245m%s\x1b[0m",
				prefix, spin, lbl, bar, elapsed)
			leftFit := ui.FitANSI(leftPart, leftRoom)

			a.addHitbox(rowScreenY, body.X, body.X+leftRoom-1, "tasks-select", t.Key, i)
			btnCol := body.X + leftRoom + 1
			vw := ui.VisibleWidth(viewBtn)
			a.addHitbox(rowScreenY, btnCol, btnCol+vw-1, "tasks-view", t.Key, i)
			if cancelBtn != "" {
				cCol := btnCol + vw + 1
				cw := ui.VisibleWidth(cancelBtn)
				a.addHitbox(rowScreenY, cCol, cCol+cw-1, "tasks-cancel-one", t.Key, i)
			}
			bodyRows = append(bodyRows, leftFit+" "+rightBtns)
		}
	}

	// Recent history section if vertical room remains
	if len(bodyRows)+1 < contentLimit && len(a.BgJobHistory) > 0 {
		bodyRows = append(bodyRows, fmt.Sprintf(" \x1b[38;5;244m─ Recent (%d) ─\x1b[0m", len(a.BgJobHistory)))
		for _, rec := range a.BgJobHistory {
			if len(bodyRows) >= contentLimit {
				break
			}
			icon := "\x1b[1;38;5;114m✓\x1b[0m"
			if rec.Status == "cancelled" {
				icon = "\x1b[1;38;5;203m✕\x1b[0m"
			}
			bodyRows = append(bodyRows, fmt.Sprintf(" %s \x1b[38;5;250m%s\x1b[0m \x1b[38;5;244m(%s · %s ago)\x1b[0m",
				icon, rec.Label, formatElapsedCompact(rec.Duration), formatElapsedCompact(time.Since(rec.FinishedAt))))
		}
	}

	for len(bodyRows) < contentLimit {
		bodyRows = append(bodyRows, "")
	}

	if hasToolbar {
		tbRow := body.Y + len(bodyRows)
		btns := []ui.ButtonSpec{
			{Label: "↵ Focus", ShortLabel: "↵", Kind: "tasks-act", Payload: "focus", Variant: ui.VariantAccent, Pad: true},
			{Label: "x Stop", ShortLabel: "x", Kind: "tasks-act", Payload: "cancel-selected", Variant: ui.VariantWarning, Pad: true},
			{Label: "X All", ShortLabel: "X", Kind: "tasks-act", Payload: "cancel-all", Variant: ui.VariantDanger, Pad: true},
		}
		tb, _ := ui.RenderToolbar(tbRow, body.X+1, body.X+innerW-1, btns, innerW < 42, false, a.addHitbox)
		bodyRows = append(bodyRows, " "+tb)
	}

	for i := 0; i < innerH; i++ {
		ln := ""
		if i < len(bodyRows) {
			ln = bodyRows[i]
		}
		lines = append(lines, ui.BoxRow(ln, r.W, border))
	}

	lines = append(lines, ui.BoxBottom("", r.W, border))
	return lines
}

func (a *App) renderBgTasksOverlay() string {
	return ""
}
