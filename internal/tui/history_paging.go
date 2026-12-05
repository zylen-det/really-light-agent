package tui

import (
	"context"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

func (m *Model) resetPast() {
	m.past = nil
	m.pastOldest, m.pastNewest = 0, 0
	m.pastSeq++
	m.pastLoading, m.pastExhausted = false, false
	m.pastError = ""
}

func (m *Model) oldestVisibleEvent() uint64 {
	if m.past != nil {
		return m.pastOldest
	}
	return m.oldestLiveEvent()
}

func (m *Model) oldestLiveEvent() uint64 {
	for _, b := range m.blocks {
		if b.firstSeq > 0 {
			return b.firstSeq
		}
	}
	return 0
}

func (m *Model) loadHistoryBefore(before uint64, direction int) tea.Cmd {
	client, ok := m.client.(HistoryBeforeControls)
	if !ok || before == 0 {
		return nil
	}
	id, epoch := m.sessionID, m.epoch
	m.pastLoading = true
	m.pastError = ""
	m.pastSeq++
	seq := m.pastSeq
	return func() tea.Msg {
		var entries []session.Entry
		var err error
		if direction < 0 {
			entries, err = client.HistoryBefore(context.Background(), id, before, 200)
		} else {
			entries, err = client.HistoryAfter(context.Background(), id, before, 200)
		}
		return historyPageMsg{entries: entries, before: before, direction: direction, epoch: epoch, seq: seq, err: err}
	}
}
