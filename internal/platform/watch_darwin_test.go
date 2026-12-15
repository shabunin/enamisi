package platform

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A file is followed when it is written in place, and after another one was put in its place, as
// editors save; and a folder under its new name.
func TestWatchFollowsFiles(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "dir", "a.txt")
	write := func(p, text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Dir(a), 0o755); err != nil {
		t.Fatal(err)
	}
	write(a, "one")
	got := make(chan []string, 64)
	w, err := Watch(root, nil, func(paths []string) { got <- paths })
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	wait := func(what, want string) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case paths := <-got:
				for _, p := range paths {
					if p == want {
						return
					}
				}
			case <-deadline:
				t.Fatalf("%s: no report of %s", what, want)
			}
		}
	}
	write(a, "two")
	wait("written", a)
	for range 2 {
		write(a+".tmp", "three")
		if err := os.Rename(a+".tmp", a); err != nil {
			t.Fatal(err)
		}
		wait("replaced", a)
		time.Sleep(2 * watchQuiet)
		write(a, "four")
		wait("written after it was replaced", a)
	}
	to := filepath.Join(root, "other")
	if err := os.Rename(filepath.Dir(a), to); err != nil {
		t.Fatal(err)
	}
	wait("folder renamed", to)
	time.Sleep(2 * watchQuiet)
	write(filepath.Join(to, "a.txt"), "five")
	wait("written in a renamed folder", filepath.Join(to, "a.txt"))
}
