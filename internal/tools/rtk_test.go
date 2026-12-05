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
	tool := toolByName(t, New(dir), req, "command")
	result, err := tool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf original"}`})
	if err != nil || result.IsError || result.Content != "rewritten" {
		t.Fatalf("rewritten execution: %+v, %v", result, err)
	}
	if !strings.Contains(permission, "printf original") || !strings.Contains(permission, "printf rewritten") {
		t.Fatalf("permission omitted command: %q", permission)
	}
	if err := os.Remove(rtk); err != nil {
		t.Fatal(err)
	}
	result, err = tool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf original"}`})
	if err != nil || result.IsError || result.Content != "original" {
		t.Fatalf("missing RTK fallback: %+v, %v", result, err)
	}
}
