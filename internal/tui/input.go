package tui

import (
	"context"
	"fmt"
	"really-light-agent/internal/session"
	"strings"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/mattn/go-runewidth"
)

const maxPromptHistory = 50

func (m *Model) cursorPos() int {
	n := len([]rune(m.input))
	if m.inputCursor < 0 || m.inputCursor > n {
		return n
	}
	return m.inputCursor
}
func (m *Model) insertInput(text string) {
	r := []rune(m.input)
	pos := m.cursorPos()
	m.input = string(r[:pos]) + text + string(r[pos:])
	m.inputCursor = pos + len([]rune(text))
}

func composerModelLine(model, reasoning string, width int) string {
	provider, name, hasProvider := strings.Cut(model, "/")
	if !hasProvider {
		name, provider = model, ""
	}
	main := "  " + strings.TrimSpace(sanitize(name))
	if reasoning = strings.TrimSpace(sanitize(reasoning)); reasoning != "" {
		main += " " + reasoning
	}
	main = clipText(main, width)
	used := runewidth.StringWidth(main)
	result := inputBlockStyle.Render(main)
	if provider != "" && used < width {
		part := clipText(" "+sanitize(provider), width-used)
		result += inputMutedStyle.Render(part)
		used += runewidth.StringWidth(part)
	}
	if used < width {
		result += inputBlockStyle.Render(strings.Repeat(" ", width-used))
	}
	return result
}

func (m *Model) addPromptHistory(prompt string) {
	if strings.TrimSpace(prompt) == "" {
		return
	}
	if n := len(m.promptHistory); n > 0 && m.promptHistory[n-1] == prompt {
		m.historyIndex = -1
		return
	}
	m.promptHistory = append(m.promptHistory, prompt)
	if len(m.promptHistory) > maxPromptHistory {
		m.promptHistory = append([]string(nil), m.promptHistory[len(m.promptHistory)-maxPromptHistory:]...)
	}
	m.historyIndex = -1
}

func (m *Model) historyMove(delta int) {
	if len(m.promptHistory) == 0 {
		return
	}
	if delta < 0 {
		if m.historyIndex < 0 {
			m.historyIndex = len(m.promptHistory) - 1
		} else if m.historyIndex > 0 {
			m.historyIndex--
		}
		m.input = m.promptHistory[m.historyIndex]
		m.inputCursor = -1
		return
	}
	if m.historyIndex < 0 {
		return
	}
	if m.historyIndex >= len(m.promptHistory)-1 {
		m.historyIndex = -1
		m.input = ""
		m.inputCursor = -1
		return
	}
	m.historyIndex++
	m.input = m.promptHistory[m.historyIndex]
	m.inputCursor = -1
}

func trimLastWord(s string) string {
	s = strings.TrimRight(s, " \t")
	if s == "" {
		return ""
	}
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ' ' || s[i] == '\t' || s[i] == '\n' {
			return s[:i+1]
		}
	}
	return ""
}

const maxComposerLines = 6

const longPasteChars = 1000

func (m *Model) insertPaste(text string) {
	if len([]rune(text)) <= longPasteChars && strings.Count(text, "\n") < 4 {
		m.insertInput(text)
		return
	}
	if m.pastes == nil {
		m.pastes = make(map[string]string)
	}
	var marker string
	for {
		m.pasteCounter++
		marker = fmt.Sprintf("[Pasted %d chars #%d]", len([]rune(text)), m.pasteCounter)
		if !strings.Contains(m.input, marker) && !strings.Contains(text, marker) {
			break
		}
	}
	m.pastes[marker] = text
	m.insertInput(marker)
}

func (m *Model) expandPastes(input string) string {
	// One pass prevents text inside a paste from being interpreted as a marker.
	var pairs []string
	for marker, text := range m.pastes {
		pairs = append(pairs, marker, text)
	}
	return strings.NewReplacer(pairs...).Replace(input)
}

func (m *Model) pasteKey(k tea.Key) bool {
	pos := m.cursorPos()
	for marker := range m.pastes {
		start := 0
		for {
			i := strings.Index(string([]rune(m.input)[start:]), marker)
			if i < 0 {
				break
			}
			begin := start + len([]rune(string([]rune(m.input)[start:])[:i]))
			end := begin + len([]rune(marker))
			if (k.Code == tea.KeyLeft && pos == end) || (k.Code == tea.KeyRight && pos == begin) {
				if k.Code == tea.KeyLeft {
					m.inputCursor = begin
				} else {
					m.inputCursor = end
				}
				return true
			}
			if (k.Code == tea.KeyBackspace && pos == end) || (k.Code == tea.KeyDelete && pos == begin) {
				r := []rune(m.input)
				m.input = string(r[:begin]) + string(r[end:])
				m.inputCursor = begin
				return true
			}
			start = end
		}
	}
	return false
}

func composerPadding(height int, hasModel bool) (top, gap, bottom int) {
	if height < 8 {
		return 0, 0, 0
	}
	if !hasModel {
		return 1, 0, 1
	}
	if height < 12 {
		return 1, 1, 0
	}
	return 1, 1, 1
}

