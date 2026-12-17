package tui

import (
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/ui"
)

// The frame of the window in focus is as the setting says, in every theme, and no other is; it moves
// with the focus.
func TestActiveFrame(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.go": "package a\n\nfunc F() {}\n"}, "a.go")
	defer setRenderSettings("charm", 4)
	all := map[string]string{"thick": "┏┓┗┛", "double": "╔╗╚╝", "block": "▛▜▙▟"}
	// at is the corner at the top left of a pane.
	at := func(kind string) string {
		app.RenderFrame()
		for _, n := range app.WM.Shown() {
			if n.Pane.Kind == kind {
				line := []rune(strings.Split(canvasText(app), "\n")[n.WinRect.Y])
				return string(line[n.WinRect.X])
			}
		}
		t.Fatalf("no pane %s", kind)
		return ""
	}
	for _, c := range []struct{ theme, set, want string }{
		{"charm", "auto", "thin"}, {"charm", "thick", "thick"}, {"nord", "double", "double"},
		{"gruvbox", "block", "block"}, {"eink", "auto", "thick"}, {"eink", "thin", "thin"},
	} {
		app.Settings.Theme = c.theme
		setRenderSettings(c.theme, 4)
		app.executeExCommand("set active_frame=" + c.set)
		for _, focus := range []struct{ name, kind string }{{"editor", "editor"}, {"explorer", "project"}, {"problems", "problems"}} {
			app.FocusPanel(focus.name)
			screen := func() string { app.RenderFrame(); return canvasText(app) }()
			for style, corners := range all {
				for _, r := range corners {
					want := 0
					if style == c.want {
						want = 1
					}
					if n := strings.Count(screen, string(r)); n != want {
						t.Errorf("%s, %s, focus on %s: %d of %c", c.theme, c.set, focus.name, n, r)
					}
				}
			}
			if corner := at(focus.kind); (corner == "╭") != (c.want == "thin") {
				t.Errorf("%s, %s: the corner of %s in focus is %s", c.theme, c.set, focus.name, corner)
			}
		}
	}
	app.executeExCommand("set active_frame=huge")
	if app.Settings.ActiveFrame != "thin" || !strings.Contains(app.StatusMsg, "active_frame must be one of") {
		t.Errorf("%q, %q", app.Settings.ActiveFrame, app.StatusMsg)
	}
}

// canvasText is the canvas that was drawn last, as plain text, a line for a row.
func canvasText(app *App) string {
	var b strings.Builder
	for y := range app.Rows {
		b.WriteString(ui.StripANSI(app.canvas.RenderRow(y, app.Cols)) + "\n")
	}
	return b.String()
}
