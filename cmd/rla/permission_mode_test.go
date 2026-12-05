package main

import (
	"context"
	"encoding/json"
	"testing"

	"really-light-agent/internal/acp"
	"really-light-agent/internal/session"
)

func TestPermissionModeExtension(t *testing.T) {
	m, err := session.New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	p := &providerExtension{manager: m}
	data, _ := json.Marshal(map[string]string{"sessionId": s.ID, "mode": "yolo"})
	if _, err = p.Handle(context.Background(), acp.Request{Method: "_rla/session/set-permission-mode", Params: data}); err != nil {
		t.Fatal(err)
	}
	s, err = m.Get(s.ID)
	if err != nil || s.PermissionMode != "yolo" {
		t.Fatalf("snapshot = %+v; %v", s, err)
	}
	data, _ = json.Marshal(map[string]string{"sessionId": s.ID, "mode": "always"})
	if _, err = p.Handle(context.Background(), acp.Request{Method: "_rla/session/set-permission-mode", Params: data}); err == nil {
		t.Fatal("invalid mode accepted")
	}
}
