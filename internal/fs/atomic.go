package fs

import (
	"errors"
	"os"
	"path/filepath"
)

// writeFileSafe replaces p with data without ever leaving a truncated file behind.
//
// It writes a temporary sibling, fsyncs it, and renames it over the target. Cases where a rename
// would silently change the file's identity (hard links, foreign owner) or is impossible
// (directory not writable) fall back to an in-place write. Read-only files are never replaced:
// a rename would succeed regardless of the file's own mode, so permission is checked first.
func writeFileSafe(p string, data []byte, newMode os.FileMode) error {
	// Follow symlinks so that the link itself survives the save.
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	mode := newMode
	info, err := os.Stat(p)
	switch {
	case err == nil:
		if info.IsDir() {
			return &os.PathError{Op: "write", Path: p, Err: errors.New("is a directory")}
		}
		probe, openErr := os.OpenFile(p, os.O_WRONLY, 0)
		if openErr != nil {
			return openErr
		}
		_ = probe.Close()
		if !info.Mode().IsRegular() || mustWriteInPlace(info) {
			return os.WriteFile(p, data, info.Mode().Perm())
		}
		mode = info.Mode().Perm()
	case errors.Is(err, os.ErrNotExist):
		// A dangling symlink must be written through, not replaced.
		if _, lerr := os.Lstat(p); lerr == nil {
			return os.WriteFile(p, data, newMode)
		}
	default:
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(p), ".charm-ide-*.tmp")
	if err != nil {
		return os.WriteFile(p, data, mode)
	}
	tmpName := tmp.Name()
	fail := func(e error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return e
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if info != nil {
		if err := tmp.Chmod(mode); err != nil {
			return fail(err)
		}
	} else if err := tmp.Chmod(mode &^ processUmask()); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
