package tui

import (
	tea "charm.land/bubbletea/v2"
	"strings"
)

func (m *Model) openSettingsDialog() tea.Cmd {
	d := &m.jumptoDialog
	d.seq++
	d.open, d.settings, d.tree, d.loading = true, true, false, false
	d.ecosystem = ""
	d.err = ""
	d.selected = 0
	d.query.SetValue("")
	_ = d.query.Focus()
	value := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return "default"
		}
		return s
	}
	d.items = []jumptoMessage{
		{id: "cwd", role: "Working directory", text: value(m.sessionCWD) + " (read-only)"},
		{id: "model", role: "Model", text: value(m.model)},
		{id: "reasoning", role: "Reasoning", text: value(m.reasoning)},
		{id: "permission", role: "Permission", text: value(m.permissionMode)},
	}
	return nil
}
func (m *Model) editSetting(id string) tea.Cmd {
	if id != "cwd" {
		m.settingsParent = true
	}
	switch id {
	case "cwd":
		return nil
	case "model":
		m.jumptoDialog.close()
		return m.openModelDialog("")
	case "reasoning":
		m.jumptoDialog.close()
		return m.openReasoningDialog()
	case "permission":
		m.jumptoDialog.close()
		m.openPermissionDialog()
		return nil
	}
	return nil
}

func (m *Model) returnToSettings() tea.Cmd {
	selected := m.jumptoDialog.selected
	m.settingsParent = false
	cmd := m.openSettingsDialog()
	m.jumptoDialog.selected = selected
	return cmd
}
