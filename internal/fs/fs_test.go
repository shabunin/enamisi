package fs

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWriteFilePreservesModeAndLinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.sh")
	if err := os.Symlink(target, link); runtime.GOOS == "windows" && err != nil {
		t.Skip("links are for administrators and developers:", err)
	} else if err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(target)
	if err := NewOSFS().WriteFile(link, "new"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Error("saving through a symlink must keep the symlink")
	}
	b, _ := os.ReadFile(target)
	fi, _ := os.Stat(target)
	if string(b) != "new" || fi.Mode() != before.Mode() || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755 {
		t.Errorf("content %q mode %v", b, fi.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".enamisi-*")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

func TestWriteFileKeepsHardLinks(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.WriteFile(a, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(a, b); err != nil {
		t.Skip("hard links unavailable")
	}
	if err := NewOSFS().WriteFile(a, "new"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(b); string(got) != "new" {
		t.Errorf("hard link broken: other name still holds %q", got)
	}
}

func TestWriteFileRefusesReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs an unprivileged user")
	}
	p := filepath.Join(t.TempDir(), "ro")
	if err := os.WriteFile(p, []byte("old"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := NewOSFS().WriteFile(p, "new"); err == nil {
		t.Error("writing a read-only file must fail")
	}
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Errorf("read-only file changed to %q", b)
	}
}

func TestWalkFilesSkipsGenerated(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"CMakeCache.txt", "src/a.c", "out/CMakeCache.txt", "out/x/y.c", "env/pyvenv.cfg", "env/z.py", "node_modules/m.py"} {
		file := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := NewOSFS().WalkFiles(root)
	if err != nil || len(files) != 2 || files[1] != filepath.Join(root, "src/a.c") {
		t.Errorf("%v %v", err, files)
	}
}

// A directory named like build output is one only if no source is in it.
func TestWalkFilesEntersAPackageNamedLikeOutput(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"main.go", "bin/tool", "internal/target/target.go", "dist/app.js", "scripts/bin/run.sh", "target/debug/x.go"} {
		file := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := NewOSFS().WalkFiles(root)
	var got []string
	for _, f := range files {
		rel, _ := filepath.Rel(root, f)
		got = append(got, filepath.ToSlash(rel))
	}
	if want := "internal/target/target.go main.go scripts/bin/run.sh"; err != nil || strings.Join(got, " ") != want {
		t.Errorf("got %v (%v), want %s", got, err, want)
	}
}
