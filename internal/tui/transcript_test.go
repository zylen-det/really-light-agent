package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"really-light-agent/internal/session"
)

func TestTranscriptMergesDeltasIntoCanonicalAssistantMessage(t *testing.T) {
	m := New(Options{})
	turn := "turn-1"
	for _, event := range []session.Event{
		{Seq: 1, Type: "message", Role: "user", TurnID: turn, Text: "inspect the file"},
		{Seq: 2, Type: "delta", TurnID: turn, Text: "hello "},
		{Seq: 3, Type: "delta", TurnID: turn, Text: "world"},
		{Seq: 4, Type: "message", Role: "assistant", TurnID: turn, Text: "hello world"},
		{Seq: 5, Type: "turn_end", TurnID: turn},
	} {
		m.applyEvent(event)
	}
	if len(m.blocks) != 2 {
		t.Fatalf("blocks=%+v", m.blocks)
	}
	if m.blocks[0].kind != blockUser || m.blocks[0].text != "inspect the file" {
		t.Fatalf("user block=%+v", m.blocks[0])
	}
	if m.blocks[1].kind != blockAssistant || m.blocks[1].text != "hello world" || m.blocks[1].streaming {
		t.Fatalf("assistant block=%+v", m.blocks[1])
	}
	rows := strings.Join(m.transcriptRows(80), "\n")
	if strings.Count(rows, "hello world") != 1 {
		t.Fatalf("assistant rendered more than once: %q", rows)
	}
}

func TestTranscriptUsesStreamingIdentityWhenTurnIDIsMissing(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Seq: 20, Type: "delta", Text: "first "})
	m.applyEvent(session.Event{Seq: 21, Type: "delta", Text: "turn"})
	m.applyEvent(session.Event{Seq: 22, Type: "message", Role: "assistant", Text: "first turn"})
	if len(m.blocks) != 1 || m.blocks[0].text != "first turn" {
		t.Fatalf("missing-turn identity produced duplicate blocks=%+v", m.blocks)
	}
}

func TestTranscriptKeepsToolBoundaryWithoutCanonicalDuplicate(t *testing.T) {
	m := New(Options{})
	turn := "turn-with-tool"
	m.applyEvent(session.Event{Seq: 30, Type: "delta", TurnID: turn, Text: "before "})
	m.applyEvent(session.Event{Seq: 31, Type: "tool_start", TurnID: turn, Text: "read", Data: []byte(`{"id":"call","name":"read"}`)})
	m.applyEvent(session.Event{Seq: 32, Type: "delta", TurnID: turn, Text: "after"})
	m.applyEvent(session.Event{Seq: 33, Type: "message", Role: "assistant", TurnID: turn, Text: "before after"})
	if len(m.blocks) != 3 {
		t.Fatalf("blocks=%+v", m.blocks)
	}
	if m.blocks[0].kind != blockAssistant || m.blocks[0].text != "before " || m.blocks[0].streaming {
		t.Fatalf("before block=%+v", m.blocks[0])
	}
	if m.blocks[1].kind != blockTool || m.blocks[1].toolState != "running" {
		t.Fatalf("tool block=%+v", m.blocks[1])
	}
	if m.blocks[2].kind != blockAssistant || m.blocks[2].text != "after" || m.blocks[2].streaming {
		t.Fatalf("after block=%+v", m.blocks[2])
	}
}

