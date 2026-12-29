package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

type compactStepModel struct {
	fantasy.LanguageModel
	calls     []fantasy.Call
	summaries int
}

func (m *compactStepModel) Generate(_ context.Context, call fantasy.Call) (*fantasy.Response, error) {
	m.summaries++
	return &fantasy.Response{Content: fantasy.ResponseContent{fantasy.TextContent{Text: "## Goal\nadd a message selector\n\nWorking on the message selector."}}, FinishReason: fantasy.FinishReasonStop}, nil
}
func (m *compactStepModel) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	m.calls = append(m.calls, call)
	n := len(m.calls)
	return func(yield func(fantasy.StreamPart) bool) {
		if n <= 2 {
			id := fmt.Sprintf("tool-%d", n)
			if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolCall, ID: id, ToolCallName: "inspect", ToolCallInput: `{}`}) {
				return
			}
			tokens := int64(1000)
			if n == 1 {
				tokens = 60000
			}
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls, Usage: fantasy.Usage{InputTokens: tokens, OutputTokens: 10, TotalTokens: tokens + 10}})
			return
		}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "text"}) {
			return
		}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "text", Delta: "done"}) {
			return
		}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "text"}) {
			return
		}
		yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop, Usage: fantasy.Usage{InputTokens: 1000, OutputTokens: 1, TotalTokens: 1001}})
	}, nil
}
func TestLongTurnCompactsBetweenStepsAndContinues(t *testing.T) {
	lm := &compactStepModel{}
	root := t.TempDir()
	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = cat.Add(OpenAICompatible("local", "http://127.0.0.1:1", []ModelInfo{{ID: "model", ContextWindow: 65536}})); err != nil {
		t.Fatal(err)
	}
	tool := fantasy.NewAgentTool("inspect", "inspect", func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
		return fantasy.NewTextResponse("tool result"), nil
	})
	runner := New(root, Config{Catalog: cat, Factory: func(context.Context, ModelConfig) (fantasy.LanguageModel, error) { return lm, nil }, Tools: func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
		return []fantasy.AgentTool{tool}, nil
	}})
	var events []session.Event
	err = runner.Run(context.Background(), session.Request{Model: "local/model", Prompt: "add a message selector", PromptSeq: 50}, func(e session.Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	if len(lm.calls) != 3 || lm.summaries != 1 {
		t.Fatalf("steps=%d summaries=%d", len(lm.calls), lm.summaries)
	}
	var count int
	var answer string
	for _, e := range events {
		if e.Type == "summary" {
			var data struct {
				Covered uint64 `json:"covered_seq"`
			}
			_ = json.Unmarshal(e.Data, &data)
			if data.Covered != 50 {
				t.Fatalf("covered sequence=%d", data.Covered)
			}
			count++
			if !strings.Contains(e.Text, "add a message selector") {
				t.Fatal("task missing from summary")
			}
		}
		if e.Type == "delta" {
			answer += e.Text
		}
	}
	if count != 1 || answer != "done" {
		t.Fatalf("compactions=%d answer=%q", count, answer)
	}
	for _, call := range lm.calls[1:] {
		idx := 0
		if len(call.Prompt) > 0 && call.Prompt[0].Role == fantasy.MessageRoleSystem {
			idx = 1
		}
		if len(call.Prompt) < idx+3 || call.Prompt[idx].Role != fantasy.MessageRoleUser || !strings.Contains(call.Prompt[idx].Content[0].(fantasy.TextPart).Text, "add a message selector") {
			t.Fatalf("summary lost between steps: %+v", call.Prompt)
		}
		toolResults := 0
		for _, msg := range call.Prompt {
			if msg.Role == fantasy.MessageRoleTool {
				toolResults++
			}
		}
		if toolResults == 0 {
			t.Fatal("recent tool results lost")
		}
	}
}

func TestStepCompactionPreservesToolCallResultGroups(t *testing.T) {
	lm := &compactStepModel{}
	msgs := []fantasy.Message{
		fantasy.NewUserMessage("original request"),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: "a", ToolName: "one", Input: "{}"}, fantasy.ToolCallPart{ToolCallID: "b", ToolName: "two", Input: "{}"}}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: "a", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("a", 200)}}}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: "b", Output: fantasy.ToolResultOutputContentText{Text: "b"}}}},
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: "c", ToolName: "three", Input: "{}"}}},
		{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: "c", Output: fantasy.ToolResultOutputContentText{Text: "latest"}}}},
	}
	c := &compactor{}
	ok, err := c.compact(context.Background(), lm, msgs, func(session.Event) {})
	if err != nil || !ok {
		t.Fatalf("compacted=%v err=%v", ok, err)
	}
	view := c.view(msgs)
	calls := map[string]bool{}
	for _, m := range view {
		for _, p := range m.Content {
			switch v := p.(type) {
			case fantasy.ToolCallPart:
				calls[v.ToolCallID] = true
			case fantasy.ToolResultPart:
				if !calls[v.ToolCallID] {
					t.Fatalf("orphaned result %q", v.ToolCallID)
				}
			}
		}
	}
	if !calls["c"] {
		t.Fatal("latest tool exchange was removed")
	}
}

func TestLargeContextDoesNotUseFixedSmallHistoryLimit(t *testing.T) {
	lm := &compactStepModel{}
	root := t.TempDir()
	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = cat.Add(OpenAICompatible("local", "http://127.0.0.1:1", []ModelInfo{{ID: "large", ContextWindow: 500000}})); err != nil {
		t.Fatal(err)
	}
	tool := fantasy.NewAgentTool("inspect", "inspect", func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
		return fantasy.NewTextResponse("result"), nil
	})
	runner := New(root, Config{Catalog: cat, Factory: func(context.Context, ModelConfig) (fantasy.LanguageModel, error) { return lm, nil }, Tools: func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
		return []fantasy.AgentTool{tool}, nil
	}})
	history := []session.Message{{Role: "user", Text: strings.Repeat("x", 200000), Seq: 1}}
	var summaries int
	err = runner.Run(context.Background(), session.Request{Model: "local/large", History: history, Prompt: "continue", PromptSeq: 2}, func(e session.Event) {
		if e.Type == "summary" {
			summaries++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if summaries != 0 || lm.summaries != 0 {
		t.Fatalf("unnecessary compaction: events=%d summaries=%d", summaries, lm.summaries)
	}
}
