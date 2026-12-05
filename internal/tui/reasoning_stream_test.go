package tui

import (
	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
	"strings"
	"testing"
	"time"
)

func TestReasoningStreamsAndCanBeToggledAfterReplay(t *testing.T) {
	m := New(Options{})
	m.width, m.height = 80, 25
	data := []byte(`{"id":"1"}`)
	m.applyEvent(session.Event{Type: "reasoning_start", TurnID: "turn", Data: data, Seq: 1})
	m.applyEvent(session.Event{Type: "reasoning_delta", TurnID: "turn", Data: data, Text: "first ", Seq: 2})
	m.View()
	var y int
	found := false
	for row, key := range m.toolClickRows {
		if key == m.blocks[0].key {
			y = row
			found = true
			break
		}
	}
	if !found {
		t.Fatal("reasoning not clickable")
	}
	m.Update(tea.MouseClickMsg{X: 1, Y: y, Button: tea.MouseLeft})
	m.applyEvent(session.Event{Type: "reasoning_delta", TurnID: "turn", Data: data, Text: "second", Seq: 3})
	view := stripANSI(strings.Join(m.transcriptRows(m.contentWidth()), "\n"))
	if !strings.Contains(view, "first second") || !strings.Contains(view, "thinking") {
		t.Fatalf("streaming display: %s", view)
	}
	m.applyEvent(session.Event{Type: "reasoning_end", TurnID: "turn", Data: data, Text: "first second", Seq: 4})
	if m.blocks[0].text != "first second" || m.blocks[0].streaming {
		t.Fatalf("completed block: %+v", m.blocks[0])
	}
	m.View()
	for row, key := range m.toolClickRows {
		if key == m.blocks[0].key && row > y {
			m.Update(tea.MouseClickMsg{X: 1, Y: row, Button: tea.MouseLeft})
			break
		}
	}
	if m.blocks[0].expanded {
		t.Fatal("body click did not close reasoning")
	}
	replay := New(Options{})
	replay.applyEvent(session.Event{Type: "reasoning_end", TurnID: "turn", Data: data, Text: "first second", Seq: 4})
	if len(replay.blocks) != 1 || replay.blocks[0].text != "first second" || replay.blocks[0].expanded {
		t.Fatalf("replay: %+v", replay.blocks)
	}
}

func TestReasoningTimingTokensAndReplay(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(72 * time.Second)
	data := []byte(`{"id":"1"}`)
	m := New(Options{})
	m.applyEvent(session.Event{Type: "reasoning_start", TurnID: "turn", Data: data, Timestamp: &start})
	m.applyEvent(session.Event{Type: "reasoning_delta", TurnID: "turn", Data: data, Text: "some reasoning in progress"})
	if !m.hasRunningToolTimer() || toolElapsed(m.blocks[0], start.Add(5*time.Second)) != "5s" {
		t.Fatal("reasoning timer not running")
	}
	if got := stripANSI(renderReasoningBlock(m.blocks[0], 80)[0]); !strings.Contains(got, "~") || !strings.Contains(got, "tokens") {
		t.Fatalf("estimate missing: %q", got)
	}
	finished := session.Event{Type: "reasoning_end", TurnID: "turn", Text: "some reasoning in progress", Timestamp: &end, Data: []byte(`{"id":"1","startedAt":"2026-01-01T00:00:00Z","endedAt":"2026-01-01T00:01:12Z"}`)}
	m.applyEvent(finished)
	m.applyEvent(session.Event{Type: "reasoning_usage", TurnID: "turn", Data: []byte(`{"id":"1","tokens":42}`)})
	if m.hasRunningToolTimer() {
		t.Fatal("reasoning timer still running")
	}
	header := stripANSI(renderReasoningBlock(m.blocks[0], 80)[0])
	if !strings.Contains(header, "42 tokens · done · 1m 12s") {
		t.Fatalf("completed header=%q", header)
	}
	replay := New(Options{})
	replay.applyEvent(finished)
	replay.applyEvent(session.Event{Type: "reasoning_usage", TurnID: "turn", Data: []byte(`{"id":"1","tokens":42}`)})
	if got := stripANSI(renderReasoningBlock(replay.blocks[0], 80)[0]); !strings.Contains(got, "42 tokens · done · 1m 12s") {
		t.Fatalf("replay header=%q", got)
	}
}
