package fs

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

const modeKeep = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky

// writeFileSafe replaces p with data without ever leaving a truncated file behind.
//
// It writes a temporary sibling, fsyncs it, and renames it over the target. Cases where a rename
// would silently change the file's identity (hard links, foreign owner, group or permissions) or is
// impossible because the directory itself is not writable fall back to an in-place write. Errors such as a
// full disk never fall back, so an existing file is left untouched when there is no room for the
// new one. Read-only files are never replaced: a rename would succeed regardless of the file's
// own mode, so permission is checked first.
func writeFileSafe(p string, data []byte, newMode os.FileMode) error {
	for end := time.Now().Add(300 * time.Millisecond); ; time.Sleep(10 * time.Millisecond) {
		err := writeFileSafeHop(p, data, newMode, 0)
		if err == nil || !inUse(err) || time.Now().After(end) {
			return err
		}
	}
}

func writeFileSafeHop(p string, data []byte, newMode os.FileMode, hops int) error {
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
		inPlace := !info.Mode().IsRegular() || mustWriteInPlace(probe, info)
		_ = probe.Close()
		mode = info.Mode() & modeKeep
		if inPlace {
			return writeInPlace(p, data, mode, info.Mode().IsRegular())
		}
	case errors.Is(err, os.ErrNotExist):
		// A dangling symlink must be written through, not replaced.
		if linfo, lerr := os.Lstat(p); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
			if hops >= 16 {
				return &os.PathError{Op: "write", Path: p, Err: errors.New("too many levels of symbolic links")}
			}
			target, rerr := os.Readlink(p)
			if rerr != nil {
				return rerr
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(p), target)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			return writeFileSafeHop(target, data, newMode, hops+1)
		}
	default:
		return err
	}

	return writeAtomicOrFallback(p, data, mode, info, os.CreateTemp)
}

func writeAtomicOrFallback(p string, data []byte, mode os.FileMode, info os.FileInfo, createTemp func(dir, pattern string) (*os.File, error)) error {
	tmp, err := createTemp(filepath.Dir(p), ".enamisi-*.tmp")
	if err != nil {
		if info != nil && canFallbackInPlace(err) {
			return writeInPlace(p, data, mode, info.Mode().IsRegular())
		}
		return err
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
		if !preserveIdentity(tmp, p, info) {
			_ = fail(nil)
			return writeInPlace(p, data, mode, info.Mode().IsRegular())
		}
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
	if err := replaceFile(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		if info != nil && canFallbackInPlace(err) {
			return writeInPlace(p, data, mode, info.Mode().IsRegular())
		}
		return err
	}
	return nil
}

// writeInPlace overwrites p without pre-truncating it on open, so an immediate write failure at
// offset 0 (such as a full disk) does not wipe the existing file first, and fsyncs regular files.
func writeInPlace(p string, data []byte, mode os.FileMode, regular bool) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE, mode&os.ModePerm)
	if err != nil {
		return err
	}
	if st, err := f.Stat(); shortenFirst && regular && err == nil && st.Size() > int64(len(data)) {
		if err := f.Truncate(int64(len(data))); err != nil {
			_ = f.Close()
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if regular {
		if err := f.Truncate(int64(len(data))); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return err
		}
	}
	return f.Close()
}
