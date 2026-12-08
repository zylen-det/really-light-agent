package engine

// This file ports Pi's context compaction algorithm
// (@earendil-works/pi-coding-agent core/compaction).  The cut-point selection,
// summarization prompts, serialization, and file-operation tracking intentionally
// follow Pi rather than the previous half-context heuristic.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"charm.land/fantasy"
)

const (
	// Pi's DEFAULT_COMPACTION_SETTINGS.
	defaultCompactionReserveTokens    = int64(16384)
	defaultCompactionKeepRecentTokens = int64(20000)

	// Pi treats an image as this many characters when estimating tokens.
	estimatedImageChars = 4800

	// Maximum characters for a tool result in a serialized summary.
	summaryToolResultMaxChars = 2000
)

const contextSummaryMarker = "[context-summary digest="

const summarizationSystemPrompt = `You are a context summarization assistant. Your task is to read a conversation between a user and an AI assistant, then produce a structured summary following the exact format specified.

Do NOT continue the conversation. Do NOT respond to any questions in the conversation. ONLY output the structured summary.`

const summarizationPrompt = `The messages above are a conversation to summarize. Create a structured context checkpoint summary that another LLM will use to continue the work.

Use this EXACT format:

## Goal
[What is the user trying to accomplish? Can be multiple items if the session covers different tasks.]

## Constraints & Preferences
- [Any constraints, preferences, or requirements mentioned by user]
- [Or "(none)" if none were mentioned]

## Progress
### Done
- [x] [Completed tasks/changes]

### In Progress
- [ ] [Current work]

### Blocked
- [Issues preventing progress, if any]

## Key Decisions
- **[Decision]**: [Brief rationale]

## Next Steps
1. [Ordered list of what should happen next]

## Critical Context
- [Any data, examples, or references needed to continue]
- [Or "(none)" if not applicable]

Keep each section concise. Preserve exact file paths, function names, and error messages.`

const updateSummarizationInstructions = `Update the existing structured summary with new information. RULES:
- PRESERVE all existing information from the previous summary
- ADD new progress, decisions, and context from the new messages
- UPDATE the Progress section: move items from "In Progress" to "Done" when completed
- UPDATE "Next Steps" based on what was accomplished
- PRESERVE exact file paths, function names, and error messages
- If something is no longer relevant, you may remove it

Use this EXACT format:

## Goal
[Preserve existing goals, add new ones if the task expanded]

## Constraints & Preferences
- [Preserve existing, add new ones discovered]

## Progress
### Done
- [x] [Include previously done items AND newly completed items]

### In Progress
- [ ] [Current work - update based on progress]

### Blocked
- [Current blockers - remove if resolved]

## Key Decisions
- **[Decision]**: [Brief rationale] (preserve all previous, add new)

## Next Steps
1. [Update based on current state]

## Critical Context
- [Preserve important context, add new if needed]

Keep each section concise. Preserve exact file paths, function names, and error messages.`

const updateSummarizationPrompt = `The messages above are NEW conversation messages to incorporate into the existing summary provided in <previous-summary> tags.

` + updateSummarizationInstructions

const turnPrefixSummarizationPrompt = `The messages above are earlier context from an ongoing conversation. Later messages are stored separately and do not need to be reconstructed.

Create a concise checkpoint of the user's request and the progress shown above. This checkpoint will be placed before the later messages so the conversation can continue with the necessary context.

## Original Request
[What did the user ask for?]

## Progress So Far
- [Key decisions and work completed in these messages]

## Context Needed to Continue
- [Information from these messages needed to understand the later work]

Only summarize information explicitly present above. Do not infer or recreate later messages.`

// compactionPreparation mirrors Pi's CompactionPreparation: the cut point and
// the pieces of conversation that must be summarized before it.
type compactionPreparation struct {
	firstKept           int
	messagesToSummarize []fantasy.Message
	turnPrefixMessages  []fantasy.Message
	split               bool
	previousSummary     string
	fileOps             *fileOps
}

