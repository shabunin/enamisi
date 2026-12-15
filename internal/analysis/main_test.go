package analysis_test

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain keeps the tests away from the developer's own cache, settings, and history.
func TestMain(m *testing.M) {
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
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
