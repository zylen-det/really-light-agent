package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubscribeWindowReadsRecentViewportAndJoinsLive(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "saved")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var history strings.Builder
	for i := 1; i <= 1000; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		entry := Entry{Seq: uint64(i), ID: fmt.Sprint(i), Type: "message", Role: role, Text: fmt.Sprintf("message %d", i)}
		data, _ := json.Marshal(entry)
		history.Write(data)
		history.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "history.jsonl"), []byte(history.String()), 0600); err != nil {
		t.Fatal(err)
	}
	short, err := recentWindow(filepath.Join(dir, "history.jsonl"), 80, 10)
	if err != nil {
		t.Fatal(err)
	}
	tall, err := recentWindow(filepath.Join(dir, "history.jsonl"), 80, 60)
	if err != nil || len(tall) <= len(short) {
		t.Fatalf("viewport sizing: short=%d tall=%d err=%v", len(short), len(tall), err)
	}
	meta, _ := json.Marshal(sessionMeta{ID: "saved", CWD: t.TempDir(), Seq: 1000, EventSeq: 1000, Leaf: "1000"})
	if err := os.WriteFile(filepath.Join(dir, "session.json"), meta, 0600); err != nil {
		t.Fatal(err)
	}
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snapshot, initial, live, closeStream, err := m.SubscribeWindow("saved", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStream()
	if snapshot.Seq != 1000 || snapshot.Title != "message 1" || len(initial) < 2 || len(initial) > 30 || initial[0].Role != "user" || initial[len(initial)-1].Text != "message 1000" {
		t.Fatalf("snapshot=%+v initial=%+v", snapshot, initial)
	}
	s, _ := m.state("saved")
	if s.entries != nil {
		t.Fatal("initial viewport loaded entire history into session memory")
	}
	s.mu.Lock()
	s.appendLocked(Entry{Type: "message", Role: "user", Text: "new"})
	s.mu.Unlock()
	if ev := <-live; ev.Seq != snapshot.Seq+1 || ev.Text != "new" {
		t.Fatalf("live boundary: %+v", ev)
	}
	older, err := m.HistoryBefore("saved", initial[0].Seq, 200)
	if err != nil || len(older) == 0 || older[len(older)-1].Seq+1 != initial[0].Seq {
		t.Fatalf("older page: len=%d err=%v", len(older), err)
	}
}

func TestRecentWindowReadsLongEntryAcrossChunks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	entry := Entry{ID: "one", Seq: 1, Type: "message", Role: "user", Text: strings.Repeat("a", 150000)}
	data, _ := json.Marshal(entry)
	if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := recentWindow(path, 80, 24)
	if err != nil || len(got) != 1 || got[0].Text != entry.Text {
		t.Fatalf("events=%d err=%v", len(got), err)
	}
}

func TestSubscribeReplaysOnlyActiveBranchAfterSwitch(t *testing.T) {
	m, err := New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snap, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.state(snap.ID)
	s.mu.Lock()
	s.appendLocked(Entry{ID: "root", Type: "message", Role: "user", Text: "root"})
	s.appendLocked(Entry{ID: "branchA", Type: "message", Role: "assistant", Text: "branchA"})
	s.leaf = "root"
	s.appendLocked(Entry{ID: "branchB", Type: "message", Role: "assistant", Text: "branchB"})
	s.mu.Unlock()

	if err := m.Switch(snap.ID, "branchA"); err != nil {
		t.Fatal(err)
	}
	_, winEvents, _, closeWin, err := m.SubscribeWindow(snap.ID, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer closeWin()
	if len(winEvents) != 2 || winEvents[0].Text != "root" || winEvents[1].Text != "branchA" {
		t.Fatalf("SubscribeWindow leaked inactive branch: %+v", winEvents)
	}

	_, recentCh, closeRecent, err := m.SubscribeRecent(snap.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRecent()
	var recent []string
	for len(recentCh) > 0 {
		recent = append(recent, (<-recentCh).Text)
	}
	if len(recent) != 2 || recent[0] != "root" || recent[1] != "branchA" {
		t.Fatalf("SubscribeRecent leaked inactive branch: %+v", recent)
	}
}