func (p *compactionPreparation) material() string {
	all := make([]fantasy.Message, 0, len(p.messagesToSummarize)+len(p.turnPrefixMessages))
	all = append(all, p.messagesToSummarize...)
	all = append(all, p.turnPrefixMessages...)
	return serializeConversation(all)
}

// estimateTokens mirrors Pi's estimateTokens: characters / 4, with images
// treated as a fixed-size block. Thinking is included for assistant messages,
// matching Pi's estimator.
func estimateTokens(msg fantasy.Message) int64 {
	var chars int
	for _, part := range msg.Content {
		switch x := part.(type) {
		case fantasy.TextPart:
			chars += len(x.Text)
		case fantasy.ReasoningPart:
			chars += len(x.Text)
		case fantasy.ToolCallPart:
			chars += len(x.ToolName) + len(x.Input)
		case fantasy.ToolResultPart:
			chars += len(toolResultText(x))
		case fantasy.FilePart:
			chars += estimatedImageChars
		}
	}
	return int64((chars + 3) / 4)
}

func estimateMessagesTokens(msgs []fantasy.Message) int64 {
	var total int64
	for _, msg := range msgs {
		total += estimateTokens(msg)
	}
	return total
}

func toolResultText(part fantasy.ToolResultPart) string {
	switch out := part.Output.(type) {
	case fantasy.ToolResultOutputContentText:
		return out.Text
	case fantasy.ToolResultOutputContentError:
		if out.Error != nil {
			return out.Error.Error()
		}
	case fantasy.ToolResultOutputContentMedia:
		return out.Text
	}
	return ""
}

func isCompactionCutPoint(msg fantasy.Message) bool {
	return msg.Role == fantasy.MessageRoleUser || msg.Role == fantasy.MessageRoleAssistant
}

func isTurnStart(msg fantasy.Message) bool {
	return msg.Role == fantasy.MessageRoleUser
}

type compactionCut struct {
	firstKept int
	turnStart int
	split     bool
}

// findCompactionCut is Pi's findCutPoint over the model-visible message
// sequence: walk backwards accumulating estimated message sizes, stop at
// keepRecentTokens, and cut at a user or assistant message (never a tool
// result).  When the cut lands on an assistant message the turn is split and
// its user-message prefix is summarized separately.
func findCompactionCut(msgs []fantasy.Message, start, end int, keepRecentTokens int64) compactionCut {
	cutPoints := make([]int, 0, end-start)
	for i := start; i < end; i++ {
		if isCompactionCutPoint(msgs[i]) {
			cutPoints = append(cutPoints, i)
		}
	}
	if len(cutPoints) == 0 {
		return compactionCut{firstKept: start, turnStart: -1}
	}
	var accumulated int64
	cutIndex := cutPoints[0]
	for i := end - 1; i >= start; i-- {
		tokens := estimateTokens(msgs[i])
		if tokens == 0 {
			continue
		}
		accumulated += tokens
		if accumulated >= keepRecentTokens {
			cutIndex = cutPoints[len(cutPoints)-1]
			for _, candidate := range cutPoints {
				if candidate >= i {
					cutIndex = candidate
					break
				}
			}
			break
		}
	}
	return cutAt(msgs, start, cutIndex)
}

func cutAt(msgs []fantasy.Message, start, index int) compactionCut {
	startsTurn := isTurnStart(msgs[index])
	turnStart := -1
	if !startsTurn {
		for i := index; i >= start; i-- {
			if isTurnStart(msgs[i]) {
				turnStart = i
				break
			}
		}
	}
	return compactionCut{firstKept: index, turnStart: turnStart, split: !startsTurn && turnStart != -1}
}

