package tools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"charm.land/fantasy"
	"really-light-agent/internal/session"
)

func toolByName(t *testing.T, set *Set, req session.Request, name string) fantasy.AgentTool {
	t.Helper()
	xs, e := set.Tools(context.Background(), req)
	if e != nil {
		t.Fatal(e)
	}
	for _, x := range xs {
		if x.Info().Name == name {
			return x
		}
	}
	t.Fatalf("missing %s", name)
	return nil
}
func TestIndependentToolsMarkedParallel(t *testing.T) {
	s := New(t.TempDir())
	// Web tools are registered by default.
	xs, e := s.Tools(context.Background(), session.Request{})
	if e != nil {
		t.Fatal(e)
	}
	seenWeb := map[string]bool{}
	for _, x := range xs {
		switch x.Info().Name {
		case "grep", "glob":
			t.Errorf("tool %s should not be registered", x.Info().Name)
		case "read", "web_fetch", "web_search":
			seenWeb[x.Info().Name] = true
			if !x.Info().Parallel {
				t.Errorf("%s not parallel", x.Info().Name)
			}
		case "bash", "browser":
			seenWeb[x.Info().Name] = true
			if x.Info().Parallel {
				t.Errorf("%s should not be statically marked parallel", x.Info().Name)
			}
		}
	}
	for _, name := range []string{"read", "bash", "web_fetch", "web_search", "browser"} {
		if !seenWeb[name] {
			t.Errorf("expected %s by default", name)
		}
	}

	// RLA_WEB_TOOLS=0 disables the web tools.
	t.Setenv("RLA_WEB_TOOLS", "0")
	xs, e = s.Tools(context.Background(), session.Request{})
	if e != nil {
		t.Fatal(e)
	}
	for _, x := range xs {
		switch x.Info().Name {
		case "web_fetch", "web_search", "browser":
			t.Errorf("tool %s should not be registered when RLA_WEB_TOOLS=0", x.Info().Name)
		}
	}
}

