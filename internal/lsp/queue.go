package lsp

import (
	"errors"
	"io"
	"sync"
)

// queue holds what is yet to be written to the server, so that nobody has to wait for it to read.
type queue struct {
	mu     sync.Mutex
	more   *sync.Cond
	list   [][]byte
	size   int
	closed bool
}

// mostQueued is how many bytes may wait before the server is taken to be stuck.
const mostQueued = 64 << 20

var errStuck = errors.New("the language server does not respond")

func newQueue() *queue {
	q := &queue{}
	q.more = sync.NewCond(&q.mu)
	return q
}

func (q *queue) put(b []byte) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case q.closed:
		return ErrNotRunning
	case q.size+len(b) > mostQueued:
		return errStuck
	}
	q.list = append(q.list, b)
	q.size += len(b)
	q.more.Signal()
	return nil
}

func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.more.Signal()
	q.mu.Unlock()
}

// copyTo writes what there is, and will be, to w until the queue is closed.
func (q *queue) copyTo(w io.Writer) error {
	for {
		q.mu.Lock()
		for len(q.list) == 0 && !q.closed {
			q.more.Wait()
		}
		if q.closed {
			q.mu.Unlock()
			return nil
		}
		b := q.list[0]
		q.list = q.list[1:]
		q.size -= len(b)
		q.mu.Unlock()
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
}