func buildCompactionPreparation(msgs []fantasy.Message, start int, cut compactionCut, previousSummary string) (*compactionPreparation, bool) {
	historyEnd := cut.firstKept
	if cut.split {
		historyEnd = cut.turnStart
	}
	if historyEnd < start {
		historyEnd = start
	}
	summarize := conversationMessages(msgs[start:historyEnd])
	var prefix []fantasy.Message
	if cut.split && cut.turnStart >= start && cut.firstKept > cut.turnStart {
		prefix = conversationMessages(msgs[cut.turnStart:cut.firstKept])
	}
	if len(summarize) == 0 && len(prefix) == 0 {
		return nil, false
	}
	ops := newFileOps()
	for _, msg := range summarize {
		ops.extract(msg)
	}
	for _, msg := range prefix {
		ops.extract(msg)
	}
	ops.merge(parseFileOperations(previousSummary))
	return &compactionPreparation{
		firstKept:           cut.firstKept,
		messagesToSummarize: summarize,
		turnPrefixMessages:  prefix,
		split:               cut.split,
		previousSummary:     previousSummary,
		fileOps:             ops,
	}, true
}

// prepareCompaction port of Pi's prepareCompaction.  The fallback advances to
// the next valid cut point when provider usage says the context is full but
// the visible messages themselves no longer reach keepRecentTokens.  This
// happens when the system prompt or tool schemas dominate the context; Pi
// would return "nothing to compact", leaving an auto-compaction loop stuck.
func prepareCompaction(msgs []fantasy.Message, start int, keepRecentTokens int64, previousSummary string) (*compactionPreparation, bool) {
	if start < 0 {
		start = 0
	}
	if start >= len(msgs) {
		return nil, false
	}
	cut := findCompactionCut(msgs, start, len(msgs), keepRecentTokens)
	if preparation, ok := buildCompactionPreparation(msgs, start, cut, previousSummary); ok {
		return preparation, true
	}
	for i := cut.firstKept + 1; i < len(msgs); i++ {
		if !isCompactionCutPoint(msgs[i]) {
			continue
		}
		next := cutAt(msgs, start, i)
		if preparation, ok := buildCompactionPreparation(msgs, start, next, previousSummary); ok {
			return preparation, true
		}
	}
	return nil, false
}

func conversationMessages(msgs []fantasy.Message) []fantasy.Message {
	out := make([]fantasy.Message, 0, len(msgs))
	for _, msg := range msgs {
		if msg.Role == fantasy.MessageRoleSystem {
			continue
		}
		out = append(out, msg)
	}
	return out
}

func contextSummaryBody(text string) (string, bool) {
	if !strings.HasPrefix(text, contextSummaryMarker) {
		return "", false
	}
	i := strings.Index(text, "] ")
	if i < 0 {
		return "", false
	}
	return strings.TrimSpace(text[i+2:]), true
}

