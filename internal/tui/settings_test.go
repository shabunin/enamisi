package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm-ide/internal/config"
	"charm-ide/internal/debugger"
	"charm-ide/internal/fs"
)

func newSettingsTestApp(t *testing.T) (*App, string, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "charm-ide", "config.json")
	t.Setenv("CHARM_IDE_CONFIG", cfgPath)

	root := t.TempDir()
	osfs := fs.NewOSFS()
	_ = osfs.WriteFile(filepath.Join(root, "main.go"), "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hi\")\n}\n")
	app := NewApp(osfs, 120, 36, OutputCallbacks{}, true, root)
	return app, cfgPath, root
}

func TestSettingsModalNavigationPersistenceAndReload(t *testing.T) {
	app, cfgPath, root := newSettingsTestApp(t)

	// Open via Space ,
	app.HandleKey(" ")
	app.HandleKey(",")
	if app.Overlay != OverlaySettings {
		t.Fatalf("expected OverlaySettings via Space ,, got %q", app.Overlay)
	}

	// Render modal cleanly and verify config path + theme are shown
	frame := app.renderSettingsOverlay()
	if !strings.Contains(frame, "Settings") || !strings.Contains(frame, "charm") {
		t.Fatalf("settings overlay missing expected header/theme content")
	}

	// First item is "theme": press Enter to step charm -> tokyo-night and persist to disk
	app.HandleKey("\r")
	if app.Settings.Theme != "tokyo-night" {
		t.Fatalf("expected theme tokyo-night after Enter, got %q", app.Settings.Theme)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("expected config file %s to be created on change: %v", cfgPath, err)
	}

	// Filter to "expand_tabs", toggle it ON
	app.HandleKey("/")
	for _, r := range "expand_tabs" {
		app.HandleKey(string(r))
	}
	app.HandleKey("\r") // finish filtering
	app.HandleKey(" ")  // toggle bool ON
	if !app.Settings.ExpandTabs {
		t.Fatalf("expected expand_tabs=true after toggling in filtered modal")
	}

	// Close modal with Esc
	app.HandleKey("\x1b")
	if app.Overlay != OverlayNone {
		t.Fatalf("expected OverlayNone after Esc, got %q", app.Overlay)
	}

	// Re-instantiate a fresh App and verify persisted settings load automatically
	app2 := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{}, true, root)
	if app2.Settings.Theme != "tokyo-night" || !app2.Settings.ExpandTabs {
		t.Fatalf("expected persisted settings to reload, got theme=%q expand_tabs=%v", app2.Settings.Theme, app2.Settings.ExpandTabs)
	}

	// Verify workspace-local .charm-ide.json overrides global config.json cleanly
	_ = os.WriteFile(filepath.Join(root, ".charm-ide.json"), []byte(`{"theme":"catppuccin","tab_width":2}`), 0o644)
	app3 := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{}, true, root)
	if !app3.ProjectConfigLoaded || app3.Settings.Theme != "catppuccin" || app3.Settings.TabWidth != 2 || !app3.Settings.ExpandTabs {
		t.Fatalf("expected .charm-ide.json override merged with global config, got loaded=%v theme=%q tw=%d et=%v",
			app3.ProjectConfigLoaded, app3.Settings.Theme, app3.Settings.TabWidth, app3.Settings.ExpandTabs)
	}
}

