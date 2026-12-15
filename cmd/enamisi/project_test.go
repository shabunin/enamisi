package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectOf(t *testing.T) {
	home := t.TempDir()
	for _, f := range []string{
		"Makefile", "loose/x.c", "cm/CMakeLists.txt", "cm/src/CMakeLists.txt", "cm/src/deep/x.c",
		"repo/.git/HEAD", "repo/a/go.mod", "repo/a/b/x.go", "tree/.git", "tree/a/x.c", "fake/a/x.c",
	} {
		file := filepath.Join(home, f)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(home, "fake/.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{
		"loose": "loose", "cm": "cm", "cm/src/deep": "cm", "repo/a/b": "repo", "tree/a": "tree", "fake/a": "fake/a", ".": ".",
	} {
		if got := projectOf(filepath.Join(home, dir), home); got != filepath.Join(home, want) {
			t.Errorf("%s: %s", dir, got)
		}
	}
}
