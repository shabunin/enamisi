package term

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

// Options says what to run and where. Callbacks are called from other goroutines.
type Options struct {
	Argv       []string
	Then       [][]string // what to run after it, on Windows, each once the one before has succeeded
	Dir        string
	Env        []string // added to the IDE's own environment
	Shell      bool     // an interactive shell: the programs with windows that it started outlive it
	Cols, Rows int
	Scrollback int

	OnChange func()            // the screen changed
	OnCopy   func(text string) // the program put text in the clipboard
	OnNotify func(text string) // the program sent a desktop notification
	OnExit   func(err error)   // the program ended
}

// Session is a program running on a pseudo-terminal.
type Session struct {
	opts    Options
	pty     *platform.PTY
	started time.Time

	mu      sync.Mutex
	cmd     *exec.Cmd // that runs, or ran last; nil if something else runs the program
	screen  *Screen
	copies  []string // clipboard contents set during the current write
	notices []string // desktop notifications sent during the current write

	input   inputQueue
	done    chan struct{} // closed once the program has ended and its output has been read
	err     error         // how it ended, once done is closed
	closing atomic.Bool

	released    chan struct{} // closed once no program will use the terminal any more
	releaseOnce sync.Once
}

// hangupGrace is how long a program may take to exit after its terminal is closed.
const hangupGrace = 2 * time.Second

// Supported reports whether sessions can be started on this platform.
func Supported() bool { return platform.PTYSupported() }

// Start runs a program on a new pseudo-terminal.
func Start(o Options) (*Session, error) {
	if len(o.Argv) == 0 {
		return nil, errors.New("no command to run")
	}
	s, err := open(o)
	if err != nil {
		return nil, err
	}
	if err := s.run(o.Argv); err != nil {
		s.pty.Close()
		return nil, err
	}
	if len(o.Then) == 0 {
		s.pty.Release()
	}
	s.begin()
	return s, nil
}

// run starts a command of the session.
func (s *Session) run(argv []string) error {
	cmd := platform.Command(context.Background(), argv)
	cmd.Dir = s.opts.Dir
	cmd.Env = Environ()
	if runtime.GOOS != "windows" && s.opts.Dir != "" {
		// A shell calls its folder by this name, where a link is on the way to it: see platform.EnvIn.
		cmd.Env = append(cmd.Env, "PWD="+s.opts.Dir)
	}
	cmd.Env = append(cmd.Env, s.opts.Env...)
	if err := s.pty.Start(cmd); err != nil {
		return err
	}
	s.mu.Lock()
	s.cmd = cmd
	s.mu.Unlock()
	return nil
}

func (s *Session) command() *exec.Cmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cmd
}

// Open makes a pseudo-terminal for a program that something else starts, such as a debugger. The
// session ends with Release or Close.
func Open(o Options) (*Session, error) {
	s, err := open(o)
	if err != nil {
		return nil, err
	}
	s.begin()
	return s, nil
}

// Path is the name of the device of a terminal made with Open, for a debugger to start its program
// on. On Windows terminals have none, and what is to be on one must be started with Start.
func (s *Session) Path() string { return s.pty.Path() }

// Start starts a program on a terminal made with Open. Its standard input, output and error are the
// terminal; on Windows they may be set to files before.
func (s *Session) Start(cmd *exec.Cmd) error { return s.pty.Start(cmd) }

func open(o Options) (*Session, error) {
	screen := newScreen(o.Cols, o.Rows, o.Scrollback)
	screen.redrawn = runtime.GOOS == "windows"
	pty, err := platform.OpenPTY(screen.cols, screen.rows)
	if err != nil {
		return nil, err
	}
	s := &Session{opts: o, pty: pty, screen: screen, done: make(chan struct{}), released: make(chan struct{}), started: time.Now()}
	s.screen.clipboard = func(payload string) {
		if b, err := base64.StdEncoding.DecodeString(payload); err == nil && len(b) > 0 {
			s.copies = append(s.copies, string(b))
		}
	}
	if o.OnNotify != nil {
		s.screen.notify = func(text string) {
			s.notices = append(s.notices, text)
		}
	}
	return s, nil
}

func (s *Session) begin() {
	s.input.init()
	go s.writeLoop()
	go s.follow()
}

// Environ is the IDE's environment without what describes the terminal the IDE itself runs in.
func Environ() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case k == "TERM", k == "COLORTERM", k == "LINES", k == "COLUMNS", k == "STY", k == "WINDOWID",
			k == "VTE_VERSION", k == "WT_SESSION", k == "WT_PROFILE_ID", strings.HasPrefix(k, "TMUX"), strings.HasPrefix(k, "TERM_PROGRAM"),
			strings.HasPrefix(k, "KITTY_"), strings.HasPrefix(k, "ALACRITTY_"), strings.HasPrefix(k, "WEZTERM_"), strings.HasPrefix(k, "KONSOLE_"), strings.HasPrefix(k, "ConEmu"):
		default:
			env = append(env, kv)
		}
	}
	return append(env, "TERM=xterm-256color", "COLORTERM=truecolor", "TERM_PROGRAM=enamisi")
}

