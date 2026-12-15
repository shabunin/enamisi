package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The folders and the project file of charm-ide, as the editor was named, are kept.
func TestTheOldNameIsKept(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there was no charm-ide for Windows")
	}
	cfg, cache := t.TempDir(), t.TempDir()
	t.Setenv("ENAMISI_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("XDG_CACHE_HOME", cache)
	for _, f := range []string{filepath.Join(cfg, "charm-ide", "keys.json"), filepath.Join(cache, "charm-ide", "local-history", "x")} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(cache, "enamisi"), 0o755); err != nil { // one of the new name is not written over
		t.Fatal(err)
	}
	MoveOldFolders()
	if !fileExists(filepath.Join(cfg, "enamisi", "keys.json")) || fileExists(filepath.Join(cfg, "charm-ide")) {
		t.Fatal("the settings were not moved")
	}
	if !fileExists(filepath.Join(cache, "charm-ide", "local-history", "x")) {
		t.Fatal("a folder of the new name was written over")
	}

	project := t.TempDir()
	if got := ProjectPath(project); filepath.Base(got) != ".enamisi.json" {
		t.Fatalf("a new project: %s", got)
	}
	if err := os.WriteFile(filepath.Join(project, OldProjectFile), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ProjectPath(project); filepath.Base(got) != OldProjectFile {
		t.Fatalf("a project with the old file: %s", got)
	}
}
