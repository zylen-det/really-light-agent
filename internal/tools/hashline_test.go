package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

// TestSnapshotRegistryBounds verifies entry count, byte cap, per-file cap, and LRU eviction,
// which cannot be observed deterministically through e2e tool calls alone.
func TestSnapshotRegistryBounds(t *testing.T) {
	reg := newSnapshotRegistry(3, 20)

	reg.put("a", "r1", "123456") // 6B
	reg.put("b", "r2", "123456") // 12B
	reg.put("c", "r3", "123456") // 18B (3 entries)

	// Touch "a" so "b" becomes LRU.
	if got, ok := reg.get("a", "r1"); !ok || got != "123456" {
		t.Fatalf("get(a) = (%q, %v)", got, ok)
	}

	// Adding "d" (6B) exceeds maxEntries=3 and maxBytes=20 -> evicts "b".
	reg.put("d", "r4", "123456")
	if _, ok := reg.get("b", "r2"); ok {
		t.Fatal("expected LRU entry b to be evicted")
	}
	if _, ok := reg.get("a", "r1"); !ok {
		t.Fatal("expected MRU entry a to remain")
	}

	// Adding 15B exceeds maxBytes=20 (total would be 6+6+6+15) -> evicts oldest until <=20B.
	reg.put("e", "r5", strings.Repeat("x", 15))
	if reg.totalBytes > 20 || reg.order.Len() > 3 {
		t.Fatalf("bounds violated: totalBytes=%d len=%d", reg.totalBytes, reg.order.Len())
	}
	if _, ok := reg.get("e", "r5"); !ok {
		t.Fatal("expected newest entry e to remain")
	}

	// Oversized single file (> maxSnapshotFileBytes) is skipped.
	big := strings.Repeat("z", maxSnapshotFileBytes+1)
	reg.put("huge", "r6", big)
	if _, ok := reg.get("huge", "r6"); ok {
		t.Fatal("expected oversized snapshot to be skipped")
	}
}

