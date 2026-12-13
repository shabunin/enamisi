//go:build unix

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// A full disk during temp-file creation must leave the existing file intact rather than falling
// back to an in-place overwrite that could truncate it.
func TestWriteFileDiskFullDoesNotFallbackOrTruncate(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "important.go")
	const original = "package main\n\nfunc main() {}\n"
	if err := os.WriteFile(target, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, simErr := range []error{syscall.ENOSPC, syscall.EDQUOT, syscall.EMFILE, syscall.EIO} {
		err := writeAtomicOrFallback(target, []byte("replacement"), info.Mode()&modeKeep, info, func(string, string) (*os.File, error) {
			return nil, &os.PathError{Op: "open", Path: dir, Err: simErr}
		})
		if !errors.Is(err, simErr) {
			t.Fatalf("want %v, got %v", simErr, err)
		}
		got, rerr := os.ReadFile(target)
		if rerr != nil || string(got) != original {
			t.Fatalf("after %v, file became %q (err=%v), want %q", simErr, got, rerr, original)
		}
	}
}

// A writable file in a read-only directory cannot hold a sibling temp file, so it falls back to
// writing in place and truncating to the new length cleanly.
func TestWriteFileInReadOnlyDirFallsBackCleanly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs an unprivileged user")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "config.txt")
	if err := os.WriteFile(target, []byte("longer initial content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	if err := writeFileSafe(target, []byte("short"), 0o644); err != nil {
		t.Fatalf("save in read-only directory failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "short" {
		t.Fatalf("got %q (%v), want %q", got, err, "short")
	}
}

func TestWriteFilePreservesSpecialModeBitsAndDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "special.sh")
	wantMode := os.FileMode(0o755) | os.ModeSticky
	if err := os.WriteFile(target, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, wantMode); err != nil {
		t.Skip("sticky bit on regular file unsupported on this filesystem")
	}
	st, err := os.Stat(target)
	if err != nil || st.Mode()&os.ModeSticky == 0 {
		t.Skip("filesystem ignored sticky bit on regular file")
	}
	if err := NewOSFS().WriteFile(target, "v2"); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(target)
	if err != nil || after.Mode()&modeKeep != wantMode {
		t.Errorf("mode became %v, want %v", after.Mode()&modeKeep, wantMode)
	}

	// Dangling symlink pointing into a not-yet-created subdirectory.
	link := filepath.Join(dir, "dangling.txt")
	realTarget := filepath.Join(dir, "nested", "sub", "real.txt")
	if err := os.Symlink(filepath.Join("nested", "sub", "real.txt"), link); err != nil {
		t.Fatal(err)
	}
	if err := NewOSFS().WriteFile(link, "created through link"); err != nil {
		t.Fatalf("write through dangling symlink failed: %v", err)
	}
	if lfi, err := os.Lstat(link); err != nil || lfi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("dangling symlink was replaced instead of preserved: %v %v", lfi, err)
	}
	if b, err := os.ReadFile(realTarget); err != nil || string(b) != "created through link" {
		t.Errorf("target content = %q (%v)", b, err)
	}
}

func TestReadProcUmask(t *testing.T) {
	p := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(p, []byte("Name:\tcharm-ide\nUmask:\t0027\nState:\tR (running)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, ok := readProcUmask(p)
	if !ok || m != 0o027 {
		t.Fatalf("got %04o (ok=%v), want 0027", m, ok)
	}
	if runtime.GOOS == "linux" {
		if _, ok := readProcUmask("/proc/self/status"); !ok {
			t.Error("expected /proc/self/status to expose Umask on Linux")
		}
	}
}
