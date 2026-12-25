package tui

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	providerTemplateFocus = iota
	providerIDFocus
	providerProtocolFocus
	providerBaseURLFocus
	providerAPIKeyFocus
)

// providerDialog is the frontend BYOK form. It collects provider metadata and
// a credential, then asks the backend to discover the provider's models.
type providerDialog struct {
	open             bool
	connecting       bool
	success          bool
	modelCount       int
	focus            int
	seq              uint64
	err              string
	templateErr      string
	templatesLoading bool
	templates        []ProviderTemplate
	templateSelected int
	templateSearch   textinput.Model
	id               textinput.Model
	protocol         textinput.Model
	baseURL          textinput.Model
	apiKey           textinput.Model
}

func providerInput(placeholder string, limit int) textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = placeholder
	in.CharLimit = limit
	in.SetWidth(48)
	in.SetVirtualCursor(true)
	return in
}

func newProviderDialog() providerDialog {
	d := providerDialog{
		templateSearch: newSelectorInput("filter providers"),
		id:             providerInput("openai", 128),
		protocol:       providerInput("openai-compatible", 128),
		baseURL:        providerInput("https://api.openai.com/v1", 2048),
		apiKey:         providerInput("API key (optional for local)", 4096),
	}
	d.protocol.SetValue("openai-compatible")
	d.apiKey.EchoMode = textinput.EchoPassword
	d.apiKey.EchoCharacter = '•'
	d.setFocus(providerIDFocus)
	return d
}

func (d *providerDialog) openWith(prefill string) tea.Cmd {
	return d.openWithTemplates(prefill, nil, false)
}

func (d *providerDialog) openLoading(prefill string) tea.Cmd {
	return d.openWithTemplates(prefill, nil, true)
}

func (d *providerDialog) openWithTemplates(prefill string, templates []ProviderTemplate, loading bool) tea.Cmd {
	d.seq++
	d.open = true
	d.connecting = false
	d.success = false
	d.modelCount = 0
	d.err = ""
	d.templateErr = ""
	d.templatesLoading = false
	d.templateErr = ""
	d.templatesLoading = loading
	d.templates = normalizeProviderTemplates(templates)
	d.templateSearch.SetValue("")
	d.templateSelected = chooseProviderTemplate(d.templates, providerPrefill(prefill))
	d.id.SetValue(providerPrefill(prefill))
	d.protocol.SetValue("openai-compatible")
	d.baseURL.SetValue("")
	d.apiKey.SetValue("")
	if providerPrefill(prefill) == "" || d.templateSelected > 0 {
		d.applyTemplate()
	}
	d.focus = providerTemplateFocus
	return d.setFocus(d.focus)
}

func providerPrefill(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parts := strings.SplitN(raw, "/", 2)
	return strings.TrimSpace(parts[0])
}

func normalizeProviderTemplates(templates []ProviderTemplate) []ProviderTemplate {
	out := []ProviderTemplate{{Name: "Custom provider", Protocol: "openai-compatible"}}
	seen := map[string]bool{"custom": true}
	for _, item := range templates {
		item.ID = strings.TrimSpace(item.ID)
		item.Name = strings.TrimSpace(item.Name)
		item.Protocol = strings.TrimSpace(item.Protocol)
		item.BaseURL = strings.TrimSpace(item.BaseURL)
		if item.ID == "" || seen[item.ID] {
			continue
		}
		if item.Name == "" {
			item.Name = item.ID
		}
		seen[item.ID] = true
		out = append(out, item)
	}
	sort.SliceStable(out[1:], func(i, j int) bool {
		return strings.ToLower(out[i+1].Name) < strings.ToLower(out[j+1].Name)
	})
	return out
}

func chooseProviderTemplate(templates []ProviderTemplate, id string) int {
	for i, item := range templates {
		if id != "" && item.ID == id {
			return i
		}
	}
	return 0
}

func (d *providerDialog) setTemplates(templates []ProviderTemplate) {
	currentID := strings.TrimSpace(d.id.Value())
	d.templates = normalizeProviderTemplates(templates)
	d.templateSelected = chooseProviderTemplate(d.templates, currentID)
	d.templatesLoading = false
	if d.templateSearch.Value() != "" {
		d.templateSelected = 0
		d.applyTemplate()
		return
	}
	if currentID == "" || d.templates[d.templateSelected].ID == currentID {
		d.applyTemplate()
	}
}

