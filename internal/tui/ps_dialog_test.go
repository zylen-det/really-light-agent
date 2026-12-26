package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

type psFakeClient struct {
	fakeClient
	bgs    []session.Background
	logs   map[string]string
	killed string
}

func (f *psFakeClient) Backgrounds(context.Context, string) ([]session.Background, error) {
	return append([]session.Background(nil), f.bgs...), nil
}

func (f *psFakeClient) KillBackground(_ context.Context, _, bgID string) error {
	f.killed = bgID
	for i := range f.bgs {
		if f.bgs[i].ID == bgID {
			f.bgs[i].Running = false
			f.bgs[i].ExitCode = 137
		}
	}
	return nil
}

func (f *psFakeClient) BackgroundLog(_ context.Context, _, bgID string, _ int) (string, error) {
	return f.logs[bgID], nil
}

func TestBackgroundIndicatorAboveComposerAndPSDialog(t *testing.T) {
	fc := &psFakeClient{
		fakeClient: fakeClient{ch: make(chan session.Event, 4)},
		bgs: []session.Background{{
			ID:        "bg1",
			Command:   strings.Repeat("echo very-long-command-name ", 4),
			StartedAt: time.Now().Add(-15 * time.Second),
			Running:   true,
		}},
		logs: map[string]string{
			"bg1": "first line\n" + strings.Repeat("streaming output payload ", 4),
		},
	}
	m := New(Options{Client: fc, SessionID: "s1"})
	m.width = 80
	m.height = 24
	m.backgrounds = append([]session.Background(nil), fc.bgs...)
	m.backgroundTail = map[string]string{"bg1": lastNonEmptyLine(fc.logs["bg1"])}

	view := m.View().Content
	// Indicator should appear above the composer rule/prompt with [cmd] [output] [time]
	lines := strings.Split(view, "\n")
	indIdx, ruleIdx := -1, -1
	for i, line := range lines {
		if strings.Contains(line, "[echo very-long-command") && strings.Contains(line, "[streaming output") {
			indIdx = i
		}
		if strings.Contains(line, "────") && ruleIdx == -1 {
			ruleIdx = i
		}
	}
	if indIdx < 0 || ruleIdx < 0 || indIdx >= ruleIdx {
		t.Fatalf("expected background indicator above composer rule (indIdx=%d ruleIdx=%d)\n%s", indIdx, ruleIdx, view)
	}

	// Open /ps dialog
	cmd := m.runSlashCommand("/ps")
	if cmd == nil {
		t.Fatal("/ps returned nil cmd")
	}
	msg := cmd()
	updated, _ := m.Update(msg)
	m = updated.(*Model)
	if !m.psDialog.open || len(m.psDialog.items) != 1 {
		t.Fatalf("psDialog not populated: %+v", m.psDialog)
	}
	if !strings.Contains(m.View().Content, "Background Commands (/ps)") {
		t.Fatalf("psDialog not rendered:\n%s", m.View().Content)
	}

	// View log via Enter
	updated, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(*Model)
	if cmd == nil {
		t.Fatal("Enter in psDialog returned nil cmd")
	}
	updated, _ = m.Update(cmd())
	m = updated.(*Model)
	if !m.psDialog.viewingLog || !strings.Contains(m.View().Content, "streaming output payload") {
		t.Fatalf("expected log view, got:\n%s", m.View().Content)
	}

	// Esc back to list, then 'x' to kill
	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(*Model)
	updated, cmd = m.Update(tea.KeyPressMsg{Text: "x"})
	m = updated.(*Model)
	if cmd == nil {
		t.Fatal("kill in psDialog returned nil cmd")
	}
	updated, cmd = m.Update(cmd())
	m = updated.(*Model)
	if fc.killed != "bg1" {
		t.Fatalf("killed=%q, want bg1", fc.killed)
	}
	if cmd != nil {
		updated, _ = m.Update(cmd())
		m = updated.(*Model)
	}
	if m.hasRunningBackground() {
		t.Fatal("expected background command to be stopped after kill")
	}
}
