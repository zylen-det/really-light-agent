package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/openai"
	"really-light-agent/internal/session"
)

func newTestCatalogAndCreds(t *testing.T, prov ProviderConfig, secret string) (*Catalog, *CredentialStore) {
	t.Helper()
	dir := t.TempDir()
	cat, err := OpenCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cat.Add(prov); err != nil {
		t.Fatal(err)
	}
	creds, err := OpenCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}
	if secret != "" {
		if err := creds.Set(prov.ID, secret); err != nil {
			t.Fatal(err)
		}
	}
	return cat, creds
}

func TestProviderParallelToolCallsCapturedRequests(t *testing.T) {
	dummyTool := fantasy.NewAgentTool("ping", "ping", func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
		return fantasy.NewTextResponse("pong"), nil
	})
	toolsFn := func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
		return []fantasy.AgentTool{dummyTool}, nil
	}

	t.Run("openai chat sends parallel_tool_calls=true", func(t *testing.T) {
		var mu sync.Mutex
		var bodies []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			bodies = append(bodies, m)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		cat, creds := newTestCatalogAndCreds(t, ProviderConfig{ID: "openai", Protocol: "openai", BaseURL: srv.URL}, "sk-test")
		runner := New(t.TempDir(), Config{
			Catalog:     cat,
			Credentials: creds,
			Factory:     defaultFactoryWithClient(creds, cat, srv.Client()),
			Tools:       toolsFn,
		})
		if err := runner.Run(context.Background(), session.Request{Model: "openai/gpt-4o", Prompt: "hi"}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if len(bodies) == 0 || bodies[0]["parallel_tool_calls"] != true {
			t.Fatalf("expected parallel_tool_calls=true in openai request, got: %#v", bodies)
		}
	})

	t.Run("codex responses sends parallel_tool_calls=true", func(t *testing.T) {
		var mu sync.Mutex
		var bodies []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			bodies = append(bodies, m)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}]}}\n\n")
		}))
		defer srv.Close()

		runner := New(t.TempDir(), Config{
			Factory: func(ctx context.Context, cfg ModelConfig) (fantasy.LanguageModel, error) {
				p, err := openai.New(
					openai.WithAPIKey("codex-oauth"),
					openai.WithBaseURL(srv.URL),
					openai.WithHTTPClient(srv.Client()),
					openai.WithUseResponsesAPI(),
					openai.WithResponsesAPIFunc(func(string) bool { return true }),
				)
				if err != nil {
					return nil, err
				}
				return p.LanguageModel(ctx, cfg.Model)
			},
			Tools: toolsFn,
		})
		if err := runner.Run(context.Background(), session.Request{Model: "codex/gpt-5", Prompt: "hi"}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if len(bodies) == 0 || bodies[0]["parallel_tool_calls"] != true {
			t.Fatalf("expected parallel_tool_calls=true in codex responses request, got: %#v", bodies)
		}
	})

	t.Run("openrouter sends parallel_tool_calls=true", func(t *testing.T) {
		var mu sync.Mutex
		var bodies []map[string]any
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			bodies = append(bodies, m)
			mu.Unlock()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader(
					"data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
				)),
			}, nil
		})
		client := &http.Client{Transport: rt}
		cat, creds := newTestCatalogAndCreds(t, ProviderConfig{ID: "openrouter"}, "sk-or-test")
		runner := New(t.TempDir(), Config{
			Catalog:     cat,
			Credentials: creds,
			Factory:     defaultFactoryWithClient(creds, cat, client),
			Tools:       toolsFn,
		})
		if err := runner.Run(context.Background(), session.Request{Model: "openrouter/openai/gpt-4o", Prompt: "hi"}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if len(bodies) == 0 || bodies[0]["parallel_tool_calls"] != true {
			t.Fatalf("expected parallel_tool_calls=true in openrouter request, got: %#v", bodies)
		}
	})

	t.Run("anthropic sends tool_choice.disable_parallel_tool_use=false", func(t *testing.T) {
		var mu sync.Mutex
		var bodies []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			bodies = append(bodies, m)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-sonnet-4-20250514\",\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		}))
		defer srv.Close()

		cat, creds := newTestCatalogAndCreds(t, ProviderConfig{ID: "anthropic", Protocol: "anthropic", BaseURL: srv.URL}, "sk-ant-test")
		runner := New(t.TempDir(), Config{
			Catalog:     cat,
			Credentials: creds,
			Factory:     defaultFactoryWithClient(creds, cat, srv.Client()),
			Tools:       toolsFn,
		})
		if err := runner.Run(context.Background(), session.Request{Model: "anthropic/claude-sonnet-4-20250514", Prompt: "hi"}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if len(bodies) == 0 {
			t.Fatal("no anthropic request captured")
		}
		tc, _ := bodies[0]["tool_choice"].(map[string]any)
		if tc == nil || tc["disable_parallel_tool_use"] != false {
			t.Fatalf("expected tool_choice.disable_parallel_tool_use=false, got: %#v", bodies[0]["tool_choice"])
		}
	})

	t.Run("google does not send parallel_tool_calls", func(t *testing.T) {
		var mu sync.Mutex
		var bodies []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			bodies = append(bodies, m)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
		}))
		defer srv.Close()

		cat, creds := newTestCatalogAndCreds(t, ProviderConfig{ID: "google", Protocol: "google", BaseURL: srv.URL}, "AIza-test")
		runner := New(t.TempDir(), Config{
			Catalog:     cat,
			Credentials: creds,
			Factory:     defaultFactoryWithClient(creds, cat, srv.Client()),
			Tools:       toolsFn,
		})
		if err := runner.Run(context.Background(), session.Request{Model: "google/gemini-2.5-flash", Prompt: "hi"}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if len(bodies) == 0 {
			t.Fatal("no google request captured")
		}
		if _, ok := bodies[0]["parallel_tool_calls"]; ok {
			t.Fatalf("google request unexpectedly contained parallel_tool_calls: %#v", bodies[0])
		}
	})

	t.Run("openaicompat does not send parallel_tool_calls", func(t *testing.T) {
		var mu sync.Mutex
		var bodies []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			mu.Lock()
			bodies = append(bodies, m)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		cat, _ := newTestCatalogAndCreds(t, ProviderConfig{ID: "local", Protocol: "openai-compatible", BaseURL: srv.URL}, "")
		runner := New(t.TempDir(), Config{
			Catalog: cat,
			Factory: defaultFactoryWithClient(nil, cat, srv.Client()),
			Tools:   toolsFn,
		})
		if err := runner.Run(context.Background(), session.Request{Model: "local/qwen", Prompt: "hi"}, func(session.Event) {}); err != nil {
			t.Fatal(err)
		}
		if len(bodies) == 0 {
			t.Fatal("no openaicompat request captured")
		}
		if _, ok := bodies[0]["parallel_tool_calls"]; ok {
			t.Fatalf("openaicompat request unexpectedly contained parallel_tool_calls: %#v", bodies[0])
		}
	})
}
