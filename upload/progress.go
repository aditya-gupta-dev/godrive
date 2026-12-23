package upload

import "sync"

// Progress is the state of a running upload.
type Progress struct {
	Total, Sent      int64 // bytes
	Files, FilesDone int
	Name             string // the file being sent now
	Retrying         bool   // the connection dropped and is being retried
}

// tracker combines per-file progress into one Progress. The HTTP transport
// reads files from its own goroutine, hence the lock.
type tracker struct {
	mu       sync.Mutex
	p        Progress
	finished int64 // bytes in files that are done
	notify   func(Progress)
}

func (t *tracker) update(fn func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	fn()
	if t.notify != nil {
		t.notify(t.p)
	}
}

func (t *tracker) begin(name string) { t.update(func() { t.p.Name = name }) }
func (t *tracker) retrying()         { t.update(func() { t.p.Retrying = true }) }

func (t *tracker) sent(n int64) {
	t.update(func() { t.p.Sent, t.p.Retrying = t.finished+n, false })
}

func (t *tracker) end(size int64, ok bool) {
	t.update(func() {
		if ok {
			t.finished += size
			t.p.FilesDone++
		} else {
			t.p.Total -= size
		}
		t.p.Sent, t.p.Retrying = t.finished, false
	})
}
