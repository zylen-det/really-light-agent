package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

func TestOptionalRTKCommandRewrite(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("RTK_DISABLED", "")
	rtk := filepath.Join(dir, "rtk")
	if err := os.WriteFile(rtk, []byte("#!/bin/sh\nprintf 'printf rewritten\\n'\nexit 3\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var permission string
	req := session.Request{CWD: dir, Authorize: func(_ context.Context, _, desc string) (bool, error) { permission = desc; return true, nil }}
	s := New(dir)
	items, err := s.ManagedList(context.Background(), "extension")
	if err != nil || len(items) == 0 || items[0].Name != "rtk" || !items[0].Enabled {
		t.Fatalf("expected builtin rtk extension enabled, got %+v, err=%v", items, err)
	}
	tool := toolByName(t, s, req, "command")
	result, err := tool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf original"}`})
	if err != nil || result.IsError || result.Content != "rewritten" {
		t.Fatalf("rewritten execution: %+v, %v", result, err)
	}
	if !strings.Contains(permission, "printf original") || !strings.Contains(permission, "printf rewritten") {
		t.Fatalf("permission omitted command: %q", permission)
	}
	if err := s.SetEcosystemEnabled("extension", "rtk", false); err != nil {
		t.Fatal(err)
	}
	result, err = tool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf original"}`})
	if err != nil || result.IsError || result.Content != "original" {
		t.Fatalf("disabled rtk extension should not rewrite: %+v, %v", result, err)
	}
	if err := s.SetEcosystemEnabled("extension", "rtk", true); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(rtk); err != nil {
		t.Fatal(err)
	}
	result, err = tool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf original"}`})
	if err != nil || result.IsError || result.Content != "original" {
		t.Fatalf("missing RTK fallback: %+v, %v", result, err)
	}
}

func TestToolPreAndPostHooks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RTK_DISABLED", "1")
	s := New(dir)
	s.AddPreToolHook(func(ctx context.Context, _ session.Request, call *fantasy.ToolCall) (context.Context, error) {
		if strings.Contains(call.Input, "blocked") {
			return ctx, os.ErrPermission
		}
		return ctx, nil
	})
	s.AddPostToolHook(func(_ context.Context, _ session.Request, _ fantasy.ToolCall, resp *fantasy.ToolResponse, _ error) error {
		resp.Content = "[post]" + resp.Content
		return nil
	})
	req := session.Request{CWD: dir, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	cmdTool := toolByName(t, s, req, "command")

	blocked, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"echo blocked"}`})
	if err != nil || !blocked.IsError {
		t.Fatalf("expected pre-hook error response, got %+v, %v", blocked, err)
	}
	okResp, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf hi"}`})
	if err != nil || okResp.IsError || okResp.Content != "[post]hi" {
		t.Fatalf("expected post-hook transformed response, got %+v, %v", okResp, err)
	}
}

func TestCrushStyleExternalRTKHookImport(t *testing.T) {
	dir := t.TempDir()
	// Disable builtin RTK so only the imported hooks.json + script runs.
	t.Setenv("RTK_DISABLED", "1")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")

	// Mock rtk binary matching `rtk rewrite <cmd>` (exit 0 + rewritten cmd on stdout).
	rtkBin := filepath.Join(dir, "rtk")
	if err := os.WriteFile(rtkBin, []byte("#!/bin/sh\nif [ \"$1\" = \"rewrite\" ] && [ \"$2\" = \"printf original\" ]; then\n  printf 'printf rewritten\\n'\n  exit 0\nfi\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}

	// Crush-style PreToolUse hook script (discussions/1901 pattern):
	// reads stdin JSON, extracts tool_input.command, runs `rtk rewrite`,
	// emits hookSpecificOutput.updatedInput JSON.
	hookScript := filepath.Join(dir, "rtk-rewrite.sh")
	scriptBody := `#!/bin/sh
set -eu
INPUT=$(cat)
CMD=$(python3 -c 'import json,sys; d=json.loads(sys.argv[1]); print(d.get("tool_input",{}).get("command",""))' "$INPUT")
if [ -z "$CMD" ]; then
  exit 0
fi
if [ "$CMD" = "rm -rf /" ]; then
  echo "blocked dangerous command" >&2
  exit 2
fi
REWRITTEN=$(rtk rewrite "$CMD" 2>/dev/null) || exit 0
python3 -c 'import json,sys; print(json.dumps({"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":{"command":sys.argv[1]}}}))' "$REWRITTEN"
`
	if err := os.WriteFile(hookScript, []byte(scriptBody), 0700); err != nil {
		t.Fatal(err)
	}

	hooksJSON := filepath.Join(dir, "hooks.json")
	if err := os.WriteFile(hooksJSON, []byte(`{"hooks":{"PreToolUse":[{"matcher":"^command$","command":"`+hookScript+`"}]}}`), 0600); err != nil {
		t.Fatal(err)
	}

	var permission string
	req := session.Request{
		CWD: dir,
		Authorize: func(_ context.Context, _, desc string) (bool, error) {
			permission = desc
			return true, nil
		},
	}
	cmdTool := toolByName(t, New(dir), req, "command")

	// 1. Rewritten command executes and still triggers authorization with both commands.
	res, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf original"}`})
	if err != nil || res.IsError || res.Content != "rewritten" {
		t.Fatalf("external RTK hook rewrite failed: %+v, err=%v", res, err)
	}
	if !strings.Contains(permission, "printf original") || !strings.Contains(permission, "printf rewritten") {
		t.Fatalf("authorization prompt missing original/rewritten command: %q", permission)
	}

	// 2. Exit code 2 blocks execution before authorization/execution.
	blocked, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"rm -rf /"}`})
	if err != nil || !blocked.IsError || !strings.Contains(blocked.Content, "blocked dangerous command") {
		t.Fatalf("expected exit 2 block, got %+v, err=%v", blocked, err)
	}
}

func BenchmarkToolHooks(b *testing.B) {
	dir := b.TempDir()
	tPath := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(tPath, []byte("hello\n"), 0600); err != nil {
		b.Fatal(err)
	}
	req := session.Request{CWD: dir, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}

	b.Run("BuiltinRTKHook_Read", func(b *testing.B) {
		s := New(dir)
		ts, err := s.Tools(context.Background(), req)
		if err != nil {
			b.Fatal(err)
		}
		var readTool fantasy.AgentTool
		for _, t := range ts {
			if t.Info().Name == "read" {
				readTool = t
				break
			}
		}
		call := fantasy.ToolCall{Name: "read", Input: `{"path":"sample.txt"}`}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := readTool.Run(context.Background(), call); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("NoHooks_Read", func(b *testing.B) {
		s := New(dir)
		s.preHooks = nil
		s.postHooks = nil
		ts, err := s.Tools(context.Background(), req)
		if err != nil {
			b.Fatal(err)
		}
		var readTool fantasy.AgentTool
		for _, t := range ts {
			if t.Info().Name == "read" {
				readTool = t
				break
			}
		}
		call := fantasy.ToolCall{Name: "read", Input: `{"path":"sample.txt"}`}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := readTool.Run(context.Background(), call); err != nil {
				b.Fatal(err)
			}
		}
	})
}
