package tui

import (
	"context"
	"fmt"

	tea "charm.land/bubbletea/v2"
)

// normalizePermissionMode mirrors the session runtime: only an explicit
// "ask" pauses for approval, so an unset mode displays as YOLO.
func normalizePermissionMode(mode string) string {
	if mode != "ask" {
		return "yolo"
	}
	return mode
}

func (m *Model) openPermissionDialog() {
	d := &m.permissionDialog
	d.seq++
	d.open, d.loading = true, false
	d.err = ""
	d.title = "Permission mode · YOLO auto-approves all tools"
	if normalizePermissionMode(m.permissionMode) == "ask" {
		d.title = "Permission mode · ASK prompts before running tools"
	}
	d.options = []string{"ask", "yolo"}
	d.selected = 0
	if normalizePermissionMode(m.permissionMode) == "yolo" {
		d.selected = 1
	}
}

func (m *Model) applyPermissionMode(value string, seq uint64) tea.Cmd {
	client, id, epoch := m.current()
	c, ok := client.(Controls)
	if !ok {
		if seq != 0 {
			m.permissionDialog.err = "Permission mode unavailable for this backend"
		} else {
			m.recordError(fmt.Errorf("permission mode unavailable for this backend"))
		}
		return nil
	}
	if seq != 0 {
		m.permissionDialog.loading = true
		m.permissionDialog.err = ""
	}
	return func() tea.Msg {
		return permissionModeMsg{value: value, err: c.Command(context.Background(), id, "permission", value), epoch: epoch, seq: seq}
	}
}
