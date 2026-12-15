package fs

import (
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// maxWalkFiles bounds how much of a huge tree (such as a home directory) is listed.
const maxWalkFiles = 20000

// skippedWalkDirs lists dependency, cache, and build-output directories that are never indexed.
var skippedWalkDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true, "node_modules": true,
	".venv": true, "venv": true, "__pycache__": true, ".tox": true, ".mypy_cache": true,
	".pytest_cache": true, ".ruff_cache": true, ".idea": true, ".vscode": true, ".cache": true,
}

// outputDirNames are what build output is usually put in, and now and then a package or a
// folder of scripts is called: such a directory is left out only if it holds no source file.
var outputDirNames = map[string]bool{"bin": true, "dist": true, "target": true}

// holdsSources reports whether a file of dir itself, not of a directory below it, is source code.
func holdsSources(dir string) bool {
	items, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, it := range items {
		if it.IsDir() {
			continue
		}
		switch strings.ToLower(filepath.Ext(it.Name())) {
		case ".go", ".c", ".h", ".py", ".s", ".asm", ".inc", ".sh":
			return true
		}
	}
	return false
}

// Entry represents a real file or directory entry on disk.
type Entry struct {
	Path  string
	Name  string
	IsDir bool
	Size  int
}

// FileSystem provides POSIX filesystem operations backed by the real OS filesystem.
type FileSystem interface {
	IsOS() bool
	ReadFile(p string) (string, error)
	ReadBytes(p string) ([]byte, error)
	WriteFile(p string, content string) error
	WriteBinary(p string, data []byte, exec bool) error
	IsExecutable(p string) bool
	SetExecutable(p string, exec bool) error
	MkdirAll(p string) error
	Remove(p string) error
	Rename(from, to string) error
	RemoveEmptyDir(p string) error
	ListAll(dir string, limit int) ([]string, error)
	Exists(p string) bool
	IsDir(p string) bool
	ReadDir(p string) ([]Entry, error)
	WalkFiles(root string) ([]string, error)
	ResolvePath(cwd, target string) string
}

// OSFS accesses the real operating system filesystem natively on Linux.
type OSFS struct{}

func NewOSFS() *OSFS { return &OSFS{} }

func (o *OSFS) IsOS() bool { return true }

// ResolvePath returns the full name of what the user calls target in the folder cwd. A file that is
// there has one such name only, however it is called.
func (o *OSFS) ResolvePath(cwd, target string) string {
	if rest, ok := underHome(target); ok {
		if home, err := os.UserHomeDir(); err == nil {
			target = filepath.Join(home, rest)
		}
	}
	switch {
	case filepath.VolumeName(target) != "" || filepath.IsAbs(target):
	case target != "" && os.IsPathSeparator(target[0]): // on Windows: from the root of this drive
		target = filepath.VolumeName(cwd) + target
	default:
		target = filepath.Join(cwd, target)
	}
	if abs, err := filepath.Abs(target); err == nil {
		target = abs
	}
	return onDisk(nativeName(target))
}

func (o *OSFS) ReadFile(p string) (string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (o *OSFS) ReadBytes(p string) ([]byte, error) {
	return os.ReadFile(p)
}

func (o *OSFS) WriteFile(p string, content string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return writeFileSafe(p, []byte(content), 0o644)
}

func (o *OSFS) WriteBinary(p string, data []byte, exec bool) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if exec {
		mode = 0o755
	}
	return os.WriteFile(p, data, mode)
}

func (o *OSFS) IsExecutable(p string) bool {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	return st.Mode()&0o111 != 0
}

func (o *OSFS) SetExecutable(p string, exec bool) error {
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	mode := st.Mode()
	if exec {
		mode |= 0o111
	} else {
		mode &^= 0o111
	}
	return os.Chmod(p, mode)
}

func (o *OSFS) MkdirAll(p string) error {
	return os.MkdirAll(p, 0o755)
}

func (o *OSFS) Remove(p string) error {
	return os.RemoveAll(p)
}

// Rename gives a file another name, in a directory that is made if it is not there.
func (o *OSFS) Rename(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	return os.Rename(from, to)
}

// RemoveEmptyDir removes a directory that has nothing in it, and fails if it has anything.
func (o *OSFS) RemoveEmptyDir(p string) error {
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return &os.PathError{Op: "rmdir", Path: p, Err: syscall.ENOTDIR}
	}
	return os.Remove(p) // of a directory: it fails if there is anything in it
}

// ErrTooMany tells that a directory holds more files than were asked for.
var ErrTooMany = errors.New("too many files")

// ListAll returns all that a directory holds and is no directory, in itself and below it: also
// what WalkFiles leaves out, such as what Git keeps, and links, which are not followed. It
// gives up with ErrTooMany once there are more than limit.
func (o *OSFS) ListAll(dir string, limit int) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if len(out) >= limit {
			return ErrTooMany
		}
		out = append(out, p)
		return nil
	})
	return out, err
}

func (o *OSFS) Exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (o *OSFS) IsDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func (o *OSFS) ReadDir(p string) ([]Entry, error) {
	items, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(items))
	for _, it := range items {
		name := it.Name()
		if name == ".git" || name == "node_modules" {
			continue
		}
		size := 0
		if info, err := it.Info(); err == nil {
			size = int(info.Size())
		}
		out = append(out, Entry{
			Path:  filepath.Join(p, name),
			Name:  name,
			IsDir: it.IsDir(),
			Size:  size,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// isGenerated reports whether a directory is full of what CMake, Meson, a Python virtual environment
// or something else that says so has put there.
// SkippedDir reports whether dir is one that WalkFiles does not enter: dependencies, caches
// and build output.
func SkippedDir(dir string) bool {
	name := filepath.Base(dir)
	return skippedWalkDirs[name] || (outputDirNames[name] && !holdsSources(dir)) || isGenerated(dir)
}

func isGenerated(dir string) bool {
	for _, mark := range []string{"CMakeCache.txt", "meson-info", "pyvenv.cfg", "CACHEDIR.TAG"} {
		if _, err := os.Lstat(filepath.Join(dir, mark)); err == nil {
			return true
		}
	}
	return false
}

func (o *OSFS) WalkFiles(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && SkippedDir(p) {
				return filepath.SkipDir
			}
			return nil
		}
		out = append(out, p)
		if len(out) >= maxWalkFiles {
			return filepath.SkipAll
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}
