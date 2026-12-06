package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestLongPasteExpandsOnSubmitAndInEditor(t *testing.T) {
	client := &fakeClient{}
	m := New(Options{Client: client, SessionID: "s"})
	pasted := strings.Repeat("字\n", 600)
	m.Update(tea.PasteMsg{Content: pasted})
	if !strings.Contains(m.input, "[Pasted 1200 chars #1]") {
		t.Fatalf("missing marker: %q", m.input)
	}
	marker := m.input
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'e', Mod: tea.ModCtrl}))
	if m.longEditor.textarea.Value() != pasted {
		t.Fatal("editor did not expand paste")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.input != marker {
		t.Fatal("cancel lost marker")
	}
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("no prompt command")
	}
	cmd()
	if len(client.prompts) != 1 || client.prompts[0] != strings.TrimSpace(pasted) {
		t.Fatal("prompt did not contain original text")
	}
}

func TestComposerScrollFollowsCursor(t *testing.T) {
	m := New(Options{})
	m.input = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight"
	m.inputCursor = 0
	view := m.View()
	if !strings.Contains(view.Content, "one") || strings.Contains(view.Content, "eight") {
		t.Fatal("top of draft is not visible")
	}
	m.inputCursor = len([]rune(m.input))
	view = m.View()
	if !strings.Contains(view.Content, "eight") || strings.Contains(view.Content, "one") {
		t.Fatal("bottom of draft is not visible")
	}
}
