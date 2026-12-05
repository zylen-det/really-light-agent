package session

import "testing"

func TestHistorySearchDirectionWrapAndCase(t *testing.T) {
	m, err := New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snapshot, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.state(snapshot.ID)
	s.mu.Lock()
	s.appendLocked(Entry{Type: "message", Role: "user", Text: "First Alpha"})
	s.appendLocked(Entry{Type: "usage", Role: "assistant", Text: "alpha hidden"})
	s.appendLocked(Entry{Type: "message", Role: "assistant", Text: "Second ALPHA"})
	s.mu.Unlock()
	for _, test := range []struct {
		from     uint64
		backward bool
		want     uint64
		wrapped  bool
	}{
		{0, false, 1, false}, {1, false, 3, false}, {3, false, 1, true},
		{3, true, 1, false}, {1, true, 3, true},
	} {
		got, wrapped, err := m.SearchHistory(snapshot.ID, "alpha", test.from, test.backward)
		if err != nil || got != test.want || wrapped != test.wrapped {
			t.Fatalf("search %+v = %d %v %v", test, got, wrapped, err)
		}
	}
	got, _, err := m.SearchHistory(snapshot.ID, "not found", 0, false)
	if err != nil || got != 0 {
		t.Fatalf("missing search = %d, %v", got, err)
	}
}