func (d *providerDialog) applyTemplate() {
	items := d.matchingTemplates()
	if d.templateSelected < 0 || d.templateSelected >= len(items) {
		return
	}
	item := items[d.templateSelected]
	if item.ID == "" {
		d.id.SetValue("")
		d.protocol.SetValue("openai-compatible")
		d.baseURL.SetValue("")
		return
	}
	d.id.SetValue(item.ID)
	if item.Protocol != "" {
		d.protocol.SetValue(item.Protocol)
	}
	d.baseURL.SetValue(item.BaseURL)
}

func (d *providerDialog) matchingTemplates() []ProviderTemplate {
	q := d.templateSearch.Value()
	items := make([]ProviderTemplate, 0, len(d.templates))
	for _, item := range d.templates {
		if searchRank(q, []string{item.Name, item.ID}, []string{item.Protocol, item.BaseURL}) >= 0 {
			items = append(items, item)
		}
	}
	if strings.TrimSpace(q) != "" {
		sort.SliceStable(items, func(i, j int) bool {
			return searchRank(q, []string{items[i].Name, items[i].ID}, []string{items[i].Protocol, items[i].BaseURL}) < searchRank(q, []string{items[j].Name, items[j].ID}, []string{items[j].Protocol, items[j].BaseURL})
		})
	}
	return items
}

func (d *providerDialog) moveTemplate(delta int) {
	items := d.matchingTemplates()
	if len(items) == 0 || d.templatesLoading {
		return
	}
	d.templateSelected = (d.templateSelected + delta) % len(items)
	if d.templateSelected < 0 {
		d.templateSelected += len(items)
	}
	d.applyTemplate()
}

func (d *providerDialog) close() {
	d.seq++
	d.open = false
	d.connecting = false
	d.success = false
	d.modelCount = 0
	d.err = ""
	for _, in := range []*textinput.Model{&d.templateSearch, &d.id, &d.protocol, &d.baseURL, &d.apiKey} {
		in.Blur()
	}
	// Do not retain the credential after the modal closes.
	d.apiKey.SetValue("")
}

func (d *providerDialog) setFocus(focus int) tea.Cmd {
	if focus < providerTemplateFocus || focus > providerAPIKeyFocus {
		focus = providerTemplateFocus
	}
	d.focus = focus
	for _, in := range []*textinput.Model{&d.templateSearch, &d.id, &d.protocol, &d.baseURL, &d.apiKey} {
		in.Blur()
	}
	if focus == providerTemplateFocus {
		return d.templateSearch.Focus()
	}
	return []*textinput.Model{&d.id, &d.protocol, &d.baseURL, &d.apiKey}[focus-1].Focus()
}

func (d *providerDialog) active() *textinput.Model {
	if d.focus == providerTemplateFocus {
		return nil
	}
	return []*textinput.Model{&d.id, &d.protocol, &d.baseURL, &d.apiKey}[d.focus-1]
}

func (d *providerDialog) paste(content string) tea.Cmd {
	if !d.open || d.connecting || d.success || d.err != "" {
		return nil
	}
	if d.focus == providerTemplateFocus {
		updated, cmd := d.templateSearch.Update(tea.PasteMsg{Content: content})
		d.templateSearch = updated
		d.templateSelected = 0
		d.applyTemplate()
		return cmd
	}
	updated, cmd := d.active().Update(tea.PasteMsg{Content: content})
	switch d.focus {
	case providerIDFocus:
		d.id = updated
	case providerProtocolFocus:
		d.protocol = updated
	case providerBaseURLFocus:
		d.baseURL = updated
	case providerAPIKeyFocus:
		d.apiKey = updated
	}
	return cmd
}

func (d *providerDialog) values() ProviderConfig {
	return ProviderConfig{
		ID:       strings.TrimSpace(d.id.Value()),
		Protocol: strings.TrimSpace(d.protocol.Value()),
		BaseURL:  strings.TrimSpace(d.baseURL.Value()),
		APIKey:   strings.TrimSpace(d.apiKey.Value()),
	}
}

