package platform

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// maxWatched bounds the files and directories of one tree that are watched, as each is held open.
// Directories come first: without its file being watched, only a change written in place is missed.
const maxWatched = 8192

// watchReserve is how many files the editor, and who else runs in it, can still open.
const watchReserve = 1024

const (
	oEvtOnly    = 0x8000 // O_EVTONLY: to be told of changes only, which does not keep a disk from being ejected
	watchEvents = syscall.NOTE_WRITE | syscall.NOTE_EXTEND | syscall.NOTE_DELETE | syscall.NOTE_RENAME | syscall.NOTE_REVOKE
)

// kqueueTree is a tree that is watched. Only the goroutine that reads the events uses it, once it runs.
type kqueueTree struct {
	kq    int
	root  string
	skip  func(dir string) bool
	add   func(path string)
	limit int
	fds   map[int]*watchedEntry
	byDir map[string]map[string]*watchedEntry // what was in each directory that is watched, by name
}

// watchedEntry is a file or a directory, as it was when its directory was last read.
type watchedEntry struct {
	path string
	info fs.FileInfo
	fd   int // -1 if it is not watched
}

// Watch reports, through notify, the files and directories under root that were written,
// created, removed or renamed. Changes are collected for a moment and reported together, from
// another goroutine. Directories for which skip returns true are not watched.
//
// kqueue tells that a directory has changed, but not how: that is found by reading it again.
func Watch(root string, skip func(dir string) bool, notify func(paths []string)) (*Watcher, error) {
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(kq)
	// What is written here ends the wait for events.
	var stop [2]int
	if err := syscall.Pipe(stop[:]); err != nil {
		syscall.Close(kq)
		return nil, err
	}
	syscall.CloseOnExec(stop[0])
	syscall.CloseOnExec(stop[1])
	w := &Watcher{notify: notify, close: func() { syscall.Close(stop[1]) }}
	t := &kqueueTree{kq: kq, root: root, skip: skip, add: w.add, limit: watchLimit(),
		fds: make(map[int]*watchedEntry), byDir: make(map[string]map[string]*watchedEntry)}
	end := func() {
		for fd := range t.fds {
			syscall.Close(fd)
		}
		syscall.Close(stop[0])
		syscall.Close(kq)
	}
	info, err := os.Stat(root)
	top := &watchedEntry{path: root, info: info, fd: -1}
	if err == nil && !info.IsDir() || err == nil && !t.open(top) {
		err = errors.New("cannot watch " + root)
	}
	if err == nil {
		err = t.register(stop[0], syscall.EVFILT_READ, 0)
	}
	if err != nil {
		end()
		syscall.Close(stop[1])
		return nil, err
	}
	t.readTree(root, false)

	go func() {
		defer end()
		events := make([]syscall.Kevent_t, 128)
		for {
			n, err := syscall.Kevent(kq, nil, events, nil)
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if err != nil {
				return
			}
			for _, ev := range events[:n] {
				if ev.Filter == syscall.EVFILT_READ {
					return
				}
				if !t.changed(int(ev.Ident), ev.Fflags) {
					return
				}
			}
		}
	}()
	return w, nil
}

// watchLimit returns how many files may be held open to watch them.
func watchLimit() int {
	var lim syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim) != nil {
		return 0
	}
	most := min(lim.Cur, 1<<30) // which may stand for no limit
	if n, err := syscall.SysctlUint32("kern.maxfilesperproc"); err == nil {
		most = min(most, uint64(n))
	}
	return min(max(int(most)-watchReserve, int(most)/4), maxWatched)
}

func (t *kqueueTree) register(fd int, filter int16, fflags uint32) error {
	ev := syscall.Kevent_t{Ident: uint64(fd), Filter: filter, Flags: syscall.EV_ADD | syscall.EV_CLEAR, Fflags: fflags}
	_, err := syscall.Kevent(t.kq, []syscall.Kevent_t{ev}, nil, nil)
	return err
}

