package tui_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/tui"
	"github.com/shabunin/enamisi/internal/vcs"
)

func findHitbox(app *tui.App, kind, payload string) (tui.Hitbox, bool) {
	for i := len(app.Hitboxes) - 1; i >= 0; i-- {
		hb := app.Hitboxes[i]
		if hb.Kind == kind && (payload == "" || hb.Payload == payload) {
			return hb, true
		}
	}
	return tui.Hitbox{}, false
}

func clickHitbox(t *testing.T, app *tui.App, kind, payload string) {
	t.Helper()
	app.Render()
	hb, ok := findHitbox(app, kind, payload)
	if !ok {
		t.Fatalf("expected hitbox kind=%q payload=%q in rendered frame (have %d hitboxes)", kind, payload, len(app.Hitboxes))
	}
	app.HandleMouse("click", hb.ColStart, hb.Row, false)
}

func TestGitPanelRealEndToEndTUI(t *testing.T) {
	if !vcs.GitAvailable() {
		t.Skip("git not installed")
	}

	t.Setenv("ENAMISI_CONFIG_DIR", filepath.Join(t.TempDir(), "cfg"))
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(t.TempDir(), "hist"))
	repo := t.TempDir()

	mainFile := filepath.Join(repo, "main.go")
	v1 := "package main\n\nfunc alpha() int { return 1 }\n\n\n\n\n\n\n\n\nfunc beta() int { return 2 }\n"
	if err := os.WriteFile(mainFile, []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}

	var rendered strings.Builder
	osfs := fs.NewOSFS()
	app := tui.NewApp(osfs, 120, 36, tui.OutputCallbacks{
		Write: func(s string) { rendered.WriteString(s) },
	}, repo)

	// 1. Before git init -> Space G opens docked Git left panel (NOT a modal overlay)
	app.HandleKey(" ")
	app.HandleKey("G")
	if app.Overlay != tui.OverlayNone {
		t.Fatalf("expected docked left panel (OverlayNone), got overlay=%v", app.Overlay)
	}
	if !app.SidebarVisible || app.SidebarTab != "git" || app.Focus != "git" {
		t.Fatalf("expected docked Git left panel focused, got visible=%v tab=%q focus=%q",
			app.SidebarVisible, app.SidebarTab, app.Focus)
	}
	if app.Git.Status.InRepo {
		t.Fatalf("expected InRepo=false before git init")
	}

	// Press 'I' inside docked Git panel to run real `git init`
	app.HandleKey("I")
	if !app.Git.Status.InRepo {
		t.Fatalf("expected InRepo=true after pressing I for git init (err=%q)", app.Git.LastError)
	}

	// Configure local repo user identity for isolated temp test commits
	for _, cfg := range [][]string{
		{"config", "user.name", "CharmDev"},
		{"config", "user.email", "dev@charm.sh"},
	} {
		cmd := exec.Command("git", cfg...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", cfg, err, string(out))
		}
	}

	// 2. Stage untracked main.go via 's' and commit via 'c' prompt
	if len(app.Git.Status.Files) != 1 || !app.Git.Status.Files[0].Untracked {
		t.Fatalf("expected 1 untracked file, got %+v", app.Git.Status.Files)
	}
	app.HandleKey("s")
	if app.Git.Status.StagedCount() != 1 {
		t.Fatalf("expected 1 staged file after pressing s, got %+v", app.Git.Status)
	}
	app.HandleKey("c")
	if app.Git.PromptMode != "commit" {
		t.Fatalf("expected commit prompt mode, got %q", app.Git.PromptMode)
	}
	for _, ch := range "initial commit" {
		app.HandleKey(string(ch))
	}
	app.HandleKey("\r")
	if len(app.Git.Commits) != 1 || app.Git.Commits[0].Subject != "initial commit" {
		t.Fatalf("expected real commit in log, got %+v (err=%q)", app.Git.Commits, app.Git.LastError)
	}

	// 3. Edit 2 separated hunks on disk -> refresh -> toggle hunk mode -> stage hunk #1 with 'H'
	v2 := "package main\n\nfunc alpha() int { return 111 }\n\n\n\n\n\n\n\n\nfunc beta() int { return 222 }\n"
	if err := os.WriteFile(mainFile, []byte(v2), 0o644); err != nil {
		t.Fatal(err)
	}
	app.HandleKey("R")
	if len(app.Git.Hunks) != 2 {
		t.Fatalf("expected 2 diff hunks, got %d", len(app.Git.Hunks))
	}
	app.HandleKey("h")
	if !app.Git.HunkMode {
		t.Fatalf("expected HunkMode=true after pressing h")
	}
	app.HandleKey("H")
	if app.Git.Status.StagedCount() != 1 || app.Git.Status.UnstagedCount() != 1 {
		t.Fatalf("expected partial hunk staging (1 staged & 1 unstaged), got staged=%d unstaged=%d err=%q",
			app.Git.Status.StagedCount(), app.Git.Status.UnstagedCount(), app.Git.LastError)
	}

	// 4. Create & switch to a new branch via 'n' prompt
	app.HandleKey("n")
	for _, ch := range "feat/git-panel" {
		app.HandleKey(string(ch))
	}
	app.HandleKey("\r")
	if app.Git.Status.Branch != "feat/git-panel" {
		t.Fatalf("expected active branch feat/git-panel, got %q (err=%q)", app.Git.Status.Branch, app.Git.LastError)
	}

	// 5. Switch to Log tab ('3') and verify commit patch renders
	app.HandleKey("3")
	if len(app.Git.DiffLines) == 0 {
		t.Fatalf("expected commit patch preview in Log tab")
	}

	// 6. Esc returns focus to Editor while keeping the Git panel docked on the left!
	app.HandleKey("\x1b")
	if app.Focus != "editor" {
		app.HandleKey("\x1b")
	}
	if app.Focus != "editor" {
		t.Fatalf("expected Focus=editor after Esc, got %q", app.Focus)
	}
	if !app.SidebarVisible || app.SidebarTab != "git" {
		t.Fatalf("expected Git panel to stay docked on left while editing, got visible=%v tab=%q", app.SidebarVisible, app.SidebarTab)
	}
	frame := app.RenderFrame()
	if !strings.Contains(frame, "⎇ feat/git-panel") {
		t.Fatalf("expected status bar to display live Git branch badge `⎇ feat/git-panel`")
	}

	// Verify Zen Mode also displays minimal Git branch indicator
	app.ToggleZenMode()
	rendered.Reset()
	app.Render()
	if !strings.Contains(rendered.String(), "⎇ feat/git-panel") {
		t.Fatalf("expected Zen Mode status bar to display Git branch `⎇ feat/git-panel`")
	}
}

