package tui

import (
	"really-light-agent/internal/session"
	"strings"
	"testing"
)

func TestResumeUsesSnapshotContextAndClearsStaleUsage(t *testing.T) {
	m := New(Options{SessionID: "s"})
	m.width, m.height = 80, 24
	m.Update(eventsMsg{replace: true, snapshot: &session.Snapshot{ID: "s", Model: "local/a", ContextUsageKnown: true, ContextUsage: []byte(`{"context_used":12345,"context_max":65536}`)}})
	if got := stripANSI(m.View().Content); !strings.Contains(got, "Context 12.3k/65.5k") {
		t.Fatalf("restored view: %s", got)
	}
	m.Update(eventsMsg{replace: true, snapshot: &session.Snapshot{ID: "s", Model: "local/b", ContextUsageKnown: true}})
	if m.metrics.usedKnown {
		t.Fatal("stale usage after model switch")
	}
	m.applyEvent(session.Event{Type: "usage", Data: []byte(`{"context_used":500,"usage_model":"local/a"}`)})
	if m.metrics.usedKnown {
		t.Fatal("previous model usage changed current status")
	}
}

func TestResumeRestoresSessionCacheRate(t *testing.T) {
	m := New(Options{SessionID: "s"})
	m.width, m.height = 80, 24
	m.Update(eventsMsg{replace: true, snapshot: &session.Snapshot{ID: "s", Model: "local/a", ContextUsageKnown: true, ContextUsage: []byte(`{"context_used":12345,"context_max":65536,"cache_read":8000,"cache_write":1000,"input":1000,"cache_known":true}`)}})
	if got := stripANSI(m.View().Content); !strings.Contains(got, "Cache 80%") {
		t.Fatalf("restored cache rate missing: %s", got)
	}
	// Switching models resets session-level cache counters.
	m.Update(eventsMsg{replace: true, snapshot: &session.Snapshot{ID: "s", Model: "local/b", ContextUsageKnown: true}})
	if m.metrics.cacheKnown || m.metrics.cacheRead != 0 {
		t.Fatal("stale cache counters after model switch")
	}
	if got := stripANSI(m.View().Content); strings.Contains(got, "Cache") {
		t.Fatalf("cache rate should disappear: %s", got)
	}
}
