package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"

	"charm.land/fantasy"
)

// Usage is deliberately provider-neutral and is safe to expose in events.
//
// Token accounting semantics:
//   - Input: uncached input tokens. When CacheKnown is true, Input excludes
//     CacheRead and CacheWrite (for OpenAI/Codex/Gemini where prompt/input
//     includes cached tokens, Input = max(InputTotal - CacheRead - CacheWrite, 0);
//     for Anthropic, input_tokens is already uncached). When CacheKnown is
//     false, Input equals InputTotal because uncached vs cached cannot be split.
//   - InputTotal: total input/prompt tokens (Input + CacheRead + CacheWrite).
//   - CacheRead: cached / cache-hit input tokens.
//   - CacheWrite: cache-creation input tokens (e.g. Anthropic, OpenRouter).
//   - Output: output tokens (includes Reasoning tokens when the provider reports
//     them inside output/candidates or when disjoint reasoning is folded in).
//   - Reasoning: reasoning / thinking tokens.
//   - Total: total tokens (InputTotal + Output, or provider-reported total).
//   - ContextUsed: prompt/context tokens for this step (equals InputTotal).
//   - *Known flags distinguish an explicit 0 reported by the provider
//     (known=true, value=0) from a field the provider did not report (known=false).
type Usage struct {
	Input          int64   `json:"input,omitempty"`
	InputTotal     int64   `json:"input_total,omitempty"`
	Output         int64   `json:"output,omitempty"`
	Total          int64   `json:"total,omitempty"`
	Reasoning      int64   `json:"reasoning,omitempty"`
	CacheRead      int64   `json:"cache_read,omitempty"`
	CacheWrite     int64   `json:"cache_write,omitempty"`
	TTFTMS         int64   `json:"ttft_ms,omitempty"`
	TPS            float64 `json:"tps,omitempty"`
	ContextUsed    int64   `json:"context_used,omitempty"`
	ContextMax     int64   `json:"context_max,omitempty"`
	InputKnown     bool    `json:"input_known"`
	OutputKnown    bool    `json:"output_known"`
	ReasoningKnown bool    `json:"reasoning_known"`
	CacheKnown     bool    `json:"cache_known"`
	TotalKnown     bool    `json:"total_known"`
}

type usageCaptureKey struct{}

// usageCapture records raw provider usage fields from the HTTP response body
// so we can preserve explicit-zero vs omitted-field semantics that fantasy.Usage
// (plain int64 fields) cannot represent on its own.
type usageCapture struct {
	mu             sync.Mutex
	captured       bool
	input          int64
	inputTotal     int64
	output         int64
	total          int64
	reasoning      int64
	cacheRead      int64
	cacheWrite     int64
	inputKnown     bool
	outputKnown    bool
	reasoningKnown bool
	cacheKnown     bool
	totalKnown     bool
}

func withUsageCapture(ctx context.Context, c *usageCapture) context.Context {
	return context.WithValue(ctx, usageCaptureKey{}, c)
}

func usageCaptureFromContext(ctx context.Context) *usageCapture {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(usageCaptureKey{}).(*usageCapture)
	return c
}

func (c *usageCapture) reset() {
	c.mu.Lock()
	c.captured = false
	c.input = 0
	c.inputTotal = 0
	c.output = 0
	c.total = 0
	c.reasoning = 0
	c.cacheRead = 0
	c.cacheWrite = 0
	c.inputKnown = false
	c.outputKnown = false
	c.reasoningKnown = false
	c.cacheKnown = false
	c.totalKnown = false
	c.mu.Unlock()
}

func (c *usageCapture) snapshot() usageCapture {
	c.mu.Lock()
	defer c.mu.Unlock()
	return usageCapture{
		captured:       c.captured,
		input:          c.input,
		inputTotal:     c.inputTotal,
		output:         c.output,
		total:          c.total,
		reasoning:      c.reasoning,
		cacheRead:      c.cacheRead,
		cacheWrite:     c.cacheWrite,
		inputKnown:     c.inputKnown,
		outputKnown:    c.outputKnown,
		reasoningKnown: c.reasoningKnown,
		cacheKnown:     c.cacheKnown,
		totalKnown:     c.totalKnown,
	}
}

