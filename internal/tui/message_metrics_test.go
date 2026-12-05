package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestMessageDurationMetadata(t *testing.T) {
	for _, tc := range []struct {
		seconds int
		want    string
	}{{5, "5s"}, {61, "1m 1s"}, {3661, "1h 1m 1s"}} {
		start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
		end := start.Add(time.Duration(tc.seconds) * time.Second)
		m := New(Options{})
		m.applyEvent(session.Event{Seq: 1, Type: "message", Role: "user", TurnID: "t", Text: "hi", Timestamp: &start})
		m.applyEvent(session.Event{Seq: 2, Type: "message", Role: "assistant", TurnID: "t", Text: "hello"})
		m.applyEvent(session.Event{Seq: 3, Type: "turn_end", TurnID: "t", Timestamp: &end})
		if rows := stripANSI(strings.Join(m.transcriptRows(80), "\n")); !strings.Contains(rows, tc.want) {
			t.Fatalf("duration %s missing from %q", tc.want, rows)
		}
	}
}
