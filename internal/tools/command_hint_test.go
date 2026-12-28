package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

func TestInvokedSearchTools(t *testing.T) {
	cases := []struct {
		cmd    string
		wantRG bool
		wantFD bool
	}{
		{"rg foo .", true, false},
		{"fd -e go", false, true},
		{"rg foo; fd bar", true, true},
		{"rg foo | head -n 20", true, false},
		{"cd sub && rg foo", true, false},
		{"FOO=1 rg bar", true, false},
		{`echo "$(rg foo)"`, true, false},
		{`echo "rg: command not found"`, false, false},
		{`echo 'fd bar'`, false, false},
		{`grep -R rg .`, false, false},
		{`./rg foo`, false, false},
		{`/usr/bin/rg foo`, false, false},
		{`./fd bar`, false, false},
		{`echo hi > rg`, false, false},
		{"echo ok # rg foo", false, false},
	}
	for _, tc := range cases {
		gotRG, gotFD := invokedSearchTools(tc.cmd)
		if gotRG != tc.wantRG || gotFD != tc.wantFD {
			t.Errorf("invokedSearchTools(%q) = (%v, %v), want (%v, %v)", tc.cmd, gotRG, gotFD, tc.wantRG, tc.wantFD)
		}
	}
}

// restrictedPathDir builds a temporary bin directory containing only standard
// shell/coreutils binaries (never rg or fd) so tests exercise a real missing-tool
// environment regardless of host PATH.
func restrictedPathDir(t *testing.T) string {
	t.Helper()
	binDir := t.TempDir()
	for _, name := range []string{"sh", "head", "echo", "grep"} {
		src, err := exec.LookPath(name)
		if err != nil {
			t.Fatalf("LookPath(%q): %v", name, err)
		}
		if err := os.Symlink(src, filepath.Join(binDir, name)); err != nil {
			t.Fatalf("symlink %s: %v", name, err)
		}
	}
	return binDir
}

func runCommandTool(t *testing.T, root, cmd string) fantasy.ToolResponse {
	t.Helper()
	set := New(root)
	defer set.Close()
	req := session.Request{CWD: root, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	tool := toolByName(t, set, req, "command")
	args, _ := json.Marshal(map[string]string{"command": cmd})
	res, err := tool.Run(context.Background(), fantasy.ToolCall{Input: string(args)})
	if err != nil {
		t.Fatalf("command.Run(%q) err=%v", cmd, err)
	}
	return res
}

func TestCommandMissingSearchToolHints(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello rg\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", restrictedPathDir(t))

	t.Run("rg_missing", func(t *testing.T) {
		res := runCommandTool(t, root, "rg hello .")
		if !res.IsError {
			t.Fatalf("expected error response, got %q", res.Content)
		}
		if !strings.Contains(res.Content, "not found") || !strings.Contains(res.Content, "exit status 127") {
			t.Fatalf("expected original not-found output and exit info, got %q", res.Content)
		}
		if !strings.Contains(res.Content, "grep -RIn --exclude-dir=.git") {
			t.Fatalf("expected rg fallback hint, got %q", res.Content)
		}
	})

	t.Run("fd_missing", func(t *testing.T) {
		res := runCommandTool(t, root, "fd a.txt")
		if !res.IsError {
			t.Fatalf("expected error response, got %q", res.Content)
		}
		if !strings.Contains(res.Content, "find . -path ./.git -prune -o -name") {
			t.Fatalf("expected fd fallback hint, got %q", res.Content)
		}
	})

	t.Run("both_missing_compound", func(t *testing.T) {
		res := runCommandTool(t, root, "rg hello .; fd a.txt")
		if !res.IsError {
			t.Fatalf("expected error response, got %q", res.Content)
		}
		if !strings.Contains(res.Content, "rg and fd are not installed") ||
			!strings.Contains(res.Content, "grep -RIn --exclude-dir=.git") ||
			!strings.Contains(res.Content, "find . -path ./.git -prune -o -name") {
			t.Fatalf("expected combined hint, got %q", res.Content)
		}
	})

	t.Run("pipeline_exits_zero_still_hints", func(t *testing.T) {
		res := runCommandTool(t, root, "rg hello . | head -n 5")
		if res.IsError {
			t.Fatalf("expected exit 0 from head, got error %q", res.Content)
		}
		if !strings.Contains(res.Content, "grep -RIn --exclude-dir=.git") {
			t.Fatalf("expected rg fallback hint on pipeline, got %q", res.Content)
		}
	})

	t.Run("no_false_positive_quoted", func(t *testing.T) {
		res := runCommandTool(t, root, `echo "rg: command not found"`)
		if res.IsError || strings.Contains(res.Content, "[hint:") {
			t.Fatalf("unexpected hint or error: isError=%v content=%q", res.IsError, res.Content)
		}
	})

	t.Run("no_false_positive_arg_to_grep", func(t *testing.T) {
		res := runCommandTool(t, root, "grep -R rg .")
		if res.IsError || strings.Contains(res.Content, "[hint:") {
			t.Fatalf("unexpected hint or error: isError=%v content=%q", res.IsError, res.Content)
		}
	})

	t.Run("no_false_positive_dot_slash_rg", func(t *testing.T) {
		res := runCommandTool(t, root, "./rg hello .")
		if !res.IsError {
			t.Fatalf("expected error for missing ./rg, got %q", res.Content)
		}
		if strings.Contains(res.Content, "[hint:") {
			t.Fatalf("unexpected hint for ./rg: %q", res.Content)
		}
	})
}

func TestCommandPresentSearchToolNoHint(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg not installed in PATH")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Exit 1 (no matches) must NOT trigger fallback hint when rg is present.
	res := runCommandTool(t, root, "rg definitely_missing_pattern_xyz .")
	if !res.IsError {
		t.Fatalf("expected exit 1 error when rg finds no matches, got %q", res.Content)
	}
	if strings.Contains(res.Content, "[hint:") {
		t.Fatalf("unexpected hint when rg is installed: %q", res.Content)
	}
}
