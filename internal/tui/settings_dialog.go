package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
)

func (m *Model) openSettingsDialog() tea.Cmd {
	d := &m.jumptoDialog
	d.seq++
	d.open, d.settings, d.tree, d.theme, d.loading = true, true, false, false, false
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
		{id: "permission", role: "Permission", text: value(normalizePermissionMode(m.permissionMode))},
		{id: "system-context", role: "System context", text: "global (editable)"},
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
	case "system-context":
		m.jumptoDialog.close()
		return m.openSystemContextEditor()
	}
	return nil
}

func (m *Model) openSystemContextEditor() tea.Cmd {
	client, _, epoch := m.current()
	sc, ok := client.(SystemContextControls)
	if !ok || client == nil {
		return nil
	}
	return func() tea.Msg {
		content, err := sc.GetSystemContext(context.Background())
		return systemContextLoadedMsg{content: content, err: err, epoch: epoch}
	}
}

func (m *Model) returnToSettings() tea.Cmd {
	selected := m.jumptoDialog.selected
	m.settingsParent = false
	cmd := m.openSettingsDialog()
	m.jumptoDialog.selected = selected
	return cmd
}
