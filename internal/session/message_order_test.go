package session

import (
	"context"
	"encoding/json"
	"testing"
)

type segmentedRunner struct{}

func (segmentedRunner) Run(_ context.Context, _ Request, emit func(Event)) error {
	emit(Event{Type: "delta", Text: "I will inspect."})
	emit(Event{Type: "reasoning_start", Data: json.RawMessage(`{"id":"1"}`)})
	emit(Event{Type: "reasoning_end", Text: "think", Data: json.RawMessage(`{"id":"1"}`)})
	emit(Event{Type: "tool_start", Text: "command", Data: json.RawMessage(`{"id":"call","name":"command"}`)})
	emit(Event{Type: "tool_end", Data: json.RawMessage(`{"id":"call","output":"ok"}`)})
	emit(Event{Type: "delta", Text: "All done."})
	return nil
}
func TestAssistantSegmentsPersistAtTheirActualPositions(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, segmentedRunner{})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := m.Create(root, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Submit(snap.ID, "turn", "go", ""); err != nil {
		t.Fatal(err)
	}
	waitBusy(t, m, false)
	entries, err := m.History(snap.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var sequence []string
	for _, entry := range entries {
		switch entry.Type {
		case "message":
			if entry.Role == "assistant" {
				var data struct {
					Segment bool `json:"segment"`
				}
				_ = json.Unmarshal(entry.Data, &data)
				if !data.Segment {
					t.Fatal("missing segment marker")
				}
				sequence = append(sequence, entry.Text)
			}
		case "reasoning_end", "tool_start", "tool_end":
			sequence = append(sequence, entry.Type)
		}
	}
	want := []string{"I will inspect.", "reasoning_end", "tool_start", "tool_end", "All done."}
	if len(sequence) != len(want) {
		t.Fatalf("events=%v", sequence)
	}
	for i := range want {
		if sequence[i] != want[i] {
			t.Fatalf("events=%v", sequence)
		}
	}
	got, _ := m.Get(snap.ID)
	if got.Text != "I will inspect.All done." {
		t.Fatalf("snapshot text=%q", got.Text)
	}
	m.Close()
}
