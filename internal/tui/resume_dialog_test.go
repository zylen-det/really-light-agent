package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"fmt"
	"github.com/mattn/go-runewidth"
	"really-light-agent/internal/session"
	"strings"
	"testing"
	"time"
)

type resumeFake struct {
	fakeClient
	resumed string
}

func (f *resumeFake) ListSessions(context.Context) ([]SessionItem, error) {
	return []SessionItem{{ID: "first"}, {ID: "second"}}, nil
}
func (f *resumeFake) Session(_ context.Context, _, _, id string) (session.Snapshot, error) {
	f.resumed = id
	return session.Snapshot{ID: id}, nil
}
func TestResumeDialogSelectsSession(t *testing.T) {
	f := &resumeFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "old"})
	m.input = "/resume"
	cmd := m.commandInput()
	if cmd == nil || !m.resumeDialog.open {
		t.Fatal("resume dialog did not open")
	}
	m.Update(cmd())
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("resume command missing")
	}
	msg := cmd()
	if f.resumed != "second" {
		t.Fatalf("resumed %q", f.resumed)
	}
	m.Update(msg)
	if m.sessionID != "second" || m.resumeDialog.open {
		t.Fatalf("session=%q dialog open=%v", m.sessionID, m.resumeDialog.open)
	}
}

type cwdResumeFake struct {
	fakeClient
}

func (f *cwdResumeFake) ListSessions(context.Context) ([]SessionItem, error) {
	return []SessionItem{
		{ID: "here", Title: "local work", CWD: "/work/a"},
		{ID: "there", Title: "other work", CWD: "/work/b"},
	}, nil
}

func (f *cwdResumeFake) Session(_ context.Context, _, _, id string) (session.Snapshot, error) {
	return session.Snapshot{ID: id}, nil
}

func TestResumeDialogTogglesCWDAndAll(t *testing.T) {
	m := New(Options{Client: &cwdResumeFake{}, SessionID: "here"})
	m.sessionCWD = "/work/a"
	cmd := m.openResumeDialog()
	m.Update(cmd())
	if got := m.resumeDialog.matches(); len(got) != 1 || got[0].ID != "here" {
		t.Fatalf("cwd filter failed: %+v", got)
	}
	if view := strings.Join(m.resumeDialog.lines(80, 24), "\n"); !strings.Contains(view, "[cwd]") {
		t.Fatalf("expected [cwd] title, got:\n%s", view)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if got := m.resumeDialog.matches(); len(got) != 2 {
		t.Fatalf("all filter failed: %+v", got)
	}
	if view := strings.Join(m.resumeDialog.lines(80, 24), "\n"); !strings.Contains(view, "[all]") {
		t.Fatalf("expected [all] title, got:\n%s", view)
	}
}

func TestResumeDialogMouseSelection(t *testing.T) {
	f := &resumeFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "old"})
	cmd := m.openResumeDialog()
	m.Update(cmd())
	view := m.View()
	if view.MouseMode != tea.MouseModeCellMotion {
		t.Fatal("mouse mode disabled")
	}
	_, cmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 3, Y: m.resumeDialog.row + 1})
	if cmd == nil {
		t.Fatal("click did not select session")
	}
	msg := cmd()
	if f.resumed != "second" {
		t.Fatalf("resumed %q", f.resumed)
	}
	m.Update(msg)
}

func TestResumeSearchAndRelativeTime(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	if got := relativeTime(now.Add(-3*time.Minute), now); got != "3 minutes ago" {
		t.Fatalf("time %q", got)
	}
	if got := relativeTime(now.AddDate(0, 0, -1), now); !strings.HasPrefix(got, "Yesterday") {
		t.Fatalf("time %q", got)
	}
	d := newResumeDialog()
	d.items = []SessionItem{{ID: "a", Title: "first task"}, {ID: "b", Title: "second task"}}
	d.query.SetValue("second")
	if got := d.matches(); len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("matches %+v", got)
	}
}

