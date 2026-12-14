package tui

import (
	"really-light-agent/internal/session"
	"strings"
	"testing"
)

func TestCompactCountStatusAndSnapshot(t *testing.T) {
	m := New(Options{SessionID: "s"})
	m.width = 80
	m.height = 24
	m.applyEvent(session.Event{Type: "summary", Seq: 1, Text: "summary", Data: []byte(`{"compactCount":1}`)})
	if !strings.Contains(stripANSI(m.View().Content), "Context —/— (compact 1x)") {
		t.Fatal("missing compact count")
	}
	m.Update(eventsMsg{snapshot: &session.Snapshot{ID: "s", CompactCount: 4}, replace: true})
	if !strings.Contains(stripANSI(m.View().Content), "(compact 4x)") {
		t.Fatal("snapshot count not restored")
	}
	m.applyEvent(session.Event{Type: "summary", Seq: 6, Text: "summary", Data: []byte(`{"compactCount":5}`)})
	if !strings.Contains(stripANSI(m.View().Content), "(compact 5x)") {
		t.Fatal("live count not updated")
	}
}

func TestRepeatedCompactFeedbackStaysInOrder(t *testing.T) {
	m := New(Options{SessionID: "s"})
	for _, text := range []string{"scheduled", "canceled", "scheduled"} {
		m.applyEvent(session.Event{Type: "command", Text: text})
		if got := m.blocks[len(m.blocks)-1].text; got != text {
			t.Fatalf("latest feedback %q, want %q", got, text)
		}
	}
}
