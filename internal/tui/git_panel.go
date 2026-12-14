package tui

import (
	"fmt"
	"path"
	"strings"

	"charm-ide/internal/ui"
	"charm-ide/internal/vcs"
)

const (
	gitTabChanges  = 0
	gitTabBranches = 1
	gitTabLog      = 2
	gitTabStash    = 3
)

// GitPanelState holds all live state for the docked IntelliJ-style Git left panel
// as well as the cached repository summary rendered in the status bar.
type GitPanelState struct {
	Status             vcs.GitRepoStatus
	Tab                int
	Idx                int
	ListScroll         int
	Branches           []vcs.GitBranch
	Commits            []vcs.GitCommitEntry
	Stashes            []vcs.GitStashEntry
	DiffLines          []string
	DiffScroll         int
	StagedView         bool
	HunkMode           bool
	Hunks              []vcs.GitDiffHunk
	HunkIdx            int
	PromptMode         string // "", "commit", "amend", "branch", "stash", "discard", "delete-branch", "drop-stash"
	PromptInput        string
	PromptTarget       string // branch or stash a yes/no prompt is about
	PanelW             int    // how wide the panel was drawn last
	LastNotice         string
	LastError          string
	DividerRow         int // screen row of DIFF divider (for independent mouse wheel scrolling)
	SideBySideSplitCol int // > 0 when maximized/wide side-by-side layout is active
}

// refreshGitSummary queries real `git status --porcelain=v2 --branch` for the workspace
// so the status bar branch badge stays accurate after saves, workspace loads, and Git commands.
func (a *App) refreshGitSummary() {
	if a.FS == nil || !a.FS.IsOS() || a.ProjectRoot == "" {
		a.Git.Status = vcs.GitRepoStatus{GitInstalled: vcs.GitAvailable()}
		a.clampGitSelection()
		return
	}
	a.Git.Status = vcs.GitStatus(a.ProjectRoot)
	a.clampGitSelection()
}

// refreshGitPanelData refreshes status, branches, log, stashes, and the active preview diff.
func (a *App) refreshGitPanelData() {
	a.refreshGitSummary()
	if !a.Git.Status.InRepo {
		a.Git.Branches = nil
		a.Git.Commits = nil
		a.Git.Stashes = nil
		a.Git.DiffLines = nil
		a.Git.Hunks = nil
		a.Git.HunkMode = false
		return
	}
	root := a.Git.Status.RepoRoot
	a.Git.Branches = vcs.GitBranches(root)
	a.Git.Commits = vcs.GitLog(root, 40)
	a.Git.Stashes = vcs.GitStashList(root)
	a.clampGitSelection()
	a.refreshGitPreview()
}

func (a *App) gitCurrentListLen() int {
	switch a.Git.Tab {
	case gitTabChanges:
		return len(a.Git.Status.Files)
	case gitTabBranches:
		return len(a.Git.Branches)
	case gitTabLog:
		return len(a.Git.Commits)
	case gitTabStash:
		return len(a.Git.Stashes)
	default:
		return 0
	}
}

func (a *App) clampGitSelection() {
	n := a.gitCurrentListLen()
	if n == 0 {
		a.Git.Idx = 0
		a.Git.ListScroll = 0
		return
	}
	if a.Git.Idx >= n {
		a.Git.Idx = n - 1
	}
	if a.Git.Idx < 0 {
		a.Git.Idx = 0
	}
}

func (a *App) refreshGitPreview() {
	a.Git.DiffScroll = 0
	a.Git.Hunks = nil
	if !a.Git.Status.InRepo {
		a.Git.DiffLines = nil
		return
	}
	a.clampGitSelection()
	root := a.Git.Status.RepoRoot
	switch a.Git.Tab {
	case gitTabChanges:
		if len(a.Git.Status.Files) == 0 {
			a.Git.DiffLines = []string{
				"✓ Working tree clean.",
				"",
				"Click tabs above or press:",
				"  2  Branches · 3  Log · 4  Stash",
				"  F  Fetch · P  Pull · >  Push",
			}
			a.Git.HunkMode = false
			return
		}
		f := a.Git.Status.Files[a.Git.Idx]
		a.Git.DiffLines = vcs.GitDiffForFile(root, f, a.Git.StagedView)
		if !f.Untracked {
			a.Git.Hunks = vcs.GitParseHunks(a.Git.DiffLines)
		}
		if len(a.Git.Hunks) == 0 {
			a.Git.HunkMode = false
			a.Git.HunkIdx = 0
		} else if a.Git.HunkIdx >= len(a.Git.Hunks) {
			a.Git.HunkIdx = len(a.Git.Hunks) - 1
		}
	case gitTabBranches:
		if len(a.Git.Branches) == 0 {
			a.Git.DiffLines = []string{"(no local branches yet — make an initial commit first)"}
			return
		}
		b := a.Git.Branches[a.Git.Idx]
		if b.Hash != "" {
			a.Git.DiffLines = vcs.GitShowCommit(root, b.Hash)
		} else {
			a.Git.DiffLines = []string{"Branch: " + b.Name}
		}
	case gitTabLog:
		if len(a.Git.Commits) == 0 {
			a.Git.DiffLines = []string{"(no commits in repository yet)"}
			return
		}
		c := a.Git.Commits[a.Git.Idx]
		a.Git.DiffLines = vcs.GitShowCommit(root, c.Hash)
	case gitTabStash:
		if len(a.Git.Stashes) == 0 {
			a.Git.DiffLines = []string{"(no stashes — click [+Stash] or press z)"}
			return
		}
		s := a.Git.Stashes[a.Git.Idx]
		a.Git.DiffLines = vcs.GitShowStash(root, s.Ref)
	}
}

// OpenGitPanel docks and focuses the IntelliJ-style Git left side panel (`:git`, `:gs`, `Space G`,
// or clicking the status bar branch badge / `⎇ GIT` sidebar tab).
func (a *App) OpenGitPanel(initialTab int) {
	if initialTab < gitTabChanges || initialTab > gitTabStash {
		initialTab = gitTabChanges
	}
	a.ZenMode = false
	a.Overlay = OverlayNone
	a.HelixLeader = ""
	a.PanelPendingG = false
	if a.MaximizedPanel != "" && a.MaximizedPanel != "explorer" {
		a.MaximizedPanel = ""
	}
	a.SidebarVisible = true
	a.SidebarTab = "git"
	a.Focus = "git"

	a.Git.Tab = initialTab
	a.Git.Idx = 0
	a.Git.ListScroll = 0
	a.Git.DiffScroll = 0
	a.Git.PromptMode = ""
	a.Git.PromptInput = ""
	a.Git.HunkMode = false
	a.Git.LastError = ""
	a.Git.LastNotice = ""
	a.refreshGitPanelData()

	if !a.Git.Status.GitInstalled {
		a.StatusMsg = "git binary not found in PATH — install git (e.g. apk add git)"
	} else if !a.Git.Status.InRepo {
		a.StatusMsg = "Not a Git repo — click [git init] or press I in the Git panel"
	} else {
		a.StatusMsg = fmt.Sprintf("Git Panel (%s · +%d staged · ~%d unstaged) — click checkboxes/buttons, m max, +/- resize, Esc editor",
			a.Git.Status.Branch, a.Git.Status.StagedCount(), a.Git.Status.UnstagedCount())
	}
}

