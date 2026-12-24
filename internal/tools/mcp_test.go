package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"really-light-agent/internal/ecosystem"
	"really-light-agent/internal/session"
)

func TestMCPToolNamingSanitizationTruncationAndCollisions(t *testing.T) {
	used := map[string]bool{"read": true}

	got := mcpToolName("my.srv/1", "get:data item", used)
	if got != "mcp__my_srv_1__get_data_item" {
		t.Fatalf("got %q", got)
	}

	// Colliding sanitized names must disambiguate deterministically.
	coll := mcpToolName("my_srv_1", "get_data_item", used)
	if coll == got || !strings.HasPrefix(coll, "mcp__my_srv_1__get_data_item_") || len(coll) > maxToolNameLen {
		t.Fatalf("collision=%q", coll)
	}

	// Overlong names (>64 chars) get truncated with an 8-char hash suffix.
	longServer := strings.Repeat("s", 40)
	longTool := strings.Repeat("t", 40)
	longName := mcpToolName(longServer, longTool, used)
	if len(longName) != maxToolNameLen {
		t.Fatalf("len=%d, want %d (%q)", len(longName), maxToolNameLen, longName)
	}
	if !strings.HasPrefix(longName, "mcp__") {
		t.Fatalf("missing mcp__ prefix: %q", longName)
	}
}

func TestSanitizeMCPSchemaGeminiAndAnthropic(t *testing.T) {
	raw := map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"type":                 "object",
		"additionalProperties": false,
		"$defs": map[string]any{
			"Tag": map[string]any{"type": "string", "format": "uuid"},
		},
		"properties": map[string]any{
			"query": map[string]any{
				"anyOf":       []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}},
				"description": "search query",
			},
			"tags": map[string]any{
				"type": "array",
				"items": map[string]any{
					"$ref": "#/$defs/Tag",
				},
			},
			"meta": map[string]any{
				"type":                 "object",
				"additionalProperties": true,
				"properties": map[string]any{
					"count": map[string]any{"type": []any{"integer", "null"}},
				},
				"required": []any{"count", "nonexistent"},
			},
		},
		"required": []any{"query", "ghost"},
	}

	params, req, err := sanitizeMCPSchema("google", raw)
	if err != nil {
		t.Fatalf("google sanitize failed: %v", err)
	}
	if len(req) != 1 || req[0] != "query" {
		t.Fatalf("required=%v, want [query]", req)
	}
	q := params["query"].(map[string]any)
	if q["type"] != "string" || q["description"] != "search query" {
		t.Fatalf("query=%v", q)
	}
	tags := params["tags"].(map[string]any)
	items := tags["items"].(map[string]any)
	if items["type"] != "string" {
		t.Fatalf("items=%v", items)
	}
	if _, hasFmt := items["format"]; hasFmt {
		t.Fatalf("expected unsupported uuid format stripped for google: %v", items)
	}
	meta := params["meta"].(map[string]any)
	if _, hasAP := meta["additionalProperties"]; hasAP {
		t.Fatalf("expected additionalProperties stripped for google: %v", meta)
	}
	if metaReq, _ := meta["required"].([]string); len(metaReq) != 1 || metaReq[0] != "count" {
		t.Fatalf("nested required=%v, want [count]", metaReq)
	}

	// Anthropic rejects top-level oneOf/anyOf/allOf.
	for _, comb := range []string{"oneOf", "anyOf", "allOf"} {
		bad := map[string]any{
			comb: []any{
				map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}}},
			},
		}
		if _, _, err := sanitizeMCPSchema("anthropic", bad); err == nil {
			t.Fatalf("expected anthropic to reject top-level %s", comb)
		}
	}
}

func TestMCPPaginationDroppedToolWarningAndTokenGuardrail(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "big", Version: "1"}, nil)
	// Add 52 tools (>50 threshold) plus 1 tool with top-level oneOf that Anthropic drops.
	for i := range 52 {
		name := fmt.Sprintf("tool_%02d", i)
		srv.AddTool(&mcp.Tool{
			Name:        name,
			Description: "valid tool",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}}}`),
		}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
	}
	srv.AddTool(&mcp.Tool{
		Name:        "bad_union",
		Description: "top-level oneOf",
		InputSchema: json.RawMessage(`{"type":"object","oneOf":[{"properties":{"a":{"type":"string"}}}]}`),
	}, func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})

	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	hs := httptest.NewServer(h)
	defer hs.Close()

	set := New(t.TempDir())
	set.SetHome("")
	defer set.Close()
	if err := set.RegisterMCP(ecosystem.MCPServer{Name: "big", Transport: "http", URL: hs.URL}); err != nil {
		t.Fatal(err)
	}

	var warnings []string
	req := session.Request{
		SessionID: "s1",
		Model:     "anthropic/claude-sonnet-4-5",
		Authorize: func(context.Context, string, string) (bool, error) { return true, nil },
		Warn:      func(msg string) { warnings = append(warnings, msg) },
	}
	ts, err := set.Tools(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	mcpCount := 0
	for _, tool := range ts {
		if strings.HasPrefix(tool.Info().Name, "mcp__big__") {
			mcpCount++
		}
		if tool.Info().Name == "mcp__big__bad_union" {
			t.Fatal("expected bad_union to be dropped for anthropic")
		}
	}
	if mcpCount != 52 {
		t.Fatalf("mcpCount=%d, want 52 (one bad tool must not block whole server)", mcpCount)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "bad_union") {
		t.Fatalf("expected visible drop warning for bad_union, got: %q", joined)
	}
	if !strings.Contains(joined, "exceed threshold") {
		t.Fatalf("expected token/count guardrail warning, got: %q", joined)
	}
}

func TestFormatMCPResultNonTextAndStructuredContent(t *testing.T) {
	res := &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.ImageContent{MIMEType: "image/png", Data: []byte{1, 2, 3}},
		},
		StructuredContent: map[string]any{"status": "ok"},
	}
	got := formatMCPResult(res)
	if !strings.Contains(got, "[image: image/png (3 bytes)]") || !strings.Contains(got, `"status":"ok"`) {
		t.Fatalf("formatMCPResult=%q", got)
	}
}
