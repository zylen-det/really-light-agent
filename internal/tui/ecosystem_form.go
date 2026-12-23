package tui

import (
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"path/filepath"
	"strings"
)

type ecosystemForm struct {
	open                    bool
	kind                    string
	focus                   int
	name, source, transport textinput.Model
	err                     string
}

func newEcosystemForm() ecosystemForm {
	return ecosystemForm{name: providerInput("optional name", 128), source: providerInput("absolute path", 2048), transport: providerInput("stdio or http", 16)}
}
func (d *ecosystemForm) fields() []*textinput.Model {
	if d.kind == "skill" || d.kind == "theme" {
		return []*textinput.Model{&d.source, &d.name}
	}
	return []*textinput.Model{&d.name, &d.transport, &d.source}
}
func (d *ecosystemForm) setFocus(n int) tea.Cmd {
	fs := d.fields()
	for _, f := range fs {
		f.Blur()
	}
	d.focus = (n + len(fs)) % len(fs)
	return fs[d.focus].Focus()
}
func (d *ecosystemForm) close() {
	d.open = false
	for _, f := range d.fields() {
		f.Blur()
	}
}
func (m *Model) openEcosystemForm(kind string) tea.Cmd {
	d := &m.ecoForm
	d.open = true
	d.kind = kind
	d.err = ""
	d.name.SetValue("")
	d.source.SetValue("")
	d.transport.SetValue("stdio")
	switch kind {
	case "skill":
		d.source.Placeholder = "absolute skill directory"
		d.name.Placeholder = "optional name"
	case "theme":
		d.source.Placeholder = "absolute theme JSON file"
		d.name.Placeholder = "optional name"
	default:
		d.source.Placeholder = "command or HTTPS URL"
		d.name.Placeholder = "server name"
	}
	return d.setFocus(0)
}
func (d *ecosystemForm) pending() (ecosystemPending, error) {
	p := ecosystemPending{kind: d.kind, name: strings.TrimSpace(d.name.Value()), source: strings.TrimSpace(d.source.Value())}
	switch d.kind {
	case "skill":
		p.action = "install"
		if !filepath.IsAbs(p.source) {
			return p, fmt.Errorf("skill path must be absolute")
		}
	case "theme":
		p.action = "install"
		if !filepath.IsAbs(p.source) {
			return p, fmt.Errorf("theme path must be absolute")
		}
	default:
		p.action = "connect"
		p.transport = strings.ToLower(strings.TrimSpace(d.transport.Value()))
		if p.name == "" || p.source == "" || (p.transport != "stdio" && p.transport != "http") {
			return p, fmt.Errorf("name, source and transport (stdio or http) required")
		}
	}
	return p, nil
}
func (d *ecosystemForm) update(v tea.KeyPressMsg) (tea.Cmd, bool) {
	k := tea.Key(v)
	switch {
	case k.Code == tea.KeyEscape:
		d.close()
		return nil, false
	case k.Code == tea.KeyTab && k.Mod&tea.ModShift != 0:
		return d.setFocus(d.focus - 1), false
	case k.Code == tea.KeyTab || k.Code == tea.KeyDown:
		return d.setFocus(d.focus + 1), false
	case k.Code == tea.KeyUp:
		return d.setFocus(d.focus - 1), false
	case k.Code == tea.KeyEnter || (k.Mod&tea.ModCtrl != 0 && k.Code == 's'):
		return nil, true
	}
	f := d.fields()[d.focus]
	updated, cmd := f.Update(v)
	*f = updated
	return cmd, false
}
func (d *ecosystemForm) paste(content string) tea.Cmd {
	f := d.fields()[d.focus]
	updated, cmd := f.Update(tea.PasteMsg{Content: content})
	*f = updated
	return cmd
}
func (d *ecosystemForm) lines(width int) []string {
	if !d.open {
		return nil
	}
	w := selectorBoxWidth(width)
	inner := w - 4
	line := func(body string) string {
		body = ansi.Truncate(body, inner, "")
		if n := lipgloss.Width(body); n < inner {
			body += strings.Repeat(" ", inner-n)
		}
		return "│ " + body + " │"
	}
	title := "Install skill · global"
	labels := []string{"Source path", "Name (optional)"}
	switch d.kind {
	case "theme":
		title = "Install theme · global"
	case "mcp":
		title = "Connect MCP · global"
		labels = []string{"Name", "Transport (stdio/http)", "Command or HTTPS URL"}
	}
	lines := []string{dialogTop(w, title)}
	for i, f := range d.fields() {
		f.SetWidth(maxInt(1, inner-len(labels[i])-4))
		mark := "  "
		if i == d.focus {
			mark = "› "
		}
		lines = append(lines, line(mark+labels[i]+": "+f.View()))
	}
	if d.err != "" {
		lines = append(lines, line("Error: "+d.err))
	}
	lines = append(lines, line("tab / ↑↓ field · enter confirm · esc cancel"), "╰"+strings.Repeat("─", w-2)+"╯")
	return lines
}