func messageText(msg fantasy.Message) string {
	var b strings.Builder
	for _, part := range msg.Content {
		if text, ok := part.(fantasy.TextPart); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}

func truncateForSummary(text string, maxChars int) string {
	if len(text) <= maxChars {
		return text
	}
	truncated := len(text) - maxChars
	head := text[:maxChars]
	for !utf8.ValidString(head) && len(head) > 0 {
		head = head[:len(head)-1]
	}
	return fmt.Sprintf("%s\n\n[... %d more characters truncated]", head, truncated)
}

// serializeConversation mirrors Pi's serializeConversation.  Thinking is
// omitted; tool results are truncated; the resulting text is not a
// conversation the model might try to continue.
func serializeConversation(messages []fantasy.Message) string {
	parts := make([]string, 0, len(messages))
	for _, msg := range messages {
		switch msg.Role {
		case fantasy.MessageRoleUser:
			if content := messageText(msg); content != "" {
				parts = append(parts, "[User]: "+content)
			}
		case fantasy.MessageRoleAssistant:
			var toolCalls []string
			hasText := false
			for _, part := range msg.Content {
				switch x := part.(type) {
				case fantasy.TextPart:
					if x.Text != "" {
						hasText = true
					}
				case fantasy.ToolCallPart:
					toolCalls = append(toolCalls, formatToolCall(x))
				}
			}
			if hasText {
				parts = append(parts, "[Assistant]: "+messageText(msg))
			}
			if len(toolCalls) > 0 {
				parts = append(parts, "[Assistant tool calls]: "+strings.Join(toolCalls, "; "))
			}
		case fantasy.MessageRoleTool:
			var content strings.Builder
			for _, part := range msg.Content {
				if result, ok := part.(fantasy.ToolResultPart); ok {
					if text := toolResultText(result); text != "" {
						content.WriteString(text)
					}
				}
			}
			if content.Len() > 0 {
				parts = append(parts, "[Tool result]: "+truncateForSummary(content.String(), summaryToolResultMaxChars))
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

func formatToolCall(call fantasy.ToolCallPart) string {
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(call.Input), &args); err != nil {
		return call.ToolName + "(" + call.Input + ")"
	}
	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, key+"="+string(args[key]))
	}
	return call.ToolName + "(" + strings.Join(pairs, ", ") + ")"
}

type fileOps struct {
	read, written, edited map[string]struct{}
}

func newFileOps() *fileOps {
	return &fileOps{
		read:    make(map[string]struct{}),
		written: make(map[string]struct{}),
		edited:  make(map[string]struct{}),
	}
}

func (f *fileOps) extract(msg fantasy.Message) {
	if msg.Role != fantasy.MessageRoleAssistant {
		return
	}
	for _, part := range msg.Content {
		call, ok := part.(fantasy.ToolCallPart)
		if !ok {
			continue
		}
		var args struct {
			Path string `json:"path"`
		}
		if json.Unmarshal([]byte(call.Input), &args) != nil || args.Path == "" {
			continue
		}
		switch call.ToolName {
		case "read":
			f.read[args.Path] = struct{}{}
		case "write":
			f.written[args.Path] = struct{}{}
		case "edit":
			f.edited[args.Path] = struct{}{}
		}
	}
}

func (f *fileOps) merge(read, modified []string) {
	for _, path := range read {
		f.read[path] = struct{}{}
	}
	for _, path := range modified {
		f.edited[path] = struct{}{}
	}
}

func (f *fileOps) lists() (readFiles, modifiedFiles []string) {
	modified := make(map[string]struct{}, len(f.edited)+len(f.written))
	for path := range f.edited {
		modified[path] = struct{}{}
	}
	for path := range f.written {
		modified[path] = struct{}{}
	}
	for path := range f.read {
		if _, ok := modified[path]; !ok {
			readFiles = append(readFiles, path)
		}
	}
	for path := range modified {
		modifiedFiles = append(modifiedFiles, path)
	}
	sort.Strings(readFiles)
	sort.Strings(modifiedFiles)
	return readFiles, modifiedFiles
}

func formatFileOperations(readFiles, modifiedFiles []string) string {
	var sections []string
	if len(readFiles) > 0 {
		sections = append(sections, "<read-files>\n"+strings.Join(readFiles, "\n")+"\n</read-files>")
	}
	if len(modifiedFiles) > 0 {
		sections = append(sections, "<modified-files>\n"+strings.Join(modifiedFiles, "\n")+"\n</modified-files>")
	}
	if len(sections) == 0 {
		return ""
	}
	return "\n\n" + strings.Join(sections, "\n\n")
}

func parseFileOperations(summary string) (readFiles, modifiedFiles []string) {
	readFiles = parseFileList(summary, "read-files")
	modifiedFiles = parseFileList(summary, "modified-files")
	return readFiles, modifiedFiles
}

func parseFileList(summary, tag string) []string {
	open := "<" + tag + ">"
	close := "</" + tag + ">"
	start := strings.Index(summary, open)
	if start < 0 {
		return nil
	}
	start += len(open)
	end := strings.Index(summary[start:], close)
	if end < 0 {
		return nil
	}
	var files []string
	for _, line := range strings.Split(summary[start:start+end], "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files = append(files, line)
		}
	}
	return files
}

// completeSummary performs one one-shot summarization call with Pi's system
// prompt and failure checks.
func completeSummary(ctx context.Context, lm fantasy.LanguageModel, promptText string) (string, error) {
	response, err := lm.Generate(ctx, fantasy.Call{Prompt: fantasy.Prompt{
		{Role: fantasy.MessageRoleSystem, Content: []fantasy.MessagePart{fantasy.TextPart{Text: summarizationSystemPrompt}}},
		{Role: fantasy.MessageRoleUser, Content: []fantasy.MessagePart{fantasy.TextPart{Text: promptText}}},
	}})
	if err != nil {
		return "", err
	}
	if response.FinishReason == fantasy.FinishReasonError {
		return "", errors.New("summarization failed")
	}
	if response.FinishReason == fantasy.FinishReasonLength {
		return "", errors.New("summarization failed: generation hit the token cap and the summary is incomplete")
	}
	if len(response.Content.ToolCalls()) > 0 {
		return "", errors.New("summarization attempted to call a tool")
	}
	text := strings.TrimSpace(response.Content.Text())
	if text == "" {
		return "", errors.New("summarization returned an empty summary")
	}
	return text, nil
}

func generateSummary(ctx context.Context, lm fantasy.LanguageModel, messages []fantasy.Message, previousSummary, customInstructions string) (string, error) {
	basePrompt := summarizationPrompt
	if previousSummary != "" {
		basePrompt = updateSummarizationPrompt
	}
	if customInstructions != "" {
		basePrompt += "\n\nAdditional focus: " + customInstructions
	}
	var prompt strings.Builder
	prompt.WriteString("<conversation>\n")
	prompt.WriteString(serializeConversation(messages))
	prompt.WriteString("\n</conversation>\n\n")
	if previousSummary != "" {
		prompt.WriteString("<previous-summary>\n")
		prompt.WriteString(previousSummary)
		prompt.WriteString("\n</previous-summary>\n\n")
	}
	prompt.WriteString(basePrompt)
	return completeSummary(ctx, lm, prompt.String())
}

func generateTurnPrefixSummary(ctx context.Context, lm fantasy.LanguageModel, messages []fantasy.Message) (string, error) {
	var prompt strings.Builder
	prompt.WriteString("# Conversation\n")
	prompt.WriteString(serializeConversation(messages))
	prompt.WriteString("\n\n# Instructions\n")
	prompt.WriteString(turnPrefixSummarizationPrompt)
	return completeSummary(ctx, lm, prompt.String())
}

// generateCompactionSummary is Pi's compact(): generate history and split-turn
// summaries, merge them, then append the read/modified file lists.
func generateCompactionSummary(ctx context.Context, lm fantasy.LanguageModel, preparation *compactionPreparation) (string, error) {
	var summary string
	if preparation.split && len(preparation.turnPrefixMessages) > 0 {
		historyText := preparation.previousSummary
		if strings.TrimSpace(historyText) == "" {
			historyText = "No prior history."
		}
		if len(preparation.messagesToSummarize) > 0 {
			text, err := generateSummary(ctx, lm, preparation.messagesToSummarize, preparation.previousSummary, "")
			if err != nil {
				return "", err
			}
			historyText = text
		}
		turnPrefix, err := generateTurnPrefixSummary(ctx, lm, preparation.turnPrefixMessages)
		if err != nil {
			return "", err
		}
		summary = historyText + "\n\n---\n\n**Turn Context (split turn):**\n\n" + turnPrefix
	} else {
		text, err := generateSummary(ctx, lm, preparation.messagesToSummarize, preparation.previousSummary, "")
		if err != nil {
			return "", err
		}
		summary = text
	}
	readFiles, modifiedFiles := preparation.fileOps.lists()
	return summary + formatFileOperations(readFiles, modifiedFiles), nil
}
