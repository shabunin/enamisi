package tui

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"charm-ide/internal/ui"
)

// gitSyncWait is how long a Git operation may hold the UI before it continues as a background job.
const gitSyncWait = 400 * time.Millisecond

// runGitOp runs work off the UI thread. Quick operations finish before it returns; slower ones
// continue as a background job. done runs on the UI thread; a nil error means success.
func (a *App) runGitOp(label string, work func() (string, error), done func(out string, err error)) {
	if a.gitBusy != "" {
		a.gitFail(fmt.Sprintf("git %s is still running", a.gitBusy))
		return
	}
	type result struct {
		out string
		err error
	}
	ch := make(chan result, 1)
	a.gitBusy = label
	go func() {
		var r result
		defer func() {
			if p := recover(); p != nil {
				r = result{err: fmt.Errorf("internal error: %v", p)}
			}
			ch <- r
		}()
		r.out, r.err = work()
	}()
	finish := func(r result) {
		a.gitBusy = ""
		done(r.out, r.err)
	}
	select {
	case r := <-ch:
		finish(r)
	case <-time.After(gitSyncWait):
		a.startBgJob("git", "git "+label, "", func(ctx context.Context) func() {
			select {
			case r := <-ch:
				return func() { finish(r) }
			case <-ctx.Done():
				// Interrupting Git midway could corrupt its work, so only stop waiting for it here.
				a.background("git "+label, func() {
					r := <-ch
					a.PostAsync(func() {
						finish(r)
						a.Render()
					})
				})
				return nil
			}
		})
	}
}

func (a *App) gitFail(msg string) {
	a.Git.LastError = firstLineOf(msg)
	a.Git.LastNotice = ""
	a.StatusMsg = a.Git.LastError
}

func (a *App) gitOK(msg string) {
	a.Git.LastError = ""
	a.Git.LastNotice = msg
	a.StatusMsg = msg
}

// gitAfter reports an operation's outcome and refreshes everything it may have changed.
func (a *App) gitAfter(what string, err error, notice string, filesChanged bool) {
	if err != nil {
		a.gitFail(what + " failed: " + err.Error())
	} else {
		a.gitOK(notice)
	}
	if filesChanged { // even on failure: a conflicting stash pop or merge still rewrites files
		a.reloadOpenBuffersFromDisk()
		msg := a.StatusMsg
		a.RefreshWorkspace()
		a.StatusMsg = msg
	} else if a.ActiveFile != "" {
		a.refreshGitSigns(a.ActiveFile)
	}
	a.refreshGitPanelData()
}

// gitBlockedByUnsaved refuses operations that rewrite the working tree under unsaved buffers.
func (a *App) gitBlockedByUnsaved(what string) bool {
	n := len(a.dirtyFiles())
	if n == 0 {
		return false
	}
	a.gitFail(fmt.Sprintf("%d unsaved file(s): save them (:wa) before %s", n, what))
	return true
}

// gitPromptIsConfirm reports whether the open Git prompt is a yes/no question.
func (a *App) gitPromptIsConfirm() bool {
	switch a.Git.PromptMode {
	case "discard", "delete-branch", "drop-stash":
		return true
	}
	return false
}

func (a *App) gitAsk(mode, target string) {
	a.Git.PromptMode = mode
	a.Git.PromptTarget = target
	a.Git.PromptInput = ""
	a.Git.LastError = ""
	a.Git.LastNotice = ""
}

func (a *App) gitConfirmQuestion() string {
	switch a.Git.PromptMode {
	case "delete-branch":
		return "Delete " + a.Git.PromptTarget + "?"
	case "drop-stash":
		return "Drop " + a.Git.PromptTarget + "?"
	}
	if a.Git.Idx >= 0 && a.Git.Idx < len(a.Git.Status.Files) {
		// Discarding a file Git does not track removes it: there is nothing to go back to.
		if f := a.Git.Status.Files[a.Git.Idx]; f.Untracked {
			return "Delete " + f.RelPath + "?"
		} else {
			return "Discard changes to " + f.RelPath + "?"
		}
	}
	return "Discard changes?"
}

