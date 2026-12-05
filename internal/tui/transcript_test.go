package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

func TestTranscriptMergesDeltasIntoCanonicalAssistantMessage(t *testing.T) {
	m := New(Options{})
	turn := "turn-1"
	for _, event := range []session.Event{
		{Seq: 1, Type: "message", Role: "user", TurnID: turn, Text: "inspect the file"},
		{Seq: 2, Type: "delta", TurnID: turn, Text: "hello "},
		{Seq: 3, Type: "delta", TurnID: turn, Text: "world"},
		{Seq: 4, Type: "message", Role: "assistant", TurnID: turn, Text: "hello world"},
		{Seq: 5, Type: "turn_end", TurnID: turn},
	} {
		m.applyEvent(event)
	}
	if len(m.blocks) != 2 {
		t.Fatalf("blocks=%+v", m.blocks)
	}
	if m.blocks[0].kind != blockUser || m.blocks[0].text != "inspect the file" {
		t.Fatalf("user block=%+v", m.blocks[0])
	}
	if m.blocks[1].kind != blockAssistant || m.blocks[1].text != "hello world" || m.blocks[1].streaming {
		t.Fatalf("assistant block=%+v", m.blocks[1])
	}
	rows := strings.Join(m.transcriptRows(80), "\n")
	if strings.Count(rows, "hello world") != 1 {
		t.Fatalf("assistant rendered more than once: %q", rows)
	}
}

func TestTranscriptUsesStreamingIdentityWhenTurnIDIsMissing(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Seq: 20, Type: "delta", Text: "first "})
	m.applyEvent(session.Event{Seq: 21, Type: "delta", Text: "turn"})
	m.applyEvent(session.Event{Seq: 22, Type: "message", Role: "assistant", Text: "first turn"})
	if len(m.blocks) != 1 || m.blocks[0].text != "first turn" {
		t.Fatalf("missing-turn identity produced duplicate blocks=%+v", m.blocks)
	}
}

func TestTranscriptKeepsToolBoundaryWithoutCanonicalDuplicate(t *testing.T) {
	m := New(Options{})
	turn := "turn-with-tool"
	m.applyEvent(session.Event{Seq: 30, Type: "delta", TurnID: turn, Text: "before "})
	m.applyEvent(session.Event{Seq: 31, Type: "tool_start", TurnID: turn, Text: "read", Data: []byte(`{"id":"call","name":"read"}`)})
	m.applyEvent(session.Event{Seq: 32, Type: "delta", TurnID: turn, Text: "after"})
	m.applyEvent(session.Event{Seq: 33, Type: "message", Role: "assistant", TurnID: turn, Text: "before after"})
	if len(m.blocks) != 3 {
		t.Fatalf("blocks=%+v", m.blocks)
	}
	if m.blocks[0].kind != blockAssistant || m.blocks[0].text != "before " || m.blocks[0].streaming {
		t.Fatalf("before block=%+v", m.blocks[0])
	}
	if m.blocks[1].kind != blockTool || m.blocks[1].toolState != "running" {
		t.Fatalf("tool block=%+v", m.blocks[1])
	}
	if m.blocks[2].kind != blockAssistant || m.blocks[2].text != "after" || m.blocks[2].streaming {
		t.Fatalf("after block=%+v", m.blocks[2])
	}
}

func TestTranscriptDeduplicatesEventSequenceAndCollapsesTool(t *testing.T) {
	m := New(Options{})
	start := session.Event{Seq: 10, Type: "tool_start", TurnID: "turn-2", Text: "read", Data: []byte(`{"id":"call-1","name":"read"}`)}
	m.applyEvent(start)
	m.applyEvent(start)
	if len(m.blocks) != 1 {
		t.Fatalf("duplicate tool blocks=%+v", m.blocks)
	}
	m.applyEvent(session.Event{Seq: 11, Type: "tool_end", TurnID: "turn-2", Data: []byte(`{"id":"call-1","output":"README.md"}`)})
	if m.blocks[0].toolState != "done" {
		t.Fatalf("tool state=%q", m.blocks[0].toolState)
	}
	if !m.toggleLastTool() || !m.blocks[0].expanded {
		t.Fatalf("tool did not expand: %+v", m.blocks[0])
	}
	rows := strings.Join(m.transcriptRows(80), "\n")
	if !strings.Contains(rows, "read") || !strings.Contains(rows, "README.md") {
		t.Fatalf("tool block missing from rows: %q", rows)
	}
}

