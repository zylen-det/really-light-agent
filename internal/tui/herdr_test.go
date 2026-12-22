package tui

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"really-light-agent/internal/session"
)

func TestHerdrStatusTransitions(t *testing.T) {
	var (
		mu    sync.Mutex
		calls [][]string
	)
	reporter := newHerdrReporter("w1:p2", func(_ context.Context, args ...string) error {
		mu.Lock()
		calls = append(calls, append([]string(nil), args...))
		mu.Unlock()
		return nil
	})

	m := New(Options{SessionID: "sess-1", Herdr: reporter})
	m.Init()
	m.Update(eventsMsg{events: []session.Event{{Seq: 1, Type: "message", Role: "user", TurnID: "t1", Text: "hello"}}})
	m.Update(eventsMsg{events: []session.Event{{
		Seq:    2,
		Type:   "permission",
		TurnID: "t1",
		Data:   []byte(`{"id":"perm-1","tool":"bash","description":"run ls"}`),
	}}})
	m.Update(eventsMsg{events: []session.Event{{
		Seq:    3,
		Type:   "permission_result",
		TurnID: "t1",
		Data:   []byte(`{"permissionId":"perm-1"}`),
	}}})
	m.Update(eventsMsg{events: []session.Event{{Seq: 4, Type: "turn_end", TurnID: "t1"}}})

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := len(calls) > 0 && slices.Contains(calls[len(calls)-1], "idle")
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	m.CloseHerdr()

	mu.Lock()
	defer mu.Unlock()
	if len(calls) < 2 {
		t.Fatalf("expected at least 2 herdr calls (report + release), got %v", calls)
	}
	last := calls[len(calls)-1]
	if len(last) < 2 || last[0] != "pane" || last[1] != "release-agent" {
		t.Fatalf("expected release-agent on close, got %v", last)
	}
	// Verify the final state before release-agent was idle with resume args.
	prev := calls[len(calls)-2]
	if !slices.Contains(prev, "idle") || !slices.Contains(prev, "sess-1") {
		t.Fatalf("expected idle report with session id, got %v", prev)
	}
}
