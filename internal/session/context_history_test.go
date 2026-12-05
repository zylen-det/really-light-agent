package session

import (
	"encoding/json"
	"testing"
)

func TestHistoryRestoresOnlyCompletedToolPairs(t *testing.T) {
	s := sessionState{leaf: "6", entries: []Entry{
		{ID: "1", Type: "message", Role: "user", Text: "inspect"},
		{ID: "2", ParentID: "1", Type: "tool_input", Data: json.RawMessage(`{"id":"a","name":"read","input":"{\"path\":\"a.txt\"}"}`)},
		{ID: "3", ParentID: "2", Type: "usage", Role: "assistant"},
		{ID: "4", ParentID: "3", Type: "tool_end", Data: json.RawMessage(`{"type":"tool-result","data":{"tool_call_id":"a","result":{"type":"text","data":{"text":"file content"}}}}`)},
		{ID: "5", ParentID: "4", Type: "tool_input", Data: json.RawMessage(`{"id":"unfinished","name":"command","input":"{}"}`)},
		{ID: "6", ParentID: "5", Type: "message", Role: "assistant", Text: "done"},
	}}
	got := s.messages()
	if len(got) != 3 || got[0].Text != "inspect" || got[1].Role != "tool" || got[1].ToolInput != `{"path":"a.txt"}` || got[1].Text != "file content" || got[2].Text != "done" {
		t.Fatalf("messages = %#v", got)
	}
}
