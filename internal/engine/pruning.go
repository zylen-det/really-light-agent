package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

type prunePolicy struct {
	cache    *session.PromptCache
	ttl      time.Duration
	lookback int
	bound    bool
}

// TTL is an idle-time heuristic, not an assertion that a provider hit its cache.
// A negative override disables the warm guard for uncached endpoints.
func newPrunePolicy(provider, protocol string, m ModelInfo, req session.Request) prunePolicy {
	c := req.PromptCache
	if c == nil {
		c = &session.PromptCache{}
	}
	if c.Model != req.Model {
		*c = session.PromptCache{Model: req.Model}
	}
	p := prunePolicy{cache: c, bound: m.PrefixBinding, lookback: m.CacheLookback}
	switch {
	case provider == "anthropic" || protocol == "anthropic":
		p.ttl = 5 * time.Minute
		if p.lookback == 0 {
			p.lookback = 20
		}
		p.bound = p.bound || (req.Reasoning != "" && req.Reasoning != "off")
	case provider == "openai" || provider == "codex" || protocol == "openai":
		p.ttl = time.Hour
	case provider == "gemini" || protocol == "gemini":
		p.ttl = 5 * time.Minute
	}
	if m.CacheTTLSeconds != 0 {
		p.ttl = time.Duration(m.CacheTTLSeconds) * time.Second
	}
	return p
}

type pruneCandidate struct {
	i, j   int
	size   int64
	marker string
}

func protectedCall(c fantasy.ToolCallPart) bool {
	switch c.ToolName {
	case "skill", "question", "todos", "agent", "agentic_fetch", "crush_info":
		return true
	case "read":
		var v struct{ Path string }
		_ = json.Unmarshal([]byte(c.Input), &v)
		return strings.HasPrefix(v.Path, "skill://") || strings.HasPrefix(v.Path, "xd://skills/")
	}
	return false
}

func pruneMarker(text string, tokens int64) string {
	marker := fmt.Sprintf("[Output truncated - ~%d tokens]", tokens)
	if _, tail, found := strings.Cut(text, "full output: "); found {
		if fields := strings.Fields(tail); len(fields) > 0 {
			marker += " full output: " + fields[0]
		}
	}
	return marker
}

// OMP's warm-cache guard limits the prefix rewrite to an 8k suffix.
// Count Fantasy content parts as an approximation of provider blocks.
func (p prunePolicy) allowsRewrite(warm bool, suffix int64, blocks int) bool {
	return !warm || (!p.bound && suffix <= 8000 && (p.lookback <= 0 || blocks < p.lookback))
}

// Select stale text only. Count the cache suffix across ALL message parts,
// including ordinary chat and images. Reapply prior decisions even when the
// prefix is warm so an old result never oscillates between full and pruned.
func (p prunePolicy) prune(msgs []fantasy.Message, seqs []uint64, window, used int64, now time.Time) []fantasy.Message {
	if window <= 0 || (used*5 < window*3 && len(p.cache.Pruned) == 0) {
		return msgs
	}
	warm := p.ttl > 0 && !p.cache.LastRequest.IsZero() && now.Sub(p.cache.LastRequest) < p.ttl
	protect := min(int64(40000), max(int64(2048), tailBudget(window)/2))
	minimum := max(int64(2048), protect/2)
	protected := map[string]bool{}
	for _, m := range msgs {
		for _, part := range m.Content {
			if c, ok := part.(fantasy.ToolCallPart); ok && protectedCall(c) {
				protected[c.ToolCallID] = true
			}
		}
	}
	var prior, eligible []pruneCandidate
	var recent, suffix, savings, restored int64
	turns, blocks := 0, 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role == fantasy.MessageRoleUser {
			turns++
		}
		for j := len(m.Content) - 1; j >= 0; j-- {
			cost := estimateTokens(fantasy.Message{Content: m.Content[j : j+1]})
			allowed := p.allowsRewrite(warm, suffix, blocks)
			suffix += cost
			blocks++
			result, ok := m.Content[j].(fantasy.ToolResultPart)
			if !ok || protected[result.ToolCallID] {
				continue
			}
			output, text := result.Output.(fantasy.ToolResultOutputContentText)
			if !text || len(output.Text) < 200 || strings.HasPrefix(output.Text, "[Output truncated - ~") {
				continue
			}

			old := i < len(seqs) && seqs[i] != 0 && p.cache.Pruned[seqs[i]]
			if !old {
				if turns < 2 {
					continue
				}
				recent += cost
				if recent-cost < protect || !allowed {
					continue
				}
			}
			marker := pruneMarker(output.Text, cost)
			c := pruneCandidate{i, j, cost - int64((len(marker)+3)/4), marker}
			if old {
				prior = append(prior, c)
				suffix -= c.size
				restored += c.size
			} else if c.size > 0 {
				eligible = append(eligible, c)
				savings += c.size
			}
		}
	}
	// Advance the oldest eligible prefix in minimum-reclaim batches.
	remaining := savings / minimum * minimum
	if (used-restored)*5 < window*3 {
		remaining = 0
	}
	for k := len(eligible) - 1; k >= 0 && remaining > 0; k-- {
		c := eligible[k]
		prior = append(prior, c)
		remaining -= c.size
		if c.i < len(seqs) && seqs[c.i] != 0 {
			if p.cache.Pruned == nil {
				p.cache.Pruned = map[uint64]bool{}
			}
			p.cache.Pruned[seqs[c.i]] = true
		}
	}
	if len(prior) == 0 {
		return msgs
	}
	out := append([]fantasy.Message(nil), msgs...)
	for _, c := range prior {
		parts := append([]fantasy.MessagePart(nil), out[c.i].Content...)
		result := parts[c.j].(fantasy.ToolResultPart)
		result.Output = fantasy.ToolResultOutputContentText{Text: c.marker}
		parts[c.j] = result
		out[c.i].Content = parts
	}
	return out
}
