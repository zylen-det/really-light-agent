package session

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestPermissionModePerSessionAndRestart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sessions")
	m, err := New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Create(t.TempDir(), "model", "")
	if err != nil {
		t.Fatal(err)
	}
	_, events, closeSub, err := m.Subscribe(a.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSub()
	if err = m.SetPermissionMode(a.ID, "yolo"); err != nil {
		t.Fatal(err)
	}
	if event := <-events; event.Type != "permission_mode" {
		t.Fatalf("event = %+v", event)
	}
	s, _ := m.state(a.ID)
	if ok, err := s.authorize(context.Background(), "command", "test"); err != nil || !ok {
		t.Fatalf("yolo: %v %v", ok, err)
	}
	c, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.authorize(c, "command", "test"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled authorization: %v", err)
	}
	other, _ := m.Get(b.ID)
	if other.PermissionMode != "ask" {
		t.Fatalf("other session = %q", other.PermissionMode)
	}
	if err = m.SetPermissionMode(a.ID, "invalid"); err == nil {
		t.Fatal("invalid mode accepted")
	}
	// Persist both modes even for sessions with no submitted turns.
	if err = m.SetPermissionMode(b.ID, "ask"); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = New(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	restored, err := m.Get(a.ID)
	if err != nil || restored.PermissionMode != "yolo" {
		t.Fatalf("restored = %+v, %v", restored, err)
	}
	other, err = m.Get(b.ID)
	if err != nil || other.PermissionMode != "ask" {
		t.Fatalf("restored ask = %+v, %v", other, err)
	}
	s, _ = m.state(a.ID)
	if ok, err := s.authorize(context.Background(), "command", "test"); err != nil || !ok {
		t.Fatalf("restored yolo authorization: %v %v", ok, err)
	}
}
