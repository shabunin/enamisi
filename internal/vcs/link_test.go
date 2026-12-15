package vcs

import (
	"os"
	"path/filepath"
	"testing"
)

// The root of a repository is called as the project is, though git names the folder behind the link.
func TestRepositoryBehindALink(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	if err := os.MkdirAll(filepath.Join(real, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skip("links cannot be made here")
	}
	for in, want := range map[string]string{link: link, filepath.Join(link, "sub"): link, real: real, dir: real} {
		if got := asGiven(in, real); got != want {
			t.Errorf("from %s: %s, want %s", in, got, want)
		}
	}
}
