package tui

import (
	"context"
	"fmt"
	"strings"
	"time"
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
	return "Discard changes?"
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
