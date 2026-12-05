package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"really-light-agent/internal/session"
)

func TestMessageMetricsLiveAndRestored(t *testing.T) {
	for _, restored := range []bool{false, true} {
		m := New(Options{})
		for i, turn := range []string{"one", "two"} {
			if !restored {
				m.applyEvent(session.Event{Type: "delta", TurnID: turn, Text: "reply"})
			}
			data := []byte(`{"tps":10,"ttft_ms":100}`)
			if i == 1 {
				data = []byte(`{"tps":20,"ttft_ms":200}`)
			}
			m.applyEvent(session.Event{Type: "usage", TurnID: turn, Data: data})
			m.applyEvent(session.Event{Type: "message", Role: "assistant", TurnID: turn, Text: "reply"})
			m.applyEvent(session.Event{Type: "turn_end", TurnID: turn})
		}
		rows := strings.Join(m.transcriptRows(80), "\n")
		if !strings.Contains(rows, "TPS 10.0 · TTFT 100ms") || !strings.Contains(rows, "TPS 20.0 · TTFT 200ms") {
			t.Fatalf("restored=%v: %q", restored, rows)
		}
	}
}

func TestDisplayPathHomeBoundary(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || home == string(filepath.Separator) {
		t.Skip("home directory unavailable or root")
	}
	for input, want := range map[string]string{
		home:                        "~",
		filepath.Join(home, "work"): filepath.Join("~", "work"),
		home + "-other":             home + "-other",
		"relative":                  "relative",
	} {
		if got := displayPath(input); got != want {
			t.Errorf("displayPath(%q) = %q, want %q", input, got, want)
		}
	}
}
