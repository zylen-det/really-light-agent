package tui

import (
	tea "charm.land/bubbletea/v2"
	"strings"
	"testing"
)

func TestSettingsDisplaysValuesAndOpensPermissionEditor(t *testing.T) {
	m := New(Options{Client: &fakeClient{}, SessionID: "s"})
	m.sessionCWD = "/project"
	m.model = "test-model"
	m.reasoning = "high"
	m.permissionMode = "ask"
	m.input = "/settings"
	m.commandInput()
	if !m.jumptoDialog.open {
		t.Fatal("settings did not open")
	}
	lines := strings.Join(m.jumptoDialog.lines(100, 30), "\n")
	for _, value := range []string{"/project", "test-model", "high", "ask"} {
		if !strings.Contains(lines, value) {
			t.Errorf("missing %q in %q", value, lines)
		}
	}
	m.jumptoDialog.selected = 3
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !m.permissionDialog.open {
		t.Fatal("permission editor did not open")
	}
}

func TestSettingsReadOnlyDirectoryAndEscape(t *testing.T) {
	m := New(Options{Client: &fakeClient{}, SessionID: "s"})
	m.input = "/settings"
	m.commandInput()
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !m.jumptoDialog.open || m.jumptoDialog.err != "" {
		t.Fatal("read-only selection must leave settings usable")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.jumptoDialog.open {
		t.Fatal("escape did not close settings")
	}
}

func TestSettingsReasoningOpensEditor(t *testing.T) {
	m := New(Options{Client: &fakeClient{}, SessionID: "s"})
	m.input = "/settings"
	m.commandInput()
	m.jumptoDialog.selected = 2
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !m.reasoningDialog.open {
		t.Fatal("reasoning editor did not open")
	}
}

func TestSettingsEditorEscapeReturnsToSettings(t *testing.T) {
	for _, tc := range []struct {
		name  string
		index int
	}{{"model", 1}, {"reasoning", 2}, {"permission", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(Options{Client: &fakeClient{}, SessionID: "s"})
			m.input = "/settings"
			m.commandInput()
			m.jumptoDialog.selected = tc.index
			m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
			m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
			if !m.jumptoDialog.open || !m.jumptoDialog.settings || m.jumptoDialog.selected != tc.index {
				t.Fatalf("did not return to selected setting: %+v", m.jumptoDialog)
			}
			if m.modelDialog.open || m.reasoningDialog.open || m.permissionDialog.open {
				t.Fatal("editor still open")
			}
		})
	}
}
