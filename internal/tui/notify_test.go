package tui

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A job that is done tells so at the top right, with a button that goes to what it did; f
// gives that button a hint, and following it shows the panel and takes the notice away.
func TestDoneJobsAreNoticedAndFollowed(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "abc\n"}, "a.txt")
	app.startBgJob("build", "Build x", "output", func(context.Context) func() {
		return func() { app.StatusMsg = "Build x: exit status 0, 1s" }
	})
	if !app.WaitForBgJobs(5 * time.Second) {
		t.Fatal("the job did not finish")
	}
	if len(app.notices) != 1 || app.notices[0].failed || app.notices[0].button != "Show Output" {
		t.Fatalf("notices: %+v", app.notices)
	}
	s := wholeScreen(app)
	if !strings.Contains(s, "✓ Build x") || !strings.Contains(s, "Build x: exit status 0, 1s") || !strings.Contains(s, "Show Output") {
		t.Fatalf("the notice is not drawn:\n%s", s)
	}

	// f: the button has a hint, and its body none.
	app.FocusPanel("editor")
	app.HandleKey("f")
	label, bodies := "", 0
	for _, tg := range app.VimpTargets {
		switch {
		case strings.HasPrefix(tg.Payload, "notice|"):
			label = tg.Label
		case strings.HasPrefix(tg.Payload, "notice-body|"):
			bodies++
		}
	}
	if label == "" || bodies > 0 {
		t.Fatalf("hint of the button %q, of the body %d", label, bodies)
	}
	for _, tg := range app.VimpTargets {
		if !strings.HasPrefix(tg.Payload, "notice") && app.underNotice(tg.Col, tg.Row) {
			t.Fatalf("a hint of what the notice hides: %+v", tg)
		}
	}
	for _, r := range label {
		app.HandleKey(string(r))
	}
	if app.Focus != "bottom" || app.BottomTab != "output" || len(app.notices) != 0 {
		t.Fatalf("following it: focus %q, tab %q, %d notices", app.Focus, app.BottomTab, len(app.notices))
	}

	// One that failed with the compiler's errors goes to Problems; × takes it away.
	app.jobOutcome = jobOutcome{label: "Build y", failed: true, problems: true}
	app.StatusMsg = "Build y: exit status 1, 1s"
	app.noticeOfJob(&BgJob{Kind: "build", Label: "Build y", BottomTab: "output", StartedAt: time.Now()})
	if n := app.notices[0]; !n.failed || n.button != "Show Problems" || !strings.HasPrefix(n.title, "✗") {
		t.Fatalf("a failed build: %+v", n)
	}
	wholeScreen(app)
	for _, hb := range app.Hitboxes {
		if hb.Kind == "notice-close" {
			app.HandleMouse("click", hb.ColStart, hb.Row, false)
			break
		}
	}
	if len(app.notices) != 0 {
		t.Fatal("× does not take the notice away")
	}

	// Jobs that show themselves, as formatting, tell nothing.
	app.noticeOfJob(&BgJob{Kind: "format", Label: "Format a.txt", StartedAt: time.Now()})
	if len(app.notices) != 0 {
		t.Fatal("formatting was noticed")
	}
}

// Where nothing is open, the keys that open something are told for as long as it is so; the
// panel itself names none.
func TestKeysOfAnEmptyWorkspaceAreInAPopup(t *testing.T) {
	app, _ := fileProject(t, map[string]string{"a.txt": "abc\n"}, "a.txt")
	app.NewWorkspace("")
	s := wholeScreen(app)
	if !strings.Contains(s, "NOTHING OPEN") || !strings.Contains(s, "The Usual Layout") {
		t.Fatalf("no keys where nothing is open:\n%s", s)
	}
	if strings.Contains(s, "e:Edit") || strings.Contains(s, "press : Cmd") {
		t.Fatalf("the empty workspace still names keys:\n%s", s)
	}
	app.HandleKey("z") // a key that does nothing here: they stay
	if !strings.Contains(wholeScreen(app), "NOTHING OPEN") {
		t.Fatal("the keys went away after a key")
	}
	app.HandleKey("\x1bOP")
	if strings.Contains(wholeScreen(app), "NOTHING OPEN") {
		t.Fatal("F1 does not hide them")
	}
	app.HandleKey("\x1bOP")
	app.HandleKey("e")
	if strings.Contains(wholeScreen(app), "NOTHING OPEN") {
		t.Fatal("the keys stay when a window is open")
	}
}