// gitPromptWindowed reports whether the prompt of the Git panel is drawn in a window of its own,
// which it is when the last row of the panel has no room for it. Docked, the panel is some 20
// cells wide: of a commit message 5 letters were seen, and "Discard changes?" read "nges?".
func (a *App) gitPromptWindowed() bool {
	if a.Git.PromptMode == "" || a.Focus != "git" || a.ZenMode {
		return false
	}
	need := 40
	if a.gitPromptIsConfirm() {
		need = utf8.RuneCountInString(a.gitConfirmQuestion())
	}
	return a.Git.PanelW-18 < need // the frame, the tag, and the two buttons
}

// gitPromptInPanel reports whether the prompt is drawn in the last row of the panel.
func (a *App) gitPromptInPanel() bool {
	return a.Git.PromptMode != "" && !a.gitPromptWindowed()
}

// renderGitPromptWindow draws the prompt of the Git panel over the frame.
func (a *App) renderGitPromptWindow() string {
	title, label, enter := "Git", "", "Yes"
	switch a.Git.PromptMode {
	case "commit":
		title, label, enter = fmt.Sprintf("Commit %d staged file(s)", a.Git.Status.StagedCount()), "Message:", "Commit"
	case "amend":
		title, label, enter = "Amend the last commit", "Message:", "Amend"
	case "branch":
		title, label, enter = "New branch", "Name:", "Create"
	case "stash":
		title, label, enter = "Stash the changes", "Message:", "Stash"
	}
	r := a.fitDialog(ui.Rect{X: (a.Cols - 72) / 2, Y: maxInt(3, (a.Rows-5)/2), W: minInt(72, a.Cols-4), H: 5})
	// The two buttons answer a click, as those in the last row of the panel do.
	ok, no, keys := ui.Badge(enter, ui.VariantSuccess), "\x1b[48;5;237;38;5;203m Cancel \x1b[0m", "Enter · Esc · Ctrl+U clears"
	if a.gitPromptIsConfirm() {
		ok, no, keys = ui.Badge("Yes", ui.VariantDanger), "\x1b[48;5;237;38;5;114m No \x1b[0m", "y · n"
	}
	okW, noW := VisibleWidth(ok), VisibleWidth(no)
	buttons := " " + ok + " " + no + "  \x1b[38;5;245m" + keys + "\x1b[0m"
	var out strings.Builder
	ui.RenderModal(&out, r.X, r.Y, r.W, r.H, " "+title+" ", func(innerW, innerH int) []string {
		if a.gitPromptIsConfirm() {
			return []string{" \x1b[1;38;5;203m" + fitLeft(a.gitConfirmQuestion(), innerW-2) + "\x1b[0m", "", buttons}
		}
		room := maxInt(4, innerW-VisibleWidth(label)-4)
		field := ui.PromptInput("\x1b[1;38;5;220m"+label+"\x1b[0m", tailRunes(a.Git.PromptInput, room), "\x1b[48;5;220;38;5;16m")
		return []string{field, "", buttons}
	})
	a.addHitbox(r.Y+3, r.X+2, r.X+1+okW, "git-act", "prompt-confirm", 0)
	a.addHitbox(r.Y+3, r.X+3+okW, r.X+2+okW+noW, "git-act", "prompt-cancel", 0)
	return out.String()
}

// fitLeft cuts a text that is too wide at its start, where a path says least.
func fitLeft(s string, w int) string {
	if utf8.RuneCountInString(s) <= w {
		return s
	}
	return "…" + tailRunes(s, maxInt(1, w-1))
}

// tailRunes returns the last n characters of s.
func tailRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[len(r)-n:]
	}
	return string(r)
}

func titleWord(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
