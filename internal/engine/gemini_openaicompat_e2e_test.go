package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

func TestGeminiOpenAICompatRoutingAndReasoningE2E(t *testing.T) {
	var requests []map[string]any
	var authHeaders []string
	var googHeaders []string
	var paths []string

	step := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") || strings.HasSuffix(r.URL.Path, "/props") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		step++
		paths = append(paths, r.URL.Path)
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		googHeaders = append(googHeaders, r.Header.Get("x-goog-api-key"))
		rawBody, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(rawBody, &body)
		requests = append(requests, body)

		w.Header().Set("Content-Type", "text/event-stream")
		if step == 1 {
			// Batched reasoning + tool call with omitted ID and finish_reason="stop".
			fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gemini-2.5-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\"checking\",\"tool_calls\":[{\"index\":0,\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":\\\"hi\\\"}\"}}]},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		// Step 2: batched reasoning + text, then trailing usage-only chunk with disjoint reasoning_tokens and cached_tokens.
		fmt.Fprint(w, "data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"created\":2,\"model\":\"gemini-2.5-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning\":\"final thought\",\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"created\":2,\"model\":\"gemini-2.5-flash\",\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":4,\"total_tokens\":104,\"prompt_tokens_details\":{\"cached_tokens\":40},\"completion_tokens_details\":{\"reasoning_tokens\":10}}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	root := t.TempDir()
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "AGENT.md"), []byte("be concise"), 0600); err != nil {
		t.Fatal(err)
	}
	persisted := map[string]ProviderConfig{
		"gemini": {
			ID:        "gemini",
			Name:      "Google Gemini",
			Protocol:  "completions",
			BaseURL:   srv.URL + "/v1beta/openai",
			Connected: true,
			Models: []ModelInfo{{
				ID:               "gemini-2.5-flash",
				ContextWindow:    1048576,
				Reasoning:        true,
				ReasoningOptions: []string{"minimal", "low", "medium", "high"},
			}},
		},
	}
	blob, err := json.Marshal(persisted)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "providers.json"), blob, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLA_API_KEY_GEMINI", "gem-test-key")

	toolCalled := false
	type lookupIn struct {
		Q string `json:"q"`
	}
	tool := fantasy.NewAgentTool("lookup", "lookup value", func(_ context.Context, in lookupIn, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		toolCalled = true
		return fantasy.NewTextResponse("found:" + in.Q), nil
	})
	runner := New(root, Config{
		Tools: func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
			return []fantasy.AgentTool{tool}, nil
		},
	})

	var events []session.Event
	err = runner.Run(context.Background(), session.Request{
		SessionID: "gem-compat-1",
		CWD:       cwd,
		Model:     "gemini/gemini-2.5-flash",
		Reasoning: "medium",
		Prompt:    "check image",
		Images:    []session.Image{{Name: "p.png", MediaType: "image/png", Data: []byte("pngbytes")}},
	}, func(e session.Event) {
		events = append(events, e)
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if step != 2 {
		t.Fatalf("steps=%d, want 2", step)
	}
	if !toolCalled {
		t.Fatal("expected tool to execute when finish_reason=stop accompanied tool_calls")
	}
	if paths[0] != "/v1beta/openai/chat/completions" {
		t.Fatalf("path=%q, want /v1beta/openai/chat/completions", paths[0])
	}
	if authHeaders[0] != "Bearer gem-test-key" || googHeaders[0] != "" {
		t.Fatalf("auth=%q goog=%q", authHeaders[0], googHeaders[0])
	}
	if got, _ := requests[0]["reasoning_effort"].(string); got != "medium" {
		t.Fatalf("reasoning_effort=%q, want medium (body=%v)", got, requests[0])
	}
	if _, hasCacheKey := requests[0]["prompt_cache_key"]; hasCacheKey {
		t.Fatalf("unexpected prompt_cache_key on openai-compatible request: %v", requests[0])
	}
	rawReq0, _ := json.Marshal(requests[0])
	if !strings.Contains(string(rawReq0), `"role":"system"`) || !strings.Contains(string(rawReq0), "be concise") {
		t.Fatalf("missing system prompt in request: %s", rawReq0)
	}
	if !strings.Contains(string(rawReq0), "data:image/png;base64,") {
		t.Fatalf("missing base64 image_url in request: %s", rawReq0)
	}

	// Verify final usage event folded disjoint reasoning_tokens (10 > 4 -> output=14)
	// and subtracted cached_tokens (100 - 40 = 60 input, ContextUsed = 100).
	var lastUsage Usage
	sawReasoning := false
	for _, e := range events {
		if e.Type == "reasoning_delta" {
			sawReasoning = true
		}
		if e.Type == "usage" {
			_ = json.Unmarshal(e.Data, &lastUsage)
		}
	}
	if !sawReasoning {
		t.Fatal("expected reasoning_delta event")
	}
	if lastUsage.Input != 60 || lastUsage.CacheRead != 40 || lastUsage.Output != 14 || lastUsage.Reasoning != 10 || lastUsage.ContextUsed != 100 {
		t.Fatalf("unexpected usage: %+v", lastUsage)
	}
}

func TestGeminiOpenAICompatAbnormalFinishAndErrorE2E(t *testing.T) {
	t.Run("finish_reason length suppresses partial tool call", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gemini-2.5-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":\\\"hi\\\"}\"}}]},\"finish_reason\":\"length\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		root := t.TempDir()
		cat, err := OpenCatalog(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := cat.Add(ProviderConfig{ID: "gem-compat", Protocol: "openai-compatible", BaseURL: srv.URL + "/v1beta/openai", Models: []ModelInfo{{ID: "gemini-2.5-flash"}}}); err != nil {
			t.Fatal(err)
		}
		toolCalled := false
		tool := fantasy.NewAgentTool("lookup", "lookup", func(_ context.Context, _ struct{ Q string }, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			toolCalled = true
			return fantasy.NewTextResponse("ok"), nil
		})
		runner := New(root, Config{Catalog: cat, Tools: func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
			return []fantasy.AgentTool{tool}, nil
		}})
		if err := runner.Run(context.Background(), session.Request{Model: "gem-compat/gemini-2.5-flash", Prompt: "go"}, func(session.Event) {}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if toolCalled {
			t.Fatal("partial tool call must not execute when finish_reason=length")
		}
	})

	t.Run("http error surfaces cleanly", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid thinking budget","type":"invalid_request_error"}}`))
		}))
		defer srv.Close()

		root := t.TempDir()
		cat, err := OpenCatalog(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := cat.Add(ProviderConfig{ID: "gem-compat", Protocol: "openai-compatible", BaseURL: srv.URL + "/v1beta/openai", Models: []ModelInfo{{ID: "gemini-2.5-flash"}}}); err != nil {
			t.Fatal(err)
		}
		runner := New(root, Config{Catalog: cat})
		err = runner.Run(context.Background(), session.Request{Model: "gem-compat/gemini-2.5-flash", Prompt: "go"}, func(session.Event) {})
		if err == nil || !strings.Contains(err.Error(), "invalid thinking budget") {
			t.Fatalf("expected invalid thinking budget error, got %v", err)
		}
	})
}

