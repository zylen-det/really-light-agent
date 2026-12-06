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
	if !m.active || !m.toolTimer || !strings.Contains(m.View().Content, turbineFrames[0]) {
		t.Fatal("active turn did not start animation")
	}
	view := m.View()
	thinking := strings.Index(view.Content, turbineFrames[0])
	composer := strings.Index(view.Content, ">>>")
	if thinking < 0 || composer < 0 || thinking > composer {
		t.Fatalf("activity indicator should appear above composer: %q", view.Content)
	}
	if view.Cursor == nil || view.Cursor.Y <= strings.Count(view.Content[:thinking], "\n") {
		t.Fatal("cursor should remain in composer below activity indicator")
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
	if cmd != nil || m.toolTimer || strings.Contains(m.View().Content, turbineFrames[m.animationFrame]) {
		t.Fatal("animation did not stop after turn end")
	}
	m.Update(toolTickMsg{epoch: m.epoch - 1})
	if m.toolTimer {
		t.Fatal("stale tick restarted animation")
	}
}
