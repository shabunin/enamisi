//go:build linux || darwin

package term

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestSessionIsARealTerminal(t *testing.T) {
	s := start(t, Options{Argv: []string{"sh"}, Dir: t.TempDir(), Env: []string{"PS1=ready> ", "ENV="}})
	waitFor(t, s, "prompt", shows(s, "ready>"))
	s.Send("stty size; [ -t 0 ] && [ -t 1 ] && [ -t 2 ] && echo is-a-tty\r")
	waitFor(t, s, "terminal", shows(s, "\nis-a-tty"))
	waitFor(t, s, "size", shows(s, "\n10 60"))
	s.Resize(77, 20)
	s.Send("stty size\r")
	waitFor(t, s, "new size", shows(s, "\n20 77"))

	waitFor(t, s, "shell in the foreground again", func() bool {
		pgid, other := s.Foreground()
		return pgid == s.command().Process.Pid && !other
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

func TestTerminalForAnotherProgram(t *testing.T) {
	if !Supported() {
		t.Skip("no pseudo-terminals here")
	}
	s, err := Open(Options{Cols: 40, Rows: 5, Scrollback: 100})
	if err != nil {
		t.Fatal(err)
	}
	path := s.Path()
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
