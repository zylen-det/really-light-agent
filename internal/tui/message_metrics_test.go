package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"really-light-agent/internal/session"

	"github.com/mattn/go-runewidth"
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

func TestTurnDurationAndCacheRateMetadata(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Seq: 1, Type: "message", Role: "user", TurnID: "t", Text: "hi"})
	m.applyEvent(session.Event{Seq: 2, Type: "delta", TurnID: "t", Text: "hello"})
	m.applyEvent(session.Event{Seq: 3, Type: "usage", TurnID: "t", Data: []byte(`{"tps":10,"ttft_ms":100,"context_used":1000,"input":500,"cache_read":500,"cache_known":true}`)})
	m.applyEvent(session.Event{Seq: 4, Type: "usage", TurnID: "t", Data: []byte(`{"tps":20,"ttft_ms":200,"context_used":2000,"input":1500,"cache_read":1500,"cache_known":true}`)})
	m.applyEvent(session.Event{Seq: 5, Type: "message", Role: "assistant", TurnID: "t", Text: "hello"})
	m.applyEvent(session.Event{Seq: 6, Type: "turn_end", TurnID: "t", Data: []byte(`{"status":"completed","duration_ms":65000,"tools_ms":45000}`)})
	rows := stripANSI(strings.Join(m.transcriptRows(80), "\n"))
	// The duration comes from the backend after the whole turn ended and
	// includes the tool time.
	if !strings.Contains(rows, "1m 5s (tools 45s)") {
		t.Fatalf("turn duration missing from %q", rows)
	}
	// The cache rate is session-level, so it lives in the status line and
	// accumulates over every LLM call: 2000 cache-read over 2000+2000
	// prompt tokens = 50%.
	if !strings.Contains(stripANSI(m.View().Content), "Cache 50%") {
		t.Fatalf("cache rate missing from status: %q", stripANSI(m.View().Content))
	}
}

func TestCacheRateHiddenWithoutProviderData(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Seq: 1, Type: "message", Role: "user", TurnID: "t", Text: "hi"})
	m.applyEvent(session.Event{Seq: 2, Type: "delta", TurnID: "t", Text: "hello"})
	m.applyEvent(session.Event{Seq: 3, Type: "usage", TurnID: "t", Data: []byte(`{"tps":10,"ttft_ms":100}`)})
	m.applyEvent(session.Event{Seq: 4, Type: "message", Role: "assistant", TurnID: "t", Text: "hello"})
	m.applyEvent(session.Event{Seq: 5, Type: "turn_end", TurnID: "t"})
	if strings.Contains(stripANSI(m.View().Content), "Cache") {
		t.Fatalf("cache rate should be hidden without cache_known: %q", stripANSI(m.View().Content))
	}
}

func TestWrapSplitsOverlongUnbreakableWords(t *testing.T) {
	run := strings.Repeat("很長的文字沒有空格", 10)
	lines := wrap("短詞 "+run+" end", 20)
	for _, line := range lines {
		if w := runewidth.StringWidth(line); w > 20 {
			t.Fatalf("line %d cells too wide: %q", w, line)
		}
	}
	if joined := strings.Join(lines, ""); !strings.Contains(joined, run) {
		t.Fatalf("content lost: %q", joined)
	}
}
