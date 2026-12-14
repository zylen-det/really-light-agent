package engine

import (
	"charm.land/fantasy"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"really-light-agent/internal/session"
)

func TestOpenAICompatibleLocalStreamingWithoutKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("unexpected auth header %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("server does not support flush")
		}
		_, _ = w.Write([]byte("data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\n\n"))
		fl.Flush()
		_, _ = w.Write([]byte("data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\" world\"},\"finish_reason\":null}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2,\"total_tokens\":3}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		fl.Flush()
	}))
	defer srv.Close()
	tmp := t.TempDir()
	catalog, err := OpenCatalog(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.Add(OpenAICompatible("local", srv.URL, []ModelInfo{{ID: "test-model", ContextWindow: 4096}})); err != nil {
		t.Fatal(err)
	}
	creds, err := OpenCredentials(tmp)
	if err != nil {
		t.Fatal(err)
	}
	runner := New(tmp, Config{Credentials: creds, Catalog: catalog})
	var got []session.Event
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = runner.Run(ctx, session.Request{SessionID: "s", Model: "local/test-model", Prompt: "hi"}, func(e session.Event) { got = append(got, e) })
	if err != nil {
		t.Fatal(err)
	}
	var text string
	var usageData Usage
	for _, e := range got {
		if e.Type == "delta" {
			text += e.Text
		}
		if e.Type == "usage" {
			_ = json.Unmarshal(e.Data, &usageData)
		}
	}
	if !strings.Contains(text, "hello world") {
		t.Fatalf("delta text = %q, events=%v", text, got)
	}
	if !usageData.InputKnown || !usageData.OutputKnown {
		t.Fatal("provider usage was not marked known")
	}
}

