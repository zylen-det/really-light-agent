package tui

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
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

func (c *e2eTUIClient) Session(_ context.Context, _, method, arg string) (session.Snapshot, error) {
	c.commands = append(c.commands, [2]string{method, arg})
	return session.Snapshot{ID: "s1"}, nil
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

	// 2b. /model accepts a manual custom model ID not in the catalog.
	submitTUIInput(m, "/model")
	for _, r := range "gemini/gemini-3-pro" {
		m.Update(tea.KeyPressMsg(tea.Key{Text: string(r)}))
	}
	if !strings.Contains(m.View().Content, "Use custom model: gemini/gemini-3-pro") {
		t.Fatalf("custom model option missing:\n%s", m.View().Content)
	}
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	drainTUI(m, cmd)
	if m.model != "gemini/gemini-3-pro" {
		t.Fatalf("custom model = %q, want gemini/gemini-3-pro", m.model)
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
	var sawModel, sawCustomModel, sawReasoning, sawJumpto bool
	for _, call := range c.commands {
		switch call[0] {
		case "model":
			if call[1] == "anthropic/claude-sonnet-4-5" {
				sawModel = true
			}
			if call[1] == "gemini/gemini-3-pro" {
				sawCustomModel = true
			}
		case "reasoning":
			sawReasoning = call[1] != ""
		case "jumpto":
			sawJumpto = call[1] == "e2"
		}
	}
	if !sawModel || !sawCustomModel || !sawReasoning || !sawJumpto {
		t.Fatalf("missing expected commands in %v", c.commands)
	}
}

func typeTUIAndEnter(m *Model, text string) {
	for _, r := range text {
		m.Update(tea.KeyPressMsg(tea.Key{Text: string(r)}))
	}
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	drainTUI(m, cmd)
}

func TestTUITypedSlashCommandsWithArgsE2E(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	prevTheme := activeThemeName
	t.Cleanup(func() { _ = applyTheme(prevTheme) })

	c := &e2eTUIClient{fakeClient: fakeClient{ch: make(chan session.Event, 8)}}
	m := New(Options{Client: c, SessionID: "s1", Model: "openai/gpt-4o-mini"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	// 1. Typing /theme default char-by-char executes without palette eating args.
	if err := applyTheme("light"); err != nil {
		t.Fatal(err)
	}
	typeTUIAndEnter(m, "/theme default")
	if activeThemeName != "default" {
		t.Fatalf("activeThemeName = %q, want default", activeThemeName)
	}

	// 2. Typing /theme install <abs_path> char-by-char opens install confirm and installs it.
	themeFile := filepath.Join(t.TempDir(), "custom-typed.json")
	if err := os.WriteFile(themeFile, []byte(`{"accent":"#123456"}`), 0644); err != nil {
		t.Fatal(err)
	}
	typeTUIAndEnter(m, "/theme install "+themeFile)
	if !m.jumptoDialog.open || m.jumptoDialog.ecosystem != "confirm" {
		t.Fatalf("expected confirm dialog open, got open=%v eco=%q", m.jumptoDialog.open, m.jumptoDialog.ecosystem)
	}
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	drainTUI(m, cmd)
	if activeThemeName != "custom-typed" {
		t.Fatalf("activeThemeName = %q, want custom-typed", activeThemeName)
	}
	// Close the theme list dialog that opens after install.
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))

	// 3. Typing /image <abs_path> char-by-char attaches image marker to input.
	pngBytes, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO7Z0XQAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	imgFile := filepath.Join(t.TempDir(), "card.png")
	if err := os.WriteFile(imgFile, pngBytes, 0644); err != nil {
		t.Fatal(err)
	}
	typeTUIAndEnter(m, "/image "+imgFile)
	if !strings.Contains(m.input, "[Image #1]") || len(m.images) != 1 {
		t.Fatalf("expected attached image in input=%q images=%d", m.input, len(m.images))
	}
	m.input = ""
	m.inputCursor = -1
	m.images = nil

	// 4. Typing /btw <question> char-by-char opens the side-question overlay with question.
	typeTUIAndEnter(m, "/btw side question")
	if !m.btw.open || m.btw.question != "side question" {
		t.Fatalf("expected btw open with question, got open=%v question=%q", m.btw.open, m.btw.question)
	}
	if m.btw.cancel != nil {
		m.btw.cancel()
	}

	// 5. Palette-select of /btw without args preserves prefix behavior.
	typeTUIAndEnter(m, "/btw")
	if m.input != "/btw " {
		t.Fatalf("palette-select /btw input = %q, want %q", m.input, "/btw ")
	}
}
