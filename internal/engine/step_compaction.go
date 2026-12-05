package engine

import (
	"context"
	"fmt"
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
	lastSize    int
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

func (c *stepCompaction) needsCompaction(msgs []fantasy.Message, contextMax, maxOutput int64) bool {
	if contextMax <= 0 {
		return false
	}
	limit := contextInputBudget(contextMax, maxOutput)
	size := messageChars(msgs)
	estimate := int64((size + 3) / 4)
	if c.lastUsed > 0 {
		delta := size - c.lastSize
		// A shrinking prompt should not retain the old token usage indefinitely.
		observed := c.lastUsed + int64(delta/4)
		if observed > estimate {
			estimate = observed
		}
	}
	return estimate >= limit
}

func contextInputBudget(contextMax, maxOutput int64) int64 {
	if contextMax <= 0 {
		return 0
	}
	reserve := contextMax * 15 / 100
	if reserve < 4000 {
		reserve = 4000
	}
	if maxOutput > reserve {
		reserve = maxOutput
	}
	if reserve > contextMax/2 {
		reserve = contextMax / 2
	}
	return contextMax - reserve
}

// compact removes only complete message groups before the most recent tool
// exchange, so the next request retains its call/result pairs.
func (c *stepCompaction) compact(ctx context.Context, lm fantasy.LanguageModel, raw []fantasy.Message, req session.Request, steers []fantasy.Message, emit func(session.Event)) (bool, error) {
	if c.cut >= len(raw) {
		return false, nil
	}
	end := len(raw) - 1
	for end > c.cut && raw[end].Role == fantasy.MessageRoleTool {
		end--
	}
	// The last assistant message and trailing tool results are protected.
	if end <= c.cut {
		return false, nil
	}
	total := messageChars(raw[c.cut:end])
	target := total / 2
	cut := c.cut
	removed := 0
	for cut < end {
		removed += messageChars(raw[cut : cut+1])
		cut++
		// Never leave tool results without their assistant call.
		if cut < end && raw[cut].Role == fantasy.MessageRoleTool {
			continue
		}
		if removed >= target {
			break
		}
	}
	for cut < end && raw[cut].Role == fantasy.MessageRoleTool {
		cut++
	}
	if cut <= c.cut || cut > end {
		return false, nil
	}
	var dropped strings.Builder
	if c.summary != "" {
		dropped.WriteString(c.summary)
		dropped.WriteString("\n")
	}
	for _, m := range raw[c.cut:cut] {
		fmt.Fprintf(&dropped, "%s: ", m.Role)
		for _, p := range m.Content {
			switch x := p.(type) {
			case fantasy.TextPart:
				dropped.WriteString(x.Text)
			case fantasy.ToolCallPart:
				fmt.Fprintf(&dropped, "tool %s %s", x.ToolName, x.Input)
			case fantasy.ToolResultPart:
				if text, ok := x.Output.(fantasy.ToolResultOutputContentText); ok {
					dropped.WriteString(text.Text)
				}
			}
		}
		dropped.WriteByte('\n')
	}
	requests := append([]session.Message(nil), req.History...)
	requests = append(requests, session.Message{Role: "user", Text: req.Prompt})
	for _, m := range steers {
		for _, part := range m.Content {
			if text, ok := part.(fantasy.TextPart); ok {
				requests = append(requests, session.Message{Role: "user", Text: text.Text})
			}
		}
	}
	prefix := compactUserRequests(requests)
	material := prefix + "\n" + dropped.String()
	emit(session.Event{Type: "status", Text: "Compacting context…"})
	generated, err := summarize(ctx, lm, material)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil || generated == "" {
		fallback := dropped.String()
		if len(fallback) > 8000 {
			fallback = fallback[len(fallback)-8000:]
		}
		generated = "Summary unavailable. Recent retained details:\n" + fallback
	}
	text := "[context-summary digest=" + summaryDigest(material) + "] " + prefix + "\n" + generated
	c.cut, c.summary, c.lastUsed, c.lastSize = cut, text, 0, 0
	var covered uint64
	for _, seq := range c.initialSeqs[:min(cut, len(c.initialSeqs))] {
		if seq > covered {
			covered = seq
		}
	}
	emit(session.Event{Type: "summary", Text: text, Data: mustJSON(map[string]uint64{"covered_seq": covered})})
	return true, nil
}
