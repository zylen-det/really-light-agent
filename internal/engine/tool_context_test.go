package engine

import (
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

func TestToolHistoryRetainsCallAndResultAcrossTurns(t *testing.T) {
	history := []session.Message{{Role: "user", Text: "read file"}, {Role: "tool", ToolID: "call", ToolName: "read", ToolInput: `{"path":"file"}`, Text: "file contents"}, {Role: "assistant", Text: "done"}}
	msgs, _, _ := buildContextMessages(history, "what did it say?", 0)
	if len(msgs) != 5 {
		t.Fatalf("messages=%#v", msgs)
	}
	call, ok := msgs[1].Content[0].(fantasy.ToolCallPart)
	if !ok || call.ToolCallID != "call" || call.Input != `{"path":"file"}` {
		t.Fatalf("call=%#v", msgs[1])
	}
	result, ok := msgs[2].Content[0].(fantasy.ToolResultPart)
	if !ok || result.ToolCallID != call.ToolCallID || result.Output.(fantasy.ToolResultOutputContentText).Text != "file contents" {
		t.Fatalf("result=%#v", msgs[2])
	}
}
