package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"github.com/mattn/go-runewidth"
	"really-light-agent/internal/session"
	"strings"
	"testing"
	"time"
)

type fakeClient struct {
	ch              chan session.Event
	subs            int
	permission      bool
	permissionAllow bool
	prompts         []string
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
func (f *fakeClient) Permission(_ context.Context, _ string, _ string, allow bool) error {
	f.permission = true
	f.permissionAllow = allow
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
	if m.permissionMode != "yolo" {
		t.Fatalf("fresh permissionMode=%q, want yolo", m.permissionMode)
	}
	if !strings.Contains(m.View().Content, "YOLO") {
		t.Fatalf("fresh status bar missing YOLO: %q", m.View().Content)
	}
	m.openPermissionDialog()
	if m.permissionDialog.selected != 1 {
		t.Fatalf("fresh permission dialog selected=%d, want 1 (yolo)", m.permissionDialog.selected)
	}
	m.permissionDialog.close()

	d, _ := json.Marshal(map[string]string{"id": "p1", "description": "write file"})
	m.Update(eventsMsg{events: []session.Event{{Seq: 1, Type: "permission", Data: d}}})
	promptView := strings.Join(m.transcriptWithPermission(), "\n")
	if !strings.Contains(promptView, "ctrl+n") || !strings.Contains(promptView, "deny") {
		t.Fatalf("missing deny hint in permission prompt: %q", promptView)
	}
	if !strings.Contains(promptView, "ctrl+y approve") {
		t.Fatalf("missing approve hint in permission prompt: %q", promptView)
	}
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Text: "y"}))
	if cmd != nil || m.input != "y" || f.permission {
		t.Fatal("typing triggered permission")
	}
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: 'n', Mod: tea.ModCtrl}))
	if cmd == nil {
		t.Fatal("ctrl+n did not return permission command")
	}
	_ = cmd()
	if !f.permission || f.permissionAllow {
		t.Fatalf("ctrl+n resolved permission=%v allow=%v, want permission=true allow=false", f.permission, f.permissionAllow)
	}
	m.permissionBusy = false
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

type ecoFake struct {
	fakeClient
	lastKind   string
	lastAction string
	items      []EcosystemItem
}

func (e *ecoFake) Ecosystem(_ context.Context, _, kind, action, name, _, _ string, enabled, _ bool) ([]EcosystemItem, error) {
	e.lastKind = kind
	e.lastAction = action
	if action == "toggle" {
		for i := range e.items {
			if e.items[i].Name == name {
				e.items[i].Enabled = enabled
			}
		}
	}
	return e.items, nil
}

func TestExtensionSlashCommand(t *testing.T) {
	f := &ecoFake{
		fakeClient: fakeClient{ch: make(chan session.Event, 1)},
		items:      []EcosystemItem{{Name: "rtk", Description: "PreToolUse (sh): rewrite shell commands via rtk", Enabled: true, Health: "enabled"}},
	}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/extension"
	cmd := m.commandInput()
	if cmd == nil {
		t.Fatal("/extension command returned nil")
	}
	m.Update(cmd())
	if f.lastKind != "extension" || f.lastAction != "list" {
		t.Fatalf("expected extension list, got kind=%q action=%q", f.lastKind, f.lastAction)
	}
	if !m.jumptoDialog.open || m.jumptoDialog.ecosystem != "extension" || len(m.jumptoDialog.items) != 1 || m.jumptoDialog.items[0].id != "rtk" {
		t.Fatalf("unexpected extension dialog state: open=%v eco=%q items=%+v", m.jumptoDialog.open, m.jumptoDialog.ecosystem, m.jumptoDialog.items)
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
	if !strings.Contains(m.View().Content, "Commands") {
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
	if strings.Contains(lines[0], "first prompt") {
		t.Fatalf("expected session title removed from top row, got %q", lines[0])
	}
	bottom := lines[len(lines)-1]
	if !strings.HasSuffix(bottom, "first prompt") {
		t.Fatalf("bottom status = %q", bottom)
	}
	if strings.Contains(view, "TPS") || !strings.Contains(view, "ctx —/—") || strings.Contains(view, "ctrl+k") || strings.Contains(view, "ctrl+e") || strings.Contains(view, "TTFT") {
		t.Fatalf("status = %q", view)
	}
	m.Update(sessionMsg{snapshot: session.Snapshot{ID: "new", Title: "another session", CWD: "/work/project"}, epoch: m.epoch})
	resumedLines := strings.Split(stripANSI(m.View().Content), "\n")
	if got := resumedLines[len(resumedLines)-1]; !strings.HasSuffix(got, "another session - /work/project") {
		t.Fatalf("resumed bottom status = %q", got)
	}
	// Narrow width wraps session label onto its own right-aligned line.
	m.width = 60
	m.model = "claude-sonnet-4"
	wrappedLines := strings.Split(stripANSI(m.View().Content), "\n")
	if len(wrappedLines) < 2 {
		t.Fatalf("expected wrapped status lines")
	}
	if !strings.Contains(wrappedLines[len(wrappedLines)-2], "claude-sonnet-4") {
		t.Fatalf("expected status on second-to-last line, got %q", wrappedLines[len(wrappedLines)-2])
	}
	if got := wrappedLines[len(wrappedLines)-1]; !strings.HasSuffix(got, "another session - /work/project") || runewidth.StringWidth(got) != m.width {
		t.Fatalf("expected wrapped right-aligned session label of width %d, got %q", m.width, got)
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
	if got := formatContext(m.metrics); got != "ctx —/4.1k" {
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

func TestLongEditorAndPasteLifecycle(t *testing.T) {
	client := &fakeClient{}
	m := New(Options{Client: client, SessionID: "s"})
	m.input = "前文\nend"
	m.inputCursor = 2
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'e', Mod: tea.ModCtrl}))
	if m.longEditor == nil || m.longEditor.cursorPos() != 2 {
		t.Fatal("editor did not preserve cursor")
	}
	text := strings.Repeat("多行文字\n", 1000)
	m.Update(tea.PasteMsg{Content: text})
	m.Update(tea.KeyPressMsg(tea.Key{Code: 's', Mod: tea.ModCtrl}))
	if m.longEditor != nil || m.input != "前文"+text+"\nend" || m.inputCursor != 2+len([]rune(text)) {
		t.Fatal("editor did not preserve pasted text or cursor")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: 'e', Mod: tea.ModCtrl}))
	m.Update(tea.PasteMsg{Content: "discard"})
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.longEditor != nil || m.input != "前文"+text+"\nend" {
		t.Fatal("cancel changed draft")
	}
	m.input, m.inputCursor = "", 0
	pasted := strings.Repeat("字\n", 600)
	m.Update(tea.PasteMsg{Content: pasted})
	if !strings.Contains(m.input, "[Pasted 1200 chars #1]") {
		t.Fatalf("missing marker: %q", m.input)
	}
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	cmd()
	if len(client.prompts) != 1 || client.prompts[0] != strings.TrimSpace(pasted) {
		t.Fatal("prompt did not contain original text")
	}
	m.input = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight"
	m.inputCursor = 0
	if v := m.View(); !strings.Contains(v.Content, "one") || strings.Contains(v.Content, "eight") {
		t.Fatal("top of draft not visible")
	}
	m.inputCursor = len([]rune(m.input))
	if v := m.View(); !strings.Contains(v.Content, "eight") || strings.Contains(v.Content, "one") {
		t.Fatal("bottom of draft not visible")
	}
}

