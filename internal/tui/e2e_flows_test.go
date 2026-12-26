package tui

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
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
	if _, ok := msg.(toolTickMsg); ok {
		_, _ = m.Update(msg)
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
	if !m.reasoningDialog.open {
		t.Fatal("expected reasoning dialog to open after model selection")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))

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
	if m.reasoningDialog.open {
		m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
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

func TestTUIErrorUXFlowsE2E(t *testing.T) {
	c := &e2eTUIClient{fakeClient: fakeClient{ch: make(chan session.Event, 8)}}
	m := New(Options{Client: c, SessionID: "s1", Model: "openai/gpt-5"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	close(c.ch)

	// 1. Unknown slash command /modle shows error with did-you-mean /model suggestion.
	m.input = "/modle"
	m.inputCursor = len([]rune(m.input))
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	drainTUI(m, cmd)
	if m.err == nil || !strings.Contains(m.err.Error(), "unknown command /modle") || !strings.Contains(m.err.Error(), "did you mean /model?") {
		t.Fatalf("expected unknown slash suggestion error, got %v", m.err)
	}

	// 2. Daemon disconnect (EOF) sets disconnected state in View() with human message.
	m.Update(listenErrorMsg{err: io.EOF, epoch: m.epoch, listenGen: m.listenGen})
	if !m.disconnected {
		t.Fatal("expected model to enter disconnected state on EOF")
	}
	if m.err == nil || !strings.Contains(m.err.Error(), "backend connection lost") {
		t.Fatalf("expected human disconnect error, got %v", m.err)
	}
	if view := m.View().Content; !strings.Contains(view, "DISCONNECTED") {
		t.Fatalf("expected DISCONNECTED indicator in View(), got:\n%s", view)
	}

	// 3. Failed prompt does not glue old unsent text onto newly typed composer input.
	m.input = "new draft"
	m.inputCursor = len([]rune(m.input))
	m.Update(promptResultMsg{err: io.EOF, prompt: "old failed prompt", epoch: m.epoch})
	if m.input != "new draft" {
		t.Fatalf("composer input glued failed prompt: got %q, want %q", m.input, "new draft")
	}
}

func TestTUIStateAndPermissionFlowsE2E(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(func() { _ = applyTheme("default") })

	c := &e2eTUIClient{fakeClient: fakeClient{ch: make(chan session.Event, 16)}}
	m := New(Options{Client: c, SessionID: "s1", Model: "openai/gpt-5"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	close(c.ch)

	// S6: Permission ask mode is visible in status bar and dialog title, and denied tools show denied.
	typeTUIAndEnter(m, "/permission ask")
	if m.permissionMode != "ask" {
		t.Fatalf("permissionMode = %q, want ask", m.permissionMode)
	}
	if view := stripANSI(m.View().Content); !strings.Contains(view, "ASK ·") {
		t.Fatalf("status bar missing ASK indicator:\n%s", view)
	}
	m.openPermissionDialog()
	if !strings.Contains(m.permissionDialog.title, "ASK") {
		t.Fatalf("permission dialog title did not reflect ASK: %q", m.permissionDialog.title)
	}
	m.permissionDialog.close()

	m.applyEvent(session.Event{Seq: 1, Type: "tool_start", TurnID: "t1", Text: "write", Data: []byte(`{"id":"w1","name":"write"}`)})
	m.applyEvent(session.Event{Seq: 2, Type: "tool_end", TurnID: "t1", Data: []byte(`{"data":{"tool_call_id":"w1","result":{"type":"error","data":{"error":"permission denied"}}}}`)})
	if view := stripANSI(m.View().Content); !strings.Contains(view, "denied") || strings.Contains(view, "write        done") {
		t.Fatalf("denied tool should display denied, not done:\n%s", view)
	}

	// S18: /theme light persists to XDG_CONFIG_HOME/rla/theme.
	typeTUIAndEnter(m, "/theme light")
	if activeThemeName != "light" {
		t.Fatalf("activeThemeName = %q, want light", activeThemeName)
	}
	persisted, err := os.ReadFile(persistedThemePath())
	if err != nil || strings.TrimSpace(string(persisted)) != "light" {
		t.Fatalf("persisted theme = %q err=%v, want light", string(persisted), err)
	}

	// S19 & S20: /help -> Ctrl+B enters NORMAL -> /model finds on-screen help text -> Ctrl+B exits NORMAL.
	typeTUIAndEnter(m, "/help")
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'b', Mod: tea.ModCtrl}))
	if !m.browsing {
		t.Fatal("expected Ctrl+B to enter browsing/NORMAL mode")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "/"}))
	for _, r := range "model" {
		m.Update(tea.KeyPressMsg(tea.Key{Text: string(r)}))
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !strings.Contains(m.searchNotice, "/model") {
		t.Fatalf("expected vim search to find on-screen /model in help, got notice=%q", m.searchNotice)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.browsing {
		t.Fatal("expected Esc in NORMAL mode to exit back to insert mode")
	}
}

type batch4FakeClient struct {
	e2eTUIClient
	connectURL  string
	reconnected *batch4FakeClient
}

func (c *batch4FakeClient) Connect(_ context.Context, rawURL, _ string) (Client, error) {
	c.connectURL = rawURL
	if c.reconnected != nil {
		return c.reconnected, nil
	}
	return c, nil
}

func (c *batch4FakeClient) Disconnect(context.Context) error { return nil }

func (c *batch4FakeClient) ReasoningOptions(context.Context, string) ([]string, error) {
	return nil, nil
}

func (c *batch4FakeClient) ProviderTemplates(context.Context) ([]ProviderTemplate, error) {
	return []ProviderTemplate{
		{ID: "anthropic", Name: "Anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", Connected: true},
		{ID: "openai", Name: "OpenAI", Protocol: "openai", BaseURL: "https://api.openai.com/v1"},
	}, nil
}

func (c *batch4FakeClient) ProviderConnect(context.Context, ProviderConfig) ([]string, error) {
	return nil, nil
}

func (c *batch4FakeClient) GetSystemContext(context.Context) (string, error) {
	return "sys", nil
}

func (c *batch4FakeClient) SetSystemContext(context.Context, string) error { return nil }

func TestTUIBatch4UXAndPapercutsE2E(t *testing.T) {
	c := &batch4FakeClient{e2eTUIClient: e2eTUIClient{fakeClient: fakeClient{ch: make(chan session.Event, 4)}}}
	close(c.ch)
	m := New(Options{Client: c, SessionID: "s1", Model: ""})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	// S1: First-launch guidance explains /connect, YOLO, and next step.
	firstView := stripANSI(m.View().Content)
	if !strings.Contains(firstView, "/connect") || !strings.Contains(firstView, "YOLO") {
		t.Fatalf("first-launch view missing /connect or YOLO hint:\n%s", firstView)
	}

	// S1 + /connect papercuts: starts at top (index 0), shows connected state, hides fields on no-match, Esc closes.
	cmd := m.openProviderDialog("")
	if cmd != nil {
		if b, ok := cmd().(tea.BatchMsg); ok {
			for _, sub := range b {
				if sub != nil {
					m.Update(sub())
				}
			}
		}
	}
	if m.providerDialog.templateSelected != 0 {
		t.Fatalf("templateSelected = %d, want 0 (top)", m.providerDialog.templateSelected)
	}
	pView := stripANSI(m.View().Content)
	if !strings.Contains(pView, "✓ connected") {
		t.Fatalf("/connect missing connected indicator:\n%s", pView)
	}
	for _, r := range "zzzznomatch" {
		m.Update(tea.KeyPressMsg(tea.Key{Text: string(r)}))
	}
	noMatchView := stripANSI(m.View().Content)
	if strings.Contains(noMatchView, "Base URL") {
		t.Fatalf("no-match filter should hide provider fields:\n%s", noMatchView)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.providerDialog.open {
		t.Fatal("expected Esc in /connect with filter to close dialog")
	}

	// S3: /backend empty URL uses ws://127.0.0.1:8788, reconnect closes dialog so typing goes to composer.
	m.openConnectDialog("", "")
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})) // URL -> Token
	_, connectCmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if connectCmd != nil {
		m.Update(connectCmd())
	}
	if c.connectURL != defaultConnectURL {
		t.Fatalf("empty /backend URL = %q, want %q", c.connectURL, defaultConnectURL)
	}
	if m.connectDialog.open {
		t.Fatal("connectDialog should close after reconnect")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "h"}))
	if m.input != "h" {
		t.Fatalf("prompt after reconnect landed elsewhere, input = %q", m.input)
	}
	m.input = ""

	// S12: /reasoning unsupported model -> footer esc close, Enter explains, /settings not "default".
	m.model = "local/plain"
	if rCmd := m.openReasoningDialog(); rCmd != nil {
		m.Update(rCmd())
	}
	rView := stripANSI(m.View().Content)
	if strings.Contains(rView, "choose") || !strings.Contains(rView, "esc close") {
		t.Fatalf("unsupported reasoning footer should be esc close:\n%s", rView)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if m.reasoningDialog.err == "" {
		t.Fatal("expected Enter on unsupported reasoning to explain")
	}
	m.reasoningDialog.close()

	if sCmd := m.openSettingsDialog(); sCmd != nil {
		m.Update(sCmd())
	}
	sView := stripANSI(m.View().Content)
	if !strings.Contains(sView, "not supported by model") {
		t.Fatalf("/settings should not show default as usable for unsupported model:\n%s", sView)
	}
	// Working directory Enter explains read-only, System context Esc returns to settings.
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if m.jumptoDialog.err == "" {
		t.Fatal("expected Enter on Working directory to show explanation")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})) // clear error
	m.jumptoDialog.selected = 4                          // system-context
	_, scCmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if scCmd != nil {
		m.Update(scCmd())
	}
	if m.systemContextEditor == nil || m.systemContextEditor.title != "Edit system context" {
		t.Fatalf("systemContextEditor title = %v, want Edit system context", m.systemContextEditor)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if !m.jumptoDialog.open || !m.jumptoDialog.settings {
		t.Fatal("Esc from systemContextEditor should return to /settings")
	}
	m.jumptoDialog.close()

	// @ at word boundary opens picker and Esc removes @; mid-word @ does not.
	m.input = "user"
	m.inputCursor = 4
	m.Update(tea.KeyPressMsg(tea.Key{Text: "@"}))
	if m.jumptoDialog.open {
		t.Fatal("mid-word @ should not open skill picker")
	}
	m.input = ""
	m.inputCursor = 0
	m.Update(tea.KeyPressMsg(tea.Key{Text: "@"}))
	if !m.jumptoDialog.open || !m.jumptoDialog.skillpick {
		t.Fatal("leading @ should open skill picker")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.input != "" {
		t.Fatalf("Esc from skill picker left @ in input: %q", m.input)
	}

	// /image adds trailing space, displays filename/size, and Backspace removes whole marker.
	m.attachImage(session.Image{Name: "pic.png", MediaType: "image/png", Data: make([]byte, 2048)})
	if m.input != "[Image #1] " {
		t.Fatalf("attachImage input = %q, want %q", m.input, "[Image #1] ")
	}
	imgView := stripANSI(m.View().Content)
	if !strings.Contains(imgView, "pic.png") || !strings.Contains(imgView, "2.0 KB") {
		t.Fatalf("image attachment view missing filename/size:\n%s", imgView)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	if m.input != "" || len(m.images) != 0 {
		t.Fatalf("Backspace should delete whole image marker; input=%q images=%d", m.input, len(m.images))
	}

	// humanError strips json-rpc error code prefix.
	if got := humanError(fmt.Errorf("json-rpc error -32602: duplicate skill")); got != "duplicate skill" {
		t.Fatalf("humanError = %q, want %q", got, "duplicate skill")
	}
}

func TestBatch5AuditPapercutsE2E(t *testing.T) {
	// 1. Help text explains Cache XX% and avoids duplicate /skills row.
	help := helpText()
	if !strings.Contains(help, "Cache XX%") || !strings.Contains(help, "prompt-cache hit rate") {
		t.Fatalf("helpText missing Cache explanation:\n%s", help)
	}
	if strings.Contains(help, "  /skills ") {
		t.Fatalf("helpText should not list duplicate /skills command:\n%s", help)
	}

	// 2. Resume dialog avoids UUID substring & CWD false positives in [cwd] mode.
	rd := newResumeDialog()
	rd.open = true
	rd.cwdOnly = true
	rd.currentCWD = "/home/user/proj"
	rd.items = []SessionItem{
		{ID: "abcdef-1234", CWD: "/home/user/proj", Title: "fix login bug"},
		{ID: "999999-5678", CWD: "/home/user/proj", Title: "add tests"},
	}
	rd.query.SetValue("proj")
	if got := rd.matches(); len(got) != 0 {
		t.Fatalf("cwd-only resume search should not match CWD string: %+v", got)
	}
	rd.query.SetValue("e")
	if got := rd.matches(); len(got) != 1 || got[0].ID != "999999-5678" {
		t.Fatalf("resume search should not match UUID substring 'e': %+v", got)
	}

	// 3. Scrolled viewport shows new output indicator and resets on prompt submit.
	c := &batch4FakeClient{e2eTUIClient: e2eTUIClient{fakeClient: fakeClient{ch: make(chan session.Event, 8)}}}
	close(c.ch)
	m := New(Options{Client: c, SessionID: "s1", Model: "m/1"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m.scrolled = true
	m.Update(eventsMsg{epoch: m.epoch, events: []session.Event{{Seq: 1, Type: "delta", TurnID: "t1", Text: "hello"}}})
	if !m.hasUnreadOutput {
		t.Fatal("expected hasUnreadOutput when scrolled and delta arrives")
	}
	if view := stripANSI(m.View().Content); !strings.Contains(view, "new output (G to bottom)") {
		t.Fatalf("expected new output indicator in status bar, got:\n%s", view)
	}
	typeTUIAndEnter(m, "next prompt")
	if m.scrolled || m.hasUnreadOutput {
		t.Fatalf("expected prompt submit to jump to bottom; scrolled=%v unread=%v", m.scrolled, m.hasUnreadOutput)
	}

	// 4. /disconnect sets ExitMessage with reattach hint.
	typeTUIAndEnter(m, "/disconnect")
	if !strings.Contains(m.ExitMessage(), "rla --resume s1") {
		t.Fatalf("expected reattach hint in ExitMessage, got %q", m.ExitMessage())
	}

	// 5. openSystemContextEditor records error when backend lacks SystemContextControls.
	m2 := New(Options{Client: &fakeClient{}, SessionID: "s2"})
	m2.openSystemContextEditor()
	if m2.err == nil || !strings.Contains(m2.err.Error(), "system context") {
		t.Fatalf("expected error from openSystemContextEditor on unsupported client, got %v", m2.err)
	}
}
