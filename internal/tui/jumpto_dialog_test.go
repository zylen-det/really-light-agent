package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/mattn/go-runewidth"

	"really-light-agent/internal/session"
)

type jumptoFake struct {
	fakeClient
	entries   []session.Entry
	history   []session.Entry
	beforeHit uint64
}

func (f *jumptoFake) History(_ context.Context, _ string, offset, limit int) ([]session.Entry, error) {
	entries := f.history
	if entries == nil {
		entries = f.entries
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= len(entries) {
		return nil, nil
	}
	end := offset + limit
	if end > len(entries) {
		end = len(entries)
	}
	return entries[offset:end], nil
}

func (f *jumptoFake) HistoryBefore(_ context.Context, _ string, before uint64, limit int) ([]session.Entry, error) {
	f.beforeHit = before
	entries := f.history
	if entries == nil {
		entries = f.entries
	}
	var out []session.Entry
	for _, entry := range entries {
		if before == 0 || entry.Event().Seq < before {
			out = append(out, entry)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (f *jumptoFake) HistoryAfter(_ context.Context, _ string, after uint64, limit int) ([]session.Entry, error) {
	entries := f.history
	if entries == nil {
		entries = f.entries
	}
	var out []session.Entry
	for _, entry := range entries {
		if entry.Event().Seq > after {
			out = append(out, entry)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func newJumptoModel(t *testing.T) *Model {
	t.Helper()
	f := &jumptoFake{}
	for i := 1; i <= 300; i++ {
		role := "assistant"
		if i%2 == 1 {
			role = "user"
		}
		f.entries = append(f.entries, session.Entry{Seq: uint64(i), ID: fmt.Sprint(i), Type: "message", Role: role, Text: fmt.Sprintf("message %d", i)})
	}
	// The selector lists the first page from the backend, like /tree does.
	f.history = f.entries[:200]
	m := New(Options{Client: f, SessionID: "s"})
	m.width, m.height = 80, 24
	for _, entry := range f.entries[250:] {
		m.applyEvent(entry.Event())
	}
	return m
}

func TestJumptoDialogOpensWithoutArgument(t *testing.T) {
	m := newJumptoModel(t)
	m.input = "/jumpto"
	cmd := m.commandInput()
	if cmd == nil || !m.jumptoDialog.open || !m.jumptoDialog.loading {
		t.Fatalf("selector did not open: cmd=%v open=%v loading=%v", cmd, m.jumptoDialog.open, m.jumptoDialog.loading)
	}
	m.Update(cmd())
	if m.jumptoDialog.loading || m.jumptoDialog.err != "" {
		t.Fatalf("entries not installed: %+v", m.jumptoDialog)
	}
	items := m.jumptoDialog.items
	if len(items) != 200 || items[0].seq != 1 || items[len(items)-1].seq != 200 {
		t.Fatalf("unexpected items: %d (%d..%d)", len(items), items[0].seq, items[len(items)-1].seq)
	}
	if items[0].role != "user" || items[1].role != "assistant" {
		t.Fatalf("unexpected roles: %+v", items[:2])
	}
}

func TestJumptoDialogEnterJumpsToMessage(t *testing.T) {
	m := newJumptoModel(t)
	m.input = "/jumpto"
	cmd := m.commandInput()
	m.Update(cmd())
	m.Update(tea.KeyPressMsg(tea.Key{Text: "message 3"}))
	matches := m.jumptoDialog.matches()
	if len(matches) == 0 {
		t.Fatal("filter matched nothing")
	}
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if m.jumptoDialog.open {
		t.Fatal("dialog stayed open after enter")
	}
	if cmd != nil {
		m.Update(cmd())
	}
	if m.past == nil {
		t.Fatal("jump did not load history page")
	}
	row := -1
	for r, seq := range m.past.messageRowOffsets {
		if seq == 3 && (row < 0 || r < row) {
			row = r
		}
	}
	if row < 0 {
		t.Fatal("message 3 not in loaded page")
	}
	if m.viewOffset != row {
		t.Fatalf("viewOffset %d does not target message 3 (row %d)", m.viewOffset, row)
	}
	rows := strings.Join(m.transcriptWithPermission(), "\n")
	if !strings.Contains(rows, "message 3") {
		t.Fatal("target message not visible")
	}
}

func TestJumptoDialogEscapeCloses(t *testing.T) {
	m := newJumptoModel(t)
	cmd := m.openJumptoDialog("")
	m.Update(cmd())
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.jumptoDialog.open {
		t.Fatal("escape did not close selector")
	}
}

func TestJumptoDialogMouseSelection(t *testing.T) {
	m := newJumptoModel(t)
	cmd := m.openJumptoDialog("")
	m.Update(cmd())
	m.View()
	_, cmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 3, Y: m.jumptoDialog.row + 1})
	if cmd == nil {
		t.Fatal("click did not select message")
	}
	if m.jumptoDialog.open {
		t.Fatal("dialog stayed open after click")
	}
	m.Update(cmd())
	if m.past == nil {
		t.Fatal("click jump did not load history")
	}
	item := m.jumptoDialog.matches()
	if len(item) == 0 {
		t.Fatal("no items")
	}
}

func TestJumptoDialogUsesSelectorFrame(t *testing.T) {
	d := newJumptoDialog()
	d.open = true
	d.items = []jumptoMessage{{seq: 1, role: "user", text: "hello"}, {seq: 2, role: "assistant", text: "world"}}
	for _, query := range []string{"", "hel", "中文 abc", strings.Repeat("长", 100)} {
		d.query.SetValue(query)
		lines := d.lines(80, 24)
		for _, line := range lines {
			if got := runewidth.StringWidth(stripANSI(line)); got != 80 {
				t.Fatalf("query %q: width %d: %q", query, got, line)
			}
		}
		if !strings.HasPrefix(stripANSI(lines[0]), "╭─ Jump to message ") || !strings.Contains(stripANSI(lines[1]), "Search ") {
			t.Fatalf("unexpected selector: %q", lines)
		}
	}
}

func TestJumptoDialogNumericArgumentPrefillsQuery(t *testing.T) {
	m := newJumptoModel(t)
	cmd := m.openJumptoDialog("12")
	if !m.jumptoDialog.open {
		t.Fatal("dialog did not open")
	}
	if m.jumptoDialog.query.Value() != "12" {
		t.Fatalf("prefill failed: %q", m.jumptoDialog.query.Value())
	}
	if cmd != nil {
		m.Update(cmd())
	}
	items := m.jumptoDialog.items
	if len(items) == 0 || items[0].seq == 0 {
		t.Fatalf("history not loaded into selector: %d items", len(items))
	}
}

func TestJumptoDialogScrollsSelection(t *testing.T) {
	m := newJumptoModel(t)
	cmd := m.openJumptoDialog("")
	m.Update(cmd())
	for i := 0; i < 5; i++ {
		m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	}
	if m.jumptoDialog.selected != 5 {
		t.Fatalf("selected = %d", m.jumptoDialog.selected)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
	if m.jumptoDialog.selected != 4 {
		t.Fatalf("selected = %d", m.jumptoDialog.selected)
	}
}

func TestJumptoDialogRendersInView(t *testing.T) {
	m := newJumptoModel(t)
	cmd := m.openJumptoDialog("")
	m.Update(cmd())
	content := stripANSI(m.View().Content)
	if !strings.Contains(content, "Jump to message") || !strings.Contains(content, "message 251") {
		t.Fatalf("selector missing from view: %q", content)
	}
}

func TestJumptoDialogAlignsColumnsAndUsesAvailableWidth(t *testing.T) {
	d := newJumptoDialog()
	d.open = true
	d.items = []jumptoMessage{
		{seq: 1, role: "user", text: strings.Repeat("a", 100)},
		{seq: 123, role: "assistant", text: strings.Repeat("b", 100)},
	}
	lines := d.lines(80, 24)
	first, second := stripANSI(lines[2]), stripANSI(lines[3])
	if runewidth.StringWidth(first[:strings.Index(first, "aaaa")]) != runewidth.StringWidth(second[:strings.Index(second, "bbbb")]) {
		t.Fatalf("message columns not aligned: %q / %q", first, second)
	}
	if strings.Count(first, "a") <= 30 || !strings.HasSuffix(first, " │") {
		t.Fatalf("preview did not fill available width: %q", first)
	}
	for _, line := range lines {
		if runewidth.StringWidth(stripANSI(line)) != 80 {
			t.Fatalf("unexpected line width: %q", line)
		}
	}
}
