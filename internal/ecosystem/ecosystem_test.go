package ecosystem

import (
	"context"
	"encoding/json"
	"log"
	"os"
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

func TestPluginManifestRequiresTrust(t *testing.T) {
	p := t.TempDir() + "/plugin.json"
	if e := os.WriteFile(p, []byte(`{"name":"demo","description":"safe"}`), 0600); e != nil {
		t.Fatal(e)
	}
	m := New(t.TempDir())
	if e := m.LoadPluginManifest(p, false); e == nil {
		t.Fatal("untrusted manifest accepted")
	}
	if e := m.LoadPluginManifest(p, true); e != nil {
		t.Fatal(e)
	}
	xs, e := m.Discover(context.Background(), session.Request{})
	if e != nil || len(xs) != 1 || xs[0].Name != "demo" {
		t.Fatalf("discover=%+v err=%v", xs, e)
	}
}
func TestInstallLocalPluginRequiresApproval(t *testing.T) {
	src := t.TempDir()
	if e := os.WriteFile(src+"/plugin.json", []byte(`{"name":"local"}`), 0600); e != nil {
		t.Fatal(e)
	}
	m := New(t.TempDir())
	req := session.Request{Authorize: func(_ context.Context, _, _ string) (bool, error) { return false, nil }}
	if _, e := m.InstallPlugin(context.Background(), req, src, ""); e == nil {
		t.Fatal("unapproved install succeeded")
	}
	req.Authorize = func(_ context.Context, _, _ string) (bool, error) { return true, nil }
	p, e := m.InstallPlugin(context.Background(), req, src, "local")
	if e != nil || p.Name != "local" {
		t.Fatalf("plugin=%+v err=%v", p, e)
	}
}
