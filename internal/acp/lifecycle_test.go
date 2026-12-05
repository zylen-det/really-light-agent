package acp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"really-light-agent/internal/session"
	"testing"
)

func TestSessionListCWDFilter(t *testing.T) {
	m, _ := session.New(t.TempDir(), nil)
	a, _ := m.Create(filepath.Join(t.TempDir(), "a"), "m", "")
	b, _ := m.Create(filepath.Join(t.TempDir(), "b"), "m", "")
	h := NewStandardHandler(m)
	raw, _ := json.Marshal(map[string]any{"cwd": a.CWD})
	v, e := h.sessionList(context.Background(), raw)
	if e != nil {
		t.Fatal(e)
	}
	r := v.(sessionListResult)
	if len(r.Sessions) != 1 || r.Sessions[0].SessionID != a.ID || r.Sessions[0].SessionID == b.ID {
		t.Fatalf("sessions=%+v", r.Sessions)
	}
}

func TestRuntimeSessionListAndLoad(t *testing.T) {
	m, err := session.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(m, nil)
	result, err := h.Handle(context.Background(), Request{Method: "session/list"})
	if err != nil {
		t.Fatal(err)
	}
	list := result.(sessionListResult)
	if len(list.Sessions) != 1 || list.Sessions[0].SessionID != s.ID {
		t.Fatalf("sessions = %+v", list.Sessions)
	}
	params, _ := json.Marshal(map[string]string{"sessionId": s.ID})
	result, err = h.Handle(context.Background(), Request{Method: "session/load", Params: params})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.(session.Snapshot).ID; got != s.ID {
		t.Fatalf("loaded session = %q", got)
	}
}
