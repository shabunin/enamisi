package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"charm-ide/internal/platform"
	"charm-ide/internal/term"
)

// termPane is a program on a pseudo-terminal in the bottom panel: the user's shell in the Terminal
// tab, or what :run and :! started in the Output tab.
type termPane struct {
	sess *term.Session
	err  error // why it could not be started
	run  bool  // started by the IDE rather than a shell

	rect   Rect // the program's screen, in cells; empty while it is hidden
	off    int  // lines scrolled back
	pushed uint64

	sel       *term.Selection // selected text
	selecting bool            // the mouse button is down on the selection
	dragging  bool            // the mouse button is down and the program follows the mouse

	foreground  int // process group that was last seen in the foreground, since when
	since       time.Time
	interrupted time.Time
	drawQueued  atomic.Bool
}

// keyLeaveTerminal is Ctrl+\, which always gets out of the terminal.
const keyLeaveTerminal = "\x1c"

// sendLeaveKeyWithin is how soon a second Ctrl+\ must follow to reach the program instead.
const sendLeaveKeyWithin = 400 * time.Millisecond

// startPane runs argv on a new pseudo-terminal of the size the bottom panel has.
func (a *App) startPane(argv []string, dir string, run bool) *termPane {
	return a.startPaneWith(argv, dir, nil, run)
}

// startPaneWith starts a program in a pane, with env added to its environment.
func (a *App) startPaneWith(argv []string, dir string, env []string, run bool) *termPane {
	p := &termPane{run: run}
	o := a.paneOptions(p)
	o.Argv, o.Dir, o.Env = argv, dir, env
	p.sess, p.err = term.Start(o)
	return p
}

func (a *App) paneOptions(p *termPane) term.Options {
	cols, rows := a.paneSize()
	return term.Options{
		Cols: cols, Rows: rows, Scrollback: a.Settings.TerminalScrollback,
		OnChange: func() { a.queuePaneDraw(p) },
		OnExit:   func(error) { a.queuePaneDraw(p) },
		OnCopy: func(text string) {
			a.PostAsync(func() {
				if a.CB.CopyClip != nil {
					a.CB.CopyClip(text)
					a.StatusMsg = fmt.Sprintf("Copied %d characters", utf8.RuneCountInString(text))
				}
			})
		},
		OnNotify: func(text string) {
			a.PostAsync(func() { a.StatusMsg = "Terminal: " + oneLine(text); a.Render() })
		},
	}
}

// openDebugTerminal makes the terminal, in the Output tab, for a program that is to be debugged.
func (a *App) openDebugTerminal() (path string) {
	a.closePane(a.debugPane)
	a.debugPane = nil
	if !term.Supported() {
		return ""
	}
	p := &termPane{run: true}
	p.sess, path, p.err = term.Open(a.paneOptions(p))
	if p.err != nil {
		return ""
	}
	a.debugPane = p
	return path
}

func (a *App) closeDebugger() {
	if a.Debug != nil {
		a.Debug.Close()
		a.Debug = nil
	}
	a.releaseDebugTerminal()
}

// showDebugOutput keeps the Output tab up to date with the program that is being debugged.
func (a *App) showDebugOutput() {
	if a.Debug == nil {
		return
	}
	if a.debugPane == nil && len(a.Debug.Output) > 0 {
		a.OutputLines = append([]string(nil), a.Debug.Output...)
	}
	if a.Debug.Exited {
		a.releaseDebugTerminal()
	}
}

// releaseDebugTerminal turns the terminal of a program that has ended into ordinary output.
func (a *App) releaseDebugTerminal() {
	p := a.debugPane
	if p == nil {
		return
	}
	p.sess.Release()
	a.background("debugger", func() {
		<-p.sess.Done()
		a.PostAsync(func() {
			if a.debugPane != p {
				return
			}
			a.debugPane = nil
			if a.runPane == nil {
				a.OutputLines = p.sess.Text(true)
			}
			a.Render()
		})
	})
}

// paneSize is the room inside the bottom panel, or a classic terminal before it was first drawn.
func (a *App) paneSize() (cols, rows int) {
	if r := a.Layout.BottomRect; r.W > 4 && r.H > 2 {
		return r.W - 2, r.H - 2
	}
	return 80, 24
}

