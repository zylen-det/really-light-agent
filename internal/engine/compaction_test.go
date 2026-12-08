package engine

import (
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
