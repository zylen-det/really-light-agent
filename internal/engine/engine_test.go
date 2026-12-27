package engine

import (
	"charm.land/fantasy"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"really-light-agent/internal/session"
)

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
	if err := c.Add(OpenAICompatible("custom", "http://127.0.0.1:9999", []ModelInfo{{ID: "my-local"}})); err != nil {
		t.Fatal(err)
	}
	seed := EmbeddedProviders()
	if len(seed) == 0 {
		t.Fatal("embedded catalog empty")
	}
	if err := c.Remove(seed[0].ID); err != nil {
		t.Fatal(err)
	}
	// Simulate a stale discovery-written built-in entry (50 models) with
	// Connected=true and user-edited Name/BaseURL.
	embeddedGemini, ok := EmbeddedProvider("gemini")
	if !ok || len(embeddedGemini.Models) == 0 {
		t.Fatal("gemini missing from embedded catalog")
	}
	staleModels := make([]ModelInfo, 50)
	for i := range staleModels {
		staleModels[i] = ModelInfo{ID: fmt.Sprintf("stale-model-%d", i)}
	}
	if err := c.Add(ProviderConfig{
		ID:       "gemini",
		Name:     "My Gemini Proxy",
		Protocol: "google",
		BaseURL:  "http://127.0.0.1:8888/v1beta",
		Models:   staleModels,
	}); err != nil {
		t.Fatal(err)
	}
	added, err := c.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if added < 2 {
		t.Fatalf("updated=%d, want at least 2 (restored %s + refreshed gemini)", added, seed[0].ID)
	}
	gem, ok := c.Get("gemini")
	if !ok {
		t.Fatal("gemini missing after refresh")
	}
	if !gem.Connected {
		t.Fatal("gemini Connected status lost on refresh")
	}
	if gem.Name != "My Gemini Proxy" || gem.BaseURL != "http://127.0.0.1:8888/v1beta" {
		t.Fatalf("gemini user overrides lost: %+v", gem)
	}
	if len(gem.Models) != len(embeddedGemini.Models) {
		t.Fatalf("gemini models len=%d, want %d", len(gem.Models), len(embeddedGemini.Models))
	}
	for i, m := range gem.Models {
		if m.ID != embeddedGemini.Models[i].ID {
			t.Fatalf("gemini model[%d]=%q, want %q", i, m.ID, embeddedGemini.Models[i].ID)
		}
	}
	p, ok := c.Get("custom")
	if !ok || p.BaseURL != "http://127.0.0.1:9999" || len(p.Models) != 1 || p.Models[0].ID != "my-local" {
		t.Fatal("custom override was changed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Refresh(ctx); err == nil {
		t.Fatal("canceled refresh did not stop")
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

func TestAnthropicPromptCacheBreakpointsEndToEnd(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "text/event-stream")
		if len(bodies) == 1 {
			fmt.Fprint(w, strings.Join([]string{
				`event: message_start`,
				`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"stop_reason":null,"usage":{"input_tokens":10,"cache_creation_input_tokens":120,"cache_read_input_tokens":0,"output_tokens":1}}}`,
				``,
				`event: content_block_start`,
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}`,
				``,
				`event: content_block_delta`,
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
				``,
				`event: content_block_stop`,
				`data: {"type":"content_block_stop","index":0}`,
				``,
				`event: message_delta`,
				`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
				``,
				`event: message_stop`,
				`data: {"type":"message_stop"}`,
				``,
				``,
			}, "\n"))
			return
		}
		fmt.Fprint(w, strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"stop_reason":null,"usage":{"input_tokens":5,"cache_creation_input_tokens":20,"cache_read_input_tokens":120,"output_tokens":1}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":0}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
			``,
		}, "\n"))
	}))
	defer srv.Close()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("be concise"), 0600); err != nil {
		t.Fatal(err)
	}
	creds, err := OpenCredentials(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLA_API_KEY_ANTHROPIC", "test-key")
	baseFactory := DefaultFactory(creds, nil)
	tool := fantasy.NewAgentTool("lookup", "lookup data", func(_ context.Context, _ struct{}, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
		return fantasy.NewTextResponse("found"), nil
	})
	runner := New(root, Config{
		Factory: func(ctx context.Context, cfg ModelConfig) (fantasy.LanguageModel, error) {
			cfg.BaseURL = srv.URL
			return baseFactory(ctx, cfg)
		},
		Tools: func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
			return []fantasy.AgentTool{tool}, nil
		},
	})

	var usages []Usage
	err = runner.Run(context.Background(), session.Request{SessionID: "anth-1", Model: "anthropic/claude-sonnet-4-5", Prompt: "go", CWD: root}, func(e session.Event) {
		if e.Type == "usage" {
			var u Usage
			_ = json.Unmarshal(e.Data, &u)
			usages = append(usages, u)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	hasCacheControl := func(block map[string]any) bool {
		cc, _ := block["cache_control"].(map[string]any)
		return cc != nil && cc["type"] == "ephemeral"
	}
	lastBlock := func(msg map[string]any) map[string]any {
		content := msg["content"].([]any)
		return content[len(content)-1].(map[string]any)
	}
	// Step 1: system[0] and user message have ephemeral cache_control.
	sys1 := bodies[0]["system"].([]any)[0].(map[string]any)
	msgs1 := bodies[0]["messages"].([]any)
	if !hasCacheControl(sys1) || !hasCacheControl(lastBlock(msgs1[len(msgs1)-1].(map[string]any))) {
		t.Fatalf("step 1 missing cache_control: sys=%v msgs=%v", sys1, msgs1)
	}
	// Step 2: system[0] keeps cache_control; rolling breakpoint moves from user message to tool_result.
	sys2 := bodies[1]["system"].([]any)[0].(map[string]any)
	msgs2 := bodies[1]["messages"].([]any)
	if !hasCacheControl(sys2) {
		t.Fatalf("step 2 system missing cache_control: %v", sys2)
	}
	if hasCacheControl(lastBlock(msgs2[0].(map[string]any))) {
		t.Fatalf("step 2 stale breakpoint remained on earlier message: %v", msgs2[0])
	}
	if !hasCacheControl(lastBlock(msgs2[len(msgs2)-1].(map[string]any))) {
		t.Fatalf("step 2 last message missing cache_control: %v", msgs2[len(msgs2)-1])
	}
	if len(usages) != 2 || usages[1].CacheRead != 120 || usages[1].CacheWrite != 20 {
		t.Fatalf("unexpected usages: %+v", usages)
	}
}

func TestOpenAIPromptCacheKeyEndToEnd(t *testing.T) {
	var keys []any
	var hasKey []bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		v, ok := body["prompt_cache_key"]
		hasKey = append(hasKey, ok)
		keys = append(keys, v)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	creds, err := OpenCredentials(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLA_API_KEY_OPENAI", "test-key")
	baseFactory := DefaultFactory(creds, nil)
	runner := New(t.TempDir(), Config{
		Factory: func(ctx context.Context, cfg ModelConfig) (fantasy.LanguageModel, error) {
			cfg.BaseURL = srv.URL
			return baseFactory(ctx, cfg)
		},
	})
	for _, sid := range []string{"sess-openai-1", ""} {
		if err := runner.Run(context.Background(), session.Request{SessionID: sid, Model: "openai/gpt-4o", Prompt: "hi"}, func(session.Event) {}); err != nil {
			t.Fatalf("Run(%q): %v", sid, err)
		}
	}
	if len(keys) != 2 || !hasKey[0] || keys[0] != "sess-openai-1" || hasKey[1] {
		t.Fatalf("hasKey=%v keys=%v", hasKey, keys)
	}
}

func TestBuildContextMessagesPreservesToolsAndImages(t *testing.T) {
	image := session.Image{Name: "x.png", MediaType: "image/png", Data: []byte("image")}
	history := []session.Message{
		{Role: "user", Text: "read file", Images: []session.Image{image}},
		{Role: "tool", ToolID: "call", ToolName: "read", ToolInput: `{"path":"file"}`, Text: "file contents"},
		{Role: "assistant", Text: "done"},
	}
	msgs, _, _ := buildContextMessages(history, "what did it say?", 1)
	if len(msgs) != 5 || len(msgs[0].Content) != 2 {
		t.Fatalf("messages=%#v", msgs)
	}
	if part, ok := msgs[0].Content[1].(fantasy.FilePart); !ok || part.MediaType != image.MediaType || string(part.Data) != "image" {
		t.Fatalf("image part=%#v", msgs[0].Content[1])
	}
	if call, ok := msgs[1].Content[0].(fantasy.ToolCallPart); !ok || call.ToolCallID != "call" || call.Input != `{"path":"file"}` {
		t.Fatalf("call=%#v", msgs[1])
	}
	if result, ok := msgs[2].Content[0].(fantasy.ToolResultPart); !ok || result.ToolCallID != "call" || result.Output.(fantasy.ToolResultOutputContentText).Text != "file contents" {
		t.Fatalf("result=%#v", msgs[2])
	}
}

// TestCatalogProviderToolLoopE2E exercises OpenCatalog -> DefaultFactory ->
// Runner.Run -> tool execution -> multi-step completion across all catalog
// protocol families (including persisted legacy gemini "completions" and
// OpenAI-compatible streams that emit finish_reason="stop" with tool_calls).
func TestCatalogProviderToolLoopE2E(t *testing.T) {
	type sseCase struct {
		name      string
		provider  string
		protocol  string
		basePath  string
		model     string
		envKey    string
		wantPath  string
		step1SSE  string
		step2SSE  string
		wantSteps int
		wantTool  bool
	}
	cases := []sseCase{
		{
			name:      "gemini persisted completions routes to native google and executes tool",
			provider:  "gemini",
			protocol:  "completions",
			basePath:  "/v1beta",
			model:     "gemini/gemini-2.5-flash",
			envKey:    "RLA_API_KEY_GEMINI",
			wantPath:  "/v1beta/models/gemini-2.5-flash:streamGenerateContent",
			step1SSE:  "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"lookup\",\"args\":{\"q\":\"hi\"}}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":5,\"totalTokenCount\":15}}\n\n",
			step2SSE:  "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"done\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":20,\"candidatesTokenCount\":2,\"totalTokenCount\":22}}\n\n",
			wantSteps: 2,
			wantTool:  true,
		},
		{
			name:      "messages protocol (kimi-coding) executes tool",
			provider:  "kimi-coding",
			protocol:  "messages",
			model:     "kimi-coding/k2",
			envKey:    "RLA_API_KEY_KIMI_CODING",
			wantPath:  "/v1/messages",
			step1SSE:  "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"k2\",\"content\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"lookup\",\"input\":{}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\":\\\"hi\\\"}\"}}\n\nevent: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":5}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			step2SSE:  "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m2\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"k2\",\"content\":[],\"usage\":{\"input_tokens\":20,\"output_tokens\":0}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"done\"}}\n\nevent: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			wantSteps: 2,
			wantTool:  true,
		},
		{
			name:      "openai-compatible keyless local tool_call with finish_reason=stop executes tool",
			provider:  "custom-compat",
			protocol:  "openai-compatible",
			model:     "custom-compat/m",
			wantPath:  "/chat/completions",
			step1SSE:  "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":\\\"hi\\\"}\"}}]},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			step2SSE:  "data: {\"id\":\"2\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"done\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"total_tokens\":12}}\n\ndata: [DONE]\n\n",
			wantSteps: 2,
			wantTool:  true,
		},
		{
			name:      "responses protocol (cortecs) routes to openai provider",
			provider:  "cortecs",
			protocol:  "responses",
			model:     "cortecs/gpt",
			envKey:    "RLA_API_KEY_CORTECS",
			wantPath:  "/chat/completions",
			step1SSE:  "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantSteps: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := 0
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/models" || r.URL.Path == "/props" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				step++
				paths = append(paths, r.URL.Path)
				w.Header().Set("Content-Type", "text/event-stream")
				if step == 1 {
					fmt.Fprint(w, tc.step1SSE)
					return
				}
				fmt.Fprint(w, tc.step2SSE)
			}))
			defer srv.Close()

			root := t.TempDir()
			persisted := map[string]ProviderConfig{
				tc.provider: {
					ID:        tc.provider,
					Name:      tc.provider,
					Protocol:  tc.protocol,
					BaseURL:   srv.URL + tc.basePath,
					Connected: true,
				},
			}
			blob, err := json.Marshal(persisted)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "providers.json"), blob, 0600); err != nil {
				t.Fatal(err)
			}
			cat, err := OpenCatalog(root)
			if err != nil {
				t.Fatal(err)
			}
			creds, err := OpenCredentials(root)
			if err != nil {
				t.Fatal(err)
			}
			if tc.envKey != "" {
				t.Setenv(tc.envKey, "test-key")
			}

			executed := false
			tool := fantasy.NewAgentTool("lookup", "lookup data", func(_ context.Context, _ struct{ Q string }, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
				executed = true
				return fantasy.NewTextResponse("tool-ok"), nil
			})
			runner := New(root, Config{
				Catalog:     cat,
				Credentials: creds,
				Factory:     DefaultFactory(creds, cat),
				Tools: func(context.Context, session.Request) ([]fantasy.AgentTool, error) {
					return []fantasy.AgentTool{tool}, nil
				},
			})
			var sawToolEnd bool
			var text strings.Builder
			if err := runner.Run(context.Background(), session.Request{Model: tc.model, Prompt: "go"}, func(ev session.Event) {
				switch ev.Type {
				case "tool_end":
					sawToolEnd = true
				case "delta":
					text.WriteString(ev.Text)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if step != tc.wantSteps {
				t.Fatalf("steps=%d, want %d (paths=%v)", step, tc.wantSteps, paths)
			}
			if len(paths) == 0 || paths[0] != tc.wantPath {
				t.Fatalf("paths=%v, want %q", paths, tc.wantPath)
			}
			if executed != tc.wantTool || sawToolEnd != tc.wantTool {
				t.Fatalf("executed=%v sawToolEnd=%v, want %v", executed, sawToolEnd, tc.wantTool)
			}
			if text.String() != "done" {
				t.Fatalf("text=%q, want %q", text.String(), "done")
			}
		})
	}
}

