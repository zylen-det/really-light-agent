package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

type providerDialogFake struct {
	fakeClient
	provider ProviderConfig
	models   []string
	err      error
}

type providerTemplateFake struct {
	providerDialogFake
	templates []ProviderTemplate
}

func (f *providerTemplateFake) ProviderTemplates(context.Context) ([]ProviderTemplate, error) {
	return f.templates, nil
}

func (f *providerDialogFake) ProviderConnect(_ context.Context, cfg ProviderConfig) ([]string, error) {
	f.provider = cfg
	return f.models, f.err
}

func TestConnectCommandListsModelsAndShowsSuccess(t *testing.T) {
	f := &providerDialogFake{
		fakeClient: fakeClient{ch: make(chan session.Event, 1)},
		models:     []string{"gpt-4o-mini", "gpt-4.1"},
	}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/connect"
	if cmd := m.commandInput(); cmd != nil {
		_ = cmd()
	}
	if !m.providerDialog.open {
		t.Fatal("/connect did not open provider dialog")
	}
	m.providerDialog.id.SetValue("openai")
	m.providerDialog.protocol.SetValue("openai-compatible")
	m.providerDialog.baseURL.SetValue("https://api.openai.com/v1")
	m.providerDialog.apiKey.SetValue("secret-key")
	m.providerDialog.focus = providerAPIKeyFocus
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("provider submission returned no command")
	}
	_, closeCmd := m.Update(cmd())
	if !m.providerDialog.open || !m.providerDialog.success || m.providerDialog.modelCount != 2 {
		t.Fatalf("success state: open=%v success=%v count=%d", m.providerDialog.open, m.providerDialog.success, m.providerDialog.modelCount)
	}
	if f.provider.ID != "openai" || f.provider.Protocol != "openai-compatible" || f.provider.APIKey != "secret-key" {
		t.Fatalf("provider config=%+v", f.provider)
	}
	if closeCmd == nil {
		t.Fatal("success did not schedule close")
	}
	if strings.Contains(m.View().Content, "secret-key") {
		t.Fatal("API key leaked in provider dialog/view")
	}
	m.Update(providerCloseMsg{seq: m.providerDialog.seq})
	if m.providerDialog.open {
		t.Fatal("provider dialog did not close after success delay")
	}
}

func TestProviderListFailureRequiresEnterBack(t *testing.T) {
	f := &providerDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}, err: errors.New("list models failed")}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/connect"
	_ = m.commandInput()
	m.providerDialog.id.SetValue("local")
	m.providerDialog.protocol.SetValue("openai-compatible")
	m.providerDialog.baseURL.SetValue("http://127.0.0.1:8080/v1")
	m.providerDialog.focus = providerAPIKeyFocus
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("provider submission returned no command")
	}
	m.Update(cmd())
	if !m.providerDialog.open || m.providerDialog.connecting || m.providerDialog.err == "" {
		t.Fatalf("failure state: open=%v connecting=%v err=%q", m.providerDialog.open, m.providerDialog.connecting, m.providerDialog.err)
	}
	if !strings.Contains(m.View().Content, "Enter back") {
		t.Fatalf("failure view lacks back hint: %q", m.View().Content)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if m.providerDialog.open {
		t.Fatal("Enter did not return from failed provider connect")
	}
}

func TestProviderDialogRejectsPublicPlainHTTP(t *testing.T) {
	d := newProviderDialog()
	if cmd := d.openWith(""); cmd != nil {
		_ = cmd()
	}
	d.id.SetValue("local")
	d.protocol.SetValue("openai-compatible")
	d.baseURL.SetValue("http://example.com/v1")
	d.focus = providerAPIKeyFocus
	_, consumed, submit, _, _ := d.update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !consumed || submit || d.err == "" {
		t.Fatalf("public plain HTTP accepted: consumed=%v submit=%v err=%q", consumed, submit, d.err)
	}
}