func TestEvictSessionClearsBrowserAndWarned(t *testing.T) {
	s := New(t.TempDir())
	defer s.Close()

	_ = s.browserFor("sess-a")
	_ = s.browserFor("sess-b")
	s.mu.Lock()
	s.warned = map[string]map[string]bool{
		"sess-a": {"srv": true},
		"sess-b": {"srv": true},
	}
	s.mu.Unlock()

	s.EvictSession("sess-a")

	s.mu.Lock()
	_, hasBrowserA := s.browsers["sess-a"]
	_, hasWarnedA := s.warned["sess-a"]
	_, hasBrowserB := s.browsers["sess-b"]
	_, hasWarnedB := s.warned["sess-b"]
	s.mu.Unlock()
	if hasBrowserA || hasWarnedA {
		t.Fatalf("sess-a state not cleared: browser=%v warned=%v", hasBrowserA, hasWarnedA)
	}
	if !hasBrowserB || !hasWarnedB {
		t.Fatalf("sess-b state unexpectedly cleared: browser=%v warned=%v", hasBrowserB, hasWarnedB)
	}
}
func TestPathResolution(t *testing.T) {
	d := t.TempDir()
	sub := filepath.Join(d, "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(sub, "a.txt")
	if err := os.WriteFile(target, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(d)

	// Empty path rejected.
	if _, err := s.path(""); err == nil || !strings.Contains(err.Error(), "path is required") {
		t.Fatalf("empty path err = %v, want path is required", err)
	}

	// Relative and absolute paths inside workspace normalize to the same target.
	for _, in := range []string{
		"sub/a.txt",
		"sub/../sub/a.txt",
		target,
		filepath.Join(d, "sub", "..", "sub", "a.txt"),
	} {
		got, err := s.path(in)
		if err != nil {
			t.Fatalf("path(%q) unexpected error: %v", in, err)
		}
		if got != target {
			t.Fatalf("path(%q) = %q, want %q", in, got, target)
		}
	}

	// Root itself (relative "." and absolute workspace root).
	for _, in := range []string{".", d, d + string(os.PathSeparator)} {
		got, err := s.path(in)
		if err != nil {
			t.Fatalf("path(%q) unexpected error: %v", in, err)
		}
		if got != d {
			t.Fatalf("path(%q) = %q, want %q", in, got, d)
		}
	}

	// Non-existent file in existing parent dir (for write/edit).
	newFile := filepath.Join(sub, "new.txt")
	if got, err := s.path(newFile); err != nil || got != newFile {
		t.Fatalf("path(%q) = (%q, %v), want (%q, nil)", newFile, got, err, newFile)
	}

	// Traversal and outside-root paths are accepted and resolved cleanly.
	outside := t.TempDir()
	sibling := d + "-sibling"
	cases := []struct {
		in   string
		want string
	}{
		{"../outside", filepath.Join(filepath.Dir(d), "outside")},
		{"sub/../../outside", filepath.Join(filepath.Dir(d), "outside")},
		{filepath.Join(outside, "secret.txt"), filepath.Join(outside, "secret.txt")},
		{filepath.Join(sibling, "a.txt"), filepath.Join(sibling, "a.txt")},
	}
	for _, tc := range cases {
		got, err := s.path(tc.in)
		if err != nil {
			t.Fatalf("path(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("path(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Symlinked workspace root accepts canonical absolute path inside workspace.
	parent := t.TempDir()
	realRoot := filepath.Join(parent, "real")
	if err := os.MkdirAll(realRoot, 0700); err != nil {
		t.Fatal(err)
	}
	realFile := filepath.Join(realRoot, "f.txt")
	if err := os.WriteFile(realFile, []byte("hi"), 0600); err != nil {
		t.Fatal(err)
	}
	linkRoot := filepath.Join(parent, "link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Skip("symlink unavailable")
	}
	if got, err := New(linkRoot).path(realFile); err != nil || got != realFile {
		t.Fatalf("symlinked root path(%q) = (%q, %v), want (%q, nil)", realFile, got, err, realFile)
	}
}

func TestAbsolutePathFileTools(t *testing.T) {
	d := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("secret\nline2\n"), 0600); err != nil {
		t.Fatal(err)
	}

	s := New(d)
	req := session.Request{CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	read := toolByName(t, s, req, "read")
	write := toolByName(t, s, req, "write")
	edit := toolByName(t, s, req, "edit")

	absFile := filepath.Join(d, "nested", "abs.txt")
	if err := os.MkdirAll(filepath.Dir(absFile), 0700); err != nil {
		t.Fatal(err)
	}

	// Absolute write inside workspace.
	r, err := write.Run(context.Background(), fantasy.ToolCall{Input: `{"path":` + `"` + filepath.ToSlash(absFile) + `"` + `,"content":"hello\nworld\n"}`})
	if err != nil || r.IsError {
		t.Fatalf("abs write=%+v err=%v", r, err)
	}

	// Absolute read inside workspace.
	r, err = read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":` + `"` + filepath.ToSlash(absFile) + `"` + `}`})
	if err != nil || r.IsError || !strings.Contains(r.Content, "hello\nworld\n") {
		t.Fatalf("abs read=%+v err=%v", r, err)
	}

	// Absolute edit inside workspace.
	r, err = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":` + `"` + filepath.ToSlash(absFile) + `"` + `,"edits":[{"oldText":"world","newText":"WORLD"}]}`})
	if err != nil || r.IsError {
		t.Fatalf("abs edit=%+v err=%v", r, err)
	}
	got, err := os.ReadFile(absFile)
	if err != nil || string(got) != "hello\nWORLD\n" {
		t.Fatalf("after abs edit = %q err=%v", string(got), err)
	}

	// Outside-workspace absolute read, edit, and write succeed.
	r, err = read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":` + `"` + filepath.ToSlash(outsideFile) + `"` + `}`})
	if err != nil || r.IsError || !strings.Contains(r.Content, "secret\nline2\n") {
		t.Fatalf("outside read=%+v err=%v", r, err)
	}
	r, err = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":` + `"` + filepath.ToSlash(outsideFile) + `"` + `,"edits":[{"oldText":"secret","newText":"updated"}]}`})
	if err != nil || r.IsError {
		t.Fatalf("outside edit=%+v err=%v", r, err)
	}
	got, err = os.ReadFile(outsideFile)
	if err != nil || string(got) != "updated\nline2\n" {
		t.Fatalf("after outside edit = %q err=%v", string(got), err)
	}
	outsideNew := filepath.Join(outside, "sub", "new.txt")
	r, err = write.Run(context.Background(), fantasy.ToolCall{Input: `{"path":` + `"` + filepath.ToSlash(outsideNew) + `"` + `,"content":"outside write\n"}`})
	if err != nil || r.IsError {
		t.Fatalf("outside write=%+v err=%v", r, err)
	}
	got, err = os.ReadFile(outsideNew)
	if err != nil || string(got) != "outside write\n" {
		t.Fatalf("after outside write = %q err=%v", string(got), err)
	}

	// Empty path still errors for read, write, edit.
	for name, tool := range map[string]fantasy.AgentTool{"read": read, "write": write, "edit": edit} {
		var input string
		switch name {
		case "read":
			input = `{"path":""}`
		case "write":
			input = `{"path":"","content":"x"}`
		case "edit":
			input = `{"path":"","edits":[{"oldText":"a","newText":"b"}]}`
		}
		r, err := tool.Run(context.Background(), fantasy.ToolCall{Input: input})
		if err != nil {
			t.Fatal(err)
		}
		if !r.IsError || !strings.Contains(r.Content, "path is required") {
			t.Fatalf("%s empty path = %+v, want path is required error", name, r)
		}
	}
}
func TestToolNamesOrderAndDescriptions(t *testing.T) {
	s := New(t.TempDir())
	xs, e := s.Tools(context.Background(), session.Request{})
	if e != nil {
		t.Fatal(e)
	}
	var names []string
	descs := map[string]string{}
	for _, x := range xs {
		info := x.Info()
		names = append(names, info.Name)
		descs[info.Name] = info.Description
	}
	if !slices.Equal(names, []string{"read", "bash", "edit", "write", "web_fetch", "web_search", "browser"}) {
		t.Fatalf("tool order = %v, want [read bash edit write web_fetch web_search browser]", names)
	}
	if !strings.Contains(descs["read"], "2000 lines or 50KB") || !strings.Contains(descs["read"], "offset/limit") {
		t.Fatalf("unexpected read description: %q", descs["read"])
	}
	if !strings.Contains(descs["bash"], "last 2000 lines or 50KB") || !strings.Contains(descs["bash"], "timeout in seconds") {
		t.Fatalf("unexpected bash description: %q", descs["bash"])
	}
	if !strings.Contains(descs["edit"], "exact text replacement") {
		t.Fatalf("unexpected edit description: %q", descs["edit"])
	}
	if !strings.Contains(descs["write"], "Automatically creates parent directories") {
		t.Fatalf("unexpected write description: %q", descs["write"])
	}
}

func TestReadImageAndOffsetEOF(t *testing.T) {
	d := t.TempDir()
	imgPath := filepath.Join(d, "pixel.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 0x50, 0x4e, 0x47}, 0600); err != nil {
		t.Fatal(err)
	}
	txtPath := filepath.Join(d, "two.txt")
	if err := os.WriteFile(txtPath, []byte("one\ntwo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(d)
	read := toolByName(t, s, session.Request{CWD: d}, "read")

	imgResp, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"pixel.png"}`})
	if err != nil || imgResp.IsError || imgResp.Type != "image" || imgResp.MediaType != "image/png" || len(imgResp.Data) != 4 {
		t.Fatalf("image read = %+v, err=%v", imgResp, err)
	}

	eofResp, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"two.txt","offset":5}`})
	if err != nil || !eofResp.IsError || !strings.Contains(eofResp.Content, "2 lines total") {
		t.Fatalf("eof read = %+v, err=%v", eofResp, err)
	}
}

func TestBashTimeout(t *testing.T) {
	d := t.TempDir()
	s := New(d)
	req := session.Request{CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	bash := toolByName(t, s, req, "bash")
	r, e := bash.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf partial; sleep 2","timeout":0.1}`})
	if e != nil {
		t.Fatal(e)
	}
	if !r.IsError || !strings.Contains(r.Content, "timed out after 0.1 seconds") || !strings.Contains(r.Content, "partial") {
		t.Fatalf("timeout response = %+v", r)
	}
}

func TestCommandConsentIncludesExactCommand(t *testing.T) {
	d := t.TempDir()
	s := New(d)
	var got string
	req := session.Request{CWD: d, Authorize: func(_ context.Context, _, desc string) (bool, error) { got = desc; return false, nil }}
	cmd := toolByName(t, s, req, "bash")
	r, e := cmd.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"printf exact"}`})
	if e != nil {
		t.Fatal(e)
	}
	if !r.IsError || !strings.Contains(got, "printf exact") || !strings.Contains(got, d) {
		t.Fatalf("consent missing details: %q %+v", got, r)
	}
}

func TestReadPlainFormatAndRangeHeader(t *testing.T) {
	d := t.TempDir()
	body := "match one\nmatch two\nmatch three\n"
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(d)
	req := session.Request{CWD: d}
	read := toolByName(t, s, req, "read")

	r, err := read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt"}`})
	if err != nil || r.IsError {
		t.Fatalf("full read=%+v err=%v", r, err)
	}
	if want := "[a.txt: lines 1-3 of 3]\n" + body; r.Content != want {
		t.Fatalf("full read = %q, want %q", r.Content, want)
	}
	if strings.Contains(r.Content, "#") || strings.Contains(r.Content, "1:match") {
		t.Fatalf("unexpected revision or line-number prefix in %q", r.Content)
	}

	r, err = read.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt","offset":2,"limit":1}`})
	if err != nil || r.IsError {
		t.Fatalf("range read=%+v err=%v", r, err)
	}
	if want := "[a.txt: lines 2-2 of 3]\nmatch two\n[1 more lines in file; continue with offset=3]\n"; r.Content != want {
		t.Fatalf("range read = %q, want %q", r.Content, want)
	}
}

func TestEditSchemaAndBasicOperations(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "a.txt")
	if e := os.WriteFile(p, []byte("alpha\nbeta\ngamma\n"), 0600); e != nil {
		t.Fatal(e)
	}
	s := New(d)
	req := session.Request{CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	edit := toolByName(t, s, req, "edit")

	// Verify schema requires path + edits array and has no legacy/revision/block fields.
	info := edit.Info()
	if !slices.Contains(info.Required, "path") || !slices.Contains(info.Required, "edits") {
		t.Fatalf("edit schema Required = %v, want [path edits]", info.Required)
	}
	for _, legacy := range []string{"start", "end", "content", "revision", "block", "old", "new", "oldText", "newText"} {
		if _, ok := info.Parameters[legacy]; ok {
			t.Fatalf("edit schema Parameters unexpectedly contains %q", legacy)
		}
	}

	// Single edit using 1-element edits array.
	r, e := edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt","edits":[{"oldText":"beta","newText":"BETA"}]}`})
	if e != nil || r.IsError || r.Content != "Edited a.txt (1 replacements)" {
		t.Fatalf("edit=%+v err=%v", r, e)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "alpha\nBETA\ngamma\n" {
		t.Fatalf("after single edit = %q", string(got))
	}

	// Insert via surrounding context.
	r, e = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt","edits":[{"oldText":"alpha\nBETA","newText":"alpha\ninserted\nBETA"}]}`})
	if e != nil || r.IsError || r.Content != "Edited a.txt (1 replacements)" {
		t.Fatalf("insert edit=%+v err=%v", r, e)
	}
	got, _ = os.ReadFile(p)
	if string(got) != "alpha\ninserted\nBETA\ngamma\n" {
		t.Fatalf("after insert = %q", string(got))
	}

	// Delete via empty newText.
	r, e = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.txt","edits":[{"oldText":"inserted\n","newText":""}]}`})
	if e != nil || r.IsError {
		t.Fatalf("delete edit=%+v err=%v", r, e)
	}
	got, _ = os.ReadFile(p)
	if string(got) != "alpha\nBETA\ngamma\n" {
		t.Fatalf("after delete = %q", string(got))
	}
}

func TestEditBatchOriginalFileAndAtomicity(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "a.txt")
	orig := "l1\nl2\nl3\nl4\nl5\nl6\n"
	if e := os.WriteFile(p, []byte(orig), 0600); e != nil {
		t.Fatal(e)
	}
	s := New(d)
	req := session.Request{CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	edit := toolByName(t, s, req, "edit")

	// Multi-edit out of order against ORIGINAL file.
	input := `{"path":"a.txt","edits":[{"oldText":"l5\nl6","newText":"L5\nL6"},{"oldText":"l2","newText":"L2a\nL2b"}]}`
	r, e := edit.Run(context.Background(), fantasy.ToolCall{Input: input})
	if e != nil || r.IsError || r.Content != "Edited a.txt (2 replacements)" {
		t.Fatalf("batch edit=%+v err=%v", r, e)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "l1\nL2a\nL2b\nl3\nl4\nL5\nL6\n" {
		t.Fatalf("file = %q", string(got))
	}

	// Atomic failure cases: file must remain unchanged.
	cur := string(got)
	cases := []struct {
		name    string
		input   string
		wantErr string
	}{
		{"overlap", `{"path":"a.txt","edits":[{"oldText":"l1\nL2a","newText":"X"},{"oldText":"L2a\nL2b","newText":"Y"}]}`, "overlapping"},
		{"partial_miss", `{"path":"a.txt","edits":[{"oldText":"l1","newText":"X"},{"oldText":"NO_SUCH","newText":"Y"}]}`, "oldText not found"},
		{"missing_edits", `{"path":"a.txt"}`, "edits array is required"},
		{"empty_edits", `{"path":"a.txt","edits":[]}`, "edits array is required"},
		{"empty_oldText", `{"path":"a.txt","edits":[{"oldText":"","newText":"X"}]}`, "oldText must not be empty"},
		{"missing_newText", `{"path":"a.txt","edits":[{"oldText":"l1"}]}`, "newText is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, e := edit.Run(context.Background(), fantasy.ToolCall{Input: tc.input})
			if e != nil {
				t.Fatal(e)
			}
			if !r.IsError || !strings.Contains(r.Content, tc.wantErr) {
				t.Fatalf("got %+v, want error containing %q", r, tc.wantErr)
			}
			after, _ := os.ReadFile(p)
			if string(after) != cur {
				t.Fatalf("file mutated on error: %q", string(after))
			}
		})
	}
}

func TestEditDuplicateMissAndAlreadyAppliedHints(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "a.go")
	lines := []string{
		"package main",
		"func foo() int {",
		"	x := 1",
		"	return x",
		"}",
		"func bar() int {",
		"	y := 2",
		"	return y",
		"}",
		"func dup() int {",
		"	return 0",
		"}",
		"func dup2() int {",
		"	return 0",
		"}",
	}
	if e := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	s := New(d)
	req := session.Request{CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	edit := toolByName(t, s, req, "edit")

	// Duplicate rejection reports count N and asks for surrounding context.
	r, e := edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.go","edits":[{"oldText":"return 0","newText":"return 1"}]}`})
	if e != nil || !r.IsError || !strings.Contains(r.Content, "2 times") || !strings.Contains(r.Content, "surrounding context") {
		t.Fatalf("expected duplicate count=2 error, got %+v err=%v", r, e)
	}

	// Miss hint returns nearest block (<= 12 lines) with line numbers.
	r, e = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.go","edits":[{"oldText":"func bar() int {\n\ty := 999\n\treturn y\n}","newText":"func bar() int { return 3 }"}]}`})
	if e != nil || !r.IsError {
		t.Fatalf("expected miss error, got %+v err=%v", r, e)
	}
	if !strings.Contains(r.Content, "Nearest match in a.go") || !strings.Contains(r.Content, "6: func bar() int {") || !strings.Contains(r.Content, "7: \ty := 2") {
		t.Fatalf("miss hint missing nearest numbered lines: %q", r.Content)
	}

	// Already-applied hint when newText is already in file.
	r, e = edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"a.go","edits":[{"oldText":"z := 1","newText":"x := 1"}]}`})
	if e != nil || !r.IsError || !strings.Contains(r.Content, "already be applied") {
		t.Fatalf("expected already-applied hint, got %+v err=%v", r, e)
	}
}

func TestEditToleranceLayersAndCRLFPreservation(t *testing.T) {
	d := t.TempDir()
	s := New(d)
	req := session.Request{CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	edit := toolByName(t, s, req, "edit")

	t.Run("typographic_normalization", func(t *testing.T) {
		p := filepath.Join(d, "typo.txt")
		// Curly quotes, em-dash, NBSP.
		orig := "say \u201chello\u201d \u2014 world\u00a0!\n"
		if e := os.WriteFile(p, []byte(orig), 0600); e != nil {
			t.Fatal(e)
		}
		r, e := edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"typo.txt","edits":[{"oldText":"say \"hello\" - world !","newText":"say \"hi\""}]}`})
		if e != nil || r.IsError {
			t.Fatalf("typographic edit=%+v err=%v", r, e)
		}
		got, _ := os.ReadFile(p)
		if string(got) != "say \"hi\"\n" {
			t.Fatalf("got %q", string(got))
		}
	})

	t.Run("trailing_whitespace_insensitive", func(t *testing.T) {
		p := filepath.Join(d, "ws.txt")
		if e := os.WriteFile(p, []byte("line one   \nline two\t\nline three\n"), 0600); e != nil {
			t.Fatal(e)
		}
		r, e := edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"ws.txt","edits":[{"oldText":"line one\nline two","newText":"LINE 1\nLINE 2"}]}`})
		if e != nil || r.IsError {
			t.Fatalf("trailing ws edit=%+v err=%v", r, e)
		}
		got, _ := os.ReadFile(p)
		if string(got) != "LINE 1\nLINE 2\nline three\n" {
			t.Fatalf("got %q", string(got))
		}
	})

	t.Run("crlf_match_and_preservation", func(t *testing.T) {
		p := filepath.Join(d, "crlf.txt")
		if e := os.WriteFile(p, []byte("one\r\ntwo\r\nthree\r\n"), 0600); e != nil {
			t.Fatal(e)
		}
		r, e := edit.Run(context.Background(), fantasy.ToolCall{Input: `{"path":"crlf.txt","edits":[{"oldText":"one\ntwo","newText":"ONE\nTWO"}]}`})
		if e != nil || r.IsError {
			t.Fatalf("crlf edit=%+v err=%v", r, e)
		}
		got, _ := os.ReadFile(p)
		if string(got) != "ONE\r\nTWO\r\nthree\r\n" {
			t.Fatalf("got %q, want CRLF preserved", string(got))
		}
	})
}

func TestCommandSearchDoesNotAppendRevisions(t *testing.T) {
	d := t.TempDir()
	if e := os.WriteFile(filepath.Join(d, "a.txt"), []byte("needle here\n"), 0600); e != nil {
		t.Fatal(e)
	}
	s := New(d)
	req := session.Request{CWD: d, Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	cmd := toolByName(t, s, req, "bash")
	r, e := cmd.Run(context.Background(), fantasy.ToolCall{Input: `{"command":"grep -n needle a.txt"}`})
	if e != nil || r.IsError {
		t.Fatalf("grep=%+v err=%v", r, e)
	}
	if strings.Contains(r.Content, "[revisions]") || strings.Contains(r.Content, "a.txt#") {
		t.Fatalf("unexpected revision tag in search output: %q", r.Content)
	}
}
func TestReadableHTMLBoundsAndSkipsScript(t *testing.T) {
	s := readableHTML([]byte(`<html><script>secret()</script><body><h1>Hello</h1><p>world</p></body></html>`))
	if s != "Hello world" {
		t.Fatalf("text=%q", s)
	}
}
func TestConfiguredSearchAdapter(t *testing.T) {
	t.Setenv("RLA_WEB_TOOLS", "1")
	s := New(t.TempDir())
	s.ConfigureSearch(func(context.Context, string, int) (string, error) { return "local-result", nil })
	req := session.Request{Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	tool := toolByName(t, s, req, "web_search")
	r, e := tool.Run(context.Background(), fantasy.ToolCall{Input: `{"query":"x"}`})
	if e != nil || r.Content != "local-result" {
		t.Fatalf("result=%+v err=%v", r, e)
	}
}

func TestDiscoverReturnsStableEmptyArrayAndHonorsCancellation(t *testing.T) {
	var nilSet *Set
	items, e := nilSet.Discover(context.Background(), session.Request{})
	if e != nil || items == nil {
		t.Fatalf("nil set discover=%#v err=%v", items, e)
	}
	if len(items) != 0 {
		t.Fatalf("nil set discover=%#v", items)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e = New(t.TempDir()).Discover(ctx, session.Request{}); !errors.Is(e, context.Canceled) {
		t.Fatalf("canceled discover error=%v", e)
	}
}
func TestEnvConfiguredSearchAdapter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"results":["local"]}`))
	}))
	defer srv.Close()
	t.Setenv("RLA_WEB_TOOLS", "1")
	t.Setenv("RLA_SEARCH_URL", srv.URL)
	s := New(t.TempDir())
	req := session.Request{Authorize: func(context.Context, string, string) (bool, error) { return true, nil }}
	tool := toolByName(t, s, req, "web_search")
	r, e := tool.Run(context.Background(), fantasy.ToolCall{Input: `{"query":"x"}`})
	if e != nil || !strings.Contains(r.Content, "local") {
		t.Fatalf("result=%+v err=%v", r, e)
	}
}
