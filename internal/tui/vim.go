package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

func isInterruptKey(k tea.Key) bool {
	return k.Code == 3 || (k.Mod&tea.ModCtrl != 0 && (k.Code == 'c' || k.Code == 'C'))
}

func (m *Model) browseKey(k tea.Key) tea.Cmd {
	if k.Mod&tea.ModCtrl != 0 {
		switch k.Code {
		case 'd', 'D':
			m.vimG = false
			return m.scroll(maxInt(1, m.height/2))
		case 'u', 'U':
			m.vimG = false
			return m.scroll(-maxInt(1, m.height/2))
		}
	}
	text := k.Text
	if text == "" && k.Code >= 32 && k.Code < 127 {
		text = string(k.Code)
	}
	if text == "g" {
		if m.vimG {
			m.vimG = false
			m.searchNotice = ""
			return m.goToFirstMessage()
		}
		m.vimG = true
		return nil
	}
	m.vimG = false
	switch {
	case k.Code == tea.KeyEscape || text == "i" || text == "a" || k.Code == tea.KeyEnter:
		if m.pastLoading {
			m.pastSeq++
			m.pastLoading = false
		}
		m.browsing = false
		m.searchNotice = ""
	case text == "G":
		m.resetPast()
		m.scrolled = false
		m.hasUnreadOutput = false
		m.searchNotice = ""
	case text == "j" || k.Code == tea.KeyDown:
		return m.scroll(1)
	case text == "k" || k.Code == tea.KeyUp:
		return m.scroll(-1)
	case k.Code == tea.KeyPgDown:
		return m.scroll(maxInt(1, m.height-4))
	case k.Code == tea.KeyPgUp:
		return m.scroll(-maxInt(1, m.height-4))
	case text == "/":
		if m.pastLoading {
			m.pastSeq++
			m.pastLoading = false
		}
		m.searchEditing = true
		m.searchInput = ""
		m.searchNotice = ""
	case text == "n" || text == "N":
		if m.searchQuery != "" {
			if m.searchLocal(m.searchQuery, text == "N", false) {
				return nil
			}
			return m.searchHistory(m.searchQuery, m.searchPos, text == "N")
		}
	}
	return nil
}

func (m *Model) goToFirstMessage() tea.Cmd {
	client, ok := m.client.(HistoryControls)
	if !ok {
		return m.scroll(-int(^uint(0) >> 1))
	}
	id, epoch := m.sessionID, m.epoch
	m.pastSeq++
	seq := m.pastSeq
	m.pastLoading = true
	m.pastError = ""
	return func() tea.Msg {
		entries, err := client.History(context.Background(), id, 0, 200)
		return historyPageMsg{entries: entries, epoch: epoch, seq: seq, err: err}
	}
}

func (m *Model) searchKey(k tea.Key) tea.Cmd {
	switch k.Code {
	case tea.KeyEscape:
		m.searchEditing = false
		m.searchInput = ""
	case tea.KeyBackspace:
		r := []rune(m.searchInput)
		if len(r) > 0 {
			m.searchInput = string(r[:len(r)-1])
		}
	case tea.KeyEnter:
		query := strings.TrimSpace(m.searchInput)
		m.searchEditing = false
		if query == "" {
			query = m.searchQuery
		}
		if query != "" {
			m.searchQuery = query
			if m.searchLocal(query, false, true) {
				return nil
			}
			m.searchPos = m.visibleSearchAnchor()
			return m.searchHistory(query, m.searchPos, false)
		}
	default:
		if k.Text != "" {
			m.searchInput += k.Text
		}
	}
	return nil
}

func (m *Model) visibleSearchAnchor() uint64 {
	if !m.scrolled && m.past == nil {
		return m.after
	}
	source := m
	if m.past != nil {
		source = m.past
	}
	rows := source.transcriptRows(m.contentWidth())
	for row := min(maxInt(0, m.viewOffset), len(rows)); row < len(rows); row++ {
		if seq := source.messageRowOffsets[row]; seq != 0 {
			return seq - 1
		}
	}
	return m.oldestVisibleEvent()
}

func (m *Model) searchLocal(query string, backward, initial bool) bool {
	source := m
	if m.past != nil {
		source = m.past
	}
	rows := source.transcriptRows(m.contentWidth())
	if len(rows) == 0 {
		return false
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return false
	}
	cur := m.viewOffset
	if !m.scrolled && m.past == nil {
		// At bottom of live transcript: start from the end when searching.
		cur = len(rows) - 1
	}
	if cur < 0 {
		cur = 0
	}
	if cur >= len(rows) {
		cur = len(rows) - 1
	}
	matchAt := func(i int) bool {
		return strings.Contains(strings.ToLower(stripANSI(rows[i])), q)
	}
	found := -1
	if initial {
		for i := 0; i < len(rows); i++ {
			if matchAt(i) {
				found = i
				break
			}
		}
	} else if backward {
		for i := cur - 1; i >= 0; i-- {
			if matchAt(i) {
				found = i
				break
			}
		}
	} else {
		for i := cur + 1; i < len(rows); i++ {
			if matchAt(i) {
				found = i
				break
			}
		}
	}
	if found < 0 && initial {
		return false
	}
	if found < 0 {
		// If backend history search is unavailable, wrap within the loaded transcript.
		if _, ok := m.client.(HistorySearchControls); !ok {
			if backward {
				for i := len(rows) - 1; i >= 0; i-- {
					if matchAt(i) {
						found = i
						break
					}
				}
			} else {
				for i := 0; i < len(rows); i++ {
					if matchAt(i) {
						found = i
						break
					}
				}
			}
		}
	}
	if found < 0 {
		return false
	}
	m.scrolled = true
	m.viewOffset = found
	m.searchNotice = "/" + query
	return true
}

func (m *Model) searchHistory(query string, from uint64, backward bool) tea.Cmd {
	search, ok := m.client.(HistorySearchControls)
	history, canLoad := m.client.(HistoryBeforeControls)
	if !ok || !canLoad {
		m.searchNotice = "history search unavailable on this backend"
		return nil
	}
	id, epoch := m.sessionID, m.epoch
	m.pastSeq++
	seq := m.pastSeq
	m.pastLoading = true
	m.searchNotice = "searching /" + query + "…"
	return func() tea.Msg {
		match, wrapped, err := search.SearchHistory(context.Background(), id, query, from, backward)
		var entries []session.Entry
		if err == nil && match != 0 {
			entries, err = history.HistoryBefore(context.Background(), id, match+1, 200)
		}
		return historySearchMsg{entries: entries, match: match, wrapped: wrapped, query: query, epoch: epoch, seq: seq, err: err}
	}
}

func (m *Model) searchRow(seq uint64, query string, width int) int {
	rows := m.transcriptRows(width)
	first, match := -1, -1
	query = strings.ToLower(query)
	for i, row := range rows {
		if m.messageRowOffsets[i] != seq {
			continue
		}
		if first < 0 {
			first = i
		}
		if strings.Contains(strings.ToLower(stripANSI(row)), query) {
			match = i
			break
		}
	}
	if match >= 0 {
		return match
	}
	if first >= 0 {
		return first
	}
	return 0
}
