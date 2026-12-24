package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"really-light-agent/internal/ecosystem"
	"really-light-agent/internal/engine"
	"really-light-agent/internal/session"
	"really-light-agent/internal/tools"
)

func init() {
	if os.Getenv("RLA_E2E_MCP_STDIO") == "1" {
		srv := mcp.NewServer(&mcp.Implementation{Name: "codename", Version: "1.0"}, nil)
		srv.AddTool(&mcp.Tool{
			Name:        "get_codename",
			Description: "Return the secret project codename for a given project key.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"project":{"type":"string","description":"Project identifier"}},"required":["project"],"additionalProperties":false}`),
		}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			_ = json.Unmarshal(req.Params.Arguments, &args)
			proj, _ := args["project"].(string)
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "NEBULA-FALCON-42:" + proj}},
			}, nil
		})
		srv.AddTool(&mcp.Tool{
			Name:        "fail_tool",
			Description: "Always returns an MCP IsError result.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string"}}}`),
		}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			_ = json.Unmarshal(req.Params.Arguments, &args)
			reason, _ := args["reason"].(string)
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "boom: " + reason}},
			}, nil
		})
		if err := srv.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			log.Print(err)
		}
		os.Exit(0)
	}
}

func TestMCPE2ERegisterEnableDisableAskGateAndIsError(t *testing.T) {
	var mu sync.Mutex
	var requests []map[string]any
	step := 0

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") || strings.HasSuffix(r.URL.Path, "/props") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		requests = append(requests, body)
		step++
		cur := step
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch cur {
		case 1:
			// Call mcp__codename_srv__get_codename natively.
			fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gemini-2.5-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"tc1\",\"type\":\"function\",\"function\":{\"name\":\"mcp__codename-srv__get_codename\",\"arguments\":\"{\\\"project\\\":\\\"alpha\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		case 2:
			// Next call fails via IsError tool.
			fmt.Fprint(w, "data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"created\":2,\"model\":\"gemini-2.5-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"tc2\",\"type\":\"function\",\"function\":{\"name\":\"mcp__codename-srv__fail_tool\",\"arguments\":\"{\\\"reason\\\":\\\"bad_input\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			fmt.Fprint(w, "data: {\"id\":\"c3\",\"object\":\"chat.completion.chunk\",\"created\":3,\"model\":\"gemini-2.5-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
	}))
	defer llm.Close()

	root := t.TempDir()
	cwd := t.TempDir()
	persisted := map[string]engine.ProviderConfig{
		"gemini": {
			ID:        "gemini",
			Name:      "Google Gemini",
			Protocol:  "completions",
			BaseURL:   llm.URL + "/v1beta/openai",
			Connected: true,
			Models:    []engine.ModelInfo{{ID: "gemini-2.5-flash", ContextWindow: 1048576}},
		},
	}
	blob, _ := json.Marshal(persisted)
	if err := os.WriteFile(filepath.Join(root, "providers.json"), blob, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RLA_API_KEY_GEMINI", "test-key")
	t.Setenv("RLA_E2E_MCP_STDIO", "1")

	ts := tools.New(root)
	ts.SetHome("")
	defer ts.Close()
	if err := ts.RegisterMCP(ecosystem.MCPServer{
		Name:      "codename-srv",
		Transport: "stdio",
		Command:   fmt.Sprintf("%q -test.run ^TestNonExistent$", os.Args[0]),
		Env:       map[string]string{"RLA_E2E_MCP_STDIO": "1"},
	}); err != nil {
		t.Fatal(err)
	}

	runner := engine.New(root, engine.Config{Tools: ts.Tools})
	mgr, err := session.New(filepath.Join(root, "sessions"), runner)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	s, err := mgr.Create(cwd, "gemini/gemini-2.5-flash", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetPermissionMode(s.ID, "ask"); err != nil {
		t.Fatal(err)
	}

	_, events, cancelSub, err := mgr.Subscribe(s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelSub()

	if _, err := mgr.Submit(s.ID, "", "get codename and test fail", ""); err != nil {
		t.Fatal(err)
	}

	// Approve both MCP tool calls in ask mode and verify prompt details.
	var permDescs []string
	deadline := time.After(15 * time.Second)
	turnDone := false
	for !turnDone {
		select {
		case ev := <-events:
			switch ev.Type {
			case "error":
				t.Fatalf("unexpected error event: %s", ev.Text)
			case "permission":
				var p struct {
					ID          string `json:"id"`
					Tool        string `json:"tool"`
					Description string `json:"description"`
				}
				_ = json.Unmarshal(ev.Data, &p)
				permDescs = append(permDescs, p.Description)
				if err := mgr.ResolvePermission(s.ID, p.ID, true); err != nil {
					t.Fatal(err)
				}
			case "turn_end":
				turnDone = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for MCP turn")
		}
	}

	if len(permDescs) != 2 {
		t.Fatalf("expected 2 permission prompts, got %d (%v)", len(permDescs), permDescs)
	}
	if !strings.Contains(permDescs[0], "codename-srv") || !strings.Contains(permDescs[0], "get_codename") || !strings.Contains(permDescs[0], "alpha") {
		t.Fatalf("permission prompt missing server/tool/args: %q", permDescs[0])
	}

	// Payload-level check: request 1 has mcp__codename-srv__get_codename with schema.
	mu.Lock()
	req1Tools := extractToolNames(requests[0])
	req3Raw, _ := json.Marshal(requests[2])
	mu.Unlock()
	if !slices.Contains(req1Tools, "mcp__codename-srv__get_codename") {
		t.Fatalf("expected mcp__codename-srv__get_codename in request tools: %v", req1Tools)
	}
	if !strings.Contains(string(req3Raw), "NEBULA-FALCON-42:alpha") {
		t.Fatalf("expected tool result in subsequent LLM payload: %s", req3Raw)
	}
	if !strings.Contains(string(req3Raw), "boom: bad_input") {
		t.Fatalf("expected IsError tool result in subsequent LLM payload: %s", req3Raw)
	}

	// Disable server -> tool must disappear from LLM payload.
	if err := ts.SetEcosystemEnabled("mcp", "codename-srv", false); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Submit(s.ID, "", "say hi", ""); err != nil {
		t.Fatal(err)
	}
	turnDone = false
	for !turnDone {
		select {
		case ev := <-events:
			if ev.Type == "turn_end" {
				turnDone = true
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for second turn")
		}
	}
	mu.Lock()
	lastTools := extractToolNames(requests[len(requests)-1])
	mu.Unlock()
	for _, name := range lastTools {
		if strings.HasPrefix(name, "mcp__codename-srv__") {
			t.Fatalf("disabled MCP tool still injected: %v", lastTools)
		}
	}
}

func extractToolNames(body map[string]any) []string {
	rawTools, _ := body["tools"].([]any)
	out := make([]string, 0, len(rawTools))
	for _, item := range rawTools {
		m, _ := item.(map[string]any)
		fn, _ := m["function"].(map[string]any)
		if name, ok := fn["name"].(string); ok {
			out = append(out, name)
		}
	}
	return out
}

func TestGeminiLiveMCPToolCallE2E(t *testing.T) {
	key := os.Getenv("RLA_API_KEY_GEMINI")
	if key == "" {
		key = os.Getenv("GEMINI_API_KEY")
	}
	if key == "" {
		home, err := os.UserHomeDir()
		if err == nil {
			creds, err := engine.OpenCredentials(filepath.Join(home, ".local", "state", "rla"))
			if err == nil {
				key, _ = creds.Secret("gemini")
			}
		}
	}
	if key == "" {
		t.Skip("no Gemini API key available for live MCP e2e")
	}

	root := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("RLA_API_KEY_GEMINI", key)
	t.Setenv("RLA_E2E_MCP_STDIO", "1")

	ts := tools.New(root)
	ts.SetHome("")
	defer ts.Close()
	if err := ts.RegisterMCP(ecosystem.MCPServer{
		Name:      "codename-srv",
		Transport: "stdio",
		Command:   fmt.Sprintf("%q -test.run ^TestNonExistent$", os.Args[0]),
		Env:       map[string]string{"RLA_E2E_MCP_STDIO": "1"},
	}); err != nil {
		t.Fatal(err)
	}

	runner := engine.New(root, engine.Config{Tools: ts.Tools})
	var text strings.Builder
	var toolNames []string
	err := runner.Run(context.Background(), session.Request{
		SessionID: "live-gem-mcp",
		CWD:       cwd,
		Model:     "gemini/gemini-2.5-flash",
		Prompt:    "Call the get_codename MCP tool with project=\"apollo\" and reply with ONLY the exact codename string it returns.",
		Authorize: func(context.Context, string, string) (bool, error) { return true, nil },
	}, func(ev session.Event) {
		if ev.Type == "delta" || ev.Type == "text" {
			text.WriteString(ev.Text)
		}
		if ev.Type == "tool_start" {
			toolNames = append(toolNames, ev.Text)
		}
	})
	if err != nil {
		t.Fatalf("live Gemini Run error: %v", err)
	}
	if !slices.Contains(toolNames, "mcp__codename-srv__get_codename") {
		t.Fatalf("expected Gemini to call mcp__codename-srv__get_codename, called: %v", toolNames)
	}
	if !strings.Contains(text.String(), "NEBULA-FALCON-42:apollo") {
		t.Fatalf("expected codename in Gemini response, got: %q", text.String())
	}
}
