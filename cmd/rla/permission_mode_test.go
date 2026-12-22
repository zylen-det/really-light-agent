package main

import (
	"context"
	"encoding/json"
	"testing"

	"really-light-agent/internal/acp"
	"really-light-agent/internal/session"
)

func TestPermissionModeExtension(t *testing.T) {
	root := t.TempDir()
	m, err := session.New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = m.SetPermissionMode(other.ID, "ask"); err != nil {
		t.Fatal(err)
	}
	p := &providerExtension{manager: m}
	data, _ := json.Marshal(map[string]string{"sessionId": s.ID, "mode": "yolo"})
	if _, err = p.Handle(context.Background(), acp.Request{Method: "_rla/session/set-permission-mode", Params: data}); err != nil {
		t.Fatal(err)
	}
	data, _ = json.Marshal(map[string]string{"sessionId": s.ID, "mode": "always"})
	if _, err = p.Handle(context.Background(), acp.Request{Method: "_rla/session/set-permission-mode", Params: data}); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = session.New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if got, err := m.Get(s.ID); err != nil || got.PermissionMode != "yolo" {
		t.Fatalf("restored = %+v; %v", got, err)
	}
	if got, err := m.Get(other.ID); err != nil || got.PermissionMode != "ask" {
		t.Fatalf("other = %+v; %v", got, err)
	}
}
