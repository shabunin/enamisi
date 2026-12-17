package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/term"
	"github.com/shabunin/enamisi/internal/testrunner"
)

const busyProgram = `package main

import (
	"bufio"
	"fmt"
	"os"
	"time"
)

var sink int

func busy(d time.Duration) {
	for t := time.Now(); time.Since(t) < d; {
		for i := 0; i < 10000; i++ {
			sink += i * i
		}
	}
}

func main() {
	busy(300 * time.Millisecond)
	fmt.Println("ready", os.Args[1:])
	if len(os.Args) > 1 {
		for {
			busy(10 * time.Millisecond)
		}
	}
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	fmt.Print("read ", line)
}
`

func programApp(t *testing.T) *App {
	t.Helper()
	if platform.ResolveTool("go") == "" || !term.Supported() {
		t.Skip("needs go and a terminal")
	}
	app, _ := fileProject(t, map[string]string{"go.mod": "module demo\ngo 1.21\n", "main.go": busyProgram}, "main.go")
	app.ProfileView = ViewTop
	t.Cleanup(app.CloseTerminals)
	return app
}

func measured(app *App, fn string) func() bool {
	return func() bool {
		s := app.profileState()
		if s == nil {
			return false
		}
		for _, r := range s.prof.TopRows {
			if testrunner.ShortName(r.FuncName) == fn {
				return true
			}
		}
		return false
	}
}

// A program without benchmarks is run when it is profiled. It can be typed into, and its profile
// is shown when it has ended.
func TestProfileAProgramToItsEnd(t *testing.T) {
	app := programApp(t)
	app.executeExCommand("flame")
	until(t, app, "program", func() bool {
		return app.runPane.live() && strings.Contains(strings.Join(app.runPane.sess.Text(false), "\n"), "ready")
	})
	if app.BottomTab != "output" || app.profiled == nil {
		t.Fatalf("it runs in %s", app.BottomTab)
	}
	app.FocusPanel("output")
	for _, k := range []string{"h", "i", "\r"} {
		app.HandleKey(k)
	}
	until(t, app, "profile", measured(app, "main.busy"))
	if out := StripANSI(strings.Join(app.OutputLines, "\n")); !strings.Contains(out, "read hi") || !strings.Contains(out, "exit status 0") || strings.Contains(out, "ENAMISI") {
		t.Errorf("output: %s", out)
	}
	if app.BottomTab != "profiler" || app.profiled != nil {
		t.Errorf("%s is shown when it has ended", app.BottomTab)
	}
	if len(app.FlameProfiles) != 4 {
		t.Errorf("%d kinds were measured", len(app.FlameProfiles))
	}
	if files, _ := os.ReadDir(app.ProjectRoot); len(files) != 2 {
		t.Errorf("there is something new in the project: %v", files)
	}
}

// One that does not end shows its profile while it runs, keeps what is selected in the next, and
// shows the last when it is stopped.
func TestProfileAProgramThatIsStopped(t *testing.T) {
	app := programApp(t)
	app.RunArgs = []string{"forever"}
	app.ProfileProgram()
	until(t, app, "program", func() bool {
		return app.runPane.live() && strings.Contains(strings.Join(app.runPane.sess.Text(false), "\n"), "ready")
	})
	app.FocusPanel("profiler")
	if screen := StripANSI(app.RenderFrame()); !strings.Contains(screen, "● So Far") || !strings.Contains(screen, "■ Stop") {
		t.Errorf("no buttons for a program that runs:\n%s", screen)
	}
	profilerKeys(app, "\r")
	until(t, app, "profile while it runs", measured(app, "main.busy"))
	if !app.runPane.live() || app.profiled == nil {
		t.Fatal("it does not go on")
	}
	first := app.profileState()
	profilerKeys(app, "/", "b", "u", "s", "y", "\r")
	if selected(first) != "main.busy" {
		t.Fatalf("selected %q", selected(first))
	}
	profilerKeys(app, "x")
	until(t, app, "last profile", func() bool { return app.profiled == nil && app.profileState() != first })
	if s := app.profileState(); selected(s) != "main.busy" || s.prof.TotalVal <= first.prof.TotalVal {
		t.Errorf("selected %q, %v after %v", selected(s), s.prof.TotalVal, first.prof.TotalVal)
	}

	// Ctrl+C ends it too, and what it has measured by then is there.
	app.FlameProfiles = map[testrunner.ProfileMode]*testrunner.FlameProfile{}
	profilerKeys(app, "r")
	until(t, app, "program again", func() bool {
		return app.runPane.live() && strings.Contains(strings.Join(app.runPane.sess.Text(false), "\n"), "ready")
	})
	app.FocusPanel("output")
	app.HandleKey("\x03")
	until(t, app, "profile after Ctrl+C", measured(app, "main.busy"))
}

func TestProfileAProgramThatDoesNotCompile(t *testing.T) {
	app := programApp(t)
	fp := filepath.Join(app.ProjectRoot, "other.go")
	if err := os.WriteFile(fp, []byte("package main\n\nfunc f() { missing() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.ProfileProgram()
	until(t, app, "errors", func() bool { return strings.Contains(strings.Join(app.OutputLines, "\n"), "undefined: missing") })
	if app.profiled != nil || app.profiling() || app.BottomTab != "output" {
		t.Errorf("profiled %v, shown %s", app.profiled, app.BottomTab)
	}
}