func TestTranscriptDeduplicatesEventSequenceAndCollapsesTool(t *testing.T) {
	m := New(Options{})
	start := session.Event{Seq: 10, Type: "tool_start", TurnID: "turn-2", Text: "read", Data: []byte(`{"id":"call-1","name":"read"}`)}
	m.applyEvent(start)
	m.applyEvent(start)
	if len(m.blocks) != 1 {
		t.Fatalf("duplicate tool blocks=%+v", m.blocks)
	}
	m.applyEvent(session.Event{Seq: 11, Type: "tool_end", TurnID: "turn-2", Data: []byte(`{"id":"call-1","output":"README.md"}`)})
	if m.blocks[0].toolState != "done" {
		t.Fatalf("tool state=%q", m.blocks[0].toolState)
	}
	if !m.toggleLastTool() || !m.blocks[0].expanded {
		t.Fatalf("tool did not expand: %+v", m.blocks[0])
	}
	rows := strings.Join(m.transcriptRows(80), "\n")
	if !strings.Contains(rows, "read") || !strings.Contains(rows, "README.md") {
		t.Fatalf("tool block missing from rows: %q", rows)
	}
}

func TestTranscriptResizeAndMultilineComposerStayBounded(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Seq: 1, Type: "message", Role: "user", TurnID: "turn", Text: strings.Repeat("東京 ", 12)})
	m.applyEvent(session.Event{Seq: 2, Type: "message", Role: "assistant", TurnID: "turn", Text: "```go\nfmt.Println(\"narrow\")\n```"})
	m.input = strings.Repeat("貼上 ", 20)
	for _, size := range []tea.WindowSizeMsg{{Width: 32, Height: 12}, {Width: 10, Height: 4}} {
		m.Update(size)
		view := m.View()
		if view.Content == "" {
			t.Fatalf("empty view at %dx%d", size.Width, size.Height)
		}
		if view.Cursor == nil || view.Cursor.X < 0 || view.Cursor.X >= maxInt(10, size.Width) {
			t.Fatalf("cursor out of bounds at %dx%d: %+v", size.Width, size.Height, view.Cursor)
		}
	}
}

func TestMessagePaddingLeavesSystemBlocksUnchanged(t *testing.T) {
	user := renderMessageBlock(messageBlock{kind: blockUser, text: "hello"}, 30)
	assistant := renderMessageBlock(messageBlock{kind: blockAssistant, text: "reply"}, 30)
	tool := renderMessageBlock(messageBlock{kind: blockTool, toolName: "read"}, 30)
	if len(user) != 3 || !strings.HasPrefix(stripANSI(user[1]), "  › hello") {
		t.Fatalf("user rows: %q", user)
	}
	if len(assistant) != 3 || stripANSI(assistant[1]) != "  reply" {
		t.Fatalf("assistant rows: %q", assistant)
	}
	if len(tool) != 1 || !strings.HasPrefix(stripANSI(tool[0]), "▸ read") {
		t.Fatalf("tool rows: %q", tool)
	}
}

func TestErrorsRemainInTranscriptInOrder(t *testing.T) {
	m := New(Options{})
	m.Update(eventsMsg{events: []session.Event{{Seq: 1, Type: "message", Role: "user", Text: "first"}}})
	m.Update(eventsMsg{err: fmt.Errorf("request failed"), epoch: m.epoch})
	m.Update(eventsMsg{events: []session.Event{{Seq: 2, Type: "message", Role: "assistant", Text: "after"}}})
	if len(m.blocks) != 3 || m.blocks[0].text != "first" || m.blocks[1].kind != blockError || m.blocks[1].text != "request failed" || m.blocks[2].text != "after" {
		t.Fatalf("blocks: %+v", m.blocks)
	}
}

func TestRepeatedReconnectErrorsDoNotFloodTranscript(t *testing.T) {
	m := New(Options{})
	m.Update(listenErrorMsg{err: fmt.Errorf("disconnected"), epoch: m.epoch})
	m.Update(reconnectMsg{err: fmt.Errorf("retry failed"), epoch: m.epoch})
	m.Update(reconnectMsg{err: fmt.Errorf("retry failed"), epoch: m.epoch})
	if len(m.blocks) != 1 || m.blocks[0].text != "disconnected" {
		t.Fatalf("blocks: %+v", m.blocks)
	}
}

