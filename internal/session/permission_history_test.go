package session

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestLegacyPermissionResultCarriesRequestID(t *testing.T) {
	e := Entry{ID: "old-permission", Type: "permission_result", EventData: &Event{Type: "permission_result"}}
	var data struct {
		PermissionID string `json:"permissionId"`
	}
	if err := json.Unmarshal(e.Event().Data, &data); err != nil || data.PermissionID != e.ID {
		t.Fatalf("permission result = %+v, %v", data, err)
	}
}

func TestMessagesHandlesLegacyPermissionIDReuse(t *testing.T) {
	s := sessionState{leaf: "next", entries: []Entry{
		{ID: "user", Role: "user", Type: "message", Text: "open page"},
		{ID: "permission", ParentID: "user", Type: "permission"},
		{ID: "permission", ParentID: "permission", Type: "permission_result"},
		{ID: "reply", ParentID: "permission", Role: "assistant", Type: "message", Text: "opened"},
		{ID: "next", ParentID: "reply", Role: "user", Type: "message", Text: "next"},
	}}
	got := s.messages()
	if len(got) != 3 || got[0].Text != "open page" || got[1].Text != "opened" || got[2].Text != "next" {
		t.Fatalf("messages = %#v", got)
	}
}

func TestPermissionResultHasUniqueHistoryID(t *testing.T) {
	m, err := New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	snap, err := m.Create(t.TempDir(), "test/model", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetPermissionMode(snap.ID, "ask"); err != nil {
		t.Fatal(err)
	}
	s, err := m.state(snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := s.authorize(context.Background(), "browser", "open page"); result <- err }()
	var pending []Permission
	deadline := time.After(time.Second)
	for len(pending) == 0 {
		select {
		case <-deadline:
			t.Fatal("permission was not requested")
		default:
		}
		state, err := m.Get(snap.ID)
		if err != nil {
			t.Fatal(err)
		}
		pending = state.Pending
		if len(pending) == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	if err := m.ResolvePermission(snap.ID, pending[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	entries, err := m.History(snap.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].ID == entries[1].ID || entries[1].ParentID != entries[0].ID {
		t.Fatalf("permission history = %#v", entries)
	}
}
