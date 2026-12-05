package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func contextUsed(t *testing.T, raw json.RawMessage) int64 {
	t.Helper()
	var u struct {
		Used int64 `json:"context_used"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &u) != nil {
		t.Fatalf("bad usage %s", raw)
	}
	return u.Used
}
func TestSnapshotRestoresUsageBeyondRecentWindowAndModelSwitch(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := m.Create(root, "local/model-a", "")
	if err != nil {
		t.Fatal(err)
	}
	state, _ := m.state(snap.ID)
	state.mu.Lock()
	state.appendLocked(Entry{Type: "usage", Data: json.RawMessage(`{"context_used":12345,"context_max":65536,"usage_model":"local/model-a"}`)})
	for i := 0; i < 30; i++ {
		state.appendLocked(Entry{Type: "message", Role: "user", Text: "filler"})
	}
	state.mu.Unlock()
	m.Close()
	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	got, events, _, closeFn, err := m.SubscribeWindow(snap.ID, 80, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	if !got.ContextUsageKnown || contextUsed(t, got.ContextUsage) != 12345 {
		t.Fatalf("snapshot usage %s", got.ContextUsage)
	}
	for _, event := range events {
		if event.Type == "usage" {
			t.Fatal("fixture did not exclude usage from viewport")
		}
	}
	if err = m.Configure(snap.ID, "local/model-b", ""); err != nil {
		t.Fatal(err)
	}
	got, err = m.Get(snap.ID)
	if err != nil || !got.ContextUsageKnown || len(got.ContextUsage) != 0 {
		t.Fatalf("switch left stale usage: %+v, %v", got, err)
	}
	state, _ = m.state(snap.ID)
	state.mu.Lock()
	state.appendLocked(Entry{Type: "usage", Data: json.RawMessage(`{"context_used":777,"usage_model":"local/model-a"}`)})
	state.mu.Unlock()
	got, _ = m.Get(snap.ID)
	if len(got.ContextUsage) != 0 {
		t.Fatal("old model usage restored after switch")
	}
}

func TestLegacyUsageMigrationRespectsSummaryAndBranch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	events := []Entry{{ID: "1", Type: "usage", Data: json.RawMessage(`{"context_used":512,"context_max":1024}`)}, {ID: "2", Type: "message", Role: "user", Text: "hello"}}
	write := func() {
		f, e := os.Create(path)
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
		for _, v := range events {
			if e = json.NewEncoder(f).Encode(v); e != nil {
				t.Fatal(e)
			}
		}
	}
	write()
	raw, err := latestContextUsage(path, "2", "model")
	if err != nil || contextUsed(t, raw) != 512 {
		t.Fatalf("migrated=%s err=%v", raw, err)
	}
	raw, err = latestContextUsage(path, "1", "model")
	if err != nil || len(raw) != 0 {
		t.Fatal("inactive branch usage returned")
	}
	events = append(events, Entry{ID: "3", Type: "summary", Text: "compacted"})
	write()
	raw, err = latestContextUsage(path, "3", "model")
	if err != nil || len(raw) != 0 {
		t.Fatal("usage before compaction returned")
	}
}
