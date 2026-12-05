package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

func TestToolInputOutputAndClickBody(t *testing.T) {
	m := New(Options{})
	m.width, m.height = 90, 35
	m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Data: []byte(`{"id":"one","name":"command"}`)})
	m.applyEvent(session.Event{Type: "tool_input", TurnID: "t", Data: []byte(`{"id":"one","name":"command","input":"{\"command\":\"echo a very long command and more details\",\"extra\":\"complete value\"}"}`)})
	m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Data: []byte(`{"id":"two","name":"read"}`)})
	m.applyEvent(session.Event{Type: "tool_end", TurnID: "t", Data: []byte(`{"type":"tool-result","data":{"tool_call_id":"one","tool_name":"command","result":{"type":"text","data":{"text":"full output"}}}}`)})
	if m.blocks[0].toolState != "done" || m.blocks[1].toolState != "running" {
		t.Fatalf("wrong tool completed: %+v", m.blocks)
	}
	rows := renderToolBlock(m.blocks[0], 38)
	if len(rows) != 1 || !strings.Contains(stripANSI(rows[0]), "echo a very") || !strings.Contains(stripANSI(rows[0]), "…") {
		t.Fatalf("collapsed = %q", rows)
	}
	m.View()
	row := -1
	for y, key := range m.toolClickRows {
		if key == m.blocks[0].key {
			row = y
			break
		}
	}
	if row < 0 {
		t.Fatal("tool header not visible")
	}
	m.Update(tea.MouseClickMsg{X: 1, Y: row, Button: tea.MouseLeft})
	text := stripANSI(strings.Join(m.transcriptRows(m.contentWidth()), "\n"))
	if !strings.Contains(text, "complete value") || !strings.Contains(text, "full output") {
		t.Fatalf("expanded = %q", text)
	}
	m.View()
	body := -1
	for y, key := range m.toolClickRows {
		if key == m.blocks[0].key && y > row {
			body = y
			break
		}
	}
	if body < 0 {
		t.Fatal("tool body not clickable")
	}
	m.Update(tea.MouseClickMsg{X: 1, Y: body, Button: tea.MouseLeft})
	if m.blocks[0].expanded {
		t.Fatal("body click did not collapse")
	}
}

func TestTerminalToolLayoutAndElapsed(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(72 * time.Second)
	m := New(Options{})
	m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Timestamp: &start, Data: []byte(`{"id":"one","name":"command"}`)})
	m.applyEvent(session.Event{Type: "tool_input", TurnID: "t", Data: []byte(`{"id":"one","name":"command","input":"{\"command\":\"printf hello\",\"extra\":\"value\"}"}`)})
	if !m.hasRunningToolTimer() || toolElapsed(m.blocks[0], start.Add(5*time.Second)) != "5s" {
		t.Fatal("running timer did not advance")
	}
	m.applyEvent(session.Event{Type: "tool_end", TurnID: "t", Timestamp: &end, Data: []byte(`{"id":"one","output":"hello"}`)})
	if m.hasRunningToolTimer() || toolElapsed(m.blocks[0], end.Add(time.Hour)) != "1m 12s" {
		t.Fatal("completed timer did not stop")
	}
	m.blocks[0].expanded = true
	lines := renderToolBlock(m.blocks[0], 60)
	view := stripANSI(strings.Join(lines, "\n"))
	if !strings.HasSuffix(stripANSI(lines[0]), "done · 1m 12s") || !strings.Contains(view, "› printf hello") || !strings.Contains(view, "extra: value") || strings.Contains(view, "Input") || strings.Contains(view, "Output") {
		t.Fatalf("view = %q", view)
	}
}

func TestLegacyCommandInputFromPermission(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Data: []byte(`{"id":"one","name":"command"}`)})
	m.applyEvent(session.Event{Type: "permission", TurnID: "t", Data: []byte(`{"id":"p","tool":"Run command in .: git status --short && echo done"}`)})
	m.applyEvent(session.Event{Type: "tool_end", TurnID: "t", Data: []byte(`{"id":"one","output":"ok"}`)})
	if got := toolInputSummary(m.blocks[0].input); got != "git status --short && echo done" {
		t.Fatalf("command = %q", got)
	}
	m.blocks[0].expanded = true
	if view := stripANSI(strings.Join(renderToolBlock(m.blocks[0], 100), "\n")); !strings.Contains(view, "git status --short") {
		t.Fatalf("view = %q", view)
	}
}

func TestLegacyConcurrentCommandsNotGuessed(t *testing.T) {
	m := New(Options{})
	for _, id := range []string{"one", "two"} {
		data := []byte(`{"id":"` + id + `","name":"command"}`)
		m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Data: data})
	}
	m.applyEvent(session.Event{Type: "permission", TurnID: "t", Data: []byte(`{"id":"p","tool":"Run command in .: git status"}`)})
	if m.blocks[0].input != "" || m.blocks[1].input != "" {
		t.Fatal("ambiguous command was assigned")
	}
}
