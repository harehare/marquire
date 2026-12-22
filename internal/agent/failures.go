package agent

import "sync"

// failures remembers the last failure of each of a set of repeated tasks, so that a steady one
// is logged once.
type failures struct {
	mu   sync.Mutex
	last map[string]string
}

// news records that the task key failed with message, and says whether that differs from before.
func (f *failures) news(key, message string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	if old, ok := f.last[key]; ok && old == message {
		return false
	}

	if f.last == nil {
		f.last = map[string]string{}
	}
	f.last[key] = message

	return true
}

// clear records that the task key succeeded.
func (f *failures) clear(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	delete(f.last, key)
}
