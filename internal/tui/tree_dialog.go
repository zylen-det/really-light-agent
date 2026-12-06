package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
)

func (m *Model) loadTreePage(offset int) tea.Cmd {
	d := &m.jumptoDialog
	d.seq++
	d.offset = offset
	d.loading = true
	d.err = ""
	d.items = nil
	d.selected = 0
	client, id, epoch := m.current()
	hc, ok := client.(HistoryControls)
	if !ok {
		d.loading = false
		d.err = "history is unavailable on this backend"
		return nil
	}
	seq := d.seq
	return func() tea.Msg {
		entries, err := hc.History(context.Background(), id, offset, 200)
		return jumptoListMsg{entries: entries, epoch: epoch, seq: seq, err: err}
	}
}

func (m *Model) switchTree(leaf string) tea.Cmd {
	client, id, epoch := m.current()
	c, ok := client.(Controls)
	if !ok {
		m.jumptoDialog.err = "branch switching is unavailable"
		return nil
	}
	m.jumptoDialog.close()
	return func() tea.Msg {
		err := c.Command(context.Background(), id, "jumpto", leaf)
		if err != nil {
			return eventsMsg{err: err, epoch: epoch}
		}
		if info, ok := client.(SessionInfoControls); ok {
			snap, err := info.Get(context.Background(), id)
			return sessionMsg{snapshot: snap, err: err, epoch: epoch}
		}
		return eventsMsg{epoch: epoch}
	}
}
