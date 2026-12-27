package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"fmt"
	"strings"
)

type EcosystemItem struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	Health      string `json:"health,omitempty"`
	Error       string `json:"error,omitempty"`
	ToolCount   int    `json:"toolCount,omitempty"`
	Removable   bool   `json:"removable,omitempty"`
}
type EcosystemControls interface {
	Ecosystem(context.Context, string, string, string, string, string, string, bool, bool) ([]EcosystemItem, error)
}
type ecosystemMsg struct {
	items      []EcosystemItem
	kind       string
	epoch, seq uint64
	err        error
}

func (m *Model) ecosystemList(kind string) tea.Cmd {
	d := &m.jumptoDialog
	d.seq++
	d.open = true
	d.loading = true
	d.tree = false
	d.settings = false
	d.skillpick = false
	d.theme = false
	d.ecosystem = kind
	d.items = nil
	d.err = ""
	d.selected = 0
	d.query.SetValue("")
	_ = d.query.Focus()
	client, id, epoch := m.current()
	c, ok := client.(EcosystemControls)
	if !ok {
		d.loading = false
		d.err = "management unavailable"
		return nil
	}
	seq := d.seq
	return func() tea.Msg {
		items, err := c.Ecosystem(context.Background(), id, kind, "list", "", "", "", false, false)
		return ecosystemMsg{items: items, kind: kind, epoch: epoch, seq: seq, err: err}
	}
}

// skillPicker opens the ecosystem selector in "pick" mode: choosing a skill
// inserts an @name reference into the composer instead of toggling state.
func (m *Model) skillPicker() tea.Cmd {
	cmd := m.ecosystemList("skill")
	m.jumptoDialog.skillpick = true
	return cmd
}

// skillPick inserts the chosen skill reference into the composer. The
// trailing "@" that opened the picker is replaced by "@name ".
func (m *Model) skillPick(item jumptoMessage) tea.Cmd {
	m.jumptoDialog.close()
	m.jumptoDialog.skillpick = false
	if item.parent != "on" {
		m.recordError(fmt.Errorf("skill %q is disabled; enable it via /skill list", item.id))
		return nil
	}
	m.input = strings.TrimSuffix(m.input, "@")
	m.insertInput("@" + item.id + " ")
	return nil
}
func (m *Model) ecosystemToggle(item jumptoMessage) tea.Cmd {
	client, id, epoch := m.current()
	c, ok := client.(EcosystemControls)
	if !ok {
		return nil
	}
	d := &m.jumptoDialog
	d.loading = true
	d.seq++
	seq := d.seq
	kind := d.ecosystem
	enabled := item.parent != "on"
	return func() tea.Msg {
		_, err := c.Ecosystem(context.Background(), id, kind, "toggle", item.id, "", "", enabled, true)
		if err != nil {
			return ecosystemMsg{kind: kind, epoch: epoch, seq: seq, err: err}
		}
		items, err := c.Ecosystem(context.Background(), id, kind, "list", "", "", "", false, false)
		return ecosystemMsg{items: items, kind: kind, epoch: epoch, seq: seq, err: err}
	}
}
func (m *Model) ecosystemCommand(kind, arg string) tea.Cmd {
	fields := strings.Fields(arg)
	if len(fields) == 0 || fields[0] == "list" {
		return m.ecosystemList(kind)
	}
	action := fields[0]
	name, source, transport := "", "", ""
	if kind == "skill" && action == "install" && len(fields) >= 2 {
		source = fields[1]
		if len(fields) == 3 {
			name = fields[2]
		} else if len(fields) > 3 {
			m.recordError(fmt.Errorf("usage: /skill install ABSOLUTE_PATH [NAME]"))
			return nil
		}
	}
	if kind == "mcp" && action == "connect" && len(fields) >= 4 {
		name = fields[1]
		transport = fields[2]
		source = strings.Join(fields[3:], " ")
	}
	if (action == "remove" || action == "delete") && len(fields) == 2 {
		return m.confirmEcosystem(ecosystemPending{kind: kind, action: "remove", name: fields[1]})
	}
	if source == "" && len(fields) == 1 && ((kind == "skill" && action == "install") || (kind == "mcp" && action == "connect")) {
		return m.openEcosystemForm(kind)
	}
	if source == "" {
		if kind == "mcp" {
			m.recordError(fmt.Errorf("usage: /mcp [list | connect NAME stdio|http SOURCE | remove NAME]"))
		} else if kind == "extension" {
			m.recordError(fmt.Errorf("usage: /extension [list]"))
		} else {
			m.recordError(fmt.Errorf("usage: /skill [list | install ABSOLUTE_PATH [NAME] | remove NAME]"))
		}
		return nil
	}
	return m.confirmEcosystem(ecosystemPending{kind: kind, action: action, name: name, source: source, transport: transport})
}
func (m *Model) confirmEcosystem(p ecosystemPending) tea.Cmd {
	d := &m.jumptoDialog
	d.seq++
	d.open = true
	d.loading = false
	d.settings = false
	d.skillpick = false
	d.theme = false
	d.tree = false
	d.ecosystem = "confirm"
	d.err = ""
	d.selected = 0
	d.query.SetValue("")
	_ = d.query.Focus()
	d.items = []jumptoMessage{{id: "confirm", role: "Confirm", text: fmt.Sprintf("%s %s %s %s %s (global)", p.kind, p.action, p.name, p.transport, p.source)}, {id: "cancel", role: "Cancel", text: "do not make changes"}}
	m.ecoPending = p
	return nil
}

type ecosystemPending struct{ kind, action, name, source, transport string }

func (m *Model) ecosystemConfirm(item jumptoMessage) tea.Cmd {
	p := m.ecoPending
	if p.kind == "theme" {
		if item.id != "confirm" {
			return m.openThemeList()
		}
		installed, err := installTheme(p.source, p.name)
		if err != nil {
			m.jumptoDialog.err = err.Error()
			return nil
		}
		_ = applyTheme(installed)
		m.markTranscriptDirty()
		return m.openThemeList()
	}
	if item.id != "confirm" {
		return m.ecosystemList(p.kind)
	}
	c, id, epoch := m.current()
	backend, ok := c.(EcosystemControls)
	if !ok {
		return nil
	}
	d := &m.jumptoDialog
	d.loading = true
	d.seq++
	seq := d.seq
	return func() tea.Msg {
		_, err := backend.Ecosystem(context.Background(), id, p.kind, p.action, p.name, p.source, p.transport, false, true)
		if err != nil {
			return ecosystemMsg{kind: "confirm", epoch: epoch, seq: seq, err: err}
		}
		items, err := backend.Ecosystem(context.Background(), id, p.kind, "list", "", "", "", false, false)
		return ecosystemMsg{items: items, kind: p.kind, epoch: epoch, seq: seq, err: err}
	}
}
