package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type ReasoningOptionsControls interface {
	ReasoningOptions(context.Context, string) ([]string, error)
}
type reasoningDialog struct {
	open, loading       bool
	seq                 uint64
	model               string
	title               string
	options             []string
	selected            int
	err                 string
	row, first, visible int
}
type reasoningOptionsMsg struct {
	options    []string
	err        error
	epoch, seq uint64
	model      string
}

func (d *reasoningDialog) close() { d.open = false; d.loading = false; d.seq++ }
func (m *Model) openReasoningDialog() tea.Cmd {
	d := &m.reasoningDialog
	d.seq++
	d.open = true
	d.loading = true
	d.options = nil
	d.err = ""
	d.model = m.model
	d.selected = 0
	client, id, epoch := m.current()
	c, ok := client.(ReasoningOptionsControls)
	if !ok {
		d.loading = false
		d.err = "Reasoning options unavailable for this backend"
		return nil
	}
	seq, model := d.seq, d.model
	return func() tea.Msg {
		options, err := c.ReasoningOptions(context.Background(), id)
		return reasoningOptionsMsg{options: options, err: err, epoch: epoch, seq: seq, model: model}
	}
}
func (d *reasoningDialog) lines(width int) []string {
	if !d.open {
		return nil
	}
	w := selectorBoxWidth(width)
	inner := w - 4
	line := func(s string) string {
		s = ansi.Truncate(s, inner, "")
		if n := lipgloss.Width(s); n < inner {
			s += strings.Repeat(" ", inner-n)
		}
		return "│ " + s + " │"
	}
	title := d.title
	if title == "" {
		title = "Select reasoning effort"
	}
	lines := []string{dialogTop(w, title)}
	switch {
	case d.loading:
		lines = append(lines, line(mutedStyle.Render("loading…")))
	case d.err != "" && len(d.options) == 0:
		lines = append(lines, line(errorStyle.Render("! "+d.err)))
	case len(d.options) == 0:
		lines = append(lines, line(mutedStyle.Render("not supported by this model")))
	default:
		for i, value := range d.options {
			label := value
			if value == "" {
				label = "default"
			}
			prefix := "  "
			if i == d.selected {
				prefix = "› "
				label = paletteSelectedStyle.Render(prefix + label)
			} else {
				label = prefix + label
			}
			lines = append(lines, line(label))
		}
		if d.err != "" {
			lines = append(lines, line(errorStyle.Render("! "+d.err)))
		}
	}
	return append(lines, line(mutedStyle.Render("↑/↓ choose · enter apply · esc cancel")), "╰"+strings.Repeat("─", w-2)+"╯")
}
func (m *Model) applyReasoning(value string) tea.Cmd {
	client, id, epoch := m.current()
	c, ok := client.(Controls)
	if !ok {
		m.reasoningDialog.err = "Reasoning is unavailable for this backend"
		return nil
	}
	seq := m.reasoningDialog.seq
	m.reasoningDialog.loading = true
	m.reasoningDialog.err = ""
	return func() tea.Msg {
		err := c.Command(context.Background(), id, "reasoning", value)
		return reasoningMsg{value: value, err: err, epoch: epoch, seq: seq}
	}
}
func (d *reasoningDialog) selectOption(index int) (string, error) {
	if d.loading || index < 0 || index >= len(d.options) {
		return "", fmt.Errorf("no reasoning option selected")
	}
	return d.options[index], nil
}
