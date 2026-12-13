package engine

import (
	"context"
	"errors"
	"strings"
	"time"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

// stepCompaction keeps its cut in the original Fantasy message sequence:
// Fantasy rebuilds that sequence before each tool step.
type stepCompaction struct {
	cut, instructions, maxChars int
	window, maxOutput           int64
	summary                     string
	lastUsed                    int64
	lastSize                    int64
	initialSeqs                 []uint64
}

func (c *stepCompaction) view(raw []fantasy.Message) []fantasy.Message {
	if c.cut > len(raw) {
		return raw
	}
	out := make([]fantasy.Message, 0, len(raw)-c.cut+1)
	if c.summary != "" {
		out = append(out, raw[:c.instructions]...)
		out = append(out, fantasy.NewSystemMessage(c.summary))
	}
	return append(out, raw[c.cut:]...)
}

func (c *stepCompaction) usage(msgs []fantasy.Message) int64 {
	return estimateMessagesTokens(msgs) + max(int64(0), c.lastUsed-c.lastSize)
}

// PrepareStep receives the original transcript on every tool iteration.
// Keep the offset in that sequence even as the model view shrinks.
func (c *stepCompaction) prepare(ctx context.Context, lm fantasy.LanguageModel, raw, steers []fantasy.Message, policy prunePolicy, emit func(session.Event)) ([]fantasy.Message, error) {
	view := append(c.view(raw), steers...)
	used := c.usage(view)
	prefix := 0
	if c.summary != "" {
		prefix = c.instructions + 1
	}
	previousCut := c.cut
	seqs := c.initialSeqs[min(c.cut, len(c.initialSeqs)):]
	if c.window > 0 && (used*5 >= c.window*3 || len(policy.cache.Pruned) > 0) {
		// Include steering in the suffix cost and recent-turn boundary.
		pruned := policy.prune(view[prefix:], seqs, c.window, used, time.Now())
		copy(view[prefix:], pruned)
		used = c.usage(view)
	}
	limit := c.maxChars
	if c.window == 0 && limit <= 0 {
		limit = 120000
	}
	if (c.window > 0 && used >= contextInputBudget(c.window, c.maxOutput)) || (limit > 0 && used*4 > int64(limit)) {
		// Summarize original evidence, including the contents behind prune markers.
		compacted, err := c.compact(ctx, lm, raw, emit)
		if err != nil {
			return nil, err
		}
		if compacted {
			// The checkpoint replaces the prefix. Retain only decisions in its tail.
			for _, seq := range c.initialSeqs[:min(c.cut, len(c.initialSeqs))] {
				delete(policy.cache.Pruned, seq)
			}
			tail := view[prefix+c.cut-previousCut:]
			view = append(c.view(raw[:c.cut]), tail...)
			used = c.usage(view)
		}
		if c.window > 0 && used >= c.window {
			return nil, errors.New("context still exceeds the model window after compaction")
		}
	}
	c.lastSize = estimateMessagesTokens(view)
	return view, nil
}

// Crush reserves 20% on small windows and 20k above 200k. A large
// advertised output limit may raise the reserve to at most one quarter.
func contextInputBudget(window, output int64) int64 {
	if window <= 0 {
		return 0
	}
	reserve := (window + 4) / 5
	if window > 200000 {
		reserve = 20000
	}
	return window - max(reserve, min(output, window/4))
}

func tailBudget(window int64) int64 {
	if window <= 0 {
		return defaultCompactionKeepRecentTokens
	}
	return max(int64(4096), window*15/100)
}

func (c *stepCompaction) compact(ctx context.Context, lm fantasy.LanguageModel, raw []fantasy.Message, emit func(session.Event)) (bool, error) {
	if c.cut >= len(raw) {
		return false, nil
	}
	start := c.cut
	previousSummary, _ := contextSummaryBody(c.summary)
	if start == 0 {
		for start < len(raw) && raw[start].Role == fantasy.MessageRoleSystem {
			if body, ok := contextSummaryBody(messageText(raw[start])); ok {
				previousSummary = body
				start++
				break
			}
			start++
			c.instructions = start
		}
	}
	if start >= len(raw) {
		return false, nil
	}
	preparation, ok := prepareCompaction(raw, start, tailBudget(c.window), previousSummary)
	if !ok {
		return false, nil
	}
	emit(session.Event{Type: "status", Text: "Compacting context…"})
	summary, err := generateCompactionSummary(ctx, lm, preparation, c.window, c.maxOutput)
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
	coverage := session.CheckpointCoverage{CoveredSeq: covered}
	for i := max(start, len(c.initialSeqs)); i < c.cut; i++ {
		for _, part := range raw[i].Content {
			if result, ok := part.(fantasy.ToolResultPart); ok && result.ToolCallID != "" {
				if coverage.Tools == nil {
					coverage.Tools = map[string]bool{}
				}
				coverage.Tools[result.ToolCallID] = true
			}
		}
	}
	emit(session.Event{Type: "summary", Text: text, Data: mustJSON(coverage)})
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
	return completeSummary(ctx, model, prompt.String(), nil)
}
