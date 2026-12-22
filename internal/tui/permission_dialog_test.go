package tui

import (
	"encoding/json"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/mattn/go-runewidth"
	"really-light-agent/internal/session"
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

func TestResolvedPermissionIsNotShownOnReplay(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Type: "permission", Data: json.RawMessage(`{"id":"p","description":"open page"}`)})
	m.applyEvent(session.Event{Type: "permission_result", Data: json.RawMessage(`{"permissionId":"p"}`)})
	if m.pending != "" {
		t.Fatalf("permission still pending: %q", m.pending)
	}
}

func TestPermissionWrapsCommandAndSeparatesControls(t *testing.T) {
	m := New(Options{})
	m.width, m.height = 30, 12
	m.pending = "permission"
	m.pendingName = "Run command: " + strings.Repeat("abc 你好 ", 20) + "THE-END"
	rows := m.transcriptWithPermission()
	var description strings.Builder
	for _, row := range rows[:len(rows)-1] {
		plain := stripANSI(row)
		if width := runewidth.StringWidth(plain); width > m.width {
			t.Fatalf("permission row exceeds width: %d: %q", width, plain)
		}
		description.WriteString(plain)
	}
	if got := description.String(); got != "Permission required  "+m.pendingName {
		t.Fatalf("command changed during wrapping: %q", got)
	}
	if got := stripANSI(rows[len(rows)-1]); got != "ctrl+y approve · ctrl+n deny" {
		t.Fatalf("controls = %q", got)
	}
	m.scroll(-100)
	if got := stripANSI(m.View().Content); !strings.Contains(got, "Permission required") {
		t.Fatalf("cannot scroll to start of permission: %q", got)
	}
	m.scroll(100)
	if got := stripANSI(m.View().Content); !strings.Contains(got, "THE-END") || !strings.Contains(got, "ctrl+y approve") {
		t.Fatalf("cannot scroll to end of permission: %q", got)
	}
}
