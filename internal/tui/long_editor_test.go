package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestLongEditorPasteSaveAndCancel(t *testing.T) {
	m := New(Options{})
	m.input = "前文\nend"
	m.inputCursor = 2
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'e', Mod: tea.ModCtrl}))
	if m.longEditor == nil || m.longEditor.cursorPos() != 2 {
		t.Fatal("editor did not preserve cursor")
	}
	text := strings.Repeat("多行文字\n", 1000)
	m.Update(tea.PasteMsg{Content: text})
	m.Update(tea.KeyPressMsg(tea.Key{Code: 's', Mod: tea.ModCtrl}))
	if m.longEditor != nil || m.input != "前文"+text+"\nend" {
		t.Fatal("editor did not preserve pasted text")
	}
	if m.inputCursor != 2+len([]rune(text)) {
		t.Fatal("editor did not preserve saved cursor")
	}
	saved := m.input
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'e', Mod: tea.ModCtrl}))
	m.Update(tea.PasteMsg{Content: "discard"})
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.longEditor != nil || m.input != saved {
		t.Fatal("cancel changed draft")
	}
}
