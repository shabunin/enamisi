package tui

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/ui"
)

// Whatever is on the screen, a terminal on electronic ink is sent black, white and grays only, and all of the screen is drawn again when the theme changes.
func TestInkThemeCoversEverything(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.go": "package a\n\n// F is here.\nfunc F() string { return \"x\" }\n"}, "a.go")
	defer setRenderSettings("charm", 4)
	var out strings.Builder
	app.CB.Write = func(s string) { out.WriteString(s) }
	app.Render()

	app.Settings.Theme = "eink"
	setRenderSettings("eink", 4)
	out.Reset()
	app.Render()
	if n := strings.Count(out.String(), ";1H"); n < app.Rows {
		t.Errorf("only %d of %d rows are drawn in the new theme", n, app.Rows)
	}

	reColor := regexp.MustCompile(`[34]8;(?:5;(\d+)|2;[\d;]+)`)
	for what, open := range map[string]func(){
		"the editor":     func() {},
		"settings":       func() { app.executeExCommand("settings") },
		"keys of Space":  func() { app.Overlay = OverlayNone; app.PendingLeader = " " },
		"the zen editor": func() { app.PendingLeader = ""; app.ZenMode = true },
	} {
		app.Overlay, app.PendingLeader, app.ZenMode, app.prevCanvasValid = OverlayNone, "", false, false
		open()
		out.Reset()
		app.Render()
		found := reColor.FindAllStringSubmatch(out.String(), -1)
		if len(found) == 0 {
			t.Errorf("%s: nothing is drawn", what)
		}
		for _, m := range found {
			if n, _ := strconv.Atoi(m[1]); n != 16 && n < 231 {
				t.Fatalf("%s: the colour %s is not a gray", what, m[0])
			}
		}
	}
}

// On electronic ink the boxes of a flame graph are of several grays, two that touch are not of one,
// and what is selected stands out.
func TestFlameGraphOnInk(t *testing.T) {
	app, s := profiledApp(t, ViewFlame)
	app.Settings.Theme = "eink"
	setRenderSettings("eink", 4)
	defer setRenderSettings("charm", 4)
	s.sel = nil
	reFill := regexp.MustCompile(`48;5;(\d+)`)
	seen := map[string]bool{}
	if len(s.flame) < 3 {
		t.Fatalf("%d rows", len(s.flame))
	}
	for row := range s.flame {
		last := ""
		for _, m := range reFill.FindAllStringSubmatch(ui.InkANSI(app.flameLine(s, row, nil)), -1) {
			if m[1] == last && m[1] != "231" {
				t.Errorf("row %d: two boxes that touch are both %s", row, last)
			}
			last = m[1]
			seen[last] = true
		}
	}
	if len(seen) < 4 {
		t.Errorf("only these grays: %v", seen)
	}
	if at := app.flameLine(s, 0, s.flame[0][0].node); !strings.Contains(ui.InkANSI(at), "48;5;16m") {
		t.Errorf("what is selected is not black: %q", ui.InkANSI(at))
	}
}
