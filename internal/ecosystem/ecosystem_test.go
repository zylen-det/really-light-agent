package ecosystem

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"really-light-agent/internal/session"
)

func TestMain(m *testing.M) {
	if os.Getenv("RLA_MCP_HELPER") == "1" {
		srv := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
		srv.AddTool(&mcp.Tool{Name: "echo", InputSchema: json.RawMessage(`{"type":"object"}`)}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var x map[string]any
			_ = json.Unmarshal(req.Params.Arguments, &x)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: x["value"].(string)}}}, nil
		})
		if e := srv.Run(context.Background(), &mcp.StdioTransport{}); e != nil {
			log.Print(e)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func TestMCPHelper(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "echo", InputSchema: json.RawMessage(`{"type":"object"}`)}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var x map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &x)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: x["value"].(string)}}}, nil
	})
	if e := srv.Run(context.Background(), &mcp.StdioTransport{}); e != nil {
		t.Fatal(e)
	}
}
func TestCallMCPStdioRequiresApprovalAndCalls(t *testing.T) {
	ctx := context.Background()
	approved := false
	req := session.Request{SessionID: "test", Authorize: func(_ context.Context, _, _ string) (bool, error) { return approved, nil }}
	m := New(t.TempDir())
	m.AddMCP(MCPServer{Name: "fixture", Command: os.Args[0] + " -test.run TestMCPHelper", Env: map[string]string{"RLA_MCP_HELPER": "1"}, Trusted: true})
	if _, e := m.CallMCP(ctx, req, "fixture", "echo", map[string]any{"value": "x"}); e == nil {
		t.Fatal("unapproved MCP call succeeded")
	}
	approved = true
	out, e := m.CallMCP(ctx, req, "fixture", "echo", map[string]any{"value": "x"})
	if e != nil {
		t.Fatal(e)
	}
	if out != "x" {
		t.Fatalf("output=%q", out)
	}
	if b, e := m.Read(ctx, req, "xd://mcp/fixture"); e != nil || !strings.Contains(string(b), "echo") {
		t.Fatalf("schema read=%s err=%v", b, e)
	}
	if e = m.Close(); e != nil {
		t.Fatal(e)
	}
}

func TestGlobalSkillDisablePersistsAndBlocksRead(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("test skill"), 0600); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	if err := m.InstallSkill(source, "example"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEnabled("skill", "example", false); err != nil {
		t.Fatal(err)
	}
	m = New(root)
	items, err := m.ManagedList(context.Background(), "skill")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Enabled {
		t.Fatalf("persisted items: %+v", items)
	}
	req := session.Request{SessionID: "other", Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	if _, err := m.Read(context.Background(), req, "xd://skills/example"); err == nil {
		t.Fatal("disabled skill remains readable")
	}
}

func TestMCPRegistrationRequiresValidURLSchemeOrCommand(t *testing.T) {
	m := New(t.TempDir())
	if err := m.RegisterMCP(MCPServer{Name: "bad", Transport: "http", URL: "ftp://example.com"}); err == nil {
		t.Fatal("accepted unsupported scheme")
	}
	if err := m.RegisterMCP(MCPServer{Name: "ok", Transport: "http", URL: "http://example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEnabled("mcp", "ok", false); err != nil {
		t.Fatal(err)
	}
	items, err := New(m.root).ManagedList(context.Background(), "mcp")
	if err != nil || len(items) != 1 || items[0].Enabled {
		t.Fatalf("items=%+v err=%v", items, err)
	}
}
