//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The folder of the sockets is of the user alone.
func TestSessionFolderIsPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s")
	t.Setenv(sessionDirEnv, dir)
	got, err := sessionDir()
	if err != nil || got != dir {
		t.Fatalf("sessionDir() = %q, %v", got, err)
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
		t.Fatalf("the folder is made with %o", info.Mode().Perm())
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionDir(); err == nil {
		t.Fatal("a folder that others can enter is used")
	}
}
