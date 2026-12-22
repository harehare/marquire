package agent

import "sync"

// maxOps is how many ops run at once.
const maxOps = 2

// opRunner keeps an op from being run twice at the same time, and limits how many run.
type opRunner struct {
	mu    sync.Mutex
	busy  map[string]bool
	slots chan struct{}
}

func newOpRunner() *opRunner {
	return &opRunner{busy: map[string]bool{}, slots: make(chan struct{}, maxOps)}
}

// start marks key as being run, and says whether it was not already.
func (r *opRunner) start(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.busy[key] {
		return false
	}
	r.busy[key] = true

	return true
}

func (r *opRunner) done(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.busy, key)
}
