package tui_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/shabunin/enamisi/internal/platform"
)

// TestMain keeps the tests away from the developer's own cache, settings, and history.
func TestMain(m *testing.M) {
	for _, k := range []string{"MAKEFLAGS", "MFLAGS", "MAKELEVEL"} { // as main does
		_ = os.Unsetenv(k)
	}
	dir, err := os.MkdirTemp("", "enamisi-test-")
	if err != nil {
		panic(err)
	}
	// The Go build cache must stay shared: an empty one would make every build cold.
	if os.Getenv("GOCACHE") == "" {
		if cache, err := os.UserCacheDir(); err == nil {
			os.Setenv("GOCACHE", filepath.Join(cache, "go-build"))
		}
	}
	os.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	// Where the user keeps their own settings, history and index is named in the environment
	// before all else, and the tests run in it when they are run from the editor: they would
	// read those settings, and write their own over them.
	for _, k := range []string{"ENAMISI_CONFIG", "ENAMISI_HISTORY_DIR", "ENAMISI_INDEX_CACHE_DIR"} {
		_ = os.Unsetenv(k)
	}
	// What starts other programs by itself is off unless a test asks for it: gopls, and the
	// checks of whole modules.
	quiet := filepath.Join(dir, "config", "enamisi", "config.json")
	if err := os.MkdirAll(filepath.Dir(quiet), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(quiet, []byte(`{"gopls": "off", "unused_functions": false, "vulnerabilities": false, "true_color": "off", "problem_underline": "straight"}`+"\n"), 0o644); err != nil {
		panic(err)
	}
	code := m.Run()
	platform.CleanupTemp()
	os.RemoveAll(dir)
	os.Exit(code)
}
