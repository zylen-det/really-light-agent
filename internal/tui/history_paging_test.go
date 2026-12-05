package tui

import (
	"context"
	"fmt"
	"testing"

	"really-light-agent/internal/session"
)

type pagingClient struct {
	fakeClient
	entries []session.Entry
}

func (f *pagingClient) History(_ context.Context, _ string, offset, limit int) ([]session.Entry, error) {
	if offset < 0 {
		offset = 0
	}
	if offset >= len(f.entries) {
		return nil, nil
	}
	end := offset + limit
	if end > len(f.entries) {
		end = len(f.entries)
	}
	return f.entries[offset:end], nil
}

func (f *pagingClient) HistoryBefore(_ context.Context, _ string, before uint64, limit int) ([]session.Entry, error) {
	var out []session.Entry
	for _, entry := range f.entries {
		if before == 0 || entry.Event().Seq < before {
			out = append(out, entry)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}
func (f *pagingClient) HistoryAfter(_ context.Context, _ string, after uint64, limit int) ([]session.Entry, error) {
	var out []session.Entry
	for _, entry := range f.entries {
		if entry.Event().Seq > after {
			out = append(out, entry)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func TestHistoryPagingBackAndForwardWhileLiveContinues(t *testing.T) {
	f := &pagingClient{}
	for i := 1; i <= 450; i++ {
		f.entries = append(f.entries, session.Entry{Seq: uint64(i), ID: fmt.Sprint(i), Type: "message", Role: "user", Text: fmt.Sprintf("message %d", i)})
	}
	m := New(Options{Client: f, SessionID: "s"})
	m.width, m.height = 80, 15
	for _, entry := range f.entries[250:] {
		m.applyEvent(entry.Event())
	}
	m.scroll(-100000)
	cmd := m.scroll(-1)
	if cmd == nil {
		t.Fatal("older page not requested")
	}
	m.Update(cmd())
	if m.past == nil || m.pastOldest != 51 || m.pastNewest != 250 {
		t.Fatalf("page: %d-%d", m.pastOldest, m.pastNewest)
	}
	// Live events continue to update the live transcript, not the page being read.
	m.applyEvent(session.Event{Seq: 451, Type: "message", Role: "user", Text: "new live message"})
	if m.past.blocks[0].text != "message 51" {
		t.Fatal("history view changed during live event")
	}
	m.scroll(-100000)
	cmd = m.scroll(-1)
	if cmd == nil {
		t.Fatal("oldest page not requested")
	}
	m.Update(cmd())
	if m.pastOldest != 1 || m.pastNewest != 50 {
		t.Fatalf("oldest page: %d-%d", m.pastOldest, m.pastNewest)
	}
	cmd = m.scroll(100000)
	if cmd == nil {
		cmd = m.scroll(1)
	}
	if cmd == nil {
		t.Fatal("newer page not requested")
	}
	m.Update(cmd())
	if m.pastOldest != 51 || m.pastNewest != 250 {
		t.Fatalf("newer page: %d-%d", m.pastOldest, m.pastNewest)
	}
	m.scroll(100000)
	if m.past != nil {
		m.scroll(1)
	}
	if m.past != nil || m.blocks[len(m.blocks)-1].text != "new live message" {
		t.Fatal("did not return to live transcript")
	}
}

func TestJumpDoesNotReplaceLiveTranscript(t *testing.T) {
	f := &pagingClient{}
	for i := 1; i <= 300; i++ {
		f.entries = append(f.entries, session.Entry{Seq: uint64(i), ID: fmt.Sprint(i), Type: "message", Role: "user", Text: fmt.Sprintf("message %d", i)})
	}
	m := New(Options{Client: f, SessionID: "s"})
	for _, entry := range f.entries[200:] {
		m.applyEvent(entry.Event())
	}
	m.input = "/jumpto 0"
	cmd := m.commandInput()
	if cmd == nil {
		t.Fatal("jump did not load history")
	}
	m.applyEvent(session.Event{Seq: 301, Type: "message", Role: "user", Text: "live"})
	m.Update(cmd())
	if m.past == nil || m.past.blocks[0].text != "message 1" || m.blocks[len(m.blocks)-1].text != "live" {
		t.Fatal("jump replaced or lost live history")
	}
}
