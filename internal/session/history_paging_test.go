package session

import (
	"fmt"
	"testing"
)

func TestHistoryPagingAndRecentSubscription(t *testing.T) {
	m, err := New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snap, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.state(snap.ID)
	s.mu.Lock()
	for i := 1; i <= 450; i++ {
		s.appendLocked(Entry{Type: "message", Role: "user", Text: fmt.Sprint(i)})
	}
	s.mu.Unlock()
	before, err := m.HistoryBefore(snap.ID, 301, 200)
	if err != nil || len(before) != 200 || before[0].Text != "101" || before[199].Text != "300" {
		t.Fatalf("before len=%d err=%v", len(before), err)
	}
	after, err := m.HistoryAfter(snap.ID, 300, 200)
	if err != nil || len(after) != 150 || after[0].Text != "301" || after[149].Text != "450" {
		t.Fatalf("after len=%d err=%v", len(after), err)
	}
	_, stream, closeStream, err := m.SubscribeRecent(snap.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStream()
	if event := <-stream; event.Text != "251" {
		t.Fatalf("first replay = %+v", event)
	}
	if len(stream) != 199 {
		t.Fatalf("replay count = %d", len(stream)+1)
	}
}
