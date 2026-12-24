package tui

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"really-light-agent/internal/session"
)

// jumptoMessage is one selectable entry in the /jumpto message selector.
// Seq identifies the transcript message; text is the preview shown in the
// dialog and also the filter haystack.
type jumptoMessage struct {
	seq         uint64
	id, parent  string
	role        string
	text        string
	description string
	treePrefix  string
	active      bool
}

type jumptoDialog struct {
	open, loading        bool
	tree                 bool
	treeHasMore          bool
	settings             bool
	skillpick            bool
	theme                bool
	ecosystem            string
	offset               int
	seq                  uint64
	items                []jumptoMessage
	selected             int
	err                  string
	row, first, visible  int
	query                textinput.Model
}

func newJumptoDialog() jumptoDialog {
	return jumptoDialog{query: newSelectorInput("filter messages")}
}
func (d *jumptoDialog) close() { d.open = false; d.seq++; d.query.Blur() }

func (d *jumptoDialog) matches() []jumptoMessage {
	q := strings.ToLower(strings.TrimSpace(d.query.Value()))
	if q == "" {
		return append([]jumptoMessage(nil), d.items...)
	}
	out := make([]jumptoMessage, 0, len(d.items))
	for _, item := range d.items {
		if searchRank(q, []string{item.text}, []string{item.role}) >= 0 {
			out = append(out, item)
		}
	}
	if q != "" {
		sort.SliceStable(out, func(i, j int) bool {
			return searchRank(q, []string{out[i].text}, []string{out[i].role}) < searchRank(q, []string{out[j].text}, []string{out[j].role})
		})
	}
	return out
}

func (d *jumptoDialog) firstVisible(height int) int {
	count := d.visibleRows(height)
	start := d.selected - count + 1
	if start < 0 {
		start = 0
	}
	return start
}

func (d *jumptoDialog) visibleRows(height int) int {
	count := height - 12
	if count < 1 {
		count = 1
	}
	if count > 8 {
		count = 8
	}
	return count
}

// liveMessages lists the message blocks currently held in the transcript
// window (live or paged-in), oldest first.
func liveMessages(m *Model) []jumptoMessage {
	out := make([]jumptoMessage, 0, len(m.blocks))
	for _, b := range m.blocks {
		if b.kind != blockUser && b.kind != blockAssistant || b.text == "" || b.firstSeq == 0 {
			continue
		}
		role := "assistant"
		if b.kind == blockUser {
			role = "user"
		}
		out = append(out, jumptoMessage{seq: b.firstSeq, role: role, text: b.text})
	}
	return out
}

// openJumptoDialog opens the message selector. When a numeric argument is
// present the selector is prefilled with it so the old `/jumpto 3` workflow
// becomes one keystroke away from the same jump.
func (m *Model) openJumptoDialog(arg string) tea.Cmd {
	d := &m.jumptoDialog
	d.seq++
	d.tree = false
	d.settings = false
	d.skillpick = false
	d.theme = false
	d.ecosystem = ""
	d.open = true
	d.loading = true
	d.items = nil
	d.selected = 0
	d.err = ""
	d.query.SetValue(strings.TrimSpace(arg))
	_ = d.query.Focus()
	if n, e := strconv.Atoi(strings.TrimSpace(arg)); e == nil && n > 0 {
		d.loading = false
	}
	client, _, epoch := m.current()
	hc, hasHistory := client.(HistoryControls)
	if !hasHistory {
		m.mu.Lock()
		d.items = liveMessages(m)
		m.mu.Unlock()
		d.loading = false
		if len(d.items) == 0 {
			d.err = "history is unavailable on this backend"
		}
		return nil
	}
	seq := d.seq
	return func() tea.Msg {
		entries, err := hc.History(context.Background(), m.sessionID, 0, 200)
		return jumptoListMsg{entries: entries, epoch: epoch, seq: seq, err: err}
	}
}

type jumptoListMsg struct {
	entries    []session.Entry
	err        error
	epoch, seq uint64
}

