package acp

import "sync"

type closeRegistry struct {
	mu     sync.RWMutex
	closed map[string]bool
}

func (r *closeRegistry) mark(id string) {
	r.mu.Lock()
	if r.closed == nil {
		r.closed = map[string]bool{}
	}
	r.closed[id] = true
	r.mu.Unlock()
}
func (r *closeRegistry) isClosed(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.closed[id]
}