// HandleGitExCommand dispatches `:git [subcommand ...]` Ex commands with real git execution.
func (a *App) HandleGitExCommand(rawArg string) {
	arg := strings.TrimSpace(rawArg)
	if arg == "" || strings.EqualFold(arg, "status") || strings.EqualFold(arg, "ui") {
		a.OpenGitPanel(gitTabChanges)
		return
	}
	parts := strings.Fields(arg)
	sub := strings.ToLower(parts[0])
	rest := strings.TrimSpace(strings.TrimPrefix(arg, parts[0]))

	switch sub {
	case "blame":
		a.ToggleGitBlame()
	case "diff":
		a.ShowGitDiff()
	case "init":
		if !a.FS.IsOS() {
			a.StatusMsg = "git init requires an OS filesystem workspace"
			return
		}
		out, err := vcs.GitInit(a.ProjectRoot)
		if err != nil {
			a.StatusMsg = "git init failed: " + err.Error()
			return
		}
		a.refreshGitSummary()
		a.StatusMsg = "git init ✓ " + out
		a.OpenGitPanel(gitTabChanges)
	case "stage", "add":
		a.refreshGitSummary()
		if !a.Git.Status.InRepo {
			a.StatusMsg = "Not in a Git repository"
			return
		}
		if rest == "" || rest == "." || rest == "-A" || rest == "all" {
			if err := vcs.GitStageAll(a.Git.Status.RepoRoot); err != nil {
				a.StatusMsg = "git add failed: " + err.Error()
				return
			}
			a.refreshGitPanelData()
			a.StatusMsg = fmt.Sprintf("Staged all changes (%d staged)", a.Git.Status.StagedCount())
		} else {
			if err := vcs.GitStageFile(a.Git.Status.RepoRoot, rest); err != nil {
				a.StatusMsg = "git add failed: " + err.Error()
				return
			}
			a.refreshGitPanelData()
			a.StatusMsg = "Staged " + rest
		}
	case "unstage", "reset":
		a.refreshGitSummary()
		if !a.Git.Status.InRepo {
			a.StatusMsg = "Not in a Git repository"
			return
		}
		if rest == "" || rest == "all" {
			if err := vcs.GitUnstageAll(a.Git.Status.RepoRoot); err != nil {
				a.StatusMsg = "git unstage failed: " + err.Error()
				return
			}
			a.refreshGitPanelData()
			a.StatusMsg = "Unstaged all changes"
		} else {
			if err := vcs.GitUnstageFile(a.Git.Status.RepoRoot, rest); err != nil {
				a.StatusMsg = "git unstage failed: " + err.Error()
				return
			}
			a.refreshGitPanelData()
			a.StatusMsg = "Unstaged " + rest
		}
	case "commit":
		a.refreshGitSummary()
		if !a.Git.Status.InRepo {
			a.StatusMsg = "Not in a Git repository"
			return
		}
		if rest == "" {
			a.OpenGitPanel(gitTabChanges)
			a.Git.PromptMode = "commit"
			a.Git.PromptInput = ""
			return
		}
		a.gitCommit(rest, false)
	case "branch", "branches":
		if rest == "" {
			a.OpenGitPanel(gitTabBranches)
			return
		}
		a.refreshGitSummary()
		if !a.Git.Status.InRepo {
			a.StatusMsg = "Not in a Git repository"
			return
		}
		if _, err := vcs.GitCreateBranch(a.Git.Status.RepoRoot, rest); err != nil {
			a.StatusMsg = "git branch failed: " + err.Error()
			return
		}
		a.refreshGitPanelData()
		a.StatusMsg = "Switched to new branch " + rest
	case "checkout", "co", "switch":
		if rest == "" {
			a.OpenGitPanel(gitTabBranches)
			return
		}
		a.refreshGitSummary()
		if !a.Git.Status.InRepo {
			a.StatusMsg = "Not in a Git repository"
			return
		}
		a.gitCheckout(rest)
	case "log", "history":
		a.OpenGitPanel(gitTabLog)
	case "stash":
		if rest == "" {
			a.OpenGitPanel(gitTabStash)
			return
		}
		a.refreshGitSummary()
		if !a.Git.Status.InRepo {
			a.StatusMsg = "Not in a Git repository"
			return
		}
		switch op := strings.ToLower(rest); op {
		case "pop", "apply":
			a.gitStashAction(op, "")
		case "drop":
			a.OpenGitPanel(gitTabStash)
			if len(a.Git.Stashes) > 0 {
				a.gitAsk("drop-stash", a.Git.Stashes[0].Ref)
			} else {
				a.gitFail("No stashes")
			}
		default:
			a.gitStashPush(rest)
		}
	case "fetch", "pull", "push":
		a.runGitSync(sub)
	default:
		a.OpenGitPanel(gitTabChanges)
	}
}

func (a *App) runGitSync(op string) {
	a.refreshGitSummary()
	if !a.Git.Status.InRepo {
		a.gitFail("Not inside a Git repository")
		return
	}
	if op == "pull" && a.gitBlockedByUnsaved("pulling") {
		return
	}
	root := a.Git.Status.RepoRoot
	var lines []string
	a.runGitOp(op, func() (string, error) {
		out, summary, err := vcs.GitSync(root, op)
		lines = out
		if err != nil {
			return "", fmt.Errorf("%s", summary)
		}
		return summary, nil
	}, func(summary string, err error) {
		a.OutputLines = append([]string{"⎇ git " + op}, lines...)
		if op == "pull" {
			a.reloadOpenBuffersFromDisk()
			a.RefreshWorkspace()
		} else {
			a.refreshGitSummary()
		}
		if a.SidebarTab == "git" {
			a.refreshGitPanelData()
		}
		if err != nil {
			a.gitFail(err.Error())
		} else {
			a.gitOK(summary)
		}
	})
}

func (a *App) gitCommit(msg string, amend bool) {
	root := a.Git.Status.RepoRoot
	verb, word := "commit", "Committed"
	if amend {
		verb, word = "amend", "Amended"
	}
	a.runGitOp(verb, func() (string, error) {
		return vcs.GitCommit(root, msg, amend)
	}, func(out string, err error) {
		a.gitAfter("git "+verb, err, word+" ✓ "+out, false)
		if err != nil {
			a.OutputLines = append([]string{"⎇ git " + verb}, strings.Split(err.Error(), "\n")...)
			if !amend { // keep the message so it need not be retyped
				a.Git.PromptMode, a.Git.PromptInput = "commit", msg
			}
		}
	})
}

func (a *App) gitCheckout(name string) {
	if a.gitBlockedByUnsaved("switching branches") {
		return
	}
	root := a.Git.Status.RepoRoot
	a.runGitOp("checkout", func() (string, error) {
		return vcs.GitCheckoutBranch(root, name)
	}, func(_ string, err error) {
		a.gitAfter("git checkout", err, "Switched to "+name+" ✓", true)
	})
}

func (a *App) gitStashPush(msg string) {
	if a.gitBlockedByUnsaved("stashing") {
		return
	}
	root := a.Git.Status.RepoRoot
	a.runGitOp("stash", func() (string, error) {
		return vcs.GitStashPush(root, msg)
	}, func(out string, err error) {
		if err == nil {
			a.Git.Tab = gitTabStash
		}
		a.gitAfter("git stash", err, "Stashed ✓ "+firstLineOf(out), true)
	})
}

func (a *App) gitStashAction(op, ref string) {
	if op != "drop" && a.gitBlockedByUnsaved("applying a stash") {
		return
	}
	root := a.Git.Status.RepoRoot
	a.runGitOp("stash "+op, func() (string, error) {
		return vcs.GitStashAction(root, op, ref)
	}, func(_ string, err error) {
		a.gitAfter("git stash "+op, err, strings.TrimSpace(titleWord(op)+" "+ref)+" ✓", op != "drop")
	})
}

// reloadOpenBuffersFromDisk refreshes open file buffers after git checkout, discard, stash pop, or pull.
func (a *App) reloadOpenBuffersFromDisk() {
	if a.FS == nil || !a.FS.IsOS() {
		return
	}
	for fp, buf := range a.Buffers {
		if a.FS.Exists(fp) {
			if buf.Dirty || buf.LoadErr != "" {
				continue // never clobber unsaved work; saving will report the conflict
			}
			if raw, err := a.FS.ReadFile(fp); err == nil && buf.DecodeEOL(raw) != buf.Content() {
				buf.Reload(raw)
			}
			a.rememberDisk(fp)
		}
		a.refreshGitSigns(fp)
	}
}

// --- Reusable Git Actions (shared by both Mouse Clicks and Keyboard Shortcuts) ---

func (a *App) gitActionInit() {
	if !a.FS.IsOS() {
		a.Git.LastError = "git init requires an OS filesystem workspace"
		return
	}
	out, err := vcs.GitInit(a.ProjectRoot)
	if err != nil {
		a.Git.LastError = err.Error()
		return
	}
	a.Git.LastError = ""
	a.Git.LastNotice = "Initialized Git repo ✓ " + firstLineOf(out)
	a.StatusMsg = a.Git.LastNotice
	a.refreshGitPanelData()
}

func (a *App) gitToggleStageAt(idx int) {
	if idx < 0 || idx >= len(a.Git.Status.Files) {
		return
	}
	a.Git.Idx = idx
	f := a.Git.Status.Files[idx]
	root := a.Git.Status.RepoRoot
	var err error
	if f.Unstaged || f.Untracked {
		err = vcs.GitStageFile(root, f.RelPath)
		if err == nil {
			a.Git.LastNotice = "Staged " + f.RelPath
		}
	} else if f.Staged {
		err = vcs.GitUnstageFile(root, f.RelPath)
		if err == nil {
			a.Git.LastNotice = "Unstaged " + f.RelPath
		}
	}
	if err != nil {
		a.Git.LastError = err.Error()
	} else {
		a.Git.LastError = ""
		a.StatusMsg = a.Git.LastNotice
	}
	a.refreshGitPanelData()
	if a.ActiveFile != "" {
		a.refreshGitSigns(a.ActiveFile)
	}
}

func (a *App) gitActionStageAll() {
	if err := vcs.GitStageAll(a.Git.Status.RepoRoot); err != nil {
		a.Git.LastError = err.Error()
	} else {
		a.Git.LastError = ""
		a.Git.LastNotice = "Staged all changes"
		a.StatusMsg = a.Git.LastNotice
	}
	a.refreshGitPanelData()
}

func (a *App) gitActionUnstageAll() {
	if err := vcs.GitUnstageAll(a.Git.Status.RepoRoot); err != nil {
		a.Git.LastError = err.Error()
	} else {
		a.Git.LastError = ""
		a.Git.LastNotice = "Unstaged all changes"
		a.StatusMsg = a.Git.LastNotice
	}
	a.refreshGitPanelData()
}

func (a *App) gitActionStartCommit() {
	if a.Git.Status.StagedCount() == 0 {
		a.Git.LastError = "Stage a file first (click [ ] or [+All])"
		a.Git.LastNotice = ""
		return
	}
	a.Git.PromptMode = "commit"
	a.Git.PromptInput = ""
	a.Git.LastError = ""
}

