package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

func TestMovedLine(t *testing.T) {
	lines := func(s string) []string { return strings.Split(s, " ") }
	for _, c := range []struct {
		before, now string
		line, want  int
		gone        bool
	}{
		{"a b c d", "a b c d", 2, 2, false},
		{"a b c d", "a new b c d", 2, 3, false}, // a line added above
		{"a b c d", "a c d", 2, 1, false},       // a line removed above
		{"a b c d", "a b d", 2, 0, true},        // its own line removed
		{"a b c d", "a b C d", 2, 2, false},     // edited in place
		{"a b c d", "a b c1 c2 d", 2, 2, false}, // split in two
		{"a b c d", "a bc d", 2, 1, false},      // joined with the line above
		{"a b c d", "a x y c z d", 2, 3, false}, // rewritten around it: where its text is now
		{"a b c d", "a b c d e f", 3, 3, false}, // lines added below
		{"a b c d e", "e d c b a", 1, 3, false}, // all moved: where its text is now
		{"a b b d", "a x b b y d", 2, 2, false}, // its text is in two places: as far in as it was
		{"a b c d", "new a b c d", 0, 1, false}, // a line added at the top
	} {
		got, there := editor.MovedLine(c.line, lines(c.before), lines(c.now))
		if there == c.gone || there && got != c.want {
			t.Errorf("%q -> %q: line %d is at %d (there %v), want %d (gone %v)", c.before, c.now, c.line, got, there, c.want, c.gone)
		}
	}
}

const breakpointsSource = "package main\n\nfunc main() {\n\ttotal := 0\n\tfor i := 0; i < 3; i++ {\n\t\ttotal += i\n\t}\n\tprintln(total)\n}\n"

// ex runs a command of the command line.
func ex(app *App, line string) {
	if app.VimMode != editor.VimDebug { // where Esc would leave the debugger's keys
		press(app, "\x1b")
	}
	press(app, ":")
	typeKeys(app, line)
	press(app, "\r")
}

func TestBreakpointsAreKeptAndFollowEdits(t *testing.T) {
	app, root := newProject(t, map[string]string{"go.mod": "module probe\n\ngo 1.22\n", "main.go": breakpointsSource})
	file := filepath.Join(root, "main.go")
	app.OpenFile(file)
	at := func(line int) { app.ActiveBuffer().Cursor.Line = line - 1; app.ActiveBuffer().Cursor.Col = 0 }

	at(4)
	ex(app, "break")
	at(6)
	ex(app, "cond i == 2")
	at(8)
	ex(app, "logpoint total is {total}")
	at(4)
	ex(app, "bmute")
	if !strings.Contains(app.StatusMsg, "is off") {
		t.Fatal(app.StatusMsg)
	}
	ex(app, `args one "two words"`)
	ex(app, "env COLOR=red SIZE=big")
	ex(app, "env SIZE")
	ex(app, "watch total")
	ex(app, "catch on")
	want := func(when string, app *App, lines map[int]string) {
		t.Helper()
		got := map[int]string{}
		for _, bp := range app.breakpointList() {
			got[bp.Line] = fmt.Sprintf("%v|%s|%s", bp.On, bp.Cond, bp.Log)
		}
		if fmt.Sprint(got) != fmt.Sprint(lines) {
			t.Fatalf("%s: breakpoints %v, want %v", when, got, lines)
		}
	}
	want("set", app, map[int]string{4: "false||", 6: "true|i == 2|", 8: "true||total is {total}"})

	// The gutter tells them apart.
	frame := app.RenderFrame()
	for _, mark := range []string{"○", "◉", "◇"} {
		if !strings.Contains(frame, mark) {
			t.Errorf("no %s in the gutter", mark)
		}
	}

	// A line added above moves them down; a line that is removed takes its breakpoint with it.
	at(2)
	press(app, "o")
	typeKeys(app, "var unused int")
	press(app, "\x1b")
	want("after a line was added", app, map[int]string{5: "false||", 7: "true|i == 2|", 9: "true||total is {total}"})
	at(7)
	press(app, "d", "d")
	want("after its line was removed", app, map[int]string{5: "false||", 8: "true||total is {total}"})
	press(app, "u")
	want("after the undo", app, map[int]string{5: "false||", 9: "true||total is {total}"})

	// The list shows them, and turns them on and off and takes them away.
	ex(app, "breakpoints")
	frame = app.RenderFrame()
	for _, text := range []string{"Breakpoints (2)", "main.go:5", "main.go:9", "tells `total is {total}`"} {
		if !strings.Contains(frame, text) {
			t.Errorf("the list does not show %q", text)
		}
	}
	press(app, " ")
	want("turned on in the list", app, map[int]string{5: "true||", 9: "true||total is {total}"})
	press(app, "j", "\r")
	if app.Overlay != OverlayNone || app.ActiveBuffer().Cursor.Line != 8 {
		t.Errorf("Enter in the list: overlay %q, at line %d", app.Overlay, app.ActiveBuffer().Cursor.Line+1)
	}
	app.Render()

	// Another run of the IDE finds them, with what else is kept of the project. The file is as
	// the editor had it only if it was saved.
	ex(app, "w")
	again := NewApp(fs.NewOSFS(), 120, 40, OutputCallbacks{}, root)
	want("in the next run", again, map[int]string{5: "true||", 9: "true||total is {total}"})
	if got := fmt.Sprint(again.RunArgs, again.RunEnv, again.Watches, again.CatchRaised); got != "[one two words] [COLOR=red] [total] true" {
		t.Errorf("kept: %s", got)
	}
	ex(again, "args")
	if again.StatusMsg != "The program is started with: one "+debugger.ShellQuote("two words") {
		t.Error(again.StatusMsg)
	}
	ex(again, "unwatch 1")
	ex(again, "args -")
	ex(again, "env -")
	ex(again, "bclear")
	again.Render()
	third := NewApp(fs.NewOSFS(), 120, 40, OutputCallbacks{}, root)
	if got := fmt.Sprint(len(third.breakpointList()), third.RunArgs, third.RunEnv, third.Watches); got != "0 [] [] []" {
		t.Errorf("after all was taken away: %s", got)
	}
}

