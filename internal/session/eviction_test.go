package session

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func waitIdle(t *testing.T, m *Manager, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := m.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if !snap.Active && snap.Queued == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("session %s did not become idle", id)
}

func TestEvictionBoundReloadAndFork(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, &testRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.SetMaxResident(3)

	var evictedMu sync.Mutex
	var evicted []string
	m.OnEvict(func(id string) {
		evictedMu.Lock()
		evicted = append(evicted, id)
		evictedMu.Unlock()
	})

	ids := make([]string, 0, 8)
	for i := 0; i < 6; i++ {
		s, err := m.Create(root, "m", "low")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Submit(s.ID, "", fmt.Sprintf("hello %d", i), ""); err != nil {
			t.Fatal(err)
		}
		waitIdle(t, m, s.ID)
		ids = append(ids, s.ID)
	}
	// Also create a fork from the first (already evicted) session.
	forked, err := m.Fork(ids[0], "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Submit(forked.ID, "", "after fork", ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, m, forked.ID)
	ids = append(ids, forked.ID)

	if got := m.ResidentCount(); got > 3 {
		t.Fatalf("ResidentCount() = %d, want <= 3", got)
	}

	evictedMu.Lock()
	evictedCount := len(evicted)
	evictedMu.Unlock()
	if evictedCount < 4 {
		t.Fatalf("expected at least 4 evictions, got %d (%v)", evictedCount, evicted)
	}

	// Evicted sessions must have closed history FDs and cleared entries.
	for _, id := range ids[:3] {
		s, err := m.state(id)
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		hasFile := s.file != nil
		hasEntries := s.entries != nil
		s.mu.Unlock()
		if hasFile || hasEntries {
			t.Fatalf("evicted session %s still holds file=%v entries=%v", id, hasFile, hasEntries)
		}
	}

	// List still returns all 7 sessions with metadata.
	list, err := m.List(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != len(ids) {
		t.Fatalf("List() len = %d, want %d", len(list), len(ids))
	}

	// Reopening and prompting an evicted session transparently reloads history.
	if _, err := m.Submit(ids[0], "", "resumed prompt", ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, m, ids[0])
	hist, err := m.History(ids[0], 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) < 4 {
		t.Fatalf("expected intact history + resumed turn for %s, got %d entries", ids[0], len(hist))
	}

	// Startup on existing root must not load resident FDs or entries.
	m2, err := New(root, &testRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if got := m2.ResidentCount(); got != 0 {
		t.Fatalf("startup ResidentCount() = %d, want 0", got)
	}
	list2, err := m2.List(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list2) != len(ids) {
		t.Fatalf("startup List() len = %d, want %d", len(list2), len(ids))
	}
	if got := m2.ResidentCount(); got != 0 {
		t.Fatalf("List() must not mark sessions resident, got %d", got)
	}
}

func TestEvictionSkipsActiveSessionsAndCatchesUp(t *testing.T) {
	root := t.TempDir()
	gate := &gateRunner{
		started: make(chan struct{}, 4),
		release: make(chan struct{}),
	}
	m, err := New(root, gate)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.SetMaxResident(2)

	// 1. Session with a running turn.
	busySnap, err := m.Create(root, "m", "low")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Submit(busySnap.ID, "", "run", ""); err != nil {
		t.Fatal(err)
	}
	<-gate.started

	// 2. Session with an active subscriber.
	subSnap, err := m.Create(root, "m", "low")
	if err != nil {
		t.Fatal(err)
	}
	_, _, unsub, err := m.Subscribe(subSnap.ID, 0)
	if err != nil {
		t.Fatal(err)
	}

	// 3. Session with a running background command.
	bgSnap, err := m.Create(root, "m", "low")
	if err != nil {
		t.Fatal(err)
	}
	bg, err := m.StartBackground(bgSnap.ID, "sleep 5")
	if err != nil {
		t.Fatal(err)
	}

	// Create 4 more idle sessions; the 3 active ones must remain resident.
	for i := 0; i < 4; i++ {
		s, err := m.Create(root, "m", "low")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Submit(s.ID, "", "idle", ""); err != nil {
			t.Fatal(err)
		}
	}

	for _, protectedID := range []string{busySnap.ID, subSnap.ID, bgSnap.ID} {
		s, err := m.state(protectedID)
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		res := s.resident
		m.mu.Unlock()
		if !res {
			t.Fatalf("protected session %s was evicted while active", protectedID)
		}
	}

	// Clean up active state and verify eviction catches up to bound (2).
	close(gate.release)
	waitIdle(t, m, busySnap.ID)
	unsub()
	_ = m.KillBackground(bgSnap.ID, bg.ID)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if m.ResidentCount() <= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := m.ResidentCount(); got > 2 {
		t.Fatalf("ResidentCount() after active sessions became idle = %d, want <= 2", got)
	}
}

func TestEvictionConcurrencySafe(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, &testRunner{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.SetMaxResident(2)

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				s, err := m.Create(root, "m", "low")
				if err != nil {
					t.Errorf("Create: %v", err)
					return
				}
				if _, err := m.Submit(s.ID, "", fmt.Sprintf("w%d-%d", worker, i), ""); err != nil {
					t.Errorf("Submit: %v", err)
					return
				}
				_, _, unsub, err := m.Subscribe(s.ID, 0)
				if err == nil {
					unsub()
				}
				if i%2 == 0 {
					f, err := m.Fork(s.ID, "")
					if err == nil {
						_ = m.Delete(f.ID)
					}
				}
			}
		}(g)
	}
	wg.Wait()
	if got := m.ResidentCount(); got > 2 {
		t.Fatalf("ResidentCount() = %d, want <= 2", got)
	}
}