func TestResumeUsesModelSelectorFrame(t *testing.T) {
	d := newResumeDialog()
	d.open = true
	d.items = []SessionItem{{ID: "a", Title: "project"}}
	for _, query := range []string{"", "a", "中文 abc", strings.Repeat("长", 100)} {
		d.query.SetValue(query)
		lines := d.lines(80, 24)
		for _, line := range lines {
			if got := runewidth.StringWidth(stripANSI(line)); got != 80 {
				t.Fatalf("query %q: width %d: %q", query, got, line)
			}
		}
		if !strings.HasPrefix(stripANSI(lines[0]), "╭─ Select session ") || !strings.Contains(stripANSI(lines[1]), "Search ") {
			t.Fatalf("unexpected selector: %q", lines)
		}
	}
}

func TestResumeBorderFitsShortWindow(t *testing.T) {
	m := New(Options{Model: "openai/model"})
	m.width, m.height = 40, 16
	m.resumeDialog.open = true
	for i := 0; i < 12; i++ {
		m.resumeDialog.items = append(m.resumeDialog.items, SessionItem{ID: fmt.Sprint(i), Title: fmt.Sprint(i)})
	}
	m.resumeDialog.selected = 11
	content := stripANSI(m.View().Content)
	if !strings.Contains(content, "╭─ Select session ") || !strings.Contains(content, "╰"+strings.Repeat("─", 38)+"╯") {
		t.Fatalf("border clipped: %q", content)
	}
	if m.resumeDialog.visible < 1 || m.resumeDialog.first+m.resumeDialog.visible <= m.resumeDialog.selected {
		t.Fatalf("selected row hidden: %+v", m.resumeDialog)
	}
}

func TestResumeUsesEditableSearchInput(t *testing.T) {
	f := &resumeFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	cmd := m.openResumeDialog()
	m.Update(cmd())
	m.Update(tea.KeyPressMsg(tea.Key{Text: "ac"}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyLeft}))
	m.Update(tea.KeyPressMsg(tea.Key{Text: "b"}))
	if got := m.resumeDialog.query.Value(); got != "abc" {
		t.Fatalf("search = %q", got)
	}
}

func TestResumeSearchPrioritizesTitle(t *testing.T) {
	d := newResumeDialog()
	d.items = []SessionItem{{ID: "a", Title: "unrelated", CWD: "/deepseek"}, {ID: "b", Title: "my deepseek project"}, {ID: "c", Title: "deepseek project"}}
	d.query.SetValue("deepseek")
	got := d.matches()
	if len(got) != 3 || got[0].ID != "c" || got[1].ID != "b" || got[2].ID != "a" {
		t.Fatalf("ranked sessions: %+v", got)
	}
}

func TestResumeDialogAlignedWithoutDotsAndLongTitle(t *testing.T) {
	d := newResumeDialog()
	d.open = true
	d.items = []SessionItem{
		{Title: strings.Repeat("a", 100), CWD: "/work/app"},
		{Title: "short", UpdatedAt: time.Now()},
	}
	lines := d.lines(80, 24)
	first, second := stripANSI(lines[2]), stripANSI(lines[3])
	if strings.Contains(first, "·") || strings.Contains(second, "·") {
		t.Fatalf("unexpected separators: %q / %q", first, second)
	}
	if runewidth.StringWidth(first[:strings.Index(first, "aaaa")]) != runewidth.StringWidth(second[:strings.Index(second, "short")]) {
		t.Fatalf("titles are not aligned: %q / %q", first, second)
	}
	if !strings.Contains(first, "…  /work/app") || strings.Count(first, "a") <= 30 || !strings.HasSuffix(first, "Unknown time │") || !strings.HasSuffix(second, "Just now │") {
		t.Fatalf("titles or right-aligned times incorrect: %q / %q", first, second)
	}
	for _, line := range lines {
		if runewidth.StringWidth(stripANSI(line)) != 80 {
			t.Fatalf("unexpected width: %q", line)
		}
	}
}