func composerLines(input string, width int) []string {
	lines := composerAllLines(input, width)
	if len(lines) > maxComposerLines {
		lines = lines[len(lines)-maxComposerLines:]
	}
	return lines
}

func composerAllLines(input string, width int) []string {
	if width < 16 {
		width = 16
	}
	innerWidth := width - 8
	var content []string
	for _, paragraph := range strings.Split(input, "\n") {
		if paragraph == "" {
			content = append(content, "")
			continue
		}
		line := ""
		lineWidth := 0
		for _, r := range paragraph {
			w := runewidth.RuneWidth(r)
			if lineWidth+w > innerWidth && line != "" {
				content = append(content, line)
				line = ""
				lineWidth = 0
			}
			line += string(r)
			lineWidth += w
		}
		content = append(content, line)
	}
	if len(content) == 0 {
		content = []string{""}
	}
	lines := make([]string, len(content))
	for i, line := range content {
		prefix := "      "
		if i == 0 {
			prefix = "  >>> "
		}
		lines[i] = prefix + line
	}
	return lines
}

func composerCursor(input string, width int) (x, row int) {
	lines := composerAllLines(input, width)
	if len(lines) == 0 {
		return 6, 0
	}
	last := lines[len(lines)-1]
	prefix := "      "
	if len(lines) == 1 {
		prefix = "  >>> "
	}
	return runewidth.StringWidth(prefix) + runewidth.StringWidth(strings.TrimPrefix(last, prefix)), len(lines) - 1
}

func clipText(s string, width int) string {
	if width <= 0 || runewidth.StringWidth(s) <= width {
		return s
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		w := runewidth.RuneWidth(r)
		if used+w > width {
			break
		}
		b.WriteRune(r)
		used += w
	}
	return b.String()
}

// editComposer delegates standard text editing and word navigation to the
// Bubble Tea textarea. The surrounding TUI retains its own layout and shortcuts.
func (m *Model) editComposer(msg tea.KeyPressMsg) tea.Cmd {
	if msg.Key().Code == tea.KeyBackspace && msg.Key().Mod == 0 && len(m.images) > 0 {
		runes := []rune(m.input)
		pos := m.cursorPos()
		before := string(runes[:pos])
		for marker := range m.images {
			delLen := 0
			if strings.HasSuffix(before, marker+" ") {
				delLen = len([]rune(marker)) + 1
			} else if strings.HasSuffix(before, marker) {
				delLen = len([]rune(marker))
			}
			if delLen > 0 {
				nextRunes := append(append([]rune(nil), runes[:pos-delLen]...), runes[pos:]...)
				m.input = string(nextRunes)
				m.inputCursor = pos - delLen
				delete(m.images, marker)
				return nil
			}
		}
	}
	editor := textarea.New()
	editor.CharLimit = 0
	editor.MaxHeight = 0
	editor.SetWidth(maxInt(16, m.width-8))
	editor.SetValue(m.input)
	editor.MoveToBegin()
	pos := m.cursorPos()
	prefix := []rune(m.input)[:pos]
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
		editor.CursorDown()
	}
	editor.SetCursorColumn(col)
	editor.Focus()
	editor, _ = editor.Update(msg)
	m.input = editor.Value()
	lines := strings.Split(m.input, "\n")
	offset := 0
	for i := 0; i < editor.Line() && i < len(lines); i++ {
		offset += len([]rune(lines[i])) + 1
	}
	m.inputCursor = offset + editor.Column()
	for marker := range m.pastes {
		if i := strings.Index(m.input, marker); i >= 0 {
			begin := len([]rune(m.input[:i]))
			end := begin + len([]rune(marker))
			if m.inputCursor > begin && m.inputCursor < end {
				if pos <= begin {
					m.inputCursor = begin
				} else {
					m.inputCursor = end
				}
			}
		}
	}
	return nil
}

type composerHistoryMsg struct {
	entries           []session.Entry
	before            uint64
	epoch, generation uint64
	err               error
}

func (m *Model) loadComposerHistory() tea.Cmd {
	client, ok := m.client.(HistoryBeforeControls)
	if !ok || m.historyLoading || m.historyExhausted {
		return nil
	}
	id, epoch, before := m.sessionID, m.epoch, m.historyBefore
	m.historyGeneration++
	generation := m.historyGeneration
	m.historyLoading = true
	return func() tea.Msg {
		entries, err := client.HistoryBefore(context.Background(), id, before, 200)
		next := uint64(0)
		if len(entries) > 0 {
			next = entries[0].Event().Seq
		}
		return composerHistoryMsg{entries: entries, before: next, epoch: epoch, generation: generation, err: err}
	}
}

func (m *Model) canNavigatePromptHistory() bool {
	if m.input == "" {
		return true
	}
	return m.historyIndex >= 0 && m.historyIndex < len(m.promptHistory) && m.input == m.promptHistory[m.historyIndex] && (m.cursorPos() == 0 || m.cursorPos() == len([]rune(m.input)))
}
