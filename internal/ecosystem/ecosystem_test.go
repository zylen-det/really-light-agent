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
	if len(out.Content) == 0 || out.Content[0].(*mcp.TextContent).Text != "x" {
		t.Fatalf("output=%+v", out)
	}
	servers, warnings, e := m.EnabledMCPTools(ctx, req.SessionID)
	if e != nil || len(warnings) != 0 || len(servers) != 1 || len(servers[0].Tools) != 1 || servers[0].Tools[0].Name != "echo" {
		t.Fatalf("EnabledMCPTools=%+v warnings=%v err=%v", servers, warnings, e)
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
	m.SetHome("")
	if err := m.InstallSkill(source, "example"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEnabled("skill", "example", false); err != nil {
		t.Fatal(err)
	}
	m = New(root)
	m.SetHome("")
	items, err := m.ManagedList(context.Background(), "skill")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Enabled {
		t.Fatalf("persisted items: %+v", items)
	}
	if _, ok := m.SkillContent("example"); ok {
		t.Fatal("disabled skill remains accessible via SkillContent")
	}
}

func TestDiscoverIncludesHomeDirectorySkillsByDefault(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "home-skill")
	if err := os.MkdirAll(skillDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: home-skill\ndescription: from home\n---\nbody"), 0600); err != nil {
		t.Fatal(err)
	}
	// A skill in the state root must still be discovered alongside the home one.
	stateDir := filepath.Join(root, ".agents", "skills", "state-skill")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "SKILL.md"), []byte("---\nname: state-skill\ndescription: from state\n---\nbody"), 0600); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	m.SetHome(home)
	items, err := m.Discover(context.Background(), session.Request{})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, it := range items {
		if it.Kind == "skill" {
			found[it.Name] = true
		}
	}
	if !found["home-skill"] {
		t.Fatalf("home skill not discovered: %+v", items)
	}
	if !found["state-skill"] {
		t.Fatalf("state-root skill not discovered: %+v", items)
	}
	// The @-reference content path must resolve home skills too.
	body, ok := m.SkillContent("home-skill")
	if !ok || !strings.Contains(body, "from home") {
		t.Fatalf("SkillContent(home-skill)=%q ok=%v", body, ok)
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

	// Broken MCP server reports error health and can be removed.
	if err := m.RegisterMCP(MCPServer{Name: "broken", Transport: "stdio", Command: "/nonexistent/mcp-binary-xyz"}); err != nil {
		t.Fatal(err)
	}
	items, err = m.ManagedList(context.Background(), "mcp")
	if err != nil {
		t.Fatal(err)
	}
	var foundBroken *ManagedItem
	for i := range items {
		if items[i].Name == "broken" {
			foundBroken = &items[i]
		}
	}
	if foundBroken == nil || foundBroken.Health != "error" || foundBroken.Error == "" || !foundBroken.Removable {
		t.Fatalf("expected broken MCP with Health=error and Removable=true, got %+v", foundBroken)
	}
	if err := m.RemoveMCP("broken"); err != nil {
		t.Fatal(err)
	}
	items, err = m.ManagedList(context.Background(), "mcp")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Name == "broken" {
			t.Fatalf("broken MCP still present after RemoveMCP: %+v", it)
		}
	}
}

func TestEvictSessionClosesOnlyTargetSession(t *testing.T) {
	ctx := context.Background()
	m := New(t.TempDir())
	defer m.Close()
	m.AddMCP(MCPServer{Name: "fixture", Command: os.Args[0] + " -test.run TestMCPHelper", Env: map[string]string{"RLA_MCP_HELPER": "1"}, Trusted: true})

	reqA := session.Request{SessionID: "sess-a", Authorize: func(_ context.Context, _, _ string) (bool, error) { return true, nil }}
	reqB := session.Request{SessionID: "sess-b", Authorize: func(_ context.Context, _, _ string) (bool, error) { return true, nil }}
	if _, _, err := m.EnabledMCPTools(ctx, reqA.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.EnabledMCPTools(ctx, reqB.SessionID); err != nil {
		t.Fatal(err)
	}

	m.EvictSession(reqA.SessionID)

	m.mu.Lock()
	_, hasClientA := m.clients[reqA.SessionID+"\x00fixture"]
	_, hasCacheA := m.toolCache[reqA.SessionID+"\x00fixture"]
	_, hasClientB := m.clients[reqB.SessionID+"\x00fixture"]
	_, hasCacheB := m.toolCache[reqB.SessionID+"\x00fixture"]
	m.mu.Unlock()
	if hasClientA || hasCacheA {
		t.Fatalf("sess-a MCP state not cleared: client=%v cache=%v", hasClientA, hasCacheA)
	}
	if !hasClientB || !hasCacheB {
		t.Fatalf("sess-b MCP state unexpectedly cleared: client=%v cache=%v", hasClientB, hasCacheB)
	}

	// Evicted session reconnects transparently on next access.
	out, err := m.CallMCP(ctx, reqA, "fixture", "echo", map[string]any{"value": "reloaded"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Content) == 0 || out.Content[0].(*mcp.TextContent).Text != "reloaded" {
		t.Fatalf("unexpected output after reload: %+v", out)
	}
}
