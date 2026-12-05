package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

type modelDialogFake struct {
	fakeClient
	method string
	arg    string
}

type modelCatalogFake struct {
	modelDialogFake
	options []string
}

func (f *modelCatalogFake) ModelOptions(context.Context, string) ([]string, error) {
	return f.options, nil
}

func (f *modelDialogFake) Command(_ context.Context, _ string, method, arg string) error {
	f.method, f.arg = method, arg
	return nil
}

func TestModelCommandOpensListAndAppliesSelection(t *testing.T) {
	f := &modelDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/model"
	if cmd := m.commandInput(); cmd != nil {
		_ = cmd()
	}
	if !m.modelDialog.open {
		t.Fatal("/model did not open list dialog")
	}
	m.modelDialog.items = []string{"openai/gpt-4o-mini", "anthropic/claude-sonnet-4-5"}
	view := m.View().Content
	if !strings.Contains(view, "Select model") || !strings.Contains(view, "openai/gpt-4o-mini") {
		t.Fatalf("model list missing: %q", view)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Text: "claude"}))
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("model selection returned no apply command")
	}
	m.Update(cmd())
	if f.method != "model" || f.arg != "anthropic/claude-sonnet-4-5" {
		t.Fatalf("configure call=%q %q", f.method, f.arg)
	}
	if m.modelDialog.open || m.model != f.arg {
		t.Fatalf("dialog/model state: open=%v model=%q", m.modelDialog.open, m.model)
	}
}

func TestModelCommandEscCancelsAndFiltersFromArgument(t *testing.T) {
	f := &modelDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/model gemini"
	if cmd := m.commandInput(); cmd != nil {
		_ = cmd()
	}
	if !m.modelDialog.open || m.modelDialog.query.Value() != "gemini" {
		t.Fatalf("dialog query=%q open=%v", m.modelDialog.query.Value(), m.modelDialog.open)
	}
	m.modelDialog.items = []string{"google/gemini-2.5-pro"}
	if got := m.modelDialog.matches(); len(got) != 1 || got[0] != "google/gemini-2.5-pro" {
		t.Fatalf("filtered models=%v", got)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.modelDialog.open || f.method != "" {
		t.Fatalf("escape applied model: open=%v method=%q", m.modelDialog.open, f.method)
	}
}

func TestModelDialogHighlightsCurrentAndIgnoresCanceledApply(t *testing.T) {
	f := &modelDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s", Model: "openai/gpt-4o-mini"})
	m.input = "/model"
	_ = m.commandInput()
	m.modelDialog.items = []string{"openai/gpt-4o-mini"}
	m.modelDialog.selectCurrent()
	items := m.modelDialog.matches()
	if len(items) == 0 || items[m.modelDialog.selected] != m.model {
		t.Fatalf("selected=%d items=%v current=%q", m.modelDialog.selected, items, m.model)
	}
	seq := m.modelDialog.seq
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	m.Update(modelApplyMsg{model: "local/fixture", epoch: m.epoch, seq: seq})
	if m.model != "openai/gpt-4o-mini" {
		t.Fatalf("canceled apply changed model to %q", m.model)
	}
}

func TestNormalizeModelOptionsContainsOnlyDiscoveredModels(t *testing.T) {
	got := normalizeModelOptions("current/model", []string{"provider/custom"})
	if len(got) != 1 || got[0] != "provider/custom" {
		t.Fatalf("catalog options polluted: %v", got)
	}
	got = normalizeModelOptions("", nil)
	if len(got) != 0 {
		t.Fatalf("unexpected models=%v", got)
	}
}

func TestModelDialogUsesProviderCatalog(t *testing.T) {
	f := &modelCatalogFake{
		modelDialogFake: modelDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}},
		options:         []string{"custom/alpha", "custom/beta"},
	}
	m := New(Options{Client: f, SessionID: "s", Model: "custom/alpha"})
	if cmd := m.openModelDialog(""); cmd != nil {
		_ = cmd()
	}
	if !m.modelDialog.open || !m.modelDialog.loading {
		t.Fatalf("catalog loading state: open=%v loading=%v", m.modelDialog.open, m.modelDialog.loading)
	}
	m.Update(modelOptionsMsg{items: f.options, epoch: m.epoch, seq: m.modelDialog.seq})
	got := m.modelDialog.matches()
	if len(got) != 2 || got[0] != "custom/alpha" || got[1] != "custom/beta" {
		t.Fatalf("catalog models=%v", got)
	}
	if m.modelDialog.selected != 0 {
		t.Fatalf("current model not selected: selected=%d", m.modelDialog.selected)
	}
}

func TestModelSearchPrioritizesPrefix(t *testing.T) {
	d := newModelDialog()
	d.items = []string{"other/deepseek/model", "deepseek/z", "deepseek/a"}
	d.query.SetValue("deepseek/")
	got := d.matches()
	if len(got) != 3 || got[0] != "deepseek/z" || got[1] != "deepseek/a" || got[2] != "other/deepseek/model" {
		t.Fatalf("ranked models: %v", got)
	}
}

type modelContextFake struct{ modelDialogFake }

func (f *modelContextFake) ModelContextWindow(_ context.Context, model string) (int64, error) {
	if model == "local/a" {
		return 65536, nil
	}
	return 131072, nil
}

func TestModelSelectionLoadsContextAndRejectsStaleResults(t *testing.T) {
	f := &modelContextFake{modelDialogFake: modelDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}}
	m := New(Options{Client: f, SessionID: "s", Model: "old/model", ContextMax: 4096})
	m.metrics.used, m.metrics.usedKnown = 100, true
	m.modelDialog.open = true
	_, first := m.Update(modelApplyMsg{model: "local/a", epoch: m.epoch})
	if first == nil || m.metrics.maxKnown || m.metrics.usedKnown {
		t.Fatal("model change did not clear old context and request new limit")
	}
	firstResult := first()
	m.modelDialog.open = true
	_, second := m.Update(modelApplyMsg{model: "local/b", epoch: m.epoch})
	m.Update(firstResult)
	if m.metrics.maxKnown {
		t.Fatal("stale lookup applied to new model")
	}
	m.Update(second())
	if !m.metrics.maxKnown || m.metrics.max != 131072 {
		t.Fatalf("context limit: %+v", m.metrics)
	}
}
