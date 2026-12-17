package tui

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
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

func TestProfileGraph(t *testing.T) {
	app, s := profiledApp(t, ViewGraph)
	app.MaximizedPanel = "bottom"
	app.Render()
	screen := StripANSI(app.RenderFrame())
	for _, want := range []string{"5 of 5 functions", "shop.batch", "0 of 90ms (90.0%)", "60ms (inline)", "40ms (40.0%)", "▼ 10ms"} {
		if !strings.Contains(screen, want) {
			t.Errorf("%q is not shown:\n%s", want, screen)
		}
	}
	profilerKeys(app, "j", "j", "j")
	if selected(s) != "shop.check" {
		t.Fatalf("down the most expensive calls: %q", selected(s))
	}
	profilerKeys(app, "k", "k", "j")
	if selected(s) != "shop.batch" {
		t.Errorf("k, k, j: %q", selected(s))
	}
	// save is called by two: k goes back to where j came from.
	worker := s.graph.calls.Nodes[s.graph.index["runtime.worker"]]
	s.sel = worker.Node
	profilerKeys(app, "j")
	if selected(s) != "shop.save" {
		t.Errorf("what the worker calls: %q", selected(s))
	}
	profilerKeys(app, "k")
	if selected(s) != "runtime.worker" {
		t.Errorf("k does not go back, but to %q", selected(s))
	}

	// A click selects a box and a second one goes to its source.
	click := func(name string) {
		t.Helper()
		b := s.graph.drawing.Boxes[s.graph.index[name]]
		app.HandleMouse("click", app.profileBody.X+b.X-s.graph.x+1, app.profileBody.Y+b.Y-s.scroll[ViewGraph], false)
		app.HandleMouse("release", 0, 0, false)
	}
	click("example.com/shop.save")
	if selected(s) != "shop.save" || app.Focus != "bottom" {
		t.Fatalf("clicked: %q", selected(s))
	}
	click("example.com/shop.save")
	if app.Focus != "editor" || app.ActiveBuffer().Cursor.Line != 13 {
		t.Errorf("focus %s, line %d", app.Focus, app.ActiveBuffer().Cursor.Line+1)
	}
	app.FocusPanel("profiler")

	// Fewer functions: those on the way are passed over.
	app.executeExCommand("flame graph 3 2% 1%")
	app.Render()
	if o := app.profileGraph; o.Nodes != 3 || o.NodeFraction != 0.02 || o.EdgeFraction != 0.01 || len(s.graph.calls.Nodes) != 3 || len(app.BgJobs) != 0 {
		t.Errorf("%+v, %d functions, %d jobs", o, len(s.graph.calls.Nodes), len(app.BgJobs))
	}
	profilerKeys(app, ">")
	if app.profileGraph.Nodes != 5 || len(s.graph.calls.Nodes) != 5 {
		t.Errorf("> shows %d functions", len(s.graph.calls.Nodes))
	}
}

// The window goes over a graph that is larger than it, and not off it.
func TestProfileGraphPans(t *testing.T) {
	app, s := bigProfile(t)
	g := s.graph
	body := app.profileBody
	if g.drawing.W <= body.W || g.drawing.H <= body.H {
		t.Fatalf("the graph is %dx%d, the panel %dx%d", g.drawing.W, g.drawing.H, body.W, body.H)
	}
	profilerKeys(app, "G")
	if s.scroll[ViewGraph] != g.drawing.H-body.H {
		t.Errorf("G: row %d of %d", s.scroll[ViewGraph], g.drawing.H)
	}
	profilerKeys(app, "g", "g")
	g.x = 0
	for range 100 {
		app.HandleMouse("wheel-right", body.X+5, body.Y+5, false)
	}
	if g.x != g.drawing.W-body.W || s.scroll[ViewGraph] != 0 {
		t.Errorf("to the right: column %d of %d, row %d", g.x, g.drawing.W, s.scroll[ViewGraph])
	}
	x := g.x
	app.HandleMouse("click", body.X+5, body.Y+5, false)
	app.HandleMouse("drag", body.X+9, body.Y+3, false)
	app.HandleMouse("release", body.X+9, body.Y+3, false)
	if g.x != x-4 || s.scroll[ViewGraph] != 2 {
		t.Errorf("dragged: column %d from %d, row %d", g.x, x, s.scroll[ViewGraph])
	}
	// Whatever is selected is shown.
	for i, n := range g.calls.Nodes {
		s.sel, s.follow = n.Node, true
		app.Render()
		b := g.drawing.Boxes[i]
		if b.X < g.x || b.X+b.W > g.x+body.W || b.Y < s.scroll[ViewGraph] || b.Y+b.H > s.scroll[ViewGraph]+body.H {
			t.Errorf("%s at %+v is out of the window at %d,%d", n.Node.Name, b, g.x, s.scroll[ViewGraph])
		}
	}
}

// bigProfile is a profile of many functions, shown as a graph of 80.
func bigProfile(tb testing.TB) (*App, *profileState) {
	tb.Helper()
	app := NewApp(fs.NewOSFS(), 160, 50, OutputCallbacks{Write: func(string) {}}, tb.TempDir())
	rng := rand.New(rand.NewPCG(1, 2))
	var traces []string
	for range 3000 {
		traces = append(traces, "-----------+---")
		fn, depth := rng.IntN(200), 3+rng.IntN(20)
		for d := range depth {
			lead := "             "
			if d == 0 {
				lead = "      10ms   "
			}
			traces = append(traces, fmt.Sprintf("%sexample.com/pkg%d.(*T).Function%d /src/a.go:%d", lead, fn%7, fn, fn+1))
			fn = (fn*7 + rng.IntN(3)) % 200
		}
	}
	app.FlameProfiles[testrunner.ProfCPU] = testrunner.ProfileFromTraces("CPU time", "ms", "go test", traces)
	app.profileGraph.Nodes = 80
	app.SelectProfileView(ViewGraph)
	app.Render()
	return app, app.profileState()
}

// BenchmarkProfilerFrame is what the Profiler adds to each frame while it is shown beside an editor.
func BenchmarkProfilerFrame(b *testing.B) {
	for _, v := range profileViews {
		b.Run(string(v.view), func(b *testing.B) {
			app, s := bigProfile(b)
			app.ProfileView = v.view
			s.unfoldAll(s.prof.Root)
			s.sel = s.prof.TopRows[0].Node
			for b.Loop() {
				app.renderProfilerBody(1, 1, 158, 30)
			}
		})
	}
}
