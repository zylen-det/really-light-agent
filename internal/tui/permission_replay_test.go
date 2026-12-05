package tui

import (
	"encoding/json"
	"testing"

	"really-light-agent/internal/session"
)

func TestResolvedPermissionIsNotShownOnReplay(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Type: "permission", Data: json.RawMessage(`{"id":"p","description":"open page"}`)})
	m.applyEvent(session.Event{Type: "permission_result", Data: json.RawMessage(`{"permissionId":"p"}`)})
	if m.pending != "" {
		t.Fatalf("permission still pending: %q", m.pending)
	}
}
