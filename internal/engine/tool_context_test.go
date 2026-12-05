package engine

import (
	"strings"
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

func TestToolHistoryRetainsCallAndResultAcrossTurns(t *testing.T) {
	history := []session.Message{{Role: "user", Text: "read file"}, {Role: "tool", ToolID: "call", ToolName: "read", ToolInput: `{"path":"file"}`, Text: "file contents"}, {Role: "assistant", Text: "done"}}
	msgs, compacted, _, _ := contextMessages(history, "what did it say?", 100000, false)
	if compacted || len(msgs) != 5 {
		t.Fatalf("messages=%#v compacted=%v", msgs, compacted)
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

func TestPruningRequiresMeaningfulSavingsAndKeepsSmallResults(t *testing.T) {
	msgs := []fantasy.Message{{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: "small", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("x", 100)}}}}}
	for i := 0; i < 3; i++ {
		msgs = append(msgs, fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: "recent", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("x", 80000)}}}})
	}
	out := pruneMessages(msgs, 1000, 100)
	if got := out[0].Content[0].(fantasy.ToolResultPart).Output.(fantasy.ToolResultOutputContentText).Text; len(got) != 100 {
		t.Fatal("small output was pruned")
	}
	if got := out[1].Content[0].(fantasy.ToolResultPart).Output.(fantasy.ToolResultOutputContentText).Text; len(got) != 80000 {
		t.Fatal("low savings changed context")
	}
}
