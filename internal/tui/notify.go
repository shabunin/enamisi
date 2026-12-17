package tui

import (
	"strconv"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/ui"
)

// A notice tells that something that ran by itself is done: a build, a program, tests, a
// profile, Git. It is shown at the top right for a while, over the panes, with a button that
// goes to what it did; f gives that button a hint, as it gives every button, and × one too.
type notice struct {
	id     int
	title  string
	text   string
	failed bool
	button string
	follow func()
}

const (
	maxNotices        = 3
	noticeLasts       = 10 * time.Second
	failedNoticeLasts = 20 * time.Second
)

// jobOutcome is how a job that finished went, as the code that finished it knows: the notice
// of the job of that label tells it.
type jobOutcome struct {
	label    string
	failed   bool
	problems bool // the compiler's errors are in Problems
	quiet    bool // something else goes on from it: there is nothing to tell
}

// notify shows a notice.
func (a *App) notify(n notice) {
	a.noticeSeq++
	n.id = a.noticeSeq
	a.notices = append([]*notice{&n}, a.notices...)
	if len(a.notices) > maxNotices {
		a.notices = a.notices[:maxNotices]
	}
	lasts := noticeLasts
	if n.failed {
		lasts = failedNoticeLasts
	}
	id := n.id
	time.AfterFunc(lasts, func() {
		a.PostAsync(func() {
			if a.dropNotice(id) {
				a.Render()
			}
		})
	})
}

// dropNotice takes a notice away, and tells whether it was shown.
func (a *App) dropNotice(id int) bool {
	for i, n := range a.notices {
		if n.id == id {
			a.notices = append(a.notices[:i:i], a.notices[i+1:]...)
			return true
		}
	}
	return false
}

// underNotice tells whether a cell is under a notice, where what is drawn is hidden.
func (a *App) underNotice(col, row int) bool {
	for _, r := range a.noticeRects {
		if col >= r.X && col < r.X+r.W && row >= r.Y && row < r.Y+r.H {
			return true
		}
	}
	return false
}

// followNotice goes to what a notice tells of.
func (a *App) followNotice(id int) {
	for _, n := range a.notices {
		if n.id == id {
			a.dropNotice(id)
			if n.follow != nil {
				n.follow()
			}
			return
		}
	}
}

// noticeOfJob tells that a background job is done, unless it is one that shows itself.
func (a *App) noticeOfJob(job *BgJob) {
	switch job.Kind {
	case "format", "targets", "debug":
		return
	}
	out := a.jobOutcome
	if out.label != job.Label {
		out = jobOutcome{}
		low := strings.ToLower(a.StatusMsg)
		for _, bad := range []string{"fail", "error", "cannot", "refused", "panic"} {
			if strings.Contains(low, bad) {
				out.failed = true
			}
		}
	}
	a.jobOutcome = jobOutcome{}
	if out.quiet {
		return
	}
	n := notice{title: "✓ " + job.Label, text: a.StatusMsg, failed: out.failed}
	if out.failed {
		n.title = "✗ " + job.Label
	}
	n.title += " · " + formatElapsedCompact(time.Since(job.StartedAt))
	if n.text == "" || strings.HasPrefix(n.text, "Running ") {
		n.text = "Done"
	}
	switch {
	case out.problems:
		n.button, n.follow = "Show Problems", func() { a.FocusPanel("problems") }
	case job.BottomTab != "":
		tab := job.BottomTab
		n.button, n.follow = "Show "+a.panelTitle(tab), func() { a.FocusPanel(tab) }
	case job.Kind == "git":
		n.button, n.follow = "Show Git", func() { a.FocusPanel("git") }
	default:
		n.button, n.follow = "Show Tasks", a.OpenBgTasks
	}
	a.notify(n)
}

// drawNotices draws the notices at the top right, the newest first, and makes their buttons
// clickable.
func (a *App) drawNotices(canvas *ui.Canvas) {
	a.noticeRects = a.noticeRects[:0]
	if len(a.notices) == 0 {
		return
	}
	w := minInt(48, a.Cols-4)
	if w < 24 {
		return
	}
	x, y := a.Cols-w-1, 1
	for _, n := range a.notices {
		if y+4 > a.Rows-1 {
			break
		}
		color := "\x1b[38;5;114m"
		if n.failed {
			color = "\x1b[38;5;203m"
		}
		id := strconv.Itoa(n.id)
		button := ui.Badge(n.button, ui.VariantSurface)
		bw := ui.VisibleWidth(button)
		lines := []string{
			ui.BoxTopWithRight(" \x1b[1m"+color+n.title+"\x1b[0m ", " × ", w, color),
			ui.BoxRow(" \x1b[38;5;252m"+n.text+"\x1b[0m", w, color),
			ui.BoxRow(" "+button, w, color),
			ui.BoxBottom("", w, color),
		}
		rect := ui.Rect{X: x, Y: y, W: w, H: len(lines)}
		canvas.Blit(rect, lines, "\x1b[48;5;235m")
		a.noticeRects = append(a.noticeRects, rect)
		for r := 0; r < len(lines); r++ {
			a.addHitbox(y+r, x, x+w-1, "notice-body", id, 0)
		}
		a.addHitbox(y+2, x+2, x+1+bw, "notice", id, 0)
		a.addHitbox(y, x+w-5, x+w-3, "notice-close", id, 0)
		y += len(lines)
	}
}
