package acp

import (
	"testing"

	"really-light-agent/internal/session"
)

func TestNewerSubscriptionReplacesOldWithoutAcceptingStaleRequest(t *testing.T) {
	c := &Conn{}
	closed := 0
	old := &EventSource{Snapshot: session.Snapshot{ID: "s"}, SubscriptionID: "1", Close: func() { closed++ }}
	current := &EventSource{Snapshot: session.Snapshot{ID: "s"}, SubscriptionID: "2", Close: func() {}}
	stale := &EventSource{Snapshot: session.Snapshot{ID: "s"}, SubscriptionID: "1", Close: func() {}}
	if !c.registerSource(old) || !c.registerSource(current) || closed != 1 {
		t.Fatal("older subscription was not replaced")
	}
	if c.registerSource(stale) {
		t.Fatal("stale subscription replaced the current one")
	}
	c.releaseSource(current)
	if len(c.sources) != 0 {
		t.Fatal("closed subscription was retained")
	}
}
