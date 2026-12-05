package tui

import (
	"context"
	"github.com/mattn/go-runewidth"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

type windowClient struct {
	fakeClient
	snapshot      session.Snapshot
	initial       []session.Event
	width, height int
}

func (f *windowClient) SubscribeWindow(_ context.Context, _ string, width, height int) (session.Snapshot, []session.Event, <-chan session.Event, error) {
	f.width, f.height = width, height
	return f.snapshot, f.initial, f.ch, nil
}

func TestInitialWindowLoadsInOneUpdateAndResumesLive(t *testing.T) {
	f := &windowClient{
		fakeClient: fakeClient{ch: make(chan session.Event, 5)},
		snapshot:   session.Snapshot{ID: "s", Title: "original session title", Seq: 100, Active: true, TurnID: "current", Text: "partial", Pending: []session.Permission{{ID: "p", Description: "run command"}}},
		initial:    []session.Event{{Seq: 90, Type: "message", Role: "user", TurnID: "old", Text: "recent question"}, {Seq: 91, Type: "message", Role: "assistant", TurnID: "old", Text: "recent answer"}, {Seq: 95, Type: "message", Role: "user", TurnID: "current", Text: "current request"}},
	}
	m := New(Options{Client: f, SessionID: "s"})
	_ = m.Init()
	_, cmd := m.Update(tea.WindowSizeMsg{Width: 120, Height: 42})
	if cmd == nil {
		t.Fatal("initial subscription not started")
	}
	initial := cmd()
	if f.width != 120 || f.height != 42 {
		t.Fatalf("viewport = %dx%d", f.width, f.height)
	}
	m.Update(initial)
	if len(m.blocks) != 4 || m.blocks[0].text != "recent question" || m.blocks[1].text != "recent answer" || m.blocks[3].text != "partial" || m.after != 100 || m.pending != "p" || m.sessionTitle != "original session title" {
		t.Fatalf("initial state blocks=%+v after=%d pending=%q title=%q", m.blocks, m.after, m.pending, m.sessionTitle)
	}
	f.ch <- session.Event{Seq: 101, Type: "delta", TurnID: "current", Text: " live"}
	f.ch <- session.Event{Seq: 102, Type: "delta", TurnID: "current", Text: " tail"}
	msg := m.listen()().(eventsMsg)
	if len(msg.events) != 2 {
		t.Fatalf("live events not coalesced: %d", len(msg.events))
	}
	m.Update(msg)
	if m.blocks[3].text != "partial live tail" || m.after != 102 {
		t.Fatalf("live state: %+v after=%d", m.blocks[3], m.after)
	}
}

func TestTranscriptUsesTerminalWidthForLiveAndHistory(t *testing.T) {
	m := New(Options{})
	m.width = 80
	m.applyEvent(session.Event{Seq: 10, Type: "message", Role: "user", Text: "live"})
	m.past = New(Options{})
	m.past.applyEvent(session.Event{Seq: 1, Type: "message", Role: "user", Text: "past"})
	m.pastConnectLive = true
	for _, width := range []int{80, 100} {
		m.width = width
		rows := m.transcriptWithPermission()
		count := 0
		for _, row := range rows {
			plain := stripANSI(row)
			if strings.Contains(plain, "live") || strings.Contains(plain, "past") {
				count++
				if got := runewidth.StringWidth(plain); got != width {
					t.Fatalf("width=%d got=%d row=%q", width, got, plain)
				}
			}
		}
		if count != 2 {
			t.Fatalf("missing rows: %q", rows)
		}
	}
}