func TestGeminiOpenAICompatModelSwitchAndResumeE2E(t *testing.T) {
	compatRequests := 0
	googleRequests := 0
	var lastCompatBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") || strings.HasSuffix(r.URL.Path, "/props") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if r.URL.Path == "/v1beta/openai/chat/completions" {
			compatRequests++
			lastCompatBody = string(raw)
			fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gemini-2.5-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"compat reply\"},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			googleRequests++
			fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"native reply\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":2,\"totalTokenCount\":7}}\n\n")
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cat.Add(ProviderConfig{ID: "gem-compat", Protocol: "openai-compatible", BaseURL: srv.URL + "/v1beta/openai", Models: []ModelInfo{{ID: "gemini-2.5-flash"}}}); err != nil {
		t.Fatal(err)
	}
	if err := cat.Add(ProviderConfig{ID: "gem-native", Protocol: "google", BaseURL: srv.URL + "/v1beta", Models: []ModelInfo{{ID: "gemini-2.5-flash"}}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLA_API_KEY_GEM_NATIVE", "native-key")
	runner := New(root, Config{Catalog: cat})

	history := []session.Message{
		{Role: "user", Text: "first", Seq: 1},
		{Role: "tool", Text: "ok", ToolID: "call_1", ToolName: "lookup", ToolInput: `{"q":"x"}`, Seq: 2},
		{Role: "assistant", Text: "compat reply", Seq: 3},
	}
	if err := runner.Run(context.Background(), session.Request{Model: "gem-native/gemini-2.5-flash", History: history, Prompt: "second"}, func(session.Event) {}); err != nil {
		t.Fatalf("native switch run failed: %v", err)
	}
	history = append(history, session.Message{Role: "user", Text: "second", Seq: 4}, session.Message{Role: "assistant", Text: "native reply", Seq: 5})
	if err := runner.Run(context.Background(), session.Request{Model: "gem-compat/gemini-2.5-flash", History: history, Prompt: "third"}, func(session.Event) {}); err != nil {
		t.Fatalf("compat resume run failed: %v", err)
	}
	if googleRequests != 1 || compatRequests != 1 {
		t.Fatalf("google=%d compat=%d", googleRequests, compatRequests)
	}
	if !strings.Contains(lastCompatBody, `"role":"tool"`) || !strings.Contains(lastCompatBody, `"native reply"`) {
		t.Fatalf("reconstructed history missing expected messages: %s", lastCompatBody)
	}
}
