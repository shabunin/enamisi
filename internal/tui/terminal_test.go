package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/term"
	"github.com/shabunin/enamisi/internal/ui"
)

// terminalApp is an IDE with a plain POSIX shell in its Terminal tab.
func terminalApp(t *testing.T, files map[string]string) (*App, string) {
	t.Helper()
	if !term.Supported() {
		t.Skip("no pseudo-terminals here")
	}
	t.Setenv("PS1", "ready> ")
	t.Setenv("ENV", "")
	shell := posixShell(t)
	app, root := newProject(t, files)
	app.Settings.TerminalShell = shell
	t.Cleanup(app.CloseTerminals)
	return app, root
}

// posixShell returns a shell that takes the scripts of these tests, and finds the programs in them. On
// Windows it is the one that comes with Git.
func posixShell(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return "/bin/sh"
	}
	out, err := exec.Command("git", "--exec-path").Output() // mingw64/libexec/git-core
	bin := filepath.Join(strings.TrimSpace(string(out)), "..", "..", "..", "usr", "bin")
	if _, missing := os.Stat(filepath.Join(bin, "sh.exe")); err != nil || missing != nil {
		t.Skip("no POSIX shell here")
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return filepath.Join(bin, "sh.exe")
}

func newProject(t *testing.T, files map[string]string) (*App, string) {
	t.Helper()
	root := t.TempDir()
	for name, src := range files {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return NewApp(fs.NewOSFS(), 120, 40, OutputCallbacks{}, root), root
}

// ownSettings gives a test a settings file of its own, in which what starts other programs by
// itself is off, as it is for every test: gopls, and the checks of whole modules.
func ownSettings(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"gopls": "off", "unused_functions": false, "vulnerabilities": false, "true_color": "off", "problem_underline": "straight"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENAMISI_CONFIG", path)
}

func press(app *App, keys ...string) {
	for _, k := range keys {
		app.HandleKey(k)
	}
}

func typeKeys(app *App, text string) {
	for _, r := range text {
		app.HandleKey(string(r))
	}
}

// until handles background events until cond holds.
func until(t *testing.T, app *App, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for !cond() {
		select {
		case fn := <-app.Events:
			fn()
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatalf("no %s; status %q; terminal:\n%s\noutput:\n%s", what, app.StatusMsg, app.TerminalText(), strings.Join(app.OutputLines, "\n"))
		}
	}
}

func terminalShows(app *App, text string) func() bool {
	return func() bool { return strings.Contains(app.TerminalText(), text) }
}

// frame returns the screen as plain text, as the user sees it.
func frame(app *App) string {
	app.RenderFrame()
	var sb strings.Builder
	for _, ln := range strings.Split(app.composeTiledCanvas().RenderANSI(), "\r\n") {
		sb.WriteString(ui.StripANSI(ln))
		sb.WriteByte('\n')
	}
	return sb.String()
}

func openTerminal(t *testing.T, app *App) {
	t.Helper()
	app.FocusPanel("terminal")
	app.Render()
	until(t, app, "prompt", terminalShows(app, "ready>"))
}

func TestTerminalRunsARealShell(t *testing.T) {
	app, root := terminalApp(t, map[string]string{"a.txt": "\n"})
	openTerminal(t, app)

	pwd := "pwd"
	if runtime.GOOS == "windows" {
		pwd = "pwd -W" // as Windows calls it
	}
	typeKeys(app, pwd+"; stty size; cd /; export X=kept")
	press(app, "\r")
	until(t, app, "project directory", terminalShows(app, "\n"+filepath.ToSlash(root)))
	r := app.shellPane.rect
	until(t, app, "panel size", terminalShows(app, "\n"+strconv.Itoa(r.H)+" "+strconv.Itoa(r.W)))
	typeKeys(app, `echo "$PWD $X"`)
	press(app, "\r")
	until(t, app, "shell state", terminalShows(app, "\n/ kept"))

	// A program that reads its input, and Ctrl+D to end it.
	typeKeys(app, `printf 'Name: '; read n; echo "Hi $n"; cat; echo end`)
	press(app, "\r")
	until(t, app, "question", terminalShows(app, "\nName:"))
	typeKeys(app, "Їжак")
	press(app, "\r")
	until(t, app, "greeting", terminalShows(app, "\nHi Їжак"))
	press(app, "\x04")
	until(t, app, "end", terminalShows(app, "\nend"))

	// Esc at the prompt goes back to the editor, also while a program runs; Ctrl+C stops it.
	typeKeys(app, "sleep 100")
	press(app, "\r")
	until(t, app, "sleep", func() bool { name, _, ok := app.terminalTask(); return ok && name == "sleep" })
	if app.ActiveTaskCount() != 1 {
		t.Errorf("%d tasks, want the sleep", app.ActiveTaskCount())
	}
	press(app, "\x1b")
	if app.Focus != "editor" {
		t.Fatalf("Esc left the focus in %q", app.Focus)
	}
	app.FocusPanel("terminal")
	press(app, "\x03")
	until(t, app, "interrupt", func() bool { return !app.terminalBusy() })

	typeKeys(app, "sleep 100")
	press(app, "\r")
	// Before the shell has started it, it is still the shell itself, which may take no notice.
	until(t, app, "sleep", func() bool { name, _, ok := app.terminalTask(); return ok && name == "sleep" })
	app.executeExCommand("stop")
	until(t, app, ":stop", func() bool { return !app.terminalBusy() })

	// When the shell ends, Enter starts another.
	typeKeys(app, "exit 7")
	press(app, "\r")
	until(t, app, "exit", func() bool { return strings.Contains(frame(app), "exit status 7") })
	press(app, "\r")
	until(t, app, "new shell", func() bool { return app.shellPane.live() && strings.Contains(app.TerminalText(), "ready>") })
}

func TestTerminalRunsFullScreenPrograms(t *testing.T) {
	app, root := terminalApp(t, map[string]string{"a.txt": "\n"})
	if _, err := exec.LookPath("vim"); err != nil {
		t.Skip("vim is not installed")
	}
	openTerminal(t, app)
	typeKeys(app, "vim -u NONE -N -i NONE note.txt")
	press(app, "\r")
	until(t, app, "vim", func() bool { return app.shellPane.sess.State().AltScreen && strings.Contains(frame(app), `"note.txt"`) })

	// Esc and everything else is vim's, until Ctrl+\.
	typeKeys(app, "ihello")
	press(app, "\x1b")
	typeKeys(app, ":w")
	press(app, "\r")
	until(t, app, "saved file", func() bool { b, _ := os.ReadFile(filepath.Join(root, "note.txt")); return string(b) == "hello\n" })
	// Vim may draw the text only after it has saved it.
	until(t, app, "text on the screen", func() bool { return strings.Contains(frame(app), "hello") })
	if app.Focus != "bottom" {
		t.Fatalf("focus %q", app.Focus)
	}
	press(app, keyLeaveTerminal)
	if app.Focus != "editor" {
		t.Fatalf(`Ctrl+\ left the focus in %q`, app.Focus)
	}
	app.leftTerminalAt = time.Time{}
	press(app, keyLeaveTerminal)
	if app.Focus != "bottom" {
		t.Fatalf(`Ctrl+\ did not return to the terminal`)
	}
	typeKeys(app, ":q")
	press(app, "\r")
	until(t, app, "vim to exit", func() bool { return !app.shellPane.sess.State().AltScreen && !app.terminalBusy() })
}

func TestTerminalMouse(t *testing.T) {
	app, _ := terminalApp(t, map[string]string{"a.txt": "\n"})
	var copied string
	app.CB.CopyClip = func(s string) { copied = s }
	openTerminal(t, app)
	typeKeys(app, "clear; seq 1 100; echo selectable")
	press(app, "\r")
	until(t, app, "output", terminalShows(app, "\nselectable"))
	app.Render()
	r := app.shellPane.rect

	// The wheel scrolls back.
	for range 5 {
		app.HandleTerminalMouse(64, r.X+2, r.Y+1, true)
	}
	if app.shellPane.off != 15 {
		t.Errorf("scrolled %d lines, want 15", app.shellPane.off)
	}
	for range 9 {
		app.HandleTerminalMouse(65, r.X+2, r.Y+1, true)
	}

	// Dragging selects and copies.
	row := -1
	for y, ln := range app.shellPane.sess.View(0, false, nil) {
		if strings.HasPrefix(ln, "selectable") {
			row = r.Y + y
		}
	}
	app.HandleTerminalMouse(0, r.X, row, true)
	app.HandleTerminalMouse(32, r.X+5, row, true)
	app.HandleTerminalMouse(0, r.X+5, row, false)
	if copied != "select" {
		t.Errorf("copied %q", copied)
	}

	// Outside the terminal the mouse is the IDE's, and inside it is the program's if it asks for it.
	if app.HandleTerminalMouse(0, 1, 5, true) {
		t.Error("took a click on the explorer")
	}
	typeKeys(app, `stty raw -echo; printf '\033[?1000h\033[?1006hgo'; head -c 9 | od -An -c; stty sane`)
	press(app, "\r")
	until(t, app, "mouse program", func() bool { return app.shellPane.sess.State().Mouse })
	app.HandleTerminalMouse(0, r.X+3, r.Y+2, true)
	until(t, app, "click", func() bool {
		return strings.Contains(strings.Join(strings.Fields(app.TerminalText()), ""), "033[<0;4;3M")
	})
}

func TestRunIsInteractive(t *testing.T) {
	if platform.ResolveTool("python3") == "" {
		t.Skip("python3 is not installed")
	}
	app, root := terminalApp(t, map[string]string{"ask.py": "import sys\nprint(sys.stdin.isatty(), sys.stdout.isatty())\nn = input('Name? ')\nprint('Hi', n)\nundefined_name\n"})
	app.OpenFile(filepath.Join(root, "ask.py"))
	app.Render()
	app.RunActiveTarget("")
	until(t, app, "question", terminalShows(app, "True True\nName?"))
	app.FocusPanel("output")
	typeKeys(app, "Ann")
	press(app, "\r")
	until(t, app, "end", func() bool { return app.runPane == nil })
	out := ui.StripANSI(strings.Join(app.OutputLines, "\n"))
	for _, want := range []string{"ask.py", "Hi Ann", "NameError", "exit status 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}

	// Output arrives while a program runs, and :stop ends it.
	app.executeExCommand(`!echo started; sleep 100`)
	until(t, app, "output", terminalShows(app, "started"))
	if !strings.Contains(frame(app), "started") {
		t.Error("the Output tab does not show a running program")
	}
	app.executeExCommand("stop")
	until(t, app, "stop", func() bool { return app.runPane == nil })
	if out := strings.Join(app.OutputLines, "\n"); !strings.Contains(out, "cancelled") {
		t.Errorf("after :stop:\n%s", out)
	}
}

func TestDebuggedProgramHasATerminal(t *testing.T) {
	if platform.ResolveTool("python3") == "" {
		t.Skip("python3 is not installed")
	}
	app, root := terminalApp(t, map[string]string{"ask.py": "n = input('Name? ')\nprint('Hi', n)\nx = 1\nwhile x:\n    pass\n"})
	app.OpenFile(filepath.Join(root, "ask.py"))
	app.Render()
	app.StartDebugger("")
	until(t, app, "session", func() bool { return app.Debug != nil })
	if app.Debug.Exited || !app.isDebugMode() {
		t.Fatalf("%+v", app.Debug.CurrentStep())
	}

	// The program waits for input, and the IDE does not wait for it.
	press(app, "n")
	if !app.Debug.Running || !strings.Contains(frame(app), "Running") {
		t.Fatal("the program does not run")
	}
	app.FocusPanel("output")
	until(t, app, "question", func() bool { return strings.Contains(frame(app), "Name?") })
	typeKeys(app, "Ann")
	press(app, "\r")
	until(t, app, "next line", func() bool { return !app.Debug.Running })
	if st := app.Debug.CurrentStep(); st.Line != 2 {
		t.Fatalf("at line %d: %s", st.Line, app.StatusMsg)
	}

	// Let it loop, pause it, and stop it while it loops again.
	app.Focus = "editor"
	press(app, "c")
	until(t, app, "greeting", terminalShows(app, "Hi Ann"))
	press(app, "c")
	until(t, app, "pause", func() bool { return !app.Debug.Running })
	if st := app.Debug.CurrentStep(); app.Debug.Exited || st.Line < 4 {
		t.Fatalf("paused at %+v", st)
	}
	press(app, "c")
	press(app, "x")
	if app.Debug != nil {
		t.Fatal("not stopped")
	}
	until(t, app, "output", func() bool { return strings.Contains(strings.Join(app.OutputLines, "\n"), "Hi Ann") })
}

func TestConditionOfABreakpointIsChecked(t *testing.T) {
	if platform.ResolveTool("python3") == "" {
		t.Skip("python3 is not installed")
	}
	app, root := terminalApp(t, map[string]string{"sum.py": "total = 0\nfor i in range(10):\n    total += i\nprint(total)\n"})
	file := filepath.Join(root, "sum.py")
	app.OpenFile(file)
	app.Render()
	app.StartDebugger("")
	until(t, app, "session", func() bool { return app.Debug != nil })
	t.Cleanup(func() { debugger.SetBreakpointCond(file, 3, "") })
	app.ActiveBuffer().Cursor.Line = 2

	// One that makes no sense is refused, and leaves no breakpoint behind.
	app.executeExCommand("cond i ==")
	if !strings.HasPrefix(app.StatusMsg, "Refused: condition `i ==` at sum.py:3") || app.Breakpoints[file][3] || app.BreakpointConds[file][3] != "" {
		t.Fatalf("%q, breakpoint %v, condition %q", app.StatusMsg, app.Breakpoints[file][3], app.BreakpointConds[file][3])
	}
	app.executeExCommand("cond i == 7")
	if !strings.Contains(app.StatusMsg, "when `i == 7`") {
		t.Fatal(app.StatusMsg)
	}
	// Nor does it take the place of one that was right.
	app.executeExCommand("cond i >")
	if !strings.HasPrefix(app.StatusMsg, "Refused:") || app.BreakpointConds[file][3] != "i == 7" || !app.Breakpoints[file][3] {
		t.Fatalf("%q, condition %q", app.StatusMsg, app.BreakpointConds[file][3])
	}
	press(app, "c")
	until(t, app, "stop", func() bool { return !app.Debug.Running })
	if st := app.Debug.CurrentStep(); st.Line != 3 {
		t.Fatalf("at line %d: %s", st.Line, app.StatusMsg)
	}
	if got, _ := app.Debug.EvaluateWatch("total"); got != "21" {
		t.Errorf("stopped when total is %s, not when i == 7", got)
	}
	press(app, "x")
}

// A breakpoint that the debugger cannot set is told of, and its line is not marked.
func TestBreakpointWhereNothingRunsIsRefused(t *testing.T) {
	for _, tool := range []string{"go", "dlv"} {
		if platform.ResolveTool(tool) == "" {
			t.Skip(tool + " is not installed")
		}
	}
	app, root := terminalApp(t, map[string]string{
		"go.mod":  "module probe\n\ngo 1.22\n",
		"main.go": "package main\n\nfunc main() {\n\ttotal := 0\n\t// nothing runs here\n\ttotal++\n\tprintln(total)\n}\n",
	})
	file := filepath.Join(root, "main.go")
	app.OpenFile(file)
	app.Render()
	app.StartDebugger("")
	until(t, app, "session", func() bool { return app.Debug != nil })
	if app.Debug.Exited {
		t.Fatal(app.Debug.CurrentStep().Note)
	}
	app.ActiveBuffer().Cursor.Line = 4
	press(app, "b")
	if !strings.HasPrefix(app.StatusMsg, "Refused: no breakpoint at main.go:5: ") || app.Breakpoints[file][5] || app.Debug.Breakpoints[file][5] {
		t.Fatalf("%q, marked %v", app.StatusMsg, app.Breakpoints[file][5])
	}
	app.ActiveBuffer().Cursor.Line = 6
	press(app, "b")
	if !strings.HasPrefix(app.StatusMsg, "Set breakpoint") || !app.Breakpoints[file][7] {
		t.Fatalf("%q, marked %v", app.StatusMsg, app.Breakpoints[file][7])
	}
	press(app, "c")
	until(t, app, "stop", func() bool { return !app.Debug.Running })
	if st := app.Debug.CurrentStep(); st.Line != 7 {
		t.Fatalf("at line %d: %s", st.Line, app.StatusMsg)
	}
	press(app, "x")
}

// Ctrl+\ twice from a program that runs in Output goes back to Output and to that program: here
// it is SIGQUIT, which ends sleep. It is not given to the shell of the Terminal tab.
func TestLeaveKeyTwiceReachesTheProgramOfOutput(t *testing.T) {
	app, _ := terminalApp(t, map[string]string{"a.txt": "\n"})
	app.executeExCommand(`!echo started; exec sleep 100`)
	until(t, app, "output", terminalShows(app, "started"))
	app.FocusPanel("output")
	press(app, keyLeaveTerminal)
	if app.Focus != "editor" {
		t.Fatalf(`Ctrl+\ left the focus in %q`, app.Focus)
	}
	press(app, keyLeaveTerminal)
	if app.Focus != "bottom" || app.BottomTab != "output" {
		t.Fatalf(`Ctrl+\ twice went to %q, tab %q`, app.Focus, app.BottomTab)
	}
	until(t, app, "the program to quit", func() bool { return app.runPane == nil })
	if app.shellPane.live() {
		t.Error("a shell was started for the key")
	}
}
