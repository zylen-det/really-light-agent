package tui

import (
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
	"really-light-agent/internal/session"
)

func TestTurbineLifecycleAndTranscriptCache(t *testing.T) {
	for _, frame := range turbineFrames {
		if runewidth.StringWidth(frame) != 3 {
			t.Fatalf("frame %q is not three cells wide", frame)
		}
	}
	m := New(Options{})
	m.Update(eventsMsg{events: []session.Event{{Type: "message", Role: "user", Text: "hello"}}, epoch: m.epoch})
	if !m.active || !m.toolTimer || !strings.Contains(m.View().Content, turbineFrames[0]+" Thinking") {
		t.Fatal("active turn did not start animation")
	}
	revision := m.transcriptRevision
	if m.transcriptCache == nil {
		t.Fatal("expected cached transcript")
	}
	_, cmd := m.Update(toolTickMsg{epoch: m.epoch})
	if cmd == nil || m.animationFrame != 1 || m.transcriptRevision != revision || m.transcriptCache == nil {
		t.Fatal("animation tick failed to advance or invalidated transcript cache")
	}
	m.Update(eventsMsg{events: []session.Event{{Type: "turn_end"}}, epoch: m.epoch})
	_, cmd = m.Update(toolTickMsg{epoch: m.epoch})
	if cmd != nil || m.toolTimer || strings.Contains(m.View().Content, "Thinking") {
		t.Fatal("animation did not stop after turn end")
	}
	m.Update(toolTickMsg{epoch: m.epoch - 1})
	if m.toolTimer {
		t.Fatal("stale tick restarted animation")
	}
}
