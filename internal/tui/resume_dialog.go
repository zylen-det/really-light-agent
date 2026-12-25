package tui

import (
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"strings"
	"time"
)

type resumeDialog struct {
	open, loading       bool
	cwdOnly             bool
	currentCWD          string
	currentSessionID    string
	seq                 uint64
	items               []SessionItem
	selected            int
	err                 string
	row, first, visible int
	query               textinput.Model
}

func (d *resumeDialog) matches() []SessionItem {
	q := strings.ToLower(strings.TrimSpace(d.query.Value()))
	out := make([]SessionItem, 0, len(d.items))
	targetCWD := filepath.Clean(d.currentCWD)
	for _, item := range d.items {
		if d.cwdOnly && d.currentCWD != "" {
			if item.CWD == "" || filepath.Clean(item.CWD) != targetCWD {
				continue
			}
		}
		if d.matchRank(q, item) >= 0 {
			out = append(out, item)
		}
	}
	if q != "" {
		sort.SliceStable(out, func(i, j int) bool {
			return d.matchRank(q, out[i]) < d.matchRank(q, out[j])
		})
	}
	return out
}

func (d *resumeDialog) matchRank(q string, item SessionItem) int {
	if q == "" {
		return 0
	}
	var descs []string
	if !d.cwdOnly && item.CWD != "" {
		descs = append(descs, item.CWD)
	}
	if rank := searchRank(q, []string{item.Title}, descs); rank >= 0 {
		return rank
	}
	if strings.HasPrefix(strings.ToLower(item.ID), q) {
		return 2
	}
	return -1
}
func relativeTime(t, now time.Time) string {
	if t.IsZero() {
		return "Unknown time"
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return "Just now"
	}
	if d < time.Hour {
		n := int(d.Minutes())
		if n == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", n)
	}
	if d < 24*time.Hour && now.Local().YearDay() == t.Local().YearDay() && now.Local().Year() == t.Local().Year() {
		n := int(d.Hours())
		if n == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", n)
	}
	yesterday := now.Local().AddDate(0, 0, -1)
	if t.Local().Year() == yesterday.Year() && t.Local().YearDay() == yesterday.YearDay() {
		return "Yesterday " + t.Local().Format("15:04")
	}
	return t.Local().Format("2006-01-02 15:04")
}

type resumeListMsg struct {
	items      []SessionItem
	err        error
	epoch, seq uint64
}

func newResumeDialog() resumeDialog {
	return resumeDialog{query: newSelectorInput("filter sessions")}
}
func (d *resumeDialog) close() { d.open = false; d.seq++; d.query.Blur() }

func (d *resumeDialog) firstVisible(height int) int {
	count := height - 12
	if count < 1 {
		count = 1
	}
	if count > 8 {
		count = 8
	}
	start := d.selected - count + 1
	if start < 0 {
		start = 0
	}
	return start
}
func (m *Model) openResumeDialog() tea.Cmd {
	d := &m.resumeDialog
	d.seq++
	d.open = true
	d.loading = true
	d.items = nil
	d.selected = 0
	d.err = ""
	d.currentCWD = m.sessionCWD
	d.currentSessionID = m.sessionID
	d.cwdOnly = m.sessionCWD != ""
	if d.currentCWD == "" {
		if wd, err := os.Getwd(); err == nil {
			d.currentCWD = wd
		}
	}
	d.query.SetValue("")
	_ = d.query.Focus()
	client, _, epoch := m.current()
	c, ok := client.(SessionListControls)
	if !ok {
		d.loading = false
		d.err = "session listing is unavailable"
		return nil
	}
	if _, ok := client.(SessionControls); !ok {
		d.loading = false
		d.err = "session resume is unavailable"
		return nil
	}
	seq := d.seq
	return func() tea.Msg {
		items, err := c.ListSessions(context.Background())
		return resumeListMsg{items: items, err: err, epoch: epoch, seq: seq}
	}
}
func (d *resumeDialog) lines(width, height int) []string {
	if !d.open {
		return nil
	}
	title := "Select session [all]"
	if d.cwdOnly && d.currentCWD != "" {
		title = "Select session [cwd]"
	}
	w, inner, lines, line := selectorFrame(width, title, &d.query)
	switch {
	case d.loading:
		lines = append(lines, line("Loading sessions…"))
	case d.err != "":
		lines = append(lines, line("Error: "+sanitize(d.err)))
	case len(d.matches()) == 0:
		if d.cwdOnly && d.currentCWD != "" && strings.TrimSpace(d.query.Value()) == "" {
			lines = append(lines, line("No sessions in this directory · press Tab for [all]"))
		} else if strings.TrimSpace(d.query.Value()) == "" {
			lines = append(lines, line("No sessions found · send a prompt to start one"))
		} else {
			lines = append(lines, line("No sessions found"))
		}
	default:
		count := height - 12
		if count < 1 {
			count = 1
		}
		if count > 8 {
			count = 8
		}
		start := d.firstVisible(height)
		items := d.matches()
		end := start + count
		if end > len(items) {
			end = len(items)
		}
		now := time.Now()
		timeWidth := 0
		for _, item := range items[start:end] {
			timeWidth = maxInt(timeWidth, lipgloss.Width(relativeTime(item.UpdatedAt, now)))
		}
		for i := start; i < end; i++ {
			item := items[i]
			marker := "  "
			if i == d.selected {
				marker = "› "
			}
			title := item.Title
			if title == "" {
				title = "(New conversation)"
			}
			title = strings.Join(strings.Fields(sanitize(title)), " ")
			if d.currentSessionID != "" && item.ID == d.currentSessionID {
				title = "● " + title
			}
			path := strings.Join(strings.Fields(sanitize(item.CWD)), " ")
			when := relativeTime(item.UpdatedAt, now)
			if i == d.selected {
				marker = paletteSelectedStyle.Render(marker)
				title = paletteSelectedStyle.Render(title)
				when = paletteSelectedStyle.Render(when)
			}
			// Reserve the right edge for the timestamp, even for long titles.
			available := inner - lipgloss.Width(marker) - lipgloss.Width(when) - 2
			var label string
			if available < 0 {
				label = marker + ansi.Truncate(when, maxInt(0, inner-lipgloss.Width(marker)), "")
			} else {
				shared := inner - lipgloss.Width(marker) - timeWidth - 4
				if path != "" && shared >= 2 {
					// Split evenly, letting either column borrow unused space.
					pathLimit := max(shared/2, shared-lipgloss.Width(title))
					if width := lipgloss.Width(path); width > pathLimit {
						path = "…" + ansi.TruncateLeft(path, width-pathLimit+1, "")
						if lipgloss.Width(path) > pathLimit {
							// Skip a double-width character straddling the cut.
							path = "…" + ansi.TruncateLeft(path, 3, "")
						}
					}
					title = ansi.Truncate(title, shared-lipgloss.Width(path), "…")
					gap := shared + 2 - lipgloss.Width(title) - lipgloss.Width(path)
					label = marker + title + strings.Repeat(" ", gap) + mutedStyle.Render(path) + strings.Repeat(" ", 2+timeWidth-lipgloss.Width(when)) + when
				} else {
					title = ansi.Truncate(title, available, "…")
					label = marker + title + strings.Repeat(" ", available+2-lipgloss.Width(title)) + when
				}
			}
			lines = append(lines, line(label))
		}
	}
	return append(lines, line(mutedStyle.Render("↑/↓ choose · tab cwd/all · enter apply · esc cancel")), "╰"+strings.Repeat("─", w-2)+"╯")
}
