package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// ModelOptionsControls is optional: transports that can expose the active
// provider catalog may implement it.
type ModelOptionsControls interface {
	ModelOptions(context.Context, string) ([]string, error)
}

type modelDialog struct {
	open     bool
	loading  bool
	seq      uint64
	query    textinput.Model
	items    []string
	selected int
	current  string
	err      string
}

func newSelectorInput(placeholder string) textinput.Model {
	q := textinput.New()
	q.Prompt = ""
	q.Placeholder = placeholder
	q.CharLimit = 256
	q.SetWidth(48)
	q.SetVirtualCursor(true)
	return q
}

func newModelDialog() modelDialog {
	return modelDialog{query: newSelectorInput("filter or custom model ID")}
}

func selectorBoxWidth(width int) int {
	return maxInt(10, width)
}

func dialogTop(width int, title string) string {
	heading := ansi.Truncate("─ "+title+" ", width-2, "")
	return "╭" + heading + strings.Repeat("─", maxInt(0, width-2-lipgloss.Width(heading))) + "╮"
}

func selectorFrame(width int, title string, query *textinput.Model) (int, int, []string, func(string) string) {
	boxWidth := selectorBoxWidth(width)
	inner := boxWidth - 4
	query.SetWidth(maxInt(1, inner-10))
	top := dialogTop(boxWidth, title)
	line := func(body string) string {
		body = ansi.Truncate(body, inner, "")
		if w := lipgloss.Width(body); w < inner {
			body += strings.Repeat(" ", inner-w)
		}
		return "│ " + body + " │"
	}
	return boxWidth, inner, []string{top, line(accentStyle.Render("Search ") + query.View())}, line
}

func (d *modelDialog) openWith(current, query string, options []string) tea.Cmd {
	d.seq++
	d.open = true
	d.loading = false
	d.err = ""
	d.current = strings.TrimSpace(current)
	d.items = normalizeModelOptions(d.current, options)
	d.query.SetValue(strings.TrimSpace(query))
	d.selected = 0
	d.selectCurrent()
	return d.query.Focus()
}

func (d *modelDialog) close() {
	d.seq++
	d.open = false
	d.loading = false
	d.err = ""
	d.query.Blur()
}

func normalizeModelOptions(_ string, options []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(options))
	add := func(x string) {
		x = strings.TrimSpace(x)
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	for _, x := range options {
		add(x)
	}
	sort.Strings(out)
	return out
}

func (d *modelDialog) matches() []string {
	q := strings.ToLower(strings.TrimSpace(d.query.Value()))
	if q == "" {
		return append([]string(nil), d.items...)
	}
	out := make([]string, 0, len(d.items))
	for _, x := range d.items {
		if searchRank(q, []string{x}, nil) >= 0 {
			out = append(out, x)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return searchRank(q, []string{out[i]}, nil) < searchRank(q, []string{out[j]}, nil)
	})
	return out
}

type modelDialogOption struct {
	value  string
	label  string
	custom bool
}

func (d *modelDialog) customCandidate() string {
	q := strings.TrimSpace(d.query.Value())
	if q == "" {
		return ""
	}
	for _, item := range d.items {
		if item == q {
			return ""
		}
	}
	return q
}

func (d *modelDialog) displayOptions() []modelDialogOption {
	matches := d.matches()
	custom := d.customCandidate()
	out := make([]modelDialogOption, 0, len(matches)+1)
	for _, x := range matches {
		out = append(out, modelDialogOption{value: x, label: x})
	}
	if custom != "" {
		out = append(out, modelDialogOption{
			value:  custom,
			label:  "Use custom model: " + custom,
			custom: true,
		})
	}
	return out
}

func (d *modelDialog) clamp() {
	items := d.displayOptions()
	if len(items) == 0 {
		d.selected = 0
		return
	}
	if d.selected < 0 {
		d.selected = len(items) - 1
	}
	if d.selected >= len(items) {
		d.selected = len(items) - 1
	}
}

func (d *modelDialog) selectCurrent() {
	items := d.displayOptions()
	for i, item := range items {
		if item.value == d.current {
			d.selected = i
			return
		}
	}
	d.clamp()
}

func (d *modelDialog) move(delta int) {
	items := d.displayOptions()
	if len(items) == 0 {
		return
	}
	d.selected = (d.selected + delta) % len(items)
	if d.selected < 0 {
		d.selected += len(items)
	}
}

func (d *modelDialog) paste(content string) tea.Cmd {
	if !d.open || d.loading {
		return nil
	}
	updated, cmd := d.query.Update(tea.PasteMsg{Content: content})
	d.query = updated
	d.selected = 0
	d.err = ""
	return cmd
}