// TestEvictSessionClearsSnapshots verifies per-session snapshot cleanup and isolation.
func TestEvictSessionClearsSnapshots(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "a.txt")
	v1 := "alpha\nbeta\ngamma\n"
	if err := os.WriteFile(p, []byte(v1), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(d)
	defer s.Close()

	reqA := session.Request{SessionID: "sess-a", CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	reqB := session.Request{SessionID: "sess-b", CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	readA := toolByName(t, s, reqA, "read")
	readB := toolByName(t, s, reqB, "read")
	if _, err := readA.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := readB.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt"}`}); err != nil {
		t.Fatal(err)
	}

	s.EvictSession("sess-a")

	// External update to line 1 leaves line 3 unchanged.
	if err := os.WriteFile(p, []byte("ALPHA\nbeta\ngamma\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rev1 := revision([]byte(v1))

	// sess-a snapshot was evicted -> rev1 is now unknown.
	editA := toolByName(t, s, reqA, "edit")
	resA, err := editA.Run(context.Background(), fantasy.ToolCall{Input: fmt.Sprintf(`{"path":"a.txt","revision":%q,"edits":[{"start":3,"content":"GAMMA"}]}`, rev1)})
	if err != nil {
		t.Fatal(err)
	}
	if !resA.IsError || !strings.Contains(resA.Content, "unknown revision") {
		t.Fatalf("expected unknown revision for evicted sess-a, got %+v", resA)
	}

	// sess-b still has rev1 -> remaps line 3 cleanly.
	editB := toolByName(t, s, reqB, "edit")
	resB, err := editB.Run(context.Background(), fantasy.ToolCall{Input: fmt.Sprintf(`{"path":"a.txt","revision":%q,"edits":[{"start":3,"content":"GAMMA"}]}`, rev1)})
	if err != nil || resB.IsError {
		t.Fatalf("expected sess-b remap success, got %+v err=%v", resB, err)
	}
}

// TestStaleRemapMultiEditAtomicity verifies that a partial failure across multiple edits
// in one stale call (changed overlap or post-remap overlap) writes nothing to disk.
func TestStaleRemapMultiEditAtomicity(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "a.txt")
	v1 := "l1\nl2\nl3\nl4\nl5\n"
	if err := os.WriteFile(p, []byte(v1), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(d)
	defer s.Close()
	req := session.Request{SessionID: "s1", CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	read := toolByName(t, s, req, "read")
	edit := toolByName(t, s, req, "edit")

	if _, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt"}`}); err != nil {
		t.Fatal(err)
	}
	rev1 := revision([]byte(v1))

	// Change line 4, leave lines 1-2 intact.
	v2 := "l1\nl2\nl3\nL4_CHANGED\nl5\n"
	if err := os.WriteFile(p, []byte(v2), 0600); err != nil {
		t.Fatal(err)
	}
	rev2 := revision([]byte(v2))

	// Edit 1 targets unchanged line 1, Edit 2 targets changed line 4 -> entire batch rejected atomically.
	res, err := edit.Run(context.Background(), fantasy.ToolCall{
		Input: fmt.Sprintf(`{"path":"a.txt","revision":%q,"edits":[{"start":1,"content":"L1"},{"start":4,"content":"L4"}]}`, rev1),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content, rev2) || !strings.Contains(res.Content, "4:L4_CHANGED") {
		t.Fatalf("expected atomic rejection with new rev %s and current line 4, got: %+v", rev2, res)
	}
	got, _ := os.ReadFile(p)
	if string(got) != v2 {
		t.Fatalf("file mutated despite atomic rejection: %q", string(got))
	}
}

// TestBlockDetectionEdgeCases covers language-specific brace/indent lexer edge cases
// (strings/comments with braces, Rust lifetimes, JS template literals, Python multi-line
// headers, docstrings at col 0, single-line suites, and safe rejection cases).
func TestBlockDetectionEdgeCases(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		content  string
		start    int
		wantEnd  int
		wantFail string
	}{
		{
			name: "go_strings_comments_raw",
			file: "a.go",
			content: strings.Join([]string{
				`package p`,
				`func foo() string {`,
				`	// comment } {`,
				`	/* block } */`,
				`	a := "}"`,
				"	b := `raw {`",
				`	c := '}'`,
				`	return a + b + string(c)`,
				`}`,
				`func bar() {}`,
			}, "\n") + "\n",
			start:   2,
			wantEnd: 9,
		},
		{
			name: "go_multiline_signature",
			file: "a.go",
			content: strings.Join([]string{
				`func multi(`,
				`	a int,`,
				`	b int,`,
				`) int {`,
				`	return a + b`,
				`}`,
			}, "\n") + "\n",
			start:   1,
			wantEnd: 6,
		},
		{
			name: "rust_lifetimes_and_char",
			file: "lib.rs",
			content: strings.Join([]string{
				`fn pick<'a>(x: &'a str) -> char {`,
				`    let c = '{';`,
				`    if x.is_empty() { return c; }`,
				`    '}'`,
				`}`,
			}, "\n") + "\n",
			start:   1,
			wantEnd: 5,
		},
		{
			name: "js_template_interpolation",
			file: "app.ts",
			content: strings.Join([]string{
				`function greet(name: string) {`,
				"  const s = `hi ${name ? `{` : `}`}`;",
				`  return s;`,
				`}`,
			}, "\n") + "\n",
			start:   1,
			wantEnd: 4,
		},
		{
			name: "python_multiline_sig_and_col0_docstring",
			file: "m.py",
			content: strings.Join([]string{
				`def build(`,
				`    x: int,`,
				`    y: str,`,
				`) -> str:`,
				`    """doc line 1`,
				`col0 line inside docstring`,
				`"""`,
				`    if x > 0:`,
				`        return y`,
				``,
				`    return ""`,
				``,
				`def next_fn():`,
				`    pass`,
			}, "\n") + "\n",
			start:   1,
			wantEnd: 11,
		},
		{
			name:     "python_single_line_suite",
			file:     "m.py",
			content:  "if cond: return 1\nnext_stmt = 2\n",
			start:    1,
			wantEnd:  1,
		},
		{
			name:     "python_decorator_rejected_safely",
			file:     "m.py",
			content:  "@dec\ndef f():\n    pass\n",
			start:    1,
			wantFail: "decorator",
		},
		{
			name:     "go_statement_semicolon_rejected",
			file:     "a.c",
			content:  "int proto(int x);\nint impl(int x) {\n  return x;\n}\n",
			start:    1,
			wantFail: "';'",
		},
		{
			name:     "go_else_closing_brace_rejected",
			file:     "a.go",
			content:  "if a {\n  x()\n} else {\n  y()\n}\n",
			start:    3,
			wantFail: "preceding block",
		},
		{
			name:     "unknown_ext_without_brace_rejected",
			file:     "notes.txt",
			content:  "plain text\nmore text\n",
			start:    1,
			wantFail: "block syntax",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lines := strings.Split(tc.content, "\n")
			end, errMsg := detectBlockEnd(lines, strings.HasSuffix(tc.content, "\n"), tc.start, tc.file)
			if tc.wantFail != "" {
				if errMsg == "" || !strings.Contains(errMsg, tc.wantFail) {
					t.Fatalf("expected failure containing %q, got end=%d err=%q", tc.wantFail, end, errMsg)
				}
				return
			}
			if errMsg != "" || end != tc.wantEnd {
				t.Fatalf("detectBlockEnd = (%d, %q), want (%d, \"\")", end, errMsg, tc.wantEnd)
			}
		})
	}
}

// TestSearchAugmentationBoundsAndShapes verifies binary skipping, >1MB file skipping,
// 20-file cap, non-path:line:content output shapes left untouched, and concurrent snapshot access.
func TestSearchAugmentationBoundsAndShapes(t *testing.T) {
	d := t.TempDir()
	// 22 small text files matching "NEEDLE".
	for i := 1; i <= 22; i++ {
		name := fmt.Sprintf("f%02d.txt", i)
		if err := os.WriteFile(filepath.Join(d, name), []byte(fmt.Sprintf("NEEDLE %d\n", i)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// 1 binary file containing NUL byte + NEEDLE.
	if err := os.WriteFile(filepath.Join(d, "bin.dat"), []byte("NEEDLE\x00binary\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// 1 oversized file (> 1 MiB) containing NEEDLE.
	huge := append([]byte("NEEDLE\n"), make([]byte, maxSnapshotFileBytes+10)...)
	if err := os.WriteFile(filepath.Join(d, "huge.txt"), huge, 0600); err != nil {
		t.Fatal(err)
	}

	s := New(d)
	defer s.Close()
	req := session.Request{SessionID: "search-bounds", CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	cmdTool := toolByName(t, s, req, "command")
	editTool := toolByName(t, s, req, "edit")

	// Search text files via grep -RIn (exclude bin.dat/huge.txt check separately).
	res, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"LC_ALL=C grep -RIn --text NEEDLE ."}`})
	if err != nil || res.IsError {
		t.Fatalf("grep failed: %+v err=%v", res, err)
	}
	if !strings.Contains(res.Content, "---\n[revisions]\n") {
		t.Fatalf("missing revisions delimiter in:\n%s", res.Content)
	}
	if strings.Contains(res.Content, "[bin.dat#") {
		t.Fatalf("binary file should not be tagged:\n%s", res.Content)
	}
	if strings.Contains(res.Content, "[huge.txt#") {
		t.Fatalf("huge file should not be tagged:\n%s", res.Content)
	}
	if !strings.Contains(res.Content, "[revisions capped at 20 files]") {
		t.Fatalf("expected 20-file cap notice in:\n%s", res.Content)
	}
	// Count [fXX.txt#...] tags.
	_, revSection, _ := strings.Cut(res.Content, "[revisions]\n")
	tagCount := strings.Count(revSection, ".txt#")
	if tagCount != 20 {
		t.Fatalf("tagged %d files, want 20:\n%s", tagCount, revSection)
	}

	// Non-line shapes (grep -c, grep -l) must NOT be augmented.
	for _, cmd := range []string{
		"grep -Rc NEEDLE f01.txt f02.txt",
		"grep -Rl NEEDLE .",
	} {
		r, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: fmt.Sprintf(`{"command":%q}`, cmd)})
		if err != nil || r.IsError {
			t.Fatalf("%s failed: %+v err=%v", cmd, r, err)
		}
		if strings.Contains(r.Content, "[revisions]") {
			t.Fatalf("%s should not be augmented, got:\n%s", cmd, r.Content)
		}
	}

	// Single-file line search (grep -n, rg -n) MUST attach [path#revision] and register snapshot.
	wantRev01 := revision([]byte("NEEDLE 1\n"))
	rSingle, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"grep -n NEEDLE f01.txt"}`})
	if err != nil || rSingle.IsError {
		t.Fatalf("single-file grep failed: %+v err=%v", rSingle, err)
	}
	if !strings.Contains(rSingle.Content, "[f01.txt#"+wantRev01+"]") {
		t.Fatalf("single-file grep missing revision tag:\n%s", rSingle.Content)
	}

	// Test rg when available too (both multi-file and single-file).
	if _, err := exec.LookPath("rg"); err == nil {
		r, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"rg NEEDLE f01.txt f02.txt"}`})
		if err != nil || r.IsError {
			t.Fatalf("rg failed: %+v err=%v", r, err)
		}
		if !strings.Contains(r.Content, "[f01.txt#"+wantRev01+"]") {
			t.Fatalf("rg missing revision tag for f01.txt:\n%s", r.Content)
		}
		r1, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"rg -n NEEDLE f01.txt"}`})
		if err != nil || r1.IsError {
			t.Fatalf("single-file rg failed: %+v err=%v", r1, err)
		}
		if !strings.Contains(r1.Content, "[f01.txt#"+wantRev01+"]") {
			t.Fatalf("single-file rg missing revision tag for f01.txt:\n%s", r1.Content)
		}
	}

	// Concurrent reads + search + edits on different files (for -race).
	readTool := toolByName(t, s, req, "read")
	var wg sync.WaitGroup
	for i := 1; i <= 5; i++ {
		name := fmt.Sprintf("f%02d.txt", i)
		wg.Add(1)
		go func(fn string) {
			defer wg.Done()
			args, _ := json.Marshal(map[string]string{"path": fn})
			if _, err := readTool.Run(context.Background(), fantasy.ToolCall{Input: string(args)}); err != nil {
				t.Errorf("read %s: %v", fn, err)
			}
		}(name)
	}
	wg.Wait()

	// Verify edit works directly with tagged revision from search without read.
	rev01 := revision([]byte("NEEDLE 1\n"))
	edRes, err := editTool.Run(context.Background(), fantasy.ToolCall{
		Input: fmt.Sprintf(`{"path":"f01.txt","revision":%q,"edits":[{"start":1,"content":"UPDATED 1"}]}`, rev01),
	})
	if err != nil || edRes.IsError {
		t.Fatalf("edit after search failed: %+v err=%v", edRes, err)
	}
}

func TestSingleFileSearchRevisionAndEdit(t *testing.T) {
	d := t.TempDir()
	content := "alpha\nbeta needle\ngamma\n"
	if err := os.WriteFile(filepath.Join(d, "single.py"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	wantRev := revision([]byte(content))

	s := New(d)
	defer s.Close()
	req := session.Request{SessionID: "single-file-search", CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	cmdTool := toolByName(t, s, req, "command")
	editTool := toolByName(t, s, req, "edit")

	searchCmd := "grep -n needle single.py"
	if _, err := exec.LookPath("rg"); err == nil {
		searchCmd = "rg -n needle single.py"
	}
	res, err := cmdTool.Run(context.Background(), fantasy.ToolCall{Input: fmt.Sprintf(`{"command":%q}`, searchCmd)})
	if err != nil || res.IsError {
		t.Fatalf("single-file search failed: %+v err=%v", res, err)
	}
	if !strings.Contains(res.Content, "[single.py#"+wantRev+"]") {
		t.Fatalf("missing [single.py#%s] in:\n%s", wantRev, res.Content)
	}

	// Edit directly from the single-file search revision without calling read.
	edRes, err := editTool.Run(context.Background(), fantasy.ToolCall{
		Input: fmt.Sprintf(`{"path":"single.py","revision":%q,"edits":[{"start":2,"content":"beta updated"}]}`, wantRev),
	})
	if err != nil || edRes.IsError {
		t.Fatalf("edit from single-file search revision failed: %+v err=%v", edRes, err)
	}
}
