package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/testrunner"
)

const profiledSource = "package shop\n\nfunc main() {\n\tbatch()\n}\n\nfunc batch() {\n\tcheck()\n\tsave()\n}\n\nfunc check() {}\n\nfunc save() {}\n"

// profiledApp is an editor with a CPU profile in its Profiler: main calls batch, which calls check,
// for 60 ms, and save, for 30. save is called by a worker too, for 10.
func profiledApp(t *testing.T, view ProfileView) (*App, *profileState) {
	t.Helper()
	app, root := fileProject(t, map[string]string{"go.mod": "module demo\n", "a.go": profiledSource}, "a.go")
	file := filepath.Join(root, "a.go")
	stack := func(ms int, frames ...string) string {
		return fmt.Sprintf("-----------+---\n      %dms   %s", ms, strings.Join(frames, "\n             "))
	}
	frame := func(name string, line int) string { return fmt.Sprintf("example.com/shop.%s %s:%d", name, file, line) }
	app.FlameProfiles[testrunner.ProfCPU] = testrunner.ProfileFromTraces("CPU time", "ms", "go test", strings.Split(strings.Join([]string{
		stack(60, frame("check", 12)+" (inline)", frame("batch", 8), frame("main", 4)),
		stack(30, frame("save", 14), frame("batch", 9), frame("main", 4)),
		stack(10, frame("save", 14), "runtime.worker"),
	}, "\n"), "\n"))
	app.SelectProfileView(view)
	app.Render()
	return app, app.profileState()
}

func profilerKeys(app *App, keys ...string) {
	for _, k := range keys {
		app.HandleKey(k)
		app.Render()
	}
}

func selected(s *profileState) string {
	if s.sel == nil {
		return ""
	}
	return testrunner.ShortName(s.sel.Name)
}

func TestProfileTree(t *testing.T) {
	app, s := profiledApp(t, ViewTree)
	screen := StripANSI(app.RenderFrame())
	for _, want := range []string{"▾ shop.main", "▾ shop.batch", "shop.check (inline)", "90ms  90.0%", "60ms  60.0%"} {
		if !strings.Contains(screen, want) {
			t.Errorf("%q is not shown:\n%s", want, screen)
		}
	}
	profilerKeys(app, "j", "j") // main, then batch
	if selected(s) != "shop.batch" {
		t.Fatalf("selected %q", selected(s))
	}
	profilerKeys(app, "h")
	if n := len(s.rows()); n != 3 { // main, batch, worker
		t.Errorf("%d rows when batch is folded", n)
	}
	profilerKeys(app, "l", "l")
	if selected(s) != "shop.check" {
		t.Errorf("l on an unfolded function selects %q", selected(s))
	}
	profilerKeys(app, "G")
	if selected(s) != "runtime.worker" || len(s.rows()) != 5 {
		t.Errorf("G selects %q of %d rows", selected(s), len(s.rows()))
	}
	profilerKeys(app, "g", "g", "c")
	if selected(s) != "shop.main" || len(s.rows()) != 2 {
		t.Errorf("gg and c: %q, %d rows", selected(s), len(s.rows()))
	}
	profilerKeys(app, "e")
	if len(s.rows()) != 5 {
		t.Errorf("e unfolds %d rows", len(s.rows()))
	}

	// What is folded away is found, and unfolded.
	profilerKeys(app, "c", "/", "c", "h", "e")
	if selected(s) != "shop.check" || !app.profileTyping {
		t.Errorf("/che selects %q", selected(s))
	}
	profilerKeys(app, "\r", "\r") // the first ends the typing, the second goes to the source
	if buf := app.ActiveBuffer(); app.Focus != "editor" || buf.Cursor.Line != 11 {
		t.Errorf("focus %s, line %d", app.Focus, buf.Cursor.Line+1)
	}
}

