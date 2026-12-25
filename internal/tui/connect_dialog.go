package tui

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	connectURLFocus = iota
	connectTokenFocus
	defaultConnectURL = "ws://127.0.0.1:8788"
)

// connectDialog is a frontend-only modal. It owns text editing and validation;
// the parent model remains responsible for starting the transport connection.
type connectDialog struct {
	open       bool
	connecting bool
	focus      int
	err        string
	url        textinput.Model
	token      textinput.Model
}

func newConnectDialog() connectDialog {
	u := textinput.New()
	u.Prompt = ""
	u.Placeholder = defaultConnectURL
	u.CharLimit = 2048
	u.SetWidth(48)
	u.SetVirtualCursor(true)
	t := textinput.New()
	t.Prompt = ""
	t.Placeholder = "optional bearer token"
	t.EchoMode = textinput.EchoPassword
	t.EchoCharacter = '•'
	t.CharLimit = 4096
	t.SetWidth(48)
	t.SetVirtualCursor(true)
	d := connectDialog{focus: connectURLFocus, url: u, token: t}
	d.setFocus(connectURLFocus)
	return d
}

func (d *connectDialog) openWith(rawURL, token string) tea.Cmd {
	d.open = true
	d.connecting = false
	d.err = ""
	d.url.SetValue(strings.TrimSpace(rawURL))
	d.token.SetValue(token)
	d.focus = connectURLFocus
	return d.setFocus(d.focus)
}

func (d *connectDialog) close() {
	d.open = false
	d.connecting = false
	d.err = ""
	d.focus = connectURLFocus
	d.url.Blur()
	d.token.Blur()
	d.token.SetValue("")
}

func (d *connectDialog) setFocus(focus int) tea.Cmd {
	d.focus = focus
	d.url.Blur()
	d.token.Blur()
	if focus == connectTokenFocus {
		return d.token.Focus()
	}
	return d.url.Focus()
}

func (d *connectDialog) active() *textinput.Model {
	if d.focus == connectTokenFocus {
		return &d.token
	}
	return &d.url
}

func (d *connectDialog) paste(content string) tea.Cmd {
	if !d.open || d.connecting {
		return nil
	}
	updated, cmd := d.active().Update(tea.PasteMsg{Content: content})
	if d.focus == connectTokenFocus {
		d.token = updated
	} else {
		d.url = updated
	}
	d.err = ""
	return cmd
}

func (d *connectDialog) values() (string, string) {
	rawURL := strings.TrimSpace(d.url.Value())
	if rawURL == "" {
		rawURL = defaultConnectURL
	}
	return rawURL, d.token.Value()
}

func (d *connectDialog) validate() error {
	rawURL, _ := d.values()
	if rawURL == "" {
		return fmt.Errorf("URL is required")
	}
	u, err := url.ParseRequestURI(rawURL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("enter a valid WebSocket URL")
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return fmt.Errorf("URL must use ws:// or wss://")
	}
	return nil
}

// update handles modal-owned keys. submit is true only after a validated
// second-field Enter; cancel is true when Esc closes the modal.
func (d *connectDialog) update(msg tea.KeyPressMsg) (cmd tea.Cmd, consumed, submit, cancel bool) {
	if !d.open {
		return nil, false, false, false
	}
	if msg.Key().Code == tea.KeyEscape {
		d.close()
		return nil, true, false, true
	}
	if d.connecting {
		return nil, true, false, false
	}
	k := msg.Key()
	if k.Code == tea.KeyTab {
		next := connectTokenFocus
		if k.Mod&tea.ModShift != 0 {
			next = connectURLFocus
		} else if d.focus == connectTokenFocus {
			next = connectURLFocus
		}
		return d.setFocus(next), true, false, false
	}
	if k.Code == tea.KeyEnter {
		if d.focus == connectURLFocus {
			return d.setFocus(connectTokenFocus), true, false, false
		}
		if err := d.validate(); err != nil {
			d.err = err.Error()
			return nil, true, false, false
		}
		d.err = ""
		d.connecting = true
		return nil, true, true, false
	}
	updated, inputCmd := d.active().Update(msg)
	if d.focus == connectTokenFocus {
		d.token = updated
	} else {
		d.url = updated
	}
	d.err = ""
	return inputCmd, true, false, false
}

