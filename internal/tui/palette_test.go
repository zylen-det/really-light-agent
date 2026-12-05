package tui

import (
	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
	"strings"
	"testing"
)

func TestSlashOpensAndFiltersCommandPalette(t *testing.T) {
	f := &slashFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	m.Update(tea.KeyPressMsg(tea.Key{Text: "/"}))
	if !m.palette.open || m.input != "/" {
		t.Fatalf("palette did not open: open=%v input=%q", m.palette.open, m.input)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "co"}))
	if got := m.paletteQuery(); got != "co" {
		t.Fatalf("palette query=%q", got)
	}
	if got := m.paletteMatches(); !containsPaletteItem(got, "compact") || !containsPaletteItem(got, "connect") {
		t.Fatalf("filtered commands=%v", got)
	}
	if got := m.View().Content; !strings.Contains(got, "/compact") {
		t.Fatalf("filtered palette omitted compact command: %q", got)
	}
}

func containsPaletteItem(items []paletteItem, name string) bool {
	for _, item := range items {
		if item.name == name {
			return true
		}
	}
	return false
}

func TestCommandPaletteEnterExecutesAndEscapeCloses(t *testing.T) {
	f := &slashFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	m.Update(tea.KeyPressMsg(tea.Key{Text: "/"}))
	m.input = "/mcp"
	m.paletteClamp()
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("palette enter returned no command")
	}
	m.Update(cmd())
	if f.last != "mcp " {
		t.Fatalf("executed command=%q", f.last)
	}
	if m.palette.open {
		t.Fatal("palette remained open after enter")
	}

	m.Update(tea.KeyPressMsg(tea.Key{Text: "/"}))
	if !m.palette.open {
		t.Fatal("second palette did not open")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.palette.open || m.input != "" {
		t.Fatalf("escape did not close palette: open=%v input=%q", m.palette.open, m.input)
	}
}

func TestPalettePrioritizesTitleBeforeDescription(t *testing.T) {
	m := New(Options{})
	m.input = "/model"
	got := m.paletteMatches()
	if len(got) == 0 || got[0].name != "model" {
		t.Fatalf("matches: %+v", got)
	}
}