func (c *usageCapture) observePayload(raw []byte) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("[DONE]")) {
		return
	}
	if !bytes.Contains(raw, []byte(`"usage"`)) && !bytes.Contains(raw, []byte(`"usageMetadata"`)) {
		return
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || len(top) == 0 {
		return
	}

	// Google Gemini: top-level usageMetadata.
	if umRaw, ok := top["usageMetadata"]; ok && isJSONObject(umRaw) {
		c.applyGoogleUsage(umRaw)
		return
	}

	// Anthropic streaming: message_start has message.usage; message_delta has top-level usage.
	var evType string
	if tRaw, ok := top["type"]; ok {
		_ = json.Unmarshal(tRaw, &evType)
	}
	if evType == "message_start" {
		if msgRaw, ok := top["message"]; ok && isJSONObject(msgRaw) {
			var msg struct {
				Usage json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(msgRaw, &msg) == nil && isJSONObject(msg.Usage) {
				c.applyAnthropicUsage(msg.Usage)
			}
		}
		return
	}
	if evType == "message_delta" {
		if uRaw, ok := top["usage"]; ok && isJSONObject(uRaw) {
			c.applyAnthropicUsage(uRaw)
		}
		return
	}

	// OpenAI Responses API / Codex: response.completed or response.incomplete.
	if evType == "response.completed" || evType == "response.incomplete" {
		if respRaw, ok := top["response"]; ok && isJSONObject(respRaw) {
			var resp struct {
				Usage json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(respRaw, &resp) == nil && isJSONObject(resp.Usage) {
				c.applyOpenAIUsage(resp.Usage)
			}
		}
		return
	}

	// Non-streaming or OpenAI Chat Completions chunk with top-level usage object.
	if uRaw, ok := top["usage"]; ok && isJSONObject(uRaw) {
		// Distinguish Anthropic non-streaming (has type=="message" or cache_*_input_tokens)
		// from OpenAI Chat Completions / Responses.
		if evType == "message" || bytes.Contains(uRaw, []byte(`"cache_creation_input_tokens"`)) || bytes.Contains(uRaw, []byte(`"cache_read_input_tokens"`)) {
			c.applyAnthropicUsage(uRaw)
		} else {
			c.applyOpenAIUsage(uRaw)
		}
	}
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

// applyOpenAIUsage parses OpenAI Responses (input_tokens, input_tokens_details,
// output_tokens, output_tokens_details) and OpenAI Chat Completions / OpenRouter
// / OpenAI-compatible (prompt_tokens, prompt_tokens_details, completion_tokens,
// completion_tokens_details, prompt_cache_hit_tokens) usage objects.
func (c *usageCapture) applyOpenAIUsage(raw json.RawMessage) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return
	}
	var parsed struct {
		InputTokens        int64 `json:"input_tokens"`
		OutputTokens       int64 `json:"output_tokens"`
		PromptTokens       int64 `json:"prompt_tokens"`
		CompletionTokens   int64 `json:"completion_tokens"`
		TotalTokens        int64 `json:"total_tokens"`
		PromptCacheHit     int64 `json:"prompt_cache_hit_tokens"`
		InputTokensDetails *struct {
			CachedTokens *int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		PromptTokensDetails *struct {
			CachedTokens     *int64 `json:"cached_tokens"`
			CacheWriteTokens *int64 `json:"cache_write_tokens"`
		} `json:"prompt_tokens_details"`
		OutputTokensDetails *struct {
			ReasoningTokens *int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
		CompletionTokensDetails *struct {
			ReasoningTokens *int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return
	}

	_, hasInput := fields["input_tokens"]
	_, hasPrompt := fields["prompt_tokens"]
	_, hasOutput := fields["output_tokens"]
	_, hasCompletion := fields["completion_tokens"]
	_, hasTotal := fields["total_tokens"]
	_, hasPromptCacheHit := fields["prompt_cache_hit_tokens"]

	c.mu.Lock()
	defer c.mu.Unlock()
	c.captured = true

	var rawInput int64
	if hasInput {
		rawInput = parsed.InputTokens
		c.inputKnown = true
	} else if hasPrompt {
		rawInput = parsed.PromptTokens
		c.inputKnown = true
	}

	var rawOutput int64
	if hasOutput {
		rawOutput = parsed.OutputTokens
		c.outputKnown = true
	} else if hasCompletion {
		rawOutput = parsed.CompletionTokens
		c.outputKnown = true
	}

	if parsed.InputTokensDetails != nil && parsed.InputTokensDetails.CachedTokens != nil {
		c.cacheRead = *parsed.InputTokensDetails.CachedTokens
		c.cacheKnown = true
	} else if parsed.PromptTokensDetails != nil && (parsed.PromptTokensDetails.CachedTokens != nil || parsed.PromptTokensDetails.CacheWriteTokens != nil) {
		if parsed.PromptTokensDetails.CachedTokens != nil {
			c.cacheRead = *parsed.PromptTokensDetails.CachedTokens
		}
		if parsed.PromptTokensDetails.CacheWriteTokens != nil {
			c.cacheWrite = *parsed.PromptTokensDetails.CacheWriteTokens
		}
		c.cacheKnown = true
	} else if hasPromptCacheHit {
		c.cacheRead = parsed.PromptCacheHit
		c.cacheKnown = true
	}

	if parsed.OutputTokensDetails != nil && parsed.OutputTokensDetails.ReasoningTokens != nil {
		c.reasoning = *parsed.OutputTokensDetails.ReasoningTokens
		c.reasoningKnown = true
	} else if parsed.CompletionTokensDetails != nil && parsed.CompletionTokensDetails.ReasoningTokens != nil {
		c.reasoning = *parsed.CompletionTokensDetails.ReasoningTokens
		c.reasoningKnown = true
	}

	if c.inputKnown {
		c.inputTotal = rawInput
		if c.cacheKnown {
			// OpenAI/OpenRouter/OpenAI-compatible report prompt/input_tokens inclusive of cached tokens.
			c.input = max(rawInput-c.cacheRead-c.cacheWrite, 0)
		} else {
			c.input = rawInput
		}
	}

	c.output = rawOutput
	if hasTotal {
		c.total = parsed.TotalTokens
		c.totalKnown = true
	} else if c.inputKnown && c.outputKnown {
		c.total = c.inputTotal + c.output
		c.totalKnown = true
	}

	// Fold disjoint reasoning tokens into output/total (e.g. Gemini OpenAI-compat
	// where reasoning_tokens > completion_tokens).
	if c.reasoningKnown && c.reasoning > c.output && c.outputKnown {
		prevTotal := c.inputTotal + c.output
		c.output += c.reasoning
		if c.totalKnown && (c.total == prevTotal || c.total == 0) {
			c.total += c.reasoning
		}
	}
}

// applyAnthropicUsage parses Anthropic Messages usage objects.
// Anthropic reports input_tokens as uncached tokens only; cache_creation_input_tokens
// and cache_read_input_tokens are reported separately and must be added to get input_total.
func (c *usageCapture) applyAnthropicUsage(raw json.RawMessage) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return
	}
	var parsed struct {
		InputTokens              int64 `json:"input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return
	}

	_, hasInput := fields["input_tokens"]
	_, hasOutput := fields["output_tokens"]
	_, hasCacheCreate := fields["cache_creation_input_tokens"]
	_, hasCacheRead := fields["cache_read_input_tokens"]

	c.mu.Lock()
	defer c.mu.Unlock()
	c.captured = true

	if hasInput {
		c.input = parsed.InputTokens
		c.inputKnown = true
	}
	if hasOutput {
		c.output = parsed.OutputTokens
		c.outputKnown = true
	}
	if hasCacheCreate {
		c.cacheWrite = parsed.CacheCreationInputTokens
		c.cacheKnown = true
	}
	if hasCacheRead {
		c.cacheRead = parsed.CacheReadInputTokens
		c.cacheKnown = true
	}
	if c.inputKnown {
		c.inputTotal = c.input + c.cacheRead + c.cacheWrite
	}
	if c.inputKnown && c.outputKnown {
		c.total = c.inputTotal + c.output
		c.totalKnown = true
	}
}

// applyGoogleUsage parses Google Gemini usageMetadata.
// Gemini reports promptTokenCount inclusive of cachedContentTokenCount, so
// uncached input = max(promptTokenCount - cachedContentTokenCount, 0).
func (c *usageCapture) applyGoogleUsage(raw json.RawMessage) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return
	}
	var parsed struct {
		PromptTokenCount        int64 `json:"promptTokenCount"`
		ToolUsePromptTokenCount int64 `json:"toolUsePromptTokenCount"`
		CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
		CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
		ThoughtsTokenCount      int64 `json:"thoughtsTokenCount"`
		TotalTokenCount         int64 `json:"totalTokenCount"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return
	}

	_, hasPrompt := fields["promptTokenCount"]
	_, hasCached := fields["cachedContentTokenCount"]
	_, hasCandidates := fields["candidatesTokenCount"]
	_, hasThoughts := fields["thoughtsTokenCount"]
	_, hasTotal := fields["totalTokenCount"]

	c.mu.Lock()
	defer c.mu.Unlock()
	c.captured = true

	prompt := parsed.PromptTokenCount + parsed.ToolUsePromptTokenCount
	if hasPrompt {
		c.inputTotal = prompt
		c.inputKnown = true
	}
	if hasCached {
		c.cacheRead = parsed.CachedContentTokenCount
		c.cacheKnown = true
	}
	if c.inputKnown {
		if c.cacheKnown {
			c.input = max(c.inputTotal-c.cacheRead, 0)
		} else {
			c.input = c.inputTotal
		}
	}
	if hasThoughts {
		c.reasoning = parsed.ThoughtsTokenCount
		c.reasoningKnown = true
	}
	if hasCandidates {
		c.output = parsed.CandidatesTokenCount
		c.outputKnown = true
		if c.reasoningKnown && c.reasoning > 0 && hasTotal && prompt+c.output+c.reasoning == parsed.TotalTokenCount {
			// Vertex AI reports thoughts disjointly from candidatesTokenCount.
			c.output += c.reasoning
		}
	}
	if hasTotal {
		c.total = parsed.TotalTokenCount
		c.totalKnown = true
	} else if c.inputKnown && c.outputKnown {
		c.total = c.inputTotal + c.output
		c.totalKnown = true
	}
}

func buildUsage(u fantasy.Usage, cap *usageCapture, providerKnown bool, ttftMS int64, tps float64, contextMax int64) Usage {
	if cap != nil {
		snap := cap.snapshot()
		if snap.captured {
			out := snap.output
			// If fantasy folded Vertex disjoint reasoning into OutputTokens, keep the larger/folded value.
			if u.OutputTokens > out && snap.outputKnown {
				out = u.OutputTokens
			}
			contextUsed := snap.inputTotal
			if !snap.inputKnown {
				contextUsed = u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens
			}
			return Usage{
				Input:          snap.input,
				InputTotal:     snap.inputTotal,
				Output:         out,
				Total:          snap.total,
				Reasoning:      snap.reasoning,
				CacheRead:      snap.cacheRead,
				CacheWrite:     snap.cacheWrite,
				TTFTMS:         ttftMS,
				TPS:            tps,
				ContextUsed:    contextUsed,
				ContextMax:     contextMax,
				InputKnown:     snap.inputKnown,
				OutputKnown:    snap.outputKnown,
				ReasoningKnown: snap.reasoningKnown,
				CacheKnown:     snap.cacheKnown,
				TotalKnown:     snap.totalKnown,
			}
		}
	}

	// Fallback when no raw HTTP response was observed (e.g. mock LanguageModel in tests).
	inputTotal := u.InputTokens + u.CacheReadTokens + u.CacheCreationTokens
	return Usage{
		Input:          u.InputTokens,
		InputTotal:     inputTotal,
		Output:         u.OutputTokens,
		Total:          u.TotalTokens,
		Reasoning:      u.ReasoningTokens,
		CacheRead:      u.CacheReadTokens,
		CacheWrite:     u.CacheCreationTokens,
		TTFTMS:         ttftMS,
		TPS:            tps,
		ContextUsed:    inputTotal,
		ContextMax:     contextMax,
		InputKnown:     providerKnown && inputTotal > 0,
		OutputKnown:    providerKnown && u.OutputTokens > 0,
		ReasoningKnown: providerKnown && u.ReasoningTokens > 0,
		CacheKnown:     providerKnown && (u.CacheReadTokens > 0 || u.CacheCreationTokens > 0),
		TotalKnown:     providerKnown && u.TotalTokens > 0,
	}
}

type usageRoundTripper struct {
	base http.RoundTripper
}

func wrapUsageTransport(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	if _, ok := rt.(*usageRoundTripper); ok {
		return rt
	}
	return &usageRoundTripper{base: rt}
}

func (t *usageRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	cap := usageCaptureFromContext(req.Context())
	if cap != nil {
		cap.reset()
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil || cap == nil {
		return resp, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp, nil
	}
	isSSE := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream")
	resp.Body = &usageBodyReader{
		inner: resp.Body,
		cap:   cap,
		isSSE: isSSE,
	}
	return resp, nil
}

type usageBodyReader struct {
	inner io.ReadCloser
	cap   *usageCapture
	isSSE bool
	buf   []byte
}

func (r *usageBodyReader) Read(p []byte) (int, error) {
	n, err := r.inner.Read(p)
	if n > 0 {
		if r.isSSE {
			r.buf = append(r.buf, p[:n]...)
			r.drainSSELines()
		} else {
			if len(r.buf) < 2*1024*1024 {
				r.buf = append(r.buf, p[:n]...)
			}
			// Some proxies/endpoints omit Content-Type: text/event-stream on SSE responses.
			// Auto-detect SSE framing from the leading bytes so we still parse data: lines.
			trimmed := bytes.TrimSpace(r.buf)
			if bytes.HasPrefix(trimmed, []byte("event:")) || bytes.HasPrefix(trimmed, []byte("data:")) {
				r.isSSE = true
				r.drainSSELines()
			}
		}
	}
	if err == io.EOF {
		r.flush()
	}
	return n, err
}

func (r *usageBodyReader) Close() error {
	r.flush()
	return r.inner.Close()
}

func (r *usageBodyReader) drainSSELines() {
	for {
		idx := bytes.IndexByte(r.buf, '\n')
		if idx < 0 {
			return
		}
		line := bytes.TrimSuffix(r.buf[:idx], []byte{'\r'})
		r.buf = r.buf[idx+1:]
		if bytes.HasPrefix(line, []byte("data:")) {
			payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
			r.cap.observePayload(payload)
		}
	}
}

func (r *usageBodyReader) flush() {
	if len(r.buf) == 0 {
		return
	}
	if r.isSSE {
		line := bytes.TrimSuffix(r.buf, []byte{'\r'})
		if bytes.HasPrefix(line, []byte("data:")) {
			payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
			r.cap.observePayload(payload)
		}
	} else {
		r.cap.observePayload(r.buf)
	}
	r.buf = nil
}
