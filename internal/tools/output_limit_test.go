package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
			bash := toolByName(t, set, req, "bash")
			args, _ := json.Marshal(map[string]string{"command": fmt.Sprintf("printf HEAD; head -c 120000 /dev/zero | tr '\\000' x; printf TAIL; exit %d", exit)})
			result, err := bash.Run(context.Background(), fantasy.ToolCall{Input: string(args)})
			if err != nil || result.IsError != (exit != 0) {
				t.Fatalf("result error=%v toolError=%v", err, result.IsError)
			}
			if len(result.Content) > commandInlineBytes+512 || !strings.Contains(result.Content, "TAIL") || strings.Contains(result.Content, "HEAD") {
				t.Fatalf("expected tail truncation without HEAD, len=%d: %.200s", len(result.Content), result.Content)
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
			if !strings.Contains(first.Content, "exceeds 50KB limit") {
				t.Fatalf("expected single-line 50KB truncation notice, got %.200s", first.Content)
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

	result, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"lines.txt","offset":100,"limit":2401}`})
	if err != nil || result.IsError || !strings.Contains(result.Content, "line\n[output truncated; showing lines 100-2099 of 2500 (2000-line limit); continue with offset=2100]") || strings.Contains(result.Content, "100:line") {
		t.Fatalf("explicit line cap result=%q err=%v", result.Content, err)
	}

	byteRes, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"wide.txt","offset":10,"limit":591}`})
	if err != nil || byteRes.IsError || !strings.Contains(byteRes.Content, "of 600 (50KB limit); continue with offset=") || len(byteRes.Content) > maxReadBytes+200 {
		t.Fatalf("explicit byte cap len=%d err=%v tail=%q", len(byteRes.Content), err, byteRes.Content[max(0, len(byteRes.Content)-120):])
	}
}

