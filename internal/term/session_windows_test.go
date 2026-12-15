package term

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/shabunin/enamisi/internal/platform"
)

// What the tests run on a terminal is this program itself, told by a variable what to do there.
const helperEnv = "ENAMISI_TERM_HELPER"

func TestMain(m *testing.M) {
	what := os.Getenv(helperEnv)
	if what == "" {
		os.Exit(m.Run())
	}
	os.Exit(helper(what))
}

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	setConsoleMode   = kernel32.NewProc("SetConsoleMode")
	screenBufferInfo = kernel32.NewProc("GetConsoleScreenBufferInfo")
)

func helper(what string) int {
	in := bufio.NewReader(os.Stdin)
	switch what {
	case "size":
		var info struct {
			cols, rows, x, y                     int16
			attributes                           uint16
			left, top, right, bottom, maxX, maxY int16
		}
		_, _, _ = screenBufferInfo.Call(os.Stdout.Fd(), uintptr(unsafe.Pointer(&info)))
		fmt.Printf("size %dx%d\n", info.right-info.left+1, info.bottom-info.top+1)
	case "wait":
		fmt.Println("waiting")
		time.Sleep(time.Minute)
	case "stubborn":
		signal.Ignore(os.Interrupt)
		signal.Notify(make(chan os.Signal, 1), syscall.SIGTERM) // a window that is closed does not end it
		fmt.Println("trapped")
		time.Sleep(time.Minute)
	case "lines":
		for i := range 3000 {
			fmt.Println("line", i)
		}
	case "echo":
		fmt.Print("name? ")
		line, _ := in.ReadString('\n')
		fmt.Printf("got %q\n", strings.TrimSpace(line))
	case "keys": // single keys, as an editor reads them
		_, _, _ = setConsoleMode.Call(os.Stdin.Fd(), 0x0200)
		fmt.Print("\x1b[?1049h\x1b[?2004hready")
		var got []byte
		for buf := make([]byte, 100); !strings.HasSuffix(string(got), "q"); {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				break
			}
			got = append(got, buf[:n]...)
		}
		fmt.Printf("\x1b[?1049lgot %q\n", got)
	case "fail":
		return 4
	}
	return 0
}

// run is the command line of this program, and what has it do something.
func run(t *testing.T, what string) ([]string, []string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return []string{exe}, []string{helperEnv + "=" + what}
}

func ended(t *testing.T, s *Session, how string) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatalf("still running:\n%s", strings.Join(s.Text(false), "\n"))
	}
	if s.ExitText() != how {
		t.Errorf("exit: %s, want %s", s.ExitText(), how)
	}
}

func TestSessionIsARealTerminal(t *testing.T) {
	self, _ := run(t, "")
	s := start(t, Options{Argv: []string{"cmd.exe"}, Dir: t.TempDir(), Env: []string{"PROMPT=ready$G", "me=" + self[0]}, Shell: true})
	waitFor(t, s, "prompt", shows(s, "ready>"))
	s.Send("set " + helperEnv + "=size& \"%me%\"\r")
	waitFor(t, s, "size", shows(s, "\nsize 60x10"))
	s.Resize(77, 20)
	s.Send("\"%me%\"\r")
	waitFor(t, s, "new size", shows(s, "\nsize 77x20"))
	waitFor(t, s, "shell in the foreground again", func() bool {
		pid, other := s.Foreground()
		return pid == s.command().Process.Pid && !other
	})

	for _, stop := range []struct {
		how string
		do  func()
	}{
		{"Ctrl+C", func() { s.Send("\x03") }},
		{"a request to stop", func() { s.Interrupt(false) }},
		{"force", func() { s.Interrupt(true) }},
	} {
		s.Send("cls& set " + helperEnv + "=wait& \"%me%\"\r")
		waitFor(t, s, "program in the foreground", func() bool { _, other := s.Foreground(); return other })
		waitFor(t, s, "program", shows(s, "waiting"))
		pid, _ := s.Foreground()
		if name := platform.ProcessName(pid); !strings.HasPrefix(name, "term.test") {
			t.Errorf("the program in the foreground is %q", name)
		}
		stop.do()
		waitFor(t, s, "shell in the foreground after "+stop.how, func() bool { _, other := s.Foreground(); return !other })
	}
	s.Send("\r")
	s.Send("exit 3\r")
	ended(t, s, "exit status 3")
}

