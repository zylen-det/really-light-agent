package engine

import (
	"encoding/json"
	"testing"

	"charm.land/fantasy"
)

func TestProviderUsageMappingAndUnknownSemantics(t *testing.T) {
	t.Run("codex responses explicit zero vs omitted", func(t *testing.T) {
		cap := &usageCapture{}
		cap.observePayload([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":120,"input_tokens_details":{"cached_tokens":0},"output_tokens":30,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":150}}}`))
		got := buildUsage(fantasy.Usage{}, cap, true, 10, 5.0, 4096)
		if !got.InputKnown || !got.OutputKnown || !got.CacheKnown || !got.ReasoningKnown || !got.TotalKnown {
			t.Fatalf("expected all known flags true for explicit zeros, got %+v", got)
		}
		if got.Input != 120 || got.InputTotal != 120 || got.CacheRead != 0 || got.Reasoning != 0 || got.Output != 30 || got.Total != 150 || got.ContextUsed != 120 {
			t.Fatalf("unexpected explicit-zero mapping: %+v", got)
		}

		// Omitted details must stay unknown (never fabricated as 0).
		cap2 := &usageCapture{}
		cap2.observePayload([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":120,"output_tokens":30,"total_tokens":150}}}`))
		got2 := buildUsage(fantasy.Usage{}, cap2, true, 10, 5.0, 4096)
		if !got2.InputKnown || !got2.OutputKnown || !got2.TotalKnown || got2.CacheKnown || got2.ReasoningKnown {
			t.Fatalf("expected cache/reasoning unknown when omitted, got %+v", got2)
		}
		if got2.Input != 120 || got2.InputTotal != 120 {
			t.Fatalf("unexpected omitted-details input: %+v", got2)
		}
	})

	t.Run("codex responses non-zero cache and reasoning", func(t *testing.T) {
		cap := &usageCapture{}
		cap.observePayload([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":800},"output_tokens":150,"output_tokens_details":{"reasoning_tokens":100},"total_tokens":1150}}}`))
		got := buildUsage(fantasy.Usage{}, cap, true, 12, 10.0, 272000)
		if !got.CacheKnown || !got.ReasoningKnown || !got.InputKnown || !got.OutputKnown || !got.TotalKnown {
			t.Fatalf("expected all known, got %+v", got)
		}
		if got.Input != 200 || got.InputTotal != 1000 || got.CacheRead != 800 || got.Output != 150 || got.Reasoning != 100 || got.Total != 1150 || got.ContextUsed != 1000 {
			t.Fatalf("unexpected codex mapping: %+v", got)
		}
	})

	t.Run("openai chat completions and deepseek cache hit", func(t *testing.T) {
		cap := &usageCapture{}
		cap.observePayload([]byte(`{"id":"1","usage":{"prompt_tokens":500,"completion_tokens":40,"total_tokens":540,"prompt_cache_hit_tokens":350}}`))
		got := buildUsage(fantasy.Usage{}, cap, true, 0, 0, 0)
		if !got.CacheKnown || got.ReasoningKnown {
			t.Fatalf("expected cache known and reasoning unknown, got %+v", got)
		}
		if got.Input != 150 || got.InputTotal != 500 || got.CacheRead != 350 {
			t.Fatalf("unexpected deepseek mapping: %+v", got)
		}
	})

	t.Run("anthropic streaming merges message_start and message_delta", func(t *testing.T) {
		cap := &usageCapture{}
		cap.observePayload([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":200,"cache_creation_input_tokens":50,"cache_read_input_tokens":750,"output_tokens":1}}}`))
		cap.observePayload([]byte(`{"type":"message_delta","usage":{"output_tokens":45}}`))
		got := buildUsage(fantasy.Usage{}, cap, true, 0, 0, 0)
		if !got.InputKnown || !got.CacheKnown || !got.OutputKnown || !got.TotalKnown || got.ReasoningKnown {
			t.Fatalf("unexpected known flags for anthropic: %+v", got)
		}
		// Anthropic input_tokens is uncached; input_total = input + cache_read + cache_write.
		if got.Input != 200 || got.CacheWrite != 50 || got.CacheRead != 750 || got.InputTotal != 1000 || got.Output != 45 || got.Total != 1045 || got.ContextUsed != 1000 {
			t.Fatalf("unexpected anthropic mapping: %+v", got)
		}
	})

	t.Run("google gemini subtracts cachedContentTokenCount without double counting", func(t *testing.T) {
		cap := &usageCapture{}
		cap.observePayload([]byte(`{"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":600,"candidatesTokenCount":50,"thoughtsTokenCount":20,"totalTokenCount":1070}}`))
		got := buildUsage(fantasy.Usage{OutputTokens: 70}, cap, true, 0, 0, 0)
		if !got.InputKnown || !got.CacheKnown || !got.OutputKnown || !got.ReasoningKnown || !got.TotalKnown {
			t.Fatalf("unexpected known flags for google: %+v", got)
		}
		if got.Input != 400 || got.CacheRead != 600 || got.InputTotal != 1000 || got.ContextUsed != 1000 || got.Reasoning != 20 || got.Output != 70 || got.Total != 1070 {
			t.Fatalf("unexpected google mapping: %+v", got)
		}
	})

	t.Run("json serialization preserves unknown vs zero", func(t *testing.T) {
		u := Usage{
			Input:          10,
			InputTotal:     10,
			Output:         5,
			Total:          15,
			InputKnown:     true,
			OutputKnown:    true,
			TotalKnown:     true,
			CacheKnown:     false,
			ReasoningKnown: false,
		}
		b, err := json.Marshal(u)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if m["cache_known"] != false || m["reasoning_known"] != false {
			t.Fatalf("expected known=false in JSON: %s", b)
		}
		if _, ok := m["cache_read"]; ok {
			t.Fatalf("unknown cache_read should be omitted: %s", b)
		}
		if _, ok := m["reasoning"]; ok {
			t.Fatalf("unknown reasoning should be omitted: %s", b)
		}
	})
}