func (d *providerDialog) validate() error {
	cfg := d.values()
	if cfg.ID == "" {
		return fmt.Errorf("provider ID is required")
	}
	if strings.ContainsAny(cfg.ID, "/ \t\r\n") {
		return fmt.Errorf("provider ID must not contain spaces or /")
	}
	if cfg.Protocol == "" {
		return fmt.Errorf("protocol is required")
	}
	if cfg.BaseURL == "" {
		return fmt.Errorf("base URL is required")
	}
	u, err := url.ParseRequestURI(cfg.BaseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("enter a valid provider base URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("provider base URL must use http:// or https://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("provider base URL cannot contain credentials, query, or fragment")
	}
	if u.Scheme == "http" && !isLoopbackProviderHost(u.Hostname()) {
		return fmt.Errorf("plain HTTP provider URLs must use localhost")
	}
	if apiKey := cfg.APIKey; apiKey != "" {
		if len(apiKey) > 7 && strings.EqualFold(apiKey[:7], "Bearer ") {
			apiKey = strings.TrimSpace(apiKey[7:])
		}
		if strings.ContainsAny(apiKey, " \t\r\n") {
			return fmt.Errorf("API key must not contain spaces or line breaks")
		}
	}
	return nil
}

func isLoopbackProviderHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// update handles modal-owned keys. submit is true only after the final field
// validates; cancel is true when Esc closes the form.
func (d *providerDialog) update(msg tea.KeyPressMsg) (cmd tea.Cmd, consumed, submit, cancel bool, cfg ProviderConfig) {
	if !d.open {
		return nil, false, false, false, ProviderConfig{}
	}
	k := msg.Key()
	if k.Code == tea.KeyEscape {
		d.close()
		return nil, true, false, true, ProviderConfig{}
	}
	if d.success {
		return nil, true, false, false, ProviderConfig{}
	}
	if d.err != "" {
		if k.Code == tea.KeyEnter {
			d.close()
			return nil, true, false, true, ProviderConfig{}
		}
		return nil, true, false, false, ProviderConfig{}
	}
	if d.connecting {
		return nil, true, false, false, ProviderConfig{}
	}
	if d.focus == providerTemplateFocus {
		switch k.Code {
		case tea.KeyUp:
			d.moveTemplate(-1)
			return nil, true, false, false, ProviderConfig{}
		case tea.KeyDown:
			d.moveTemplate(1)
			return nil, true, false, false, ProviderConfig{}
		case tea.KeyEnter:
			if !d.templatesLoading && len(d.matchingTemplates()) > 0 {
				d.applyTemplate()
				return d.setFocus(providerIDFocus), true, false, false, ProviderConfig{}
			}
			return nil, true, false, false, ProviderConfig{}
		}
		if k.Code != tea.KeyTab {
			updated, cmd := d.templateSearch.Update(msg)
			changed := updated.Value() != d.templateSearch.Value()
			if changed {
				d.templateSelected = 0
			}
			d.templateSearch = updated
			if changed {
				d.applyTemplate()
			}
			return cmd, true, false, false, ProviderConfig{}
		}
	}
	if k.Code == tea.KeyTab {
		if d.focus == providerTemplateFocus && !d.templatesLoading && len(d.matchingTemplates()) == 0 {
			return nil, true, false, false, ProviderConfig{}
		}
		next := d.focus + 1
		if k.Mod&tea.ModShift != 0 {
			next = d.focus - 1
		}
		if next < providerTemplateFocus {
			next = providerAPIKeyFocus
		}
		if next > providerAPIKeyFocus {
			next = providerTemplateFocus
		}
		return d.setFocus(next), true, false, false, ProviderConfig{}
	}
	if k.Code == tea.KeyEnter {
		if d.focus < providerAPIKeyFocus {
			return d.setFocus(d.focus + 1), true, false, false, ProviderConfig{}
		}
		if err := d.validate(); err != nil {
			d.err = err.Error()
			return nil, true, false, false, ProviderConfig{}
		}
		d.connecting = true
		return nil, true, true, false, d.values()
	}
	updated, inputCmd := d.active().Update(msg)
	switch d.focus {
	case providerIDFocus:
		d.id = updated
	case providerProtocolFocus:
		d.protocol = updated
	case providerBaseURLFocus:
		d.baseURL = updated
	case providerAPIKeyFocus:
		d.apiKey = updated
	}
	return inputCmd, true, false, false, ProviderConfig{}
}

func (d *providerDialog) lines(width, height int) []string {
	if !d.open {
		return nil
	}
	boxWidth := selectorBoxWidth(width)
	inner := boxWidth - 4
	d.templateSearch.SetWidth(maxInt(1, inner-12))
	for _, in := range []*textinput.Model{&d.id, &d.protocol, &d.baseURL, &d.apiKey} {
		in.SetWidth(maxInt(1, inner-12))
	}
	top := dialogTop(boxWidth, "Connect model")
	line := func(body string) string {
		body = ansi.Truncate(body, inner, "")
		if w := lipgloss.Width(body); w < inner {
			body += strings.Repeat(" ", inner-w)
		}
		return "│ " + body + " │"
	}
	status := ""
	if d.connecting {
		status = "listing models…"
	} else if d.success {
		status = fmt.Sprintf("connected · %d models", d.modelCount)
	}
	hint := "Tab switch · Enter connect · Esc cancel"
	if d.success {
		hint = "connected · closing…"
	} else if d.err != "" {
		hint = "Enter back · Esc cancel"
	}
	lines := []string{top, line(accentStyle.Render("Template ") + d.templateSearch.View())}
	if d.templatesLoading {
		lines = append(lines, line(mutedStyle.Render("loading provider templates…")))
	} else {
		maxTemplates := height - 8
		if d.templateErr != "" {
			maxTemplates--
		}
		if status != "" || d.err != "" {
			maxTemplates--
		}
		if maxTemplates < 1 {
			maxTemplates = 1
		}
		if maxTemplates > 10 {
			maxTemplates = 10
		}
		start := 0
		visible := d.matchingTemplates()
		if len(visible) == 0 {
			lines = append(lines, line(mutedStyle.Render("no matching providers")))
		}
		if len(visible) > maxTemplates {
			start = d.templateSelected - maxTemplates + 1
			if start < 0 {
				start = 0
			}
			if start+maxTemplates > len(visible) {
				start = len(visible) - maxTemplates
			}
			visible = visible[start : start+maxTemplates]
		}
		for i, item := range visible {
			prefix := "  "
			if start+i == d.templateSelected {
				prefix = "› "
			}
			label := prefix + item.Name
			if item.ID != "" && item.ID != item.Name {
				label += "  " + item.ID
			}
			if item.Connected {
				label += "  ✓ connected"
			}
			if start+i == d.templateSelected {
				lines = append(lines, line(paletteSelectedStyle.Render(label)))
			} else {
				lines = append(lines, line(label))
			}
		}
		if d.templateErr != "" {
			lines = append(lines, line(mutedStyle.Render("template list unavailable; custom is still available")))
		}
	}
	if d.templatesLoading || len(d.matchingTemplates()) > 0 {
		lines = append(lines,
			line(accentStyle.Render("Provider ")+d.id.View()),
			line(accentStyle.Render("Protocol ")+d.protocol.View()),
			line(accentStyle.Render("Base URL ")+d.baseURL.View()),
			line(accentStyle.Render("API key  ")+d.apiKey.View()))
	}
	if d.err != "" {
		for i, part := range wrapCodeLine(d.err, maxInt(8, inner-10)) {
			prefix := "          "
			if i == 0 {
				prefix = "! failed: "
			}
			lines = append(lines, line(errorStyle.Render(prefix+part)))
		}
	} else if status != "" {
		lines = append(lines, line(accentStyle.Render(status)))
	}
	lines = append(lines, line(mutedStyle.Render(hint)), "╰"+strings.Repeat("─", boxWidth-2)+"╯")
	return lines
}

func (d *providerDialog) templateName() string {
	items := d.matchingTemplates()
	if d.templateSelected >= 0 && d.templateSelected < len(items) {
		return items[d.templateSelected].Name
	}
	return "Custom provider"
}

func (m *Model) openProviderDialog(prefill string) tea.Cmd {
	client, _, epoch := m.current()
	if _, ok := client.(ProviderControls); !ok {
		m.recordError(fmt.Errorf("/connect requires a provider-capable backend"))
		return nil
	}
	if tc, ok := client.(ProviderTemplateControls); ok {
		cmd := m.providerDialog.openLoading(prefill)
		seq := m.providerDialog.seq
		return tea.Batch(cmd, func() tea.Msg {
			templates, err := tc.ProviderTemplates(context.Background())
			return providerTemplatesMsg{templates: templates, err: err, epoch: epoch, seq: seq}
		})
	}
	return m.providerDialog.openWith(prefill)
}

func (m *Model) applyProvider(cfg ProviderConfig) tea.Cmd {
	client, _, epoch := m.current()
	pc, ok := client.(ProviderControls)
	seq := m.providerDialog.seq
	if !ok {
		m.providerDialog.connecting = false
		m.providerDialog.err = "/connect requires provider controls"
		return nil
	}
	return func() tea.Msg {
		models, err := pc.ProviderConnect(context.Background(), cfg)
		return providerApplyMsg{models: models, err: err, epoch: epoch, seq: seq}
	}
}

type providerApplyMsg struct {
	models []string
	err    error
	epoch  uint64
	seq    uint64
}

type providerTemplatesMsg struct {
	templates []ProviderTemplate
	err       error
	epoch     uint64
	seq       uint64
}

type providerCloseMsg struct {
	seq uint64
}