func TestUnfinishedToolOnTurnEndIsNotMarkedDone(t *testing.T) {
	for _, tc := range []struct {
		status, want string
	}{
		{"completed", "incomplete"},
		{"cancelled", "cancelled"},
		{"error", "error"},
	} {
		m := New(Options{})
		m.applyEvent(session.Event{Seq: 1, Type: "tool_start", TurnID: "t", Text: "write", Data: []byte(`{"id":"c1","name":"write"}`)})
		m.applyEvent(session.Event{Seq: 2, Type: "tool_input", TurnID: "t", Data: []byte(`{"id":"c1","name":"write","input":"{\"path\":\"hello.txt\"}"}`)})
		m.applyEvent(session.Event{Seq: 3, Type: "turn_end", TurnID: "t", Text: tc.status, Data: []byte(fmt.Sprintf(`{"status":%q}`, tc.status))})
		if m.blocks[0].toolState != tc.want {
			t.Fatalf("status=%q: got toolState=%q, want %q", tc.status, m.blocks[0].toolState, tc.want)
		}
	}
}

func TestCompactCountAndResumeUsage(t *testing.T) {
	m := New(Options{SessionID: "s"})
	m.width, m.height = 80, 24
	m.applyEvent(session.Event{Type: "summary", Seq: 1, Text: "summary", Data: []byte(`{"compactCount":1}`)})
	if !strings.Contains(stripANSI(m.View().Content), "ctx —/— (compact 1x)") {
		t.Fatal("missing compact count")
	}
	m.Update(eventsMsg{replace: true, snapshot: &session.Snapshot{ID: "s", Model: "local/a", CompactCount: 4, ContextUsageKnown: true, ContextUsage: []byte(`{"context_used":12345,"context_max":65536,"cache_read":8000,"cache_write":1000,"input":1000,"cache_known":true}`)}})
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "(compact 4x)") || !strings.Contains(view, "ctx 12.3k/65.5k") || !strings.Contains(view, "Cache 80%") {
		t.Fatalf("restored view: %s", view)
	}
	m.Update(eventsMsg{replace: true, snapshot: &session.Snapshot{ID: "s", Model: "local/b", ContextUsageKnown: true}})
	if m.metrics.usedKnown || m.metrics.cacheKnown || m.metrics.cacheRead != 0 || strings.Contains(stripANSI(m.View().Content), "Cache") {
		t.Fatal("stale usage/cache after model switch")
	}
	m.applyEvent(session.Event{Type: "usage", Data: []byte(`{"context_used":500,"usage_model":"local/a"}`)})
	if m.metrics.usedKnown {
		t.Fatal("previous model usage changed current status")
	}
	for _, text := range []string{"scheduled", "canceled", "scheduled"} {
		m.applyEvent(session.Event{Type: "command", Text: text})
		if got := m.blocks[len(m.blocks)-1].text; got != text {
			t.Fatalf("latest feedback %q, want %q", got, text)
		}
	}
}

func TestAssistantSegmentsStayAroundToolsLiveAndReplay(t *testing.T) {
	data := []byte(`{"segment":true}`)
	message1 := session.Event{Seq: 2, Type: "message", Role: "assistant", TurnID: "t", Text: "before", Data: data}
	tool := session.Event{Seq: 3, Type: "tool_start", TurnID: "t", Text: "command", Data: []byte(`{"id":"one","name":"command"}`)}
	message2 := session.Event{Seq: 5, Type: "message", Role: "assistant", TurnID: "t", Text: "after", Data: data}
	check := func(m *Model) {
		t.Helper()
		if len(m.blocks) != 3 || m.blocks[0].text != "before" || m.blocks[1].kind != blockTool || m.blocks[2].text != "after" {
			t.Fatalf("block order: %+v", m.blocks)
		}
	}
	live := New(Options{})
	live.applyEvent(session.Event{Type: "delta", TurnID: "t", Text: "before"})
	live.applyEvent(message1)
	live.applyEvent(tool)
	live.applyEvent(session.Event{Type: "delta", TurnID: "t", Text: "after"})
	live.applyEvent(message2)
	check(live)
	replay := New(Options{})
	replay.applyEvent(message1)
	replay.applyEvent(tool)
	replay.applyEvent(message2)
	check(replay)
}