// queuePaneDraw redraws soon after a program changed its screen. It may be called from any goroutine.
func (a *App) queuePaneDraw(p *termPane) {
	if !p.drawQueued.CompareAndSwap(false, true) {
		return
	}
	// Programs draw in bursts: wait for the rest of this one.
	time.AfterFunc(8*time.Millisecond, func() {
		a.PostAsync(func() {
			p.drawQueued.Store(false)
			if p.rect.W > 0 && a.InIDE {
				a.Render()
			}
		})
	})
}

// terminalShell is the shell the Terminal tab runs.
func (a *App) terminalShell() string {
	if sh := a.Settings.TerminalShell; sh != "" && sh != "auto" {
		return sh
	}
	return platform.UserShell()
}

// ensureTerminal starts the shell unless it is already there (or has ended, so its last words stay).
func (a *App) ensureTerminal() {
	if a.shellPane == nil {
		a.startTerminal()
	}
}

func (a *App) startTerminal() {
	a.closePane(a.shellPane)
	a.shellPane = a.startPane([]string{a.terminalShell()}, a.ProjectRoot, false)
}

func (a *App) closePane(p *termPane) {
	if p != nil && p.sess != nil {
		p.sess.Close()
	}
}

// CloseTerminals hangs up on every program in the bottom panel.
func (a *App) CloseTerminals() {
	a.closePane(a.shellPane)
	a.closePane(a.runPane)
	a.closePane(a.debugPane)
	a.shellPane, a.runPane, a.debugPane = nil, nil, nil
}

// bottomPane returns the program shown in the current bottom tab, or nil.
func (a *App) bottomPane() *termPane { return a.paneOfTool(a.BottomTab) }

// paneOfTool is the terminal that a tool shows, if it shows one: the shell of Terminal, or the
// program that runs in Output.
func (a *App) paneOfTool(kind string) *termPane {
	switch kind {
	case "terminal":
		return a.shellPane
	case "output":
		if a.runPane != nil {
			return a.runPane
		}
		return a.debugPane
	}
	return nil
}

// paneHasKeyboard reports whether keys go to the terminal (or to the program that runs in Output).
func (a *App) paneHasKeyboard() bool {
	if a.Overlay != OverlayNone || a.isWindowMode() || a.ZenMode || a.Focus != "bottom" {
		return false
	}
	return a.BottomTab == "terminal" || a.BottomTab == "output" && a.bottomPane() != nil
}

// terminalTask returns the program running in the shell, if it is not waiting at its prompt.
func (a *App) terminalTask() (name string, since time.Time, ok bool) {
	p := a.shellPane
	if p == nil || p.sess == nil {
		return "", time.Time{}, false
	}
	pgid, other := p.sess.Foreground()
	if !other {
		p.foreground = 0
		return "", time.Time{}, false
	}
	if pgid != p.foreground {
		p.foreground, p.since = pgid, time.Now()
	}
	name = platform.ProcessName(pgid)
	if name == "" {
		name = "program"
	}
	return name, p.since, true
}

func (a *App) terminalBusy() bool {
	_, _, ok := a.terminalTask()
	return ok
}

// InterruptTerminal stops the program running in the shell: first as Ctrl+C would, then harder.
func (a *App) InterruptTerminal() {
	name, _, ok := a.terminalTask()
	if !ok {
		return
	}
	p := a.shellPane
	force := time.Since(p.interrupted) < 5*time.Second
	p.interrupted = time.Now()
	p.sess.Interrupt(force)
	a.StatusMsg = fmt.Sprintf("Interrupted %s", name)
}

// escGoesToProgram reports whether the program uses the Esc key itself, as editors do. At a shell
// prompt Esc returns to the editor.
func (p *termPane) escGoesToProgram() bool {
	if p.sess == nil || !p.sess.ReadsKeys() {
		return false
	}
	_, other := p.sess.Foreground()
	return other || p.run
}

func (p *termPane) live() bool { return p != nil && p.sess != nil && !p.sess.Exited() }

