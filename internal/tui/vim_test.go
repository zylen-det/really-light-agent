package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

type vimClient struct {
	pagingClient
	canceled bool
}

func (f *vimClient) Cancel(context.Context, string) error { f.canceled = true; return nil }
func (f *vimClient) SearchHistory(_ context.Context, _ string, query string, from uint64, backward bool) (uint64, bool, error) {
	var matches []uint64
	for _, entry := range f.entries {
		if strings.Contains(strings.ToLower(entry.Text), strings.ToLower(query)) {
			matches = append(matches, entry.Event().Seq)
		}
	}
	if len(matches) == 0 {
		return 0, false, nil
	}
	if backward {
		for i := len(matches) - 1; i >= 0; i-- {
			if matches[i] < from {
				return matches[i], false, nil
			}
		}
		return matches[len(matches)-1], true, nil
	}
	for _, seq := range matches {
		if seq > from {
			return seq, false, nil
		}
	}
	return matches[0], true, nil
}

func TestVimBrowsePreservesDraftAndNavigatesAndSearchesAllHistory(t *testing.T) {
	f := &vimClient{}
	for i := 1; i <= 120; i++ {
		text := fmt.Sprintf("message %d", i)
		if i == 10 || i == 80 {
			text += " needle"
		}
		f.entries = append(f.entries, session.Entry{Seq: uint64(i), ID: fmt.Sprint(i), Type: "message", Role: "user", Text: text})
	}
	m := New(Options{Client: f, SessionID: "s"})
	m.width, m.height, m.after = 80, 20, 120
	for _, entry := range f.entries[100:] {
		m.applyEvent(entry.Event())
	}
	m.input = "unfinished draft"
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if !m.browsing || m.input != "unfinished draft" || m.View().Cursor != nil {
		t.Fatal("escape did not preserve draft and leave composer")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "g"}))
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Text: "g"}))
	if cmd == nil {
		t.Fatal("gg did not load oldest page")
	}
	m.Update(cmd())
	if m.past == nil || m.pastOldest != 1 || m.viewOffset != 0 {
		t.Fatal("gg did not reach oldest messages")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "G"}))
	if m.past != nil || m.scrolled {
		t.Fatal("G did not return to live bottom")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "/"}))
	m.Update(tea.KeyPressMsg(tea.Key{Text: "needle"}))
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("search did not start")
	}
	m.Update(cmd())
	if m.searchPos != 10 || m.past == nil || !strings.Contains(m.searchNotice, "wrapped") {
		t.Fatalf("first match=%d notice=%q", m.searchPos, m.searchNotice)
	}
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Text: "n"}))
	if cmd == nil {
		t.Fatal("next search did not start")
	}
	m.Update(cmd())
	if m.searchPos != 80 {
		t.Fatalf("next match=%d", m.searchPos)
	}
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Text: "N"}))
	if cmd == nil {
		t.Fatal("previous search did not start")
	}
	m.Update(cmd())
	if m.searchPos != 10 {
		t.Fatalf("previous match=%d", m.searchPos)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "i"}))
	if m.browsing || m.input != "unfinished draft" || m.View().Cursor == nil {
		t.Fatal("insert mode did not restore composer")
	}
}

func TestCtrlCInterruptsActiveTurnInBrowseMode(t *testing.T) {
	f := &vimClient{}
	m := New(Options{Client: f, SessionID: "s"})
	m.applyEvent(session.Event{Seq: 1, Type: "message", Role: "user", TurnID: "t", Text: "run"})
	m.browsing = true
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl}))
	if cmd == nil || !m.interrupting {
		t.Fatal("interrupt was not requested")
	}
	m.Update(cmd())
	if !f.canceled || !m.interrupting {
		t.Fatal("cancel was not sent or prematurely cleared")
	}
	m.applyEvent(session.Event{Seq: 2, Type: "turn_end", TurnID: "t", Text: "cancelled"})
	if m.active || m.interrupting || m.blocks[len(m.blocks)-1].text != "Interrupted" {
		t.Fatalf("interruption state: %+v", m.blocks)
	}
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl}))
	if cmd != nil {
		t.Fatal("idle Ctrl+C should not issue a cancellation")
	}
}