func TestTurbineAndDialogWidths(t *testing.T) {
	for _, frame := range turbineFrames {
		if runewidth.StringWidth(frame) != 3 {
			t.Fatalf("frame %q is not three cells wide", frame)
		}
	}
	m := New(Options{})
	m.Update(eventsMsg{events: []session.Event{{Type: "message", Role: "user", Text: "hello"}}, epoch: m.epoch})
	if !m.active || !m.toolTimer || !strings.Contains(m.View().Content, turbineFrames[0]) {
		t.Fatal("active turn did not start animation")
	}
	rev := m.transcriptRevision
	_, cmd := m.Update(toolTickMsg{epoch: m.epoch})
	if cmd == nil || m.animationFrame != 1 || m.transcriptRevision != rev {
		t.Fatal("animation tick failed or invalidated transcript cache")
	}
	m.Update(eventsMsg{events: []session.Event{{Type: "turn_end"}}, epoch: m.epoch})
	if _, cmd = m.Update(toolTickMsg{epoch: m.epoch}); cmd != nil || m.toolTimer {
		t.Fatal("animation did not stop after turn end")
	}
	for _, width := range []int{20, 80, 150} {
		model, resume, reasoning, provider, connect := newModelDialog(), newResumeDialog(), reasoningDialog{open: true}, newProviderDialog(), newConnectDialog()
		model.open, resume.open, provider.open, connect.open = true, true, true, true
		for name, lines := range map[string][]string{
			"model": model.lines(width), "session": resume.lines(width, 24),
			"reasoning": reasoning.lines(width), "provider": provider.lines(width, 24), "backend": connect.lines(width),
		} {
			for _, line := range lines {
				if got := runewidth.StringWidth(stripANSI(line)); got != width {
					t.Errorf("%s width %d: got %d in %q", name, width, got, stripANSI(line))
				}
			}
		}
	}
}

func TestThemeSystemAndLinedComposer(t *testing.T) {
	t.Cleanup(func() { _ = applyTheme("default") })
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	customDir := themeDir()
	if err := os.MkdirAll(customDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "ocean.json"), []byte(`{"accent":"#00afff"}`), 0644); err != nil {
		t.Fatal(err)
	}

	m := New(Options{})
	m.width, m.height = 60, 20
	for _, name := range []string{"terminal", "light", "ocean", "default"} {
		m.input = "/theme " + name
		cmd := m.commandInput()
		if cmd == nil || activeThemeName != name {
			t.Fatalf("theme %q not applied (active=%q)", name, activeThemeName)
		}
	}
	view := stripANSI(m.View().Content)
	rule := strings.Repeat("─", 60)
	if strings.Count(view, rule) < 2 {
		t.Fatalf("expected top and bottom composer rules in:\n%s", view)
	}
}

