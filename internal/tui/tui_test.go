package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"encoding/json"
	"fmt"
	"really-light-agent/internal/session"
	"strings"
	"testing"
	"time"
)

type fakeClient struct {
	ch         chan session.Event
	subs       int
	permission bool
	prompts    []string
}

type slashFake struct {
	fakeClient
	last string
}

func (f *slashFake) Slash(_ context.Context, _ string, method, arg string) (string, error) {
	f.last = method + " " + arg
	return "command result", nil
}

func (f *fakeClient) Subscribe(context.Context, string, uint64) (<-chan session.Event, error) {
	f.subs++
	return f.ch, nil
}
func (f *fakeClient) Prompt(_ context.Context, _ string, prompt string) error {
	f.prompts = append(f.prompts, prompt)
	return nil
}
func (f *fakeClient) Cancel(context.Context, string) error { return nil }
func (f *fakeClient) Permission(context.Context, string, string, bool) error {
	f.permission = true
	return nil
}
func (f *fakeClient) Command(context.Context, string, string, string) error { return nil }

func TestShortCompletionAltScreenAndUnicodeInput(t *testing.T) {
	f := &fakeClient{ch: make(chan session.Event, 2)}
	f.ch <- session.Event{Seq: 1, Type: "delta", Text: "你"}
	f.ch <- session.Event{Seq: 2, Type: "delta", Text: "好"}
	m := New(Options{Client: f, SessionID: "s"})
	cmd := m.Init()
	msg := cmd()
	m.Update(msg)
	v := m.View()
	if !v.AltScreen {
		t.Fatal("AltScreen disabled")
	}
	if f.subs != 1 {
		t.Fatalf("subscriptions=%d", f.subs)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "界"}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace}))
	if m.input != "" {
		t.Fatalf("input=%q", m.input)
	}
}

func TestComposerPreservesSpaces(t *testing.T) {
	m := New(Options{})
	for _, text := range []string{"a", " ", " ", "b", " "} {
		m.Update(tea.KeyPressMsg(tea.Key{Text: text}))
	}
	if got := composerLines(m.input, 80)[0]; got != "  >>> a  b " {
		t.Fatalf("composer line = %q", got)
	}
	if x, _ := composerCursor(m.input, 80); x != 11 {
		t.Fatalf("cursor x = %d", x)
	}
}

func TestPermissionRequiresControlKey(t *testing.T) {
	f := &fakeClient{ch: make(chan session.Event, 1)}
	m := New(Options{Client: f, SessionID: "s"})
	d, _ := json.Marshal(map[string]string{"id": "p1", "description": "write file"})
	m.Update(eventsMsg{events: []session.Event{{Seq: 1, Type: "permission", Data: d}}})
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Text: "y"}))
	if cmd != nil || m.input != "y" || f.permission {
		t.Fatal("typing triggered permission")
	}
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: 'y', Mod: tea.ModCtrl}))
	if cmd != nil {
		_ = cmd()
	}
	if !f.permission {
		t.Fatal("permission was not resolved")
	}
}

func TestFPSDefaultsAndClamp(t *testing.T) {
	if got := New(Options{}).frame; got != 50*time.Millisecond {
		t.Fatalf("default frame=%v", got)
	}
	if got := New(Options{FPS: 10}).frame; got != 100*time.Millisecond {
		t.Fatalf("configured frame=%v", got)
	}
	if got := New(Options{FPS: 1000}).frame; got != time.Second/120 {
		t.Fatalf("clamped frame=%v", got)
	}
}

func TestUsageCarriesContextMaximumFromBackend(t *testing.T) {
	u := decodeUsage([]byte(`{"tps":12.5,"ttft_ms":42,"context_used":120,"context_max":4096}`), 0)
	if u.tps != 12.5 || u.ttft != 42 || u.used != 120 || u.max != 4096 {
		t.Fatalf("usage=%+v", u)
	}
	if got := decodeUsage([]byte(`{"context_used":120,"context_max":4096}`), 2048).max; got != 2048 {
		t.Fatalf("explicit context max was overwritten: %d", got)
	}
}

func TestSlashCommandRoutesBackendCommands(t *testing.T) {
	f := &slashFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/mcp list"
	cmd := m.commandInput()
	if cmd == nil {
		t.Fatal("slash command was not recognized")
	}
	m.Update(cmd())
	if f.last != "mcp list" {
		t.Fatalf("slash call=%q", f.last)
	}
	if len(m.events) == 0 || m.events[len(m.events)-1].Text != "command result" {
		t.Fatalf("events=%+v", m.events)
	}
}

