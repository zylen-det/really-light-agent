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

func TestSnapshotAccumulatesSessionCacheRate(t *testing.T) {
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
	// Two LLM calls in different turns; the session-level rate accumulates
	// cache counters across both.
	state.appendLocked(Entry{Type: "usage", Data: json.RawMessage(`{"context_used":1000,"context_max":65536,"usage_model":"local/model-a","input":100,"cache_read":300,"cache_known":true}`)})
	state.appendLocked(Entry{Type: "message", Role: "user", Text: "second turn"})
	state.appendLocked(Entry{Type: "usage", Data: json.RawMessage(`{"context_used":2000,"context_max":65536,"usage_model":"local/model-a","input":100,"cache_read":700,"cache_known":true}`)})
	state.mu.Unlock()
	m.Close()
	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	got, err := m.Get(snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	var u struct {
		Used       int64 `json:"context_used"`
		Input      int64 `json:"input"`
		CacheRead  int64 `json:"cache_read"`
		CacheKnown bool  `json:"cache_known"`
	}
	if err = json.Unmarshal(got.ContextUsage, &u); err != nil {
		t.Fatal(err)
	}
	if !u.CacheKnown || u.CacheRead != 1000 || u.Input != 200 || u.Used != 2000 {
		t.Fatalf("accumulated cache usage %s", got.ContextUsage)
	}
}

func TestSnapshotStrictUnknownPropagationAndLegacyLoad(t *testing.T) {
	root := t.TempDir()
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := m.Create(root, "codex/gpt-6-luna", "")
	if err != nil {
		t.Fatal(err)
	}
	state, _ := m.state(snap.ID)
	state.mu.Lock()
	// Turn 1: all fields known (including explicit 0 cache_read).
	state.appendLocked(Entry{Type: "usage", Data: json.RawMessage(`{"context_used":500,"context_max":272000,"usage_model":"codex/gpt-6-luna","input":500,"input_total":500,"cache_read":0,"output":40,"reasoning":20,"total":540,"input_known":true,"cache_known":true,"output_known":true,"reasoning_known":true,"total_known":true}`)})
	// Turn 2: reasoning_known is false -> aggregate must drop reasoning_known to false,
	// while keeping cache_known/input_known/output_known/total_known true.
	state.appendLocked(Entry{Type: "usage", Data: json.RawMessage(`{"context_used":800,"context_max":272000,"usage_model":"codex/gpt-6-luna","input":300,"input_total":800,"cache_read":500,"output":30,"total":830,"input_known":true,"cache_known":true,"output_known":true,"reasoning_known":false,"total_known":true}`)})
	state.mu.Unlock()
	m.Close()

	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	got, err := m.Get(snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	var u struct {
		Used           int64 `json:"context_used"`
		Input          int64 `json:"input"`
		InputTotal     int64 `json:"input_total"`
		CacheRead      int64 `json:"cache_read"`
		Output         int64 `json:"output"`
		Total          int64 `json:"total"`
		InputKnown     bool  `json:"input_known"`
		CacheKnown     bool  `json:"cache_known"`
		OutputKnown    bool  `json:"output_known"`
		ReasoningKnown bool  `json:"reasoning_known"`
		TotalKnown     bool  `json:"total_known"`
	}
	if err = json.Unmarshal(got.ContextUsage, &u); err != nil {
		t.Fatal(err)
	}
	if !u.CacheKnown || !u.InputKnown || !u.OutputKnown || !u.TotalKnown || u.ReasoningKnown {
		t.Fatalf("unexpected known propagation: %s", got.ContextUsage)
	}
	if u.Used != 800 || u.Input != 800 || u.InputTotal != 1300 || u.CacheRead != 500 || u.Output != 70 || u.Total != 1370 {
		t.Fatalf("unexpected aggregated totals: %s", got.ContextUsage)
	}
}
