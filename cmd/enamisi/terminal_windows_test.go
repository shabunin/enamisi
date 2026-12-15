package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/term"
	"github.com/shabunin/enamisi/internal/tui"
)

// asEditor has the program of the tests be the editor: it is what the tests run in a terminal, and what
// a session is started as.
const asEditor = "ENAMISI_TEST_AS_EDITOR"

func TestMain(m *testing.M) {
	if os.Getenv(asEditor) != "" {
		if len(os.Args) == 3 && os.Args[1] == dialArg {
			dialTest(os.Args[2])
		} else {
			main()
		}
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "enamisi-test-")
	if err != nil {
		panic(err)
	}
	// Away from the settings, the history and the caches of whoever runs the tests.
	settings := filepath.Join(dir, "config", "enamisi", "config.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		panic(err)
	}
	// The shell is not to be the one that the tests are run from.
	if err := os.WriteFile(settings, []byte(`{"gopls": "off", "unused_functions": false, "vulnerabilities": false, "terminal_shell": "cmd"}`+"\n"), 0o644); err != nil {
		panic(err)
	}
	os.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	for _, k := range []string{"ENAMISI_CONFIG", "ENAMISI_HISTORY_DIR", "ENAMISI_INDEX_CACHE_DIR", sessionEnv} {
		_ = os.Unsetenv(k)
	}
	code := m.Run()
	platform.CleanupTemp()
	os.RemoveAll(dir)
	os.Exit(code)
}

// editor is the editor in a terminal, as its user sees it.
type editor struct {
	*testing.T
	*term.Session
}

func runEditor(t *testing.T, args ...string) editor {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s, err := term.Start(term.Options{Argv: append([]string{exe}, args...), Env: []string{asEditor + "=1"}, Dir: t.TempDir(), Cols: 100, Rows: 30, Scrollback: 100})
	if err != nil {
		t.Fatal(err)
	}
	e := editor{t, s}
	t.Cleanup(func() {
		s.Close()
		<-s.Done()
	})
	return e
}

func (e editor) screen() string {
	return tui.StripANSI(strings.Join(e.View(0, false, nil), "\n"))
}

// until waits until the screen shows something.
func (e editor) until(what string) {
	e.Helper()
	for end := time.Now().Add(15 * time.Second); !strings.Contains(e.screen(), what); time.Sleep(5 * time.Millisecond) {
		if e.Exited() || time.Now().After(end) {
			e.Fatalf("no %q (%v); the screen shows:\n%s", what, e.Exited(), e.screen())
		}
	}
}

// keys types keys one after another, at the speed of a person who is in a hurry.
func (e editor) keys(keys ...string) {
	for _, k := range keys {
		e.Key(k)
		time.Sleep(40 * time.Millisecond) // so that Esc is not taken for the start of something
	}
}

// click clicks on a text of the screen with the left button.
func (e editor) click(text string) {
	e.Helper()
	for y, row := range strings.Split(e.screen(), "\n") {
		if x := strings.Index(row, text); x >= 0 {
			x = utf8.RuneCountInString(row[:x])
			e.Mouse(0, x, y, true)
			e.Mouse(0, x, y, false)
			return
		}
	}
	e.Fatalf("no %q to click on:\n%s", text, e.screen())
}

// file waits until a file holds what it should.
func (e editor) file(path, want string) {
	e.Helper()
	got := ""
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		b, _ := os.ReadFile(path)
		if got = string(b); got == want {
			return
		}
	}
	e.Fatalf("%s holds %q, want %q; the screen shows:\n%s", path, got, want, e.screen())
}

