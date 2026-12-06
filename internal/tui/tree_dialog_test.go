package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"fmt"
	"really-light-agent/internal/session"
	"testing"
)

type treeFake struct {
	jumptoFake
	method, leaf string
}

func (f *treeFake) Command(_ context.Context, _ string, method, arg string) error {
	f.method, f.leaf = method, arg
	return nil
}
func TestTreeSelectsBranch(t *testing.T) {
	f := &treeFake{jumptoFake: jumptoFake{entries: []session.Entry{{ID: "root", Type: "message", Text: "root"}, {ID: "branch", ParentID: "root", Type: "message", Text: "branch"}}}}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/tree"
	cmd := m.commandInput()
	if cmd == nil || !m.jumptoDialog.open {
		t.Fatal("tree selector did not open")
	}
	m.Update(cmd())
	if len(m.jumptoDialog.items) != 2 {
		t.Fatalf("items: %+v", m.jumptoDialog.items)
	}
	m.jumptoDialog.selected = 1
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("no switch command")
	}
	cmd()
	if f.method != "jumpto" || f.leaf != "branch" {
		t.Fatalf("switch: %q %q", f.method, f.leaf)
	}
}

func TestTreePagesHistory(t *testing.T) {
	f := &treeFake{}
	for i := 0; i < 201; i++ {
		f.entries = append(f.entries, session.Entry{ID: fmt.Sprint(i), Type: "message", Text: "entry"})
	}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/tree"
	m.Update(m.commandInput()())
	if len(m.jumptoDialog.items) != 200 {
		t.Fatalf("first page: %d", len(m.jumptoDialog.items))
	}
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyPgDown}))
	if cmd == nil {
		t.Fatal("missing next page")
	}
	m.Update(cmd())
	if len(m.jumptoDialog.items) != 1 || m.jumptoDialog.items[0].id != "200" {
		t.Fatalf("second page: %+v", m.jumptoDialog.items)
	}
}