func TestToolAndReasoningGroupCollapsesAndExpands(t *testing.T) {
	m := New(Options{})
	m.width, m.height = 80, 24
	m.applyEvent(session.Event{Seq: 1, Type: "reasoning_start", TurnID: "t", Data: []byte(`{"id":"r1"}`)})
	m.applyEvent(session.Event{Seq: 2, Type: "reasoning_end", TurnID: "t", Text: "thinking", Data: []byte(`{"id":"r1"}`)})
	m.applyEvent(session.Event{Seq: 3, Type: "tool_start", TurnID: "t", Text: "edit", Data: []byte(`{"id":"e1","name":"edit"}`)})
	m.applyEvent(session.Event{Seq: 4, Type: "tool_end", TurnID: "t", Data: []byte(`{"id":"e1","output":"ok"}`)})
	m.applyEvent(session.Event{Seq: 5, Type: "tool_start", TurnID: "t", Text: "edit", Data: []byte(`{"id":"e2","name":"edit"}`)})
	m.applyEvent(session.Event{Seq: 6, Type: "tool_end", TurnID: "t", Data: []byte(`{"id":"e2","output":"ok"}`)})
	m.applyEvent(session.Event{Seq: 7, Type: "tool_start", TurnID: "t", Text: "read", Data: []byte(`{"id":"r2","name":"read"}`)})
	m.applyEvent(session.Event{Seq: 8, Type: "tool_end", TurnID: "t", Data: []byte(`{"id":"r2","output":"ok"}`)})

	collapsed := stripANSI(strings.Join(m.transcriptRows(80), "\n"))
	if !strings.Contains(collapsed, "▸ 1 thought, 2 edits, 1 read") || strings.Contains(collapsed, "thinking") {
		t.Fatalf("expected collapsed summary, got:\n%s", collapsed)
	}
	m.View()
	groupRow := -1
	for y, key := range m.toolClickRows {
		if strings.HasPrefix(key, "group:") {
			groupRow = y
			break
		}
	}
	if groupRow < 0 {
		t.Fatal("group header not clickable")
	}
	m.Update(tea.MouseClickMsg{X: 1, Y: groupRow, Button: tea.MouseLeft})
	expanded := stripANSI(strings.Join(m.transcriptRows(80), "\n"))
	if !strings.Contains(expanded, "▾ 1 thought, 2 edits, 1 read") || !strings.Contains(expanded, "▸ reasoning") {
		t.Fatalf("expected expanded group, got:\n%s", expanded)
	}
}

