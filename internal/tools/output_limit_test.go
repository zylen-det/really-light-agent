package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

func TestLongCommandOutputStoredAndReadable(t *testing.T) {
	for _, exit := range []int{0, 7} {
		t.Run(fmt.Sprint(exit), func(t *testing.T) {
			root := t.TempDir()
			set := New(root)
			defer set.Close()
			req := session.Request{CWD: root, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
			command := toolByName(t, set, req, "command")
			args, _ := json.Marshal(map[string]string{"command": fmt.Sprintf("printf HEAD; head -c 120000 /dev/zero | tr '\\000' x; printf TAIL; exit %d", exit)})
			result, err := command.Run(context.Background(), fantasy.ToolCall{Input: string(args)})
			if err != nil || result.IsError != (exit != 0) {
				t.Fatalf("result error=%v toolError=%v", err, result.IsError)
			}
			if len(result.Content) > 9000 || !strings.Contains(result.Content, "HEAD") || !strings.Contains(result.Content, "TAIL") {
				t.Fatalf("invalid preview length=%d: %.200s", len(result.Content), result.Content)
			}
			match := regexp.MustCompile(`file=([^ ]+) size=([0-9]+) bytes`).FindStringSubmatch(result.Content)
			if len(match) != 3 || filepath.IsAbs(match[1]) {
				t.Fatalf("missing readable relative file path: %.200s", result.Content)
			}
			artifact, err := os.ReadFile(filepath.Join(root, match[1]))
			if err != nil || len(artifact) != 120008 || !bytes.HasPrefix(artifact, []byte("HEAD")) || !bytes.HasSuffix(artifact, []byte("TAIL")) {
				t.Fatalf("artifact size=%d err=%v", len(artifact), err)
			}
			read := toolByName(t, set, req, "read")
			readInput, _ := json.Marshal(map[string]any{"path": match[1]})
			first, err := read.Run(context.Background(), fantasy.ToolCall{Input: string(readInput)})
			if err != nil || first.IsError || len(first.Content) > maxReadBytes+200 {
				t.Fatalf("read size=%d err=%v", len(first.Content), err)
			}
			offset := regexp.MustCompile(`byte_offset=([0-9]+)`).FindStringSubmatch(first.Content)
			if len(offset) != 2 {
				t.Fatalf("missing continuation: %.200s", first.Content)
			}
			next, _ := strconv.Atoi(offset[1])
			readInput, _ = json.Marshal(map[string]any{"path": match[1], "byte_offset": next, "byte_limit": 100})
			part, err := read.Run(context.Background(), fantasy.ToolCall{Input: string(readInput)})
			if err != nil || part.IsError || !strings.Contains(part.Content, strings.Repeat("x", 100)) {
				t.Fatalf("continuation=%q err=%v", part.Content, err)
			}
		})
	}
}

func TestReadExplicitRangeRespectsLineAndByteCaps(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "lines.txt"), []byte(strings.Repeat("line\n", 2500)), 0600); err != nil {
		t.Fatal(err)
	}
	wideLine := strings.Repeat("w", 140) + "\n"
	if err := os.WriteFile(filepath.Join(root, "wide.txt"), []byte(strings.Repeat(wideLine, 600)), 0600); err != nil {
		t.Fatal(err)
	}
	set := New(root)
	defer set.Close()
	read := toolByName(t, set, session.Request{CWD: root}, "read")

	result, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"lines.txt","start":100,"end":2500}`})
	if err != nil || result.IsError || !strings.Contains(result.Content, "2099:line\n[output truncated; showing lines 100-2099 of 2500 (2000-line limit); continue with start=2100]") || strings.Contains(result.Content, "2100:line") {
		t.Fatalf("explicit line cap result=%q err=%v", result.Content, err)
	}

	byteRes, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"wide.txt","start":10,"end":600}`})
	if err != nil || byteRes.IsError || !strings.Contains(byteRes.Content, "of 600 (50KB limit); continue with start=") || len(byteRes.Content) > maxReadBytes+200 {
		t.Fatalf("explicit byte cap len=%d err=%v tail=%q", len(byteRes.Content), err, byteRes.Content[max(0, len(byteRes.Content)-120):])
	}
}

func TestLimitedWriterAcceptsFullWritesAfterTruncation(t *testing.T) {
	var b bytes.Buffer
	w := &limitedWriter{w: &b, n: 3}
	if n, err := w.Write([]byte("abcdef")); n != 6 || err != nil || b.String() != "abc" || !w.truncated {
		t.Fatalf("n=%d err=%v content=%q", n, err, b.String())
	}
}