func TestLongUnicodeHistoryResizeAndJump(t *testing.T) {
	f := &fakeClient{ch: make(chan session.Event, 1)}
	m := New(Options{Client: f, SessionID: "s"})
	m.Update(tea.WindowSizeMsg{Width: 0, Height: 0})
	for i := 0; i < 1200; i++ {
		m.events = append(m.events, session.Event{Seq: uint64(i + 1), Type: "message", Text: "東京 café — long history line"})
	}
	m.scroll(-100000)
	v := m.View()
	if v.Content == "" {
		t.Fatal("empty view")
	}
	m.scroll(100000)
	if m.viewOffset > len(m.events) {
		t.Fatal("offset out of bounds")
	}
}

func TestCtrlKOpensCommandPalette(t *testing.T) {
	f := &slashFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'k', Mod: tea.ModCtrl}))
	if !m.palette.open || m.input != "" {
		t.Fatalf("ctrl+k did not open palette: open=%v input=%q", m.palette.open, m.input)
	}
	if !strings.Contains(m.View().Content, "commands") {
		t.Fatalf("palette hint missing from view: %q", m.View().Content)
	}
}

func TestShiftEnterMultilinePromptAndPromptHistory(t *testing.T) {
	f := &fakeClient{ch: make(chan session.Event, 1)}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "line one"
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter, Mod: tea.ModShift}))
	m.Update(tea.KeyPressMsg(tea.Key{Text: "line two"}))
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("enter returned no prompt command")
	}
	_ = cmd()
	if len(f.prompts) != 1 || f.prompts[0] != "line one\nline two" {
		t.Fatalf("prompts=%q", f.prompts)
	}
	m.addPromptHistory("older")
	m.input = ""
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyUp}))
	if m.input != "older" {
		t.Fatalf("history up=%q", m.input)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	if m.input != "" {
		t.Fatalf("history down=%q", m.input)
	}
}

func TestPromptFailureRestoresDraftAndEditing(t *testing.T) {
	m := New(Options{Client: &fakeClient{ch: make(chan session.Event, 1)}, SessionID: "s"})
	for _, text := range []string{"a", "b", "c"} {
		m.Update(tea.KeyPressMsg(tea.Key{Text: text}))
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyLeft}))
	m.Update(tea.KeyPressMsg(tea.Key{Text: "X"}))
	if m.input != "abXc" {
		t.Fatalf("input %q", m.input)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.Update(promptResultMsg{err: fmt.Errorf("failed"), prompt: "abXc", epoch: m.epoch})
	if m.input != "abXc" {
		t.Fatalf("draft %q", m.input)
	}
}

func TestScrollCanRemainAtFirstLine(t *testing.T) {
	m := New(Options{})
	for i := 0; i < 40; i++ {
		m.applyEvent(session.Event{Seq: uint64(i + 1), Type: "message", Role: "user", Text: fmt.Sprintf("line %d", i)})
	}
	m.scroll(-1000)
	if !m.scrolled || m.viewOffset != 0 {
		t.Fatalf("scroll=%v offset=%d", m.scrolled, m.viewOffset)
	}
	v := m.View()
	if !strings.Contains(v.Content, "line 0") {
		t.Fatal("first line not visible")
	}
}

func TestSmallConnectDialogShowsFocusedField(t *testing.T) {
	m := New(Options{})
	m.width, m.height = 32, 4
	m.connectDialog.openWith("ws://localhost", "secret")
	if v := m.View(); !strings.Contains(v.Content, "URL") {
		t.Fatalf("URL field hidden: %q", v.Content)
	}
	m.connectDialog.setFocus(connectTokenFocus)
	if v := m.View(); !strings.Contains(v.Content, "Token") {
		t.Fatalf("token field hidden: %q", v.Content)
	}
}

