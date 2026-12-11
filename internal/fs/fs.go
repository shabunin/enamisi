package fs

import (
	iofs "io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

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

func (o *OSFS) ResolvePath(cwd, target string) string {
	if target == "" || target == "." {
		abs, err := filepath.Abs(cwd)
		if err == nil {
			return abs
		}
		return cwd
	}
	if strings.HasPrefix(target, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			if target == "~" {
				return home
			}
			if strings.HasPrefix(target, "~/") {
				return filepath.Join(home, target[2:])
			}
		}
	}
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}
	return filepath.Clean(filepath.Join(cwd, target))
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
	return os.WriteFile(p, []byte(content), 0o644)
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

func (o *OSFS) WalkFiles(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "dist" || name == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		out = append(out, p)
		return nil
	})
	sort.Strings(out)
	return out, err
}