func jumptoMessages(entries []session.Entry) []jumptoMessage {
	out := make([]jumptoMessage, 0, len(entries))
	for _, entry := range entries {
		ev := entry.Event()
		if ev.Type != "message" || strings.TrimSpace(ev.Text) == "" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(ev.Role))
		if role == "" {
			role = "assistant"
		}
		if role != "user" && role != "assistant" {
			continue
		}
		out = append(out, jumptoMessage{seq: ev.Seq, role: role, text: ev.Text})
	}
	return out
}

func (d *jumptoDialog) lines(width, height int) []string {
	if !d.open {
		return nil
	}
	title := "Jump to message"
	if d.ecosystem != "" {
		title = "Global " + d.ecosystem
	}
	if d.skillpick {
		title = "Insert skill reference"
	}
	if d.settings {
		title = "Session settings"
	}
	if d.theme {
		title = "Themes"
	}
	if d.tree {
		title = fmt.Sprintf("Session tree · page %d", d.offset/200+1)
	}
	w, _, lines, line := selectorFrame(width, title, &d.query)
	switch {
	case d.loading:
		lines = append(lines, line("Loading messages…"))
	case d.err != "":
		lines = append(lines, line("Error: "+sanitize(d.err)))
	case len(d.matches()) == 0:
		if d.ecosystem != "" {
			lines = append(lines, line("No items found"))
		} else {
			lines = append(lines, line("No messages found"))
		}
	default:
		count := d.visibleRows(height)
		start := d.firstVisible(height)
		items := d.matches()
		end := start + count
		if end > len(items) {
			end = len(items)
		}
		seqWidth := 1
		for _, item := range items {
			if n := len(strconv.FormatUint(item.seq, 10)); n > seqWidth {
				seqWidth = n
			}
		}
		for i := start; i < end; i++ {
			item := items[i]
			marker := "  "
			if i == d.selected {
				marker = "› "
			}
			label := fmt.Sprintf("%s#%*d  %-10s %s", marker, seqWidth, item.seq, item.role+":", strings.Join(strings.Fields(sanitize(item.text)), " "))
			if d.ecosystem != "" {
				if d.ecosystem == "confirm" {
					label = fmt.Sprintf("%s%-12s %s", marker, item.role, item.text)
				} else {
					head := fmt.Sprintf("%s%-12s %s", marker, item.role, item.id)
					if i == d.selected {
						head = paletteSelectedStyle.Render(head)
					}
					if desc := strings.Join(strings.Fields(sanitize(item.description)), " "); desc != "" {
						label = head + "  " + mutedStyle.Render(desc)
					} else {
						label = head
					}
					lines = append(lines, line(label))
					continue
				}
			}
			if d.settings {
				label = fmt.Sprintf("%s%-18s %s", marker, item.role, item.text)
			}
			if d.theme {
				label = fmt.Sprintf("%s%-10s %s", marker, item.role, item.text)
			}
			if d.tree {
				activeMark := ""
				if item.active {
					activeMark = "● "
				}
				role := item.role
				if role == "" {
					role = "node"
				}
				label = fmt.Sprintf("%s%s%s%s: %s", marker, item.treePrefix, activeMark, role, strings.Join(strings.Fields(sanitize(item.text)), " "))
			}
			if i == d.selected {
				label = paletteSelectedStyle.Render(label)
			}
			lines = append(lines, line(label))
		}
	}
	help := "↑/↓ choose · enter jump · esc cancel"
	if d.ecosystem != "" {
		help = "↑/↓ choose · enter select · esc cancel"
	}
	if d.settings {
		help = "↑/↓ choose · enter edit · esc cancel"
	}
	if d.theme {
		help = "↑/↓ choose · enter apply · esc cancel"
	}
	if d.tree {
		help = "↑/↓ choose · enter switch · pgup/pgdn page · esc cancel"
	}
	return append(lines, line(mutedStyle.Render(help)), "╰"+strings.Repeat("─", w-2)+"╯")
}
