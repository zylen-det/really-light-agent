package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/mattn/go-runewidth"
	"really-light-agent/internal/session"
)

func TestToolInputOutputAndClickBody(t *testing.T) {
	m := New(Options{})
	m.width, m.height = 90, 35
	m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Data: []byte(`{"id":"one","name":"command"}`)})
	m.applyEvent(session.Event{Type: "tool_input", TurnID: "t", Data: []byte(`{"id":"one","name":"command","input":"{\"command\":\"echo a very long command and more details\",\"extra\":\"complete value\"}"}`)})
	m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Data: []byte(`{"id":"two","name":"read"}`)})
	m.applyEvent(session.Event{Type: "tool_end", TurnID: "t", Data: []byte(`{"id":"one","output":{"nested":{"value":42}}}`)})
	if m.blocks[0].toolState != "done" || m.blocks[1].toolState != "running" {
		t.Fatalf("wrong tool completed: %+v", m.blocks)
	}
	rows := renderToolBlock(m.blocks[0], 38)
	if len(rows) != 1 || !strings.Contains(stripANSI(rows[0]), "echo a very") || !strings.Contains(stripANSI(rows[0]), "…") {
		t.Fatalf("collapsed = %q", rows)
	}
	m.View()
	groupRow := -1
	for y, key := range m.toolClickRows {
		if key == "group:"+m.blocks[0].key {
			groupRow = y
			break
		}
	}
	if groupRow < 0 {
		t.Fatal("tool group header not visible")
	}
	m.Update(tea.MouseClickMsg{X: 1, Y: groupRow, Button: tea.MouseLeft})
	m.View()
	row := -1
	for y, key := range m.toolClickRows {
		if key == m.blocks[0].key {
			row = y
			break
		}
	}
	if row < 0 {
		t.Fatal("tool header not visible")
	}
	m.Update(tea.MouseClickMsg{X: 1, Y: row, Button: tea.MouseLeft})
	text := stripANSI(strings.Join(m.transcriptRows(m.contentWidth()), "\n"))
	if !strings.Contains(text, "complete value") || !strings.Contains(text, "\n      \"nested\": {") {
		t.Fatalf("expanded = %q", text)
	}
	m.View()
	body := -1
	for y, key := range m.toolClickRows {
		if key == m.blocks[0].key && y > row {
			body = y
			break
		}
	}
	if body < 0 {
		t.Fatal("tool body not clickable")
	}
	m.Update(tea.MouseClickMsg{X: 1, Y: body, Button: tea.MouseLeft})
	if m.blocks[0].expanded {
		t.Fatal("body click did not collapse")
	}
}

func TestTerminalToolLayoutAndElapsed(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(72 * time.Second)
	m := New(Options{})
	m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Timestamp: &start, Data: []byte(`{"id":"one","name":"command"}`)})
	m.applyEvent(session.Event{Type: "tool_input", TurnID: "t", Data: []byte(`{"id":"one","name":"command","input":"{\"command\":\"printf hello\",\"extra\":\"value\"}"}`)})
	if !m.hasRunningToolTimer() || toolElapsed(m.blocks[0], start.Add(5*time.Second)) != "5s" {
		t.Fatal("running timer did not advance")
	}
	m.applyEvent(session.Event{Type: "tool_end", TurnID: "t", Timestamp: &end, Data: []byte(`{"id":"one","output":"hello"}`)})
	if m.hasRunningToolTimer() || toolElapsed(m.blocks[0], end.Add(time.Hour)) != "1m 12s" {
		t.Fatal("completed timer did not stop")
	}
	m.blocks[0].expanded = true
	lines := renderToolBlock(m.blocks[0], 60)
	view := stripANSI(strings.Join(lines, "\n"))
	if !strings.HasSuffix(stripANSI(lines[0]), "done · 1m 12s") || !strings.Contains(view, "› printf hello") || !strings.Contains(view, "extra: value") || strings.Contains(view, "Input") || strings.Contains(view, "Output") {
		t.Fatalf("view = %q", view)
	}
}

func TestLegacyCommandInputFromPermission(t *testing.T) {
	m := New(Options{})
	m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Data: []byte(`{"id":"one","name":"command"}`)})
	m.applyEvent(session.Event{Type: "permission", TurnID: "t", Data: []byte(`{"id":"p","tool":"Run command in .: git status --short && echo done"}`)})
	m.applyEvent(session.Event{Type: "tool_end", TurnID: "t", Data: []byte(`{"id":"one","output":"ok"}`)})
	if got := toolInputSummary(m.blocks[0].input); got != "git status --short && echo done" {
		t.Fatalf("command = %q", got)
	}
	m.blocks[0].expanded = true
	if view := stripANSI(strings.Join(renderToolBlock(m.blocks[0], 100), "\n")); !strings.Contains(view, "git status --short") {
		t.Fatalf("view = %q", view)
	}
}