func (a *App) handlePaneKey(raw string) {
	if a.BottomTab == "terminal" {
		a.ensureTerminal()
	}
	p := a.bottomPane()
	switch {
	case raw == keyLeaveTerminal:
		a.leaveTerminal()
		a.leftTerminalAt, a.leftTerminalTab = time.Now(), a.BottomTab
	case raw == "\x1b" && !(p.live() && p.escGoesToProgram()):
		a.leaveTerminal()
	case !p.live():
		if raw == "\r" && !p.run {
			a.startTerminal()
		} else if p.run {
			a.handleBottomPanelKey(raw)
		}
	case (raw == "\x1b[5~" || raw == "\x1b[6~") && !p.sess.State().AltScreen:
		step := maxInt(1, p.sess.State().Rows-1)
		if raw == "\x1b[6~" {
			step = -step
		}
		a.scrollPane(p, step)
	default:
		p.off, p.sel = 0, nil
		p.sess.Key(raw)
	}
}

// handleLeaveTerminalKey handles Ctrl+\ outside the terminal: pressed twice quickly inside it, it
// reaches the program; pressed elsewhere, it goes to the terminal.
func (a *App) handleLeaveTerminalKey() {
	again := time.Since(a.leftTerminalAt) < sendLeaveKeyWithin
	// Pressed twice from the program of Output, the key goes back there and to that program.
	if again && a.leftTerminalTab == "output" {
		a.FocusPanel("output")
	} else {
		a.FocusPanel("terminal")
	}
	if p := a.bottomPane(); again && p.live() {
		p.sess.Key(keyLeaveTerminal)
	}
	a.leftTerminalAt, a.leftTerminalTab = time.Time{}, ""
}

func (a *App) leaveTerminal() {
	if a.MaximizedPanel == "bottom" {
		a.MaximizedPanel = ""
	}
	a.Focus = "editor"
	a.StatusMsg = "Focused Editor"
	if name, _, ok := a.terminalTask(); ok {
		a.StatusMsg = fmt.Sprintf("Focused Editor (%s is still running in the terminal)", name)
	}
}

// scrollPane moves the view of p up by n lines (down if negative).
func (a *App) scrollPane(p *termPane, n int) {
	if p == nil || p.sess == nil {
		return
	}
	p.off = clampInt(p.off+n, 0, p.sess.State().ScrollLimit)
	p.sel = nil
}

// HandleTerminalMouse gives mouse events over a running program to it. The button code is that of
// the SGR mouse protocol. It returns false for events that belong to the rest of the IDE.
func (a *App) HandleTerminalMouse(button, col, row int, press bool) bool {
	used := false
	a.Guard("mouse handling", func() { used = a.terminalMouse(button, col, row, press) })
	if used {
		a.Guard("rendering", a.Render)
	}
	return used
}

