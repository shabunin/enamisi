package tui

import (
	"regexp"
	"strings"
	"testing"
)

// Whatever is on the screen, a terminal on electronic ink is sent black, white and the grays of the
// theme only, and all of the screen is drawn again when the theme changes.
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
			switch m[1] {
			case "16", "231", "232", "233", "234", "235", "236", "237", "238", "239", "240", "241", "242", "247", "250", "254":
			default:
				t.Fatalf("%s: the colour %s is not one of the theme", what, m[0])
			}
		}
	}
}
