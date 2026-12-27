package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
	"really-light-agent/internal/session"
)

type BackgroundControls interface {
	Backgrounds(context.Context, string) ([]session.Background, error)
	KillBackground(context.Context, string, string) error
	BackgroundLog(context.Context, string, string, int) (string, error)
}

type psListMsg struct {
	items []session.Background
	err   error
	epoch uint64
	seq   uint64
}

type psLogMsg struct {
	id    string
	text  string
	err   error
	epoch uint64
	seq   uint64
}

type psKillMsg struct {
	id    string
	err   error
	epoch uint64
	seq   uint64
}

type bgTailsMsg struct {
	tails map[string]string
	epoch uint64
}

type psDialog struct {
	open       bool
	seq        uint64
	loading    bool
	err        string
	items      []session.Background
	selected   int
	viewingLog bool
	logID      string
	logText    string
	logScroll  int
}

func (d *psDialog) close() {
	d.open = false
	d.loading = false
	d.err = ""
	d.viewingLog = false
	d.logID = ""
	d.logText = ""
	d.logScroll = 0
}

func (d *psDialog) clamp() {
	if len(d.items) == 0 {
		d.selected = 0
		return
	}
	if d.selected < 0 {
		d.selected = 0
	}
	if d.selected >= len(d.items) {
		d.selected = len(d.items) - 1
	}
}

func (m *Model) openPSDialog() tea.Cmd {
	client, sessionID, epoch := m.current()
	bc, ok := client.(BackgroundControls)
	if !ok {
		m.recordError(fmt.Errorf("/ps requires a connected backend"))
		return nil
	}
	d := &m.psDialog
	d.seq++
	seq := d.seq
	d.open = true
	d.loading = true
	d.err = ""
	d.viewingLog = false
	d.logID = ""
	d.logText = ""
	d.logScroll = 0
	return func() tea.Msg {
		items, err := bc.Backgrounds(context.Background(), sessionID)
		return psListMsg{items: items, err: err, epoch: epoch, seq: seq}
	}
}

func (m *Model) refreshPSDialog() tea.Cmd {
	client, sessionID, epoch := m.current()
	bc, ok := client.(BackgroundControls)
	if !ok {
		return nil
	}
	d := &m.psDialog
	d.seq++
	seq := d.seq
	d.loading = true
	d.err = ""
	return func() tea.Msg {
		items, err := bc.Backgrounds(context.Background(), sessionID)
		return psListMsg{items: items, err: err, epoch: epoch, seq: seq}
	}
}

func (m *Model) viewPSLog(bgID string) tea.Cmd {
	client, sessionID, epoch := m.current()
	bc, ok := client.(BackgroundControls)
	if !ok {
		return nil
	}
	d := &m.psDialog
	d.seq++
	seq := d.seq
	d.loading = true
	d.err = ""
	d.viewingLog = true
	d.logID = bgID
	d.logText = ""
	d.logScroll = 0
	return func() tea.Msg {
		text, err := bc.BackgroundLog(context.Background(), sessionID, bgID, 80)
		return psLogMsg{id: bgID, text: text, err: err, epoch: epoch, seq: seq}
	}
}

func (m *Model) killPSBackground(bgID string) tea.Cmd {
	client, sessionID, epoch := m.current()
	bc, ok := client.(BackgroundControls)
	if !ok {
		return nil
	}
	d := &m.psDialog
	d.seq++
	seq := d.seq
	d.loading = true
	d.err = ""
	return func() tea.Msg {
		err := bc.KillBackground(context.Background(), sessionID, bgID)
		return psKillMsg{id: bgID, err: err, epoch: epoch, seq: seq}
	}
}