func (a *App) gitActionApplyHunk() {
	if a.Git.Tab != gitTabChanges || len(a.Git.Hunks) == 0 || len(a.Git.Status.Files) == 0 {
		return
	}
	f := a.Git.Status.Files[a.Git.Idx]
	hunk := a.Git.Hunks[clampInt(a.Git.HunkIdx, 0, len(a.Git.Hunks)-1)]
	reverse := a.Git.StagedView || (f.Staged && !f.Unstaged)
	if err := vcs.GitApplyHunk(a.Git.Status.RepoRoot, hunk, reverse); err != nil {
		a.Git.LastError = "Hunk apply failed: " + err.Error()
	} else {
		a.Git.LastError = ""
		if reverse {
			a.Git.LastNotice = fmt.Sprintf("Unstaged hunk #%d ✓", a.Git.HunkIdx+1)
		} else {
			a.Git.LastNotice = fmt.Sprintf("Staged hunk #%d ✓", a.Git.HunkIdx+1)
		}
		a.StatusMsg = a.Git.LastNotice
		a.refreshGitPanelData()
		if a.ActiveFile != "" {
			a.refreshGitSigns(a.ActiveFile)
		}
	}
}

func (a *App) gitActionOpenSelectedFile() {
	if a.Git.Tab != gitTabChanges || len(a.Git.Status.Files) == 0 {
		return
	}
	f := a.Git.Status.Files[a.Git.Idx]
	if a.FS.Exists(f.AbsPath) {
		if a.MaximizedPanel == "explorer" {
			a.MaximizedPanel = ""
		}
		a.OpenFile(f.AbsPath)
		a.Focus = "editor"
		a.StatusMsg = "Opened " + f.RelPath
	}
}

func (a *App) gitActionCheckoutBranchAt(idx int) {
	if idx < 0 || idx >= len(a.Git.Branches) {
		return
	}
	a.Git.Idx = idx
	b := a.Git.Branches[idx]
	if b.Current {
		a.Git.LastNotice = "Already on " + b.Name
		return
	}
	a.gitCheckout(b.Name)
}

func (a *App) gitActionDeleteSelected() {
	switch a.Git.Tab {
	case gitTabBranches:
		if a.Git.Idx < len(a.Git.Branches) {
			b := a.Git.Branches[a.Git.Idx]
			if b.Current {
				a.gitFail("Cannot delete current branch")
				return
			}
			a.gitAsk("delete-branch", b.Name)
		}
	case gitTabStash:
		if a.Git.Idx < len(a.Git.Stashes) {
			a.gitAsk("drop-stash", a.Git.Stashes[a.Git.Idx].Ref)
		}
	}
}

func (a *App) gitActionStash(op string) {
	if a.Git.Tab != gitTabStash || a.Git.Idx >= len(a.Git.Stashes) {
		return
	}
	a.gitStashAction(op, a.Git.Stashes[a.Git.Idx].Ref)
}

func (a *App) gitConfirmPrompt() {
	mode := a.Git.PromptMode
	target := a.Git.PromptTarget
	val := strings.TrimSpace(a.Git.PromptInput)
	a.Git.PromptMode = ""
	a.Git.PromptInput = ""
	a.Git.PromptTarget = ""
	root := a.Git.Status.RepoRoot

	switch mode {
	case "discard":
		if a.Git.Idx < len(a.Git.Status.Files) {
			f := a.Git.Status.Files[a.Git.Idx]
			// Keep the discarded text in local history, so the decision can be undone.
			if raw, err := a.FS.ReadFile(f.AbsPath); err == nil {
				a.recordLocalHistory(f.AbsPath, "before-discard", raw)
			}
			err := vcs.GitDiscardFile(root, f.RelPath, f.Untracked)
			if err == nil {
				// The user asked for the on-disk version, unsaved edits included.
				if buf := a.Buffers[f.AbsPath]; buf != nil && a.FS.Exists(f.AbsPath) {
					a.recordLocalHistory(f.AbsPath, "before-discard", buf.Content())
					if raw, rerr := a.FS.ReadFile(f.AbsPath); rerr == nil {
						buf.Reload(raw)
						a.rememberDisk(f.AbsPath)
					}
				}
			}
			a.gitAfter("Discard", err, "Discarded "+f.RelPath, true)
		}
	case "commit", "amend":
		a.gitCommit(val, mode == "amend")
	case "branch":
		a.runGitOp("branch", func() (string, error) {
			return vcs.GitCreateBranch(root, val)
		}, func(_ string, err error) {
			if err == nil {
				a.Git.Tab = gitTabBranches
			}
			a.gitAfter("git branch", err, "Branch "+val+" ✓", false)
		})
	case "stash":
		a.gitStashPush(val)
	case "delete-branch":
		_, err := vcs.GitDeleteBranch(root, target)
		a.gitAfter("git branch -d", err, "Deleted branch "+target, false)
	case "drop-stash":
		a.gitStashAction("drop", target)
	}
}

// handleGitHitbox processes every mouse click inside the docked Git left side panel.
func (a *App) handleGitHitbox(hb Hitbox) bool {
	switch hb.Kind {
	case "sidebar-tab":
		a.ZenMode = false
		a.SidebarVisible = true
		if hb.Payload == "git" {
			a.OpenGitPanel(a.Git.Tab)
		} else {
			a.SidebarTab = "project"
			a.Focus = "explorer"
			a.ensureExplorerVisible()
			a.StatusMsg = "Switched sidebar to Project Explorer"
		}
		return true

	case "git-tab":
		a.Focus = "git"
		a.SidebarTab = "git"
		a.switchGitTab(hb.Line)
		return true

	case "git-select":
		a.Focus = "git"
		a.SidebarTab = "git"
		wasSelected := a.Git.Idx == hb.Line
		a.Git.Idx = clampInt(hb.Line, 0, maxInt(0, a.gitCurrentListLen()-1))
		a.Git.HunkIdx = 0
		a.refreshGitPreview()
		// Clicking an already-selected file opens it in editor; clicking an already-selected branch checks it out!
		if wasSelected {
			if a.Git.Tab == gitTabChanges {
				a.gitActionOpenSelectedFile()
			} else if a.Git.Tab == gitTabBranches {
				a.gitActionCheckoutBranchAt(hb.Line)
			}
		}
		return true

	case "git-toggle-stage":
		a.Focus = "git"
		a.SidebarTab = "git"
		a.gitToggleStageAt(hb.Line)
		return true

	case "git-discard":
		a.Focus = "git"
		a.SidebarTab = "git"
		if hb.Line >= 0 && hb.Line < len(a.Git.Status.Files) {
			a.Git.Idx = hb.Line
			f := a.Git.Status.Files[hb.Line]
			if !f.Unstaged && !f.Untracked {
				a.Git.LastError = "Unstage file first before discarding"
				return true
			}
			a.Git.PromptMode = "discard"
			a.Git.PromptInput = ""
			a.Git.LastError = ""
		}
		return true

	case "git-checkout":
		a.Focus = "git"
		a.SidebarTab = "git"
		a.gitActionCheckoutBranchAt(hb.Line)
		return true

	case "git-hunk-select":
		a.Focus = "git"
		a.SidebarTab = "git"
		if hb.Line >= 0 && hb.Line < len(a.Git.Hunks) {
			a.Git.HunkMode = true
			a.Git.HunkIdx = hb.Line
			a.Git.DiffScroll = a.Git.Hunks[hb.Line].StartLine
			a.Git.LastNotice = fmt.Sprintf("Selected hunk %d/%d — click [+Hunk] or press H", hb.Line+1, len(a.Git.Hunks))
			a.Git.LastError = ""
		}
		return true

	case "git-act":
		a.Focus = "git"
		a.SidebarTab = "git"
		switch hb.Payload {
		case "init":
			a.gitActionInit()
		case "stage-all":
			a.gitActionStageAll()
		case "unstage-all":
			a.gitActionUnstageAll()
		case "commit":
			a.gitActionStartCommit()
		case "amend":
			a.Git.PromptMode = "amend"
			a.Git.PromptInput = ""
			a.Git.LastError = ""
		case "branch":
			a.Git.PromptMode = "branch"
			a.Git.PromptInput = ""
			a.Git.LastError = ""
		case "stash":
			a.Git.PromptMode = "stash"
			a.Git.PromptInput = ""
			a.Git.LastError = ""
		case "stash-pop":
			a.gitActionStash("pop")
		case "stash-apply":
			a.gitActionStash("apply")
		case "delete":
			a.gitActionDeleteSelected()
		case "fetch":
			a.runGitSync("fetch")
		case "pull":
			a.runGitSync("pull")
		case "push":
			a.runGitSync("push")
		case "refresh":
			a.Git.LastError = ""
			a.Git.LastNotice = "Refreshed ✓"
			a.refreshGitPanelData()
		case "toggle-staged":
			a.Git.StagedView = !a.Git.StagedView
			a.Git.HunkIdx = 0
			a.refreshGitPreview()
		case "toggle-hunk":
			if len(a.Git.Hunks) == 0 {
				a.Git.LastError = "No diff hunks on this file"
			} else {
				a.Git.HunkMode = !a.Git.HunkMode
				if a.Git.HunkMode {
					a.Git.HunkIdx = clampInt(a.Git.HunkIdx, 0, len(a.Git.Hunks)-1)
					a.Git.DiffScroll = a.Git.Hunks[a.Git.HunkIdx].StartLine
				}
				a.Git.LastError = ""
			}
		case "hunk-prev":
			if len(a.Git.Hunks) > 0 {
				a.Git.HunkMode = true
				if a.Git.HunkIdx > 0 {
					a.Git.HunkIdx--
				}
				a.Git.DiffScroll = a.Git.Hunks[a.Git.HunkIdx].StartLine
			}
		case "hunk-next":
			if len(a.Git.Hunks) > 0 {
				a.Git.HunkMode = true
				if a.Git.HunkIdx < len(a.Git.Hunks)-1 {
					a.Git.HunkIdx++
				}
				a.Git.DiffScroll = a.Git.Hunks[a.Git.HunkIdx].StartLine
			}
		case "hunk-apply":
			a.gitActionApplyHunk()
		case "open-file":
			a.gitActionOpenSelectedFile()
		case "prompt-confirm":
			a.gitConfirmPrompt()
		case "prompt-cancel":
			a.Git.PromptMode = ""
			a.Git.PromptInput = ""
			a.Git.LastNotice = "Cancelled"
		}
		return true
	}
	return false
}

