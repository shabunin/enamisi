package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveLoadAndProjectOverride(t *testing.T) {
	tmp := t.TempDir()
	globalFile := filepath.Join(tmp, "global", "config.json")
	t.Setenv("CHARM_IDE_CONFIG", globalFile)

	cfg := Default()
	cfg.Theme = "tokyo-night"
	cfg.TabWidth = 2
	cfg.LineNumbers = "hybrid"
	cfg.FormatOnSave = true
	if err := Save(globalFile, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	projDir := filepath.Join(tmp, "myproj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Project override only changes tab_width and expand_tabs
	if err := os.WriteFile(filepath.Join(projDir, ".charm-ide.json"), []byte(`{"tab_width": 8, "expand_tabs": true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	res := Load(projDir)
	if res.Err != nil {
		t.Fatalf("Load failed: %v", res.Err)
	}
	if !res.GlobalLoaded || !res.ProjectLoaded {
		t.Fatalf("expected both global and project configs loaded: %+v", res)
	}
	if res.Config.Theme != "tokyo-night" || res.Config.LineNumbers != "hybrid" || !res.Config.FormatOnSave {
		t.Fatalf("global settings lost: %+v", res.Config)
	}
	if res.Config.TabWidth != 8 || !res.Config.ExpandTabs {
		t.Fatalf("project overrides not applied: %+v", res.Config)
	}
}

func TestSetByKeyAliasesAndStep(t *testing.T) {
	cfg := Default()
	if k, v, err := cfg.SetByKey("rnu", ""); err != nil || k != "line_numbers" || v != "relative" {
		t.Fatalf("rnu alias failed: k=%s v=%s err=%v", k, v, err)
	}
	if k, v, err := cfg.SetByKey("nornu", ""); err != nil || k != "line_numbers" || v != "absolute" {
		t.Fatalf("nornu alias failed: k=%s v=%s err=%v", k, v, err)
	}
	if k, v, err := cfg.SetByKey("ts", "2"); err != nil || k != "tab_width" || v != "2" {
		t.Fatalf("ts alias failed: k=%s v=%s err=%v", k, v, err)
	}
	if v, err := cfg.Step("theme", 1); err != nil || v != "tokyo-night" {
		t.Fatalf("theme step failed: v=%s err=%v", v, err)
	}
	if v, err := cfg.Step("format_on_save", 1); err != nil || v != "true" {
		t.Fatalf("bool step failed: v=%s err=%v", v, err)
	}
	if v, err := cfg.ResetKey("theme"); err != nil || v != "charm" {
		t.Fatalf("reset key failed: v=%s err=%v", v, err)
	}
}

func TestChangedCopiesOnlyWhatTheSessionChanged(t *testing.T) {
	global := Default()
	global.TabWidth = 4
	global.Theme = "nord"

	loaded := global // as Load gives it, with a project file that sets tab_width 8
	loaded.TabWidth = 8

	// Changing another key copies that key, and not the project's tab_width.
	now := loaded
	now.ExpandTabs = true
	got := Changed(global, loaded, now)
	if got.TabWidth != 4 || got.Theme != "nord" || !got.ExpandTabs {
		t.Fatalf("expected tab_width 4, theme nord, expand_tabs true; got %+v", got)
	}

	// Nothing changed: the user's settings come back as they were.
	if got := Changed(global, loaded, loaded); got != global {
		t.Fatalf("expected global unchanged, got %+v", got)
	}

	// Changing a key the project sets is still the user's change, and goes to their file.
	now = loaded
	now.TabWidth = 2
	if got := Changed(global, loaded, now); got.TabWidth != 2 || got.Theme != "nord" {
		t.Fatalf("expected tab_width 2 and theme nord, got %+v", got)
	}
}

func TestLoadReportsUserSettingsAndProjectKeys(t *testing.T) {
	tmp := t.TempDir()
	globalFile := filepath.Join(tmp, "config.json")
	t.Setenv("CHARM_IDE_CONFIG", globalFile)
	if err := os.WriteFile(globalFile, []byte(`{"tab_width": 4, "theme": "nord", "terminal_shell": "/bin/sh"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(tmp, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	// The case of a key does not matter to the decoder, and a project's terminal_shell is ignored.
	if err := os.WriteFile(filepath.Join(proj, ".charm-ide.json"), []byte(`{"Tab_Width": 8, "expand_tabs": true, "terminal_shell": "/bin/evil", "no_such_key": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}

	res := Load(proj)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if res.Config.TabWidth != 8 || !res.Config.ExpandTabs || res.Config.TerminalShell != "/bin/sh" {
		t.Fatalf("unexpected merged config: %+v", res.Config)
	}
	want := Default()
	want.TabWidth = 4
	want.Theme = "nord"
	want.TerminalShell = "/bin/sh"
	if res.Global != want {
		t.Fatalf("expected the user's settings without the project's:\n got %+v\nwant %+v", res.Global, want)
	}
	if got := strings.Join(res.ProjectKeys, ","); got != "expand_tabs,tab_width" {
		t.Fatalf("expected project keys expand_tabs,tab_width; got %q", got)
	}

	// Without a project file, the user's settings are the merged ones.
	if res := Load(tmp); res.Global != res.Config || res.ProjectKeys != nil {
		t.Fatalf("expected Global == Config and no project keys, got %+v", res)
	}
}