func TestCatalogReloadAndEndpointValidation(t *testing.T) {
	d := t.TempDir()
	c, err := OpenCatalog(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Add(OpenAICompatible("local", "http://127.0.0.1:9000", nil)); err != nil {
		t.Fatal(err)
	}
	if err := c.Add(OpenAICompatible("bad", "http://example.com", nil)); err == nil {
		t.Fatal("expected non-loopback HTTP rejection")
	}
	if err := c.Add(OpenAICompatible("bad", "https://user:pass@example.com/x", nil)); err == nil {
		t.Fatal("expected URL credential rejection")
	}
	path := filepath.Join(d, "providers.json")
	b := []byte(`{"external":{"id":"external","protocol":"openai-compatible","base_url":"https://api.example.com"}}`)
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Get("external"); !ok {
		t.Fatal("catalog did not reload external provider")
	}
}

func TestCatalogRefreshPreservesOverrides(t *testing.T) {
	c, err := OpenCatalog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Add(OpenAICompatible("custom", "http://127.0.0.1:9999", nil)); err != nil {
		t.Fatal(err)
	}
	seed := EmbeddedProviders()
	if len(seed) == 0 {
		t.Fatal("embedded catalog empty")
	}
	if err := c.Remove(seed[0].ID); err != nil {
		t.Fatal(err)
	}
	added, err := c.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if added == 0 {
		t.Fatal("embedded catalog did not refresh")
	}
	p, ok := c.Get("custom")
	if !ok || p.BaseURL != "http://127.0.0.1:9999" {
		t.Fatal("custom override was changed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Refresh(ctx); err == nil {
		t.Fatal("canceled refresh did not stop")
	}
}

func TestEmbeddedProvidersResolvePlaceholderEndpoints(t *testing.T) {
	want := map[string]string{
		"anthropic": "https://api.anthropic.com",
		"gemini":    "https://generativelanguage.googleapis.com/v1beta",
		"openai":    "https://api.openai.com/v1",
	}
	for _, p := range EmbeddedProviders() {
		if expected, ok := want[p.ID]; ok {
			if p.BaseURL != expected {
				t.Errorf("provider %s base URL = %q, want %q", p.ID, p.BaseURL, expected)
			}
			continue
		}
		if strings.HasPrefix(p.BaseURL, "$") {
			t.Errorf("provider %s still carries placeholder endpoint %q", p.ID, p.BaseURL)
		}
	}
	if got := resolveProviderEndpoint("anthropic", "$ANTHROPIC_API_ENDPOINT"); got != "https://api.anthropic.com" {
		t.Fatalf("resolve=%q", got)
	}
	if got := resolveProviderEndpoint("groq", "https://api.groq.com/openai/v1"); got != "https://api.groq.com/openai/v1" {
		t.Fatalf("real endpoint was modified: %q", got)
	}
}

func TestOpenCatalogRepairsPersistedPlaceholderEndpoints(t *testing.T) {
	root := t.TempDir()
	legacy := map[string]ProviderConfig{
		"gemini":    {ID: "gemini", Name: "Google Gemini", Protocol: "completions", BaseURL: "$GEMINI_API_ENDPOINT", Models: []ModelInfo{{ID: "gemini-2.5-pro"}}},
		"anthropic": {ID: "anthropic", Name: "Anthropic", Protocol: "messages", BaseURL: "$ANTHROPIC_API_ENDPOINT", Models: []ModelInfo{{ID: "claude-sonnet-4-5"}}},
		"local":     {ID: "local", Name: "Local", Protocol: "openai-compatible", BaseURL: "http://127.0.0.1:8080/v1", Models: []ModelInfo{{ID: "llama"}}},
	}
	blob, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "providers.json"), blob, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := c.Get("gemini"); !ok || p.BaseURL != "https://generativelanguage.googleapis.com/v1beta" {
		t.Fatalf("gemini not repaired: %+v", p)
	}
	if p, ok := c.Get("anthropic"); !ok || p.BaseURL != "https://api.anthropic.com" {
		t.Fatalf("anthropic not repaired: %+v", p)
	}
	if p, ok := c.Get("local"); !ok || p.BaseURL != "http://127.0.0.1:8080/v1" {
		t.Fatalf("user override was modified: %+v", p)
	}
	// The repaired catalog must be persisted so later reads never see the
	// placeholder again, even after the in-memory state is dropped.
	reloaded, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"gemini", "anthropic"} {
		p, ok := reloaded.Get(id)
		if !ok || strings.HasPrefix(p.BaseURL, "$") {
			t.Fatalf("placeholder %s persisted: %+v", id, p)
		}
	}
}

func TestRevisionStateTracksPrunedToolResult(t *testing.T) {
	d := t.TempDir()
	path := "a.txt"
	body := []byte("hello")
	if err := os.WriteFile(filepath.Join(d, path), body, 0600); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(body)
	rev := hex.EncodeToString(h[:8])
	call := fantasy.ToolCallPart{ToolCallID: "c1", ToolName: "read", Input: fmt.Sprintf(`{"path":"%s","revision":"%s"}`, path, rev)}
	result := fantasy.ToolResultPart{ToolCallID: "c1", Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("x", 100000)}}
	msgs := []fantasy.Message{{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{call, result}}}
	for len(msgs) < 3 {
		msgs = append(msgs, fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: fmt.Sprint(len(msgs)), Output: fantasy.ToolResultOutputContentText{Text: strings.Repeat("x", 80000)}}}})
	}
	st := newRevisionState(msgs, d)
	if !st.Read(path, rev, 1, 1) {
		t.Fatal("unpruned revision was not accepted")
	}
	if st.Read(path, rev, 1, 2) {
		t.Fatal("different range was accepted")
	}
	partial := []fantasy.Message{{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{call, fantasy.ToolResultPart{ToolCallID: "c1", Output: fantasy.ToolResultOutputContentText{Text: "part\n[output truncated; continue with start=2]"}}}}}
	st.Set(partial)
	if st.Read(path, rev, 1, 1) {
		t.Fatal("truncated read was accepted as complete")
	}
	byteCall := call
	byteCall.Input = fmt.Sprintf(`{"path":"%s","revision":"%s","byte_offset":0}`, path, rev)
	st.Set([]fantasy.Message{{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{byteCall, result}}})
	if st.Read(path, rev, 1, 1) {
		t.Fatal("byte-range read was accepted as a complete line read")
	}
	st.Set(pruneCold(withRecentTurns(msgs), 32768))
	if st.Read(path, rev, 1, 1) {
		t.Fatal("pruned revision was accepted")
	}
}

