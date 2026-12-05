package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestPermissionModeSelector(t *testing.T) {
	f := &fakeClient{}
	m := New(Options{Client: f, SessionID: "s"})
	m.openPermissionDialog()
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("selection did not issue command")
	}
	m.Update(cmd())
	if m.permissionMode != "yolo" || m.permissionDialog.open || !strings.Contains(stripANSI(m.View().Content), "YOLO") {
		t.Fatalf("mode %q", m.permissionMode)
	}
}