func TestThemeSubcommands(t *testing.T) {
	t.Cleanup(func() { _ = applyTheme("default") })
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	src := filepath.Join(t.TempDir(), "solarized.json")
	if err := os.WriteFile(src, []byte(`{"accent":"#268bd2"}`), 0644); err != nil {
		t.Fatal(err)
	}

	m := New(Options{})
	m.width, m.height = 80, 24

	// Palette shows [list] [install] for /theme and expands on space.
	m.openPalette()
	m.palette.query = "theme"
	m.paletteClamp()
	if got := strings.Join(m.paletteLines(), "\n"); !strings.Contains(got, "/theme [list] [install]") {
		t.Fatalf("palette missing theme subcommands:\n%s", got)
	}
	_, _ = m.paletteKey(tea.Key{Text: " "})
	if m.palette.parent != "theme" || len(m.paletteMatches()) != 2 {
		t.Fatalf("palette did not expand theme subcommands: parent=%q matches=%v", m.palette.parent, m.paletteMatches())
	}
	m.closePalette()

	// `/theme list` opens theme selector and Enter applies the chosen theme.
	m.input = "/theme list"
	_ = m.commandInput()
	if !m.jumptoDialog.open || !m.jumptoDialog.theme {
		t.Fatalf("expected theme list dialog to open")
	}
	for i, item := range m.jumptoDialog.items {
		if item.id == "light" {
			m.jumptoDialog.selected = i
			break
		}
	}
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if activeThemeName != "light" || m.jumptoDialog.open {
		t.Fatalf("expected light theme applied and dialog closed, active=%q open=%v", activeThemeName, m.jumptoDialog.open)
	}

	// `/theme install` opens the install form.
	m.input = "/theme install"
	_ = m.commandInput()
	if !m.ecoForm.open || m.ecoForm.kind != "theme" {
		t.Fatalf("expected theme install form to open, open=%v kind=%q", m.ecoForm.open, m.ecoForm.kind)
	}
	m.ecoForm.close()

	// `/theme install <path> <name>` opens confirm dialog, and confirming installs & applies it.
	m.input = "/theme install " + src + " solar"
	_ = m.commandInput()
	if !m.jumptoDialog.open || m.jumptoDialog.ecosystem != "confirm" {
		t.Fatalf("expected confirm dialog, open=%v eco=%q", m.jumptoDialog.open, m.jumptoDialog.ecosystem)
	}
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if activeThemeName != "solar" {
		t.Fatalf("expected installed theme solar to be active, got %q", activeThemeName)
	}
	if !m.jumptoDialog.open || !m.jumptoDialog.theme {
		t.Fatalf("expected theme list dialog after install, open=%v theme=%v", m.jumptoDialog.open, m.jumptoDialog.theme)
	}
}

type cancelCaptureClient struct {
	fakeClient
	canceled int
}

func (c *cancelCaptureClient) Cancel(context.Context, string) error {
	c.canceled++
	return nil
}

func TestEscCancelsActiveRunAndCtrlCQuits(t *testing.T) {
	fc := &cancelCaptureClient{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: fc, SessionID: "s1"})
	m.active = true

	// Esc while active cancels the run without entering Vim mode.
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if cmd == nil {
		t.Fatal("expected cancel cmd on Esc during active run")
	}
	if m.browsing {
		t.Fatal("Esc during active run must not enter Vim mode")
	}
	_, _ = m.Update(cmd())
	if fc.canceled != 1 {
		t.Fatalf("canceled=%d, want 1", fc.canceled)
	}

	// Ctrl+B toggles Vim mode freely even while active.
	_, _ = m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	if !m.browsing {
		t.Fatal("expected Ctrl+B to enter Vim mode while active")
	}
	_, _ = m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	if m.browsing {
		t.Fatal("expected Ctrl+B to exit Vim mode while active")
	}

	// Esc while active even if already in Vim mode also cancels the run.
	m.interrupting = false
	m.browsing = true
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if cmd == nil {
		t.Fatal("expected cancel cmd on Esc from Vim mode during active run")
	}
	_, _ = m.Update(cmd())
	if fc.canceled != 2 {
		t.Fatalf("canceled=%d, want 2", fc.canceled)
	}

	// Ctrl+C quits the TUI.
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("expected quit cmd on Ctrl+C")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %T", cmd())
	}
}

func TestVimScrollUpFromBottomMovesImmediately(t *testing.T) {
	m := New(Options{})
	m.width = 80
	m.height = 16
	for i := 0; i < 40; i++ {
		m.appendSystemBlock(blockSystem, fmt.Sprintf("b%d", i), fmt.Sprintf("line-%02d", i), "")
	}
	before := stripANSI(m.View().Content)
	m.browsing = true
	_, _ = m.Update(tea.KeyPressMsg{Text: "k"})
	after := stripANSI(m.View().Content)
	if before == after {
		t.Fatalf("expected first scroll up from bottom to move viewport immediately")
	}
}