// follow reads the program's output until it ends.
func (s *Session) follow() {
	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]byte, 32<<10)
		for {
			n, err := s.pty.Read(buf)
			if n > 0 {
				s.mu.Lock()
				s.screen.Write(buf[:n])
				replies, copies, notices := s.screen.replies, s.copies, s.notices
				s.screen.replies, s.copies, s.notices = nil, nil, nil
				s.mu.Unlock()
				if len(replies) > 0 {
					s.input.put(replies)
				}
				for _, text := range copies {
					if s.opts.OnCopy != nil {
						s.opts.OnCopy(text)
					}
				}
				for _, text := range notices {
					if s.opts.OnNotify != nil {
						s.opts.OnNotify(text)
					}
				}
				if s.opts.OnChange != nil {
					s.opts.OnChange()
				}
			}
			if err != nil {
				return // EIO once every program has closed the terminal
			}
		}
	}()
	var err error
	if cmd := s.command(); cmd != nil {
		err = cmd.Wait()
		for _, argv := range s.opts.Then {
			if err != nil || s.closing.Load() {
				break
			}
			if err = s.run(argv); err == nil {
				err = s.command().Wait()
			}
		}
	} else {
		<-s.released
	}
	s.pty.Release()
	s.pty.Drain(read) // what is left of the output
	s.input.close()
	s.pty.Close()
	<-read
	s.err = err
	close(s.done)
	if s.opts.OnExit != nil {
		s.opts.OnExit(err)
	}
}

func (s *Session) writeLoop() {
	for {
		p := s.input.take()
		if p == nil {
			return
		}
		if _, err := s.pty.Write(p); err != nil && !errors.Is(err, io.ErrShortWrite) {
			return
		}
	}
}

// Send passes keys to the program. It never blocks.
func (s *Session) Send(keys string) {
	if keys != "" && !s.Exited() {
		s.input.put([]byte(keys))
	}
}

// Paste passes pasted text to the program.
func (s *Session) Paste(text string) {
	text = strings.NewReplacer("\r\n", "\r", "\n", "\r").Replace(text)
	// Control characters could end the bracketed paste early and run what follows as typed keys.
	text = strings.Map(func(r rune) rune {
		if r != '\t' && r != '\r' && (r < 0x20 || r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, text)
	s.mu.Lock()
	bracketed := s.screen.bracketed
	s.mu.Unlock()
	if bracketed {
		text = "\x1b[200~" + text + "\x1b[201~"
	}
	s.Send(text)
}

// Key passes one key, given as the IDE's own terminal sends it.
func (s *Session) Key(raw string) {
	s.mu.Lock()
	app := s.screen.appCursor
	s.mu.Unlock()
	if len(raw) == 3 && raw[0] == 0x1b && (raw[1] == '[' || raw[1] == 'O') && strings.IndexByte("ABCDHF", raw[2]) >= 0 {
		if app {
			raw = "\x1bO" + raw[2:]
		} else {
			raw = "\x1b[" + raw[2:]
		}
	}
	s.Send(raw)
}

// Mouse passes a mouse event at a 0-based cell, with the button code of the SGR protocol, if the
// program asked for such events.
func (s *Session) Mouse(button, x, y int, press bool) bool {
	s.mu.Lock()
	mode, sgr := s.screen.mouse, s.screen.mouseSGR
	x = min(max(x, 0), s.screen.cols-1)
	y = min(max(y, 0), s.screen.rows-1)
	s.mu.Unlock()
	motion := button&32 != 0
	switch {
	case mode == MouseOff, motion && mode < MouseDrag:
		return false
	case mode == MousePress && !press:
		return true
	}
	if sgr {
		final := byte('M')
		if !press {
			final = 'm'
		}
		s.Send(fmt.Sprintf("\x1b[<%d;%d;%d%c", button, x+1, y+1, final))
		return true
	}
	if !press {
		button = button&^3 | 3
	}
	if x < 223 && y < 223 {
		s.Send(string([]byte{0x1b, '[', 'M', byte(32 + button), byte(33 + x), byte(33 + y)}))
	}
	return true
}

// Resize changes the terminal's size.
func (s *Session) Resize(cols, rows int) {
	s.mu.Lock()
	changed := s.screen.cols != max(1, cols) || s.screen.rows != max(1, rows)
	if changed {
		s.screen.resize(cols, rows)
	}
	s.mu.Unlock()
	if changed && !s.Exited() {
		_ = s.pty.Resize(max(1, cols), max(1, rows))
	}
}

// State is what the UI needs to know about the terminal's screen.
type State struct {
	Cols, Rows  int
	AltScreen   bool
	Mouse       bool   // the program handles the mouse
	ScrollLimit int    // how many lines back the view can scroll
	Pushed      uint64 // lines ever scrolled off the top
	Title       string
}

// State returns the current state of the screen.
func (s *Session) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.screen
	return State{Cols: c.cols, Rows: c.rows, AltScreen: c.altActive(), Mouse: c.mouse != MouseOff,
		ScrollLimit: c.scrollLimit(), Pushed: c.pushed, Title: c.title}
}

// Selection is a range of cells, both ends included. Line 0 is the first visible row.
type Selection struct{ X0, Y0, X1, Y1 int }

func (sel Selection) ordered() Selection {
	if sel.Y1 < sel.Y0 || sel.Y1 == sel.Y0 && sel.X1 < sel.X0 {
		return Selection{sel.X1, sel.Y1, sel.X0, sel.Y0}
	}
	return sel
}

// View returns the visible rows, scrolled back by off lines, as ANSI-styled text.
func (s *Session) View(off int, showCursor bool, sel *Selection) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.screen.rowsAt(off, showCursor, sel)
}