func TestOpenRouterRequiredHeadersAndMissingKey(t *testing.T) {
	dir := t.TempDir()
	cat, err := OpenCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := OpenCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Missing API key must fail with a categorized auth error before hitting network.
	factory := DefaultFactory(creds, cat)
	if _, err := factory(context.Background(), ModelConfig{Provider: "openrouter", Model: "anthropic/claude-sonnet-4.6"}); err == nil {
		t.Fatal("expected missing API key error for openrouter")
	} else {
		var ce *session.CategorizedError
		if !errors.As(err, &ce) || ce.Info.Category != "auth" {
			t.Fatalf("expected CategorizedError auth, got %T: %v", err, err)
		}
	}

	// 2. With an API key and embedded catalog DefaultHeaders, requests must
	// carry Authorization Bearer, Content-Type, HTTP-Referer, and X-Title.
	var capturedHeader http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedHeader = r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"anthropic/claude-sonnet-4.6\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1,\"total_tokens\":6}}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	embedded, ok := EmbeddedProvider("openrouter")
	if !ok {
		t.Fatal("expected embedded openrouter provider")
	}
	if embedded.DefaultHeaders["HTTP-Referer"] == "" || embedded.DefaultHeaders["X-Title"] == "" {
		t.Fatalf("expected embedded openrouter DefaultHeaders, got %#v", embedded.DefaultHeaders)
	}
	embedded.BaseURL = srv.URL
	if err := cat.Add(embedded); err != nil {
		t.Fatal(err)
	}
	if err := creds.Set("openrouter", "sk-or-test-key"); err != nil {
		t.Fatal(err)
	}

	runner := New(dir, Config{Catalog: cat, Credentials: creds, Factory: DefaultFactory(creds, cat)})
	var out strings.Builder
	if err := runner.Run(context.Background(), session.Request{Model: "openrouter/anthropic/claude-sonnet-4.6", Prompt: "hi"}, func(ev session.Event) {
		if ev.Type == "delta" {
			out.WriteString(ev.Text)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "ok" {
		t.Fatalf("out=%q, want ok", out.String())
	}
	if got := capturedHeader.Get("Authorization"); got != "Bearer sk-or-test-key" {
		t.Fatalf("Authorization=%q, want Bearer sk-or-test-key", got)
	}
	if got := capturedHeader.Get("Content-Type"); !strings.Contains(got, "application/json") {
		t.Fatalf("Content-Type=%q, want application/json", got)
	}
	if got := capturedHeader.Get("HTTP-Referer"); got == "" {
		t.Fatalf("missing HTTP-Referer header in %#v", capturedHeader)
	}
	if got := capturedHeader.Get("X-Title"); got == "" {
		t.Fatalf("missing X-Title header in %#v", capturedHeader)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func sseOKResponse(model string) *http.Response {
	body := fmt.Sprintf("data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1,\"total_tokens\":6}}\n\ndata: [DONE]\n\n", model)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestOpenRouterRealConstructorAndAuthScenarios(t *testing.T) {
	const modelID = "openrouter/google/gemma-4-26b-a4b-it:free"

	runWith := func(t *testing.T, setup func(t *testing.T, cat *Catalog, creds *CredentialStore)) (http.Header, string, int, error) {
		t.Helper()
		// Isolate env so host environment keys never leak into the test.
		t.Setenv("RLA_API_KEY_OPENROUTER", "")
		t.Setenv("OPENROUTER_API_KEY", "")
		t.Setenv("OPENAI_API_KEY", "")

		dir := t.TempDir()
		cat, err := OpenCatalog(dir)
		if err != nil {
			t.Fatal(err)
		}
		creds, err := OpenCredentials(dir)
		if err != nil {
			t.Fatal(err)
		}
		setup(t, cat, creds)

		var captured http.Header
		var reqURL string
		calls := 0
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			captured = r.Header.Clone()
			reqURL = r.URL.String()
			return sseOKResponse("google/gemma-4-26b-a4b-it:free"), nil
		})}

		runner := New(dir, Config{
			Catalog:     cat,
			Credentials: creds,
			Factory:     defaultFactoryWithClient(creds, cat, client),
		})
		var out strings.Builder
		err = runner.Run(context.Background(), session.Request{Model: modelID, Prompt: "hi"}, func(ev session.Event) {
			if ev.Type == "delta" {
				out.WriteString(ev.Text)
			}
		})
		if err == nil && out.String() != "ok" {
			t.Fatalf("out=%q, want ok", out.String())
		}
		return captured, reqURL, calls, err
	}

	t.Run("stored key via real openrouter.New", func(t *testing.T) {
		hdr, reqURL, calls, err := runWith(t, func(t *testing.T, _ *Catalog, creds *CredentialStore) {
			if err := creds.Set("openrouter", "sk-or-test-key"); err != nil {
				t.Fatal(err)
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls != 1 {
			t.Fatalf("calls=%d, want 1", calls)
		}
		if reqURL != "https://openrouter.ai/api/v1/chat/completions" {
			t.Fatalf("url=%q", reqURL)
		}
		if got := hdr.Get("Authorization"); got != "Bearer sk-or-test-key" {
			t.Fatalf("Authorization=%q, want Bearer sk-or-test-key", got)
		}
		if hdr.Get("HTTP-Referer") == "" || hdr.Get("X-Title") == "" {
			t.Fatalf("missing OpenRouter attribution headers: %#v", hdr)
		}
	})

	t.Run("RLA_API_KEY_OPENROUTER env fallback", func(t *testing.T) {
		hdr, _, _, err := runWith(t, func(t *testing.T, _ *Catalog, _ *CredentialStore) {
			t.Setenv("RLA_API_KEY_OPENROUTER", "sk-or-rla-env")
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := hdr.Get("Authorization"); got != "Bearer sk-or-rla-env" {
			t.Fatalf("Authorization=%q, want Bearer sk-or-rla-env", got)
		}
		if hdr.Get("HTTP-Referer") == "" || hdr.Get("X-Title") == "" {
			t.Fatalf("missing OpenRouter attribution headers: %#v", hdr)
		}
	})

	t.Run("OPENROUTER_API_KEY env fallback", func(t *testing.T) {
		hdr, _, _, err := runWith(t, func(t *testing.T, _ *Catalog, _ *CredentialStore) {
			t.Setenv("OPENROUTER_API_KEY", "sk-or-std-env")
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := hdr.Get("Authorization"); got != "Bearer sk-or-std-env" {
			t.Fatalf("Authorization=%q, want Bearer sk-or-std-env", got)
		}
	})

	t.Run("empty stored value does not block env fallback", func(t *testing.T) {
		hdr, _, _, err := runWith(t, func(t *testing.T, _ *Catalog, creds *CredentialStore) {
			if err := creds.Set("openrouter", "   "); err != nil {
				t.Fatal(err)
			}
			t.Setenv("OPENROUTER_API_KEY", "sk-or-std-env")
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := hdr.Get("Authorization"); got != "Bearer sk-or-std-env" {
			t.Fatalf("Authorization=%q, want Bearer sk-or-std-env", got)
		}
	})

	t.Run("whitespace and Bearer prefix normalized", func(t *testing.T) {
		hdr, _, _, err := runWith(t, func(t *testing.T, _ *Catalog, creds *CredentialStore) {
			if err := creds.Set("openrouter", "  Bearer sk-or-trimmed-key\n"); err != nil {
				t.Fatal(err)
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := hdr.Get("Authorization"); got != "Bearer sk-or-trimmed-key" {
			t.Fatalf("Authorization=%q, want Bearer sk-or-trimmed-key", got)
		}
	})

	t.Run("DefaultHeaders auth entries cannot clobber Bearer auth", func(t *testing.T) {
		hdr, _, _, err := runWith(t, func(t *testing.T, cat *Catalog, creds *CredentialStore) {
			if err := creds.Set("openrouter", "sk-or-test-key"); err != nil {
				t.Fatal(err)
			}
			embedded, ok := EmbeddedProvider("openrouter")
			if !ok {
				t.Fatal("missing embedded openrouter")
			}
			embedded.DefaultHeaders["Authorization"] = ""
			embedded.DefaultHeaders["x-api-key"] = "stale"
			if err := cat.Add(embedded); err != nil {
				t.Fatal(err)
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := hdr.Get("Authorization"); got != "Bearer sk-or-test-key" {
			t.Fatalf("Authorization=%q, want Bearer sk-or-test-key", got)
		}
		if got := hdr.Get("x-api-key"); got != "" {
			t.Fatalf("expected x-api-key stripped, got %q", got)
		}
		if hdr.Get("HTTP-Referer") == "" || hdr.Get("X-Title") == "" {
			t.Fatalf("missing OpenRouter attribution headers: %#v", hdr)
		}
	})

	t.Run("missing key fails before network with actionable next step", func(t *testing.T) {
		_, _, calls, err := runWith(t, func(t *testing.T, _ *Catalog, _ *CredentialStore) {})
		if err == nil {
			t.Fatal("expected error")
		}
		if calls != 0 {
			t.Fatalf("expected 0 network calls when key missing, got %d", calls)
		}
		var ce *session.CategorizedError
		if !errors.As(err, &ce) || ce.Info.Category != "auth" {
			t.Fatalf("expected CategorizedError auth, got %T: %v", err, err)
		}
		if !strings.Contains(ce.Info.NextStep, "/connect openrouter") || !strings.Contains(ce.Info.NextStep, "OPENROUTER_API_KEY") {
			t.Fatalf("unexpected NextStep: %q", ce.Info.NextStep)
		}
	})

	t.Run("key with internal whitespace fails before network without claiming missing", func(t *testing.T) {
		_, _, calls, err := runWith(t, func(t *testing.T, _ *Catalog, creds *CredentialStore) {
			malformed := strings.Repeat("a", 67) + " b"
			if err := creds.Set("openrouter", malformed); err != nil {
				t.Fatal(err)
			}
		})
		if err == nil {
			t.Fatal("expected error")
		}
		if calls != 0 {
			t.Fatalf("expected 0 network calls for whitespace key, got %d", calls)
		}
		var ce *session.CategorizedError
		if !errors.As(err, &ce) || ce.Info.Category != "auth" {
			t.Fatalf("expected CategorizedError auth, got %T: %v", err, err)
		}
		if strings.Contains(strings.ToLower(ce.Info.Message), "missing") {
			t.Fatalf("expected invalid/whitespace error rather than missing, got %q", ce.Info.Message)
		}
		if !strings.Contains(ce.Info.Message, "whitespace") || !strings.Contains(ce.Info.NextStep, "/connect openrouter") {
			t.Fatalf("unexpected error info: %+v", ce.Info)
		}
	})

	t.Run("exact persisted state shape without default_headers via Runner.Run", func(t *testing.T) {
		t.Setenv("RLA_API_KEY_OPENROUTER", "")
		t.Setenv("OPENROUTER_API_KEY", "")
		t.Setenv("OPENAI_API_KEY", "")

		dir := t.TempDir()
		fakeKey := "sk-or-v1-" + strings.Repeat("x", 60) // 69 chars
		if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(fmt.Sprintf(`{"openrouter":%q}`, fakeKey)), 0600); err != nil {
			t.Fatal(err)
		}
		provsJSON := `{"openrouter":{"id":"openrouter","name":"openrouter","protocol":"completions","base_url":"https://openrouter.ai/api/v1","models":[{"id":"google/gemma-4-26b-a4b-it:free","context_window":262144,"max_output":16384,"reasoning":true,"reasoning_options":["low","medium","high"]}],"connected":true}}`
		if err := os.WriteFile(filepath.Join(dir, "providers.json"), []byte(provsJSON), 0600); err != nil {
			t.Fatal(err)
		}

		cat, err := OpenCatalog(dir)
		if err != nil {
			t.Fatal(err)
		}
		creds, err := OpenCredentials(dir)
		if err != nil {
			t.Fatal(err)
		}
		var captured http.Header
		var reqURL string
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				captured = r.Header.Clone()
				reqURL = r.URL.String()
				return sseOKResponse("google/gemma-4-26b-a4b-it:free"), nil
			}),
		}
		runner := New(dir, Config{
			Catalog:     cat,
			Credentials: creds,
			Factory:     defaultFactoryWithClient(creds, cat, client),
		})
		var out strings.Builder
		if err := runner.Run(context.Background(), session.Request{Model: modelID, Prompt: "hi"}, func(ev session.Event) {
			if ev.Type == "delta" {
				out.WriteString(ev.Text)
			}
		}); err != nil {
			t.Fatalf("unexpected Runner.Run error: %v", err)
		}
		if out.String() != "ok" {
			t.Fatalf("out=%q, want ok", out.String())
		}
		if reqURL != "https://openrouter.ai/api/v1/chat/completions" {
			t.Fatalf("url=%q", reqURL)
		}
		if got := captured.Get("Authorization"); got != "Bearer "+fakeKey {
			t.Fatalf("Authorization=%q, want Bearer %s", got, fakeKey)
		}
		if captured.Get("HTTP-Referer") == "" || captured.Get("X-Title") == "" {
			t.Fatalf("missing OpenRouter attribution headers: %#v", captured)
		}
	})
}

func TestSanitizeDefaultHeadersAcrossProtocolsAndLocalNoKey(t *testing.T) {
	t.Setenv("RLA_API_KEY_OPENAI", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("RLA_API_KEY_ANTHROPIC", "")
	t.Setenv("ANTHROPIC_API_KEY", "")

	dir := t.TempDir()
	cat, err := OpenCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := OpenCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Local openai-compatible server with no key must still work.
	var localAuth string
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"local-m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer localSrv.Close()
	if err := cat.Add(ProviderConfig{
		ID:       "local-llm",
		Protocol: "openai-compatible",
		BaseURL:  localSrv.URL + "/v1",
		Models:   []ModelInfo{{ID: "local-m"}},
	}); err != nil {
		t.Fatal(err)
	}
	runner := New(dir, Config{Catalog: cat, Credentials: creds, Factory: DefaultFactory(creds, cat)})
	if err := runner.Run(context.Background(), session.Request{Model: "local-llm/local-m", Prompt: "hi"}, func(session.Event) {}); err != nil {
		t.Fatalf("local no-key run failed: %v", err)
	}
	if localAuth != "" {
		t.Fatalf("expected empty Authorization for keyless local endpoint, got %q", localAuth)
	}

	// OpenAI and Anthropic must strip auth-bearing DefaultHeaders so they cannot clobber provider auth.
	sanitized := sanitizeDefaultHeaders(map[string]string{
		"Authorization":  "Bearer stale",
		"X-Api-Key":      "stale",
		"X-Goog-Api-Key": "stale",
		"Api-Key":        "stale",
		"X-Custom":       "keep",
	})
	if len(sanitized) != 1 || sanitized["X-Custom"] != "keep" {
		t.Fatalf("sanitized=%#v, want only X-Custom=keep", sanitized)
	}
}

func TestTurnEndHookRunsAfterTurn(t *testing.T) {
	dir := t.TempDir()
	cat, err := OpenCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := OpenCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"local-m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	if err := cat.Add(ProviderConfig{
		ID:       "local-llm",
		Protocol: "openai-compatible",
		BaseURL:  srv.URL + "/v1",
		Models:   []ModelInfo{{ID: "local-m"}},
	}); err != nil {
		t.Fatal(err)
	}
	var hookCalls int
	var hookPrompt string
	var hookErr error
	runner := New(dir, Config{
		Catalog:     cat,
		Credentials: creds,
		Factory:     DefaultFactory(creds, cat),
		TurnEndHooks: []TurnEndHook{
			func(_ context.Context, req session.Request, err error) {
				hookCalls++
				hookPrompt = req.Prompt
				hookErr = err
			},
		},
	})
	if err := runner.Run(context.Background(), session.Request{Model: "local-llm/local-m", Prompt: "hi"}, func(session.Event) {}); err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if hookCalls != 1 || hookPrompt != "hi" || hookErr != nil {
		t.Fatalf("unexpected TurnEndHook state: calls=%d prompt=%q err=%v", hookCalls, hookPrompt, hookErr)
	}
}
