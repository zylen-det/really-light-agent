package tui

import (
	"context"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

type toolDisplayRow struct {
	key  string
	past bool
}

const maxHistoryWindowEvents = 600

func (m *Model) installHistoryPage(v historyPageMsg) tea.Cmd {
	liveStart := m.oldestLiveEvent()
	touchesLive := false
	if v.direction >= 0 && liveStart > 0 {
		for i, entry := range v.entries {
			if entry.Event().Seq >= liveStart {
				v.entries = v.entries[:i]
				touchesLive = true
				break
			}
		}
	}
	if v.direction == 0 && v.anchor != 0 && liveStart > 0 && v.anchor >= liveStart {
		m.resetPast()
		m.scrolled = true
		m.viewOffset = m.searchRow(v.anchor, v.query, m.contentWidth())
		return nil
	}
	if len(v.entries) == 0 {
		if v.direction < 0 {
			m.pastExhausted = true
		} else if v.direction > 0 {
			m.pastConnectLive = true
		} else if touchesLive {
			m.resetPast()
			m.scrolled = true
			m.viewOffset = 0
		}
		return nil
	}
	incoming := make([]session.Event, 0, len(v.entries))
	incomingPage := New(Options{})
	for _, entry := range v.entries {
		ev := entry.Event()
		incoming = append(incoming, ev)
		incomingPage.applyEvent(ev)
	}
	if len(incomingPage.blocks) == 0 {
		if v.direction < 0 && incoming[0].Seq > 1 {
			return m.loadHistoryBefore(incoming[0].Seq, -1)
		}
		if v.direction > 0 {
			return m.loadHistoryBefore(incoming[len(incoming)-1].Seq, 1)
		}
		m.pastExhausted = true
		return nil
	}
	oldOffset := m.viewOffset
	var anchor uint64
	if m.past != nil {
		m.past.transcriptRows(m.contentWidth())
		for i := oldOffset; i < len(m.past.transcriptCache); i++ {
			if anchor = m.past.messageRowOffsets[i]; anchor != 0 {
				break
			}
		}
	}
	connected := m.pastConnectLive
	var events []session.Event
	switch {
	case v.direction < 0 && m.past != nil:
		events = append(incoming, m.pastEvents...)
	case v.direction < 0:
		events = incoming
		connected = true // This page ends immediately before the live window.
	case v.direction > 0:
		events = append(append([]session.Event(nil), m.pastEvents...), incoming...)
		connected = touchesLive
	default:
		events = incoming
		connected = touchesLive
	}
	if len(events) > maxHistoryWindowEvents {
		if v.direction < 0 {
			events = events[:maxHistoryWindowEvents]
			connected = false
		} else {
			events = events[len(events)-maxHistoryWindowEvents:]
		}
	}
	page := New(Options{})
	for _, event := range events {
		page.applyEvent(event)
	}
	m.past, m.pastEvents, m.pastConnectLive = page, events, connected
	m.pastOldest, m.pastNewest = events[0].Seq, events[len(events)-1].Seq
	m.pastExhausted = m.pastOldest <= 1
	m.scrolled = true
	switch {
	case v.anchor != 0:
		m.viewOffset = page.searchRow(v.anchor, v.query, m.contentWidth())
	case v.direction < 0:
		// Keep the boundary visible: half a screen of the newly loaded page
		// followed by the content that was already on screen.
		m.viewOffset = maxInt(0, len(incomingPage.transcriptRows(m.contentWidth()))-maxInt(1, m.height/2))
	case v.direction > 0 && anchor != 0:
		m.viewOffset = page.searchRow(anchor, "", m.contentWidth())
	default:
		m.viewOffset = 0
	}
	return nil
}

func (m *Model) resetPast() {
	m.past = nil
	m.pastEvents = nil
	m.pastConnectLive = false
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
	if m.windowOldest > 0 {
		return m.windowOldest
	}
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