// SelectedText returns the selected text of a view scrolled back by off lines.
func (s *Session) SelectedText(off int, sel Selection) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.screen.selectedText(off, sel)
}

// Text returns all output still known, one string per line of text.
func (s *Session) Text(styled bool) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.screen.textLines(styled)
}

// Foreground returns the program that has the keyboard, and whether it is another one than the one
// the session was started with. Process group 0 means nothing runs.
func (s *Session) Foreground() (pgid int, other bool) {
	if s.Exited() {
		return 0, false
	}
	pgid, cmd := s.pty.Foreground(), s.command()
	return pgid, pgid != 0 && (cmd == nil || pgid != cmd.Process.Pid)
}

// ReadsKeys reports whether the program in the foreground handles single keys, as editors do.
func (s *Session) ReadsKeys() bool {
	return !s.Exited() && (s.State().AltScreen || s.pty.Raw())
}

// Interrupt asks the program in the foreground to stop.
func (s *Session) Interrupt(force bool) {
	if !s.Exited() && !s.pty.Interrupt(force, s.opts.Shell) {
		s.Send("\x03") // the terminal makes a signal of it
	}
}

// Done is closed once the program has ended and all its output has been read.
func (s *Session) Done() <-chan struct{} { return s.done }

// Exited reports whether the program has ended.
func (s *Session) Exited() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// Err returns how the program ended; nil is success. Call it once Done is closed.
func (s *Session) Err() error { return s.err }

// ExitText describes how the program ended.
func (s *Session) ExitText() string {
	var exit *exec.ExitError
	if errors.As(s.err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return "killed: " + ws.Signal().String()
		}
		return platform.ExitText(exit.ExitCode())
	}
	if s.err != nil {
		return s.err.Error()
	}
	return "exit status 0"
}

// Close hangs up on the program, as closing a terminal window does.
func (s *Session) Close() {
	if s.Exited() || !s.closing.CompareAndSwap(false, true) {
		return
	}
	cmd := s.command()
	if cmd == nil {
		s.Release()
		return
	}
	stop := s.pty.HangUp(cmd.Process.Pid, s.opts.Shell)
	go func() {
		select {
		case <-s.done:
		case <-time.After(hangupGrace):
			stop()
		}
	}()
}

// Release ends a session made with Open, once the output so far has been read.
func (s *Session) Release() { s.releaseOnce.Do(func() { close(s.released) }) }

// inputQueue holds input for a program that may be slow to read it.
type inputQueue struct {
	mu      sync.Mutex
	ready   *sync.Cond
	pending []byte
	closed  bool
}

const maxPendingInput = 64 << 20

func (q *inputQueue) init() { q.ready = sync.NewCond(&q.mu) }

func (q *inputQueue) put(p []byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed && len(q.pending)+len(p) <= maxPendingInput {
		q.pending = append(q.pending, p...)
		q.ready.Signal()
	}
}

// take waits for input and returns it, or nil once the queue is closed.
func (q *inputQueue) take() []byte {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.pending) == 0 && !q.closed {
		q.ready.Wait()
	}
	if q.closed {
		return nil
	}
	p := q.pending
	q.pending = nil
	return p
}

func (q *inputQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.ready.Broadcast()
}
