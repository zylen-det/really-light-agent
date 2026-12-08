package engine

import (
	"context"
	"strings"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

// stepCompaction keeps its cut in the original Fantasy message sequence:
// Fantasy rebuilds that sequence before each tool step.
type stepCompaction struct {
	cut         int
	summary     string
	lastUsed    int64
	lastSize    int64
	initialSeqs []uint64
}

func (c *stepCompaction) view(raw []fantasy.Message) []fantasy.Message {
	if c.cut > len(raw) {
		return raw
	}
	out := make([]fantasy.Message, 0, len(raw)-c.cut+1)
	if c.summary != "" {
		out = append(out, fantasy.NewSystemMessage(c.summary))
	}
	return append(out, raw[c.cut:]...)
}

// needsCompaction mirrors Pi's shouldCompact: the context estimate is compared
// against the window minus the output reserve, using the last provider usage
// plus the estimated size of messages added since then.
func (c *stepCompaction) needsCompaction(msgs []fantasy.Message, contextMax, maxOutput int64) bool {
	if contextMax <= 0 {
		return false
	}
	limit := contextInputBudget(contextMax, maxOutput)
	estimate := estimateMessagesTokens(msgs)
	if c.lastUsed > 0 {
		observed := c.lastUsed + estimate - c.lastSize
		// A shrinking prompt should not retain the old token usage indefinitely.
		if observed > estimate {
			estimate = observed
		}
	}
	return estimate > limit
}

func contextInputBudget(contextMax, maxOutput int64) int64 {
	if contextMax <= 0 {
		return 0
	}
	// Pi reserves 16k tokens by default. Keep a larger provider-declared output
	// limit safe, and never reserve more than half the window.
	reserve := defaultCompactionReserveTokens
	if maxOutput > reserve {
		reserve = maxOutput
	}
	if reserve > contextMax/2 {
		reserve = contextMax / 2
	}
	return contextMax - reserve
}

// compact ports Pi's prepareCompaction/compact pair to Fantasy's message
// sequence. It summarizes everything before a keepRecentTokens cut point and
// keeps the original messages from that point onward.
func (c *stepCompaction) compact(ctx context.Context, lm fantasy.LanguageModel, raw []fantasy.Message, emit func(session.Event)) (bool, error) {
	if c.cut >= len(raw) {
		return false, nil
	}
	start := c.cut
	previousSummary, _ := contextSummaryBody(c.summary)
	if start == 0 && len(raw) > 0 && raw[0].Role == fantasy.MessageRoleSystem {
		if body, ok := contextSummaryBody(messageText(raw[0])); ok {
			previousSummary = body
			start = 1
		}
	}
	if start >= len(raw) {
		return false, nil
	}
	preparation, ok := prepareCompaction(raw, start, defaultCompactionKeepRecentTokens, previousSummary)
	if !ok {
		return false, nil
	}
	emit(session.Event{Type: "status", Text: "Compacting context…"})
	summary, err := generateCompactionSummary(ctx, lm, preparation)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		return false, err
	}
	material := preparation.material()
	text := contextSummaryMarker + summaryDigest(material) + "] " + summary
	c.cut, c.summary, c.lastUsed, c.lastSize = preparation.firstKept, text, 0, 0
	var covered uint64
	for _, seq := range c.initialSeqs[:min(c.cut, len(c.initialSeqs))] {
		if seq > covered {
			covered = seq
		}
	}
	emit(session.Event{Type: "summary", Text: text, Data: mustJSON(map[string]uint64{"covered_seq": covered})})
	return true, nil
}

// summarize keeps the old helper shape for tests and callers that already have
// serialized conversation material.
func summarize(ctx context.Context, model fantasy.LanguageModel, material string) (string, error) {
	var prompt strings.Builder
	prompt.WriteString("<conversation>\n")
	prompt.WriteString(material)
	prompt.WriteString("\n</conversation>\n\n")
	prompt.WriteString(summarizationPrompt)
	return completeSummary(ctx, model, prompt.String())
}
