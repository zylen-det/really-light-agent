package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
)

type pasteErrorMsg struct{ err error }

func isPasteKey(k tea.Key) bool {
	return k.Mod&tea.ModCtrl != 0 && (k.Code == 'v' || k.Code == 'V')
}

func clipboardPasteCmd() tea.Cmd {
	return func() tea.Msg {
		content, err := clipboard.ReadAll()
		if err != nil {
			return pasteErrorMsg{err: err}
		}
		return tea.PasteMsg{Content: normalizePaste(content)}
	}
}

func normalizePaste(content string) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	return sanitize(content)
}
