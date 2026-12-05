package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

type reasoningFake struct {
	fakeClient
	options []string
	value   string
	err     error
}

func (f *reasoningFake) ReasoningOptions(context.Context, string) ([]string, error) {
	return f.options, nil
}
func (f *reasoningFake) Command(_ context.Context, _ string, method, value string) error {
	if method == "reasoning" {
		f.value = value
	}
	return f.err
}
func TestReasoningPickerSelectionAndCancel(t *testing.T) {
	f := &reasoningFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}, options: []string{"low", "medium", "high"}}
	m := New(Options{Client: f, SessionID: "s", Model: "custom/model"})
	m.input = "/reasoning"
	cmd := m.commandInput()
	if cmd == nil {
		t.Fatal("options command missing")
	}
	m.Update(cmd())
	if !strings.Contains(stripANSI(m.View().Content), "Select reasoning effort") {
		t.Fatal("selector not visible")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("selection not applied")
	}
	m.Update(cmd())
	if f.value != "low" || m.reasoning != "low" || m.reasoningDialog.open {
		t.Fatalf("value=%q state=%q open=%v", f.value, m.reasoning, m.reasoningDialog.open)
	}
	m.input = "/reasoning"
	cmd = m.commandInput()
	m.Update(cmd())
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.reasoningDialog.open || m.reasoning != "low" {
		t.Fatal("cancel changed selection")
	}
}
func TestReasoningPickerHandlesUnsupportedAndFailure(t *testing.T) {
	f := &reasoningFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s", Model: "unknown/model"})
	cmd := m.openReasoningDialog()
	m.Update(cmd())
	if !strings.Contains(stripANSI(m.View().Content), "not supported") || len(m.reasoningDialog.options) != 0 {
		t.Fatal("unsupported model got selectable options")
	}
	m.reasoningDialog.close()
	f.options = []string{"high"}
	f.err = errors.New("backend denied")
	cmd = m.openReasoningDialog()
	m.Update(cmd())
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	_, cmd = m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.Update(cmd())
	if !m.reasoningDialog.open || m.reasoningDialog.err == "" || m.reasoning != "" {
		t.Fatal("failed selection was applied")
	}
}
func TestReasoningPickerIgnoresCanceledResult(t *testing.T) {
	f := &reasoningFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}, options: []string{"high"}}
	m := New(Options{Client: f, SessionID: "s", Model: "x/y"})
	cmd := m.openReasoningDialog()
	m.reasoningDialog.close()
	m.Update(cmd())
	if m.reasoningDialog.open || len(m.reasoningDialog.options) != 0 {
		t.Fatal("late result reopened selector")
	}
}

func TestReasoningPickerMouseSelection(t *testing.T) {
	f := &reasoningFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}, options: []string{"low", "high"}}
	m := New(Options{Client: f, SessionID: "s", Model: "custom/model"})
	cmd := m.openReasoningDialog()
	m.Update(cmd())
	m.View()
	_, cmd = m.Update(tea.MouseClickMsg{X: 3, Y: m.reasoningDialog.row + 2, Button: tea.MouseLeft})
	if cmd == nil {
		t.Fatal("mouse selection did not issue command")
	}
	m.Update(cmd())
	if f.value != "high" || m.reasoning != "high" {
		t.Fatalf("selected %q / %q", f.value, m.reasoning)
	}
}
