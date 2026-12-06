package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"testing"
)

type ecoFake struct {
	fakeClient
	calls   []string
	enabled bool
}

func (f *ecoFake) Ecosystem(_ context.Context, _ string, kind, action, name, source, transport string, enabled, confirmed bool) ([]EcosystemItem, error) {
	f.calls = append(f.calls, action+":"+kind)
	if action != "list" && !confirmed {
		panic("mutation without confirmation")
	}
	if action == "toggle" {
		f.enabled = enabled
	}
	return []EcosystemItem{{Name: "example", Enabled: f.enabled}}, nil
}
func TestSkillListToggle(t *testing.T) {
	f := &ecoFake{}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/skill list"
	cmd := m.commandInput()
	if cmd == nil {
		t.Fatal("missing list")
	}
	m.Update(cmd())
	if len(m.jumptoDialog.items) != 1 {
		t.Fatal("missing entry")
	}
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("missing toggle")
	}
	m.Update(cmd())
	if !f.enabled {
		t.Fatal("toggle failed")
	}
}
func TestSkillInstallRequiresConfirmation(t *testing.T) {
	f := &ecoFake{}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/skill install /tmp/example"
	m.commandInput()
	if len(f.calls) != 0 || m.jumptoDialog.ecosystem != "confirm" {
		t.Fatal("installation not awaiting confirmation")
	}
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("no install")
	}
	m.Update(cmd())
	if len(f.calls) == 0 || f.calls[0] != "install:skill" {
		t.Fatalf("calls: %v", f.calls)
	}
}

func TestEcosystemFormsOpenAndSubmit(t *testing.T) {
	for _, tc := range []struct{ command, kind string }{{"/skill install", "skill"}, {"/mcp connect", "mcp"}} {
		t.Run(tc.kind, func(t *testing.T) {
			m := New(Options{Client: &ecoFake{}, SessionID: "s"})
			m.input = tc.command
			m.commandInput()
			if !m.ecoForm.open || m.ecoForm.kind != tc.kind {
				t.Fatal("form did not open")
			}
			if tc.kind == "skill" {
				m.ecoForm.source.SetValue("/tmp/skill")
			} else {
				m.ecoForm.name.SetValue("server")
				m.ecoForm.source.SetValue("https://example.com")
				m.ecoForm.transport.SetValue("http")
			}
			m.Update(tea.KeyPressMsg(tea.Key{Code: 's', Mod: tea.ModCtrl}))
			if m.ecoForm.open || m.jumptoDialog.ecosystem != "confirm" {
				t.Fatal("form did not proceed to confirmation")
			}
		})
	}
}