func TestProfileFlame(t *testing.T) {
	app, s := profiledApp(t, ViewFlame)
	profilerKeys(app, "j", "j", "j", "j", "l")
	if selected(s) != "shop.save" || s.sel.Parent.Name != "example.com/shop.batch" {
		t.Fatalf("selected %q", selected(s))
	}
	if screen := StripANSI(app.RenderFrame()); !strings.Contains(screen, "shop.save 30ms 30.0% · 33% of its caller · itself 30ms 30.0% · a.go:14") {
		t.Errorf("what is selected is not told:\n%s", screen)
	}
	profilerKeys(app, "z")
	if sp := s.flame[0][0]; sp.node != s.sel || sp.end-sp.col != app.profileBody.W {
		t.Errorf("zoomed: %+v", sp)
	}
	profilerKeys(app, "k")
	if selected(s) != "shop.batch" || s.flameRoot() != s.sel {
		t.Errorf("k on the first row goes out to %q", selected(s))
	}
	profilerKeys(app, "Z")
	if s.zoom != nil {
		t.Error("Z does not show the whole profile")
	}

	// A click selects, a second one zooms. A frame is as wide as its share.
	row, i := s.flamePlace()
	sp, body := s.flame[row][i], app.profileBody
	if want := body.W * 9 / 10; sp.end-sp.col < want-1 || sp.end-sp.col > want+1 {
		t.Errorf("batch has %d of %d columns", sp.end-sp.col, body.W)
	}
	s.sel = nil
	for range 2 {
		app.HandleMouse("click", body.X+sp.end-1, body.Y+row, false)
	}
	if selected(s) != "shop.batch" || s.zoom != s.sel {
		t.Errorf("clicked: %q, zoom %v", selected(s), s.zoom)
	}
}

// The function that is selected stays selected in the other views, and the table has it once.
func TestProfileViewsShareTheSelection(t *testing.T) {
	app, s := profiledApp(t, ViewTop)
	profilerKeys(app, "j", "j")
	if selected(s) != "shop.save" {
		t.Fatalf("the second row is %q", selected(s))
	}
	if screen := StripANSI(app.RenderFrame()); !strings.Contains(screen, "shop.save 40ms 40.0% · itself 40ms") {
		t.Errorf("the table does not add up what both callers take:\n%s", screen)
	}
	profilerKeys(app, "s", "g", "g")
	if selected(s) != "shop.batch" {
		t.Errorf("by the total, %q is first", selected(s))
	}
	profilerKeys(app, "j", "j")
	was := s.sel
	for range profileViews {
		profilerKeys(app, "v")
		if s.sel != was || app.profileState() != s {
			t.Errorf("%s: selected %q", app.ProfileView, selected(s))
		}
	}
	// Keys of the panels still work, and nothing was measured again.
	profilerKeys(app, "2")
	if app.ProfileMode != testrunner.ProfHeap || app.profileState() != nil || len(app.BgJobs) != 0 {
		t.Errorf("2: %s, %d jobs", app.ProfileMode, len(app.BgJobs))
	}
	profilerKeys(app, "1", "o")
	if app.profileState() != s || app.Focus != "bottom" {
		t.Errorf("o leaves the panel: focus %s", app.Focus)
	}
	app.executeExCommand("flame tree")
	if app.ProfileView != ViewTree || len(app.BgJobs) != 0 {
		t.Errorf(":flame tree: %s, %d jobs", app.ProfileView, len(app.BgJobs))
	}
}

// The buttons that do not fit beside the others go to a second row, and everything fits the width.
func TestProfilerFitsANarrowWindow(t *testing.T) {
	app, _ := profiledApp(t, ViewTree)
	for _, w := range []int{24, 40, 63, 64, 70, 120} {
		for _, v := range profileViews {
			app.ProfileView = v.view
			for _, h := range []int{0, 1, 2, 4, 20} {
				lines, _ := app.renderProfilerBody(1, 1, w, h)
				if len(lines) > h {
					t.Errorf("%s: %d lines in %d", v.label, len(lines), h)
				}
				if w < 64 || h < 20 {
					continue
				}
				for _, ln := range lines {
					if VisibleWidth(ln) > w {
						t.Errorf("%s, %d wide: %d cells: %q", v.label, w, VisibleWidth(ln), StripANSI(ln))
					}
				}
			}
		}
	}
}
