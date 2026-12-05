package tui

import (
	"really-light-agent/internal/session"
	"testing"
)

func TestAssistantSegmentsStayAroundToolsLiveAndReplay(t *testing.T) {
	data := []byte(`{"segment":true}`)
	message1 := session.Event{Seq: 2, Type: "message", Role: "assistant", TurnID: "t", Text: "before", Data: data}
	tool := session.Event{Seq: 3, Type: "tool_start", TurnID: "t", Text: "command", Data: []byte(`{"id":"one","name":"command"}`)}
	message2 := session.Event{Seq: 5, Type: "message", Role: "assistant", TurnID: "t", Text: "after", Data: data}
	check := func(m *Model) {
		t.Helper()
		if len(m.blocks) != 3 || m.blocks[0].text != "before" || m.blocks[1].kind != blockTool || m.blocks[2].text != "after" {
			t.Fatalf("block order: %+v", m.blocks)
		}
	}
	live := New(Options{})
	live.applyEvent(session.Event{Type: "delta", TurnID: "t", Text: "before"})
	live.applyEvent(message1)
	live.applyEvent(tool)
	live.applyEvent(session.Event{Type: "delta", TurnID: "t", Text: "after"})
	live.applyEvent(message2)
	check(live)
	replay := New(Options{})
	replay.applyEvent(message1)
	replay.applyEvent(tool)
	replay.applyEvent(message2)
	check(replay)
}