func (d *connectDialog) lines(width int) []string {
	if !d.open {
		return nil
	}
	boxWidth := selectorBoxWidth(width)
	inner := boxWidth - 4
	d.url.SetWidth(maxInt(1, inner-8))
	d.token.SetWidth(maxInt(1, inner-8))
	top := dialogTop(boxWidth, "Connect backend")
	line := func(body string) string {
		body = ansi.Truncate(body, inner, "")
		if w := lipgloss.Width(body); w < inner {
			body += strings.Repeat(" ", inner-w)
		}
		return "│ " + body + " │"
	}
	urlLabel := mutedStyle.Render("  URL   ")
	tokenLabel := mutedStyle.Render("  Token ")
	hint := "Enter next · Tab switch · Esc cancel"
	if d.focus == connectURLFocus {
		urlLabel = accentStyle.Render("› URL   ")
	} else {
		tokenLabel = accentStyle.Render("› Token ")
		hint = "Enter connect · Tab switch · Esc cancel"
	}
	urlLine := urlLabel + d.url.View()
	tokenLine := tokenLabel + d.token.View()
	out := []string{
		top,
		line(urlLine),
		line(tokenLine),
	}
	if d.err != "" {
		for i, part := range wrapCodeLine(d.err, maxInt(8, inner-2)) {
			prefix := "  "
			if i == 0 {
				prefix = "! "
			}
			out = append(out, line(errorStyle.Render(prefix+part)))
		}
	} else if d.connecting {
		out = append(out, line(accentStyle.Render("connecting…")))
	} else {
		out = append(out, line(mutedStyle.Render(hint)))
	}
	out = append(out,
		line(""),
		line(mutedStyle.Render("WebSocket backends only · empty URL uses "+defaultConnectURL)),
		"╰"+strings.Repeat("─", boxWidth-2)+"╯",
	)
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (m *Model) openConnectDialog(rawURL, token string) tea.Cmd {
	client, _, _ := m.current()
	if _, ok := client.(ConnectionControls); !ok {
		m.recordError(fmt.Errorf("/backend is unavailable for this client"))
		return nil
	}
	return m.connectDialog.openWith(rawURL, token)
}

func isWebSocketURL(raw string) bool {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return false
	}
	u, err := url.ParseRequestURI(fields[0])
	return err == nil && u.Host != "" && (u.Scheme == "ws" || u.Scheme == "wss")
}

func (m *Model) startBackendConnectArgs(raw string) tea.Cmd {
	client, _, _ := m.current()
	if _, ok := client.(ConnectionControls); !ok {
		return func() tea.Msg { return eventsMsg{err: fmt.Errorf("backend connection is unavailable for this client")} }
	}
	args := strings.Fields(strings.TrimSpace(raw))
	if len(args) == 0 {
		return m.openConnectDialog("", "")
	}
	token := ""
	if len(args) > 1 {
		token = args[1]
	}
	return m.startConnect(args[0], token, false)
}

func (m *Model) backendConnectCommand(p string, parts []string) tea.Cmd {
	client, _, _ := m.current()
	if _, ok := client.(ConnectionControls); !ok {
		return func() tea.Msg { return eventsMsg{err: fmt.Errorf("backend connection is unavailable for this client")} }
	}
	arg := strings.TrimSpace(strings.TrimPrefix(p, parts[0]))
	if arg == "" {
		return m.openConnectDialog("", "")
	}
	return m.startBackendConnectArgs(arg)
}

func (m *Model) startConnect(rawURL, token string, popup bool) tea.Cmd {
	client, _, _ := m.current()
	cc, ok := client.(ConnectionControls)
	if !ok {
		if popup {
			m.connectDialog.connecting = false
			m.connectDialog.err = "/backend is unavailable for this client"
			m.connectDialog.open = true
		}
		return nil
	}
	m.mu.Lock()
	m.connectSeq++
	connectSeq := m.connectSeq
	m.mu.Unlock()
	return func() tea.Msg {
		connected, err := cc.Connect(context.Background(), rawURL, token)
		return connectionMsg{client: connected, err: err, connectSeq: connectSeq, popup: popup}
	}
}
