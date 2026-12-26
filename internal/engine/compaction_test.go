package engine

import (
	"context"
	"strings"
	"testing"

	"charm.land/fantasy"
)

func toolResultMessage(text string) fantasy.Message {
	return fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{
		fantasy.ToolResultPart{ToolCallID: "call", Output: fantasy.ToolResultOutputContentText{Text: text}},
	}}
}

func TestCompactionCutNeverSplitsToolResults(t *testing.T) {
	msgs := []fantasy.Message{
		fantasy.NewUserMessage("first"),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: "call", ToolName: "read", Input: `{"path":"a"}`}}},
		toolResultMessage(strings.Repeat("x", 400)),
	}
	cut := findCompactionCut(msgs, 0, len(msgs), 1)
	if cut.firstKept == 2 || msgs[cut.firstKept].Role == fantasy.MessageRoleTool {
		t.Fatalf("cut landed on a tool result: %+v", cut)
	}
	if cut.firstKept != 1 {
		t.Fatalf("first kept=%d, want the assistant tool call", cut.firstKept)
	}
}

func TestPrepareCompactionSummarizesSplitTurnPrefix(t *testing.T) {
	msgs := []fantasy.Message{
		fantasy.NewUserMessage("old request"),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: "call", ToolName: "read", Input: `{"path":"a"}`}}},
		toolResultMessage(strings.Repeat("y", 80000)),
		fantasy.NewUserMessage("active request"),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: strings.Repeat("w", 81000)}}},
	}
	prep, ok := prepareCompaction(msgs, 0, defaultCompactionKeepRecentTokens, "")
	if !ok {
		t.Fatal("expected a preparation")
	}
	if !prep.split {
		t.Fatal("expected a split turn")
	}
	material := prep.material()
	for _, text := range []string{"old request", "active request"} {
		if !strings.Contains(material, text) {
			t.Fatalf("summary material lost %q:\n%s", text, material)
		}
	}
}

func TestSerializeConversationMatchesPiShape(t *testing.T) {
	msgs := []fantasy.Message{
		fantasy.NewUserMessage("do the thing"),
		{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
			fantasy.ReasoningPart{Text: "private thinking"},
			fantasy.TextPart{Text: "checking"},
			fantasy.ToolCallPart{ToolCallID: "call", ToolName: "read", Input: `{"path":"a.go","limit":2}`},
		}},
		toolResultMessage(strings.Repeat("z", summaryToolResultMaxChars+100)),
	}
	text := serializeConversation(msgs)
	for _, want := range []string{"[User]: do the thing", "[Assistant]: checking", `[Assistant tool calls]: read(limit=2, path="a.go")`, "[Tool result]:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("serialized conversation missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "private thinking") {
		t.Fatal("thinking must be omitted from summaries")
	}
	if !strings.Contains(text, "more characters truncated") {
		t.Fatal("tool result was not truncated")
	}
}

func TestFileOperationsMergeIntoSummary(t *testing.T) {
	ops := newFileOps()
	ops.extract(fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
		fantasy.ToolCallPart{ToolName: "read", Input: `{"path":"read.go"}`},
		fantasy.ToolCallPart{ToolName: "edit", Input: `{"path":"edit.go"}`},
		fantasy.ToolCallPart{ToolName: "write", Input: `{"path":"write.go"}`},
	}})
	read, modified := parseFileOperations("<read-files>\nold.go\nread.go\n</read-files>\n\n<modified-files>\nedit.go\n</modified-files>")
	ops.merge(read, modified)
	readFiles, modifiedFiles := ops.lists()
	if strings.Join(readFiles, ",") != "old.go,read.go" {
		t.Fatalf("read files=%v", readFiles)
	}
	if strings.Join(modifiedFiles, ",") != "edit.go,write.go" {
		t.Fatalf("modified files=%v", modifiedFiles)
	}
	formatted := formatFileOperations(readFiles, modifiedFiles)
	if !strings.Contains(formatted, "<read-files>") || !strings.Contains(formatted, "<modified-files>") {
		t.Fatalf("formatted ops=%q", formatted)
	}
}

func TestEstimateTokensCountsToolCallsAndImages(t *testing.T) {
	call := fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{
		fantasy.ToolCallPart{ToolName: "read", Input: `{"path":"a"}`},
	}}
	image := fantasy.Message{Role: fantasy.MessageRoleUser, Content: []fantasy.MessagePart{
		fantasy.FilePart{Filename: "a.png", MediaType: "image/png"},
	}}
	if got := estimateTokens(call); got != int64((len("read")+len(`{"path":"a"}`)+3)/4) {
		t.Fatalf("tool call tokens=%d", got)
	}
	if got := estimateTokens(image); got != estimatedImageChars/4 {
		t.Fatalf("image tokens=%d", got)
	}
}

type summaryCaptureModel struct {
	fantasy.LanguageModel
	calls []fantasy.Call
}

func (m *summaryCaptureModel) Generate(_ context.Context, call fantasy.Call) (*fantasy.Response, error) {
	m.calls = append(m.calls, call)
	return &fantasy.Response{
		Content:      fantasy.ResponseContent{fantasy.TextContent{Text: "## Current State\nok"}},
		FinishReason: fantasy.FinishReasonStop,
	}, nil
}

func TestGenerateCompactionSummaryRespectsOutputLimitAndCJKBudget(t *testing.T) {
	lm := &summaryCaptureModel{}
	// 12,000 Chinese characters (~36,000 UTF-8 bytes, ~18,000+ tokens).
	// On an 8192-token window, the old *4 byte heuristic would send all 36,000
	// bytes in a single request and overflow the context window.
	cjk := strings.Repeat("測試中文壓縮分塊邏輯。\n", 1000)
	prep := &compactionPreparation{
		messagesToSummarize: []fantasy.Message{fantasy.NewUserMessage(cjk)},
		fileOps:             newFileOps(),
	}
	summary, err := generateCompactionSummary(context.Background(), lm, prep, 8192, 16384)
	if err != nil {
		t.Fatalf("generateCompactionSummary failed: %v", err)
	}
	if summary == "" {
		t.Fatal("empty summary")
	}
	if len(lm.calls) < 2 {
		t.Fatalf("expected CJK conversation to be chunked into multiple calls, got %d", len(lm.calls))
	}
	for i, call := range lm.calls {
		if call.MaxOutputTokens == nil || *call.MaxOutputTokens != 2048 {
			t.Fatalf("call %d MaxOutputTokens=%v, want 2048 (window/4)", i, call.MaxOutputTokens)
		}
		var totalTokens int64
		for _, msg := range call.Prompt {
			totalTokens += estimateTextTokensConservative(messageText(msg))
		}
		if totalTokens+*call.MaxOutputTokens > 8192 {
			t.Fatalf("call %d conservative tokens (%d) + output (%d) exceeds 8192 window", i, totalTokens, *call.MaxOutputTokens)
		}
	}

	// On a large window, MaxOutputTokens should not be artificially capped at 4096.
	lm2 := &summaryCaptureModel{}
	prep2 := &compactionPreparation{
		messagesToSummarize: []fantasy.Message{fantasy.NewUserMessage("short message")},
		fileOps:             newFileOps(),
	}
	if _, err := generateCompactionSummary(context.Background(), lm2, prep2, 65536, 16384); err != nil {
		t.Fatalf("large window summary failed: %v", err)
	}
	if len(lm2.calls) != 1 || lm2.calls[0].MaxOutputTokens == nil || *lm2.calls[0].MaxOutputTokens != 16384 {
		t.Fatalf("expected MaxOutputTokens=16384, got %+v", lm2.calls)
	}
}
