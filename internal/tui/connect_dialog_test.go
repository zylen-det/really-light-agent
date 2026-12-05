package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

type connectDialogFake struct {
	fakeClient
	next Client
	err  error
}

func (f *connectDialogFake) Connect(context.Context, string, string) (Client, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.next != nil {
		return f.next, nil
	}
	return f, nil
}

func (f *connectDialogFake) Disconnect(context.Context) error { return nil }

func TestConnectDialogFocusValidationAndSubmit(t *testing.T) {
	d := newConnectDialog()
	if cmd := d.openWith("ws://127.0.0.1:4317", ""); cmd != nil {
		_ = cmd()
	}
	if !d.open || d.focus != connectURLFocus {
		t.Fatalf("dialog state=%+v", d)
	}
	_, consumed, submit, cancel := d.update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !consumed || submit || cancel || d.focus != connectTokenFocus {
		t.Fatalf("enter URL: consumed=%v submit=%v cancel=%v focus=%d", consumed, submit, cancel, d.focus)
	}
	d.token.SetValue("secret")
	if rendered := strings.Join(d.lines(80), "\n"); strings.Contains(rendered, "secret") {
		t.Fatalf("token leaked in dialog: %q", rendered)
	}
	_, consumed, submit, cancel = d.update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab, Mod: tea.ModShift}))
	if !consumed || submit || cancel || d.focus != connectURLFocus {
		t.Fatalf("shift-tab: consumed=%v submit=%v cancel=%v focus=%d", consumed, submit, cancel, d.focus)
	}
	_, consumed, submit, cancel = d.update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if !consumed || submit || cancel || d.focus != connectTokenFocus {
		t.Fatalf("tab: consumed=%v submit=%v cancel=%v focus=%d", consumed, submit, cancel, d.focus)
	}
	_, consumed, submit, cancel = d.update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if !consumed || !submit || cancel || !d.connecting {
		t.Fatalf("submit: consumed=%v submit=%v cancel=%v connecting=%v", consumed, submit, cancel, d.connecting)
	}

	d.openWith("http://127.0.0.1:4317", "")
	d.focus = connectTokenFocus
	_, _, submit, _ = d.update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if submit || d.err == "" {
		t.Fatalf("invalid scheme accepted: submit=%v err=%q", submit, d.err)
	}
	d.update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if d.open {
		t.Fatal("escape did not close dialog")
	}
}

func TestConnectCommandOpensFrontendDialogAndHandlesFailure(t *testing.T) {
	failed := errors.New("dial refused")
	f := &connectDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}, err: failed}
	m := New(Options{Client: f, SessionID: "s"})
	m.input = "/backend"
	if cmd := m.commandInput(); cmd != nil {
		_ = cmd()
	}
	if !m.connectDialog.open {
		t.Fatal("/backend did not open dialog")
	}
	m.connectDialog.url.SetValue("ws://127.0.0.1:4317")
	m.connectDialog.focus = connectTokenFocus
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("dialog submit returned no connection command")
	}
	msg := cmd()
	m.Update(msg)
	if !m.connectDialog.open || m.connectDialog.connecting || m.connectDialog.err != failed.Error() {
		t.Fatalf("failed connect state: open=%v connecting=%v err=%q", m.connectDialog.open, m.connectDialog.connecting, m.connectDialog.err)
	}
	view := m.View().Content
	if !strings.Contains(view, "Connect backend") || !strings.Contains(view, "Token") {
		t.Fatalf("dialog missing from view: %q", view)
	}
}

func TestConnectDialogEscapeInvalidatesInFlightAttempt(t *testing.T) {
	f := &connectDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}}
	m := New(Options{Client: f, SessionID: "s"})
	if cmd := m.openConnectDialog("wss://example.test/socket", ""); cmd != nil {
		_ = cmd()
	}
	m.connectDialog.connecting = true
	m.connectSeq = 4
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.connectDialog.open || m.connectSeq != 5 {
		t.Fatalf("escape did not invalidate attempt: open=%v seq=%d", m.connectDialog.open, m.connectSeq)
	}
}

func TestConnectDialogSuccessReplacesClient(t *testing.T) {
	next := &fakeClient{ch: make(chan session.Event, 1)}
	f := &connectDialogFake{fakeClient: fakeClient{ch: make(chan session.Event, 1)}, next: next}
	m := New(Options{Client: f, SessionID: "s"})
	if cmd := m.openConnectDialog("wss://example.test/socket", "token"); cmd != nil {
		_ = cmd()
	}
	m.connectDialog.focus = connectTokenFocus
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if cmd == nil {
		t.Fatal("dialog submit returned no connection command")
	}
	m.Update(cmd())
	if m.connectDialog.open || m.client != next || m.err != nil {
		t.Fatalf("successful connect state: open=%v client=%T err=%v", m.connectDialog.open, m.client, m.err)
	}
}
