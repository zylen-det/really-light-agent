package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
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
func newPrunePolicy(provider, protocol, baseURL string, m ModelInfo, req session.Request) prunePolicy {
	c := req.PromptCache
	if c == nil {
		c = &session.PromptCache{}
	}
	if c.Model != req.Model {
		*c = session.PromptCache{Model: req.Model}
	}
	p := prunePolicy{cache: c, bound: m.PrefixBinding, lookback: m.CacheLookback}
	switch resolveProtocol(provider, protocol, baseURL) {
	case "anthropic":
		p.ttl = 5 * time.Minute
		if p.lookback == 0 {
			p.lookback = 20
		}
		p.bound = p.bound || (req.Reasoning != "" && req.Reasoning != "off")
	}
	if m.CacheTTLSeconds != 0 {
		p.ttl = time.Duration(m.CacheTTLSeconds) * time.Second
	}
	return p
}

type pruneCandidate struct {
	i, j   int
	callID string
	size   int64
	marker string
	isErr  bool
}

type readSpan struct {
	callID string
	start  int
	end    int
	bytes  bool
	offset int64
	limit  int
	dirty  bool
}

func protectedCall(c fantasy.ToolCallPart) bool {
	switch c.ToolName {
	case "skill", "question", "todos", "agent", "agentic_fetch", "crush_info":
		return true
	case "read":
		var v struct{ Path string }
		_ = json.Unmarshal([]byte(c.Input), &v)
		return strings.HasPrefix(v.Path, "skill://")
	}
	return false
}

