package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/config"
	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/fs"
)

func newSettingsTestApp(t *testing.T) (*App, string, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "enamisi", "config.json")
	t.Setenv("ENAMISI_CONFIG", cfgPath)

	root := t.TempDir()
	osfs := fs.NewOSFS()
	_ = osfs.WriteFile(filepath.Join(root, "main.go"), "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hi\")\n}\n")
	app := NewApp(osfs, 120, 36, OutputCallbacks{}, root)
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
	app2 := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{}, root)
	if app2.Settings.Theme != "tokyo-night" || !app2.Settings.ExpandTabs {
		t.Fatalf("expected persisted settings to reload, got theme=%q expand_tabs=%v", app2.Settings.Theme, app2.Settings.ExpandTabs)
	}

	// Verify workspace-local .enamisi.json overrides global config.json cleanly
	_ = os.WriteFile(filepath.Join(root, ".enamisi.json"), []byte(`{"theme":"catppuccin","tab_width":2}`), 0o644)
	app3 := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{}, root)
	if !app3.ProjectConfigLoaded || app3.Settings.Theme != "catppuccin" || app3.Settings.TabWidth != 2 || !app3.Settings.ExpandTabs {
		t.Fatalf("expected .enamisi.json override merged with global config, got loaded=%v theme=%q tw=%d et=%v",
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

// A project's .enamisi.json must not leak into the user's own config file when a setting is
// changed in the Settings screen, and must itself be left as it is.
func TestSettingsSaveKeepsProjectOverridesOutOfUserConfig(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "enamisi", "config.json")
	t.Setenv("ENAMISI_CONFIG", cfgPath)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"tab_width": 4, "gopls": "off", "unused_functions": false, "vulnerabilities": false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	projFile := filepath.Join(root, ".enamisi.json")
	projData := []byte("{\n  \"tab_width\": 8\n}\n")
	if err := os.WriteFile(projFile, projData, 0o644); err != nil {
		t.Fatal(err)
	}
	osfs := fs.NewOSFS()
	_ = osfs.WriteFile(filepath.Join(root, "main.go"), "package main\n")
	app := NewApp(osfs, 120, 36, OutputCallbacks{}, root)
	if app.Settings.TabWidth != 8 || app.Settings.ExpandTabs {
		t.Fatalf("expected the project's tab_width 8 and expand_tabs off, got %d %v", app.Settings.TabWidth, app.Settings.ExpandTabs)
	}

	onDisk := func() config.Config {
		t.Helper()
		data, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		var c config.Config
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	changeInSettings := func(key string) {
		t.Helper()
		app.OpenSettings()
		app.HandleKey("/")
		for _, r := range key {
			app.HandleKey(string(r))
		}
		app.HandleKey("\r") // finish filtering
		if specs := app.filteredSettingSpecs(); specs[app.SettingsIdx].Key != key {
			t.Fatalf("expected %s to be selected, got %s", key, specs[app.SettingsIdx].Key)
		}
		app.HandleKey(" ") // step it
		app.HandleKey("\x1b")
	}

	// A setting the project does not set: only it changes in the user's file.
	changeInSettings("expand_tabs")
	if !app.Settings.ExpandTabs || app.Settings.TabWidth != 8 {
		t.Fatalf("expected expand_tabs on and tab_width 8 in the session, got %v %d", app.Settings.ExpandTabs, app.Settings.TabWidth)
	}
	if got := onDisk(); got.TabWidth != 4 || !got.ExpandTabs || got.Gopls != "off" {
		t.Fatalf("expected tab_width 4, expand_tabs true, gopls off in the user's file; got %d %v %q", got.TabWidth, got.ExpandTabs, got.Gopls)
	}
	if strings.Contains(app.StatusMsg, ".enamisi.json") {
		t.Fatalf("expected no word of the project file for expand_tabs, got %q", app.StatusMsg)
	}

	// A setting the project sets: the user's choice goes to their file and holds for now,
	// and they are told the project's file wins here.
	changeInSettings("tab_width")
	chosen := app.Settings.TabWidth
	if chosen == 8 {
		t.Fatalf("expected tab_width to step away from 8")
	}
	if got := onDisk(); got.TabWidth != chosen || !got.ExpandTabs {
		t.Fatalf("expected tab_width %d and expand_tabs in the user's file, got %d %v", chosen, got.TabWidth, got.ExpandTabs)
	}
	if !strings.Contains(app.StatusMsg, ".enamisi.json") {
		t.Fatalf("expected the status to tell of the project file, got %q", app.StatusMsg)
	}

	// A later change starts from what was saved, not from what was first loaded.
	changeInSettings("expand_tabs")
	if got := onDisk(); got.TabWidth != chosen || got.ExpandTabs {
		t.Fatalf("expected tab_width %d and expand_tabs off in the user's file, got %d %v", chosen, got.TabWidth, got.ExpandTabs)
	}

	// With no record of what was loaded, the files on disk are taken for it.
	app.reloadConfig()
	app.settingsOrigin = nil
	changeInSettings("expand_tabs")
	if got := onDisk(); got.TabWidth != chosen || !got.ExpandTabs || got.Gopls != "off" {
		t.Fatalf("expected tab_width %d, expand_tabs, gopls off in the user's file; got %d %v %q", chosen, got.TabWidth, got.ExpandTabs, got.Gopls)
	}

	if data, err := os.ReadFile(projFile); err != nil || string(data) != string(projData) {
		t.Fatalf("expected the project file untouched, got %q (%v)", data, err)
	}
}

// Reset all makes the user's file the defaults, also for a setting that the project's file sets
// to its default: that one did not change in the session, and must not be left as it was.
func TestResetAllSettingsResetsTheUserConfigWhole(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "enamisi", "config.json")
	t.Setenv("ENAMISI_CONFIG", cfgPath)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	def := config.Default()
	if def.TabWidth != 4 || def.ExpandTabs {
		t.Fatalf("this test takes tab_width 4 and expand_tabs off for the defaults, got %d %v", def.TabWidth, def.ExpandTabs)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"tab_width": 2, "expand_tabs": true, "gopls": "off", "unused_functions": false, "vulnerabilities": false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	projFile := filepath.Join(root, ".enamisi.json")
	projData := []byte("{\n  \"tab_width\": 4\n}\n")
	if err := os.WriteFile(projFile, projData, 0o644); err != nil {
		t.Fatal(err)
	}
	osfs := fs.NewOSFS()
	_ = osfs.WriteFile(filepath.Join(root, "main.go"), "package main\n")
	for _, reset := range []func(app *App){
		func(app *App) { app.OpenSettings(); app.HandleKey("D"); app.HandleKey("\x1b") },
		func(app *App) { app.executeExCommand("config reset") },
	} {
		if err := os.WriteFile(cfgPath, []byte(`{"tab_width": 2, "expand_tabs": true, "gopls": "off", "unused_functions": false, "vulnerabilities": false}`), 0o644); err != nil {
			t.Fatal(err)
		}
		app := NewApp(osfs, 120, 36, OutputCallbacks{}, root)
		if app.Settings.TabWidth != 4 || !app.Settings.ExpandTabs {
			t.Fatalf("expected the project's tab_width 4 and the user's expand_tabs, got %d %v", app.Settings.TabWidth, app.Settings.ExpandTabs)
		}
		reset(app)
		data, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		got := config.Default()
		got.TabWidth, got.ExpandTabs = -1, true // so that keys the file lacks do not pass for defaults
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		want := config.Default()
		want.Normalize()
		if got != want {
			t.Fatalf("expected the user's file to hold the defaults, got tab_width %d expand_tabs %v gopls %q", got.TabWidth, got.ExpandTabs, got.Gopls)
		}
		// A change after the reset starts from the defaults.
		app.executeSetCommand("expand_tabs=true")
		data, _ = os.ReadFile(cfgPath)
		var after config.Config
		if err := json.Unmarshal(data, &after); err != nil || after.TabWidth != 4 || !after.ExpandTabs {
			t.Fatalf("expected tab_width 4 and expand_tabs after a change, got %d %v (%v)", after.TabWidth, after.ExpandTabs, err)
		}
	}
	if data, err := os.ReadFile(projFile); err != nil || string(data) != string(projData) {
		t.Fatalf("expected the project file untouched, got %q (%v)", data, err)
	}
}