// scrollGitPanelAt handles mouse-wheel scrolling independently on the Git list vs live diff pane.
func (a *App) scrollGitPanelAt(col, row, delta int) bool {
	inDiff := false
	if a.Git.SideBySideSplitCol > 0 {
		inDiff = col >= a.Git.SideBySideSplitCol
	} else if a.Git.DividerRow > 0 {
		inDiff = row > a.Git.DividerRow
	}
	if inDiff {
		if len(a.Git.DiffLines) == 0 {
			return true
		}
		a.Git.DiffScroll = clampInt(a.Git.DiffScroll+delta, 0, maxInt(0, len(a.Git.DiffLines)-1))
		return true
	}
	n := a.gitCurrentListLen()
	if n > 0 {
		a.Git.Idx = clampInt(a.Git.Idx+delta, 0, n-1)
		a.Git.HunkIdx = 0
		a.refreshGitPreview()
	}
	return true
}

func (a *App) handleGitPanelKey(raw string) {
	// 1. Inline Prompt Mode (commit / amend / new branch / stash / discard confirm)
	if a.Git.PromptMode != "" {
		a.handleGitPromptKey(raw)
		return
	}

	// 2. If not in a Git repo yet, offer instant real `git init`
	if !a.Git.Status.GitInstalled {
		if raw == "q" || raw == "\x1b" {
			a.Focus = "editor"
		}
		return
	}
	if !a.Git.Status.InRepo {
		switch raw {
		case "I", "i", "\r", "\n":
			a.gitActionInit()
		case "R", "r":
			a.refreshGitPanelData()
		case "m":
			a.ToggleMaximizePanel("explorer")
		case "+", "=":
			a.ResizePanel("explorer", 4)
		case "-":
			a.ResizePanel("explorer", -4)
		case "q", "\x1b":
			a.Focus = "editor"
			a.StatusMsg = "Focused Editor (Git panel stays docked on left)"
		}
		return
	}

	// 3. Docked Git Panel Keyboard Navigation & Actions
	switch raw {
	case "\x1b":
		if a.Git.HunkMode {
			a.Git.HunkMode = false
			a.Git.LastNotice = "Hunk mode OFF"
			return
		}
		a.Focus = "editor"
		a.StatusMsg = "Focused Editor (Git panel stays docked on left)"
		return
	case "q":
		a.Focus = "editor"
		a.StatusMsg = "Focused Editor (Git panel stays docked on left)"
		return
	case "m":
		a.ToggleMaximizePanel("explorer")
		return
	case "+", "=":
		a.ResizePanel("explorer", 4)
		return
	case "-":
		a.ResizePanel("explorer", -4)
		return
	case "e":
		a.SidebarTab = "project"
		a.Focus = "explorer"
		a.ensureExplorerVisible()
		a.StatusMsg = "Switched left sidebar to Project Explorer"
		return
	case ":":
		a.OpenCommandMenu()
		return
	case "1":
		a.switchGitTab(gitTabChanges)
	case "2":
		a.switchGitTab(gitTabBranches)
	case "3":
		a.switchGitTab(gitTabLog)
	case "4":
		a.switchGitTab(gitTabStash)
	case "\t":
		a.switchGitTab((a.Git.Tab + 1) % 4)
	case "\x1b[Z": // Shift+Tab
		a.switchGitTab((a.Git.Tab + 3) % 4)

	case "j", "\x1b[B":
		n := a.gitCurrentListLen()
		if a.Git.Idx < n-1 {
			a.Git.Idx++
			a.Git.HunkIdx = 0
			a.refreshGitPreview()
		}
	case "k", "\x1b[A":
		if a.Git.Idx > 0 {
			a.Git.Idx--
			a.Git.HunkIdx = 0
			a.refreshGitPreview()
		}
	case "d", "\x1b[6~": // Scroll diff down
		if len(a.Git.DiffLines) > 0 {
			a.Git.DiffScroll = clampInt(a.Git.DiffScroll+6, 0, maxInt(0, len(a.Git.DiffLines)-1))
		}
	case "u", "\x1b[5~": // Scroll diff up
		a.Git.DiffScroll = maxInt(0, a.Git.DiffScroll-6)

	case "R", "r":
		a.Git.LastError = ""
		a.Git.LastNotice = "Refreshed Git state"
		a.refreshGitPanelData()

	case "c":
		a.gitActionStartCommit()
	case "A":
		a.Git.PromptMode = "amend"
		a.Git.PromptInput = ""
		a.Git.LastError = ""
	case "n":
		a.Git.PromptMode = "branch"
		a.Git.PromptInput = ""
		a.Git.LastError = ""
	case "z":
		a.Git.PromptMode = "stash"
		a.Git.PromptInput = ""
		a.Git.LastError = ""
	case "F":
		a.runGitSync("fetch")
	case "P":
		a.runGitSync("pull")
	case ">":
		a.runGitSync("push")

	case "s", " ":
		if a.Git.Tab == gitTabChanges && len(a.Git.Status.Files) > 0 {
			a.gitToggleStageAt(a.Git.Idx)
		}
	case "S":
		if a.Git.Tab == gitTabChanges {
			a.gitActionStageAll()
		}
	case "U":
		if a.Git.Tab == gitTabChanges {
			a.gitActionUnstageAll()
		}
	case "v":
		if a.Git.Tab == gitTabChanges {
			a.Git.StagedView = !a.Git.StagedView
			a.Git.HunkIdx = 0
			a.refreshGitPreview()
			if a.Git.StagedView {
				a.Git.LastNotice = "Diff: STAGED (--cached)"
			} else {
				a.Git.LastNotice = "Diff: UNSTAGED"
			}
		}
	case "h":
		if a.Git.Tab == gitTabChanges {
			if len(a.Git.Hunks) == 0 {
				a.Git.LastError = "No diff hunks on this file"
				return
			}
			a.Git.HunkMode = !a.Git.HunkMode
			if a.Git.HunkMode {
				a.Git.HunkIdx = clampInt(a.Git.HunkIdx, 0, len(a.Git.Hunks)-1)
				a.Git.DiffScroll = a.Git.Hunks[a.Git.HunkIdx].StartLine
				a.Git.LastNotice = fmt.Sprintf("Hunk %d/%d ([ / ] pick · H apply)", a.Git.HunkIdx+1, len(a.Git.Hunks))
			} else {
				a.Git.LastNotice = "Hunk mode OFF"
			}
			a.Git.LastError = ""
		}
	case "[":
		if a.Git.Tab == gitTabChanges && len(a.Git.Hunks) > 0 {
			a.Git.HunkMode = true
			if a.Git.HunkIdx > 0 {
				a.Git.HunkIdx--
			}
			a.Git.DiffScroll = a.Git.Hunks[a.Git.HunkIdx].StartLine
		}
	case "]":
		if a.Git.Tab == gitTabChanges && len(a.Git.Hunks) > 0 {
			a.Git.HunkMode = true
			if a.Git.HunkIdx < len(a.Git.Hunks)-1 {
				a.Git.HunkIdx++
			}
			a.Git.DiffScroll = a.Git.Hunks[a.Git.HunkIdx].StartLine
		}
	case "H":
		a.gitActionApplyHunk()
	case "x":
		if a.Git.Tab == gitTabChanges && len(a.Git.Status.Files) > 0 {
			f := a.Git.Status.Files[a.Git.Idx]
			if !f.Unstaged && !f.Untracked {
				a.Git.LastError = "Unstage file first before discarding"
				return
			}
			a.Git.PromptMode = "discard"
			a.Git.PromptInput = ""
			a.Git.LastError = ""
		}
	case "D":
		a.gitActionDeleteSelected()
	case "p":
		a.gitActionStash("pop")
	case "a":
		a.gitActionStash("apply")
	case "\r", "\n":
		switch a.Git.Tab {
		case gitTabChanges:
			a.gitActionOpenSelectedFile()
		case gitTabBranches:
			a.gitActionCheckoutBranchAt(a.Git.Idx)
		}
	}
}

