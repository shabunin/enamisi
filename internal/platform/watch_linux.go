//go:build linux

package platform

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// maxWatchedDirs bounds the directories of one tree that are watched; the kernel has a limit
// per user as well (fs.inotify.max_user_watches).
const maxWatchedDirs = 8192

const watchMask = syscall.IN_CLOSE_WRITE | syscall.IN_CREATE | syscall.IN_DELETE |
	syscall.IN_MOVED_FROM | syscall.IN_MOVED_TO | syscall.IN_DELETE_SELF | syscall.IN_MOVE_SELF

// Watch reports, through notify, the files and directories under root that were written,
// created, removed or renamed. Changes are collected for a moment and reported together, from
// another goroutine. Directories for which skip returns true are not watched.
func Watch(root string, skip func(dir string) bool, notify func(paths []string)) (*Watcher, error) {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return nil, err
	}
	// A non-blocking descriptor is read through the runtime's poller, so Close interrupts Read.
	f := os.NewFile(uintptr(fd), "inotify")
	var mu sync.Mutex
	closed := false // guarded by mu; fd must not be used once it is set
	dirs := map[int32]string{}
	w := &Watcher{notify: notify, close: func() {
		mu.Lock()
		closed = true
		mu.Unlock()
		_ = f.Close()
	}}
	addTree := func(dir string) {
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			if p != root && skip != nil && skip(p) {
				return filepath.SkipDir
			}
			mu.Lock()
			defer mu.Unlock()
			if closed || len(dirs) >= maxWatchedDirs {
				return filepath.SkipAll
			}
			wd, err := syscall.InotifyAddWatch(fd, p, watchMask)
			if err != nil {
				if errors.Is(err, syscall.ENOSPC) {
					return filepath.SkipAll // the user's limit of watches is reached
				}
				return nil
			}
			dirs[int32(wd)] = p
			return nil
		})
	}
	addTree(root)
	mu.Lock()
	watched := len(dirs)
	mu.Unlock()
	if watched == 0 {
		_ = f.Close()
		return nil, errors.New("cannot watch " + root)
	}

	go func() {
		buf := make([]byte, 64*1024)
		for {
			n, err := f.Read(buf)
			if err != nil || n < syscall.SizeofInotifyEvent {
				return
			}
			for off := 0; off+syscall.SizeofInotifyEvent <= n; {
				ev := (*syscall.InotifyEvent)(unsafe.Pointer(&buf[off]))
				nameLen := int(ev.Len)
				start := off + syscall.SizeofInotifyEvent
				if start+nameLen > n {
					break
				}
				name := ""
				if nameLen > 0 {
					raw := buf[start : start+nameLen]
					for i, c := range raw {
						if c == 0 {
							raw = raw[:i]
							break
						}
					}
					name = string(raw)
				}
				off = start + nameLen

				mu.Lock()
				dir, ok := dirs[ev.Wd]
				if ev.Mask&syscall.IN_IGNORED != 0 {
					delete(dirs, ev.Wd)
				} else if ok && ev.Mask&syscall.IN_MOVE_SELF != 0 && dir != root {
					if _, err := os.Lstat(dir); err != nil {
						prefix := dir + string(filepath.Separator)
						for wd, d := range dirs {
							if d == dir || strings.HasPrefix(d, prefix) {
								_, _ = syscall.InotifyRmWatch(fd, uint32(wd))
								delete(dirs, wd)
							}
						}
					}
				}
				mu.Unlock()
				if ev.Mask&syscall.IN_Q_OVERFLOW != 0 {
					w.add(root) // events were lost: everything may have changed
					continue
				}
				if !ok || ev.Mask&syscall.IN_IGNORED != 0 {
					continue
				}
				p := dir
				if name != "" {
					p = filepath.Join(dir, name)
				}
				if ev.Mask&syscall.IN_ISDIR != 0 && ev.Mask&(syscall.IN_CREATE|syscall.IN_MOVED_TO) != 0 {
					if skip == nil || !skip(p) {
						addTree(p) // a new directory, and what is already in it
					}
				}
				w.add(p)
			}
		}
	}()
	return w, nil
}