// open has the system tell of changes to a file or a directory.
func (t *kqueueTree) open(e *watchedEntry) bool {
	if len(t.fds) >= t.limit {
		return false
	}
	fd, err := syscall.Open(e.path, oEvtOnly|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	if t.register(fd, syscall.EVFILT_VNODE, watchEvents) != nil {
		syscall.Close(fd)
		return false
	}
	e.fd = fd
	t.fds[fd] = e
	return true
}

// forget stops watching a file, or a directory and what is in it.
func (t *kqueueTree) forget(e *watchedEntry) {
	if e.fd >= 0 {
		delete(t.fds, e.fd)
		syscall.Close(e.fd)
		e.fd = -1
	}
	in := t.byDir[e.path]
	delete(t.byDir, e.path)
	for _, c := range in {
		t.forget(c)
	}
}

// readTree reads a directory that is watched and those below it, level by level, and then watches
// their files. With report, all that is found is news.
func (t *kqueueTree) readTree(dir string, report bool) {
	var files []*watchedEntry
	for queue := []string{dir}; len(queue) > 0; queue = queue[1:] {
		now, ok := listDir(queue[0])
		if !ok {
			continue
		}
		t.byDir[queue[0]] = now
		for _, e := range now {
			if report {
				t.add(e.path)
			}
			switch {
			case e.info.Mode().IsRegular():
				files = append(files, e)
			case e.info.IsDir() && (t.skip == nil || !t.skip(e.path)) && t.open(e):
				queue = append(queue, e.path)
			}
		}
	}
	for _, e := range files {
		if !t.open(e) && len(t.fds) >= t.limit {
			break
		}
	}
}

func listDir(dir string) (map[string]*watchedEntry, bool) {
	list, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	out := make(map[string]*watchedEntry, len(list))
	for _, d := range list {
		if info, err := d.Info(); err == nil {
			out[d.Name()] = &watchedEntry{path: filepath.Join(dir, d.Name()), info: info, fd: -1}
		}
	}
	return out, true
}

// changed deals with an event. It returns false once there is nothing left to watch.
func (t *kqueueTree) changed(fd int, what uint32) bool {
	e := t.fds[fd]
	if e == nil { // closed since
		return true
	}
	gone := what&(syscall.NOTE_DELETE|syscall.NOTE_RENAME|syscall.NOTE_REVOKE) != 0
	if e.path == t.root {
		if gone {
			if _, err := os.Stat(t.root); err != nil {
				t.add(t.root)
				return false
			}
		}
		t.reread(t.root)
		return true
	}
	if !e.info.IsDir() {
		t.add(e.path)
	}
	if gone {
		t.reread(filepath.Dir(e.path)) // the name may be of another file now
	} else if e.info.IsDir() {
		t.reread(e.path)
	}
	return true
}

// reread compares a directory with what was in it.
func (t *kqueueTree) reread(dir string) {
	before, watched := t.byDir[dir]
	if !watched {
		return
	}
	now, ok := listDir(dir)
	if !ok { // its own directory tells that it is gone
		return
	}
	for name, old := range before {
		if cur := now[name]; cur != nil && os.SameFile(cur.info, old.info) && cur.info.IsDir() == old.info.IsDir() {
			if !cur.info.IsDir() && (!cur.info.ModTime().Equal(old.info.ModTime()) || cur.info.Size() != old.info.Size()) {
				t.add(cur.path)
			}
			old.info = cur.info
			now[name] = old
			continue
		}
		t.forget(old)
		t.add(old.path)
	}
	t.byDir[dir] = now
	for name, e := range now {
		if before[name] == e { // as it was
			continue
		}
		t.add(e.path)
		switch {
		case e.info.IsDir():
			if (t.skip == nil || !t.skip(e.path)) && t.open(e) {
				t.readTree(e.path, true) // a new directory, and what is already in it
			}
		case e.info.Mode().IsRegular():
			t.open(e)
		}
	}
}