func TestSetCommandsExpandTabsGutterAndSaveHooks(t *testing.T) {
	app, _, _ := newSettingsTestApp(t)

	// :theme gruvbox & :set tab_width=2 & :set expandtab
	app.executeExCommand("theme gruvbox")
	if app.Settings.Theme != "gruvbox" || currentTheme().Name != "gruvbox" {
		t.Fatalf("expected live theme gruvbox, got settings=%q active=%q", app.Settings.Theme, currentTheme().Name)
	}

	app.executeExCommand("set ts=2")
	app.executeExCommand("set et")
	if app.Settings.TabWidth != 2 || !app.Settings.ExpandTabs {
		t.Fatalf("expected tab_width=2 expand_tabs=true, got %d %v", app.Settings.TabWidth, app.Settings.ExpandTabs)
	}

	// Verify INSERT Tab inserts 2 spaces when expand_tabs=true
	buf := app.ActiveBuffer()
	buf.Cursor.Line = 0
	buf.Cursor.Col = 0
	app.HandleKey("i")
	app.HandleKey("\t")
	app.HandleKey("\x1b")
	if !strings.HasPrefix(buf.Lines[0], "  package") {
		t.Fatalf("expected Tab with expand_tabs=true & tab_width=2 to insert 2 spaces, got %q", buf.Lines[0])
	}

	// Verify line_numbers gutter modes
	app.executeExCommand("set rnu")
	gCur, wCur := app.formatGutter(2, 2, " ", true, false)
	gOther, _ := app.formatGutter(5, 2, " ", true, false)
	if wCur != 8 || !strings.Contains(gCur, "   0") || !strings.Contains(gOther, "   3") {
		t.Fatalf("unexpected relative gutter: cur=%q other=%q", gCur, gOther)
	}

	app.executeExCommand("set line_numbers=hybrid")
	gHybCur, _ := app.formatGutter(2, 2, " ", true, false)
	gHybOther, _ := app.formatGutter(5, 2, " ", true, false)
	if !strings.Contains(gHybCur, "   3") || !strings.Contains(gHybOther, "   3") {
		t.Fatalf("unexpected hybrid gutter: cur=%q other=%q", gHybCur, gHybOther)
	}

	app.executeExCommand("set nonu")
	_, wOff := app.formatGutter(2, 2, " ", true, false)
	if wOff != 4 {
		t.Fatalf("expected off gutter width 4, got %d", wOff)
	}

	// Verify prefer_debugger propagates to debugger.PreferredBackend
	app.executeExCommand("set prefer_debugger=lldb")
	if debugger.PreferredBackend != "lldb" {
		t.Fatalf("expected debugger.PreferredBackend=lldb, got %q", debugger.PreferredBackend)
	}
	app.executeExCommand("set prefer_debugger=auto")

	// Verify trim_trailing_whitespace + ensure_final_newline + format_on_save on :w
	app.executeExCommand("set format_on_save=true")
	buf.ReplaceAll("package main\nfunc main(){   \nprintln(1)\n}")
	app.SaveActiveFile()
	saved := buf.Content()
	if strings.Contains(saved, "   \n") {
		t.Fatalf("expected trailing whitespace to be trimmed on save, got %q", saved)
	}
	if !strings.HasSuffix(saved, "\n") {
		t.Fatalf("expected final newline on save, got %q", saved)
	}
	if !strings.Contains(saved, "func main() {") {
		t.Fatalf("expected gofmt format_on_save to format function signature, got %q", saved)
	}

	// Verify :config opens config.json and hot-reloads on :w
	app.executeExCommand("config")
	if !app.isConfigFilePath(app.ActiveFile) {
		t.Fatalf("expected :config to open %q, got %q", app.ConfigPath, app.ActiveFile)
	}
	cfgBuf := app.ActiveBuffer()
	cfgBuf.ReplaceAll("{\n  \"theme\": \"nord\",\n  \"tab_width\": 8\n}\n")
	app.SaveActiveFile()
	if app.Settings.Theme != "nord" || app.Settings.TabWidth != 8 {
		t.Fatalf("expected hot-reload from editing config.json, got theme=%q tab_width=%d", app.Settings.Theme, app.Settings.TabWidth)
	}

	// Verify :config reset restores defaults
	app.executeExCommand("config reset")
	def := config.Default()
	if app.Settings.Theme != def.Theme || app.Settings.TabWidth != def.TabWidth {
		t.Fatalf("expected :config reset to restore defaults, got theme=%q tab_width=%d", app.Settings.Theme, app.Settings.TabWidth)
	}
}

