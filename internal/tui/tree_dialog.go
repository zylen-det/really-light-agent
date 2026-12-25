package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"

	"really-light-agent/internal/session"
)

func treeMessages(entries []session.Entry, activeLeaf string) []jumptoMessage {
	parentByID := make(map[string]string, len(entries))
	visible := make([]session.Entry, 0, len(entries))
	visibleSet := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.ID != "" {
			parentByID[e.ID] = e.ParentID
		}
		if (e.Type == "message" || e.Type == "summary") && strings.TrimSpace(e.Text) != "" {
			visible = append(visible, e)
			if e.ID != "" {
				visibleSet[e.ID] = true
			}
		}
	}
	resolveVisible := func(id string) string {
		seen := make(map[string]bool)
		for id != "" && !visibleSet[id] && !seen[id] {
			seen[id] = true
			id = parentByID[id]
		}
		if visibleSet[id] {
			return id
		}
		return ""
	}
	activeVisible := resolveVisible(activeLeaf)
	children := make(map[string][]session.Entry, len(visible))
	var roots []session.Entry
	for _, e := range visible {
		p := resolveVisible(e.ParentID)
		if p == "" || p == e.ID {
			roots = append(roots, e)
			continue
		}
		children[p] = append(children[p], e)
	}
	out := make([]jumptoMessage, 0, len(visible))
	var walk func(node session.Entry, prefix string, isRoot, isLast bool)
	walk = func(node session.Entry, prefix string, isRoot, isLast bool) {
		nodePrefix := ""
		childPrefix := prefix
		if !isRoot {
			if isLast {
				nodePrefix = prefix + "└─ "
				childPrefix = prefix + "   "
			} else {
				nodePrefix = prefix + "├─ "
				childPrefix = prefix + "│  "
			}
		}
		role := strings.ToLower(strings.TrimSpace(node.Role))
		if role == "" {
			if node.Type == "summary" {
				role = "summary"
			} else {
				role = "assistant"
			}
		}
		out = append(out, jumptoMessage{
			seq:        node.Seq,
			id:         node.ID,
			parent:     node.ParentID,
			role:       role,
			text:       node.Text,
			treePrefix: nodePrefix,
			active:     activeVisible != "" && node.ID == activeVisible,
		})
		kids := children[node.ID]
		for i, k := range kids {
			walk(k, childPrefix, false, i == len(kids)-1)
		}
	}
	for i, r := range roots {
		walk(r, "", true, i == len(roots)-1)
	}
	return out
}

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
	m.switchingTree = true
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
