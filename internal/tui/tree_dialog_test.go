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

func TestTreeFormatsBranchesAndMarksActiveLeaf(t *testing.T) {
	entries := []session.Entry{
		{ID: "u1", Type: "message", Role: "user", Text: "root"},
		{ID: "a1", ParentID: "u1", Type: "message", Role: "assistant", Text: "reply"},
		{ID: "t1", ParentID: "a1", Type: "turn_end", Text: "completed"},
		{ID: "u2a", ParentID: "t1", Type: "message", Role: "user", Text: "branchA"},
		{ID: "a2a", ParentID: "u2a", Type: "message", Role: "assistant", Text: "replyA"},
		{ID: "t2a", ParentID: "a2a", Type: "turn_end", Text: "completed"},
		{ID: "u2b", ParentID: "t1", Type: "message", Role: "user", Text: "branchB"},
	}
	items := treeMessages(entries, "t2a")
	if len(items) != 5 {
		t.Fatalf("expected 5 message nodes, got %d: %+v", len(items), items)
	}
	if !items[3].active || items[3].id != "a2a" {
		t.Fatalf("expected a2a to be marked active, got %+v", items[3])
	}
	if items[2].treePrefix == "" || items[4].treePrefix == "" {
		t.Fatalf("expected branch prefixes on forked nodes: %+v %+v", items[2], items[4])
	}
}
