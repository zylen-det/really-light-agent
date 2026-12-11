package engine

import (
	"os"
	"path/filepath"
	"testing"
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
	agentPath := filepath.Join(sub, agentFilename)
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
	parentAgent := filepath.Join(root, agentFilename)
	if err := os.WriteFile(parentAgent, []byte("parent agent"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := DiscoverAgentMD(sub); got != "parent agent" {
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
	agentPath := filepath.Join(proj, agentFilename)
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