func TestSettingsModalFullMouseControl(t *testing.T) {
	app, _, _ := newSettingsTestApp(t)
	app.OpenSettings()
	app.RenderFrame()

	findHitbox := func(kind, payload string) (Hitbox, bool) {
		for i := len(app.Hitboxes) - 1; i >= 0; i-- {
			hb := app.Hitboxes[i]
			if hb.Kind == kind && (payload == "" || hb.Payload == payload) {
				return hb, true
			}
		}
		return Hitbox{}, false
	}

	clickHitbox := func(kind, payload string) {
		t.Helper()
		hb, ok := findHitbox(kind, payload)
		if !ok {
			t.Fatalf("expected hitbox kind=%q payload=%q in Settings modal (total hitboxes=%d)", kind, payload, len(app.Hitboxes))
		}
		app.HandleMouse("click", (hb.ColStart+hb.ColEnd)/2, hb.Row, false)
	}

	// 1. Clicking empty space inside the modal (e.g. config path row) MUST NOT close Settings!
	bodyHB, ok := findHitbox("modal-body", "settings")
	if !ok {
		t.Fatalf("expected modal-body capture hitbox for settings modal")
	}
	app.HandleMouse("click", bodyHB.ColStart+2, bodyHB.Row, false)
	if app.Overlay != OverlaySettings {
		t.Fatalf("expected clicking inside Settings modal body to keep modal open, got overlay=%q", app.Overlay)
	}

	// 2. Clicking ▶ on theme stepper changes charm -> tokyo-night while keeping modal open
	clickHitbox("settings-step-next", "theme")
	if app.Overlay != OverlaySettings || app.Settings.Theme != "tokyo-night" {
		t.Fatalf("expected theme=tokyo-night and modal open after stepper next click, got overlay=%q theme=%q", app.Overlay, app.Settings.Theme)
	}

	// 3. Clicking ◀ on theme stepper changes tokyo-night -> charm while keeping modal open
	clickHitbox("settings-step-prev", "theme")
	if app.Overlay != OverlaySettings || app.Settings.Theme != "charm" {
		t.Fatalf("expected theme=charm and modal open after stepper prev click, got overlay=%q theme=%q", app.Overlay, app.Settings.Theme)
	}

	// 4. Clicking boolean toggle switch on expand_tabs immediately toggles it ON without closing modal
	clickHitbox("settings-toggle", "expand_tabs")
	if app.Overlay != OverlaySettings || !app.Settings.ExpandTabs {
		t.Fatalf("expected expand_tabs=true and modal open after toggle click, got overlay=%q expand_tabs=%v", app.Overlay, app.Settings.ExpandTabs)
	}

	// 5. Clicking filter bar activates filtering, typing filters list, and clicking Clear resets filter
	clickHitbox("settings-filter-focus", "focus")
	if !app.SettingsFiltering {
		t.Fatalf("expected clicking filter bar to activate SettingsFiltering")
	}
	for _, r := range "tab" {
		app.HandleKey(string(r))
	}
	clickHitbox("settings-filter-clear", "clear")
	if app.SettingsFilter != "" || app.SettingsFiltering {
		t.Fatalf("expected clicking Clear to clear filter, got filter=%q filtering=%v", app.SettingsFilter, app.SettingsFiltering)
	}

	// 6. Mouse wheel scrolling inside Settings scrolls SettingsIdx without scrolling the underlying editor
	buf := app.ActiveBuffer()
	origScroll := buf.ScrollTop
	origIdx := app.SettingsIdx
	app.HandleMouse("wheel-down", 50, 15, false)
	if app.SettingsIdx <= origIdx {
		t.Fatalf("expected wheel-down to advance SettingsIdx from %d, got %d", origIdx, app.SettingsIdx)
	}
	if buf.ScrollTop != origScroll {
		t.Fatalf("expected underlying editor ScrollTop to stay %d while scrolling Settings, got %d", origScroll, buf.ScrollTop)
	}

	// 7. Clicking footer [D Defaults] resets settings while keeping modal open
	clickHitbox("settings-act", "reset-all")
	if app.Overlay != OverlaySettings || app.Settings.ExpandTabs {
		t.Fatalf("expected reset-all button to reset expand_tabs=false and keep modal open, got overlay=%q expand_tabs=%v", app.Overlay, app.Settings.ExpandTabs)
	}

	// 8. Clicking top-right [✕] closes modal cleanly
	clickHitbox("modal-close", "settings")
	if app.Overlay != OverlayNone {
		t.Fatalf("expected modal-close button to close Settings, got %q", app.Overlay)
	}

	// 9. Re-open Settings and verify clicking outside the modal closes it cleanly
	app.OpenSettings()
	app.RenderFrame()
	app.HandleMouse("click", 0, app.Rows-2, false)
	if app.Overlay != OverlayNone {
		t.Fatalf("expected clicking outside Settings modal to close it, got %q", app.Overlay)
	}
}
