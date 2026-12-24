package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCompactCountPersistsAndTracksBranches(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := m.Create(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.state(snap.ID)
	s.mu.Lock()
	s.appendLocked(Entry{ID: "prompt", Type: "message", Role: "user", Text: "hello"})
	s.appendLocked(Entry{ID: "first", Type: "summary", Role: "assistant", Text: "[context-summary digest=one] summary"})
	s.appendLocked(Entry{ID: "second", Type: "summary", Role: "assistant", Text: "[context-summary digest=two] summary"})
	s.mu.Unlock()
	got, err := m.Get(snap.ID)
	if err != nil || got.CompactCount != 2 {
		t.Fatalf("count=%d err=%v", got.CompactCount, err)
	}
	if err = m.Switch(snap.ID, "first"); err != nil {
		t.Fatal(err)
	}
	got, _ = m.Get(snap.ID)
	if got.CompactCount != 1 {
		t.Fatalf("branch count=%d", got.CompactCount)
	}
	fork, err := m.Fork(snap.ID, "first")
	if err != nil || fork.CompactCount != 1 {
		t.Fatalf("fork count=%d err=%v", fork.CompactCount, err)
	}
	m.Close()
	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	got, err = m.Get(snap.ID)
	if err != nil || got.CompactCount != 1 {
		t.Fatalf("restored count=%d err=%v", got.CompactCount, err)
	}
}

func TestLegacyCompactCountMigration(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "saved")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	entries := []Entry{{ID: "a", Type: "message", Role: "user", Text: "hello"}, {ID: "b", ParentID: "a", Type: "summary", Role: "assistant", Text: "[context-summary digest=one] summary"}}
	f, err := os.Create(filepath.Join(dir, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range entries {
		entries[i].Seq = uint64(i + 1)
		if err = json.NewEncoder(f).Encode(entries[i]); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	meta, _ := json.Marshal(sessionMeta{ID: "saved", Leaf: "b", Seq: 2, EventSeq: 2})
	if err = os.WriteFile(filepath.Join(dir, "session.json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snap, _, _, closeFn, err := m.SubscribeWindow("saved", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	if snap.CompactCount != 1 {
		t.Fatalf("legacy count=%d", snap.CompactCount)
	}
	state, _ := m.state("saved")
	if state.entries != nil {
		t.Fatal("migration kept history in memory")
	}
}

func TestCompactionSummaryRetainsUncoveredHistory(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snap, err := m.Create(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.state(snap.ID)
	s.mu.Lock()
	s.appendLocked(Entry{Type: "message", Role: "user", Text: "old"})
	s.appendLocked(Entry{Type: "message", Role: "assistant", Text: "old answer"})
	s.appendLocked(Entry{Type: "message", Role: "user", Text: "keep this"})
	s.appendLocked(Entry{Type: "summary", Role: "assistant", Text: "[context-summary digest=test] summary", Data: json.RawMessage(`{"covered_seq":2}`)})
	s.appendLocked(Entry{Type: "message", Role: "assistant", Text: "recent answer"})
	msgs := s.messages()
	s.mu.Unlock()
	if len(msgs) != 3 || msgs[0].Role != "user" || !msgs[0].Summary || msgs[0].Seq != 2 || msgs[1].Text != "keep this" || msgs[2].Text != "recent answer" {
		t.Fatalf("context=%+v", msgs)
	}
	entries, err := m.History(snap.ID, 0, 100)
	if err != nil || len(entries) != 5 {
		t.Fatalf("raw history entries=%d err=%v", len(entries), err)
	}
	got, _ := m.Get(snap.ID)
	if got.CompactCount != 1 {
		t.Fatalf("count=%d", got.CompactCount)
	}
}