// TestProgramIsRunWithItsArguments runs a program with what :args and :env say.
func TestProgramIsRunWithItsArguments(t *testing.T) {
	if platform.ResolveTool("python3") == "" {
		t.Skip("python3 is not installed")
	}
	app, root := terminalApp(t, map[string]string{
		"a.py": "import os, sys\nprint('got', sys.argv[1:], os.environ.get('COLOR'))\n",
	})
	app.OpenFile(filepath.Join(root, "a.py"))
	ex(app, `args one "two words"`)
	ex(app, "env COLOR=red")
	app.RunActiveTarget("")
	until(t, app, "the program's output", func() bool {
		return strings.Contains(strings.Join(app.OutputLines, "\n")+app.TerminalText(), "got ['one', 'two words'] red")
	})
}

// TestDebuggerTellsAndCatches debugs a Python program with a breakpoint that tells, a breakpoint
// where nothing runs, a watch that is kept, and a stop where an exception is raised.
func TestDebuggerTellsAndCatches(t *testing.T) {
	if platform.ResolveTool("python3") == "" {
		t.Skip("python3 is not installed")
	}
	src := "import sys\n\ndef half(n):\n    try:\n        return 10 // n\n    except ZeroDivisionError:\n        return 0\n\ntotal = 0\n# nothing runs here\nfor i in range(3):\n    total += half(i)\nprint(total, sys.argv[1:])\n"
	app, root := terminalApp(t, map[string]string{"a.py": src})
	file := filepath.Join(root, "a.py")
	app.OpenFile(file)
	at := func(line int) { app.ActiveBuffer().Cursor.Line = line - 1 }
	at(10)
	ex(app, "break")
	at(12)
	ex(app, "logpoint i is {i}")
	at(13)
	ex(app, "break")
	ex(app, "watch total")
	ex(app, "catch on")
	ex(app, "args first")

	app.StartDebugger("")
	until(t, app, "session", func() bool { return app.Debug != nil })
	if app.Debug.Exited {
		t.Fatal(app.Debug.CurrentStep().Note)
	}
	if _, marked := app.Breakpoints[file][10]; marked || !strings.Contains(app.StatusMsg, "Refused: no breakpoint at a.py:10: nothing runs there") {
		t.Errorf("the breakpoint where nothing runs: marked %v, %q", marked, app.StatusMsg)
	}
	if got := strings.Join(app.Debug.Watches, ","); got != "total" {
		t.Errorf("watches: %s", got)
	}

	// It stops where the exception is raised, and has told of the line it came by before.
	press(app, "c")
	until(t, app, "stop", func() bool { return !app.Debug.Running && app.Debug.CurrentStep().Line == 5 })
	if !strings.Contains(app.StatusMsg, "ZeroDivisionError raised") {
		t.Errorf("at the exception: %q", app.StatusMsg)
	}
	ex(app, "catch off")
	// The file changes on disk: the next stop says that its lines may not match.
	if err := os.WriteFile(file, []byte(src+"# a line more\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	press(app, "c")
	until(t, app, "stop", func() bool { return !app.Debug.Running && app.Debug.CurrentStep().Line == 13 })
	if !strings.Contains(app.StatusMsg, "a.py changed since the program was built") {
		t.Errorf("nothing said of the changed file: %q", app.StatusMsg)
	}
	told := 0
	for _, ln := range app.Debug.ConsoleLog {
		if strings.HasPrefix(ln, "a.py:12: i is ") {
			told++
		}
	}
	if told != 3 || !strings.Contains(app.StatusMsg, "a.py:13") {
		t.Errorf("the breakpoint told %d times, and the status is %q:\n%s", told, app.StatusMsg, strings.Join(app.Debug.ConsoleLog, "\n"))
	}
	if got, _ := app.Debug.EvaluateWatch("sys.argv[1:]"); got != "['first']" {
		t.Errorf("started with %s", got)
	}

	// The watches list numbers what is watched, and a watch can be taken away by its number.
	app.Debug.ActiveSubView = "watches"
	if frame := app.RenderFrame(); !strings.Contains(frame, "total") || !strings.Contains(frame, "✕") {
		t.Error("the watches are not shown")
	}
	ex(app, "unwatch 1")
	if len(app.Debug.Watches) != 0 || len(app.Watches) != 0 {
		t.Errorf("still watched: %v %v", app.Debug.Watches, app.Watches)
	}

	press(app, "n")
	until(t, app, "the end", func() bool { return !app.Debug.Running })
	press(app, "x")
}

// TestCoverageColoursLineNumbers measures the coverage of a Go package and checks that the line
// numbers say which lines ran, until the file is edited.
func TestCoverageColoursLineNumbers(t *testing.T) {
	if platform.ResolveTool("go") == "" {
		t.Skip("go is not installed")
	}
	app, root := newProject(t, map[string]string{
		"go.mod":    "module probe\n\ngo 1.22\n",
		"a.go":      "package probe\n\nfunc Add(a, b int) int {\n\tif a < 0 {\n\t\treturn -1\n\t}\n\treturn a + b\n}\n",
		"a_test.go": "package probe\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"sum\")\n\t}\n}\n",
	})
	file := filepath.Join(root, "a.go")
	app.OpenFile(file)
	ex(app, "cover")
	until(t, app, "the coverage", func() bool { return app.Coverage != nil })
	// Go 1.27 leaves out the line of a closing brace.
	if got := fmt.Sprint(app.Coverage[file]); got != "map[4:1 5:2 6:2 7:1]" && got != "map[4:1 5:2 7:1]" {
		t.Fatalf("the lines that ran: %s", got)
	}
	app.ActiveBuffer().Cursor.Line = 0
	frame := app.RenderFrame()
	for _, number := range []string{"\x1b[38;5;71m   4", "\x1b[38;5;167m   5", "\x1b[38;5;71m   7"} {
		if !strings.Contains(frame, number) {
			t.Errorf("no %q among the line numbers", number)
		}
	}
	// An edit makes the numbers those of other lines: they are plain again.
	press(app, "O")
	typeKeys(app, "// a comment")
	press(app, "\x1b")
	if frame := app.RenderFrame(); strings.Contains(frame, "\x1b[38;5;167m") || app.Coverage[file] != nil {
		t.Error("the line numbers are still coloured after an edit")
	}
	ex(app, "cover off")
	if app.Coverage != nil {
		t.Error(":cover off kept the coverage")
	}
}