func TestSessionTitleAndCompactStatus(t *testing.T) {
	m := New(Options{SessionID: "old"})
	m.applyEvent(session.Event{Type: "message", Role: "user", Text: "first prompt"})
	m.applyEvent(session.Event{Type: "message", Role: "user", Text: "second prompt"})
	view := stripANSI(m.View().Content)
	lines := strings.Split(view, "\n")
	if lines[0] != "first prompt" {
		t.Fatalf("header = %q", lines[0])
	}
	if strings.Contains(view, "TPS") || !strings.Contains(view, "Context —/—") || !strings.Contains(view, "ctrl+k") || strings.Contains(view, "TTFT") {
		t.Fatalf("status = %q", view)
	}
	m.Update(sessionMsg{snapshot: session.Snapshot{ID: "new", Title: "another session", CWD: "/work/project"}, epoch: m.epoch})
	if got := stripANSI(strings.Split(m.View().Content, "\n")[0]); got != "another session - /work/project" {
		t.Fatalf("resumed header = %q", got)
	}
}

func TestSessionInfoIgnoresPreviousSession(t *testing.T) {
	m := New(Options{SessionID: "current", ContextMax: 4096})
	m.Update(sessionInfoMsg{snapshot: session.Snapshot{ID: "other", CWD: "/wrong"}, epoch: m.epoch})
	if m.sessionCWD != "" {
		t.Fatal("used another session's path")
	}
	m.Update(sessionInfoMsg{snapshot: session.Snapshot{ID: "current", CWD: "/correct"}, epoch: m.epoch})
	if m.sessionCWD != "/correct" {
		t.Fatalf("cwd = %q", m.sessionCWD)
	}
	if got := formatContext(m.metrics); got != "Context —/4.1k" {
		t.Fatalf("context = %q", got)
	}
}

func TestComposerShowsSessionModelAndReasoning(t *testing.T) {
	m := New(Options{SessionID: "s", Model: "old/model"})
	m.Update(sessionInfoMsg{snapshot: session.Snapshot{ID: "s", Model: "openai/gpt-4.1", Reasoning: "high"}, epoch: m.epoch})
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "openai/gpt-4.1 high") {
		t.Fatalf("composer metadata missing: %q", view)
	}
	m.Update(reasoningMsg{value: "low", epoch: m.epoch})
	if view = stripANSI(m.View().Content); !strings.Contains(view, "openai/gpt-4.1 low") {
		t.Fatalf("reasoning not updated: %q", view)
	}
	m.Update(sessionMsg{snapshot: session.Snapshot{ID: "other", Model: "anthropic/claude", Reasoning: "medium"}, epoch: m.epoch})
	if view = stripANSI(m.View().Content); !strings.Contains(view, "anthropic/claude medium") {
		t.Fatalf("session metadata not updated: %q", view)
	}
}

func TestComposerNewlineHasNoBorder(t *testing.T) {
	m := New(Options{})
	m.Update(tea.KeyPressMsg(tea.Key{Text: "first"}))
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter, Mod: tea.ModShift}))
	m.Update(tea.KeyPressMsg(tea.Key{Text: "second"}))
	lines := composerLines(m.input, 80)
	if len(lines) != 2 || lines[0] != "  >>> first" || lines[1] != "      second" {
		t.Fatalf("lines = %#v", lines)
	}
	if x, row := composerCursor(m.input, 80); x != 12 || row != 1 {
		t.Fatalf("cursor = %d,%d", x, row)
	}
}

func TestComposerMetadataAndContentSpacing(t *testing.T) {
	m := New(Options{Model: "openai/gpt"})
	m.input = "hello"
	v := m.View()
	lines := strings.Split(stripANSI(v.Content), "\n")
	content := -1
	for i, line := range lines {
		if strings.Contains(line, ">>> hello") {
			content = i
		}
	}
	if content < 0 || !strings.HasPrefix(lines[len(lines)-1], "openai/gpt") {
		t.Fatalf("unexpected layout: %q", lines)
	}
	if v.Cursor == nil || v.Cursor.Y != content {
		t.Fatal("cursor does not align with content")
	}
	m.browsing = true
	status := strings.Split(stripANSI(m.View().Content), "\n")
	if !strings.HasPrefix(status[len(status)-1], "NORMAL") || strings.Contains(status[len(status)-1], "openai/gpt") {
		t.Fatalf("browse status: %q", status[len(status)-1])
	}
}

func TestComposerCtrlArrowWordNavigation(t *testing.T) {
	m := New(Options{})
	m.input = "hello world again"
	m.inputCursor = -1
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyLeft, Mod: tea.ModCtrl}))
	if m.cursorPos() != 12 {
		t.Fatalf("ctrl-left: %d", m.cursorPos())
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyRight, Mod: tea.ModCtrl}))
	if m.cursorPos() != len([]rune(m.input)) {
		t.Fatalf("ctrl-right: %d", m.cursorPos())
	}
}