func isPrunedToolOutput(text string) bool {
	return strings.HasPrefix(text, "[Output truncated - ~") || strings.HasPrefix(text, "[Superseded - ~")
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

func supersededMarker(path string, tokens int64) string {
	return fmt.Sprintf("[Superseded - ~%d tokens; %s]", tokens, path)
}

func readCovers(newer, older readSpan) bool {
	if newer.bytes != older.bytes {
		return false
	}
	if !newer.bytes {
		nStart, nEnd := newer.start, newer.end
		oStart, oEnd := older.start, older.end
		if nStart <= 1 && nEnd == 0 {
			return true
		}
		if oStart < 1 {
			oStart = 1
		}
		if nStart < 1 {
			nStart = 1
		}
		return oStart >= nStart && (nEnd == 0 || (oEnd > 0 && oEnd <= nEnd))
	}
	if newer.offset > older.offset {
		return false
	}
	if newer.limit <= 0 {
		return true
	}
	if older.limit <= 0 {
		return false
	}
	return newer.offset+int64(newer.limit) >= older.offset+int64(older.limit)
}

// supersededToolResults scans messages chronologically and returns ToolCallIDs
// of earlier read outputs that were invalidated by a later read, edit, or write
// on the same file path.
func supersededToolResults(msgs []fantasy.Message) map[string]string {
	calls := make(map[string]fantasy.ToolCallPart)
	activeReads := make(map[string][]readSpan)
	superseded := make(map[string]string)

	for _, m := range msgs {
		for _, part := range m.Content {
			if c, ok := part.(fantasy.ToolCallPart); ok {
				calls[c.ToolCallID] = c
				continue
			}
			result, ok := part.(fantasy.ToolResultPart)
			if !ok {
				continue
			}
			// Failed tool calls must not supersede prior valid reads.
			output, isText := result.Output.(fantasy.ToolResultOutputContentText)
			if !isText {
				continue
			}
			call, ok := calls[result.ToolCallID]
			if !ok || protectedCall(call) {
				continue
			}
			switch call.ToolName {
			case "read":
				if isPrunedToolOutput(output.Text) {
					continue
				}
				var in struct {
					Path       string `json:"path"`
					Offset     int    `json:"offset"`
					Limit      int    `json:"limit"`
					Start      int    `json:"start"`
					End        int    `json:"end"`
					ByteOffset *int64 `json:"byte_offset"`
					ByteLimit  int    `json:"byte_limit"`
				}
				if json.Unmarshal([]byte(call.Input), &in) != nil || in.Path == "" {
					continue
				}
				start, end := in.Start, in.End
				if start == 0 && end == 0 && (in.Offset > 0 || in.Limit > 0) {
					start = max(1, in.Offset)
					if in.Limit > 0 {
						end = start + in.Limit - 1
					}
				}
				path := filepath.Clean(in.Path)
				span := readSpan{
					callID: result.ToolCallID,
					start:  start,
					end:    end,
					bytes:  in.ByteOffset != nil,
					limit:  in.ByteLimit,
				}
				if in.ByteOffset != nil {
					span.offset = *in.ByteOffset
				}
				var kept []readSpan
				for _, old := range activeReads[path] {
					if old.dirty || readCovers(span, old) {
						superseded[old.callID] = path
					} else {
						kept = append(kept, old)
					}
				}
				activeReads[path] = append(kept, span)
			case "write":
				var in struct {
					Path string `json:"path"`
				}
				if json.Unmarshal([]byte(call.Input), &in) != nil || in.Path == "" {
					continue
				}
				path := filepath.Clean(in.Path)
				for _, old := range activeReads[path] {
					superseded[old.callID] = path
				}
				delete(activeReads, path)
			case "edit":
				var in struct {
					Path string `json:"path"`
				}
				if json.Unmarshal([]byte(call.Input), &in) != nil || in.Path == "" {
					continue
				}
				path := filepath.Clean(in.Path)
				reads := activeReads[path]
				for idx := range reads {
					reads[idx].dirty = true
				}
				activeReads[path] = reads
			}
		}
	}
	return superseded
}

// OMP's warm-cache guard limits the prefix rewrite to an 8k suffix.
// Count Fantasy content parts as an approximation of provider blocks.
func (p prunePolicy) allowsRewrite(warm bool, suffix int64, blocks int) bool {
	return !warm || (!p.bound && suffix <= 8000 && (p.lookback <= 0 || blocks < p.lookback))
}

func toolResultTextAndErr(out fantasy.ToolResultOutputContent) (text string, isErr bool, ok bool) {
	switch v := out.(type) {
	case fantasy.ToolResultOutputContentText:
		return v.Text, false, true
	case fantasy.ToolResultOutputContentError:
		if v.Error != nil {
			return v.Error.Error(), true, true
		}
	}
	return "", false, false
}

// Select superseded reads and stale tool results. Count the cache suffix across
// ALL message parts, including ordinary chat and images. Reapply prior decisions
// even when the prefix is warm so an old result never oscillates.
func (p prunePolicy) prune(msgs []fantasy.Message, seqs []uint64, window, used int64, now time.Time) []fantasy.Message {
	if window <= 0 {
		return msgs
	}
	ttlWarm := p.ttl == 0 || (p.ttl > 0 && !p.cache.LastRequest.IsZero() && now.Sub(p.cache.LastRequest) < p.ttl)
	warm := ttlWarm && (!p.cache.LastCacheKnown || p.cache.LastCacheHit)
	overThreshold := used*5 >= window*3
	highPressure := used*4 >= window*3
	superseded := supersededToolResults(msgs)
	hasPrior := len(p.cache.Pruned) > 0 || len(p.cache.PrunedCalls) > 0
	if !overThreshold && !hasPrior && (warm || len(superseded) == 0) {
		return msgs
	}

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

	var prior, supCandidates, eligible []pruneCandidate
	var recent, suffix, savings, restored, supReclaimed int64
	turns, blocks := 0, 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role == fantasy.MessageRoleUser {
			turns++
		}
		for j := len(m.Content) - 1; j >= 0; j-- {
			cost := estimateTokens(fantasy.Message{Content: m.Content[j : j+1]})
			allowed := p.allowsRewrite(warm, suffix, blocks) || (!p.bound && highPressure)
			suffix += cost
			blocks++
			result, ok := m.Content[j].(fantasy.ToolResultPart)
			if !ok || protected[result.ToolCallID] {
				continue
			}
			text, isErr, ok := toolResultTextAndErr(result.Output)
			if !ok || len(text) < 200 || isPrunedToolOutput(text) {
				continue
			}

			seq := uint64(0)
			if i < len(seqs) {
				seq = seqs[i]
			}
			old := (seq != 0 && p.cache.Pruned[seq]) || (result.ToolCallID != "" && p.cache.PrunedCalls[result.ToolCallID])
			supPath, isSup := superseded[result.ToolCallID]
			if isSup && isErr {
				isSup = false
			}

			marker := pruneMarker(text, cost)
			if isSup {
				marker = supersededMarker(supPath, cost)
			}
			c := pruneCandidate{i, j, result.ToolCallID, cost - int64((len(marker)+3)/4), marker, isErr}
			if old {
				prior = append(prior, c)
				suffix -= c.size
				restored += c.size
				continue
			}
			if isSup {
				if allowed && c.size > 0 {
					supCandidates = append(supCandidates, c)
				}
				continue
			}
			if turns < 2 {
				continue
			}
			recent += cost
			if recent-cost < protect || !allowed || !overThreshold {
				continue
			}
			if c.size > 0 {
				eligible = append(eligible, c)
				savings += c.size
			}
		}
	}

	record := func(c pruneCandidate) {
		if c.i < len(seqs) && seqs[c.i] != 0 {
			if p.cache.Pruned == nil {
				p.cache.Pruned = map[uint64]bool{}
			}
			p.cache.Pruned[seqs[c.i]] = true
		} else if c.callID != "" {
			if p.cache.PrunedCalls == nil {
				p.cache.PrunedCalls = map[string]bool{}
			}
			p.cache.PrunedCalls[c.callID] = true
		}
	}

	// Prune superseded reads first (oldest to newest).
	if !warm || overThreshold {
		for k := len(supCandidates) - 1; k >= 0; k-- {
			c := supCandidates[k]
			prior = append(prior, c)
			supReclaimed += c.size
			record(c)
		}
	}

	// Advance the oldest eligible prefix in minimum-reclaim batches if still at/above 60%.
	remaining := savings / minimum * minimum
	if (used-restored-supReclaimed)*5 < window*3 {
		remaining = 0
	}
	for k := len(eligible) - 1; k >= 0 && remaining > 0; k-- {
		c := eligible[k]
		prior = append(prior, c)
		remaining -= c.size
		record(c)
	}
	if len(prior) == 0 {
		return msgs
	}
	out := append([]fantasy.Message(nil), msgs...)
	for _, c := range prior {
		parts := append([]fantasy.MessagePart(nil), out[c.i].Content...)
		result := parts[c.j].(fantasy.ToolResultPart)
		if c.isErr {
			result.Output = fantasy.ToolResultOutputContentError{Error: errors.New(c.marker)}
		} else {
			result.Output = fantasy.ToolResultOutputContentText{Text: c.marker}
		}
		parts[c.j] = result
		out[c.i].Content = parts
	}
	return out
}