func TestTranscriptResizeAndMultilineComposerStayBounded(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Seq: 1, Type: "message", Role: "user", TurnID: "turn", Text: strings.Repeat("東京 ", 12)})
	m.applyEvent(session.Event{Seq: 2, Type: "message", Role: "assistant", TurnID: "turn", Text: "```go\nfmt.Println(\"narrow\")\n```"})
	m.input = strings.Repeat("貼上 ", 20)
	for _, size := range []tea.WindowSizeMsg{{Width: 32, Height: 12}, {Width: 10, Height: 4}} {
		m.Update(size)
		view := m.View()
		if view.Content == "" {
			t.Fatalf("empty view at %dx%d", size.Width, size.Height)
		}
		if view.Cursor == nil || view.Cursor.X < 0 || view.Cursor.X >= maxInt(10, size.Width) {
			t.Fatalf("cursor out of bounds at %dx%d: %+v", size.Width, size.Height, view.Cursor)
		}
	}
}

func TestMessagePaddingLeavesSystemBlocksUnchanged(t *testing.T) {
	user := renderMessageBlock(messageBlock{kind: blockUser, text: "hello"}, 30)
	assistant := renderMessageBlock(messageBlock{kind: blockAssistant, text: "reply"}, 30)
	tool := renderMessageBlock(messageBlock{kind: blockTool, toolName: "read"}, 30)
	if len(user) != 3 || !strings.HasPrefix(stripANSI(user[1]), "  › hello") {
		t.Fatalf("user rows: %q", user)
	}
	if len(assistant) != 3 || stripANSI(assistant[1]) != "  reply" {
		t.Fatalf("assistant rows: %q", assistant)
	}
	if len(tool) != 1 || !strings.HasPrefix(stripANSI(tool[0]), "▸ read") {
		t.Fatalf("tool rows: %q", tool)
	}
}

func TestToolClickExpandsSelectedCallWithIndentedJSON(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Seq: 1, Type: "tool_start", TurnID: "a", Text: "read", Data: []byte(`{"id":"one","name":"read"}`)})
	m.applyEvent(session.Event{Seq: 2, Type: "tool_end", TurnID: "a", Data: []byte(`{"id":"one","output":{"nested":{"value":42}}}`)})
	m.applyEvent(session.Event{Seq: 3, Type: "tool_start", TurnID: "b", Text: "grep", Data: []byte(`{"id":"two","name":"grep"}`)})
	m.View()
	row := -1
	for y, key := range m.toolClickRows {
		if key == m.blocks[0].key {
			row = y
		}
	}
	if row < 0 {
		t.Fatal("first tool not visible")
	}
	m.Update(tea.MouseClickMsg{X: 1, Y: row, Button: tea.MouseLeft})
	if !m.blocks[0].expanded || m.blocks[1].expanded {
		t.Fatal("clicked wrong tool")
	}
	rendered := stripANSI(strings.Join(m.transcriptRows(m.contentWidth()), "\n"))
	if !strings.Contains(rendered, "\n      \"nested\": {") {
		t.Fatalf("JSON indentation missing: %q", rendered)
	}
	m.View()
	for y, key := range m.toolClickRows {
		if key == m.blocks[0].key {
			row = y
		}
	}
	m.Update(tea.MouseClickMsg{X: 1, Y: row, Button: tea.MouseLeft})
	if m.blocks[0].expanded {
		t.Fatal("second click did not collapse")
	}
}

func TestErrorsRemainInTranscriptInOrder(t *testing.T) {
	m := New(Options{})
	m.Update(eventsMsg{events: []session.Event{{Seq: 1, Type: "message", Role: "user", Text: "first"}}})
	m.Update(eventsMsg{err: fmt.Errorf("request failed"), epoch: m.epoch})
	m.Update(eventsMsg{events: []session.Event{{Seq: 2, Type: "message", Role: "assistant", Text: "after"}}})
	if len(m.blocks) != 3 || m.blocks[0].text != "first" || m.blocks[1].kind != blockError || m.blocks[1].text != "request failed" || m.blocks[2].text != "after" {
		t.Fatalf("blocks: %+v", m.blocks)
	}
}

func TestRepeatedReconnectErrorsDoNotFloodTranscript(t *testing.T) {
	m := New(Options{})
	m.Update(listenErrorMsg{err: fmt.Errorf("disconnected"), epoch: m.epoch})
	m.Update(reconnectMsg{err: fmt.Errorf("retry failed"), epoch: m.epoch})
	m.Update(reconnectMsg{err: fmt.Errorf("retry failed"), epoch: m.epoch})
	if len(m.blocks) != 1 || m.blocks[0].text != "disconnected" {
		t.Fatalf("blocks: %+v", m.blocks)
	}
}