func (m *Model) handlePSKey(k tea.Key) (tea.Cmd, bool) {
	d := &m.psDialog
	if !d.open {
		return nil, false
	}
	if d.viewingLog {
		switch k.Code {
		case tea.KeyEscape:
			d.viewingLog = false
			d.err = ""
		case tea.KeyUp:
			if d.logScroll > 0 {
				d.logScroll--
			}
		case tea.KeyDown:
			d.logScroll++
		default:
			switch k.Text {
			case "q":
				d.viewingLog = false
				d.err = ""
			case "k":
				if d.logScroll > 0 {
					d.logScroll--
				}
			case "j":
				d.logScroll++
			case "r":
				return m.viewPSLog(d.logID), true
			}
		}
		return nil, true
	}
	switch k.Code {
	case tea.KeyEscape:
		d.close()
	case tea.KeyUp:
		if !d.loading && d.selected > 0 {
			d.selected--
		}
	case tea.KeyDown:
		if !d.loading && d.selected+1 < len(d.items) {
			d.selected++
		}
	case tea.KeyEnter:
		if !d.loading && d.selected >= 0 && d.selected < len(d.items) {
			return m.viewPSLog(d.items[d.selected].ID), true
		}
	case tea.KeyDelete, tea.KeyBackspace:
		if !d.loading && d.selected >= 0 && d.selected < len(d.items) && d.items[d.selected].Running {
			return m.killPSBackground(d.items[d.selected].ID), true
		}
	default:
		switch k.Text {
		case "q":
			d.close()
		case "k":
			if !d.loading && d.selected > 0 {
				d.selected--
			}
		case "j":
			if !d.loading && d.selected+1 < len(d.items) {
				d.selected++
			}
		case "l":
			if !d.loading && d.selected >= 0 && d.selected < len(d.items) {
				return m.viewPSLog(d.items[d.selected].ID), true
			}
		case "x", "K":
			if !d.loading && d.selected >= 0 && d.selected < len(d.items) && d.items[d.selected].Running {
				return m.killPSBackground(d.items[d.selected].ID), true
			}
		case "r":
			return m.refreshPSDialog(), true
		}
	}
	return nil, true
}

func (d *psDialog) lines(width, height int) []string {
	if !d.open {
		return nil
	}
	w := selectorBoxWidth(width)
	inner := maxInt(10, w-4)
	line := func(s string) string {
		s = ansi.Truncate(s, inner, "")
		if n := lipgloss.Width(s); n < inner {
			s += strings.Repeat(" ", inner-n)
		}
		return "│ " + s + " │"
	}
	bottom := "╰" + strings.Repeat("─", maxInt(0, w-2)) + "╯"
	if d.viewingLog {
		lines := []string{dialogTop(w, fmt.Sprintf("Background Log · %s", d.logID))}
		if d.loading {
			lines = append(lines, line(mutedStyle.Render("Loading log…")))
		} else if d.err != "" {
			lines = append(lines, line(errorStyle.Render(d.err)))
		} else {
			rawLines := strings.Split(strings.TrimRight(sanitize(d.logText), "\n"), "\n")
			if len(rawLines) == 1 && rawLines[0] == "" {
				lines = append(lines, line(mutedStyle.Render("(no output yet)")))
			} else {
				maxRows := maxInt(4, height-6)
				start := d.logScroll
				if len(rawLines) <= maxRows {
					start = 0
				} else if start > len(rawLines)-maxRows {
					start = len(rawLines) - maxRows
				}
				d.logScroll = start
				end := min(len(rawLines), start+maxRows)
				for _, raw := range rawLines[start:end] {
					lines = append(lines, line(clipText(raw, inner)))
				}
			}
		}
		lines = append(lines, line(mutedStyle.Render("Esc/q back · j/k scroll · r refresh")), bottom)
		return lines
	}
	lines := []string{dialogTop(w, "Background Commands (/ps)")}
	switch {
	case d.loading:
		lines = append(lines, line(mutedStyle.Render("Loading background commands…")))
	case d.err != "":
		lines = append(lines, line(errorStyle.Render(d.err)))
	case len(d.items) == 0:
		lines = append(lines, line(mutedStyle.Render("No background commands in this session.")))
	default:
		now := time.Now()
		for i, bg := range d.items {
			prefix := "  "
			if i == d.selected {
				prefix = "› "
			}
			state := "running"
			endAt := now
			if !bg.Running {
				endAt = bg.FinishedAt
				if endAt.IsZero() {
					endAt = now
				}
				state = fmt.Sprintf("exit %d", bg.ExitCode)
			}
			if bg.Truncated {
				state += " (log truncated)"
			}
			elapsed := formatElapsedCompact(endAt.Sub(bg.StartedAt))
			cmd := strings.Join(strings.Fields(sanitize(bg.Command)), " ")
			row := fmt.Sprintf("%s%s · %s · %s · %s", prefix, bg.ID, state, elapsed, cmd)
			row = clipText(row, inner)
			if i == d.selected {
				lines = append(lines, line(paletteSelectedStyle.Render(row)))
			} else if bg.Running {
				lines = append(lines, line(row))
			} else {
				lines = append(lines, line(mutedStyle.Render(row)))
			}
		}
	}
	lines = append(lines, line(mutedStyle.Render("Enter/l log · x/Del kill · r refresh · Esc close")), bottom)
	return lines
}