// update returns selected=true only when Enter confirms a model.
func (d *modelDialog) update(msg tea.KeyPressMsg) (cmd tea.Cmd, consumed, selected bool, value string) {
	if !d.open {
		return nil, false, false, ""
	}
	k := msg.Key()
	if k.Code == tea.KeyEscape {
		d.close()
		return nil, true, false, ""
	}
	if d.loading {
		return nil, true, false, ""
	}
	switch k.Code {
	case tea.KeyUp:
		d.move(-1)
		return nil, true, false, ""
	case tea.KeyDown:
		d.move(1)
		return nil, true, false, ""
	case tea.KeyEnter:
		items := d.displayOptions()
		if len(items) == 0 {
			d.err = "no matching models"
			return nil, true, false, ""
		}
		d.err = ""
		d.loading = true
		return nil, true, true, items[d.selected].value
	}
	previous := d.query.Value()
	updated, inputCmd := d.query.Update(msg)
	d.query = updated
	if d.query.Value() != previous {
		d.selected = 0
	}
	d.clamp()
	d.err = ""
	return inputCmd, true, false, ""
}

func (d *modelDialog) lines(width int) []string {
	if !d.open {
		return nil
	}
	boxWidth, inner, lines, line := selectorFrame(width, "Select model", &d.query)
	if d.loading {
		lines = append(lines, line(accentStyle.Render("applying…")))
	} else if d.err != "" {
		lines = append(lines, line(errorStyle.Render("! "+clipText(d.err, inner-2))))
	} else {
		allItems := d.displayOptions()
		const maxItems = 8
		start := 0
		if len(allItems) > maxItems {
			start = d.selected - maxItems + 1
			if start < 0 {
				start = 0
			}
			if start+maxItems > len(allItems) {
				start = len(allItems) - maxItems
			}
		}
		end := min(len(allItems), start+maxItems)
		items := allItems[start:end]
		if len(items) == 0 {
			if len(d.items) == 0 && strings.TrimSpace(d.query.Value()) == "" {
				lines = append(lines, line(mutedStyle.Render("no models available · run /connect to add a provider")))
			} else {
				lines = append(lines, line(mutedStyle.Render("no matching models")))
			}
		} else {
			if start > 0 {
				lines = append(lines, line(mutedStyle.Render(fmt.Sprintf("  ↑ %d above", start))))
			}
			for i, item := range items {
				prefix := "  "
				if start+i == d.selected {
					prefix = "› "
				}
				label := prefix + item.label
				if item.value == d.current {
					label += "  (current)"
				}
				if start+i == d.selected {
					lines = append(lines, line(paletteSelectedStyle.Render(label)))
				} else {
					lines = append(lines, line(label))
				}
			}
			if end < len(allItems) {
				lines = append(lines, line(mutedStyle.Render(fmt.Sprintf("  ↓ %d more", len(allItems)-end))))
			}
		}
	}
	hint := "↑/↓ choose · enter apply · esc cancel"
	lines = append(lines, line(mutedStyle.Render(hint)), "╰"+strings.Repeat("─", boxWidth-2)+"╯")
	return lines
}

func (m *Model) openModelDialog(query string) tea.Cmd {
	client, sessionID, epoch := m.current()
	if _, ok := client.(Controls); !ok {
		m.recordError(fmt.Errorf("/model is unavailable for this client"))
		return nil
	}
	current := m.model
	if oc, ok := client.(ModelOptionsControls); ok {
		m.modelDialog.seq++
		dialogSeq := m.modelDialog.seq
		m.modelDialog.open = true
		m.modelDialog.loading = true
		m.modelDialog.err = ""
		m.modelDialog.current = current
		m.modelDialog.query.SetValue(strings.TrimSpace(query))
		m.modelDialog.selected = 0
		return tea.Batch(m.modelDialog.query.Focus(), func() tea.Msg {
			items, err := oc.ModelOptions(context.Background(), sessionID)
			return modelOptionsMsg{items: items, err: err, epoch: epoch, seq: dialogSeq}
		})
	}
	return m.modelDialog.openWith(current, query, nil)
}

type modelOptionsMsg struct {
	items []string
	err   error
	epoch uint64
	seq   uint64
}

func (m *Model) applyModel(model string) tea.Cmd {
	client, sessionID, epoch := m.current()
	dialogSeq := m.modelDialog.seq
	c, ok := client.(Controls)
	if !ok {
		m.modelDialog.loading = false
		m.modelDialog.err = "/model is unavailable for this client"
		return nil
	}
	return func() tea.Msg {
		err := c.Command(context.Background(), sessionID, "model", model)
		return modelApplyMsg{model: model, err: err, epoch: epoch, seq: dialogSeq}
	}
}

type modelApplyMsg struct {
	model string
	err   error
	epoch uint64
	seq   uint64
}