func TestLegacyConcurrentCommandsNotGuessed(t *testing.T) {
	m := New(Options{})
	for _, id := range []string{"one", "two"} {
		data := []byte(`{"id":"` + id + `","name":"command"}`)
		m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Data: data})
	}
	m.applyEvent(session.Event{Type: "permission", TurnID: "t", Data: []byte(`{"id":"p","tool":"Run command in .: git status"}`)})
	if m.blocks[0].input != "" || m.blocks[1].input != "" {
		t.Fatal("ambiguous command was assigned")
	}
}

func TestEditToolShowsDiffAndCounts(t *testing.T) {
	block := messageBlock{toolName: "edit", toolState: "done", expanded: true, input: `{"path":"file.go","old":"same\nold\n","new":"same\nnew\nextra\n"}`}
	lines := renderToolBlock(block, 80)
	text := stripANSI(strings.Join(lines, "\n"))
	for _, want := range []string{"(+2 -1) · done", "file.go", "- old", "+ new", "+ extra", "  same"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	block.expanded = false
	if got := renderToolBlock(block, 80); len(got) != 1 || !strings.Contains(stripANSI(got[0]), "(+2 -1)") {
		t.Fatalf("collapsed: %q", got)
	}
}

func TestEditDiffMissingArgumentsAndEmptyReplacement(t *testing.T) {
	if _, _, _, ok := editDiff(`{"old":"foo"}`); ok {
		t.Fatal("incomplete edit should not be treated as diff")
	}
	_, added, removed, ok := editDiff(`{"old":"foo\nbar\n","new":""}`)
	if !ok || added != 0 || removed != 2 {
		t.Fatalf("counts: %v +%d -%d", ok, added, removed)
	}
}

func TestEditDiffRelativeLineNumbers(t *testing.T) {
	lines, _, _, ok := editDiff(`{"old":"same\nold\ntail\n","new":"same\nnew\nextra\ntail\n"}`)
	if !ok || len(lines) != 5 {
		t.Fatalf("diff: %+v", lines)
	}
	for i, want := range [][2]int{{1, 1}, {2, 0}, {0, 2}, {0, 3}, {3, 4}} {
		if lines[i].oldLine != want[0] || lines[i].newLine != want[1] {
			t.Fatalf("line %d: %+v", i, lines[i])
		}
	}
}

func TestEditDiffAbsoluteLines(t *testing.T) {
	block := messageBlock{toolName: "edit", toolState: "done", expanded: true, input: `{"path":"a","old":"old\ntail\n","new":"new\ntail\n"}`, detail: `{"data":{"result":{"data":{"text":"edited (start line 42)"}}}}`}
	text := stripANSI(strings.Join(renderToolBlock(block, 80), "\n"))
	for _, want := range []string{"42    - old", "   42 + new", "43 43   tail"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q: %q", want, text)
		}
	}
	block.detail = "edited"
	text = stripANSI(strings.Join(renderToolBlock(block, 80), "\n"))
	if !strings.Contains(text, "file line numbers unavailable") {
		t.Fatalf("missing fallback: %q", text)
	}
}

func TestExpandedToolUsesFullTerminalWidth(t *testing.T) {
	m := New(Options{})
	m.width, m.height = 80, 30
	m.applyEvent(session.Event{Seq: 1, Type: "tool_start", TurnID: "t", Data: []byte(`{"id":"a","name":"command"}`)})
	m.blocks[0].expanded = true
	rows := m.transcriptRows(m.contentWidth())
	if len(rows) == 0 || runewidth.StringWidth(stripANSI(rows[0])) != 80 {
		t.Fatalf("expanded width: %q", rows)
	}
	m.View()
	var y int = -1
	for row := range m.toolClickRows {
		y = row
		break
	}
	if y < 0 {
		t.Fatal("missing clickable tool")
	}
	m.Update(tea.MouseClickMsg{X: 79, Y: y, Button: tea.MouseLeft})
	if m.blocks[0].expanded {
		t.Fatal("right edge did not collapse tool")
	}
}

func TestEditToolDiffCountsAreColored(t *testing.T) {
	_ = applyTheme("default")
	m := New(Options{})
	m.applyEvent(session.Event{Type: "tool_start", TurnID: "t", Data: []byte(`{"id":"e1","name":"edit"}`)})
	m.applyEvent(session.Event{Type: "tool_input", TurnID: "t", Data: []byte(`{"id":"e1","name":"edit","input":"{\"path\":\"a.go\",\"old\":\"a\",\"new\":\"b\"}"}`)})
	m.applyEvent(session.Event{Type: "tool_end", TurnID: "t", Data: []byte(`{"id":"e1","output":"edited"}`)})
	rows := renderToolBlock(m.blocks[0], 80)
	if !strings.Contains(stripANSI(rows[0]), "(+1 -1)") {
		t.Fatalf("missing diff label: %q", stripANSI(rows[0]))
	}
	if !strings.Contains(rows[0], "\x1b[") {
		t.Fatalf("expected ANSI color codes in %q", rows[0])
	}
}