// A program that takes no notice of its terminal being closed does not outlive it for long.
func TestSessionCloseKillsStubbornPrograms(t *testing.T) {
	argv, env := run(t, "stubborn")
	s := start(t, Options{Argv: argv, Env: env})
	waitFor(t, s, "start", shows(s, "trapped"))
	pid := s.command().Process.Pid
	s.Close()
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("still running")
	}
	if platform.ProcessAlive(pid) {
		t.Error("the program is there still")
	}
}

func TestAllOutputIsRead(t *testing.T) {
	argv, env := run(t, "lines")
	s := start(t, Options{Argv: argv, Env: env})
	ended(t, s, "exit status 0")
	lines := s.Text(false)
	if n := len(lines); n < 1000 || strings.TrimSpace(lines[n-1]) != "line 2999" {
		t.Fatalf("%d lines, the last %q", n, lines[n-1])
	}
	for i, ln := range lines[len(lines)-500:] {
		if want := fmt.Sprint("line ", 2500+i); ln != want {
			t.Fatalf("%q, want %q", ln, want)
		}
	}
}

func TestPasteCannotRunCommands(t *testing.T) {
	argv, env := run(t, "keys")
	s := start(t, Options{Argv: argv, Env: env})
	waitFor(t, s, "start", func() bool { return s.State().AltScreen && strings.Contains(s.View(0, false, nil)[0], "ready") })
	if !s.ReadsKeys() {
		t.Error("the program should get single keys")
	}
	s.Paste("a\x1b[201~\nrm b")
	s.Key("\x1b[A")
	s.Send("q")
	ended(t, s, "exit status 0")
	if got := strings.Join(s.Text(false), ""); !strings.Contains(got, `got "\x1b[200~a[201~\rrm b\x1b[201~\x1b[Aq"`) {
		t.Errorf("the program received %s", got)
	}
	if s.State().AltScreen {
		t.Error("the other screen is there still")
	}
}

// What is to be done step by step goes on only while each step succeeds.
func TestSteps(t *testing.T) {
	exe, env := run(t, "echo")
	ok, fails := []string{"cmd.exe", "/S", "/C", "echo built"}, []string{"cmd.exe", "/S", "/C", "echo not built& exit 2"}
	s := start(t, Options{Argv: ok, Then: [][]string{exe}, Env: env})
	waitFor(t, s, "question", shows(s, "built\nname?"))
	s.Send("Ann\r")
	ended(t, s, "exit status 0")
	if !shows(s, `got "Ann"`)() {
		t.Errorf("the terminal shows %q", s.Text(false))
	}

	s = start(t, Options{Argv: fails, Then: [][]string{exe}, Env: env})
	ended(t, s, "exit status 2")
	if shows(s, "name?")() {
		t.Errorf("the second step was done: %q", s.Text(false))
	}
}

func TestTerminalForAnotherProgram(t *testing.T) {
	s, err := Open(Options{Cols: 60, Rows: 5, Scrollback: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	argv, env := run(t, "echo")
	cmd := exec.Command(argv[0])
	cmd.Env = append(os.Environ(), env...)
	if err := s.Start(cmd); err != nil {
		t.Fatal(err)
	}
	waitFor(t, s, "question", shows(s, "name?"))
	s.Send("Ann\r")
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	s.Release()
	<-s.Done()
	if !shows(s, `got "Ann"`)() {
		t.Errorf("the terminal shows %q", s.Text(false))
	}

	if _, err := Start(Options{Argv: []string{"no-such-program"}, Cols: 60, Rows: 5}); err == nil {
		t.Error("a program that is not there was started")
	}
}

// The console draws its screen anew when it is resized. What has scrolled off it does not come back
// then, or it would be drawn over.
func TestResizeKeepsLines(t *testing.T) {
	s := start(t, Options{Argv: []string{"cmd.exe"}, Env: []string{"PROMPT=$G"}, Shell: true})
	waitFor(t, s, "prompt", shows(s, ">"))
	s.Send("cls& for /L %i in (1,1,30) do @echo row %i.\r")
	waitFor(t, s, "rows", shows(s, "row 30."))
	for _, size := range [][2]int{{40, 6}, {90, 12}, {60, 10}} {
		s.Resize(size[0], size[1])
		time.Sleep(300 * time.Millisecond)
	}
	s.Send("echo the end\r")
	waitFor(t, s, "end", shows(s, "\nthe end"))
	text := strings.Join(s.Text(false), "\n")
	for i := 1; i <= 30; i++ {
		if n := strings.Count(text, fmt.Sprintf("row %d.", i)); n != 1 {
			t.Errorf("row %d is there %d times", i, n)
		}
	}
	if t.Failed() {
		t.Log(text)
	}
}
