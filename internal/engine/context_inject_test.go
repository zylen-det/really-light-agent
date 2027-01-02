package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"
)

func TestGlobalSystemContextReadWrite(t *testing.T) {
	root := t.TempDir()

	// Initially empty.
	if got := ReadGlobalSystemContext(root); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}

	// Write and read back.
	if err := WriteGlobalSystemContext(root, "Be helpful."); err != nil {
		t.Fatal(err)
	}
	if got := ReadGlobalSystemContext(root); got != "Be helpful." {
		t.Fatalf("got %q", got)
	}

	// Overwrite.
	if err := WriteGlobalSystemContext(root, "New content."); err != nil {
		t.Fatal(err)
	}
	if got := ReadGlobalSystemContext(root); got != "New content." {
		t.Fatalf("got %q", got)
	}

	// Delete with empty string.
	if err := WriteGlobalSystemContext(root, ""); err != nil {
		t.Fatal(err)
	}
	if got := ReadGlobalSystemContext(root); got != "" {
		t.Fatalf("expected empty after delete, got %q", got)
	}
}

func TestDiscoverAgentMD(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}

	// No AGENT.md anywhere — empty.
	if got := DiscoverAgentMD(sub); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}

	// Place AGENT.md in the sub directory.
	agentPath := filepath.Join(sub, "AGENT.md")
	if err := os.WriteFile(agentPath, []byte("  project rules  "), 0644); err != nil {
		t.Fatal(err)
	}
	if got := DiscoverAgentMD(sub); got != "project rules" {
		t.Fatalf("got %q", got)
	}

	// Parent lookup: AGENT.md only in root, CWD is sub.
	if err := os.Remove(agentPath); err != nil {
		t.Fatal(err)
	}
	parentAgent := filepath.Join(root, "AGENT.md")
	if err := os.WriteFile(parentAgent, []byte("parent agent"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := DiscoverAgentMD(sub); got != "parent agent" {
		t.Fatalf("got %q", got)
	}
}

func TestDiscoverAgentMDPrefersAgentsMD(t *testing.T) {
	dir := t.TempDir()

	// AGENTS.md wins when both exist in the same directory.
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("plural rules"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENT.md"), []byte("singular rules"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := DiscoverAgentMD(dir); got != "plural rules" {
		t.Fatalf("got %q", got)
	}

	// Without AGENTS.md, AGENT.md is the fallback.
	if err := os.Remove(filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if got := DiscoverAgentMD(dir); got != "singular rules" {
		t.Fatalf("got %q", got)
	}

	// Empty AGENTS.md falls through to AGENT.md in the same directory.
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("   "), 0644); err != nil {
		t.Fatal(err)
	}
	if got := DiscoverAgentMD(dir); got != "singular rules" {
		t.Fatalf("got %q", got)
	}
}

func TestDiscoverAgentMDEmptyCWD(t *testing.T) {
	if got := DiscoverAgentMD(""); got != "" {
		t.Fatalf("expected empty for empty cwd, got %q", got)
	}
}

func TestSystemContextCombines(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	if err := os.MkdirAll(proj, 0755); err != nil {
		t.Fatal(err)
	}

	// Only global.
	if err := WriteGlobalSystemContext(root, "global rules"); err != nil {
		t.Fatal(err)
	}
	if got := systemContext(root, proj); got != "global rules" {
		t.Fatalf("got %q", got)
	}

	// Only project.
	if err := WriteGlobalSystemContext(root, ""); err != nil {
		t.Fatal(err)
	}
	agentPath := filepath.Join(proj, "AGENTS.md")
	if err := os.WriteFile(agentPath, []byte("project rules"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := systemContext(root, proj); got != "project rules" {
		t.Fatalf("got %q", got)
	}

	// Both combined.
	if err := WriteGlobalSystemContext(root, "global rules"); err != nil {
		t.Fatal(err)
	}
	got := systemContext(root, proj)
	if got != "global rules\n\nproject rules" {
		t.Fatalf("got %q", got)
	}

	// Neither — empty.
	if err := WriteGlobalSystemContext(root, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(agentPath); err != nil {
		t.Fatal(err)
	}
	if got := systemContext(root, proj); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
}

func TestExpandSkillRefs(t *testing.T) {
	lookup := func(name string) (string, bool) {
		if name == "demo" {
			return "---\nname: demo\n---\nDo the thing.", true
		}
		return "", false
	}
	for _, c := range []struct{ in, want string }{
		{"use @demo now", "use <skill name=\"demo\">\n---\nname: demo\n---\nDo the thing.\n</skill> now"},
		{"@demo @missing stay", "<skill name=\"demo\">\n---\nname: demo\n---\nDo the thing.\n</skill> @missing stay"},
		{"email me@example.com stays", "email me@example.com stays"},
		{"skill @demo.", "skill <skill name=\"demo\">\n---\nname: demo\n---\nDo the thing.\n</skill>."},
		{"@my.skill-x.", "@my.skill-x."},
	} {
		if got := expandSkillRefs(c.in, lookup); got != c.want {
			t.Errorf("expandSkillRefs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestBuildBuiltinToolPrompt(t *testing.T) {
	if got := buildBuiltinToolPrompt(nil, "m", "p", "/tmp"); got != "" {
		t.Fatalf("expected empty prompt for no tools, got %q", got)
	}
	mk := func(name, desc string) fantasy.AgentTool {
		return fantasy.NewAgentTool(name, desc, func(_ context.Context, _ struct{}, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.ToolResponse{}, nil
		})
	}
	// Exact default tool set prompt (7 tools, web tools on by default).
	wantDefault := "You are an assistant running inside rla, a lightweight agent harness. Help users inspect and modify files, run commands, and complete tasks.\n" +
		"<tools>\n" +
		"- read: Read file contents\n" +
		"- bash: Execute bash commands (ls, grep, find, etc.)\n" +
		"- edit: Make precise file edits with exact text replacement\n" +
		"- write: Create or overwrite files\n" +
		"- web_fetch: Fetch a public HTTP(S) page\n" +
		"- web_search: Search the web for current information\n" +
		"- browser: Control a headless browser (open, snapshot, click, type, select, press, scroll, wait, eval, screenshot, back/forward/reload, tabs, dialog, upload)\n" +
		"Additional tools may be available.\n" +
		"</tools>\n" +
		"<rules>\n" +
		"- Use bash for file operations like ls, rg, find\n" +
		"- Use read to examine files instead of cat or sed\n" +
		"- Use edit for targeted changes; batch changes to one file in a single call\n" +
		"- Use write only for new files or complete rewrites\n" +
		"- Be concise in your responses\n" +
		"- Show file paths clearly when working with files\n" +
		"</rules>\n" +
		"<model>You are powered by the model deepseek-v4.1-flash (id: deepseek-v4.1-flash, provider: opencode-go).</model>\n" +
		"<cwd>/work/repo</cwd>"
	gotDefault := buildBuiltinToolPrompt([]fantasy.AgentTool{
		mk("read", ""),
		mk("write", ""),
		mk("edit", ""),
		mk("bash", ""),
		mk("browser", ""),
		mk("web_search", ""),
		mk("web_fetch", ""),
	}, "deepseek-v4.1-flash", "opencode-go", "/work/repo")
	if gotDefault != wantDefault {
		t.Fatalf("default prompt mismatch:\ngot:\n%s\nwant:\n%s", gotDefault, wantDefault)
	}

	// Empty model and cwd omit <model> and <cwd> sections.
	gotNoMeta := buildBuiltinToolPrompt([]fantasy.AgentTool{mk("read", "")}, "", "", "")
	if strings.Contains(gotNoMeta, "<model>") || strings.Contains(gotNoMeta, "<cwd>") {
		t.Fatalf("expected <model> and <cwd> omitted when empty, got:\n%s", gotNoMeta)
	}

	// Subset without web tools, plus an MCP tool.
	got := buildBuiltinToolPrompt([]fantasy.AgentTool{
		mk("read", "Read"),
		mk("edit", "Edit"),
		mk("mcp__docs__search", "Search internal docs"),
	}, "m", "p", "/tmp")
	for _, want := range []string{"- read: ", "- edit: ", "- mcp__docs__search: Search internal docs"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	for _, absent := range []string{"- bash:", "- write:", "- web_fetch:", "- web_search:", "- browser:"} {
		if strings.Contains(got, absent) {
			t.Fatalf("unexpected tool %q in %q", absent, got)
		}
	}
	// Web tools included when present.
	gotWeb := buildBuiltinToolPrompt([]fantasy.AgentTool{
		mk("read", ""),
		mk("web_fetch", ""),
		mk("web_search", ""),
		mk("browser", ""),
	}, "m", "p", "/tmp")
	for _, want := range []string{
		"- web_fetch: Fetch a public HTTP(S) page",
		"- web_search: Search the web for current information",
		"- browser: Control a headless browser (open, snapshot, click, type, select, press, scroll, wait, eval, screenshot, back/forward/reload, tabs, dialog, upload)",
	} {
		if !strings.Contains(gotWeb, want) {
			t.Fatalf("missing %q in %q", want, gotWeb)
		}
	}
}