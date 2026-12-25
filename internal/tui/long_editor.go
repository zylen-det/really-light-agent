package tui

import (
	"strings"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
)

type longTextEditor struct {
	title    string
	textarea textarea.Model
}

func newLongTextEditor(value string, cursor, width, height int) *longTextEditor {
	e := &longTextEditor{textarea: textarea.New()}
	e.textarea.CharLimit = 0
	e.textarea.MaxHeight = 0
	e.textarea.ShowLineNumbers = true
	e.textarea.SetVirtualCursor(false)
	e.resize(width, height)
	e.textarea.SetValue(value)
	e.textarea.MoveToBegin()
	prefix := []rune(value)[:cursor]
	row, col := 0, 0
	for _, r := range prefix {
		if r == '\n' {
			row++
			col = 0
		} else {
			col++
		}
	}
	for i := 0; i < row; i++ {
		e.textarea.CursorDown()
	}
	e.textarea.SetCursorColumn(col)
	e.textarea.Focus()
	return e
}

func (e *longTextEditor) resize(width, height int) {
	e.textarea.SetWidth(maxInt(1, width))
	e.textarea.SetHeight(maxInt(1, height-2))
}

func (e *longTextEditor) cursorPos() int {
	lines := strings.Split(e.textarea.Value(), "\n")
	pos := e.textarea.Column()
	for i := 0; i < e.textarea.Line() && i < len(lines); i++ {
		pos += len([]rune(lines[i])) + 1
	}
	return pos
}

func (e *longTextEditor) view(width int) tea.View {
	heading := e.title
	if heading == "" {
		heading = "Edit prompt"
	}
	title := mutedStyle.Render(clipText(heading+" · Ctrl+S save · Esc cancel", width))
	view := tea.NewView(title + "\n" + e.textarea.View() + "\n" + mutedStyle.Render(clipText("Enter inserts a new line", width)))
	view.AltScreen = true
	view.Cursor = e.textarea.Cursor()
	if view.Cursor != nil {
		view.Cursor.Position.Y++
	}
	return view
}
