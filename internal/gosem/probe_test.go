package gosem

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestProbe times the engine on a real project: CHARM_PROBE=/path/to/file.go go test -run Probe -v
func TestProbe(t *testing.T) {
	file := os.Getenv("CHARM_PROBE")
	if file == "" {
		t.Skip("set CHARM_PROBE to a Go file")
	}
	root := os.Getenv("CHARM_PROBE_ROOT")
	if root == "" {
		root = filepath.Dir(file)
		for d := root; d != filepath.Dir(d); d = filepath.Dir(d) {
			if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
				root = d
				break
			}
		}
	}
	e := New(Options{Root: root})
	src, _ := os.ReadFile(file)
	step := func(name string, fn func()) {
		start := time.Now()
		fn()
		t.Logf("%-34s %v", name, time.Since(start))
	}
	step("cold file view", func() {
		if _, _, err := e.Snapshot(nil).fileView(file, true); err != nil {
			t.Fatal(err)
		}
	})
	e.mu.Lock()
	t.Logf("packages loaded: %d, files parsed: %d", len(e.decls), len(e.files))
	e.mu.Unlock()
	step("same view again", func() { _, _, _ = e.Snapshot(nil).fileView(file, true) })
	edited := string(src) + "\n// edit\n"
	step("view after an edit", func() { _, _, _ = e.Snapshot(map[string]string{file: edited}).fileView(file, true) })
	edited += "\nvar probeEdit2 = 1\n"
	step("view after a declaration edit", func() { _, _, _ = e.Snapshot(map[string]string{file: edited}).fileView(file, true) })
	step("cursor view", func() {
		_, _ = e.Snapshot(map[string]string{file: edited + "\n"}).view(viewReq{kind: viewCursor, file: file, offset: len(src) / 2}, true)
	})
	step("full package views", func() { e.Snapshot(nil).packageViews(filepath.Dir(file), true) })
	e.Invalidate()
	step("view after Invalidate", func() { _, _, _ = e.Snapshot(nil).fileView(file, true) })
}
