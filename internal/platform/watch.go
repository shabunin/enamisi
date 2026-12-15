package platform

import (
	"sync"
	"time"
)

// Watcher reports changes to the files under a directory. It is fed by the kernel where the
// platform has a way to ask (inotify on Linux, kqueue on macOS, ReadDirectoryChangesW on Windows); elsewhere Watch
// reports that it cannot.
type Watcher struct {
	closeOnce sync.Once
	close     func()

	mu      sync.Mutex
	pending map[string]bool
	timer   *time.Timer
	notify  func(paths []string)
	closed  bool
}

// watchQuiet is how long changes are collected before they are reported together: a build or a
// checkout touches many files at once.
const watchQuiet = 200 * time.Millisecond

// add queues a changed path; they are reported together once changes pause.
func (w *Watcher) add(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	if w.pending == nil {
		w.pending = make(map[string]bool)
	}
	w.pending[path] = true
	if w.timer == nil {
		w.timer = time.AfterFunc(watchQuiet, w.flush)
	} else {
		w.timer.Reset(watchQuiet)
	}
}

func (w *Watcher) flush() {
	w.mu.Lock()
	paths := make([]string, 0, len(w.pending))
	for p := range w.pending {
		paths = append(paths, p)
	}
	w.pending = nil
	closed := w.closed
	w.mu.Unlock()
	if !closed && len(paths) > 0 {
		w.notify(paths)
	}
}

// Close stops the watcher. Nothing is reported after it returns.
func (w *Watcher) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.closed = true
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	w.closeOnce.Do(func() {
		if w.close != nil {
			w.close()
		}
	})
}
