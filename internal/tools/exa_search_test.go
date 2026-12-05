package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"really-light-agent/internal/session"
)

func TestExaMCPReceivesQueryAndPropagatesToolErrors(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "web_search_exa", InputSchema: json.RawMessage(`{"type":"object"}`)}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var input struct {
			Query      string `json:"query"`
			NumResults int    `json:"numResults"`
		}
		if err := json.Unmarshal(req.Params.Arguments, &input); err != nil {
			return nil, err
		}
		if input.Query == "fail" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "rate limited"}}}, nil
		}
		if input.Query != "test search" || input.NumResults != 3 {
			t.Errorf("arguments = %+v", input)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Title: example\nURL: https://example.com"}}}, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	srv := httptest.NewServer(h)
	defer srv.Close()
	got, err := searchExaMCP(context.Background(), srv.URL, "test search", 3)
	if err != nil || !strings.Contains(got, "https://example.com") {
		t.Fatalf("result=%q err=%v", got, err)
	}
	if _, err := searchExaMCP(context.Background(), srv.URL, "fail", 3); err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("tool error=%v", err)
	}
}

func TestExaMCPLive(t *testing.T) {
	if os.Getenv("RLA_TEST_EXA_LIVE") != "1" {
		t.Skip("set RLA_TEST_EXA_LIVE=1 for a live Exa search")
	}
	for _, name := range []string{"EXA_API_KEY", "TINYFISH_API_KEY", "RLA_SEARCH_URL"} {
		t.Setenv(name, "")
	}
	set := New(t.TempDir())
	defer set.Close()
	approved := false
	tool := toolByName(t, set, session.Request{Authorize: func(context.Context, string, string) (bool, error) { approved = true; return true, nil }}, "web_search")
	result, err := tool.Run(context.Background(), fantasy.ToolCall{Input: `{"query":"Go programming language official","num_results":2}`})
	if err != nil || result.IsError || !approved || !strings.Contains(result.Content, "https://") {
		t.Fatalf("result=%q approved=%v error=%v", result.Content, approved, err)
	}
}

func TestSearchAuthorizationAndOutputLimit(t *testing.T) {
	set := New(t.TempDir())
	defer set.Close()
	called := false
	set.ConfigureSearch(func(context.Context, string, int) (string, error) {
		called = true
		return strings.Repeat("x", 50000), nil
	})
	allowed := false
	tool := toolByName(t, set, session.Request{Authorize: func(context.Context, string, string) (bool, error) { return allowed, nil }}, "web_search")
	result, err := tool.Run(context.Background(), fantasy.ToolCall{Input: `{"query":"test"}`})
	if err != nil || !result.IsError || called {
		t.Fatalf("denied: %+v %v", result, err)
	}
	allowed = true
	result, err = tool.Run(context.Background(), fantasy.ToolCall{Input: `{"query":"test"}`})
	if err != nil || result.IsError || !called || len(result.Content) > maxReadBytes+50 || !strings.Contains(result.Content, "[search output truncated]") {
		t.Fatalf("output len=%d error=%v", len(result.Content), err)
	}
}