func (a *App) terminalMouse(button, col, row int, press bool) bool {
	const shift, motion, wheel = 4, 32, 64
	if a.WM != nil && button&motion == 0 {
		// Terminal and Output may both be shown: a press or the wheel is for the one under it.
		if node := a.WM.HitTest(col, row); node != nil && node.Leaf() && (node.Pane.Kind == "terminal" || node.Pane.Kind == "output") {
			if q := a.paneOfTool(node.Pane.Kind); q != nil && q.sess != nil {
				a.BottomTab = node.Pane.Kind
			}
		}
	}
	p := a.bottomPane()
	if p == nil || p.sess == nil || p.rect.W == 0 || a.Overlay != OverlayNone {
		return false
	}
	x, y := col-p.rect.X, row-p.rect.Y
	inside := p.rect.Contains(col, row)
	if inside && a.WM != nil {
		node := a.WM.HitTest(col, row)
		inside = node != nil && node.Leaf() && node.Pane.Kind == a.BottomTab // not under a floating window
	}
	x, y = clampInt(x, 0, p.rect.W-1), clampInt(y, 0, p.rect.H-1)
	st := p.sess.State()
	toProgram := st.Mouse && button&shift == 0 && p.live()

	switch {
	case button&wheel != 0:
		if !inside {
			return false
		}
		up := button&3 == 0
		switch {
		case toProgram:
			p.sess.Mouse(button, x, y, press)
		case st.AltScreen:
			key := "\x1b[B"
			if up {
				key = "\x1b[A"
			}
			for range 3 {
				p.sess.Key(key)
			}
		case up:
			a.scrollPane(p, 3)
		default:
			a.scrollPane(p, -3)
		}
		return true
	case p.dragging:
		p.sess.Mouse(button, x, y, press)
		p.dragging = press
		return true
	case p.selecting && press:
		if button&motion != 0 {
			p.sel.X1, p.sel.Y1 = x, y
		}
		return true
	case p.selecting:
		p.selecting = false
		if p.sel.X0 == p.sel.X1 && p.sel.Y0 == p.sel.Y1 {
			p.sel = nil
		} else if text := p.sess.SelectedText(p.off, *p.sel); text != "" {
			a.copyText(text) // also where p pastes from in the editor, and Paste here
			a.StatusMsg = fmt.Sprintf("Copied %d characters", utf8.RuneCountInString(text))
		}
		return true
	case !inside || !press || button&motion != 0:
		return false
	}

	// A button was pressed inside.
	tab := a.BottomTab
	a.focusWMNode(a.WM.HitTest(col, row))
	a.Focus, a.BottomTab = "bottom", tab
	if button&3 == 2 && !toProgram && !a.isDebugMode() {
		a.openTerminalMenu(p) // the right button: what is selected stays so
		return true
	}
	p.sel = nil
	if toProgram {
		p.dragging = p.sess.Mouse(button, x, y, press)
	} else if button&3 == 0 {
		p.sel, p.selecting = &term.Selection{X0: x, Y0: y, X1: x, Y1: y}, true
	}
	return true
}

// renderPane draws a program's screen into the bottom panel, whose inside starts at (col, row).
func (a *App) renderPane(p *termPane, row, col, width, height int) (body []string, footer string) {
	focused := a.Focus == "bottom"
	switch {
	case p == nil:
		return []string{" \x1b[38;5;245mPress Enter to start the shell\x1b[0m"}, ""
	case p.sess == nil:
		return []string{" \x1b[38;5;203m" + p.err.Error() + "\x1b[0m"}, ""
	case width < 1 || height < 1:
		return nil, ""
	}
	p.rect = Rect{X: col, Y: row, W: width, H: height}
	p.sess.Resize(width, height)
	st := p.sess.State()
	if st.Pushed != p.pushed {
		if p.off > 0 { // keep showing the same lines
			p.off += int(st.Pushed - p.pushed)
		} else {
			p.sel, p.selecting = nil, false
		}
		p.pushed = st.Pushed
	}
	p.off = clampInt(p.off, 0, st.ScrollLimit)
	var sel *term.Selection
	if p.sel != nil && (p.sel.X0 != p.sel.X1 || p.sel.Y0 != p.sel.Y1) {
		sel = p.sel
	}
	body = p.sess.View(p.off, focused && p.live(), sel)

	style := func(s string) string { return " \x1b[38;5;245m" + s + "\x1b[0m " }
	switch {
	case !p.live() && !p.run:
		footer = style(filepath.Base(a.terminalShell()) + " ended (" + p.sess.ExitText() + ") · Enter new shell · Esc editor")
	case p.off > 0:
		footer = style(fmt.Sprintf("%d lines back · PgDn", p.off))
	case !focused:
	case p.escGoesToProgram():
		footer = style(`Ctrl+\ editor`)
	default:
		footer = style(`Esc editor · PgUp scroll`)
	}
	return body, footer
}

// hidePanes forgets where programs were drawn, before a new frame.
func (a *App) hidePanes() {
	for _, p := range []*termPane{a.shellPane, a.runPane, a.debugPane} {
		if p != nil {
			p.rect = Rect{}
		}
	}
}

// TerminalText returns the text of the terminal and of the program in Output, for tests.
func (a *App) TerminalText() string {
	var lines []string
	for _, p := range []*termPane{a.shellPane, a.runPane, a.debugPane} {
		if p != nil && p.sess != nil {
			lines = append(lines, p.sess.Text(false)...)
		}
	}
	return strings.Join(lines, "\n")
}