func (a *App) switchGitTab(tab int) {
	a.Git.Tab = tab
	a.Git.Idx = 0
	a.Git.ListScroll = 0
	a.Git.DiffScroll = 0
	a.Git.HunkMode = false
	a.refreshGitPreview()
}

func (a *App) handleGitPromptKey(raw string) {
	if a.gitPromptIsConfirm() {
		switch raw {
		case "y", "Y", "\r", "\n":
			a.gitConfirmPrompt()
		case "n", "N", "\x1b":
			a.Git.PromptMode = ""
			a.Git.LastNotice = "Cancelled"
		}
		return
	}

	switch raw {
	case "\x1b":
		a.Git.PromptMode = ""
		a.Git.PromptInput = ""
		return
	case "\x7f", "\b":
		a.Git.PromptInput = dropLastRune(a.Git.PromptInput)
		return
	case "\x15": // Ctrl+U
		a.Git.PromptInput = ""
		return
	case "\x17": // Ctrl+W
		kept := strings.TrimRight(a.Git.PromptInput, " ")
		a.Git.PromptInput = kept[:strings.LastIndexByte(kept, ' ')+1]
		return
	case "\r", "\n":
		a.gitConfirmPrompt()
		return
	default:
		if isTypedText(raw) {
			a.Git.PromptInput += raw
		}
	}
}

