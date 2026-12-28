package tools

import (
	"container/list"
	"sync"
)

const (
	maxSessionSnapshotEntries = 64
	maxSessionSnapshotBytes   = 4 << 20 // 4 MiB per session
	maxSnapshotFileBytes      = 1 << 20 // 1 MiB max per cached file snapshot
)

type snapshotKey struct {
	path string
	rev  string
}

type snapshotEntry struct {
	key     snapshotKey
	content string
}

// snapshotRegistry stores bounded per-session file snapshots keyed by (path, revision).
// Evicts least-recently-used entries when entry count or total bytes exceed caps.
type snapshotRegistry struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int
	totalBytes int
	order      *list.List // front = MRU, back = LRU
	entries    map[snapshotKey]*list.Element
}

func newSnapshotRegistry(maxEntries, maxBytes int) *snapshotRegistry {
	return &snapshotRegistry{
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		order:      list.New(),
		entries:    make(map[snapshotKey]*list.Element),
	}
}

func (r *snapshotRegistry) put(path, rev, content string) {
	if r == nil || path == "" || rev == "" || len(content) > maxSnapshotFileBytes {
		return
	}
	key := snapshotKey{path: path, rev: rev}
	r.mu.Lock()
	defer r.mu.Unlock()
	if el, ok := r.entries[key]; ok {
		r.order.MoveToFront(el)
		return
	}
	el := r.order.PushFront(&snapshotEntry{key: key, content: content})
	r.entries[key] = el
	r.totalBytes += len(content)
	for (r.maxEntries > 0 && r.order.Len() > r.maxEntries) || (r.maxBytes > 0 && r.totalBytes > r.maxBytes) {
		oldest := r.order.Back()
		if oldest == nil {
			break
		}
		ent := oldest.Value.(*snapshotEntry)
		r.order.Remove(oldest)
		delete(r.entries, ent.key)
		r.totalBytes -= len(ent.content)
	}
}

func (r *snapshotRegistry) get(path, rev string) (string, bool) {
	if r == nil || path == "" || rev == "" {
		return "", false
	}
	key := snapshotKey{path: path, rev: rev}
	r.mu.Lock()
	defer r.mu.Unlock()
	el, ok := r.entries[key]
	if !ok {
		return "", false
	}
	r.order.MoveToFront(el)
	return el.Value.(*snapshotEntry).content, true
}