func TestMessageResetDropsAllAttemptBlocksIncludingSettledAndReasoning(t *testing.T) {
	m := New(Options{})
	// Step 0 already completed and must stay untouched when step 1 retries.
	s0 := "t1:s0"
	s1 := "t1:s1"
	m.applyEvent(session.Event{Seq: 1, Type: "message_start", TurnID: "t1", MessageID: s0, Attempt: 1, Status: "streaming"})
	m.applyEvent(session.Event{Seq: 2, Type: "delta", TurnID: "t1", MessageID: s0, Attempt: 1, Text: "step-0 ok"})
	m.applyEvent(session.Event{Seq: 3, Type: "message_end", TurnID: "t1", MessageID: s0, Attempt: 1, Status: "complete"})

	// Step 1 attempt 1: settled reasoning_end, partial assistant text, and pending tool block.
	m.applyEvent(session.Event{Seq: 4, Type: "message_start", TurnID: "t1", MessageID: s1, Attempt: 1, Status: "streaming"})
	m.applyEvent(session.Event{Seq: 5, Type: "reasoning_start", TurnID: "t1", MessageID: s1, Attempt: 1, Data: []byte(`{"id":"r1"}`)})
	m.applyEvent(session.Event{Seq: 6, Type: "reasoning_delta", TurnID: "t1", MessageID: s1, Attempt: 1, Text: "partial thought", Data: []byte(`{"id":"r1"}`)})
	m.applyEvent(session.Event{Seq: 7, Type: "reasoning_end", TurnID: "t1", MessageID: s1, Attempt: 1, Text: "partial thought", Data: []byte(`{"id":"r1"}`)})
	m.applyEvent(session.Event{Seq: 8, Type: "delta", TurnID: "t1", MessageID: s1, Attempt: 1, Text: "partial-"})
	m.applyEvent(session.Event{Seq: 9, Type: "tool_start", TurnID: "t1", MessageID: s1, Attempt: 1, Text: "read", Data: []byte(`{"id":"call-failed","name":"read"}`)})
	m.applyEvent(session.Event{Seq: 10, Type: "tool_input", TurnID: "t1", MessageID: s1, Attempt: 1, Data: []byte(`{"id":"call-failed","name":"read","input":"{\"path\":\"x\"}"}`)})

	// Retry status event alone MUST NOT drop blocks (legacy status.data.kind=="retry" heuristic was removed).
	m.applyEvent(session.Event{
		Seq:       11,
		Type:      "status",
		TurnID:    "t1",
		MessageID: s1,
		Attempt:   1,
		Text:      "Rate limited (429): retrying in 5s (attempt 1/3)…",
		Data:      []byte(`{"kind":"retry","attempt":1,"maxRetries":3,"delayMs":5000,"reason":"Rate limited (429)"}`),
	})
	beforeReset := stripANSI(strings.Join(m.transcriptRows(80), "\n"))
	if !strings.Contains(beforeReset, "partial-") || !strings.Contains(beforeReset, "read") {
		t.Fatalf("expected status event alone NOT to drop s1 blocks, got:\n%s", beforeReset)
	}

	// Authoritative message_reset drops every block (settled reasoning, streaming text, tool) for s1 only.
	m.applyEvent(session.Event{Seq: 12, Type: "message_reset", TurnID: "t1", MessageID: s1, Attempt: 1, Status: "retrying"})
	m.applyEvent(session.Event{Seq: 13, Type: "message_start", TurnID: "t1", MessageID: s1, Attempt: 2, Status: "streaming"})
	m.applyEvent(session.Event{Seq: 14, Type: "reasoning_start", TurnID: "t1", MessageID: s1, Attempt: 2, Data: []byte(`{"id":"r1"}`)})
	m.applyEvent(session.Event{Seq: 15, Type: "reasoning_end", TurnID: "t1", MessageID: s1, Attempt: 2, Text: "clean thought", Data: []byte(`{"id":"r1"}`)})
	m.applyEvent(session.Event{Seq: 16, Type: "delta", TurnID: "t1", MessageID: s1, Attempt: 2, Text: "final answer"})
	m.applyEvent(session.Event{Seq: 17, Type: "message_end", TurnID: "t1", MessageID: s1, Attempt: 2, Status: "complete"})

	for _, b := range m.blocks {
		if b.messageID == s1 && (strings.Contains(b.text, "partial thought") || b.toolID == "call-failed") {
			t.Fatalf("settled reasoning or tool from attempt 1 survived message_reset: %+v", b)
		}
	}
	out := stripANSI(strings.Join(m.transcriptRows(80), "\n"))
	if strings.Contains(out, "partial-") || strings.Contains(out, "partial thought") || strings.Contains(out, "call-failed") {
		t.Fatalf("partial failed attempt content should have been dropped, got:\n%s", out)
	}
	if !strings.Contains(out, "step-0 ok") || !strings.Contains(out, "Rate limited (429): retrying in 5s (attempt 1/3)…") || !strings.Contains(out, "final answer") {
		t.Fatalf("expected prior step, retry status, and final answer, got:\n%s", out)
	}
}