func TestReadDefaultCapsAndSmallWhole(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "small.txt"), []byte(strings.Repeat("ok\n", 50)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "lines2500.txt"), []byte(strings.Repeat("line\n", 2500)), 0600); err != nil {
		t.Fatal(err)
	}
	wideLine := strings.Repeat("w", 180) + "\n"
	if err := os.WriteFile(filepath.Join(root, "bytes60k.txt"), []byte(strings.Repeat(wideLine, 350)), 0600); err != nil {
		t.Fatal(err)
	}
	set := New(root)
	defer set.Close()
	read := toolByName(t, set, session.Request{CWD: root}, "read")

	smallRes, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"small.txt"}`})
	if err != nil || smallRes.IsError || strings.Contains(smallRes.Content, "[output truncated") || !strings.Contains(smallRes.Content, "[small.txt: lines 1-50 of 50]") {
		t.Fatalf("small file result=%q err=%v", smallRes.Content, err)
	}

	lineRes, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"lines2500.txt"}`})
	if err != nil || lineRes.IsError || !strings.Contains(lineRes.Content, "[output truncated; showing lines 1-2000 of 2500 (2000-line limit); continue with offset=2001]") {
		t.Fatalf("default line cap result=%q err=%v", lineRes.Content, err)
	}

	byteRes, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"bytes60k.txt"}`})
	if err != nil || byteRes.IsError || !strings.Contains(byteRes.Content, "of 350 (50KB limit); continue with offset=") || len(byteRes.Content) > maxReadBytes+200 {
		t.Fatalf("default byte cap len=%d err=%v tail=%q", len(byteRes.Content), err, byteRes.Content[max(0, len(byteRes.Content)-120):])
	}
}

func TestLimitedWriterAcceptsFullWritesAfterTruncation(t *testing.T) {
	var b bytes.Buffer
	w := &limitedWriter{w: &b, n: 3}
	if n, err := w.Write([]byte("abcdef")); n != 6 || err != nil || b.String() != "abc" || !w.truncated {
		t.Fatalf("n=%d err=%v content=%q", n, err, b.String())
	}
}

func TestCommandNormalSmallOutputUnaffected(t *testing.T) {
	root := t.TempDir()
	set := New(root)
	defer set.Close()
	req := session.Request{CWD: root, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	bash := toolByName(t, set, req, "bash")
	args, _ := json.Marshal(map[string]string{"command": "printf 'hello\\nworld\\n'"})
	result, err := bash.Run(context.Background(), fantasy.ToolCall{Input: string(args)})
	if err != nil || result.IsError {
		t.Fatalf("err=%v isError=%v content=%q", err, result.IsError, result.Content)
	}
	if result.Content != "hello\nworld\n" {
		t.Fatalf("unexpected content=%q", result.Content)
	}
	entries, _ := filepath.Glob(filepath.Join(root, ".rla-outputs", "bash-*.log"))
	if len(entries) != 0 {
		t.Fatalf("expected no command log file for small output, got %v", entries)
	}

	// 40KB output should be returned inline without truncation under the 50KB cap.
	args40k, _ := json.Marshal(map[string]string{"command": "head -c 40960 /dev/zero | tr '\\000' a"})
	res40k, err := bash.Run(context.Background(), fantasy.ToolCall{Input: string(args40k)})
	if err != nil || res40k.IsError {
		t.Fatalf("40KB err=%v isError=%v", err, res40k.IsError)
	}
	if len(res40k.Content) != 40960 || strings.Contains(res40k.Content, "output truncated") {
		t.Fatalf("expected 40KB inline output, got len=%d", len(res40k.Content))
	}
	entries, _ = filepath.Glob(filepath.Join(root, ".rla-outputs", "bash-*.log"))
	if len(entries) != 0 {
		t.Fatalf("expected no command log file for 40KB output, got %v", entries)
	}
}

func TestBashTailLineCap(t *testing.T) {
	root := t.TempDir()
	set := New(root)
	defer set.Close()
	req := session.Request{CWD: root, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	bash := toolByName(t, set, req, "bash")
	args, _ := json.Marshal(map[string]string{"command": "seq 1 2500"})
	res, err := bash.Run(context.Background(), fantasy.ToolCall{Input: string(args)})
	if err != nil || res.IsError {
		t.Fatalf("err=%v isError=%v", err, res.IsError)
	}
	if !strings.Contains(res.Content, "output truncated; file=") || strings.Contains(res.Content, "\n1\n") || !strings.Contains(res.Content, "\n2500\n") || !strings.Contains(res.Content, "\n501\n") {
		t.Fatalf("expected last 2000 lines (501..2500), got %.300s", res.Content)
	}
}

func TestCommandOutputCapKillsProducerAndBoundsDiskAndResult(t *testing.T) {
	root := t.TempDir()
	corpus := filepath.Join(root, "corpus")
	if err := os.MkdirAll(corpus, 0700); err != nil {
		t.Fatal(err)
	}
	// ~3 MiB recursive grep corpus (30 files x 100 KiB each).
	line := "MATCH_TOKEN_" + strings.Repeat("x", 90) + "\n"
	chunk := strings.Repeat(line, 1000)
	for i := range 30 {
		if err := os.WriteFile(filepath.Join(corpus, fmt.Sprintf("f%02d.txt", i)), []byte(chunk), 0600); err != nil {
			t.Fatal(err)
		}
	}

	set := New(root)
	defer set.Close()
	req := session.Request{CWD: root, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	bash := toolByName(t, set, req, "bash")
	args, _ := json.Marshal(map[string]string{"command": `awk '{print FILENAME ":" NR ":" $0}' corpus/*.txt`})
	result, err := bash.Run(context.Background(), fantasy.ToolCall{Input: string(args)})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("expected IsError=true when output cap exceeded, got content=%.200s", result.Content)
	}
	for _, want := range []string{
		fmt.Sprintf("output exceeded %d-byte cap", maxCommandLogBytes),
		"saw >=",
		"kept file=",
		"Narrow the command",
	} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("missing %q in result: %.400s", want, result.Content)
		}
	}
	if len(result.Content) > commandInlineBytes+512 {
		t.Fatalf("result content too large: %d", len(result.Content))
	}
	match := regexp.MustCompile(`file=([^ ]+) size=([0-9]+) bytes`).FindStringSubmatch(result.Content)
	if len(match) != 3 {
		t.Fatalf("missing file/size in result: %.400s", result.Content)
	}
	info, err := os.Stat(filepath.Join(root, match[1]))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > maxCommandLogBytes {
		t.Fatalf("disk log size=%d exceeds cap=%d", info.Size(), maxCommandLogBytes)
	}
}