func TestProviderDialogLoadsAndSelectsTemplate(t *testing.T) {
	f := &providerTemplateFake{
		providerDialogFake: providerDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}},
		templates: []ProviderTemplate{
			{ID: "local", Name: "Local server", Protocol: "openai-compatible", BaseURL: "http://127.0.0.1:8080/v1"},
			{ID: "openai", Name: "OpenAI", Protocol: "openai", BaseURL: "https://api.openai.com/v1"},
		},
	}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/connect"
	if cmd := m.commandInput(); cmd != nil {
		_ = cmd()
	}
	if !m.providerDialog.open || !m.providerDialog.templatesLoading {
		t.Fatalf("template loading state: open=%v loading=%v", m.providerDialog.open, m.providerDialog.templatesLoading)
	}
	m.Update(providerTemplatesMsg{templates: f.templates, epoch: m.epoch, seq: m.providerDialog.seq})
	if m.providerDialog.templateName() != "OpenAI" || m.providerDialog.id.Value() != "openai" {
		t.Fatalf("default template=%q id=%q", m.providerDialog.templateName(), m.providerDialog.id.Value())
	}
	view := m.View().Content
	if !strings.Contains(view, "Local server") || !strings.Contains(view, "OpenAI") {
		t.Fatalf("template list missing: %q", view)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
	if m.providerDialog.templateName() != "Custom provider" || m.providerDialog.id.Value() != "" {
		t.Fatalf("custom template selection=%q id=%q", m.providerDialog.templateName(), m.providerDialog.id.Value())
	}
}

func TestPasteReachesProviderAndModelInputs(t *testing.T) {
	f := &providerDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/connect"
	_ = m.commandInput()
	_ = m.providerDialog.setFocus(providerAPIKeyFocus)
	m.Update(tea.PasteMsg{Content: "secret-key"})
	if got := m.providerDialog.apiKey.Value(); got != "secret-key" {
		t.Fatalf("provider API key paste=%q", got)
	}

	m.providerDialog.close()
	m.input = "/model"
	_ = m.commandInput()
	m.Update(tea.PasteMsg{Content: "claude"})
	if got := m.modelDialog.query.Value(); got != "claude" {
		t.Fatalf("model query paste=%q", got)
	}
}

func TestPasteNormalizesMainComposerAndCtrlVKey(t *testing.T) {
	f := &fakeClient{ch: make(chan session.Event, 1)}
	m := New(Options{Client: f, SessionID: "s"})
	m.Update(tea.PasteMsg{Content: "hello\r\nworld\x00"})
	if got := m.input; got != "hello\nworld" {
		t.Fatalf("main composer paste=%q", got)
	}
	if !isPasteKey(tea.Key{Code: 'v', Mod: tea.ModCtrl}) {
		t.Fatal("Ctrl+V was not recognized as paste")
	}
}

func TestBackendAliasKeepsWebSocketDialog(t *testing.T) {
	f := &connectDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/backend"
	if cmd := m.commandInput(); cmd != nil {
		_ = cmd()
	}
	if !m.connectDialog.open || m.providerDialog.open {
		t.Fatalf("backend alias opened wrong dialog: backend=%v provider=%v", m.connectDialog.open, m.providerDialog.open)
	}
}

func TestProviderTemplateSearchAndEscape(t *testing.T) {
	d := newProviderDialog()
	templates := []ProviderTemplate{{ID: "deepseek", Name: "DeepSeek", Protocol: "openai-compatible", BaseURL: "https://api.deepseek.com"}, {ID: "other", Name: "Other DeepSeek proxy", Protocol: "openai-compatible", BaseURL: "https://example.com"}, {ID: "description", Name: "Something else", Protocol: "deepseek", BaseURL: "https://example.com"}}
	_ = d.openWithTemplates("", templates, false)
	d.update(tea.KeyPressMsg(tea.Key{Text: "deepseek"}))
	items := d.matchingTemplates()
	if len(items) != 3 || items[0].ID != "deepseek" || items[1].ID != "other" || items[2].ID != "description" {
		t.Fatalf("ranked providers: %+v", items)
	}
	if d.id.Value() != "deepseek" {
		t.Fatalf("selected provider: %q", d.id.Value())
	}
	d.update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if !d.open || d.templateSearch.Value() != "" {
		t.Fatal("first escape should clear search")
	}
	if d.id.Value() != "deepseek" {
		t.Fatalf("clearing search changed selected provider: %q", d.id.Value())
	}
	d.update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if d.open {
		t.Fatal("second escape should close")
	}
}

func TestProviderDialogDisplaysTenTemplatesAndOneHint(t *testing.T) {
	m := New(Options{})
	var templates []ProviderTemplate
	for i := 0; i < 15; i++ {
		templates = append(templates, ProviderTemplate{ID: fmt.Sprintf("p%02d", i), Name: fmt.Sprintf("Provider%02d", i)})
	}
	m.providerDialog.openWithTemplates("", templates, false)
	view := stripANSI(m.View().Content)
	visible := 0
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "Provider0") {
			visible++
		}
	}
	if visible < 9 || !strings.Contains(view, "Custom provider") {
		t.Fatalf("less than ten visible templates: %q", view)
	}
	if got := strings.Count(view, "Tab switch · Enter connect · Esc cancel"); got != 1 {
		t.Fatalf("instruction shown %d times: %q", got, view)
	}
}