// TestEditorInATerminal uses the editor as a person does: it types, pastes, clicks, makes the window
// larger, and saves.
func TestEditorInATerminal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := runEditor(t, "--direct", path)
	e.until("three")
	e.keys("o", "typed, й日🙂", "\x1b")
	e.until("typed, й日🙂")
	e.keys(":w\r")
	e.file(path, "one\ntyped, й日🙂\ntwo\nthree\n")

	// Keys that are more than one character, and those that a terminal could take for itself.
	e.keys("\x1b[B", "\x1b[B", "A", "!", "\x1b[D", "\x1b[D", "\x7f", "\x1b") // down, left, and one letter deleted
	e.until("thre!")
	e.keys("\x1a", "u", "\x12") // Ctrl+Z, undo, and Ctrl+R, redo
	e.until("thre!")
	e.keys("\x03", "gg", "dd", "\x1b")

	// A paste is one change, and is not typed.
	e.keys("O")
	e.Paste("pasted\n  as it is\n:q!\n")
	e.until("  as it is")
	e.keys("\x1b", ":w\r")
	e.file(path, "pasted\n  as it is\n:q!\n\ntyped, й日🙂\ntwo\nthre!\n")

	// A click puts the cursor where it is.
	if !e.State().Mouse {
		t.Fatal("the editor has not asked for the mouse")
	}
	e.until("two") // the menu of commands may have been over it
	e.click("two")
	e.keys("x", ":w\r")
	e.file(path, "pasted\n  as it is\n:q!\n\ntyped, й日🙂\nwo\nthre!\n")

	// The window is made larger, and smaller: the last line of the screen is where it ends.
	for _, size := range [][2]int{{130, 40}, {80, 20}} {
		e.Resize(size[0], size[1])
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			rows := strings.Split(e.screen(), "\n")
			if len(rows) == size[1] && strings.TrimSpace(rows[size[1]-1]) != "" && strings.Contains(rows[size[1]-1]+rows[size[1]-2], "NORMAL") {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("the screen of %v is not drawn:\n%s", size, e.screen())
			}
		}
	}

	e.keys(":q\r")
	select {
	case <-e.Done():
	case <-time.After(10 * time.Second):
		t.Fatalf("the editor has not ended:\n%s", e.screen())
	}
	if e.ExitText() != "exit status 0" || e.State().AltScreen {
		t.Errorf("it ended with %s, and left the other screen: %v", e.ExitText(), !e.State().AltScreen)
	}
}

// A terminal that is closed leaves what was not saved for the next start.
func TestTerminalThatIsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := runEditor(t, "--direct", path)
	e.until("one")
	e.keys("onot saved\x1b")
	e.until("not saved")
	e.Close()
	select {
	case <-e.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the editor runs on without its terminal")
	}
	e = runEditor(t, "--direct", path)
	e.until(":recover")
	e.keys(":recover\r")
	e.until("not saved")
}

// TestShellInTheEditor runs programs in the built-in terminal.
func TestShellInTheEditor(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	if err := os.WriteFile(path, []byte("package main\n\nimport \"fmt\"\n\nfunc main() {\n\tvar name string\n\tfmt.Print(\"name? \")\n\tfmt.Scan(&name)\n\tfmt.Println(\"hello\", name)\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module demo\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := runEditor(t, "--direct", path)
	e.until("func main")
	e.keys(":!set /a 6*7\r")
	e.until("42")

	e.keys(":run\r")
	e.until("name? ")
	e.click("Output")
	e.keys("Ann\r")
	e.until("hello Ann")
	e.until("exit status 0")

	// Debugged, the program is in the same place, and can be typed into too.
	if platform.ResolveTool("dlv") == "" {
		t.Skip("no debugger is installed")
	}
	e.keys("\x1b", "9G", ":break\r", ":debug\r")
	e.until("via dlv")
	e.keys("\x1bOP", "c") // the keys are not to hide the rest
	e.click("Output")
	e.until("name? ")
	e.keys("Bob\r")
	e.until("name = Bob") // stopped at the line, with the value beside the code
	e.keys("\x1b", "c")
	e.until("hello Bob")
	e.until("process exited") // the line is too short for the rest
	e.keys("x", ":qa!\r")
	select {
	case <-e.Done():
	case <-time.After(10 * time.Second):
		t.Fatalf("the editor has not ended:\n%s", e.screen())
	}
}
