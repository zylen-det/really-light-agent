package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

type e2eTUIClient struct {
	fakeClient
	entries         []session.Entry
	models          []string
	reasoningLevels []string
	commands        [][2]string
	connectedURL    string
	connectedToken  string
	connectedProv   ProviderConfig
	imagePrompts    int
}

func (c *e2eTUIClient) Command(_ context.Context, _ string, method, arg string) error {
	c.commands = append(c.commands, [2]string{method, arg})
	return nil
}

func (c *e2eTUIClient) ModelOptions(context.Context, string) ([]string, error) {
	return c.models, nil
}

func (c *e2eTUIClient) ReasoningOptions(context.Context, string) ([]string, error) {
	return c.reasoningLevels, nil
}

func (c *e2eTUIClient) History(context.Context, string, int, int) ([]session.Entry, error) {
	return c.entries, nil
}

func (c *e2eTUIClient) Connect(_ context.Context, url, token string) (Client, error) {
	c.connectedURL, c.connectedToken = url, token
	return c, nil
}

func (c *e2eTUIClient) ProviderTemplates(context.Context) ([]ProviderTemplate, error) {
	return []ProviderTemplate{{ID: "local", Name: "Local", Protocol: "openai-compatible", BaseURL: "http://127.0.0.1:8080/v1"}}, nil
}

func (c *e2eTUIClient) ProviderConnect(_ context.Context, cfg ProviderConfig) ([]string, error) {
	c.connectedProv = cfg
	return []string{"m1"}, nil
}

func (c *e2eTUIClient) PromptImages(_ context.Context, _, _ string, images []session.Image) error {
	c.imagePrompts += len(images)
	return nil
}

func drainTUI(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() {
		done <- cmd()
	}()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(100 * time.Millisecond):
		return
	}
	if msg == nil {
		return
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			drainTUI(m, sub)
		}
		return
	}
	_, next := m.Update(msg)
	drainTUI(m, next)
}

func submitTUIInput(m *Model, text string) {
	m.Update(tea.PasteMsg{Content: text})
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	drainTUI(m, cmd)
}

func TestTUICoreInteractiveFlowsE2E(t *testing.T) {
	c := &e2eTUIClient{
		fakeClient:      fakeClient{ch: make(chan session.Event, 8)},
		models:          []string{"openai/gpt-4o-mini", "anthropic/claude-sonnet-4-5"},
		reasoningLevels: []string{"low", "medium", "high"},
		entries: []session.Entry{
			{ID: "e1", Type: "message", Role: "user", Text: "first question"},
			{ID: "e2", ParentID: "e1", Type: "message", Role: "assistant", Text: "first answer"},
		},
	}
	m := New(Options{Client: c, SessionID: "s1", Model: "openai/gpt-4o-mini"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	// 1. Slash command palette opens, filters, and Escape closes without mutating draft.
	m.Update(tea.KeyPressMsg(tea.Key{Text: "/"}))
	m.Update(tea.KeyPressMsg(tea.Key{Text: "m"}))
	m.Update(tea.KeyPressMsg(tea.Key{Text: "o"}))
	if !strings.Contains(m.View().Content, "/model") {
		t.Fatalf("command palette did not open/filter:\n%s", m.View().Content)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	for range 3 {
		m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	}

	// 2. /model opens model selector, filters, and applies selection.
	submitTUIInput(m, "/model")
	if !strings.Contains(m.View().Content, "Select model") {
		t.Fatalf("model dialog did not open:\n%s", m.View().Content)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "claude"}))
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	drainTUI(m, cmd)
	if m.model != "anthropic/claude-sonnet-4-5" {
		t.Fatalf("model = %q, want anthropic/claude-sonnet-4-5", m.model)
	}

	// 3. /reasoning opens reasoning picker and applies selection.
	submitTUIInput(m, "/reasoning")
	if !strings.Contains(m.View().Content, "high") {
		t.Fatalf("reasoning dialog missing levels:\n%s", m.View().Content)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	drainTUI(m, cmd)

	// 4. /settings opens settings dialog and Escape closes it.
	submitTUIInput(m, "/settings")
	if !strings.Contains(m.View().Content, "Session settings") {
		t.Fatalf("settings dialog did not open:\n%s", m.View().Content)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))

	// 5. /tree opens branch selector and switches branch.
	submitTUIInput(m, "/tree")
	if !m.jumptoDialog.open || len(m.jumptoDialog.items) != 2 {
		t.Fatalf("tree dialog items = %+v", m.jumptoDialog.items)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	drainTUI(m, cmd)

	// 6. /connect opens provider dialog, selects Local template, and connects.
	submitTUIInput(m, "/connect")
	if !strings.Contains(m.View().Content, "Local") {
		t.Fatalf("connect dialog did not open:\n%s", m.View().Content)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	drainTUI(m, cmd)
	for range 4 {
		if c.connectedProv.ID != "" {
			break
		}
		_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
		drainTUI(m, cmd)
	}
	if c.connectedProv.ID != "local" {
		t.Fatalf("provider connect got %+v\nview:\n%s", c.connectedProv, m.View().Content)
	}

	// Verify backend commands were recorded for model, reasoning, and jumpto.
	var sawModel, sawReasoning, sawJumpto bool
	for _, call := range c.commands {
		switch call[0] {
		case "model":
			sawModel = call[1] == "anthropic/claude-sonnet-4-5"
		case "reasoning":
			sawReasoning = call[1] != ""
		case "jumpto":
			sawJumpto = call[1] == "e2"
		}
	}
	if !sawModel || !sawReasoning || !sawJumpto {
		t.Fatalf("missing expected commands in %v", c.commands)
	}
}
