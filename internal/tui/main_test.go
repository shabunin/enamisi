package tui_test

import (
	"os"
	"path/filepath"
	"testing"

	"charm-ide/internal/platform"
)

// TestMain keeps the tests away from the developer's own cache, settings, and history.
func TestMain(m *testing.M) {
	for _, k := range []string{"MAKEFLAGS", "MFLAGS", "MAKELEVEL"} { // as main does
		_ = os.Unsetenv(k)
	}
	dir, err := os.MkdirTemp("", "charm-ide-test-")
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
	// What starts other programs by itself is off unless a test asks for it: gopls, and the
	// checks of whole modules.
	quiet := filepath.Join(dir, "config", "charm-ide", "config.json")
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
