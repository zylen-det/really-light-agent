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
	if !m.palette.open || m.input != "" {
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
	m.palette.query = "mcp"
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
	m.palette.query = "model"
	got := m.paletteMatches()
	if len(got) == 0 || got[0].name != "model" {
		t.Fatalf("matches: %+v", got)
	}
}

func TestPalettePreservesDraftInBrowseMode(t *testing.T) {
	m := New(Options{})
	m.input, m.inputCursor, m.browsing = "unfinished prompt", 4, true
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'k', Mod: tea.ModCtrl}))
	if !m.palette.open || m.input != "unfinished prompt" {
		t.Fatal("palette did not open")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "help"}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.input != "unfinished prompt" || m.inputCursor != 4 || !m.browsing {
		t.Fatal("draft not restored")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'k', Mod: tea.ModCtrl}))
	m.Update(tea.KeyPressMsg(tea.Key{Text: "help"}))
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil || m.input != "unfinished prompt" || m.inputCursor != 4 {
		t.Fatal("command lost draft")
	}
}

func TestPaletteQueryIndependentFromComposer(t *testing.T) {
	m := New(Options{})
	m.input, m.inputCursor = "/unfinished draft", 3
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'k', Mod: tea.ModCtrl}))
	m.Update(tea.KeyPressMsg(tea.Key{Text: "mod"}))
	if m.input != "/unfinished draft" || m.inputCursor != 3 || m.paletteQuery() != "mod" {
		t.Fatal("palette modified composer")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if m.input != "/unfinished draft" || m.paletteQuery() != "model" {
		t.Fatal("tab modified composer or failed to complete")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.input != "/unfinished draft" || m.inputCursor != 3 {
		t.Fatal("escape modified composer")
	}
}

func TestComposerHistoryRestoresSessionAndStashedDraft(t *testing.T) {
	f := &pagingClient{entries: []session.Entry{{Seq: 1, Type: "message", Role: "user", Text: "first"}, {Seq: 2, Type: "message", Role: "user", Text: "second"}}}
	m := New(Options{Client: f, SessionID: "s"})
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
	if cmd == nil {
		t.Fatal("history not requested")
	}
	m.Update(cmd())
	if m.input != "second" {
		t.Fatalf("latest=%q", m.input)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
	if m.input != "first" {
		t.Fatalf("older=%q", m.input)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	if m.input != "second" {
		t.Fatalf("newer=%q", m.input)
	}
	m.input = "draft\nuntouched"
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'u', Mod: tea.ModCtrl}))
	if m.input != "" {
		t.Fatal("did not clear")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
	if m.input != "draft\nuntouched" {
		t.Fatalf("draft=%q", m.input)
	}
}

func TestPaletteSubcommandsAreNested(t *testing.T) {
	for _, parent := range []string{"skill", "mcp"} {
		t.Run(parent, func(t *testing.T) {
			m := New(Options{Client: &ecoFake{}, SessionID: "s"})
			m.openPalette()
			m.palette.query = parent
			for _, item := range m.paletteMatches() {
				if strings.Contains(item.name, " ") {
					t.Fatalf("flattened command %q", item.name)
				}
			}
			m.paletteKey(tea.Key{Code: ' ', Text: " "})
			if !m.palette.open || m.palette.parent != parent {
				t.Fatal("space did not open submenu")
			}
			items := m.paletteMatches()
			if len(items) != 2 || items[0].name != "list" {
				t.Fatalf("submenu: %+v", items)
			}
			m.paletteKey(tea.Key{Code: tea.KeyEscape})
			if !m.palette.open || m.palette.parent != "" || m.palette.query != parent {
				t.Fatal("escape did not return to parent")
			}
		})
	}
}
func TestPaletteSubcommandEnter(t *testing.T) {
	f := &ecoFake{}
	m := New(Options{Client: f, SessionID: "s"})
	m.openPalette()
	m.palette.query = "skill"
	m.paletteKey(tea.Key{Code: ' ', Text: " "})
	cmd, _ := m.paletteKey(tea.Key{Code: tea.KeyEnter})
	if cmd == nil || !m.jumptoDialog.open {
		t.Fatal("list did not execute")
	}
	m.Update(cmd())
	m.openPalette()
	m.palette.query = "skill"
	m.paletteKey(tea.Key{Code: ' ', Text: " "})
	m.palette.selected = 1
	m.paletteKey(tea.Key{Code: tea.KeyEnter})
	if m.palette.open || !m.ecoForm.open {
		t.Fatalf("input=%q", m.input)
	}
}

func TestPaletteShowsSubcommandHintsAndNoSlashOnSubitems(t *testing.T) {
	m := New(Options{})
	m.openPalette()
	m.palette.query = "skill"
	lines := strings.Join(m.paletteLines(), "\n")
	if !strings.Contains(lines, "/skill") || !strings.Contains(lines, "[list]") || !strings.Contains(lines, "[install]") {
		t.Fatalf("missing submenu hint: %q", lines)
	}
	m.paletteKey(tea.Key{Code: ' ', Text: " "})
	lines = strings.Join(m.paletteLines(), "\n")
	if !strings.Contains(lines, "list") || !strings.Contains(lines, "install") || strings.Contains(lines, "/list") || strings.Contains(lines, "/install") {
		t.Fatalf("submenu labels: %q", lines)
	}
}