func TestPersistedSummaryAvoidsRepeatCompactionRequest(t *testing.T) {
	d := summaryDigest("old prefix")
	h := []session.Message{{Role: "assistant", Text: "[context-summary digest=" + d + "] retained decisions"}, {Role: "user", Text: "new work"}}
	if got := persistedSummary(h, d); got != "retained decisions" {
		t.Fatalf("summary=%q", got)
	}
	if got := persistedSummary(h, summaryDigest("new prefix")); got != "" {
		t.Fatalf("mismatched summary reused: %q", got)
	}
}

func TestManualCompactAfterOneExchange(t *testing.T) {
	history := []session.Message{{Role: "user", Text: "old request"}, {Role: "assistant", Text: "old result"}}
	msgs, _, prep, start := contextMessagesDetailed(history, "follow up", 3, true)
	if prep == nil || start != 2 || len(msgs) != 1 || messageText(msgs[0]) != "follow up" || !strings.Contains(prep.material(), "old request") {
		t.Fatal("expected prior exchange in checkpoint and current prompt verbatim")
	}
}

func TestReasoningUsesConfiguredCompatibleProtocol(t *testing.T) {
	var requests []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests = append(requests, body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	root := t.TempDir()
	cat, err := OpenCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if err = cat.Add(ProviderConfig{ID: "custom", Protocol: "openai-compatible", BaseURL: srv.URL, Models: []ModelInfo{{ID: "supported", Reasoning: true, ReasoningOptions: []string{"low", "high"}}, {ID: "plain"}}}); err != nil {
		t.Fatal(err)
	}
	r := New(root, Config{Catalog: cat})
	cases := []struct {
		id        string
		reasoning string
		sent      string // expected reasoning_effort in the request; empty means omitted
	}{
		{"supported", "high", "high"}, // explicitly advertised level passes through
		{"plain", "high", "high"},     // server is authoritative: default levels apply
		{"supported", "medium", ""},   // explicit catalog list wins over defaults
	}
	for _, tc := range cases {
		err = r.Run(context.Background(), session.Request{Model: "custom/" + tc.id, Prompt: "hello", Reasoning: tc.reasoning}, func(session.Event) {})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(requests) != len(cases) {
		t.Fatalf("request count=%d", len(requests))
	}
	for i, tc := range cases {
		got, _ := requests[i]["reasoning_effort"].(string)
		if got != tc.sent {
			t.Fatalf("case %d (%s/%s): effort=%q want %q", i, tc.id, tc.reasoning, got, tc.sent)
		}
	}
}

func TestCodexContextWindowUsesLocalModelCache(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	if err := os.WriteFile(filepath.Join(root, "models_cache.json"), []byte(`{"models":[{"slug":"example","context_window":272000}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := codexCachedContextWindow("example"); got != 272000 {
		t.Fatalf("context window = %d", got)
	}
	if got := codexCachedContextWindow("unknown"); got != 0 {
		t.Fatalf("unknown window = %d", got)
	}
}

func TestGeminiVersionedEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/gemma-4-31b-it:generateContent" {
			t.Errorf("unexpected Gemini path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2},"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	}))
	defer srv.Close()
	creds, err := OpenCredentials(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLA_API_KEY_GEMINI", "test")
	ctx := context.Background()
	lm, err := DefaultFactory(creds, nil)(ctx, ModelConfig{Provider: "gemini", Model: "gemma-4-31b-it", BaseURL: srv.URL + "/v1beta"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = lm.Generate(ctx, fantasy.Call{Prompt: fantasy.Prompt{fantasy.NewUserMessage("ping")}}); err != nil {
		t.Fatal(err)
	}
}