func (m *Model) hasRunningBackground() bool {
	for _, bg := range m.backgrounds {
		if bg.Running {
			return true
		}
	}
	return false
}

func (m *Model) upsertBackground(bg session.Background) {
	if bg.ID == "" {
		return
	}
	for i := range m.backgrounds {
		if m.backgrounds[i].ID == bg.ID {
			m.backgrounds[i] = bg
			return
		}
	}
	m.backgrounds = append(m.backgrounds, bg)
}

func (m *Model) fetchBackgroundTailsCmd() tea.Cmd {
	client, sessionID, epoch := m.current()
	bc, ok := client.(BackgroundControls)
	if !ok {
		return nil
	}
	m.mu.Lock()
	var ids []string
	for _, bg := range m.backgrounds {
		if bg.Running {
			ids = append(ids, bg.ID)
		}
	}
	if len(ids) == 0 || m.bgTailLoading {
		m.mu.Unlock()
		return nil
	}
	m.bgTailLoading = true
	m.mu.Unlock()
	return func() tea.Msg {
		tails := make(map[string]string, len(ids))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		for _, id := range ids {
			if text, err := bc.BackgroundLog(ctx, sessionID, id, 5); err == nil {
				tails[id] = lastNonEmptyLine(text)
			}
		}
		return bgTailsMsg{tails: tails, epoch: epoch}
	}
}

func lastNonEmptyLine(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.Join(strings.Fields(sanitize(lines[i])), " ")
		if line != "" {
			return line
		}
	}
	return ""
}

func formatElapsedCompact(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d.Seconds())
	if total < 60 {
		return fmt.Sprintf("%ds", total)
	}
	if total < 3600 {
		return fmt.Sprintf("%dm%02ds", total/60, total%60)
	}
	return fmt.Sprintf("%dh%02dm%02ds", total/3600, (total%3600)/60, total%60)
}

func backgroundStatusLine(bg session.Background, tail string, width int, now time.Time) string {
	if width < 12 {
		width = 12
	}
	elapsed := formatElapsedCompact(now.Sub(bg.StartedAt))
	timePart := "[" + elapsed + "]"
	cmd := strings.Join(strings.Fields(sanitize(bg.Command)), " ")
	out := strings.Join(strings.Fields(sanitize(tail)), " ")
	if out == "" {
		out = "…"
	}
	timeWidth := runewidth.StringWidth(timePart)
	avail := width - timeWidth - 3 // spaces between [cmd] [out]  [time]
	if avail < 8 {
		return clipText("["+cmd+"] "+timePart, width)
	}
	cmdBudget := maxInt(6, avail*40/100)
	cmdInner := clipText(cmd, maxInt(1, cmdBudget-2))
	cmdPart := "[" + cmdInner + "]"
	outBudget := avail - runewidth.StringWidth(cmdPart)
	if outBudget < 4 {
		return clipText(cmdPart+"  "+timePart, width)
	}
	outInner := clipText(out, maxInt(1, outBudget-2))
	outPart := "[" + outInner + "]"
	return clipText(cmdPart+" "+outPart+"  "+timePart, width)
}

func (m *Model) backgroundLines(width int, now time.Time) []string {
	var lines []string
	for _, bg := range m.backgrounds {
		if !bg.Running {
			continue
		}
		tail := ""
		if m.backgroundTail != nil {
			tail = m.backgroundTail[bg.ID]
		}
		lines = append(lines, mutedStyle.Render(backgroundStatusLine(bg, tail, width, now)))
	}
	return lines
}