func firstLineOf(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

// gitStatusBadge returns the formatted status bar branch badge (`⎇ main ↑1 ↓0 +2 ~1`)
// and registers a clickable hitbox when row >= 0.
func (a *App) gitStatusBadge(row, startCol int) string {
	if !a.Git.Status.InRepo {
		return ""
	}
	br := a.Git.Status.Branch
	if br == "" {
		br = "HEAD"
	}
	parts := []string{"⎇ " + br}
	if a.Git.Status.Ahead > 0 {
		parts = append(parts, fmt.Sprintf("↑%d", a.Git.Status.Ahead))
	}
	if a.Git.Status.Behind > 0 {
		parts = append(parts, fmt.Sprintf("↓%d", a.Git.Status.Behind))
	}
	staged := a.Git.Status.StagedCount()
	unstaged := a.Git.Status.UnstagedCount()
	if staged > 0 {
		parts = append(parts, fmt.Sprintf("+%d", staged))
	}
	if unstaged > 0 {
		parts = append(parts, fmt.Sprintf("~%d", unstaged))
	}
	text := strings.Join(parts, " ")
	bg := "238"
	fg := "114"
	if unstaged > 0 {
		fg = "220"
	}
	if staged > 0 {
		bg = "23"
		fg = "156"
	}
	badge := fmt.Sprintf(" \x1b[1;48;5;%s;38;5;%sm %s \x1b[0m", bg, fg, text)
	if row >= 0 {
		w := VisibleWidth(badge)
		a.addHitbox(row, startCol+1, startCol+w-1, "btn-git", "", 0)
	}
	return badge
}

// gitZenSummary returns a minimal muted Git branch summary for Zen Mode.
func (a *App) gitZenSummary() string {
	if !a.Git.Status.InRepo {
		return ""
	}
	br := a.Git.Status.Branch
	if br == "" {
		br = "HEAD"
	}
	dirty := len(a.Git.Status.Files)
	if dirty > 0 {
		return fmt.Sprintf("  \x1b[38;5;245m⎇ %s *%d\x1b[0m", br, dirty)
	}
	return fmt.Sprintf("  \x1b[38;5;244m⎇ %s\x1b[0m", br)
}

// renderSidebarHeaderTabs builds the IntelliJ-style clickable [PROJECT] [⎇ GIT] tab header
// for the left sidebar top border via the unified ui.RenderTabBar component.
func (a *App) renderSidebarHeaderTabs(r Rect, activeTab string) string {
	gitCount := ""
	if a.Git.Status.InRepo && len(a.Git.Status.Files) > 0 {
		gitCount = fmt.Sprintf("(%d)", len(a.Git.Status.Files))
	}
	avail := r.W - 8
	projLbl := "PROJECT"
	gitLbl := "⎇ GIT" + gitCount
	if avail < len(projLbl)+len(gitLbl)+5 {
		projLbl = "PROJ"
	}

	projHint, projHinted := a.uiHintFor("panel-focus", "explorer")
	if projHinted {
		projHint = a.formatHintBadge(projHint, false)
	}
	gitHint, gitHinted := a.uiHintFor("panel-focus", "git")
	if gitHinted {
		gitHint = a.formatHintBadge(gitHint, false)
	}

	projIdle := "\x1b[1;48;5;238;38;5;141m"
	if activeTab == "git" {
		projIdle = "\x1b[48;5;236;38;5;247m"
	}
	tabs := []ui.TabItem{
		{
			ID:        "explorer",
			Label:     projLbl,
			Kind:      "panel-focus",
			Active:    activeTab != "git",
			Focused:   a.Focus == "explorer" || a.Focus == "outline",
			Hinted:    projHinted,
			HintBadge: projHint,
			IdleStyle: projIdle,
		},
		{
			ID:        "git",
			Label:     gitLbl,
			Kind:      "panel-focus",
			Active:    activeTab == "git",
			Focused:   a.Focus == "git",
			Hinted:    gitHinted,
			HintBadge: gitHint,
			IdleStyle: "\x1b[48;5;236;38;5;114m",
		},
	}
	bar, _ := ui.RenderTabBar(r.Y, r.X+2, r.X+r.W-10, tabs, " ", a.addHitbox)
	return bar
}

func (a *App) gitSectionSpecs(compact bool) []ui.SectionHeaderSpec {
	chgTitle, brTitle, logTitle, stTitle := "CHANGES", "BRANCHES", "COMMITS", "STASHES"
	if compact {
		chgTitle, brTitle, logTitle, stTitle = "CHG", "BR", "LOG", "STASH"
	}
	chgSum := "clean"
	if len(a.Git.Status.Files) > 0 {
		chgSum = fmt.Sprintf("+%d ~%d", a.Git.Status.StagedCount(), a.Git.Status.UnstagedCount())
	}
	brSum := a.Git.Status.Branch
	logSum := ""
	if len(a.Git.Commits) > 0 {
		logSum = a.Git.Commits[0].Hash
	}
	stSum := ""
	if len(a.Git.Stashes) > 0 {
		stSum = a.Git.Stashes[0].Ref
	}

	specs := []ui.SectionHeaderSpec{
		{
			Title:     chgTitle,
			Count:     len(a.Git.Status.Files),
			ShowCount: true,
			Summary:   chgSum,
			Expanded:  a.Git.Tab == gitTabChanges,
			Focused:   a.Focus == "git",
			Kind:      "git-tab",
			Payload:   "0",
			Line:      gitTabChanges,
		},
		{
			Title:     brTitle,
			Count:     len(a.Git.Branches),
			ShowCount: true,
			Summary:   brSum,
			Expanded:  a.Git.Tab == gitTabBranches,
			Focused:   a.Focus == "git",
			Kind:      "git-tab",
			Payload:   "1",
			Line:      gitTabBranches,
		},
		{
			Title:     logTitle,
			Count:     len(a.Git.Commits),
			ShowCount: true,
			Summary:   logSum,
			Expanded:  a.Git.Tab == gitTabLog,
			Focused:   a.Focus == "git",
			Kind:      "git-tab",
			Payload:   "2",
			Line:      gitTabLog,
		},
		{
			Title:     stTitle,
			Count:     len(a.Git.Stashes),
			ShowCount: true,
			Summary:   stSum,
			Expanded:  a.Git.Tab == gitTabStash,
			Focused:   a.Focus == "git",
			Kind:      "git-tab",
			Payload:   "3",
			Line:      gitTabStash,
		},
	}

	// Attach context-sensitive inline action buttons to whichever section is currently expanded
	switch a.Git.Tab {
	case gitTabChanges:
		specs[gitTabChanges].Actions = []ui.ButtonSpec{
			{Label: "+All", ShortLabel: "+A", Kind: "git-act", Payload: "stage-all", Variant: ui.VariantEmerald, Pad: true},
			{Label: "-All", ShortLabel: "-A", Kind: "git-act", Payload: "unstage-all", Variant: ui.VariantSurface, Pad: true},
			{Label: "✓Commit", ShortLabel: "✓Cmt", Kind: "git-act", Payload: "commit", Variant: ui.VariantSuccess, Pad: true},
			{Label: "↓Pull", ShortLabel: "↓", Kind: "git-act", Payload: "pull", StyleANSI: "\x1b[48;5;237;38;5;81m", Pad: true},
			{Label: "↑Push", ShortLabel: "↑", Kind: "git-act", Payload: "push", StyleANSI: "\x1b[48;5;237;38;5;220m", Pad: true},
			{Label: "↻", ShortLabel: "↻", Kind: "git-act", Payload: "refresh", StyleANSI: "\x1b[48;5;237;38;5;250m", Pad: true},
		}
	case gitTabBranches:
		specs[gitTabBranches].Actions = []ui.ButtonSpec{
			{Label: "+New", ShortLabel: "+New", Kind: "git-act", Payload: "branch", Variant: ui.VariantInfo, Pad: true},
			{Label: "Del", ShortLabel: "Del", Kind: "git-act", Payload: "delete", StyleANSI: "\x1b[48;5;52;38;5;210m", Pad: true},
			{Label: "Fetch", ShortLabel: "Fet", Kind: "git-act", Payload: "fetch", StyleANSI: "\x1b[48;5;237;38;5;81m", Pad: true},
			{Label: "↓Pull", ShortLabel: "↓", Kind: "git-act", Payload: "pull", StyleANSI: "\x1b[48;5;237;38;5;81m", Pad: true},
			{Label: "↑Push", ShortLabel: "↑", Kind: "git-act", Payload: "push", StyleANSI: "\x1b[48;5;237;38;5;220m", Pad: true},
		}
	case gitTabLog:
		specs[gitTabLog].Actions = []ui.ButtonSpec{
			{Label: "Amend", ShortLabel: "Amend", Kind: "git-act", Payload: "amend", Variant: ui.VariantWarning, Pad: true},
			{Label: "Fetch", ShortLabel: "Fet", Kind: "git-act", Payload: "fetch", StyleANSI: "\x1b[48;5;237;38;5;81m", Pad: true},
			{Label: "↓Pull", ShortLabel: "↓", Kind: "git-act", Payload: "pull", StyleANSI: "\x1b[48;5;237;38;5;81m", Pad: true},
			{Label: "↑Push", ShortLabel: "↑", Kind: "git-act", Payload: "push", StyleANSI: "\x1b[48;5;237;38;5;220m", Pad: true},
			{Label: "↻", ShortLabel: "↻", Kind: "git-act", Payload: "refresh", StyleANSI: "\x1b[48;5;237;38;5;250m", Pad: true},
		}
	case gitTabStash:
		specs[gitTabStash].Actions = []ui.ButtonSpec{
			{Label: "+Stash", ShortLabel: "+St", Kind: "git-act", Payload: "stash", Variant: ui.VariantPrimary, Pad: true},
			{Label: "Pop", ShortLabel: "Pop", Kind: "git-act", Payload: "stash-pop", Variant: ui.VariantSuccess, Pad: true},
			{Label: "Apply", ShortLabel: "App", Kind: "git-act", Payload: "stash-apply", StyleANSI: "\x1b[48;5;237;38;5;81m", Pad: true},
			{Label: "Drop", ShortLabel: "Del", Kind: "git-act", Payload: "delete", StyleANSI: "\x1b[48;5;52;38;5;210m", Pad: true},
		}
	}
	return specs
}

// renderGitSidebar renders the docked IntelliJ-style Git left panel inside SidebarRect
// using collapsible stacked accordion sections (▾ CHANGES, ▸ BRANCHES, ▸ COMMITS, ▸ STASHES)
// built from the unified internal/ui component library.
func (a *App) renderGitSidebar(r Rect) []string {
	a.Git.PanelW = r.W
	th := currentTheme()
	border := th.BorderInactive
	if a.Focus == "git" {
		if a.isWindowMode() {
			border = "\x1b[38;5;81m"
		} else {
			border = th.BorderActive
		}
	}
	a.Git.DividerRow = 0
	a.Git.SideBySideSplitCol = 0

	title := a.renderSidebarHeaderTabs(r, "git")
	rightCtrl := a.windowRightControls("explorer", "explorer", "wm-close", "sidebar", r.Y, r.X, r.W)
	lines := make([]string, r.H)
	lines[0] = ui.BoxTopWithRight(title, rightCtrl, r.W, border)
	if r.H < 2 {
		return lines
	}
	innerW := maxInt(1, r.W-2)

	// Not installed or not a repository -> sleek clickable CTA card
	if !a.Git.Status.GitInstalled || !a.Git.Status.InRepo {
		row := 1
		writeRow := func(s string) {
			if row < r.H-1 {
				lines[row] = ui.BoxRow(s, r.W, border)
				row++
			}
		}
		writeRow("")
		if !a.Git.Status.GitInstalled {
			writeRow(" \x1b[1;38;5;203mgit not found\x1b[0m")
			writeRow(" \x1b[38;5;245mRun: apk add git\x1b[0m")
		} else {
			writeRow(fmt.Sprintf(" \x1b[1;38;5;220m%s\x1b[0m", path.Base(a.ProjectRoot)))
			writeRow(" \x1b[38;5;245mNot a Git repo yet.\x1b[0m")
			writeRow("")
			btn := ui.Badge("⎇ Run git init", ui.VariantSuccess)
			a.addHitbox(r.Y+row, r.X+2, r.X+2+VisibleWidth(btn)-1, "git-act", "init", 0)
			writeRow(" " + btn)
			writeRow("")
			writeRow(" \x1b[38;5;244mClick button or press I\x1b[0m")
			if a.Git.LastError != "" {
				writeRow(" \x1b[38;5;203m" + a.Git.LastError + "\x1b[0m")
			}
		}
		for row < r.H-1 {
			lines[row] = ui.BoxRow("", r.W, border)
			row++
		}
		lines[r.H-1] = ui.BoxBottom("", r.W, border)
		return lines
	}

	row := 1

	// Reserve bottom 1 row for inline prompt / error / notice banner when active
	footerRows := 0
	if a.gitPromptInPanel() || a.Git.LastError != "" || a.Git.LastNotice != "" {
		footerRows = 1
	}
	availH := (r.H - 1) - row - footerRows
	if availH < 4 {
		availH = 4
	}

	// Adaptive Layout: Side-by-side when wide/maximized (>= 64 cols), vertical stacked accordion when docked on left!
	if innerW >= 62 {
		leftW := clampInt(innerW*40/100, 26, 48)
		rightW := innerW - leftW - 1
		a.Git.SideBySideSplitCol = r.X + 1 + leftW

		if availH >= 4 && row < r.H-1-footerRows {
			lines[row] = a.renderGitDiffControlBar(r, row, border)
			row++
			availH--
		}
		leftAccordion := a.renderGitStackedAccordionColumn(r.X+1, r.Y+row, leftW, availH)
		rightDiff := a.renderGitDiffRows(r.X+1+leftW+1, r.Y+row, rightW, availH)
		for i := 0; i < availH && row < r.H-1-footerRows; i++ {
			l, d := "", ""
			if i < len(leftAccordion) {
				l = leftAccordion[i]
			}
			if i < len(rightDiff) {
				d = rightDiff[i]
			}
			lines[row] = ui.BoxRow(ui.FitANSI(l, leftW)+"\x1b[38;5;240m│\x1b[0m"+ui.FitANSI(d, rightW), r.W, border)
			row++
		}
	} else {
		// Vertical Stacked Accordion: 4 collapsible section headers + expanded section toolbar & items + live DIFF section
		stackH := clampInt(availH*56/100, 7, maxInt(7, availH-4))
		diffH := availH - stackH - 1
		if diffH < 2 {
			stackH = availH
			diffH = 0
		}

		// Within stackH, 4 rows are the 4 stacked section headers (▾ CHANGES, ▸ BRANCHES, ▸ COMMITS, ▸ STASHES).
		// On narrow sidebars (innerW < 52), the expanded section renders its action toolbar on the row immediately
		// below its header so the header + summary stay clean and all 6 action buttons fit at 28 cols!
		separateToolbar := innerW < 52
		overheadRows := 4
		if separateToolbar {
			overheadRows = 5
		}
		itemSlots := maxInt(1, stackH-overheadRows)
		specs := a.gitSectionSpecs(innerW < 34)
		for secIdx, sp := range specs {
			if row >= r.H-1-footerRows {
				break
			}
			hdrSpec := sp
			if separateToolbar {
				hdrSpec.Actions = nil
			}
			lines[row] = ui.RenderSectionHeader(r, row, border, hdrSpec, a.addHitbox)
			row++
			if secIdx == a.Git.Tab {
				if separateToolbar && len(sp.Actions) > 0 && row < r.H-1-footerRows {
					tb, _ := ui.RenderToolbar(r.Y+row, r.X+2, r.X+r.W-2, sp.Actions, innerW < 42, innerW < 34, a.addHitbox)
					lines[row] = ui.BoxRow(" "+tb, r.W, border)
					row++
				}
				listRows := a.renderGitListRows(r.X+1, r.Y+row, innerW, itemSlots)
				for i := 0; i < itemSlots && row < r.H-1-footerRows; i++ {
					l := ""
					if i < len(listRows) {
						l = listRows[i]
					}
					lines[row] = ui.BoxRow(l, r.W, border)
					row++
				}
			}
		}

		if diffH > 0 && row < r.H-1-footerRows {
			a.Git.DividerRow = r.Y + row
			lines[row] = a.renderGitDiffControlBar(r, row, border)
			row++
			diffRows := a.renderGitDiffRows(r.X+1, r.Y+row, innerW, diffH)
			for i := 0; i < diffH && row < r.H-1-footerRows; i++ {
				d := ""
				if i < len(diffRows) {
					d = diffRows[i]
				}
				lines[row] = ui.BoxRow(d, r.W, border)
				row++
			}
		}
	}

	// Optional Inline Prompt / Status Notice Footer Row (with clickable OK/Cancel!)
	if footerRows > 0 && row < r.H-1 {
		lines[row] = ui.BoxRow(a.renderGitSidebarFooter(r, row, innerW), r.W, border)
		row++
	}
	for row < r.H-1 {
		lines[row] = ui.BoxRow("", r.W, border)
		row++
	}
	lines[r.H-1] = ui.BoxBottom(" \x1b[38;5;244mClick · Wheel · m Max\x1b[0m ", r.W, border)
	return lines
}

// renderGitStackedAccordionColumn renders the 4 collapsible stacked sections inside the left column
// when the Git panel is maximized into side-by-side split view.
func (a *App) renderGitStackedAccordionColumn(startX, startY, w, h int) []string {
	var out []string
	separateToolbar := w < 48
	overhead := 4
	if separateToolbar {
		overhead = 5
	}
	itemSlots := maxInt(1, h-overhead)
	specs := a.gitSectionSpecs(w < 30)
	for secIdx, sp := range specs {
		if len(out) >= h {
			break
		}
		screenRow := startY + len(out)
		icon := "▸"
		if sp.Expanded {
			icon = "▾"
		}
		title := fmt.Sprintf(" %s %s (%d) ", icon, sp.Title, sp.Count)
		sum := ""
		if sp.Summary != "" {
			sum = "  \x1b[38;5;244m" + sp.Summary + "\x1b[0m"
		}
		var hdr string
		if sp.Expanded && !separateToolbar {
			hdr = "\x1b[1;48;5;236;38;5;141m" + title + "\x1b[0m "
			col := startX + VisibleWidth(hdr)
			a.addHitbox(screenRow, startX, col-2, sp.Kind, sp.Payload, sp.Line)
			tb, _ := ui.RenderToolbar(screenRow, col, startX+w-1, sp.Actions, w < 42, w < 32, a.addHitbox)
			hdr += tb
		} else if sp.Expanded {
			hdr = "\x1b[1;48;5;236;38;5;141m" + ui.FitANSI(title+sum, w) + "\x1b[0m"
			a.addHitbox(screenRow, startX, startX+w-1, sp.Kind, sp.Payload, sp.Line)
		} else {
			hdr = "\x1b[48;5;235;38;5;248m" + ui.FitANSI(title+sum, w) + "\x1b[0m"
			a.addHitbox(screenRow, startX, startX+w-1, sp.Kind, sp.Payload, sp.Line)
		}
		out = append(out, ui.FitANSI(hdr, w))
		if secIdx == a.Git.Tab {
			if separateToolbar && len(sp.Actions) > 0 && len(out) < h {
				tbRow := startY + len(out)
				tb, _ := ui.RenderToolbar(tbRow, startX+1, startX+w-1, sp.Actions, w < 42, w < 34, a.addHitbox)
				out = append(out, ui.FitANSI(" "+tb, w))
			}
			listRows := a.renderGitListRows(startX, startY+len(out), w, itemSlots)
			for i := 0; i < itemSlots && len(out) < h; i++ {
				if i < len(listRows) {
					out = append(out, listRows[i])
				} else {
					out = append(out, "")
				}
			}
		}
	}
	return out
}

func (a *App) renderGitDiffControlBar(r Rect, row int, border string) string {
	label := "DIFF"
	switch a.Git.Tab {
	case gitTabChanges:
		if a.Git.StagedView {
			label = "STAGED"
		} else {
			label = "DIFF"
		}
	case gitTabBranches:
		label = "TIP"
	case gitTabLog:
		label = "PATCH"
	case gitTabStash:
		label = "STASH"
	}

	var actions []ui.ButtonSpec
	if a.Git.Tab == gitTabChanges && len(a.Git.Status.Files) > 0 {
		if a.Git.HunkMode && len(a.Git.Hunks) > 0 {
			if r.W < 42 {
				label = ""
			}
			actions = append(actions,
				ui.ButtonSpec{Label: fmt.Sprintf("H%d/%d", a.Git.HunkIdx+1, len(a.Git.Hunks)), Kind: "git-act", Payload: "toggle-hunk", Variant: ui.VariantWarning},
			)
			if a.Git.StagedView {
				actions = append(actions, ui.ButtonSpec{Label: "[-H]", Kind: "git-act", Payload: "hunk-apply", Variant: ui.VariantDanger})
			} else {
				actions = append(actions, ui.ButtonSpec{Label: "[+H]", Kind: "git-act", Payload: "hunk-apply", Variant: ui.VariantSuccess})
			}
			actions = append(actions,
				ui.ButtonSpec{Label: "◀", Kind: "git-act", Payload: "hunk-prev", Variant: ui.VariantSurface},
				ui.ButtonSpec{Label: "▶", Kind: "git-act", Payload: "hunk-next", Variant: ui.VariantSurface},
			)
			if a.Git.StagedView {
				actions = append(actions, ui.ButtonSpec{Label: "[Wrk]", Kind: "git-act", Payload: "toggle-staged", StyleANSI: "\x1b[48;5;237;38;5;220m"})
			} else {
				actions = append(actions, ui.ButtonSpec{Label: "[Stg]", Kind: "git-act", Payload: "toggle-staged", StyleANSI: "\x1b[48;5;237;38;5;114m"})
			}
		} else {
			if a.Git.StagedView {
				actions = append(actions, ui.ButtonSpec{Label: "[Work]", Kind: "git-act", Payload: "toggle-staged", StyleANSI: "\x1b[48;5;237;38;5;220m"})
			} else {
				actions = append(actions, ui.ButtonSpec{Label: "[Stg]", Kind: "git-act", Payload: "toggle-staged", StyleANSI: "\x1b[48;5;237;38;5;114m"})
			}
			if len(a.Git.Hunks) > 0 {
				actions = append(actions, ui.ButtonSpec{Label: "[Hunk]", Kind: "git-act", Payload: "toggle-hunk", StyleANSI: "\x1b[48;5;237;38;5;81m"})
			}
			actions = append(actions, ui.ButtonSpec{Label: "[Open]", Kind: "git-act", Payload: "open-file", Variant: ui.VariantSurface})
		}
	}

	return ui.RenderSectionHeader(r, row, border, ui.SectionHeaderSpec{
		Title:    label,
		Expanded: true,
		Focused:  a.Focus == "git",
		Actions:  actions,
	}, a.addHitbox)
}

func (a *App) renderGitListRows(startX, startY, w, h int) []string {
	var out []string
	if a.Git.Idx < a.Git.ListScroll {
		a.Git.ListScroll = a.Git.Idx
	}
	if a.Git.Idx >= a.Git.ListScroll+h {
		a.Git.ListScroll = a.Git.Idx - h + 1
	}
	if a.Git.ListScroll < 0 {
		a.Git.ListScroll = 0
	}

	switch a.Git.Tab {
	case gitTabChanges:
		if len(a.Git.Status.Files) == 0 {
			return []string{" \x1b[38;5;114m✓ Working tree clean\x1b[0m"}
		}
		for i := a.Git.ListScroll; i < len(a.Git.Status.Files) && len(out) < h; i++ {
			f := a.Git.Status.Files[i]
			screenRow := startY + len(out)

			chkState := "unchecked"
			if f.Staged && (f.Unstaged || f.Untracked) {
				chkState = "partial"
			} else if f.Staged {
				chkState = "checked"
			}
			chk := ui.Checkbox(chkState)
			a.addHitbox(screenRow, startX+1, startX+3, "git-toggle-stage", f.RelPath, i)

			idxC := formatGitStatusChar(f.IndexStatus, true)
			wrkC := formatGitStatusChar(f.WorkStatus, false)

			// Reserve right 3 cols for clickable discard `[✗]` on unstaged/untracked files
			hasDiscard := f.Unstaged || f.Untracked
			nameEndCol := startX + w - 1
			if hasDiscard && w >= 18 {
				a.addHitbox(screenRow, startX+w-3, startX+w-1, "git-discard", f.RelPath, i)
				nameEndCol = startX + w - 4
			}
			if nameEndCol >= startX+5 {
				a.addHitbox(screenRow, startX+4, nameEndCol, "git-select", f.RelPath, i)
			}

			nameMax := maxInt(4, w-11)
			if !hasDiscard || w < 18 {
				nameMax = maxInt(4, w-8)
			}
			dispName := f.RelPath
			if len(dispName) > nameMax {
				dispName = "…" + dispName[len(dispName)-(nameMax-1):]
			}
			discardSeg := ""
			if hasDiscard && w >= 18 {
				discardSeg = " \x1b[38;5;203m✗\x1b[0m"
			}

			var line string
			if i == a.Git.Idx {
				bg := ui.VariantANSI(ui.VariantPrimary)
				if a.Focus != "git" {
					bg = "\x1b[48;5;238;38;5;255m"
				}
				pad := maxInt(0, nameMax-len(dispName))
				chkPlain := ui.StripANSI(chk)
				line = fmt.Sprintf("%s %s %c%c %s%s%s\x1b[0m", bg, chkPlain, f.IndexStatus, f.WorkStatus, dispName, strings.Repeat(" ", pad), discardSeg)
			} else {
				pad := maxInt(0, nameMax-len(dispName))
				line = fmt.Sprintf(" %s %s%s %s%s%s", chk, idxC, wrkC, dispName, strings.Repeat(" ", pad), discardSeg)
			}
			out = append(out, line)
		}

	case gitTabBranches:
		if len(a.Git.Branches) == 0 {
			return []string{" \x1b[38;5;245m(no branches yet)\x1b[0m"}
		}
		for i := a.Git.ListScroll; i < len(a.Git.Branches) && len(out) < h; i++ {
			b := a.Git.Branches[i]
			screenRow := startY + len(out)
			mark := "  "
			color := "\x1b[38;5;252m"
			if b.Current {
				mark = "* "
				color = "\x1b[1;38;5;114m"
			}
			coTag := ""
			rowEnd := startX + w - 1
			if !b.Current && w >= 22 {
				coTag = " " + ui.Badge("Go", ui.VariantAccent)
				a.addHitbox(screenRow, startX+w-5, startX+w-1, "git-checkout", b.Name, i)
				rowEnd = startX + w - 6
			}
			a.addHitbox(screenRow, startX+1, rowEnd, "git-select", b.Name, i)

			nameMax := maxInt(4, w-8)
			if coTag != "" {
				nameMax = maxInt(4, w-13)
			}
			name := b.Name
			if len(name) > nameMax {
				name = name[:nameMax-1] + "…"
			}
			pad := maxInt(0, nameMax-len(name))
			if i == a.Git.Idx {
				line := fmt.Sprintf("%s %s%s%s\x1b[0m%s", ui.VariantANSI(ui.VariantPrimary), mark, name, strings.Repeat(" ", pad), coTag)
				out = append(out, line)
			} else {
				line := fmt.Sprintf(" %s%s%s\x1b[0m%s%s", mark, color, name, strings.Repeat(" ", pad), coTag)
				out = append(out, line)
			}
		}

	case gitTabLog:
		if len(a.Git.Commits) == 0 {
			return []string{" \x1b[38;5;245m(no commits yet)\x1b[0m"}
		}
		for i := a.Git.ListScroll; i < len(a.Git.Commits) && len(out) < h; i++ {
			c := a.Git.Commits[i]
			screenRow := startY + len(out)
			a.addHitbox(screenRow, startX+1, startX+w-1, "git-select", c.Hash, i)
			styled := fmt.Sprintf(" \x1b[38;5;220m%s\x1b[0m \x1b[38;5;252m%s\x1b[0m", c.Hash, c.Subject)
			plain := fmt.Sprintf(" ▶ %s %s", c.Hash, c.Subject)
			out = append(out, ui.ListRow(styled, plain, w, i == a.Git.Idx, a.Focus == "git", false, ""))
		}

	case gitTabStash:
		if len(a.Git.Stashes) == 0 {
			return []string{" \x1b[38;5;245m(no stashes)\x1b[0m"}
		}
		for i := a.Git.ListScroll; i < len(a.Git.Stashes) && len(out) < h; i++ {
			s := a.Git.Stashes[i]
			screenRow := startY + len(out)
			a.addHitbox(screenRow, startX+1, startX+w-1, "git-select", s.Ref, i)
			styled := fmt.Sprintf(" \x1b[38;5;81m%s\x1b[0m \x1b[38;5;252m%s\x1b[0m", s.Ref, s.Message)
			plain := fmt.Sprintf(" ▶ %s %s", s.Ref, s.Message)
			out = append(out, ui.ListRow(styled, plain, w, i == a.Git.Idx, a.Focus == "git", false, ""))
		}
	}
	return out
}

func (a *App) renderGitDiffRows(startX, startY, w, h int) []string {
	var out []string
	if len(a.Git.DiffLines) == 0 {
		return []string{" \x1b[38;5;245m(no preview)\x1b[0m"}
	}
	activeHunkStart, activeHunkEnd := -1, -1
	if a.Git.Tab == gitTabChanges && a.Git.HunkMode && len(a.Git.Hunks) > 0 {
		hk := a.Git.Hunks[clampInt(a.Git.HunkIdx, 0, len(a.Git.Hunks)-1)]
		activeHunkStart = hk.StartLine
		activeHunkEnd = hk.StartLine + len(hk.Lines) - 1
	}

	hunkAtLine := make(map[int]int, len(a.Git.Hunks))
	for hi, hk := range a.Git.Hunks {
		hunkAtLine[hk.StartLine] = hi
	}

	start := clampInt(a.Git.DiffScroll, 0, maxInt(0, len(a.Git.DiffLines)-1))
	for i := start; i < len(a.Git.DiffLines) && len(out) < h; i++ {
		screenRow := startY + len(out)
		ln := strings.ReplaceAll(a.Git.DiffLines[i], "\t", "  ")
		inSelectedHunk := i >= activeHunkStart && i <= activeHunkEnd
		if hi, isHunkStart := hunkAtLine[i]; isHunkStart {
			a.addHitbox(screenRow, startX, startX+w-1, "git-hunk-select", "", hi)
		}
		var styled string
		switch {
		case strings.HasPrefix(ln, "@@ "):
			if inSelectedHunk {
				styled = ui.VariantANSI(ui.VariantHint) + ui.FitANSI("▶ "+ln, w) + "\x1b[0m"
			} else {
				styled = " \x1b[1;38;5;141m" + ln + "\x1b[0m"
			}
		case strings.HasPrefix(ln, "+++ ") || strings.HasPrefix(ln, "--- ") || strings.HasPrefix(ln, "diff --git "):
			styled = " \x1b[1;38;5;81m" + ln + "\x1b[0m"
		case strings.HasPrefix(ln, "+"):
			styled = " \x1b[38;5;114m" + ln + "\x1b[0m"
		case strings.HasPrefix(ln, "-"):
			styled = " \x1b[38;5;203m" + ln + "\x1b[0m"
		case strings.HasPrefix(ln, "commit ") || strings.HasPrefix(ln, "Author:") || strings.HasPrefix(ln, "Date:"):
			styled = " \x1b[38;5;220m" + ln + "\x1b[0m"
		default:
			if inSelectedHunk {
				styled = " \x1b[38;5;255m" + ln + "\x1b[0m"
			} else {
				styled = " \x1b[38;5;250m" + ln + "\x1b[0m"
			}
		}
		out = append(out, styled)
	}
	return out
}

func (a *App) renderGitSidebarFooter(r Rect, row, innerW int) string {
	if a.gitPromptInPanel() {
		okBtn := ui.Badge("✓", ui.VariantSuccess)
		noBtn := "\x1b[48;5;237;38;5;203m ✕ \x1b[0m"
		if a.gitPromptIsConfirm() {
			okBtn = ui.Badge("Yes", ui.VariantDanger)
			noBtn = "\x1b[48;5;237;38;5;114m No \x1b[0m"
		}
		okW := VisibleWidth(okBtn)
		noW := VisibleWidth(noBtn)
		rightStart := r.X + r.W - 1 - noW - 1 - okW
		if rightStart > r.X+8 {
			a.addHitbox(r.Y+row, rightStart, rightStart+okW-1, "git-act", "prompt-confirm", 0)
			a.addHitbox(r.Y+row, rightStart+okW+1, rightStart+okW+noW, "git-act", "prompt-cancel", 0)
		}
		tag := strings.ToUpper(a.Git.PromptMode)
		if a.gitPromptIsConfirm() {
			tag = ""
		}
		if tag == "COMMIT" {
			tag = "MSG"
		} else if tag == "BRANCH" {
			tag = "BR"
		}
		inputAvail := maxInt(4, innerW-len(tag)-okW-noW-6)
		val := a.Git.PromptInput
		if !a.gitPromptIsConfirm() {
			val = tailRunes(val, inputAvail)
		}
		left := ui.PromptInput("\x1b[1;38;5;220m"+tag+":\x1b[0m", val, "\x1b[48;5;220;38;5;16m")
		if a.gitPromptIsConfirm() {
			left = " \x1b[1;38;5;203m" + tailRunes(a.gitConfirmQuestion(), inputAvail) + "\x1b[0m"
		}
		gap := maxInt(1, innerW-VisibleWidth(left)-okW-noW-2)
		return left + strings.Repeat(" ", gap) + okBtn + " " + noBtn
	}
	if a.Git.LastError != "" {
		return " \x1b[1;38;5;203m✗ " + a.Git.LastError + "\x1b[0m"
	}
	if a.Git.LastNotice != "" {
		return " \x1b[38;5;114m✓ " + a.Git.LastNotice + "\x1b[0m"
	}
	return ""
}

func formatGitStatusChar(ch byte, isIndex bool) string {
	switch ch {
	case 'A':
		return "\x1b[1;38;5;114mA\x1b[0m"
	case 'M':
		if isIndex {
			return "\x1b[1;38;5;114mM\x1b[0m"
		}
		return "\x1b[1;38;5;220mM\x1b[0m"
	case 'D':
		return "\x1b[1;38;5;203mD\x1b[0m"
	case 'R', 'C':
		return "\x1b[1;38;5;81m" + string(ch) + "\x1b[0m"
	case '?':
		return "\x1b[1;38;5;81m?\x1b[0m"
	case 'U':
		return "\x1b[1;38;5;196mU\x1b[0m"
	default:
		return "\x1b[38;5;240m·\x1b[0m"
	}
}
