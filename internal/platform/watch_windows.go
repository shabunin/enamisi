package platform

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const watchFilter = syscall.FILE_NOTIFY_CHANGE_FILE_NAME | syscall.FILE_NOTIFY_CHANGE_DIR_NAME |
	syscall.FILE_NOTIFY_CHANGE_SIZE | syscall.FILE_NOTIFY_CHANGE_LAST_WRITE

// changeReader is what the system writes the changes of a directory into.
type changeReader struct {
	overlapped syscall.Overlapped
	buf        [64 << 10 / 4]uint32
	dir, port  syscall.Handle
}

// ask has the system tell the next changes, once there are any.
func (r *changeReader) ask() error {
	r.overlapped = syscall.Overlapped{}
	return syscall.ReadDirectoryChanges(r.dir, (*byte)(unsafe.Pointer(&r.buf)), uint32(unsafe.Sizeof(r.buf)), true, watchFilter, nil, &r.overlapped, 0)
}

// wait waits until there are changes, and returns how long they are in the buffer, or until it is told
// to stop.
func (r *changeReader) wait() (n uint32, stopped bool, err error) {
	var key uint32
	var done *syscall.Overlapped
	err = syscall.GetQueuedCompletionStatus(r.port, &n, &key, &done, syscall.INFINITE)
	return n, done == nil, err
}

// Watch reports, through notify, the files and directories under root that were written,
// created, removed or renamed. Changes are collected for a moment and reported together, from
// another goroutine. What happens in directories for which skip returns true is left out.
func Watch(root string, skip func(dir string) bool, notify func(paths []string)) (*Watcher, error) {
	name, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return nil, err
	}
	const everything = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
	r := new(changeReader)
	if r.dir, err = syscall.CreateFile(name, syscall.FILE_LIST_DIRECTORY, everything, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_FLAG_OVERLAPPED, 0); err != nil {
		return nil, &os.PathError{Op: "watch", Path: root, Err: err}
	}
	if r.port, err = syscall.CreateIoCompletionPort(r.dir, 0, 0, 1); err != nil {
		_ = syscall.CloseHandle(r.dir)
		return nil, os.NewSyscallError("CreateIoCompletionPort", err)
	}
	var memory runtime.Pinner // the system writes into it while nobody here does
	memory.Pin(r)
	var mu sync.Mutex
	open := true // guarded by mu; the handles must not be used once it is not set
	end := func() {
		mu.Lock()
		defer mu.Unlock()
		open = false
		_ = syscall.CloseHandle(r.dir)
		_ = syscall.CloseHandle(r.port)
		memory.Unpin()
	}
	if err := r.ask(); err != nil { // a disk of another machine may not be able to tell
		end()
		return nil, &os.PathError{Op: "watch", Path: root, Err: err}
	}
	w := &Watcher{notify: notify, close: func() {
		mu.Lock()
		defer mu.Unlock()
		if open {
			_ = syscall.PostQueuedCompletionStatus(r.port, 0, 0, nil)
		}
	}}

	go func() {
		defer end()
		for {
			n, stopped, err := r.wait()
			if stopped {
				_ = syscall.CancelIoEx(r.dir, &r.overlapped)
				_, _, _ = r.wait() // until then the memory is the system's
				return
			}
			if err == nil && n > 0 {
				changedPaths(root, skip, r.changes(), w.add)
			} else {
				w.add(root) // there were too many to tell, so that everything may have changed, or it is gone
			}
			if r.ask() != nil {
				return
			}
		}
	}()
	return w, nil
}

// change is something that has happened to what is called name in the directory that is watched.
type change struct {
	action uint32
	name   string
}

// changes reads the buffer.
func (r *changeReader) changes() []change {
	var out []change
	for at := uintptr(0); ; {
		e := (*syscall.FileNotifyInformation)(unsafe.Add(unsafe.Pointer(&r.buf), at))
		out = append(out, change{e.Action, syscall.UTF16ToString(unsafe.Slice(&e.FileName, e.FileNameLength/2))})
		if e.NextEntryOffset == 0 {
			return out
		}
		at += uintptr(e.NextEntryOffset)
	}
}

// changedPaths calls add for what has changed, save in the directories that are skipped.
func changedPaths(root string, skip func(dir string) bool, changes []change, add func(path string)) {
	skipped := make(map[string]bool)
	var isSkipped func(dir string) bool
	isSkipped = func(dir string) bool {
		if len(dir) <= len(root) {
			return false
		}
		no, known := skipped[dir]
		if !known {
			no = isSkipped(filepath.Dir(dir)) || skip != nil && skip(dir)
			skipped[dir] = no
		}
		return no
	}
	last := ""
	for _, c := range changes {
		p := filepath.Join(root, c.name)
		if strings.Contains(c.name, "~") { // it may be the short name, if a program used that
			p = longName(p)
		}
		if p == last || isSkipped(filepath.Dir(p)) {
			continue
		}
		if c.action == syscall.FILE_ACTION_MODIFIED {
			if st, err := os.Lstat(p); err == nil && st.IsDir() {
				continue // something in it was made or removed, which is told by itself
			}
		}
		last = p
		add(p)
	}
}

// longName returns the name of a file that is there as its folder spells it.
func longName(p string) string {
	if name, err := syscall.UTF16PtrFromString(p); err == nil {
		buf := make([]uint16, 32<<10)
		if n, err := syscall.GetLongPathName(name, &buf[0], uint32(len(buf))); err == nil && int(n) < len(buf) {
			return syscall.UTF16ToString(buf[:n])
		}
	}
	return p
}
