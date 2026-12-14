package term

import (
	"fmt"
	"math/rand"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func screenText(s *Screen) string {
	var rows []string
	for _, l := range s.buf.lines {
		var sb strings.Builder
		for _, c := range l.cells {
			if c.width > 0 {
				if c.ch == 0 {
					c.ch = ' '
				}
				sb.WriteRune(c.ch)
			}
		}
		rows = append(rows, strings.TrimRight(sb.String(), " "))
	}
	return strings.TrimRight(strings.Join(rows, "\n"), "\n")
}

func TestScreenDrawing(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"wrap", "abcdefghijkl", "abcdefghij\nkl"},
		{"no wrap until needed", "abcdefghij\r\nk", "abcdefghij\nk"},
		{"autowrap off", "\x1b[?7labcdefghijkl", "abcdefghil"},
		{"wide char at the edge", "abcdefghi日", "abcdefghi\n日"},
		{"half a wide char overwritten", "日本\x1b[2Gx", " x本"},
		{"cursor addressing", "\x1b[2;3Hx\x1b[Hy", "y\n  x"},
		{"erase", "abcdef\x1b[3D\x1b[K", "abc"},
		{"insert and delete", "abcdef\x1b[1G\x1b[2@\x1b[6G\x1b[P", "  abcef"},
		{"scroll region", "1\r\n2\r\n3\r\n4\x1b[2;3r\x1b[3;1H\n", "1\n3\n\n4"},
		{"reverse index", "1\r\n2\x1b[H\x1bM", "\n1\n2"},
		{"insert lines", "1\r\n2\r\n3\x1b[2H\x1b[L", "1\n\n2\n3"},
		{"delete lines", "1\r\n2\r\n3\x1b[1H\x1b[M", "2\n3"},
		{"line drawing", "\x1b(0lqk\x1b(Bq", "┌─┐q"},
		{"repeat", "x\x1b[3b", "xxxx"},
		{"tabs", "a\tb", "a       b"},
		{"split UTF-8 garbage", "a\xd0b\xffc", "a�b�c"},
		{"unknown sequences are skipped", "a\x1b[?9999h\x1b[>4;2m\x1bP+q544e\x1b\\\x1b]8;;http://x\x1b\\b\x1b_x\x1b\\c", "abc"},
		{"alternate screen", "main\x1b[?1049h\x1b[Halt\x1b[?1049l!", "main!"},
		{"save and restore", "ab\x1b7cd\x1b8X", "abXd"},
	} {
		s := newScreen(10, 4, 100)
		for i := range len(tc.in) { // one byte at a time, as a slow program may write
			s.Write([]byte{tc.in[i]})
		}
		if got := screenText(s); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestScreenStyles(t *testing.T) {
	s := newScreen(20, 1, 0)
	s.Write([]byte("\x1b[1;31ma\x1b[0;48;5;200mb\x1b[0;38;2;1;2;3mc\x1b[38:2::4:5:6md\x1b[4:3;58;5;1me\x1b[0;7mf\x1b[mg"))
	want := "\x1b[0;1;31ma\x1b[0;48;5;200mb\x1b[0;38;2;1;2;3mc\x1b[0;38;2;4;5;6md\x1b[0;4;38;2;4;5;6me\x1b[0;7mf\x1b[0mg"
	if got := s.rowsAt(0, false, nil)[0]; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestScreenQueries(t *testing.T) {
	s := newScreen(10, 4, 0)
	s.Write([]byte("\x1b[3;5H\x1b[6n\x1b[c\x1b[?2004h\x1b[?2004$p\x1b[18t"))
	if got, want := string(s.replies), "\x1b[3;5R\x1b[?62;22c\x1b[?2004;1$y\x1b[8;4;10t"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestScreenScrollbackAndResize(t *testing.T) {
	s := newScreen(20, 4, 100)
	long := strings.Repeat("0123456789", 5)
	s.Write([]byte("first\r\n" + long + "\r\n日本語日本語日本語日本語\r\n$ "))
	if got := s.textLines(false); strings.Join(got, "|") != "first|"+long+"|日本語日本語日本語日本語|$" {
		t.Fatalf("text %q", got)
	}
	before := strings.Join(s.textLines(false), "|")
	for _, size := range [][2]int{{7, 3}, {50, 10}, {3, 2}, {1, 1}, {31, 5}, {20, 4}} {
		s.resize(size[0], size[1])
		if got := strings.Join(s.textLines(false), "|"); size[0] > 1 && got != before {
			t.Errorf("after resizing to %v: %q", size, got)
		}
		if len(s.buf.lines) != size[1] || len(s.buf.lines[0].cells) != size[0] {
			t.Fatalf("size %v not applied", size)
		}
	}
	s.Write([]byte("x"))
	if got := s.textLines(false); got[len(got)-1] != "$ x" {
		t.Errorf("the cursor was lost: %q", got)
	}

	// A full-screen program is not rewrapped, and the main screen survives beneath it.
	s.Write([]byte("\x1b[?1049h\x1b[Hfull"))
	s.resize(12, 6)
	s.resize(20, 4)
	if s.scrollLimit() != 0 || !strings.HasPrefix(screenText(s), "full") {
		t.Errorf("alternate screen: %q", screenText(s))
	}
	s.Write([]byte("\x1b[?1049l"))
	if got := s.textLines(false); got[len(got)-1] != "$ x" {
		t.Errorf("main screen: %q", got)
	}

	many := newScreen(10, 2, 50)
	for i := range 1000 {
		fmt.Fprintf(writer{many}, "%d\r\n", i)
	}
	if n := len(many.scrollback); n < 50 || n > 63 {
		t.Errorf("%d lines of scrollback, want about 50", n)
	}
}

type writer struct{ s *Screen }

func (w writer) Write(p []byte) (int, error) { w.s.Write(p); return len(p), nil }

func TestSelection(t *testing.T) {
	s := newScreen(10, 3, 100)
	s.Write([]byte("one\r\ntwo\r\n0123456789abc\r\nend"))
	if got := s.selectedText(0, Selection{X0: 1, Y0: 2, X1: 2, Y1: 0}); got != "23456789abc\nen" {
		t.Errorf("%q", got)
	}
	if got := s.selectedText(2, Selection{X0: 1, Y0: 0, X1: 1, Y1: 1}); got != "ne\ntw" {
		t.Errorf("%q", got)
	}
	if got := s.rowsAt(0, false, &Selection{X0: 1, Y0: 2, X1: 1, Y1: 2})[2]; got != "e\x1b[0;7mn\x1b[0md" {
		t.Errorf("%q", got)
	}
	// The blanks after the text of a selected line are shown selected too.
	if got := s.rowsAt(0, false, &Selection{X0: 2, Y0: 2, X1: 4, Y1: 2})[2]; got != "en\x1b[0;7md  \x1b[0m" {
		t.Errorf("selection past the text: %q", got)
	}
}

// A hidden wide character is two blank columns, both in its style.
func TestHiddenWideCharacter(t *testing.T) {
	s := newScreen(10, 1, 0)
	s.Write([]byte("a\x1b[8;41m世\x1b[0mb"))
	if got := s.rowsAt(0, false, nil)[0]; got != "a\x1b[0;41m  \x1b[0mb" {
		t.Errorf("%q", got)
	}
}

func TestScreenSurvivesGarbage(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	pieces := []string{"\x1b[", "\x1b]", "\x1b", "日", "x", ";", "99999", "5", "H", "r", "J", "K", "L", "M", "P", "@", "S", "T", "m", "?1049h", "?1049l",
		"\n", "\r", "\t", "\b", "\x1bM", "\x1b7", "\x1b8", "h", "4", "X", "Z", "I", "b", "\x07", "\x1b\\", "38;5;", "\x1bc", "\xff", "?6h"}
	for range 300 {
		s := newScreen(1+r.Intn(20), 1+r.Intn(8), r.Intn(20))
		for range 300 {
			s.Write([]byte(pieces[r.Intn(len(pieces))]))
			if r.Intn(20) == 0 {
				s.resize(1+r.Intn(20), 1+r.Intn(8))
			}
		}
		off := r.Intn(30)
		s.rowsAt(off, true, &Selection{X0: r.Intn(40), Y0: -2, X1: r.Intn(40), Y1: 12})
		s.selectedText(off, Selection{X0: 3, Y0: -2, X1: 30, Y1: 12})
		s.textLines(true)
	}
}

func start(t *testing.T, o Options) *Session {
	t.Helper()
	if !Supported() {
		t.Skip("no pseudo-terminals here")
	}
	if o.Cols == 0 {
		o.Cols, o.Rows = 60, 10
	}
	o.Scrollback = 1000
	s, err := Start(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func waitFor(t *testing.T, s *Session, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %s; the terminal shows:\n%s", what, strings.Join(s.Text(false), "\n"))
		}
	}
}

func shows(s *Session, text string) func() bool {
	return func() bool { return strings.Contains(strings.Join(s.Text(false), "\n"), text) }
}

func TestSessionIsARealTerminal(t *testing.T) {
	s := start(t, Options{Argv: []string{"sh"}, Dir: t.TempDir(), Env: []string{"PS1=ready> ", "ENV="}})
	waitFor(t, s, "prompt", shows(s, "ready>"))
	s.Send("tty; stty size; [ -t 0 ] && [ -t 1 ] && [ -t 2 ] && echo is-a-tty\r")
	waitFor(t, s, "terminal", shows(s, "\nis-a-tty"))
	waitFor(t, s, "size", shows(s, "\n10 60"))
	s.Resize(77, 20)
	s.Send("stty size\r")
	waitFor(t, s, "new size", shows(s, "\n20 77"))

	waitFor(t, s, "shell in the foreground again", func() bool {
		pgid, other := s.Foreground()
		return pgid == s.cmd.Process.Pid && !other
	})
	s.Send("sleep 100; echo after\r")
	waitFor(t, s, "sleep in the foreground", func() bool { _, other := s.Foreground(); return other })
	s.Send("\x03")
	waitFor(t, s, "shell in the foreground", func() bool { _, other := s.Foreground(); return !other })

	s.Send("exit 3\r")
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the shell did not exit")
	}
	if s.ExitText() != "exit status 3" {
		t.Errorf("exit: %s", s.ExitText())
	}
}

func TestSessionCloseKillsStubbornPrograms(t *testing.T) {
	s := start(t, Options{Argv: []string{"sh", "-c", "trap '' HUP INT TERM; echo trapped; while :; do sleep 1; done"}})
	waitFor(t, s, "start", shows(s, "trapped"))
	s.Close()
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("still running")
	}
	if s.ExitText() != "killed: killed" {
		t.Errorf("exit: %s", s.ExitText())
	}
}

func TestPasteCannotRunCommands(t *testing.T) {
	s := start(t, Options{Argv: []string{"sh", "-c", "stty raw -echo; printf '\\033[?2004hgo'; head -c 23 | od -An -c"}})
	waitFor(t, s, "start", shows(s, "go"))
	s.Paste("a\x1b[201~\nrm b")
	waitFor(t, s, "paste", func() bool { return s.Exited() })
	got := strings.Join(strings.Fields(strings.Join(s.Text(false), " ")), "")
	if !strings.Contains(got, `033[200~a[201~\rrmb033[201~`) {
		t.Errorf("the program received %q", got)
	}
}

func TestFullScreenProgram(t *testing.T) {
	vim, err := exec.LookPath("vim")
	if err != nil {
		t.Skip("vim is not installed")
	}
	s := start(t, Options{Argv: []string{vim, "-u", "NONE", "-N", "-i", "NONE"}, Dir: t.TempDir()})
	waitFor(t, s, "vim", func() bool {
		return s.State().AltScreen && strings.Contains(strings.Join(s.View(0, false, nil), "\n"), "~")
	})
	s.Send("ihello from vim\x1b")
	waitFor(t, s, "text", func() bool { return strings.Contains(s.View(0, false, nil)[0], "hello from vim") })
	if !s.ReadsKeys() {
		t.Error("vim should get single keys")
	}
	s.Send(":q!\r")
	waitFor(t, s, "exit", s.Exited)
	if s.State().AltScreen || s.Err() != nil {
		t.Errorf("after vim: alt %v, %v", s.State().AltScreen, s.Err())
	}
}

func BenchmarkScreen(b *testing.B) {
	s := newScreen(120, 30, 5000)
	chunk := []byte(strings.Repeat("\x1b[32mok\x1b[0m   some/package/name 0.123s [no test files] and more text\r\n", 100))
	b.SetBytes(int64(len(chunk)))
	for b.Loop() {
		s.Write(chunk)
	}
}

func TestTerminalForAnotherProgram(t *testing.T) {
	if !Supported() {
		t.Skip("no pseudo-terminals here")
	}
	s, path, err := Open(Options{Cols: 40, Rows: 5, Scrollback: 100})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "exec <"+path+" >"+path+" 2>&1; tty; read x; echo got $x")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s.Send("hello\r")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	s.Release()
	<-s.Done()
	if text := strings.Join(s.Text(false), "\n"); !strings.Contains(text, path) || !strings.Contains(text, "got hello") {
		t.Errorf("the terminal shows %q", text)
	}
	s.Close()
}

func TestOnNotifyDoesNotDeadlockSession(t *testing.T) {
	if !Supported() {
		t.Skip("no pseudo-terminals here")
	}
	got := make(chan string, 1)
	ready := make(chan *Session, 1)
	sess, err := Start(Options{
		Argv:       []string{"sh", "-c", `printf '\033]9;ping\007'`},
		Cols:       40,
		Rows:       5,
		Scrollback: 50,
		OnNotify: func(text string) {
			s := <-ready
			_ = s.State() // would deadlock if OnNotify ran while holding Session.mu
			select {
			case got <- text:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ready <- sess
	defer sess.Close()
	select {
	case msg := <-got:
		if msg != "ping" {
			t.Errorf("notification %q, want ping", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for OnNotify (possible deadlock)")
	}
}