func TestGitDockedLeftPanelFullMouseSupport(t *testing.T) {
	if !vcs.GitAvailable() {
		t.Skip("git not installed")
	}

	t.Setenv("ENAMISI_CONFIG_DIR", filepath.Join(t.TempDir(), "cfg"))
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(t.TempDir(), "hist"))
	repo := t.TempDir()

	mainFile := filepath.Join(repo, "main.go")
	v1 := "package main\n\nfunc one() int { return 1 }\n\n\n\n\n\n\n\n\nfunc two() int { return 2 }\n\n\n\n\n\n\n\n\nfunc three() int { return 3 }\n"
	if err := os.WriteFile(mainFile, []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}

	osfs := fs.NewOSFS()
	app := tui.NewApp(osfs, 140, 42, tui.OutputCallbacks{}, repo)
	app.Render()

	// 1. Click `[⎇ GIT]` tab in the left sidebar header -> docks & focuses Git panel
	clickHitbox(t, app, "wm-focus", "git")
	if app.SidebarTab != "git" || app.Focus != "git" || app.Overlay != tui.OverlayNone {
		t.Fatalf("expected mouse click on [⎇ GIT] tab to dock Git panel, got tab=%q focus=%q overlay=%v",
			app.SidebarTab, app.Focus, app.Overlay)
	}

	// 2. Click `[⎇ Run git init]` button -> runs real git init
	clickHitbox(t, app, "git-act", "init")
	if !app.Git.Status.InRepo {
		t.Fatalf("expected real git init via mouse click (err=%q)", app.Git.LastError)
	}

	// Configure local git identity for commits
	for _, cfg := range [][]string{
		{"config", "user.name", "MouseDev"},
		{"config", "user.email", "mouse@charm.sh"},
	} {
		cmd := exec.Command("git", cfg...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", cfg, err, string(out))
		}
	}

	// 3. Click stage checkbox on main.go -> stages file
	clickHitbox(t, app, "git-toggle-stage", "main.go")
	if app.Git.Status.StagedCount() != 1 {
		t.Fatalf("expected main.go staged via mouse checkbox click, got %+v", app.Git.Status)
	}

	// 4. Click `[✓Cmt]` toolbar button, type commit message, click `[✓]` confirm button
	clickHitbox(t, app, "git-act", "commit")
	if app.Git.PromptMode != "commit" {
		t.Fatalf("expected commit prompt after clicking commit button, got %q", app.Git.PromptMode)
	}
	for _, ch := range "mouse commit" {
		app.HandleKey(string(ch))
	}
	clickHitbox(t, app, "git-act", "prompt-confirm")
	if len(app.Git.Commits) != 1 || app.Git.Commits[0].Subject != "mouse commit" {
		t.Fatalf("expected real commit via mouse confirm button, got %+v (err=%q)", app.Git.Commits, app.Git.LastError)
	}

	// 5. Modify two hunks on disk, click Refresh `[↻]`, click hunk `@@` line, click `[+H]` to stage hunk
	v2 := "package main\n\nfunc one() int { return 100 }\n\n\n\n\n\n\n\n\nfunc two() int { return 200 }\n\n\n\n\n\n\n\n\nfunc three() int { return 300 }\n"
	if err := os.WriteFile(mainFile, []byte(v2), 0o644); err != nil {
		t.Fatal(err)
	}
	clickHitbox(t, app, "git-act", "refresh")
	if len(app.Git.Hunks) < 2 {
		t.Fatalf("expected >=2 diff hunks after refresh click, got %d", len(app.Git.Hunks))
	}
	clickHitbox(t, app, "git-hunk-select", "")
	if !app.Git.HunkMode {
		t.Fatalf("expected clicking @@ hunk line to activate HunkMode")
	}
	clickHitbox(t, app, "git-act", "hunk-apply")
	if app.Git.Status.StagedCount() != 1 || app.Git.Status.UnstagedCount() != 1 {
		t.Fatalf("expected mouse hunk staging (1 staged & 1 unstaged), got staged=%d unstaged=%d err=%q",
			app.Git.Status.StagedCount(), app.Git.Status.UnstagedCount(), app.Git.LastError)
	}

	// 6. Mouse wheel scrolling over diff area scrolls DiffScroll independently
	app.Render()
	if app.Git.DividerRow <= 0 {
		t.Fatalf("expected DividerRow > 0 in docked vertical stack layout")
	}
	beforeScroll := app.Git.DiffScroll
	app.HandleMouse("wheel-down", app.Layout.SidebarRect.X+4, app.Git.DividerRow+2, false)
	if app.Git.DiffScroll <= beforeScroll && len(app.Git.DiffLines) > 1 {
		t.Fatalf("expected mouse wheel-down over diff pane to scroll diff (%d -> %d)", beforeScroll, app.Git.DiffScroll)
	}

	// 7. Click `[⤢]` maximize button -> maximizes Git panel into wide side-by-side split!
	clickHitbox(t, app, "panel-max", "git")
	app.Render()
	if app.MaximizedPanel != "explorer" || app.Git.SideBySideSplitCol <= 0 {
		t.Fatalf("expected maximized Git panel to enter side-by-side split, got max=%q splitCol=%d",
			app.MaximizedPanel, app.Git.SideBySideSplitCol)
	}
	// Click `[⤡ MAX]` to restore docked left panel
	clickHitbox(t, app, "panel-max", "git")
	app.Render()
	if app.MaximizedPanel != "" {
		t.Fatalf("expected second click on max badge to restore docked layout, got %q", app.MaximizedPanel)
	}

	// 8. Click Branches sub-tab (`git-tab|1`), click `[+New]`, create branch, then click `[Go]` to checkout original branch
	origBranch := app.Git.Status.Branch
	clickHitbox(t, app, "git-tab", "1")
	clickHitbox(t, app, "git-act", "branch")
	for _, ch := range "mouse-feat" {
		app.HandleKey(string(ch))
	}
	clickHitbox(t, app, "git-act", "prompt-confirm")
	if app.Git.Status.Branch != "mouse-feat" {
		t.Fatalf("expected new branch mouse-feat via mouse UI, got %q (err=%q)", app.Git.Status.Branch, app.Git.LastError)
	}
	clickHitbox(t, app, "git-checkout", origBranch)
	if app.Git.Status.Branch != origBranch {
		t.Fatalf("expected mouse click on [Go] to checkout %q, got %q (err=%q)", origBranch, app.Git.Status.Branch, app.Git.LastError)
	}

	// 9. Click `[PROJECT]` tab in sidebar header -> switches left panel back to Project Explorer!
	clickHitbox(t, app, "wm-focus", "project")
	if app.SidebarTab != "project" || app.Focus != "explorer" {
		t.Fatalf("expected clicking [PROJECT] tab to switch back to explorer, got tab=%q focus=%q",
			app.SidebarTab, app.Focus)
	}
}
