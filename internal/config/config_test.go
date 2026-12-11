package config

import (
	"os"
	"path/filepath"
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
