//go:build linux || darwin || windows

package platform

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestWatch(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := make(chan []string, 16)
	w, err := Watch(root, func(dir string) bool { return filepath.Base(dir) == ".git" }, func(paths []string) { got <- paths })
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	wait := func(want ...string) {
		t.Helper()
		seen := map[string]bool{}
		deadline := time.After(5 * time.Second)
		for {
			missing := false
			for _, p := range want {
				if !seen[p] {
					missing = true
				}
			}
			if !missing {
				return
			}
			select {
			case paths := <-got:
				for _, p := range paths {
					seen[p] = true
				}
			case <-deadline:
				var have []string
				for p := range seen {
					have = append(have, p)
				}
				sort.Strings(have)
				t.Fatalf("no report of %v; got %v", want, have)
			}
		}
	}

	a := filepath.Join(root, "pkg", "a.go")
	if err := os.WriteFile(a, []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wait(a)

	// A directory made later is watched too, with what is put in it.
	sub := filepath.Join(root, "pkg", "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wait(sub)
	b := filepath.Join(sub, "b.go")
	if err := os.WriteFile(b, []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wait(b)

	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	wait(a)

	// A skipped directory is silent.
	if err := os.WriteFile(filepath.Join(root, ".git", "index"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case paths := <-got:
		for _, p := range paths {
			if strings.Contains(p, ".git") {
				t.Errorf("reported %s", p)
			}
		}
	case <-time.After(500 * time.Millisecond):
	}

	w.Close()
	_ = os.WriteFile(filepath.Join(root, "pkg", "late.go"), []byte("package pkg\n"), 0o644)
	select {
	case paths := <-got:
		t.Errorf("reported %v after Close", paths)
	case <-time.After(400 * time.Millisecond):
	}
}
